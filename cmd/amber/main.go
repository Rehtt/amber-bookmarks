// 命令 amber 是 Amber 服务的入口。
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/rehtt/amber-bookmarks/internal/auth"
	"github.com/rehtt/amber-bookmarks/internal/config"
	"github.com/rehtt/amber-bookmarks/internal/httpapi"
	"github.com/rehtt/amber-bookmarks/internal/jobs"
	"github.com/rehtt/amber-bookmarks/internal/llm"
	"github.com/rehtt/amber-bookmarks/internal/netguard"
	"github.com/rehtt/amber-bookmarks/internal/snapshot"
	"github.com/rehtt/amber-bookmarks/internal/store"
	"github.com/rehtt/amber-bookmarks/web"
)

// version 由构建时的 -ldflags "-X main.version=..." 注入。
var version = "dev"

func main() {
	args := os.Args[1:]
	cmd := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}

	switch cmd {
	case "serve":
		cfg, err := config.Parse(args, os.Getenv, os.Stderr)
		exitOnParseError(err)
		if err := serve(cfg); err != nil {
			slog.Error("服务退出", "error", err)
			os.Exit(1)
		}
	case "passwd":
		cfg, err := config.ParsePasswd(args, os.Getenv, os.Stderr)
		exitOnParseError(err)
		if err := passwd(cfg, os.Stdin, os.Stdout, os.Stderr); err != nil {
			fmt.Fprintln(os.Stderr, "错误:", err)
			os.Exit(1)
		}
	case "version":
		fmt.Println(version)
	default:
		fmt.Fprintf(os.Stderr, "未知子命令 %q，可用: serve, passwd, version\n", cmd)
		os.Exit(2)
	}
}

// exitOnParseError 在参数解析失败时退出。-h 正常退出，其他错误退出码 2。
// 用法和具体错误已由 flag 写到 stderr。
func exitOnParseError(err error) {
	switch {
	case err == nil:
	case errors.Is(err, flag.ErrHelp):
		os.Exit(0)
	default:
		os.Exit(2)
	}
}

// Keep the lock file in place so every process locks the same inode.
func lockDataDir(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "serve.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err := tryLock(f); err != nil {
		f.Close()
		return nil, fmt.Errorf("无法独占数据目录 %q（可能已被其他服务占用）: %w", dir, err)
	}
	return f, nil
}

func serve(cfg config.Config) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	lock, err := lockDataDir(cfg.DataDir)
	if err != nil {
		return err
	}
	defer lock.Close()

	st, err := store.Open(cfg.DataDir)
	if err != nil {
		return err
	}
	defer st.Close()

	authSvc, err := auth.New(ctx, st, auth.Options{CookieSecure: cfg.CookieSecure, TrustProxy: cfg.TrustProxy})
	if err != nil {
		return err
	}

	// 先监听再打印启动日志，端口被占用时不会出现“服务启动”后紧跟报错。
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}

	defer ln.Close()
	policy, err := netguard.NewPolicy(cfg.AllowPrivateNetwork, cfg.AllowedHosts)
	if err != nil {
		return err
	}
	proxy, err := netguard.NewProxy(policy)
	if err != nil {
		return err
	}
	defer proxy.Close()
	capturer := snapshot.NewBrowser(cfg.ChromePath, cfg.UserAgent, policy, proxy)
	capturer.ManageDownloads(ctx, cfg.DataDir, st.BrowserAutoDownload)
	defer capturer.Close()
	files, err := snapshot.NewFiles(cfg.DataDir)
	if err != nil {
		return err
	}
	llmClient := &llm.Client{}
	applyProxy := func(u *url.URL) {
		proxy.SetUpstream(u)
		llmClient.SetProxy(u)
	}
	upstream, redacted, err := st.ProxySetting(ctx)
	if err != nil {
		return fmt.Errorf("读取出站代理设置: %w", err)
	}
	if upstream != nil {
		applyProxy(upstream)
		slog.Info("已加载出站代理", "proxy", redacted)
	}
	runnerOpts := jobs.Options{
		Store: st, Files: files, Capturer: capturer, Concurrency: cfg.SnapshotConcurrency,
		Summarizer: llmClient, LLMAPIKey: cfg.LLMAPIKey,
	}
	minInterval := int64(jobs.DefaultMinIntervalMinutes)
	if cfg.Dev {
		slog.Warn("开发模式：最小快照间隔为 1 分钟，调度每 10 秒检查一次，不要用于生产环境")
		runnerOpts.Schedule = 10 * time.Second
		runnerOpts.MinIntervalMinutes = 1
		minInterval = 1
	}
	runner := jobs.New(runnerOpts)
	if err = runner.Start(ctx); err != nil {
		return err
	}
	defer runner.Stop(context.Background())

	srv := &http.Server{
		Handler: httpapi.New(httpapi.Deps{
			Store: st, Auth: authSvc, Browser: capturer, Runner: runner, Files: files, MinIntervalMinutes: minInterval,
			LLM: llmClient, LLMAPIKey: cfg.LLMAPIKey, ApplyProxy: applyProxy,
		}, web.FS()),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go authSvc.RunCleanup(ctx, time.Hour)

	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(ln)
	}()
	slog.Info("服务启动", "listen", ln.Addr().String(), "version", version, "data_dir", cfg.DataDir)
	if tok := authSvc.SetupToken(); tok != "" {
		// 一次性 token 只在内存里，重启后会重新生成。凭它在 /setup 页设置用户名和密码。
		slog.Warn("尚未设置管理员账号，请访问 /setup 并输入 setup token", "setup_token", tok)
	}

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	slog.Info("正在关闭服务")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	slog.Info("服务已关闭")
	return nil
}

