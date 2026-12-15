// Package client runs the VPN connection loop, mirroring KmVpnService
// (km-android) and PacketTunnelProvider (km-ios).
package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/p84183/km-openwrt/internal/api"
	"github.com/p84183/km-openwrt/internal/cnip"
	"github.com/p84183/km-openwrt/internal/dnsproxy"
	"github.com/p84183/km-openwrt/internal/netcfg"
	"github.com/p84183/km-openwrt/internal/proto"
	"github.com/p84183/km-openwrt/internal/tunnel"
)

const (
	idleProbeAfter  = 10 * time.Second // no packet from server -> send TEST_SPEED
	probeTimeout    = 3 * time.Second  // no answer to TEST_SPEED -> reconnect
	tcpLoginTimeout = 2 * time.Second
	dialTimeout     = 5 * time.Second
	fatalRetryAfter = 10 * time.Minute
)

// Like the apps, a VPN that never came up since start gives up blocking:
// the apps stop after one failed pass over the servers. The router keeps
// retrying in the background but lifts the kill switch after the first
// failed attempt; right after boot (WAN, clock and DNS may not be ready
// yet) it waits bootGrace first.
var (
	bootGrace  = 2 * time.Minute
	bootWindow = 5 * time.Minute // system uptime below this = just booted
)

// firstConnectGrace is how long kmvpn may block without ever connecting.
func firstConnectGrace() time.Duration {
	if up, ok := uptime(); ok && up < bootWindow {
		return bootGrace
	}
	return 0 // started by hand (LuCI, init script): like pressing connect in the app
}

func uptime() (time.Duration, bool) {
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0, false
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0, false
	}
	sec, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return 0, false
	}
	return time.Duration(sec * float64(time.Second)), true
}

// fatalError stops trying until fatalRetryAfter (bad account, quota, ...).
type fatalError struct{ msg string }

func (e *fatalError) Error() string { return e.msg }

// errTokenRejected: the server refused a token that used to work.
var errTokenRejected = errors.New("登入被拒：帳號或 token 錯誤，將重新取得 token")

func fatal(format string, a ...any) error { return &fatalError{fmt.Sprintf(format, a...)} }

type Client struct {
	cfg    *Config
	api    *api.Client
	status *statusWriter

	token      string
	freshToken bool // token came from the API and no server has accepted it yet
	identity   int
	wasUp      bool // a session came up since the last cycle
	everUp     bool // a session came up since kmvpn started
	speedSeq   uint32
	rx, tx     atomic.Uint64
	reconnects int

	cnMu sync.Mutex      // guards cn and up (online list updates)
	cn   *cnip.List      // smart mode / split DNS only
	up   *upState        // the tunnel that is up, nil while down
	dns  *dnsproxy.Proxy // DNS "split", or "vpn" with the kill switch

	// dnsmasq points at the forwarder for the whole run (kill switch),
	// not only while connected
	dnsPinned bool

	guardMu  sync.Mutex   // guard and dnsPinned (online list updates)
	guard    guardOptions // what is installed now
	wantKS   bool         // kill switch enabled in the config
	guardSet bool

	dnsWait time.Duration // how long to wait for dnsmasq after restarting it
}

func New(cfg *Config) *Client {
	return &Client{
		cfg:    cfg,
		api:    api.New(cfg.APIURL, cfg.DomainFallback, cfg.ClientType, cfg.Lang, cfg.AppVersion),
		status: newStatusWriter(cfg.StateDir),
		token:  cfg.Token,

		dnsWait: dnsRestartWait,
	}
}

func (c *Client) API() *api.Client { return c.api }

