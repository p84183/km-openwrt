package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/p84183/km-openwrt/internal/api"
	"github.com/p84183/km-openwrt/internal/cnip"
	"github.com/p84183/km-openwrt/internal/dnsproxy"
)

// statefulNft replaces nft with a script that remembers which tables are
// loaded (marker files), logs every script it is fed, and fails while
// dir/fail exists. "nft list table" answers from the markers, with the
// comments the real rules carry.
func statefulNft(t *testing.T) (dir, log string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	dir = t.TempDir()
	log = filepath.Join(dir, "log")
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = list ]; then\n" +
		"  [ -e " + dir + "/table-$4 ] || exit 1\n" +
		"  echo 'counter reject with tcp reset comment \"kill switch\"'\n" +
		"  echo 'counter redirect to :53 comment \"dns redirect\"'\n" +
		"  echo 'counter reject with icmpv6 type admin-prohibited comment \"ipv6 block\"'\n" +
		"  echo masquerade\n  exit 0\nfi\n" +
		"[ -e " + dir + "/fail ] && { echo 'Could not process rule' >&2; exit 1; }\n" +
		"{ echo ===; cat \"$2\"; } >> " + log + "\n" +
		"for t in kmvpn_guard kmvpn_guard6 kmvpn_ntp; do\n" +
		"  grep -q \"table ip6\\? $t\" \"$2\" || continue\n" +
		"  if grep -q \"table ip6\\? $t {\" \"$2\"; then touch " + dir + "/table-$t; else rm -f " + dir + "/table-$t; fi\n" +
		"done\n"
	if err := os.WriteFile(filepath.Join(dir, "nft"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return dir, log
}

// hookScript writes a hook that logs its calls and fails while dir/fail-hook
// exists.
func hookScript(t *testing.T, dir string) (hook, log string) {
	t.Helper()
	log = filepath.Join(dir, "hook.log")
	hook = filepath.Join(dir, "hook.sh")
	script := "#!/bin/sh\necho \"hook $1 $DNS_SERVER\" >> " + log + "\n[ -e " + dir + "/fail-hook ] && exit 1\nexit 0\n"
	if err := os.WriteFile(hook, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return hook, log
}

// blockingHook overwrites hook with one that logs its calls and, while
// dir/block-hook exists, waits for dir/release (touching dir/hook-started
// first), so a test can hold a flock section open at a known point.
func blockingHook(t *testing.T, dir, hook, hookLog string) {
	t.Helper()
	script := "#!/bin/sh\necho \"hook $1 $DNS_SERVER\" >> " + hookLog + "\n" +
		"if [ -e " + dir + "/block-hook ]; then touch " + dir + "/hook-started; " +
		"while [ ! -e " + dir + "/release ]; do sleep 0.05; done; fi\n"
	if err := os.WriteFile(hook, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

// The fake daemon for owner tests: re-executed through a symlink named
// kmvpn with argv[1] "run" (or a subcommand), so comm and cmdline look
// like the real thing. init sleeps before the test framework can parse
// "run" as a positional argument and run the whole suite recursively.
func init() {
	if os.Getenv("KMVPN_TEST_HELPER") == "1" {
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
}

// startHelperKmvpn starts a process with comm kmvpn and the given
// arguments ("run" by default: what procIsKmvpn accepts as the daemon).
func startHelperKmvpn(t *testing.T, dir string, args ...string) *exec.Cmd {
	t.Helper()
	if len(args) == 0 {
		args = []string{"run"}
	}
	sub, err := os.MkdirTemp(dir, "helper")
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(sub, "kmvpn")
	if err := os.Symlink(os.Args[0], link); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(link, args...)
	cmd.Env = append(os.Environ(), "KMVPN_TEST_HELPER=1")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	waitFor(t, "helper kmvpn running", func() bool {
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", cmd.Process.Pid))
		return err == nil && strings.TrimSpace(string(b)) == "kmvpn"
	})
	return cmd
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, _ := os.ReadFile(path)
	return string(b)
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func statusOf(t *testing.T, dir string) Status {
	t.Helper()
	b, err := ReadStatus(dir)
	if err != nil {
		return Status{}
	}
	var st Status
	_ = json.Unmarshal(b, &st)
	return st
}

// nftChunks splits the statefulNft log into the scripts nft was fed.
func nftChunks(log string) []string {
	var out []string
	for _, c := range strings.Split(log, "===\n") {
		if strings.TrimSpace(c) != "" {
			out = append(out, c)
		}
	}
	return out
}

func isGuardApply(chunk string) bool { return strings.Contains(chunk, `comment "kill switch"`) }
func isGuardRemove(chunk string) bool {
	return strings.Contains(chunk, "delete table ip "+guardNftTable) && !strings.Contains(chunk, "chain forward")
}

// Restart overlap, old exits first: its unpin hook is still running when
// the new kmvpn starts. The flock makes the new one wait, then claim and
// arm; the old one's removal happens before, never after, the new guard.
func TestRestartOldExitBeforeNewTakeOver(t *testing.T) {
	dir, nftLog := statefulNft(t)
	hook, hookLog := hookScript(t, dir)
	blockingHook(t, dir, hook, hookLog)

	old := testClient()
	old.cfg.StateDir, old.cfg.Hook, old.pid = dir, hook, 111111
	old.status = newStatusWriter(dir)
	old.dns.Store(&dnsproxy.Proxy{})
	old.takeOver()
	if !old.dnsPinned.Load() {
		t.Fatal("old kmvpn did not pin DNS")
	}
	_ = os.Remove(nftLog)
	_ = os.Remove(hookLog)

	_ = os.WriteFile(filepath.Join(dir, "block-hook"), nil, 0o644)
	oldDone := make(chan struct{})
	go func() { old.shutdownGuard(false); close(oldDone) }()
	waitFor(t, "old unpin hook", func() bool { return fileExists(filepath.Join(dir, "hook-started")) })

	neu := testClient()
	neu.cfg.StateDir, neu.cfg.Hook, neu.pid = dir, hook, 222222
	neu.status = newStatusWriter(dir)
	neu.dns.Store(&dnsproxy.Proxy{})
	newDone := make(chan struct{})
	go func() { neu.takeOver(); close(newDone) }()
	select {
	case <-newDone:
		t.Fatal("new kmvpn took over while the old one was still removing its guard")
	case <-time.After(300 * time.Millisecond):
	}
	_ = os.WriteFile(filepath.Join(dir, "release"), nil, 0o644)
	<-oldDone
	<-newDone

	chunks := nftChunks(readFile(t, nftLog))
	if len(chunks) != 2 || !isGuardRemove(chunks[0]) || !isGuardApply(chunks[1]) {
		t.Fatalf("nft order wrong (want remove, then new guard): %q", chunks)
	}
	if h := readFile(t, hookLog); !strings.HasSuffix(strings.TrimSpace(h), "hook dns 127.0.0.1#53535") {
		t.Fatalf("last DNS action is not the new pin:\n%s", h)
	}
	if !neu.isOwner() || !neu.dnsPinned.Load() {
		t.Fatal("new kmvpn does not own the guard / pin")
	}
}

// Restart overlap, new takes over first: the old one's exit path queues on
// the flock, then sees it is not the owner and removes nothing.
func TestRestartNewTakeOverBeforeOldExit(t *testing.T) {
	dir, nftLog := statefulNft(t)
	hook, hookLog := hookScript(t, dir)
	blockingHook(t, dir, hook, hookLog)

	old := testClient()
	old.cfg.StateDir, old.cfg.Hook, old.pid = dir, hook, 111111
	old.status = newStatusWriter(dir)
	old.dns.Store(&dnsproxy.Proxy{})
	old.takeOver()
	_ = os.Remove(nftLog)
	_ = os.Remove(hookLog)

	_ = os.WriteFile(filepath.Join(dir, "block-hook"), nil, 0o644)
	neu := testClient()
	neu.cfg.StateDir, neu.cfg.Hook, neu.pid = dir, hook, 222222
	neu.status = newStatusWriter(dir)
	neu.dns.Store(&dnsproxy.Proxy{})
	newDone := make(chan struct{})
	go func() { neu.takeOver(); close(newDone) }()
	waitFor(t, "new pin hook", func() bool { return fileExists(filepath.Join(dir, "hook-started")) })

	oldDone := make(chan struct{})
	go func() { old.shutdownGuard(false); close(oldDone) }()
	select {
	case <-oldDone:
		t.Fatal("old kmvpn exited through the flock while the new one was taking over")
	case <-time.After(300 * time.Millisecond):
	}
	_ = os.WriteFile(filepath.Join(dir, "release"), nil, 0o644)
	<-newDone
	<-oldDone

	chunks := nftChunks(readFile(t, nftLog))
	if len(chunks) != 1 || !isGuardApply(chunks[0]) {
		t.Fatalf("old kmvpn touched the new guard: %q", chunks)
	}
	if h := readFile(t, hookLog); strings.Contains(h, "hook dns \n") {
		t.Fatalf("old kmvpn unpinned the new DNS:\n%s", h)
	}
	// and the superseded old one stays out of the way afterwards
	_ = os.Remove(nftLog)
	_ = os.Remove(hookLog)
	old.armKillSwitch()
	old.pauseKillSwitch()
	old.retryGuard()
	old.fwTick("check", true)
	old.shutdownGuard(false)
	if l := readFile(t, nftLog) + readFile(t, hookLog); l != "" {
		t.Fatalf("superseded kmvpn touched guard/DNS:\n%s", l)
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// Cleanup (service_stopped, manual) removes nothing while a kmvpn runs,
// and removes the leftovers once it is gone.
func TestCleanupSkipsRunningOwner(t *testing.T) {
	dir, nftLog := statefulNft(t)
	hook, hookLog := hookScript(t, dir)
	oldWait := dnsRestartWait
	dnsRestartWait = 0 // no dnsmasq here for cleanup to wait for
	defer func() { dnsRestartWait = oldWait }()
	cmd := startHelperKmvpn(t, dir)
	_ = os.WriteFile(filepath.Join(dir, "owner.pid"), []byte(strconv.Itoa(cmd.Process.Pid)), 0o644)

	c := testClient()
	c.cfg.StateDir, c.cfg.Hook = dir, hook
	if err := Cleanup(c.cfg); err != nil {
		t.Fatal(err)
	}
	if l := readFile(t, nftLog) + readFile(t, hookLog); l != "" {
		t.Fatalf("cleanup touched a running kmvpn's guard/DNS:\n%s", l)
	}
	if err := ApplyGuard(c.cfg, false, ""); err == nil {
		t.Fatal("guard down while kmvpn runs was not refused")
	}

	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	waitFor(t, "owner process gone", func() bool { return !procIsKmvpn(cmd.Process.Pid) })
	_ = os.WriteFile(filepath.Join(dir, "status.json"), []byte(`{"accel_error":"stale","updated":1}`), 0o644)
	if err := Cleanup(c.cfg); err != nil {
		t.Fatal(err)
	}
	if l := readFile(t, nftLog); !strings.Contains(l, "delete table ip "+guardNftTable) {
		t.Fatalf("cleanup after the owner died did not remove the guard:\n%s", l)
	}
	if h := readFile(t, hookLog); !strings.Contains(h, "hook dns \n") {
		t.Fatalf("cleanup did not restore DNS:\n%s", h)
	}
	if st := statusOf(t, dir); st.State != StateStopped || st.GuardError != "" || st.DNSError != "" || st.AccelError != "" {
		t.Fatalf("cleanup did not leave a clean stopped status: %+v", st)
	}
}

// The shutdown marker (update hold) stays until the guard is loaded and
// dnsmasq is pinned; each failure keeps it, the retry that fixes it
// releases it.
func TestMarkerHeldUntilGuardAndPin(t *testing.T) {
	dir, _ := statefulNft(t)
	hook, _ := hookScript(t, dir)
	marker := filepath.Join(dir, "shutdown")

	c := testClient()
	c.cfg.StateDir, c.cfg.Hook = dir, hook
	c.status = newStatusWriter(dir)
	c.dns.Store(&dnsproxy.Proxy{})
	_ = os.WriteFile(marker, nil, 0o644)
	_ = os.WriteFile(filepath.Join(dir, "fail"), nil, 0o644) // guard cannot load
	c.takeOver()
	if !fileExists(marker) {
		t.Fatal("marker released although the guard failed to load")
	}
	_ = os.Remove(filepath.Join(dir, "fail"))
	c.retryGuard()
	if fileExists(marker) {
		t.Fatal("marker kept after the guard loaded on retry")
	}

	// pin failure holds it too
	_ = os.WriteFile(marker, nil, 0o644)
	_ = os.WriteFile(filepath.Join(dir, "fail-hook"), nil, 0o644)
	c2 := testClient()
	c2.cfg.StateDir, c2.cfg.Hook, c2.pid = dir, hook, 333333
	c2.status = newStatusWriter(dir)
	c2.dns.Store(&dnsproxy.Proxy{})
	c2.takeOver()
	if c2.dnsPinned.Load() {
		t.Fatal("pin reported success although the hook failed")
	}
	if st := statusOf(t, dir); st.DNSError == "" {
		t.Fatalf("pin failure not in status: %+v", st)
	}
	if !fileExists(marker) {
		t.Fatal("marker released although DNS is not pinned")
	}
	_ = os.Remove(filepath.Join(dir, "fail-hook"))
	c2.fwTick("check", false)
	if !c2.dnsPinned.Load() || fileExists(marker) {
		t.Fatalf("pin retry: pinned=%v marker=%v", c2.dnsPinned.Load(), fileExists(marker))
	}
	if st := statusOf(t, dir); st.DNSError != "" {
		t.Fatalf("dns_error left after the pin succeeded: %q", st.DNSError)
	}
}

// A failed pin is retried by fwWatch; a failed unpin (pause) stays pinned
// until the retry succeeds, never silently back on the ISP's DNS.
func TestPinAndUnpinFailureRetry(t *testing.T) {
	dir, _ := statefulNft(t)
	hook, _ := hookScript(t, dir)
	c := testClient()
	c.cfg.StateDir, c.cfg.Hook = dir, hook
	c.status = newStatusWriter(dir)
	c.dns.Store(&dnsproxy.Proxy{})
	c.guard, c.wantKS = c.guardOptions(), true

	_ = os.WriteFile(filepath.Join(dir, "fail-hook"), nil, 0o644)
	c.armKillSwitch()
	if c.dnsPinned.Load() || statusOf(t, dir).DNSError == "" {
		t.Fatal("failed pin not reported")
	}
	c.fwTick("check", false) // still failing
	if c.dnsPinned.Load() {
		t.Fatal("pin succeeded while the hook still fails")
	}
	_ = os.Remove(filepath.Join(dir, "fail-hook"))
	c.fwTick("check", false)
	if !c.dnsPinned.Load() || statusOf(t, dir).DNSError != "" {
		t.Fatal("pin retry did not succeed / clear the error")
	}

	_ = os.WriteFile(filepath.Join(dir, "fail-hook"), nil, 0o644)
	c.pauseKillSwitch()
	if c.guard.KillSwitch {
		t.Fatal("kill switch not paused")
	}
	if !c.dnsPinned.Load() || statusOf(t, dir).DNSError == "" {
		t.Fatal("failed unpin not reported / pin dropped anyway")
	}
	_ = os.Remove(filepath.Join(dir, "fail-hook"))
	c.fwTick("check", false)
	if c.dnsPinned.Load() || statusOf(t, dir).DNSError != "" {
		t.Fatal("unpin retry did not succeed / clear the error")
	}
}

// The nft backend remembers what it loaded and puts it back when it is
// removed behind kmvpn's back; after a real remove it stays gone.
func TestNftEnsureRestores(t *testing.T) {
	tables := map[string]bool{}
	applies := 0
	old := nftExec
	defer func() { nftExec = old }()
	nftExec = func(args ...string) ([]byte, error) {
		if args[0] == "list" {
			if !tables[args[2]+"/"+args[3]] {
				return nil, fmt.Errorf("nft: No such file or directory")
			}
			return []byte("counter reject comment \"kill switch\"\ncounter redirect comment \"dns redirect\"\ncounter reject comment \"ipv6 block\"\nmasquerade\n"), nil
		}
		b, err := os.ReadFile(args[len(args)-1])
		if err != nil {
			return nil, err
		}
		applies++
		s := string(b)
		for _, t := range []struct{ key, decl string }{
			{"ip/" + guardNftTable, "table ip " + guardNftTable + " {"},
			{"ip6/" + guard6NftTable, "table ip6 " + guard6NftTable + " {"},
			{"ip/" + ntpNftTable, "table ip " + ntpNftTable + " {"},
		} {
			if strings.Contains(s, strings.TrimSuffix(t.decl, " {")) {
				tables[t.key] = strings.Contains(s, t.decl)
			}
		}
		return nil, nil
	}

	f := &nftFirewall{}
	o := guardOptions{LAN: []string{"br-lan"}, Tun: "kmvpn0", KillSwitch: true, DNSRedirect: true, BlockIPv6: true}
	if err := f.guardApply(o); err != nil {
		t.Fatal(err)
	}
	if err := f.ntpApply("eth0", "kmvpn0"); err != nil {
		t.Fatal(err)
	}
	if fixed, err := f.ensure(); err != nil || fixed {
		t.Fatalf("ensure with everything in place: fixed=%v err=%v", fixed, err)
	}
	delete(tables, "ip/"+guardNftTable) // fw4 reload / manual delete
	delete(tables, "ip/"+ntpNftTable)
	if fixed, err := f.ensure(); err != nil || !fixed {
		t.Fatalf("ensure after removal: fixed=%v err=%v", fixed, err)
	}
	if !tables["ip/"+guardNftTable] || !tables["ip/"+ntpNftTable] {
		t.Fatal("ensure did not restore the tables")
	}
	if fixed, err := f.ensure(); err != nil || fixed {
		t.Fatalf("second ensure reloaded again: fixed=%v err=%v", fixed, err)
	}
	f.guardRemove()
	f.ntpRemove()
	before := applies
	if fixed, err := f.ensure(); err != nil || fixed || applies != before {
		t.Fatalf("ensure resurrected a removed guard: fixed=%v err=%v", fixed, err)
	}
}

// Startup with no mainland list: the provisional guard blocks everything,
// the reason is red on the page, kmvpn does not exit; once the list
// appears the smart guard replaces it and the update hold is released.
func TestStartupLoadCNFailureKeepsBlock(t *testing.T) {
	dir, nftLog := statefulNft(t)
	oldRetry, oldWindow, oldGrace := initRetry, bootWindow, bootGrace
	initRetry, bootWindow, bootGrace = 50*time.Millisecond, time.Hour, time.Hour
	defer func() { initRetry, bootWindow, bootGrace = oldRetry, oldWindow, oldGrace }()

	c := testClient()
	c.cfg.StateDir, c.cfg.Hook, c.cfg.DNS = dir, "", "none"
	c.cfg.Mode, c.cfg.ChosenMode = "smart", "smart"
	c.cfg.CNRouteFile = filepath.Join(dir, "cn.txt")
	c.cfg.CNUpdateFile = filepath.Join(dir, "none")
	c.status = newStatusWriter(dir)
	c.api = api.New("https://127.0.0.1:1", false, 7, "zh_tw", "1.9")
	marker := filepath.Join(dir, "shutdown")
	_ = os.WriteFile(marker, nil, 0o644)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	waitFor(t, "blocked startup status", func() bool {
		st := statusOf(t, dir)
		return st.KillSwitch && strings.Contains(st.GuardError, "LAN stays blocked")
	})
	select {
	case err := <-done:
		t.Fatalf("Run exited on loadCN failure: %v", err)
	default:
	}
	if l := readFile(t, nftLog); !strings.Contains(l, `comment "kill switch"`) || strings.Contains(l, "@cn") {
		t.Fatalf("provisional guard is not all-blocking:\n%s", l)
	}
	if !fileExists(marker) {
		t.Fatal("marker released before startup finished")
	}

	_ = os.WriteFile(c.cfg.CNRouteFile, []byte("1.0.1.0/24\n"), 0o644)
	waitFor(t, "smart guard after the list appears", func() bool {
		return strings.Contains(readFile(t, nftLog), "1.0.1.0/24") && !fileExists(marker)
	})
	waitFor(t, "guard error cleared", func() bool { return statusOf(t, dir).GuardError == "" })
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run after cancel: %v", err)
	}
}

// Startup with the forwarder port taken (the old kmvpn of a restart still
// holds it): guard armed, dns_error red, no pin; once the port frees, the
// forwarder starts, dnsmasq is pinned and the hold is released.
func TestStartupDNSForwarderFailureRetry(t *testing.T) {
	dir, _ := statefulNft(t)
	hook, hookLog := hookScript(t, dir)
	oldRetry, oldWindow, oldGrace := initRetry, bootWindow, bootGrace
	initRetry, bootWindow, bootGrace = 50*time.Millisecond, time.Hour, time.Hour
	defer func() { initRetry, bootWindow, bootGrace = oldRetry, oldWindow, oldGrace }()

	hold, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	c := testClient()
	c.cfg.StateDir, c.cfg.Hook = dir, hook
	c.cfg.DNSListen = hold.LocalAddr().String()
	c.status = newStatusWriter(dir)
	c.api = api.New("https://127.0.0.1:1", false, 7, "zh_tw", "1.9")
	marker := filepath.Join(dir, "shutdown")
	_ = os.WriteFile(marker, nil, 0o644)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	waitFor(t, "dns_error status", func() bool {
		st := statusOf(t, dir)
		return st.KillSwitch && st.DNSError != ""
	})
	if h := readFile(t, hookLog); strings.Contains(h, "hook dns 127") {
		t.Fatalf("pinned before the forwarder was up:\n%s", h)
	}
	if !fileExists(marker) {
		t.Fatal("marker released before the DNS pin")
	}
	_ = hold.Close()
	waitFor(t, "pin after the port frees", func() bool {
		return strings.Contains(readFile(t, hookLog), "hook dns 127.0.0.1#") && !fileExists(marker)
	})
	waitFor(t, "dns_error cleared", func() bool { return statusOf(t, dir).DNSError == "" })
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run after cancel: %v", err)
	}
}

// An invalid config blocks and waits with the reason showing, instead of
// exiting into a respawn loop with the LAN direct.
func TestConfigErrorKeepsBlock(t *testing.T) {
	dir, nftLog := statefulNft(t)
	oldRetry := initRetry
	initRetry = 50 * time.Millisecond
	defer func() { initRetry = oldRetry }()

	c := testClient()
	c.cfg.StateDir, c.cfg.Hook, c.cfg.DNS = dir, "", "none"
	c.status = newStatusWriter(dir)
	c.SetConfigError(errors.New("account 未設定"))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	waitFor(t, "config error status", func() bool {
		st := statusOf(t, dir)
		return st.State == StateError && st.KillSwitch && strings.Contains(st.Message, "設定錯誤")
	})
	select {
	case err := <-done:
		t.Fatalf("Run exited on config error: %v", err)
	default:
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run after cancel: %v", err)
	}
	chunks := nftChunks(readFile(t, nftLog))
	if len(chunks) == 0 || !isGuardRemove(chunks[len(chunks)-1]) {
		t.Fatalf("guard not removed on a normal stop: %q", chunks)
	}
}

// Run returning an error keeps the guard and pin for the procd respawn.
func TestShutdownGuardKeepOnError(t *testing.T) {
	dir, nftLog := statefulNft(t)
	hook, _ := hookScript(t, dir)
	c := testClient()
	c.cfg.StateDir, c.cfg.Hook = dir, hook
	c.status = newStatusWriter(dir)
	c.dns.Store(&dnsproxy.Proxy{})
	c.takeOver()
	_ = os.Remove(nftLog)
	c.shutdownGuard(true)
	if l := readFile(t, nftLog); l != "" || !c.dnsPinned.Load() {
		t.Fatalf("guard/pin removed although Run failed:\n%s", l)
	}
	c.shutdownGuard(false)
	if chunks := nftChunks(readFile(t, nftLog)); len(chunks) != 1 || !isGuardRemove(chunks[0]) {
		t.Fatalf("normal stop did not remove the guard: %q", chunks)
	}
}

// runHook reports failures: a failing or missing hook is an error, no hook
// configured is not.
func TestRunHookError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	dir := t.TempDir()
	hook := filepath.Join(dir, "hook.sh")
	_ = os.WriteFile(hook, []byte("#!/bin/sh\nexit 3\n"), 0o755)
	c := &Client{cfg: &Config{Hook: hook}}
	if err := c.runHook("dns", nil); err == nil {
		t.Fatal("failing hook reported success")
	}
	c.cfg.Hook = filepath.Join(dir, "missing.sh")
	if err := c.runHook("dns", nil); err == nil {
		t.Fatal("missing hook reported success")
	}
	c.cfg.Hook = ""
	if err := c.runHook("dns", nil); err != nil {
		t.Fatalf("no hook configured: %v", err)
	}
}

// Ensure failure red text is state: other status updates (arm at login,
// init error) must not overwrite it away, and the same failure on the
// next tick must keep showing it until ensure really succeeds.
func TestEnsureErrorSurvivesStatusUpdates(t *testing.T) {
	dir, _ := statefulNft(t)
	hook, _ := hookScript(t, dir)
	c := testClient()
	c.cfg.StateDir, c.cfg.Hook = dir, hook
	c.status = newStatusWriter(dir)
	c.dns.Store(&dnsproxy.Proxy{})
	c.takeOver()

	_ = os.Remove(filepath.Join(dir, "table-"+guardNftTable)) // fw4 reload
	_ = os.WriteFile(filepath.Join(dir, "fail"), nil, 0o644)  // and it cannot be put back
	c.fwTick("check", false)
	if st := statusOf(t, dir); !strings.Contains(st.GuardError, "not restored") {
		t.Fatalf("ensure failure not red: %+v", st)
	}
	c.armKillSwitch() // every login rewrites GuardError
	if st := statusOf(t, dir); !strings.Contains(st.GuardError, "not restored") {
		t.Fatalf("arm overwrote the ensure red text: %+v", st)
	}
	c.setInitError("startup not finished: x")
	c.setInitError("")
	c.fwTick("check", false) // same failure again: dedup must not hide it
	if st := statusOf(t, dir); !strings.Contains(st.GuardError, "not restored") {
		t.Fatalf("ensure red text gone while still failing: %+v", st)
	}
	_ = os.Remove(filepath.Join(dir, "fail"))
	c.fwTick("check", false)
	if st := statusOf(t, dir); st.GuardError != "" {
		t.Fatalf("ensure red text left after the rules are back: %+v", st)
	}
	if !fileExists(filepath.Join(dir, "table-"+guardNftTable)) {
		t.Fatal("ensure did not restore the guard table")
	}
}

// While paused, ensure puts back the paused guard (DNS redirect / IPv6
// block), never the kill switch.
func TestPauseEnsureDoesNotResurrectKillSwitch(t *testing.T) {
	dir, nftLog := statefulNft(t)
	hook, _ := hookScript(t, dir)
	c := testClient()
	c.cfg.StateDir, c.cfg.Hook, c.cfg.DNSRedirect = dir, hook, true
	c.status = newStatusWriter(dir)
	c.dns.Store(&dnsproxy.Proxy{})
	c.takeOver()
	c.pauseKillSwitch()
	if c.guard.KillSwitch {
		t.Fatal("kill switch not paused")
	}
	_ = os.Remove(nftLog)
	_ = os.Remove(filepath.Join(dir, "table-"+guardNftTable)) // fw4 reload while paused
	c.fwTick("check", false)
	l := readFile(t, nftLog)
	if !strings.Contains(l, `comment "dns redirect"`) || strings.Contains(l, `comment "kill switch"`) {
		t.Fatalf("ensure while paused restored the wrong guard:\n%s", l)
	}
	if st := statusOf(t, dir); st.KillSwitch || !st.KillSwitchPaused {
		t.Fatalf("status after paused ensure: %+v", st)
	}
}

// Restart overlap with a config that no longer wants the pin: the old
// kmvpn pinned dnsmasq, the new one (kill switch off, or dns=none) must
// actively unpin it instead of trusting dnsPinned's initial false, and
// the update hold is released only after that.
func TestStalePinReconciledOnTakeOver(t *testing.T) {
	off := false
	for _, tc := range []struct {
		name  string
		tweak func(*Config)
	}{
		{"kill switch off", func(cfg *Config) { cfg.KillSwitch = &off }},
		{"dns none", func(cfg *Config) { cfg.DNS = "none" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, _ := statefulNft(t)
			hook, hookLog := hookScript(t, dir)
			old := testClient()
			old.cfg.StateDir, old.cfg.Hook, old.pid = dir, hook, 111111
			old.status = newStatusWriter(dir)
			old.dns.Store(&dnsproxy.Proxy{})
			old.takeOver()
			if !old.dnsPinned.Load() {
				t.Fatal("old kmvpn did not pin DNS")
			}
			marker := filepath.Join(dir, "shutdown")
			_ = os.WriteFile(marker, nil, 0o644)
			_ = os.Remove(hookLog)

			neu := testClient()
			tc.tweak(neu.cfg)
			neu.cfg.StateDir, neu.cfg.Hook, neu.pid = dir, hook, 222222
			neu.status = newStatusWriter(dir)
			neu.takeOver() // new process: dns state unknown, no forwarder
			if h := readFile(t, hookLog); !strings.Contains(h, "hook dns \n") {
				t.Fatalf("stale pin not lifted on takeover:\n%s", h)
			}
			if neu.dnsPinned.Load() {
				t.Fatal("new kmvpn believes dnsmasq is pinned")
			}
			if st := statusOf(t, dir); st.DNSError != "" {
				t.Fatalf("dns_error after stale pin lifted: %+v", st)
			}
			if fileExists(marker) {
				t.Fatal("marker held after the stale pin was lifted")
			}
		})
	}
}

// Without the kill switch, a failed pointDNS (dnsmasq to the VPN's DNS)
// is retried by fwWatch, not only at the next bringUp; same for the
// restore on down.
func TestPointDNSFailureRetry(t *testing.T) {
	dir, _ := statefulNft(t)
	hook, hookLog := hookScript(t, dir)
	off := false
	c := testClient()
	c.cfg.StateDir, c.cfg.Hook, c.cfg.KillSwitch = dir, hook, &off
	c.status = newStatusWriter(dir)
	c.takeOver() // startup reconcile: unpin whatever a previous run left
	_ = os.Remove(hookLog)

	up := &upState{c: c, vpnDNS: net.IPv4(8, 8, 8, 8)}
	_ = os.WriteFile(filepath.Join(dir, "fail-hook"), nil, 0o644)
	up.pointDNSLocked()
	if st := statusOf(t, dir); st.DNSError == "" {
		t.Fatal("failed pointDNS not red")
	}
	c.fwTick("check", false) // still failing
	if st := statusOf(t, dir); st.DNSError == "" {
		t.Fatal("pointDNS retry reported success while the hook fails")
	}
	_ = os.Remove(filepath.Join(dir, "fail-hook"))
	c.fwTick("check", false)
	if h := readFile(t, hookLog); !strings.Contains(h, "hook dns 8.8.8.8") {
		t.Fatalf("pointDNS not retried by fwWatch:\n%s", h)
	}
	if st := statusOf(t, dir); st.DNSError != "" {
		t.Fatalf("dns_error left after pointDNS succeeded: %+v", st)
	}

	// down's restore is retried the same way
	_ = os.WriteFile(filepath.Join(dir, "fail-hook"), nil, 0o644)
	up.down()
	if st := statusOf(t, dir); st.DNSError == "" {
		t.Fatal("failed DNS restore on down not red")
	}
	_ = os.Remove(filepath.Join(dir, "fail-hook"))
	_ = os.Remove(hookLog)
	c.fwTick("check", false)
	if h := readFile(t, hookLog); !strings.Contains(h, "hook dns \n") {
		t.Fatalf("DNS restore not retried by fwWatch:\n%s", h)
	}
	if st := statusOf(t, dir); st.DNSError != "" {
		t.Fatalf("dns_error left after the restore succeeded: %+v", st)
	}
}

// dnsmasq pinned but not answering (restart killed in the middle, dead
// dnsmasq): fwWatch forces a restart instead of only showing red text.
func TestDeadDnsmasqForcedRestart(t *testing.T) {
	dir, _ := statefulNft(t)
	hook, hookLog := hookScript(t, dir)
	// log the force flag too
	script := "#!/bin/sh\necho \"hook $1 $DNS_SERVER force=$DNS_FORCE\" >> " + hookLog + "\n"
	if err := os.WriteFile(hook, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	c := testClient()
	c.cfg.StateDir, c.cfg.Hook = dir, hook
	c.status = newStatusWriter(dir)
	c.dns.Store(&dnsproxy.Proxy{})
	c.dnsWait = 200 * time.Millisecond
	// point the answer check at a closed port: nothing answers there
	hold, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	oldAddr := dnsmasqAddr
	dnsmasqAddr = hold.LocalAddr().String()
	_ = hold.Close()
	defer func() { dnsmasqAddr = oldAddr }()
	marker := filepath.Join(dir, "shutdown")
	_ = os.WriteFile(marker, nil, 0o644)
	c.takeOver()
	if st := statusOf(t, dir); !strings.Contains(st.DNSError, "does not answer") {
		t.Fatalf("dead dnsmasq not red: %+v", st)
	}
	if !fileExists(marker) {
		t.Fatal("marker released although dnsmasq does not answer")
	}
	c.fwTick("check", false)
	if h := readFile(t, hookLog); !strings.Contains(h, "force=1") {
		t.Fatalf("dead dnsmasq not force-restarted by fwWatch:\n%s", h)
	}
	if st := statusOf(t, dir); !strings.Contains(st.DNSError, "does not answer") {
		t.Fatalf("dns_error cleared while dnsmasq still dead: %+v", st)
	}
	if !fileExists(marker) {
		t.Fatal("marker released while dnsmasq is still dead")
	}
	// dnsmasq answers again: reconcile's dead branch clears dnsErr
	// when dnsAnswers succeeds (that check is TestWaitDNS; UDP echo
	// is blocked in some sandboxes, so clear it as that branch does)
	c.setDNSError("")
	_ = os.Remove(hookLog)
	c.fwTick("check", false)
	if h := readFile(t, hookLog); h != "" {
		t.Fatalf("dnsmasq restarted although it answers again:\n%s", h)
	}
	if st := statusOf(t, dir); st.DNSError != "" {
		t.Fatalf("dns_error left after dnsmasq came back: %+v", st)
	}
	if fileExists(marker) {
		t.Fatal("marker held after dnsmasq came back")
	}
}

// Cleanup queued behind a takeover must see the new owner and remove
// nothing; the takeover's guard and pin survive it.
func TestCleanupQueuedBehindTakeOver(t *testing.T) {
	dir, nftLog := statefulNft(t)
	hook, hookLog := hookScript(t, dir)
	blockingHook(t, dir, hook, hookLog)
	oldWait := dnsRestartWait
	dnsRestartWait = 0
	defer func() { dnsRestartWait = oldWait }()
	daemon := startHelperKmvpn(t, dir) // the new kmvpn's pid

	neu := testClient()
	neu.cfg.StateDir, neu.cfg.Hook, neu.pid = dir, hook, daemon.Process.Pid
	neu.status = newStatusWriter(dir)
	neu.dns.Store(&dnsproxy.Proxy{})
	_ = os.WriteFile(filepath.Join(dir, "block-hook"), nil, 0o644)
	newDone := make(chan struct{})
	go func() { neu.takeOver(); close(newDone) }()
	waitFor(t, "new pin hook", func() bool { return fileExists(filepath.Join(dir, "hook-started")) })

	cleanDone := make(chan error, 1)
	go func() { cleanDone <- Cleanup(neu.cfg) }()
	select {
	case err := <-cleanDone:
		t.Fatalf("cleanup ran through the flock during takeover: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	_ = os.WriteFile(filepath.Join(dir, "release"), nil, 0o644)
	<-newDone
	if err := <-cleanDone; err != nil {
		t.Fatal(err)
	}
	chunks := nftChunks(readFile(t, nftLog))
	if len(chunks) != 1 || !isGuardApply(chunks[0]) {
		t.Fatalf("cleanup touched the new guard: %q", chunks)
	}
	if h := readFile(t, hookLog); strings.Contains(h, "hook dns \n") {
		t.Fatalf("cleanup unpinned the new DNS:\n%s", h)
	}
}

// A reused pid is not the daemon: neither an unrelated program nor a
// kmvpn subcommand (comm kmvpn, no "run") counts as the owner, so
// cleanup is not skipped forever and fw-restore does not signal it.
func TestOwnerPidReuse(t *testing.T) {
	dir := t.TempDir()
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep")
	}
	// comm is kmvpn (symlink name), cmdline is "kmvpn 30": a subcommand
	link := filepath.Join(dir, "kmvpn")
	if err := os.Symlink(sleep, link); err != nil {
		t.Fatal(err)
	}
	sub := exec.Command(link, "30")
	if err := sub.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Process.Kill(); _ = sub.Wait() }()
	if procIsKmvpn(sub.Process.Pid) {
		t.Fatal("kmvpn subcommand counted as the daemon")
	}
	plain := exec.Command(sleep, "30")
	if err := plain.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = plain.Process.Kill(); _ = plain.Wait() }()
	if procIsKmvpn(plain.Process.Pid) {
		t.Fatal("unrelated program counted as the daemon")
	}
	daemon := startHelperKmvpn(t, dir)
	if !procIsKmvpn(daemon.Process.Pid) {
		t.Fatal("daemon (kmvpn run) not recognized")
	}
	// a subcommand whose later argument happens to be "run" is not it
	fake := startHelperKmvpn(t, dir, "lines", "run")
	if procIsKmvpn(fake.Process.Pid) {
		t.Fatal("kmvpn subcommand with a run argument counted as the daemon")
	}
}

// flock / claim failures are red, hold the marker, and clear when the
// retry succeeds; a failed claim does not pretend the takeover worked.
func TestLockAndClaimFailureRed(t *testing.T) {
	dir, _ := statefulNft(t)
	hook, _ := hookScript(t, dir)

	// guard.lock is a directory: the flock cannot be taken
	_ = os.Mkdir(filepath.Join(dir, "guard.lock"), 0o755)
	c := testClient()
	c.cfg.StateDir, c.cfg.Hook = dir, hook
	c.status = newStatusWriter(dir)
	c.dns.Store(&dnsproxy.Proxy{})
	marker := filepath.Join(dir, "shutdown")
	_ = os.WriteFile(marker, nil, 0o644)
	c.takeOver()
	if st := statusOf(t, dir); !strings.Contains(st.GuardError, "guard lock") {
		t.Fatalf("flock failure not red: %+v", st)
	}
	if !fileExists(marker) {
		t.Fatal("marker released although the flock failed")
	}
	_ = os.Remove(filepath.Join(dir, "guard.lock"))
	c.fwTick("check", false)
	if st := statusOf(t, dir); st.GuardError != "" {
		t.Fatalf("flock red text left after the lock works: %+v", st)
	}
	if fileExists(marker) {
		t.Fatal("marker held after the flock recovered")
	}

	// owner.pid is a directory: the claim cannot be written
	_ = os.Remove(filepath.Join(dir, "owner.pid"))
	_ = os.Mkdir(filepath.Join(dir, "owner.pid"), 0o755)
	neu := testClient()
	neu.cfg.StateDir, neu.cfg.Hook, neu.pid = dir, hook, 222222
	neu.status = newStatusWriter(dir)
	neu.dns.Store(&dnsproxy.Proxy{})
	_ = os.WriteFile(marker, nil, 0o644)
	neu.takeOver()
	if neu.tookOver.Load() {
		t.Fatal("failed claim pretended the takeover succeeded")
	}
	if st := statusOf(t, dir); !strings.Contains(st.GuardError, "owner claim") {
		t.Fatalf("claim failure not red: %+v", st)
	}
	if !fileExists(marker) {
		t.Fatal("marker released although the claim failed")
	}
	_ = os.Remove(filepath.Join(dir, "owner.pid"))
	neu.fwTick("check", false) // retries the claim
	if !neu.tookOver.Load() || !neu.isOwner() {
		t.Fatal("claim retry did not take over")
	}
	if st := statusOf(t, dir); st.GuardError != "" {
		t.Fatalf("claim red text left after the claim succeeded: %+v", st)
	}
	if fileExists(marker) {
		t.Fatal("marker held after the claim succeeded")
	}
}

// After shutdownGuard, background work queued on the flock must not
// arm the guard or move dnsmasq again.
func TestShutdownNoRearm(t *testing.T) {
	dir, nftLog := statefulNft(t)
	hook, hookLog := hookScript(t, dir)
	c := testClient()
	c.cfg.StateDir, c.cfg.Hook, c.cfg.Mode, c.cfg.ChosenMode = dir, hook, "smart", "smart"
	c.status = newStatusWriter(dir)
	c.dns.Store(&dnsproxy.Proxy{})
	c.takeOver()
	if err := c.shutdownGuard(false); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(nftLog)
	_ = os.Remove(hookLog)
	c.fwTick("check", true)
	c.retryGuard()
	c.armKillSwitch()
	c.pauseKillSwitch()
	c.updateGuardCN(&cnip.List{})
	if err := c.switchMode("global"); err == nil {
		t.Fatal("mode switch after shutdown was not refused")
	}
	if l := readFile(t, nftLog) + readFile(t, hookLog); l != "" {
		t.Fatalf("guard/DNS touched after shutdown:\n%s", l)
	}
}

// Stop and cleanup removal failures are returned and stay red; a
// cleanup that then succeeds clears the stopped red text.
func TestStopAndCleanupRemoveFailure(t *testing.T) {
	dir, _ := statefulNft(t)
	hook, _ := hookScript(t, dir)
	oldWait := dnsRestartWait
	dnsRestartWait = 0
	defer func() { dnsRestartWait = oldWait }()
	c := testClient()
	c.cfg.StateDir, c.cfg.Hook = dir, hook
	c.status = newStatusWriter(dir)
	c.dns.Store(&dnsproxy.Proxy{})
	c.takeOver()

	_ = os.WriteFile(filepath.Join(dir, "fail"), nil, 0o644)      // guard cannot be removed
	_ = os.WriteFile(filepath.Join(dir, "fail-hook"), nil, 0o644) // dnsmasq cannot be restored
	err := c.shutdownGuard(false)
	if err == nil || !strings.Contains(err.Error(), "guard not removed") ||
		!strings.Contains(err.Error(), "dnsmasq not restored") {
		t.Fatalf("shutdown removal failures not reported together: %v", err)
	}
	if err := Cleanup(c.cfg); err == nil ||
		!strings.Contains(err.Error(), "guard not removed") ||
		!strings.Contains(err.Error(), "dnsmasq not restored") {
		t.Fatalf("cleanup removal failures not reported together: %v", err)
	}
	if st := statusOf(t, dir); st.State != StateStopped || st.GuardError == "" || st.DNSError == "" {
		t.Fatalf("cleanup failure not red in the stopped status: %+v", st)
	} else if strings.Contains(st.GuardError, st.DNSError) {
		t.Fatalf("cleanup dns failure shown twice: %+v", st)
	}
	_ = os.Remove(filepath.Join(dir, "fail"))
	_ = os.Remove(filepath.Join(dir, "fail-hook"))
	if err := Cleanup(c.cfg); err != nil {
		t.Fatal(err)
	}
	if st := statusOf(t, dir); st.GuardError != "" || st.DNSError != "" || st.KillSwitch {
		t.Fatalf("stopped red text left after cleanup succeeded: %+v", st)
	}
}

// A claim that keeps failing must not steal ownership back from a newer
// kmvpn that claimed meanwhile, and while it fails (previous owner dead)
// ensure and the DNS reconcile still keep the block in place, red.
func TestClaimRetryYieldsToNewerOwner(t *testing.T) {
	dir, _ := statefulNft(t)
	hook, hookLog := hookScript(t, dir)
	c := testClient()
	c.cfg.StateDir, c.cfg.Hook, c.pid = dir, hook, 424242
	c.status = newStatusWriter(dir)
	c.dns.Store(&dnsproxy.Proxy{})
	_ = os.WriteFile(filepath.Join(dir, "owner.pid"), []byte("999999"), 0o644) // previous owner, dead
	_ = os.MkdirAll(filepath.Join(dir, "owner.pid.tmp.424242", "x"), 0o755)    // claim cannot be written
	marker := filepath.Join(dir, "shutdown")
	_ = os.WriteFile(marker, nil, 0o644)
	_ = os.WriteFile(filepath.Join(dir, "fail-hook"), nil, 0o644) // pin fails too
	c.takeOver()
	if st := statusOf(t, dir); !strings.Contains(st.GuardError, "owner claim") {
		t.Fatalf("claim failure not red: %+v", st)
	}

	// claim still failing: ensure puts the guard back and the pin is
	// reconciled anyway; the marker stays held and the red text stays
	_ = os.Remove(filepath.Join(dir, "fail-hook"))
	_ = os.Remove(filepath.Join(dir, "table-"+guardNftTable)) // fw4 reload
	_ = os.Remove(hookLog)
	c.fwTick("check", false)
	if !fileExists(filepath.Join(dir, "table-"+guardNftTable)) {
		t.Fatal("ensure did not run while the claim was failing")
	}
	if h := readFile(t, hookLog); !strings.Contains(h, "hook dns "+c.dnsListenServer()) || !c.dnsPinned.Load() {
		t.Fatalf("DNS not reconciled while the claim was failing:\n%s", h)
	}
	if st := statusOf(t, dir); !strings.Contains(st.GuardError, "owner claim") {
		t.Fatalf("claim red text gone while still failing: %+v", st)
	}
	if !fileExists(marker) {
		t.Fatal("marker released although the claim failed")
	}

	// a newer kmvpn claims and writes its status: the retry must yield,
	// not steal ownership or overwrite the status back
	daemon := startHelperKmvpn(t, dir)
	_ = os.WriteFile(filepath.Join(dir, "owner.pid"), []byte(strconv.Itoa(daemon.Process.Pid)), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "status.json"), []byte(`{"state":"connected","updated":1}`), 0o644)
	c.fwTick("check", false)
	if b := readFile(t, filepath.Join(dir, "owner.pid")); b != strconv.Itoa(daemon.Process.Pid) {
		t.Fatalf("claim retry stole ownership back: owner.pid=%s", b)
	}
	if errText(&c.claimErr) != "" {
		t.Fatal("claimErr not cleared on yielding to the newer owner")
	}
	if st := statusOf(t, dir); st.State != StateConnected || st.GuardError != "" {
		t.Fatalf("newer kmvpn's status overwritten: %+v", st)
	}
	if err := c.init(context.Background()); !errors.Is(err, errSuperseded) {
		t.Fatalf("init after yielding: %v, want errSuperseded", err)
	}
}

// The previous owner still exiting is not a newer one: a claim retry may
// overwrite it (that is the takeover), once the write works again.
func TestClaimRetryOverwritesPreviousOwner(t *testing.T) {
	dir, _ := statefulNft(t)
	hook, _ := hookScript(t, dir)
	daemon := startHelperKmvpn(t, dir) // the previous kmvpn, still running
	_ = os.WriteFile(filepath.Join(dir, "owner.pid"), []byte(strconv.Itoa(daemon.Process.Pid)), 0o644)
	c := testClient()
	c.cfg.StateDir, c.cfg.Hook, c.pid = dir, hook, 424243
	c.status = newStatusWriter(dir)
	c.dns.Store(&dnsproxy.Proxy{})
	_ = os.MkdirAll(filepath.Join(dir, "owner.pid.tmp.424243", "x"), 0o755)
	marker := filepath.Join(dir, "shutdown")
	_ = os.WriteFile(marker, nil, 0o644)
	c.takeOver()
	_ = os.Remove(filepath.Join(dir, "table-"+guardNftTable))
	c.fwTick("check", false) // claim still blocked, ensure still runs
	if c.tookOver.Load() || errText(&c.claimErr) == "" {
		t.Fatal("yielded to the previous owner instead of retrying the claim")
	}
	if !fileExists(filepath.Join(dir, "table-"+guardNftTable)) {
		t.Fatal("ensure did not run while the claim was failing")
	}
	_ = os.RemoveAll(filepath.Join(dir, "owner.pid.tmp.424243"))
	c.fwTick("check", false)
	if !c.isOwner() || errText(&c.claimErr) != "" {
		t.Fatal("claim retry did not take over from the previous owner")
	}
	if st := statusOf(t, dir); st.GuardError != "" {
		t.Fatalf("claim red text left after the claim succeeded: %+v", st)
	}
	if fileExists(marker) {
		t.Fatal("marker held after the claim succeeded")
	}
}

// The other backend's guard is only removed once the chosen guard is
// loaded; until then otherErr stays red (a pause is not silently blocked
// by the stale kill switch) and fwWatch retries the removal.
func TestOtherBackendLeftoverWaitsForGuard(t *testing.T) {
	f := withFakeIpt(t)
	f.save[false] = savedGuard // iptables leftovers: guard + NTP chains
	dir, _ := statefulNft(t)
	hook, _ := hookScript(t, dir)
	c := testClient()
	c.cfg.StateDir, c.cfg.Hook = dir, hook
	c.cfg.Mode, c.cfg.ChosenMode = "smart", "smart" // switched to global below
	cn := filepath.Join(dir, "cn.txt")
	_ = os.WriteFile(cn, []byte("1.0.1.0/24\n"), 0o644)
	c.cfg.CNRouteFile, c.cfg.CNUpdateFile = cn, cn+".none"
	c.cfg.DNSListen = "127.0.0.1:0"
	c.status = newStatusWriter(dir)
	c.dns.Store(&dnsproxy.Proxy{})
	_ = os.WriteFile(filepath.Join(dir, "fail"), nil, 0o644) // chosen guard cannot load
	c.takeOver()
	if st := statusOf(t, dir); !strings.Contains(st.GuardError, "other firewall backend") {
		t.Fatalf("other backend leftover not red while the guard is not loaded: %+v", st)
	}
	if strings.Contains(strings.Join(f.calls, "\n"), "-D FORWARD") {
		t.Fatal("other guard removed before the chosen guard was loaded")
	}
	calls := len(f.calls)
	c.fwTick("check", false) // guard still not loaded: not cleared, not removed
	if c.otherErr == "" || strings.Contains(strings.Join(f.calls, "\n"), "-D FORWARD") {
		t.Fatalf("otherErr cleared while the guard is not loaded: %q", c.otherErr)
	}
	if len(f.calls) != calls {
		t.Fatalf("other backend commands rerun while the guard is not loaded: %v", f.calls[calls:])
	}
	c.pauseKillSwitch() // paused, but the stale guard may still block: say so
	if st := statusOf(t, dir); !st.KillSwitchPaused || !strings.Contains(st.GuardError, "other firewall backend") {
		t.Fatalf("pause blocked by the leftover without red text: %+v", st)
	}

	_ = os.Remove(filepath.Join(dir, "fail"))
	f.calls = nil
	if err := c.chooseMode("global", "global"); err != nil { // guard loads (paused) in the switch
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(f.calls, "\n"), "-D FORWARD -i br-lan -j kmvpn_guard") {
		t.Fatalf("other guard not removed once the chosen guard loaded:\n%s", strings.Join(f.calls, "\n"))
	}
	if c.otherErr != "" {
		t.Fatalf("otherErr left after the removal succeeded: %q", c.otherErr)
	}
	if st := statusOf(t, dir); st.GuardError != "" {
		t.Fatalf("other backend red text left after removal: %+v", st)
	}
}

// Switching mode with the tunnel down recomputes dnsWant and reconciles
// it before the forwarder is closed: dnsmasq must not be left pointing
// at a dead forwarder with want/have agreeing and no red text.
func TestSwitchModeTunnelDownDNS(t *testing.T) {
	dir, _ := statefulNft(t)
	hook, hookLog := hookScript(t, dir)
	cn := filepath.Join(dir, "cn.txt")
	_ = os.WriteFile(cn, []byte("1.0.1.0/24\n"), 0o644)
	off := false
	c := testClient()
	c.cfg.StateDir, c.cfg.Hook = dir, hook
	c.cfg.Mode, c.cfg.ChosenMode = "smart", "smart"
	c.cfg.KillSwitch, c.cfg.BlockIPv6 = &off, &off
	c.cfg.CNRouteFile, c.cfg.CNUpdateFile = cn, cn+".none"
	c.cfg.DNSListen = "127.0.0.1:0"
	c.status = newStatusWriter(dir)
	if err := c.loadCN(); err != nil {
		t.Fatal(err)
	}
	if err := c.setupDNS(); err != nil { // split DNS forwarder
		t.Fatal(err)
	}
	c.guard, c.wantKS = c.guardOptions(), false
	c.armKillSwitch()
	// as after a connected session: dnsmasq on the forwarder, confirmed
	listen := c.dnsListenServer()
	c.setDNSWant(listen)
	c.dnsMu.Lock()
	c.dnsHave, c.dnsKnown = listen, true
	c.dnsMu.Unlock()
	c.dnsPinned.Store(true)

	// smart -> global, tunnel down: the forwarder goes away, so
	// dnsmasq must be moved off it first; a hook failure is red
	_ = os.WriteFile(filepath.Join(dir, "fail-hook"), nil, 0o644)
	_ = os.Remove(hookLog)
	if err := c.chooseMode("global", "global"); err != nil {
		t.Fatal(err)
	}
	if c.dns.Load() != nil {
		t.Fatal("forwarder still running in global mode without the kill switch")
	}
	c.dnsMu.Lock()
	want := c.dnsWant
	c.dnsMu.Unlock()
	if want != "" {
		t.Fatalf("dnsWant %q after switching down, want \"\"", want)
	}
	if h := readFile(t, hookLog); !strings.Contains(h, "hook dns \n") {
		t.Fatalf("dnsmasq not moved off the closing forwarder:\n%s", h)
	}
	if st := statusOf(t, dir); !strings.Contains(st.DNSError, "not restored") {
		t.Fatalf("failed unpin on mode switch not red: %+v", st)
	}
	_ = os.Remove(filepath.Join(dir, "fail-hook"))
	_ = os.Remove(hookLog)
	c.fwTick("check", false) // fwWatch retries the unpin
	if h := readFile(t, hookLog); !strings.Contains(h, "hook dns \n") || c.dnsPinned.Load() {
		t.Fatalf("unpin not retried by fwWatch:\n%s", h)
	}
	if st := statusOf(t, dir); st.DNSError != "" {
		t.Fatalf("dns_error left after the unpin succeeded: %+v", st)
	}

	// global -> smart, tunnel down, kill switch off: the forwarder
	// starts but dnsmasq stays on the normal upstream until the
	// tunnel is up (down state), then pointDNS pins it for split DNS
	if err := c.chooseMode("smart", "smart"); err != nil {
		t.Fatal(err)
	}
	defer c.dns.Load().Close()
	c.dnsMu.Lock()
	want = c.dnsWant
	c.dnsMu.Unlock()
	if c.dns.Load() == nil || want != "" {
		t.Fatalf("smart down: forwarder %v dnsWant %q", c.dns.Load(), want)
	}
	up := &upState{c: c, vpnDNS: net.IPv4(8, 8, 8, 8)}
	up.pointDNSLocked()
	if !c.dnsPinned.Load() {
		t.Fatal("split DNS not pinned when the tunnel came up")
	}
}

// guardErrShown dedups only on a status write that really landed: a
// failed write (disk full, the same cause as claim/lock failures) must
// not mark the red text as shown, or it would never come back.
func TestGuardErrorShownOnlyWhenWritten(t *testing.T) {
	dir, _ := statefulNft(t)
	hook, _ := hookScript(t, dir)
	c := testClient()
	c.cfg.StateDir, c.cfg.Hook = dir, hook
	c.status = newStatusWriter(dir)
	c.dns.Store(&dnsproxy.Proxy{})
	c.takeOver()

	blocker := filepath.Join(dir, "status.json.tmp."+strconv.Itoa(os.Getpid()))
	_ = os.MkdirAll(filepath.Join(blocker, "x"), 0o755) // status writes fail
	c.guardMu.Lock()
	c.ensureErr = "ensure failed for test"
	c.guardMu.Unlock()
	c.armKillSwitch() // rewrites GuardError, but the write fails
	if strings.Contains(c.guardErrShown, "ensure failed") {
		t.Fatal("arm marked the red text shown although the status write failed")
	}
	c.publishGuardError()
	if strings.Contains(c.guardErrShown, "ensure failed") {
		t.Fatal("publish marked the red text shown although the status write failed")
	}
	_ = os.RemoveAll(blocker)
	c.publishGuardError() // fwWatch does this every tick
	if st := statusOf(t, dir); !strings.Contains(st.GuardError, "ensure failed") {
		t.Fatalf("red text not republished after the status write recovered: %+v", st)
	}

	// pause has the same dedup path
	_ = os.MkdirAll(filepath.Join(blocker, "x"), 0o755)
	c.guardMu.Lock()
	c.ensureErr, c.guardErr = "", "guard failed for test"
	c.guardMu.Unlock()
	c.pauseKillSwitch()
	if strings.Contains(c.guardErrShown, "guard failed") {
		t.Fatal("pause marked the red text shown although the status write failed")
	}
	_ = os.RemoveAll(blocker)
	c.publishGuardError()
	if st := statusOf(t, dir); !strings.Contains(st.GuardError, "guard failed") {
		t.Fatalf("pause red text not republished after recovery: %+v", st)
	}
}

// Cleanup failures that return early still go red in the stopped
// status: no flock, and NTP removal failing while shutting down.
func TestCleanupFailureRedStopped(t *testing.T) {
	dir := t.TempDir()
	_ = os.Mkdir(filepath.Join(dir, "guard.lock"), 0o755) // flock cannot be taken
	_ = os.WriteFile(filepath.Join(dir, "status.json"), []byte(`{"state":"connected","updated":1}`), 0o644)
	cfg := testClient().cfg
	cfg.StateDir, cfg.Hook = dir, ""
	if err := Cleanup(cfg); err == nil || !strings.Contains(err.Error(), "guard lock") {
		t.Fatalf("cleanup flock failure: %v", err)
	}
	if st := statusOf(t, dir); st.State != StateStopped || !strings.Contains(st.GuardError, "guard lock") {
		t.Fatalf("cleanup flock failure not red in the stopped status: %+v", st)
	}

	dir2, _ := statefulNft(t)
	_ = os.WriteFile(filepath.Join(dir2, "fail"), nil, 0o644)     // NTP removal fails
	_ = os.WriteFile(filepath.Join(dir2, "shutdown"), nil, 0o644) // shutting down
	_ = os.WriteFile(filepath.Join(dir2, "status.json"), []byte(`{"dns_error":"stale","accel_error":"stale","updated":1}`), 0o644)
	cfg2 := testClient().cfg
	cfg2.StateDir, cfg2.Hook = dir2, ""
	if err := Cleanup(cfg2); err == nil || !strings.Contains(err.Error(), "NTP bypass not removed") {
		t.Fatalf("cleanup NTP failure while shutting down: %v", err)
	}
	if st := statusOf(t, dir2); st.State != StateStopped ||
		!strings.Contains(st.GuardError, "NTP bypass not removed") || st.NTPError != "" || st.DNSError != "" || st.AccelError != "" {
		t.Fatalf("cleanup NTP failure not red (once) in the stopped status: %+v", st)
	}
}
