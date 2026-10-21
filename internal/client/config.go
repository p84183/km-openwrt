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
	DeviceID   string `json:"device_id"`

	Device      string `json:"device"`
	MTU         int    `json:"mtu"`
	CNRouteFile string `json:"cn_route_file"`
	Hook        string `json:"hook"`
	StateDir    string `json:"state_dir"`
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
	return c, c.validate()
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
	def(&c.StateDir, "/var/run/kmvpn")
	if c.ClientType == 0 {
		c.ClientType = 2 // android; see km-ios Variables.swift for the list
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
	if c.Protocol != "auto" && c.Protocol != "udp" && c.Protocol != "tcp" {
		return fmt.Errorf("protocol 必須是 auto、udp 或 tcp")
	}
	return nil
}
