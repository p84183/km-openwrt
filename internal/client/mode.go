package client

import (
	"log"
	"net"
	"strings"

	"github.com/p84183/km-openwrt/internal/api"
	"github.com/p84183/km-openwrt/internal/dnsproxy"
)

// pickLine returns the line kmvpn uses: the configured one, else the line of
// the configured server, else the first line.
func (c *Config) pickLine(lines []api.Line) *api.Line {
	if c.LineID != 0 {
		for i := range lines {
			if lines[i].LineID == c.LineID {
				return &lines[i]
			}
		}
		return nil
	}
	if c.ServerID != 0 {
		for i := range lines {
			for _, s := range lines[i].Servers {
				if s.LineServerID == c.ServerID {
					return &lines[i]
				}
			}
		}
	}
	if len(lines) == 0 {
		return nil
	}
	return &lines[0]
}

// modeFor is the app's rule (BaseFragment.startVpnConnectService): smart
// mode only splits on a mainland line, on any other line everything goes
// through the VPN. An unknown line keeps the chosen mode.
func modeFor(mode string, l *api.Line) string {
	if mode == "smart" && l != nil && !strings.EqualFold(l.LineImage, "CN") {
		return "global"
	}
	return mode
}

// resolveMode sets Mode to the one that takes effect on the chosen line.
func (c *Config) resolveMode() {
	c.ChosenMode = c.Mode
	if c.Mode != "smart" {
		return
	}
	lines, err := SavedLines(c)
	if err != nil {
		return // no list at all: keep the setting (no log here: "kmvpn rules" prints to stdout)
	}
	c.Mode = modeFor(c.Mode, c.pickLine(lines))
}

// modeOn returns the mode for a line of the list just fetched. A line that
// is not on the list (any more) changes nothing.
func (c *Config) modeOn(l *api.Line) string {
	if l == nil || c.ChosenMode == "" {
		return c.Mode
	}
	return modeFor(c.ChosenMode, l)
}

// loadCN loads the mainland list if the mode needs it. Caller holds cnMu.
func (c *Client) loadCN() error {
	if c.cn != nil || (c.cfg.Mode != "smart" && c.cfg.DNSMode() != "split") {
		return nil
	}
	cn, file, err := c.cfg.CNList()
	if err != nil {
		return err
	}
	log.Printf("mainland list %s: %d networks, date %s", file, len(cn.Nets), orDash(cn.Date))
	c.cn = cn
	return nil
}

// setupDNS starts the DNS forwarder the current mode needs, or changes the
// running one in place: dnsmasq may be pinned to it, and closing it first
// could end with the LAN's DNS back at the ISP. Caller holds cnMu.
//
// With the kill switch, DNS "vpn" also goes through the forwarder, so
// dnsmasq can keep pointing at it while the tunnel reconnects instead of
// falling back to the ISP's DNS. The IPv6 block also needs it, to drop AAAA
// records.
func (c *Client) setupDNS() {
	blockV6 := c.cfg.BlockIPv6Effective()
	dm := c.cfg.DNSMode()
	if dm != "split" && (dm != "vpn" || !(c.cfg.KillSwitchOn() || blockV6)) {
		// never with the kill switch on, so dnsmasq is not pinned to it
		if c.dns != nil {
			c.dns.Close()
			c.dns = nil
		}
		return
	}
	if c.dns != nil {
		c.dns.Configure(c.cn, dm == "vpn", blockV6)
		return
	}
	p := &dnsproxy.Proxy{Listen: c.cfg.DNSListen, Foreign: net.JoinHostPort(c.cfg.ForeignDNS, "53"), CN: c.cn, VPNOnly: dm == "vpn", NoAAAA: blockV6}
	if err := p.Start(); err != nil {
		log.Printf("dns forwarder disabled: %v", err)
		return
	}
	c.dns = p
}

// switchMode changes the mode while the tunnel is down, because the fresh
// line list shows another flag than the saved one. The kill switch table is
// replaced in one transaction, so the LAN is never unblocked; a paused kill
// switch stays paused. On an error the old mode stays.
func (c *Client) switchMode(mode string) error {
	c.cnMu.Lock()
	defer c.cnMu.Unlock()
	c.guardMu.Lock()
	defer c.guardMu.Unlock()
	old, oldCN := c.cfg.Mode, c.cn
	c.cfg.Mode = mode
	if err := c.loadCN(); err != nil {
		c.cfg.Mode = old
		return err
	}
	g := c.guardOptions()
	g.KillSwitch = c.guard.KillSwitch
	if err := guardUp(g); err != nil {
		c.cfg.Mode, c.cn = old, oldCN
		return err
	}
	c.guard = g
	if mode != "smart" && c.cfg.DNSMode() != "split" {
		c.cn = nil // not needed; also stops the daily update
	}
	c.setupDNS()
	log.Printf("the line's country changed: %s mode now (%s chosen)", mode, c.cfg.ChosenMode)
	c.status.update(func(s *Status) { s.Mode, s.BlockIPv6, s.DNSRedirect = mode, g.BlockIPv6, g.DNSRedirect })
	return nil
}
