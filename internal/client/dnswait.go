package client

import (
	"log"
	"net"
	"time"
)

// dnsRestartWait is the longest we wait for dnsmasq to answer again.
var dnsRestartWait = 10 * time.Second // a variable for the tests

var dnsmasqAddr = "127.0.0.1:53"

// waitDNS waits until the router's dnsmasq answers after the hook restarted
// it: "/etc/init.d/dnsmasq restart" returns before dnsmasq listens, and an
// API call in that gap fails ("connection refused"), which at start looks
// like a VPN that cannot connect and would pause the kill switch.
func waitDNS(max time.Duration) bool {
	max, err := extTimeout(max) // shutdown budget (exec.go)
	if err != nil {
		return false
	}
	if max <= 0 {
		return true
	}
	start := time.Now()
	for time.Since(start) < max {
		if dnsAnswers() {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	log.Printf("dnsmasq does not answer after %s, going on", max)
	return false
}

// dnsAnswers asks for "localhost", which dnsmasq answers by itself; any
// reply will do.
func dnsAnswers() bool {
	conn, err := net.Dial("udp4", dnsmasqAddr)
	if err != nil {
		return false
	}
	defer conn.Close()
	q := []byte{0x6b, 0x6d, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0, 9, 'l', 'o', 'c', 'a', 'l', 'h', 'o', 's', 't', 0, 0, 1, 0, 1}
	if _, err := conn.Write(q); err != nil {
		return false
	}
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	var b [512]byte
	n, err := conn.Read(b[:])
	return err == nil && n >= 2 && b[0] == q[0] && b[1] == q[1]
}
