// kmvpn-installer installs kmvpn on an OpenWrt router from a PC:
// it downloads the packages from the feed, uploads them over
// SSH, installs them, then applies the settings with
// "kmvpn settings import" on the router. Run without -config it
// serves a local web form instead of reading a config file.
// See docs/INSTALLER.md.
package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/p84183/km-openwrt/internal/api"
	"github.com/p84183/km-openwrt/internal/feed"
	"github.com/p84183/km-openwrt/internal/httpx"
	"github.com/p84183/km-openwrt/internal/settingsfile"
	"golang.org/x/crypto/ssh"
	"golang.org/x/term"
)

var version = "dev"

// The pinned public keys, embedded in the binary: the feed is not a
// trust root, so the key that verifies its packages never comes from
// the feed itself. Source of truth is key/ in the repo; these copies
// exist because go:embed cannot reach outside the package, and a test
// keeps them identical. Updating the keys: docs/FEED.md.
//
//go:embed km-openwrt.pem
var apkPubKey []byte

//go:embed km-openwrt.usign.pub
var usignPubKey []byte

// config is the installer file: installer data outside, the shared
// settings document (docs/SETTINGS.md) inside "settings", passed to
// the router unchanged for "kmvpn settings import" to validate.
type config struct {
	Router       string          `json:"router"`
	SSHPort      int             `json:"ssh_port,omitempty"`
	RootPassword string          `json:"root_password,omitempty"`
	FeedURL      string          `json:"feed_url,omitempty"`
	FeedToken    string          `json:"feed_token,omitempty"`
	Settings     json.RawMessage `json:"settings"`
	channel      string          // settings.update.channel, "" = stable
}

// feedURL is the channel's feed base: settings.update.channel picks
// stable (feed root) or test (test/); the settings document itself is
// still passed to the router unchanged, which stores the channel.
func (c *config) feedURL() string {
	url, _ := feed.ChannelURL(c.FeedURL, c.channel) // validated in validateConfig
	return url
}

// parseConfig only decodes the file; whether its contents are
// usable is validateConfig's call, so the web form can prefill
// from a file that is merely missing its secrets.
func parseConfig(path string) (*config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if runtime.GOOS != "windows" {
		if st, err := os.Stat(path); err == nil && st.Mode().Perm()&0o077 != 0 {
			fmt.Fprintf(os.Stderr, "警告: %s 其他使用者可讀，裡面有秘密，建議 chmod 600\n", path)
		}
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var c config
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("設定檔格式錯誤: %w", err)
	}
	if dec.More() {
		return nil, fmt.Errorf("設定檔格式錯誤: 多餘的內容")
	}
	return &c, nil
}

func loadConfig(path string) (*config, error) {
	c, err := parseConfig(path)
	if err != nil {
		return nil, err
	}
	if err := validateConfig(c, true); err != nil {
		return nil, err
	}
	return c, nil
}

// validateConfig checks a config from the file or the web form and
// fills the defaults (ssh_port, feed token from the settings). The
// settings document is parsed here with the router's own parser
// (settingsfile.Parse): channel decides where packages download
// from, so a document the router would refuse (version 1 carrying a
// channel, an unknown version, a non-string channel, ...) must fail
// before anything is downloaded or installed, not after. forInstall
// is false only when the web form reads a saved file back for
// prefill: a file saved without secrets has no token, and a
// hand-written one with only router/feed_token has no settings --
// neither is corruption, the form fills them in (channel is then
// stable, and settings that are present are still fully parsed).
// Installing (CLI or form submit) requires settings; the feed
// token is optional (the default feed is public, a token is only
// for a self-hosted private source).
func validateConfig(c *config, forInstall bool) error {
	if c.Router == "" || strings.ContainsAny(c.Router, " \t/") {
		return fmt.Errorf("router 要填路由器位址（例如 192.168.1.1）")
	}
	if c.SSHPort == 0 {
		c.SSHPort = 22
	}
	if c.SSHPort < 1 || c.SSHPort > 65535 {
		return fmt.Errorf("ssh_port 不在 1-65535")
	}
	if c.FeedURL != "" {
		if err := httpx.CheckURL(c.FeedURL); err != nil {
			return fmt.Errorf("feed_url %w，token 不能明文送出", err)
		}
	}
	c.channel = "stable"
	if forInstall || len(c.Settings) > 0 {
		s, err := settingsfile.Parse(c.Settings)
		if err != nil {
			return fmt.Errorf("settings %w", err)
		}
		// reuse the token/channel the settings will store on the
		// router (Parse reads a version 1 file as stable; a version
		// 2 file without channel downloads stable, as
		// docs/INSTALLER.md says)
		if c.FeedToken == "" && s.Settings.Update.Token != nil {
			c.FeedToken = *s.Settings.Update.Token
		}
		if s.Settings.Update.Channel != nil {
			c.channel = *s.Settings.Update.Channel
		}
	}
	return nil
}

