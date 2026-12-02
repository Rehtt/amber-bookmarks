// 命令 bookmark 是网络书签服务的入口。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"bookmark/internal/config"
	"bookmark/internal/httpapi"
	"bookmark/web"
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
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		if err != nil {
			// 用法和具体错误已由 flag 写到 stderr。
			os.Exit(2)
		}
		if err := serve(cfg); err != nil {
			slog.Error("服务退出", "error", err)
			os.Exit(1)
		}
	case "version":
		fmt.Println(version)
	default:
		fmt.Fprintf(os.Stderr, "未知子命令 %q，可用: serve, version\n", cmd)
		os.Exit(2)
	}
}

func serve(cfg config.Config) error {
	// 先监听再打印启动日志，端口被占用时不会出现“服务启动”后紧跟报错。
	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}

	srv := &http.Server{
		Handler:           httpapi.New(httpapi.Deps{}, web.FS()),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(ln)
	}()
	slog.Info("服务启动", "listen", ln.Addr().String(), "version", version)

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
