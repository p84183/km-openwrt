package feed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func server(t *testing.T, files map[string]string) *httptest.Server {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret" {
			http.NotFound(w, r)
			return
		}
		b, ok := files[strings.TrimPrefix(r.URL.Path, "/base/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, b)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestSync(t *testing.T) {
	files := map[string]string{
		"VERSION":         "1.2.3\n",
		"apk/x/a.apk":     "AAA",
		"apk/x/idx.adb":   "III",
		"apk/x/files.txt": sum("AAA") + "  a.apk\n" + sum("III") + "  idx.adb\n",
	}
	srv := server(t, files)
	c := &Client{URL: srv.URL + "/base/", Token: "secret", HTTP: srv.Client()}
	ctx := context.Background()

	if v, err := c.Version(ctx); err != nil || v != "1.2.3" {
		t.Fatalf("Version = %q, %v", v, err)
	}

	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "stale.apk"), []byte("x"), 0o644)
	var got []string
	logf := func(f string, a ...any) { got = append(got, fmt.Sprintf(f, a...)) }
	if err := c.Sync(ctx, "apk/x", dir, logf); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Errorf("downloads = %v", got)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "a.apk")); string(b) != "AAA" {
		t.Errorf("a.apk = %q", b)
	}
	// files.txt is kept in dir for the router-side re-check
	if b, _ := os.ReadFile(filepath.Join(dir, "files.txt")); string(b) != files["apk/x/files.txt"] {
		t.Errorf("files.txt = %q", b)
	}
	if _, err := os.Stat(filepath.Join(dir, "stale.apk")); err == nil {
		t.Error("stale.apk not removed")
	}

	// second run: nothing to download
	got = nil
	if err := c.Sync(ctx, "apk/x", dir, logf); err != nil || len(got) != 0 {
		t.Errorf("resync: %v %v", got, err)
	}

	// corrupted download is rejected and leaves no file
	files["apk/x/a.apk"] = "EVIL"
	os.Remove(filepath.Join(dir, "a.apk"))
	if err := c.Sync(ctx, "apk/x", dir, logf); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Errorf("want checksum error, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "a.apk")); err == nil {
		t.Error("corrupted a.apk kept")
	}

	// VERSION is shown in LuCI: anything but a version is refused
	files["VERSION"] = "<img src=x onerror=alert(1)>\n"
	if _, err := c.Version(ctx); err == nil || !strings.Contains(err.Error(), "格式") {
		t.Errorf("want format error, got %v", err)
	}
	files["VERSION"] = "0.3.3-12-gabcdef0\n"
	if v, err := c.Version(ctx); err != nil || v != "0.3.3-12-gabcdef0" {
		t.Errorf("Version = %q, %v", v, err)
	}

	// wrong token
	c.Token = "nope"
	if _, err := c.Version(ctx); err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("want 404, got %v", err)
	}
}

func TestAuthorizationHeaderOnlyWithToken(t *testing.T) {
	var got string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("Authorization")
		fmt.Fprint(w, "1.2.3\n")
	}))
	t.Cleanup(srv.Close)
	c := &Client{URL: srv.URL + "/base/", HTTP: srv.Client()}
	if _, err := c.Version(context.Background()); err != nil || got != "" {
		t.Errorf("empty token: Authorization %q, err %v", got, err)
	}
	c.Token = "secret"
	if _, err := c.Version(context.Background()); err != nil || got != "Bearer secret" {
		t.Errorf("set token: Authorization %q, err %v", got, err)
	}
}

func TestParseListRejectsPaths(t *testing.T) {
	for _, l := range []string{
		sum("a") + "  ../evil",
		sum("a") + "  sub/x",
		sum("a") + "  .hidden",
		"abc  x",
		// shell metacharacters: the installer puts names in a shell
		// command on the router, so these must never parse
		sum("a") + "  x;reboot",
		sum("a") + "  $(reboot).apk",
		sum("a") + "  x`reboot`",
		sum("a") + "  x'reboot'",
		sum("a") + `  x"reboot"`,
		sum("a") + "  x|reboot",
		sum("a") + "  x&reboot",
		sum("a") + "  -rf",
		// not a sha256
		"zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz  x.apk",
	} {
		if _, err := parseList([]byte(l)); err == nil {
			t.Errorf("accepted %q", l)
		}
	}
}

func TestParseListNormalizesUppercaseSum(t *testing.T) {
	list, err := parseList([]byte(strings.ToUpper(sum("a")) + "  x.apk\n"))
	if err != nil || len(list) != 1 || list[0].sum != sum("a") {
		t.Errorf("uppercase sum: %v %+v", err, list)
	}
}

func TestClientRefusesHTTP(t *testing.T) {
	c := &Client{URL: "http://example.com/feed", Token: "secret"}
	if _, err := c.Version(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "https") {
		t.Errorf("http feed accepted: %v", err)
	}
}