// feedArch maps DISTRIB_ARCH to the feed directory label, the same
// mapping as kmvpn-setup on the router.
func feedArch(distrib string) (string, error) {
	switch {
	case strings.HasPrefix(distrib, "mipsel_"):
		return "mipsel", nil
	case strings.HasPrefix(distrib, "mips_"):
		return "mips", nil
	case strings.HasPrefix(distrib, "aarch64_"):
		return "aarch64", nil
	case distrib == "x86_64":
		return "x86_64", nil
	case strings.HasPrefix(distrib, "i386_"):
		return "i386", nil
	case strings.HasPrefix(distrib, "arm_cortex-a"):
		return "armv7", nil
	case strings.HasPrefix(distrib, "arm_arm926ej-s"), strings.HasPrefix(distrib, "arm_xscale"),
		strings.HasPrefix(distrib, "arm_arm1176jzf-s"), strings.HasPrefix(distrib, "arm_mpcore"):
		return "armv5", nil
	}
	return "", fmt.Errorf("不支援這台路由器的 CPU（%s）", distrib)
}

var verRe = regexp.MustCompile(`^([0-9]+)\.([0-9]+)\.([0-9]+)(?:-([0-9]+)(?:-g[0-9a-f]+)?|_p([0-9]+))?(?:-r[0-9]+|-dirty)?$`)

// sameVersion compares build.sh versions the way kmvpn-upgrade does:
// 0.3.8-5-gabc (feed), 0.3.8-5 (opkg) and 0.3.8_p5-r0 (apk) are equal.
func versionKey(v string) (string, bool) {
	m := verRe.FindStringSubmatch(strings.TrimSpace(v))
	if m == nil {
		return "", false
	}
	n := m[4] + m[5]
	if n == "" {
		n = "0"
	}
	parts := []string{m[1], m[2], m[3], n}
	for i, p := range parts {
		x, _ := strconv.Atoi(p)
		parts[i] = fmt.Sprintf("%09d", x)
	}
	return strings.Join(parts, ""), true
}

func sameVersion(a, b string) bool {
	ka, oka := versionKey(a)
	kb, okb := versionKey(b)
	return oka && okb && ka == kb
}

func newerVersion(a, b string) bool {
	ka, oka := versionKey(a)
	kb, okb := versionKey(b)
	return oka && okb && ka > kb
}

// ---- host key pinning ------------------------------------------------------

// hostKeys records first-seen SSH host key fingerprints, one
// "host:port SHA256:..." per line. A later mismatch aborts: the
// settings (with secrets) must not go to a different machine.
type hostKeys struct {
	path string
	// confirm, when set (web form), is asked before a first-seen
	// fingerprint is recorded; the SSH password is only sent after
	// the handshake, so rejecting here means it never leaves the PC.
	// Nil (CLI) keeps the record-and-print behaviour.
	confirm func(addr, fingerprint string) bool
}

func (h *hostKeys) callback(addr string) ssh.HostKeyCallback {
	return func(_ string, _ net.Addr, key ssh.PublicKey) error {
		fp := ssh.FingerprintSHA256(key)
		b, err := os.ReadFile(h.path)
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("讀取 %s 失敗，中止（不重新信任 host key）: %w", h.path, err)
		}
		if err == nil && runtime.GOOS != "windows" {
			if st, err := os.Stat(h.path); err != nil {
				return err
			} else if st.Mode().Perm()&0o077 != 0 {
				if err := os.Chmod(h.path, 0o600); err != nil {
					return err
				}
			}
		}
		for _, line := range strings.Split(string(b), "\n") {
			f := strings.Fields(line)
			if len(f) == 0 {
				continue
			}
			if len(f) != 2 || !strings.HasPrefix(f[1], "SHA256:") {
				return fmt.Errorf("%s 內容損壞，中止（不重新信任 host key）；修好或刪掉該檔再重跑", h.path)
			}
			if f[0] == addr {
				if f[1] != fp {
					return fmt.Errorf("路由器 SSH host key 變了（記錄 %s，現在 %s），中止；確定換了路由器才刪掉 %s 裡那一行", f[1], fp, h.path)
				}
				return nil
			}
		}
		if h.confirm != nil {
			if !h.confirm(addr, fp) {
				return fmt.Errorf("未確認路由器 SSH host key 指紋 %s，中止（密碼未送出）", fp)
			}
		} else {
			fmt.Printf("第一次連線，記錄路由器 SSH host key 指紋 %s（%s）\n", fp, h.path)
		}
		if err := os.MkdirAll(filepath.Dir(h.path), 0o700); err != nil {
			return err
		}
		f, err := os.OpenFile(h.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		defer f.Close()
		if err := f.Chmod(0o600); err != nil {
			return err
		}
		_, err = fmt.Fprintf(f, "%s %s\n", addr, fp)
		return err
	}
}

// ---- remote ----------------------------------------------------------------

type remote interface {
	run(cmd string, stdin []byte) (string, error)
	upload(path string, data []byte, mode os.FileMode) error
}

type sshRemote struct{ client *ssh.Client }

