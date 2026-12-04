package httpapi

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rehtt/amber-bookmarks/internal/llm"
	"github.com/rehtt/amber-bookmarks/internal/store"
)

const secretKey = "sk-test-SECRET-abcd1234"

func putSettings(t *testing.T, c *client, body map[string]any) result {
	t.Helper()
	return c.do("PUT", "/api/settings", body, nil)
}

func configureLLM(t *testing.T, c *client, baseURL string) {
	t.Helper()
	mustStatus(t, putSettings(t, c, map[string]any{
		"llm_base_url": baseURL, "llm_model": "m1", "llm_api_key": secretKey,
	}), 200)
}

func TestLLMSettingsAPI(t *testing.T) {
	e := newEnv(t)
	c := e.loggedIn()

	var got settingsJSON
	r := c.get("/api/settings")
	r.json(&got)
	if got.AutoSummarize || got.LLMConfigured || got.HasAPIKey || got.LLMMaxInputChars != 16000 || got.SummaryLanguage != "简体中文" || got.DefaultPrompt == "" {
		t.Fatalf("默认值 = %+v", got)
	}

	// 部分更新：只改一个字段，其他保持。
	r = putSettings(t, c, map[string]any{"auto_summarize": true})
	mustStatus(t, r, 200)
	r.json(&got)
	if !got.AutoSummarize || got.SnapshotIntervalMinutes != 10080 {
		t.Fatalf("部分更新 = %+v", got)
	}

	r = putSettings(t, c, map[string]any{"llm_base_url": "https://llm.example/v1/", "llm_model": "m1", "llm_api_key": secretKey})
	mustStatus(t, r, 200)
	if bytes.Contains(r.body, []byte(secretKey)) {
		t.Fatalf("响应含完整 key: %s", r.body)
	}
	r.json(&got)
	if got.LLMBaseURL != "https://llm.example/v1" || !got.HasAPIKey || got.APIKeyLast4 != last4(secretKey) || !got.LLMConfigured || got.APIKeyFromEnv {
		t.Fatalf("配置后 = %+v", got)
	}
	if r = c.get("/api/settings"); bytes.Contains(r.body, []byte(secretKey)) {
		t.Fatalf("GET 含完整 key: %s", r.body)
	}

	// 非法值一个都不保存：间隔合法但 base URL 非法。
	r = putSettings(t, c, map[string]any{"snapshot_interval_minutes": 1440, "llm_base_url": "ftp://x"})
	mustStatus(t, r, 400)
	r = c.get("/api/settings")
	r.json(&got)
	if got.SnapshotIntervalMinutes != 10080 || got.LLMBaseURL != "https://llm.example/v1" {
		t.Fatalf("被拒绝的请求改了值: %+v", got)
	}
	for name, body := range map[string]map[string]any{
		"空 body":       {},
		"字符数过小":        {"llm_max_input_chars": 10},
		"字符数过大":        {"llm_max_input_chars": 999999},
		"提示词过长":        {"summary_prompt": strings.Repeat("字", 2001)},
		"语言过长":         {"summary_language": strings.Repeat("a", 51)},
		"模型过长":         {"llm_model": strings.Repeat("a", 201)},
		"base URL 带账号": {"llm_base_url": "https://u:p@x.example"},
	} {
		if r := putSettings(t, c, body); r.StatusCode != 400 {
			t.Errorf("%s: status = %d, body = %s", name, r.StatusCode, r.body)
		}
	}

	// 空字符串清除 key。
	r = putSettings(t, c, map[string]any{"llm_api_key": ""})
	mustStatus(t, r, 200)
	r.json(&got)
	if got.HasAPIKey || got.LLMConfigured {
		t.Fatalf("清除后 = %+v", got)
	}
	mustStatus(t, e.newClient().do("POST", "/api/settings/llm/test", nil, nil), 401)
}