func TestSyncRefusesSymlinkDir(t *testing.T) {
	files := map[string]string{
		"apk/x/a.apk":     "AAA",
		"apk/x/files.txt": sum("AAA") + "  a.apk\n",
	}
	srv := server(t, files)
	c := &Client{URL: srv.URL + "/base/", Token: "secret", HTTP: srv.Client()}
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	os.Mkdir(victim, 0o755)
	link := filepath.Join(dir, "feed")
	if err := os.Symlink(victim, link); err != nil {
		t.Skip(err)
	}
	err := c.Sync(context.Background(), "apk/x", link, func(string, ...any) {})
	if err == nil {
		t.Fatal("sync into symlinked dir accepted")
	}
	if _, err := os.Stat(filepath.Join(victim, "a.apk")); !os.IsNotExist(err) {
		t.Errorf("download landed through the symlink: %v", err)
	}
}

func TestChannelURL(t *testing.T) {
	for _, c := range []struct{ base, channel, want string }{
		{"", "", DefaultURL},
		{"", "stable", DefaultURL},
		{"", "test", DefaultURL + "/test"},
		{"https://example.com/feed/", "stable", "https://example.com/feed"},
		{"https://example.com/feed/", "test", "https://example.com/feed/test"},
	} {
		got, err := ChannelURL(c.base, c.channel)
		if err != nil || got != c.want {
			t.Errorf("ChannelURL(%q, %q) = %q, %v; want %q", c.base, c.channel, got, err, c.want)
		}
	}
	for _, channel := range []string{"beta", "Test", "../test", "test/stable"} {
		if _, err := ChannelURL("", channel); err == nil {
			t.Errorf("ChannelURL channel %q accepted", channel)
		}
	}
}

// An oversized package is refused from its Content-Length before any
// byte is written; files.txt itself is count-capped.
func TestSyncRejectsOversizedPackage(t *testing.T) {
	old := maxFileBytes
	defer func() { maxFileBytes = old }()
	maxFileBytes = 8
	files := map[string]string{
		"apk/x/a.apk":     strings.Repeat("A", 100),
		"apk/x/files.txt": sum(strings.Repeat("A", 100)) + "  a.apk\n",
	}
	srv := server(t, files)
	c := &Client{URL: srv.URL + "/base/", Token: "secret", HTTP: srv.Client()}
	dir := t.TempDir()
	err := c.Sync(context.Background(), "apk/x", dir, func(string, ...any) {})
	if err == nil || !strings.Contains(err.Error(), "太大") {
		t.Fatalf("oversized package: %v", err)
	}
	for _, name := range []string{"a.apk", "a.apk.part"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s written for an oversized package", name)
		}
	}
	// a truncated files.txt is an error, not a shorter list
	files["apk/x/files.txt"] = strings.Repeat(sum("x")+"  x.apk\n", maxSyncFiles+1)
	if _, err := parseList([]byte(files["apk/x/files.txt"])); err == nil {
		t.Error("parseList accepted more than maxSyncFiles entries")
	}
	files["VERSION"] = strings.Repeat("1", maxVersionLen+1)
	if _, err := c.Version(context.Background()); err == nil {
		t.Error("oversized VERSION accepted")
	}
}

// The sync total is checked before writing, counts files already in the
// directory, and a failed sync still removes unlisted files so repeated
// failures cannot accumulate packages on the flash.
func TestSyncTotalCapAndFailureCleanup(t *testing.T) {
	oldFile, oldSync := maxFileBytes, maxSyncBytes
	defer func() { maxFileBytes, maxSyncBytes = oldFile, oldSync }()
	maxFileBytes, maxSyncBytes = 100, 170 // files.txt itself is 144 bytes
	a, b := strings.Repeat("A", 20), strings.Repeat("B", 20)
	files := map[string]string{
		"apk/x/a.apk":     a,
		"apk/x/b.apk":     b,
		"apk/x/files.txt": sum(a) + "  a.apk\n" + sum(b) + "  b.apk\n",
	}
	srv := server(t, files)
	c := &Client{URL: srv.URL + "/base/", Token: "secret", HTTP: srv.Client()}
	dir := t.TempDir()
	// a stale unlisted file bigger than the headroom must not eat the
	// budget: it is removed before the total is counted, so the first
	// sync already gets as far as a.apk
	os.WriteFile(filepath.Join(dir, "stale.apk"), []byte(strings.Repeat("x", 100)), 0o644)
	// a.apk (20) fits next to files.txt, b.apk would pass the total:
	// refused from Content-Length before a byte is written
	err := c.Sync(context.Background(), "apk/x", dir, func(string, ...any) {})
	if err == nil || !strings.Contains(err.Error(), "總量") {
		t.Fatalf("total cap: %v", err)
	}
	for _, name := range []string{"b.apk", "b.apk.part", "stale.apk"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s left after failed sync", name)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "a.apk")); err != nil {
		t.Errorf("downloaded a.apk removed on failure: %v", err)
	}
	// the kept a.apk counts toward the total on the next sync too:
	// raising the cap only enough for b.apk alone still refuses,
	// because a.apk + files.txt are already there
	maxSyncBytes = 180
	if err := c.Sync(context.Background(), "apk/x", dir, func(string, ...any) {}); err == nil {
		t.Fatal("existing files not counted toward the total")
	}
	maxSyncBytes = 200
	if err := c.Sync(context.Background(), "apk/x", dir, func(string, ...any) {}); err != nil {
		t.Fatalf("sync under the cap: %v", err)
	}
}
