package client

import (
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/p84183/km-openwrt/internal/cnip"
)

// Kill switch and LAN DNS redirect ("guard").
//
// Kill switch: while kmvpn runs (connected, reconnecting or stopped by an
// account error), LAN traffic that should use the tunnel may not leave
// through any other interface. When the tunnel is down its routes are gone,
// so without this the traffic would silently go out the WAN.
//   - global mode: every LAN destination outside private ranges is blocked
//     unless it leaves through the tunnel;
//   - smart mode: only mainland China destinations (the cn set) are blocked;
//     other traffic goes direct on purpose, connected or not.
//
// The router's own traffic (API login, NTP, the tunnel itself) is never
// touched: only the forward hook is filtered.
//
// The table is static for the whole run (the tunnel device name is fixed),
// so reconnecting does not touch the firewall at all.
//
// DNS redirect: LAN DNS queries (port 53) to servers outside the LAN are
// redirected to the router's own dnsmasq, so devices with a hardcoded DNS
// (8.8.8.8 etc.) still follow the VPN / split DNS.
//
// The rules must load with nft 0.9.2 (OpenWrt 19.07): no "th dport" (newer),
// one rule each for udp and tcp instead (DECISIONS D4g).
//
// IPv6 block (global mode): the tunnel is IPv4 only, so LAN IPv6 to the
// internet would bypass it whether the VPN is up or not. An ip6 table
// rejects it (reset / unreachable, so devices fall back to IPv4 at once),
// and the DNS forwarder stops returning AAAA records.
const (
	guardNftTable  = "kmvpn_guard"
	guard6NftTable = "kmvpn_guard6"
)

// local IPv6 destinations (ULA, link-local, multicast), never blocked
const lanNets6 = "::/128, ::1/128, fc00::/7, fe80::/10, ff00::/8"

// private / local destinations, never blocked or redirected
const lanNets = ntpKeepLocal

type guardOptions struct {
	LAN         []string     // LAN devices (firewall zone "lan")
	Tun         string       // tunnel device
	KillSwitch  bool         //
	NTPDirect   bool         // NTP goes direct (see ntp.go): keep it allowed
	CN          []*net.IPNet // smart mode: only these are blocked; nil = everything
	DNSRedirect bool
	BlockIPv6   bool // global mode: LAN IPv6 may not leave (the tunnel is IPv4 only)
}

func (o guardOptions) any() bool { return o.KillSwitch || o.DNSRedirect || o.BlockIPv6 }

func nftList(items []string) string {
	q := make([]string, len(items))
	for i, s := range items {
		q[i] = fmt.Sprintf("%q", s)
	}
	return "{ " + strings.Join(q, ", ") + " }"
}

func guardRuleset(o guardOptions) string {
	var b strings.Builder
	lan := nftList(o.LAN)
	// always replace both tables, so a feature turned off is removed
	fmt.Fprintf(&b, "table ip %[1]s\ndelete table ip %[1]s\n", guardNftTable)
	if o.KillSwitch || o.DNSRedirect {
		fmt.Fprintf(&b, "table ip %s {\n", guardNftTable)
		guardRules4(&b, o, lan)
		b.WriteString("}\n")
	}

	fmt.Fprintf(&b, "table ip6 %[1]s\ndelete table ip6 %[1]s\n", guard6NftTable)
	if o.BlockIPv6 {
		fmt.Fprintf(&b, `table ip6 %s {
	chain forward {
		type filter hook forward priority filter - 1; policy accept;
		iifname != %s return
		ct direction reply return
		ip6 daddr { %s } return
		meta l4proto tcp counter reject with tcp reset comment "ipv6 block"
		counter reject with icmpv6 type admin-prohibited comment "ipv6 block"
	}
}
`, guard6NftTable, lan, lanNets6)
	}
	return b.String()
}

// guardRules4 writes the kill switch / DNS redirect part of the ip table.
func guardRules4(b *strings.Builder, o guardOptions, lan string) {
	if o.KillSwitch {
		if o.CN != nil {
			b.WriteString("\tset cn {\n\t\ttype ipv4_addr; flags interval; auto-merge;\n")
			if len(o.CN) > 0 {
				b.WriteString("\t\telements = {")
				for i, n := range o.CN {
					if i%8 == 0 {
						b.WriteString("\n\t\t\t")
					} else {
						b.WriteString(" ")
					}
					b.WriteString(n.String())
					if i < len(o.CN)-1 {
						b.WriteString(",")
					}
				}
				b.WriteString("\n\t\t}\n")
			}
			b.WriteString("\t}\n")
		}
		fmt.Fprintf(b, `	chain forward {
		type filter hook forward priority filter - 1; policy accept;
		iifname != %s return
		oifname %q return
		ct direction reply return
		ip daddr { %s } return
`, lan, o.Tun, lanNets)
		if o.NTPDirect {
			b.WriteString("\t\tudp dport 123 return\n")
		}
		if o.CN != nil {
			b.WriteString("\t\tip daddr != @cn return\n")
		}
		b.WriteString(`		meta l4proto tcp counter reject with tcp reset comment "kill switch"
		counter reject with icmp type admin-prohibited comment "kill switch"
	}
`)
	}

	if o.DNSRedirect {
		fmt.Fprintf(b, `	chain dstnat {
		type nat hook prerouting priority dstnat - 1; policy accept;
		iifname %[1]s ip daddr != { %[2]s } udp dport 53 counter redirect to :53 comment "dns redirect"
		iifname %[1]s ip daddr != { %[2]s } tcp dport 53 counter redirect to :53 comment "dns redirect"
	}
`, lan, lanNets)
	}
}

