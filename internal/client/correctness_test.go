package client

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/p84183/km-openwrt/internal/api"
	"github.com/p84183/km-openwrt/internal/cnip"
	"github.com/p84183/km-openwrt/internal/dnsproxy"
	"github.com/p84183/km-openwrt/internal/netcfg"
)

// eth0 twice with eth1 missing is the right jump count but the wrong
// jumps: jumpsOK must count per key, or eth1 stays unguarded.
func TestJumpsOKPerKey(t *testing.T) {
	p := iptGuardPlan(guardOptions{LAN: []string{"eth0", "eth1"}, Tun: "kmvpn0", KillSwitch: true})
	save := func(ins ...string) iptLoaded {
		var b strings.Builder
		b.WriteString("*filter\n:FORWARD DROP [0:0]\n:kmvpn_guard - [0:0]\n")
		for _, in := range ins {
			fmt.Fprintf(&b, "-A FORWARD -i %s -j kmvpn_guard\n", in)
		}
		b.WriteString("COMMIT\n")
		return parseIptSave(b.String(), false)
	}
	for _, tc := range []struct {
		ins  []string
		want bool
	}{
		{[]string{"eth0", "eth1"}, true},
		{[]string{"eth1", "eth0"}, true},
		{[]string{"eth0", "eth0"}, false}, // eth1 missing, eth0 twice
		{[]string{"eth0"}, false},
		{[]string{"eth0", "eth1", "eth1"}, false},
		{[]string{"eth0", "eth2"}, false},
		{nil, false},
	} {
		if got := jumpsOK(p, save(tc.ins...), false, "filter", "FORWARD", guardOwned); got != tc.want {
			t.Errorf("jumps %v: jumpsOK=%v, want %v", tc.ins, got, tc.want)
		}
	}
}

// The VPN's DNS being the server itself must not get a tunnel host
// route: it would replace the WAN host route and cut the tunnel off.
func TestDNSHostRoute(t *testing.T) {
	server := net.IPv4(203, 0, 113, 7)
	for _, tc := range []struct {
		dns  string
		want string
	}{
		{"203.0.113.7", ""}, // == server: stays on the WAN
		{"223.5.5.5", "223.5.5.5/32"},
		{"0.0.0.0", ""},
		{"", ""},
	} {
		var dns net.IP
		if tc.dns != "" {
			dns = net.ParseIP(tc.dns)
		}
		got := dnsHostRoute(dns, server)
		if (got == nil) != (tc.want == "") || got != nil && got.String() != tc.want {
			t.Errorf("dns %q: route %v, want %q", tc.dns, got, tc.want)
		}
	}
}

