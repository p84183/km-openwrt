package client

import (
	"net"
	"testing"

	"github.com/p84183/km-openwrt/internal/netcfg"
)

func TestValidateHTTPSURLs(t *testing.T) {
	base := func() *Config {
		c := &Config{Account: 1, Token: "t"}
		c.setDefaults()
		return c
	}
	if err := base().validate(); err != nil {
		t.Fatalf("defaults: %v", err)
	}
	for name, mut := range map[string]func(*Config){
		"http api_url":       func(c *Config) { c.APIURL = "http://example.com" },
		"api_url userinfo":   func(c *Config) { c.APIURL = "https://u:p@example.com" },
		"http cn_update_url": func(c *Config) { c.CNUpdateURL = "http://example.com/x" },
		"cn_update_url junk": func(c *Config) { c.CNUpdateURL = "example.com/x" },
	} {
		c := base()
		mut(c)
		if err := c.validate(); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	c := base()
	c.APIURL = "https://example.com"
	if err := c.validate(); err != nil {
		t.Errorf("https api_url: %v", err)
	}
	// foreign_dns must not be loopback: dnsmasq would ask the forwarder,
	// which would ask dnsmasq again
	for _, dns := range []string{"127.0.0.1", "127.0.0.53", "0.0.0.0", "not-an-ip", "::1"} {
		c := base()
		c.ForeignDNS = dns
		if err := c.validate(); err == nil {
			t.Errorf("foreign_dns %q accepted", dns)
		}
	}
	c = base()
	c.ForeignDNS = "1.1.1.1"
	if err := c.validate(); err != nil {
		t.Errorf("foreign_dns 1.1.1.1: %v", err)
	}
}

// foreign_dns may be a private address on the LAN (a Pi-hole) but not
// one of the router's own addresses: that is dnsmasq, recursion again.
func TestIsLocalAddr(t *testing.T) {
	addrs, err := net.InterfaceAddrs()
	if err != nil || len(addrs) == 0 {
		t.Skip("no interface addresses")
	}
	var own net.IP
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() {
			own = n.IP
			break
		}
	}
	if own == nil {
		t.Skip("no non-loopback IPv4 address")
	}
	if !netcfg.IsLocalAddr(own) {
		t.Errorf("own address %s not recognised", own)
	}
	if netcfg.IsLocalAddr(net.IPv4(192, 0, 2, 53)) {
		t.Error("TEST-NET address reported as local")
	}
	c := &Config{Account: 1, Token: "t", ForeignDNS: own.String()}
	c.setDefaults()
	c.ForeignDNS = own.String()
	if err := c.validate(); err == nil {
		t.Errorf("foreign_dns = own address %s accepted", own)
	}
}
