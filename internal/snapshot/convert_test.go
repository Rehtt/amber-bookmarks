package snapshot

import (
	"encoding/base64"
	"fmt"
	"os"
	"strings"
	"testing"
)

const pageURL = "https://example.com/dir/page.html"

// mhtml 拼出一个 MHTML。每个 part 是 {headers, body}，headers 里每行一个头。
func mhtml(parts ...[2]string) []byte {
	var sb strings.Builder
	sb.WriteString("From: <Saved by Blink>\r\nSubject: t\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: multipart/related; type=\"text/html\"; boundary=\"----B\"\r\n\r\n")
	for _, p := range parts {
		sb.WriteString("------B\r\n")
		sb.WriteString(strings.ReplaceAll(p[0], "\n", "\r\n"))
		sb.WriteString("\r\n\r\n")
		sb.WriteString(p[1])
		sb.WriteString("\r\n")
	}
	sb.WriteString("------B--\r\n")
	return []byte(sb.String())
}

func htmlPart(body string) [2]string {
	return [2]string{"Content-Type: text/html; charset=utf-8\nContent-Location: " + pageURL, body}
}

func b64Part(ct, loc string, data []byte) [2]string {
	enc := base64.StdEncoding.EncodeToString(data)
	// 按 76 列折行，和真实的 MHTML 一致。
	var lines []string
	for len(enc) > 76 {
		lines = append(lines, enc[:76])
		enc = enc[76:]
	}
	lines = append(lines, enc)
	return [2]string{
		"Content-Type: " + ct + "\nContent-Transfer-Encoding: base64\nContent-Location: " + loc,
		strings.Join(lines, "\r\n"),
	}
}

func textPart(ct, loc, body string) [2]string {
	return [2]string{"Content-Type: " + ct + "\nContent-Transfer-Encoding: quoted-printable\nContent-Location: " + loc, body}
}

