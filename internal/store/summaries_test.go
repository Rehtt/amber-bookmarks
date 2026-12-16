package store

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

func boolPtr(v bool) *bool    { return &v }
func strPtr(v string) *string { return &v }
func intPtrV(v int) *int      { return &v }

func TestLLMSettingsDefaultsAndPartialUpdate(t *testing.T) {
	s, _ := newClockStore(t)
	got, err := s.LLMSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := LLMSettings{MaxInputChars: DefaultLLMMaxInputChars, Language: DefaultSummaryLanguage}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("默认值 = %+v，想要 %+v", got, want)
	}

	if err = s.SetLLMSettings(ctx, LLMSettingsUpdate{
		AutoSummarize: boolPtr(true), BaseURL: strPtr(" https://api.example.com/v1/ "), Model: strPtr(" m1 "),
		APIKey: strPtr(" sk-abc "), MaxInputChars: intPtrV(5000), Language: strPtr("English"), Prompt: strPtr(" 三个词 "),
	}); err != nil {
		t.Fatal(err)
	}
	got, _ = s.LLMSettings(ctx)
	want = LLMSettings{AutoSummarize: true, BaseURL: "https://api.example.com/v1", Model: "m1", APIKey: "sk-abc",
		MaxInputChars: 5000, Language: "English", Prompt: "三个词"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("保存后 = %+v，想要 %+v", got, want)
	}

	// 部分更新：只改模型，其他不变。
	if err = s.SetLLMSettings(ctx, LLMSettingsUpdate{Model: strPtr("m2")}); err != nil {
		t.Fatal(err)
	}
	got, _ = s.LLMSettings(ctx)
	want.Model = "m2"
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("部分更新后 = %+v，想要 %+v", got, want)
	}

	// 空串清除 key 和提示词，语言空串恢复默认。
	if err = s.SetLLMSettings(ctx, LLMSettingsUpdate{APIKey: strPtr(""), Prompt: strPtr(""), Language: strPtr("")}); err != nil {
		t.Fatal(err)
	}
	got, _ = s.LLMSettings(ctx)
	if got.APIKey != "" || got.Prompt != "" || got.Language != DefaultSummaryLanguage {
		t.Fatalf("清除后 = %+v", got)
	}
}

func TestLLMSettingsValidationWritesNothing(t *testing.T) {
	s, _ := newClockStore(t)
	bad := []struct {
		name string
		u    LLMSettingsUpdate
	}{
		{"URL 不是 http", LLMSettingsUpdate{BaseURL: strPtr("ftp://x.example/")}},
		{"URL 没有主机", LLMSettingsUpdate{BaseURL: strPtr("https:///v1")}},
		{"URL 带用户信息", LLMSettingsUpdate{BaseURL: strPtr("https://u:p@x.example/v1")}},
		{"URL 带查询串", LLMSettingsUpdate{BaseURL: strPtr("https://x.example/v1?k=1")}},
		{"URL 带片段", LLMSettingsUpdate{BaseURL: strPtr("https://x.example/v1#a")}},
		{"URL 不是 URL", LLMSettingsUpdate{BaseURL: strPtr("not a url")}},
		{"模型太长", LLMSettingsUpdate{Model: strPtr(strings.Repeat("m", 201))}},
		{"key 含换行", LLMSettingsUpdate{APIKey: strPtr("a\nb")}},
		{"字符数太小", LLMSettingsUpdate{MaxInputChars: intPtrV(999)}},
		{"字符数太大", LLMSettingsUpdate{MaxInputChars: intPtrV(200001)}},
		{"语言太长", LLMSettingsUpdate{Language: strPtr(strings.Repeat("语", 51))}},
		{"提示词太长", LLMSettingsUpdate{Prompt: strPtr(strings.Repeat("词", 2001))}},
	}
	for _, tt := range bad {
		t.Run(tt.name, func(t *testing.T) {
			var ve *ValidationError
			if err := s.SetLLMSettings(ctx, tt.u); !errors.As(err, &ve) {
				t.Fatalf("应返回 *ValidationError: %v", err)
			}
		})
	}
	// 一个不合法就一个都不写：合法的模型不应被保存。
	err := s.SetLLMSettings(ctx, LLMSettingsUpdate{Model: strPtr("good"), MaxInputChars: intPtrV(1)})
	if err == nil {
		t.Fatal("应该失败")
	}
	if got, _ := s.LLMSettings(ctx); got.Model != "" {
		t.Errorf("校验失败时不应写入任何字段: %+v", got)
	}
	if ok := (LLMSettingsUpdate{}).Empty(); !ok {
		t.Error("空更新应报告 Empty")
	}
}

