package store

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// LLM 和摘要相关的设置键。
const (
	keyAutoSummarize    = "auto_summarize"
	keyLLMBaseURL       = "llm_base_url"
	keyLLMModel         = "llm_model"
	keyLLMAPIKey        = "llm_api_key"
	keyLLMMaxInputChars = "llm_max_input_chars"
	keySummaryLanguage  = "summary_language"
	keySummaryPrompt    = "summary_prompt"
)

// 默认值和取值范围。上限与 internal/llm 保持一致，store 不依赖 llm 包，所以这里各写一份。
const (
	DefaultLLMMaxInputChars = 16000
	MinLLMMaxInputChars     = 1000
	MaxLLMMaxInputChars     = 200000
	DefaultSummaryLanguage  = "简体中文"
	maxLLMModelChars        = 200
	maxSummaryLanguageChars = 50
	maxSummaryPromptChars   = 2000
)

// LLMSettings 是库里保存的摘要设置。APIKey 是明文，只在服务端内部使用，任何 API 都不能原样返回。
type LLMSettings struct {
	AutoSummarize bool
	BaseURL       string
	Model         string
	APIKey        string
	MaxInputChars int
	Language      string
	Prompt        string // 空表示用内置默认任务说明
	// Invalid 列出库里值已损坏的设置键。这些项已用默认值代替；保存一次即可覆盖。
	// 为空表示全部正常。
	Invalid []string
}

// LLMSettingsUpdate 是部分更新，nil 表示不改。字符串字段给空串表示清除（API key、提示词）或恢复默认（语言）。
type LLMSettingsUpdate struct {
	AutoSummarize *bool
	BaseURL       *string
	Model         *string
	APIKey        *string
	MaxInputChars *int
	Language      *string
	Prompt        *string
}

// Empty 报告是否一个字段都没有。
func (u LLMSettingsUpdate) Empty() bool {
	return u.AutoSummarize == nil && u.BaseURL == nil && u.Model == nil && u.APIKey == nil &&
		u.MaxInputChars == nil && u.Language == nil && u.Prompt == nil
}

