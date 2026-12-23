package cnip

import (
	"bufio"
	"bytes"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/p84183/km-openwrt/internal/httpx"
)

// DefaultURL is the APNIC file the app downloads (km-android
// KmModel.getIpTable); its checksum is at DefaultURL + ".md5".
const DefaultURL = "https://ftp.apnic.net/apnic/stats/apnic/delegated-apnic-latest"

// UserAgent identifies kmvpn to APNIC, which answers Go's default
// "Go-http-client/1.1" with HTTP 429 for the full file.
var UserAgent = "kmvpn"

// MinNets rejects obviously broken downloads (the list has ~8800 networks).
const MinNets = 3000

// maxDownload caps the APNIC file (about 10 MB today) so a broken or
// hostile server cannot stream forever into the parser; the count cap
// (MaxNets) bounds what a well-formed file can turn into.
var maxDownload int64 = 32 << 20

// Updater keeps an online copy of the list, the way the app does
// (KmApplicationModel.initIPTable / RouteTableManager.processRemoteWebData):
// fetch the .md5 first and download the whole file only when it changed.
type Updater struct {
	URL       string       // APNIC delegated file; "" = DefaultURL
	Dest      string       // downloaded list, e.g. /etc/kmvpn/cn_ip.txt (flash)
	StateFile string       // last check, e.g. /var/run/kmvpn/cnip.json (RAM)
	Client    *http.Client // nil = http.DefaultClient
}

// State is what the last check found; LuCI shows it.
type State struct {
	Checked int64  `json:"checked"`           // unix time of the last check
	MD5     string `json:"md5,omitempty"`     // md5 of the APNIC file last seen
	Date    string `json:"date,omitempty"`    // APNIC date of Dest
	Count   int    `json:"count,omitempty"`   // networks in Dest
	Changed bool   `json:"changed,omitempty"` // the last check rewrote Dest
	Error   string `json:"error,omitempty"`
}

func (u *Updater) url() string {
	if u.URL != "" {
		return u.URL
	}
	return DefaultURL
}

func (u *Updater) client() *http.Client {
	// https only, redirects stay on the same host (httpx)
	return httpx.Client(u.Client, true)
}

// LoadState returns the last saved state (zero State if none).
func (u *Updater) LoadState() State {
	var st State
	if b, err := os.ReadFile(u.StateFile); err == nil {
		_ = json.Unmarshal(b, &st)
	}
	return st
}

func (u *Updater) saveState(st State) {
	if u.StateFile == "" {
		return
	}
	b, _ := json.Marshal(st)
	_ = os.MkdirAll(filepath.Dir(u.StateFile), 0o755)
	_ = writeAtomic(u.StateFile, b)
}

// Update checks APNIC and rewrites Dest when the mainland list changed.
// It returns the new list when Dest was rewritten, nil otherwise.
func (u *Updater) Update(ctx context.Context) (*List, State, error) {
	prev := u.LoadState()
	st := State{Checked: time.Now().Unix(), MD5: prev.MD5, Date: prev.Date, Count: prev.Count}
	l, err := u.update(ctx, prev, &st)
	if err != nil {
		st.Error = err.Error()
	}
	u.saveState(st)
	return l, st, err
}

func (u *Updater) update(ctx context.Context, prev State, st *State) (*List, error) {
	sum, err := u.fetchMD5(ctx)
	if err != nil {
		return nil, fmt.Errorf("下載 md5 失敗：%w", err)
	}
	if sum == prev.MD5 && fileExists(u.Dest) {
		return nil, nil // nothing new, like RouteTableManager.checkToUpdate
	}

	resp, err := u.get(ctx, u.url())
	if err != nil {
		return nil, fmt.Errorf("下載清單失敗：%w", err)
	}
	defer resp.Body.Close()
	if resp.ContentLength > maxDownload {
		return nil, fmt.Errorf("清單太大（%d bytes，上限 %d），不採用", resp.ContentLength, maxDownload)
	}
	h := md5.New()
	var got int64
	count := writerFunc(func(p []byte) (int, error) { got += int64(len(p)); return len(p), nil })
	l, err := ParseAPNIC(io.TeeReader(io.LimitReader(resp.Body, maxDownload+1), io.MultiWriter(h, count)), "CN")
	if got > maxDownload {
		return nil, fmt.Errorf("清單超過 %d bytes，不採用", maxDownload)
	}
	if err != nil {
		return nil, fmt.Errorf("解析清單失敗：%w", err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != sum {
		return nil, fmt.Errorf("清單 md5 不符（%s，應為 %s），可能下載不完整", got, sum)
	}
	if len(l.Nets) < MinNets {
		return nil, fmt.Errorf("清單只有 %d 筆，不採用", len(l.Nets))
	}
	st.MD5 = sum

	// rewrite the flash copy only when the networks changed, not just the date
	var buf bytes.Buffer
	_ = l.Write(&buf)
	if old, err := Load(u.Dest); err == nil && sameNets(old, l) {
		st.Date, st.Count = old.Date, len(old.Nets)
		return nil, nil
	}
	if err := os.MkdirAll(filepath.Dir(u.Dest), 0o755); err != nil {
		return nil, err
	}
	if err := writeAtomic(u.Dest, buf.Bytes()); err != nil {
		return nil, err
	}
	st.Date, st.Count, st.Changed = l.Date, len(l.Nets), true
	return l, nil
}

func (u *Updater) get(ctx context.Context, url string) (*http.Response, error) {
	if err := httpx.CheckURL(url); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	req.Header.Set("User-Agent", UserAgent)
	resp, err := httpx.Do(u.client(), req)
	if err != nil {
		cancel()
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		cancel()
		return nil, fmt.Errorf("HTTP %s", resp.Status)
	}
	resp.Body = &cancelBody{resp.Body, cancel}
	return resp, nil
}

type cancelBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b *cancelBody) Close() error { err := b.ReadCloser.Close(); b.cancel(); return err }

// fetchMD5 reads "MD5 (delegated-apnic-latest) = <hex>"; like the app, the
// last word is the checksum.
func (u *Updater) fetchMD5(ctx context.Context) (string, error) {
	resp, err := u.get(ctx, u.url()+".md5")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return "", err
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return "", errors.New("md5 檔案是空的")
	}
	sum := strings.ToLower(f[len(f)-1])
	if _, err := hex.DecodeString(sum); err != nil || len(sum) != 32 {
		return "", fmt.Errorf("md5 格式不對：%q", strings.TrimSpace(string(b)))
	}
	return sum, nil
}

func sameNets(a, b *List) bool {
	if len(a.spans) != len(b.spans) {
		return false
	}
	for i := range a.spans {
		if a.spans[i] != b.spans[i] {
			return false
		}
	}
	return true
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func writeAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	_, err = w.Write(data)
	if err == nil {
		err = w.Flush()
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// Pick returns the list to use: the downloaded one when it exists, parses,
// is large enough and is not older than the one shipped with the package
// (a package upgrade can bring a newer built-in list).
func Pick(downloaded, builtin string) (*List, string, error) {
	b, berr := Load(builtin)
	d, derr := Load(downloaded)
	if derr == nil && len(d.Nets) >= MinNets && (berr != nil || d.Date >= b.Date) {
		return d, downloaded, nil
	}
	if berr != nil {
		return nil, builtin, berr
	}
	return b, builtin, nil
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