func (r *sshRemote) run(cmd string, stdin []byte) (string, error) {
	s, err := r.client.NewSession()
	if err != nil {
		return "", err
	}
	defer s.Close()
	if stdin != nil {
		s.Stdin = bytes.NewReader(stdin)
	}
	out, err := s.CombinedOutput(cmd)
	if err != nil {
		return string(out), fmt.Errorf("%s: %w", cmd, err)
	}
	return string(out), nil
}

// shellQuote single-quotes s for the router's shell. Upload paths
// contain feed file names, which a hostile feed controls; the feed
// whitelist (internal/feed) already rejects shell metacharacters, and
// this quoting is the second layer so a name can never become syntax.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// upload writes through the SSH channel (Dropbear has no sftp-server
// by default); the file content never appears in a command line.
func (r *sshRemote) upload(path string, data []byte, mode os.FileMode) error {
	q := shellQuote(path)
	cmd := fmt.Sprintf("cat > %s && chmod %04o %s", q, mode.Perm(), q)
	_, err := r.run(cmd, data)
	return err
}

func dial(c *config, password, knownHosts string, confirm func(addr, fingerprint string) bool) (*sshRemote, error) {
	addr := net.JoinHostPort(c.Router, strconv.Itoa(c.SSHPort))
	conn, err := net.DialTimeout("tcp", addr, 15*time.Second)
	if err != nil {
		return nil, fmt.Errorf("連不上路由器 %s：位址或 SSH port 錯，或路由器沒開 SSH（%v）", addr, err)
	}
	// The handshake deadline must not fire while the web user reads
	// the fingerprint: clear it for the confirmation, then allow
	// 30s for the rest of the handshake.
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second))
	if confirm != nil {
		ask := confirm
		confirm = func(a, fp string) bool {
			_ = conn.SetDeadline(time.Time{})
			ok := ask(a, fp)
			_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
			return ok
		}
	}
	cfg := &ssh.ClientConfig{
		User: "root",
		Auth: []ssh.AuthMethod{
			ssh.Password(password),
			ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
				answers := make([]string, len(questions))
				for i := range answers {
					answers[i] = password
				}
				return answers, nil
			}),
		},
		HostKeyCallback: (&hostKeys{path: knownHosts, confirm: confirm}).callback(addr),
		Timeout:         15 * time.Second,
	}
	sshConn, chans, reqs, err := ssh.NewClientConn(conn, addr, cfg)
	if err != nil {
		_ = conn.Close()
		if e := err.Error(); strings.Contains(e, "unable to authenticate") {
			// The methods tried are the ones the router offered.
			if strings.Contains(e, "password") || strings.Contains(e, "keyboard-interactive") {
				return nil, fmt.Errorf("路由器 root 密碼錯誤，或路由器沒允許 root 用密碼登入（%s；LuCI 的 System → Administration → SSH Access 打開 Allow root logins with password）", addr)
			}
			return nil, fmt.Errorf("路由器 %s 不接受密碼登入：請在 LuCI 的 System → Administration → SSH Access 打開 Password authentication 和 Allow root logins with password", addr)
		}
		return nil, fmt.Errorf("SSH 連線 %s 失敗: %w", addr, err)
	}
	_ = conn.SetDeadline(time.Time{})
	return &sshRemote{ssh.NewClient(sshConn, chans, reqs)}, nil
}

// detect reads what the install needs from the router in one go.
type routerInfo struct {
	distrib, arch, pm, current, uiCurrent                string
	kmvpnEnabled, kmvpnRunning, feedEnabled, feedRunning bool
}

const detectScript = `
. /etc/openwrt_release 2>/dev/null || { echo "not-openwrt"; exit 1; }
echo "distrib=$DISTRIB_ARCH"
if command -v apk >/dev/null 2>&1; then
  echo "pm=apk"
  echo "ui=$(apk list --installed luci-app-kmvpn 2>/dev/null | awk '$1 ~ /^luci-app-kmvpn-/ { sub(/^luci-app-kmvpn-/, "", $1); print $1; exit }')"
else
  echo "pm=opkg"
  echo "ui=$(opkg status luci-app-kmvpn 2>/dev/null | awk '/^Status:.* installed/ { i=1 } /^Version:/ { v=$2 } END { if (i) print v }')"
fi
echo "current=$(/usr/bin/kmvpn version 2>/dev/null)"
[ -x /etc/init.d/kmvpn ] && /etc/init.d/kmvpn enabled 2>/dev/null && echo "kmvpn_enabled=1"
pid=$(cat /var/run/kmvpn/owner.pid 2>/dev/null)
[ -n "$pid" ] && [ "$(cat /proc/$pid/comm 2>/dev/null)" = kmvpn ] && echo "kmvpn_running=1"
[ -x /etc/init.d/kmvpn-feed ] && /etc/init.d/kmvpn-feed enabled 2>/dev/null && echo "feed_enabled=1"
grep -qF '# kmvpn-upgrade auto' /etc/crontabs/root 2>/dev/null && echo "feed_running=1"
true
`