// passwd 重置管理员密码，让所有会话和插件令牌失效。库里还没有管理员时同时要求输入用户名，等同于完成首次设置。
// 标准输入是终端时无回显读取并要求输入两次，否则每行读一个值，便于脚本使用。
func passwd(cfg config.PasswdConfig, in *os.File, out, errOut io.Writer) error {
	st, err := store.Open(cfg.DataDir)
	if err != nil {
		return err
	}
	defer st.Close()
	ctx := context.Background()

	creds, found, err := st.AdminCredentials(ctx)
	if err != nil {
		return err
	}

	r := &lineReader{in: in, out: out, br: bufio.NewReader(in)}
	username := creds.Username
	if !found {
		fmt.Fprintln(errOut, "尚未设置管理员账号，将创建新账号。")
		if username, err = r.line("用户名: "); err != nil {
			return err
		}
		if err := auth.ValidateUsername(username); err != nil {
			return err
		}
	}

	password, err := r.secret("新密码: ")
	if err != nil {
		return err
	}
	if r.interactive() {
		again, err := r.secret("再输入一次: ")
		if err != nil {
			return err
		}
		if again != password {
			return errors.New("两次输入的密码不一致")
		}
	}
	if err := auth.ValidatePassword(password); err != nil {
		return err
	}

	hash, err := auth.HashPassword(password)
	if err != nil {
		return err
	}
	if err := st.SetAdminCredentials(ctx, username, hash, ""); err != nil {
		return err
	}
	fmt.Fprintf(errOut, "已更新用户 %q 的密码，所有会话已失效，插件令牌已吊销。\n", username)
	return nil
}

type lineReader struct {
	in  *os.File
	out io.Writer
	br  *bufio.Reader
}

func (r *lineReader) interactive() bool { return term.IsTerminal(int(r.in.Fd())) }

// line 读一行，去掉行尾换行。
func (r *lineReader) line(prompt string) (string, error) {
	if r.interactive() {
		fmt.Fprint(r.out, prompt)
	}
	s, err := r.br.ReadString('\n')
	if err != nil && (!errors.Is(err, io.EOF) || s == "") {
		return "", fmt.Errorf("读取输入: %w", err)
	}
	return strings.TrimRight(s, "\r\n"), nil
}

// secret 在终端上无回显读取，否则等同于 line。
func (r *lineReader) secret(prompt string) (string, error) {
	if !r.interactive() {
		return r.line(prompt)
	}
	fmt.Fprint(r.out, prompt)
	b, err := term.ReadPassword(int(r.in.Fd()))
	fmt.Fprintln(r.out)
	if err != nil {
		return "", fmt.Errorf("读取密码: %w", err)
	}
	return string(b), nil
}
