package client

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/p84183/km-openwrt/internal/cnip"
	"github.com/p84183/km-openwrt/internal/httpx"
	"github.com/p84183/km-openwrt/internal/netcfg"
)

// Config is written by /etc/init.d/kmvpn from UCI (/etc/config/kmvpn).
type Config struct {
	Account  int    `json:"account"`
	Password string `json:"password"`
	Token    string `json:"token"`

	LineID   int `json:"line_id"`
	ServerID int `json:"server_id"`

	// Mode is "global" (all traffic) or "smart" (only mainland China IPs,
	// same as the app's 智能模式 / SpeedUpMode.SMART). LoadConfig turns smart
	// into global on a line outside the mainland (see modeFor); ChosenMode
	// keeps the setting.
	Mode       string `json:"mode"`
	ChosenMode string `json:"-"`
	// Protocol is "auto" (follow server ProtocolPriority), "udp" or "tcp".
	Protocol string `json:"protocol"`

	ClientType int    `json:"client_type"`
	Lang       string `json:"lang"`
	AppVersion string `json:"app_version"`
	APIURL     string `json:"api_url"`
	// DomainFallback also tries the generated backup domains when APIURL fails.
	DomainFallback bool   `json:"domain_fallback"`
	DeviceID       string `json:"device_id"`

	Device      string `json:"device"`
	MTU         int    `json:"mtu"`
	CNRouteFile string `json:"cn_route_file"` // list shipped with the package

	// Online update of the mainland China list (like the app): CNUpdate
	// nil = on; the downloaded list goes to CNUpdateFile (flash).
	CNUpdate     *bool  `json:"cn_update"`
	CNUpdateURL  string `json:"cn_update_url"`
	CNUpdateFile string `json:"cn_update_file"`

	// DNS is "auto" (smart mode: split, global mode: vpn), "split", "vpn" or "none".
	DNS        string `json:"dns"`
	ForeignDNS string `json:"foreign_dns"` // split mode: resolver for non-mainland names
	DNSListen  string `json:"dns_listen"`  // split mode: local forwarder address

	// NTPDirect sends NTP (UDP 123) of the router and LAN clients through
	// the WAN instead of the tunnel; nil (not set) = true.
	NTPDirect *bool `json:"ntp_direct"`

	// KillSwitch blocks LAN traffic that should use the tunnel while it is
	// down (see guard.go); nil (not set) = true.
	KillSwitch *bool `json:"kill_switch"`
	// BlockIPv6 blocks LAN IPv6 to the internet in global mode (the tunnel
	// is IPv4 only); nil (not set) = true.
	BlockIPv6 *bool `json:"block_ipv6"`
	// DNSRedirect sends LAN DNS queries for outside servers to the router.
	DNSRedirect bool `json:"dns_redirect"`
	// FWBackend is "auto" (nftables if the kernel can run the rules, else
	// iptables), "nft" or "iptables" (firewall.go).
	FWBackend string `json:"fw_backend"`
	// AccelOff stops the hardware acceleration (Qualcomm ECM) while
	// kmvpn runs (accel.go).
	AccelOff bool `json:"accel_off"`
	// LANDevices are the devices of the firewall zone "lan".
	LANDevices []string `json:"lan_devices"`
	// LinesFile caches the line list on flash (survives reboots, like the
	// app's saved vpnLinesJson); the package ships a default list next to it.
	LinesFile string `json:"lines_file"`

	Hook     string `json:"hook"`
	StateDir string `json:"state_dir"`
}

// LoadConfigLoose is LoadConfig without validation, for commands that do
// not need an account (e.g. updating the mainland China list).
func LoadConfigLoose(path string) *Config {
	c := &Config{}
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, c)
	}
	c.setDefaults()
	return c
}

func LoadConfig(path string) (*Config, error) {
	c := &Config{}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	c.setDefaults()
	c.resolveMode()
	// c is returned even when invalid, for "kmvpn cleanup"
	return c, c.validate()
}

// DefaultConfig is an unvalidated config with every default filled in.
func DefaultConfig() *Config {
	c := &Config{Hook: "/usr/share/kmvpn/hook.sh"}
	c.setDefaults()
	return c
}

