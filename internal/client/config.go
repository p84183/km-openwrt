package client

import (
	"encoding/json"
	"fmt"
	"os"
)

// Config is written by /etc/init.d/kmvpn from UCI (/etc/config/kmvpn).
type Config struct {
	Account  int    `json:"account"`
	Password string `json:"password"`
	Token    string `json:"token"`

	LineID   int `json:"line_id"`
	ServerID int `json:"server_id"`

	// Mode is "global" (all traffic) or "smart" (only mainland China IPs,
	// same as the app's 智能模式 / SpeedUpMode.SMART).
	Mode string `json:"mode"`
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
	CNRouteFile string `json:"cn_route_file"`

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
	// DNSRedirect sends LAN DNS queries for outside servers to the router.
	DNSRedirect bool `json:"dns_redirect"`
	// LANDevices are the devices of the firewall zone "lan".
	LANDevices []string `json:"lan_devices"`

	Hook     string `json:"hook"`
	StateDir string `json:"state_dir"`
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
	def(&c.DNS, "auto")
	def(&c.ForeignDNS, "8.8.8.8")
	def(&c.DNSListen, "127.0.0.1:53535")
	def(&c.StateDir, "/var/run/kmvpn")
	if c.ClientType == 0 {
		c.ClientType = 7 // OpenWrt (server-side type for routers)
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
	if c.Protocol != "auto" && c.Protocol != "udp" && c.Protocol != "tcp" {
		return fmt.Errorf("protocol 必須是 auto、udp 或 tcp")
	}
	return nil
}

// NTPBypass reports whether NTP should skip the tunnel (default on).
func (c *Config) NTPBypass() bool { return c.NTPDirect == nil || *c.NTPDirect }

// KillSwitchOn reports whether the kill switch is enabled (default on).
func (c *Config) KillSwitchOn() bool { return c.KillSwitch == nil || *c.KillSwitch }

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
