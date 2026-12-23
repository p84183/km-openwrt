package client

import (
	"context"
	"fmt"
	"log"
	"net"
	"time"

	"github.com/p84183/km-openwrt/internal/cnip"
)

// Online update of the mainland China list, like the app: check shortly
// after start (the clock and the tunnel should be up by then), then daily.
const (
	cnFirstCheck = 2 * time.Minute
	cnInterval   = 24 * time.Hour
	cnRetry      = 6 * time.Hour
)

func (c *Client) cnUpdateLoop(ctx context.Context) {
	u := c.cfg.CNUpdater()
	wait := cnFirstCheck
	for {
		if sleep(ctx, wait); ctx.Err() != nil {
			return
		}
		c.cnMu.Lock()
		using := c.cn != nil
		c.cnMu.Unlock()
		if !using { // smart mode on a line where it does not apply
			wait = cnRetry
			continue
		}
		l, st, err := u.Update(ctx)
		switch {
		case err != nil:
			log.Printf("mainland list update failed: %v", err)
			wait = cnRetry
			continue
		case l != nil && ctx.Err() == nil:
			log.Printf("mainland list updated: %d networks, date %s", st.Count, st.Date)
			c.applyCN(l)
		}
		wait = cnInterval
	}
}

// ReloadCN re-reads the list from disk (SIGHUP, sent by `kmvpn cnip update`).
func (c *Client) ReloadCN() {
	if c.stopped.Load() {
		return
	}
	c.cnMu.Lock()
	using := c.cn != nil
	c.cnMu.Unlock()
	if !using {
		return
	}
	l, file, err := c.cfg.CNList()
	if err != nil {
		log.Printf("mainland list reload: %v", err)
		return
	}
	log.Printf("mainland list reloaded from %s: %d networks, date %s", file, len(l.Nets), orDash(l.Date))
	c.applyCN(l)
}

// cnRoutePending is a route change that failed partway: the routes
// still to add and (only once every add is in) to delete, bound to the
// tunnel it belongs to by the upState pointer. fwWatch retries it every
// minute (retryCNRoutes); a reconnect or a disconnect makes it obsolete,
// because bringUp installs the full list and the old tunnel's routes die
// with it.
type cnRoutePending struct {
	up       *upState
	add, del []*net.IPNet
}

// applyCN switches to a new list without reconnecting: the split DNS
// forwarder gets the new list, and the tunnel routes are changed by the
// difference, new routes first and old ones only after every new one is
// in, so traffic never falls back to the WAN in between. A failure keeps
// the old routes, shows red text and is retried (cnRoutePending).
func (c *Client) applyCN(l *cnip.List) {
	if c.stopped.Load() {
		return // shutdown already removed the guard; do not arm it again
	}
	c.cnMu.Lock()
	defer c.cnMu.Unlock()
	if c.stopped.Load() {
		return // shutting down: do not reinstall guard/DNS/routes
	}
	old := c.cn
	if old == nil {
		return // switched to global mode while downloading
	}
	c.cn = l
	c.cnReady.Store(true)
	if p := c.dns.Load(); p != nil {
		p.SetCN(l)
	}
	c.updateGuardCN(l)
	if c.up == nil {
		c.clearCNRoutePendingLocked() // bringUp installs the full list
		return
	}
	if c.cfg.Mode == "smart" {
		// existing direct connections to networks now on the list
		defer c.flushAccel("mainland list updated")
	} else if c.cnPending == nil {
		// global mode: the list only feeds split DNS (already updated
		// above); its routes are redundant under 0.0.0.0/1, and a
		// failure adding them would be a false red text for traffic
		// that is unaffected. With a pending change from smart mode
		// the diff below still merges it, so a stale route cannot
		// survive the switch back.
		return
	}
	add, del := diffNets(old.Nets, l.Nets)
	if p := c.cnPending; p != nil && p.up == c.up {
		// an earlier change is still outstanding: merge it, so a route
		// it failed to add is not forgotten just because it is in both
		// the current and the new list, and one it failed to delete
		// stays deleted unless the new list wants it back
		add, del = mergeNets(p.add, add, del), mergeNets(p.del, del, add)
	}
	// keep the tunnel itself on the WAN
	kept := add[:0]
	for _, n := range add {
		if !n.Contains(c.up.serverIP) {
			kept = append(kept, n)
		}
	}
	c.cnPending = nil
	c.applyCNRoutesLocked(kept, del)
}

