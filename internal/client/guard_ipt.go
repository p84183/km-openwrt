package client

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"net"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
)

// iptables backend of the guard and the NTP bypass (firewall.go, DECISIONS
// D4h): the same rules as the nftables tables, in kmvpn's own chains, for
// kernels without nftables sets / nat (Linksys MBE70, OpenWrt 19.07).
//
//	filter  kmvpn_guard     <- FORWARD -i <lan>      kill switch (ip and ip6:
//	                                                 the IPv6 block)
//	nat     kmvpn_dns       <- PREROUTING -i <lan>   LAN DNS redirect
//	mangle  kmvpn_ntp_pre   <- PREROUTING            NTP bypass: mark
//	        kmvpn_ntp_out   <- OUTPUT
//	        kmvpn_ntp_mark
//	nat     kmvpn_ntp_nat   <- POSTROUTING           NTP bypass: masquerade
//	ipset   kmvpn_cn        smart mode: mainland China networks
//
// fw3's chains are never touched: each jump is inserted at the top of the
// built-in chain. Every change goes through iptables-restore --noflush, one
// table per transaction, with the chain contents first and the jumps last,
// so no packet meets a half-loaded chain. fw3 rebuilds its tables on
// "fw3 reload" and may drop the jumps: the fw3 include (kmvpn fw-restore,
// SIGUSR1) and a check every 10 s (fwWatch) put them back.
const (
	iptPrefix      = "kmvpn_"
	iptGuardChain  = "kmvpn_guard"
	iptDNSChain    = "kmvpn_dns"
	iptNTPPrefix   = "kmvpn_ntp_"
	iptNTPPre      = "kmvpn_ntp_pre"
	iptNTPOut      = "kmvpn_ntp_out"
	iptNTPMark     = "kmvpn_ntp_mark"
	iptNTPNat      = "kmvpn_ntp_nat"
	iptCNSet       = "kmvpn_cn"
	iptCNSetNew    = "kmvpn_cn_new"
	fwWatchEvery   = 10 * time.Second
	iptRestoreWait = "--wait=5"
)

type iptChain struct {
	v6          bool
	table, name string
	rules       []string // without "-A <chain>"
}

// iptJump is a jump from a built-in chain into one of kmvpn's chains.
type iptJump struct {
	v6                  bool
	table, from, in, to string
}

func (j iptJump) key() string {
	return fmt.Sprintf("%v %s %s %s %s", j.v6, j.table, j.from, j.in, j.to)
}

func (j iptJump) spec() string {
	if j.in != "" {
		return "-i " + j.in + " -j " + j.to
	}
	return "-j " + j.to
}

type iptPlan struct {
	chains []iptChain
	jumps  []iptJump
	cn     []*net.IPNet // smart mode set
	useCN  bool
}

func (p iptPlan) merge(q iptPlan) iptPlan {
	r := iptPlan{
		chains: append(append([]iptChain{}, p.chains...), q.chains...),
		jumps:  append(append([]iptJump{}, p.jumps...), q.jumps...),
		cn:     p.cn, useCN: p.useCN,
	}
	if q.useCN {
		r.cn, r.useCN = q.cn, true
	}
	return r
}

// only keeps the chains (and jumps to them) that owned covers.
func (p iptPlan) only(owned func(string) bool) iptPlan {
	var r iptPlan
	for _, ch := range p.chains {
		if owned(ch.name) {
			r.chains = append(r.chains, ch)
		}
	}
	for _, j := range p.jumps {
		if owned(j.to) {
			r.jumps = append(r.jumps, j)
		}
	}
	return r
}

func netList(s string) []string {
	var out []string
	for _, n := range strings.Split(s, ",") {
		if n = strings.TrimSpace(n); n != "" {
			out = append(out, n)
		}
	}
	return out
}

