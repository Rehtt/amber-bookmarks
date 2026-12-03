package snapshot

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/jsontext"
	"errors"
	"io"
	"strconv"
	"sync"

	"github.com/chromedp/cdproto"
	"github.com/chromedp/cdproto/cdp/jsonv2"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

// Ordinary CDP messages include by-value DOM results and base64 screenshots.
// MHTML has its own decoded-byte budget and bypasses whole-message JSON decoding.
const maxProtocolBytes = 224 << 20 // worst-case JSON escaping of a 32 MiB DOM plus fallback text
const oversizedResponse = -32099

type boundedPipe struct {
	*chromedp.PipeConn
	reader                   *bufio.Reader
	messageLimit, mhtmlLimit int
	requests                 sync.Map // command ID -> pipeRequest
	captures                 sync.Map // session -> *captureBody while Page.captureSnapshot is outstanding
}
type captureBody struct{ data []byte }
type pipeRequest struct {
	session  target.SessionID
	snapshot bool
}

func newBoundedPipe(r io.ReadCloser, w io.WriteCloser) *boundedPipe {
	return &boundedPipe{PipeConn: chromedp.NewPipeConn(r, w), reader: bufio.NewReaderSize(r, 32<<10), messageLimit: maxProtocolBytes, mhtmlLimit: maxMHTMLBytes}
}

func (p *boundedPipe) Write(ctx context.Context, msg *cdproto.Message) error {
	p.requests.Store(msg.ID, pipeRequest{msg.SessionID, msg.Method == page.CommandCaptureSnapshot})
	if err := p.PipeConn.Write(ctx, msg); err != nil {
		p.requests.Delete(msg.ID)
		return err
	}
	return nil
}

// Chrome emits the numeric command id before the result and the session id
// after it. The outgoing command supplies the route even if the body is dropped.
func replyID(prefix []byte) (int64, []byte) {
	rest, ok := bytes.CutPrefix(prefix, []byte(`{"id":`))
	if !ok {
		return 0, nil
	}
	num, rest, ok := bytes.Cut(rest, []byte(","))
	if !ok {
		return 0, nil
	}
	id, _ := strconv.ParseInt(string(num), 10, 64)
	return id, rest
}

// A frame ends at NUL. ReadSlice returns fixed-size fragments, including when
// discarding an oversized event. The next frame always begins on a clean boundary.
type pipeFrame struct {
	reader *bufio.Reader
	chunk  []byte
	err    error
}

func (f *pipeFrame) next() {
	f.chunk, f.err = f.reader.ReadSlice(0)
	if f.err == nil {
		f.chunk = f.chunk[:len(f.chunk)-1]
		f.err = io.EOF
	} else if errors.Is(f.err, io.EOF) && len(f.chunk) > 0 {
		f.err = io.ErrUnexpectedEOF
	}
}
func (f *pipeFrame) Read(b []byte) (int, error) {
	if len(f.chunk) == 0 && f.err == bufio.ErrBufferFull {
		f.next()
	}
	n := copy(b, f.chunk)
	f.chunk = f.chunk[n:]
	if len(f.chunk) == 0 && f.err != bufio.ErrBufferFull {
		return n, f.err
	}
	return n, nil
}

func (p *boundedPipe) Read(_ context.Context, msg *cdproto.Message) error {
	for {
		f := pipeFrame{reader: p.reader}
		f.next()
		if len(f.chunk) == 0 && f.err == io.EOF {
			// Distinguish an empty frame from a closed pipe.
			if _, err := p.reader.Peek(1); err != nil {
				return err
			}
			continue
		}
		id, rest := replyID(f.chunk)
		dest, requested := p.requests.LoadAndDelete(id)
		req, _ := dest.(pipeRequest)
		session := req.session
		// Only captureSnapshot has a data string that we want to deliver directly.
		var body *captureBody
		if dest, ok := p.captures.Load(session); ok && req.snapshot {
			body, _ = dest.(*captureBody)
		}
		var raw []byte
		var err error
		if data, ok := bytes.CutPrefix(rest, []byte(`"result":{"data":"`)); ok && body != nil {
			f.chunk = data
			br := bufio.NewReader(&f)
			body.data, err = readJSONString(br, p.mhtmlLimit)
			if err == nil {
				var tail []byte
				tail, err = readLimited(br, 4096)
				if err == nil {
					raw = append([]byte(`{"id":`+strconv.FormatInt(id, 10)+`,"result":{"data":""`), tail...)
				}
			}
		} else {
			raw, err = readLimited(&f, p.messageLimit)
		}
		if err != nil {
			if _, drainErr := io.Copy(io.Discard, &f); drainErr != nil {
				return drainErr
			}
			if !requested {
				if errors.Is(err, ErrTooLarge) {
					continue
				}
				return err
			}
			*msg = cdproto.Message{ID: id, SessionID: session, Error: &cdproto.Error{Code: oversizedResponse, Message: err.Error()}}
			return nil
		}
		if err := jsonv2.Unmarshal(raw, msg, chromedp.DefaultUnmarshalOptions); err != nil {
			return err
		}
		if msg.ID != id {
			p.requests.Delete(msg.ID)
		}
		return nil
	}
}

func readLimited(r io.Reader, limit int) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if len(b) > limit {
		return nil, ErrTooLarge
	}
	return b, err
}

// Decode one JSON string, appending ordinary UTF-8 spans directly. Only an
// escape (at most one surrogate pair) needs lookahead across pipe fragments.
func readJSONString(r *bufio.Reader, limit int) ([]byte, error) {
	var out []byte
	for {
		if _, err := r.Peek(1); err != nil {
			return nil, err
		}
		chunk, _ := r.Peek(r.Buffered())
		n := bytes.IndexAny(chunk, `"\`)
		if n < 0 {
			n = len(chunk)
		}
		if len(out)+n > limit {
			return nil, ErrTooLarge
		}
		out = append(out, chunk[:n]...)
		r.Discard(n)
		if n == len(chunk) {
			continue
		}
		if chunk[n] == '"' {
			r.Discard(1)
			return out, nil
		}
		esc, err := r.Peek(2)
		if err != nil {
			return nil, err
		}
		size := 2
		if esc[1] == 'u' {
			size = 6
			esc, err = r.Peek(size)
			if err != nil {
				return nil, err
			}
			if v, e := strconv.ParseUint(string(esc[2:]), 16, 16); e == nil && v >= 0xd800 && v <= 0xdbff {
				size = 12
			}
		}
		esc, err = r.Peek(size)
		if err != nil {
			return nil, err
		}
		var quoted [14]byte
		quoted[0], quoted[size+1] = '"', '"'
		copy(quoted[1:], esc)
		out, err = jsontext.AppendUnquote(out, quoted[:size+2])
		if err != nil {
			return nil, err
		}
		r.Discard(size)
		if len(out) > limit {
			return nil, ErrTooLarge
		}
	}
}

func (p *boundedPipe) captureSnapshot(ctx context.Context) ([]byte, error) {
	session := chromedp.FromContext(ctx).Target.SessionID
	body := new(captureBody)
	p.captures.Store(session, body)
	defer p.captures.Delete(session)
	mh, err := chromedp.Call(ctx, page.CaptureSnapshot, page.CaptureSnapshotParams{})
	if err != nil {
		return nil, err
	}
	// Accept alternate envelope layouts via the ordinary bounded decoder.
	if len(mh.Data) > p.mhtmlLimit {
		return nil, &Error{Msg: ErrTooLarge.Error(), Err: ErrTooLarge}
	}
	if mh.Data != "" {
		body.data = []byte(mh.Data)
	}
	return body.data, nil
}