// applyCNRoutesLocked adds, then deletes; on any failure the rest stays
// pending for retryCNRoutes and the red text says so. The caller holds
// cnMu and c.up is the tunnel the routes belong to.
func (c *Client) applyCNRoutesLocked(add, del []*net.IPNet) bool {
	if failed, err := changeRoutes(c.up.tun.Name, add, nil); err != nil || failed > 0 {
		// old routes stay: deleting them now would send their traffic
		// out the WAN (or into the kill switch) with nothing in place
		c.cnPending = &cnRoutePending{up: c.up, add: add, del: del}
		msg := fmt.Sprintf("大陸 IP 清單路由更新失敗（%d 條加入失敗），舊路由保留，將自動重試", max(failed, 1))
		log.Printf("mainland list: %s (err %v)", msg, err)
		c.setCNRouteErr(msg)
		return false
	}
	if failed, err := changeRoutes(c.up.tun.Name, nil, del); err != nil || failed > 0 {
		c.cnPending = &cnRoutePending{up: c.up, del: del}
		msg := fmt.Sprintf("大陸 IP 清單舊路由刪除失敗（%d 條），部分流量仍會走 VPN，將自動重試", max(failed, 1))
		log.Printf("mainland list: %s (err %v)", msg, err)
		c.setCNRouteErr(msg)
		return false
	}
	log.Printf("mainland list: +%d -%d routes", len(add), len(del))
	c.cnPending = nil
	c.setCNRouteErr("")
	return true
}

// retryCNRoutes is fwWatch's minute tick for cnRoutePending.
func (c *Client) retryCNRoutes() {
	c.cnMu.Lock()
	defer c.cnMu.Unlock()
	p := c.cnPending
	if p == nil || c.stopped.Load() {
		return
	}
	if c.up != p.up {
		c.clearCNRoutePendingLocked() // another tunnel: obsolete
		return
	}
	c.cnPending = nil
	if c.applyCNRoutesLocked(p.add, p.del) && c.cfg.Mode == "smart" {
		c.flushAccel("mainland list updated")
	}
}

// setCNRouteErr publishes the mainland-route red text with the guard's
// (guardErrorTextLocked merges every source). The caller holds cnMu;
// lock order cnMu -> guardMu, and no flock is taken here: route changes
// install no guard/DNS, and retryCNRoutes runs outside fwTick's flock
// section so this order cannot deadlock against it.
func (c *Client) setCNRouteErr(msg string) {
	c.guardMu.Lock()
	defer c.guardMu.Unlock()
	if c.cnErr == msg {
		return
	}
	c.cnErr = msg
	if c.status != nil {
		c.publishGuardErrorLocked()
	}
}

// clearCNRoutePendingLocked drops an obsolete pending change and its red
// text. The caller holds cnMu.
func (c *Client) clearCNRoutePendingLocked() {
	c.cnPending = nil
	c.setCNRouteErr("")
}

// mergeNets is a ∪ b − minus, in order, without duplicates.
func mergeNets(a, b, minus []*net.IPNet) []*net.IPNet {
	skip := map[string]bool{}
	for _, n := range minus {
		skip[n.String()] = true
	}
	var out []*net.IPNet
	for _, l := range [][]*net.IPNet{a, b} {
		for _, n := range l {
			if !skip[n.String()] {
				skip[n.String()] = true
				out = append(out, n)
			}
		}
	}
	return out
}

// diffNets returns the networks only in b (add) and only in a (del).
func diffNets(a, b []*net.IPNet) (add, del []*net.IPNet) {
	in := func(l []*net.IPNet) map[string]bool {
		m := make(map[string]bool, len(l))
		for _, n := range l {
			m[n.String()] = true
		}
		return m
	}
	ina, inb := in(a), in(b)
	for _, n := range b {
		if !ina[n.String()] {
			add = append(add, n)
		}
	}
	for _, n := range a {
		if !inb[n.String()] {
			del = append(del, n)
		}
	}
	return
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func (c *Client) setUp(u *upState) {
	c.cnMu.Lock()
	c.up = u
	c.cnMu.Unlock()
}