// iptGuardPlan: guardRuleset (guard.go) in iptables terms.
func iptGuardPlan(o guardOptions) iptPlan {
	var p iptPlan
	lanJumps := func(v6 bool, table, from, to string) {
		for _, d := range o.LAN {
			p.jumps = append(p.jumps, iptJump{v6: v6, table: table, from: from, in: d, to: to})
		}
	}
	if o.KillSwitch {
		r := []string{"-o " + o.Tun + " -j RETURN", "-m conntrack --ctdir REPLY -j RETURN"}
		for _, n := range netList(lanNets) {
			r = append(r, "-d "+n+" -j RETURN")
		}
		if o.NTPDirect {
			r = append(r, "-p udp -m udp --dport 123 -j RETURN")
		}
		if o.CN != nil {
			r = append(r, "-m set ! --match-set "+iptCNSet+" dst -j RETURN")
			p.cn, p.useCN = o.CN, true
		}
		r = append(r, "-p tcp -j REJECT --reject-with tcp-reset", "-j REJECT --reject-with icmp-admin-prohibited")
		p.chains = append(p.chains, iptChain{table: "filter", name: iptGuardChain, rules: r})
		lanJumps(false, "filter", "FORWARD", iptGuardChain)
	}
	if o.DNSRedirect {
		var r []string
		for _, n := range netList(lanNets) {
			r = append(r, "-d "+n+" -j RETURN")
		}
		r = append(r, "-p udp -m udp --dport 53 -j REDIRECT --to-ports 53", "-p tcp -m tcp --dport 53 -j REDIRECT --to-ports 53")
		p.chains = append(p.chains, iptChain{table: "nat", name: iptDNSChain, rules: r})
		lanJumps(false, "nat", "PREROUTING", iptDNSChain)
	}
	if o.BlockIPv6 {
		r := []string{"-m conntrack --ctdir REPLY -j RETURN"}
		for _, n := range netList(lanNets6) {
			r = append(r, "-d "+n+" -j RETURN")
		}
		r = append(r, "-p tcp -j REJECT --reject-with tcp-reset", "-j REJECT --reject-with icmp6-adm-prohibited")
		p.chains = append(p.chains, iptChain{v6: true, table: "filter", name: iptGuardChain, rules: r})
		lanJumps(true, "filter", "FORWARD", iptGuardChain)
	}
	return p
}

// iptNTPPlan: ntpRuleset (ntp.go) in iptables terms. Changing the mark in
// mangle OUTPUT makes the kernel route the router's own packet again.
func iptNTPPlan(wanDev, tunDev string) iptPlan {
	mark := fmt.Sprintf("0x%08x", ntpMark)
	var m []string
	for _, n := range netList(ntpKeepLocal) {
		m = append(m, "-d "+n+" -j RETURN")
	}
	m = append(m, "-j MARK --or-mark "+mark)
	ntp := "-p udp -m udp --dport 123 -j " + iptNTPMark
	return iptPlan{
		chains: []iptChain{
			{table: "mangle", name: iptNTPMark, rules: m},
			{table: "mangle", name: iptNTPPre, rules: []string{"-i " + wanDev + " -j RETURN", "-i " + tunDev + " -j RETURN", ntp}},
			{table: "mangle", name: iptNTPOut, rules: []string{ntp}},
			{table: "nat", name: iptNTPNat, rules: []string{"-o " + wanDev + " -m mark --mark " + mark + "/" + mark + " -j MASQUERADE"}},
		},
		jumps: []iptJump{
			{table: "mangle", from: "PREROUTING", to: iptNTPPre},
			{table: "mangle", from: "OUTPUT", to: iptNTPOut},
			{table: "nat", from: "POSTROUTING", to: iptNTPNat},
		},
	}
}

