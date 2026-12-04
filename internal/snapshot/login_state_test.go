package snapshot

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestCookieScope(t *testing.T) {
	for _, tc := range []struct{ url, want string }{
		{"https://App.Example.COM/a", "example.com"},
		{"http://api.shop.example.co.uk:8080/", "example.co.uk"},
		{"https://www.foo.github.io", "foo.github.io"},
		{"https://co.uk", "co.uk"},
		{"http://127.0.0.1", "127.0.0.1"},
		{"http://[2001:0DB8:0:0::1]:8080/path", "2001:db8::1"},
		{"http://localhost:8080", "localhost"},
		{"https://app.例子.com", "xn--fsqu00a.com"},
	} {
		t.Run(tc.url, func(t *testing.T) {
			if got := CookieScope(tc.url); got != tc.want {
				t.Fatalf("scope = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestLoginStateCookieScope(t *testing.T) {
	for _, tc := range []struct {
		bookmark, domain string
		valid            bool
	}{
		{"https://app.example.com", ".example.com", true},
		{"https://app.example.com", "api.EXAMPLE.com", true},
		{"https://app.example.com", "notexample.com", false},
		{"https://app.example.com", "example.com.other.net", false},
		{"https://app.example.co.uk", ".co.uk", false},
		{"https://co.uk", ".co.uk", false},
		{"https://co.uk", "other.co.uk", false},
		{"https://app.foo.github.io", "api.foo.github.io", true},
		{"https://app.foo.github.io", ".github.io", false},
		{"https://app.foo.github.io", "bar.github.io", false},
		{"https://www.amazonaws.com", "bucket.s3.amazonaws.com", false},
		{"https://app.例子.com", "api.xn--fsqu00a.com", true},
		{"http://127.0.0.1", "127.0.0.1", true},
		{"http://127.0.0.1", "api.127.0.0.1", false},
		{"http://[::1]", "[0:0:0:0:0:0:0:1]", true},
		{"http://localhost", ".localhost", true},
	} {
		login := LoginState{Cookies: []Cookie{{Name: "token", Domain: tc.domain, Path: "/api"}}}
		if err := ValidateLoginState(tc.bookmark, login); (err == nil) != tc.valid {
			t.Errorf("%s cookie domain %s: valid = %t, err = %v", tc.bookmark, tc.domain, tc.valid, err)
		}
	}
}

func TestLoginStateCookieLimits(t *testing.T) {
	const bookmark = "https://app.example.com/"
	cookie := Cookie{Name: "k", Value: strings.Repeat("你", 1365), Domain: "example.com", Path: "/"}
	small := Cookie{Name: "k", Domain: "example.com", Path: "/"}
	for _, tc := range []struct {
		name    string
		cookies []Cookie
		valid   bool
	}{
		{"1000 cookies", slices.Repeat([]Cookie{small}, 1000), true},
		{"1001 cookies", slices.Repeat([]Cookie{small}, 1001), false},
		{"1 MiB", slices.Repeat([]Cookie{cookie}, 256), true},
		{"1 MiB plus one byte", append(slices.Repeat([]Cookie{cookie}, 256), small), false},
		{"4097 bytes", []Cookie{{Name: "kk", Value: cookie.Value, Domain: cookie.Domain, Path: "/"}}, false},
		{"missing path", []Cookie{{Name: "k", Domain: cookie.Domain}}, false},
		{"relative path", []Cookie{{Name: "k", Domain: cookie.Domain, Path: "api"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateLoginState(bookmark, LoginState{Cookies: tc.cookies}); (err == nil) != tc.valid {
				t.Fatalf("valid = %t, err = %v", tc.valid, err)
			}
		})
	}
}

func TestLoginStateStorageOrigin(t *testing.T) {
	for _, tc := range []struct {
		bookmark, origin string
		valid            bool
	}{
		{"https://app.example.com/start", "http://api.example.com:8080", true},
		{"https://app.example.com/start", "https://other.com", false},
		{"https://app.foo.github.io", "https://bar.github.io", false},
		{"https://www.amazonaws.com", "https://bucket.s3.amazonaws.com", false},
		{"https://app.example.com", "https://app.example.com/", false},
		{"https://app.example.com", "https://app.example.com/a", false},
		{"https://app.example.com", "https://app.example.com?q=1", false},
		{"https://app.example.com", "https://app.example.com?", false},
		{"https://app.example.com", "https://app.example.com#section", false},
		{"https://app.example.com", "https://app.example.com#", false},
		{"https://app.example.com", "https://user@app.example.com", false},
		{"https://app.example.com", "ftp://app.example.com", false},
		{"https://app.example.com", "https://app.example.com:65536", false},
		{"https://app.example.com", "", false},
		{"http://[::1]", "http://[::1]:8080", true},
		{"http://[::1]", "http://[::2]:8080", false},
	} {
		login := LoginState{Storage: &PageStorage{Origin: tc.origin}}
		if err := ValidateLoginState(tc.bookmark, login); (err == nil) != tc.valid {
			t.Errorf("%s storage origin %q: valid = %t, err = %v", tc.bookmark, tc.origin, tc.valid, err)
		}
	}
}

func TestLoginStateStorageLimits(t *testing.T) {
	const origin = "https://app.example.com"
	t.Run("bytes", func(t *testing.T) {
		// 键和值都计入，两种存储共用同一个 UTF-8 字节上限。
		login := LoginState{Storage: &PageStorage{
			Origin:  origin,
			Local:   map[string]string{"你": strings.Repeat("x", (5<<20)-3)},
			Session: map[string]string{"好": strings.Repeat("x", (5<<20)-3)},
		}}
		if err := ValidateLoginState(origin, login); err != nil {
			t.Fatal(err)
		}
		login.Storage.Session["好"] += "x"
		if err := ValidateLoginState(origin, login); err == nil {
			t.Fatal("accepted storage over 10 MiB")
		}
	})
	t.Run("entries", func(t *testing.T) {
		login := LoginState{Storage: &PageStorage{Origin: origin, Local: make(map[string]string), Session: make(map[string]string)}}
		for i := range 5000 {
			key := fmt.Sprint(i)
			login.Storage.Local[key] = ""
			login.Storage.Session[key] = ""
		}
		if err := ValidateLoginState(origin, login); err != nil {
			t.Fatal(err)
		}
		login.Storage.Session["extra"] = ""
		if err := ValidateLoginState(origin, login); err == nil {
			t.Fatal("accepted more than 10000 storage entries")
		}
	})
}

func TestLoginStateUserAgent(t *testing.T) {
	const bookmark = "https://app.example.com"
	for _, ua := range []string{"", " ", "Snapshot ~", strings.Repeat("x", 512)} {
		if err := ValidateLoginState(bookmark, LoginState{UserAgent: ua}); err != nil {
			t.Errorf("rejected printable ASCII UA of %d bytes: %v", len(ua), err)
		}
	}
	for _, ua := range []string{"x\ny", "x\ty", "x\x7fy", "x你y", strings.Repeat("x", 513)} {
		if err := ValidateLoginState(bookmark, LoginState{UserAgent: ua}); err == nil {
			t.Errorf("accepted invalid UA of %d bytes", len(ua))
		}
	}
}
