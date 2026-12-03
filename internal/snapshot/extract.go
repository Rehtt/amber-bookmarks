package snapshot

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	readability "codeberg.org/readeck/go-readability/v2"
	"golang.org/x/net/html"
)

const (
	maxTextChars = 200_000
	// minArticleChars 是 readability 结果的最短长度。更短时认为没提取出正文，退回 innerText。
	minArticleChars = 200
)

// Text 是从页面提取出的正文。
type Text struct {
	Content string // 合并空白、截断后的正文
	Hash    string // sha256(Content)，Content 为空时为空串
}

// ExtractText 用 readability 提取正文。结果为空或过短时退回 innerText（由浏览器给出，已排除脚本和样式）。
// pageHTML 是 JS 执行后的 outerHTML，pageURL 是最终 URL。
func ExtractText(pageHTML, innerText, pageURL string) Text {
	text := ""
	if u, err := url.Parse(pageURL); err == nil {
		text = readabilityText(pageHTML, u)
	}
	if utf8.RuneCountInString(text) < minArticleChars {
		if fallback := normalizeText(innerText); utf8.RuneCountInString(fallback) > utf8.RuneCountInString(text) {
			text = fallback
		}
	}
	return Text{Content: text, Hash: hashText(text)}
}

// readabilityText 提取并规范化正文。解析出错时返回空串，由调用方退回 innerText。
// readability 解析畸形 HTML 时偶尔会 panic，这里兜住，不让一个页面拖垮整个任务。
func readabilityText(pageHTML string, u *url.URL) (text string) {
	defer func() {
		if recover() != nil {
			text = ""
		}
	}()
	doc, err := html.Parse(strings.NewReader(pageHTML))
	if err != nil {
		return ""
	}
	p := readability.NewParser()
	art, err := p.ParseAndMutate(doc, u)
	if err != nil || art.Node == nil {
		return ""
	}
	var sb strings.Builder
	if err := art.RenderText(&sb); err != nil {
		return ""
	}
	return normalizeText(sb.String())
}

// normalizeText 合并空白并截断到 maxTextChars 个字符。
// 单个换行合并成空格；连续两个以上换行保留为一个空行，便于阅读。
func normalizeText(s string) string {
	s = strings.ToValidUTF8(s, "")
	var sb strings.Builder
	newlines := 0
	pendingSpace := false
	chars := 0
	for _, r := range s {
		switch {
		case r == '\n' || r == '\r':
			newlines++
			pendingSpace = false
			continue
		case unicode.IsSpace(r) || r == '\u200b' || r == '\ufeff':
			if sb.Len() > 0 && newlines == 0 {
				pendingSpace = true
			}
			continue
		case unicode.IsControl(r):
			continue
		}
		if sb.Len() > 0 {
			switch {
			case newlines >= 2:
				sb.WriteString("\n\n")
				chars += 2
			case newlines == 1 || pendingSpace:
				sb.WriteByte(' ')
				chars++
			}
		}
		newlines, pendingSpace = 0, false
		if chars >= maxTextChars {
			break
		}
		sb.WriteRune(r)
		chars++
	}
	return sb.String()
}

func hashText(s string) string {
	if s == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// ContentHash 返回去重用的哈希：有正文时用正文的哈希，否则用转换后 HTML 的哈希。
// HTML 本身常含 nonce、时间戳和广告，只在没有正文可比时才用它。
func ContentHash(t Text, convertedHTML []byte) string {
	if t.Hash != "" {
		return t.Hash
	}
	sum := sha256.Sum256(convertedHTML)
	return "html:" + hex.EncodeToString(sum[:])
}