// iptRulesText is "kmvpn rules" for the iptables backend.
func iptRulesText(p iptPlan) string {
	var b strings.Builder
	if p.useCN {
		fmt.Fprintf(&b, "# ipset %s hash:net: %d networks\n", iptCNSet, len(p.cn))
	}
	for _, v6 := range []bool{false, true} {
		cmd := "iptables"
		if v6 {
			cmd = "ip6tables"
		}
		for _, ch := range p.chains {
			if ch.v6 != v6 {
				continue
			}
			fmt.Fprintf(&b, "%s -t %s -N %s\n", cmd, ch.table, ch.name)
			for _, r := range ch.rules {
				fmt.Fprintf(&b, "%s -t %s -A %s %s\n", cmd, ch.table, ch.name, r)
			}
		}
		for _, j := range p.jumps {
			if j.v6 == v6 {
				fmt.Fprintf(&b, "%s -t %s -I %s 1 %s\n", cmd, j.table, j.from, j.spec())
			}
		}
	}
	return b.String()
}

// ---- what is loaded now (iptables-save) ---------------------------------------

type iptSavedJump struct {
	iptJump
	line string // as printed by iptables-save
}

type iptLoaded struct {
	chains map[string]map[string]int // table -> kmvpn chain -> number of rules
	jumps  []iptSavedJump
}

func parseIptSave(out string, v6 bool) iptLoaded {
	l := iptLoaded{chains: map[string]map[string]int{}}
	table := ""
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "*"):
			table = line[1:]
		case strings.HasPrefix(line, ":"):
			if f := strings.Fields(line[1:]); len(f) > 0 && strings.HasPrefix(f[0], iptPrefix) {
				if l.chains[table] == nil {
					l.chains[table] = map[string]int{}
				}
				l.chains[table][f[0]] += 0
			}
		case strings.HasPrefix(line, "-A "):
			f := strings.Fields(line)
			if len(f) < 2 {
				continue
			}
			if strings.HasPrefix(f[1], iptPrefix) {
				if l.chains[table] == nil {
					l.chains[table] = map[string]int{}
				}
				l.chains[table][f[1]]++
				continue
			}
			j := iptJump{v6: v6, table: table, from: f[1]}
			for i := 2; i+1 < len(f); i++ {
				switch f[i] {
				case "-i":
					j.in = f[i+1]
				case "-j":
					j.to = f[i+1]
				}
			}
			if strings.HasPrefix(j.to, iptPrefix) {
				l.jumps = append(l.jumps, iptSavedJump{j, line})
			}
		}
	}
	return l
}

// iptMissing tells whether something of p is not loaded (or not complete).
func iptMissing(p iptPlan, l iptLoaded, v6 bool) bool {
	have := map[string]bool{}
	for _, j := range l.jumps {
		have[j.key()] = true
	}
	for _, j := range p.jumps {
		if j.v6 == v6 && !have[j.key()] {
			return true
		}
	}
	for _, ch := range p.chains {
		if ch.v6 != v6 {
			continue
		}
		n, ok := l.chains[ch.table][ch.name]
		if !ok || n != len(ch.rules) {
			return true
		}
	}
	return false
}

