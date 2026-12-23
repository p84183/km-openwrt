package client

import (
	"net"
	"strconv"
	"sync"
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

	srv := func(id, u, tc int) api.Server {
		return api.Server{LineServerID: id, ServerIP: "127.0.0.1", UDPPort: u, TCPPort: tc}
	}
	got := pingLines(nil, []api.Line{
		{LineID: 1, Servers: []api.Server{srv(11, udp(true), tcpClosed)}},
		{LineID: 2, Servers: []api.Server{srv(21, udp(false), tcpOpen)}}, // UDP silent: TCP
		{LineID: 3, Servers: []api.Server{srv(31, udp(false), tcpClosed)}},
		{LineID: 4, Servers: []api.Server{srv(41, udp(false), tcpClosed), srv(42, udp(true), tcpClosed)}}, // best server
		{LineID: 5},
	})
	for id, ok := range map[string]bool{"1": true, "2": true, "3": false, "4": true, "5": false,
		"s11": true, "s21": true, "s31": false, "s41": false, "s42": true} {
		ms, found := got[id]
		if !found || ok != (ms > 0) || (!ok && ms != -1) || ms > 250 {
			t.Errorf("line %s: %d (want an answer: %v)", id, ms, ok)
		}
	}
}

// At most pingAtOnce servers are measured at once, however long the
// list is (the slot is taken before the goroutine is spawned).
func TestPingLinesConcurrencyCap(t *testing.T) {
	old := pingTimeout
	defer func() { pingTimeout = old }()
	pingTimeout = time.Second
	var mu sync.Mutex
	inFlight, maxSeen := 0, 0
	u, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()
	go func() {
		b := make([]byte, 100)
		for {
			n, from, err := u.ReadFromUDP(b)
			if err != nil {
				return
			}
			mu.Lock()
			inFlight++
			maxSeen = max(maxSeen, inFlight)
			mu.Unlock()
			go func() {
				time.Sleep(50 * time.Millisecond)
				if n >= 2 {
					_, _ = u.WriteToUDP([]byte{0, byte(proto.CmdNeedRelogin)}, from)
				}
				mu.Lock()
				inFlight--
				mu.Unlock()
			}()
		}
	}()
	port := u.LocalAddr().(*net.UDPAddr).Port
	var servers []api.Server
	for i := 0; i < pingAtOnce*3; i++ {
		servers = append(servers, api.Server{LineServerID: i + 1, ServerIP: "127.0.0.1", UDPPort: port, TCPPort: port})
	}
	got := pingLines(nil, []api.Line{{LineID: 1, Servers: servers}})
	if got["1"] <= 0 {
		t.Fatalf("no answer measured: %v", got["1"])
	}
	mu.Lock()
	defer mu.Unlock()
	if maxSeen > pingAtOnce {
		t.Errorf("%d pings in flight, cap is %d", maxSeen, pingAtOnce)
	}
}

// The total number measured is capped too, not only the concurrency:
// servers past the cap stay -1.
func TestPingLinesTotalCap(t *testing.T) {
	oldTimeout, oldMax := pingTimeout, pingMaxTotal
	defer func() { pingTimeout, pingMaxTotal = oldTimeout, oldMax }()
	pingTimeout, pingMaxTotal = 300*time.Millisecond, 2
	u, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()
	go func() {
		b := make([]byte, 100)
		for {
			n, from, err := u.ReadFromUDP(b)
			if err != nil {
				return
			}
			if n >= 2 && b[1] == byte(proto.CmdTestSpeed) {
				_, _ = u.WriteToUDP([]byte{0, byte(proto.CmdNeedRelogin)}, from)
			}
		}
	}()
	port := u.LocalAddr().(*net.UDPAddr).Port
	var servers []api.Server
	for i := 1; i <= 5; i++ {
		servers = append(servers, api.Server{LineServerID: i, ServerIP: "127.0.0.1", UDPPort: port, TCPPort: port})
	}
	got := pingLines(nil, []api.Line{{LineID: 1, Servers: servers}})
	if got["s1"] <= 0 || got["s2"] <= 0 {
		t.Errorf("first servers not measured: %v", got)
	}
	for _, id := range []string{"s3", "s4", "s5"} {
		if got[id] != -1 {
			t.Errorf("%s measured past the total cap: %v", id, got)
		}
	}
}

// A feeder blocked on slots wakes at the budget and spawns nothing
// past it: with every slot busy past the budget, the rest stay -1 and
// no second wave is measured.
func TestPingLinesBudgetFeeder(t *testing.T) {
	oldTimeout, oldBudget := pingTimeout, pingBudget
	defer func() { pingTimeout, pingBudget = oldTimeout, oldBudget }()
	pingTimeout, pingBudget = 250*time.Millisecond, 50*time.Millisecond
	u, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)}) // silent
	if err != nil {
		t.Fatal(err)
	}
	defer u.Close()
	port := u.LocalAddr().(*net.UDPAddr).Port
	var servers []api.Server
	for i := 1; i <= pingAtOnce+8; i++ {
		servers = append(servers, api.Server{LineServerID: i, ServerIP: "127.0.0.1", UDPPort: port, TCPPort: port})
	}
	start := time.Now()
	got := pingLines(nil, []api.Line{{LineID: 1, Servers: servers}})
	// one wave of silent servers: two UDP tries (2*250ms) then a
	// refused TCP connect; a second wave would double it
	if d := time.Since(start); d > 800*time.Millisecond {
		t.Errorf("pingLines took %s, a wave past the budget was measured", d)
	}
	if got["s"+strconv.Itoa(pingAtOnce+1)] != -1 {
		t.Errorf("server past the budget measured: %v", got)
	}
}