func detect(r remote) (*routerInfo, error) {
	out, err := r.run("sh -s", []byte(detectScript))
	if err != nil {
		return nil, fmt.Errorf("偵測路由器失敗（是 OpenWrt 嗎？）: %v\n%s", err, out)
	}
	info := &routerInfo{}
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch k {
		case "distrib":
			info.distrib = v
		case "pm":
			info.pm = v
		case "current":
			info.current = v
		case "ui":
			info.uiCurrent = v
		case "kmvpn_enabled":
			info.kmvpnEnabled = v == "1"
		case "kmvpn_running":
			info.kmvpnRunning = v == "1"
		case "feed_enabled":
			info.feedEnabled = v == "1"
		case "feed_running":
			info.feedRunning = v == "1"
		}
	}
	if info.pm != "apk" && info.pm != "opkg" {
		return nil, fmt.Errorf("偵測路由器失敗: %s", strings.TrimSpace(out))
	}
	if info.arch, err = feedArch(info.distrib); err != nil {
		return nil, err
	}
	return info, nil
}

// feedSubdir is the feed directory for a router's package manager:
// scripts/mkfeed.sh names them by package format (apk/, ipk/), not by
// the opkg command.
func feedSubdir(pm, arch string) string {
	if pm == "opkg" {
		return "ipk/" + arch
	}
	return pm + "/" + arch
}

// restoreScript puts the services back to their pre-install state after
// a failed install: $1 kmvpn boot-enabled, $2 kmvpn running, $3
// kmvpn-feed boot-enabled, $4 its auto-update cron entry present
// (each 0/1, recorded by detect). opkg prerm
// stops and disables the services and does not undo it, but a router
// whose VPN was deliberately off must not be switched on by a failure.
const restoreScript = `
restore_services() {
  init=${KMVPN_INIT_DIR:-/etc/init.d}
  if [ -x "$init/kmvpn" ]; then
    [ "$2" = 1 ] || "$init/kmvpn" stop >/dev/null 2>&1
    if [ "$1" = 1 ]; then "$init/kmvpn" enable 2>/dev/null; else "$init/kmvpn" disable 2>/dev/null; fi
    [ "$2" = 1 ] && "$init/kmvpn" start >/dev/null 2>&1
  fi
  if [ -x "$init/kmvpn-feed" ]; then
    [ "$4" = 1 ] || "$init/kmvpn-feed" stop >/dev/null 2>&1
    if [ "$3" = 1 ]; then "$init/kmvpn-feed" enable 2>/dev/null; else "$init/kmvpn-feed" disable 2>/dev/null; fi
    [ "$4" = 1 ] && "$init/kmvpn-feed" start >/dev/null 2>&1
  fi
  true
}
`

