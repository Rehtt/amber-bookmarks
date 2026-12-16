package snapshot

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rehtt/amber-bookmarks/internal/netguard"
)

func TestDownloadSharesProxyFailure(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	connected := make(chan string, 2)
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connected <- r.Host
		<-release
		w.WriteHeader(502)
	}))
	defer upstream.Close()
	policy, _ := netguard.NewPolicy(true, "")
	proxy, err := netguard.NewProxy(policy)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	u, _ := url.Parse(upstream.URL)
	proxy.SetUpstream(u)
	b := NewBrowser("", "", policy, proxy)
	defer b.Close()
	b.ManageDownloads(t.Context(), t.TempDir(), func(context.Context) (bool, error) { return true, nil })
	d, err := b.startDownload(false)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case host := <-connected:
		if host != "googlechromelabs.github.io:443" {
			t.Error(host)
		}
	case <-time.After(3 * time.Second):
		t.Error("proxy not used")
	}
	shared, err := b.startDownload(true)
	if err != nil || shared != d || !b.Status(t.Context()).Downloading {
		t.Error("automatic download did not join manual download")
	}
	close(release)
	<-d.done
	if d.err == nil || !Retryable(d.err) || b.Status(t.Context()).Error == "" {
		t.Fatal(d.err)
	}
}

func TestKernelInstallSwitch(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	write := func(path string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("invalid executable"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(dir, "chromium"))
	policy, _ := netguard.NewPolicy(false, "")
	proxy, err := netguard.NewProxy(policy)
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()
	b := NewBrowser("", "", policy, proxy)
	defer b.Close()
	b.ManageDownloads(t.Context(), dir, nil)
	if _, source, _ := b.resolve(); source != "system" {
		t.Fatal(source)
	}
	root := b.kernels.dir
	old := shellPath(filepath.Join(root, "1.0.0.0"))
	write(old)
	if err := os.WriteFile(filepath.Join(root, "current"), []byte("1.0.0.0"), 0600); err != nil {
		t.Fatal(err)
	}
	tmp := filepath.Join(root, ".install-test")
	write(shellPath(filepath.Join(tmp, "unpacked")))
	if err := b.validateKernel(t.Context(), shellPath(filepath.Join(tmp, "unpacked"))); err == nil {
		t.Fatal("invalid shell passed startup check")
	}
	if s := b.Status(t.Context()); s.Path != old {
		t.Fatal(s)
	}
	b.usage.RLock()
	switched := make(chan error, 1)
	go func() { switched <- b.activate(t.Context(), tmp, "2.0.0.0") }()
	select {
	case <-switched:
		b.usage.RUnlock()
		t.Fatal("switched during capture")
	case <-time.After(30 * time.Millisecond):
	}
	if path, source, _ := b.resolve(); path != old || source != "managed" {
		t.Error(path, source)
	}
	b.usage.RUnlock()
	select {
	case err := <-switched:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("switch blocked")
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("old version not removed")
	}
	restarted := NewBrowser("", "", nil, nil)
	defer restarted.Close()
	restarted.ManageDownloads(t.Context(), dir, nil)
	if s := restarted.Status(t.Context()); s.Version != "2.0.0.0" || s.Source != "managed" {
		t.Fatal(s)
	}
	if _, err := os.Stat(tmp); !os.IsNotExist(err) {
		t.Fatal("staging directory not removed")
	}
}

func TestRejectDamagedKernel(t *testing.T) {
	for _, tc := range []struct {
		size int64
		hash string
	}{{4, ""}, {3, ""}, {3, "md5=invalid"}} {
		resp := &http.Response{Body: io.NopCloser(strings.NewReader("abc")), ContentLength: tc.size, Header: make(http.Header)}
		resp.Header.Set("X-Goog-Hash", tc.hash)
		var m kernelManager
		if err := m.saveArchive(resp, filepath.Join(t.TempDir(), "shell.zip")); err == nil {
			t.Fatal(tc)
		}
	}
	for _, name := range []string{"../escape", "corrupt"} {
		var data bytes.Buffer
		z := zip.NewWriter(&data)
		f, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = f.Write([]byte("payload")); err != nil {
			t.Fatal(err)
		}
		if err = z.Close(); err != nil {
			t.Fatal(err)
		}
		if name == "corrupt" {
			data.Bytes()[bytes.Index(data.Bytes(), []byte("payload"))] ^= 1
		}
		dir := t.TempDir()
		path := filepath.Join(dir, "shell.zip")
		if err = os.WriteFile(path, data.Bytes(), 0600); err != nil {
			t.Fatal(err)
		}
		if err = extractArchive(t.Context(), path, filepath.Join(dir, "out")); err == nil {
			t.Fatal(name)
		}
		if _, err = os.Stat(filepath.Join(dir, "escape")); !os.IsNotExist(err) {
			t.Fatal("path escaped")
		}
	}
}