func TestLLMSettingsCorruptValuesFallBackToDefaults(t *testing.T) {
	s, _ := newClockStore(t)
	_ = s.SetSetting(ctx, keyAutoSummarize, "maybe")
	_ = s.SetSetting(ctx, keyLLMMaxInputChars, "oops")
	_ = s.SetSetting(ctx, keyLLMModel, "m1")
	got, err := s.LLMSettings(ctx)
	if err != nil {
		t.Fatalf("损坏的值不应让读取失败: %v", err)
	}
	if got.AutoSummarize || got.MaxInputChars != DefaultLLMMaxInputChars || got.Model != "m1" {
		t.Errorf("应使用默认值并保留其他项: %+v", got)
	}
	if !reflect.DeepEqual(got.Invalid, []string{keyAutoSummarize, keyLLMMaxInputChars}) {
		t.Errorf("Invalid = %v", got.Invalid)
	}
	// 保存对应字段即可覆盖。
	if err = s.SetLLMSettings(ctx, LLMSettingsUpdate{AutoSummarize: boolPtr(true), MaxInputChars: intPtrV(2000)}); err != nil {
		t.Fatal(err)
	}
	if got, _ = s.LLMSettings(ctx); len(got.Invalid) != 0 || !got.AutoSummarize || got.MaxInputChars != 2000 {
		t.Errorf("覆盖后 = %+v", got)
	}
}

