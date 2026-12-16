package snapshot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

var platform = map[string]string{
	"linux/amd64": "linux64", "linux/arm64": "linux-arm64",
	"darwin/amd64": "mac-x64", "darwin/arm64": "mac-arm64", "windows/amd64": "win64",
}[runtime.GOOS+"/"+runtime.GOARCH]

var chromeVersion = regexp.MustCompile(`^[0-9]+(\.[0-9]+){3}$`)

type BrowserStatus struct {
	Source         string `json:"source"`
	Path           string `json:"path"`
	Version        string `json:"version"`
	DetectionError string `json:"detection_error,omitempty"`
	Downloading    bool   `json:"downloading"`
	Downloaded     int64  `json:"downloaded"`
	Total          int64  `json:"total"`
	Error          string `json:"error,omitempty"`
	Latest         bool   `json:"latest"`
}

type download struct {
	done chan struct{}
	err  error
}

type kernelManager struct {
	dir     string
	auto    func(context.Context) (bool, error)
	ctx     context.Context
	cancel  context.CancelFunc
	mu      sync.Mutex
	running *download
	status  BrowserStatus
}

// ManageDownloads 在开始接收任务之前调用，下载生命周期独立于发起请求。
func (b *Browser) ManageDownloads(parent context.Context, dataDir string, auto func(context.Context) (bool, error)) {
	m := &b.kernels
	m.ctx, m.cancel = context.WithCancel(parent)
	m.auto = auto
	m.dir = filepath.Join(dataDir, "browser", platform)
	if platform == "" {
		return
	}
	entries, _ := os.ReadDir(m.dir)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".install-") {
			os.RemoveAll(filepath.Join(m.dir, entry.Name()))
		}
	}
}

func (m *kernelManager) shutdown() {
	if m.cancel == nil {
		return
	}
	m.cancel()
	m.mu.Lock()
	d := m.running
	m.mu.Unlock()
	if d != nil {
		<-d.done
	}
}

func shellPath(dir string) string {
	name := "chrome-headless-shell"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(dir, "chrome-headless-shell-"+platform, name)
}

func (m *kernelManager) current() string {
	if m.dir == "" || platform == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(m.dir, "current"))
	if err != nil || !chromeVersion.Match(data) {
		return ""
	}
	return string(data)
}

func (b *Browser) Explicit() bool { return b.path != "" }

func (b *Browser) resolve() (path, source string, err error) {
	if b.Explicit() {
		path, err = browserPath(b.path)
		return path, "explicit", err
	}
	if v := b.kernels.current(); v != "" {
		path, err = exec.LookPath(shellPath(filepath.Join(b.kernels.dir, v)))
		if err == nil {
			return path, "managed", nil
		}
	}
	path, err = browserPath("")
	if err != nil {
		return "", "missing", err
	}
	return path, "system", nil
}

func (b *Browser) Status(ctx context.Context) BrowserStatus {
	m := &b.kernels
	m.mu.Lock()
	s := m.status
	m.mu.Unlock()
	path, source, err := b.resolve()
	s.Path, s.Source = path, source
	if err != nil {
		if b.Explicit() {
			s.Path = b.path
			s.DetectionError = "指定路径不可用：" + err.Error()
		}
		return s
	}
	if source == "managed" {
		s.Version = m.current()
		return s
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version")
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		s.DetectionError = "无法读取浏览器版本：" + err.Error()
	} else {
		s.Version = strings.TrimSpace(string(out))
	}
	return s
}

func (b *Browser) ensureBrowser(ctx context.Context) error {
	m := &b.kernels
	if b.Explicit() || m.auto == nil {
		return nil
	}
	if _, _, err := b.resolve(); err == nil {
		return nil
	}
	enabled, err := m.auto(ctx)
	if err != nil || !enabled {
		return err
	}
	d, err := b.startDownload(true)
	if err != nil || d == nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-d.done:
		return d.err
	}
}

func (b *Browser) Download() error {
	_, err := b.startDownload(false)
	return err
}

func (b *Browser) startDownload(auto bool) (*download, error) {
	m := &b.kernels
	m.mu.Lock()
	defer m.mu.Unlock()
	if b.Explicit() {
		return nil, errors.New("浏览器由 --chrome-path 管理")
	}
	if platform == "" || m.ctx == nil {
		return nil, &Error{Msg: "当前平台不支持下载浏览器内核"}
	}
	if err := m.ctx.Err(); err != nil {
		return nil, err
	}
	if m.running != nil {
		return m.running, nil
	}
	if auto {
		if _, _, err := b.resolve(); err == nil {
			return nil, nil
		}
	}
	d := &download{done: make(chan struct{})}
	m.running = d
	m.status = BrowserStatus{Downloading: true}
	go func() {
		ctx, cancel := context.WithTimeout(m.ctx, 10*time.Minute)
		defer cancel()
		latest, err := b.install(ctx)
		if err != nil {
			if _, classified := err.(*Error); !classified {
				err = &Error{Msg: fmt.Sprintf("安装浏览器内核失败：%v", err), Retryable: errors.Is(err, context.DeadlineExceeded)}
			}
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		m.status.Downloading = false
		m.status.Latest = latest
		if err != nil {
			m.status.Error = UserMessage(err)
		}
		m.running = nil
		d.err = err
		close(d.done)
	}()
	return d, nil
}

// 在临时目录用实际抓取的沙箱、代理和 CDP 管道验证启动。
func (b *Browser) validateKernel(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	probe := NewBrowser(path, "", b.policy, b.proxy)
	defer probe.Close()
	_, err := probe.acquire(ctx)
	if err != nil {
		return fmt.Errorf("内核无法启动，请检查系统动态库、非 root 用户及沙箱支持：%w", err)
	}
	return nil
}

func (b *Browser) activate(ctx context.Context, tmp, version string) error {
	m := &b.kernels
	marker := filepath.Join(tmp, "current")
	if err := os.WriteFile(marker, []byte(version), 0600); err != nil {
		return err
	}
	// 等所有使用旧进程的抓取退出，同时阻止新任务拿到旧进程。
	b.usage.Lock()
	defer b.usage.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	old := m.current()
	dest := filepath.Join(m.dir, version)
	if old == version {
		if _, err := exec.LookPath(shellPath(dest)); err == nil {
			return nil
		}
	}
	if err := os.RemoveAll(dest); err != nil {
		return err
	}
	if err := os.Rename(filepath.Join(tmp, "unpacked"), dest); err != nil {
		return err
	}
	if err := os.Rename(marker, filepath.Join(m.dir, "current")); err != nil {
		os.RemoveAll(dest)
		return err
	}
	b.mu.Lock()
	b.closeLocked()
	b.mu.Unlock()
	if old != "" && old != version {
		os.RemoveAll(filepath.Join(m.dir, old))
	}
	return nil
}
