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
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	c := &Client{URL: srv.URL + "/base/", Token: "secret"}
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

func TestParseListRejectsPaths(t *testing.T) {
	for _, l := range []string{
		sum("a") + "  ../evil",
		sum("a") + "  sub/x",
		sum("a") + "  .hidden",
		"abc  x",
	} {
		if _, err := parseList([]byte(l)); err == nil {
			t.Errorf("accepted %q", l)
		}
	}
}
