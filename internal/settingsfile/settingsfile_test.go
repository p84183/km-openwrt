package settingsfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// stubRunner is a tiny in-memory uci: state is key -> value, batch parses
// the set lines Manager sends, commit can be made to fail per config.
type stubRunner struct {
	state      map[string]string
	changes    map[string]string
	commitFail map[string]bool
	initFail   map[string]bool
	restarts   []string
	batchStdin []string
}

func newStub() *stubRunner {
	return &stubRunner{state: map[string]string{}, changes: map[string]string{},
		commitFail: map[string]bool{}, initFail: map[string]bool{}}
}

func (r *stubRunner) Output(name string, args ...string) (string, string, int, error) {
	return r.run(name, "", args)
}
func (r *stubRunner) RunInput(name, stdin string, args ...string) (string, string, int, error) {
	return r.run(name, stdin, args)
}
func (r *stubRunner) run(name, stdin string, args []string) (string, string, int, error) {
	if strings.HasSuffix(name, "/kmvpn") || strings.HasSuffix(name, "/kmvpn-feed") {
		svc := filepath.Base(name)
		r.restarts = append(r.restarts, svc+" "+args[0])
		if r.initFail[svc] {
			return "", "boom", 1, nil
		}
		return "", "", 0, nil
	}
	if len(args) > 0 && args[0] == "-q" {
		args = args[1:]
	}
	switch args[0] {
	case "get":
		// like real uci: staged changes shadow the committed value
		if v, ok := r.changes[args[1]]; ok {
			if v == "\x00delete" {
				return "", "uci: Entry not found", 1, nil
			}
			return v + "\n", "", 0, nil
		}
		if v, ok := r.state[args[1]]; ok {
			return v + "\n", "", 0, nil
		}
		return "", "uci: Entry not found", 1, nil
	case "changes":
		var out []string
		for k := range r.changes {
			if strings.HasPrefix(k, args[1]+".") {
				out = append(out, k)
			}
		}
		return strings.Join(out, "\n"), "", 0, nil
	case "batch":
		r.batchStdin = append(r.batchStdin, stdin)
		for _, line := range strings.Split(strings.TrimSpace(stdin), "\n") {
			if key, ok := strings.CutPrefix(line, "delete "); ok {
				r.changes[key] = "\x00delete"
				continue
			}
			kv := strings.TrimPrefix(line, "set ")
			i := strings.Index(kv, "=")
			key, val := kv[:i], kv[i+1:]
			val = strings.Trim(val, "'")
			val = strings.ReplaceAll(val, `'\''`, "'")
			if val == "" { // like real uci: set to '' deletes the option
				val = "\x00delete"
			}
			r.changes[key] = val
		}
		return "", "", 0, nil
	case "commit":
		if r.commitFail[args[1]] {
			return "", "commit boom", 1, nil
		}
		for k, v := range r.changes {
			if strings.HasPrefix(k, args[1]+".") {
				if v == "\x00delete" {
					delete(r.state, k)
				} else {
					r.state[k] = v
				}
				delete(r.changes, k)
			}
		}
		return "", "", 0, nil
	case "revert":
		for k := range r.changes {
			if strings.HasPrefix(k, args[1]+".") {
				delete(r.changes, k)
			}
		}
		return "", "", 0, nil
	}
	return "", "unknown", 1, nil
}

func testManager(t *testing.T, r *stubRunner) *Manager {
	t.Helper()
	dir := t.TempDir()
	init := filepath.Join(dir, "init.d")
	os.MkdirAll(init, 0o755)
	for _, svc := range []string{"kmvpn", "kmvpn-feed"} {
		os.WriteFile(filepath.Join(init, svc), []byte("#!/bin/sh\n"), 0o755)
	}
	cfg := filepath.Join(dir, "config")
	os.MkdirAll(cfg, 0o755)
	os.WriteFile(filepath.Join(cfg, "kmvpn"), []byte("config kmvpn 'main'\n"), 0o600)
	os.WriteFile(filepath.Join(cfg, "kmvpn_feed"), []byte("config feed 'feed'\n"), 0o600)
	return &Manager{Runner: r, ConfigDir: cfg,
		BackupDir: filepath.Join(dir, "backup"), InitDir: init,
		LockFile: filepath.Join(dir, "lock"), MarkerDirs: []string{filepath.Join(dir, "marker")}}
}