// installScript runs on the router with the uploaded files in $1 and
// the feed version in $7. Same checks as kmvpn-setup/kmvpn-upgrade:
// files.txt checksums, the pinned apk signature (embedded key) or the
// usign-signed Packages index, each package's internal name/version
// against the feed version, exactly one of each package. Kill switch
// stays blocking while kmvpn is replaced.
const installScript = restoreScript + `
set -u
dir=$1 pm=$2 latest=$7
cd "$dir" || exit 1
# internal name/version of a package file, "name version", and the
# check against the feed version: VERSION/files.txt are unsigned, so
# an old signed package served under a new version is refused here,
# like kmvpn-upgrade. apk spells X.Y.Z-N-g<hash> as X.Y.Z_pN-r0.
pkg_id() {
  case "$1" in
  *.apk) apk adbdump "$1" 2>/dev/null | awk '$1 == "name:" && !n { n = $2 } $1 == "version:" && !v { v = $2 } n && v { print n, v; exit }' ;;
  *.ipk) tar -xzOf "$1" ./control.tar.gz 2>/dev/null | tar -xzOf - ./control 2>/dev/null |
    awk '$1 == "Package:" { n = $2 } $1 == "Version:" { v = $2 } END { if (n && v) print n, v }' ;;
  esac
}
check_pkg() { # file expected-name
  local id name ver want
  id=$(pkg_id "$1") name=${id%% *} ver=${id#* }
  case "$1" in
  *.apk)
    ver=$(echo "$ver" | sed -E 's/-r[0-9]+$//; s/_p([0-9]+)$/-\1/')
    want=$(echo "$latest" | sed -E 's/-([0-9]+)-g[0-9a-f]+.*$/-\1/; s/-dirty$//')
    ;;
  *) want=$latest ;;
  esac
  [ "$name" = "$2" ] && [ "$ver" = "$want" ] || {
    echo "${1##*/} 內部是 ${name:-不明} ${ver:-不明}，不是 $2 $want，拒絕安裝"; return 1; }
}
# exactly one of each package: apk packages are noarch, so a second
# kmvpn-*.apk (another CPU's) cannot be told apart by arch
n_kmvpn=0 n_luci=0
for f in kmvpn-*.apk kmvpn_*.ipk; do [ -f "$f" ] && n_kmvpn=$((n_kmvpn + 1)); done
for f in luci-app-kmvpn-*.apk luci-app-kmvpn_*.ipk; do [ -f "$f" ] && n_luci=$((n_luci + 1)); done
[ "$n_kmvpn" = 1 ] && [ "$n_luci" = 1 ] || { echo "kmvpn/luci-app-kmvpn 套件不是各恰好一份，拒絕安裝"; exit 1; }
for f in *; do
  [ "$f" = files.txt ] && continue
  case "$f" in km-openwrt.pem|km-openwrt.usign.pub) continue ;;
    kmvpn-*.apk|luci-app-kmvpn-*.apk|kmvpn_*.ipk|luci-app-kmvpn_*.ipk) ;;
    # the feed indexes scripts/mkfeed.sh writes next to the packages
    packages.adb|Packages|Packages.gz|Packages.sig) ;;
    *) echo "不認識的檔案 $f，拒絕安裝"; exit 1 ;;
  esac
  want=$(awk -v n="$f" '$2 == n { print tolower($1); exit }' files.txt)
  [ -n "$want" ] && [ "$want" = "$(sha256sum "$f" | cut -d' ' -f1)" ] || {
    echo "$f 的 checksum 跟 files.txt 不符"; exit 1; }
done
# keep LAN traffic blocked while the old kmvpn is stopped (DECISIONS D6)
hold=
if [ "$(uci -q get kmvpn.main.enabled)" = 1 ]; then
  case "$(uci -q get kmvpn.main.kill_switch)" in
    0|false|off|no) ;;
    *) mkdir -p /var/run/kmvpn && touch /var/run/kmvpn/shutdown && hold=1 ;;
  esac
fi
rc=0
if [ "$pm" = apk ]; then
  # pinned signature first: --keys-dir holds only the public key
  # embedded in the installer, never one from the feed or whatever
  # else is in /etc/apk/keys. apk add still uses /etc/apk/keys, so
  # dependencies can come from the official repositories.
  mkdir -p keys && cp km-openwrt.pem keys/km-openwrt.pem || rc=1
  if [ $rc = 0 ]; then
    for f in ./kmvpn-*.apk ./luci-app-kmvpn-*.apk; do
      # absolute: apk resolves a relative --keys-dir against the root
      # (/keys), and every package would come out UNTRUSTED
      apk --keys-dir "$PWD/keys" verify "$f" >/dev/null || { echo "$f 不是用 km-openwrt 公鑰簽的，拒絕安裝"; rc=1; continue; }
      case "$f" in
      ./luci-app-kmvpn-*) check_pkg "$f" luci-app-kmvpn || rc=1 ;;
      *) check_pkg "$f" kmvpn || rc=1 ;;
      esac
    done
  fi
  # apk add trusts /etc/apk/keys, not the pin directory: after a key
  # rotation only the old key may be there, and add would refuse the
  # verified packages as untrusted. Put the pin key at the
  # package-owned name (the copy the kmvpn package ships) so add
  # trusts what verify checked; the hand-placed km-openwrt.pem is
  # not touched. Not yet checked on a real 25.12 router.
  apk_keys=${KMVPN_APK_KEYS_DIR:-/etc/apk/keys}
  if [ $rc = 0 ]; then
    mkdir -p "$apk_keys" && cp km-openwrt.pem "$apk_keys/km-openwrt-kmvpn.pem" || rc=1
  fi
  [ $rc = 0 ] && { apk update >/dev/null 2>&1; apk add --force-reinstall ./kmvpn-*.apk ./luci-app-kmvpn-*.apk || rc=1; }
else
  # Always verify with the uploaded key, like kmvpn-setup: a stock
  # router's /etc/opkg/keys holds OpenWrt's own keys, not ours.
  usign -V -q -m Packages -x Packages.sig -p km-openwrt.usign.pub || rc=1
  if [ $rc != 0 ]; then echo "Packages 簽章驗證失敗"; fi
  if [ $rc = 0 ]; then
    for f in ./*.ipk; do
      name=${f#./}
      case "$name" in
      luci-app-kmvpn_*) check_pkg "$f" luci-app-kmvpn || rc=1 ;;
      *) check_pkg "$f" kmvpn || rc=1 ;;
      esac
      want=$(awk -v n="$name" '$1 == "Filename:" { hit = ($2 == n) } hit && $1 == "SHA256sum:" { print tolower($2); exit }' Packages)
      [ -n "$want" ] && [ "$want" = "$(sha256sum "$f" | cut -d' ' -f1)" ] || {
        echo "$name 的 checksum 跟簽章過的 Packages 不符"; rc=1; }
    done
  fi
  if [ $rc = 0 ]; then
    if ! opkg status kmod-tun 2>/dev/null | grep -q '^Status:.* installed' \
       || ! opkg status ca-bundle 2>/dev/null | grep -q '^Status:.* installed'; then
      opkg update >/dev/null 2>&1
    fi
    # --force-downgrade, not --force-reinstall: --force-reinstall
    # removes kmvpn before its preinst runs, so a preinst that refuses
    # (DECISIONS D6f) leaves no kmvpn at all; an aborted upgrade or
    # downgrade keeps the old one. The same version is never
    # reinstalled here (only the settings are applied).
    opkg install --force-downgrade ./kmvpn_*.ipk ./luci-app-kmvpn_*.ipk || rc=1
  fi
fi
[ $rc != 0 ] && restore_services "$3" "$4" "$5" "$6"
# keep the verified packages for an update rollback (DECISIONS D6p)
[ $rc = 0 ] && /usr/sbin/kmvpn-upgrade keep "$PWD"/*.apk "$PWD"/*.ipk "$PWD"/keys/km-openwrt.pem >/dev/null 2>&1
if [ -n "$hold" ]; then
  n=0
  while [ -e /var/run/kmvpn/shutdown ] && [ $n -lt 60 ]; do sleep 2; n=$((n+2)); done
  if [ -e /var/run/kmvpn/shutdown ]; then
    pid=$(cat /var/run/kmvpn/owner.pid 2>/dev/null)
    if { [ -n "$pid" ] && [ "$(cat /proc/$pid/comm 2>/dev/null)" = kmvpn ]; } || pidof kmvpn >/dev/null 2>&1; then
      echo "kmvpn 還在啟動，kill switch 繼續封鎖（不解除）"
    else
      echo "VPN 沒有在執行，解除 kill switch 封鎖"
      rm -f /var/run/kmvpn/shutdown
      [ -x /usr/bin/kmvpn ] && /usr/bin/kmvpn cleanup >/dev/null 2>&1
    fi
  fi
fi
exit $rc
`

