package dnsproxy

import (
	"bytes"
	"log"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/p84183/km-openwrt/internal/cnip"
)

// fakeDNS answers A queries from a table and every AAAA with ::1.
func fakeDNS(t *testing.T, table map[string]string) string {
	c, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	go func() {
		buf := make([]byte, 2048)
		for {
			n, from, err := c.ReadFromUDP(buf)
			if err != nil {
				return
			}
			var p dnsmessage.Parser
			h, _ := p.Start(buf[:n])
			q, _ := p.Question()
			b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: h.ID, Response: true})
			b.EnableCompression()
			_ = b.StartQuestions()
			_ = b.Question(q)
			_ = b.StartAnswers()
			rh := dnsmessage.ResourceHeader{Name: q.Name, Class: dnsmessage.ClassINET, TTL: 60}
			if q.Type == dnsmessage.TypeA {
				if ip := table[q.Name.String()]; ip != "" {
					var a [4]byte
					copy(a[:], net.ParseIP(ip).To4())
					_ = b.AResource(rh, dnsmessage.AResource{A: a})
				}
			} else if q.Type == dnsmessage.TypeAAAA {
				_ = b.AAAAResource(rh, dnsmessage.AAAAResource{AAAA: [16]byte{15: 1}})
			}
			resp, _ := b.Finish()
			c.WriteToUDP(resp, from)
		}
	}()
	return c.LocalAddr().String()
}

func query(name string, typ dnsmessage.Type) []byte {
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: 7, RecursionDesired: true})
	_ = b.StartQuestions()
	_ = b.Question(dnsmessage.Question{Name: dnsmessage.MustNewName(name), Type: typ, Class: dnsmessage.ClassINET})
	m, _ := b.Finish()
	return m
}

func TestSplit(t *testing.T) {
	cn, _ := cnip.Parse(strings.NewReader("183.2.0.0/16\n# comment\n"))
	vpn := fakeDNS(t, map[string]string{"baidu.com.": "183.2.172.177", "google.com.": "157.240.7.20"})
	foreign := fakeDNS(t, map[string]string{"baidu.com.": "103.235.47.188", "google.com.": "142.250.1.1"})

	p := &Proxy{Foreign: foreign, CN: cn}
	vhost, vport, _ := net.SplitHostPort(vpn)
	p.SetVPNDNS(vhost)
	p.vpn = net.JoinHostPort(vhost, vport) // test server is not on :53

	check := func(name, want string) {
		t.Helper()
		got := aRecords(p.Resolve(query(name, dnsmessage.TypeA)))
		if len(got) != 1 || got[0].String() != want {
			t.Fatalf("%s: got %v want %s", name, got, want)
		}
	}
	check("baidu.com.", "183.2.172.177") // mainland answer from the VPN DNS
	check("google.com.", "142.250.1.1")  // poisoned answer replaced by the foreign one

	// AAAA: hidden for mainland names, passed through for others
	var parser dnsmessage.Parser
	if h, _ := parser.Start(p.Resolve(query("baidu.com.", dnsmessage.TypeAAAA))); !h.Response {
		t.Fatal("no response for baidu AAAA")
	}
	_ = parser.SkipAllQuestions()
	if _, err := parser.AnswerHeader(); err != dnsmessage.ErrSectionDone {
		t.Fatal("baidu AAAA should be empty")
	}
	if resp := p.Resolve(query("google.com.", dnsmessage.TypeAAAA)); len(resp) < 40 {
		t.Fatal("google AAAA should be answered")
	}

	// tunnel down: everything goes to the foreign DNS
	p.SetVPNDNS("")
	check("baidu.com.", "103.235.47.188")
}

func TestCNList(t *testing.T) {
	l, _ := cnip.Parse(strings.NewReader("1.0.1.0/24\n1.0.8.0/21\n223.5.5.0/24\n"))
	for ip, want := range map[string]bool{"1.0.1.9": true, "1.0.2.1": false, "1.0.15.255": true, "223.5.5.5": true, "8.8.8.8": false, "0.0.0.1": false} {
		if got := l.Contains(net.ParseIP(ip)); got != want {
			t.Errorf("%s: got %v", ip, got)
		}
	}
}

// DNS "vpn" with the kill switch: everything goes to the VPN's DNS while
// connected, to the foreign DNS (never the ISP's) while disconnected.
func TestVPNOnly(t *testing.T) {
	vpn := fakeDNS(t, map[string]string{"google.com.": "10.0.0.1"})
	foreign := fakeDNS(t, map[string]string{"google.com.": "142.250.1.1"})
	p := &Proxy{Foreign: foreign, VPNOnly: true}
	vhost, vport, _ := net.SplitHostPort(vpn)
	p.SetVPNDNS(vhost)
	p.vpn = net.JoinHostPort(vhost, vport)

	if got := aRecords(p.Resolve(query("google.com.", dnsmessage.TypeA))); len(got) != 1 || got[0].String() != "10.0.0.1" {
		t.Fatalf("connected: got %v, want the VPN's answer", got)
	}
	// AAAA is passed to the VPN's DNS too (no CN list in this mode)
	if resp := p.Resolve(query("google.com.", dnsmessage.TypeAAAA)); len(resp) < 40 {
		t.Fatal("AAAA should be answered by the VPN's DNS")
	}
	p.SetVPNDNS("")
	if got := aRecords(p.Resolve(query("google.com.", dnsmessage.TypeA))); len(got) != 1 || got[0].String() != "142.250.1.1" {
		t.Fatalf("disconnected: got %v, want the foreign answer", got)
	}
}

