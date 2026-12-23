package client

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"net"
	"slices"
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
	iptPrefix       = "kmvpn_"
	iptGuardChain   = "kmvpn_guard"
	iptDNSChain     = "kmvpn_dns"
	iptNTPPrefix    = "kmvpn_ntp_"
	iptNTPPre       = "kmvpn_ntp_pre"
	iptNTPOut       = "kmvpn_ntp_out"
	iptNTPMark      = "kmvpn_ntp_mark"
	iptNTPNat       = "kmvpn_ntp_nat"
	iptCNSet        = "kmvpn_cn"
	iptCNSetNew     = "kmvpn_cn_new"
	fwWatchEvery    = 10 * time.Second
	guardRetryTicks = 6 // a failed guard load is tried again every minute
	iptRestoreWait  = "--wait=5"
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
	var lan []string
	for _, d := range o.LAN {
		if d != "" && !slices.Contains(lan, d) {
			lan = append(lan, d)
		}
	}
	lanJumps := func(v6 bool, table, from, to string) {
		for _, d := range lan {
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
	// = --or-mark, written as iptables-save prints it (see iptMissing)
	m = append(m, "-j MARK --set-xmark "+mark+"/"+mark)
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
	top  bool   // only jumps into kmvpn's chains before it in its chain
}

type iptLoaded struct {
	chains map[string]map[string][]string // table -> kmvpn chain -> its rules
	jumps  []iptSavedJump                 // in the order of their chains
}

func parseIptSave(out string, v6 bool) iptLoaded {
	l := iptLoaded{chains: map[string]map[string][]string{}}
	table := ""
	top := map[string]bool{} // built-in chain -> still in its leading kmvpn jumps
	ensure := func(name string) {
		if l.chains[table] == nil {
			l.chains[table] = map[string][]string{}
		}
		if _, ok := l.chains[table][name]; !ok {
			l.chains[table][name] = []string{}
		}
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "*"):
			table, top = line[1:], map[string]bool{}
		case strings.HasPrefix(line, ":"):
			if f := strings.Fields(line[1:]); len(f) > 0 && strings.HasPrefix(f[0], iptPrefix) {
				ensure(f[0])
			}
		case strings.HasPrefix(line, "-A "):
			f := strings.Fields(line)
			if len(f) < 2 {
				continue
			}
			if strings.HasPrefix(f[1], iptPrefix) {
				ensure(f[1])
				l.chains[table][f[1]] = append(l.chains[table][f[1]], strings.Join(f[2:], " "))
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
			first, seen := top[f[1]]
			if !seen {
				first = true
			}
			ours := strings.HasPrefix(j.to, iptPrefix)
			top[f[1]] = first && ours
			if ours {
				l.jumps = append(l.jumps, iptSavedJump{j, line, first})
			}
		}
	}
	return l
}

// jumpsOK: the jumps of p into the chains owned covers are the only ones
// in from (table t), each once, and at the top of from: fw3 may have put
// its own rules before them.
func jumpsOK(p iptPlan, l iptLoaded, v6 bool, t, from string, owned func(string) bool) bool {
	// counted per key: eth0 twice with eth1 missing is the right total
	// but the wrong jumps, and eth1's traffic would not be guarded
	want := map[string]int{}
	for _, j := range p.jumps {
		if j.v6 == v6 && j.table == t && j.from == from && owned(j.to) {
			want[j.key()]++
		}
	}
	for _, j := range l.jumps {
		if j.table != t || j.from != from || !owned(j.to) {
			continue
		}
		if !j.top || want[j.key()] == 0 {
			return false
		}
		want[j.key()]--
	}
	for _, n := range want {
		if n != 0 {
			return false
		}
	}
	return true
}

// builtins lists the built-in chains of table t that p or l has jumps in.
func builtins(p iptPlan, l iptLoaded, v6 bool, t string) []string {
	var out []string
	add := func(c string) {
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	for _, j := range p.jumps {
		if j.v6 == v6 && j.table == t {
			add(j.from)
		}
	}
	for _, j := range l.jumps {
		if j.table == t {
			add(j.from)
		}
	}
	sort.Strings(out)
	return out
}

func sameRules(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if strings.Join(strings.Fields(a[i]), " ") != strings.Join(strings.Fields(b[i]), " ") {
			return false
		}
	}
	return true
}