func (c *Client) guardOptions() guardOptions {
	o := guardOptions{
		LAN:         c.cfg.LANDevices,
		Tun:         c.cfg.Device,
		KillSwitch:  c.cfg.KillSwitchOn(),
		NTPDirect:   c.cfg.NTPBypass(),
		DNSRedirect: c.cfg.DNSRedirect,
		BlockIPv6:   c.cfg.BlockIPv6Effective(),
	}
	if c.cfg.Mode == "smart" && c.cn != nil {
		o.CN = c.cn.Nets
	}
	return o
}

// GuardRuleset returns the nftables script kmvpn would install for cfg,
// or "" when neither feature is enabled.
func GuardRuleset(cfg *Config) (string, error) {
	o, err := cfgGuardOptions(cfg)
	if err != nil || !o.any() {
		return "", err
	}
	return guardRuleset(o), nil
}

func cfgGuardOptions(cfg *Config) (guardOptions, error) {
	c := &Client{cfg: cfg}
	if cfg.Mode == "smart" {
		cn, _, err := cfg.CNList()
		if err != nil {
			return guardOptions{}, err
		}
		c.cn = cn
	}
	return c.guardOptions(), nil
}

// Rules is "kmvpn rules": the guard rules of the backend kmvpn would choose
// (nftables script, or iptables commands), with a comment line saying which.
func Rules(cfg *Config) (string, error) {
	fw, why := chooseFirewall(cfg.FWBackend)
	o, err := cfgGuardOptions(cfg)
	if err != nil {
		return "", err
	}
	head := fmt.Sprintf("# firewall backend: %s (%s)\n", fw.name(), why)
	if !o.any() {
		return head, nil
	}
	if fw.name() == fwIptables {
		return head + iptRulesText(iptGuardPlan(o)), nil
	}
	return head + guardRuleset(o), nil
}

// ApplyGuard is "kmvpn guard up|down", for tests on a router or in a
// network namespace: installs (or removes) the guard rules of cfg with the
// backend kmvpn would choose, without starting the VPN. With ntpWan set it
// also loads the NTP bypass rules for that WAN device (not its policy
// route, which the test sets up itself).
func ApplyGuard(cfg *Config, up bool, ntpWan string) error {
	fw, why := chooseFirewall(cfg.FWBackend)
	log.Printf("firewall: %s (%s)", fw.name(), why)
	if !up {
		fw.guardRemove()
		fw.ntpRemove()
		return nil
	}
	o, err := cfgGuardOptions(cfg)
	if err != nil {
		return err
	}
	c := &Client{cfg: cfg, fw: fw}
	if err := c.guardUp(o); err != nil {
		return err
	}
	if ntpWan != "" {
		return fw.ntpApply(ntpWan, cfg.Device)
	}
	return nil
}

// updateGuardCN puts a new mainland list into the smart mode kill switch
// (nft -f replaces the whole table in one transaction, iptables swaps the
// ipset: no gap).
func (c *Client) updateGuardCN(l *cnip.List) {
	c.guardMu.Lock()
	defer c.guardMu.Unlock()
	if c.cfg.Mode != "smart" {
		return
	}
	if c.guardPending != nil {
		c.guardPending.CN = l.Nets
		c.retryGuardLocked()
		return
	}
	if !c.guard.KillSwitch {
		c.guard.CN = l.Nets // used when the kill switch is armed again
		return
	}
	g := c.guard
	g.CN = l.Nets
	if err := c.guardUp(g); err != nil {
		// the old list stays in use (c.guard keeps it); retryGuard tries again
		log.Printf("kill switch: mainland list not updated: %v", err)
		c.setPending(g, "mainland list update not loaded, the previous list is still in use: "+err.Error())
		return
	}
	c.guard = g
}

// setPending records a guard that failed to load, for retryGuard, and
// shows why on the LuCI page. The caller holds guardMu.
func (c *Client) setPending(g guardOptions, why string) {
	c.guardPending, c.guardErr = &g, why
	c.status.update(func(s *Status) { s.GuardError = why })
}

