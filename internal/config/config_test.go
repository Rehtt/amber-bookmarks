package config

import (
	"bytes"
	"errors"
	"flag"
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
		{"默认值", nil, nil, Config{DefaultListen, DefaultDataDir, false, "auto"}, false},
		{
			"环境变量覆盖默认值", nil,
			map[string]string{"BOOKMARK_LISTEN": "0.0.0.0:9000", "BOOKMARK_DATA_DIR": "/var/lib/bm"},
			Config{"0.0.0.0:9000", "/var/lib/bm", false, "auto"}, false,
		},
		{
			"flag 覆盖环境变量",
			[]string{"--listen", "127.0.0.1:1234", "--data-dir=/tmp/x"},
			map[string]string{"BOOKMARK_LISTEN": "0.0.0.0:9000", "BOOKMARK_DATA_DIR": "/var/lib/bm"},
			Config{"127.0.0.1:1234", "/tmp/x", false, "auto"}, false,
		},
		{
			"代理和 cookie 参数", []string{"--trust-proxy", "--cookie-secure=true"}, nil,
			Config{DefaultListen, DefaultDataDir, true, "true"}, false,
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
