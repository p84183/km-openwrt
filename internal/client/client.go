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
	probeTimeout    = 2 * time.Second  // wait per TEST_SPEED (iOS)
	maxProbes       = 2                // unanswered TEST_SPEEDs -> reconnect (iOS)
	tcpLoginTimeout = 2 * time.Second
	dialTimeout     = 5 * time.Second
	fatalRetryAfter = 10 * time.Minute

	// Caps on what the API / a server may ask for (CheckAvailable): a
	// broken or hostile answer must not turn into an unbounded login
	// loop over an unbounded server list. The apps' values are far
	// below these (TryTimes 2-3, Timeout about a second, a handful of
	// servers per line).
	maxTryTimes   = 10
	maxLoginWait  = 5 * time.Second
	maxCandidates = 64
	// changeServerMin spaces SHOULD_CHANGE_SERVER restarts: the server
	// asking again at once must not spin the API/login loop
	changeServerMin = 10 * time.Second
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

	quotaAt time.Time // last remaining days/data query (quota.go)

	token      string
	freshToken bool // token came from the API and no server has accepted it yet
	wasUp      bool // a session came up since the last cycle
	everUp     bool // a session came up since kmvpn started
	speedSeq   uint32
	rx, tx     atomic.Uint64
	lastRx     uint64 // last counters written to status.json (statusLoop only)
	lastTx     uint64
	rateAt     time.Time // last rate sample and its counters (statusLoop only)
	rateRx     uint64
	rateTx     uint64
	rateZeros  int // zero samples in a row
	reconnects int
	lastChange time.Time // last SHOULD_CHANGE_SERVER (throttle, cycle)

	cnMu sync.Mutex // guards cn, up, line and cfg.Mode/ChosenMode (list updates, mode changes)
	cn   *cnip.List // smart mode / split DNS only
	up   *upState   // the tunnel that is up, nil while down
	line *api.Line  // the line in use, from the last fresh list
	// DNS "split", or "vpn" with the kill switch; atomic because fwWatch
	// (pin retry) reads it while setupDNS may replace it
	dns atomic.Pointer[dnsproxy.Proxy]

	// Where dnsmasq should point, and where the hook last confirmed it
	// points: the forwarder for the whole run (kill switch), the
	// forwarder or the VPN's DNS while connected (without it), or ""
	// for the normal upstream. dnsKnown is false at start and after a
	// failed hook run: a previous kmvpn may have left dnsmasq pinned to
	// a forwarder that no longer runs, so the first reconcile always
	// runs the hook instead of trusting dnsPinned's initial false.
	// fwWatch reconciles want and have when a hook run fails.
	dnsMu     sync.Mutex // dnsWant, dnsHave, dnsKnown, dnsErr
	dnsWant   string
	dnsHave   string
	dnsKnown  bool
	dnsErr    string      // DNS forwarder or dnsmasq pointing not in place
	dnsPinned atomic.Bool // dnsKnown && dnsHave is the forwarder
	pinPaused atomic.Bool // kill switch paused (account error): no pin

	guardMu  sync.Mutex   // guard, guardErr, ensureErr, otherErr, initErr
	guard    guardOptions // what is installed now
	wantKS   bool         // kill switch enabled in the config
	guardSet bool
	guardErr string // why the guard could not be installed
	// ensureErr: fwWatch could not put back rules something else
	// removed. It is part of the red text (guardErrorTextLocked), so
	// other status updates cannot overwrite it away, and it stays
	// until ensure succeeds again.
	ensureErr string
	otherErr  string // the other firewall backend's leftovers not removed
	initErr   string // startup not finished (list / forwarder / config)
	// guardErrShown is the GuardError last published, so fwWatch only
	// rewrites status.json when the red text actually changes.
	guardErrShown string
	// lockErr / claimErr: the guard flock or the owner claim failed.
	// Atomic because lockGuard runs outside guardMu; both are part of
	// the red text and hold the shutdown marker.
	lockErr  atomic.Value // string
	claimErr atomic.Value // string
	// prevOwner is the pid in the owner file when takeOver started: a
	// claim retry may overwrite that (previous) kmvpn, but never a
	// newer one that claimed after this one's claim failed. Only the
	// pid is compared: if the previous owner died and a newer kmvpn
	// reused its pid meanwhile, the two cannot be told apart (the
	// window is one claim failure plus a pid wrap, accepted).
	prevOwner atomic.Int64
	// stopped: shutdown has begun (beginShutdown, at ctx cancel, not
	// only in shutdownGuard); background goroutines and signal
	// handlers check it before installing anything, so nothing puts
	// the guard or the DNS pin back after shutdown removed them.
	stopped atomic.Bool
	// guardPending: wanted but not loaded (the load failed; what was loaded
	// before stays, and c.guard says what that is). retryGuard tries again.
	guardPending *guardOptions
	fw           atomic.Value  // firewall, chosen in takeOver (firewall.go)
	fwKick       chan struct{} // SIGUSR1: put the firewall rules back now
	pid          int           // own pid, for the owner file (tests fake it)
	tookOver     atomic.Bool   // takeOver ran: status writes stop once superseded
	cnReady      atomic.Bool   // mainland list loaded (smart mode / split DNS)
	configErr    error         // config invalid: block and wait, do not connect
	// cnPending: mainland routes of a list update (or bringUp) that
	// could not be changed yet, under cnMu; cnErr is its red text, part
	// of guardErrorTextLocked, written only with cnMu+guardMu held
	// (setCNRouteErr). The pending is bound to its tunnel by the
	// upState pointer itself.
	cnPending *cnRoutePending
	cnErr     string
	// bg joins the goroutines Run started (status, fwWatch, list
	// updater) before shutdownGuard removes the guard; the join holds
	// no flock, so fwWatch's flock section can finish.
	bg            sync.WaitGroup
	shutdownOnce  sync.Once
	shutdownStart atomic.Int64 // unix nano, beginShutdown
	runReturned   atomic.Bool  // Run is done: the watcher must not set a budget

	dnsWait time.Duration // how long to wait for dnsmasq after restarting it
}

