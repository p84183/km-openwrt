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
	wasUp      bool // a session came up since the last cycle
	everUp     bool // a session came up since kmvpn started
	speedSeq   uint32
	rx, tx     atomic.Uint64
	lastRx     uint64 // last counters written to status.json (statusLoop only)
	lastTx     uint64
	reconnects int

	cnMu sync.Mutex      // guards cn, up, line, dns and cfg.Mode/ChosenMode (list updates, mode changes)
	cn   *cnip.List      // smart mode / split DNS only
	up   *upState        // the tunnel that is up, nil while down
	line *api.Line       // the line in use, from the last fresh list
	dns  *dnsproxy.Proxy // DNS "split", or "vpn" with the kill switch

	// dnsmasq points at the forwarder for the whole run (kill switch),
	// not only while connected
	dnsPinned bool

	guardMu  sync.Mutex   // guard and dnsPinned (online list updates)
	guard    guardOptions // what is installed now
	wantKS   bool         // kill switch enabled in the config
	guardSet bool
	guardErr string // why the guard could not be installed
	// guardPending: wanted but not loaded (the load failed; what was loaded
	// before stays, and c.guard says what that is). retryGuard tries again.
	guardPending *guardOptions
	fw           firewall      // chosen in takeOver (firewall.go)
	fwKick       chan struct{} // SIGUSR1: put the iptables rules back now

	dnsWait time.Duration // how long to wait for dnsmasq after restarting it
}

func New(cfg *Config) *Client {
	return &Client{
		cfg:    cfg,
		api:    api.New(cfg.APIURL, cfg.DomainFallback, cfg.ClientType, cfg.Lang, cfg.AppVersion),
		status: newStatusWriter(cfg.StateDir),
		token:  cfg.Token,
		fwKick: make(chan struct{}, 1),

		dnsWait: dnsRestartWait,
	}
}

func (c *Client) API() *api.Client { return c.api }

