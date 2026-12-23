// Package feed downloads kmvpn's own package feed (see docs/FEED.md) into a
// local directory, so apk/opkg can upgrade from it as a local repository.
//
// The feed may sit behind a token (a private GitHub repository read through
// the contents API), which apk and opkg cannot do by themselves: opkg's
// uclient-fetch only sends credentials after a 401, and GitHub answers 404.
//
// Layout under the base URL (the stable channel; the test channel is
// the same layout under test/, see ChannelURL and docs/FEED.md):
//
//	VERSION                    version of the packages in the feed
//	<apk|ipk>/<label>/files.txt  "<sha256>  <name>" for every file of that directory
//	<apk|ipk>/<label>/<name>   the packages and the signed index
package feed

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/p84183/km-openwrt/internal/httpx"
)

// DefaultURL is the private feed repository, read through the GitHub
// contents API (needs a token with read access to its contents).
const DefaultURL = "https://api.github.com/repos/p84183/km-openwrt-feed/contents"

// Update channels: stable is the feed root (tag builds; old routers
// that know nothing of channels keep reading it), test is the test/
// subdirectory (main builds). Same signing keys and token either way.
const (
	ChannelStable = "stable"
	ChannelTest   = "test"
)

// ChannelURL is the base URL of one channel under a feed root ("" =
// DefaultURL). Anything but stable/test is refused, never guessed.
func ChannelURL(base, channel string) (string, error) {
	if base == "" {
		base = DefaultURL
	}
	switch channel {
	case "", ChannelStable:
		return strings.TrimRight(base, "/"), nil
	case ChannelTest:
		return strings.TrimRight(base, "/") + "/test", nil
	}
	return "", fmt.Errorf("channel 必須是 stable 或 test（%q）", channel)
}

type Client struct {
	URL   string // base URL, without trailing slash
	Token string // optional, sent as "Authorization: Bearer"
	HTTP  *http.Client
}

// Download caps: one feed directory holds a handful of packages of a few
// MB each. A broken or hostile feed must not fill the router's flash/RAM
// before the checksum gets a chance to reject it, so sizes are checked
// from Content-Length before anything is written and capped while
// streaming when the length is not known up front.
const (
	maxSyncFiles  = 64
	maxListBytes  = 64 << 10
	maxVersionLen = 256
)

var (
	maxFileBytes int64 = 32 << 20
	maxSyncBytes int64 = 128 << 20
)

func (c *Client) open(ctx context.Context, name string) (*http.Response, error) {
	// the token must never go out in clear text (httpx also keeps
	// redirects on https and drops the token cross-host)
	if err := httpx.CheckURL(c.URL); err != nil {
		return nil, err
	}
	u := strings.TrimRight(c.URL, "/") + "/" + name
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	// GitHub contents API: return the file itself instead of JSON; other
	// servers ignore it
	req.Header.Set("Accept", "application/vnd.github.raw")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "kmvpn-feed")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 5 * time.Minute}
	}
	resp, err := httpx.Do(httpx.Client(hc, false), req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		hint := ""
		switch resp.StatusCode {
		case http.StatusUnauthorized:
			hint = "（token 無效或已過期）"
		case http.StatusNotFound:
			if c.Token == "" {
				hint = "（私有 feed 需要設定 token）"
			} else {
				hint = "（網址錯誤，或 token 沒有這個 repo 的讀取權限）"
			}
		}
		return nil, fmt.Errorf("%s: HTTP %d%s", name, resp.StatusCode, hint)
	}
	return resp, nil
}

func (c *Client) get(ctx context.Context, name string, max int64) ([]byte, error) {
	resp, err := c.open(ctx, name)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.ContentLength > max {
		return nil, fmt.Errorf("%s: 太大（%d bytes，上限 %d）", name, resp.ContentLength, max)
	}
	// one byte over the cap is an error, not a silent truncation: a cut
	// files.txt could otherwise parse as a shorter, valid-looking list
	b, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err == nil && int64(len(b)) > max {
		err = fmt.Errorf("%s: 超過 %d bytes", name, max)
	}
	return b, err
}

// versionRe is what VERSION may hold: build.sh versions such as 0.4.0,
// 0.3.3-12-gabcdef0. It is shown in LuCI, so nothing else gets through.
var versionRe = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z.+~_-]{0,63}$`)

// Version returns the version of the packages in the feed.
func (c *Client) Version(ctx context.Context) (string, error) {
	b, err := c.get(ctx, "VERSION", maxVersionLen)
	if err != nil {
		return "", err
	}
	v := strings.TrimSpace(string(b))
	if !versionRe.MatchString(v) {
		return "", fmt.Errorf("VERSION: 格式不對（%q）", truncate(v, 40))
	}
	return v, nil
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

type entry struct{ sum, name string }

// nameRe is the file-name whitelist, the same one the LuCI setup page
// uses: names become local paths and, in the PC installer, part of a
// shell command on the router, so nothing outside this set (no ";",
// "$()", quotes, slashes) may come from a feed response.
var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+~-]*$`)