// Shutdown budgets (DECISIONS D11), from ctx cancel: teardown and the
// background join get shutdownJoinBudget, then removing the DNS pin and
// the guard gets the rest of shutdownBudget. Every external command,
// hook and route batch in between is tightened to the phase's wall clock
// (exec.go extDeadline), so the worst case is the budget plus a command's
// WaitDelay, not a round of ten 10 s commands plus a 30 s hook. The total
// stays under procd's term_timeout 90 s (init script; PR C set the same
// 90 for its flock-held hook), so kmvpn finishes its own cleanup instead
// of being SIGKILLed mid-removal; a normal stop takes seconds.
var (
	shutdownJoinBudget = 35 * time.Second
	shutdownBudget     = 80 * time.Second
)

// beginShutdown marks stopped and starts the join phase's budget. It runs
// at ctx cancel (Run's watcher) or, for a Run that ends without one,
// before the join in Run.
func (c *Client) beginShutdown() {
	c.shutdownOnce.Do(func() {
		if c.runReturned.Load() {
			return
		}
		now := time.Now()
		c.shutdownStart.Store(now.UnixNano())
		c.stopped.Store(true)
		setExtDeadline(now.Add(shutdownJoinBudget))
	})
}

// waitBg joins the background goroutines, giving up after d: the phase
// budget should already have ended their work, this is the backstop so a
// stuck goroutine cannot keep the guard/DNS removal from running at all
// (stopped still keeps it from installing anything new).
func (c *Client) waitBg(d time.Duration) bool {
	done := make(chan struct{})
	go func() { c.bg.Wait(); close(done) }()
	if d <= 0 {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}
	select {
	case <-done:
		return true
	case <-time.After(d):
		return false
	}
}

func New(cfg *Config) *Client {
	c := &Client{
		cfg:     cfg,
		api:     newAPI(cfg),
		status:  newStatusWriter(cfg.StateDir),
		token:   cfg.Token,
		fwKick:  make(chan struct{}, 1),
		pid:     os.Getpid(),
		dnsWait: dnsRestartWait,
	}
	// once a newer kmvpn has taken over, this one must not overwrite its
	// status (the old process of a restart can outlive the new one's start)
	c.status.allow = func() bool { return !c.tookOver.Load() || c.isOwner() }
	return c
}

// SetConfigError records an invalid config: Run still arms the guard and
// pins DNS, shows the error and waits for a restart with fixed settings
// instead of exiting and leaving the LAN direct.
func (c *Client) SetConfigError(err error) { c.configErr = err }

func (c *Client) API() *api.Client { return c.api }

// errSuperseded: a newer kmvpn took over (restart overlap); this one exits
// without touching the guard, DNS or status the new one owns.
var errSuperseded = errors.New("a newer kmvpn took over")

// initRetry is how often startup retries the mainland list / DNS forwarder
// while the LAN stays blocked.
var initRetry = 5 * time.Second