// iptMissing tells whether something of p is not loaded as it should be:
// a jump gone or no longer at the top of its chain, a chain gone or with
// other rules. strict compares the rule text with what iptables-save
// prints; without it only the number of rules (in case another iptables
// version prints a rule differently).
func iptMissing(p iptPlan, l iptLoaded, v6, strict bool) bool {
	for _, ch := range p.chains {
		if ch.v6 != v6 {
			continue
		}
		got, ok := l.chains[ch.table][ch.name]
		if !ok || len(got) != len(ch.rules) || strict && !sameRules(got, ch.rules) {
			return true
		}
	}
	tables := map[string]bool{}
	for _, j := range p.jumps {
		if j.v6 == v6 {
			tables[j.table] = true
		}
	}
	for t := range tables {
		for _, from := range builtins(p, l, v6, t) {
			if !jumpsOK(p, l, v6, t, from, allOwned) {
				return true
			}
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
	for _, j := range p.jumps {
		if j.v6 == v6 {
			tables[j.table] = true
		}
	}
	for _, j := range l.jumps {
		if owned(j.to) {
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
		// jumps: wherever they are not exactly as wanted (missing, twice,
		// not at the top), all of kmvpn's jumps in that chain go and the
		// wanted ones come back at the top
		for _, from := range builtins(p, l, v6, t) {
			if jumpsOK(p, l, v6, t, from, owned) {
				continue
			}
			for _, j := range l.jumps {
				if j.table == t && j.from == from && owned(j.to) {
					del = append(del, "-D"+strings.TrimPrefix(j.line, "-A"))
				}
			}
			for _, j := range p.jumps {
				if j.v6 == v6 && j.table == t && j.from == from {
					ins = append(ins, "-I "+j.from+" 1 "+j.spec())
				}
			}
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
var iptRun = runExternal

func iptTools(v6 bool) (save, restore string) {
	if v6 {
		return "ip6tables-save", "ip6tables-restore"
	}
	return "iptables-save", "iptables-restore"
}

// ---- the backend -----------------------------------------------------------------

type iptFirewall struct {
	mu    sync.Mutex
	guard iptPlan // what is loaded (a failed change is rolled back)
	ntp   iptPlan
	cnSum string // the list in the ipset now
	loose bool   // iptables-save prints our rules differently: compare counts only
}

func newIptFirewall() *iptFirewall { return &iptFirewall{} }

func (f *iptFirewall) name() string { return fwIptables }

func guardOwned(name string) bool { return name == iptGuardChain || name == iptDNSChain }
func ntpOwned(name string) bool   { return strings.HasPrefix(name, iptNTPPrefix) }
func allOwned(name string) bool   { return strings.HasPrefix(name, iptPrefix) }

// guardApply loads o. When that fails, what was loaded before is put back
// (a table may have been committed before another failed), so kmvpn's own
// idea of the guard (c.guard, the LuCI page) stays true and fwWatch only
// keeps what really works.
func (f *iptFirewall) guardApply(o guardOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	prev := f.guard
	f.guard = iptGuardPlan(o)
	if err := f.sync(guardOwned); err != nil {
		f.guard = prev
		if rerr := f.sync(guardOwned); rerr != nil {
			log.Printf("iptables: rolling back the guard: %v", rerr)
		}
		f.dropSet()
		return err
	}
	f.dropSet()
	return nil
}

func (f *iptFirewall) guardRemove() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	prev := f.guard
	f.guard = iptPlan{}
	err := f.sync(guardOwned)
	if err != nil {
		f.guard = prev // still loaded, as far as anyone can tell
		return err
	}
	f.dropSet()
	return nil
}

func (f *iptFirewall) ntpApply(wanDev, tunDev string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ntp = iptNTPPlan(wanDev, tunDev)
	if err := f.sync(ntpOwned); err != nil {
		f.ntp = iptPlan{} // ntpBypassUp removes the rest
		return err
	}
	return nil
}

func (f *iptFirewall) ntpRemove() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	prev := f.ntp
	f.ntp = iptPlan{}
	if err := f.sync(ntpOwned); err != nil {
		f.ntp = prev
		return err
	}
	return nil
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

// ensure puts back what fw3 (or anyone) removed or pushed down; returns
// whether it had to.
func (f *iptFirewall) ensure() (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p := f.plan()
	if len(p.chains) == 0 {
		return false, nil
	}
	missing, err := f.missing(p, !f.loose)
	if err != nil {
		return false, err
	}
	if p.useCN {
		if _, err := iptRun("", "ipset", "list", "-n", iptCNSet); err != nil {
			f.cnSum, missing = "", true
		}
	}
	if !missing {
		return false, nil
	}
	if err := f.sync(allOwned); err != nil {
		return true, err
	}
	if !f.loose {
		strictMissing, err := f.missing(p, true)
		if err != nil {
			return true, err
		}
		looseMissing, err := f.missing(p, false)
		if err != nil {
			return true, err
		}
		if strictMissing && !looseMissing {
			// loaded, but this iptables prints a rule differently from
			// how kmvpn writes it: without this, every check reloads
			f.loose = true
			log.Printf("iptables: iptables-save shows kmvpn's rules in other words; checking rule counts only")
		}
	}
	return true, nil
}

// missing reports whether the plan's rules are not all in the kernel. A
// save that fails (or is over the output cap) is an error, not "nothing
// missing": half a state must not be read as the truth. Families the
// plan has no chains for are not checked.
func (f *iptFirewall) missing(p iptPlan, strict bool) (bool, error) {
	for _, v6 := range []bool{false, true} {
		needed := false
		for _, ch := range p.chains {
			needed = needed || ch.v6 == v6
		}
		if !needed {
			continue
		}
		save, _ := iptTools(v6)
		out, err := iptRun("", save)
		if err != nil {
			return false, err
		}
		if iptMissing(p, parseIptSave(out, v6), v6, strict) {
			return true, nil
		}
	}
	return false, nil
}

// ---- kmvpn's side -------------------------------------------------------------------

// RestoreFirewall is SIGUSR1 (kmvpn fw-restore, from the fw3 include).
func (c *Client) RestoreFirewall() {
	if c.stopped.Load() {
		return
	}
	select {
	case c.fwKick <- struct{}{}:
	default:
	}
}

// fwWatch keeps the guard rules in place for the whole run (both backends:
// fw3/fw4 reloads and manual deletes take them away), retries a guard that
// failed to load once a minute, and retries the DNS pointing every tick.
func (c *Client) fwWatch(ctx context.Context) {
	t := time.NewTicker(fwWatchEvery)
	defer t.Stop()
	tick := 0
	for {
		why, minute := "check", false
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			tick++ // kicks do not advance the minute retry alignment
			minute = tick%guardRetryTicks == 0
		case <-c.fwKick:
			why = "firewall reloaded"
		}
		if ctx.Err() != nil || c.stopped.Load() {
			return
		}
		c.fwTick(why, minute || why != "check")
		if minute {
			// a pending mainland-route change retries on its minute
			// tick, outside fwTick's flock section: it takes cnMu ->
			// guardMu (setCNRouteErr) and installs no guard/DNS, so
			// holding the flock here would invert the lock order
			// against applyCN (cnMu -> flock) and could deadlock
			c.retryCNRoutes()
		}
	}
}

// fwTick is one fwWatch round, in one flock section so it cannot fight a
// newer kmvpn's takeover or this one's exit. Failures are state, not
// just a status write: ensureErr / otherErr / lockErr / claimErr are
// part of the red text until they really clear, so no other status
// update can overwrite them away (guardErrorTextLocked).
func (c *Client) fwTick(why string, retry bool) {
	unlock, _ := c.lockGuard()
	defer unlock()
	if c.stopped.Load() {
		return
	}
	if errText(&c.claimErr) != "" {
		if pid, alive := c.ownerAlive(); alive && int64(pid) != c.prevOwner.Load() {
			// a newer kmvpn claimed while this one's claim kept
			// failing: yield instead of stealing ownership back
			// (its guard and status are the current ones). Clearing
			// claimErr lets init/cycle exit as superseded.
			log.Printf("a newer kmvpn (pid %d) took over while the owner claim was failing; yielding", pid)
			c.claimErr.Store("")
			c.tookOver.Store(true) // stop writing the status it owns
			return
		}
		if err := c.claimOwner(); err == nil {
			// the takeover is only now really ours: the old owner
			// or cleanup may have moved dnsmasq meanwhile
			c.dnsMu.Lock()
			c.dnsKnown = false
			c.dnsMu.Unlock()
			c.dnsPinned.Store(false)
		}
	}
	if !c.isOwner() && errText(&c.claimErr) == "" {
		c.publishGuardError()
		return
	}
	// A claim that still fails falls through: this kmvpn armed the guard
	// in takeOver and the previous owner is dead or on its way out, so
	// ensure / DNS reconcile keep the block in place while claimErr
	// stays red and the shutdown marker stays held.
	c.guardMu.Lock()
	if retry {
		c.retryGuardLocked()
	}
	c.reconcilePinLocked()
	c.guardMu.Unlock()

	fixed, err := c.firewall().ensure()
	c.guardMu.Lock()
	switch {
	case err != nil:
		msg := "rules removed by the firewall and not restored: " + err.Error()
		if msg != c.ensureErr { // once per kind of failure, not every 10 s
			log.Printf("%s: rules were missing (%s), restoring failed: %v", c.firewall().name(), why, err)
			c.ensureErr = msg
		}
	case fixed:
		if c.ensureErr != "" {
			log.Printf("%s: rules restored after the earlier failure (%s)", c.firewall().name(), why)
		} else {
			log.Printf("%s: rules were missing (%s), restored", c.firewall().name(), why)
		}
		c.ensureErr = ""
	default:
		if c.ensureErr != "" {
			log.Printf("%s: rules in place again", c.firewall().name())
			c.ensureErr = ""
		}
	}
	c.publishGuardErrorLocked()
	c.maybeReleaseHoldLocked()
	c.guardMu.Unlock()
	if fixed {
		c.flushAccel("firewall rules restored")
	}
	c.retryOtherFirewall()
}
