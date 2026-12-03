package snapshot

import (
	"bytes"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/chromedp/cdproto"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/target"
)

type discardCloser struct{ io.Writer }

func (discardCloser) Close() error { return nil }

func TestCapturePipeLimits(t *testing.T) {
	const limit = 64
	escaped := strings.Repeat(`\u0041`, limit-6) + `\r\n\ud83d\ude00`
	for _, tc := range []struct {
		name, payload string
		oversize      bool
	}{
		{"exact decoded limit", escaped, false},
		{"decoded overflow", escaped + "!", true},
		{"many pipe fragments", strings.Repeat("A", 1<<20), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := `{"id":1,"result":{"data":"` + tc.payload + `"},"sessionId":"a"}` + "\x00" +
				`{"id":2,"result":{},"sessionId":"b"}` + "\x00"
			p := newBoundedPipe(io.NopCloser(strings.NewReader(stream)), discardCloser{io.Discard})
			defer p.Close()
			p.mhtmlLimit = limit
			p.messageLimit = 128
			body := new(captureBody)
			p.captures.Store(target.SessionID("a"), body)
			if err := p.Write(t.Context(), &cdproto.Message{ID: 1, SessionID: "a", Method: page.CommandCaptureSnapshot}); err != nil {
				t.Fatal(err)
			}
			var first, second cdproto.Message
			if err := p.Read(t.Context(), &first); err != nil {
				t.Fatal(err)
			}
			if first.ID != 1 || first.SessionID != "a" || (first.Error != nil) != tc.oversize {
				t.Fatalf("response: %+v", first)
			}
			if tc.oversize && (first.Error.Code != oversizedResponse || body.data != nil) {
				t.Fatal("overflow not discarded")
			}
			if !tc.oversize && string(body.data) != strings.Repeat("A", limit-6)+"\r\n😀" {
				t.Fatalf("decoded bytes: %q", body.data)
			}
			if err := p.Read(t.Context(), &second); err != nil || second.ID != 2 || second.SessionID != "b" {
				t.Fatalf("next session: %+v %v", second, err)
			}
		})
	}
}

func TestPipeDropsOversizeEventAndRoutesOversizeReply(t *testing.T) {
	payload := strings.Repeat("B", 128<<10)
	stream := `{"method":"Runtime.consoleAPICalled","params":{"text":"` + payload + `"}}` + "\x00" +
		`{"id":7,"result":{"value":"` + payload + `"},"sessionId":"a"}` + "\x00"
	p := newBoundedPipe(io.NopCloser(strings.NewReader(stream)), discardCloser{io.Discard})
	defer p.Close()
	p.messageLimit = 128
	if err := p.Write(t.Context(), &cdproto.Message{ID: 7, SessionID: "a", Method: "Runtime.evaluate"}); err != nil {
		t.Fatal(err)
	}
	var msg cdproto.Message
	if err := p.Read(t.Context(), &msg); err != nil || msg.ID != 7 || msg.SessionID != "a" || msg.Error == nil || msg.Error.Code != oversizedResponse {
		t.Fatalf("response=%+v err=%v", msg, err)
	}
}

func BenchmarkDiscardOversizeCapture(b *testing.B) {
	for _, size := range []int{1 << 20, 16 << 20} {
		b.Run(fmt.Sprintf("%dMiB", size>>20), func(b *testing.B) {
			wire := bytes.Join([][]byte{[]byte(`{"id":1,"result":{"data":"`), bytes.Repeat([]byte("A"), size), []byte("\"},\"sessionId\":\"a\"}\x00")}, nil)
			b.ReportAllocs()
			for b.Loop() {
				p := newBoundedPipe(io.NopCloser(bytes.NewReader(wire)), discardCloser{io.Discard})
				p.mhtmlLimit = 1024
				p.requests.Store(int64(1), pipeRequest{session: "a", snapshot: true})
				p.captures.Store(target.SessionID("a"), new(captureBody))
				var msg cdproto.Message
				if err := p.Read(b.Context(), &msg); err != nil || msg.Error == nil {
					b.Fatal(err)
				}
				p.Close()
			}
		})
	}
}