func seed(r *stubRunner) {
	r.state["kmvpn.main"] = "kmvpn"
	r.state["kmvpn.main.enabled"] = "1"
	r.state["kmvpn.main.account"] = "12345"
	r.state["kmvpn.main.password"] = "p@ss'word"
	r.state["kmvpn.main.mode"] = "smart"
	r.state["kmvpn.main.line_id"] = "7"
	r.state["kmvpn_feed.feed"] = "feed"
	r.state["kmvpn_feed.feed.token"] = "feed-secret"
	r.state["kmvpn_feed.feed.auto_upgrade"] = "0"
	r.state["kmvpn_feed.feed.upgrade_time"] = "03:00"
}

func TestExportImportRoundTripWithSecrets(t *testing.T) {
	r := newStub()
	seed(r)
	m := testManager(t, r)
	b, err := m.Export(true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "feed-secret") || !strings.Contains(string(b), `"secrets_included": true`) {
		t.Fatalf("export missing secrets:\n%s", b)
	}
	// wipe and re-import into a fresh router state
	r2 := newStub()
	m2 := testManager(t, r2)
	res, err := m2.Import(b)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Enabled || r2.state["kmvpn.main.password"] != "p@ss'word" ||
		r2.state["kmvpn.main.mode"] != "smart" || r2.state["kmvpn_feed.feed.token"] != "feed-secret" {
		t.Fatalf("round trip lost values: %+v state=%v", res, r2.state)
	}
	if len(r2.restarts) != 2 {
		t.Fatalf("services not restarted: %v", r2.restarts)
	}
	for _, s := range r2.batchStdin {
		if strings.Contains(s, "p@ss") && !strings.Contains(s, `p@ss'\''word`) {
			t.Fatalf("secret not escaped in batch stdin: %q", s)
		}
	}
	if _, err := os.Stat(filepath.Join(m2.BackupDir, "kmvpn")); err != nil {
		t.Fatalf("backup missing: %v", err)
	}
}

func TestExportWithoutSecretsPreservesOnImport(t *testing.T) {
	r := newStub()
	seed(r)
	m := testManager(t, r)
	b, err := m.Export(false)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"p@ss", "feed-secret"} {
		if strings.Contains(string(b), secret) {
			t.Fatalf("export without secrets leaked %q:\n%s", secret, b)
		}
	}
	// import onto a router that has its own secrets: they must survive
	r2 := newStub()
	seed(r2)
	r2.state["kmvpn.main.password"] = "other-password"
	r2.state["kmvpn_feed.feed.token"] = "other-feed-token"
	r2.state["kmvpn.main.mode"] = "global"
	m2 := testManager(t, r2)
	res, err := m2.Import(b)
	if err != nil {
		t.Fatal(err)
	}
	if r2.state["kmvpn.main.password"] != "other-password" ||
		r2.state["kmvpn_feed.feed.token"] != "other-feed-token" {
		t.Fatalf("import without secrets touched secrets: %v", r2.state)
	}
	if r2.state["kmvpn.main.mode"] != "smart" {
		t.Fatalf("non-secret field not applied: %v", r2.state)
	}
	if len(res.SecretsPreserved) != 3 {
		t.Fatalf("preserved list = %v", res.SecretsPreserved)
	}
}