// iptScript is the iptables-restore --noflush input that turns l into p
// for one address family; owned says which of kmvpn's chains p covers
// (the others are left alone, e.g. the NTP chains when the guard changes).
// "" when nothing is to be done.
func iptScript(p iptPlan, l iptLoaded, v6 bool, owned func(string) bool) string {
	p = p.only(owned)
	want := map[string]map[string]bool{}
	tables := map[string]bool{}
	for _, ch := range p.chains {
		if ch.v6 == v6 {
			if want[ch.table] == nil {
				want[ch.table] = map[string]bool{}
			}
			want[ch.table][ch.name] = true
			tables[ch.table] = true
		}
	}
	for t, chains := range l.chains {
		for name := range chains {
			if owned(name) {
				tables[t] = true
			}
		}
	}
	wantJump := map[string]bool{}
	for _, j := range p.jumps {
		if j.v6 == v6 {
			wantJump[j.key()] = true
			tables[j.table] = true
		}
	}
	names := make([]string, 0, len(tables))
	for t := range tables {
		names = append(names, t)
	}
	sort.Strings(names)

	var b strings.Builder
	for _, t := range names {
		var del, decl, drop, add, ins []string
		seen := map[string]bool{}
		for _, j := range l.jumps {
			if j.table != t || !owned(j.to) {
				continue
			}
			if !wantJump[j.key()] || seen[j.key()] { // not wanted, or twice
				del = append(del, "-D"+strings.TrimPrefix(j.line, "-A"))
			}
			seen[j.key()] = true
		}
		for name := range l.chains[t] {
			if owned(name) && !want[t][name] {
				drop = append(drop, name)
			}
		}
		sort.Strings(drop)
		for _, ch := range p.chains {
			if ch.v6 != v6 || ch.table != t {
				continue
			}
			decl = append(decl, ":"+ch.name+" - [0:0]") // created, or emptied
			for _, r := range ch.rules {
				add = append(add, "-A "+ch.name+" "+r)
			}
		}
		for _, j := range p.jumps {
			if j.v6 == v6 && j.table == t && !seen[j.key()] {
				ins = append(ins, "-I "+j.from+" 1 "+j.spec())
			}
		}
		if len(del)+len(decl)+len(drop)+len(ins) == 0 {
			continue
		}
		b.WriteString("*" + t + "\n")
		for _, s := range del {
			b.WriteString(s + "\n")
		}
		for _, s := range decl {
			b.WriteString(s + "\n")
		}
		for _, s := range drop {
			b.WriteString("-F " + s + "\n")
		}
		for _, s := range drop {
			b.WriteString("-X " + s + "\n")
		}
		for _, s := range add {
			b.WriteString(s + "\n")
		}
		for _, s := range ins {
			b.WriteString(s + "\n")
		}
		b.WriteString("COMMIT\n")
	}
	return b.String()
}

// ---- running the tools ----------------------------------------------------------

// iptRun runs a command with stdin; a variable for the tests (which run the
// commands in a network namespace).
var iptRun = func(stdin, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s: %v %s", name, err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

func iptTools(v6 bool) (save, restore string) {
	if v6 {
		return "ip6tables-save", "ip6tables-restore"
	}
	return "iptables-save", "iptables-restore"
}

// ---- the backend -----------------------------------------------------------------

type iptFirewall struct {
	mu    sync.Mutex
	guard iptPlan
	ntp   iptPlan
	cnSum string // the list in the ipset now
}

func newIptFirewall() *iptFirewall { return &iptFirewall{} }

func (f *iptFirewall) name() string { return fwIptables }

func guardOwned(name string) bool { return name == iptGuardChain || name == iptDNSChain }
func ntpOwned(name string) bool   { return strings.HasPrefix(name, iptNTPPrefix) }
func allOwned(name string) bool   { return strings.HasPrefix(name, iptPrefix) }

func (f *iptFirewall) guardApply(o guardOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.guard = iptGuardPlan(o)
	if err := f.sync(guardOwned); err != nil {
		return err
	}
	f.dropSet()
	return nil
}

func (f *iptFirewall) guardRemove() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.guard = iptPlan{}
	if err := f.sync(guardOwned); err != nil {
		log.Printf("iptables: %v", err)
	}
	f.dropSet()
}

func (f *iptFirewall) ntpApply(wanDev, tunDev string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ntp = iptNTPPlan(wanDev, tunDev)
	return f.sync(ntpOwned)
}

func (f *iptFirewall) ntpRemove() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ntp = iptPlan{}
	if err := f.sync(ntpOwned); err != nil {
		log.Printf("iptables: %v", err)
	}
}

func (f *iptFirewall) plan() iptPlan { return f.guard.merge(f.ntp) }