func install(r remote, c *config, info *routerInfo, latest string, out io.Writer) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	fc := &feed.Client{URL: c.feedURL(), Token: c.FeedToken, HTTP: &http.Client{Timeout: 5 * time.Minute}}

	dir, err := os.MkdirTemp("", "kmvpn-installer-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	sub := feedSubdir(info.pm, info.arch)
	fmt.Fprintf(out, "下載 %s（%s）…\n", latest, sub)
	if err := fc.Sync(ctx, sub, dir, func(f string, a ...any) {
		fmt.Fprintf(out, "  "+f+"\n", a...)
	}); err != nil {
		return fmt.Errorf("從 feed 下載失敗: %w", err)
	}
	keyName, key := "km-openwrt.usign.pub", usignPubKey
	if info.pm == "apk" {
		keyName, key = "km-openwrt.pem", apkPubKey
	}

	tmp, err := remoteTempDir(r)
	if err != nil {
		return err
	}
	defer r.run("rm -rf "+tmp, nil)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return err
		}
		if err := r.upload(tmp+"/"+e.Name(), data, 0o644); err != nil {
			return fmt.Errorf("上傳 %s 失敗: %w", e.Name(), err)
		}
	}
	if err := r.upload(tmp+"/"+keyName, key, 0o644); err != nil {
		return fmt.Errorf("上傳公鑰失敗: %w", err)
	}
	fmt.Fprintf(out, "安裝 %s 到路由器（VPN 會中斷幾秒）…\n", latest)
	bit := func(b bool) int {
		if b {
			return 1
		}
		return 0
	}
	cmd := fmt.Sprintf("sh -s -- %s %s %d %d %d %d %s", tmp, info.pm,
		bit(info.kmvpnEnabled), bit(info.kmvpnRunning), bit(info.feedEnabled), bit(info.feedRunning),
		shellQuote(latest))
	if outStr, err := r.run(cmd, []byte(installScript)); err != nil {
		return fmt.Errorf("套件安裝失敗，已還原: %v\n%s", err, outStr)
	} else if strings.TrimSpace(outStr) != "" {
		fmt.Fprint(out, outStr)
	}
	return nil
}

var tmpDirRe = regexp.MustCompile(`^/tmp/kmvpn-installer\.[A-Za-z0-9]+$`)

func remoteTempDir(r remote) (string, error) {
	out, err := r.run(`d=$(mktemp -d /tmp/kmvpn-installer.XXXXXX) && chmod 700 "$d" && echo "$d"`, nil)
	if dir := strings.TrimSpace(out); tmpDirRe.MatchString(dir) {
		return dir, nil
	}
	return "", fmt.Errorf("無法在路由器建立暫存目錄: %v %s", err, out)
}

func applySettings(r remote, c *config, out io.Writer) error {
	tmp, err := remoteTempDir(r)
	if err != nil {
		return err
	}
	defer r.run("rm -rf "+tmp, nil)
	if err := r.upload(tmp+"/settings.json", c.Settings, 0o600); err != nil {
		return fmt.Errorf("上傳設定失敗: %w", err)
	}
	outStr, err := r.run("/usr/bin/kmvpn settings import -file "+tmp+"/settings.json -delete-input", nil)
	if err != nil {
		return fmt.Errorf("套用設定失敗: %v\n%s", err, outStr)
	}
	fmt.Fprintf(out, "設定已套用: %s", outStr)
	return nil
}

// expectedEnabled is the on/off the settings ask for; absent means the
// router value stays, so read it back after the import.
func expectedEnabled(r remote, c *config) (bool, error) {
	var s struct {
		Settings struct {
			VPN struct {
				Enabled *bool `json:"enabled"`
			} `json:"vpn"`
		} `json:"settings"`
	}
	if json.Unmarshal(c.Settings, &s) == nil && s.Settings.VPN.Enabled != nil {
		return *s.Settings.VPN.Enabled, nil
	}
	out, err := r.run("uci -q get kmvpn.main.enabled", nil)
	if err != nil {
		return false, fmt.Errorf("讀取 kmvpn enabled 設定失敗: %v\n%s", err, out)
	}
	return strings.TrimSpace(out) == "1", nil
}