func TestLLMKeyFromEnv(t *testing.T) {
	const envKey = "env-key-9999"
	e := newEnvWith(t, Deps{LLMAPIKey: envKey})
	c := e.loggedIn()
	r := c.get("/api/settings")
	var got settingsJSON
	r.json(&got)
	if !got.APIKeyFromEnv || !got.HasAPIKey || got.APIKeyLast4 != last4(envKey) || bytes.Contains(r.body, []byte(envKey)) {
		t.Fatalf("env key = %+v, %s", got, r.body)
	}
	r = putSettings(t, c, map[string]any{"llm_api_key": "other"})
	mustStatus(t, r, 400)
	if r.errCode() != "api_key_from_env" {
		t.Fatal(r.errCode())
	}
	mustStatus(t, putSettings(t, c, map[string]any{"llm_base_url": "https://x.example", "llm_model": "m"}), 200)
}

func fakeLLM(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s
}

func TestLLMTestEndpoint(t *testing.T) {
	var gotAuth string
	status := 200
	srv := fakeLLM(t, func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		if status != 200 {
			w.WriteHeader(status)
			fmt.Fprintf(w, `{"error":{"message":"bad key %s"}}`, secretKey)
			return
		}
		fmt.Fprint(w, `{"model":"m1","choices":[{"message":{"content":"ok"}}]}`)
	})
	e := newEnvWith(t, Deps{LLM: &llm.Client{HTTP: srv.Client()}})
	c := e.loggedIn()

	// 用未保存的表单值测试。
	r := c.postJSON("/api/settings/llm/test", map[string]any{"llm_base_url": srv.URL, "llm_model": "m1", "llm_api_key": secretKey})
	mustStatus(t, r, 200)
	var out struct {
		OK        bool   `json:"ok"`
		Model     string `json:"model"`
		LatencyMS int64  `json:"latency_ms"`
		Message   string `json:"message"`
	}
	r.json(&out)
	if !out.OK || out.Model != "m1" || gotAuth != "Bearer "+secretKey {
		t.Fatalf("out = %+v, auth = %q", out, gotAuth)
	}
	if got := c.get("/api/settings"); strings.Contains(string(got.body), srv.URL) {
		t.Error("测试连接不应保存表单值")
	}

	// 失败仍是 200，消息不含 key。
	status = 401
	r = c.postJSON("/api/settings/llm/test", map[string]any{"llm_base_url": srv.URL, "llm_model": "m1", "llm_api_key": secretKey})
	mustStatus(t, r, 200)
	out.OK = true
	r.json(&out)
	if out.OK || out.Message == "" || strings.Contains(out.Message, secretKey) || strings.Contains(string(r.body), secretKey) {
		t.Fatalf("失败响应 = %s", r.body)
	}

	// 缺省用已保存的值。
	status = 200
	configureLLM(t, c, srv.URL)
	r = c.do("POST", "/api/settings/llm/test", nil, nil)
	mustStatus(t, r, 200)
	r.json(&out)
	if !out.OK {
		t.Fatalf("已保存配置测试失败: %s", r.body)
	}

	// 未配置时报错而不是 panic。
	e2 := newEnvWith(t, Deps{LLM: &llm.Client{}})
	r = e2.loggedIn().do("POST", "/api/settings/llm/test", nil, nil)
	mustStatus(t, r, 200)
	r.json(&out)
	if out.OK || out.Message == "" {
		t.Fatalf("未配置 = %s", r.body)
	}
}