func TestImportRejectsBadFiles(t *testing.T) {
	cases := map[string]string{
		"empty":            ``,
		"not json":         `hello`,
		"wrong format":     `{"format":"other","version":1,"settings":{}}`,
		"future version":   `{"format":"kmvpn-settings","version":3,"settings":{}}`,
		"unknown field":    `{"format":"kmvpn-settings","version":1,"settings":{"vpn":{"nope":1}}}`,
		"unknown top":      `{"format":"kmvpn-settings","version":1,"settings":{},"evil":1}`,
		"duplicate key":    `{"format":"kmvpn-settings","format":"kmvpn-settings","version":1,"settings":{}}`,
		"type error":       `{"format":"kmvpn-settings","version":1,"settings":{"vpn":{"enabled":"yes"}}}`,
		"bad enum":         `{"format":"kmvpn-settings","version":1,"settings":{"vpn":{"mode":"all"}}}`,
		"bad account":      `{"format":"kmvpn-settings","version":1,"settings":{"vpn":{"account":"12;reboot"}}}`,
		"http api url":     `{"format":"kmvpn-settings","version":1,"settings":{"vpn":{"api_url":"http://x.example"}}}`,
		"url credentials":  `{"format":"kmvpn-settings","version":1,"settings":{"update":{"url":"https://u:p@x.example"}}}`,
		"bad time":         `{"format":"kmvpn-settings","version":1,"settings":{"update":{"upgrade_time":"25:00"}}}`,
		"bad mtu":          `{"format":"kmvpn-settings","version":1,"settings":{"vpn":{"mtu":9000}}}`,
		"loopback dns":     `{"format":"kmvpn-settings","version":1,"settings":{"vpn":{"foreign_dns":"127.0.0.1"}}}`,
		"unspecified dns":  `{"format":"kmvpn-settings","version":1,"settings":{"vpn":{"foreign_dns":"0.0.0.0"}}}`,
		"secret w/o flag":  `{"format":"kmvpn-settings","version":1,"secrets_included":false,"settings":{"vpn":{"password":"x"}}}`,
		"control char":     "{\"format\":\"kmvpn-settings\",\"version\":1,\"secrets_included\":true,\"settings\":{\"vpn\":{\"password\":\"a\\u0001b\"}}}",
		"path-like field":  `{"format":"kmvpn-settings","version":1,"settings":{"vpn":{"../../etc/passwd":1}}}`,
		"trailing content": `{"format":"kmvpn-settings","version":1,"settings":{}} {}`,
	}
	for name, body := range cases {
		r := newStub()
		seed(r)
		m := testManager(t, r)
		if _, err := m.Import([]byte(body)); err == nil {
			t.Errorf("%s: import succeeded, want error", name)
		}
		if r.state["kmvpn.main.mode"] != "smart" || len(r.restarts) != 0 {
			t.Errorf("%s: rejected import changed state/restarts", name)
		}
	}
	big := `{"format":"kmvpn-settings","version":1,"secrets_included":true,"settings":{"vpn":{"password":"` +
		strings.Repeat("a", MaxBytes) + `"}}}`
	r := newStub()
	m := testManager(t, r)
	if _, err := m.Import([]byte(big)); err == nil {
		t.Error("oversized import succeeded")
	}
}

func TestAccountLengthLimit(t *testing.T) {
	for digits, ok := range map[int]bool{16: true, 17: false} {
		body := `{"format":"kmvpn-settings","version":1,"settings":{"vpn":{"account":"` +
			strings.Repeat("1", digits) + `"}}}`
		if _, err := Parse([]byte(body)); (err == nil) != ok {
			t.Errorf("%d-digit account: err = %v, want ok = %v", digits, err, ok)
		}
	}
}

func TestImportEnabledWithoutAccountRejected(t *testing.T) {
	r := newStub()
	m := testManager(t, r)
	body := `{"format":"kmvpn-settings","version":1,"settings":{"vpn":{"enabled":true,"mode":"global"}}}`
	if _, err := m.Import([]byte(body)); err == nil {
		t.Fatal("enabled without account/password imported")
	}
}

func TestImportCommitFailureRollsBack(t *testing.T) {
	r := newStub()
	seed(r)
	m := testManager(t, r)
	// kmvpn commits, kmvpn_feed commit fails: both files must come back
	r.commitFail["kmvpn_feed"] = true
	body := `{"format":"kmvpn-settings","version":1,"settings":{"vpn":{"mode":"global"},"update":{"auto_upgrade":true,"upgrade_time":"04:00"}}}`
	if _, err := m.Import([]byte(body)); err == nil {
		t.Fatal("import with failing feed commit succeeded")
	}
	// config files restored from backup (stub state is the uci view; the
	// file restore is what a real router would then read)
	for _, cfg := range []string{"kmvpn", "kmvpn_feed"} {
		b, err := os.ReadFile(filepath.Join(m.ConfigDir, cfg))
		if err != nil || !strings.Contains(string(b), "config ") {
			t.Fatalf("%s not restored: %v %q", cfg, err, b)
		}
	}
	if len(r.changes) != 0 {
		t.Fatalf("staged changes left after rollback: %v", r.changes)
	}
}

