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

// Config 是进程级配置。
type Config struct {
	Listen  string
	DataDir string
}

// Parse 解析 serve 子命令的参数。getenv 通常是 os.Getenv，测试时可以替换。
// 用法说明和参数错误写入 output。传 -h 时返回 flag.ErrHelp。
func Parse(args []string, getenv func(string) string, output io.Writer) (Config, error) {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(output)

	var c Config
	fs.StringVar(&c.Listen, "listen", envOr(getenv, "BOOKMARK_LISTEN", DefaultListen), "监听地址")
	fs.StringVar(&c.DataDir, "data-dir", envOr(getenv, "BOOKMARK_DATA_DIR", DefaultDataDir), "数据目录")

	if err := fs.Parse(args); err != nil {
		return Config{}, err
	}
	if fs.NArg() > 0 {
		err := fmt.Errorf("多余的参数: %q", fs.Args())
		// 与 flag 包自己报错时的行为一致：先写错误，再写用法。
		fmt.Fprintln(output, err)
		fs.Usage()
		return Config{}, err
	}
	return c, nil
}

func envOr(getenv func(string) string, key, def string) string {
	if v := getenv(key); v != "" {
		return v
	}
	return def
}
