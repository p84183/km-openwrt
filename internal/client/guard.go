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
const guardNftTable = "kmvpn_guard"

// private / local destinations, never blocked or redirected
const lanNets = ntpKeepLocal

type guardOptions struct {
	LAN         []string     // LAN devices (firewall zone "lan")
	Tun         string       // tunnel device
	KillSwitch  bool         //
	NTPDirect   bool         // NTP goes direct (see ntp.go): keep it allowed
	CN          []*net.IPNet // smart mode: only these are blocked; nil = everything
	DNSRedirect bool
}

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
	fmt.Fprintf(&b, "table ip %[1]s\ndelete table ip %[1]s\ntable ip %[1]s {\n", guardNftTable)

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
		fmt.Fprintf(&b, `	chain forward {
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
		fmt.Fprintf(&b, `	chain dstnat {
		type nat hook prerouting priority dstnat - 1; policy accept;
		iifname %s ip daddr != { %s } meta l4proto { tcp, udp } th dport 53 counter redirect to :53 comment "dns redirect"
	}
`, lan, lanNets)
	}
	b.WriteString("}\n")
	return b.String()
}

func (c *Client) guardOptions() guardOptions {
	o := guardOptions{
		LAN:         c.cfg.LANDevices,
		Tun:         c.cfg.Device,
		KillSwitch:  c.cfg.KillSwitchOn(),
		NTPDirect:   c.cfg.NTPBypass(),
		DNSRedirect: c.cfg.DNSRedirect,
	}
	if c.cfg.Mode == "smart" && c.cn != nil {
		o.CN = c.cn.Nets
	}
	return o
}

// GuardRuleset returns the nftables script kmvpn would install for cfg
// ("kmvpn rules"), or "" when neither feature is enabled.
func GuardRuleset(cfg *Config) (string, error) {
	c := &Client{cfg: cfg}
	if cfg.Mode == "smart" {
		cn, _, err := cfg.CNList()
		if err != nil {
			return "", err
		}
		c.cn = cn
	}
	o := c.guardOptions()
	if !o.KillSwitch && !o.DNSRedirect {
		return "", nil
	}
	return guardRuleset(o), nil
}

// updateGuardCN puts a new mainland list into the smart mode kill switch
// (nft -f replaces the whole table in one transaction: no gap).
func (c *Client) updateGuardCN(l *cnip.List) {
	c.guardMu.Lock()
	defer c.guardMu.Unlock()
	if c.cfg.Mode != "smart" {
		return
	}
	c.guard.CN = l.Nets // also used when the kill switch is armed again
	if !c.guard.KillSwitch {
		return
	}
	if err := guardUp(c.guard); err != nil {
		log.Printf("kill switch: mainland list not updated: %v", err)
	}
}

// guardUp installs the kill switch / DNS redirect table.
func guardUp(o guardOptions) error {
	if !o.KillSwitch && !o.DNSRedirect {
		guardDown()
		return nil
	}
	if err := nft(guardRuleset(o)); err != nil {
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
	log.Printf("guard: %s, lan=%s", strings.Join(what, "; "), strings.Join(o.LAN, ","))
	return nil
}

// guardDown removes the table; safe to call anytime.
func guardDown() {
	_ = nft(fmt.Sprintf("table ip %[1]s\ndelete table ip %[1]s\n", guardNftTable))
}

// Cleanup removes everything a (crashed) kmvpn may have left behind:
// firewall tables, policy rules and the dnsmasq redirection.
func Cleanup(cfg *Config) {
	guardDown()
	ntpBypassDown()
	c := &Client{cfg: cfg}
	c.setDNS("")
}

// On "/etc/init.d/kmvpn restart" the new kmvpn can start before the old one
// has finished exiting; the old one must then not remove the new one's
// firewall tables and DNS redirection. The last kmvpn started owns them.
func (c *Client) ownerFile() string { return filepath.Join(c.cfg.StateDir, "owner.pid") }

func (c *Client) claimOwner() {
	_ = os.MkdirAll(c.cfg.StateDir, 0o755)
	_ = os.WriteFile(c.ownerFile(), []byte(strconv.Itoa(os.Getpid())), 0o644)
}

func (c *Client) isOwner() bool {
	b, err := os.ReadFile(c.ownerFile())
	if err != nil {
		return true // nobody claimed it
	}
	return strings.TrimSpace(string(b)) == strconv.Itoa(os.Getpid())
}
