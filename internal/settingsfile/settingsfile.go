// Package settingsfile defines the shared KM VPN settings file used by
// LuCI import/export and, later, the computer-side installer. The wire
// format is documented in docs/SETTINGS.md; keep the two in sync.
package settingsfile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/p84183/km-openwrt/internal/httpx"
)

const (
	FormatName = "kmvpn-settings"
	// Version 2 adds update.channel. Version 1 files (no channel)
	// still import, as stable; exports are always Version.
	Version  = 2
	MaxBytes = 64 * 1024
)

type File struct {
	Format          string   `json:"format"`
	Version         int      `json:"version"`
	SecretsIncluded bool     `json:"secrets_included"`
	Settings        Settings `json:"settings"`
}

type Settings struct {
	VPN    VPNSettings    `json:"vpn"`
	Update UpdateSettings `json:"update"`
}

// Pointer fields distinguish "absent" (leave the router value alone on
// import) from an explicit value. Secret fields that are absent or empty
// also leave the router value alone: an import can set a secret, never
// clear one.
type VPNSettings struct {
	Enabled        *bool   `json:"enabled,omitempty"`
	Account        *string `json:"account,omitempty"`
	Password       *string `json:"password,omitempty"`
	Token          *string `json:"token,omitempty"`
	LineID         *int    `json:"line_id,omitempty"`
	ServerID       *int    `json:"server_id,omitempty"`
	Mode           *string `json:"mode,omitempty"`
	Protocol       *string `json:"protocol,omitempty"`
	ClientType     *int    `json:"client_type,omitempty"`
	Lang           *string `json:"lang,omitempty"`
	AppVersion     *string `json:"app_version,omitempty"`
	APIURL         *string `json:"api_url,omitempty"`
	DomainFallback *bool   `json:"domain_fallback,omitempty"`
	MTU            *int    `json:"mtu,omitempty"`
	DNS            *string `json:"dns,omitempty"`
	ForeignDNS     *string `json:"foreign_dns,omitempty"`
	NTPDirect      *bool   `json:"ntp_direct,omitempty"`
	KillSwitch     *bool   `json:"kill_switch,omitempty"`
	BlockOnCrash   *bool   `json:"block_on_crash,omitempty"`
	DNSRedirect    *bool   `json:"dns_redirect,omitempty"`
	BlockIPv6      *bool   `json:"block_ipv6,omitempty"`
	FWBackend      *string `json:"fw_backend,omitempty"`
	AccelOff       *bool   `json:"accel_off,omitempty"`
	CNUpdate       *bool   `json:"cn_update,omitempty"`
	CNUpdateURL    *string `json:"cn_update_url,omitempty"`
}

type UpdateSettings struct {
	URL         *string `json:"url,omitempty"`
	Token       *string `json:"token,omitempty"`
	Channel     *string `json:"channel,omitempty"` // stable | test (version 2+)
	AutoUpgrade *bool   `json:"auto_upgrade,omitempty"`
	UpgradeTime *string `json:"upgrade_time,omitempty"`
}

func Bool(v bool) *bool       { return &v }
func Int(v int) *int          { return &v }
func String(v string) *string { return &v }

// Parse validates the size, JSON shape (including duplicate keys and
// unknown fields) and every field value. It does not merge the file with
// the router's current settings; Manager.Import does that.
func Parse(b []byte) (*File, error) {
	if len(b) == 0 {
		return nil, fmt.Errorf("設定檔是空的")
	}
	if len(b) > MaxBytes {
		return nil, fmt.Errorf("設定檔太大（%d bytes，上限 %d）", len(b), MaxBytes)
	}
	if err := checkJSONShape(b); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var f File
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("設定檔格式錯誤: %w", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return nil, fmt.Errorf("設定檔格式錯誤: JSON 後面有多餘內容")
	}
	if err := f.Validate(); err != nil {
		return nil, err
	}
	if f.Version == 1 {
		// a version 1 file predates channels: importing it means
		// stable, even on a router currently on test (the downgrade
		// guard still refuses to install the older stable by itself)
		f.Settings.Update.Channel = String("stable")
	}
	return &f, nil
}

