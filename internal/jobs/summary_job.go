package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"

	"github.com/rehtt/amber-bookmarks/internal/llm"
	"github.com/rehtt/amber-bookmarks/internal/store"
)

// LLMConfig 读取库里的摘要设置，并用环境变量的 key 覆盖库里保存的 key（环境变量优先）。
// 供摘要任务、手动触发和“测试连接”共用，这样“已配置”的判断只有一处。
func LLMConfig(ctx context.Context, st *store.Store, envKey string) (llm.Config, store.LLMSettings, error) {
	s, err := st.LLMSettings(ctx)
	if err != nil {
		return llm.Config{}, store.LLMSettings{}, err
	}
	key := s.APIKey
	if envKey != "" {
		key = envKey
	}
	return llm.Config{
		BaseURL: s.BaseURL, Model: s.Model, APIKey: key,
		MaxInputChars: s.MaxInputChars, Language: s.Language, Prompt: s.Prompt,
	}, s, nil
}

// AutoSummaryEnabled 报告新版本产生后是否要自动入队摘要：开关打开，且 LLM 已配置。
// 没有摘要 worker（Summarizer 为 nil）时也不入队，否则任务会一直留在队列里。
func (r *Runner) AutoSummaryEnabled(ctx context.Context) bool {
	if r.summarizer == nil {
		return false
	}
	cfg, s, err := LLMConfig(ctx, r.st, r.llmAPIKey)
	if err != nil {
		// 读取失败时不阻止抓取，只是这次不自动摘要。
		if ctx.Err() == nil {
			r.noteSummarySettingBroken(true, "读取摘要设置失败，自动摘要暂停，直到它被修复", "error", err)
		}
		return false
	}
	if len(s.Invalid) > 0 {
		// 设置损坏时不能悄悄按默认值工作：不自动摘要，等管理员在设置页修复。
		r.noteSummarySettingBroken(true, "摘要设置已损坏，自动摘要暂停，直到它被修复", "keys", s.Invalid)
		return false
	}
	r.noteSummarySettingBroken(false, "")
	return s.AutoSummarize && cfg.Configured()
}

// noteSummarySettingBroken 只在状态变化时记日志：每个新版本都会判断一次，设置一直损坏时不该刷屏。
func (r *Runner) noteSummarySettingBroken(broken bool, msg string, args ...any) {
	if r.summarySettingBroken.Swap(broken) == broken {
		return
	}
	if broken {
		slog.Error(msg, args...)
	} else {
		slog.Info("摘要设置已恢复，自动摘要继续")
	}
}

// safeRunSummarize 把执行过程中的 panic 转成不可重试的错误，一次异常不能带走整个服务。
func (r *Runner) safeRunSummarize(ctx context.Context, job *store.Job) (err error) {
	defer func() {
		if p := recover(); p != nil {
			slog.Error("摘要任务 panic", "job", job.ID, "bookmark", job.BookmarkID, "panic", p, "stack", string(debug.Stack()))
			err = &llm.Error{Msg: "生成摘要失败：内部错误", Err: fmt.Errorf("panic: %v", p)}
		}
	}()
	return r.runSummarize(ctx, job)
}

// runSummarize 读取版本正文，调用 LLM，把摘要和任务结果在一个事务里写入。
func (r *Runner) runSummarize(ctx context.Context, job *store.Job) error {
	if job.SnapshotID == nil {
		return &llm.Error{Msg: "摘要任务没有指定快照版本"}
	}
	sid := *job.SnapshotID
	sn, err := r.st.GetSnapshot(ctx, sid)
	if errors.Is(err, store.ErrNotFound) {
		return errBookmarkDeleted // 版本已被删除，任务行随外键级联删除，没有什么要写的
	}
	if err != nil {
		return err
	}
	text, err := r.st.SnapshotText(ctx, sid)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errBookmarkDeleted
		}
		return err
	}
	if strings.TrimSpace(text) == "" {
		// 纯图片页、空白的 SPA 等没有正文：只靠标题和 URL 模型只能编造，不调用 LLM，重试也不会变好。
		return &llm.Error{Msg: "页面没有提取到正文，无法生成摘要"}
	}
	bm, err := r.st.GetBookmark(ctx, job.BookmarkID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errBookmarkDeleted
		}
		return err
	}

	cfg, s, err := LLMConfig(ctx, r.st, r.llmAPIKey)
	if err != nil {
		return err
	}
	if len(s.Invalid) > 0 {
		// 设置损坏：重试也不会自己好，等管理员在设置页修复后手动重试。
		return &llm.Error{Msg: "摘要设置无效，请在设置页检查", Err: fmt.Errorf("损坏的设置项: %v", s.Invalid)}
	}
	title := sn.PageTitle
	if title == "" {
		title = bm.Title
	}
	res, err := r.summarizer.Summarize(ctx, cfg, llm.Input{Title: title, URL: sn.FinalURL, Text: text})
	if err != nil {
		return err
	}
	// 取消后不再落库：书签或版本可能已被删除。
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	saved, err := r.st.CompleteSummary(ctx, job.ID, store.NewSummary{
		SnapshotID: sid, Model: res.Model, Content: res.Content, InputChars: res.InputChars, Truncated: res.Truncated,
	})
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errBookmarkDeleted
		}
		return err
	}
	if !saved {
		// 任务行已经没了（版本或书签在生成期间被删除）：没有写入，也不是失败。
		slog.Info("摘要任务已不存在，丢弃结果", "job", job.ID, "snapshot", sid)
	}
	return nil
}