// A mainland list update adds the new routes before deleting the old
// ones; a failed add deletes nothing, stays pending with red text, and
// the retry (fwWatch) finishes it and clears the text.
func TestApplyCNAddBeforeDeletePendingRetry(t *testing.T) {
	dir := t.TempDir()
	c := testClient()
	c.cfg.Mode, c.cfg.StateDir, c.cfg.Hook = "smart", dir, ""
	c.status = newStatusWriter(dir)
	c.cn, _ = cnip.Parse(strings.NewReader("1.0.1.0/24\n1.0.2.0/24\n"))
	up := &upState{c: c, serverIP: net.IPv4(9, 9, 9, 9), tun: &netcfg.Tun{Name: "kmvpn0"}}
	c.setUp(up)

	var calls []string
	failAdd, failDel := 0, 0
	defer func(f func(string, []*net.IPNet, []*net.IPNet) (int, error)) { changeRoutes = f }(changeRoutes)
	changeRoutes = func(_ string, add, del []*net.IPNet) (int, error) {
		calls = append(calls, fmt.Sprintf("add%v del%v", add, del))
		if len(add) > 0 && failAdd > 0 {
			failAdd--
			return 1, nil
		}
		if len(del) > 0 && failDel > 0 {
			failDel--
			return 1, nil
		}
		return 0, nil
	}
	list := func(s string) *cnip.List { l, _ := cnip.Parse(strings.NewReader(s)); return l }

	// add fails: nothing is deleted, pending + red text
	failAdd = 1
	c.applyCN(list("1.0.2.0/24\n1.0.8.0/21\n"))
	if len(calls) != 1 || !strings.Contains(calls[0], "add[1.0.8.0/21] del[]") {
		t.Fatalf("calls after failed add: %v", calls)
	}
	if c.cnPending == nil || len(c.cnPending.add) != 1 || len(c.cnPending.del) != 1 {
		t.Fatalf("pending: %+v", c.cnPending)
	}
	if st := readStatus(t, dir); !strings.Contains(st.GuardError, "舊路由保留") {
		t.Fatalf("red text: %+v", st)
	}
	// retry: add first, then delete, pending and red text cleared
	calls = nil
	c.retryCNRoutes()
	if len(calls) != 2 || !strings.Contains(calls[0], "add[1.0.8.0/21]") || !strings.Contains(calls[1], "del[1.0.1.0/24]") {
		t.Fatalf("retry calls: %v", calls)
	}
	if c.cnPending != nil || readStatus(t, dir).GuardError != "" {
		t.Fatalf("pending/red text left: %+v %q", c.cnPending, readStatus(t, dir).GuardError)
	}

	// delete fails: pending holds only the delete
	failDel = 1
	c.applyCN(list("1.0.8.0/21\n"))
	if c.cnPending == nil || len(c.cnPending.add) != 0 || len(c.cnPending.del) != 1 {
		t.Fatalf("pending after failed delete: %+v", c.cnPending)
	}
	if st := readStatus(t, dir); !strings.Contains(st.GuardError, "刪除失敗") {
		t.Fatalf("red text: %+v", st)
	}
	c.retryCNRoutes()
	if c.cnPending != nil || readStatus(t, dir).GuardError != "" {
		t.Fatal("delete retry did not clear pending/red text")
	}

	// a newer list while a change is pending merges instead of
	// forgetting the outstanding add
	failAdd = 1
	c.applyCN(list("1.0.8.0/21\n36.0.0.0/8\n")) // add 36/8 fails
	calls = nil
	c.applyCN(list("1.0.8.0/21\n36.0.0.0/8\n39.0.0.0/8\n")) // 36/8 in both lists now
	if len(calls) == 0 || !strings.Contains(calls[0], "36.0.0.0/8") || !strings.Contains(calls[0], "39.0.0.0/8") {
		t.Fatalf("merged add lost the pending route: %v", calls)
	}
	if c.cnPending != nil {
		t.Fatalf("pending left: %+v", c.cnPending)
	}
}

// After shutdown begins, nothing installs the guard, DNS or routes back.
func TestStoppedInstallsNothing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	dir, _ := fakeNft(t)
	c := testClient()
	c.cfg.Mode, c.cfg.StateDir, c.cfg.Hook, c.cfg.DNS = "smart", dir, "", "none"
	c.status = newStatusWriter(dir)
	c.cn, _ = cnip.Parse(strings.NewReader("1.0.1.0/24\n"))
	c.guard, c.wantKS = c.guardOptions(), true
	c.armKillSwitch()
	_ = os.Remove(filepath.Join(dir, "log"))

	c.stopped.Store(true)
	c.pauseKillSwitch()
	c.guardPending = &guardOptions{LAN: []string{"br-lan"}, Tun: "kmvpn0", KillSwitch: true}
	c.retryGuard()
	c.armKillSwitch()
	l, _ := cnip.Parse(strings.NewReader("36.0.0.0/8\n"))
	c.applyCN(l)
	if err := c.chooseMode("global", "global"); err == nil {
		t.Fatal("mode switch after shutdown accepted")
	}
	c.ReloadCN()
	if b, _ := os.ReadFile(filepath.Join(dir, "log")); len(b) != 0 {
		t.Fatalf("guard reinstalled after shutdown:\n%s", b)
	}
	if c.cn == l {
		t.Fatal("list applied after shutdown")
	}
}

