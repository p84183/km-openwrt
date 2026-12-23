package client

import (
	"context"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/p84183/km-openwrt/internal/api"
	"github.com/p84183/km-openwrt/internal/proto"
	"github.com/p84183/km-openwrt/internal/tunnel"
)

func testClient() *Client {
	cfg := &Config{Account: 42, Token: "tok"}
	cfg.setDefaults()
	cfg.StateDir = "/tmp/kmvpn-test"
	cfg.FWBackend = fwNft // no probe: the tests replace nft with a script
	c := New(cfg)
	c.dnsWait = 0 // no dnsmasq here
	return c
}

func TestCandidatesOrder(t *testing.T) {
	c := testClient()
	av := api.Available{Servers: []api.Server{
		{LineServerID: 1, ServerIP: "a", ProtocolPriority: "udp,tcp"},
		{LineServerID: 2, ServerIP: "b", ProtocolPriority: "tcp"},
	}}
	got := c.candidates(av)
	want := []string{"a/udp", "b/tcp", "a/tcp"}
	for i, w := range want {
		if g := got[i].server.ServerIP + "/" + got[i].protocol; g != w {
			t.Fatalf("by-server %d: got %s want %s", i, g, w)
		}
	}
	av.ServerPriority = 1
	got = c.candidates(av)
	want = []string{"a/udp", "a/tcp", "b/tcp"}
	for i, w := range want {
		if g := got[i].server.ServerIP + "/" + got[i].protocol; g != w {
			t.Fatalf("by-protocol %d: got %s want %s", i, g, w)
		}
	}
	c.cfg.ServerID = 2
	if got = c.candidates(av); len(got) != 1 || got[0].server.ServerIP != "b" {
		t.Fatalf("server filter: %+v", got)
	}
	c.cfg.ServerID = 99 // not on this line: nothing, like the apps
	if got = c.candidates(av); len(got) != 0 {
		t.Fatalf("stale server filter: %+v", got)
	}
}

var loginOK = []byte{1, 10, 8, 0, 5, 1, 1, 1, 1, 10, 8, 0, 1}

func TestUDPLogin(t *testing.T) {
	srv, _ := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	defer srv.Close()
	go func() {
		buf := make([]byte, 2000)
		// drop the first login to exercise the retry
		for i := 0; i < 2; i++ {
			n, from, err := srv.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if n != 391 || buf[0] != 0 || buf[1] != 1 || binary.BigEndian.Uint32(buf[2:6]) != 42 || string(buf[7:10]) != "tok" {
				t.Errorf("bad login packet n=%d", n)
				return
			}
			if i == 1 {
				srv.WriteToUDP(append([]byte{0, 2}, loginOK...), from)
				srv.WriteToUDP([]byte{0x45, 0, 0, 20}, from)
			}
		}
	}()
	conn, err := tunnel.Dial("udp", "127.0.0.1", srv.LocalAddr().(*net.UDPAddr).Port, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	c := testClient()
	li, err := c.login(context.Background(), conn, "", 3, 200*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if li.IP.String() != "10.8.0.5" || li.DNS.String() != "1.1.1.1" {
		t.Fatalf("%+v", li)
	}
	pkt, msg, err := conn.Receive(time.Now().Add(time.Second))
	if err != nil || msg != nil || pkt[0] != 0x45 {
		t.Fatalf("data: %v %v %v", pkt, msg, err)
	}
}

func TestTCPLoginAndData(t *testing.T) {
	ln, _ := net.Listen("tcp4", "127.0.0.1:0")
	defer ln.Close()
	go func() {
		s, err := ln.Accept()
		if err != nil {
			return
		}
		defer s.Close()
		hdr := make([]byte, 4)
		io.ReadFull(s, hdr)
		body := make([]byte, binary.BigEndian.Uint16(hdr[2:]))
		io.ReadFull(s, body)
		if hdr[0] != 0 || hdr[1] != 1 || len(body) != 389 {
			t.Errorf("bad tcp login %v %d", hdr, len(body))
			return
		}
		s.Write(proto.EncodeTCPCommand(proto.CmdLoginOK, loginOK))
		// echo one data frame back
		io.ReadFull(s, hdr)
		body = make([]byte, binary.BigEndian.Uint16(hdr[2:]))
		io.ReadFull(s, body)
		if hdr[0] != 1 {
			t.Errorf("data frame version=%d", hdr[0])
		}
		s.Write(proto.EncodeTCPData(body))
		s.Write(proto.EncodeTCPCommand(proto.CmdShouldChangeServer, nil))
	}()
	conn, err := tunnel.Dial("tcp", "127.0.0.1", ln.Addr().(*net.TCPAddr).Port, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	c := testClient()
	if _, err := c.login(context.Background(), conn, "1.2.3.4", 1, time.Second); err != nil {
		t.Fatal(err)
	}
	conn.SendData([]byte{0x45, 1, 2, 3})
	pkt, msg, err := conn.Receive(time.Now().Add(time.Second))
	if err != nil || msg != nil || len(pkt) != 4 || pkt[3] != 3 {
		t.Fatalf("echo: %v %v %v", pkt, msg, err)
	}
	_, msg, err = conn.Receive(time.Now().Add(time.Second))
	if err != nil || msg == nil || msg.Command != proto.CmdShouldChangeServer {
		t.Fatalf("cmd: %v %v", msg, err)
	}
}

func TestLoginFatal(t *testing.T) {
	srv, _ := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	defer srv.Close()
	go func() {
		buf := make([]byte, 2000)
		_, from, err := srv.ReadFromUDP(buf)
		if err == nil {
			srv.WriteToUDP([]byte{0, 3, byte(proto.ResultAccountConnLimit)}, from)
		}
	}()
	conn, _ := tunnel.Dial("udp", "127.0.0.1", srv.LocalAddr().(*net.UDPAddr).Port, time.Second)
	defer conn.Close()
	_, err := testClient().login(context.Background(), conn, "", 3, 300*time.Millisecond)
	if _, ok := err.(*fatalError); !ok {
		t.Fatalf("want fatal, got %v", err)
	}
}

func TestNTPBypassDefault(t *testing.T) {
	f := false
	for _, tc := range []struct {
		v    *bool
		want bool
	}{{nil, true}, {&f, false}} {
		c := &Config{NTPDirect: tc.v}
		if got := c.NTPBypass(); got != tc.want {
			t.Errorf("NTPDirect=%v: NTPBypass()=%v, want %v", tc.v, got, tc.want)
		}
	}
	if s := ntpRuleset("wan", "kmvpn0"); !strings.Contains(s, `oifname "wan"`) || !strings.Contains(s, "udp dport 123") {
		t.Errorf("unexpected ruleset:\n%s", s)
	}
}

func TestDiffNets(t *testing.T) {
	p := func(ss ...string) []*net.IPNet {
		var out []*net.IPNet
		for _, s := range ss {
			_, n, _ := net.ParseCIDR(s)
			out = append(out, n)
		}
		return out
	}
	add, del := diffNets(p("1.0.1.0/24", "1.0.2.0/23"), p("1.0.2.0/23", "1.0.8.0/21"))
	if len(add) != 1 || add[0].String() != "1.0.8.0/21" || len(del) != 1 || del[0].String() != "1.0.1.0/24" {
		t.Errorf("add %v del %v", add, del)
	}
}
