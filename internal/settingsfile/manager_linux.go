package settingsfile

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/p84183/km-openwrt/internal/api"
	"github.com/p84183/km-openwrt/internal/feed"
)

// Runner runs external commands (uci, init scripts). Tests substitute a
// stub; production uses exec directly, never a shell, so imported values
// cannot become shell syntax. Secrets reach uci through stdin (batch),
// not argv.
type Runner interface {
	Output(name string, args ...string) (stdout, stderr string, code int, err error)
	RunInput(name, stdin string, args ...string) (stdout, stderr string, code int, err error)
}

type execRunner struct{}

// External commands get a timeout and an output cap, so a wedged uci or
// init script cannot hold the settings lock forever: uci is a quick
// config read/write, an init restart may have to wait out the old
// kmvpn's procd term_timeout (90 s; its shutdown budget is 80 s,
// DECISIONS D11) plus the new one's start, hence 150 s — by the time it
// fires, procd has long since SIGKILLed the old kmvpn itself, so killing
// the init script's process group cannot cut a stop short.
var (
	uciTimeout  = 10 * time.Second
	initTimeout = 150 * time.Second
)

const maxCmdOut = 1 << 20

// cappedBuffer keeps at most max bytes and discards the rest; over
// records the discard, and the command is then an error — uci output is
// parsed as the truth, so a truncated half must not pass as all of it.
// (a named field, not embedded: bytes.Buffer.ReadFrom would bypass Write)
type cappedBuffer struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	room := b.max - b.buf.Len()
	if len(p) > room {
		b.over = true
	}
	if room > 0 {
		b.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string { return b.buf.String() }

// excerpt shortens stderr for an error message (the cap is 1 MiB).
func excerpt(s string) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > 512 {
		return string(r[:512]) + "…"
	}
	return s
}

func (execRunner) run(name, stdin string, args ...string) (string, string, int, error) {
	timeout := uciTimeout
	if name != "uci" {
		timeout = initTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = 2 * time.Second
	// the timeout ends the whole process group (an init script's
	// children must not outlive it holding the settings lock's work)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, errb := &cappedBuffer{max: maxCmdOut}, &cappedBuffer{max: maxCmdOut}
	cmd.Stdout, cmd.Stderr = out, errb
	err := cmd.Run()
	if ctx.Err() != nil && err != nil {
		// SIGTERM to the group was not enough (a child ignoring it):
		// SIGKILL what is left, like the client's runExternal
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return out.String(), errb.String(), -1, fmt.Errorf("%s: not finished after %s", name, timeout)
	}
	if out.over || errb.over {
		return out.String(), errb.String(), -1, fmt.Errorf("%s: output over %d bytes, not used", name, maxCmdOut)
	}
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			return out.String(), errb.String(), -1, err
		}
	}
	return out.String(), errb.String(), code, nil
}
func (r execRunner) Output(name string, args ...string) (string, string, int, error) {
	return r.run(name, "", args...)
}
func (r execRunner) RunInput(name, stdin string, args ...string) (string, string, int, error) {
	return r.run(name, stdin, args...)
}

// Manager reads and writes the router's UCI configuration. The zero
// fields fall back to the router paths; tests point them at a sandbox.
type Manager struct {
	Runner     Runner
	ConfigDir  string   // /etc/config
	BackupDir  string   // /etc/kmvpn/settings-backup
	InitDir    string   // /etc/init.d
	LockFile   string   // /var/lock/kmvpn-settings.lock
	MarkerDirs []string // auto-update record markers (DECISIONS D6f)
}

func (m *Manager) defaults() {
	if m.Runner == nil {
		m.Runner = execRunner{}
	}
	if m.ConfigDir == "" {
		m.ConfigDir = "/etc/config"
	}
	if m.BackupDir == "" {
		m.BackupDir = "/etc/kmvpn/settings-backup"
	}
	if m.InitDir == "" {
		m.InitDir = "/etc/init.d"
	}
	if m.LockFile == "" {
		m.LockFile = "/var/lock/kmvpn-settings.lock"
	}
	if m.MarkerDirs == nil {
		m.MarkerDirs = []string{"/etc/kmvpn-feed-prev", "/tmp/kmvpn-feed-prev"}
	}
}

