package client

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

// Firewall backends (DECISIONS D4h).
//
// The guard (kill switch, LAN DNS redirect, IPv6 block) and the NTP bypass
// are loaded with nftables where the kernel can run them. Some vendor
// kernels can't: the Linksys MBE70 (OpenWrt 19.07, kernel 5.4) has nft
// 0.9.2 but no nftables sets (CONFIG_NF_TABLES_SET) and no nft nat chain
// (nft_chain_nat), so every one of these rules fails there, while iptables
// with ipset works. kmvpn checks once at start which one to use, for the
// whole run and all features (mixing both would double the ways to fail).
type firewall interface {
	name() string
	// guardApply installs o, replacing what was there; with nothing
	// enabled in o it removes the guard.
	guardApply(o guardOptions) error
	guardRemove() error
	ntpApply(wanDev, tunDev string) error
	ntpRemove() error
	// ensure puts back what something else removed (fw3 reload, a manual
	// nft delete); it reports whether it had to.
	ensure() (bool, error)
}

const (
	fwAuto     = "auto"
	fwNft      = "nft"
	fwIptables = "iptables"
)

// nftProbe has one rule of each kind that the guard and the NTP bypass
// load (guard.go, ntp.go), for ip and ip6: anonymous and named interval
// sets, ct direction, both rejects, redirect, the route chain, mark and
// masquerade. "nft -c" only checks it (in the kernel too, so a missing set
// type or chain type fails), nothing is left behind.
const nftProbe = `table ip kmvpn_probe {
	set s {
		type ipv4_addr; flags interval; auto-merge;
		elements = { 1.0.1.0/24, 1.0.2.0/23 }
	}
	chain f {
		type filter hook forward priority filter - 1; policy accept;
		iifname != { "lo" } return
		ct direction reply return
		ip daddr { 10.0.0.0/8, 192.168.0.0/16 } return
		ip daddr != @s return
		meta l4proto tcp counter reject with tcp reset comment "probe"
		counter reject with icmp type admin-prohibited
	}
	chain d {
		type nat hook prerouting priority dstnat - 1; policy accept;
		iifname { "lo" } ip daddr != { 10.0.0.0/8 } udp dport 53 counter redirect to :53
	}
	chain o {
		type route hook output priority mangle; policy accept;
		udp dport 123 meta mark set meta mark or 0x10000000
	}
	chain n {
		type nat hook postrouting priority srcnat; policy accept;
		oifname "lo" meta mark and 0x10000000 != 0 masquerade
	}
}
table ip6 kmvpn_probe6 {
	chain f {
		type filter hook forward priority filter - 1; policy accept;
		iifname != { "lo" } return
		ip6 daddr { fc00::/7, fe80::/10 } return
		meta l4proto tcp counter reject with tcp reset
		counter reject with icmpv6 type admin-prohibited
	}
}
`

var lookPath = exec.LookPath

// chooseFirewall picks the backend; want is the UCI option fw_backend
// ("auto", "nft" or "iptables"). why says how it was chosen (logged).
func chooseFirewall(want string) (fw firewall, why string) {
	switch want {
	case fwNft:
		return &nftFirewall{}, "fw_backend nft"
	case fwIptables:
		return newIptFirewall(), "fw_backend iptables"
	}
	if _, err := lookPath("nft"); err != nil {
		why = "nft not installed"
	} else if err := nftRun(nftProbe, "-c"); err != nil {
		why = "nftables probe failed (" + probeSummary(err) + ")"
	} else {
		return &nftFirewall{}, "nftables probe ok"
	}
	if _, err := lookPath("iptables-restore"); err != nil {
		return &nftFirewall{}, why + ", iptables-restore not installed either"
	}
	return newIptFirewall(), why
}

// probeSummary shortens a failed nft probe to one line for the log: nft
// prints every rejected rule with its source line and a ^^^ marker, which
// on a kernel without nftables sets (OpenWrt 19.07 vendor firmware) is a
// screenful that looks like a fault although kmvpn just uses iptables.
// Keeps the first "Error:" message and counts the rest.
func probeSummary(err error) string {
	var errs []string
	for _, l := range strings.Split(err.Error(), "\n") {
		if i := strings.Index(l, "Error: "); i >= 0 {
			errs = append(errs, strings.TrimSpace(l[i+len("Error: "):]))
		}
	}
	if len(errs) == 0 {
		first, _, _ := strings.Cut(err.Error(), "\n")
		return first
	}
	if len(errs) == 1 {
		return errs[0]
	}
	return fmt.Sprintf("%s; %d more errors", errs[0], len(errs)-1)
}

// otherFirewall is the backend not chosen: its leftovers (an older kmvpn,
// a crashed run, a changed fw_backend) are removed after the chosen one is
// armed. Nil when its tools are not installed.
func otherFirewall(fw firewall) firewall {
	if fw.name() == fwNft {
		if _, err := lookPath("iptables-save"); err != nil {
			return nil
		}
		return newIptFirewall()
	}
	if _, err := lookPath("nft"); err != nil {
		return nil
	}
	return &nftFirewall{}
}

