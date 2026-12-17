package client

import (
	"net"
	"testing"
	"time"

	"github.com/p84183/km-openwrt/internal/api"
	"github.com/p84183/km-openwrt/internal/proto"
)

func TestPingLines(t *testing.T) {
	old := pingTimeout
	defer func() { pingTimeout = old }()
	pingTimeout = 300 * time.Millisecond

	lo := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}
	udp := func(answer bool) int {
		u, err := net.ListenUDP("udp4", lo)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { u.Close() })
		go func() {
			b := make([]byte, 100)
			for {
				n, from, err := u.ReadFromUDP(b)
				if err != nil {
					return
				}
				if answer && n >= 2 && b[1] == byte(proto.CmdTestSpeed) {
					_, _ = u.WriteToUDP([]byte{0, byte(proto.CmdNeedRelogin)}, from)
				}
			}
		}()
		return u.LocalAddr().(*net.UDPAddr).Port
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	tcpOpen := l.Addr().(*net.TCPAddr).Port
	l2, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tcpClosed := l2.Addr().(*net.TCPAddr).Port
	l2.Close()

	srv := func(u, tc int) api.Server { return api.Server{ServerIP: "127.0.0.1", UDPPort: u, TCPPort: tc} }
	got := PingLines(&Config{Device: "kmvpn0"}, []api.Line{
		{LineID: 1, Servers: []api.Server{srv(udp(true), tcpClosed)}},
		{LineID: 2, Servers: []api.Server{srv(udp(false), tcpOpen)}}, // UDP silent: TCP
		{LineID: 3, Servers: []api.Server{srv(udp(false), tcpClosed)}},
		{LineID: 4, Servers: []api.Server{srv(udp(false), tcpClosed), srv(udp(true), tcpClosed)}}, // best server
		{LineID: 5},
	})
	for id, ok := range map[string]bool{"1": true, "2": true, "3": false, "4": true, "5": false} {
		ms, found := got[id]
		if !found || ok != (ms > 0) || (!ok && ms != -1) || ms > 250 {
			t.Errorf("line %s: %d (want an answer: %v)", id, ms, ok)
		}
	}
}
