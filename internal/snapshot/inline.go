package snapshot

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/net/html/charset"
)

const (
	maxCSSImportDepth = 8
	placeholderText   = "[已移除嵌入内容]"
	placeholderStyle  = "display:inline-block;padding:2px 8px;border:1px dashed #999;color:#666;font:12px sans-serif"
)

// Convert 把 MHTML 转成单文件 HTML：子资源内联成 data: URI，并按 ARCHITECTURE.md 第 6 节第 4 条清洗。
// pageURL 是页面的最终 URL，用来解析相对地址。
func Convert(a *Archive, pageURL string) ([]byte, error) {
	main := a.Main()
	if main == nil {
		return nil, errors.New("MHTML 里没有 HTML 主文档")
	}
	pu, err := url.Parse(pageURL)
	if err != nil || (pu.Scheme != "http" && pu.Scheme != "https") {
		return nil, fmt.Errorf("页面 URL 无效: %q", pageURL)
	}

	ct := "text/html"
	if main.Charset != "" {
		ct += "; charset=" + main.Charset
	}
	var src io.Reader = bytes.NewReader(main.Data)
	if r, err := charset.NewReader(src, ct); err == nil {
		src = r
	} else {
		src = bytes.NewReader(main.Data)
	}
	// 关闭 scripting，让 <noscript> 的内容被解析成元素而不是一整段文本。
	doc, err := html.ParseWithOptions(src, html.ParseOptionEnableScripting(false))
	if err != nil {
		return nil, fmt.Errorf("解析 HTML: %w", err)
	}

	c := &converter{archive: a, base: pu, budget: maxInlinedBytes}
	// <base href> 决定文档里相对地址的基准。先取出再删除，之后所有相对地址都按它解析。
	if b := findElement(doc, func(n *html.Node) bool { return n.DataAtom == atom.Base && hasAttr(n, "href") }); b != nil {
		v, _ := attr(b, "href")
		if u, err := pu.Parse(strings.TrimSpace(v)); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
			c.base = u
		}
	}

	unwrapNoscript(doc)
	c.walk(doc)

	if head := findElement(doc, func(n *html.Node) bool { return n.DataAtom == atom.Head }); head != nil {
		for _, m := range []html.Attribute{{Key: "charset", Val: "utf-8"}} {
			head.InsertBefore(metaNode(m), head.FirstChild)
		}
		head.InsertBefore(metaNode(html.Attribute{Key: "name", Val: "referrer"}, html.Attribute{Key: "content", Val: "no-referrer"}), head.FirstChild)
	}

	var out bytes.Buffer
	if err := html.Render(&out, doc); err != nil {
		return nil, fmt.Errorf("输出 HTML: %w", err)
	}
	return out.Bytes(), nil
}

func metaNode(attrs ...html.Attribute) *html.Node {
	return &html.Node{Type: html.ElementNode, DataAtom: atom.Meta, Data: "meta", Attr: attrs}
}

func findElement(n *html.Node, pred func(*html.Node) bool) *html.Node {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.ElementNode && pred(c) {
			return c
		}
		if f := findElement(c, pred); f != nil {
			return f
		}
	}
	return nil
}

func hasAttr(n *html.Node, key string) bool {
	_, ok := attr(n, key)
	return ok
}

type converter struct {
	archive *Archive
	base    *url.URL // 文档的基准 URL
	budget  int64    // 还可以内联的字节数
}

func (c *converter) take(n int) bool {
	if int64(n) > c.budget {
		return false
	}
	c.budget -= int64(n)
	return true
}

func (c *converter) walk(n *html.Node) {
	for ch := n.FirstChild; ch != nil; {
		next := ch.NextSibling
		if ch.Type == html.ElementNode && c.element(ch) {
			ch = next
			continue
		}
		c.walk(ch)
		ch = next
	}
}

func replaceNode(old, repl *html.Node) {
	if repl != nil {
		old.Parent.InsertBefore(repl, old)
	}
	old.Parent.RemoveChild(old)
}

