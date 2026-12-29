package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/p84183/km-openwrt/internal/api"
	"github.com/p84183/km-openwrt/internal/feed"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const settingsDoc = `{"format":"kmvpn-settings","version":1,"secrets_included":true,"settings":{"vpn":{"enabled":true,"account":"12345","password":"pw"},"update":{"token":"feed-tok"}}}`

func TestLoadConfig(t *testing.T) {
	c, err := loadConfig(writeConfig(t, `{"router":"192.168.1.1","settings":`+settingsDoc+`}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.SSHPort != 22 || c.FeedToken != "feed-tok" {
		t.Fatalf("defaults/token fallback: %+v", c)
	}
	for name, body := range map[string]string{
		"unknown field": `{"router":"192.168.1.1","bogus":1,"settings":` + settingsDoc + `}`,
		"no router":     `{"settings":` + settingsDoc + `}`,
		"bad port":      `{"router":"192.168.1.1","ssh_port":70000,"feed_token":"t","settings":` + settingsDoc + `}`,
		"no settings":   `{"router":"192.168.1.1","feed_token":"t"}`,
		"http feed":     `{"router":"192.168.1.1","feed_url":"http://example.com/feed","feed_token":"t","settings":` + settingsDoc + `}`,
		"feed userinfo": `{"router":"192.168.1.1","feed_url":"https://user:pass@example.com/feed","feed_token":"t","settings":` + settingsDoc + `}`,
		"feed no host":  `{"router":"192.168.1.1","feed_url":"https:///feed","feed_token":"t","settings":` + settingsDoc + `}`,
	} {
		if _, err := loadConfig(writeConfig(t, body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestLoadConfigNoFeedToken(t *testing.T) {
	// the default feed is public: no feed_token and no
	// settings.update.token is a usable config (settings still
	// required, see "no settings" above)
	c, err := loadConfig(writeConfig(t, `{"router":"192.168.1.1","settings":{"format":"kmvpn-settings","version":1,"secrets_included":false,"settings":{}}}`))
	if err != nil || c.FeedToken != "" {
		t.Fatalf("no-token config: %+v, %v", c, err)
	}
}

func TestLoadConfigHTTPSFeed(t *testing.T) {
	if _, err := loadConfig(writeConfig(t, `{"router":"192.168.1.1","feed_url":"https://example.com/feed","feed_token":"t","settings":`+settingsDoc+`}`)); err != nil {
		t.Fatal(err)
	}
}

func TestLoadConfigChannel(t *testing.T) {
	// no channel (version 1 settings): stable, the feed root
	c, err := loadConfig(writeConfig(t, `{"router":"192.168.1.1","settings":`+settingsDoc+`}`))
	if err != nil || !strings.HasSuffix(c.feedURL(), "/contents") {
		t.Fatalf("stable feedURL = %q, %v", c.feedURL(), err)
	}
	// settings.update.channel=test downloads from test/ (and the same
	// document stores the channel on the router)
	testDoc := `{"format":"kmvpn-settings","version":2,"secrets_included":true,"settings":{"update":{"token":"feed-tok","channel":"test"}}}`
	c, err = loadConfig(writeConfig(t, `{"router":"192.168.1.1","feed_url":"https://example.com/feed/","settings":`+testDoc+`}`))
	if err != nil || c.feedURL() != "https://example.com/feed/test" {
		t.Fatalf("test feedURL = %q, %v", c.feedURL(), err)
	}
	// anything the router would refuse fails here, before the
	// channel picks a download source: unknown channel, a channel
	// in a version 1 file, an unknown version, a non-string channel
	for name, doc := range map[string]string{
		"unknown channel": `{"format":"kmvpn-settings","version":2,"secrets_included":true,"settings":{"update":{"token":"t","channel":"beta"}}}`,
		"channel in v1":   `{"format":"kmvpn-settings","version":1,"secrets_included":true,"settings":{"update":{"token":"t","channel":"test"}}}`,
		"version 3":       `{"format":"kmvpn-settings","version":3,"secrets_included":true,"settings":{"update":{"token":"t","channel":"test"}}}`,
		"channel not str": `{"format":"kmvpn-settings","version":2,"secrets_included":true,"settings":{"update":{"token":"t","channel":1}}}`,
		"empty channel":   `{"format":"kmvpn-settings","version":2,"secrets_included":true,"settings":{"update":{"token":"t","channel":""}}}`,
	} {
		if _, err := loadConfig(writeConfig(t, `{"router":"192.168.1.1","settings":`+doc+`}`)); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	// web prefill (forInstall=false): a token-only file has no
	// settings to parse and is stable, but settings that are
	// present still get the full channel validation above
	c, err = parseConfig(writeConfig(t, `{"router":"192.168.1.1","feed_token":"t"}`))
	if err != nil || validateConfig(c, false) != nil || c.channel != "stable" {
		t.Fatalf("token-only prefill: channel=%q err=%v", c.channel, err)
	}
	c, err = parseConfig(writeConfig(t, `{"router":"192.168.1.1","settings":{"format":"kmvpn-settings","version":2,"secrets_included":true,"settings":{"update":{"token":"t","channel":"beta"}}}}`))
	if err != nil || validateConfig(c, false) == nil {
		t.Fatal("prefill accepted an unknown channel")
	}
}

func TestFeedArch(t *testing.T) {
	for distrib, want := range map[string]string{
		"mipsel_24kc": "mipsel", "mips_24kc": "mips", "aarch64_cortex-a53": "aarch64",
		"x86_64": "x86_64", "i386_pentium4": "i386", "arm_cortex-a7_neon-vfpv4": "armv7",
		"arm_arm926ej-s": "armv5",
	} {
		if got, err := feedArch(distrib); err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", distrib, got, err, want)
		}
	}
	for _, distrib := range []string{"arm_fa526", "riscv64", ""} {
		if _, err := feedArch(distrib); err == nil {
			t.Errorf("%s: accepted", distrib)
		}
	}
}

func TestSameVersion(t *testing.T) {
	for _, pair := range [][2]string{
		{"0.3.8", "0.3.8"}, {"0.3.8-5-gabc123", "0.3.8_p5-r0"}, {"0.3.8-5-gabc123", "0.3.8-5"},
	} {
		if !sameVersion(pair[0], pair[1]) {
			t.Errorf("%q vs %q: not same", pair[0], pair[1])
		}
	}
	for _, pair := range [][2]string{
		{"0.3.8", "0.3.9"}, {"", "0.3.8"}, {"dev", "0.3.8"}, {"0.3.8", "0.3.8-1-gabc123"},
	} {
		if sameVersion(pair[0], pair[1]) {
			t.Errorf("%q vs %q: same", pair[0], pair[1])
		}
	}
}

func TestNewerVersion(t *testing.T) {
	if !newerVersion("0.3.9", "0.3.8") || newerVersion("0.3.8", "0.3.9") || newerVersion("0.3.8-5", "0.3.8_p5-r0") {
		t.Fatal("newerVersion wrong")
	}
}

func TestHostKeys(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "known-hosts")
	cb := (&hostKeys{path: path}).callback("192.168.1.1:22")
	if err := cb("", nil, signer.PublicKey()); err != nil {
		t.Fatalf("first sight: %v", err)
	}
	if err := cb("", nil, signer.PublicKey()); err != nil {
		t.Fatalf("second sight: %v", err)
	}
	_, priv2, _ := ed25519.GenerateKey(rand.Reader)
	signer2, _ := ssh.NewSignerFromKey(priv2)
	if err := cb("", nil, signer2.PublicKey()); err == nil {
		t.Fatal("changed host key accepted")
	}
}

// The web form's confirm runs before anything is recorded:
// rejecting must leave no known-hosts entry (and the password is
// never sent, as auth follows the callback), accepting records it.
func TestHostKeysConfirm(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(priv)
	for _, accept := range []bool{false, true} {
		path := filepath.Join(t.TempDir(), "known-hosts")
		var gotAddr, gotFP string
		h := &hostKeys{path: path, confirm: func(addr, fp string) bool {
			gotAddr, gotFP = addr, fp
			return accept
		}}
		err := h.callback("192.168.1.1:22")("", nil, signer.PublicKey())
		if gotAddr != "192.168.1.1:22" || gotFP != ssh.FingerprintSHA256(signer.PublicKey()) {
			t.Fatalf("accept=%v: confirm asked %q %q", accept, gotAddr, gotFP)
		}
		b, readErr := os.ReadFile(path)
		if !accept {
			if err == nil || !os.IsNotExist(readErr) {
				t.Fatalf("rejected: err=%v file=%q readErr=%v, want error and no file", err, b, readErr)
			}
			continue
		}
		if err != nil || !strings.Contains(string(b), "192.168.1.1:22 "+gotFP) {
			t.Fatalf("accepted: err=%v file=%q", err, b)
		}
	}
}

func TestHostKeysUnreadableAndPerms(t *testing.T) {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(priv)
	dir := t.TempDir() // a directory where the file should be: read error, no TOFU
	if err := (&hostKeys{path: dir}).callback("192.168.1.1:22")("", nil, signer.PublicKey()); err == nil {
		t.Fatal("unreadable known-hosts accepted")
	}
	if runtime.GOOS == "windows" {
		return
	}
	path := filepath.Join(t.TempDir(), "known-hosts")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := (&hostKeys{path: path}).callback("192.168.1.1:22")("", nil, signer.PublicKey()); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("known-hosts mode %o, want 600", st.Mode().Perm())
	}
	// corrupt content must not fall back to TOFU
	if err := os.WriteFile(path, []byte("garbage line here\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (&hostKeys{path: path}).callback("192.168.1.1:22")("", nil, signer.PublicKey()); err == nil {
		t.Fatal("corrupt known-hosts accepted")
	}
}

// fakeRemote answers the fixed commands the installer sends.
type fakeRemote struct {
	runs     []string
	uploads  map[string][]byte
	status   string
	statuses []string // returned in order, last one repeats
	enabled  string
	quota    string // "kmvpn quota" output; empty = an older kmvpn without it
}

func (f *fakeRemote) run(cmd string, stdin []byte) (string, error) {
	f.runs = append(f.runs, cmd)
	switch {
	case strings.Contains(cmd, "mktemp"):
		return "/tmp/kmvpn-installer.AbC123\n", nil
	case cmd == "sh -s":
		return "distrib=aarch64_cortex-a53\npm=apk\nui=0.3.8-r0\ncurrent=0.3.8\nkmvpn_enabled=1\nfeed_enabled=1\nfeed_running=1\n", nil
	case strings.Contains(cmd, "settings import"):
		return `{"ok":true}` + "\n", nil
	case strings.Contains(cmd, "uci -q get kmvpn.main.enabled"):
		return f.enabled, nil
	case strings.Contains(cmd, "kmvpn status"):
		if len(f.statuses) > 0 {
			f.status = f.statuses[0]
			if len(f.statuses) > 1 {
				f.statuses = f.statuses[1:]
			}
		}
		return f.status, nil
	case strings.Contains(cmd, "rm -rf"):
		return "", nil
	case cmd == "/usr/bin/kmvpn quota" && f.quota != "":
		if strings.HasPrefix(f.quota, "查詢") {
			return f.quota, errors.New("exit status 1")
		}
		return f.quota, nil
	}
	return "", errors.New("unexpected command: " + cmd)
}

func (f *fakeRemote) upload(path string, data []byte, mode os.FileMode) error {
	if f.uploads == nil {
		f.uploads = map[string][]byte{}
	}
	f.uploads[path] = data
	return nil
}

func TestDetectAndApply(t *testing.T) {
	f := &fakeRemote{status: `{"state":"connected","server":"hk1","fw_backend":"nft"}`,
		quota: `{"LeftDayStr":"30天","LeftDataStr":"9.5GB","updated":1}`}
	info, err := detect(f)
	if err != nil {
		t.Fatal(err)
	}
	if info.arch != "aarch64" || info.pm != "apk" || info.current != "0.3.8" ||
		!info.kmvpnEnabled || info.kmvpnRunning || !info.feedEnabled || !info.feedRunning {
		t.Fatalf("info: %+v", info)
	}
	c := &config{Settings: []byte(settingsDoc)}
	var out bytes.Buffer
	if err := applySettings(f, c, &out); err != nil {
		t.Fatal(err)
	}
	if got := string(f.uploads["/tmp/kmvpn-installer.AbC123/settings.json"]); got != settingsDoc {
		t.Fatalf("settings uploaded changed: %s", got)
	}
	if err := reportStatus(f, c, 0, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "VPN 已連線（hk1，防火牆後端 nft）\n剩餘天數 30天，剩餘流量 9.5GB\n") {
		t.Fatalf("output: %s", out.String())
	}
	out.Reset()
	f.quota = "查詢剩餘流量失敗: 登入已失效\n"
	if err := pollStatus(f, true, 0, 1, 0, &out); err != nil || !strings.HasSuffix(out.String(), "）\n查詢剩餘流量失敗: 登入已失效\n") {
		t.Fatalf("quota failure: %v %q", err, out.String())
	}
	f.status = `{"state":"error","message":"帳號錯誤"}`
	if err := pollStatus(f, true, 0, 2, 0, &out); err == nil {
		t.Fatal("error state accepted")
	}
}

func TestPollStatus(t *testing.T) {
	for name, tc := range map[string]struct {
		status  string
		enabled bool
		wantErr bool
	}{
		"connected":          {`{"state":"connected","server":"hk1","fw_backend":"nft"}`, true, false},
		"guard error":        {`{"state":"connected","guard_error":"no nft"}`, true, true},
		"ntp error":          {`{"state":"connected","ntp_error":"no nat"}`, true, true},
		"accel error":        {`{"state":"connecting","accel_error":"ecm stuck"}`, true, true},
		"stopped enabled":    {`{"state":"stopped"}`, true, true},
		"stopped disabled":   {`{"state":"stopped"}`, false, false},
		"connected disabled": {`{"state":"connected"}`, false, true},
		"connecting":         {`{"state":"connecting"}`, true, true},
		"retrying":           {`{"state":"retrying"}`, true, true},
	} {
		f := &fakeRemote{status: tc.status}
		var out bytes.Buffer
		if err := pollStatus(f, tc.enabled, 0, 2, 0, &out); (err != nil) != tc.wantErr {
			t.Errorf("%s: err=%v, wantErr=%v", name, err, tc.wantErr)
		}
	}
	// stale pre-import status must not decide: only the expected
	// success state returns early, the rest is retried
	for name, tc := range map[string]struct {
		statuses []string
		enabled  bool
	}{
		"fresh install stopped then connected": {[]string{`{"state":"stopped"}`, `{"state":"connected","server":"hk1"}`}, true},
		"old error then connected":             {[]string{`{"state":"error","message":"舊帳號錯誤"}`, `{"state":"connected","server":"hk1"}`}, true},
		"old guard error then connected":       {[]string{`{"state":"connected","guard_error":"old"}`, `{"state":"connected","server":"hk1"}`}, true},
		"disabling connected then stopped":     {[]string{`{"state":"connected","server":"hk1"}`, `{"state":"stopped"}`}, false},
	} {
		f := &fakeRemote{statuses: tc.statuses}
		var out bytes.Buffer
		if err := pollStatus(f, tc.enabled, 0, 3, 0, &out); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	// enabled absent from settings: fall back to the router value
	f := &fakeRemote{status: `{"state":"stopped"}`, enabled: "1\n"}
	c := &config{Settings: []byte(`{"settings":{"vpn":{}}}`)}
	var out bytes.Buffer
	if en, err := expectedEnabled(f, c); err != nil || !en {
		t.Fatalf("expectedEnabled router=1: %v %v", en, err)
	}
	if err := pollStatus(f, true, 0, 2, 0, &out); err == nil {
		t.Fatal("stopped with router enabled=1 accepted")
	}
	f.enabled = "0\n"
	if err := reportStatus(f, c, 0, &out); err != nil {
		t.Fatalf("stopped with router enabled=0: %v", err)
	}
}

func TestInstallScript(t *testing.T) {
	if !strings.Contains(installScript, "usign -V -q -m Packages -x Packages.sig -p km-openwrt.usign.pub") {
		t.Fatal("opkg Packages not verified with the uploaded key")
	}
	if strings.Contains(installScript, "-P /etc/opkg/keys") {
		t.Fatal("opkg Packages verified against stock /etc/opkg/keys")
	}
	if !strings.Contains(installScript, `restore_services "$3" "$4" "$5" "$6"`) {
		t.Fatal("failed install does not restore the recorded service state")
	}
	if strings.Contains(detectScript, "pidof") {
		t.Fatal("detect counts a one-shot kmvpn process as the daemon running")
	}
	if !strings.Contains(installScript, "pidof kmvpn") {
		t.Fatal("kill switch hold released without rechecking for a running kmvpn")
	}
}

func TestRestoreServices(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "log")
	for _, name := range []string{"kmvpn", "kmvpn-feed"} {
		script := "#!/bin/sh\necho \"$(basename $0) $1\" >> \"$LOG\"\n"
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args string) string {
		t.Helper()
		_ = os.Remove(log)
		cmd := exec.Command("sh", "-c", restoreScript+"\nrestore_services "+args)
		cmd.Env = append(os.Environ(), "KMVPN_INIT_DIR="+dir, "LOG="+log)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("restore_services %s: %v\n%s", args, err, out)
		}
		b, _ := os.ReadFile(log)
		return string(b)
	}
	if got, want := run("0 0 0 0"), "kmvpn stop\nkmvpn disable\nkmvpn-feed stop\nkmvpn-feed disable\n"; got != want {
		t.Errorf("all off:\n%s\nwant:\n%s", got, want)
	}
	if got, want := run("1 1 1 1"), "kmvpn enable\nkmvpn start\nkmvpn-feed enable\nkmvpn-feed start\n"; got != want {
		t.Errorf("all on:\n%s\nwant:\n%s", got, want)
	}
	if got, want := run("1 0 0 0"), "kmvpn stop\nkmvpn enable\nkmvpn-feed stop\nkmvpn-feed disable\n"; got != want {
		t.Errorf("enabled but stopped:\n%s\nwant:\n%s", got, want)
	}
	if got, want := run("0 0 1 0"), "kmvpn stop\nkmvpn disable\nkmvpn-feed stop\nkmvpn-feed enable\n"; got != want {
		t.Errorf("feed enabled but cron absent:\n%s\nwant:\n%s", got, want)
	}
}

func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"/tmp/x/a.apk":        "'/tmp/x/a.apk'",
		"/tmp/x/a;reboot":     "'/tmp/x/a;reboot'",
		"/tmp/x/$(reboot)":    "'/tmp/x/$(reboot)'",
		"/tmp/x/a'b":          `'/tmp/x/a'\''b'`,
		"/tmp/x/a'b;reboot #": `'/tmp/x/a'\''b;reboot #'`,
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %q, want %q", in, got, want)
		}
	}
}