func TestSetSettingsWritesIntervalAndLLMInOneTransaction(t *testing.T) {
	s, _ := newClockStore(t)
	iv := int64(1440)
	if _, err := s.SetSettings(ctx, &iv, LLMSettingsUpdate{Model: strPtr("m1")}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if v, _, _ := s.SnapshotIntervalSetting(ctx); v != 1440 {
		t.Errorf("间隔 = %d", v)
	}
	// LLM 字段不合法时间隔也不写。
	iv2 := int64(60)
	var ve *ValidationError
	if _, err := s.SetSettings(ctx, &iv2, LLMSettingsUpdate{BaseURL: strPtr("ftp://x")}, nil, nil); !errors.As(err, &ve) {
		t.Fatalf("err = %v", err)
	}
	if v, _, _ := s.SnapshotIntervalSetting(ctx); v != 1440 {
		t.Errorf("被拒绝的请求改了间隔: %d", v)
	}
}

func TestSetSettingsProxyURL(t *testing.T) {
	s, _ := newClockStore(t)
	const want = "socks5h://alice:proxy-secret@proxy.example:1080"
	interval := int64(1440)
	upstream, err := s.SetSettings(ctx, &interval, LLMSettingsUpdate{Model: strPtr("m1")}, strPtr("  SOCKS5H://alice:proxy-secret@proxy.example:1080  "), nil)
	if err != nil || upstream == nil || upstream.String() != want {
		t.Fatalf("保存代理 = %v, %v", upstream, err)
	}
	if got, _, err := s.GetSetting(ctx, keyProxyURL); err != nil || got != want {
		t.Fatalf("库里的代理 = %q, %v", got, err)
	}

	changedInterval := int64(60)
	_, err = s.SetSettings(ctx, &changedInterval, LLMSettingsUpdate{Model: strPtr("m2")}, strPtr("http://alice:proxy-secret@proxy.example:bad"), nil)
	var validation *ValidationError
	if !errors.As(err, &validation) || strings.Contains(validation.Msg, "proxy-secret") {
		t.Fatalf("应返回脱敏的 ValidationError，实际 %v", err)
	}
	if got, err := s.SnapshotIntervalMinutes(ctx); err != nil || got != interval {
		t.Errorf("校验失败后的间隔 = %d, %v", got, err)
	}
	if got, err := s.LLMSettings(ctx); err != nil || got.Model != "m1" {
		t.Errorf("校验失败后的模型 = %q, %v", got.Model, err)
	}
	if got, _, err := s.GetSetting(ctx, keyProxyURL); err != nil || got != want {
		t.Errorf("校验失败后的代理 = %q, %v", got, err)
	}

	if upstream, err := s.SetSettings(ctx, nil, LLMSettingsUpdate{}, strPtr(""), nil); err != nil || upstream != nil {
		t.Fatalf("清除代理 = %v, %v", upstream, err)
	}
	if got, _, err := s.GetSetting(ctx, keyProxyURL); err != nil || got != "" {
		t.Fatalf("清除后库里的代理 = %q, %v", got, err)
	}
}

func TestLLMSettingsRejectsControlCharactersInKey(t *testing.T) {
	s, _ := newClockStore(t)
	for _, key := range []string{"sk-a\tb", "sk-a\x00b", "sk-a\nb", "sk-a\rb"} {
		var ve *ValidationError
		if err := s.SetLLMSettings(ctx, LLMSettingsUpdate{APIKey: strPtr(key)}); !errors.As(err, &ve) {
			t.Errorf("%q 应返回 ValidationError，实际 %v", key, err)
		}
	}
	if got, _ := s.LLMSettings(ctx); got.APIKey != "" {
		t.Errorf("被拒绝的 key 不应写入: %q", got.APIKey)
	}
	if err := s.SetLLMSettings(ctx, LLMSettingsUpdate{APIKey: strPtr(" sk-ok ")}); err != nil {
		t.Fatal(err)
	}
}

func TestNormalizeBaseURL(t *testing.T) {
	for in, want := range map[string]string{
		"":                            "",
		"  ":                          "",
		"https://api.openai.com/v1":   "https://api.openai.com/v1",
		"https://api.openai.com/v1/":  "https://api.openai.com/v1",
		"http://localhost:11434/v1//": "http://localhost:11434/v1",
		"HTTPS://Example.com/Path":    "https://Example.com/Path", // scheme 转小写，主机名大小写不影响解析，不改
	} {
		got, err := NormalizeBaseURL(in)
		if err != nil || got != want {
			t.Errorf("NormalizeBaseURL(%q) = %q, %v，想要 %q", in, got, err, want)
		}
	}
}

// 新建一个 summarize 任务并领取，返回任务。
func claimSummarize(t *testing.T, s *Store, b *Bookmark, snapshotID int64) *Job {
	t.Helper()
	if _, err := s.EnqueueManual(ctx, JobKindSummarize, b.ID, &snapshotID); err != nil {
		t.Fatal(err)
	}
	j, err := s.ClaimJob(ctx, JobKindSummarize)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func TestCompleteSummary(t *testing.T) {
	s, clk := newClockStore(t)
	b := newBookmark(t, s, "https://a.example/")
	sn, err := s.InsertSnapshot(ctx, newSnap(b.ID, "h1", "snapshots/1/h1"))
	if err != nil {
		t.Fatal(err)
	}

	// 同一版本可以有多条摘要，新的在前。
	for i, text := range []string{"第一条", "第二条"} {
		clk.Advance(time.Minute)
		j := claimSummarize(t, s, b, sn.ID)
		saved, err := s.CompleteSummary(ctx, j.ID, NewSummary{SnapshotID: sn.ID, Model: "m", Content: text, InputChars: 10 + i, Truncated: i == 1})
		if err != nil || !saved {
			t.Fatalf("CompleteSummary = %v, %v", saved, err)
		}
		done, _ := s.GetJob(ctx, j.ID)
		if done.Status != JobDone || done.Result == nil || *done.Result != ResultCreated {
			t.Errorf("任务应为 done/created: %+v", done)
		}
	}
	list, err := s.ListSummaries(ctx, sn.ID)
	if err != nil || len(list) != 2 || list[0].Content != "第二条" || !list[0].Truncated || list[0].InputChars != 11 || list[1].Content != "第一条" {
		t.Fatalf("ListSummaries = %+v, %v", list, err)
	}
	if empty, err := s.ListSummaries(ctx, 9999); err != nil || empty == nil || len(empty) != 0 {
		t.Errorf("没有摘要时应返回非 nil 的空切片: %v, %v", empty, err)
	}
	// 摘要不改书签的 last_error，也不当作抓取。
	if bm, _ := s.GetBookmark(ctx, b.ID); bm.LastError != nil {
		t.Errorf("last_error = %v", *bm.LastError)
	}
}

func TestCompleteSummaryWritesNothingWhenJobOrSnapshotIsGone(t *testing.T) {
	s, _ := newClockStore(t)
	b := newBookmark(t, s, "https://a.example/")
	sn, _ := s.InsertSnapshot(ctx, newSnap(b.ID, "h1", "snapshots/1/h1"))
	j := claimSummarize(t, s, b, sn.ID)

	// 生成期间快照被删除：任务行被外键级联删除，不能留下孤立摘要。
	if _, err := s.DeleteSnapshot(ctx, sn.ID); err != nil {
		t.Fatal(err)
	}
	saved, err := s.CompleteSummary(ctx, j.ID, NewSummary{SnapshotID: sn.ID, Model: "m", Content: "x"})
	if err != nil || saved {
		t.Fatalf("快照已删除应返回 saved=false, nil: %v, %v", saved, err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM summaries`).Scan(&n); err != nil || n != 0 {
		t.Errorf("不应留下摘要: %d, %v", n, err)
	}

	// 已经不是 running（重复提交）也不写。
	sn2, _ := s.InsertSnapshot(ctx, newSnap(b.ID, "h2", "snapshots/1/h2"))
	j2 := claimSummarize(t, s, b, sn2.ID)
	if saved, err = s.CompleteSummary(ctx, j2.ID, NewSummary{SnapshotID: sn2.ID, Model: "m", Content: "一次"}); err != nil || !saved {
		t.Fatal(saved, err)
	}
	if saved, err = s.CompleteSummary(ctx, j2.ID, NewSummary{SnapshotID: sn2.ID, Model: "m", Content: "重复"}); err != nil || saved {
		t.Fatalf("重复提交应返回 saved=false: %v, %v", saved, err)
	}
	if list, _ := s.ListSummaries(ctx, sn2.ID); len(list) != 1 {
		t.Errorf("重复提交不应多一条: %+v", list)
	}
}

func TestCompleteSummaryRejectsWrongKindOrSnapshot(t *testing.T) {
	s, _ := newClockStore(t)
	a := newBookmark(t, s, "https://a.example/")
	other := newBookmark(t, s, "https://b.example/")
	snA, _ := s.InsertSnapshot(ctx, newSnap(a.ID, "h1", "snapshots/1/h1"))
	snOther, _ := s.InsertSnapshot(ctx, newSnap(other.ID, "h2", "snapshots/2/h2"))

	// 任务是 a 的 snapA，却提交 other 的快照。
	j := claimSummarize(t, s, a, snA.ID)
	if _, err := s.CompleteSummary(ctx, j.ID, NewSummary{SnapshotID: snOther.ID, Model: "m", Content: "x"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("快照与任务不符: %v", err)
	}

	// snapshot 任务不能当 summarize 完成。
	_, _ = s.EnqueueAuto(ctx, JobKindSnapshot, other.ID, nil, TriggerAuto)
	sj, _ := s.ClaimJob(ctx, JobKindSnapshot)
	if _, err := s.CompleteSummary(ctx, sj.ID, NewSummary{SnapshotID: snOther.ID, Model: "m", Content: "x"}); !errors.Is(err, ErrNotFound) {
		t.Errorf("snapshot 任务: %v", err)
	}
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM summaries`).Scan(&n)
	if n != 0 {
		t.Errorf("不应写入摘要: %d", n)
	}
}

func TestLatestSummaryPicksNewestSnapshotWithSummary(t *testing.T) {
	s, clk := newClockStore(t)
	b := newBookmark(t, s, "https://a.example/")
	none := newBookmark(t, s, "https://none.example/")
	clk.Advance(time.Hour)
	old, _ := s.InsertSnapshot(ctx, newSnap(b.ID, "h1", "snapshots/1/h1"))
	clk.Advance(time.Hour)
	mid, _ := s.InsertSnapshot(ctx, newSnap(b.ID, "h2", "snapshots/1/h2"))
	clk.Advance(time.Hour)
	_, _ = s.InsertSnapshot(ctx, newSnap(b.ID, "h3", "snapshots/1/h3")) // 最新版本，没有摘要

	add := func(sn *Snapshot, text string) {
		t.Helper()
		clk.Advance(time.Minute)
		j := claimSummarize(t, s, b, sn.ID)
		if saved, err := s.CompleteSummary(ctx, j.ID, NewSummary{SnapshotID: sn.ID, Model: "m", Content: text}); err != nil || !saved {
			t.Fatal(saved, err)
		}
	}
	add(mid, "mid-1")
	add(old, "old-1") // 摘要生成得更晚，但版本更旧
	add(mid, "mid-2")

	got, err := s.LatestSummary(ctx, b.ID)
	if err != nil || got.Content != "mid-2" || got.SnapshotID != mid.ID || got.SnapshotCapturedAt != mid.CapturedAt {
		t.Fatalf("LatestSummary = %+v, %v，想要 mid 版本的 mid-2", got, err)
	}
	if _, err = s.LatestSummary(ctx, none.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("没有摘要: %v", err)
	}

	m, err := s.LatestSummaryContents(ctx, []int64{b.ID, none.ID, 9999})
	if err != nil || len(m) != 1 || m[b.ID] != "mid-2" {
		t.Errorf("LatestSummaryContents = %v, %v", m, err)
	}
	if m, err = s.LatestSummaryContents(ctx, nil); err != nil || len(m) != 0 {
		t.Errorf("空输入: %v, %v", m, err)
	}

	// 删除书签时摘要随外键级联删除。
	if err = s.DeleteBookmark(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM summaries`).Scan(&n)
	if n != 0 {
		t.Errorf("删除书签后摘要应被级联删除: %d", n)
	}
}

func TestCompleteSnapshotEnqueuesSummaryOnlyForNewVersion(t *testing.T) {
	s, clk := newClockStore(t)
	b := newBookmark(t, s, "https://a.example/")

	capture := func(hash string, enqueue bool) {
		t.Helper()
		clk.Advance(time.Minute)
		if _, err := s.EnqueueManual(ctx, JobKindSnapshot, b.ID, nil); err != nil {
			t.Fatal(err)
		}
		j, err := s.ClaimJob(ctx, JobKindSnapshot)
		if err != nil {
			t.Fatal(err)
		}
		in := newSnap(b.ID, hash, "snapshots/1/"+hash)
		in.EnqueueSummary = enqueue
		if _, err = s.CompleteSnapshot(ctx, j.ID, in); err != nil {
			t.Fatal(err)
		}
	}
	summaryJobs := func() []JobListItem {
		t.Helper()
		all, _ := s.ListJobs(ctx, JobFilter{})
		var out []JobListItem
		for _, j := range all {
			if j.Kind == JobKindSummarize {
				out = append(out, j)
			}
		}
		return out
	}

	capture("h1", false) // 新版本但没开自动摘要
	if got := summaryJobs(); len(got) != 0 {
		t.Fatalf("EnqueueSummary=false 不应入队: %+v", got)
	}
	capture("h2", true) // 新版本且要求入队
	got := summaryJobs()
	if len(got) != 1 || got[0].Status != JobQueued || got[0].Trigger != TriggerAuto || got[0].SnapshotID == nil {
		t.Fatalf("新版本应入队一个自动摘要任务: %+v", got)
	}
	latest, _ := s.LatestSnapshot(ctx, b.ID)
	if *got[0].SnapshotID != latest.ID {
		t.Errorf("任务应指向新版本 %d，实际 %d", latest.ID, *got[0].SnapshotID)
	}
	capture("h2", true) // 内容未变化：没有新版本，不入队
	if got = summaryJobs(); len(got) != 1 {
		t.Fatalf("内容未变化不应再入队: %+v", got)
	}
}

func TestLatestJobForSnapshot(t *testing.T) {
	s, clk := newClockStore(t)
	b := newBookmark(t, s, "https://a.example/")
	sn, _ := s.InsertSnapshot(ctx, newSnap(b.ID, "h1", "snapshots/1/h1"))
	if _, err := s.LatestJobForSnapshot(ctx, JobKindSummarize, sn.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("没有任务: %v", err)
	}
	j := claimSummarize(t, s, b, sn.ID)
	_ = s.FailJob(ctx, j.ID, "boom")
	clk.Advance(time.Second)
	n, _ := s.EnqueueManual(ctx, JobKindSummarize, b.ID, &sn.ID)
	got, err := s.LatestJobForSnapshot(ctx, JobKindSummarize, sn.ID)
	if err != nil || got.ID != n.ID {
		t.Fatalf("应返回最新的任务: %+v, %v", got, err)
	}
}

// 同一书签的多个版本各有一个摘要任务时，ActiveJobsOfKind 取运行中的，否则取最早计划的；不混入 snapshot 任务。
func TestActiveJobsOfKindPicksOnePerBookmark(t *testing.T) {
	s, clk := newClockStore(t)
	b := newBookmark(t, s, "https://a.example/")
	other := newBookmark(t, s, "https://b.example/")
	sn1, _ := s.InsertSnapshot(ctx, newSnap(b.ID, "h1", "snapshots/1/h1"))
	sn2, _ := s.InsertSnapshot(ctx, newSnap(b.ID, "h2", "snapshots/1/h2"))
	_, _ = s.EnqueueManual(ctx, JobKindSnapshot, other.ID, nil)

	_, _ = s.EnqueueManual(ctx, JobKindSummarize, b.ID, &sn1.ID)
	clk.Advance(time.Minute)
	_, _ = s.EnqueueManual(ctx, JobKindSummarize, b.ID, &sn2.ID)

	got, err := s.ActiveJobsOfKind(ctx, JobKindSummarize, []int64{b.ID, other.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[b.ID].Status != JobQueued {
		t.Fatalf("got = %+v", got)
	}
	first := got[b.ID].RunAt
	// 领取最早的那个：它是 running，应优先于另一个 queued。
	if _, err = s.ClaimJob(ctx, JobKindSummarize); err != nil {
		t.Fatal(err)
	}
	got, _ = s.ActiveJobsOfKind(ctx, JobKindSummarize, []int64{b.ID})
	if got[b.ID].Status != JobRunning || got[b.ID].RunAt != first {
		t.Fatalf("running 应优先: %+v (first=%d)", got, first)
	}
}