// checkJSONShape rejects duplicate object keys (encoding/json would keep
// the last one silently) and absurd nesting before the typed decode.
func checkJSONShape(b []byte) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var walk func(depth int) error
	walk = func(depth int) error {
		if depth > 8 {
			return fmt.Errorf("設定檔格式錯誤: JSON 巢狀太深")
		}
		tok, err := dec.Token()
		if err != nil {
			return fmt.Errorf("設定檔格式錯誤: %w", err)
		}
		delim, ok := tok.(json.Delim)
		if !ok {
			return nil
		}
		switch delim {
		case '{':
			seen := map[string]bool{}
			for dec.More() {
				ktok, err := dec.Token()
				if err != nil {
					return fmt.Errorf("設定檔格式錯誤: %w", err)
				}
				key, _ := ktok.(string)
				if seen[key] {
					return fmt.Errorf("設定檔格式錯誤: 欄位 %q 重複", key)
				}
				seen[key] = true
				if err := walk(depth + 1); err != nil {
					return err
				}
			}
		case '[':
			for dec.More() {
				if err := walk(depth + 1); err != nil {
					return err
				}
			}
		default:
			return fmt.Errorf("設定檔格式錯誤")
		}
		if _, err := dec.Token(); err != nil {
			return fmt.Errorf("設定檔格式錯誤: %w", err)
		}
		return nil
	}
	if err := walk(0); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return fmt.Errorf("設定檔格式錯誤: JSON 後面有多餘內容")
	}
	return nil
}

var (
	accountRe    = regexp.MustCompile(`^[0-9]{0,16}$`)
	appVersionRe = regexp.MustCompile(`^[0-9A-Za-z][0-9A-Za-z._+-]{0,31}$`)
)

func (f *File) Validate() error {
	if f.Format != FormatName {
		return fmt.Errorf("不是 KM VPN 設定檔（format 必須是 %q）", FormatName)
	}
	if f.Version != 1 && f.Version != Version {
		return fmt.Errorf("不支援的設定檔版本 %d（這個版本支援 1 與 %d）", f.Version, Version)
	}
	if f.Version == 1 && f.Settings.Update.Channel != nil {
		return fmt.Errorf("update.channel 需要設定檔版本 %d", Version)
	}
	v := &f.Settings.VPN
	u := &f.Settings.Update
	if !f.SecretsIncluded {
		for name, p := range map[string]*string{
			"vpn.password": v.Password, "vpn.token": v.Token, "update.token": u.Token,
		} {
			if p != nil {
				return fmt.Errorf("secrets_included 是 false，但檔案含 %s", name)
			}
		}
	}
	if v.Account != nil && !accountRe.MatchString(*v.Account) {
		return fmt.Errorf("vpn.account 必須是最多 16 位的數字")
	}
	for name, p := range map[string]*string{
		"vpn.password": v.Password, "vpn.token": v.Token, "update.token": u.Token,
	} {
		if err := checkString(name, p, 4096); err != nil {
			return err
		}
	}
	for name, p := range map[string]*int{"vpn.line_id": v.LineID, "vpn.server_id": v.ServerID} {
		if p != nil && (*p < 0 || *p > 2147483647) {
			return fmt.Errorf("%s 超出範圍", name)
		}
	}
	if err := checkEnum("vpn.mode", v.Mode, "global", "smart"); err != nil {
		return err
	}
	if err := checkEnum("vpn.protocol", v.Protocol, "auto", "udp", "tcp"); err != nil {
		return err
	}
	if v.ClientType != nil {
		switch *v.ClientType {
		case 1, 2, 3, 4, 5, 7:
		default:
			return fmt.Errorf("vpn.client_type 不支援的值 %d", *v.ClientType)
		}
	}
	if err := checkEnum("vpn.lang", v.Lang, "zh_tw", "en"); err != nil {
		return err
	}
	if v.AppVersion != nil && *v.AppVersion != "" && !appVersionRe.MatchString(*v.AppVersion) {
		return fmt.Errorf("vpn.app_version 格式錯誤")
	}
	if err := checkString("vpn.app_version", v.AppVersion, 32); err != nil {
		return err
	}
	for name, p := range map[string]*string{
		"vpn.api_url": v.APIURL, "vpn.cn_update_url": v.CNUpdateURL, "update.url": u.URL,
	} {
		if err := checkHTTPSURL(name, p); err != nil {
			return err
		}
	}
	if v.MTU != nil && (*v.MTU < 576 || *v.MTU > 1500) {
		return fmt.Errorf("vpn.mtu 必須在 576 到 1500 之間")
	}
	if err := checkEnum("vpn.dns", v.DNS, "auto", "split", "vpn", "none"); err != nil {
		return err
	}
	if v.ForeignDNS != nil && *v.ForeignDNS != "" {
		ip := net.ParseIP(*v.ForeignDNS)
		if ip == nil || ip.To4() == nil {
			return fmt.Errorf("vpn.foreign_dns 必須是 IPv4 位址")
		}
		// loopback or the router's own address would ask dnsmasq,
		// which asks kmvpn's forwarder, which asks dnsmasq again: a
		// recursion, not a resolver
		if ip.IsLoopback() || ip.IsUnspecified() || isLocalAddr(ip) {
			return fmt.Errorf("vpn.foreign_dns 不能是本機位址（會和 dnsmasq 互相遞迴查詢）")
		}
	}
	if err := checkEnum("vpn.fw_backend", v.FWBackend, "auto", "nft", "iptables"); err != nil {
		return err
	}
	if err := checkEnum("update.channel", u.Channel, "stable", "test"); err != nil {
		return err
	}
	if u.UpgradeTime != nil {
		t, err := normalizeTime(*u.UpgradeTime)
		if err != nil {
			return fmt.Errorf("update.upgrade_time 必須是 HH:MM")
		}
		*u.UpgradeTime = t
	}
	return nil
}