// Run keeps the VPN up until ctx is cancelled.
func (c *Client) Run(ctx context.Context) error {
	c.status.update(func(s *Status) { *s = Status{State: StateStarting, Since: time.Now().Unix()} })
	statusCtx, cancelStatus := context.WithCancel(ctx)
	defer cancelStatus()
	go c.statusLoop(statusCtx)
	defer c.status.update(func(s *Status) {
		s.State, s.Message, s.KillSwitch, s.DNSRedirect, s.KillSwitchPaused = StateStopped, "", false, false, false
		s.BlockIPv6, s.GuardError, s.NTPError, s.AccelError, s.AccelOff = false, "", "", "", false
	})

	c.cnMu.Lock()
	err := c.loadCN()
	if err == nil {
		if err := c.setupDNS(); err != nil {
			log.Printf("%v (disabled)", err)
		}
	}
	c.cnMu.Unlock()
	if err != nil {
		return err
	}
	defer func() {
		c.cnMu.Lock()
		defer c.cnMu.Unlock()
		if c.dns != nil { // switchMode may start or stop it
			c.dns.Close()
		}
	}()

	// kill switch / DNS redirect: installed for the whole run, so the LAN
	// is also covered before the first connection and while reconnecting.
	// An account problem pauses the kill switch (see pauseKillSwitch).
	c.takeOver()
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
			c.firewall().guardRemove()
			_ = restoreAccel(c.cfg)
			_ = os.Remove(c.fwBackendFile())
		}
	}()
	{
		// iptables: put the rules back after fw3 rebuilt the firewall
		// (stopped before the guard is removed above)
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		go c.fwWatch(ctx)
	}

	if c.cfg.CNAutoUpdate() { // does nothing while no list is in use
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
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

// lineID returns the configured line or the first line from the API. In smart
// mode it also checks the line's flag on the fresh list, which decides
// whether smart mode applies.
func (c *Client) lineID(ctx context.Context) (int, error) {
	if c.cfg.LineID != 0 && c.chosenMode() != "smart" {
		return c.cfg.LineID, nil
	}
	lines, err := c.api.GetLines(ctx, c.cfg.Account)
	if c.cfg.LineID != 0 && (err != nil || len(lines) == 0) {
		return c.cfg.LineID, nil // the saved list decided the mode
	}
	if err != nil {
		return 0, fmt.Errorf("取得線路失敗：%w", err)
	}
	if len(lines) == 0 {
		return 0, fatal("API 沒有回傳任何線路")
	}
	if b, err := json.MarshalIndent(lines, "", "  "); err == nil {
		// refresh the LuCI cache too
		if err := SaveLines(c.cfg.LinesFile, append(b, '\n')); err != nil {
			log.Printf("line list not saved: %v", err)
		}
	}
	l := c.cfg.pickLine(lines)
	if err := c.checkLine(l); err != nil {
		return 0, fmt.Errorf("切換模式失敗：%w", err)
	}
	if l == nil {
		return c.cfg.LineID, nil // not on the list: let the API decide
	}
	return l.LineID, nil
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
	// a chosen server that is not on the list gives no candidates, like the
	// apps (iOS filteredServers, Android KmVpnService.checkAvailable)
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

// connectIdentity is CheckAvailable's Identity. Android/iOS start at 0 and
// add 1 each time the user taps connect, never on a reconnect or a
// SHOULD_CHANGE_SERVER; a kmvpn start is one tap.
const connectIdentity = 1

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
	av, err := c.api.CheckAvailable(ctx, c.cfg.Account, c.token, line, c.cfg.ServerID, connectIdentity)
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
		if c.cfg.ServerID != 0 {
			// Android stops with connect_failed_try_other_line; a fatal error
			// also stops (kill switch paused) but retries slowly
			return fatal("當前線路繁忙，請嘗試其它線路（指定的伺服器 %d 不在線路 %d 的清單中）", c.cfg.ServerID, line)
		}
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
		s.RxBytes, s.TxBytes = c.rx.Load(), c.tx.Load()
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
						hint := ""
						if c.cfg.ClientType == 7 {
							// the VPN servers refuse this type so far
							hint = "，伺服器可能還不支援用戶端類型 7"
						}
						return li, fatal("登入被拒：%s（剛取得的 token 也不被接受%s）", li.Result, hint)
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

// statusLoop keeps the traffic counters in status.json at most a second
// old, so LuCI can turn successive polls into a rate without the old
// packet-loop sync (every >5s, and only while packets arrived) making
// steady traffic look like a sawtooth. It writes only when a counter
// changed: an idle tunnel does not rewrite the file every second, and
// the default state dir is tmpfs (/var/run/kmvpn), not flash.
func (c *Client) statusLoop(ctx context.Context) {
	c.syncCounters()
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.syncCounters()
		}
	}
}

func (c *Client) syncCounters() {
	rx, tx := c.rx.Load(), c.tx.Load()
	if rx == c.lastRx && tx == c.lastTx {
		return
	}
	c.lastRx, c.lastTx = rx, tx
	c.status.update(func(s *Status) { s.RxBytes, s.TxBytes = rx, tx })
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
	}
}

type upState struct {
	c         *Client
	serverIP  net.IP
	tun       *netcfg.Tun
	hostRoute *netcfg.Route
	ntpBypass bool
	dnsSet    bool
	vpnDNS    net.IP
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
	for _, n := range modeNets(c.cfg.Mode, c.cn, serverIP) {
		add(n)
	}
	if dns := li.DNS.To4(); dns != nil && !dns.Equal(net.IPv4zero) {
		add(hostNet(dns))
	}
	failed := 0
	for _, r := range routes {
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
		if err := ntpBypassUp(c.firewall(), rb, wan, tun.Name); err != nil {
			log.Printf("ntp bypass disabled: %v", err)
			c.status.update(func(s *Status) { s.NTPError = err.Error() })
		} else {
			u.ntpBypass = true
			c.status.update(func(s *Status) { s.NTPError = "" })
		}
	}

	// DNS_SERVER = what dnsmasq should forward to while the tunnel is up
	u.vpnDNS = li.DNS
	dnsServer := u.dnsServer()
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
	u.pointDNS()
	ok = true
	c.up = u
	// connections that went direct before (and were taken over by the
	// hardware) get routed again: into the tunnel now
	c.flushAccel("tunnel up")
	return u, nil
}