// downUp holds cnMu for the whole teardown (like bringUp/switchMode)
// and unregisters the tunnel.
func TestDownUpHoldsCnMu(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	dir := t.TempDir()
	started := filepath.Join(dir, "started")
	hook := filepath.Join(dir, "hook.sh")
	_ = os.WriteFile(hook, []byte("#!/bin/sh\ntouch "+started+"\nsleep 0.3\n"), 0o755)
	c := testClient()
	c.cfg.StateDir, c.cfg.Hook = dir, hook
	up := &upState{c: c, serverIP: net.IPv4(9, 9, 9, 9),
		tun: &netcfg.Tun{Name: "kmvpn0"}, env: []string{"DEVICE=kmvpn0"}}
	c.setUp(up)
	done := make(chan struct{})
	go func() { c.downUp(up); close(done) }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(started); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("down hook never ran")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if c.cnMu.TryLock() {
		c.cnMu.Unlock()
		t.Fatal("cnMu free during teardown: a mode switch could slip in")
	}
	<-done
	if c.up != nil {
		t.Fatalf("up %v after teardown", c.up)
	}
}

// Server-supplied login parameters and the candidate list are capped.
func TestServerParameterCaps(t *testing.T) {
	for _, tc := range []struct {
		av        api.Available
		tries     int
		timeoutMs int
	}{
		{api.Available{}, 3, 1000},
		{api.Available{TryTimes: 2, Timeout: 800}, 2, 800},
		{api.Available{TryTimes: 100000, Timeout: 3600000}, maxTryTimes, 5000},
		// a Timeout near int64 max must clamp, not overflow the
		// Duration multiplication into a negative, already-over wait
		{api.Available{TryTimes: 1 << 60, Timeout: 1 << 62}, maxTryTimes, 5000},
		{api.Available{TryTimes: -5, Timeout: -1}, 3, 1000},
	} {
		tries, timeout := loginParams(tc.av)
		if tries != tc.tries || int(timeout/time.Millisecond) != tc.timeoutMs {
			t.Errorf("%+v: tries %d timeout %s", tc.av, tries, timeout)
		}
	}
	c := testClient()
	var servers []api.Server
	for i := 0; i < 500; i++ {
		servers = append(servers, api.Server{LineServerID: i, ServerIP: "1.2.3.4", ProtocolPriority: "udp,tcp,udp,tcp"})
	}
	for _, prio := range []int{0, 1} {
		if got := c.candidates(api.Available{Servers: servers, ServerPriority: prio}); len(got) != maxCandidates {
			t.Errorf("priority %d: %d candidates, want cap %d", prio, len(got), maxCandidates)
		}
	}
	// SHOULD_CHANGE_SERVER restarts are spaced, the first is not delayed
	now := time.Now()
	if w := c.changeServerWait(now); w != 0 {
		t.Errorf("first change-server wait %s", w)
	}
	c.lastChange = now
	if w := c.changeServerWait(now.Add(time.Second)); w != changeServerMin-time.Second {
		t.Errorf("second change-server wait %s", w)
	}
	if w := c.changeServerWait(now.Add(changeServerMin)); w != 0 {
		t.Errorf("spaced change-server wait %s", w)
	}
	// login honours a cancelled context at once
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.login(ctx, nil, "", 3, time.Second); err != context.Canceled {
		t.Errorf("login with cancelled ctx: %v", err)
	}
}