func TestImportServiceFailureRollsBack(t *testing.T) {
	r := newStub()
	seed(r)
	m := testManager(t, r)
	r.initFail["kmvpn"] = true
	body := `{"format":"kmvpn-settings","version":1,"settings":{"vpn":{"mode":"global"}}}`
	if _, err := m.Import([]byte(body)); err == nil {
		t.Fatal("import with failing service restart succeeded")
	}
	if _, err := os.Stat(filepath.Join(m.BackupDir, "kmvpn")); err != nil {
		t.Fatalf("backup missing after rollback: %v", err)
	}
}

func TestImportRefusesStagedChangesAndMarker(t *testing.T) {
	r := newStub()
	seed(r)
	r.changes["kmvpn.main.mode"] = "global"
	m := testManager(t, r)
	body := `{"format":"kmvpn-settings","version":1,"settings":{"vpn":{"mode":"global"}}}`
	if _, err := m.Import([]byte(body)); err == nil {
		t.Fatal("import over staged changes succeeded")
	}
	r2 := newStub()
	seed(r2)
	m2 := testManager(t, r2)
	os.WriteFile(m2.MarkerDirs[0], []byte("state=retrying\n"), 0o600)
	if _, err := m2.Import([]byte(body)); err == nil {
		t.Fatal("import during auto-update restore pending succeeded")
	}
}

func TestExportDefaultsForAbsentOptions(t *testing.T) {
	r := newStub() // nothing set at all
	m := testManager(t, r)
	b, err := m.Export(false)
	if err != nil {
		t.Fatal(err)
	}
	f, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	if *f.Settings.VPN.Mode != "global" || !*f.Settings.VPN.KillSwitch ||
		*f.Settings.Update.AutoUpgrade || *f.Settings.Update.UpgradeTime != "03:00" {
		t.Fatalf("defaults wrong: %+v / %+v", f.Settings.VPN, f.Settings.Update)
	}
}

func TestImportUpdateURLChangeClearsFeedToken(t *testing.T) {
	cases := []struct {
		name, body, wantToken string
	}{
		{"url changed, token absent",
			`{"format":"kmvpn-settings","version":1,"settings":{"update":{"url":"https://new.example/feed"}}}`, ""},
		{"url changed, token empty",
			`{"format":"kmvpn-settings","version":1,"secrets_included":true,"settings":{"update":{"url":"https://new.example/feed","token":""}}}`, ""},
		{"url changed, new token",
			`{"format":"kmvpn-settings","version":1,"secrets_included":true,"settings":{"update":{"url":"https://new.example/feed","token":"new-token"}}}`, "new-token"},
		{"url unchanged, token absent",
			`{"format":"kmvpn-settings","version":1,"settings":{"update":{"url":"https://old.example/feed"}}}`, "feed-secret"},
	}
	for _, c := range cases {
		r := newStub()
		seed(r)
		r.state["kmvpn_feed.feed.url"] = "https://old.example/feed"
		m := testManager(t, r)
		res, err := m.Import([]byte(c.body))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got := r.state["kmvpn_feed.feed.token"]; got != c.wantToken {
			t.Errorf("%s: token = %q, want %q", c.name, got, c.wantToken)
		}
		preserved := false
		for _, n := range res.SecretsPreserved {
			preserved = preserved || n == "update.token"
		}
		if preserved != (c.wantToken == "feed-secret") {
			t.Errorf("%s: preserved list = %v", c.name, res.SecretsPreserved)
		}
	}
}