// LLMSettings 读取摘要设置，没设置过的项用默认值。
// 布尔值或数值损坏时用默认值代替，并把键名记在 Invalid 里：设置页要能打开并显示警告，管理员才能修复它，
// 调用方（自动摘要、摘要任务）看到 Invalid 非空应拒绝工作，不能悄悄用默认值。
func (s *Store) LLMSettings(ctx context.Context) (LLMSettings, error) {
	out := LLMSettings{MaxInputChars: DefaultLLMMaxInputChars, Language: DefaultSummaryLanguage}
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings WHERE key IN (?,?,?,?,?,?,?)`,
		keyAutoSummarize, keyLLMBaseURL, keyLLMModel, keyLLMAPIKey, keyLLMMaxInputChars, keySummaryLanguage, keySummaryPrompt)
	if err != nil {
		return LLMSettings{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return LLMSettings{}, err
		}
		switch k {
		case keyAutoSummarize:
			b, perr := strconv.ParseBool(v)
			if perr != nil {
				out.Invalid = append(out.Invalid, k)
				continue
			}
			out.AutoSummarize = b
		case keyLLMBaseURL:
			out.BaseURL = v
		case keyLLMModel:
			out.Model = v
		case keyLLMAPIKey:
			out.APIKey = v
		case keyLLMMaxInputChars:
			n, perr := strconv.Atoi(v)
			if perr != nil || n < MinLLMMaxInputChars || n > MaxLLMMaxInputChars {
				out.Invalid = append(out.Invalid, k)
				continue
			}
			out.MaxInputChars = n
		case keySummaryLanguage:
			if v != "" {
				out.Language = v
			}
		case keySummaryPrompt:
			out.Prompt = v
		}
	}
	if err := rows.Err(); err != nil {
		return LLMSettings{}, err
	}
	sort.Strings(out.Invalid)
	return out, nil
}

// SetLLMSettings 校验并保存部分更新，全部字段在一个事务里写入，任何一个不合法就一个都不写。
// 校验失败返回 *ValidationError。
func (s *Store) SetLLMSettings(ctx context.Context, u LLMSettingsUpdate) error {
	_, err := s.SetSettings(ctx, nil, u, nil, nil)
	return err
}

// SetSettings 在一个事务里保存全局快照间隔、LLM 设置、出站代理和内核自动下载的部分更新。
// 间隔的取值范围由调用方校验，其余字段在这里校验。成功时返回本次更新保存的代理，清除或未修改代理时为 nil。
func (s *Store) SetSettings(ctx context.Context, interval *int64, u LLMSettingsUpdate, proxyURL *string, browserAutoDownload *bool) (*url.URL, error) {
	type kv struct{ key, value string }
	var writes []kv
	if browserAutoDownload != nil {
		writes = append(writes, kv{keyBrowserAutoDownload, strconv.FormatBool(*browserAutoDownload)})
	}

	if interval != nil {
		writes = append(writes, kv{keySnapshotInterval, strconv.FormatInt(*interval, 10)})
	}
	if u.AutoSummarize != nil {
		writes = append(writes, kv{keyAutoSummarize, strconv.FormatBool(*u.AutoSummarize)})
	}
	if u.BaseURL != nil {
		v, err := normalizeBaseURL(*u.BaseURL)
		if err != nil {
			return nil, err
		}
		writes = append(writes, kv{keyLLMBaseURL, v})
	}
	if u.Model != nil {
		v := strings.TrimSpace(*u.Model)
		if utf8.RuneCountInString(v) > maxLLMModelChars {
			return nil, &ValidationError{Msg: fmt.Sprintf("模型名最多 %d 个字符", maxLLMModelChars)}
		}
		writes = append(writes, kv{keyLLMModel, v})
	}
	if u.APIKey != nil {
		v := strings.TrimSpace(*u.APIKey)
		// 控制字符（换行、制表符、NUL 等）放进请求头会让 net/http 报错，被当成网络错误反复重试，错误信息也误导。
		if strings.ContainsFunc(v, unicode.IsControl) {
			return nil, &ValidationError{Msg: "API key 不能包含控制字符（换行、制表符等）"}
		}
		writes = append(writes, kv{keyLLMAPIKey, v})
	}
	if u.MaxInputChars != nil {
		if *u.MaxInputChars < MinLLMMaxInputChars || *u.MaxInputChars > MaxLLMMaxInputChars {
			return nil, &ValidationError{Msg: fmt.Sprintf("最大输入字符数必须在 %d 到 %d 之间", MinLLMMaxInputChars, MaxLLMMaxInputChars)}
		}
		writes = append(writes, kv{keyLLMMaxInputChars, strconv.Itoa(*u.MaxInputChars)})
	}
	if u.Language != nil {
		v := strings.TrimSpace(*u.Language)
		if utf8.RuneCountInString(v) > maxSummaryLanguageChars {
			return nil, &ValidationError{Msg: fmt.Sprintf("摘要语言最多 %d 个字符", maxSummaryLanguageChars)}
		}
		writes = append(writes, kv{keySummaryLanguage, v})
	}
	if u.Prompt != nil {
		v := strings.TrimSpace(*u.Prompt)
		if utf8.RuneCountInString(v) > maxSummaryPromptChars {
			return nil, &ValidationError{Msg: fmt.Sprintf("提示词最多 %d 个字符", maxSummaryPromptChars)}
		}
		writes = append(writes, kv{keySummaryPrompt, v})
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var upstream *url.URL
	if proxyURL != nil {
		upstream, err = proxyUpdate(ctx, tx, *proxyURL)
		if err != nil {
			return nil, err
		}
		value := ""
		if upstream != nil {
			value = upstream.String()
		}
		writes = append(writes, kv{keyProxyURL, value})
	}

	now := s.unix()
	for _, w := range writes {
		if _, err := tx.ExecContext(ctx, upsertSetting, w.key, w.value, now); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return upstream, nil
}

// NormalizeBaseURL 校验并规范化 LLM 的 base URL：只允许 http 和 https，要有主机名，不带用户信息、查询串和片段，
// 去掉末尾的 /。空串合法，表示清除。不自动补 /v1：OpenAI 的约定是用户自己写成 https://api.openai.com/v1。
func NormalizeBaseURL(raw string) (string, error) { return normalizeBaseURL(raw) }

func normalizeBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", &ValidationError{Msg: "LLM 的 base URL 必须是 http 或 https 地址"}
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Contains(raw, "?") || strings.Contains(raw, "#") {
		return "", &ValidationError{Msg: "LLM 的 base URL 不能包含用户信息、查询串或片段"}
	}
	return strings.TrimRight(u.String(), "/"), nil
}