// Run keeps the VPN up until ctx is cancelled.
func (c *Client) Run(ctx context.Context) error {
	c.status.update(func(s *Status) { *s = Status{State: StateStarting, Since: time.Now().Unix()} })
	defer c.status.update(func(s *Status) {
		s.State, s.Message, s.KillSwitch, s.DNSRedirect, s.KillSwitchPaused = StateStopped, "", false, false, false
		s.BlockIPv6 = false
	})

	if c.cfg.Mode == "smart" || c.cfg.DNSMode() == "split" {
		cn, file, err := c.cfg.CNList()
		if err != nil {
			return err
		}
		log.Printf("mainland list %s: %d networks, date %s", file, len(cn.Nets), orDash(cn.Date))
		c.cnMu.Lock()
		c.cn = cn
		c.cnMu.Unlock()
	}
	killSwitch := c.cfg.KillSwitchOn()
	// With the kill switch, DNS "vpn" also goes through the forwarder, so
	// dnsmasq can keep pointing at it while the tunnel reconnects instead
	// of falling back to the ISP's DNS.
	// The IPv6 block also needs it, to drop AAAA records.
	blockV6 := c.cfg.BlockIPv6Effective()
	if dm := c.cfg.DNSMode(); dm == "split" || ((killSwitch || blockV6) && dm == "vpn") {
		c.dns = &dnsproxy.Proxy{Listen: c.cfg.DNSListen, Foreign: net.JoinHostPort(c.cfg.ForeignDNS, "53"), CN: c.cn, VPNOnly: dm == "vpn", NoAAAA: blockV6}
		if err := c.dns.Start(); err != nil {
			log.Printf("dns forwarder disabled: %v", err)
			c.dns = nil
		} else {
			defer c.dns.Close()
		}
	}

	// kill switch / DNS redirect: installed for the whole run, so the LAN
	// is also covered before the first connection and while reconnecting.
	// An account problem pauses the kill switch (see pauseKillSwitch).
	c.claimOwner()
	c.cnMu.Lock()
	c.guard = c.guardOptions()
	c.cnMu.Unlock()
	c.wantKS = killSwitch
	c.armKillSwitch()
	defer func() {
		c.guardMu.Lock()
		defer c.guardMu.Unlock()
		if c.isOwner() && !c.cfg.shuttingDown() {
			// DNS first: the hook restarts dnsmasq, which takes seconds
			// on some routers, and on a restart (LuCI "Save & Apply")
			// the LAN must stay blocked until the next kmvpn takes over
			if c.dnsPinned {
				c.setDNS("")
			}
			guardDown()
		}
	}()

	if c.cn != nil && c.cfg.CNAutoUpdate() {
		go c.cnUpdateLoop(ctx)
	}

	started, grace := time.Now(), firstConnectGrace()
	backoff := 2 * time.Second
	for ctx.Err() == nil {
		err := c.cycle(ctx)
		if ctx.Err() != nil {
			break
		}
		if c.wasUp {
			c.wasUp = false
			backoff = 2 * time.Second
		}
		var fe *fatalError
		switch {
		case err == nil:
			backoff = 2 * time.Second
			continue
		case errors.As(err, &fe):
			// like the apps: an account problem stops the VPN, so the LAN
			// must not stay blocked; retry slowly in case it gets fixed
			// (renewed, password changed), and re-arm once logged in
			log.Printf("stopped: %v (retry in %s)", err, fatalRetryAfter)
			c.pauseKillSwitch()
			c.status.update(func(s *Status) { s.State = StateError; s.Message = err.Error() })
			sleep(ctx, fatalRetryAfter)
		default:
			log.Printf("error: %v (retry in %s)", err, backoff)
			if !c.everUp && time.Since(started) >= grace && c.guard.KillSwitch {
				log.Printf("never connected since start: kill switch paused until the first connection")
				c.pauseKillSwitch()
			}
			c.status.update(func(s *Status) { s.State = StateRetrying; s.Message = err.Error() })
			sleep(ctx, backoff)
			if backoff < time.Minute {
				backoff *= 2
			}
		}
	}
	return nil
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

func (c *Client) ensureToken(ctx context.Context) error {
	if c.token != "" {
		return nil
	}
	if c.cfg.Password == "" {
		return fatal("沒有可用的 token，請設定密碼或 token")
	}
	a, err := c.api.Login(ctx, c.cfg.Account, c.cfg.Password)
	if err != nil {
		var ae *api.APIError
		if errors.As(err, &ae) {
			return fatal("登入失敗：%s", ae.Msg)
		}
		return fmt.Errorf("登入 API 失敗：%w", err)
	}
	c.token, c.freshToken = a.Token, true
	log.Printf("api login ok, account=%d", a.ID)
	return nil
}

// lineID returns the configured line or the first line from the API.
func (c *Client) lineID(ctx context.Context) (int, error) {
	if c.cfg.LineID != 0 {
		return c.cfg.LineID, nil
	}
	lines, err := c.api.GetLines(ctx, c.cfg.Account)
	if err != nil {
		return 0, fmt.Errorf("取得線路失敗：%w", err)
	}
	if len(lines) == 0 {
		return 0, fatal("API 沒有回傳任何線路")
	}
	if b, err := json.MarshalIndent(lines, "", "  "); err == nil {
		_ = SaveLines(c.cfg.LinesFile, append(b, '\n')) // refresh the LuCI cache too
	}
	// a server picked without a line: use the line it belongs to
	if c.cfg.ServerID != 0 {
		for _, l := range lines {
			for _, s := range l.Servers {
				if s.LineServerID == c.cfg.ServerID {
					return l.LineID, nil
				}
			}
		}
	}
	return lines[0].LineID, nil
}

type candidate struct {
	server   api.Server
	protocol string
}

// candidates mirrors SocketTunnel.generateConnectServerList.
func (c *Client) candidates(av api.Available) []candidate {
	var servers []api.Server
	for _, s := range av.Servers {
		if c.cfg.ServerID == 0 || s.LineServerID == c.cfg.ServerID {
			servers = append(servers, s)
		}
	}
	if len(servers) == 0 && c.cfg.ServerID != 0 {
		// the chosen server is not on this line (stale setting): use the line's servers
		log.Printf("server %d is not on this line, using all of its servers", c.cfg.ServerID)
		servers = av.Servers
	}
	protos := func(s api.Server) []string {
		if c.cfg.Protocol != "auto" {
			return []string{c.cfg.Protocol}
		}
		p := s.Protocols()
		if len(p) == 0 {
			p = []string{"udp", "tcp"}
		}
		return p
	}
	var out []candidate
	if av.ServerPriority == 0 { // by server: first protocol of every server, then the second...
		for i := 0; ; i++ {
			added := false
			for _, s := range servers {
				if p := protos(s); i < len(p) {
					out = append(out, candidate{s, p[i]})
					added = true
				}
			}
			if !added {
				break
			}
		}
	} else { // by protocol: every protocol of the first server, then the next server
		for _, s := range servers {
			for _, p := range protos(s) {
				out = append(out, candidate{s, p})
			}
		}
	}
	return out
}

// cycle does one CheckAvailable and walks the server list. A nil error
// means "ask the API again right away" (SHOULD_CHANGE_SERVER).
func (c *Client) cycle(ctx context.Context) error {
	c.status.update(func(s *Status) { s.State = StateConnecting; s.Message = "" })
	if err := c.ensureToken(ctx); err != nil {
		return err
	}
	line, err := c.lineID(ctx)
	if err != nil {
		return err
	}
	av, err := c.api.CheckAvailable(ctx, c.cfg.Account, c.token, line, c.cfg.ServerID, c.identity)
	if err != nil {
		var ae *api.APIError
		if errors.As(err, &ae) {
			if c.cfg.Password != "" && c.cfg.Token == "" {
				c.token = "" // maybe expired, log in again next time
			}
			return fmt.Errorf("CheckAvailable：%s", ae.Msg)
		}
		return fmt.Errorf("CheckAvailable 失敗：%w", err)
	}
	c.status.update(func(s *Status) { s.Account = api.StatText(av.Code); s.LineID = line })
	if !av.Usable() {
		return fatal("帳號無法使用：%s", api.StatText(av.Code))
	}
	cands := c.candidates(av)
	if len(cands) == 0 {
		return fmt.Errorf("線路 %d 沒有可用的伺服器", line)
	}

	tries, loginTimeout := 3, time.Second
	if av.TryTimes > 0 {
		tries = av.TryTimes
	}
	if av.Timeout > 0 {
		loginTimeout = time.Duration(av.Timeout) * time.Millisecond
	}

	for i := 0; i < len(cands) && ctx.Err() == nil; {
		cand := cands[i]
		res := c.session(ctx, cand, av.MemberIP, tries, loginTimeout)
		if res.err != nil {
			log.Printf("[%s %s:%s] %v", cand.protocol, cand.server.ServerIP, portOf(cand), res.err)
		}
		var fe *fatalError
		switch {
		case errors.As(res.err, &fe):
			return res.err
		case errors.Is(res.err, errTokenRejected):
			return res.err // the other servers need a new token too
		case res.changeServer:
			c.identity++
			return nil
		case res.connected:
			c.reconnects++
			c.status.update(func(s *Status) { s.State = StateRetrying; s.Reconnect = c.reconnects })
			sleep(ctx, time.Second) // reconnect to the same server first
		default:
			i++
		}
	}
	if ctx.Err() != nil {
		return nil
	}
	return errors.New("所有伺服器都連線失敗")
}

func portOf(c candidate) string {
	if c.protocol == "tcp" {
		return strconv.Itoa(c.server.TCPPort)
	}
	return strconv.Itoa(c.server.UDPPort)
}

type sessionResult struct {
	connected    bool // login succeeded at some point
	changeServer bool
	err          error
}

func (c *Client) session(ctx context.Context, cand candidate, memberIP string, tries int, loginTimeout time.Duration) (res sessionResult) {
	port := cand.server.UDPPort
	if cand.protocol == "tcp" {
		port = cand.server.TCPPort
		tries, loginTimeout = 1, tcpLoginTimeout
	}
	label := fmt.Sprintf("%s %s:%d", cand.protocol, cand.server.ServerIP, port)
	log.Printf("[%s] connecting", label)

	conn, err := tunnel.Dial(cand.protocol, cand.server.ServerIP, port, dialTimeout)
	if err != nil {
		res.err = err
		return
	}
	defer conn.Close()

	li, err := c.login(conn, memberIP, tries, loginTimeout)
	if err != nil {
		res.err = err
		return
	}
	log.Printf("[%s] login ok ip=%s dns=%s gw=%s", label, li.IP, li.DNS, li.Gateway)
	c.freshToken = false
	c.armKillSwitch() // after an account error paused it

	up, err := c.bringUp(conn.RemoteIP(), li)
	if err != nil {
		res.err = fmt.Errorf("設定網路介面失敗：%w", err)
		return
	}
	defer up.down()
	defer c.setUp(nil)
	res.connected = true
	c.wasUp, c.everUp = true, true

	name := cand.server.ServerName
	if name == "" {
		name = cand.server.ServerIP
	}
	c.status.update(func(s *Status) {
		s.State, s.Message = StateConnected, ""
		s.Server, s.ServerID, s.Protocol = name, cand.server.LineServerID, cand.protocol
		s.ServerIP, s.ServerPort = cand.server.ServerIP, port
		s.TunnelIP, s.DNS = li.IP.String(), li.DNS.String()
		s.Since = time.Now().Unix()
	})

	res.changeServer, res.err = c.forward(ctx, conn, up.tun)
	if ctx.Err() != nil && conn.Protocol() == "udp" {
		_ = conn.SendCommand(proto.CmdLogout, nil)
	}
	return
}

func (c *Client) login(conn tunnel.Conn, memberIP string, tries int, timeout time.Duration) (proto.LoginInfo, error) {
	payload := proto.LoginPayload(uint32(c.cfg.Account), byte(c.cfg.ClientType), c.token, memberIP)
	var lastErr error = errors.New("登入逾時")
	for t := 0; t < tries; t++ {
		if err := conn.SendCommand(proto.CmdLogin, payload); err != nil {
			return proto.LoginInfo{}, err
		}
		deadline := time.Now().Add(timeout)
		for {
			_, msg, err := conn.Receive(deadline)
			if err != nil {
				var ne net.Error
				if errors.As(err, &ne) && ne.Timeout() {
					break
				}
				return proto.LoginInfo{}, err
			}
			if msg == nil {
				continue
			}
			switch msg.Command {
			case proto.CmdLoginOK, proto.CmdLoginErr:
				li, err := msg.ParseLogin()
				if err != nil {
					lastErr = err
					continue
				}
				if msg.Command == proto.CmdLoginOK && li.Result == proto.ResultLoginOK {
					return li, nil
				}
				if li.Result == proto.ResultAccountPasswordErr && c.cfg.Password != "" && c.cfg.Token == "" {
					c.token = ""
					if c.freshToken {
						// a token the API has just issued: asking for
						// another one will not help
						return li, fatal("登入被拒：%s（剛取得的 token 也不被接受，伺服器可能還不支援用戶端類型 %d）", li.Result, c.cfg.ClientType)
					}
					return li, errTokenRejected // refresh it through the API next cycle
				}
				if li.Result.Fatal() {
					return li, fatal("登入被拒：%s", li.Result)
				}
				return li, fmt.Errorf("登入被拒：%s", li.Result)
			default:
				if err := commandError(msg.Command); err != nil {
					return proto.LoginInfo{}, err
				}
			}
		}
	}
	return proto.LoginInfo{}, lastErr
}

// commandError maps account/quota commands to a fatal error.
func commandError(cmd proto.Command) error {
	if cmd >= proto.CmdAccountDisabled && cmd <= proto.CmdAccountLimit {
		return fatal("伺服器中斷連線：%s", cmd)
	}
	return nil
}

// forward moves packets until the connection dies. It reports whether the
// server asked us to change server.
func (c *Client) forward(ctx context.Context, conn tunnel.Conn, tun *netcfg.Tun) (bool, error) {
	done := make(chan struct{})
	defer close(done)

	upErr := make(chan error, 1)
	go func() {
		buf := make([]byte, 65535)
		for {
			n, err := tun.Read(buf)
			if err != nil {
				upErr <- err
				return
			}
			if n == 0 {
				continue
			}
			if err := conn.SendData(buf[:n]); err != nil {
				upErr <- err
				return
			}
			c.tx.Add(uint64(n))
		}
	}()
	go func() {
		select {
		case <-ctx.Done():
			conn.Close() // unblock Receive
		case <-done:
		}
	}()

	probing := false
	lastStat := time.Now()
	for {
		select {
		case err := <-upErr:
			return false, fmt.Errorf("tun→server: %w", err)
		default:
		}
		wait := idleProbeAfter
		if probing {
			wait = probeTimeout
		}
		pkt, msg, err := conn.Receive(time.Now().Add(wait))
		if err != nil {
			if ctx.Err() != nil {
				return false, nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				if probing {
					return false, errors.New("伺服器無回應（測速逾時）")
				}
				probing = true
				c.speedSeq++
				if err := conn.SendCommand(proto.CmdTestSpeed, proto.SpeedTestPayload(c.speedSeq)); err != nil {
					return false, err
				}
				continue
			}
			return false, err
		}
		probing = false
		if msg == nil {
			if _, err := tun.Write(pkt); err != nil {
				return false, fmt.Errorf("server→tun: %w", err)
			}
			c.rx.Add(uint64(len(pkt)))
		} else {
			switch msg.Command {
			case proto.CmdTestSpeed, proto.CmdDebug, proto.CmdLoginOK:
			case proto.CmdShouldChangeServer:
				log.Printf("server asked to change server")
				return true, nil
			case proto.CmdNeedRelogin:
				return false, errors.New("伺服器要求重新登入")
			case proto.CmdLoginErr:
				return false, errors.New("伺服器回報登入錯誤")
			default:
				if err := commandError(msg.Command); err != nil {
					return false, err
				}
				log.Printf("ignored command %s", msg.Command)
			}
		}
		if time.Since(lastStat) > 5*time.Second {
			lastStat = time.Now()
			c.status.update(func(s *Status) { s.RxBytes, s.TxBytes = c.rx.Load(), c.tx.Load() })
		}
	}
}

type upState struct {
	c         *Client
	serverIP  net.IP
	tun       *netcfg.Tun
	hostRoute *netcfg.Route
	ntpBypass bool
	dnsSet    bool
	env       []string
}

// bringUp creates the TUN device, routes and runs the hook.
func (c *Client) bringUp(serverIP net.IP, li proto.LoginInfo) (*upState, error) {
	wan, err := netcfg.DefaultRoute(c.cfg.Device)
	if err != nil {
		return nil, err
	}
	// an online list update must not slip in between adding the routes
	// and registering c.up (see applyCN)
	c.cnMu.Lock()
	defer c.cnMu.Unlock()

	tun, err := netcfg.OpenTun(c.cfg.Device)
	if err != nil {
		return nil, err
	}
	u := &upState{c: c, tun: tun, serverIP: serverIP}
	ok := false
	defer func() {
		if !ok {
			u.down()
		}
	}()

	// Android uses addAddress(ip, 24)
	if err := netcfg.ConfigureLink(tun.Name, li.IP, 24, c.cfg.MTU); err != nil {
		return nil, err
	}
	rb, err := netcfg.NewRouteBatch()
	if err != nil {
		return nil, err
	}
	defer rb.Close()

	// keep the tunnel itself on the WAN
	hr := netcfg.Route{Dst: hostNet(serverIP), Gateway: wan.Gateway, Dev: wan.Dev}
	if err := rb.Add(hr); err != nil {
		return nil, fmt.Errorf("route %s: %w", hr, err)
	}
	u.hostRoute = &hr

	var routes []netcfg.Route
	add := func(n *net.IPNet) { routes = append(routes, netcfg.Route{Dst: n, Dev: tun.Name}) }
	if c.cfg.Mode == "smart" {
		for _, n := range c.cn.Nets {
			add(n)
		}
	} else {
		_, a, _ := net.ParseCIDR("0.0.0.0/1")
		_, b, _ := net.ParseCIDR("128.0.0.0/1")
		add(a)
		add(b)
	}
	if dns := li.DNS.To4(); dns != nil && !dns.Equal(net.IPv4zero) {
		add(hostNet(dns))
	}
	failed := 0
	for _, r := range routes {
		if r.Dst.Contains(serverIP) && c.cfg.Mode == "smart" {
			continue
		}
		if err := rb.Add(r); err != nil {
			failed++
			if failed <= 3 {
				log.Printf("route %s: %v", r, err)
			}
		}
	}
	if failed == len(routes) {
		return nil, errors.New("無法加入任何路由")
	}
	log.Printf("%s up, %s mode, %d routes (%d failed), wan=%s", tun.Name, c.cfg.Mode, len(routes), failed, wan)

	if c.cfg.NTPBypass() {
		// not fatal: the tunnel works without it
		if err := ntpBypassUp(rb, wan, tun.Name); err != nil {
			log.Printf("ntp bypass disabled: %v", err)
		} else {
			u.ntpBypass = true
		}
	}

	// DNS_SERVER = what dnsmasq should forward to while the tunnel is up
	dnsServer := ""
	switch {
	case c.dns != nil:
		c.dns.SetVPNDNS(li.DNS.String())
		dnsServer = c.dnsListenServer()
	case c.cfg.DNSMode() == "vpn" && !li.DNS.Equal(net.IPv4zero):
		dnsServer = li.DNS.String()
	}
	u.env = []string{
		"DEVICE=" + tun.Name,
		"TUNNEL_IP=" + li.IP.String(),
		"DNS=" + li.DNS.String(),
		"DNS_SERVER=" + dnsServer,
		"GATEWAY=" + li.Gateway.String(),
		"SERVER_IP=" + serverIP.String(),
		"MODE=" + c.cfg.Mode,
	}
	c.runHook("up", u.env)
	if !c.dnsPinned && dnsServer != "" {
		c.setDNS(dnsServer)
		u.dnsSet = true
	}
	ok = true
	c.up = u
	return u, nil
}

func (u *upState) down() {
	if u.env != nil {
		u.c.runHook("down", u.env)
	}
	if u.dnsSet {
		u.c.setDNS("") // back to the ISP's DNS (no kill switch)
	}
	if u.c.dns != nil {
		u.c.dns.SetVPNDNS("")
	}
	if u.ntpBypass && u.c.isOwner() {
		ntpBypassDown()
	}
	// routes through the device disappear with it
	if u.tun != nil {
		u.tun.Close()
	}
	if u.hostRoute != nil {
		if rb, err := netcfg.NewRouteBatch(); err == nil {
			_ = rb.Del(*u.hostRoute)
			rb.Close()
		}
	}
}

// dnsListenServer is the forwarder's address in dnsmasq syntax.
func (c *Client) dnsListenServer() string {
	return strings.Replace(c.cfg.DNSListen, ":", "#", 1)
}

// setDNS makes dnsmasq forward to server ("" = back to the normal upstream).
func (c *Client) setDNS(server string) {
	c.runHook("dns", []string{"DNS_SERVER=" + server})
}

func (c *Client) runHook(action string, env []string) {
	if c.cfg.Hook == "" {
		return
	}
	if _, err := os.Stat(c.cfg.Hook); err != nil {
		return
	}
	cmd := exec.Command(c.cfg.Hook, action)
	cmd.Env = append(os.Environ(), env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		log.Printf("hook %s: %v %s", action, err, strings.TrimSpace(string(out)))
	}
}

func hostNet(ip net.IP) *net.IPNet {
	return &net.IPNet{IP: ip.To4(), Mask: net.CIDRMask(32, 32)}
}

// armKillSwitch installs the guard table (kill switch and/or DNS redirect)
// and pins dnsmasq to the forwarder; called at start and after each login,
// so a kill switch paused by an account error comes back.
func (c *Client) armKillSwitch() {
	c.guardMu.Lock()
	defer c.guardMu.Unlock()
	if !c.guardSet || (c.wantKS && !c.guard.KillSwitch) {
		g := c.guard
		g.KillSwitch = c.wantKS
		if g.any() {
			if err := guardUp(g); err != nil {
				log.Printf("kill switch / dns redirect / ipv6 block NOT active: %v", err)
				g.KillSwitch, g.DNSRedirect, g.BlockIPv6 = false, false, false
			}
		}
		c.guard, c.guardSet = g, true
	}
	if c.wantKS && c.dns != nil && !c.dnsPinned {
		// dnsmasq -> forwarder until kmvpn stops; while the tunnel is down
		// the forwarder answers from the foreign DNS, never the ISP's
		c.dnsPinned = true
		c.setDNS(c.dnsListenServer())
		waitDNS(c.dnsWait)
	}
	c.status.update(func(s *Status) {
		s.Mode, s.KillSwitch, s.DNSRedirect, s.KillSwitchPaused = c.cfg.Mode, c.guard.KillSwitch, c.guard.DNSRedirect, false
		s.BlockIPv6 = c.guard.BlockIPv6
	})
}

// pauseKillSwitch lifts the kill switch and gives the LAN its normal DNS
// back; the DNS redirect (if enabled) stays.
func (c *Client) pauseKillSwitch() {
	c.guardMu.Lock()
	defer c.guardMu.Unlock()
	if !c.wantKS {
		return
	}
	if c.guard.KillSwitch {
		g := c.guard
		g.KillSwitch = false
		if err := guardUp(g); err != nil {
			log.Printf("kill switch: %v", err)
		} else {
			c.guard = g
			log.Printf("kill switch paused until the next connection")
		}
	}
	if c.dnsPinned {
		c.dnsPinned = false
		c.setDNS("")
		waitDNS(c.dnsWait)
	}
	c.status.update(func(s *Status) { s.KillSwitch, s.KillSwitchPaused = c.guard.KillSwitch, true })
}