func convert(t *testing.T, parts ...[2]string) string {
	t.Helper()
	a, err := ParseMHTML(mhtml(parts...))
	if err != nil {
		t.Fatal(err)
	}
	out, err := Convert(a, pageURL)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestParseMHTMLTransferEncodings(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n" + strings.Repeat("x", 200))
	a, err := ParseMHTML(mhtml(
		htmlPart("<p>hi</p>"),
		b64Part("image/png", "https://example.com/a.png", png),
		textPart("text/css; charset=utf-8", "https://example.com/s.css", "a { content: \"=C3=A9\"; }=\r\nb{}"),
		[2]string{"Content-Type: image/gif\nContent-ID: <cid-1@mhtml.blink>", "GIF89a"},
	))
	if err != nil {
		t.Fatal(err)
	}
	if got := a.Main(); got == nil || string(got.Data) != "<p>hi</p>" {
		t.Fatalf("主文档 = %+v", got)
	}
	if p := a.Lookup("https://example.com/a.png#frag"); p == nil || string(p.Data) != string(png) {
		t.Error("base64 资源解码不正确，或 Lookup 没有忽略 fragment")
	}
	if p := a.Lookup("https://example.com/s.css"); p == nil || string(p.Data) != "a { content: \"é\"; }b{}" {
		t.Errorf("quoted-printable 解码不正确: %+v", p)
	}
	if p := a.Lookup("cid:cid-1@mhtml.blink"); p == nil || p.ContentType != "image/gif" {
		t.Error("应能按 Content-ID 查找")
	}
}

func TestParseMHTMLErrors(t *testing.T) {
	if _, err := ParseMHTML([]byte("not mhtml")); err == nil {
		t.Error("非 MHTML 应报错")
	}
	if _, err := ParseMHTML(mhtml(textPart("text/css", "https://example.com/s.css", "a{}"))); err == nil {
		t.Error("没有 HTML 主文档应报错")
	}
	// 损坏的 base64 只丢弃该资源。
	a, err := ParseMHTML(mhtml(htmlPart("<p>x</p>"),
		[2]string{"Content-Type: image/png\nContent-Transfer-Encoding: base64\nContent-Location: https://example.com/bad.png", "!!!not base64!!!"}))
	if err != nil {
		t.Fatal(err)
	}
	if p := a.Lookup("https://example.com/bad.png"); p == nil || !p.Skipped {
		t.Error("损坏的资源应标记为 Skipped")
	}
}

func TestConvertPageCaptureMHTML(t *testing.T) {
	const captureURL = "http://127.0.0.1:18781/?v=3"
	// 样本来自 Chromium 158 的 chrome.pageCapture.saveAsMHTML。
	data, err := os.ReadFile("testdata/pagecapture.mhtml")
	if err != nil {
		t.Fatal(err)
	}
	archive, err := ParseMHTML(data)
	if err != nil {
		t.Fatal(err)
	}
	converted, err := Convert(archive, captureURL)
	if err != nil {
		t.Fatal(err)
	}

	out := string(converted)
	for _, want := range []string{"PLUGIN-MARKER", "JS-DYNAMIC-MARKER", "data:image/svg+xml", "<style>", "rgb(204, 0, 0)"} {
		if !strings.Contains(out, want) {
			t.Errorf("转换后的 HTML 应包含 %q\n%s", want, out)
		}
	}
	if strings.Contains(out, "<script") {
		t.Errorf("转换后的 HTML 不应包含脚本\n%s", out)
	}

	body := ExtractText(string(archive.Main().Data), "", captureURL).Content
	for _, want := range []string{"PLUGIN-MARKER", "JS-DYNAMIC-MARKER"} {
		if !strings.Contains(body, want) {
			t.Errorf("提取的正文应包含 %q，实际 %q", want, body)
		}
	}
}

func TestConvertInlinesResources(t *testing.T) {
	png := []byte("PNGDATA")
	out := convert(t,
		htmlPart(`<html><head>
<link rel="stylesheet" href="s.css">
<style>body { background: url(bg.png) }</style>
</head><body style="background:url('bg.png')">
<img src="img.png" srcset="img.png 1x, https://example.com/dir/big.png 2x">
<img src="missing.png">
<a href="next.html">next</a>
</body></html>`),
		b64Part("image/png", "https://example.com/dir/img.png", png),
		b64Part("image/png", "https://example.com/dir/big.png", []byte("BIG")),
		b64Part("image/png", "https://example.com/dir/bg.png", png),
		textPart("text/css", "https://example.com/dir/s.css", "h1 { background: url(\"bg.png\") }"),
	)
	enc := base64.StdEncoding.EncodeToString(png)
	if n := strings.Count(out, "data:image/png;base64,"+enc); n < 4 {
		t.Errorf("应至少内联 4 处 bg.png/img.png，实际 %d\n%s", n, out)
	}
	if strings.Contains(out, "<link") {
		t.Error("样式表应被替换成 <style>")
	}
	if !strings.Contains(out, "h1 { background: url(") {
		t.Error("外链 CSS 的内容应被内联")
	}
	if !strings.Contains(out, base64.StdEncoding.EncodeToString([]byte("BIG"))+" 2x") {
		t.Errorf("srcset 的描述符应保留\n%s", out)
	}
	if strings.Contains(out, "missing.png") {
		t.Error("找不到的资源引用应被移除，否则存档页会向外发请求")
	}
	// 相对链接变成绝对地址，新标签页打开。
	if !strings.Contains(out, `href="https://example.com/dir/next.html"`) ||
		!strings.Contains(out, `target="_blank"`) || !strings.Contains(out, `rel="noopener noreferrer"`) {
		t.Errorf("链接处理不正确\n%s", out)
	}
	// 页面里没有任何 http(s) 资源引用残留（链接除外）。
	for _, bad := range []string{`src="http`, `src="/`, `src="img.png"`, "url(http", "url(bg.png)"} {
		if strings.Contains(out, bad) {
			t.Errorf("输出里仍有外部引用 %q\n%s", bad, out)
		}
	}
}

func TestConvertCSSImports(t *testing.T) {
	out := convert(t,
		htmlPart(`<link rel="stylesheet" href="a.css" media="print">`),
		textPart("text/css", "https://example.com/dir/a.css", `@import url("b.css") screen; @import 'a.css'; .a{color:red}`),
		textPart("text/css", "https://example.com/dir/b.css", `@import "a.css"; .b{color:blue}`),
	)
	if !strings.Contains(out, ".a{color:red}") || !strings.Contains(out, ".b{color:blue}") {
		t.Errorf("@import 应被递归内联\n%s", out)
	}
	if !strings.Contains(out, "@media screen") {
		t.Errorf("@import 的媒体查询应保留\n%s", out)
	}
	if strings.Contains(out, "@import") {
		t.Errorf("循环引用也不应残留 @import\n%s", out)
	}
	if !strings.Contains(out, `media="print"`) {
		t.Error("link 的 media 应保留到 <style>")
	}
}

func TestConvertSanitizes(t *testing.T) {
	out := convert(t, htmlPart(`<html><head>
<base href="https://example.com/">
<meta http-equiv="refresh" content="0;url=https://evil.example/">
<meta http-equiv="Content-Security-Policy" content="x">
<script>fetch('/api/bookmarks')</script>
<link rel="preload" href="https://evil.example/x">
<link rel="icon" href="https://evil.example/f.ico">
</head><body onload="steal()">
<img src="x" onerror="steal()">
<a href="javascript:steal()">js</a>
<a href="  JaVa&#x09;Script:steal()">js2</a>
<a href="data:text/html,<script>1</script>">d</a>
<a href="/settings">rel</a>
<a href="#top">top</a>
<form action="/api/x" method="post"><button formaction="/api/y">go</button></form>
<iframe src="https://evil.example/"></iframe>
<object data="x"></object><embed src="x">
<svg><script>alert(1)</script><a href="javascript:alert(1)"><text>x</text></a></svg>
<noscript><p id="ns">noscript content</p></noscript>
<p title="JavaScript: The Good Parts">book</p>
</body></html>`))

	for _, bad := range []string{
		"<script", "onload", "onerror", "javascript:", "JaVa", "<base", "refresh", "Content-Security-Policy",
		"<iframe", "<object", "<embed", "action=", "formaction", "evil.example", "data:text/html", "fetch(", "alert(",
	} {
		if strings.Contains(out, bad) {
			t.Errorf("输出里不应出现 %q\n%s", bad, out)
		}
	}
	for _, want := range []string{
		`id="ns"`,          // noscript 展开
		"noscript content", // 同上
		`href="https://example.com/settings"`,
		`href="#top"`,
		"JavaScript: The Good Parts", // 非 URL 属性里的文本不误删
		placeholderText,
		`name="referrer"`,
		`charset="utf-8"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("输出里应包含 %q\n%s", want, out)
		}
	}
}

func TestConvertBaseHref(t *testing.T) {
	out := convert(t,
		htmlPart(`<head><base href="https://cdn.example.com/assets/"></head><body><img src="p.png"><a href="x">x</a></body>`),
		b64Part("image/png", "https://cdn.example.com/assets/p.png", []byte("P")),
	)
	if !strings.Contains(out, "data:image/png;base64,") {
		t.Errorf("相对地址应按 <base> 解析\n%s", out)
	}
	if !strings.Contains(out, `href="https://cdn.example.com/assets/x"`) {
		t.Errorf("链接应按 <base> 解析\n%s", out)
	}
}

func TestConvertStyleCannotBreakOut(t *testing.T) {
	// 外部样式表里的 </style> 不能让后面的内容跳出 <style>。
	out := convert(t,
		htmlPart(`<link rel="stylesheet" href="s.css">`),
		textPart("text/css", "https://example.com/dir/s.css", `a{} </style><img src=x onerror=alert(1)> b{}`),
	)
	if strings.Contains(out, "</style><img") {
		t.Errorf("样式文本跳出了 <style>\n%s", out)
	}
}

func TestConvertDoesNotInlineHTMLAsResource(t *testing.T) {
	out := convert(t,
		htmlPart(`<img src="sneaky">`),
		[2]string{"Content-Type: text/html\nContent-Location: https://example.com/dir/sneaky", "<script>alert(1)</script>"},
	)
	if strings.Contains(out, "data:text/html") || strings.Contains(out, "alert(") {
		t.Errorf("HTML 资源不应内联\n%s", out)
	}
}

func TestConvertSizeBudget(t *testing.T) {
	big := make([]byte, maxResourceBytes-1)
	var parts [][2]string
	var body strings.Builder
	for i := range 8 { // 8 × ~10MB 超过 50MB 总量上限
		loc := fmt.Sprintf("https://example.com/dir/%d.bin", i)
		fmt.Fprintf(&body, `<img src="%d.bin">`, i)
		parts = append(parts, b64Part("image/png", loc, big))
	}
	out := convert(t, append([][2]string{htmlPart(body.String())}, parts...)...)
	if n := strings.Count(out, "data:image/png;base64,"); n < 4 || n > 5 {
		t.Errorf("总量上限 50MB 内应内联约 4-5 个 10MB 资源，实际 %d", n)
	}
}

func TestParseSrcset(t *testing.T) {
	got := parseSrcset("a.png 1x, data:image/png;base64,AAA=,BBB 2x ,c.png, d.png 100w")
	want := []srcsetCandidate{
		{"a.png", "1x"}, {"data:image/png;base64,AAA=,BBB", "2x"}, {"c.png", ""}, {"d.png", "100w"},
	}
	if len(got) != len(want) {
		t.Fatalf("得到 %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("候选 %d = %+v，期望 %+v", i, got[i], want[i])
		}
	}
}

func TestDangerousScheme(t *testing.T) {
	for v, want := range map[string]bool{
		"javascript:alert(1)": true, " JAVASCRIPT:x": true, "java\tscript:x": true, "\x01javascript:x": true,
		"vbscript:x": true, "data:text/html,x": true,
		"https://example.com/": false, "/javascript:foo": false, "mailto:a@b.c": false, "data:image/png;base64,AA": false,
	} {
		if got := dangerousScheme(v); got != want {
			t.Errorf("dangerousScheme(%q) = %v，期望 %v", v, got, want)
		}
	}
}

func TestExtractText(t *testing.T) {
	article := "<html><head><title>T</title></head><body><nav>menu menu</nav><article><h1>Heading</h1>" +
		strings.Repeat("<p>This is a sentence in the article body, long enough to be real content.</p>", 12) +
		"</article><footer>footer links</footer></body></html>"
	got := ExtractText(article, "fallback", "https://example.com/post")
	if !strings.Contains(got.Content, "sentence in the article body") {
		t.Errorf("应提取出正文: %q", got.Content)
	}
	if got.Hash == "" || got.Hash != hashText(got.Content) {
		t.Error("哈希应基于正文")
	}

	// 页面没有正文时退回 innerText。
	short := ExtractText("<html><body><div>x</div></body></html>", "  fallback \n\n\n text  ", "https://example.com/")
	if short.Content != "fallback\n\ntext" {
		t.Errorf("退回 innerText 并规范化空白，得到 %q", short.Content)
	}

	// 同一正文哈希稳定，不受 HTML 里的 nonce 影响。
	a := ExtractText(strings.Replace(article, "<nav>", `<nav data-nonce="111">`, 1), "", "https://example.com/post")
	b := ExtractText(strings.Replace(article, "<nav>", `<nav data-nonce="222">`, 1), "", "https://example.com/post")
	if a.Hash != b.Hash {
		t.Error("HTML 里的无关差异不应改变正文哈希")
	}
}

func TestNormalizeText(t *testing.T) {
	cases := map[string]string{
		"  a   b  ":       "a b",
		"a\nb":            "a b",
		"a\n\n\n\nb":      "a\n\nb",
		"a\u200b b\ufeff": "a b",
		"a\x00b":          "ab",
		"\n\n  lead":      "lead",
		"tab\there":       "tab here",
		"bad\xffutf8":     "badutf8",
	}
	for in, want := range cases {
		if got := normalizeText(in); got != want {
			t.Errorf("normalizeText(%q) = %q，期望 %q", in, got, want)
		}
	}
	long := strings.Repeat("字", maxTextChars+500)
	if n := len([]rune(normalizeText(long))); n != maxTextChars {
		t.Errorf("应截断到 %d 个字符，实际 %d", maxTextChars, n)
	}
}

func TestContentHash(t *testing.T) {
	withText := ContentHash(Text{Content: "x", Hash: hashText("x")}, []byte("<html>1</html>"))
	if withText != hashText("x") {
		t.Error("有正文时应使用正文哈希")
	}
	h1 := ContentHash(Text{}, []byte("<html>1</html>"))
	h2 := ContentHash(Text{}, []byte("<html>2</html>"))
	if h1 == h2 || !strings.HasPrefix(h1, "html:") {
		t.Error("没有正文时应使用 HTML 的哈希，并与正文哈希区分开")
	}
}

func TestMainPartFailureNeverSelectsFrame(t *testing.T) {
	for _, tc := range []struct{ name, encoding, body, reason string }{
		{"size", "", "123456789", "大小上限"},
		{"encoding", "base64", "!!", "解码失败"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			main := htmlPart(tc.body)
			main[0] += "\nContent-Transfer-Encoding: " + tc.encoding
			data := mhtml(main, htmlPart("frame"))
			if _, err := parseMHTML(data, 8); err == nil || !strings.Contains(err.Error(), "主文档") || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("main error = %v", err)
			}
		})
	}
	child := htmlPart("frame")
	child[0] += "\nContent-ID: <child>"
	root := htmlPart("root")
	root[0] += "\nContent-ID: <root>"
	data := strings.Replace(string(mhtml(child, root)), "type=\"text/html\"", "start=\"<root>\"; type=\"text/html\"", 1)
	a, err := parseMHTML([]byte(data), 8)
	if err != nil || string(a.Main().Data) != "root" {
		t.Fatalf("explicit root: %v, %v", a, err)
	}
}
