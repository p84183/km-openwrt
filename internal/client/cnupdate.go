package client

import (
	"context"
	"log"
	"net"
	"time"

	"github.com/p84183/km-openwrt/internal/cnip"
	"github.com/p84183/km-openwrt/internal/netcfg"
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
		case l != nil:
			log.Printf("mainland list updated: %d networks, date %s", st.Count, st.Date)
			c.applyCN(l)
		}
		wait = cnInterval
	}
}

// ReloadCN re-reads the list from disk (SIGHUP, sent by `kmvpn cnip update`).
func (c *Client) ReloadCN() {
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

// applyCN switches to a new list without reconnecting: the split DNS
// forwarder gets the new list, and in smart mode the tunnel routes are
// changed by the difference.
func (c *Client) applyCN(l *cnip.List) {
	if c.stopped.Load() {
		return // shutdown already removed the guard; do not arm it again
	}
	c.cnMu.Lock()
	defer c.cnMu.Unlock()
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
	if c.cfg.Mode != "smart" {
		return
	}
	// existing direct connections to networks now on the list
	defer c.flushAccel("mainland list updated")
	if c.up == nil {
		return
	}
	add, del := diffNets(old.Nets, l.Nets)
	rb, err := netcfg.NewRouteBatch()
	if err != nil {
		log.Printf("mainland list: routes not updated: %v", err)
		return
	}
	defer rb.Close()
	failed := 0
	for _, n := range del {
		if err := rb.Del(netcfg.Route{Dst: n, Dev: c.up.tun.Name}); err != nil {
			failed++
		}
	}
	for _, n := range add {
		if n.Contains(c.up.serverIP) {
			continue // keep the tunnel itself on the WAN
		}
		if err := rb.Add(netcfg.Route{Dst: n, Dev: c.up.tun.Name}); err != nil {
			failed++
		}
	}
	log.Printf("mainland list: +%d -%d routes (%d failed)", len(add), len(del), failed)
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
