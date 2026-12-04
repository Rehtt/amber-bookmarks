package httpapi

import (
	"fmt"
	"io"
	"strings"

	"github.com/rehtt/amber-bookmarks/internal/store"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

const maxImportBookmarks = 20000

func parseBookmarkHTML(r io.Reader) ([]store.NewBookmark, error) {
	doc, err := html.Parse(r)
	if err != nil {
		return nil, &store.ValidationError{Msg: "无法解析书签 HTML"}
	}

	var items []store.NewBookmark
	var walk func(*html.Node, []string, string) error
	walk = func(n *html.Node, folders []string, description string) error {
		switch n.DataAtom {
		case atom.Dl:
			if name, err := store.NormalizeTag(bookmarkFolderName(n)); err == nil {
				folders = append(folders, name)
			}
			description = ""
		case atom.Dt:
			description = bookmarkDescription(n)
		case atom.A:
			var href, tags string
			hasHref := false
			for _, attr := range n.Attr {
				switch attr.Key {
				case "href":
					href, hasHref = attr.Val, true
				case "tags":
					tags = attr.Val
				}
			}
			if hasHref {
				if len(items) == maxImportBookmarks {
					return &store.ValidationError{Msg: fmt.Sprintf("最多导入 %d 条书签", maxImportBookmarks)}
				}
				items = append(items, store.NewBookmark{
					URL: href, Title: bookmarkText(n), Description: description,
					Tags: append(strings.Split(tags, ","), folders...),
				})
			}
		}
		for child := range n.ChildNodes() {
			if err := walk(child, folders, description); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(doc, nil, ""); err != nil {
		return nil, err
	}
	return items, nil
}

func bookmarkFolderName(list *html.Node) string {
	prev := list.PrevSibling
	for prev != nil && prev.Type != html.ElementNode {
		prev = prev.PrevSibling
	}
	if prev == nil {
		return ""
	}
	// 未闭合的 DT 会包住 DL。显式闭合 DT 后，DL 和 DT 是兄弟节点。
	if prev.DataAtom == atom.H3 && list.Parent.DataAtom == atom.Dt {
		return bookmarkText(prev)
	}
	if prev.DataAtom == atom.Dt {
		for child := range prev.ChildNodes() {
			if child.DataAtom == atom.H3 {
				return bookmarkText(child)
			}
		}
	}
	return ""
}

func bookmarkDescription(term *html.Node) string {
	for next := term.NextSibling; next != nil; next = next.NextSibling {
		if next.Type == html.ElementNode {
			if next.DataAtom == atom.Dd {
				return bookmarkText(next)
			}
			break
		}
	}
	return ""
}

func bookmarkText(n *html.Node) string {
	var text strings.Builder
	for child := range n.Descendants() {
		if child.Type == html.TextNode {
			text.WriteString(child.Data)
		}
	}
	return text.String()
}
