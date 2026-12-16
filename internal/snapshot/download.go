package snapshot

import (
	"archive/zip"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const stableManifest = "https://googlechromelabs.github.io/chrome-for-testing/last-known-good-versions-with-downloads.json"

func fetch(ctx context.Context, client *http.Client, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, &Error{Msg: "连接 Google 下载服务失败，请检查网络和代理：" + err.Error(), Retryable: true}
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, &Error{Msg: "内核下载服务返回 " + resp.Status, Retryable: resp.StatusCode >= 500 || resp.StatusCode == 408 || resp.StatusCode == 429}
	}
	return resp, nil
}

func stable(ctx context.Context, client *http.Client) (version, url string, err error) {
	resp, err := fetch(ctx, client, stableManifest)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	var manifest struct {
		Channels struct {
			Stable struct {
				Version   string
				Downloads struct {
					Shell []struct{ Platform, URL string } `json:"chrome-headless-shell"`
				}
			}
		}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return "", "", &Error{Msg: "读取稳定版清单失败", Err: err, Retryable: true}
	}
	if json.Unmarshal(data, &manifest) != nil || !chromeVersion.MatchString(manifest.Channels.Stable.Version) {
		return "", "", errors.New("无效的稳定版清单")
	}
	version = manifest.Channels.Stable.Version
	expected := fmt.Sprintf("https://storage.googleapis.com/chrome-for-testing-public/%s/%s/chrome-headless-shell-%s.zip", version, platform, platform)
	for _, item := range manifest.Channels.Stable.Downloads.Shell {
		if item.Platform == platform && item.URL == expected {
			return version, expected, nil
		}
	}
	return "", "", errors.New("官方清单未提供当前平台的内核：" + platform)
}

func (b *Browser) install(ctx context.Context) (bool, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	defer transport.CloseIdleConnections()
	if upstream := b.proxy.Upstream(); upstream != nil {
		transport.Proxy = http.ProxyURL(upstream)
	}
	client := &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	version, url, err := stable(ctx, client)
	if err != nil {
		return false, err
	}
	m := &b.kernels
	if version == m.current() {
		if _, source, err := b.resolve(); err == nil && source == "managed" {
			return true, nil
		}
	}
	if err = os.MkdirAll(m.dir, 0700); err != nil {
		return false, err
	}
	tmp, err := os.MkdirTemp(m.dir, ".install-")
	if err != nil {
		return false, err
	}
	defer os.RemoveAll(tmp)
	archive := filepath.Join(tmp, "shell.zip")
	resp, err := fetch(ctx, client, url)
	if err != nil {
		return false, err
	}
	if err = m.saveArchive(resp, archive); err != nil {
		return false, err
	}
	dir := filepath.Join(tmp, "unpacked")
	if err = extractArchive(ctx, archive, dir); err != nil {
		return false, fmt.Errorf("解压内核失败：%w", err)
	}
	if err = b.validateKernel(ctx, shellPath(dir)); err != nil {
		return false, err
	}
	return false, b.activate(ctx, tmp, version)
}

func (m *kernelManager) Write(p []byte) (int, error) {
	m.mu.Lock()
	m.status.Downloaded += int64(len(p))
	m.mu.Unlock()
	return len(p), nil
}

func (m *kernelManager) saveArchive(resp *http.Response, path string) error {
	defer resp.Body.Close()
	size := resp.ContentLength
	if size <= 0 || size > 512<<20 {
		return errors.New("内核下载大小无效或超过 512 MiB")
	}
	m.mu.Lock()
	m.status.Total = size
	m.mu.Unlock()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	crc := crc32.New(crc32.MakeTable(crc32.Castagnoli))
	digest := md5.New()
	n, err := io.Copy(io.MultiWriter(file, crc, digest, m), io.LimitReader(resp.Body, size+1))
	closeErr := file.Close()
	if err != nil || n != size {
		return &Error{Msg: "内核下载中断或文件大小不符", Retryable: true, Err: err}
	}
	if closeErr != nil {
		return closeErr
	}
	hashes := map[string][]byte{"md5": digest.Sum(nil), "crc32c": crc.Sum(nil)}
	verified := false
	for _, field := range strings.Split(strings.Join(resp.Header.Values("X-Goog-Hash"), ","), ",") {
		name, value, _ := strings.Cut(strings.TrimSpace(field), "=")
		if hash, ok := hashes[name]; ok {
			if base64.StdEncoding.EncodeToString(hash) != value {
				return errors.New("内核下载校验失败")
			}
			verified = true
		}
	}
	if !verified {
		return errors.New("下载响应缺少 Google 存储校验值")
	}
	return nil
}

func extractArchive(ctx context.Context, path, dir string) error {
	archive, err := zip.OpenReader(path)
	if err != nil {
		return err
	}
	defer archive.Close()
	if len(archive.File) > 10000 {
		return errors.New("压缩包文件过多")
	}
	if err = os.Mkdir(dir, 0700); err != nil {
		return err
	}
	remaining := uint64(1 << 30)
	for _, entry := range archive.File {
		if err = ctx.Err(); err != nil {
			return err
		}
		name, err := filepath.Localize(strings.TrimSuffix(entry.Name, "/"))
		if err != nil || !filepath.IsLocal(name) || strings.Contains(entry.Name, `\`) {
			return errors.New("压缩包路径无效")
		}
		dest := filepath.Join(dir, name)
		if entry.FileInfo().IsDir() {
			if err = os.MkdirAll(dest, 0700); err != nil {
				return err
			}
			continue
		}
		if !entry.Mode().IsRegular() || entry.UncompressedSize64 > remaining {
			return errors.New("压缩包文件类型无效或解压超过 1 GiB")
		}
		remaining -= entry.UncompressedSize64
		if err = os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			return err
		}
		if err = extractFile(entry, dest); err != nil {
			return err
		}
	}
	return nil
}

func extractFile(entry *zip.File, dest string) error {
	src, err := entry.Open()
	if err != nil {
		return err
	}
	defer src.Close()
	file, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600|entry.Mode()&0100)
	if err != nil {
		return err
	}
	crc := crc32.NewIEEE()
	n, err := io.Copy(io.MultiWriter(file, crc), io.LimitReader(src, int64(entry.UncompressedSize64)+1))
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if uint64(n) != entry.UncompressedSize64 || crc.Sum32() != entry.CRC32 {
		return zip.ErrChecksum
	}
	return closeErr
}
