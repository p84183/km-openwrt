package client

import (
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/p84183/km-openwrt/internal/cnip"
)

// Kill switch and LAN DNS redirect ("guard").
//
// Kill switch: while kmvpn runs (connected, reconnecting or stopped by an
// account error), LAN traffic that should use the tunnel may not leave
// through any other interface. When the tunnel is down its routes are gone,
// so without this the traffic would silently go out the WAN.
//   - global mode: every LAN destination outside private ranges is blocked
//     unless it leaves through the tunnel;
//   - smart mode: only mainland China destinations (the cn set) are blocked;
//     other traffic goes direct on purpose, connected or not.
//
// The router's own traffic (API login, NTP, the tunnel itself) is never
// touched: only the forward hook is filtered.
//
// The table is static for the whole run (the tunnel device name is fixed),
// so reconnecting does not touch the firewall at all.
//
// DNS redirect: LAN DNS queries (port 53) to servers outside the LAN are
// redirected to the router's own dnsmasq, so devices with a hardcoded DNS
// (8.8.8.8 etc.) still follow the VPN / split DNS.
//
// The rules must load with nft 0.9.2 (OpenWrt 19.07): no "th dport" (newer),
// one rule each for udp and tcp instead (DECISIONS D4g).
//
// IPv6 block (global mode): the tunnel is IPv4 only, so LAN IPv6 to the
// internet would bypass it whether the VPN is up or not. An ip6 table
// rejects it (reset / unreachable, so devices fall back to IPv4 at once),
// and the DNS forwarder stops returning AAAA records.
const (
	guardNftTable  = "kmvpn_guard"
	guard6NftTable = "kmvpn_guard6"
)

// local IPv6 destinations (ULA, link-local, multicast), never blocked
const lanNets6 = "::/128, ::1/128, fc00::/7, fe80::/10, ff00::/8"

// private / local destinations, never blocked or redirected
const lanNets = ntpKeepLocal

type guardOptions struct {
	LAN         []string     // LAN devices (firewall zone "lan")
	Tun         string       // tunnel device
	KillSwitch  bool         //
	NTPDirect   bool         // NTP goes direct (see ntp.go): keep it allowed
	CN          []*net.IPNet // smart mode: only these are blocked; nil = everything
	DNSRedirect bool
	BlockIPv6   bool // global mode: LAN IPv6 may not leave (the tunnel is IPv4 only)
}

func (o guardOptions) any() bool { return o.KillSwitch || o.DNSRedirect || o.BlockIPv6 }

func nftList(items []string) string {
	q := make([]string, len(items))
	for i, s := range items {
		q[i] = fmt.Sprintf("%q", s)
	}
	return "{ " + strings.Join(q, ", ") + " }"
}

func guardRuleset(o guardOptions) string {
	var b strings.Builder
	lan := nftList(o.LAN)
	// always replace both tables, so a feature turned off is removed
	fmt.Fprintf(&b, "table ip %[1]s\ndelete table ip %[1]s\n", guardNftTable)
	if o.KillSwitch || o.DNSRedirect {
		fmt.Fprintf(&b, "table ip %s {\n", guardNftTable)
		guardRules4(&b, o, lan)
		b.WriteString("}\n")
	}

	fmt.Fprintf(&b, "table ip6 %[1]s\ndelete table ip6 %[1]s\n", guard6NftTable)
	if o.BlockIPv6 {
		fmt.Fprintf(&b, `table ip6 %s {
	chain forward {
		type filter hook forward priority filter - 1; policy accept;
		iifname != %s return
		ct direction reply return
		ip6 daddr { %s } return
		meta l4proto tcp counter reject with tcp reset comment "ipv6 block"
		counter reject with icmpv6 type admin-prohibited comment "ipv6 block"
	}
}
`, guard6NftTable, lan, lanNets6)
	}
	return b.String()
}