func parseList(b []byte) ([]entry, error) {
	var list []entry
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) == 0 {
			continue
		}
		if len(f) != 2 || !nameRe.MatchString(f[1]) {
			return nil, fmt.Errorf("files.txt: bad line %q", sc.Text())
		}
		if _, err := hex.DecodeString(f[0]); len(f[0]) != 64 || err != nil {
			return nil, fmt.Errorf("files.txt: bad line %q", sc.Text())
		}
		list = append(list, entry{strings.ToLower(f[0]), f[1]}) // fileSum is lowercase
		if len(list) > maxSyncFiles {
			return nil, fmt.Errorf("files.txt: 超過 %d 個檔案", maxSyncFiles)
		}
	}
	if len(list) == 0 {
		return nil, fmt.Errorf("files.txt is empty")
	}
	return list, sc.Err()
}

func fileSum(name string) string {
	f, err := os.Open(name)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Sync makes dir an exact copy of the feed directory sub (e.g. "apk/aarch64"):
// files already there with the right checksum are kept, the rest are
// downloaded and checked, files no longer listed are removed — also when
// the sync fails, so repeated failures cannot accumulate old and new
// packages on the flash. The total cap counts what is already in dir
// plus each download, checked from Content-Length before writing (the
// stream is capped at the remaining budget when the length is unknown).
func (c *Client) Sync(ctx context.Context, sub, dir string, logf func(string, ...any)) error {
	b, err := c.get(ctx, sub+"/files.txt", maxListBytes)
	if err != nil {
		return err
	}
	list, err := parseList(b)
	if err != nil {
		return err
	}
	// a pre-planted symlink at dir must not redirect the downloads
	// (kmvpn-upgrade prepares its 0700 directory the same way)
	if fi, err := os.Lstat(dir); err == nil && !fi.IsDir() {
		return fmt.Errorf("%s 不是目錄，拒絕下載到那裡", dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	keep := map[string]bool{"files.txt": true}
	for _, e := range list {
		keep[e.name] = true
	}
	// unlisted files go first, even if the sync then fails (listed
	// ones stay for the retry): counting a stale package toward the
	// total would fail this sync and only succeed on the next one
	if old, err := os.ReadDir(dir); err == nil {
		for _, f := range old {
			if !keep[f.Name()] {
				os.RemoveAll(filepath.Join(dir, f.Name()))
			}
		}
	}
	// files.txt itself lands in dir too: the PC installer uploads the
	// whole directory and the router-side script re-checks every file
	// against it there (it was missing, so that check could never pass)
	if err := os.WriteFile(filepath.Join(dir, "files.txt"), b, 0o644); err != nil {
		return err
	}
	var total int64
	if old, err := os.ReadDir(dir); err == nil {
		for _, f := range old {
			if fi, err := f.Info(); err == nil && fi.Mode().IsRegular() {
				total += fi.Size()
			}
		}
	}
	if total > maxSyncBytes {
		return fmt.Errorf("feed 目錄已有 %d bytes，超過總量上限 %d", total, maxSyncBytes)
	}
	for _, e := range list {
		dst := filepath.Join(dir, e.name)
		if fileSum(dst) == e.sum {
			continue
		}
		var oldSize int64
		if fi, err := os.Stat(dst); err == nil {
			oldSize = fi.Size()
		}
		logf("下載 %s", e.name)
		// the old file is still on disk while its replacement downloads,
		// so the budget is what is left next to everything present
		n, err := c.download(ctx, sub+"/"+e.name, dst, e.sum, maxSyncBytes-total)
		if err != nil {
			return err
		}
		total += n - oldSize
	}
	return nil
}

// download writes one feed file, at most maxFileBytes and at most budget
// (the sync total left), both checked before writing when the length is
// known and capped while streaming when it is not.
func (c *Client) download(ctx context.Context, name, dst, sum string, budget int64) (int64, error) {
	resp, err := c.open(ctx, name)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	// size first, before the file exists: an oversized package is
	// refused without writing a byte of it
	if resp.ContentLength > maxFileBytes {
		return 0, fmt.Errorf("%s: 太大（%d bytes，上限 %d），不下載", name, resp.ContentLength, maxFileBytes)
	}
	if resp.ContentLength > budget {
		return 0, fmt.Errorf("%s: %d bytes 會超過 feed 下載總量上限 %d，不下載", name, resp.ContentLength, maxSyncBytes)
	}
	limit := min(maxFileBytes, budget)
	tmp := dst + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return 0, err
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, h), io.LimitReader(resp.Body, limit+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > limit {
		err = fmt.Errorf("%s: 超過 %d bytes，不採用", name, limit)
	}
	if err == nil && hex.EncodeToString(h.Sum(nil)) != sum {
		err = fmt.Errorf("%s: checksum mismatch", name)
	}
	if err != nil {
		os.Remove(tmp)
		return 0, err
	}
	return n, os.Rename(tmp, dst)
}