type fieldKind int

const (
	kindBool fieldKind = iota
	kindInt
	kindString
)

// field maps one settings-file field to its UCI option and the effective
// default when the option is absent or empty (the init script's and
// LuCI's defaults; for the feed that is the pre-D6f fallback off/03:00,
// so exporting an untouched old config keeps its behaviour).
type field struct {
	jsonName string // vpn.mode
	config   string // kmvpn
	section  string // main
	option   string // mode
	kind     fieldKind
	def      string
	secret   bool
	get      func(*Settings) *string // normalized value, nil = absent
	set      func(*Settings, string)
}

func boolField(jsonName, config, section, option string, def bool, get func(*Settings) *bool, set func(*Settings, *bool)) field {
	return field{jsonName, config, section, option, kindBool, boolStr(def), false,
		func(s *Settings) *string {
			if p := get(s); p != nil {
				return String(boolStr(*p))
			}
			return nil
		},
		func(s *Settings, v string) { b := v == "1"; set(s, &b) }}
}
func intField(jsonName, config, section, option string, def int, get func(*Settings) *int, set func(*Settings, *int)) field {
	return field{jsonName, config, section, option, kindInt, strconv.Itoa(def), false,
		func(s *Settings) *string {
			if p := get(s); p != nil {
				return String(strconv.Itoa(*p))
			}
			return nil
		},
		func(s *Settings, v string) { n, _ := strconv.Atoi(v); set(s, &n) }}
}
func strField(jsonName, config, section, option, def string, secret bool, get func(*Settings) *string, set func(*Settings, *string)) field {
	return field{jsonName, config, section, option, kindString, def, secret, get,
		func(s *Settings, v string) { set(s, &v) }}
}
func boolStr(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

func fields() []field {
	v := func(f func(*VPNSettings) *bool) func(*Settings) *bool {
		return func(s *Settings) *bool { return f(&s.VPN) }
	}
	vs := func(f func(*VPNSettings, *bool)) func(*Settings, *bool) {
		return func(s *Settings, p *bool) { f(&s.VPN, p) }
	}
	vi := func(f func(*VPNSettings) *int) func(*Settings) *int {
		return func(s *Settings) *int { return f(&s.VPN) }
	}
	vis := func(f func(*VPNSettings, *int)) func(*Settings, *int) {
		return func(s *Settings, p *int) { f(&s.VPN, p) }
	}
	vstr := func(f func(*VPNSettings) *string) func(*Settings) *string {
		return func(s *Settings) *string { return f(&s.VPN) }
	}
	vstrs := func(f func(*VPNSettings, *string)) func(*Settings, *string) {
		return func(s *Settings, p *string) { f(&s.VPN, p) }
	}
	return []field{
		boolField("vpn.enabled", "kmvpn", "main", "enabled", false, v(func(x *VPNSettings) *bool { return x.Enabled }), vs(func(x *VPNSettings, p *bool) { x.Enabled = p })),
		strField("vpn.account", "kmvpn", "main", "account", "", false, vstr(func(x *VPNSettings) *string { return x.Account }), vstrs(func(x *VPNSettings, p *string) { x.Account = p })),
		strField("vpn.password", "kmvpn", "main", "password", "", true, vstr(func(x *VPNSettings) *string { return x.Password }), vstrs(func(x *VPNSettings, p *string) { x.Password = p })),
		strField("vpn.token", "kmvpn", "main", "token", "", true, vstr(func(x *VPNSettings) *string { return x.Token }), vstrs(func(x *VPNSettings, p *string) { x.Token = p })),
		intField("vpn.line_id", "kmvpn", "main", "line_id", 0, vi(func(x *VPNSettings) *int { return x.LineID }), vis(func(x *VPNSettings, p *int) { x.LineID = p })),
		intField("vpn.server_id", "kmvpn", "main", "server_id", 0, vi(func(x *VPNSettings) *int { return x.ServerID }), vis(func(x *VPNSettings, p *int) { x.ServerID = p })),
		strField("vpn.mode", "kmvpn", "main", "mode", "global", false, vstr(func(x *VPNSettings) *string { return x.Mode }), vstrs(func(x *VPNSettings, p *string) { x.Mode = p })),
		strField("vpn.protocol", "kmvpn", "main", "protocol", "auto", false, vstr(func(x *VPNSettings) *string { return x.Protocol }), vstrs(func(x *VPNSettings, p *string) { x.Protocol = p })),
		intField("vpn.client_type", "kmvpn", "main", "client_type", 2, vi(func(x *VPNSettings) *int { return x.ClientType }), vis(func(x *VPNSettings, p *int) { x.ClientType = p })),
		strField("vpn.lang", "kmvpn", "main", "lang", "zh_tw", false, vstr(func(x *VPNSettings) *string { return x.Lang }), vstrs(func(x *VPNSettings, p *string) { x.Lang = p })),
		strField("vpn.app_version", "kmvpn", "main", "app_version", "1.9", false, vstr(func(x *VPNSettings) *string { return x.AppVersion }), vstrs(func(x *VPNSettings, p *string) { x.AppVersion = p })),
		strField("vpn.api_url", "kmvpn", "main", "api_url", "", false, vstr(func(x *VPNSettings) *string { return x.APIURL }), vstrs(func(x *VPNSettings, p *string) { x.APIURL = p })),
		boolField("vpn.domain_fallback", "kmvpn", "main", "domain_fallback", false, v(func(x *VPNSettings) *bool { return x.DomainFallback }), vs(func(x *VPNSettings, p *bool) { x.DomainFallback = p })),
		intField("vpn.mtu", "kmvpn", "main", "mtu", 1400, vi(func(x *VPNSettings) *int { return x.MTU }), vis(func(x *VPNSettings, p *int) { x.MTU = p })),
		strField("vpn.dns", "kmvpn", "main", "dns", "auto", false, vstr(func(x *VPNSettings) *string { return x.DNS }), vstrs(func(x *VPNSettings, p *string) { x.DNS = p })),
		strField("vpn.foreign_dns", "kmvpn", "main", "foreign_dns", "8.8.8.8", false, vstr(func(x *VPNSettings) *string { return x.ForeignDNS }), vstrs(func(x *VPNSettings, p *string) { x.ForeignDNS = p })),
		boolField("vpn.ntp_direct", "kmvpn", "main", "ntp_direct", true, v(func(x *VPNSettings) *bool { return x.NTPDirect }), vs(func(x *VPNSettings, p *bool) { x.NTPDirect = p })),
		boolField("vpn.kill_switch", "kmvpn", "main", "kill_switch", true, v(func(x *VPNSettings) *bool { return x.KillSwitch }), vs(func(x *VPNSettings, p *bool) { x.KillSwitch = p })),
		boolField("vpn.block_on_crash", "kmvpn", "main", "block_on_crash", true, v(func(x *VPNSettings) *bool { return x.BlockOnCrash }), vs(func(x *VPNSettings, p *bool) { x.BlockOnCrash = p })),
		boolField("vpn.dns_redirect", "kmvpn", "main", "dns_redirect", false, v(func(x *VPNSettings) *bool { return x.DNSRedirect }), vs(func(x *VPNSettings, p *bool) { x.DNSRedirect = p })),
		boolField("vpn.block_ipv6", "kmvpn", "main", "block_ipv6", true, v(func(x *VPNSettings) *bool { return x.BlockIPv6 }), vs(func(x *VPNSettings, p *bool) { x.BlockIPv6 = p })),
		strField("vpn.fw_backend", "kmvpn", "main", "fw_backend", "auto", false, vstr(func(x *VPNSettings) *string { return x.FWBackend }), vstrs(func(x *VPNSettings, p *string) { x.FWBackend = p })),
		boolField("vpn.accel_off", "kmvpn", "main", "accel_off", false, v(func(x *VPNSettings) *bool { return x.AccelOff }), vs(func(x *VPNSettings, p *bool) { x.AccelOff = p })),
		boolField("vpn.cn_update", "kmvpn", "main", "cn_update", true, v(func(x *VPNSettings) *bool { return x.CNUpdate }), vs(func(x *VPNSettings, p *bool) { x.CNUpdate = p })),
		strField("vpn.cn_update_url", "kmvpn", "main", "cn_update_url", "", false, vstr(func(x *VPNSettings) *string { return x.CNUpdateURL }), vstrs(func(x *VPNSettings, p *string) { x.CNUpdateURL = p })),
		strField("update.url", "kmvpn_feed", "feed", "url", "", false,
			func(s *Settings) *string { return s.Update.URL },
			func(s *Settings, p *string) { s.Update.URL = p }),
		strField("update.token", "kmvpn_feed", "feed", "token", "", true,
			func(s *Settings) *string { return s.Update.Token },
			func(s *Settings, p *string) { s.Update.Token = p }),
		boolField("update.auto_upgrade", "kmvpn_feed", "feed", "auto_upgrade", false,
			func(s *Settings) *bool { return s.Update.AutoUpgrade },
			func(s *Settings, p *bool) { s.Update.AutoUpgrade = p }),
		strField("update.channel", "kmvpn_feed", "feed", "channel", "stable", false,
			func(s *Settings) *string { return s.Update.Channel },
			func(s *Settings, p *string) { s.Update.Channel = p }),
		strField("update.upgrade_time", "kmvpn_feed", "feed", "upgrade_time", "03:00", false,
			func(s *Settings) *string { return s.Update.UpgradeTime },
			func(s *Settings, p *string) { s.Update.UpgradeTime = p }),
	}
}

// current reads the effective settings from UCI, secrets included.
func (m *Manager) current() (*Settings, error) {
	s := &Settings{}
	for _, f := range fields() {
		raw, present, err := m.uciGet(f.config + "." + f.section + "." + f.option)
		if err != nil {
			return nil, err
		}
		v := f.def
		if present && raw != "" {
			v = raw
		}
		norm, err := normalizeUCIValue(f, v)
		if err != nil {
			return nil, fmt.Errorf("目前的 %s 設定無法匯出: %w", f.jsonName, err)
		}
		f.set(s, norm)
	}
	// validate the whole effective file so an export always re-imports
	probe := &File{Format: FormatName, Version: Version, SecretsIncluded: true, Settings: *s}
	if err := probe.Validate(); err != nil {
		return nil, fmt.Errorf("目前的設定無法匯出: %w", err)
	}
	*s = probe.Settings // upgrade_time normalized
	return s, nil
}

func normalizeUCIValue(f field, v string) (string, error) {
	switch f.kind {
	case kindBool:
		switch strings.ToLower(v) {
		case "1", "true", "on", "yes":
			return "1", nil
		case "0", "false", "off", "no":
			return "0", nil
		}
		return "", fmt.Errorf("%q 不是開關值", v)
	case kindInt:
		n, err := strconv.Atoi(v)
		if err != nil {
			return "", fmt.Errorf("%q 不是整數", v)
		}
		return strconv.Itoa(n), nil
	default:
		return v, nil
	}
}

func (m *Manager) uciGet(key string) (string, bool, error) {
	out, stderr, code, err := m.Runner.Output("uci", "-q", "get", key)
	if err != nil {
		return "", false, fmt.Errorf("執行 uci 失敗: %w", err)
	}
	if code != 0 {
		if strings.Contains(stderr, "Entry not found") || stderr == "" {
			return "", false, nil
		}
		return "", false, fmt.Errorf("讀取 %s 失敗: %s", key, excerpt(stderr))
	}
	return strings.TrimSuffix(out, "\n"), true, nil
}

// Export renders the current settings. Without secrets the secret fields
// are omitted entirely (not blanked), so importing the file elsewhere
// leaves that router's secrets untouched.
func (m *Manager) Export(includeSecrets bool) ([]byte, error) {
	m.defaults()
	s, err := m.current()
	if err != nil {
		return nil, err
	}
	if !includeSecrets {
		s.VPN.Password, s.VPN.Token, s.Update.Token = nil, nil, nil
	}
	f := &File{Format: FormatName, Version: Version, SecretsIncluded: includeSecrets, Settings: *s}
	return f.Marshal()
}

type ImportResult struct {
	OK               bool     `json:"ok"`
	Enabled          bool     `json:"enabled"`
	Backup           string   `json:"backup,omitempty"`
	SecretsPreserved []string `json:"secrets_preserved,omitempty"`
	Changed          []string `json:"changed,omitempty"`
}

// Import validates b, backs up both UCI config files, applies the
// fields present in the file, restarts the services whose settings
// changed, and restores the backup if any step fails.
func (m *Manager) Import(b []byte) (*ImportResult, error) {
	m.defaults()
	f, err := Parse(b)
	if err != nil {
		return nil, err
	}
	unlock, err := m.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := m.checkMarkers(); err != nil {
		return nil, err
	}
	for _, cfg := range []string{"kmvpn", "kmvpn_feed"} {
		out, _, code, err := m.Runner.Output("uci", "-q", "changes", cfg)
		if err != nil || code != 0 {
			return nil, fmt.Errorf("檢查 %s 未儲存變更失敗", cfg)
		}
		if strings.TrimSpace(out) != "" {
			return nil, fmt.Errorf("%s 有未儲存的變更（uci changes %s），請先 commit 或 revert 再匯入", cfg, cfg)
		}
	}
	cur, err := m.current()
	if err != nil {
		return nil, err
	}
	// Changing a URL without carrying its secret clears the stored
	// one: a secret saved for one server must never be sent to
	// another. That is the feed token when update.url changes (like
	// the LuCI setup flow) and the VPN password/token when
	// vpn.api_url changes -- a file that only points api_url at an
	// attacker's server must not hand it the stored credentials.
	// Each secret is judged on its own: one carried in the file is
	// the new server's, one absent/empty is cleared.
	clear := map[string]bool{}
	// "" means the default server, and case, a :443 port, a trailing
	// dot on the host or a trailing slash change nothing, so compare
	// effective URLs, not the raw strings: spelling the same server
	// differently must not clear secrets
	urlChanged := func(newURL, curURL *string, def string) bool {
		eff := func(p *string) string {
			s := def
			if p != nil && *p != "" {
				s = *p
			}
			u, err := url.Parse(s)
			if err != nil {
				return strings.TrimRight(s, "/")
			}
			host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
			if port := u.Port(); port != "" && port != "443" {
				host += ":" + port
			}
			return strings.ToLower(u.Scheme) + "://" + host + strings.TrimRight(u.Path, "/")
		}
		return newURL != nil && eff(newURL) != eff(curURL)
	}
	absent := func(p *string) bool { return p == nil || *p == "" }
	if urlChanged(f.Settings.Update.URL, cur.Update.URL, feed.DefaultURL) && absent(f.Settings.Update.Token) {
		clear["update.token"] = true
	}
	if urlChanged(f.Settings.VPN.APIURL, cur.VPN.APIURL, api.BaseDomain) {
		if absent(f.Settings.VPN.Password) {
			clear["vpn.password"] = true
		}
		if absent(f.Settings.VPN.Token) {
			clear["vpn.token"] = true
		}
	}
	// merge: absent fields and absent/empty secrets keep current values
	merged := *cur
	var changed, preserved []string
	for _, fd := range fields() {
		p := fd.get(&f.Settings)
		if clear[fd.jsonName] {
			fd.set(&merged, "")
			if old := fd.get(cur); old != nil && *old != "" {
				changed = append(changed, fd.jsonName)
			}
			continue
		}
		if p == nil {
			if fd.secret {
				preserved = append(preserved, fd.jsonName)
			}
			continue
		}
		if fd.secret && *p == "" {
			preserved = append(preserved, fd.jsonName)
			continue
		}
		fd.set(&merged, *p)
		if old := fd.get(cur); old == nil || *old != *p {
			changed = append(changed, fd.jsonName)
		}
	}
	if merged.VPN.Enabled != nil && *merged.VPN.Enabled {
		if merged.VPN.Account == nil || *merged.VPN.Account == "" || *merged.VPN.Account == "0" {
			return nil, fmt.Errorf("匯入後 VPN 是開啟的，但帳號未設定；請填帳號或把 vpn.enabled 設為 false")
		}
		pw, tok := "", ""
		if merged.VPN.Password != nil {
			pw = *merged.VPN.Password
		}
		if merged.VPN.Token != nil {
			tok = *merged.VPN.Token
		}
		if pw == "" && tok == "" {
			return nil, fmt.Errorf("匯入後 VPN 是開啟的，但密碼與 token 都未設定；請在檔案中帶秘密、或先在頁面填好、或把 vpn.enabled 設為 false")
		}
	}
	sort.Strings(changed)
	sort.Strings(preserved)
	res := &ImportResult{OK: true, SecretsPreserved: preserved, Changed: changed}
	if merged.VPN.Enabled != nil {
		res.Enabled = *merged.VPN.Enabled
	}
	if len(changed) == 0 {
		return res, nil // nothing to apply: no backup, no restart
	}
	if err := m.backup(); err != nil {
		return nil, err
	}
	res.Backup = m.BackupDir
	// only the services whose settings changed: an import that only
	// touches update.* must not drop the VPN
	var svcs []string
	for _, svc := range []struct{ name, prefix string }{{"kmvpn", "vpn."}, {"kmvpn-feed", "update."}} {
		for _, c := range changed {
			if strings.HasPrefix(c, svc.prefix) {
				svcs = append(svcs, svc.name)
				break
			}
		}
	}
	if err := m.apply(&f.Settings, clear); err != nil {
		// nothing was restarted yet and the services still run on the
		// old settings: putting the files back is enough, restarting
		// would only cut the VPN for nothing
		if rerr := m.rollback(nil); rerr != nil {
			return nil, fmt.Errorf("匯入失敗（%v），且還原備份也失敗（%v）；備份在 %s", err, rerr, m.BackupDir)
		}
		return nil, fmt.Errorf("匯入失敗，已還原原本設定: %w", err)
	}
	if err := m.restartServices(svcs); err != nil {
		if rerr := m.rollback(svcs); rerr != nil {
			return nil, fmt.Errorf("套用後啟停服務失敗（%v），且還原備份也失敗（%v）；備份在 %s", err, rerr, m.BackupDir)
		}
		return nil, fmt.Errorf("套用後啟停服務失敗，已還原原本設定: %w", err)
	}
	return res, nil
}

func (m *Manager) checkMarkers() error {
	for _, p := range m.MarkerDirs {
		if _, err := os.Lstat(p); err == nil {
			return fmt.Errorf("自動更新設定還在待還原狀態（%s），請先完成更新或重裝 kmvpn 套件再匯入", p)
		}
	}
	return nil
}

func (m *Manager) lock() (func(), error) {
	if err := os.MkdirAll(filepath.Dir(m.LockFile), 0o755); err != nil {
		return nil, err
	}
	fh, err := os.OpenFile(m.LockFile, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(fh.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		fh.Close()
		return nil, fmt.Errorf("另一個匯入正在進行")
	}
	return func() {
		syscall.Flock(int(fh.Fd()), syscall.LOCK_UN)
		fh.Close()
	}, nil
}

// writePrivate replaces path with a fresh 0600 file. A pre-existing
// .tmp (wide permissions or a symlink) is removed first and the new
// file is created O_EXCL, so secrets never land in a file someone
// else prepared.
func writePrivate(path string, b []byte) error {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	fh, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := fh.Write(b); err != nil {
		fh.Close()
		return err
	}
	return fh.Close()
}

func (m *Manager) backup() error {
	if err := os.MkdirAll(m.BackupDir, 0o700); err != nil {
		return fmt.Errorf("建立備份目錄失敗: %w", err)
	}
	if err := os.Chmod(m.BackupDir, 0o700); err != nil {
		return err
	}
	for _, cfg := range []string{"kmvpn", "kmvpn_feed"} {
		src := filepath.Join(m.ConfigDir, cfg)
		dst := filepath.Join(m.BackupDir, cfg)
		absent := filepath.Join(m.BackupDir, cfg+".absent")
		b, err := os.ReadFile(src)
		if os.IsNotExist(err) {
			os.Remove(dst)
			if err := writePrivate(absent, nil); err != nil {
				return fmt.Errorf("備份 %s 失敗: %w", cfg, err)
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("備份 %s 失敗: %w", cfg, err)
		}
		os.Remove(absent)
		tmp := dst + ".tmp"
		if err := writePrivate(tmp, b); err != nil {
			return fmt.Errorf("備份 %s 失敗: %w", cfg, err)
		}
		if err := os.Rename(tmp, dst); err != nil {
			return fmt.Errorf("備份 %s 失敗: %w", cfg, err)
		}
	}
	return nil
}

// rollback puts both config files back from the backup and restarts
// svcs (those already restarted on the imported settings).
func (m *Manager) rollback(svcs []string) error {
	for _, cfg := range []string{"kmvpn", "kmvpn_feed"} {
		m.Runner.Output("uci", "-q", "revert", cfg)
		dst := filepath.Join(m.ConfigDir, cfg)
		if _, err := os.Stat(filepath.Join(m.BackupDir, cfg+".absent")); err == nil {
			if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
				return err
			}
			continue
		}
		b, err := os.ReadFile(filepath.Join(m.BackupDir, cfg))
		if err != nil {
			return err
		}
		tmp := dst + ".restore.tmp"
		if err := writePrivate(tmp, b); err != nil {
			return err
		}
		if err := os.Rename(tmp, dst); err != nil {
			return err
		}
		m.Runner.Output("uci", "-q", "revert", cfg)
	}
	return m.restartServices(svcs)
}

// apply stages every present field with one uci batch per config
// (secrets travel on stdin), verifies the staged values, then commits.
func (m *Manager) apply(s *Settings, clear map[string]bool) error {
	for _, cfg := range []struct{ name, section, typ string }{
		{"kmvpn", "main", "kmvpn"}, {"kmvpn_feed", "feed", "feed"},
	} {
		var lines []string
		if _, present, err := m.uciGet(cfg.name + "." + cfg.section); err != nil {
			return err
		} else if !present {
			lines = append(lines, fmt.Sprintf("set %s.%s=%s", cfg.name, cfg.section, cfg.typ))
		}
		type want struct{ key, val string }
		var wants []want
		var deletes []string
		for _, fd := range fields() {
			if fd.config != cfg.name {
				continue
			}
			key := cfg.name + "." + cfg.section + "." + fd.option
			if clear[fd.jsonName] {
				lines = append(lines, "delete "+key)
				deletes = append(deletes, key)
				continue
			}
			p := fd.get(s)
			if p == nil || (fd.secret && *p == "") {
				continue
			}
			// "" = not set (the default). uci drops an option set to
			// '', so writing it and reading it back always failed:
			// every export (it writes unset fields as "") was refused
			// on import once anything else had changed. Delete the
			// option instead, only if it holds something.
			if *p == "" {
				if cur, present, err := m.uciGet(key); err != nil {
					return err
				} else if present && cur != "" {
					lines = append(lines, "delete "+key)
					deletes = append(deletes, key)
				}
				continue
			}
			lines = append(lines, fmt.Sprintf("set %s='%s'", key, strings.ReplaceAll(*p, "'", `'\''`)))
			wants = append(wants, want{key, *p})
		}
		if len(wants) == 0 && len(deletes) == 0 {
			continue
		}
		if _, stderr, code, err := m.Runner.RunInput("uci", strings.Join(lines, "\n")+"\n", "-q", "batch"); err != nil || code != 0 {
			m.Runner.Output("uci", "-q", "revert", cfg.name)
			return fmt.Errorf("寫入 %s 失敗: %s", cfg.name, excerpt(stderr))
		}
		// uci batch exits 0 even when a command failed: verify staged
		for _, w := range wants {
			got, present, err := m.uciGet(w.key)
			if err != nil || !present || got != w.val {
				m.Runner.Output("uci", "-q", "revert", cfg.name)
				return fmt.Errorf("寫入 %s 失敗（%s 未生效）", cfg.name, w.key)
			}
		}
		for _, key := range deletes {
			if _, present, err := m.uciGet(key); err != nil || present {
				m.Runner.Output("uci", "-q", "revert", cfg.name)
				return fmt.Errorf("寫入 %s 失敗（%s 未清除）", cfg.name, key)
			}
		}
		if _, stderr, code, err := m.Runner.Output("uci", "-q", "commit", cfg.name); err != nil || code != 0 {
			m.Runner.Output("uci", "-q", "revert", cfg.name)
			return fmt.Errorf("儲存 %s 失敗: %s", cfg.name, excerpt(stderr))
		}
	}
	// both configs hold secrets; uci commit may rewrite them with a
	// wider mode than the 0600 they ship with
	for _, cfg := range []string{"kmvpn", "kmvpn_feed"} {
		_ = os.Chmod(filepath.Join(m.ConfigDir, cfg), 0o600)
	}
	return nil
}

// restartServices makes the running state match the config: the kmvpn
// init script itself honours vpn.enabled (and cleans up guard rules
// when off); kmvpn-feed regenerates the auto-update cron entry.
func (m *Manager) restartServices(svcs []string) error {
	for _, svc := range svcs {
		script := filepath.Join(m.InitDir, svc)
		if _, err := os.Stat(script); err != nil {
			continue
		}
		_, stderr, code, err := m.Runner.Output(script, "restart")
		if err != nil || code != 0 {
			return fmt.Errorf("重新啟動 %s 失敗: %s", svc, excerpt(stderr))
		}
	}
	return nil
}

// The LuCI upload lands in a root-owned 0700 directory prepared by
// "kmvpn settings prepare-import", never directly at a predictable
// world-writable path an unprivileged process could pre-plant as a
// symlink.
const (
	ImportDir  = "/tmp/kmvpn-settings-import"
	ImportFile = ImportDir + "/settings.json"
)

// PrepareImportDir makes dir safe to receive the LuCI upload and
// returns the file path to upload to. Anything pre-planted at dir
// (symlink, file, or a directory owned by someone else, who could
// swap its contents after the check) is removed and recreated.
//
// Creation uses Mkdir, never MkdirAll: MkdirAll succeeds on a
// symlink to an existing directory, so a symlink raced in between
// the check and the create would make Chmod and the upload land on
// its target. Here an existing path is only ever chmodded or
// emptied after Lstat proves it is a real directory owned by euid,
// and a freshly created one is verified the same way before use;
// a racer planting something at dir just makes Mkdir fail with
// EEXIST and the loop re-checks (bounded, then it gives up).
func PrepareImportDir(dir string) (string, error) {
	ownedDir := func(fi os.FileInfo) bool {
		st, ok := fi.Sys().(*syscall.Stat_t)
		return fi.IsDir() && ok && int(st.Uid) == os.Geteuid()
	}
	for attempt := 0; ; attempt++ {
		if attempt > 10 {
			return "", fmt.Errorf("準備匯入目錄失敗: %s 一直被替換", dir)
		}
		err := os.Mkdir(dir, 0o700)
		if err != nil && !os.IsExist(err) {
			return "", err
		}
		fi, err := os.Lstat(dir)
		if os.IsNotExist(err) {
			continue // removed between Mkdir and Lstat; retry
		}
		if err != nil {
			return "", err
		}
		if !ownedDir(fi) {
			// Pre-planted symlink/file or someone else's directory.
			// RemoveAll does not follow a symlink at dir itself, so
			// this cannot delete through to a target.
			if err := os.RemoveAll(dir); err != nil {
				return "", err
			}
			continue
		}
		// Verified real directory owned by euid (in production
		// root, inside sticky /tmp, so it cannot be swapped out
		// from under us): now it is safe to tighten and empty.
		if err := os.Chmod(dir, 0o700); err != nil {
			return "", err
		}
		fi, err = os.Lstat(dir)
		if err != nil {
			return "", err
		}
		if !ownedDir(fi) || fi.Mode().Perm() != 0o700 {
			return "", fmt.Errorf("準備匯入目錄失敗: %s 不是 0700 目錄", dir)
		}
		file := filepath.Join(dir, "settings.json")
		if err := os.RemoveAll(file); err != nil {
			return "", err
		}
		return file, nil
	}
}

// ReadImportFile reads a settings file without following symlinks,
// refusing non-regular files, and never buffering more than
// MaxBytes+1 bytes (Parse then reports the size error).
func ReadImportFile(path string, deleteAfter bool) ([]byte, error) {
	fh, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		if deleteAfter {
			os.Remove(path)
		}
		return nil, err
	}
	defer fh.Close()
	if deleteAfter {
		os.Remove(path)
	}
	fi, err := fh.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("設定檔不是一般檔案")
	}
	return io.ReadAll(io.LimitReader(fh, MaxBytes+1))
}