// guardRules4 writes the kill switch / DNS redirect part of the ip table.
func guardRules4(b *strings.Builder, o guardOptions, lan string) {
	if o.KillSwitch {
		if o.CN != nil {
			b.WriteString("\tset cn {\n\t\ttype ipv4_addr; flags interval; auto-merge;\n")
			if len(o.CN) > 0 {
				b.WriteString("\t\telements = {")
				for i, n := range o.CN {
					if i%8 == 0 {
						b.WriteString("\n\t\t\t")
					} else {
						b.WriteString(" ")
					}
					b.WriteString(n.String())
					if i < len(o.CN)-1 {
						b.WriteString(",")
					}
				}
				b.WriteString("\n\t\t}\n")
			}
			b.WriteString("\t}\n")
		}
		fmt.Fprintf(b, `	chain forward {
		type filter hook forward priority filter - 1; policy accept;
		iifname != %s return
		oifname %q return
		ct direction reply return
		ip daddr { %s } return
`, lan, o.Tun, lanNets)
		if o.NTPDirect {
			b.WriteString("\t\tudp dport 123 return\n")
		}
		if o.CN != nil {
			b.WriteString("\t\tip daddr != @cn return\n")
		}
		b.WriteString(`		meta l4proto tcp counter reject with tcp reset comment "kill switch"
		counter reject with icmp type admin-prohibited comment "kill switch"
	}
`)
	}

	if o.DNSRedirect {
		fmt.Fprintf(b, `	chain dstnat {
		type nat hook prerouting priority dstnat - 1; policy accept;
		iifname %[1]s ip daddr != { %[2]s } udp dport 53 counter redirect to :53 comment "dns redirect"
		iifname %[1]s ip daddr != { %[2]s } tcp dport 53 counter redirect to :53 comment "dns redirect"
	}
`, lan, lanNets)
	}
}

func (c *Client) guardOptions() guardOptions {
	o := guardOptions{
		LAN:         c.cfg.LANDevices,
		Tun:         c.cfg.Device,
		KillSwitch:  c.cfg.KillSwitchOn(),
		NTPDirect:   c.cfg.NTPBypass(),
		DNSRedirect: c.cfg.DNSRedirect,
		BlockIPv6:   c.cfg.BlockIPv6Effective(),
	}
	if c.cfg.Mode == "smart" && c.cn != nil {
		o.CN = c.cn.Nets
	}
	return o
}

// GuardRuleset returns the nftables script kmvpn would install for cfg,
// or "" when neither feature is enabled.
func GuardRuleset(cfg *Config) (string, error) {
	o, err := cfgGuardOptions(cfg)
	if err != nil || !o.any() {
		return "", err
	}
	return guardRuleset(o), nil
}

func cfgGuardOptions(cfg *Config) (guardOptions, error) {
	c := &Client{cfg: cfg}
	if cfg.Mode == "smart" {
		cn, _, err := cfg.CNList()
		if err != nil {
			return guardOptions{}, err
		}
		c.cn = cn
	}
	return c.guardOptions(), nil
}

// Rules is "kmvpn rules": the guard rules of the backend kmvpn would choose
// (nftables script, or iptables commands), with a comment line saying which.
func Rules(cfg *Config) (string, error) {
	fw, why := chooseFirewall(cfg.FWBackend)
	o, err := cfgGuardOptions(cfg)
	if err != nil {
		return "", err
	}
	head := fmt.Sprintf("# firewall backend: %s (%s)\n", fw.name(), why)
	if !o.any() {
		return head, nil
	}
	if fw.name() == fwIptables {
		return head + iptRulesText(iptGuardPlan(o)), nil
	}
	return head + guardRuleset(o), nil
}

// ApplyGuard is "kmvpn guard up|down", for tests on a router or in a
// network namespace: installs (or removes) the guard rules of cfg with the
// backend kmvpn would choose, without starting the VPN. With ntpWan set it
// also loads the NTP bypass rules for that WAN device (not its policy
// route, which the test sets up itself).
func ApplyGuard(cfg *Config, up bool, ntpWan string) error {
	c := &Client{cfg: cfg, pid: os.Getpid()}
	unlock, err := c.lockGuard()
	if err != nil {
		return err // without the lock this could fight a running kmvpn
	}
	defer unlock()
	if pid, alive := c.ownerAlive(); alive {
		return fmt.Errorf("kmvpn is running (pid %d); guard up/down would fight it", pid)
	}
	fw, why := chooseFirewall(cfg.FWBackend)
	log.Printf("firewall: %s (%s)", fw.name(), why)
	c.fw.Store(&fwHolder{fw})
	if !up {
		return errors.Join(fw.guardRemove(), fw.ntpRemove())
	}
	o, err := cfgGuardOptions(cfg)
	if err != nil {
		return err
	}
	if err := c.guardUp(o); err != nil {
		return err
	}
	if ntpWan != "" {
		return fw.ntpApply(ntpWan, cfg.Device)
	}
	return nil
}

