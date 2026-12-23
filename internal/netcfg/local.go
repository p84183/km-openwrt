package netcfg

import "net"

// IsLocalAddr reports whether ip is one of this machine's own addresses
// (the router's LAN address, say): asking it for DNS is asking dnsmasq,
// the same recursion as loopback. A private address that is not ours
// (a Pi-hole on the LAN) stays allowed.
func IsLocalAddr(ip net.IP) bool {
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
