package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	requestTimeout  = 120 * time.Second
	testTimeout     = 30 * time.Second
	maxResponseSize = 1 << 20
	maxProviderMsg  = 200 // 提供方错误信息最多带多少字符
	temperature     = 0.3
	maxTokens       = 800
	testMaxTokens   = 16
)

// Client 调用 OpenAI 兼容的 chat/completions。零值可用。
type Client struct {
	// HTTP 为 nil 时使用内部客户端。测试里替换。
	HTTP *http.Client

	once        sync.Once
	defaultHTTP *http.Client
	proxy       atomic.Pointer[url.URL]
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return c.defaultClient()
}

func (c *Client) defaultClient() *http.Client {
	c.once.Do(func() {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = func(req *http.Request) (*url.URL, error) {
			if u := c.proxy.Load(); u != nil {
				return u, nil
			}
			return http.ProxyFromEnvironment(req)
		}
		c.defaultHTTP = &http.Client{Transport: transport}
	})
	return c.defaultHTTP
}

// SetProxy 切换后续请求使用的代理，nil 时沿用环境变量的代理设置。
func (c *Client) SetProxy(u *url.URL) {
	if u != nil {
		copyURL := *u
		u = &copyURL
	}
	c.proxy.Store(u)
	c.defaultClient().CloseIdleConnections()
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// chatRequest 的两种形态：默认带 temperature 和 max_tokens；推理模型拒绝这两项时，
// 改为不带 temperature、用 max_completion_tokens（见 chat 里的降级重试）。
type chatRequest struct {
	Model               string        `json:"model"`
	Messages            []chatMessage `json:"messages"`
	Temperature         *float64      `json:"temperature,omitempty"`
	MaxTokens           int           `json:"max_tokens,omitempty"`
	MaxCompletionTokens int           `json:"max_completion_tokens,omitempty"`
	Stream              bool          `json:"stream"`
}

type chatResponse struct {
	Choices []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"choices"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Summarize 对 in 生成摘要。
func (c *Client) Summarize(ctx context.Context, cfg Config, in Input) (*Result, error) {
	if !cfg.Configured() {
		return nil, ErrNotConfigured
	}
	max := cfg.MaxInputChars
	if max <= 0 {
		max = DefaultMaxInputChars
	}
	text, truncated := truncateText(in.Text, max)
	content, err := c.chat(ctx, cfg, requestTimeout, maxTokens, []chatMessage{
		{Role: "system", Content: systemPrompt(cfg, truncated)},
		{Role: "user", Content: userMessage(in, text)},
	})
	if err != nil {
		return nil, err
	}
	return &Result{
		Content:    truncateSummary(content),
		Model:      cfg.Model,
		InputChars: utf8.RuneCountInString(text),
		Truncated:  truncated,
	}, nil
}

// Test 发一个最小请求，检查 base URL、模型和 API key 是否可用。返回耗时。
func (c *Client) Test(ctx context.Context, cfg Config) (time.Duration, error) {
	if !cfg.Configured() {
		return 0, ErrNotConfigured
	}
	start := time.Now()
	_, err := c.chat(ctx, cfg, testTimeout, testMaxTokens, []chatMessage{{Role: "user", Content: "ping"}})
	return time.Since(start), err
}

func truncateSummary(s string) string {
	if utf8.RuneCountInString(s) <= MaxSummaryChars {
		return s
	}
	return string([]rune(s)[:MaxSummaryChars])
}

// chat 发送一次非流式请求并返回第一条回复的文字（已去首尾空白）。
// 错误信息只含状态码和提供方 error.message 的前 200 字符，不含 API key，不含原始响应体。
//
// 推理模型（例如 OpenAI 的 o 系列和 GPT-5 系列）拒绝 max_tokens 和非默认的 temperature，返回 400 并在
// error.message 里点名。遇到这种 400 时在同一次调用里重发一次：去掉 temperature，改用 max_completion_tokens。
// 最多发两次，不缓存“这个模型要降级”的判断。
func (c *Client) chat(ctx context.Context, cfg Config, timeout time.Duration, tokens int, msgs []chatMessage) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	temp := temperature
	content, err := c.send(ctx, cfg, chatRequest{
		Model: cfg.Model, Messages: msgs, Temperature: &temp, MaxTokens: tokens,
	})
	if _, ok := errors.AsType[*paramRejected](err); ok {
		return c.send(ctx, cfg, chatRequest{Model: cfg.Model, Messages: msgs, MaxCompletionTokens: tokens})
	}
	return content, err
}

// paramRejected 表示提供方因为 max_tokens 或 temperature 拒绝了请求，调用方可以换一种参数重试。
// 它只在 chat 内部使用；第二次请求失败时返回的是普通的 *Error。
type paramRejected struct{ err *Error }

func (e *paramRejected) Error() string { return e.err.Error() }
func (e *paramRejected) Unwrap() error { return e.err }

func mentionsSamplingParam(msg string) bool {
	msg = strings.ToLower(msg)
	return strings.Contains(msg, "max_tokens") || strings.Contains(msg, "max_completion_tokens") || strings.Contains(msg, "temperature")
}

// send 发送一次请求。400 且提供方点名了 max_tokens 或 temperature 时返回 *paramRejected。
func (c *Client) send(ctx context.Context, cfg Config, payload chatRequest) (string, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return "", &Error{Msg: "生成摘要失败：无法构造请求", Err: err}
	}
	url := strings.TrimRight(cfg.BaseURL, "/") + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return "", &Error{Msg: "LLM 的 base URL 无效", Err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+cfg.APIKey)

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return "", networkError(ctx, err)
	}
	defer resp.Body.Close()
	// 多读一个字节，用来区分“恰好等于上限”和“超过上限”。
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseSize+1))
	if err != nil {
		return "", networkError(ctx, err)
	}
	if len(raw) > maxResponseSize {
		return "", &Error{Msg: "LLM 的响应过大"}
	}

	var parsed chatResponse
	jsonErr := json.Unmarshal(raw, &parsed)

	if resp.StatusCode != http.StatusOK {
		serr := statusError(resp.StatusCode, parsed, jsonErr == nil, cfg.APIKey)
		if resp.StatusCode == http.StatusBadRequest && payload.MaxTokens > 0 && jsonErr == nil && parsed.Error != nil &&
			mentionsSamplingParam(parsed.Error.Message) {
			if e, ok := serr.(*Error); ok {
				return "", &paramRejected{e}
			}
		}
		return "", serr
	}
	if jsonErr != nil || len(parsed.Choices) == 0 {
		return "", &Error{Msg: "LLM 的响应不是 OpenAI 兼容格式"}
	}
	content := strings.TrimSpace(parsed.Choices[0].Message.Content)
	if content == "" {
		// 偶发的空回复，重试通常能拿到内容。
		return "", &Error{Retryable: true, Msg: "LLM 返回了空内容"}
	}
	return content, nil
}