// External commands time out and their output is capped.
func TestRunExternalTimeoutAndCap(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	oldTimeout, oldMax := extCmdTimeout, extCmdMaxOut
	defer func() { extCmdTimeout, extCmdMaxOut = oldTimeout, oldMax }()
	extCmdTimeout, extCmdMaxOut = 200*time.Millisecond, 1024
	start := time.Now()
	if _, err := runExternal("", "sh", "-c", "sleep 5"); err == nil || !strings.Contains(err.Error(), "not finished") {
		t.Fatalf("sleeping command: %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("timeout did not bound the command")
	}
	// over the cap is an error, not a truncated half-truth, and the
	// error carries only an excerpt, not the whole capped output
	out, err := runExternal("", "sh", "-c", "yes kmvpn | head -c 100000")
	if err == nil || !strings.Contains(err.Error(), "output over") || len(out) > extCmdMaxOut {
		t.Fatalf("output cap: %d bytes, err %v", len(out), err)
	}
	if len(err.Error()) > 1024 {
		t.Fatalf("error carries %d bytes of output", len(err.Error()))
	}
	// a command failing with lots of output: same excerpt bound
	if _, err := runExternal("", "sh", "-c", "yes kmvpn | head -c 100000; exit 1"); err == nil || len(err.Error()) > 1024 {
		t.Fatalf("failing command error: %v", err)
	}
	if out, err := runExternal("hello", "cat"); err != nil || out != "hello" {
		t.Fatalf("stdin: %q %v", out, err)
	}
}

// In global mode a list update only feeds split DNS: it must not touch
// the redundant mainland routes or light a false red text. A pending
// change from smart mode still merges, so no stale route survives.
func TestApplyCNGlobalMode(t *testing.T) {
	dir := t.TempDir()
	c := testClient()
	c.cfg.Mode, c.cfg.StateDir, c.cfg.Hook = "global", dir, ""
	c.status = newStatusWriter(dir)
	c.cn, _ = cnip.Parse(strings.NewReader("1.0.1.0/24\n"))
	up := &upState{c: c, serverIP: net.IPv4(9, 9, 9, 9), tun: &netcfg.Tun{Name: "kmvpn0"}}
	c.setUp(up)
	var calls []string
	defer func(f func(string, []*net.IPNet, []*net.IPNet) (int, error)) { changeRoutes = f }(changeRoutes)
	changeRoutes = func(_ string, add, del []*net.IPNet) (int, error) {
		calls = append(calls, fmt.Sprintf("add%v del%v", add, del))
		return 0, nil
	}
	list := func(s string) *cnip.List { l, _ := cnip.Parse(strings.NewReader(s)); return l }

	c.applyCN(list("1.0.2.0/24\n"))
	if len(calls) != 0 || c.cnPending != nil || c.cnErr != "" {
		t.Fatalf("global list update touched routes: calls %v pending %+v red %q", calls, c.cnPending, c.cnErr)
	}
	if len(c.cn.Nets) != 1 || c.cn.Nets[0].String() != "1.0.2.0/24" {
		t.Fatalf("list not updated for split DNS: %v", c.cn.Nets)
	}

	// with a pending change outstanding the diff merges and applies
	pending, _ := cnip.Parse(strings.NewReader("1.0.8.0/21\n"))
	c.cnPending = &cnRoutePending{up: up, add: pending.Nets}
	c.applyCN(list("1.0.2.0/24\n39.0.0.0/8\n"))
	if len(calls) == 0 || !strings.Contains(calls[0], "1.0.8.0/21") || !strings.Contains(calls[0], "39.0.0.0/8") {
		t.Fatalf("pending not merged in global mode: %v", calls)
	}
	if c.cnPending != nil {
		t.Fatalf("pending left: %+v", c.cnPending)
	}
}

// The pending merge crosses both ways: an add the new list dropped is
// not added, a delete the new list wants back is not deleted.
func TestApplyCNMergeCross(t *testing.T) {
	dir := t.TempDir()
	c := testClient()
	c.cfg.Mode, c.cfg.StateDir, c.cfg.Hook = "smart", dir, ""
	c.status = newStatusWriter(dir)
	c.cn, _ = cnip.Parse(strings.NewReader("1.0.1.0/24\n1.0.2.0/24\n"))
	up := &upState{c: c, serverIP: net.IPv4(9, 9, 9, 9), tun: &netcfg.Tun{Name: "kmvpn0"}}
	c.setUp(up)
	var calls []string
	fail := true
	defer func(f func(string, []*net.IPNet, []*net.IPNet) (int, error)) { changeRoutes = f }(changeRoutes)
	changeRoutes = func(_ string, add, del []*net.IPNet) (int, error) {
		calls = append(calls, fmt.Sprintf("add%v del%v", add, del))
		if fail && len(add) > 0 {
			return 1, nil
		}
		return 0, nil
	}
	list := func(s string) *cnip.List { l, _ := cnip.Parse(strings.NewReader(s)); return l }

	// add 1.0.8.0/21 fails, delete of 1.0.1.0/24 stays pending behind it
	c.applyCN(list("1.0.2.0/24\n1.0.8.0/21\n"))
	if c.cnPending == nil {
		t.Fatal("no pending after failed add")
	}
	// the next list drops 1.0.8.0/21 again and wants 1.0.1.0/24 back:
	// the pending add must not run (deleting 1.0.8.0/21 is fine, part
	// of it may have landed), and 1.0.1.0/24 is added, not deleted
	fail = false
	calls = nil
	c.applyCN(list("1.0.1.0/24\n1.0.2.0/24\n"))
	joined := strings.Join(calls, " ")
	if !strings.Contains(joined, "add[1.0.1.0/24]") || strings.Contains(joined, "add[1.0.8.0/21]") ||
		strings.Contains(joined, "del[1.0.1.0/24]") {
		t.Fatalf("crossed merge applied the wrong routes: %v", calls)
	}
	if c.cnPending != nil || readStatus(t, dir).GuardError != "" {
		t.Fatalf("pending/red text left: %+v %q", c.cnPending, readStatus(t, dir).GuardError)
	}
}

// A pending change belongs to its tunnel: after a reconnect the retry
// drops it instead of applying it to the new tunnel.
func TestRetryCNRoutesObsoleteTunnel(t *testing.T) {
	dir := t.TempDir()
	c := testClient()
	c.cfg.Mode, c.cfg.StateDir, c.cfg.Hook = "smart", dir, ""
	c.status = newStatusWriter(dir)
	old := &upState{c: c, serverIP: net.IPv4(9, 9, 9, 9), tun: &netcfg.Tun{Name: "kmvpn0"}}
	c.setUp(old)
	l, _ := cnip.Parse(strings.NewReader("1.0.8.0/21\n"))
	c.cnPending = &cnRoutePending{up: old, add: l.Nets}
	c.setCNRouteErr("pending")
	c.setUp(&upState{c: c, serverIP: net.IPv4(9, 9, 9, 9), tun: &netcfg.Tun{Name: "kmvpn0"}})
	defer func(f func(string, []*net.IPNet, []*net.IPNet) (int, error)) { changeRoutes = f }(changeRoutes)
	changeRoutes = func(string, []*net.IPNet, []*net.IPNet) (int, error) {
		t.Error("obsolete pending applied to the new tunnel")
		return 0, nil
	}
	c.retryCNRoutes()
	if c.cnPending != nil || readStatus(t, dir).GuardError != "" {
		t.Fatalf("obsolete pending kept: %+v %q", c.cnPending, readStatus(t, dir).GuardError)
	}
}

// Shutdown tightens external commands to the phase budget and the join
// has a deadline: a wedged background round cannot hold removal for a
// round of 10 s commands.
func TestShutdownBudget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	defer clearExtDeadline()
	c := testClient()
	c.beginShutdown()
	if !c.stopped.Load() {
		t.Fatal("beginShutdown did not set stopped")
	}
	// a command started in the join phase ends with the phase, not
	// with its own 10 s timeout
	setExtDeadline(time.Now().Add(200 * time.Millisecond))
	start := time.Now()
	if _, err := runExternal("", "sh", "-c", "sleep 5"); err == nil {
		t.Fatal("sleeping command not cut by the shutdown budget")
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("command ran %s past the budget", d)
	}
	// budget gone: commands and route changes do not start at all
	setExtDeadline(time.Now().Add(-time.Second))
	if _, err := runExternal("", "true"); err == nil {
		t.Fatal("command ran with the budget exhausted")
	}
	if failed, err := changeRoutes("kmvpn0", []*net.IPNet{hostNet(net.IPv4(1, 2, 3, 4))}, nil); err == nil || failed != 1 {
		t.Fatalf("changeRoutes with no budget: failed %d err %v", failed, err)
	}
	clearExtDeadline()
	// the join deadline is a backstop, not a hang
	c.bg.Add(1)
	if c.waitBg(50 * time.Millisecond) {
		t.Fatal("waitBg reported a stuck goroutine joined")
	}
	c.bg.Done()
	if !c.waitBg(5 * time.Second) {
		t.Fatal("waitBg did not join a finished goroutine")
	}
}

