// Package llm 是 OpenAI 兼容接口的摘要客户端：提示词、截断、请求和错误分类。
//
// 不使用官方 SDK：只需要一个非流式的 chat/completions 调用，手写客户端对各家兼容实现的适配面更宽。
// LLM 的 base URL 由管理员配置，不经过 netguard 的 SSRF 策略。
package llm

import (
	"errors"
	"fmt"
)

// 默认值和上限。
const (
	DefaultMaxInputChars = 16000
	MinMaxInputChars     = 1000
	MaxMaxInputChars     = 200000
	DefaultLanguage      = "简体中文"
	MaxPromptChars       = 2000
	MaxSummaryChars      = 10000 // 存入数据库的摘要长度上限
)

// Config 是一次调用用到的全部设置。
type Config struct {
	BaseURL       string
	Model         string
	APIKey        string
	MaxInputChars int    // 为 0 时用 DefaultMaxInputChars
	Language      string // 为空时用 DefaultLanguage
	Prompt        string // 任务说明，为空时用 DefaultPrompt。安全规则不受它影响
}

// Configured 报告调用所需的三项是否都已填写。
func (c Config) Configured() bool {
	return c.BaseURL != "" && c.Model != "" && c.APIKey != ""
}

// Input 是要摘要的页面。
type Input struct {
	Title string
	URL   string
	Text  string
}

// Result 是一次成功的摘要。
type Result struct {
	Content    string
	Model      string
	InputChars int  // 实际发送的正文字符数（截断后）
	Truncated  bool // 正文被截断
}

// Error 是调用失败。Msg 给用户看，会写进任务的 last_error，不含 API key 和原始响应体；
// Err 是底层错误，只进日志。
type Error struct {
	Retryable bool
	Msg       string
	Err       error
}

func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %v", e.Msg, e.Err)
	}
	return e.Msg
}

func (e *Error) Unwrap() error { return e.Err }

// ErrNotConfigured 表示 base URL、模型或 API key 没有填写。重试没有意义。
var ErrNotConfigured = &Error{Msg: "LLM 尚未配置：需要 base URL、模型和 API key"}

// Retryable 报告 err 是否值得重试。不是 *Error 的错误按可重试处理（多半是意外的瞬时故障）。
func Retryable(err error) bool {
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Retryable
	}
	return true
}

// UserMessage 返回适合写进 last_error 的文字。
func UserMessage(err error) string {
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Msg
	}
	return "生成摘要失败：" + err.Error()
}