// updateGuardCN puts a new mainland list into the smart mode kill switch
// (nft -f replaces the whole table in one transaction, iptables swaps the
// ipset: no gap).
func (c *Client) updateGuardCN(l *cnip.List) {
	unlock, _ := c.lockGuard()
	defer unlock()
	if !c.isOwner() || c.stopped.Load() {
		return
	}
	c.guardMu.Lock()
	defer c.guardMu.Unlock()
	if c.stopped.Load() {
		return // shutting down: the guard is being removed, not updated
	}
	if c.cfg.Mode != "smart" {
		return
	}
	if c.guardPending != nil {
		c.guardPending.CN = l.Nets
		c.retryGuardLocked()
		return
	}
	if !c.guard.KillSwitch {
		c.guard.CN = l.Nets // used when the kill switch is armed again
		return
	}
	g := c.guard
	g.CN = l.Nets
	if err := c.guardUp(g); err != nil {
		// the old list stays in use (c.guard keeps it); retryGuard tries again
		log.Printf("kill switch: mainland list not updated: %v", err)
		c.setPending(g, "mainland list update not loaded, the previous list is still in use: "+err.Error())
		return
	}
	c.guard = g
}

// setPending records a guard that failed to load, for retryGuard, and
// shows why on the LuCI page. The caller holds guardMu.
func (c *Client) setPending(g guardOptions, why string) {
	c.guardPending, c.guardErr = &g, why
	c.publishGuardErrorLocked()
}

// retryGuard loads a guard whose load failed (guardPending), every minute
// (fwWatch): a short failure, like a busy firewall lock, would otherwise
// last until the next login, or with only the DNS redirect / IPv6 block
// on, until kmvpn restarts.
func (c *Client) retryGuard() {
	unlock, _ := c.lockGuard()
	defer unlock()
	if !c.isOwner() || c.stopped.Load() {
		return
	}
	c.guardMu.Lock()
	c.retryGuardLocked()
	c.reconcilePinLocked()
	c.guardMu.Unlock()
	c.retryOtherFirewall() // the guard may have just loaded: leftovers can go now
}

func (c *Client) retryGuardLocked() {
	p := c.guardPending
	if p == nil {
		return
	}
	g := *p
	if err := c.guardUp(g); err != nil {
		return // already logged and shown when it first failed
	}
	c.guard, c.guardErr, c.guardPending = g, "", nil
	log.Printf("guard loaded on a later try")
	text := c.guardErrorTextLocked()
	if c.status.update(func(s *Status) {
		s.KillSwitch, s.DNSRedirect, s.BlockIPv6, s.GuardError = g.KillSwitch, g.DNSRedirect, g.BlockIPv6, text
	}) {
		c.guardErrShown = text
	}
	c.flushAccel("guard loaded")
	c.maybeReleaseHoldLocked()
}

// guardUp installs the kill switch / DNS redirect / IPv6 block.
func (c *Client) guardUp(o guardOptions) error {
	fw := c.firewall()
	if !o.any() {
		return fw.guardRemove()
	}
	if err := fw.guardApply(o); err != nil {
		return err
	}
	var what []string
	if o.KillSwitch {
		scope := "all LAN traffic"
		if o.CN != nil {
			scope = fmt.Sprintf("LAN traffic to %d mainland China networks", len(o.CN))
		}
		what = append(what, "kill switch on ("+scope+" may only leave through "+o.Tun+")")
	}
	if o.DNSRedirect {
		what = append(what, "LAN DNS redirected to the router")
	}
	if o.BlockIPv6 {
		what = append(what, "LAN IPv6 to the internet blocked")
	}
	log.Printf("guard (%s): %s, lan=%s", fw.name(), strings.Join(what, "; "), strings.Join(o.LAN, ","))
	return nil
}