func placeholder() *html.Node {
	div := &html.Node{
		Type: html.ElementNode, DataAtom: atom.Div, Data: "div",
		Attr: []html.Attribute{{Key: "style", Val: placeholderStyle}},
	}
	div.AppendChild(&html.Node{Type: html.TextNode, Data: placeholderText})
	return div
}

// element 处理一个元素。返回 true 表示节点已被替换或删除，调用方不用再遍历它的子节点。
func (c *converter) element(n *html.Node) bool {
	tag := strings.ToLower(n.Data)
	switch {
	case removedElements[tag]:
		replaceNode(n, nil)
		return true
	case placeholderElements[tag]:
		replaceNode(n, placeholder())
		return true
	}

	switch tag {
	case "meta":
		if v, ok := attr(n, "http-equiv"); ok {
			switch strings.ToLower(strings.TrimSpace(v)) {
			// 页面自带的 CSP 会拦掉我们内联的样式和图片，存档由响应头的 CSP 管，所以一并删除。
			case "refresh", "content-type", "set-cookie", "content-security-policy", "content-security-policy-report-only":
				replaceNode(n, nil)
				return true
			}
		}
		if hasAttr(n, "charset") {
			replaceNode(n, nil)
			return true
		}
	case "link":
		c.link(n)
		return true
	case "style":
		for t := n.FirstChild; t != nil; t = t.NextSibling {
			if t.Type == html.TextNode {
				t.Data = safeStyleText(c.rewriteCSS(t.Data, c.base, 0, nil))
			}
		}
	}

	filterAttrs(n)
	if v, ok := attr(n, "style"); ok {
		setAttr(n, "style", c.rewriteCSS(v, c.base, 0, nil))
	}

	switch tag {
	case "a", "area":
		c.anchor(n)
		return false
	case "image", "feimage", "use":
		if i := hrefAttrIndex(n); i >= 0 && !strings.HasPrefix(strings.TrimSpace(n.Attr[i].Val), "#") {
			if v, ok := c.inlineRef(n.Attr[i].Val, c.base); ok {
				n.Attr[i].Val = v
			} else {
				n.Attr = slices.Delete(n.Attr, i, i+1)
			}
		}
	}

	for _, key := range []string{"src", "poster"} {
		if v, ok := attr(n, key); ok {
			if r, ok := c.inlineRef(v, c.base); ok {
				setAttr(n, key, r)
			} else {
				delAttr(n, key)
			}
		}
	}
	if v, ok := attr(n, "srcset"); ok {
		if r := c.rewriteSrcset(v); r != "" {
			setAttr(n, "srcset", r)
		} else {
			delAttr(n, "srcset")
		}
	}
	return false
}

// link 处理 <link>：样式表内联成 <style>，其余一律删除。
func (c *converter) link(n *html.Node) {
	rel, _ := attr(n, "rel")
	rels := strings.Fields(strings.ToLower(rel))
	var style *html.Node
	// alternate 样式表默认不启用，不保存。
	if slices.Contains(rels, "stylesheet") && !slices.Contains(rels, "alternate") {
		href, _ := attr(n, "href")
		media, _ := attr(n, "media")
		style = c.styleFromHref(href, media)
	}
	replaceNode(n, style)
}

func (c *converter) styleFromHref(href, media string) *html.Node {
	u, err := c.base.Parse(strings.TrimSpace(href))
	if err != nil {
		return nil
	}
	part := c.archive.Lookup(u.String())
	if part == nil || part.Skipped || !c.take(len(part.Data)) {
		return nil
	}
	base := u
	if pl, err := url.Parse(part.Location); err == nil && pl.IsAbs() {
		base = pl
	}
	css := c.rewriteCSS(decodeText(part), base, 1, []string{u.String()})
	style := &html.Node{Type: html.ElementNode, DataAtom: atom.Style, Data: "style"}
	if media = strings.TrimSpace(media); media != "" {
		style.Attr = append(style.Attr, html.Attribute{Key: "media", Val: media})
	}
	style.AppendChild(&html.Node{Type: html.TextNode, Data: safeStyleText(css)})
	return style
}

