package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"bookmark/internal/snapshot"
	"bookmark/internal/store"
)

// runSnapshot stages the capture, then commits the bookmark, version and job together.
func (r *Runner) runSnapshot(ctx context.Context, job *store.Job) error {
	var cookies []snapshot.Cookie
	if job.Trigger == store.TriggerExtension {
		r.cookiesMu.Lock()
		entry, ok := r.cookies[job.ID]
		r.cookiesMu.Unlock()
		if !ok || entry.bookmarkID != job.BookmarkID {
			return &snapshot.Error{Msg: "登录状态（Cookie）已丢失，请在插件中重新抓取"}
		}
		cookies = entry.cookies
		// 书签 URL 可能在请求通过校验后被编辑。
		if err := snapshot.ValidateCookies(job.CaptureURL, cookies); err != nil {
			return &snapshot.Error{Msg: err.Error()}
		}
	}
	cap, err := r.capturer.Capture(ctx, job.CaptureURL, cookies)
	if err != nil {
		return err
	}

	// 转换和提取都是纯 CPU 工作，处理的是不可信输入。失败属于这一页本身的问题，重试没有意义。
	archive, err := snapshot.ParseMHTML(cap.MHTML)
	if err != nil {
		return &snapshot.Error{Msg: "无法解析页面存档：" + err.Error(), Err: err}
	}
	page, err := snapshot.Convert(archive, cap.FinalURL)
	if err != nil {
		return &snapshot.Error{Msg: "无法生成页面存档", Err: err}
	}
	text := snapshot.ExtractText(cap.OuterHTML, cap.InnerText, cap.FinalURL)
	hash := snapshot.ContentHash(text, page)

	// 取消后不再落盘：书签可能已被删除，落盘会重建它的目录。
	if err := context.Cause(ctx); err != nil {
		return err
	}

	if _, err := r.st.GetBookmark(ctx, job.BookmarkID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return errBookmarkDeleted
		}
		return err
	}
	staged, err := r.files.Stage(job.BookmarkID, snapshot.NewID(r.clock.Now()), snapshot.Content{
		HTML: page, MHTML: cap.MHTML, Screenshot: cap.Screenshot, Thumb: cap.Thumb,
	})
	if err != nil {
		return fmt.Errorf("写入快照文件: %w", err)
	}
	if err := staged.Commit(); err != nil {
		staged.Discard()
		return fmt.Errorf("提交快照目录: %w", err)
	}

	trigger := job.Trigger
	if trigger == "" {
		trigger = store.TriggerManual
	}
	created, err := r.st.CompleteSnapshot(ctx, job.ID, store.NewSnapshot{
		BookmarkID: job.BookmarkID, FinalURL: cap.FinalURL, HTTPStatus: cap.HTTPStatus,
		PageTitle: cap.Title, Description: cap.Description, ContentHash: hash,
		Dir: staged.Dir(), HTMLSize: int64(len(page)), HasMHTML: len(cap.MHTML) > 0,
		Text: text.Content, Trigger: trigger, DurationMS: cap.Duration.Milliseconds(),
		// 新版本产生的同一个事务里入队自动摘要。设置在事务之前读：它与事务之间的极小竞态最坏是
		// 多一次或漏一次自动摘要，版本和任务仍然同生同灭。
		EnqueueSummary: r.AutoSummaryEnabled(ctx),
	})
	if !created {
		// 入库失败（包括书签在这期间被删除）：删掉刚提交的目录，不留孤儿。
		if rmErr := r.files.Remove(staged.Dir()); rmErr != nil {
			slog.Error("清理未入库的快照目录失败", "dir", staged.Dir(), "error", rmErr)
		}
		if errors.Is(err, store.ErrNotFound) {
			return errBookmarkDeleted
		}
		return err
	}
	r.Wake() // 事务里可能入队了摘要任务
	return nil
}

func (r *Runner) cleanCaptureCookies(jobID int64) {
	r.cookiesMu.Lock()
	defer r.cookiesMu.Unlock()
	entry, ok := r.cookies[jobID]
	if !ok {
		return
	}
	// 完成或失败时，如果 URL 已改变，store 会把同一个任务重新排队。
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	job, err := r.st.GetJob(ctx, jobID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		delete(r.cookies, jobID)
	case err != nil:
		slog.Error("检查快照任务状态失败", "job", jobID, "error", err)
	case job.BookmarkID != entry.bookmarkID || job.Status == store.JobDone || job.Status == store.JobFailed:
		delete(r.cookies, jobID)
	}
}