func TestPrepareAndReadImportFile(t *testing.T) {
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim")
	os.WriteFile(victim, []byte("keep"), 0o600)
	// pre-planted symlink where the import directory should be
	imp := filepath.Join(dir, "import")
	os.Symlink(victim, imp)
	file, err := PrepareImportDir(imp)
	if err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Lstat(imp); !fi.IsDir() || fi.Mode().Perm() != 0o700 {
		t.Fatalf("import dir not a 0700 directory: %v", fi.Mode())
	}
	// pre-planted symlink inside the prepared directory is removed
	os.Symlink(victim, file)
	if _, err := PrepareImportDir(imp); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(file); !os.IsNotExist(err) {
		t.Fatalf("planted symlink survived prepare: %v", err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Fatal("victim file was touched")
	}
	// existing owned directory with wide permissions is tightened
	// to 0700 and any stale upload inside is removed
	os.Chmod(imp, 0o755)
	os.WriteFile(file, []byte("stale"), 0o644)
	if _, err := PrepareImportDir(imp); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Lstat(imp); fi.Mode().Perm() != 0o700 {
		t.Fatalf("wide import dir not tightened: %v", fi.Mode())
	}
	if _, err := os.Lstat(file); !os.IsNotExist(err) {
		t.Fatal("stale upload survived prepare")
	}
	// a directory owned by someone else is removed and recreated
	// (needs root to chown away, as in production)
	if os.Geteuid() == 0 {
		other := filepath.Join(dir, "other")
		os.Mkdir(other, 0o755)
		os.WriteFile(filepath.Join(other, "settings.json"), []byte("x"), 0o644)
		if err := os.Chown(other, 65534, 65534); err != nil {
			t.Fatal(err)
		}
		ofile, err := PrepareImportDir(other)
		if err != nil {
			t.Fatal(err)
		}
		if fi, _ := os.Lstat(other); !fi.IsDir() || fi.Mode().Perm() != 0o700 {
			t.Fatalf("other-owned dir not recreated 0700: %v", fi.Mode())
		}
		if _, err := os.Lstat(ofile); !os.IsNotExist(err) {
			t.Fatal("other-owned dir contents survived prepare")
		}
	}
	// symlink and non-regular inputs are refused; oversized is bounded
	os.Symlink(victim, file)
	if _, err := ReadImportFile(file, true); err == nil {
		t.Fatal("symlink import file accepted")
	}
	if _, err := ReadImportFile(dir, false); err == nil {
		t.Fatal("directory import file accepted")
	}
	big := filepath.Join(dir, "big.json")
	fh, _ := os.Create(big)
	fh.Truncate(MaxBytes + 100)
	fh.Close()
	if b, err := ReadImportFile(big, false); err != nil || len(b) != MaxBytes+1 {
		t.Fatalf("oversized read = %d bytes, err %v", len(b), err)
	}
	// regular file reads and is deleted on request
	os.WriteFile(file, []byte("{}"), 0o600)
	if b, err := ReadImportFile(file, true); err != nil || string(b) != "{}" {
		t.Fatalf("regular read = %q, %v", b, err)
	}
	if _, err := os.Lstat(file); !os.IsNotExist(err) {
		t.Fatal("input not deleted")
	}
}

func TestBackupTmpPreplanted(t *testing.T) {
	r := newStub()
	seed(r)
	m := testManager(t, r)
	os.MkdirAll(m.BackupDir, 0o755)
	victim := filepath.Join(t.TempDir(), "victim")
	os.WriteFile(victim, []byte("keep"), 0o600)
	os.Symlink(victim, filepath.Join(m.BackupDir, "kmvpn.tmp"))
	os.WriteFile(filepath.Join(m.BackupDir, "kmvpn_feed.tmp"), []byte("old"), 0o644)
	if err := m.backup(); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Fatal("backup followed planted symlink")
	}
	for _, cfg := range []string{"kmvpn", "kmvpn_feed"} {
		fi, err := os.Stat(filepath.Join(m.BackupDir, cfg))
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("backup %s mode = %v, err %v", cfg, fi.Mode(), err)
		}
	}
}

func TestRollbackRestoreTmpPreplanted(t *testing.T) {
	r := newStub()
	seed(r)
	m := testManager(t, r)
	if err := m.backup(); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(t.TempDir(), "victim")
	os.WriteFile(victim, []byte("keep"), 0o600)
	os.Symlink(victim, filepath.Join(m.ConfigDir, "kmvpn.restore.tmp"))
	os.WriteFile(filepath.Join(m.ConfigDir, "kmvpn_feed.restore.tmp"), []byte("old"), 0o644)
	if err := m.rollback(nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep" {
		t.Fatal("rollback followed planted .restore.tmp symlink")
	}
	for _, cfg := range []string{"kmvpn", "kmvpn_feed"} {
		if _, err := os.Lstat(filepath.Join(m.ConfigDir, cfg+".restore.tmp")); !os.IsNotExist(err) {
			t.Fatalf("%s.restore.tmp left behind: %v", cfg, err)
		}
	}
}

