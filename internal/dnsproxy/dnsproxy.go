// Package dnsproxy is the split DNS forwarder for smart mode, the router
// counterpart of km-android's DnsInterruptManager: names that resolve to
// mainland China addresses through the VPN's DNS get that answer (and so
// go through the tunnel); every other name is answered by a DNS server
// outside China, so foreign sites are not poisoned.
package dnsproxy

import (
	"errors"
	"fmt"
	"log"
	"net"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"

	"github.com/p84183/km-openwrt/internal/cnip"
)

const (
	upstreamTimeout = 2 * time.Second
	verdictTTL      = 5 * time.Minute
	// a failure kind is logged at most once per logEvery, with the
	// suppressed count, so a dead upstream cannot fill the log however
	// many different names are asked for
	logEvery = time.Minute
)

// maxInFlight bounds concurrent queries (each holds goroutines and
// upstream sockets for up to upstreamTimeout): past it queries are
// dropped, which UDP clients retry, instead of piling up unbounded
// behind a slow upstream or a query flood.
var maxInFlight = 128

type Proxy struct {
	Listen  string     // e.g. 127.0.0.1:53535
	Foreign string     // e.g. 8.8.8.8:53, reached through the WAN
	CN      *cnip.List // set before Start; replace later with SetCN
	// VPNOnly forwards every query to the VPN's DNS while connected (DNS
	// mode "vpn" with the kill switch); CN is not used.
	VPNOnly bool
	// NoAAAA answers every AAAA query with no records (connected or not):
	// the tunnel is IPv4 only and LAN IPv6 is blocked (global mode).
	NoAAAA bool

	mu      sync.Mutex
	vpn     string // the VPN's DNS, e.g. 223.5.5.5:53; empty while disconnected
	verdict map[string]verdict
	conn    *net.UDPConn
	sem     chan struct{} // maxInFlight tokens, made in Start

	logMu sync.Mutex
	logs  map[string]*logState // per failure kind, see logf
}

type logState struct {
	msg  string
	at   time.Time
	skip int
}

// logf is log.Printf with repeats of the same failure kind suppressed
// for logEvery (the count is reported with the next one of that kind
// that gets through). Per kind, not per message and not just the last
// kind: the message carries the queried name, so per-message dedup
// would let a stream of different names flood the log, and A/AAAA
// queries failing in alternation (vpn+foreign / vpn) would each look
// like a new kind to a single last-kind slot.
func (p *Proxy) logf(kind, format string, a ...any) {
	msg := fmt.Sprintf(format, a...)
	p.logMu.Lock()
	defer p.logMu.Unlock()
	if p.logs == nil {
		p.logs = map[string]*logState{}
	}
	s := p.logs[kind]
	if s == nil {
		s = &logState{}
		p.logs[kind] = s
	}
	if time.Since(s.at) < logEvery {
		s.skip++
		return
	}
	if s.skip > 0 {
		log.Printf("%s (repeated %d times)", s.msg, s.skip)
	}
	s.msg, s.at, s.skip = msg, time.Now(), 0
	log.Print(msg)
}

type verdict struct {
	cn      bool
	expires time.Time
}

// SetVPNDNS sets the VPN's resolver (ip only); "" while the tunnel is down.
func (p *Proxy) SetVPNDNS(ip string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if ip == "" {
		p.vpn = ""
	} else {
		p.vpn = net.JoinHostPort(ip, "53")
	}
	p.verdict = map[string]verdict{}
}

// SetCN swaps the mainland China list (after an online update) and drops
// the cached verdicts made with the old list.
func (p *Proxy) SetCN(l *cnip.List) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.CN = l
	p.verdict = map[string]verdict{}
}

// Configure changes the settings while the proxy keeps listening, so there is
// no moment without it (dnsmasq would have nothing to ask).
func (p *Proxy) Configure(l *cnip.List, vpnOnly, noAAAA bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.CN, p.VPNOnly, p.NoAAAA = l, vpnOnly, noAAAA
	p.verdict = map[string]verdict{}
}

func (p *Proxy) flags() (vpnOnly, noAAAA bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.VPNOnly, p.NoAAAA
}

func (p *Proxy) cnList() *cnip.List {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.CN
}

func (p *Proxy) vpnAddr() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.vpn
}

// Start listens and serves until Close.
func (p *Proxy) Start() error {
	addr, err := net.ResolveUDPAddr("udp", p.Listen)
	if err != nil {
		return err
	}
	c, err := net.ListenUDP("udp", addr)
	if err != nil {
		return err
	}
	p.conn = c
	// local, not p.sem, in the serve loop: a restart replaces p.sem
	// while an old handler's deferred release may still run
	sem := make(chan struct{}, maxInFlight)
	p.sem = sem
	if p.verdict == nil {
		p.verdict = map[string]verdict{}
	}
	go func() {
		buf := make([]byte, 4096)
		for {
			n, from, err := c.ReadFromUDP(buf)
			if err != nil {
				if errors.Is(err, net.ErrClosed) {
					return
				}
				continue
			}
			select {
			case sem <- struct{}{}:
			default:
				continue // full: drop, the client retries
			}
			q := append([]byte(nil), buf[:n]...)
			go func() {
				defer func() { <-sem }()
				if resp := p.Resolve(q); resp != nil {
					_, _ = c.WriteToUDP(resp, from)
				}
			}()
		}
	}()
	return nil
}

