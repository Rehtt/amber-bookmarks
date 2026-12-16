package snapshot

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"testing"

	"github.com/rehtt/amber-bookmarks/internal/netguard"
)

func TestLiveDownload(t *testing.T) {
	if os.Getenv("AMBER_LIVE_DOWNLOAD") != "1" {
		t.Skip("AMBER_LIVE_DOWNLOAD=1 enables downloading and launching the official stable shell")
	}
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte("<title>live capture</title>"))
	}))
	defer source.Close()
	policy, _ := netguard.NewPolicy(false, "127.0.0.1")
	proxy, err := netguard.NewProxy(policy)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	if raw := os.Getenv("HTTPS_PROXY"); raw != "" {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		proxy.SetUpstream(u)
	}
	dir := t.TempDir()
	b := NewBrowser("", "", policy, proxy)
	defer b.Close()
	b.ManageDownloads(t.Context(), dir, func(context.Context) (bool, error) { return true, nil })
	t.Setenv("PATH", t.TempDir())
	done := make(chan error, 1)
	go func() { done <- b.ensureBrowser(t.Context()) }()
	first, err := b.Capture(t.Context(), source.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if first.Title != "live capture" {
		t.Fatal(first.Title)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	status := b.Status(t.Context())
	if status.Source != "managed" || status.Total == 0 || status.Downloaded != status.Total {
		t.Fatal(status)
	}
	d, err := b.startDownload(false)
	if err != nil {
		t.Fatal(err)
	}
	<-d.done
	if !b.Status(t.Context()).Latest {
		t.Fatal(b.Status(t.Context()))
	}
	b.Close()
	proxy.SetUpstream(nil)
	next := NewBrowser("", "", policy, proxy)
	defer next.Close()
	next.ManageDownloads(t.Context(), dir, nil)
	result, err := next.Capture(t.Context(), source.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Title != "live capture" {
		t.Fatal(result.Title)
	}
}
