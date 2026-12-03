package snapshot

import (
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// 清洗是纵深防御，主防线是存档响应头里的 CSP sandbox（见 ARCHITECTURE.md 第 6 节）。
// 这里不追求完备：去掉最常见的脚本和导航入口，让即使绕过 CSP 的情况也更难利用。

// dangerousScheme 报告 URL 是否带会执行代码的协议。
// 浏览器解析协议时会忽略首部空白和控制字符，以及协议名里的 tab、换行，所以先剔除再判断。
func dangerousScheme(v string) bool {
	var sb strings.Builder
	for _, r := range v {
		if r <= 0x20 || r == 0x7f {
			continue
		}
		sb.WriteRune(r)
		if sb.Len() >= 16 {
			break
		}
	}
	s := strings.ToLower(sb.String())
	return strings.HasPrefix(s, "javascript:") || strings.HasPrefix(s, "vbscript:") ||
		strings.HasPrefix(s, "livescript:") || strings.HasPrefix(s, "data:text/html") ||
		strings.HasPrefix(s, "data:application/xhtml")
}

// removedElements 是整体删除（包括子节点）的元素。小写，不区分命名空间，所以 SVG 里的 script 也会被删。
var removedElements = map[string]bool{
	"script": true, "base": true, "applet": true, "frame": true, "frameset": true,
	"portal": true, "template": true,
}

// placeholderElements 替换成一行占位提示。
var placeholderElements = map[string]bool{"iframe": true, "object": true, "embed": true}

// removedAttrs 无条件删除的属性。
var removedAttrs = map[string]bool{
	"srcdoc": true, "ping": true, "background": true, "action": true, "formaction": true,
	"nonce": true, "integrity": true, "crossorigin": true, "referrerpolicy": true,
	"autofocus": true, "manifest": true,
}

// urlAttrs 是值会被当作 URL 的属性，只对它们检查可执行协议，避免误删 alt="JavaScript: The Good Parts" 这类文本。
// values、to、from、by 是 SVG 动画：<animate attributeName="href" values="javascript:..."> 可以在运行时改写链接。
var urlAttrs = map[string]bool{
	"href": true, "src": true, "data": true, "poster": true, "cite": true, "codebase": true,
	"longdesc": true, "usemap": true, "profile": true, "archive": true, "icon": true,
	"values": true, "to": true, "from": true, "by": true,
}

// filterAttrs 去掉事件处理属性、无条件删除的属性和带可执行协议的 URL 属性。
// 需要特殊处理的 URL 属性（src、href、srcset、style）由调用方在此之后处理。
func filterAttrs(n *html.Node) {
	kept := n.Attr[:0]
	for _, a := range n.Attr {
		key := strings.ToLower(a.Key)
		if strings.HasPrefix(key, "on") || removedAttrs[key] || (urlAttrs[key] && dangerousScheme(a.Val)) {
			continue
		}
		kept = append(kept, a)
	}
	n.Attr = kept
}

func attr(n *html.Node, key string) (string, bool) {
	for _, a := range n.Attr {
		if a.Namespace == "" && strings.EqualFold(a.Key, key) {
			return a.Val, true
		}
	}
	return "", false
}

func setAttr(n *html.Node, key, val string) {
	for i, a := range n.Attr {
		if a.Namespace == "" && strings.EqualFold(a.Key, key) {
			n.Attr[i].Val = val
			return
		}
	}
	n.Attr = append(n.Attr, html.Attribute{Key: key, Val: val})
}

func delAttr(n *html.Node, key string) {
	kept := n.Attr[:0]
	for _, a := range n.Attr {
		if a.Namespace == "" && strings.EqualFold(a.Key, key) {
			continue
		}
		kept = append(kept, a)
	}
	n.Attr = kept
}

// hrefAttr 返回 SVG 里的 href 或 xlink:href 在 n.Attr 中的下标，没有时返回 -1。
func hrefAttrIndex(n *html.Node) int {
	for i, a := range n.Attr {
		if strings.EqualFold(a.Key, "href") && (a.Namespace == "" || a.Namespace == "xlink") {
			return i
		}
	}
	return -1
}

// unwrapNoscript 把 <noscript> 展开成它的内容。脚本不会执行，所以 noscript 里的内容才是用户该看到的。
// 解析器开启脚本时 noscript 的内容是一整段原始文本，需要重新按 HTML 片段解析。
func unwrapNoscript(root *html.Node) {
	for {
		var target *html.Node
		var find func(*html.Node)
		find = func(n *html.Node) {
			for c := n.FirstChild; c != nil && target == nil; c = c.NextSibling {
				if c.Type == html.ElementNode && c.DataAtom == atom.Noscript {
					target = c
					return
				}
				find(c)
			}
		}
		find(root)
		if target == nil {
			return
		}
		parent := target.Parent
		var nodes []*html.Node
		if c := target.FirstChild; c != nil && c.Type == html.TextNode && c.NextSibling == nil {
			// 用 parent 作上下文，让 <head> 里的 noscript 按 head 的规则解析。
			ctx := &html.Node{Type: html.ElementNode, DataAtom: atom.Div, Data: "div"}
			if parent.Type == html.ElementNode {
				ctx = &html.Node{Type: html.ElementNode, DataAtom: parent.DataAtom, Data: parent.Data}
			}
			nodes, _ = html.ParseFragment(strings.NewReader(c.Data), ctx)
		} else {
			for c := target.FirstChild; c != nil; c = c.NextSibling {
				nodes = append(nodes, c)
			}
		}
		for _, c := range nodes {
			if c.Parent != nil {
				c.Parent.RemoveChild(c)
			}
			parent.InsertBefore(c, target)
		}
		parent.RemoveChild(target)
	}
}