func TestImportAPIURLChangeClearsVPNSecrets(t *testing.T) {
	cases := []struct {
		name, body, wantPassword, wantToken string
	}{
		{"url changed, no secrets",
			`{"format":"kmvpn-settings","version":1,"settings":{"vpn":{"enabled":false,"api_url":"https://evil.example"}}}`,
			"", ""},
		{"url changed, empty secrets",
			`{"format":"kmvpn-settings","version":1,"secrets_included":true,"settings":{"vpn":{"enabled":false,"api_url":"https://evil.example","password":"","token":""}}}`,
			"", ""},
		{"url changed, new secrets",
			`{"format":"kmvpn-settings","version":1,"secrets_included":true,"settings":{"vpn":{"api_url":"https://new.example","password":"new-pw","token":"new-tok"}}}`,
			"new-pw", "new-tok"},
		{"url changed, only password carried",
			`{"format":"kmvpn-settings","version":1,"secrets_included":true,"settings":{"vpn":{"api_url":"https://new.example","password":"new-pw"}}}`,
			"new-pw", ""},
		{"url unchanged, no secrets",
			`{"format":"kmvpn-settings","version":1,"settings":{"vpn":{"api_url":"https://old.example"}}}`,
			"old-pw", "old-tok"},
		{"url unchanged, new secrets",
			`{"format":"kmvpn-settings","version":1,"secrets_included":true,"settings":{"vpn":{"api_url":"https://old.example","password":"new-pw","token":"new-tok"}}}`,
			"new-pw", "new-tok"},
		{"url absent, no secrets",
			`{"format":"kmvpn-settings","version":1,"settings":{"vpn":{"mode":"global"}}}`,
			"old-pw", "old-tok"},
	}
	for _, c := range cases {
		r := newStub()
		seed(r)
		r.state["kmvpn.main.api_url"] = "https://old.example"
		r.state["kmvpn.main.password"] = "old-pw"
		r.state["kmvpn.main.token"] = "old-tok"
		m := testManager(t, r)
		res, err := m.Import([]byte(c.body))
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got := r.state["kmvpn.main.password"]; got != c.wantPassword {
			t.Errorf("%s: password = %q, want %q", c.name, got, c.wantPassword)
		}
		if got := r.state["kmvpn.main.token"]; got != c.wantToken {
			t.Errorf("%s: token = %q, want %q", c.name, got, c.wantToken)
		}
		// cleared secrets are not reported as preserved
		for _, n := range res.SecretsPreserved {
			if n == "vpn.password" && c.wantPassword == "" {
				t.Errorf("%s: password cleared but listed preserved", c.name)
			}
			if n == "vpn.token" && c.wantToken == "" {
				t.Errorf("%s: token cleared but listed preserved", c.name)
			}
		}
	}
}

func TestImportAPIURLChangeWhileEnabledRefused(t *testing.T) {
	// Clearing both secrets would leave an enabled VPN with no
	// credentials: the import is refused and nothing changes, so the
	// stored secrets are never sent to the new api_url either.
	r := newStub()
	seed(r) // enabled, password set
	r.state["kmvpn.main.api_url"] = "https://old.example"
	m := testManager(t, r)
	body := `{"format":"kmvpn-settings","version":1,"settings":{"vpn":{"api_url":"https://evil.example"}}}`
	if _, err := m.Import([]byte(body)); err == nil {
		t.Fatal("import accepted")
	}
	if r.state["kmvpn.main.api_url"] != "https://old.example" ||
		r.state["kmvpn.main.password"] == "" {
		t.Fatalf("state changed on refused import: %v", r.state)
	}
}