// safeStyleText 避免样式文本里的 "</style" 提前结束 <style> 元素。
// 渲染器对 <style> 的文本原样输出，不做转义，外部样式表可以借此注入标签。
func safeStyleText(css string) string {
	return strings.ReplaceAll(css, "</", `<\/`)
}

var allowedLinkSchemes = map[string]bool{"http": true, "https": true, "mailto": true, "tel": true}

// anchor 把链接改成绝对地址并在新标签页打开。页内锚点（#...）保持原样，由存档文档自己滚动。
func (c *converter) anchor(n *html.Node) {
	i := hrefAttrIndex(n)
	if i < 0 {
		return
	}
	v := strings.TrimSpace(n.Attr[i].Val)
	if v == "" || strings.HasPrefix(v, "#") {
		return
	}
	u, err := c.base.Parse(v)
	if err != nil || !allowedLinkSchemes[strings.ToLower(u.Scheme)] {
		n.Attr = slices.Delete(n.Attr, i, i+1)
		return
	}
	n.Attr[i].Val = u.String()
	setAttr(n, "target", "_blank")
	setAttr(n, "rel", "noopener noreferrer")
}

// inlineRef 把资源引用换成 data: URI。找不到、超限或类型不适合内联时返回 false，调用方应删除该引用。
// 已经是 data: URI 的引用原样保留。
func (c *converter) inlineRef(raw string, base *url.URL) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	lower := strings.ToLower(raw)
	if strings.HasPrefix(lower, "data:") {
		return raw, !dangerousScheme(raw)
	}
	var part *Part
	if strings.HasPrefix(lower, "cid:") {
		part = c.archive.Lookup(raw)
	} else {
		u, err := base.Parse(raw)
		if err != nil {
			return "", false
		}
		part = c.archive.Lookup(u.String())
	}
	if part == nil || part.Skipped {
		return "", false
	}
	mt := safeMIME(part.ContentType)
	if mt == "text/html" || mt == "application/xhtml+xml" || !c.take(len(part.Data)) {
		return "", false
	}
	return "data:" + mt + ";base64," + base64.StdEncoding.EncodeToString(part.Data), true
}

