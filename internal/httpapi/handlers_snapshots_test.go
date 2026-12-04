package httpapi

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"bookmark/internal/snapshot"
	"bookmark/internal/store"
)

type captureRequest struct {
	Cookies []snapshot.Cookie `json:"cookies"`
}

func TestCaptureCookieValidation(t *testing.T) {
	e := newEnv(t)
	c := e.loggedIn()
	b := c.createBookmark(map[string]any{"url": "https://app.example.com/", "snapshot_now": false})
	path := fmt.Sprintf("/api/bookmarks/%d/snapshots", b.ID)
	valid := snapshot.Cookie{Name: "session", Value: "private-cookie", Domain: ".example.com", Path: "/"}
	tooMany := make([]snapshot.Cookie, 301)
	for i := range tooMany {
		tooMany[i] = valid
	}
	oversized, semicolon, control, wrongDomain, invalidSameSite := valid, valid, valid, valid, valid
	oversized.Value += strings.Repeat("你", 1365)
	semicolon.Value += ";"
	control.Name += "\r"
	wrongDomain.Domain = ".ample.com"
	invalidSameSite.SameSite = "no_restriction"
	for _, tc := range []struct {
		name   string
		body   any
		status int
		code   string
	}{
		{"too many", captureRequest{tooMany}, 400, "invalid_request"},
		{"too large", captureRequest{[]snapshot.Cookie{oversized}}, 400, "invalid_request"},
		{"semicolon", captureRequest{[]snapshot.Cookie{semicolon}}, 400, "invalid_request"},
		{"control character", captureRequest{[]snapshot.Cookie{control}}, 400, "invalid_request"},
		{"domain mismatch", captureRequest{[]snapshot.Cookie{wrongDomain}}, 400, "invalid_request"},
		{"invalid same_site", captureRequest{[]snapshot.Cookie{invalidSameSite}}, 400, "invalid_request"},
		{"invalid expires", `{"cookies":[{"name":"session","value":"private-cookie","domain":"app.example.com","expires":1.5}]}`, 400, "invalid_json"},
		{"body too large", `{"cookies":[{"value":"private-cookie` + strings.Repeat("x", 8<<20) + `"}]}`, 413, "request_too_large"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := c.postJSON(path, tc.body)
			mustStatus(t, resp, tc.status)
			if code := resp.errCode(); code != tc.code {
				t.Fatalf("错误码 = %q，期望 %q", code, tc.code)
			}
			if strings.Contains(string(resp.body), valid.Value) {
				t.Fatal("响应包含 Cookie 值")
			}
		})
	}
	for _, body := range []any{nil, struct{}{}, captureRequest{[]snapshot.Cookie{}}} {
		resp := c.postJSON(path, body)
		mustStatus(t, resp, 202)
		var job store.Job
		resp.json(&job)
		if job.Trigger != store.TriggerManual {
			t.Fatalf("trigger = %q", job.Trigger)
		}
	}
}

func TestCaptureWithCookiesUpgradesQueuedJob(t *testing.T) {
	e := newEnv(t)
	c := e.loggedIn()
	b := c.createBookmark(map[string]any{"url": "https://app.example.com/", "snapshot_now": true})
	queued, err := e.store.ClaimJob(t.Context(), store.JobKindSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.store.RetryJobAt(t.Context(), queued.ID, e.clock.Now().Add(time.Hour).Unix(), "retry"); err != nil {
		t.Fatal(err)
	}

	resp := c.postJSON("/api/tokens", map[string]string{"name": "Cookie 抓取"})
	mustStatus(t, resp, 201)
	var token struct{ Token string }
	resp.json(&token)
	path := fmt.Sprintf("/api/bookmarks/%d/snapshots", b.ID)
	plugin := e.newClient()
	body := captureRequest{[]snapshot.Cookie{
		{Name: "session", Value: "private-cookie", Domain: ".example.com", Path: "/", Secure: true, HTTPOnly: true, SameSite: "lax"},
	}}
	resp = plugin.do("POST", path, body, map[string]string{"Authorization": "Bearer " + token.Token})
	mustStatus(t, resp, 202)
	var job store.Job
	resp.json(&job)
	if job.Trigger != store.TriggerExtension || job.ID != queued.ID || job.RunAt != e.clock.Now().Unix() {
		t.Fatalf("应复用排队任务并立即执行: %+v", job)
	}
	if strings.Contains(string(resp.body), body.Cookies[0].Value) {
		t.Fatal("响应包含 Cookie 值")
	}
}

type captureFunc func(context.Context, string, []snapshot.Cookie) (*snapshot.Capture, error)

func (f captureFunc) Capture(ctx context.Context, rawURL string, cookies []snapshot.Cookie) (*snapshot.Capture, error) {
	return f(ctx, rawURL, cookies)
}

func TestCaptureWithCookiesConflictsWithRunningJob(t *testing.T) {
	received := make(chan []snapshot.Cookie, 1)
	release := make(chan struct{})
	e := newEnvWithCapturer(t, Deps{}, captureFunc(func(ctx context.Context, _ string, cookies []snapshot.Cookie) (*snapshot.Capture, error) {
		received <- cookies
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil, &snapshot.Error{Msg: "重试", Retryable: true}
	}))
	c := e.loggedIn()
	b := c.createBookmark(map[string]any{"url": "https://app.example.com/", "snapshot_now": false})
	path := fmt.Sprintf("/api/bookmarks/%d/snapshots", b.ID)
	original := captureRequest{[]snapshot.Cookie{{Name: "session", Value: "original-cookie", Domain: "app.example.com", Path: "/", HostOnly: true}}}
	replacement := captureRequest{[]snapshot.Cookie{{Name: "session", Value: "replacement-cookie", Domain: "app.example.com", Path: "/", HostOnly: true}}}
	if err := e.runner.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := e.runner.Stop(ctx); err != nil {
			t.Error(err)
		}
	})
	resp := c.postJSON(path, original)
	mustStatus(t, resp, 202)
	var job store.Job
	resp.json(&job)
	if job.Trigger != store.TriggerExtension {
		t.Fatalf("trigger = %q", job.Trigger)
	}
	waitForCookies := func() {
		t.Helper()
		select {
		case got := <-received:
			if !slices.Equal(got, original.Cookies) {
				t.Fatal("抓取未收到原任务的 Cookie")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("抓取未开始")
		}
	}
	waitForCookies()
	resp = c.postJSON(path, replacement)
	mustStatus(t, resp, 409)
	if resp.errCode() != "capture_running" || strings.Contains(string(resp.body), replacement.Cookies[0].Value) {
		t.Fatal("应返回 capture_running，且不包含 Cookie 值")
	}
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		current, err := e.store.GetJob(t.Context(), job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if current.Status == store.JobQueued {
			e.clock.Advance(time.Minute)
			e.runner.Wake()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("任务未进入退避重试")
		}
		time.Sleep(5 * time.Millisecond)
	}
	waitForCookies()
}