// reportStatus waits for the VPN the settings ask for. since is when the
// kmvpn running before the import started (statusSince): an error from a
// later run is this install's own and ends the wait at once.
func reportStatus(r remote, c *config, since int64, out io.Writer) error {
	enabled, err := expectedEnabled(r, c)
	if err != nil {
		return err
	}
	return pollStatus(r, enabled, since, 15, 2*time.Second, out)
}

func statusSince(r remote) int64 {
	s, err := r.run("/usr/bin/kmvpn status", nil)
	var st status
	if err != nil || json.Unmarshal([]byte(s), &st) != nil {
		return math.MaxInt64 // unknown: no early end, wait the full time
	}
	return st.Since
}

type status struct {
	State      string `json:"state"`
	Message    string `json:"message"`
	Since      int64  `json:"since"`
	Account    string `json:"account_state"`
	KSPaused   bool   `json:"kill_switch_paused"`
	Server     string `json:"server"`
	FWBackend  string `json:"fw_backend"`
	GuardError string `json:"guard_error"`
	DNSError   string `json:"dns_error"`
	NTPError   string `json:"ntp_error"`
	AccelError string `json:"accel_error"`
}

func pollStatus(r remote, enabled bool, since int64, attempts int, interval time.Duration, out io.Writer) error {
	// Only the expected success state returns early: the import's
	// restart is asynchronous, so early polls can still read the
	// pre-import status (synthetic stopped on a fresh install, the
	// old error, or connected while disabling). Anything else is
	// retried until the attempts run out, then reported as-is.
	var last string
	var st status
	var errs []string
	for i := 0; i < attempts; i++ {
		s, err := r.run("/usr/bin/kmvpn status", nil)
		if err != nil {
			return fmt.Errorf("讀取狀態失敗: %v\n%s", err, s)
		}
		last = strings.TrimSpace(s)
		st = status{}
		errs = nil
		if json.Unmarshal([]byte(last), &st) == nil {
			for _, e := range []struct{ name, msg string }{
				{"防護", st.GuardError}, {"DNS 防護", st.DNSError}, {"NTP 直連", st.NTPError}, {"硬體加速", st.AccelError},
			} {
				if e.msg != "" {
					errs = append(errs, e.name+": "+e.msg)
				}
			}
			if len(errs) == 0 {
				if enabled && st.State == "connected" {
					fmt.Fprintf(out, "VPN 已連線（%s，防火牆後端 %s）\n", st.Server, st.FWBackend)
					if strings.Contains(st.Account, "免費模式") {
						fmt.Fprintf(out, "注意：帳號%s\n", st.Account)
					}
					var q api.Left // best effort: an older kmvpn has no "quota"
					qs, err := r.run("/usr/bin/kmvpn quota", nil)
					if err == nil && json.Unmarshal([]byte(qs), &q) == nil {
						fmt.Fprintf(out, "剩餘天數 %s，剩餘流量 %s\n", q.Days, q.Data)
					} else if strings.HasPrefix(qs, "查詢剩餘流量失敗") {
						fmt.Fprint(out, qs)
					}
					return nil
				}
				if !enabled && st.State == "stopped" {
					fmt.Fprintln(out, "VPN 目前是關閉狀態（依設定）")
					return nil
				}
			}
			if st.State == "error" && st.Since > since {
				break
			}
		}
		if i+1 < attempts {
			time.Sleep(interval)
		}
	}
	switch {
	case len(errs) > 0:
		return fmt.Errorf("防護沒有生效: %s", strings.Join(errs, "；"))
	case st.State == "error":
		hint := ""
		if st.KSPaused {
			hint = "；路由器每 10 分鐘自動重試，這段時間 kill switch 暫停，區網走一般網路"
		}
		return fmt.Errorf("VPN 沒有連上：%s%s", st.Message, hint)
	case enabled && st.State == "stopped":
		return fmt.Errorf("VPN 服務沒有起來")
	case st.Message != "":
		return fmt.Errorf("VPN 30 秒內沒有連上（重試中：%s），路由器會繼續重試", st.Message)
	default:
		return fmt.Errorf("VPN 30 秒內沒有連上（狀態 %s），路由器會繼續重試", last)
	}
}