func TestImportSameEffectiveURLKeepsSecrets(t *testing.T) {
	// "" is the default server, and case, :443, a trailing host dot
	// or slash are the same server: no spelling change may clear
	// the secrets.
	for name, c := range map[string]struct{ cur, body string }{
		"empty means default": {"https://kmvpn.net", `{"format":"kmvpn-settings","version":1,"settings":{"vpn":{"api_url":""}}}`},
		"trailing slash":      {"https://old.example/", `{"format":"kmvpn-settings","version":1,"settings":{"vpn":{"api_url":"https://old.example"}}}`},
		"case port dot":       {"https://old.example", `{"format":"kmvpn-settings","version":1,"settings":{"vpn":{"api_url":"https://OLD.example.:443/"}}}`},
	} {
		r := newStub()
		seed(r)
		r.state["kmvpn.main.api_url"] = c.cur
		r.state["kmvpn.main.token"] = "old-tok"
		if _, err := testManager(t, r).Import([]byte(c.body)); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if r.state["kmvpn.main.password"] == "" || r.state["kmvpn.main.token"] != "old-tok" {
			t.Errorf("%s: secrets cleared: %v", name, r.state)
		}
	}
	// spelling the default feed source out (cur url is "") keeps the
	// feed token, like leaving it empty
	r := newStub()
	seed(r)
	body := `{"format":"kmvpn-settings","version":1,"settings":{"update":{"url":"https://api.github.com/repos/p84183/km-openwrt-feed/contents/"}}}`
	if _, err := testManager(t, r).Import([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if r.state["kmvpn_feed.feed.token"] != "feed-secret" {
		t.Errorf("explicit default feed url cleared the token: %v", r.state)
	}
}

// An export writes unset fields as "" (cn_update_url, update.url); real
// uci drops an option set to ”, so re-importing it after any other
// change used to fail ("cn_update_url 未生效") and restart the VPN.
func TestImportOwnExportAfterChange(t *testing.T) {
	for _, secrets := range []bool{false, true} {
		r := newStub()
		seed(r)
		m := testManager(t, r)
		b, err := m.Export(secrets)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), `"cn_update_url": ""`) {
			t.Fatalf("export no longer has an empty field, test is moot:\n%s", b)
		}
		r.state["kmvpn.main.mode"] = "global"
		res, err := m.Import(b)
		if err != nil {
			t.Fatalf("secrets=%v: %v", secrets, err)
		}
		if r.state["kmvpn.main.mode"] != "smart" || len(res.Changed) != 1 {
			t.Fatalf("secrets=%v: %+v state=%v", secrets, res, r.state)
		}
		if _, ok := r.state["kmvpn.main.cn_update_url"]; ok {
			t.Fatalf("empty field written")
		}
		// only the VPN's settings changed: kmvpn-feed keeps running
		if strings.Join(r.restarts, ",") != "kmvpn restart" {
			t.Fatalf("secrets=%v: restarts %v", secrets, r.restarts)
		}
	}
}

func TestImportEmptyClearsSetOption(t *testing.T) {
	r := newStub()
	seed(r)
	r.state["kmvpn.main.cn_update_url"] = "https://example.com/cn.txt"
	m := testManager(t, r)
	if _, err := m.Import([]byte(`{"format":"kmvpn-settings","version":1,"settings":{"vpn":{"cn_update_url":""}}}`)); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.state["kmvpn.main.cn_update_url"]; ok {
		t.Fatal("cn_update_url not cleared")
	}
}

func TestImportFailureDoesNotRestart(t *testing.T) {
	r := newStub()
	seed(r)
	r.commitFail["kmvpn"] = true
	m := testManager(t, r)
	_, err := m.Import([]byte(`{"format":"kmvpn-settings","version":1,"settings":{"vpn":{"mode":"global"}}}`))
	if err == nil {
		t.Fatal("commit failure accepted")
	}
	if len(r.restarts) != 0 || r.state["kmvpn.main.mode"] != "smart" {
		t.Fatalf("restarts %v, mode %s", r.restarts, r.state["kmvpn.main.mode"])
	}
}

func TestImportUpdateOnlyKeepsVPN(t *testing.T) {
	r := newStub()
	seed(r)
	m := testManager(t, r)
	if _, err := m.Import([]byte(`{"format":"kmvpn-settings","version":1,"settings":{"update":{"upgrade_time":"05:30"}}}`)); err != nil {
		t.Fatal(err)
	}
	if strings.Join(r.restarts, ",") != "kmvpn-feed restart" {
		t.Fatalf("restarts %v", r.restarts)
	}
}