func TestNoAAAA(t *testing.T) {
	vpn := fakeDNS(t, map[string]string{"baidu.com.": "110.242.68.66"})
	foreign := fakeDNS(t, map[string]string{"baidu.com.": "110.242.68.66"})
	p := &Proxy{Foreign: foreign, VPNOnly: true, NoAAAA: true}
	vhost, vport, _ := net.SplitHostPort(vpn)
	p.SetVPNDNS(vhost)
	p.vpn = net.JoinHostPort(vhost, vport)

	for _, state := range []string{"connected", "disconnected"} {
		resp := p.Resolve(query("baidu.com.", dnsmessage.TypeAAAA))
		var m dnsmessage.Message
		if err := m.Unpack(resp); err != nil {
			t.Fatalf("%s: %v", state, err)
		}
		if m.RCode != dnsmessage.RCodeSuccess || len(m.Answers) != 0 {
			t.Fatalf("%s: AAAA should be an empty NOERROR answer, got %v %d answers", state, m.RCode, len(m.Answers))
		}
		if got := aRecords(p.Resolve(query("baidu.com.", dnsmessage.TypeA))); len(got) != 1 {
			t.Fatalf("%s: A must still be answered, got %v", state, got)
		}
		p.SetVPNDNS("")
	}
}

// Concurrent queries are capped: past the limit they are dropped (the
// client retries) instead of spawning unbounded goroutines/sockets, and
// a repeated failure is logged once, not per query.
func TestInFlightCapAndLogDedup(t *testing.T) {
	old := maxInFlight
	defer func() { maxInFlight = old }()
	maxInFlight = 2

	// a silent upstream that counts what reaches it
	up, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer up.Close()
	var mu sync.Mutex
	seen := 0
	go func() {
		buf := make([]byte, 2048)
		for {
			if _, _, err := up.ReadFromUDP(buf); err != nil {
				return
			}
			mu.Lock()
			seen++
			mu.Unlock()
		}
	}()

	p := &Proxy{Listen: "127.0.0.1:0", Foreign: up.LocalAddr().String()}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	conn, err := net.DialUDP("udp", nil, p.conn.LocalAddr().(*net.UDPAddr))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for i := 0; i < 5; i++ {
		if _, err := conn.Write(query("example.com.", dnsmessage.TypeA)); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	if seen != 2 {
		t.Errorf("%d queries reached the upstream, want the cap 2 (rest dropped)", seen)
	}
	mu.Unlock()
	if n := len(p.sem); n != 2 {
		t.Errorf("semaphore holds %d, want 2", n)
	}

	var out bytes.Buffer
	log.SetOutput(&out)
	defer log.SetOutput(os.Stderr)
	// dedup is per failure kind, not per message and not just the
	// last kind: different names with the same failure must not each
	// get a line, and A/AAAA failures alternating between kinds
	// (vpn+foreign / vpn) must not either
	for i := 0; i < 3; i++ {
		p.logf("vpn", "dns example.com.: vpn: timeout")
		p.logf("vpn+foreign", "dns other.example.: vpn: refused, foreign: refused")
	}
	if n := strings.Count(out.String(), "timeout"); n != 1 {
		t.Errorf("vpn kind logged %d times:\n%s", n, out.String())
	}
	if n := strings.Count(out.String(), "foreign: refused"); n != 1 {
		t.Errorf("vpn+foreign kind logged %d times:\n%s", n, out.String())
	}
	// the suppressed count is reported with the next line of that kind
	p.logs["vpn"].at = time.Now().Add(-2 * logEvery)
	p.logf("vpn", "dns example.com.: vpn: timeout")
	if !strings.Contains(out.String(), "repeated 2 times") {
		t.Errorf("suppressed count not reported:\n%s", out.String())
	}
}

// The semaphore is released as queries finish, and the proxy can start
// again after Close (a mode switch closing and reopening it).
func TestSemReleaseAndRestart(t *testing.T) {
	foreign := fakeDNS(t, map[string]string{"example.com.": "192.0.2.1"})
	p := &Proxy{Listen: "127.0.0.1:0", Foreign: foreign}
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	addr := p.conn.LocalAddr().String()
	ask := func() {
		t.Helper()
		conn, err := net.Dial("udp", addr)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if _, err := conn.Write(query("example.com.", dnsmessage.TypeA)); err != nil {
			t.Fatal(err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		buf := make([]byte, 2048)
		if _, err := conn.Read(buf); err != nil {
			t.Fatalf("no answer: %v", err)
		}
	}
	ask()
	deadline := time.Now().Add(3 * time.Second)
	for len(p.sem) != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("semaphore still holds %d after the query finished", len(p.sem))
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	p.Listen = addr
	if err := p.Start(); err != nil {
		t.Fatalf("restart: %v", err)
	}
	defer p.Close()
	ask()
}
