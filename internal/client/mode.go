package client

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"strings"
	"time"

	"github.com/p84183/km-openwrt/internal/api"
	"github.com/p84183/km-openwrt/internal/cnip"
	"github.com/p84183/km-openwrt/internal/dnsproxy"
	"github.com/p84183/km-openwrt/internal/netcfg"
)

// pickLine returns the line kmvpn uses: the configured one, else the line of
// the configured server, else the first line.
func (c *Config) pickLine(lines []api.Line) *api.Line {
	if c.LineID != 0 {
		for i := range lines {
			if lines[i].LineID == c.LineID {
				return &lines[i]
			}
		}
		return nil
	}
	if c.ServerID != 0 {
		for i := range lines {
			for _, s := range lines[i].Servers {
				if s.LineServerID == c.ServerID {
					return &lines[i]
				}
			}
		}
	}
	if len(lines) == 0 {
		return nil
	}
	return &lines[0]
}

// modeFor is the app's rule (BaseFragment.startVpnConnectService): smart
// mode only splits on a mainland line, on any other line everything goes
// through the VPN. An unknown line keeps the chosen mode.
func modeFor(mode string, l *api.Line) string {
	if mode == "smart" && l != nil && !strings.EqualFold(l.LineImage, "CN") {
		return "global"
	}
	return mode
}

// resolveMode sets Mode to the one that takes effect on the chosen line.
func (c *Config) resolveMode() {
	c.ChosenMode = c.Mode
	if c.Mode != "smart" {
		return
	}
	lines, err := SavedLines(c)
	if err != nil {
		return // no list at all: keep the setting (no log here: "kmvpn rules" prints to stdout)
	}
	c.Mode = modeFor(c.Mode, c.pickLine(lines))
}

// modeOn returns the mode for a line of the list just fetched. A line that
// is not on the list (any more) changes nothing.
func (c *Config) modeOn(l *api.Line) string {
	if l == nil || c.ChosenMode == "" {
		return c.Mode
	}
	return modeFor(c.ChosenMode, l)
}

// loadCN loads the mainland list if the mode needs it. Caller holds cnMu.
func (c *Client) loadCN() error {
	if c.cn != nil || (c.cfg.Mode != "smart" && c.cfg.DNSMode() != "split") {
		return nil
	}
	cn, file, err := c.cfg.CNList()
	if err != nil {
		return err
	}
	log.Printf("mainland list %s: %d networks, date %s", file, len(cn.Nets), orDash(cn.Date))
	c.cn = cn
	c.cnReady.Store(true)
	return nil
}

// dnsForwarderWanted: the current mode needs the local forwarder (split
// DNS, or "vpn" DNS with the kill switch / IPv6 block, so dnsmasq can stay
// pinned to it while the tunnel reconnects).
func (c *Client) dnsForwarderWanted() bool {
	dm := c.cfg.DNSMode()
	return dm == "split" || (dm == "vpn" && (c.cfg.KillSwitchOn() || c.cfg.BlockIPv6Effective()))
}

// setupDNS starts the DNS forwarder the current mode needs, or changes the
// running one in place: dnsmasq may be pinned to it, and closing it first
// could end with the LAN's DNS back at the ISP. Caller holds cnMu.
//
// A forwarder that is no longer needed is only let go: the caller closes it
// once dnsmasq has stopped asking it.
func (c *Client) setupDNS() error {
	blockV6 := c.cfg.BlockIPv6Effective()
	dm := c.cfg.DNSMode()
	if !c.dnsForwarderWanted() {
		c.dns.Store(nil) // never with the kill switch on, so dnsmasq is not pinned to it
		return nil
	}
	if p := c.dns.Load(); p != nil {
		p.Configure(c.cn, dm == "vpn", blockV6)
		return nil
	}
	p := &dnsproxy.Proxy{Listen: c.cfg.DNSListen, Foreign: net.JoinHostPort(c.cfg.ForeignDNS, "53"), CN: c.cn, VPNOnly: dm == "vpn", NoAAAA: blockV6}
	if err := p.Start(); err != nil {
		return fmt.Errorf("dns forwarder: %w", err)
	}
	c.dns.Store(p)
	return nil
}

// modeNets are the networks a mode sends into the tunnel.
func modeNets(mode string, cn *cnip.List, serverIP net.IP) []*net.IPNet {
	if mode != "smart" {
		_, a, _ := net.ParseCIDR("0.0.0.0/1")
		_, b, _ := net.ParseCIDR("128.0.0.0/1")
		return []*net.IPNet{a, b}
	}
	out := make([]*net.IPNet, 0, len(cn.Nets))
	for _, n := range cn.Nets {
		if !n.Contains(serverIP) { // keep the tunnel itself on the WAN
			out = append(out, n)
		}
	}
	return out
}

