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
	// a hook that blocks until the test releases it
	blocking := "#!/bin/sh\necho \"hook $1 $DNS_SERVER\" >> " + hookLog + "\n" +
		"if [ -e " + dir + "/block-hook ]; then touch " + dir + "/hook-started; " +
		"while [ ! -e " + dir + "/release ]; do sleep 0.05; done; fi\n"
	if err := os.WriteFile(hook, []byte(blocking), 0o755); err != nil {
		t.Fatal(err)
	}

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
	blocking := "#!/bin/sh\necho \"hook $1 $DNS_SERVER\" >> " + hookLog + "\n" +
		"if [ -e " + dir + "/block-hook ]; then touch " + dir + "/hook-started; " +
		"while [ ! -e " + dir + "/release ]; do sleep 0.05; done; fi\n"
	if err := os.WriteFile(hook, []byte(blocking), 0o755); err != nil {
		t.Fatal(err)
	}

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
	old.fwTick("check", true, "")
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
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep")
	}
	// a running process whose comm is kmvpn
	link := filepath.Join(dir, "kmvpn")
	if err := os.Symlink(sleep, link); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(link, "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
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
	if err := Cleanup(c.cfg); err != nil {
		t.Fatal(err)
	}
	if l := readFile(t, nftLog); !strings.Contains(l, "delete table ip "+guardNftTable) {
		t.Fatalf("cleanup after the owner died did not remove the guard:\n%s", l)
	}
	if h := readFile(t, hookLog); !strings.Contains(h, "hook dns \n") {
		t.Fatalf("cleanup did not restore DNS:\n%s", h)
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
	c2.fwTick("check", false, "")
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
	c.fwTick("check", false, "") // still failing
	if c.dnsPinned.Load() {
		t.Fatal("pin succeeded while the hook still fails")
	}
	_ = os.Remove(filepath.Join(dir, "fail-hook"))
	c.fwTick("check", false, "")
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
	c.fwTick("check", false, "")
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