// fwHolder wraps the chosen backend: atomic.Value panics when the
// concrete type stored changes (nft, then iptables), the holder's does not.
type fwHolder struct{ fw firewall }

// firewall is the backend in use; nftables until takeOver has chosen.
func (c *Client) firewall() firewall {
	if h := c.fw.Load(); h != nil {
		return h.(*fwHolder).fw
	}
	return &nftFirewall{}
}

// chooseFirewall picks the backend for this run and records it for
// "kmvpn fw-restore" (the fw3 include).
func (c *Client) chooseFirewall() {
	fw, why := chooseFirewall(c.cfg.FWBackend)
	c.fw.Store(&fwHolder{fw})
	log.Printf("firewall: %s (%s)", fw.name(), why)
	_ = os.MkdirAll(c.cfg.StateDir, 0o755)
	_ = os.WriteFile(c.fwBackendFile(), []byte(fw.name()+"\n"), 0o644)
	c.status.update(func(s *Status) { s.FWBackend = fw.name() })
}

func (c *Client) fwBackendFile() string { return filepath.Join(c.cfg.StateDir, "fw-backend") }

// removeOtherFirewall removes the other backend's rules once the chosen one
// is in place (guard: only if it is): both at once only block more, never
// less. With the chosen guard not in place yet the other guard is left
// blocking on purpose, but that is not "removed": it returns an error so
// otherErr stays red and fwWatch retries once the chosen guard loads,
// instead of a stale kill switch blocking a pause with no red text.
func (c *Client) removeOtherFirewall(guard bool) error {
	o := otherFirewall(c.firewall())
	if o == nil {
		return nil
	}
	var errs []error
	if guard {
		if err := o.guardRemove(); err != nil {
			errs = append(errs, fmt.Errorf("%s guard not removed: %w", o.name(), err))
		}
	} else {
		errs = append(errs, fmt.Errorf("%s guard not removed yet: the chosen guard is not in place", o.name()))
	}
	if err := o.ntpRemove(); err != nil {
		errs = append(errs, fmt.Errorf("%s NTP bypass not removed: %w", o.name(), err))
	}
	return errors.Join(errs...)
}

// retryOtherFirewall retries the other backend's leftover removal when
// otherErr says it is still outstanding, and clears the red text only
// when it really succeeds. While the chosen guard is not in place the
// leftover stays on purpose and otherErr stays red, so there is
// nothing to retry yet (takeOver already removed the other NTP
// bypass once); fwWatch retries once the guard loads. The caller
// holds the guard flock, not guardMu (the removal runs firewall
// commands). Called by fwWatch and whenever the chosen guard has
// just loaded (retryGuard, arm, switchMode), so a leftover left
// waiting for the guard does not outlive it.
func (c *Client) retryOtherFirewall() {
	c.guardMu.Lock()
	retry := c.otherErr != ""
	guardOK := c.guardErr == "" && c.guardPending == nil && c.ensureErr == ""
	c.guardMu.Unlock()
	if !retry || !guardOK {
		return
	}
	err := c.removeOtherFirewall(guardOK)
	c.guardMu.Lock()
	defer c.guardMu.Unlock()
	old := c.otherErr
	if err != nil {
		c.otherErr = "other firewall backend leftovers not removed: " + err.Error()
	} else {
		c.otherErr = ""
	}
	if c.otherErr != old {
		log.Printf("other firewall backend leftovers: %v", err)
	}
	c.publishGuardErrorLocked()
	c.maybeReleaseHoldLocked()
}

// ---- nftables ---------------------------------------------------------------

// nftFirewall remembers what it loaded, so fwWatch can put it back when
// something else removes it (the iptables backend does the same with its
// plan). Only a load that succeeded is remembered: a failed one leaves the
// previous guard in place, and ensure keeps that one.
type nftFirewall struct {
	mu    sync.Mutex
	guard *guardOptions // nil: no guard loaded by this kmvpn
	ntp   *[2]string    // WAN and tunnel device of the NTP bypass
	loose bool          // nft list shows the rules without the comments: check tables only
}

func (*nftFirewall) name() string { return fwNft }

func (f *nftFirewall) guardApply(o guardOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.guardApplyLocked(o)
}

func (f *nftFirewall) guardApplyLocked(o guardOptions) error {
	if !o.any() {
		return f.guardRemoveLocked()
	}
	if err := nft(guardRuleset(o)); err != nil {
		return err
	}
	f.guard = &o
	return nil
}

func (f *nftFirewall) guardRemove() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.guardRemoveLocked()
}