// sync loads f's plan into the kernel for the chains that owned covers.
func (f *iptFirewall) sync(owned func(string) bool) error {
	p := f.plan()
	if p.useCN {
		if err := f.loadSet(p.cn); err != nil {
			return err
		}
	}
	var errs []error
	for _, v6 := range []bool{false, true} {
		needed := false
		for _, ch := range p.chains {
			needed = needed || ch.v6 == v6
		}
		save, restore := iptTools(v6)
		out, err := iptRun("", save)
		if err != nil {
			if needed {
				errs = append(errs, err)
			}
			continue // nothing to load, and nothing loaded we could see
		}
		script := iptScript(p, parseIptSave(out, v6), v6, owned)
		if script == "" {
			continue
		}
		if _, err := iptRun(script, restore, "--noflush", iptRestoreWait); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// loadSet puts nets into the ipset kmvpn_cn: a new set is filled, then
// swapped in (the rules see the old list until then, never an empty one).
func (f *iptFirewall) loadSet(nets []*net.IPNet) error {
	h := sha256.New()
	for _, n := range nets {
		h.Write([]byte(n.String() + "\n"))
	}
	sum := fmt.Sprintf("%x", h.Sum(nil))
	_, err := iptRun("", "ipset", "list", "-n", iptCNSet)
	exists := err == nil
	if exists && sum == f.cnSum {
		return nil
	}
	if _, err := lookPath("ipset"); err != nil {
		return errors.New("smart mode kill switch needs ipset (not installed)")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "create %s hash:net family inet hashsize 16384 maxelem 131072\nflush %s\n", iptCNSetNew, iptCNSetNew)
	for _, n := range nets {
		fmt.Fprintf(&b, "add %s %s\n", iptCNSetNew, n)
	}
	if _, err := iptRun(b.String(), "ipset", "-exist", "restore"); err != nil {
		return err
	}
	if exists {
		if _, err := iptRun("", "ipset", "swap", iptCNSetNew, iptCNSet); err != nil {
			return err
		}
		_, _ = iptRun("", "ipset", "destroy", iptCNSetNew)
	} else if _, err := iptRun("", "ipset", "rename", iptCNSetNew, iptCNSet); err != nil {
		return err
	}
	f.cnSum = sum
	return nil
}

// dropSet removes the ipset once no rule uses it.
func (f *iptFirewall) dropSet() {
	if f.plan().useCN {
		return
	}
	if _, err := lookPath("ipset"); err != nil {
		return
	}
	if _, err := iptRun("", "ipset", "list", "-n", iptCNSet); err == nil {
		_, _ = iptRun("", "ipset", "destroy", iptCNSet)
	}
	f.cnSum = ""
}

// ensure puts back what fw3 (or anyone) removed; returns whether it had to.
func (f *iptFirewall) ensure() (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.plan()
	if len(p.chains) == 0 {
		return false, nil
	}
	missing := false
	for _, v6 := range []bool{false, true} {
		save, _ := iptTools(v6)
		out, err := iptRun("", save)
		if err != nil {
			continue
		}
		missing = missing || iptMissing(p, parseIptSave(out, v6), v6)
	}
	if p.useCN {
		if _, err := iptRun("", "ipset", "list", "-n", iptCNSet); err != nil {
			f.cnSum, missing = "", true
		}
	}
	if !missing {
		return false, nil
	}
	return true, f.sync(allOwned)
}

// ---- kmvpn's side -------------------------------------------------------------------

// RestoreFirewall is SIGUSR1 (kmvpn fw-restore, from the fw3 include).
func (c *Client) RestoreFirewall() {
	select {
	case c.fwKick <- struct{}{}:
	default:
	}
}

// fwWatch keeps the iptables rules in place for the whole run.
func (c *Client) fwWatch(ctx context.Context) {
	f, ok := c.firewall().(*iptFirewall)
	if !ok {
		return
	}
	t := time.NewTicker(fwWatchEvery)
	defer t.Stop()
	for {
		why := "check"
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-c.fwKick:
			why = "firewall reloaded"
		}
		if ctx.Err() != nil {
			return
		}
		fixed, err := f.ensure()
		switch {
		case err != nil:
			log.Printf("iptables: rules were missing (%s), restoring failed: %v", why, err)
		case fixed:
			log.Printf("iptables: rules were missing (%s), restored", why)
			c.flushAccel("firewall rules restored")
		}
	}
}
