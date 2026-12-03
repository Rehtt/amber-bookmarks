// Package config 解析启动参数和环境变量，优先级为 flag > 环境变量 > 默认值。
package config

import (
	"flag"
	"fmt"
	"io"
)

const (
	DefaultListen  = "127.0.0.1:8080"
	DefaultDataDir = "./data"
)

// Config 是 serve 的进程级配置。
type Config struct {
	Listen       string
	DataDir      string
	TrustProxy   bool   // 为真时认 X-Forwarded-Proto 来判断是否 HTTPS
	CookieSecure string // auto / true / false
}

// Parse 解析 serve 子命令的参数。getenv 通常是 os.Getenv，测试时可以替换。
// 用法说明和参数错误写入 output。传 -h 时返回 flag.ErrHelp。
func Parse(args []string, getenv func(string) string, output io.Writer) (Config, error) {
	fs := newFlagSet("serve", output)

	var c Config
	fs.StringVar(&c.Listen, "listen", envOr(getenv, "BOOKMARK_LISTEN", DefaultListen), "监听地址")
	dataDirFlag(fs, &c.DataDir, getenv)
	fs.BoolVar(&c.TrustProxy, "trust-proxy", false, "信任反向代理的 X-Forwarded-Proto，用于判断 cookie 是否加 Secure")
	fs.StringVar(&c.CookieSecure, "cookie-secure", "auto", "会话 cookie 是否加 Secure：auto、true 或 false")

	if err := parse(fs, args, output); err != nil {
		return Config{}, err
	}
	switch c.CookieSecure {
	case "auto", "true", "false":
	default:
		err := fmt.Errorf("--cookie-secure 的值无效: %q，可选 auto、true、false", c.CookieSecure)
		reportError(fs, output, err)
		return Config{}, err
	}
	return c, nil
}

// PasswdConfig 是 passwd 子命令的配置。
type PasswdConfig struct {
	DataDir string
}

// ParsePasswd 解析 passwd 子命令的参数，只有 --data-dir。
func ParsePasswd(args []string, getenv func(string) string, output io.Writer) (PasswdConfig, error) {
	fs := newFlagSet("passwd", output)
	var c PasswdConfig
	dataDirFlag(fs, &c.DataDir, getenv)
	if err := parse(fs, args, output); err != nil {
		return PasswdConfig{}, err
	}
	return c, nil
}

func newFlagSet(name string, output io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(output)
	return fs
}

func dataDirFlag(fs *flag.FlagSet, dst *string, getenv func(string) string) {
	fs.StringVar(dst, "data-dir", envOr(getenv, "BOOKMARK_DATA_DIR", DefaultDataDir), "数据目录")
}

// parse 解析并拒绝多余的位置参数。
func parse(fs *flag.FlagSet, args []string, output io.Writer) error {
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		err := fmt.Errorf("多余的参数: %q", fs.Args())
		reportError(fs, output, err)
		return err
	}
	return nil
}

// reportError 与 flag 包自己报错时的行为一致：先写错误，再写用法。
func reportError(fs *flag.FlagSet, output io.Writer, err error) {
	fmt.Fprintln(output, err)
	fs.Usage()
}

func envOr(getenv func(string) string, key, def string) string {
	if v := getenv(key); v != "" {
		return v
	}
	return def
}