func run(configPath, knownHosts string, out io.Writer) error {
	c, err := loadConfig(configPath)
	if err != nil {
		return err
	}
	password := c.RootPassword
	if password == "" {
		if !term.IsTerminal(int(os.Stdin.Fd())) {
			return fmt.Errorf("config 沒有 root_password，又不是在終端機執行，無法輸入密碼")
		}
		fmt.Fprintf(os.Stderr, "路由器 root 密碼（%s）: ", c.Router)
		b, err := term.ReadPassword(int(os.Stdin.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return err
		}
		password = string(b)
	}
	return installConfig(c, password, knownHosts, out, nil)
}

// installConfig is the install flow shared by the CLI and the web
// form: dial, detect, download and install unless already current,
// apply the settings, then report the VPN status.
func installConfig(c *config, password, knownHosts string, out io.Writer, confirm func(addr, fingerprint string) bool) error {
	if err := checkAccount(c, out); err != nil {
		return err
	}
	r, err := dial(c, password, knownHosts, confirm)
	if err != nil {
		return err
	}
	defer r.client.Close()

	info, err := detect(r)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "路由器 %s：%s，%s，目前 kmvpn %s、LuCI %s\n",
		c.Router, info.distrib, info.pm, orNone(info.current), orNone(info.uiCurrent))

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	latest, err := (&feed.Client{URL: c.feedURL(), Token: c.FeedToken}).Version(ctx)
	if err != nil {
		return fmt.Errorf("讀取 feed 版本失敗: %w", err)
	}
	if sameVersion(info.current, latest) && sameVersion(info.uiCurrent, latest) {
		fmt.Fprintf(out, "已是最新版 %s，只套用設定\n", latest)
	} else {
		if newerVersion(info.current, latest) || newerVersion(info.uiCurrent, latest) {
			fmt.Fprintf(out, "警告: 路由器上的版本比 feed 的 %s 新，將降版重裝\n", latest)
		}
		if err := install(r, c, info, latest, out); err != nil {
			return err
		}
	}
	since := statusSince(r)
	if err := applySettings(r, c, out); err != nil {
		return err
	}
	v, err := r.run("/usr/bin/kmvpn version", nil)
	if err != nil {
		return fmt.Errorf("安裝後 kmvpn 無法執行: %v\n%s", err, v)
	}
	fmt.Fprintf(out, "kmvpn 版本 %s\n", strings.TrimSpace(v))
	if err := reportStatus(r, c, since, out); err != nil {
		return fmt.Errorf("已裝好並套用設定，但%w。改好設定再按「安裝」只會重新套用設定", err)
	}
	return nil
}

// newAPI is the KM API client for the account check and the form's
// quota button (a variable so tests can point it at their server).
var newAPI = func(apiURL string) *api.Client { return api.New(apiURL, false, 2, "zh_tw", "1.9") }

// checkAccount logs in with the settings' account and password before the
// router is touched. Only the server refusing them stops the install; a PC
// that cannot reach the API (the router may still) only gets a warning.
// Settings that turn the VPN off are not checked: they never log in.
func checkAccount(c *config, out io.Writer) error {
	f, err := settingsfile.Parse(c.Settings)
	if err != nil {
		return nil // validated already; the router's import reports it
	}
	v := f.Settings.VPN
	if v.Account == nil || v.Password == nil || *v.Password == "" || (v.Enabled != nil && !*v.Enabled) {
		return nil
	}
	n, _ := strconv.Atoi(*v.Account)
	apiURL := ""
	if v.APIURL != nil {
		apiURL = *v.APIURL
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_, err = newAPI(apiURL).Login(ctx, n, *v.Password)
	var ae *api.APIError
	switch {
	case errors.As(err, &ae):
		return fmt.Errorf("KM 帳號登入被拒：%s（路由器沒有任何變動）", api.Text(err))
	case err != nil:
		fmt.Fprintf(out, "警告：電腦連不到 KM 伺服器，沒辦法先檢查帳號密碼，繼續安裝（%v）\n", err)
	}
	return nil
}

func orNone(s string) string {
	if s == "" {
		return "未安裝"
	}
	return s
}

func main() {
	fs := flag.NewFlagSet("kmvpn-installer", flag.ExitOnError)
	configPath := fs.String("config", "kmvpn-installer.json", "安裝設定檔（見 docs/INSTALLER.md）")
	home, _ := os.UserHomeDir()
	knownHosts := fs.String("known-hosts", filepath.Join(home, ".kmvpn-installer-known-hosts"), "記錄路由器 SSH host key 指紋的檔案")
	showVersion := fs.Bool("version", false, "顯示版本")
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "kmvpn-installer %s：從電腦安裝 kmvpn 到 OpenWrt 路由器\n\n用法: kmvpn-installer [-config 檔案] [-known-hosts 檔案]\n沒給 -config 時開啟本機網頁表單（雙擊執行）；給了 -config 就讀設定檔安裝。\n\n", version)
		fs.PrintDefaults()
	}
	_ = fs.Parse(os.Args[1:])
	if *showVersion {
		fmt.Println(version)
		return
	}
	// No -config (a double-click) opens the web form; an explicit
	// -config is the CLI/batch path and behaves as before.
	configGiven := false
	fs.Visit(func(f *flag.Flag) { configGiven = configGiven || f.Name == "config" })
	if !configGiven && fs.NArg() == 0 {
		if err := runWeb(*knownHosts, os.Stdout); err != nil {
			fmt.Fprintf(os.Stderr, "失敗: %v\n", err)
			os.Exit(1)
		}
		return
	}
	if err := run(*configPath, *knownHosts, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "失敗: %v\n", err)
		os.Exit(1)
	}
}
