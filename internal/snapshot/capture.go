package snapshot

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Capturer 用浏览器抓取一个页面。真实实现见 browser.go，测试里换成假实现。
type Capturer interface {
	Capture(ctx context.Context, rawURL string, login *LoginState) (*Capture, error)
}

// Capture 是抓取的原始结果，还没有清洗和落盘。
type Capture struct {
	FinalURL    string        // 导航结束后的 URL
	HTTPStatus  int           // 主文档的状态码
	Title       string        // document.title
	Description string        // meta description
	OuterHTML   string        // JS 执行后的 outerHTML，给正文提取用
	InnerText   string        // 正文提取失败时的兜底
	MHTML       []byte        // Page.captureSnapshot 的输出
	Screenshot  []byte        // 整页截图 JPEG
	Thumb       []byte        // 视口缩略图 JPEG
	Duration    time.Duration // 抓取耗时
}

// Error 是抓取失败的分类结果。Retryable 决定任务是退避重试还是直接记为最终失败。
type Error struct {
	Retryable bool
	Msg       string // 给用户看的原因，会写进 bookmarks.last_error
	Err       error  // 底层错误，只进日志
}

func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %v", e.Msg, e.Err)
	}
	return e.Msg
}

func (e *Error) Unwrap() error { return e.Err }

// Retryable 报告 err 是否值得重试。不是 *Error 的错误按可重试处理（多半是意外的瞬时故障）。
func Retryable(err error) bool {
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Retryable
	}
	return true
}

// UserMessage 返回适合写进 last_error 的文字。
func UserMessage(err error) string {
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Msg
	}
	return "抓取失败：" + err.Error()
}