func (f *nftFirewall) guardRemoveLocked() error {
	// f.guard stays until the tables are really gone: ensure must not
	// resurrect a guard that was removed on purpose, but a removal that
	// failed is reported, not believed
	if err := nft(fmt.Sprintf("table ip %[1]s\ndelete table ip %[1]s\ntable ip6 %[2]s\ndelete table ip6 %[2]s\n", guardNftTable, guard6NftTable)); err != nil {
		return err
	}
	f.guard = nil
	return nil
}

func (f *nftFirewall) ntpApply(wanDev, tunDev string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ntpApplyLocked(wanDev, tunDev)
}

func (f *nftFirewall) ntpApplyLocked(wanDev, tunDev string) error {
	if err := nft(ntpRuleset(wanDev, tunDev)); err != nil {
		return err
	}
	f.ntp = &[2]string{wanDev, tunDev}
	return nil
}

func (f *nftFirewall) ntpRemove() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := nft(fmt.Sprintf("table ip %[1]s\ndelete table ip %[1]s\n", ntpNftTable)); err != nil {
		return err
	}
	f.ntp = nil
	return nil
}

// ensure reloads the guard / NTP tables when they are gone or no longer
// hold what kmvpn loaded (fw4 reload, a manual "nft delete table", the old
// kmvpn of a restart removing the new one's tables).
func (f *nftFirewall) ensure() (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fixed := false
	if g := f.guard; g != nil && !f.guardPresent(*g) {
		if err := f.guardApplyLocked(*g); err != nil {
			return true, err
		}
		fixed = true
		if !f.loose && !f.guardPresent(*g) {
			// loaded, but this nft prints the rules without the comments
			// kmvpn checks: without this, every check would reload
			f.loose = true
			log.Printf("nft: nft list shows kmvpn's rules without comments; checking tables only")
		}
	}
	if n := f.ntp; n != nil {
		if out, err := nftListTable("ip", ntpNftTable); err != nil || !strings.Contains(out, "masquerade") {
			if err := f.ntpApplyLocked(n[0], n[1]); err != nil {
				return true, err
			}
			fixed = true
		}
	}
	return fixed, nil
}

// guardPresent checks the tables and the rules that matter, by the
// comments guardRuleset writes (tables only once loose).
func (f *nftFirewall) guardPresent(o guardOptions) bool {
	if o.KillSwitch || o.DNSRedirect {
		out, err := nftListTable("ip", guardNftTable)
		if err != nil {
			return false
		}
		if o.KillSwitch && !f.loose && !strings.Contains(out, `comment "kill switch"`) {
			return false
		}
		if o.DNSRedirect && !f.loose && !strings.Contains(out, `comment "dns redirect"`) {
			return false
		}
	}
	if o.BlockIPv6 {
		out, err := nftListTable("ip6", guard6NftTable)
		if err != nil || (!f.loose && !strings.Contains(out, `comment "ipv6 block"`)) {
			return false
		}
	}
	return true
}

// nft loads an nftables script in one transaction.
func nft(script string) error { return nftRun(script) }

// nftListTable reads one table back ("nft list table ip kmvpn_guard").
func nftListTable(family, table string) (string, error) {
	out, err := nftExec("list", "table", family, table)
	return string(out), err
}

// nftExec runs the nft binary; a variable for the tests.
var nftExec = func(args ...string) ([]byte, error) {
	out, err := exec.Command("nft", args...).CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("nft: %v %s", err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

// nftRun runs nft on script with extra flags ("-c": check only).
//
// The script goes through a temporary file, not stdin: "nft -f -" opens
// /dev/stdin, which OpenWrt 19.07 does not have (nft 0.9.2 then fails with
// Could not open file /dev/stdin and no rule is loaded, DECISIONS D4g).
// /tmp is RAM on OpenWrt.
func nftRun(script string, flags ...string) error {
	f, err := os.CreateTemp("", "kmvpn-*.nft")
	if err != nil {
		return fmt.Errorf("nft: %v", err)
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(script)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("nft: %v", err)
	}
	args := append(append([]string{}, flags...), "-f", f.Name())
	_, err = nftExec(args...)
	return err
}

// ---- fw3 include ------------------------------------------------------------

// SignalFirewallRestore is "kmvpn fw-restore", run by the fw3 include
// (/usr/share/kmvpn/firewall.include) after fw3 has rebuilt the firewall:
// it asks the running kmvpn (SIGUSR1) to put its rules back at once, both
// backends (the 10 s fwWatch check is the backstop). Does nothing unless a
// kmvpn is running.
func SignalFirewallRestore(cfg *Config) error {
	c := &Client{cfg: cfg}
	b, err := os.ReadFile(c.ownerFile())
	if err != nil {
		return nil
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 1 {
		return nil
	}
	// a stale pid file must not signal another program (the default
	// action of SIGUSR1 is to terminate)
	if !procIsKmvpn(pid) {
		return nil
	}
	return syscall.Kill(pid, syscall.SIGUSR1)
}