// dnsServer is what dnsmasq should forward to while the tunnel is up.
func (u *upState) dnsServer() string {
	switch {
	case u.c.dns != nil:
		return u.c.dnsListenServer()
	case u.c.cfg.DNSMode() == "vpn" && !u.vpnDNS.Equal(net.IPv4zero):
		return u.vpnDNS.String()
	}
	return ""
}

// pointDNS points the forwarder at the VPN's DNS, and dnsmasq at what the
// mode needs unless it stays on the forwarder anyway (kill switch).
func (u *upState) pointDNS() {
	if u.c.dns != nil {
		u.c.dns.SetVPNDNS(u.vpnDNS.String())
	}
	if s := u.dnsServer(); !u.c.dnsPinned && (s != "" || u.dnsSet) {
		u.c.setDNS(s)
		u.dnsSet = s != ""
	}
}

func (u *upState) down() {
	if u.env != nil {
		u.c.runHook("down", u.env)
	}
	if u.dnsSet {
		u.c.setDNS("") // back to the ISP's DNS (no kill switch)
	}
	u.c.guardMu.Lock() // not cnMu: bringUp holds it
	if u.c.dns != nil {
		u.c.dns.SetVPNDNS("")
	}
	u.c.guardMu.Unlock()
	if u.ntpBypass && u.c.isOwner() {
		ntpBypassDown(u.c.firewall())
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

func hostNet(ip net.IP) *net.IPNet {
	return &net.IPNet{IP: ip.To4(), Mask: net.CIDRMask(32, 32)}
}

// armKillSwitch installs the guard table (kill switch and/or DNS redirect)
// and pins dnsmasq to the forwarder; called at start and after each login,
// so a kill switch paused by an account error comes back.
func (c *Client) armKillSwitch() {
	c.guardMu.Lock()
	defer c.guardMu.Unlock()
	if !c.guardSet || (c.wantKS && !c.guard.KillSwitch) || c.guardPending != nil {
		g := c.guard
		if c.guardPending != nil {
			g = *c.guardPending // what the config wants, not what failed to load
		}
		g.KillSwitch = c.wantKS
		c.guardErr = ""
		if err := c.guardUp(g); err != nil { // nothing enabled: removes leftovers
			log.Printf("kill switch / dns redirect / ipv6 block NOT active: %v", err)
			p := g
			c.guardErr, c.guardPending = err.Error(), &p
			if !c.guardSet { // nothing loaded yet
				g.KillSwitch, g.DNSRedirect, g.BlockIPv6 = false, false, false
				c.guard = g
			} // else: the guard of before is still loaded, and c.guard says so
		} else {
			c.guard, c.guardPending = g, nil
		}
		c.guardSet = true
	}
	if c.wantKS && c.dns != nil && !c.dnsPinned {
		// dnsmasq -> forwarder until kmvpn stops; while the tunnel is down
		// the forwarder answers from the foreign DNS, never the ISP's
		c.dnsPinned = true
		c.setDNS(c.dnsListenServer())
		waitDNS(c.dnsWait)
	}
	c.status.update(func(s *Status) {
		s.ChosenMode = c.cfg.ChosenMode
		s.Mode, s.KillSwitch, s.DNSRedirect, s.KillSwitchPaused = c.cfg.Mode, c.guard.KillSwitch, c.guard.DNSRedirect, false
		s.BlockIPv6 = c.guard.BlockIPv6
		s.GuardError = c.guardErr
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
	if c.guardPending != nil {
		c.guardPending.KillSwitch = false // a retry must not arm it again
	}
	if c.guard.KillSwitch {
		g := c.guard
		g.KillSwitch = false
		if err := c.guardUp(g); err != nil {
			log.Printf("kill switch: %v", err)
			if c.guardPending == nil { // still blocking: try lifting it again
				c.setPending(g, "kill switch not paused: "+err.Error())
			}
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