// checkLine remembers the line from the fresh list and changes the mode when
// its country is not the one the mode was chosen for.
func (c *Client) checkLine(l *api.Line) error {
	c.cnMu.Lock()
	defer c.cnMu.Unlock()
	if c.stopped.Load() {
		return fmt.Errorf("kmvpn 正在停止")
	}
	if l != nil {
		c.line = l
	}
	return c.switchMode(c.cfg.modeOn(l))
}

func (c *Client) chosenMode() string {
	c.cnMu.Lock()
	defer c.cnMu.Unlock()
	return c.cfg.ChosenMode
}

// setChosenMode: written under both locks, so holding either is enough to
// read it. The caller holds cnMu.
func (c *Client) setChosenMode(mode string) {
	c.guardMu.Lock()
	defer c.guardMu.Unlock()
	c.cfg.ChosenMode = mode
}

// ReloadMode applies the mode of a changed config without a restart (SIGHUP
// from the init script, which restarts kmvpn for any other change). A
// connected tunnel stays up.
func (c *Client) ReloadMode(ctx context.Context, path string) {
	cfg, err := LoadConfig(path)
	if err != nil {
		log.Printf("config not reloaded: %v", err)
		return
	}
	for try := 1; ctx.Err() == nil && !c.stopped.Load(); try++ {
		if err = c.chooseMode(cfg.ChosenMode, cfg.Mode); err == nil {
			return
		}
		log.Printf("mode not changed: %v", err)
		if try == 3 {
			c.status.update(func(s *Status) { s.Message = "切換模式失敗，仍使用原本的模式：" + err.Error() })
			return
		}
		sleep(ctx, 5*time.Second)
	}
}

// chooseMode: saved is the mode in effect according to the saved line list,
// used until a fresh one was seen.
func (c *Client) chooseMode(chosen, saved string) error {
	c.cnMu.Lock()
	defer c.cnMu.Unlock()
	if c.stopped.Load() {
		return fmt.Errorf("kmvpn 正在停止")
	}
	mode := saved
	if c.line != nil {
		mode = modeFor(chosen, c.line)
	}
	old := c.cfg.ChosenMode
	c.setChosenMode(chosen)
	if err := c.switchMode(mode); err != nil {
		c.setChosenMode(old)
		return err
	}
	c.status.update(func(s *Status) { s.ChosenMode = chosen })
	return nil
}

// switchMode changes the mode in effect, with the tunnel up or down. The
// caller holds cnMu. On an error the old mode stays.
//
// The order leaves no moment in which traffic that belongs in the tunnel in
// both modes can get out: routes of the new mode first, then the kill switch
// table (replaced in one transaction; a paused one stays paused), then DNS,
// and the old routes last.
func (c *Client) switchMode(mode string) error {
	if mode == c.cfg.Mode {
		return nil
	}
	unlock, _ := c.lockGuard()
	defer unlock()
	if !c.isOwner() || c.stopped.Load() {
		return errSuperseded
	}
	if err := c.switchModeLocked(mode); err != nil {
		return err
	}
	c.retryOtherFirewall() // the guard just loaded: leftovers can go now
	return nil
}