func TestSummaryAPI(t *testing.T) {
	e := newEnv(t)
	c := e.loggedIn()
	ctx := t.Context()
	b := c.createBookmark(map[string]any{"url": "https://s.example/", "snapshot_now": false})
	other := c.createBookmark(map[string]any{"url": "https://o.example/", "snapshot_now": false})
	path := fmt.Sprintf("/api/bookmarks/%d/summaries", b.ID)

	mustStatus(t, e.newClient().postJSON(path, nil), 401)
	mustStatus(t, c.postJSON("/api/bookmarks/9999/summaries", nil), 404)
	r := c.postJSON(path, nil)
	mustStatus(t, r, 409)
	if r.errCode() != "llm_not_configured" {
		t.Fatal(r.errCode())
	}

	configureLLM(t, c, "https://llm.example/v1")
	r = c.postJSON(path, nil)
	mustStatus(t, r, 409)
	if r.errCode() != "no_snapshot" {
		t.Fatal(r.errCode())
	}

	sn, err := e.store.InsertSnapshot(ctx, store.NewSnapshot{BookmarkID: b.ID, Dir: "snapshots/1/a", Text: "t", FinalURL: b.URL})
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := e.store.InsertSnapshot(ctx, store.NewSnapshot{BookmarkID: other.ID, Dir: "snapshots/2/a", Text: "t", FinalURL: other.URL})
	if err != nil {
		t.Fatal(err)
	}
	mustStatus(t, c.postJSON(path, map[string]any{"snapshot_id": foreign.ID}), 404)
	mustStatus(t, c.postJSON(path, map[string]any{"snapshot_id": 9999}), 404)
	mustStatus(t, c.postJSON(path, map[string]any{"snapshot_id": foreign.ID, "x": 1}), 400)

	r = c.postJSON(path, nil)
	mustStatus(t, r, 202)
	var j store.Job
	r.json(&j)
	if j.Kind != store.JobKindSummarize || j.SnapshotID == nil || *j.SnapshotID != sn.ID || j.Trigger != store.TriggerManual {
		t.Fatalf("job = %+v", j)
	}
	// 重复触发返回同一个任务。
	var j2 store.Job
	r = c.postJSON(path, map[string]any{"snapshot_id": sn.ID})
	mustStatus(t, r, 202)
	r.json(&j2)
	if j2.ID != j.ID {
		t.Fatalf("重复入队: %d vs %d", j2.ID, j.ID)
	}

	// 快照详情带 summary_job，书签详情带 latest_summary_job。
	var snap struct {
		Summaries  []store.Summary `json:"summaries"`
		SummaryJob *store.Job      `json:"summary_job"`
	}
	r = c.get(fmt.Sprintf("/api/snapshots/%d", sn.ID))
	mustStatus(t, r, 200)
	r.json(&snap)
	if snap.SummaryJob == nil || snap.SummaryJob.ID != j.ID || snap.Summaries == nil || len(snap.Summaries) != 0 {
		t.Fatalf("snapshot = %s", r.body)
	}

	// 写入摘要后：详情、快照、列表都能看到。
	started, err := e.store.ClaimJob(ctx, store.JobKindSummarize)
	if err != nil || started == nil {
		t.Fatalf("claim: %v %v", started, err)
	}
	long := strings.Repeat("摘", 200)
	saved, err := e.store.CompleteSummary(ctx, started.ID, store.NewSummary{SnapshotID: sn.ID, Model: "m1", Content: long, InputChars: 10})
	if err != nil || !saved {
		t.Fatal(saved, err)
	}
	r = c.get(fmt.Sprintf("/api/snapshots/%d", sn.ID))
	r.json(&snap)
	if len(snap.Summaries) != 1 || snap.Summaries[0].Content != long {
		t.Fatalf("snapshot = %s", r.body)
	}
	var detail struct {
		LatestSummary *store.LatestSummaryItem `json:"latest_summary"`
		SummaryJob    *store.Job               `json:"latest_summary_job"`
	}
	r = c.get(fmt.Sprintf("/api/bookmarks/%d", b.ID))
	r.json(&detail)
	if detail.LatestSummary == nil || detail.LatestSummary.SnapshotID != sn.ID || detail.SummaryJob == nil {
		t.Fatalf("detail = %s", r.body)
	}
	r = c.get("/api/bookmarks/" + fmt.Sprint(other.ID))
	if !bytes.Contains(r.body, []byte(`"latest_summary":null`)) {
		t.Errorf("没有摘要时应为 null: %s", r.body)
	}

	var list struct {
		Items []bookmarkJSON `json:"items"`
	}
	r = c.get("/api/bookmarks")
	r.json(&list)
	for _, it := range list.Items {
		if it.ActiveSummaryStatus != "" || it.ActiveJobStatus != "" {
			t.Errorf("摘要完成后不应有活跃任务: %+v", it)
		}
	}
	// 重新排队后，列表带 active_summary_status，快照任务字段不受影响。
	if _, err := e.store.EnqueueManual(ctx, store.JobKindSummarize, b.ID, &sn.ID); err != nil {
		t.Fatal(err)
	}
	r = c.get("/api/bookmarks")
	r.json(&list)
	for _, it := range list.Items {
		if it.ID == b.ID && (it.ActiveSummaryStatus != "queued" || it.ActiveSummaryRunAt == 0 || it.ActiveJobStatus != "") {
			t.Errorf("排队中的摘要任务 = %+v", it)
		}
	}
	r = c.get("/api/bookmarks")
	r.json(&list)
	snippets := map[int64]string{}
	for _, it := range list.Items {
		snippets[it.ID] = it.SummarySnippet
	}
	if want := strings.Repeat("摘", snippetChars) + "…"; snippets[b.ID] != want {
		t.Errorf("snippet = %q", snippets[b.ID])
	}
	if snippets[other.ID] != "" {
		t.Errorf("无摘要的书签不应有 snippet: %q", snippets[other.ID])
	}
}

