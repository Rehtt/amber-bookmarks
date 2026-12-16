package httpapi

import (
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/rehtt/amber-bookmarks/internal/jobs"
	"github.com/rehtt/amber-bookmarks/internal/llm"
	"github.com/rehtt/amber-bookmarks/internal/store"
)

type settingsJSON struct {
	BrowserAutoDownload     bool  `json:"browser_auto_download"`
	SnapshotIntervalMinutes int64 `json:"snapshot_interval_minutes"` // 0 表示关闭自动更新
	MinIntervalMinutes      int64 `json:"min_interval_minutes"`
	MaxIntervalMinutes      int64 `json:"max_interval_minutes"`
	// InvalidStoredValue 为 true 表示库里保存的间隔已损坏，上面返回的是默认值，保存一次即可覆盖。
	// 在此之前调度器暂停自动更新。
	InvalidStoredValue bool   `json:"invalid_stored_value,omitempty"`
	ProxyURL           string `json:"proxy_url"`

	AutoSummarize    bool   `json:"auto_summarize"`
	LLMBaseURL       string `json:"llm_base_url"`
	LLMModel         string `json:"llm_model"`
	LLMMaxInputChars int    `json:"llm_max_input_chars"`
	SummaryLanguage  string `json:"summary_language"`
	SummaryPrompt    string `json:"summary_prompt"`
	DefaultPrompt    string `json:"default_summary_prompt"`
	HasAPIKey        bool   `json:"has_api_key"`
	APIKeyLast4      string `json:"api_key_last4,omitempty"`
	APIKeyFromEnv    bool   `json:"api_key_from_env"`
	LLMConfigured    bool   `json:"llm_configured"`
	// InvalidLLMSettings 列出库里已损坏的摘要设置键，返回的是默认值；保存对应字段即可覆盖。
	InvalidLLMSettings []string `json:"invalid_llm_settings,omitempty"`
	MinLLMMaxInputChar int      `json:"min_llm_max_input_chars"`
	MaxLLMMaxInputChar int      `json:"max_llm_max_input_chars"`
}

// last4 返回 key 的末 4 位。太短的 key 不显示，避免几乎等于完整 key。
func last4(key string) string {
	if utf8.RuneCountInString(key) < 8 {
		return ""
	}
	r := []rune(key)
	return string(r[len(r)-4:])
}

// settings 组装设置响应。API key 永远不会原样返回，只给“是否已配置”和末 4 位。
func (s *server) settings(r *http.Request) (settingsJSON, error) {
	v, invalid, err := s.store.SnapshotIntervalSetting(r.Context())
	if err != nil {
		return settingsJSON{}, err
	}
	cfg, l, err := jobs.LLMConfig(r.Context(), s.store, s.llmAPIKey)
	if err != nil {
		return settingsJSON{}, err
	}
	_, proxyURL, err := s.store.ProxySetting(r.Context())
	if err != nil {
		return settingsJSON{}, err
	}
	auto, err := s.store.BrowserAutoDownload(r.Context())
	if err != nil {
		return settingsJSON{}, err
	}
	return settingsJSON{
		BrowserAutoDownload:     auto,
		SnapshotIntervalMinutes: v,
		MinIntervalMinutes:      s.minIntervalMinutes,
		MaxIntervalMinutes:      maxIntervalMinutes,
		InvalidStoredValue:      invalid,
		ProxyURL:                proxyURL,

		AutoSummarize:      l.AutoSummarize,
		LLMBaseURL:         l.BaseURL,
		LLMModel:           l.Model,
		LLMMaxInputChars:   l.MaxInputChars,
		SummaryLanguage:    l.Language,
		SummaryPrompt:      l.Prompt,
		DefaultPrompt:      llm.DefaultPrompt,
		HasAPIKey:          cfg.APIKey != "",
		APIKeyLast4:        last4(cfg.APIKey),
		APIKeyFromEnv:      s.llmAPIKey != "",
		LLMConfigured:      cfg.Configured(),
		InvalidLLMSettings: l.Invalid,
		MinLLMMaxInputChar: store.MinLLMMaxInputChars,
		MaxLLMMaxInputChar: store.MaxLLMMaxInputChars,
	}, nil
}

