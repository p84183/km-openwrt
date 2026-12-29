package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/p84183/km-openwrt/internal/api"
)

func formValues() url.Values {
	return url.Values{
		"router": {"192.168.1.1"}, "ssh_port": {"22"},
		"root_password": {"rootpw"},
		"account":       {"12345"}, "password": {"acctpw"},
		"line_id": {"7"}, "mode": {"smart"}, "enabled": {"on"},
		"kill_switch": {"on"}, "block_ipv6": {"on"}, "ntp_direct": {"on"},
	}
}

func TestFormConfig(t *testing.T) {
	c, err := formConfig(formValues(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.Router != "192.168.1.1" || c.SSHPort != 22 || c.RootPassword != "rootpw" || c.FeedToken != "" {
		t.Fatalf("config: %+v", c)
	}
	f := parseSettings(c.Settings)
	if !f.Enabled || f.Account != "12345" || f.Password != "acctpw" || f.LineID != 7 || f.Mode != "smart" ||
		!f.KillSwitch || f.DNSRedirect || !f.BlockIPv6 || !f.NTPDirect {
		t.Fatalf("settings: %+v", f)
	}
	var doc struct {
		Format          string `json:"format"`
		Version         int    `json:"version"`
		SecretsIncluded bool   `json:"secrets_included"`
		Settings        struct {
			Update struct {
				Token string `json:"token"`
			} `json:"update"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(c.Settings, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Format != "kmvpn-settings" || doc.Version != 1 || !doc.SecretsIncluded || doc.Settings.Update.Token != "" {
		t.Fatalf("settings doc: %+v", doc)
	}
	for name, mutate := range map[string]func(url.Values){
		"bad port":        func(v url.Values) { v.Set("ssh_port", "x") },
		"port range":      func(v url.Values) { v.Set("ssh_port", "70000") },
		"bad line":        func(v url.Values) { v.Set("line_id", "-1") },
		"bad mode":        func(v url.Values) { v.Set("mode", "bogus") },
		"no root":         func(v url.Values) { v.Set("root_password", "") },
		"enabled no acct": func(v url.Values) { v.Set("account", "") },
		"enabled no pw":   func(v url.Values) { v.Set("password", "") },
		"no router":       func(v url.Values) { v.Set("router", "") },
		"account letters": func(v url.Values) { v.Set("account", "123a5") },
		"account long":    func(v url.Values) { v.Set("account", "12345678901234567") },
		"line too big":    func(v url.Values) { v.Set("line_id", "2147483648") },
		"server too big":  func(v url.Values) { v.Set("line", "7-2147483648") },
	} {
		v := formValues()
		mutate(v)
		if _, err := formConfig(v, nil); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// The form has no feed token field: even a submitted one is
	// ignored, and none is stored in the settings either.
	v := formValues()
	v.Set("feed_token", "feedtok")
	c, err = formConfig(v, nil)
	if err != nil {
		t.Errorf("form with stray feed token: %v", err)
	} else if c.FeedToken != "" || strings.Contains(string(c.Settings), "feedtok") {
		t.Errorf("form stored a feed token: %+v %s", c, c.Settings)
	}
	// Disabled VPN needs no account.
	v = formValues()
	v.Del("enabled")
	v.Set("account", "")
	v.Set("password", "")
	if _, err := formConfig(v, nil); err != nil {
		t.Errorf("disabled without account: %v", err)
	}
	// A saved mode outside global/smart prefills as the default,
	// not a blank select the form cannot submit.
	if f := parseSettings(json.RawMessage(`{"settings":{"vpn":{"mode":"bogus"}}}`)); f.Mode != "smart" {
		t.Errorf("bogus saved mode: %q, want smart", f.Mode)
	}
	// Absent mode/enabled default to smart/on; explicitly saved
	// global/false win over those defaults.
	if f := parseSettings(json.RawMessage(`{"settings":{"vpn":{}}}`)); f.Mode != "smart" || !f.Enabled {
		t.Errorf("absent mode/enabled: %+v, want smart/true", f)
	}
	if f := parseSettings(json.RawMessage(`{"settings":{"vpn":{"mode":"global","enabled":false}}}`)); f.Mode != "global" || f.Enabled {
		t.Errorf("saved global/false: %+v, want global/false", f)
	}
}

func TestFormConfigSecretReuse(t *testing.T) {
	saved, err := formConfig(formValues(), nil)
	if err != nil {
		t.Fatal(err)
	}
	// Both passwords are prefilled, so the form submits them
	// as-is. A saved feed token (CLI config) is dropped, never
	// reused by the form.
	saved.FeedToken = "savedtok"
	blank := formValues()
	blank.Set("root_password_prefilled", "1")
	blank.Set("password_prefilled", "1")
	c, err := formConfig(blank, saved)
	if err != nil {
		t.Fatal(err)
	}
	if c.RootPassword != "rootpw" || c.FeedToken != "" || strings.Contains(string(c.Settings), "savedtok") ||
		parseSettings(c.Settings).Password != "acctpw" {
		t.Fatalf("prefilled: %+v %s", c, c.Settings)
	}
	// Clearing the prefilled KM password means not using the saved
	// one: blank is an error while VPN is enabled, never a reuse.
	clearedPw := formValues()
	clearedPw.Set("password", "")
	if _, err := formConfig(clearedPw, saved); err == nil {
		t.Error("cleared KM password reused the saved one")
	}
	// Clearing the prefilled root password means not using the saved
	// one: blank is an error, never a reuse, even for the same router.
	cleared := formValues()
	cleared.Set("root_password", "")
	if _, err := formConfig(cleared, saved); err == nil {
		t.Error("cleared root password reused the saved one")
	}
	// An untouched prefilled root password must not follow the form
	// to a different router or port; typing it (no marker) is the
	// user's own choice and stays allowed.
	for name, mutate := range map[string]func(url.Values){
		"router": func(v url.Values) { v.Set("router", "192.168.2.1") },
		"port":   func(v url.Values) { v.Set("ssh_port", "2222") },
	} {
		other := formValues()
		mutate(other)
		other.Set("root_password_prefilled", "1")
		if _, err := formConfig(other, saved); err == nil {
			t.Errorf("prefilled root password carried to another %s", name)
		}
		other.Del("root_password_prefilled")
		if _, err := formConfig(other, saved); err != nil {
			t.Errorf("typed root password for another %s: %v", name, err)
		}
	}
	// A stale tab's untouched prefill is refused once another tab has
	// saved a newer password — even if its router was edited to match
	// the newer saved config, and on the same router (no overwrite).
	for name, router := range map[string]string{
		"router changed to the newer saved one": "192.168.2.1",
		"same router":                           "192.168.1.1",
	} {
		newerValues := formValues()
		newerValues.Set("router", router)
		newerValues.Set("root_password", "newpw")
		newer, err := formConfig(newerValues, nil)
		if err != nil {
			t.Fatal(err)
		}
		stale := formValues() // still holds the old prefill, rootpw
		stale.Set("router", router)
		stale.Set("root_password_prefilled", "1")
		if _, err := formConfig(stale, newer); err == nil || !strings.Contains(err.Error(), "清空") {
			t.Errorf("stale prefilled root password accepted (%s): %v", name, err)
		}
	}
	// An untouched prefilled KM password must not follow the form
	// to a different account; typing it (no marker) stays allowed.
	other := formValues()
	other.Set("account", "99999")
	other.Set("password_prefilled", "1")
	if _, err := formConfig(other, saved); err == nil {
		t.Error("prefilled KM password carried to another account")
	}
	other.Del("password_prefilled")
	if _, err := formConfig(other, saved); err != nil {
		t.Errorf("typed KM password for another account: %v", err)
	}
	// A stale tab's untouched KM prefill is refused once another
	// tab has saved a newer password for the same account.
	newerValues := formValues()
	newerValues.Set("password", "newpw")
	newer, err := formConfig(newerValues, nil)
	if err != nil {
		t.Fatal(err)
	}
	stale := formValues() // still holds the old prefill, acctpw
	stale.Set("password_prefilled", "1")
	if _, err := formConfig(stale, newer); err == nil || !strings.Contains(err.Error(), "清空") {
		t.Errorf("stale prefilled KM password accepted: %v", err)
	}
}

func TestConfigBytes(t *testing.T) {
	c, err := formConfig(formValues(), nil)
	if err != nil {
		t.Fatal(err)
	}
	with, err := configBytes(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"rootpw", "acctpw"} {
		if !strings.Contains(string(with), secret) {
			t.Errorf("saved file missing %s", secret)
		}
	}
	if strings.Contains(string(with), "feed_token") || strings.Contains(string(with), `"token"`) {
		t.Errorf("saved file carries a feed token: %s", with)
	}
	// The saved file is a CLI config: loadConfig accepts it.
	path := writeConfig(t, string(with))
	loaded, err := loadConfig(path)
	if err != nil {
		t.Fatalf("saved config does not load: %v", err)
	}
	if loaded.FeedToken != "" || loaded.RootPassword != "rootpw" {
		t.Fatalf("loaded: %+v", loaded)
	}
}

func TestSaveConfigPerms(t *testing.T) {
	c, err := formConfig(formValues(), nil)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "kmvpn-installer.json")
	if err := os.WriteFile(path, []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := saveConfig(path, c); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Fatalf("mode %o, want 600", st.Mode().Perm())
		}
	}
	if _, err := loadConfig(path); err != nil {
		t.Fatal(err)
	}
}

func stubInstall(c *config, password, knownHosts string, out io.Writer, confirm func(string, string) bool) error {
	fmt.Fprintln(out, "stub install")
	if confirm != nil && !confirm("192.168.1.1:22", "SHA256:stubfingerprint") {
		return fmt.Errorf("rejected")
	}
	fmt.Fprintln(out, "VPN 已連線")
	return nil
}

func newTestWeb(t *testing.T, configPath string) (*webServer, *httptest.Server) {
	t.Helper()
	w, err := newWebServer(filepath.Join(t.TempDir(), "known-hosts"), configPath, stubInstall)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(w.handler())
	t.Cleanup(srv.Close)
	return w, srv
}

func postForm(t *testing.T, url string, v url.Values) (int, map[string]any) {
	t.Helper()
	resp, err := http.PostForm(url, v)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, body
}

func TestWebTokenAndHostGuards(t *testing.T) {
	w, srv := newTestWeb(t, filepath.Join(t.TempDir(), "kmvpn-installer.json"))
	for _, path := range []string{"/", "/wrongtoken/", "/" + w.token + "x/"} {
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", path, resp.StatusCode)
		}
	}
	req, _ := http.NewRequest("GET", srv.URL+"/"+w.token+"/", nil)
	req.Host = "evil.example.com"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("foreign Host: %d, want 403", resp.StatusCode)
	}
	// Cross-site POST (Origin mismatch) is refused even with the token.
	req, _ = http.NewRequest("POST", srv.URL+"/"+w.token+"/install", strings.NewReader(formValues().Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://evil.example.com")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("cross-origin POST: %d, want 403", resp.StatusCode)
	}
}

func TestWebInstallFlowAndHostKey(t *testing.T) {
	w, srv := newTestWeb(t, filepath.Join(t.TempDir(), "kmvpn-installer.json"))
	base := srv.URL + "/" + w.token + "/"
	if code, _ := postForm(t, base+"install", formValues()); code != http.StatusAccepted {
		t.Fatalf("install: %d", code)
	}
	// Wait for the host-key confirmation to be pending, then confirm.
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := http.Get(base + "status")
		if err != nil {
			t.Fatal(err)
		}
		var st map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&st)
		resp.Body.Close()
		if hk, ok := st["host_key"].(map[string]any); ok {
			if hk["fingerprint"] != "SHA256:stubfingerprint" {
				t.Fatalf("host_key: %v", hk)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("host key never pending: %v", st)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if code, _ := postForm(t, base+"hostkey", url.Values{"confirm": {"1"}}); code != http.StatusOK {
		t.Fatalf("hostkey confirm: %d", code)
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		resp, _ := http.Get(base + "status")
		var st map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&st)
		resp.Body.Close()
		if st["done"] == true {
			if st["success"] != true {
				t.Fatalf("status: %v", st)
			}
			log := fmt.Sprint(st["log"])
			if !strings.Contains(log, "SHA256:stubfingerprint") || !strings.Contains(log, "VPN 已連線") {
				t.Fatalf("log: %s", log)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("install never done: %v", st)
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Validation errors come back as JSON, not a crash.
	bad := formValues()
	bad.Set("mode", "bogus")
	if code, body := postForm(t, base+"install", bad); code != http.StatusBadRequest || body["error"] == nil {
		t.Fatalf("bad form: %d %v", code, body)
	}
}

func TestWebPrefillSaveOverwriteAndCorrupt(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "kmvpn-installer.json")
	c, err := formConfig(formValues(), nil)
	if err != nil {
		t.Fatal(err)
	}
	c.FeedURL = "https://example.com/feed"
	if err := saveConfig(path, c); err != nil {
		t.Fatal(err)
	}
	// A CLI-written feed_token in the file must not reach the page
	// or survive a form save.
	rawFile, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(rawFile),
		`"router"`, `"feed_token": "feedtok", "router"`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	w, srv := newTestWeb(t, path)
	base := srv.URL + "/" + w.token + "/"

	// The page itself never contains the saved secrets.
	resp, err := http.Get(base)
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if got := resp.Header.Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("Referrer-Policy %q, want no-referrer", got)
	}
	// Prefill returns both passwords (to prefill their fields) but
	// never a saved feed token.
	resp, err = http.Get(base + "prefill")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	for _, secret := range []string{"rootpw", "acctpw", "feedtok"} {
		if strings.Contains(string(page), secret) {
			t.Errorf("secret %s leaked into the page source", secret)
		}
	}
	if strings.Contains(string(raw), "feedtok") {
		t.Errorf("feed token leaked to prefill")
	}
	var pre map[string]any
	if err := json.Unmarshal(raw, &pre); err != nil {
		t.Fatal(err)
	}
	if pre["router"] != "192.168.1.1" || pre["account"] != "12345" || pre["mode"] != "smart" ||
		pre["root_password"] != "rootpw" || pre["password"] != "acctpw" || pre["has_feed_token"] != nil ||
		pre["feed_url"] != "https://example.com/feed" || pre["config_exists"] != true {
		t.Fatalf("prefill: %v", pre)
	}

	// Saving over the existing file needs explicit overwrite.
	v := formValues()
	if code, body := postForm(t, base+"save", v); code != http.StatusConflict || body["exists"] != true {
		t.Fatalf("save without overwrite: %d %v", code, body)
	}
	v.Set("overwrite", "1")
	if code, _ := postForm(t, base+"save", v); code != http.StatusOK {
		t.Fatalf("save with overwrite: %d", code)
	}

	// A corrupt config is reported, and the form can overwrite it.
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	w2, srv2 := newTestWeb(t, path)
	base2 := srv2.URL + "/" + w2.token + "/"
	resp, err = http.Get(base2 + "prefill")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	pre = nil
	if err := json.Unmarshal(raw, &pre); err != nil {
		t.Fatal(err)
	}
	if pre["load_error"] == "" || pre["load_error"] == nil || pre["config_exists"] != true {
		t.Fatalf("corrupt prefill: %v", pre)
	}
	v2 := formValues()
	v2.Set("overwrite", "1")
	if code, _ := postForm(t, base2+"save", v2); code != http.StatusOK {
		t.Fatalf("overwrite corrupt: %d", code)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"rootpw", "acctpw"} {
		if !strings.Contains(string(b), secret) {
			t.Fatalf("saved file missing %s", secret)
		}
	}
	if strings.Contains(string(b), "feedtok") {
		t.Fatalf("form save kept the CLI feed token: %s", b)
	}

	// That saved file must reopen in the form: fields prefill, both
	// passwords included, and it is not reported as corrupt.
	if _, err := loadConfig(path); err != nil {
		t.Fatalf("CLI loadConfig refused the saved file: %v", err)
	}
	w3, srv3 := newTestWeb(t, path)
	resp, err = http.Get(srv3.URL + "/" + w3.token + "/prefill")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	pre = nil
	if err := json.Unmarshal(raw, &pre); err != nil {
		t.Fatal(err)
	}
	if pre["load_error"] != "" || pre["router"] != "192.168.1.1" || pre["account"] != "12345" ||
		pre["mode"] != "smart" || pre["line_id"] != float64(7) ||
		pre["root_password"] != "rootpw" || pre["password"] != "acctpw" || pre["has_feed_token"] != nil {
		t.Fatalf("reopen prefill: %v", pre)
	}
}

// Saving keeps this submit's secrets in memory: a later submit
// carrying them as untouched prefills is accepted against the
// secret just typed, not an older saved one. Covers both the
// first-ever save and changing secrets over an old save.
func TestWebSaveKeepsMemorySecrets(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kmvpn-installer.json")
	w, srv := newTestWeb(t, path)
	base := srv.URL + "/" + w.token + "/"
	for _, secrets := range [][2]string{
		{"rootpw", "acctpw"},
		{"newroot", "newacct"},
	} {
		v := formValues()
		v.Set("root_password", secrets[0])
		v.Set("password", secrets[1])
		v.Set("overwrite", "1")
		if code, body := postForm(t, base+"save", v); code != http.StatusOK {
			t.Fatalf("save %v: %d %v", secrets, code, body)
		}
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range secrets {
			if !strings.Contains(string(b), s) {
				t.Fatalf("saved file missing %s", s)
			}
		}
		// Both passwords submitted as untouched prefills of the
		// ones just saved: saving again writes exactly those back.
		blank := formValues()
		blank.Set("root_password", secrets[0])
		blank.Set("root_password_prefilled", "1")
		blank.Set("password", secrets[1])
		blank.Set("password_prefilled", "1")
		blank.Set("overwrite", "1")
		if code, body := postForm(t, base+"save", blank); code != http.StatusOK {
			t.Fatalf("prefilled save %v: %d %v", secrets, code, body)
		}
		b, err = os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range secrets {
			if !strings.Contains(string(b), s) {
				t.Fatalf("prefilled save lost %s: %s", s, b)
			}
		}
	}
}

// The page sends its state to /draft as the user types; prefill
// hands it back so a refresh restores it, passwords included
// (memory only). Unknown fields are dropped.
func TestWebDraft(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kmvpn-installer.json")
	w, srv := newTestWeb(t, path)
	base := srv.URL + "/" + w.token + "/"
	v := formValues()
	v.Set("router", "10.0.0.5")
	v.Set("line", "7-3")
	v.Set("bogus", "x")
	if code, body := postForm(t, base+"draft", v); code != http.StatusOK {
		t.Fatalf("draft: %d %v", code, body)
	}
	resp, err := http.Get(base + "prefill")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var pre struct {
		Draft map[string]string `json:"draft"`
	}
	if err := json.Unmarshal(raw, &pre); err != nil {
		t.Fatal(err)
	}
	if pre.Draft["router"] != "10.0.0.5" || pre.Draft["line"] != "7-3" ||
		pre.Draft["password"] != "acctpw" || pre.Draft["bogus"] != "" {
		t.Fatalf("draft prefill: %v", pre.Draft)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("draft wrote a file: %v", err)
	}
}

func TestLogWriterTruncatesLongLines(t *testing.T) {
	w := &webServer{}
	_, _ = (&logWriter{w}).Write([]byte(strings.Repeat("x", 2000) + "\nshort\n"))
	if len(w.log) != 2 || len([]rune(w.log[0])) != 1000 || w.log[1] != "short" {
		t.Fatalf("log lines: %d %q", len(w.log), w.log)
	}
}

// runWeb binds loopback only and the close endpoint stops it.
func TestRunWebLoopbackAndClose(t *testing.T) {
	t.Chdir(t.TempDir())
	out := &lockedBuffer{}
	done := make(chan error, 1)
	go func() { done <- runWeb(filepath.Join(t.TempDir(), "known-hosts"), out) }()
	deadline := time.Now().Add(5 * time.Second)
	var base string
	for base == "" {
		for _, field := range strings.Fields(out.String()) {
			if strings.HasPrefix(field, "http://") {
				base = field
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("no URL printed: %q", out.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	if host, _, _ := net.SplitHostPort(u.Host); host != "127.0.0.1" {
		t.Fatalf("bound to %s, want 127.0.0.1", u.Host)
	}
	resp, err := http.Get(base)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("form: %d", resp.StatusCode)
	}
	if code, _ := postForm(t, base+"close", url.Values{}); code != http.StatusOK {
		t.Fatalf("close: %d", code)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runWeb did not stop after close")
	}
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestFormConfigLineSelection(t *testing.T) {
	// Country pick: line_id set, server_id 0 (any line, like LuCI).
	v := formValues()
	v.Del("line_id")
	v.Set("line", "7")
	c, err := formConfig(v, nil)
	if err != nil {
		t.Fatal(err)
	}
	if f := parseSettings(c.Settings); f.LineID != 7 || f.ServerID != 0 {
		t.Fatalf("country pick: %+v", f)
	}
	// Specific server pick.
	v.Set("line", "7-108")
	c, err = formConfig(v, nil)
	if err != nil {
		t.Fatal(err)
	}
	if f := parseSettings(c.Settings); f.LineID != 7 || f.ServerID != 108 {
		t.Fatalf("server pick: %+v", f)
	}
	// Automatic.
	v.Set("line", "0")
	c, err = formConfig(v, nil)
	if err != nil {
		t.Fatal(err)
	}
	if f := parseSettings(c.Settings); f.LineID != 0 || f.ServerID != 0 {
		t.Fatalf("automatic: %+v", f)
	}
	// Manual fallback inputs.
	v.Del("line")
	v.Set("line_id", "3")
	v.Set("server_id", "9")
	c, err = formConfig(v, nil)
	if err != nil {
		t.Fatal(err)
	}
	if f := parseSettings(c.Settings); f.LineID != 3 || f.ServerID != 9 {
		t.Fatalf("manual: %+v", f)
	}
	for _, bad := range []string{"x", "1-2-3", "-1", "1-x"} {
		v := formValues()
		v.Set("line", bad)
		if _, err := formConfig(v, nil); err == nil {
			t.Errorf("line %q accepted", bad)
		}
	}
}

func TestWebLines(t *testing.T) {
	w, srv := newTestWeb(t, filepath.Join(t.TempDir(), "kmvpn-installer.json"))
	// Stub the API answer (Account=0 fetch, no password involved).
	calls := 0
	w.fetchLines = func(ctx context.Context) ([]api.Line, error) {
		calls++
		return []api.Line{
			{LineID: 1, LineName: "深圳", LineImage: "CN", Servers: []api.Server{{LineServerID: 108}}},
			{LineID: 2, LineName: "香港", LineImage: "HK", Servers: []api.Server{{LineServerID: 101, ServerName: "HK-1"}}},
		}, nil
	}
	base := srv.URL + "/" + w.token + "/"
	for i := 0; i < 2; i++ { // second hit is the cache
		resp, err := http.Get(base + "lines")
		if err != nil {
			t.Fatal(err)
		}
		var body struct {
			Lines []struct {
				LineID  int    `json:"line_id"`
				Name    string `json:"name"`
				Country string `json:"country"`
				Servers []struct {
					ServerID int    `json:"server_id"`
					Name     string `json:"name"`
				} `json:"servers"`
			} `json:"lines"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || len(body.Lines) != 2 ||
			body.Lines[0].Name != "深圳" || body.Lines[0].Country != "CN" ||
			body.Lines[0].Servers[0].ServerID != 108 || body.Lines[0].Servers[0].Name != "線路 1" ||
			body.Lines[1].Servers[0].Name != "HK-1" {
			t.Fatalf("lines: %d %+v", resp.StatusCode, body)
		}
	}
	if calls != 1 {
		t.Fatalf("fetch calls %d, want 1 (cached)", calls)
	}
	// Without the token the list is not served either.
	resp, err := http.Get(srv.URL + "/lines")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("no-token lines: %d", resp.StatusCode)
	}
}

func TestWebLinesFetchFailure(t *testing.T) {
	w, srv := newTestWeb(t, filepath.Join(t.TempDir(), "kmvpn-installer.json"))
	w.fetchLines = func(ctx context.Context) ([]api.Line, error) {
		return nil, fmt.Errorf("dial tcp: no route")
	}
	resp, err := http.Get(srv.URL + "/" + w.token + "/lines")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(fmt.Sprint(body["error"]), "抓取線路失敗") {
		t.Fatalf("failure: %d %v", resp.StatusCode, body)
	}
	// Manual entry still works after a failed fetch.
	v := formValues() // carries manual line_id=7
	if _, err := formConfig(v, nil); err != nil {
		t.Fatal(err)
	}
}

// A hand-written file with only the router and feed token (no settings
// block) prefills the form instead of being called corrupt; the form
// drops the token (CLI-only now). The CLI still needs settings.
func TestWebPrefillTokenOnlyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kmvpn-installer.json")
	if err := os.WriteFile(path, []byte(`{"router":"192.168.8.1","feed_token":"savedtok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	w, _ := newTestWeb(t, path)
	p := w.prefill()
	if p["load_error"] != "" || p["router"] != "192.168.8.1" || p["has_feed_token"] != nil || p["mode"] != "smart" || p["enabled"] != true {
		t.Fatalf("prefill: %v", p)
	}
	v := formValues()
	v.Set("router", "192.168.8.1")
	c, err := formConfig(v, w.saved)
	if err != nil {
		t.Fatal(err)
	}
	if c.FeedToken != "" || strings.Contains(string(c.Settings), "savedtok") || len(c.Settings) == 0 {
		t.Fatalf("config: token dropped=%v settings=%s", c.FeedToken == "", c.Settings)
	}
	if _, err := loadConfig(path); err == nil {
		t.Fatal("CLI accepted a config without settings")
	}
	// Same for a token carried only in settings.update.token: the
	// CLI derives it, the form drops it.
	settingsPath := writeConfig(t, `{"router":"192.168.8.1","settings":{"format":"kmvpn-settings","version":1,"secrets_included":true,"settings":{"vpn":{},"update":{"token":"settingstok"}}}}`)
	saved, err := parseConfig(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateConfig(saved, false); err != nil || saved.FeedToken != "settingstok" {
		t.Fatalf("saved: token=%q err=%v", saved.FeedToken, err)
	}
	c, err = formConfig(v, saved)
	if err != nil {
		t.Fatal(err)
	}
	if c.FeedToken != "" || strings.Contains(string(c.Settings), "settingstok") {
		t.Fatalf("form kept settings token: %+v %s", c, c.Settings)
	}
}

// "查詢剩餘流量": the form's password, else the saved token of the same
// account, on the saved api_url; failures come back as the server's text.
func TestWebQuota(t *testing.T) {
	w, srv := newTestWeb(t, filepath.Join(t.TempDir(), "kmvpn-installer.json"))
	apiSrv := httptest.NewTLSServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch {
		case r.URL.Path == "/Member/Login" && q.Get("LoginPwd") == "pw":
			fmt.Fprint(rw, `{"Status":1,"Data":{"Account":12345,"Token":"tk"}}`)
		case r.URL.Path == "/Member/GetLeftDayAndData" && q.Get("Token") == "tk":
			fmt.Fprint(rw, `{"Status":1,"Data":{"LeftDayStr":"30天","LeftDataStr":"9.5GB"}}`)
		case r.URL.Path == "/Member/Login":
			fmt.Fprint(rw, `{"Status":0,"Msg":"密碼錯誤"}`)
		default:
			fmt.Fprint(rw, `{"Status":0,"Msg":"登入已失效"}`)
		}
	}))
	defer apiSrv.Close()
	var gotURL string
	old := newAPI
	defer func() { newAPI = old }()
	newAPI = func(apiURL string) *api.Client {
		gotURL = apiURL
		a := api.New(apiSrv.URL, false, 2, "zh_tw", "1.9")
		a.HTTP = apiSrv.Client()
		return a
	}
	quota := func(account, password string) (int, map[string]any) {
		return postForm(t, srv.URL+"/"+w.token+"/quota", url.Values{"account": {account}, "password": {password}})
	}
	if code, b := quota("12345", "pw"); code != http.StatusOK || b["LeftDayStr"] != "30天" || b["LeftDataStr"] != "9.5GB" {
		t.Fatalf("ok: %d %v", code, b)
	}
	if code, b := quota("12345", "bad"); code != http.StatusBadGateway || b["error"] != "登入失敗：密碼錯誤" {
		t.Fatalf("bad password: %d %v", code, b)
	}
	if code, b := quota("12345", ""); code != http.StatusBadRequest {
		t.Fatalf("no password: %d %v", code, b)
	}
	// token-only settings file: its token for its account, its api_url
	w.saved = &config{Settings: []byte(`{"format":"kmvpn-settings","version":1,"secrets_included":true,"settings":{"vpn":{"account":"12345","token":"tk","api_url":"https://api.example"}}}`)}
	if code, b := quota("12345", ""); code != http.StatusOK || gotURL != "https://api.example" {
		t.Fatalf("token: %d %v %s", code, b, gotURL)
	}
	if code, _ := quota("999", ""); code != http.StatusBadRequest {
		t.Fatalf("other account used the saved token: %d", code)
	}
	// the page shows the installer's version
	resp, err := http.Get(srv.URL + "/" + w.token + "/")
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(page), "<title>kmvpn 安裝器 "+version+"</title>") {
		t.Fatal("version not on the page")
	}
}