func TestSummarySnippet(t *testing.T) {
	if got := summarySnippet("  第一行\n\n第二行  "); got != "第一行 第二行" {
		t.Errorf("got %q", got)
	}
	if got := summarySnippet(strings.Repeat("a", snippetChars)); len(got) != snippetChars {
		t.Errorf("恰好等于上限不应截断: %d", len(got))
	}
}

func TestCorruptLLMSettingsAreReportedNotFatal(t *testing.T) {
	e := newEnv(t)
	c := e.loggedIn()
	configureLLM(t, c, "https://llm.example/v1")
	_ = e.store.SetSetting(t.Context(), "llm_max_input_chars", "oops")
	_ = e.store.SetSetting(t.Context(), "auto_summarize", "maybe")

	var got settingsJSON
	r := c.get("/api/settings")
	mustStatus(t, r, 200)
	r.json(&got)
	if len(got.InvalidLLMSettings) != 2 || got.LLMMaxInputChars != 16000 || got.AutoSummarize || !got.LLMConfigured {
		t.Fatalf("settings = %s", r.body)
	}

	b := c.createBookmark(map[string]any{"url": "https://s.example/", "snapshot_now": false})
	if _, err := e.store.InsertSnapshot(t.Context(), store.NewSnapshot{BookmarkID: b.ID, Dir: "snapshots/1/a", Text: "t", FinalURL: b.URL}); err != nil {
		t.Fatal(err)
	}
	r = c.postJSON(fmt.Sprintf("/api/bookmarks/%d/summaries", b.ID), nil)
	mustStatus(t, r, 409)
	if r.errCode() != "llm_settings_invalid" {
		t.Fatal(r.errCode())
	}

	// 保存对应字段后警告消失。
	r = putSettings(t, c, map[string]any{"llm_max_input_chars": 16000, "auto_summarize": false})
	mustStatus(t, r, 200)
	got = settingsJSON{}
	r.json(&got)
	if len(got.InvalidLLMSettings) != 0 || bytes.Contains(r.body, []byte("invalid_llm_settings")) {
		t.Fatalf("覆盖后 = %s", r.body)
	}
}

func TestLLMTestEndpointInvalidBaseURLIs200(t *testing.T) {
	e := newEnvWith(t, Deps{LLM: &llm.Client{}})
	r := e.loggedIn().postJSON("/api/settings/llm/test", map[string]any{"llm_base_url": "ftp://x"})
	mustStatus(t, r, 200)
	var out struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
	}
	r.json(&out)
	if out.OK || out.Message == "" {
		t.Fatalf("body = %s", r.body)
	}
	mustStatus(t, e.loggedIn().postJSON("/api/settings/llm/test", map[string]any{"nope": 1}), 400)
}