// Cleanup removes everything a (crashed) kmvpn may have left behind:
// firewall rules of both backends, policy rules, the dnsmasq redirection
// and a hardware acceleration stop (accel.go). While a kmvpn is running it
// removes nothing: on a restart the old service's cleanup can run after the
// new kmvpn has armed its guard, and must not take that down. Every
// removal is tried, every failure is returned and left red in the stopped
// status; a cleanup that succeeds clears the red text a failed stop left.
func Cleanup(cfg *Config) error {
	c := &Client{cfg: cfg, pid: os.Getpid(), status: newStatusWriter(cfg.StateDir), dnsWait: dnsRestartWait}
	unlock, err := c.lockGuard()
	if err != nil {
		// without the lock, removing could take a new owner's guard;
		// with no kmvpn running, the failure still goes red in the
		// stopped status instead of leaving the old status standing
		err = fmt.Errorf("cleanup: %w", err)
		// rechecked by the status writer right before the rename:
		// a kmvpn that starts meanwhile owns the status, not cleanup
		c.status.allow = func() bool { _, alive := c.ownerAlive(); return !alive }
		c.status.update(func(s *Status) { s.State, s.GuardError = StateStopped, err.Error() })
		return err
	}
	defer unlock()
	if pid, alive := c.ownerAlive(); alive {
		log.Printf("cleanup: kmvpn is running (pid %d), leaving its guard and DNS alone", pid)
		return nil
	}
	var fws []firewall
	if _, err := lookPath("nft"); err == nil {
		fws = append(fws, &nftFirewall{})
	}
	if _, err := lookPath("iptables-save"); err == nil {
		fws = append(fws, newIptFirewall())
	}
	var errs []error
	var ntpErr error
	for _, fw := range fws {
		if err := fw.ntpRemove(); err != nil {
			ntpErr = errors.Join(ntpErr, fmt.Errorf("%s NTP bypass not removed: %w", fw.name(), err))
		}
	}
	ntpRouteDown()
	if cfg.shuttingDown() {
		// guard and DNS stay until the very end; an NTP removal
		// failure still goes red in the stopped status (LuCI does
		// not show ntp_error while stopped, so it rides GuardError)
		if ntpErr != nil {
			c.status.update(func(s *Status) {
				s.State, s.GuardError = StateStopped, ntpErr.Error()
				s.DNSError, s.NTPError, s.AccelError = "", "", ""
			})
		}
		return ntpErr
	}
	errs = append(errs, ntpErr)
	dnsErr := c.restoreDNS()
	if dnsErr != nil {
		errs = append(errs, fmt.Errorf("dnsmasq not restored: %w", dnsErr))
	}
	var guardErr error
	for _, fw := range fws {
		if err := fw.guardRemove(); err != nil {
			guardErr = errors.Join(guardErr, fmt.Errorf("%s guard not removed: %w", fw.name(), err))
		}
	}
	errs = append(errs, guardErr)
	var accelErr error
	if err := restoreAccel(cfg); err != nil {
		accelErr = fmt.Errorf("hardware acceleration not restored: %w", err)
		errs = append(errs, accelErr)
	}
	_ = os.Remove(c.fwBackendFile())
	err = errors.Join(errs...)
	// each failure shown once: dns in DNSError (shown while stopped),
	// guard/NTP/accel in GuardError (ntp_error/accel_error are not)
	guardText := ""
	if e := errors.Join(guardErr, ntpErr, accelErr); e != nil {
		guardText = e.Error()
	}
	c.status.update(func(s *Status) {
		s.State, s.KillSwitchPaused = StateStopped, false
		if guardErr == nil {
			s.KillSwitch, s.DNSRedirect, s.BlockIPv6 = false, false, false
		}
		s.GuardError, s.DNSError, s.NTPError, s.AccelError = guardText, "", "", ""
		if dnsErr != nil {
			s.DNSError = dnsErr.Error()
		}
	})
	if err != nil {
		return fmt.Errorf("cleanup: %w", err)
	}
	return nil
}

// restoreDNS is cleanup's dnsmasq restore: unpin, and when dnsmasq does
// not answer afterwards (a restart killed in the middle, a dead
// dnsmasq), restart it once more instead of leaving LAN DNS dead.
func (c *Client) restoreDNS() error {
	if err := c.setDNS("", false); err != nil {
		return err
	}
	if c.cfg.Hook == "" || waitDNS(c.dnsWait) {
		return nil
	}
	if err := c.setDNS("", true); err != nil {
		return err
	}
	if !waitDNS(c.dnsWait) {
		return errors.New("dnsmasq does not answer after being restored to the normal upstream")
	}
	return nil
}