// A timed-out external command's whole process group dies, including a
// child that ignores SIGTERM.
func TestRunExternalKillsGroup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	old := extCmdTimeout
	defer func() { extCmdTimeout = old }()
	extCmdTimeout = 200 * time.Millisecond
	dir := t.TempDir()
	marker := filepath.Join(dir, "alive")
	script := "trap '' TERM; (trap '' TERM; sleep 3; touch " + marker + ") & sleep 5"
	if _, err := runExternal("", "sh", "-c", script); err == nil {
		t.Fatal("sleeping command not timed out")
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("child ignoring SIGTERM survived the timeout")
	}
}

// The removal budget is extended only once shutdownGuard holds the
// flock and guardMu: extending it in Run would re-arm in-flight work
// the join gave up on, still holding those locks, and the removal
// itself would run out of budget. keep does not extend it at all.
func TestShutdownBudgetExtendedAfterLocks(t *testing.T) {
	dir, nftLog := statefulNft(t)
	hook, _ := hookScript(t, dir)
	c := testClient()
	c.cfg.StateDir, c.cfg.Hook = dir, hook
	c.status = newStatusWriter(dir)
	c.dns.Store(&dnsproxy.Proxy{})
	c.takeOver()
	defer clearExtDeadline()
	c.beginShutdown()
	// join phase already over, removal phase still has time
	start := time.Now().Add(-shutdownJoinBudget - time.Second)
	c.shutdownStart.Store(start.UnixNano())
	joinDeadline := start.Add(shutdownJoinBudget)
	setExtDeadline(joinDeadline)

	c.shutdownGuard(true) // keep: no extension
	if got := extDeadline.Load(); got != joinDeadline.UnixNano() {
		t.Fatalf("keep extended the budget to %v", time.Unix(0, got))
	}
	// abandoned in-flight work still holds guardMu
	c.guardMu.Lock()
	done := make(chan error, 1)
	go func() { done <- c.shutdownGuard(false) }()
	time.Sleep(150 * time.Millisecond)
	if got := extDeadline.Load(); got != joinDeadline.UnixNano() {
		c.guardMu.Unlock()
		t.Fatalf("budget extended to %v while guardMu was still held by in-flight work", time.Unix(0, got))
	}
	c.guardMu.Unlock()
	if err := <-done; err != nil {
		t.Fatalf("shutdownGuard: %v", err)
	}
	if got := time.Unix(0, extDeadline.Load()); !got.Equal(start.Add(shutdownBudget)) {
		t.Fatalf("removal deadline %v, want %v", got, start.Add(shutdownBudget))
	}
	if chunks := nftChunks(readFile(t, nftLog)); len(chunks) == 0 || !isGuardRemove(chunks[len(chunks)-1]) {
		t.Fatalf("guard not removed with the removal budget: %q", chunks)
	}
}