// Run keeps the VPN up until ctx is cancelled. The guard is armed before
// anything else can fail: a startup failure (mainland list, DNS forwarder,
// invalid config) keeps the LAN blocked with the reason on the LuCI page
// and retries, instead of exiting and leaving the LAN direct. A non-nil
// return keeps the guard and DNS pin in place for the procd respawn.
// Shutdown joins the background goroutines (bounded by the shutdown
// budget, beginShutdown) before shutdownGuard removes anything, and the
// join holds no flock: fwWatch's flock section must be able to finish.
func (c *Client) Run(ctx context.Context) (err error) {
	c.status.update(func(s *Status) { *s = Status{State: StateStarting, Since: time.Now().Unix()} })
	bgCtx, cancelBg := context.WithCancel(ctx)
	c.bg.Go(func() { c.statusLoop(bgCtx) })
	// the shutdown budget starts at SIGTERM, not after the session
	// teardown it has to bound
	runDone := make(chan struct{})
	defer func() {
		c.runReturned.Store(true)
		clearExtDeadline()
		close(runDone)
	}()
	go func() {
		select {
		case <-ctx.Done():
			c.beginShutdown()
		case <-runDone:
		}
	}()
	err = c.runLoop(ctx, bgCtx)

	c.beginShutdown()
	cancelBg()
	joinLeft := time.Until(time.Unix(0, c.shutdownStart.Load()).Add(shutdownJoinBudget + 5*time.Second))
	if !c.waitBg(max(joinLeft, 0)) { // fwWatch / list updater / status
		log.Printf("background work did not stop within the shutdown budget; removing the guard anyway")
	}
	// removal phase: shutdownGuard extends the budget once it holds
	// the flock and guardMu (see there)
	shutdownErr := c.shutdownGuard(err != nil)
	if p := c.dns.Load(); p != nil { // switchMode may start or stop it
		p.Close()
	}
	if err != nil {
		// procd restarts kmvpn; the guard stays until the new one
		// takes over, and the page keeps showing why
		c.status.update(func(s *Status) { s.State, s.Message = StateError, err.Error() })
		return err
	}
	c.status.update(func(s *Status) {
		s.State, s.Message, s.KillSwitch, s.DNSRedirect, s.KillSwitchPaused = StateStopped, "", false, false, false
		s.BlockIPv6, s.GuardError, s.DNSError, s.NTPError, s.AccelError, s.AccelOff = false, "", "", "", "", false
		if shutdownErr != nil {
			// the guard or the DNS pin could not be removed:
			// LAN may still be blocked, or dnsmasq still points
			// at a dead forwarder. "kmvpn cleanup" (service_stopped)
			// retries and clears this. LuCI shows it while stopped.
			s.Message, s.GuardError = shutdownErr.Error(), shutdownErr.Error()
		}
	})
	return nil
}

