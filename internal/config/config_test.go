package config

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"io"
	"strings"
	"testing"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestParse(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		env     map[string]string
		want    Config
		wantErr bool
	}{
		{"默认值", nil, nil, Config{Listen: DefaultListen, DataDir: DefaultDataDir, TrustProxy: false, CookieSecure: "auto", SnapshotConcurrency: 2}, false},
		{
			"环境变量覆盖默认值", nil,
			map[string]string{"BOOKMARK_LISTEN": "0.0.0.0:9000", "BOOKMARK_DATA_DIR": "/var/lib/bm"},
			Config{Listen: "0.0.0.0:9000", DataDir: "/var/lib/bm", TrustProxy: false, CookieSecure: "auto", SnapshotConcurrency: 2}, false,
		},
		{
			"flag 覆盖环境变量",
			[]string{"--listen", "127.0.0.1:1234", "--data-dir=/tmp/x"},
			map[string]string{"BOOKMARK_LISTEN": "0.0.0.0:9000", "BOOKMARK_DATA_DIR": "/var/lib/bm"},
			Config{Listen: "127.0.0.1:1234", DataDir: "/tmp/x", TrustProxy: false, CookieSecure: "auto", SnapshotConcurrency: 2}, false,
		},
		{
			"代理和 cookie 参数", []string{"--trust-proxy", "--cookie-secure=true"}, nil,
			Config{Listen: DefaultListen, DataDir: DefaultDataDir, TrustProxy: true, CookieSecure: "true", SnapshotConcurrency: 2}, false,
		},
		{
			"环境变量允许私有网络", nil, map[string]string{"BOOKMARK_ALLOW_PRIVATE_NETWORK": "true"},
			Config{Listen: DefaultListen, DataDir: DefaultDataDir, CookieSecure: "auto", SnapshotConcurrency: 2, AllowPrivateNetwork: true}, false,
		},
		{
			"flag 覆盖环境变量，即使环境变量不合法", []string{"--allow-private-network=false"}, map[string]string{"BOOKMARK_ALLOW_PRIVATE_NETWORK": "yes"},
			Config{Listen: DefaultListen, DataDir: DefaultDataDir, CookieSecure: "auto", SnapshotConcurrency: 2}, false,
		},
		{"环境变量不合法", nil, map[string]string{"BOOKMARK_ALLOW_PRIVATE_NETWORK": "yes"}, Config{}, true},
		{
			"开发模式", []string{"--dev"}, nil,
			Config{Listen: DefaultListen, DataDir: DefaultDataDir, CookieSecure: "auto", SnapshotConcurrency: 2, Dev: true}, false,
		},
		{"cookie-secure 取值无效", []string{"--cookie-secure=maybe"}, nil, Config{}, true},
		{"未知参数", []string{"--nope"}, nil, Config{}, true},
		{"多余的位置参数", []string{"extra"}, nil, Config{}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Parse(tt.args, env(tt.env), io.Discard)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr = %v", err, tt.wantErr)
			}
			if got != tt.want {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

// 参数错误必须写到 output，main 依赖这一点（它不再自己打印错误）。
func TestParseErrorsAreReported(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"未知参数", []string{"--nope"}, "nope"},
		{"多余的位置参数", []string{"extra"}, "多余的参数"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out bytes.Buffer
			if _, err := Parse(tt.args, env(nil), &out); err == nil {
				t.Fatal("期望返回错误")
			}
			for _, want := range []string{tt.want, "-listen"} {
				if !strings.Contains(out.String(), want) {
					t.Errorf("输出缺少 %q:\n%s", want, out.String())
				}
			}
		})
	}
}

func TestParseHelp(t *testing.T) {
	var out bytes.Buffer
	_, err := Parse([]string{"-h"}, env(nil), &out)
	if !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("err = %v, want flag.ErrHelp", err)
	}
	for _, want := range []string{"-listen", "-data-dir"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("用法说明缺少 %s:\n%s", want, out.String())
		}
	}
}

func TestParsePasswd(t *testing.T) {
	got, err := ParsePasswd(nil, env(nil), io.Discard)
	if err != nil || got.DataDir != DefaultDataDir {
		t.Errorf("默认值 = %+v, %v", got, err)
	}
	got, err = ParsePasswd(nil, env(map[string]string{"BOOKMARK_DATA_DIR": "/env"}), io.Discard)
	if err != nil || got.DataDir != "/env" {
		t.Errorf("环境变量 = %+v, %v", got, err)
	}
	got, err = ParsePasswd([]string{"--data-dir", "/flag"}, env(map[string]string{"BOOKMARK_DATA_DIR": "/env"}), io.Discard)
	if err != nil || got.DataDir != "/flag" {
		t.Errorf("flag 优先 = %+v, %v", got, err)
	}
	// passwd 不接受 serve 的参数。
	if _, err := ParsePasswd([]string{"--listen", "x"}, env(nil), io.Discard); err == nil {
		t.Error("passwd 不应接受 --listen")
	}
	var out bytes.Buffer
	if _, err := ParsePasswd([]string{"extra"}, env(nil), &out); err == nil || !strings.Contains(out.String(), "多余的参数") {
		t.Errorf("多余参数 err = %v, out = %q", err, out.String())
	}
}

