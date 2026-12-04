package jobs

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/rehtt/amber-bookmarks/internal/snapshot"
	"github.com/rehtt/amber-bookmarks/internal/store"
)

func TestSnapshotLoginStateSurvivesURLChangeAndRetry(t *testing.T) {
	e := newEnv(t, page("stale"), fail(true, "retry"), func() (*snapshot.Capture, error) {
		capture, err := page("authenticated")()
		capture.HTTPStatus = 203
		return capture, err
	})
	e.cap.started = make(chan struct{}, 1)
	e.cap.block = make(chan struct{})
	e.start()
	b := e.bookmark("https://a.example/old")
	expires := time.Now().Add(time.Hour).Unix()
	login := snapshot.LoginState{
		Cookies: []snapshot.Cookie{{Name: "session", Value: "value", Domain: "a.example", Path: "/", Secure: true,
			HTTPOnly: true, HostOnly: true, SameSite: "strict", Expires: &expires}},
		Storage:   &snapshot.PageStorage{Origin: "https://a.example", Session: map[string]string{"key": "value"}},
		UserAgent: "Snapshot-Test",
	}
	job, err := e.r.EnqueueExtension(t.Context(), b.ID, login)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-e.cap.started:
	case <-time.After(5 * time.Second):
		t.Fatal("抓取未开始")
	}
	newURL := "https://a.example/new"
	if _, err := e.st.UpdateBookmark(t.Context(), b.ID, store.BookmarkUpdate{URL: &newURL}); err != nil {
		t.Fatal(err)
	}
	close(e.cap.block)
	got := e.waitJob(job.ID, store.JobQueued)
	// 旧 URL 抓取结束后也会短暂进入 queued，等新 URL 首次失败才进入退避。
	deadline := time.Now().Add(5 * time.Second)
	for got.LastError == nil && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
		got = e.waitJob(job.ID, store.JobQueued)
	}
	if got.Attempts != 1 || got.LastError == nil || *got.LastError != "retry" {
		t.Fatalf("重排后应重新计数并进入退避: %+v", got)
	}
	e.clk.Advance(time.Minute)
	e.r.Wake()
	e.waitJob(job.ID, store.JobDone)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := e.r.Stop(ctx); err != nil {
		t.Fatal(err)
	}

	if want := []string{b.URL, newURL, newURL}; !slices.Equal(e.cap.urls, want) {
		t.Fatalf("抓取 URL = %v, 期望 %v", e.cap.urls, want)
	}
	for _, got := range e.cap.loginStates {
		if !reflect.DeepEqual(got, &login) {
			t.Fatal("抓取未收到原任务的登录状态")
		}
	}
	if len(e.r.loginStates) != 0 {
		t.Fatal("完成的任务仍保留登录状态")
	}
	versions, err := e.st.ListSnapshots(t.Context(), b.ID)
	if err != nil || len(versions) != 1 || versions[0].Trigger != store.TriggerExtension || versions[0].HTTPStatus != 203 {
		t.Fatalf("versions = %+v, err = %v", versions, err)
	}
}

func TestSnapshotLoginStateLostOnRecovery(t *testing.T) {
	for _, state := range []string{"queued in backoff", "running at last attempt"} {
		t.Run(state, func(t *testing.T) {
			e := newEnv(t, page("should not capture"))
			b := e.bookmark("https://a.example/")
			job, err := e.st.EnqueueExtension(t.Context(), b.ID)
			if err != nil {
				t.Fatal(err)
			}
			for attempt := 1; ; attempt++ {
				if _, err := e.st.ClaimJob(t.Context(), store.JobKindSnapshot); err != nil {
					t.Fatal(err)
				}
				if state == "running at last attempt" && attempt == job.MaxAttempts {
					break
				}
				runAt := e.clk.Now()
				if state == "queued in backoff" {
					runAt = runAt.Add(time.Hour)
				}
				if err := e.st.RetryJobAt(t.Context(), job.ID, runAt.Unix(), "retry"); err != nil {
					t.Fatal(err)
				}
				if state == "queued in backoff" {
					break
				}
			}
			e.start()
			got := e.waitJob(job.ID, store.JobFailed)
			const msg = "登录状态已丢失，请在插件中重新抓取"
			if got.LastError == nil || *got.LastError != msg || e.cap.callCount() != 0 {
				t.Fatalf("登录状态丢失应直接失败: %+v", got)
			}
			retried, err := e.st.RetryJob(t.Context(), job.ID)
			if err != nil || retried.Trigger != store.TriggerManual || retried.ID == job.ID {
				t.Fatalf("任务页重试应入队普通任务: %+v, %v", retried, err)
			}
		})
	}
}

func TestSnapshotLoginStateValidatedAgainstCurrentURL(t *testing.T) {
	e := newEnv(t, page("should not capture"))
	b := e.bookmark("https://a.example/")
	login := snapshot.LoginState{
		Storage: &snapshot.PageStorage{Origin: "https://a.example", Local: map[string]string{"key": "value"}},
	}
	job, err := e.r.EnqueueExtension(t.Context(), b.ID, login)
	if err != nil {
		t.Fatal(err)
	}
	newURL := "https://b.example/"
	if _, err := e.st.UpdateBookmark(t.Context(), b.ID, store.BookmarkUpdate{URL: &newURL}); err != nil {
		t.Fatal(err)
	}
	e.start()
	got := e.waitJob(job.ID, store.JobFailed)
	if got.LastError == nil || *got.LastError != "页面存储的 origin 与书签 URL 不匹配" || e.cap.callCount() != 0 {
		t.Fatalf("编辑为跨站 URL 后应拒绝抓取: %+v", got)
	}
}

func TestSnapshotLoginStateClearedAfterFinalFailure(t *testing.T) {
	e := newEnv(t, fail(false, "failed"))
	b := e.bookmark("https://a.example/")
	e.start()
	job, err := e.r.EnqueueExtension(t.Context(), b.ID, snapshot.LoginState{UserAgent: "Snapshot-Test"})
	if err != nil {
		t.Fatal(err)
	}
	e.waitJob(job.ID, store.JobFailed)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := e.r.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if len(e.r.loginStates) != 0 {
		t.Fatal("最终失败的任务仍保留登录状态")
	}
}

func TestSnapshotLoginStateCleanupKeepsNewJob(t *testing.T) {
	e := newEnv(t)
	b := e.bookmark("https://a.example/")
	old, err := e.r.EnqueueExtension(t.Context(), b.ID, snapshot.LoginState{UserAgent: "Old-UA"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.ClaimJob(t.Context(), store.JobKindSnapshot); err != nil {
		t.Fatal(err)
	}
	if err := e.st.FinishJob(t.Context(), old.ID, store.ResultUnchanged); err != nil {
		t.Fatal(err)
	}
	login := snapshot.LoginState{UserAgent: "New-UA"}
	fresh, err := e.r.EnqueueExtension(t.Context(), b.ID, login)
	if err != nil {
		t.Fatal(err)
	}
	e.r.cleanCaptureLoginState(old.ID)
	if _, ok := e.r.loginStates[old.ID]; ok || e.r.loginStates[fresh.ID].state.UserAgent != login.UserAgent {
		t.Fatal("旧任务的清理应保留新任务的登录状态")
	}

	if err := e.r.DeleteBookmark(t.Context(), b.ID); err != nil {
		t.Fatal(err)
	}
	if len(e.r.loginStates) != 0 {
		t.Fatal("书签删除后仍保留登录状态")
	}
}