func (p *Proxy) Close() error {
	if p.conn == nil {
		return nil
	}
	return p.conn.Close()
}

// Resolve answers one DNS query message.
func (p *Proxy) Resolve(query []byte) []byte {
	var parser dnsmessage.Parser
	if _, err := parser.Start(query); err != nil {
		return nil
	}
	q, err := parser.Question()
	if err != nil {
		return nil
	}
	vpnOnly, noAAAA := p.flags()
	if noAAAA && q.Type == dnsmessage.TypeAAAA {
		return emptyAnswer(query)
	}
	vpn := p.vpnAddr()
	if vpn == "" {
		// disconnected: never the ISP's DNS, and the VPN's DNS is not
		// reachable without the tunnel
		resp, _ := exchange(p.Foreign, query)
		return resp
	}
	if vpnOnly {
		resp, err := exchange(vpn, query)
		if err != nil {
			p.logf("vpn", "dns %s: vpn: %v", q.Name, err)
		}
		return resp
	}

	switch q.Type {
	case dnsmessage.TypeA:
		return p.resolveA(query, q, vpn)
	case dnsmessage.TypeAAAA:
		// the tunnel is IPv4 only: hide IPv6 for mainland names so they use the tunnel
		if p.isCN(q.Name.String(), vpn) {
			return emptyAnswer(query)
		}
	}
	resp, err := exchange(p.Foreign, query)
	if err != nil {
		resp, _ = exchange(vpn, query)
	}
	return resp
}

func (p *Proxy) resolveA(query []byte, q dnsmessage.Question, vpn string) []byte {
	type result struct {
		resp []byte
		err  error
	}
	foreign := make(chan result, 1)
	go func() {
		r, err := exchange(p.Foreign, query)
		foreign <- result{r, err}
	}()

	vresp, verr := exchange(vpn, query)
	if verr == nil {
		cn := p.answersCN(vresp)
		p.remember(q.Name.String(), cn)
		if cn {
			return vresp
		}
	}
	f := <-foreign
	if f.err == nil {
		return f.resp
	}
	if verr == nil {
		return vresp
	}
	p.logf("vpn+foreign", "dns %s: vpn: %v, foreign: %v", q.Name, verr, f.err)
	return nil
}

// isCN decides a name by its A records from the VPN's DNS (cached).
func (p *Proxy) isCN(name, vpn string) bool {
	key := strings.ToLower(name)
	p.mu.Lock()
	v, ok := p.verdict[key]
	p.mu.Unlock()
	if ok && time.Now().Before(v.expires) {
		return v.cn
	}
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{ID: uint16(time.Now().UnixNano()), RecursionDesired: true})
	_ = b.StartQuestions()
	n, err := dnsmessage.NewName(name)
	if err != nil {
		return false
	}
	_ = b.Question(dnsmessage.Question{Name: n, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET})
	msg, _ := b.Finish()
	resp, err := exchange(vpn, msg)
	if err != nil {
		return false
	}
	cn := p.answersCN(resp)
	p.remember(name, cn)
	return cn
}

func (p *Proxy) remember(name string, cn bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.verdict) > 4096 {
		p.verdict = map[string]verdict{}
	}
	p.verdict[strings.ToLower(name)] = verdict{cn, time.Now().Add(verdictTTL)}
}

// answersCN reports whether any A record in resp is a mainland China address.
func (p *Proxy) answersCN(resp []byte) bool {
	cn := p.cnList()
	for _, ip := range aRecords(resp) {
		if cn.Contains(ip) {
			return true
		}
	}
	return false
}

func aRecords(resp []byte) []net.IP {
	var parser dnsmessage.Parser
	if _, err := parser.Start(resp); err != nil {
		return nil
	}
	if err := parser.SkipAllQuestions(); err != nil {
		return nil
	}
	var out []net.IP
	for {
		h, err := parser.AnswerHeader()
		if err != nil {
			return out
		}
		if h.Type != dnsmessage.TypeA {
			if err := parser.SkipAnswer(); err != nil {
				return out
			}
			continue
		}
		a, err := parser.AResource()
		if err != nil {
			return out
		}
		out = append(out, net.IP(a.A[:]))
	}
}

// emptyAnswer turns a query into a NOERROR reply with no records.
func emptyAnswer(query []byte) []byte {
	var parser dnsmessage.Parser
	h, err := parser.Start(query)
	if err != nil {
		return nil
	}
	q, err := parser.Question()
	if err != nil {
		return nil
	}
	b := dnsmessage.NewBuilder(nil, dnsmessage.Header{
		ID: h.ID, Response: true, RecursionDesired: h.RecursionDesired, RecursionAvailable: true,
	})
	_ = b.StartQuestions()
	_ = b.Question(q)
	resp, err := b.Finish()
	if err != nil {
		return nil
	}
	return resp
}

func exchange(server string, query []byte) ([]byte, error) {
	c, err := net.DialTimeout("udp", server, upstreamTimeout)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(upstreamTimeout))
	if _, err := c.Write(query); err != nil {
		return nil, err
	}
	buf := make([]byte, 4096)
	for {
		n, err := c.Read(buf)
		if err != nil {
			return nil, err
		}
		// ignore stray replies to other queries
		if n >= 2 && buf[0] == query[0] && buf[1] == query[1] {
			return buf[:n], nil
		}
	}
}