// The embedded public keys must be the pinned ones from key/ in the
// repo; go:embed cannot reach there, so this test is the drift guard.
func TestEmbeddedKeysMatchRepo(t *testing.T) {
	for name, embedded := range map[string][]byte{
		"km-openwrt.pem": apkPubKey, "km-openwrt.usign.pub": usignPubKey,
	} {
		want, err := os.ReadFile(filepath.Join("..", "..", "key", name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(embedded, want) {
			t.Errorf("embedded %s differs from key/%s; copy it over (docs/FEED.md)", name, name)
		}
	}
}

// Run the router-side install script the way the router would, with
// stub package managers: files.txt must be there and an uppercase
// sha256 in it (and in Packages) must still verify -- both used to
// make every install fail. apk must verify against the pinned key
// directory before adding, and both paths must check each package's
// internal name/version against the feed version.
func mkIPK(t *testing.T, name, version string) string {
	t.Helper()
	var control bytes.Buffer
	gz := gzip.NewWriter(&control)
	tw := tar.NewWriter(gz)
	body := "Package: " + name + "\nVersion: " + version + "\n"
	if err := tw.WriteHeader(&tar.Header{Name: "./control", Mode: 0o644, Size: int64(len(body))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	var ipk bytes.Buffer
	gz = gzip.NewWriter(&ipk)
	tw = tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "./control.tar.gz", Mode: 0o644, Size: int64(control.Len())}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(control.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return ipk.String()
}

func runInstallScript(t *testing.T, pm string, extra map[string]string, env ...string) (string, string, error) {
	t.Helper()
	sum := func(s string) string {
		h := sha256.Sum256([]byte(s))
		return strings.ToUpper(hex.EncodeToString(h[:]))
	}
	root := t.TempDir()
	dir := filepath.Join(root, "upload")
	bin := filepath.Join(root, "bin")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	// an old key under the hand-placed name (key rotation): the
	// script must leave it alone and put the pin key beside it
	keysDir := filepath.Join(root, "apk-keys")
	if err := os.MkdirAll(keysDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keysDir, "km-openwrt.pem"), []byte("old-key"), 0o644); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(root, "log")
	stubs := map[string]string{}
	stubs["uci"] = "true"
	stubs["apk"] = `[ "$1" = adbdump ] && { case "$2" in *luci*) echo "name: luci-app-kmvpn" ;; *) echo "name: ${STUB_NAME:-kmvpn}" ;; esac; echo "version: ${STUB_VER:-0.3.9-r0}"; exit 0; }
# like the real apk: a relative --keys-dir is taken from the root (/keys)
[ "$3" = verify ] && case "$2" in /*) ;; *) echo "$4: UNTRUSTED signature"; exit 1 ;; esac
[ "$3" = verify ] && [ -n "$STUB_VERIFY_FAIL" ] && exit 1; true`
	stubs["opkg"] = `[ "$1" = status ] && echo "Status: install user installed"; true`
	stubs["usign"] = `[ -z "$STUB_USIGN_FAIL" ]`
	for name, body := range stubs {
		script := "#!/bin/sh\necho \"" + name + " $*\" >> \"$LOG\"\n" + body + "\n"
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{}
	if pm == "apk" {
		files["kmvpn-0.3.9-r0-armv7.apk"] = "KM"
		files["luci-app-kmvpn-0.3.9-r0.apk"] = "LUCI"
		files["packages.adb"] = "ADB"
		files["km-openwrt.pem"] = string(apkPubKey)
	} else {
		km := mkIPK(t, "kmvpn", "0.3.9")
		luci := mkIPK(t, "luci-app-kmvpn", "0.3.9")
		files["kmvpn_0.3.9_armv7.ipk"] = km
		files["luci-app-kmvpn_0.3.9_all.ipk"] = luci
		files["km-openwrt.usign.pub"] = string(usignPubKey)
		files["Packages"] = "Package: kmvpn\nFilename: kmvpn_0.3.9_armv7.ipk\nSHA256sum: " + sum(km) +
			"\n\nPackage: luci-app-kmvpn\nFilename: luci-app-kmvpn_0.3.9_all.ipk\nSHA256sum: " + sum(luci) + "\n"
		files["Packages.gz"] = "gz"
		files["Packages.sig"] = "sig"
	}
	for name, body := range extra {
		files[name] = body
	}
	var list strings.Builder
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		// scripts/mkfeed.sh lists every file of the feed directory;
		// the key is the installer's own
		if name != "km-openwrt.pem" && name != "km-openwrt.usign.pub" {
			list.WriteString(sum(body) + "  " + name + "\n")
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "files.txt"), []byte(list.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-s", "--", dir, pm, "0", "0", "0", "0", "0.3.9")
	cmd.Stdin = strings.NewReader(installScript)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "LOG="+log,
		"KMVPN_APK_KEYS_DIR="+keysDir)
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	b, _ := os.ReadFile(log)
	return root, string(b) + string(out), err
}

func TestInstallScriptOnRouter(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script")
	}
	for _, pm := range []string{"apk", "opkg"} {
		root, got, err := runInstallScript(t, pm, nil)
		if err != nil {
			t.Fatalf("%s: install script failed: %v\n%s", pm, err, got)
		}
		if pm == "apk" {
			if !strings.Contains(got, "apk --keys-dir "+filepath.Join(root, "upload", "keys")+" verify ./kmvpn-0.3.9-r0-armv7.apk") ||
				!strings.Contains(got, "apk add --force-reinstall") {
				t.Errorf("apk log:\n%s", got)
			}
			if strings.Index(got, "verify") > strings.Index(got, "apk add") {
				t.Errorf("apk add before verify:\n%s", got)
			}
			// pin key refreshed at the package-owned name, the
			// hand-placed old key untouched
			pin, err := os.ReadFile(filepath.Join(root, "apk-keys", "km-openwrt-kmvpn.pem"))
			if err != nil || !bytes.Equal(pin, apkPubKey) {
				t.Errorf("pin key not refreshed: %v", err)
			}
			old, _ := os.ReadFile(filepath.Join(root, "apk-keys", "km-openwrt.pem"))
			if string(old) != "old-key" {
				t.Errorf("hand-placed key overwritten: %s", old)
			}
		} else if !strings.Contains(got, "usign -V -q -m Packages -x Packages.sig -p km-openwrt.usign.pub") ||
			!strings.Contains(got, "opkg install --force-downgrade") {
			t.Errorf("opkg log:\n%s", got)
		}
	}
	// refused before any add/install: unknown file, duplicate
	// package, internal name/version not the feed version, and a
	// failed signature check
	type installCase struct {
		name  string
		pm    string
		extra map[string]string
		env   []string
	}
	for _, tc := range []installCase{
		{"unknown file", "apk", map[string]string{"evil.apk": "X"}, nil},
		{"duplicate apk", "apk", map[string]string{"kmvpn-0.3.9-r0-aarch64.apk": "KM2"}, nil},
		{"duplicate ipk", "opkg", map[string]string{"kmvpn_0.3.9_aarch64.ipk": mkIPK(t, "kmvpn", "0.3.9")}, nil},
		{"old internal apk", "apk", nil, []string{"STUB_VER=0.3.8-r0"}},
		{"wrong internal apk", "apk", nil, []string{"STUB_NAME=evil"}},
		{"apk verify fails", "apk", nil, []string{"STUB_VERIFY_FAIL=1"}},
		{"usign fails", "opkg", nil, []string{"STUB_USIGN_FAIL=1"}},
	} {
		_, got, err := runInstallScript(t, tc.pm, tc.extra, tc.env...)
		if err == nil {
			t.Errorf("%s: accepted\n%s", tc.name, got)
		}
		if strings.Contains(got, "apk add") || strings.Contains(got, "opkg install") {
			t.Errorf("%s: installed anyway\n%s", tc.name, got)
		}
	}
	// internal version older than the feed version, ipk spelling
	_, got, err := runInstallScript(t, "opkg", map[string]string{
		"kmvpn_0.3.9_armv7.ipk": mkIPK(t, "kmvpn", "0.3.8"),
	})
	if err == nil || strings.Contains(got, "opkg install") {
		t.Errorf("old internal ipk accepted: %v\n%s", err, got)
	}
}

func TestFeedSubdir(t *testing.T) {
	// scripts/mkfeed.sh: apk/<label>/ and ipk/<label>/
	for pm, want := range map[string]string{"apk": "apk/armv7", "opkg": "ipk/armv7"} {
		if got := feedSubdir(pm, "armv7"); got != want {
			t.Errorf("%s: %s, want %s", pm, got, want)
		}
	}
	mk, err := os.ReadFile("../../scripts/mkfeed.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"d=$out/ipk/$label", "d=$out/apk/$label"} {
		if !strings.Contains(string(mk), d) {
			t.Errorf("scripts/mkfeed.sh no longer has %q: update feedSubdir", d)
		}
	}
}

// The installer against the feed CI has just built (scripts/mkfeed.sh,
// signed) instead of hand-made files: download it through the feed
// client the way install does, upload set = that directory plus the
// embedded key, then the router-side script with the real apk for
// verify/adbdump (only add/update are stubbed). The stubbed tests above
// missed packages.adb, Packages.gz, the relative --keys-dir and the
// ipk/ directory name. CI: KMVPN_TEST_FEED=dist/feed APK=<sdk apk>.
func TestInstallScriptRealFeed(t *testing.T) {
	feedDir, realAPK := os.Getenv("KMVPN_TEST_FEED"), os.Getenv("APK")
	if feedDir == "" || runtime.GOOS == "windows" {
		t.Skip("set KMVPN_TEST_FEED to a built feed (and APK to apk-tools)")
	}
	ver, err := os.ReadFile(filepath.Join(feedDir, "VERSION"))
	if err != nil {
		t.Fatal(err)
	}
	latest := strings.TrimSpace(string(ver))
	srv := httptest.NewTLSServer(http.FileServer(http.Dir(feedDir)))
	defer srv.Close()
	fc := &feed.Client{URL: srv.URL, HTTP: srv.Client()}
	for _, pm := range []string{"apk", "opkg"} {
		if pm == "apk" && realAPK == "" {
			t.Log("APK not set: apk half skipped")
			continue
		}
		root := t.TempDir()
		dir, bin := filepath.Join(root, "upload"), filepath.Join(root, "bin")
		if err := fc.Sync(context.Background(), feedSubdir(pm, "x86_64"), dir, t.Logf); err != nil {
			t.Fatalf("%s: download: %v", pm, err)
		}
		keyName, key := "km-openwrt.usign.pub", usignPubKey
		if pm == "apk" {
			keyName, key = "km-openwrt.pem", apkPubKey
			// PR builds: CI re-signed the feed with a throwaway key
			if p := os.Getenv("KMVPN_TEST_APK_PUB"); p != "" {
				if key, err = os.ReadFile(p); err != nil {
					t.Fatal(err)
				}
			}
		}
		if err := os.WriteFile(filepath.Join(dir, keyName), key, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(bin, 0o755); err != nil {
			t.Fatal(err)
		}
		stubs := map[string]string{
			"uci": "true",
			// real verify and adbdump, nothing installed on the runner
			"apk":   `case " $* " in *" verify "*|*" adbdump "*) exec "$REAL_APK" "$@" ;; esac; true`,
			"opkg":  `[ "$1" = status ] && echo "Status: install user installed"; true`,
			"usign": "true", // not on the runner; the CI step before checks Packages.sig
		}
		for name, body := range stubs {
			script := "#!/bin/sh\necho \"" + name + " $*\" >> \"$LOG\"\n" + body + "\n"
			if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		log := filepath.Join(root, "log")
		cmd := exec.Command("sh", "-s", "--", dir, pm, "0", "0", "0", "0", latest)
		cmd.Stdin = strings.NewReader(installScript)
		cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "LOG="+log,
			"REAL_APK="+realAPK, "KMVPN_APK_KEYS_DIR="+filepath.Join(root, "apk-keys"))
		out, err := cmd.CombinedOutput()
		b, _ := os.ReadFile(log)
		got := string(b) + string(out)
		if err != nil {
			t.Fatalf("%s: install script failed: %v\n%s", pm, err, got)
		}
		want := "opkg install --force-downgrade"
		if pm == "apk" {
			want = "apk add --force-reinstall"
		}
		if !strings.Contains(got, want) {
			t.Errorf("%s: never installed\n%s", pm, got)
		}
	}
}

// An error from the kmvpn run the import started ends the wait at once and
// says why; one from the run before the import does not.
func TestPollStatusOutcome(t *testing.T) {
	loginErr := `{"state":"error","message":"登入失敗：密碼錯誤","since":200,"kill_switch_paused":true}`
	f := &fakeRemote{statuses: []string{loginErr}}
	var out bytes.Buffer
	start := time.Now()
	err := pollStatus(f, true, 100, 15, time.Hour, &out)
	if err == nil || time.Since(start) > time.Minute ||
		err.Error() != "VPN 沒有連上：登入失敗：密碼錯誤；路由器每 10 分鐘自動重試，這段時間 kill switch 暫停，區網走一般網路" {
		t.Fatalf("new error: %v", err)
	}
	// the same error from before the import: keep waiting
	f = &fakeRemote{statuses: []string{loginErr, `{"state":"connected","server":"hk1","account_state":"流量已用完（免費模式）"}`}}
	out.Reset()
	if err := pollStatus(f, true, 200, 3, 0, &out); err != nil || !strings.Contains(out.String(), "注意：帳號流量已用完（免費模式）\n") {
		t.Fatalf("stale error: %v %q", err, out.String())
	}
	// still retrying: the router's reason, not the raw status
	f = &fakeRemote{status: `{"state":"retrying","message":"取得線路失敗：timeout"}`}
	if err := pollStatus(f, true, 0, 2, 0, &out); err == nil || err.Error() != "VPN 30 秒內沒有連上（重試中：取得線路失敗：timeout），路由器會繼續重試" {
		t.Fatalf("retrying: %v", err)
	}
	// status unreadable before the import: no early end
	if since := statusSince(&fakeRemote{}); since != math.MaxInt64 {
		t.Fatalf("unreadable status: since=%d", since)
	}
}

// A refused login says whether the password was wrong or the router
// does not take passwords at all (only the methods it offers are tried).
func TestDialAuthError(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		srv  ssh.ServerConfig
		want string
	}{
		{"wrong password", ssh.ServerConfig{PasswordCallback: func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) {
			return nil, errors.New("no")
		}}, "路由器 root 密碼錯誤"},
		{"keys only", ssh.ServerConfig{PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) {
			return nil, errors.New("no")
		}}, "不接受密碼登入"},
	} {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		srv := tc.srv
		srv.AddHostKey(signer)
		go func() {
			if c, err := ln.Accept(); err == nil {
				_, _, _, _ = ssh.NewServerConn(c, &srv)
				c.Close()
			}
		}()
		port := ln.Addr().(*net.TCPAddr).Port
		_, err = dial(&config{Router: "127.0.0.1", SSHPort: port}, "pw", filepath.Join(t.TempDir(), "kh"), func(string, string) bool { return true })
		ln.Close()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

// The account check before the router is touched: only a refusal stops.
func TestCheckAccount(t *testing.T) {
	var logins int
	apiSrv := httptest.NewTLSServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		logins++
		if r.URL.Query().Get("LoginPwd") == "pw" {
			fmt.Fprint(rw, `{"Status":1,"Data":{"Account":12345,"Token":"tk"}}`)
			return
		}
		fmt.Fprint(rw, `{"Status":0,"Msg":"密碼錯誤"}`)
	}))
	defer apiSrv.Close()
	old := newAPI
	defer func() { newAPI = old }()
	newAPI = func(string) *api.Client {
		a := api.New(apiSrv.URL, false, 2, "zh_tw", "1.9")
		a.HTTP = apiSrv.Client()
		return a
	}
	cfg := func(pw string) *config {
		return &config{Settings: []byte(`{"format":"kmvpn-settings","version":1,"secrets_included":true,"settings":{"vpn":{"account":"12345","password":"` + pw + `"}}}`)}
	}
	var out bytes.Buffer
	if err := checkAccount(cfg("pw"), &out); err != nil || out.Len() != 0 {
		t.Fatalf("ok: %v %q", err, out.String())
	}
	if err := checkAccount(cfg("bad"), &out); err == nil || err.Error() != "KM 帳號登入被拒：密碼錯誤（路由器沒有任何變動）" {
		t.Fatalf("refused: %v", err)
	}
	if err := checkAccount(&config{Settings: []byte(settingsDoc)}, &out); err != nil || logins != 3 {
		t.Fatalf("settingsDoc: %v logins=%d", err, logins)
	}
	off := &config{Settings: []byte(`{"format":"kmvpn-settings","version":1,"secrets_included":true,"settings":{"vpn":{"enabled":false,"account":"12345","password":"bad"}}}`)}
	if err := checkAccount(off, &out); err != nil || logins != 3 {
		t.Fatalf("vpn off: %v logins=%d", err, logins)
	}
	apiSrv.Close() // the PC cannot reach the API: warn, go on
	if err := checkAccount(cfg("pw"), &out); err != nil || !strings.Contains(out.String(), "警告：電腦連不到 KM 伺服器") {
		t.Fatalf("unreachable: %v %q", err, out.String())
	}
}
