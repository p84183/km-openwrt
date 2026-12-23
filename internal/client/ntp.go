package client

import (
	"fmt"
	"log"
	"net"

	"github.com/p84183/km-openwrt/internal/netcfg"
)

// NTP bypass: NTP (UDP port 123) from the router itself and from LAN clients
// leaves through the original WAN instead of the tunnel.
//
// Routers often have no RTC, and a wrong clock breaks the TLS of the API
// login; sending NTP around the tunnel avoids the deadlock, and the VPN
// servers seem to drop most non-mainland traffic anyway.
//
// How: an nftables table (or iptables chains, see firewall.go) marks the packets (fwmark), a policy routing rule
// sends marked packets to a table that only holds the WAN default route, and
// a masquerade rule fixes the source address of the router's own packets,
// which were addressed from the tunnel IP before being rerouted.
const (
	ntpMark     = 0x10000000 // clear of mwan3 (0x3f00) and pbr (0x00ff0000)
	ntpTable    = 7123
	ntpPriority = 7123
	ntpNftTable = "kmvpn_ntp"
)

var ntpRule = netcfg.Rule{Mark: ntpMark, Mask: ntpMark, Table: ntpTable, Priority: ntpPriority}

// destinations that must keep their normal route (LAN NTP servers etc.)
const ntpKeepLocal = "0.0.0.0/8, 10.0.0.0/8, 100.64.0.0/10, 127.0.0.0/8, 169.254.0.0/16, 172.16.0.0/12, 192.168.0.0/16, 224.0.0.0/3"

func ntpRuleset(wanDev, tunDev string) string {
	mark := fmt.Sprintf("0x%08x", ntpMark)
	match := fmt.Sprintf("udp dport 123 ip daddr != { %s } meta mark set meta mark or %s", ntpKeepLocal, mark)
	return fmt.Sprintf(`table ip %[1]s
delete table ip %[1]s
table ip %[1]s {
	chain prerouting {
		type filter hook prerouting priority mangle; policy accept;
		iifname != { %[2]q, %[3]q } %[4]s
	}
	chain output {
		type route hook output priority mangle; policy accept;
		%[4]s
	}
	chain postrouting {
		type nat hook postrouting priority srcnat; policy accept;
		oifname %[2]q meta mark and %[5]s != 0 masquerade
	}
}
`, ntpNftTable, wanDev, tunDev, match, mark)
}

// ntpBypassUp installs the bypass; wan is the WAN default route.
func ntpBypassUp(fw firewall, rb *netcfg.RouteBatch, wan netcfg.Route, tunDev string) error {
	ntpBypassDown(fw) // leftovers of a crashed run
	r := wan
	r.Table = ntpTable
	r.Metric = 0
	if err := rb.Add(r); err != nil {
		return fmt.Errorf("route %s: %w", r, err)
	}
	if err := rb.AddRule(ntpRule); err != nil {
		ntpBypassDown(fw)
		return fmt.Errorf("rule fwmark %#x lookup %d: %w", ntpMark, ntpTable, err)
	}
	if err := fw.ntpApply(wan.Dev, tunDev); err != nil {
		ntpBypassDown(fw)
		return err
	}
	log.Printf("ntp bypass: udp/123 -> %s", wan)
	return nil
}

// ntpBypassDown removes everything ntpBypassUp added; safe to call
// anytime. The policy rule/route removal is best effort (they may not
// exist); a firewall removal failure is returned.
func ntpBypassDown(fw firewall) error {
	err := fw.ntpRemove()
	ntpRouteDown()
	return err
}

// ntpRouteDown removes the policy rule and the route of the bypass.
func ntpRouteDown() {
	rb, err := netcfg.NewRouteBatch()
	if err != nil {
		return
	}
	defer rb.Close()
	limitBatch(rb)
	_ = rb.DelRule(ntpRule)
	_ = rb.Del(netcfg.Route{Dst: &net.IPNet{IP: net.IPv4zero.To4(), Mask: net.CIDRMask(0, 32)}, Table: ntpTable})
}