// networkError 把连接、超时和读取错误转成可重试的错误。
func networkError(ctx context.Context, err error) error {
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		// 服务退出或任务被取消：原样返回，调用方按取消处理，不当作失败。
		return context.Cause(ctx)
	case errors.Is(err, context.DeadlineExceeded) || isTimeout(err):
		return &Error{Retryable: true, Msg: "连接 LLM 超时"}
	}
	// 底层错误的文字可能带 URL，URL 里没有密钥（key 在请求头里），可以进日志，但不给用户看。
	return &Error{Retryable: true, Msg: "无法连接 LLM", Err: err}
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// statusError 按状态码分类。408、429 和 5xx 可重试，其他 4xx 重试没有意义。
func statusError(status int, parsed chatResponse, jsonOK bool, apiKey string) error {
	msg := statusText(status)
	if jsonOK && parsed.Error != nil {
		if pm := cleanProviderMessage(parsed.Error.Message, apiKey); pm != "" {
			msg += "：" + pm
		}
	}
	retryable := status == http.StatusRequestTimeout || status == http.StatusTooManyRequests || status >= 500
	return &Error{Retryable: retryable, Msg: msg}
}

func statusText(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "LLM 拒绝了 API key（401）"
	case http.StatusForbidden:
		return "LLM 没有权限（403）"
	case http.StatusNotFound:
		return "LLM 接口或模型不存在（404），请检查 base URL 和模型名"
	case http.StatusBadRequest:
		return "LLM 拒绝了请求（400）"
	case http.StatusTooManyRequests:
		return "LLM 请求过于频繁（429）"
	case http.StatusRequestTimeout:
		return "LLM 请求超时（408）"
	}
	if status >= 500 {
		return "LLM 服务出错（" + itoa(status) + "）"
	}
	return "LLM 返回了错误（" + itoa(status) + "）"
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// cleanProviderMessage 取提供方错误信息的前 200 字符，压缩空白。
// 有些实现会在错误信息里回显收到的 key（例如 "Incorrect API key provided: sk-..."），先把 key 抹掉再截断，
// 这样即使 key 跨过截断边界也不会漏出一半。
func cleanProviderMessage(s, apiKey string) string {
	if apiKey != "" {
		s = strings.ReplaceAll(s, apiKey, "[已隐藏]")
	}
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > maxProviderMsg {
		s = string([]rune(s)[:maxProviderMsg]) + "…"
	}
	return s
}