// switchModeLocked is switchMode with the guard flock held; it holds
// guardMu throughout, so retryOtherFirewall (which takes guardMu
// itself) runs in the wrapper once it returns.
func (c *Client) switchModeLocked(mode string) (err error) {
	c.guardMu.Lock()
	defer c.guardMu.Unlock()
	oldMode, oldCN, oldDNS := c.cfg.Mode, c.cn, c.dns.Load()
	c.cfg.Mode = mode
	defer func() {
		if err != nil {
			if oldDNS == nil {
				if p := c.dns.Load(); p != nil {
					p.Close()
					c.dns.Store(nil)
				}
			}
			c.cfg.Mode, c.cn = oldMode, oldCN
			c.cnReady.Store(oldCN != nil)
		}
	}()
	if err := c.loadCN(); err != nil {
		return err
	}
	if oldDNS == nil {
		// nobody asks it yet; without it dnsmasq would go to the ISP's DNS,
		// so find out before anything else changes
		if err := c.setupDNS(); err != nil {
			return err
		}
	}
	var add, del []*net.IPNet
	if c.up != nil {
		add, del = modeNets(mode, c.cn, c.up.serverIP), modeNets(oldMode, oldCN, c.up.serverIP)
		failed, err := changeRoutes(c.up.tun.Name, add, nil)
		if err != nil || failed > 0 {
			// with a route missing (a batch timeout aborts partway),
			// its traffic would leave through the WAN once the old
			// routes are gone: roll back what was added, old mode stays
			_, _ = changeRoutes(c.up.tun.Name, nil, add)
			if err != nil {
				return err
			}
			return fmt.Errorf("%d 條路由中有 %d 條加入失敗", len(add), failed)
		}
		log.Printf("%d routes added for %s mode", len(add), mode)
	}
	g := c.guardOptions()
	g.KillSwitch = c.guard.KillSwitch
	if c.guardPending != nil {
		// what is wanted, not what is loaded: a pause (account error) that
		// failed to lift the kill switch must not end up armed by this
		// switch, and a failed arm is done now
		g.KillSwitch = c.guardPending.KillSwitch
	}
	if err := c.guardUp(g); err != nil {
		if c.up != nil {
			_, _ = changeRoutes(c.up.tun.Name, nil, add)
		}
		return err
	}
	c.guard = g
	if c.guardPending != nil || c.guardErr != "" {
		// what failed to load before is replaced by this mode's guard
		// (a mainland-route failure, cnErr, is not: its retry is still
		// outstanding and its red text stays)
		c.guardPending, c.guardErr = nil, ""
		c.publishGuardErrorLocked()
	}
	c.flushAccel("mode switched")
	if mode != "smart" && c.cfg.DNSMode() != "split" {
		c.cn = nil // not needed; also stops the daily update
		c.cnReady.Store(false)
	}
	if oldDNS != nil {
		_ = c.setupDNS() // already running: cannot fail
	}
	if c.up == nil {
		// tunnel down: dnsWant is still recomputed for the new mode
		// and reconciled before the old forwarder is closed below,
		// or dnsmasq would keep pointing at a forwarder that no
		// longer runs (split -> vpn with the kill switch off), with
		// want/have agreeing and no red text. A failure here is red
		// and fwWatch retries it.
		want := ""
		if c.pinWanted() {
			want = c.dnsListenServer()
		}
		c.setDNSWant(want)
		c.reconcilePinLocked()
		_ = c.runHook("flush", nil) // answers cached for the old mode
	}
	if c.up != nil {
		c.up.pointDNSGuardLocked()
		_ = c.runHook("flush", nil) // answers cached for the old mode
		// what is left over still goes through the tunnel: slower, not a leak
		msg := ""
		failed, err := changeRoutes(c.up.tun.Name, nil, del)
		if err != nil || failed > 0 {
			failed, err = changeRoutes(c.up.tun.Name, nil, del)
		}
		if err != nil || failed > 0 {
			log.Printf("old routes not removed: %d of %d failed, err %v", failed, len(del), err)
			msg = "模式已切換，但舊路由沒有刪乾淨，部分流量仍會走 VPN；重新連線後會恢復正常"
		}
		c.status.update(func(s *Status) { s.Message = msg })
	}
	if oldDNS != nil && c.dns.Load() == nil {
		oldDNS.Close()
	}
	log.Printf("%s mode now (%s chosen)", mode, c.cfg.ChosenMode)
	c.status.update(func(s *Status) {
		s.Mode, s.KillSwitch, s.BlockIPv6, s.DNSRedirect = mode, g.KillSwitch, g.BlockIPv6, g.DNSRedirect
	})
	return nil
}

// changeRoutes adds and deletes routes through the tunnel and returns how
// many could not be changed. A variable for the tests.
var changeRoutes = func(dev string, add, del []*net.IPNet) (failed int, err error) {
	if _, err := extTimeout(time.Second); err != nil {
		return len(add) + len(del), err // shutdown budget gone: do not start
	}
	rb, err := netcfg.NewRouteBatch()
	if err != nil {
		return 0, err
	}
	defer rb.Close()
	limitBatch(rb)
	// a batch timeout aborts the whole batch (netcfg): the routes not
	// tried yet count as failed, the caller keeps them pending
	for i, n := range add {
		if err := rb.Add(netcfg.Route{Dst: n, Dev: dev}); err != nil {
			failed++
			if errors.Is(err, netcfg.ErrBatchTimeout) {
				return failed + len(add) - i - 1 + len(del), err
			}
		}
	}
	for i, n := range del {
		if err := rb.Del(netcfg.Route{Dst: n, Dev: dev}); err != nil {
			failed++
			if errors.Is(err, netcfg.ErrBatchTimeout) {
				return failed + len(del) - i - 1, err
			}
		}
	}
	return failed, nil
}
