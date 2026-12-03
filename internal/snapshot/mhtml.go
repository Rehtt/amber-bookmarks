// Package snapshot 负责把浏览器抓到的页面变成可安全查看的存档：
// MHTML 解析、资源内联、HTML 清洗、正文提取、文件落盘，以及用 Chrome 抓取页面。
package snapshot

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/url"
	"strings"
)

const (
	maxMHTMLBytes     = 160 << 20 // 整个 MHTML 的读取上限（base64 编码后的大小）
	maxResourceBytes  = 10 << 20  // 单个资源解码后的上限
	maxMainPartBytes  = 32 << 20  // 主文档的上限
	maxInlinedBytes   = 50 << 20  // 内联进单文件 HTML 的资源总量上限
	maxMHTMLPartCount = 5000
)

// ErrTooLarge 表示页面的资源总量超过上限。
var ErrTooLarge = errors.New("页面过大，超出存档大小上限")

// Part 是 MHTML 里的一个部分（主文档或一个子资源）。
type Part struct {
	Location    string // Content-Location，通常是资源的绝对 URL
	ContentID   string // Content-ID，不含尖括号
	ContentType string // 小写的 MIME 类型，不含参数
	Charset     string // Content-Type 里声明的字符集，可能为空
	Data        []byte // 已按 Content-Transfer-Encoding 解码。Skipped 为真时为空
	Skipped     bool   // 超过大小上限或解码失败，数据已丢弃
}

// Archive 是解析后的 MHTML。
type Archive struct {
	Parts []*Part
	main  *Part
	index map[string]*Part
}

// ParseMHTML 解析 Chrome 的 Page.captureSnapshot 输出。
// 子资源可单独丢弃，主文档损坏则整次失败。
func ParseMHTML(data []byte) (*Archive, error) {
	return parseMHTML(data, maxMainPartBytes)
}

func parseMHTML(data []byte, mainLimit int64) (*Archive, error) {
	if len(data) > maxMHTMLBytes {
		return nil, ErrTooLarge
	}
	msg, err := mail.ReadMessage(bufio.NewReader(bytes.NewReader(data)))
	if err != nil {
		return nil, fmt.Errorf("解析 MHTML 头: %w", err)
	}
	mt, params, err := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if err != nil || !strings.HasPrefix(mt, "multipart/") || params["boundary"] == "" {
		return nil, errors.New("MHTML 的 Content-Type 不是带 boundary 的 multipart")
	}

	a := &Archive{index: map[string]*Part{}}
	startID := strings.Trim(params["start"], "<>")
	mr := multipart.NewReader(msg.Body, params["boundary"])
	for len(a.Parts) < maxMHTMLPartCount {
		// NextRawPart 不会自动解码 quoted-printable，传输编码统一在 decodePart 里处理。
		p, err := mr.NextRawPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if len(a.Parts) > 0 {
				break // 尾部损坏时保留已解析的部分
			}
			return nil, fmt.Errorf("解析 MHTML 部分: %w", err)
		}
		part := partHeader(p)
		isMain := len(a.Parts) == 0
		if startID != "" {
			isMain = part.ContentID == startID && a.main == nil
		}
		limit := int64(maxResourceBytes)
		if isMain {
			if part.ContentType != "text/html" {
				return nil, errors.New("MHTML 主文档不是 HTML")
			}
			a.main = part
			limit = mainLimit
		}
		part.Data, err = decodePart(p, limit)
		if err != nil {
			if isMain {
				return nil, fmt.Errorf("MHTML 主文档解码失败: %w", err)
			}
			part.Skipped = true
		}
		a.Parts = append(a.Parts, part)
		if part.Location != "" {
			if _, dup := a.index[urlKey(part.Location)]; !dup {
				a.index[urlKey(part.Location)] = part
			}
		}
		if part.ContentID != "" {
			a.index["cid:"+part.ContentID] = part
		}
	}
	if a.Main() == nil {
		return nil, errors.New("MHTML 里没有 HTML 主文档")
	}
	return a, nil
}

func partHeader(p *multipart.Part) *Part {
	out := &Part{
		Location:  strings.TrimSpace(p.Header.Get("Content-Location")),
		ContentID: strings.Trim(strings.TrimSpace(p.Header.Get("Content-ID")), "<>"),
	}
	if mt, params, err := mime.ParseMediaType(p.Header.Get("Content-Type")); err == nil {
		out.ContentType = mt
		out.Charset = params["charset"]
	} else {
		out.ContentType = strings.ToLower(strings.TrimSpace(strings.SplitN(p.Header.Get("Content-Type"), ";", 2)[0]))
	}

	return out
}

func decodePart(p *multipart.Part, limit int64) ([]byte, error) {
	var r io.Reader = p
	switch strings.ToLower(strings.TrimSpace(p.Header.Get("Content-Transfer-Encoding"))) {
	case "", "binary", "8bit", "7bit":
	case "quoted-printable":
		r = quotedprintable.NewReader(r)
	case "base64":
		r = base64.NewDecoder(base64.StdEncoding, &stripSpaceReader{r: r})
	default:
		return nil, errors.New("不支持的 Content-Transfer-Encoding")
	}

	buf, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(buf)) > limit {
		return nil, ErrTooLarge
	}
	return buf, nil
}

// stripSpaceReader 去掉 base64 正文里的换行和空白。
type stripSpaceReader struct{ r io.Reader }

func (s *stripSpaceReader) Read(p []byte) (int, error) {
	for {
		n, err := s.r.Read(p)
		w := 0
		for _, b := range p[:n] {
			if b != '\r' && b != '\n' && b != ' ' && b != '\t' {
				p[w] = b
				w++
			}
		}
		if w > 0 || err != nil {
			return w, err
		}
	}
}

// Main returns the multipart/related root, identified before decoding its body.
func (a *Archive) Main() *Part { return a.main }

// Lookup 按绝对 URL（或 cid:）查找资源。忽略 fragment。
func (a *Archive) Lookup(u string) *Part {
	if p, ok := a.index[urlKey(u)]; ok {
		return p
	}
	return nil
}

// urlKey 把 URL 规范成索引键：去掉 fragment，并让等价的写法（例如 %7e 与 ~）一致。
func urlKey(raw string) string {
	raw = strings.TrimSpace(raw)
	if strings.HasPrefix(raw, "cid:") {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	u.Fragment = ""
	u.RawFragment = ""
	return u.String()
}