func (c *Config) setDefaults() {
	def := func(s *string, v string) {
		if *s == "" {
			*s = v
		}
	}
	def(&c.Mode, "global")
	def(&c.Protocol, "auto")
	def(&c.Lang, "zh_tw")
	def(&c.AppVersion, "1.9")
	def(&c.Device, "kmvpn0")
	def(&c.CNRouteFile, "/usr/share/kmvpn/cn_ip.txt")
	def(&c.CNUpdateFile, "/etc/kmvpn/cn_ip.txt")
	def(&c.CNUpdateURL, cnip.DefaultURL)
	def(&c.DNS, "auto")
	def(&c.ForeignDNS, "8.8.8.8")
	def(&c.DNSListen, "127.0.0.1:53535")
	def(&c.StateDir, "/var/run/kmvpn")
	def(&c.LinesFile, "/etc/kmvpn/lines.json")
	def(&c.FWBackend, fwAuto)
	if c.ClientType == 0 {
		c.ClientType = 2 // Android; the VPN servers still refuse 7 (OpenWrt)
	}
	if len(c.LANDevices) == 0 {
		c.LANDevices = []string{"br-lan"}
	}
	if c.MTU == 0 {
		c.MTU = 1400
	}
}

func (c *Config) validate() error {
	if c.Account <= 0 {
		return fmt.Errorf("account 未設定")
	}
	if c.Password == "" && c.Token == "" {
		return fmt.Errorf("password 與 token 至少要設定一個")
	}
	if c.Mode != "global" && c.Mode != "smart" {
		return fmt.Errorf("mode 必須是 global 或 smart")
	}
	switch c.DNS {
	case "auto", "split", "vpn", "none":
	default:
		return fmt.Errorf("dns 必須是 auto、split、vpn 或 none")
	}
	switch c.FWBackend {
	case fwAuto, fwNft, fwIptables:
	default:
		return fmt.Errorf("fw_backend 必須是 auto、nft 或 iptables")
	}
	if c.Protocol != "auto" && c.Protocol != "udp" && c.Protocol != "tcp" {
		return fmt.Errorf("protocol 必須是 auto、udp 或 tcp")
	}
	// password/token and the mainland list travel over these URLs
	if c.APIURL != "" {
		if err := httpx.CheckURL(c.APIURL); err != nil {
			return fmt.Errorf("api_url: %w", err)
		}
	}
	if err := httpx.CheckURL(c.CNUpdateURL); err != nil {
		return fmt.Errorf("cn_update_url: %w", err)
	}
	// the split forwarder asks foreign_dns directly; a loopback or own
	// address is dnsmasq, which forwards back to the forwarder
	if ip := net.ParseIP(c.ForeignDNS); ip == nil || ip.To4() == nil || ip.IsLoopback() || ip.IsUnspecified() || isLocalAddr(ip) {
		return fmt.Errorf("foreign_dns 必須是非本機的 IPv4 位址")
	}
	return nil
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

// NTPBypass reports whether NTP should skip the tunnel (default on).
func (c *Config) NTPBypass() bool { return c.NTPDirect == nil || *c.NTPDirect }

// KillSwitchOn reports whether the kill switch is enabled (default on).
func (c *Config) KillSwitchOn() bool { return c.KillSwitch == nil || *c.KillSwitch }

// BlockIPv6Effective reports whether LAN IPv6 is blocked: global mode only
// (smart mode leaves non-mainland traffic, IPv6 included, on the WAN and
// hides IPv6 of mainland names in the split DNS instead). Default on.
func (c *Config) BlockIPv6Effective() bool {
	return c.Mode != "smart" && (c.BlockIPv6 == nil || *c.BlockIPv6)
}

// DNSMode resolves "auto": split DNS only makes sense when part of the
// traffic stays outside the tunnel.
func (c *Config) DNSMode() string {
	if c.DNS != "auto" {
		return c.DNS
	}
	if c.Mode == "smart" {
		return "split"
	}
	return "vpn"
}

// CNAutoUpdate reports whether the list is updated online (default on).
func (c *Config) CNAutoUpdate() bool { return c.CNUpdate == nil || *c.CNUpdate }

// CNList loads the mainland China list: the downloaded copy when it is
// usable and not older than the shipped one.
func (c *Config) CNList() (*cnip.List, string, error) {
	return cnip.Pick(c.CNUpdateFile, c.CNRouteFile)
}

// CNUpdater downloads through the WAN even while the tunnel is up: in
// global mode APNIC (Australia) would go into the tunnel, and the VPN
// servers seem to pass only mainland traffic.
func (c *Config) CNUpdater() *cnip.Updater {
	d := &net.Dialer{Timeout: 15 * time.Second, Control: netcfg.BindWAN(c.Device)}
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = d.DialContext
	tr.Proxy = nil
	return &cnip.Updater{
		URL:       c.CNUpdateURL,
		Dest:      c.CNUpdateFile,
		StateFile: filepath.Join(c.StateDir, "cnip.json"),
		Client:    &http.Client{Transport: tr},
	}
}

// SaveLines writes the line cache only when it changed (flash wear).
func SaveLines(path string, b []byte) error {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, b) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
