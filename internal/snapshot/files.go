package snapshot

import (
	"crypto/rand"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// 快照目录里的固定文件名。路径从不由用户输入拼接，对外只允许这几个名字。
const (
	FilePage       = "page.html"
	FileMHTML      = "page.mhtml"
	FileScreenshot = "screenshot.jpg"
	FileThumb      = "thumb.jpg"
)

const tmpSuffix = ".tmp"

// Files 管理 data/snapshots/ 下的文件。
type Files struct {
	root string // data/snapshots 的绝对路径
}

// NewFiles 返回以 dataDir/snapshots 为根的文件管理器，目录不存在时创建（0700）。
func NewFiles(dataDir string) (*Files, error) {
	abs, err := filepath.Abs(dataDir)
	if err != nil {
		return nil, err
	}
	root := filepath.Join(abs, "snapshots")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("创建快照目录: %w", err)
	}
	return &Files{root: root}, nil
}

// Content 是要落盘的快照内容。MHTML 可以为空。
type Content struct {
	HTML       []byte
	MHTML      []byte
	Screenshot []byte
	Thumb      []byte
}

// NewID 返回按时间排序的唯一目录名：毫秒时间戳（定宽十六进制）加 8 字节随机数。
func NewID(now time.Time) string {
	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		panic(err) // crypto/rand 失败说明系统已经不可用
	}
	return fmt.Sprintf("%012x%x", now.UnixMilli(), rnd)
}

// Staged 是已写入临时目录、尚未生效的快照。
type Staged struct {
	files *Files
	bid   int64
	id    string
	tmp   string
}

// Stage 把内容写进 snapshots/{bid}/{id}.tmp/。调用方先 Commit 目录，再插入数据库记录。
func (f *Files) Stage(bookmarkID int64, id string, c Content) (*Staged, error) {
	parent := filepath.Join(f.root, strconv.FormatInt(bookmarkID, 10))
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return nil, err
	}
	tmp := filepath.Join(parent, id+tmpSuffix)
	if err := os.Mkdir(tmp, 0o700); err != nil {
		return nil, err
	}
	st := &Staged{files: f, bid: bookmarkID, id: id, tmp: tmp}
	for name, data := range map[string][]byte{
		FilePage: c.HTML, FileMHTML: c.MHTML, FileScreenshot: c.Screenshot, FileThumb: c.Thumb,
	} {
		if len(data) == 0 {
			continue
		}
		if err := os.WriteFile(filepath.Join(tmp, name), data, 0o600); err != nil {
			st.Discard()
			return nil, err
		}
	}
	return st, nil
}

// Dir 是提交后的目录，相对 data 目录，形如 snapshots/12/000...。存进 snapshots.dir。
func (s *Staged) Dir() string { return path.Join("snapshots", strconv.FormatInt(s.bid, 10), s.id) }

// Commit 把临时目录改名为正式目录。
func (s *Staged) Commit() error {
	return os.Rename(s.tmp, filepath.Join(s.files.root, strconv.FormatInt(s.bid, 10), s.id))
}

// Discard 删除临时目录。Commit 之后调用没有作用。
func (s *Staged) Discard() { _ = os.RemoveAll(s.tmp) }

// Remove 删除 Dir（相对 data 目录）指向的快照目录。
func (f *Files) Remove(dir string) error {
	abs, err := f.resolve(dir)
	if err != nil {
		return err
	}
	return os.RemoveAll(abs)
}

// RemoveBookmark 删除书签的全部快照文件。
func (f *Files) RemoveBookmark(bookmarkID int64) error {
	return os.RemoveAll(filepath.Join(f.root, strconv.FormatInt(bookmarkID, 10)))
}

// Open 打开快照里的一个文件。name 必须是上面四个固定名字之一。
func (f *Files) Open(dir, name string) (*os.File, error) {
	switch name {
	case FilePage, FileMHTML, FileScreenshot, FileThumb:
	default:
		return nil, fs.ErrNotExist
	}
	abs, err := f.resolve(dir)
	if err != nil {
		return nil, err
	}
	return os.Open(filepath.Join(abs, name))
}

// resolve 把数据库里的相对目录变成绝对路径，并确认它在 snapshots/ 之下。
// 数据库内容理应可信，这里是防止异常数据（例如手工修改）导致删除或读取到目录之外。
func (f *Files) resolve(dir string) (string, error) {
	clean := path.Clean(dir)
	rest, ok := strings.CutPrefix(clean, "snapshots/")
	if !ok || rest == "" || rest == "." || strings.HasPrefix(rest, "..") || path.IsAbs(rest) {
		return "", fmt.Errorf("快照目录不合法: %q", dir)
	}
	return filepath.Join(f.root, filepath.FromSlash(rest)), nil
}

// CleanupOrphans 清理残留的 .tmp 目录，以及数据库里没有记录的快照目录和书签目录。
// known 是数据库里全部的 snapshots.dir，bookmarkIDs 是全部书签 id。
// 不在 data/snapshots 下的东西不会碰。
func (f *Files) CleanupOrphans(known []string, bookmarkIDs []int64) (removed int) {
	keep := make(map[string]struct{}, len(known))
	for _, d := range known {
		keep[path.Clean(d)] = struct{}{}
	}
	live := make(map[string]struct{}, len(bookmarkIDs))
	for _, id := range bookmarkIDs {
		live[strconv.FormatInt(id, 10)] = struct{}{}
	}

	top, err := os.ReadDir(f.root)
	if err != nil {
		return 0
	}
	for _, b := range top {
		bpath := filepath.Join(f.root, b.Name())
		if _, ok := live[b.Name()]; !ok || !b.IsDir() {
			slog.Info("清理多余的快照目录", "path", bpath)
			if os.RemoveAll(bpath) == nil {
				removed++
			}
			continue
		}
		subs, err := os.ReadDir(bpath)
		if err != nil {
			continue
		}
		for _, s := range subs {
			rel := path.Join("snapshots", b.Name(), s.Name())
			_, known := keep[rel]
			if known && !strings.HasSuffix(s.Name(), tmpSuffix) {
				continue
			}
			slog.Info("清理多余的快照目录", "path", filepath.Join(bpath, s.Name()))
			if os.RemoveAll(filepath.Join(bpath, s.Name())) == nil {
				removed++
			}
		}
	}
	return removed
}