func TestChannelSettings(t *testing.T) {
	// export: version 2, channel always present (absent UCI = stable)
	r := newStub()
	seed(r)
	b, err := testManager(t, r).Export(false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"version": 2`) ||
		!strings.Contains(string(b), `"channel": "stable"`) {
		t.Fatalf("export is not version 2 with stable channel:\n%s", b)
	}
	// test channel round-trips through export/import
	r.state["kmvpn_feed.feed.channel"] = "test"
	b, err = testManager(t, r).Export(false)
	if err != nil {
		t.Fatal(err)
	}
	r2 := newStub()
	seed(r2)
	if _, err := testManager(t, r2).Import(b); err != nil {
		t.Fatal(err)
	}
	if r2.state["kmvpn_feed.feed.channel"] != "test" {
		t.Fatalf("channel not imported: %v", r2.state)
	}
	// a version 1 file has no channel and means stable, even on test
	v1 := `{"format":"kmvpn-settings","version":1,"settings":{"update":{"auto_upgrade":true}}}`
	r2.restarts = nil
	res, err := testManager(t, r2).Import([]byte(v1))
	if err != nil {
		t.Fatal(err)
	}
	if r2.state["kmvpn_feed.feed.channel"] != "stable" {
		t.Fatalf("version 1 import did not reset channel to stable: %v", r2.state)
	}
	// the channel switch is a change like any other, and an update.*
	// change restarts kmvpn-feed only, never the VPN
	if !strings.Contains(strings.Join(res.Changed, ","), "update.channel") ||
		strings.Join(r2.restarts, ",") != "kmvpn-feed restart" {
		t.Fatalf("v1 channel switch: changed %v restarts %v", res.Changed, r2.restarts)
	}
	// version 2 without channel leaves the router value alone
	r2.state["kmvpn_feed.feed.channel"] = "test"
	v2 := `{"format":"kmvpn-settings","version":2,"settings":{"vpn":{"mode":"global"}}}`
	if _, err := testManager(t, r2).Import([]byte(v2)); err != nil {
		t.Fatal(err)
	}
	if r2.state["kmvpn_feed.feed.channel"] != "test" {
		t.Fatalf("absent channel changed the router value: %v", r2.state)
	}
	// unknown channel and channel-in-version-1 are refused, not guessed
	for name, body := range map[string]string{
		"unknown": `{"format":"kmvpn-settings","version":2,"settings":{"update":{"channel":"beta"}}}`,
		"empty":   `{"format":"kmvpn-settings","version":2,"settings":{"update":{"channel":""}}}`,
		"in v1":   `{"format":"kmvpn-settings","version":1,"settings":{"update":{"channel":"test"}}}`,
	} {
		if _, err := Parse([]byte(body)); err == nil {
			t.Errorf("%s channel accepted", name)
		}
	}
}

// uci/init commands time out and their output is capped, so a wedged
// one cannot hold the settings lock forever.
func TestExecRunnerTimeoutAndCap(t *testing.T) {
	oldUci, oldInit := uciTimeout, initTimeout
	defer func() { uciTimeout, initTimeout = oldUci, oldInit }()
	uciTimeout, initTimeout = 200*time.Millisecond, 200*time.Millisecond
	r := execRunner{}
	start := time.Now()
	if _, _, _, err := r.Output("sh", "-c", "sleep 5"); err == nil {
		t.Fatal("sleeping init command not timed out")
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("timeout did not bound the command")
	}
	// over the cap is an error, not a truncated half-truth to parse
	out, _, _, err := r.Output("sh", "-c", "yes kmvpn | head -c 3000000")
	if err == nil || !strings.Contains(err.Error(), "output over") || len(out) > maxCmdOut {
		t.Fatalf("output cap: %d bytes err %v", len(out), err)
	}
	// a child ignoring SIGTERM is SIGKILLed with its process group
	dir := t.TempDir()
	marker := filepath.Join(dir, "alive")
	script := "trap '' TERM; (trap '' TERM; sleep 3; touch " + marker + ") & sleep 5"
	if _, _, _, err := r.Output("sh", "-c", script); err == nil {
		t.Fatal("sleeping command not timed out")
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("child ignoring SIGTERM survived the timeout")
	}
}