func checkString(name string, p *string, max int) error {
	if p == nil {
		return nil
	}
	if len(*p) > max {
		return fmt.Errorf("%s 太長（上限 %d bytes）", name, max)
	}
	for _, r := range *p {
		if unicode.IsControl(r) {
			return fmt.Errorf("%s 含控制字元", name)
		}
	}
	return nil
}

func checkEnum(name string, p *string, allowed ...string) error {
	if p == nil {
		return nil
	}
	for _, a := range allowed {
		if *p == a {
			return nil
		}
	}
	return fmt.Errorf("%s 必須是 %s", name, strings.Join(allowed, "、"))
}

func checkHTTPSURL(name string, p *string) error {
	if err := checkString(name, p, 2048); err != nil || p == nil || *p == "" {
		return err
	}
	if err := httpx.CheckURL(*p); err != nil {
		return fmt.Errorf("%s %w", name, err)
	}
	return nil
}

func normalizeTime(s string) (string, error) {
	// LuCI has always accepted H:MM as well as HH:MM; the file format
	// stores the normalized HH:MM.
	parts := strings.Split(s, ":")
	if len(parts) != 2 {
		return "", fmt.Errorf("bad time")
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || len(parts[0]) > 2 || len(parts[1]) != 2 ||
		h < 0 || h > 23 || m < 0 || m > 59 {
		return "", fmt.Errorf("bad time")
	}
	return fmt.Sprintf("%02d:%02d", h, m), nil
}

// Marshal renders an export file. exported_at is informational only;
// importers ignore it, so it is not part of the typed format above and
// Parse rejects it as unknown -- keep exports to the documented fields.
func (f *File) Marshal() ([]byte, error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// isLocalAddr reports whether ip is one of this machine's own addresses
// (the router's LAN address, say): asking it for DNS is asking dnsmasq,
// the same recursion as loopback. A private address that is not ours
// (a Pi-hole on the LAN) stays allowed.
func isLocalAddr(ip net.IP) bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.Equal(ip) {
			return true
		}
	}
	return false
}
