// Package config 解析启动参数和环境变量，优先级为 flag > 环境变量 > 默认值。
package config

import (
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode"
)

const (
	DefaultListen  = "127.0.0.1:8080"
	DefaultDataDir = "./data"
)

// Config 是 serve 的进程级配置。
type Config struct {
	ChromePath          string
	SnapshotConcurrency int
	AllowedHosts        string
	AllowPrivateNetwork bool
	UserAgent           string
	Listen              string
	DataDir             string
	TrustProxy          bool   // 为真时认 X-Forwarded-Proto 来判断是否 HTTPS
	CookieSecure        string // auto / true / false
	Dev                 bool   // 开发模式：最小快照间隔放宽到 1 分钟，调度每 10 秒检查一次
	// LLMAPIKey 来自环境变量 BOOKMARK_LLM_API_KEY，优先于设置页保存的 key。
	// 只提供环境变量，不提供命令行参数：命令行参数会出现在 ps 和 /proc/*/cmdline 里。
	LLMAPIKey string
}

// String 和 GoString 遮住 API key，避免 Config 被 %v、%+v、%#v 打印进日志时泄露。
func (c Config) String() string   { return c.redacted().format("%v") }
func (c Config) GoString() string { return c.redacted().format("%#v") }

func (c Config) redacted() Config {
	if c.LLMAPIKey != "" {
		c.LLMAPIKey = "[已隐藏]"
	}
	return c
}

// format 用不带方法的类型打印，避免 String 递归调用自己。
func (c Config) format(verb string) string {
	type plain Config
	return fmt.Sprintf(verb, plain(c))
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

	fs.StringVar(&c.ChromePath, "chrome-path", "", "抓取浏览器的可执行文件路径")
	fs.IntVar(&c.SnapshotConcurrency, "snapshot-concurrency", 2, "并发快照任务数")
	fs.StringVar(&c.UserAgent, "user-agent", "", "抓取浏览器的 User-Agent")
	fs.StringVar(&c.AllowedHosts, "allowed-hosts", getenv("BOOKMARK_ALLOWED_HOSTS"), "允许抓取的主机名或 CIDR，以逗号分隔")
	fs.BoolVar(&c.Dev, "dev", false, "开发模式：最小快照间隔放宽到 1 分钟，调度每 10 秒检查一次。不要在生产环境使用")
	fs.BoolVar(&c.AllowPrivateNetwork, "allow-private-network", false, "允许抓取私有网络（环境变量 BOOKMARK_ALLOW_PRIVATE_NETWORK）")
	if err := parse(fs, args, output); err != nil {
		return Config{}, err
	}
	// 命令行优先：只有没传 flag 时才看环境变量，非法的环境变量因此不会挡住显式覆盖。
	privateSet := false
	fs.Visit(func(f *flag.Flag) { privateSet = privateSet || f.Name == "allow-private-network" })
	c.LLMAPIKey = strings.TrimSpace(getenv("BOOKMARK_LLM_API_KEY"))
	if strings.ContainsFunc(c.LLMAPIKey, unicode.IsControl) {
		// 不在错误信息里带上 key 本身。
		err := fmt.Errorf("BOOKMARK_LLM_API_KEY 不能包含控制字符（换行、制表符等）")
		reportError(fs, output, err)
		return Config{}, err
	}
	if v := getenv("BOOKMARK_ALLOW_PRIVATE_NETWORK"); !privateSet && v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			err = fmt.Errorf("BOOKMARK_ALLOW_PRIVATE_NETWORK: %w", err)
			reportError(fs, output, err)
			return Config{}, err
		}
		c.AllowPrivateNetwork = b
	}
	if c.SnapshotConcurrency < 1 {
		err := fmt.Errorf("--snapshot-concurrency 必须为正整数")
		reportError(fs, output, err)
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