func (s *server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	out, err := s.settings(r)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handlePutSettings 部分更新运行时设置：出现的字段才会修改，一个字段都没有返回 400。
// 全局间隔不能是 null（没有可继承的上一级），只能是 0 或范围内的分钟数。
// API key：非空字符串表示设置，空字符串表示清除，不出现表示不改。环境变量提供了 key 时不允许修改它。
// 所有字段先校验后写入：任何一个不合法都不会保存其他字段。
func (s *server) handlePutSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		BrowserAutoDownload     *bool   `json:"browser_auto_download"`
		SnapshotIntervalMinutes *int64  `json:"snapshot_interval_minutes"`
		ProxyURL                *string `json:"proxy_url"`
		AutoSummarize           *bool   `json:"auto_summarize"`
		LLMBaseURL              *string `json:"llm_base_url"`
		LLMModel                *string `json:"llm_model"`
		LLMAPIKey               *string `json:"llm_api_key"`
		LLMMaxInputChars        *int    `json:"llm_max_input_chars"`
		SummaryLanguage         *string `json:"summary_language"`
		SummaryPrompt           *string `json:"summary_prompt"`
	}
	if !decodeJSON(w, r, &req) {
		return
	}
	llmUpdate := store.LLMSettingsUpdate{
		AutoSummarize: req.AutoSummarize, BaseURL: req.LLMBaseURL, Model: req.LLMModel, APIKey: req.LLMAPIKey,
		MaxInputChars: req.LLMMaxInputChars, Language: req.SummaryLanguage, Prompt: req.SummaryPrompt,
	}
	if req.BrowserAutoDownload != nil && s.browser != nil && s.browser.Explicit() {
		writeError(w, http.StatusConflict, "browser_explicit", "浏览器由 --chrome-path 管理")
		return
	}
	if req.BrowserAutoDownload == nil && req.SnapshotIntervalMinutes == nil && req.ProxyURL == nil && llmUpdate.Empty() {
		writeError(w, http.StatusBadRequest, "invalid_request", "没有要修改的字段")
		return
	}
	if req.LLMAPIKey != nil && s.llmAPIKey != "" {
		writeError(w, http.StatusBadRequest, "api_key_from_env", "API key 由环境变量提供，不能在这里修改")
		return
	}
	if req.SnapshotIntervalMinutes != nil {
		if err := s.validateInterval(req.SnapshotIntervalMinutes); err != nil {
			s.writeStoreError(w, r, err)
			return
		}
	}
	if req.ProxyURL != nil && s.applyProxy != nil {
		s.proxyMu.Lock()
		defer s.proxyMu.Unlock()
	}
	upstream, err := s.store.SetSettings(r.Context(), req.SnapshotIntervalMinutes, llmUpdate, req.ProxyURL, req.BrowserAutoDownload)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	if req.ProxyURL != nil && s.applyProxy != nil {
		s.applyProxy(upstream)
	}
	out, err := s.settings(r)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleTestLLM 测试连接。body 可选：表单里尚未保存的 base URL、模型和 key 优先，缺省用已保存的值。
// 始终返回 200：成功 {ok:true,model,latency_ms}，失败 {ok:false,message}。message 不含 key 和原始响应体。
func (s *server) handleTestLLM(w http.ResponseWriter, r *http.Request) {
	if s.llm == nil {
		writeError(w, http.StatusServiceUnavailable, "llm_unavailable", "LLM 客户端不可用")
		return
	}
	var req struct {
		LLMBaseURL *string `json:"llm_base_url"`
		LLMModel   *string `json:"llm_model"`
		LLMAPIKey  *string `json:"llm_api_key"`
	}
	// 空 body 合法：直接测试已保存的设置。
	if hasBody(r) && !decodeJSON(w, r, &req) {
		return
	}
	cfg, _, err := jobs.LLMConfig(r.Context(), s.store, s.llmAPIKey)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if req.LLMBaseURL != nil {
		u, err := store.NormalizeBaseURL(*req.LLMBaseURL)
		if err != nil {
			if ve, ok := errors.AsType[*store.ValidationError](err); ok {
				writeJSON(w, http.StatusOK, map[string]any{"ok": false, "message": ve.Msg})
				return
			}
			s.internalError(w, r, err)
			return
		}
		cfg.BaseURL = u
	}
	if req.LLMModel != nil {
		cfg.Model = strings.TrimSpace(*req.LLMModel)
	}
	// 表单里的 key 只在没有环境变量 key 时才生效；留空表示用已保存的。
	if req.LLMAPIKey != nil && s.llmAPIKey == "" && strings.TrimSpace(*req.LLMAPIKey) != "" {
		cfg.APIKey = strings.TrimSpace(*req.LLMAPIKey)
	}
	latency, err := s.llm.Test(r.Context(), cfg)
	if err != nil {
		if r.Context().Err() != nil {
			return // 客户端已断开
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "message": llm.UserMessage(err)})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "model": cfg.Model, "latency_ms": latency.Milliseconds()})
}

func (s *server) handleBrowser(w http.ResponseWriter, r *http.Request) {
	if s.browser == nil {
		writeError(w, 503, "browser_unavailable", "浏览器管理不可用")
		return
	}
	if r.Method == http.MethodPost {
		if err := s.browser.Download(); err != nil {
			writeError(w, 409, "browser_download", err.Error())
			return
		}
		w.WriteHeader(http.StatusAccepted)
		return
	}
	writeJSON(w, http.StatusOK, s.browser.Status(r.Context()))
}