// cssURLEscaper 让 data: URI 能安全放进双引号包起来的 url("...")。
var cssURLEscaper = strings.NewReplacer(`"`, "%22", `\`, "%5C", "\n", "", "\r", "")

var mimeRe = regexp.MustCompile(`^[a-z0-9][a-z0-9!#$&^_.+-]*/[a-z0-9][a-z0-9!#$&^_.+-]*$`)

func safeMIME(mt string) string {
	mt = strings.ToLower(strings.TrimSpace(mt))
	if !mimeRe.MatchString(mt) {
		return "application/octet-stream"
	}
	return mt
}

type srcsetCandidate struct{ url, desc string }

// parseSrcset 按 HTML 规范的思路拆分：URL 是一段不含空白的文本，所以 data: URI 里的逗号不会误切。
func parseSrcset(s string) []srcsetCandidate {
	isSpace := func(b byte) bool { return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f' }
	var out []srcsetCandidate
	for i := 0; i < len(s); {
		for i < len(s) && (isSpace(s[i]) || s[i] == ',') {
			i++
		}
		if i >= len(s) {
			break
		}
		start := i
		for i < len(s) && !isSpace(s[i]) {
			i++
		}
		u := s[start:i]
		if strings.HasSuffix(u, ",") {
			out = append(out, srcsetCandidate{url: strings.TrimRight(u, ",")})
			continue
		}
		ds, depth := i, 0
		for i < len(s) {
			if s[i] == '(' {
				depth++
			} else if s[i] == ')' && depth > 0 {
				depth--
			} else if s[i] == ',' && depth == 0 {
				break
			}
			i++
		}
		out = append(out, srcsetCandidate{url: u, desc: strings.TrimSpace(s[ds:i])})
	}
	return out
}

func (c *converter) rewriteSrcset(s string) string {
	var parts []string
	for _, cand := range parseSrcset(s) {
		v, ok := c.inlineRef(cand.url, c.base)
		if !ok {
			continue
		}
		if cand.desc != "" {
			v += " " + cand.desc
		}
		parts = append(parts, v)
	}
	return strings.Join(parts, ", ")
}

// cssRe 同时匹配 @import 和 url()。分组：
// 1-3 是 @import url(...) 的三种引号写法，4-5 是 @import "..." 和 @import '...'，6 是后面的媒体查询，
// 7-9 是独立的 url(...)。
var cssRe = regexp.MustCompile(`(?i)@import\s*(?:url\(\s*(?:"([^"]*)"|'([^']*)'|([^)\s"']*))\s*\)|"([^"]*)"|'([^']*)')([^;{}]*);?` +
	`|url\(\s*(?:"([^"]*)"|'([^']*)'|([^)\s"']*))\s*\)`)

// rewriteCSS 内联样式里的 @import 和 url()。base 是样式所在文档或样式表的 URL。
// chain 是当前的 @import 链，用来阻止循环引用。
func (c *converter) rewriteCSS(css string, base *url.URL, depth int, chain []string) string {
	if !strings.Contains(css, "url(") && !strings.Contains(strings.ToLower(css), "@import") {
		return css
	}
	var sb strings.Builder
	last := 0
	for _, m := range cssRe.FindAllStringSubmatchIndex(css, -1) {
		sb.WriteString(css[last:m[0]])
		last = m[1]
		group := func(i int) string {
			if m[2*i] < 0 {
				return ""
			}
			return css[m[2*i]:m[2*i+1]]
		}
		if strings.HasPrefix(strings.ToLower(css[m[0]:m[1]]), "@import") {
			ref := strings.TrimSpace(group(1) + group(2) + group(3) + group(4) + group(5))
			sb.WriteString(c.importCSS(ref, strings.TrimSpace(group(6)), base, depth, chain))
			continue
		}
		ref := strings.TrimSpace(group(7) + group(8) + group(9))
		switch {
		case strings.HasPrefix(ref, "#"):
			// filter: url(#blur) 这类对文档内元素的引用。
			sb.WriteString(css[m[0]:m[1]])
		default:
			if v, ok := c.inlineRef(ref, base); ok {
				sb.WriteString(`url("`)
				sb.WriteString(cssURLEscaper.Replace(v))
				sb.WriteString(`")`)
			} else {
				sb.WriteString(`url("data:,")`)
			}
		}
	}
	sb.WriteString(css[last:])
	return sb.String()
}

func (c *converter) importCSS(ref, media string, base *url.URL, depth int, chain []string) string {
	if ref == "" || depth >= maxCSSImportDepth {
		return ""
	}
	u, err := base.Parse(ref)
	if err != nil {
		return ""
	}
	key := u.String()
	if slices.Contains(chain, key) {
		return ""
	}
	part := c.archive.Lookup(key)
	if part == nil || part.Skipped || !c.take(len(part.Data)) {
		return ""
	}
	ibase := u
	if pl, err := url.Parse(part.Location); err == nil && pl.IsAbs() {
		ibase = pl
	}
	inner := c.rewriteCSS(decodeText(part), ibase, depth+1, append(slices.Clone(chain), key))
	if media != "" && !strings.EqualFold(media, "all") {
		return "@media " + media + " {\n" + inner + "\n}\n"
	}
	return inner + "\n"
}

// decodeText 把文本资源按声明的字符集转成 UTF-8。字符集未知或转换失败时按 UTF-8 处理，非法字节替换为 U+FFFD。
func decodeText(p *Part) string {
	data := p.Data
	if p.Charset != "" && !strings.EqualFold(p.Charset, "utf-8") {
		if r, err := charset.NewReaderLabel(p.Charset, bytes.NewReader(data)); err == nil {
			if b, err := io.ReadAll(r); err == nil {
				data = b
			}
		}
	}
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	return strings.ToValidUTF8(string(data), "�")
}