// shuttingDown: the router is rebooting or powering off (the init script
// leaves this file, in RAM). The kill switch then stays until the very end:
// the LAN keeps working for a few seconds after kmvpn has stopped.
func (c *Config) shuttingDown() bool {
	_, err := os.Stat(c.shutdownMarker())
	return err == nil
}

// On "/etc/init.d/kmvpn restart" the new kmvpn can start before the old one
// has finished exiting; the old one must then not remove the new one's
// firewall tables and DNS redirection. The last kmvpn started owns them,
// and every claim / arm / remove runs in one flock critical section
// (lockGuard), so the owner check and the change it guards cannot be split
// by the other process.
func (c *Client) ownerFile() string { return filepath.Join(c.cfg.StateDir, "owner.pid") }

func (c *Client) lockFile() string { return filepath.Join(c.cfg.StateDir, "guard.lock") }

// lockGuard takes the cross-process guard flock and returns the unlock
// function. Lock order everywhere: cnMu, then this flock, then guardMu.
// A section can hold it for a hook run (30 s) plus the dnsmasq wait
// (10 s) plus firewall commands; DECISIONS D4i has the bound and why
// term_timeout is what it is. If the lock cannot be taken, the error is
// recorded for the red text (lockErr) and returned: the daemon arms the
// guard anyway (blocking without the lock beats not blocking, and the
// owner rechecks still apply), cleanup and guard up/down refuse.
func (c *Client) lockGuard() (func(), error) {
	_ = os.MkdirAll(c.cfg.StateDir, 0o755)
	f, err := os.OpenFile(c.lockFile(), os.O_CREATE|os.O_RDWR, 0o644)
	if err == nil {
		err = flockFile(f)
	}
	if err != nil {
		if f != nil {
			_ = f.Close()
		}
		err = fmt.Errorf("guard lock not taken, a restart overlap can fight over the guard: %w", err)
		if errText(&c.lockErr) != err.Error() {
			log.Printf("%v (continuing without it)", err)
		}
		c.lockErr.Store(err.Error())
		return func() {}, err
	}
	c.lockErr.Store("")
	return func() {
		unflockFile(f)
		_ = f.Close()
	}, nil
}

// claimOwner records this kmvpn as the guard's owner. A failure is
// recorded for the red text (claimErr) and returned, and tookOver stays
// false: this kmvpn must not pretend the takeover succeeded while the
// old owner (or cleanup) still believes the guard is theirs. fwWatch
// retries the claim; the shutdown marker is held until it succeeds.
func (c *Client) claimOwner() error {
	_ = os.MkdirAll(c.cfg.StateDir, 0o755)
	tmp := c.ownerFile() + ".tmp." + strconv.Itoa(c.pid)
	err := os.WriteFile(tmp, []byte(strconv.Itoa(c.pid)), 0o644)
	if err == nil {
		err = os.Rename(tmp, c.ownerFile())
	}
	if err != nil {
		_ = os.Remove(tmp)
		err = fmt.Errorf("owner claim not written, the previous kmvpn or cleanup may remove this guard: %w", err)
		if errText(&c.claimErr) != err.Error() {
			log.Printf("%v", err)
		}
		c.claimErr.Store(err.Error())
		return err
	}
	c.claimErr.Store("")
	c.tookOver.Store(true)
	return nil
}