func (c *Client) runLoop(ctx, bgCtx context.Context) error {
	// kill switch / DNS redirect first, for the whole run: the LAN is also
	// covered before the first connection, while reconnecting, and while
	// startup below is still failing. In smart mode the list is not loaded
	// yet, so this first guard blocks everything; it is replaced by the
	// smart one once the list is in. An account problem pauses the kill
	// switch (see pauseKillSwitch).
	c.takeOver()
	// put the rules back after fw3/fw4 rebuilt the firewall, retry a
	// guard / DNS pin that failed (stopped before the guard removal)
	c.bg.Go(func() { c.fwWatch(bgCtx) })

	if err := c.init(ctx); err != nil {
		return err // ctx cancelled, or superseded
	}
	if ctx.Err() != nil {
		return nil
	}

	if c.cfg.CNAutoUpdate() { // does nothing while no list is in use
		c.bg.Go(func() { c.cnUpdateLoop(bgCtx) })
	}

	started, grace := time.Now(), firstConnectGrace()
	backoff := 2 * time.Second
	for ctx.Err() == nil {
		err := c.cycle(ctx)
		if ctx.Err() != nil {
			break
		}
		if errors.Is(err, errSuperseded) {
			return err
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
			if !c.everUp && time.Since(started) >= grace && c.guardKillSwitch() {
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

func (c *Client) guardKillSwitch() bool {
	c.guardMu.Lock()
	defer c.guardMu.Unlock()
	return c.guard.KillSwitch
}

// init loads the mainland list and starts the DNS forwarder, retrying
// while the guard armed by takeOver keeps the LAN blocked. It returns only
// when both are in place, ctx is cancelled, or a newer kmvpn took over.
// The final guard (smart mode: only mainland networks) and the DNS pin are
// armed here; a pin that fails is retried by fwWatch.
func (c *Client) init(ctx context.Context) error {
	armed := false // final guard + pin done (also with a config error)
	for {
		if !c.isOwner() {
			if claim := errText(&c.claimErr); claim != "" {
				// the owner claim failed in takeOver (fwWatch
				// retries it): the guard is armed, so stay
				// blocked with the reason showing instead of
				// exiting as if a newer kmvpn had taken over
				msg := "startup not finished: " + claim
				log.Printf("%s (retry in %s)", msg, initRetry)
				c.setInitError("startup not finished") // claimErr carries the reason; don't show it twice
				c.status.update(func(s *Status) { s.State, s.Message = StateError, "startup not finished" })
				if sleep(ctx, initRetry); ctx.Err() != nil {
					return nil
				}
				continue
			}
			return errSuperseded
		}
		c.cnMu.Lock()
		err := c.loadCN()
		if err == nil {
			err = c.setupDNS()
		}
		c.cnMu.Unlock()
		if err == nil && !armed {
			armed = true
			c.setInitError("")
			c.setDNSError("")
			// replace the provisional all-blocking guard with the real
			// one (smart mode) and pin dnsmasq to the forwarder
			c.cnMu.Lock()
			g := c.guardOptions()
			c.cnMu.Unlock()
			c.guardMu.Lock()
			g.KillSwitch = c.wantKS
			c.guardPending = &g
			c.guardMu.Unlock()
			c.armKillSwitch()
			if c.configErr == nil {
				return nil
			}
		}
		if err == nil {
			err = c.configErr // guard and pin are in place; still do not connect
		}
		c.cnMu.Lock()
		wanted := c.dnsForwarderWanted()
		blocking := c.cfg.KillSwitchOn() || c.cfg.DNSRedirect || c.cfg.BlockIPv6On()
		c.cnMu.Unlock()
		msg := fmt.Sprintf("startup not finished: %v", err)
		if blocking {
			msg = fmt.Sprintf("startup not finished, LAN stays blocked: %v", err)
		}
		if c.configErr != nil {
			msg = fmt.Sprintf("設定錯誤；修正設定或停用服務後 Save & Apply：%v", err)
			if blocking {
				msg = fmt.Sprintf("設定錯誤，區網保持封鎖；修正設定或停用服務後 Save & Apply：%v", err)
			}
		}
		log.Printf("%s (retry in %s)", msg, initRetry)
		c.setInitError(msg)
		if wanted && c.dns.Load() == nil {
			c.setDNSError(msg)
		}
		c.status.update(func(s *Status) { s.State, s.Message = StateError, msg })
		if sleep(ctx, initRetry); ctx.Err() != nil {
			return nil
		}
	}
}

// setInitError / setDNSError publish the red text for LuCI.
func (c *Client) setInitError(msg string) {
	c.guardMu.Lock()
	defer c.guardMu.Unlock()
	c.initErr = msg
	c.publishGuardErrorLocked()
}

func (c *Client) setDNSError(msg string) {
	c.dnsMu.Lock()
	c.dnsErr = msg
	c.dnsMu.Unlock()
	c.status.update(func(s *Status) { s.DNSError = msg })
}

func (c *Client) dnsError() string {
	c.dnsMu.Lock()
	defer c.dnsMu.Unlock()
	return c.dnsErr
}

// errText reads an atomic.Value holding a string error text (lockErr,
// claimErr); the zero value reads as "".
func errText(v *atomic.Value) string {
	s, _ := v.Load().(string)
	return s
}

// guardErrorTextLocked is what LuCI shows as GuardError: every source
// merged, so no source can overwrite another away. Caller holds guardMu.
func (c *Client) guardErrorTextLocked() string {
	var parts []string
	for _, p := range []string{c.guardErr, c.cnErr, c.ensureErr, c.otherErr,
		errText(&c.lockErr), errText(&c.claimErr), c.initErr} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	return strings.Join(parts, "; ")
}

// publishGuardError writes GuardError when it changed.
func (c *Client) publishGuardError() {
	c.guardMu.Lock()
	defer c.guardMu.Unlock()
	c.publishGuardErrorLocked()
}

func (c *Client) publishGuardErrorLocked() string {
	text := c.guardErrorTextLocked()
	if text != c.guardErrShown && c.status.update(func(s *Status) { s.GuardError = text }) {
		c.guardErrShown = text // only once it really landed; fwWatch retries otherwise
	}
	return text
}

// shutdownGuard is Run's exit path. The owner recheck and the removal are
// one flock critical section, so a newer kmvpn that claimed the guard in
// between never has its tables or DNS pin removed by this one. keep (Run
// returned an error) leaves everything blocking for the procd respawn.
// A removal that fails is returned and stays red in the stopped status
// (Run); "kmvpn cleanup" retries it.
func (c *Client) shutdownGuard(keep bool) error {
	c.stopped.Store(true) // queued goroutines must not arm anything again
	unlock, lockErr := c.lockGuard()
	defer unlock()
	if keep || !c.isOwner() || c.cfg.shuttingDown() {
		return nil
	}
	c.guardMu.Lock()
	defer c.guardMu.Unlock()
	// Only now extend the budget to the removal phase: extending it
	// before the flock/guardMu would re-arm the in-flight work the
	// join just gave up on (a fwTick/switchMode still in its command
	// sequence would run on to the full budget holding the flock,
	// and this removal would be the one to run out). Work still
	// holding either lock keeps the join deadline and finishes fast.
	if start := c.shutdownStart.Load(); start != 0 {
		setExtDeadline(time.Unix(0, start).Add(shutdownBudget))
	}
	var errs []error
	if lockErr != nil {
		errs = append(errs, lockErr) // removed without the lock: say so
	}
	// DNS first: the hook restarts dnsmasq, which takes seconds on some
	// routers, and the LAN must stay blocked until it is done. Unknown
	// state counts as pinned: a stale pin must not survive the stop.
	c.dnsMu.Lock()
	known, have := c.dnsKnown, c.dnsHave
	c.dnsWant = ""
	c.dnsMu.Unlock()
	if !known || have != "" {
		if err := c.setDNS("", false); err != nil {
			log.Printf("dns pin not lifted on stop: %v (cleanup retries)", err)
			errs = append(errs, fmt.Errorf("dnsmasq not restored on stop: %w", err))
		} else {
			c.dnsMu.Lock()
			c.dnsHave, c.dnsKnown = "", true
			c.dnsMu.Unlock()
			c.dnsPinned.Store(false)
			c.setDNSError("")
		}
	}
	if err := c.firewall().guardRemove(); err != nil {
		log.Printf("guard not removed on stop: %v (cleanup retries)", err)
		errs = append(errs, fmt.Errorf("guard not removed on stop: %w", err))
	}
	if err := restoreAccel(c.cfg); err != nil {
		errs = append(errs, fmt.Errorf("hardware acceleration not restored on stop: %w", err))
	}
	_ = os.Remove(c.fwBackendFile())
	return errors.Join(errs...)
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
	_ = saveToken(c.cfg.StateDir, a.Token)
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
		for i := 0; len(out) < maxCandidates; i++ {
			added := false
			for _, s := range servers {
				if p := protos(s); i < len(p) && len(out) < maxCandidates {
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
				if len(out) < maxCandidates {
					out = append(out, candidate{s, p})
				}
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
	if c.tookOver.Load() && !c.isOwner() {
		return errSuperseded
	}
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
	if time.Since(c.quotaAt) >= quotaEvery {
		// own API client: c.api is not safe for concurrent use
		c.quotaAt = time.Now()
		go FetchQuota(ctx, newAPI(c.cfg), c.cfg, c.token)
	}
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

	tries, loginTimeout := loginParams(av)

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
			if wait := c.changeServerWait(time.Now()); wait > 0 {
				log.Printf("server keeps asking to change server; waiting %s", wait.Round(time.Second))
				sleep(ctx, wait)
			}
			c.lastChange = time.Now()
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

// loginParams is CheckAvailable's TryTimes/Timeout with the defaults
// (3 tries, 1 s) and the caps above applied.
func loginParams(av api.Available) (tries int, timeout time.Duration) {
	tries, timeout = 3, time.Second
	if av.TryTimes > 0 {
		tries = min(av.TryTimes, maxTryTimes)
	}
	if av.Timeout > 0 {
		// clamp the milliseconds first: a huge Timeout multiplied into a
		// Duration overflows to a negative wait that is already over
		timeout = time.Duration(min(av.Timeout, int(maxLoginWait/time.Millisecond))) * time.Millisecond
	}
	return
}

// changeServerWait is how long a SHOULD_CHANGE_SERVER restart must wait
// to keep changeServerMin between them (0 for the first, or after a
// session that stayed up).
func (c *Client) changeServerWait(now time.Time) time.Duration {
	if c.lastChange.IsZero() {
		return 0
	}
	return max(changeServerMin-now.Sub(c.lastChange), 0)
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

	if ctx.Err() != nil {
		res.err = ctx.Err()
		return
	}
	conn, err := tunnel.Dial(cand.protocol, cand.server.ServerIP, port, dialTimeout)
	if err != nil {
		res.err = err
		return
	}
	defer conn.Close()
	// shutting down closes the connection at once, so a login wait (or
	// the packet loop) does not sit out its timeout first
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			conn.Close()
		case <-done:
		}
	}()

	li, err := c.login(ctx, conn, memberIP, tries, loginTimeout)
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
	defer c.downUp(up)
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

func (c *Client) login(ctx context.Context, conn tunnel.Conn, memberIP string, tries int, timeout time.Duration) (proto.LoginInfo, error) {
	payload := proto.LoginPayload(uint32(c.cfg.Account), byte(c.cfg.ClientType), c.token, memberIP)
	var lastErr error = errors.New("登入逾時")
	for t := 0; t < tries; t++ {
		if ctx.Err() != nil {
			return proto.LoginInfo{}, ctx.Err()
		}
		if err := conn.SendCommand(proto.CmdLogin, payload); err != nil {
			return proto.LoginInfo{}, err
		}
		deadline := time.Now().Add(timeout)
		for {
			_, msg, err := conn.Receive(deadline)
			if err != nil {
				if ctx.Err() != nil {
					return proto.LoginInfo{}, ctx.Err()
				}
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
// old, and every rateEvery seconds adds a rate sample to the chart
// history, so LuCI shows the last 3 minutes as soon as the page opens.
// It writes only when a counter changed or the history still has
// traffic in it: an idle tunnel does not rewrite the file for ever, and
// the default state dir is tmpfs (/var/run/kmvpn), not flash.
func (c *Client) statusLoop(ctx context.Context) {
	c.rateAt = time.Now()
	c.syncCounters(false)
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for n := 1; ; n++ {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.syncCounters(n%rateEvery == 0)
		}
	}
}

func (c *Client) syncCounters(sample bool) {
	rx, tx := c.rx.Load(), c.tx.Load()
	// nothing to draw before the first connection; after it, a drop
	// shows as zeroes
	st := c.status.snapshot()
	rec := sample && (st.State == StateConnected || len(st.Rate) > 0)
	var p [2]uint64
	if sample {
		// the real time between samples: a busy router can miss ticks
		dt := time.Since(c.rateAt).Seconds()
		p = [2]uint64{uint64(float64(rx-c.rateRx) / dt), uint64(float64(tx-c.rateTx) / dt)}
		c.rateAt, c.rateRx, c.rateTx = time.Now(), rx, tx
	}
	if rec && p == [2]uint64{} {
		c.rateZeros++
	} else if rec {
		c.rateZeros = 0
	}
	if rx == c.lastRx && tx == c.lastTx && (!rec || c.rateZeros > ratePoints) {
		return
	}
	c.lastRx, c.lastTx = rx, tx
	c.status.update(func(s *Status) {
		s.RxBytes, s.TxBytes = rx, tx
		if rec { // a fresh slice, as update may throw this copy away
			s.Rate = append(s.Rate[max(0, len(s.Rate)-ratePoints+1):len(s.Rate):len(s.Rate)], p)
		}
	})
}

// forward moves packets until the connection dies. It reports whether the
// server asked us to change server.
func (c *Client) forward(ctx context.Context, conn tunnel.Conn, tun *netcfg.Tun) (bool, error) {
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
	probes := 0
	for {
		select {
		case err := <-upErr:
			return false, fmt.Errorf("tun→server: %w", err)
		default:
		}
		wait := idleProbeAfter
		if probes > 0 {
			wait = probeTimeout
		}
		pkt, msg, err := conn.Receive(time.Now().Add(wait))
		if err != nil {
			if ctx.Err() != nil {
				return false, nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				if probes == maxProbes {
					return false, errors.New("伺服器無回應（測速逾時）")
				}
				probes++
				c.speedSeq++
				if err := conn.SendCommand(proto.CmdTestSpeed, proto.SpeedTestPayload(c.speedSeq)); err != nil {
					return false, err
				}
				continue
			}
			return false, err
		}
		probes = 0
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
			u.downLocked() // cnMu already held here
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
	limitBatch(rb)

	// keep the tunnel itself on the WAN
	hr := netcfg.Route{Dst: hostNet(serverIP), Gateway: wan.Gateway, Dev: wan.Dev}
	if err := rb.Add(hr); err != nil {
		return nil, fmt.Errorf("route %s: %w", hr, err)
	}
	u.hostRoute = &hr

	if c.cfg.Mode == "smart" && c.cn == nil {
		return nil, errors.New("mainland list not loaded")
	}
	var routes []netcfg.Route
	add := func(n *net.IPNet) { routes = append(routes, netcfg.Route{Dst: n, Dev: tun.Name}) }
	for _, n := range modeNets(c.cfg.Mode, c.cn, serverIP) {
		add(n)
	}
	if r := dnsHostRoute(li.DNS, serverIP); r != nil {
		add(r)
	}
	var failedNets []*net.IPNet
	for i, r := range routes {
		if err := rb.Add(r); err != nil {
			if len(failedNets) < 3 {
				log.Printf("route %s: %v", r, err)
			}
			failedNets = append(failedNets, r.Dst)
			if errors.Is(err, netcfg.ErrBatchTimeout) {
				// the batch is aborted: the rest count as failed
				// without each waiting for its own ACK timeout
				for _, r := range routes[i+1:] {
					failedNets = append(failedNets, r.Dst)
				}
				break
			}
		}
	}
	if len(failedNets) == len(routes) {
		return nil, errors.New("無法加入任何路由")
	}
	log.Printf("%s up, %s mode, %d routes (%d failed), wan=%s", tun.Name, c.cfg.Mode, len(routes), len(failedNets), wan)

	// NTP rules, the hook and the DNS pointing are shared with a possible
	// newer kmvpn: one flock section, and only while this one owns them
	unlock, _ := c.lockGuard()
	defer unlock()
	if !c.isOwner() || c.stopped.Load() {
		return nil, errSuperseded
	}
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
	_ = c.runHook("up", u.env) // logged; the tunnel works without it
	u.pointDNSLocked()
	ok = true
	c.up = u
	if len(failedNets) > 0 {
		// part of the list is missing: pending + red text, fwWatch
		// retries it like a failed list update instead of forgetting it
		c.cnPending = &cnRoutePending{up: u, add: failedNets}
		c.setCNRouteErr(fmt.Sprintf("路由加入失敗（%d 條），將自動重試", len(failedNets)))
	} else {
		c.clearCNRoutePendingLocked() // the full list is installed now
	}
	// connections that went direct before (and were taken over by the
	// hardware) get routed again: into the tunnel now
	c.flushAccel("tunnel up")
	return u, nil
}

// dnsServer is what dnsmasq should forward to while the tunnel is up.
func (u *upState) dnsServer() string {
	switch {
	case u.c.dns.Load() != nil:
		return u.c.dnsListenServer()
	case u.c.cfg.DNSMode() == "vpn" && !u.vpnDNS.Equal(net.IPv4zero):
		return u.vpnDNS.String()
	}
	return ""
}

// pinWanted: dnsmasq stays on the forwarder for the whole run (kill
// switch on, forwarder needed, not paused). The caller holds cnMu or
// guardMu, which is what serializes cfg.Mode reads (dnsForwarderWanted).
func (c *Client) pinWanted() bool {
	return c.cfg.KillSwitchOn() && c.dnsForwarderWanted() && !c.pinPaused.Load()
}

func (c *Client) setDNSWant(want string) {
	c.dnsMu.Lock()
	c.dnsWant = want
	c.dnsMu.Unlock()
}

// pointDNS points the forwarder at the VPN's DNS, and dnsmasq at what the
// mode needs (the forwarder itself while the kill switch pins it there).
// The caller holds the guard flock (bringUp); switchMode, which also
// holds guardMu, calls pointDNSGuardLocked. A failure is red and
// fwWatch retries it (reconcilePinLocked), tunnel up or down.
func (u *upState) pointDNSLocked() {
	u.c.guardMu.Lock()
	defer u.c.guardMu.Unlock()
	u.pointDNSGuardLocked()
}

func (u *upState) pointDNSGuardLocked() {
	if p := u.c.dns.Load(); p != nil {
		p.SetVPNDNS(u.vpnDNS.String())
	}
	want := u.dnsServer()
	if u.c.pinWanted() {
		want = u.c.dnsListenServer()
	}
	u.c.setDNSWant(want)
	u.c.reconcilePinLocked()
}

// downUp tears a tunnel down under cnMu, the same lock bringUp and
// switchMode hold, so a mode switch or a list update cannot slip in
// between unregistering c.up and clearing the DNS pin / forwarder and
// then have this teardown undo its work (or the other way round).
func (c *Client) downUp(u *upState) {
	c.cnMu.Lock()
	defer c.cnMu.Unlock()
	if c.up == u {
		c.up = nil
	}
	u.downLocked()
}

// down is downUp for a tunnel that was never registered (tests).
func (u *upState) down() { u.c.downUp(u) }

// downLocked is downUp with cnMu already held (bringUp's failure path).
// Lock order cnMu -> guard flock -> guardMu, like bringUp/switchMode.
// stopped does not skip the teardown: this is the session's own tunnel,
// shutdownGuard runs only after runLoop returns and the background join,
// and it removes the pin/guard itself; a superseded process (not the
// owner) must not move the shared DNS/NTP state.
func (u *upState) downLocked() {
	if u.c.cnPending != nil && u.c.cnPending.up == u {
		u.c.clearCNRoutePendingLocked() // its routes die with the tunnel
	}
	// DNS and NTP state are shared with a possible newer kmvpn: only the
	// owner may move them, in one flock section
	unlock, _ := u.c.lockGuard()
	if u.c.isOwner() {
		if u.env != nil {
			_ = u.c.runHook("down", u.env)
		}
		u.c.guardMu.Lock()
		if !u.c.pinWanted() {
			// back to the normal upstream (no kill switch pin); a
			// failure is red and fwWatch retries it, never silently
			// on the ISP's DNS while the tunnel was up
			u.c.setDNSWant("")
			u.c.reconcilePinLocked()
		}
		u.c.guardMu.Unlock()
		if u.ntpBypass {
			if err := ntpBypassDown(u.c.firewall()); err != nil {
				log.Printf("ntp bypass not removed: %v", err)
				u.c.status.update(func(s *Status) { s.NTPError = err.Error() })
			}
		}
	}
	unlock()
	if p := u.c.dns.Load(); p != nil {
		p.SetVPNDNS("")
	}
	// routes through the device disappear with it
	if u.tun != nil {
		u.tun.Close()
	}
	if u.hostRoute != nil {
		if rb, err := netcfg.NewRouteBatch(); err == nil {
			limitBatch(rb)
			_ = rb.Del(*u.hostRoute)
			rb.Close()
		}
	}
}

// dnsListenServer is the forwarder's address in dnsmasq syntax.
func (c *Client) dnsListenServer() string {
	return strings.Replace(c.cfg.DNSListen, ":", "#", 1)
}

// setDNS makes dnsmasq forward to server ("" = back to the normal
// upstream). force restarts dnsmasq even when the snippet is already
// right (it does not answer: hook.sh).
func (c *Client) setDNS(server string, force bool) error {
	env := []string{"DNS_SERVER=" + server}
	if force {
		env = append(env, "DNS_FORCE=1")
	}
	return c.runHook("dns", env)
}

// dnsHostRoute is the tunnel host route for the VPN's DNS, or nil when
// there is none to add: no DNS, or the DNS is the server itself, whose
// address must stay on the WAN (the host route in bringUp) — a tunnel
// route for it would replace that and cut the tunnel's own traffic off,
// and reconnecting would loop the same way.
func dnsHostRoute(dns, serverIP net.IP) *net.IPNet {
	if d := dns.To4(); d != nil && !d.Equal(net.IPv4zero) && !d.Equal(serverIP) {
		return hostNet(d)
	}
	return nil
}

func hostNet(ip net.IP) *net.IPNet {
	return &net.IPNet{IP: ip.To4(), Mask: net.CIDRMask(32, 32)}
}

// armKillSwitch installs the guard table (kill switch and/or DNS redirect)
// and pins dnsmasq to the forwarder; called at start and after each login,
// so a kill switch paused by an account error comes back.
func (c *Client) armKillSwitch() {
	unlock, _ := c.lockGuard()
	defer unlock()
	if !c.isOwner() || c.stopped.Load() {
		return // a newer kmvpn owns the guard now, or this one stopped
	}
	c.armLocked()
	c.retryOtherFirewall()
}

// armLocked is armKillSwitch with the guard flock held (takeOver).
func (c *Client) armLocked() {
	c.guardMu.Lock()
	defer c.guardMu.Unlock()
	if c.stopped.Load() {
		return // shutting down: do not put the guard back
	}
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
	// dnsmasq -> forwarder until kmvpn stops; while the tunnel is down the
	// forwarder answers from the foreign DNS, never the ISP's. Without a
	// pin (kill switch off, or dns=none), a start still reconciles once:
	// a previous kmvpn may have left dnsmasq pinned to a dead forwarder.
	// Later arms leave the tunnel's pointing alone.
	c.pinPaused.Store(false)
	if c.pinWanted() {
		c.setDNSWant(c.dnsListenServer())
	} else {
		c.dnsMu.Lock()
		known := c.dnsKnown
		c.dnsMu.Unlock()
		if !known {
			c.setDNSWant("")
		}
	}
	c.reconcilePinLocked()
	text := c.guardErrorTextLocked()
	if c.status.update(func(s *Status) {
		s.ChosenMode = c.cfg.ChosenMode
		s.Mode, s.KillSwitch, s.DNSRedirect, s.KillSwitchPaused = c.cfg.Mode, c.guard.KillSwitch, c.guard.DNSRedirect, false
		s.BlockIPv6 = c.guard.BlockIPv6
		s.GuardError = text
		s.DNSError = c.dnsError()
	}) {
		c.guardErrShown = text
	}
}

// reconcilePinLocked moves dnsmasq to dnsWant when it is not confirmed
// there: the state is unknown (start, a failed hook), the want changed,
// or dnsmasq does not answer where it points. The caller holds the guard
// flock and guardMu. A failure stays red and fwWatch retries it every
// tick; dnsmasq is never believed moved on a failed hook, and a dead
// dnsmasq is restarted (DNS_FORCE), not just reported.
func (c *Client) reconcilePinLocked() {
	c.dnsMu.Lock()
	want, have, known, dnsErrText := c.dnsWant, c.dnsHave, c.dnsKnown, c.dnsErr
	c.dnsMu.Unlock()
	dead := strings.HasPrefix(dnsErrText, "dnsmasq does not answer")
	if known && have == want && !dead {
		c.maybeReleaseHoldLocked()
		return
	}
	if want == c.dnsListenServer() && c.dns.Load() == nil {
		return // forwarder not up yet; init shows why, arm retries
	}
	if want == "" && c.guard.KillSwitch && c.pinPaused.Load() {
		return // pause has not lifted the kill switch yet; unpinning
		// to the ISP's DNS while it still blocks would leak. fwWatch
		// retries after retryGuard lifts it.
	}
	if dead && c.dnsWait > 0 && dnsAnswers() {
		c.setDNSError("") // dnsmasq came back by itself
		c.maybeReleaseHoldLocked()
		return
	}
	force := known && have == want && dead
	if err := c.setDNS(want, force); err != nil {
		c.dnsMu.Lock()
		c.dnsKnown = false
		c.dnsMu.Unlock()
		// dnsPinned keeps the last confirmed state: a failed unpin
		// leaves dnsmasq on the forwarder, a failed pin leaves it off
		c.dnsPinned.Store(have == c.dnsListenServer())
		switch want {
		case c.dnsListenServer():
			c.setDNSError("dnsmasq not pinned to the DNS forwarder, LAN DNS may use the ISP resolver: " + err.Error())
		case "":
			c.setDNSError("dnsmasq not restored to the normal upstream: " + err.Error())
		default:
			c.setDNSError("dnsmasq not pointed at " + want + ": " + err.Error())
		}
		return
	}
	c.dnsMu.Lock()
	c.dnsHave, c.dnsKnown = want, true
	c.dnsMu.Unlock()
	c.dnsPinned.Store(want == c.dnsListenServer())
	// with no hook configured nothing was restarted, so there is
	// nothing to wait for (and dnsmasq is not kmvpn's to revive)
	if c.cfg.Hook == "" || waitDNS(c.dnsWait) {
		c.setDNSError("")
	} else {
		c.setDNSError("dnsmasq does not answer after being pointed at " + orDash(want))
	}
	c.maybeReleaseHoldLocked()
}

// pauseKillSwitch lifts the kill switch and gives the LAN its normal DNS
// back; the DNS redirect (if enabled) stays.
func (c *Client) pauseKillSwitch() {
	unlock, _ := c.lockGuard()
	defer unlock()
	if !c.isOwner() || c.stopped.Load() {
		return
	}
	c.guardMu.Lock()
	defer c.guardMu.Unlock()
	if c.stopped.Load() || !c.wantKS {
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
	c.pinPaused.Store(true)
	c.setDNSWant("")
	c.reconcilePinLocked() // unpins only once the guard above really lifted
	text := c.guardErrorTextLocked()
	if c.status.update(func(s *Status) {
		s.KillSwitch, s.KillSwitchPaused = c.guard.KillSwitch, true
		s.GuardError = text
		s.DNSError = c.dnsError()
	}) {
		c.guardErrShown = text
	}
}