// retryGuard loads a guard whose load failed (guardPending), every minute
// (fwWatch): a short failure, like a busy firewall lock, would otherwise
// last until the next login, or with only the DNS redirect / IPv6 block
// on, until kmvpn restarts.
func (c *Client) retryGuard() {
	c.guardMu.Lock()
	defer c.guardMu.Unlock()
	c.retryGuardLocked()
}

func (c *Client) retryGuardLocked() {
	p := c.guardPending
	if p == nil {
		return
	}
	g := *p
	if err := c.guardUp(g); err != nil {
		return // already logged and shown when it first failed
	}
	c.guard, c.guardErr, c.guardPending = g, "", nil
	log.Printf("guard loaded on a later try")
	c.status.update(func(s *Status) {
		s.KillSwitch, s.DNSRedirect, s.BlockIPv6, s.GuardError = g.KillSwitch, g.DNSRedirect, g.BlockIPv6, ""
	})
	c.flushAccel("guard loaded")
}

// guardUp installs the kill switch / DNS redirect / IPv6 block.
func (c *Client) guardUp(o guardOptions) error {
	fw := c.firewall()
	if !o.any() {
		fw.guardRemove()
		return nil
	}
	if err := fw.guardApply(o); err != nil {
		return err
	}
	var what []string
	if o.KillSwitch {
		scope := "all LAN traffic"
		if o.CN != nil {
			scope = fmt.Sprintf("LAN traffic to %d mainland China networks", len(o.CN))
		}
		what = append(what, "kill switch on ("+scope+" may only leave through "+o.Tun+")")
	}
	if o.DNSRedirect {
		what = append(what, "LAN DNS redirected to the router")
	}
	if o.BlockIPv6 {
		what = append(what, "LAN IPv6 to the internet blocked")
	}
	log.Printf("guard (%s): %s, lan=%s", fw.name(), strings.Join(what, "; "), strings.Join(o.LAN, ","))
	return nil
}

// Cleanup removes everything a (crashed) kmvpn may have left behind:
// firewall rules of both backends, policy rules, the dnsmasq redirection
// and a hardware acceleration stop (accel.go).
func Cleanup(cfg *Config) {
	var fws []firewall
	if _, err := lookPath("nft"); err == nil {
		fws = append(fws, nftFirewall{})
	}
	if _, err := lookPath("iptables-save"); err == nil {
		fws = append(fws, newIptFirewall())
	}
	for _, fw := range fws {
		fw.ntpRemove()
	}
	ntpRouteDown()
	if cfg.shuttingDown() {
		return
	}
	c := &Client{cfg: cfg}
	c.setDNS("") // before the guard, see Run
	for _, fw := range fws {
		fw.guardRemove()
	}
	_ = restoreAccel(cfg)
}

// shuttingDown: the router is rebooting or powering off (the init script
// leaves this file, in RAM). The kill switch then stays until the very end:
// the LAN keeps working for a few seconds after kmvpn has stopped.
func (c *Config) shuttingDown() bool {
	_, err := os.Stat(c.shutdownMarker())
	return err == nil
}

// On "/etc/init.d/kmvpn restart" the new kmvpn can start before the old one
// has finished exiting; the old one must then not remove the new one's
// firewall tables and DNS redirection. The last kmvpn started owns them.
func (c *Client) ownerFile() string { return filepath.Join(c.cfg.StateDir, "owner.pid") }

func (c *Client) claimOwner() {
	_ = os.MkdirAll(c.cfg.StateDir, 0o755)
	_ = os.WriteFile(c.ownerFile(), []byte(strconv.Itoa(os.Getpid())), 0o644)
}

// takeOver makes this kmvpn the owner of the firewall tables and DNS
// redirection and arms them. Only then does it remove the shutdown marker:
// kmvpn-upgrade leaves the marker while the package is replaced, so the old
// kmvpn (exiting during the postinst restart), "kmvpn cleanup" and the init
// script keep the LAN blocked until this kmvpn has taken over (DECISIONS D6).
func (c *Client) takeOver() {
	c.claimOwner()
	c.chooseFirewall()
	c.cnMu.Lock()
	c.guard = c.guardOptions()
	c.cnMu.Unlock()
	c.wantKS = c.cfg.KillSwitchOn()
	c.armKillSwitch()
	// the other backend's rules go only once this one's are in place: if
	// they failed, whatever an older kmvpn left keeps blocking
	c.removeOtherFirewall(c.guardErr == "")
	if !c.cfg.NTPBypass() {
		ntpBypassDown(c.firewall()) // turned off since the last run
	}
	c.setAccel()
	if err := os.Remove(c.cfg.shutdownMarker()); err == nil {
		log.Printf("took over the kill switch from the previous kmvpn")
	}
}

func (c *Config) shutdownMarker() string { return filepath.Join(c.StateDir, "shutdown") }

func (c *Client) isOwner() bool {
	b, err := os.ReadFile(c.ownerFile())
	if err != nil {
		return true // nobody claimed it
	}
	return strings.TrimSpace(string(b)) == strconv.Itoa(os.Getpid())
}