// takeOver makes this kmvpn the owner of the firewall tables and DNS
// redirection and arms them, in one flock section with the claim. The
// shutdown marker (kmvpn-upgrade / reboot hold, DECISIONS D6) is removed
// only once the guard is really loaded and dnsmasq is pinned to the
// forwarder (maybeReleaseHoldLocked): until then the old kmvpn, cleanup
// and the init script keep the LAN blocked.
func (c *Client) takeOver() {
	c.cnMu.Lock()
	g := c.guardOptions()
	c.cnMu.Unlock()
	unlock, _ := c.lockGuard()
	defer unlock()
	if b, err := os.ReadFile(c.ownerFile()); err == nil {
		pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		c.prevOwner.Store(int64(pid))
	}
	_ = c.claimOwner() // a failure is red (claimErr) and retried by fwWatch
	c.chooseFirewall()
	c.guardMu.Lock()
	c.guard = g
	c.wantKS = c.cfg.KillSwitchOn()
	c.guardMu.Unlock()
	c.armLocked()
	// the other backend's rules go only once this one's are in place: if
	// they failed, whatever an older kmvpn left keeps blocking
	c.guardMu.Lock()
	guardOK := c.guardErr == "" && c.guardPending == nil
	c.guardMu.Unlock()
	if err := c.removeOtherFirewall(guardOK); err != nil {
		// leftovers of the other backend keep blocking (fail-closed)
		// but may be a stale kill switch the config no longer wants:
		// red, and fwWatch retries the removal
		log.Printf("%v", err)
		c.guardMu.Lock()
		c.otherErr = "other firewall backend leftovers not removed: " + err.Error()
		c.publishGuardErrorLocked()
		c.guardMu.Unlock()
	}
	if !c.cfg.NTPBypass() {
		if err := ntpBypassDown(c.firewall()); err != nil { // turned off since the last run
			log.Printf("ntp bypass not removed: %v", err)
			c.status.update(func(s *Status) { s.NTPError = err.Error() })
		}
	}
	c.setAccel()
}

// maybeReleaseHoldLocked removes the shutdown marker once this kmvpn
// really holds the block: guard loaded (not pending, no error), startup
// finished, and dnsmasq pinned when the kill switch needs the forwarder.
// The caller holds the guard flock and guardMu.
func (c *Client) maybeReleaseHoldLocked() {
	if !c.isOwner() || c.configErr != nil || !c.guardSet || c.guardPending != nil ||
		c.guardErr != "" || c.ensureErr != "" || c.otherErr != "" || c.initErr != "" ||
		errText(&c.lockErr) != "" || errText(&c.claimErr) != "" {
		return
	}
	c.dnsMu.Lock()
	known, dnsErr := c.dnsKnown, c.dnsErr
	c.dnsMu.Unlock()
	if !known || dnsErr != "" {
		return // dnsmasq not confirmed where it should point, or not
		// answering there (a stale pin to a dead forwarder, or a dead
		// dnsmasq, is not a completed takeover)
	}
	if c.wantKS && !c.guard.KillSwitch {
		return
	}
	if c.wantKS && c.dnsForwarderWanted() && !c.dnsPinned.Load() {
		return
	}
	if (c.cfg.Mode == "smart" || c.cfg.DNSMode() == "split") && !c.cnReady.Load() {
		return // still the provisional all-blocking guard
	}
	if err := os.Remove(c.cfg.shutdownMarker()); err == nil {
		log.Printf("took over the kill switch from the previous kmvpn")
	}
}

func (c *Config) shutdownMarker() string { return filepath.Join(c.StateDir, "shutdown") }

func (c *Client) isOwner() bool {
	b, err := os.ReadFile(c.ownerFile())
	if err != nil {
		return true // nobody claimed it
	}
	return strings.TrimSpace(string(b)) == strconv.Itoa(c.pid)
}

// ownerAlive reports the pid in the owner file when it is a running kmvpn
// other than this process. A stale file (crashed daemon, reused pid) is
// not alive, so cleanup can remove its leftovers.
func (c *Client) ownerAlive() (int, bool) {
	b, err := os.ReadFile(c.ownerFile())
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 1 || pid == c.pid {
		return 0, false
	}
	return pid, procIsKmvpn(pid)
}

// procIsKmvpn checks /proc/<pid>/comm and that the command line is the
// daemon ("kmvpn run ...": argv[1] is "run", not just some later
// argument), so a stale pid file never makes cleanup skip (or
// fw-restore signal) an unrelated program, or a kmvpn subcommand
// (lines, cnip update) that reused the pid.
func procIsKmvpn(pid int) bool {
	comm, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	if err != nil || strings.TrimSpace(string(comm)) != "kmvpn" {
		return false
	}
	cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return false
	}
	args := strings.Split(strings.TrimRight(string(cmdline), "\x00"), "\x00")
	return len(args) >= 2 && args[1] == "run"
}