func TestParseInvalidPrivateNetworkEnvNamesVariable(t *testing.T) {
	_, err := Parse(nil, env(map[string]string{"BOOKMARK_ALLOW_PRIVATE_NETWORK": "yes"}), io.Discard)
	if err == nil || !strings.Contains(err.Error(), "BOOKMARK_ALLOW_PRIVATE_NETWORK") {
		t.Fatalf("错误应包含变量名: %v", err)
	}
}

const testLLMKey = "sk-super-secret-1234567890"

func TestLLMAPIKeyFromEnvOnly(t *testing.T) {
	got, err := Parse(nil, env(map[string]string{"BOOKMARK_LLM_API_KEY": "  " + testLLMKey + " \n"}), io.Discard)
	if err != nil || got.LLMAPIKey != testLLMKey {
		t.Fatalf("环境变量应被读取并去掉首尾空白: %q, %v", got.LLMAPIKey, err)
	}
	if got, err = Parse(nil, env(nil), io.Discard); err != nil || got.LLMAPIKey != "" {
		t.Fatalf("没设置时为空: %q, %v", got.LLMAPIKey, err)
	}
}

// key 里的控制字符会让请求头非法，启动时就报错；错误输出里不能带 key。
func TestLLMAPIKeyRejectsControlCharacters(t *testing.T) {
	for _, key := range []string{"sk-a\tb", "sk-a\x00b", "sk-a\nb"} {
		var out strings.Builder
		_, err := Parse(nil, env(map[string]string{"BOOKMARK_LLM_API_KEY": key}), &out)
		if err == nil {
			t.Errorf("%q 应被拒绝", key)
			continue
		}
		if strings.Contains(err.Error()+out.String(), "sk-a") {
			t.Errorf("错误输出不应包含 key: %q / %q", err, out.String())
		}
	}
}

// 命令行参数会出现在 ps 和 /proc/*/cmdline 里，所以不能提供，试图传入必须报未知参数。
func TestLLMAPIKeyHasNoFlag(t *testing.T) {
	for _, args := range [][]string{
		{"--llm-api-key", testLLMKey}, {"--llm-api-key=" + testLLMKey}, {"--api-key=" + testLLMKey}, {"-llm-api-key", testLLMKey},
	} {
		var out strings.Builder
		_, err := Parse(args, env(nil), &out)
		if err == nil {
			t.Errorf("%v 应该被拒绝", args)
		}
	}
	var usage strings.Builder
	_, _ = Parse([]string{"-h"}, env(nil), &usage)
	if strings.Contains(strings.ToLower(usage.String()), "llm") {
		t.Errorf("用法说明里不应出现 LLM 参数:\n%s", usage.String())
	}
}

// Config 被格式化打印时不能带出 key。
func TestConfigFormattingRedactsLLMKey(t *testing.T) {
	c := Config{Listen: "x", LLMAPIKey: testLLMKey}
	for name, s := range map[string]string{
		"%v": fmt.Sprintf("%v", c), "%+v": fmt.Sprintf("%+v", c), "%#v": fmt.Sprintf("%#v", c), "%s": fmt.Sprintf("%s", c),
		"指针 %+v": fmt.Sprintf("%+v", &c),
	} {
		if strings.Contains(s, testLLMKey) || strings.Contains(s, "sk-super") {
			t.Errorf("%s 泄露了 key: %s", name, s)
		}
		if !strings.Contains(s, "已隐藏") {
			t.Errorf("%s 应显示已隐藏: %s", name, s)
		}
	}
	// 没有 key 时不显示“已隐藏”。
	if s := fmt.Sprintf("%+v", Config{Listen: "x"}); strings.Contains(s, "已隐藏") {
		t.Errorf("没有 key 时不该有已隐藏: %s", s)
	}
	// 遮住只影响打印，字段本身不变。
	if c.LLMAPIKey != testLLMKey {
		t.Error("格式化不应修改 Config")
	}
}

// 错误输出里也不能有 key（比如参数错误时把环境一并打印）。
func TestParseErrorOutputDoesNotContainLLMKey(t *testing.T) {
	var out strings.Builder
	_, err := Parse([]string{"--cookie-secure=maybe"}, env(map[string]string{"BOOKMARK_LLM_API_KEY": testLLMKey}), &out)
	if err == nil {
		t.Fatal("应该报错")
	}
	if strings.Contains(out.String(), testLLMKey) || strings.Contains(err.Error(), testLLMKey) {
		t.Errorf("错误输出泄露了 key: %q / %v", out.String(), err)
	}
}
