package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/p84183/km-openwrt/internal/api"
	"github.com/p84183/km-openwrt/internal/cnip"
	"github.com/p84183/km-openwrt/internal/dnsproxy"
)

func mustNets(t *testing.T, cidrs ...string) []*net.IPNet {
	t.Helper()
	var out []*net.IPNet
	for _, c := range cidrs {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

func TestGuardRulesetGlobal(t *testing.T) {
	r := guardRuleset(guardOptions{LAN: []string{"br-lan", "br-iot"}, Tun: "kmvpn0", KillSwitch: true, NTPDirect: true})
	for _, want := range []string{
		"delete table ip kmvpn_guard",
		"type filter hook forward priority filter - 1; policy accept;",
		`iifname != { "br-lan", "br-iot" } return`,
		`oifname "kmvpn0" return`,
		"ct direction reply return",
		"ip daddr { 0.0.0.0/8, 10.0.0.0/8,",
		"udp dport 123 return",
		"meta l4proto tcp counter reject with tcp reset",
		"counter reject with icmp type admin-prohibited",
	} {
		if !strings.Contains(r, want) {
			t.Errorf("missing %q in:\n%s", want, r)
		}
	}
	for _, bad := range []string{"@cn", "set cn", "dstnat"} {
		if strings.Contains(r, bad) {
			t.Errorf("global mode must not contain %q", bad)
		}
	}
	if r2 := guardRuleset(guardOptions{LAN: []string{"br-lan"}, Tun: "kmvpn0", KillSwitch: true}); strings.Contains(r2, "dport 123") {
		t.Error("ntp exception without ntp_direct")
	}
}

func TestGuardRulesetSmart(t *testing.T) {
	r := guardRuleset(guardOptions{LAN: []string{"br-lan"}, Tun: "kmvpn0", KillSwitch: true,
		CN: mustNets(t, "1.0.1.0/24", "1.0.2.0/23", "223.5.5.0/24")})
	for _, want := range []string{
		"set cn {", "flags interval; auto-merge;", "1.0.1.0/24, 1.0.2.0/23, 223.5.5.0/24\n",
		"ip daddr != @cn return",
	} {
		if !strings.Contains(r, want) {
			t.Errorf("missing %q in:\n%s", want, r)
		}
	}
	// the block must come after the cn test
	if strings.Index(r, "@cn return") > strings.Index(r, "reject with tcp reset") {
		t.Error("reject before the cn test")
	}
}

func TestGuardRulesetDNSRedirectOnly(t *testing.T) {
	r := guardRuleset(guardOptions{LAN: []string{"br-lan"}, Tun: "kmvpn0", DNSRedirect: true})
	if strings.Contains(r, "chain forward") {
		t.Error("kill switch rules without kill switch")
	}
	if !strings.Contains(r, `iifname { "br-lan" } ip daddr != {`) || !strings.Contains(r, "udp dport 53 counter redirect to :53") || !strings.Contains(r, "tcp dport 53 counter redirect to :53") || strings.Contains(r, "th dport") {
		t.Errorf("no dns redirect:\n%s", r)
	}
}

func TestKillSwitchDefaults(t *testing.T) {
	var c Config
	if err := json.Unmarshal([]byte(`{"account":1,"token":"x"}`), &c); err != nil {
		t.Fatal(err)
	}
	c.setDefaults()
	if !c.KillSwitchOn() || c.DNSRedirect {
		t.Fatalf("defaults: kill switch %v, dns redirect %v", c.KillSwitchOn(), c.DNSRedirect)
	}
	if len(c.LANDevices) != 1 || c.LANDevices[0] != "br-lan" {
		t.Fatalf("lan devices %v", c.LANDevices)
	}
	c = Config{}
	_ = json.Unmarshal([]byte(`{"kill_switch":false,"lan_devices":["br-lan","eth1"]}`), &c)
	c.setDefaults()
	if c.KillSwitchOn() || len(c.LANDevices) != 2 {
		t.Fatalf("explicit: %v %v", c.KillSwitchOn(), c.LANDevices)
	}
}

func TestOwner(t *testing.T) {
	c := testClient()
	c.cfg.StateDir = t.TempDir()
	if !c.isOwner() {
		t.Fatal("unclaimed should count as owner")
	}
	c.claimOwner()
	if !c.isOwner() {
		t.Fatal("not owner after claim")
	}
	_ = os.WriteFile(c.ownerFile(), []byte("1"), 0o644) // a newer kmvpn
	if c.isOwner() {
		t.Fatal("still owner after another process claimed it")
	}
}

// TestGuardRulesetKernel loads the rulesets into a real kernel, in a
// throwaway network namespace. Skipped where nft or user namespaces are
// not available (the CI runner may lack them).
//
// KMVPN_TEST_NFT names the nft binary to use (CI also runs this with nft
// 0.9.2, the OpenWrt 19.07 version); with it set, a missing nft or
// namespace fails the test instead of skipping it.
func TestGuardRulesetKernel(t *testing.T) {
	nftBin := os.Getenv("KMVPN_TEST_NFT")
	skip := t.Skip
	if nftBin != "" {
		skip = t.Fatal
	} else {
		nftBin = "nft"
	}
	if _, err := exec.LookPath(nftBin); err != nil {
		skip("nft not installed")
	}
	// root needs no user namespace (Ubuntu's AppArmor limits those)
	ns := "-rn"
	if os.Geteuid() == 0 {
		ns = "-n"
	}
	if out, err := exec.Command("unshare", ns, nftBin, "list", "ruleset").CombinedOutput(); err != nil {
		skip("cannot create a network namespace:", err, string(out))
	}
	if v, err := exec.Command(nftBin, "--version").Output(); err == nil {
		t.Logf("%s", strings.TrimSpace(string(v)))
	}
	cn, err := cnip.Load("../../openwrt/kmvpn/files/usr/share/kmvpn/cn_ip.txt")
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]guardOptions{
		"global": {LAN: []string{"br-lan"}, Tun: "kmvpn0", KillSwitch: true, NTPDirect: true, DNSRedirect: true},
		"smart":  {LAN: []string{"br-lan", "wlan0"}, Tun: "kmvpn0", KillSwitch: true, NTPDirect: true, CN: cn.Nets},
		"dns":    {LAN: []string{"br-lan"}, Tun: "kmvpn0", DNSRedirect: true},
		"ipv6":   {LAN: []string{"br-lan"}, Tun: "kmvpn0", KillSwitch: true, BlockIPv6: true},
		"v6only": {LAN: []string{"br-lan"}, Tun: "kmvpn0", BlockIPv6: true},
		"off":    {LAN: []string{"br-lan"}, Tun: "kmvpn0"}, // only deletes (guardDown)
	}
	scripts := map[string]string{
		"probe":    nftProbe, // must pass where the rules load (firewall.go)
		"ntp":      ntpRuleset("eth0", "kmvpn0"),
		"ntp-down": fmt.Sprintf("table ip %[1]s\ndelete table ip %[1]s\n", ntpNftTable),
	}
	for name, o := range cases {
		scripts[name] = guardRuleset(o)
	}
	for name, script := range scripts {
		o := cases[name]
		// load twice: the second run must replace the first (restart after a crash)
		f, err := os.CreateTemp(t.TempDir(), "rules")
		if err != nil {
			t.Fatal(err)
		}
		f.WriteString(script)
		f.Close()
		cmd := exec.Command("unshare", ns, "sh", "-c", `"$2" -f "$1" && "$2" -f "$1" && { for t in "ip kmvpn_guard" "ip6 kmvpn_guard6" "ip kmvpn_ntp"; do "$2" list table $t 2>/dev/null; done; true; }`, "sh", f.Name(), nftBin)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%s: %v\n%s", name, err, out)
		}
		if o.KillSwitch && !strings.Contains(string(out), "reject with tcp reset") {
			t.Errorf("%s: rules not loaded:\n%s", name, out)
		}
		if has := strings.Contains(string(out), `comment "ipv6 block"`); has != o.BlockIPv6 {
			t.Errorf("%s: ipv6 block loaded=%v, want %v:\n%s", name, has, o.BlockIPv6, out)
		}
		if o.CN != nil && !strings.Contains(string(out), "223.255.252.0/23") {
			t.Errorf("%s: cn set not loaded", name)
		}
		if o.DNSRedirect && strings.Count(string(out), "redirect to :53") != 2 {
			t.Errorf("%s: dns redirect not loaded:\n%s", name, out)
		}
		if name == "ntp" && !strings.Contains(string(out), "masquerade") {
			t.Errorf("ntp: rules not loaded:\n%s", out)
		}
	}
}

// An account error pauses the kill switch and gives dnsmasq back its
// normal upstream; the next login re-arms both. nft and the hook are
// replaced by scripts that log what they get.
func TestKillSwitchPauseOnAccountError(t *testing.T) {
	dir := t.TempDir()
	log := dir + "/log"
	fake := "#!/bin/sh\n{ echo \"nft $1\"; cat \"$2\"; } >> " + log + "\n"
	if err := os.WriteFile(dir+"/nft", []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	hook := dir + "/hook.sh"
	_ = os.WriteFile(hook, []byte("#!/bin/sh\necho \"hook $1 $DNS_SERVER\" >> "+log+"\n"), 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))

	c := testClient()
	c.cfg.StateDir, c.cfg.Hook = dir, hook
	c.dns.Store(&dnsproxy.Proxy{}) // forwarder running (not started: not needed here)
	c.guard, c.wantKS = c.guardOptions(), true

	read := func() string {
		b, _ := os.ReadFile(log)
		_ = os.Remove(log)
		return string(b)
	}
	c.armKillSwitch()
	if l := read(); !strings.Contains(l, "reject with tcp reset") || !strings.Contains(l, "hook dns 127.0.0.1#53535") {
		t.Fatalf("arm:\n%s", l)
	}
	c.pauseKillSwitch()
	// the IPv6 block (global mode) stays: it does not cut IPv4
	if l := read(); strings.Contains(l, `comment "kill switch"`) || !strings.Contains(l, "delete table ip kmvpn_guard") || !strings.Contains(l, "hook dns \n") ||
		!strings.Contains(l, `comment "ipv6 block"`) {
		t.Fatalf("pause:\n%s", l)
	}
	if c.guard.KillSwitch || c.dnsPinned.Load() {
		t.Fatal("still armed after pause")
	}
	c.armKillSwitch() // logged in again
	if l := read(); !strings.Contains(l, "reject with tcp reset") || !strings.Contains(l, "hook dns 127.0.0.1#53535") {
		t.Fatalf("re-arm:\n%s", l)
	}
	c.armKillSwitch() // already armed: nothing to do
	if l := read(); l != "" {
		t.Fatalf("second arm touched the firewall:\n%s", l)
	}
}

// On reboot "kmvpn cleanup" leaves the kill switch alone.
func TestCleanupOnShutdown(t *testing.T) {
	dir := t.TempDir()
	log := dir + "/log"
	_ = os.WriteFile(dir+"/nft", []byte("#!/bin/sh\ncat \"$2\" >> "+log+"\n"), 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	c := testClient()
	c.cfg.StateDir, c.cfg.Hook = dir, ""
	_ = os.WriteFile(dir+"/shutdown", nil, 0o644)
	_ = Cleanup(c.cfg)
	if b, _ := os.ReadFile(log); strings.Contains(string(b), guardNftTable) {
		t.Fatalf("kill switch removed while shutting down:\n%s", b)
	}
	_ = os.Remove(dir + "/shutdown")
	_ = Cleanup(c.cfg)
	if b, _ := os.ReadFile(log); !strings.Contains(string(b), "delete table ip "+guardNftTable) {
		t.Fatalf("kill switch not removed:\n%s", b)
	}
}

// During an update kmvpn-upgrade leaves the shutdown marker: the new kmvpn
// removes it only after it owns and has armed the kill switch, so the old
// kmvpn exiting meanwhile never lifts the block.
func TestTakeOverEndsUpdateHold(t *testing.T) {
	dir := t.TempDir()
	log := dir + "/log"
	marker := dir + "/shutdown"
	// nft and the hook log whether the marker was still there
	probe := "if [ -e " + marker + " ]; then m=held; else m=released; fi\n"
	_ = os.WriteFile(dir+"/nft", []byte("#!/bin/sh\n"+probe+"cat \"$2\" >/dev/null || exit 1; echo \"nft $m\" >> "+log+"\n"), 0o755)
	hook := dir + "/hook.sh"
	_ = os.WriteFile(hook, []byte("#!/bin/sh\n"+probe+"echo \"hook $1 $DNS_SERVER $m\" >> "+log+"\n"), 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))

	c := testClient()
	c.cfg.StateDir, c.cfg.Hook = dir, hook
	c.dns.Store(&dnsproxy.Proxy{})
	_ = os.WriteFile(marker, nil, 0o644)
	_ = os.WriteFile(dir+"/owner.pid", []byte("1"), 0o644) // the old kmvpn

	c.takeOver()
	b, _ := os.ReadFile(log)
	if l := string(b); !strings.Contains(l, "nft held") || !strings.Contains(l, "hook dns 127.0.0.1#53535 held") || strings.Contains(l, "released") {
		t.Fatalf("armed after the hold ended:\n%s", l)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("marker still there after taking over")
	}
	if !c.isOwner() {
		t.Fatal("not the owner")
	}
}

// A VPN that never connects since start lifts the kill switch after the
// grace period (the apps give up after one failed pass).
func TestKillSwitchPauseWhenNeverConnected(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(dir+"/nft", []byte("#!/bin/sh\ncat \"$2\" >/dev/null\n"), 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	old := bootWindow
	bootWindow = 0 // not "just booted": pause after the first failure
	defer func() { bootWindow = old }()

	c := testClient()
	c.cfg.StateDir = dir
	c.cfg.Hook = ""
	c.cfg.DNS = "none"
	c.status = newStatusWriter(dir)
	c.api = api.New("https://127.0.0.1:1", false, 7, "zh_tw", "1.9") // nothing listens

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = c.Run(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		b, _ := ReadStatus(dir)
		var st Status
		_ = json.Unmarshal(b, &st)
		if st.KillSwitchPaused && !st.KillSwitch && st.State == StateRetrying {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("kill switch not paused: %s", b)
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
}

func TestFirstConnectGrace(t *testing.T) {
	if _, ok := uptime(); !ok {
		t.Skip("no /proc/uptime")
	}
	old := bootWindow
	defer func() { bootWindow = old }()
	bootWindow = 1000 * time.Hour // the machine "just booted"
	if g := firstConnectGrace(); g != bootGrace {
		t.Fatalf("after boot: %s", g)
	}
	bootWindow = 0 // started by hand
	if g := firstConnectGrace(); g != 0 {
		t.Fatalf("by hand: %s", g)
	}
}

// An online update of the mainland list replaces the kill switch's cn set.
func TestGuardFollowsCNUpdate(t *testing.T) {
	dir := t.TempDir()
	log := dir + "/log"
	_ = os.WriteFile(dir+"/nft", []byte("#!/bin/sh\ncat \"$2\" >> "+log+"\n"), 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))

	c := testClient()
	c.cfg.Mode = "smart"
	c.cfg.StateDir, c.cfg.Hook = dir, ""
	c.cn, _ = cnip.Parse(strings.NewReader("1.0.1.0/24\n"))
	c.guard, c.wantKS = c.guardOptions(), true
	c.armKillSwitch()
	_ = os.Remove(log)

	l, _ := cnip.Parse(strings.NewReader("1.0.1.0/24\n36.0.0.0/8\n"))
	c.applyCN(l)
	b, _ := os.ReadFile(log)
	if !strings.Contains(string(b), "1.0.1.0/24, 36.0.0.0/8") {
		t.Fatalf("cn set not replaced:\n%s", b)
	}
}

func TestGuardRulesetIPv6(t *testing.T) {
	r := guardRuleset(guardOptions{LAN: []string{"br-lan"}, Tun: "kmvpn0", BlockIPv6: true})
	for _, want := range []string{
		"delete table ip6 kmvpn_guard6",
		"table ip6 kmvpn_guard6 {",
		`iifname != { "br-lan" } return`,
		"ip6 daddr { ::/128, ::1/128, fc00::/7, fe80::/10, ff00::/8 } return",
		"reject with icmpv6 type admin-prohibited",
	} {
		if !strings.Contains(r, want) {
			t.Errorf("missing %q in:\n%s", want, r)
		}
	}
	if strings.Contains(r, "table ip kmvpn_guard {") {
		t.Errorf("ipv6 block only: no ip table expected:\n%s", r)
	}
	// off: the ip6 table is only deleted (so turning it off removes it)
	r = guardRuleset(guardOptions{LAN: []string{"br-lan"}, Tun: "kmvpn0", KillSwitch: true})
	if !strings.Contains(r, "delete table ip6 kmvpn_guard6") || strings.Contains(r, "table ip6 kmvpn_guard6 {") {
		t.Errorf("ipv6 block off:\n%s", r)
	}
}

func TestBlockIPv6Effective(t *testing.T) {
	f := false
	for _, tc := range []struct {
		mode string
		v    *bool
		want bool
	}{{"global", nil, true}, {"global", &f, false}, {"smart", nil, false}} {
		c := &Config{Mode: tc.mode, BlockIPv6: tc.v}
		if got := c.BlockIPv6Effective(); got != tc.want {
			t.Errorf("mode=%s block_ipv6=%v: got %v, want %v", tc.mode, tc.v, got, tc.want)
		}
	}
}

// nft gets the script as a file, never on stdin: OpenWrt 19.07 has no
// /dev/stdin ("nft -f -" fails there). The file is removed afterwards.
func TestNftUsesFile(t *testing.T) {
	dir := t.TempDir()
	log := dir + "/log"
	fake := "#!/bin/sh\n[ \"$1\" = -f ] && [ \"$2\" != - ] && [ -f \"$2\" ] || exit 1\n{ echo \"$2\"; cat \"$2\"; } > " + log + "\n"
	_ = os.WriteFile(dir+"/nft", []byte(fake), 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	if err := nft("table ip x\n"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(log)
	path, body, _ := strings.Cut(string(b), "\n")
	if body != "table ip x\n" {
		t.Fatalf("nft got %q", b)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("temporary file %s left behind", path)
	}
}

// fakeNft makes nft a script that fails while dir/fail exists.
func fakeNft(t *testing.T) (dir string, fail func(bool)) {
	dir = t.TempDir()
	_ = os.WriteFile(dir+"/nft", []byte("#!/bin/sh\n[ -e "+dir+"/fail ] && { echo 'Could not process rule' >&2; exit 1; }\ncat \"$2\" >> "+dir+"/log\n"), 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return dir, func(on bool) {
		if on {
			_ = os.WriteFile(dir+"/fail", nil, 0o644)
		} else {
			_ = os.Remove(dir + "/fail")
		}
	}
}

// A guard that failed to load is tried again (fwWatch, every minute), also
// with only the DNS redirect on (no login re-arms it then).
func TestGuardRetryAfterFailure(t *testing.T) {
	dir, fail := fakeNft(t)
	c := testClient()
	c.cfg.StateDir, c.cfg.Hook = dir, ""
	c.status = newStatusWriter(dir)
	c.cfg.KillSwitch = new(bool) // off
	c.cfg.DNSRedirect = true
	c.guard, c.wantKS = c.guardOptions(), false
	fail(true)
	c.armKillSwitch()
	if c.guard.DNSRedirect || c.guardErr == "" || c.guardPending == nil {
		t.Fatalf("after the failure: guard %+v err %q", c.guard, c.guardErr)
	}
	c.retryGuard() // still failing: nothing changes
	if c.guard.DNSRedirect || c.guardPending == nil {
		t.Fatal("failed retry changed the state")
	}
	fail(false)
	c.retryGuard()
	if !c.guard.DNSRedirect || c.guardErr != "" || c.guardPending != nil {
		t.Fatalf("after the retry: guard %+v err %q", c.guard, c.guardErr)
	}
	if st := readStatus(t, dir); !st.DNSRedirect || st.GuardError != "" {
		t.Fatalf("status: %+v", st)
	}
}

// When arming again fails, what is still loaded (the DNS redirect kept
// through the pause) is what the page shows.
func TestGuardFailedReArmKeepsState(t *testing.T) {
	dir, fail := fakeNft(t)
	c := testClient()
	c.cfg.StateDir, c.cfg.Hook = dir, ""
	c.status = newStatusWriter(dir)
	c.cfg.DNSRedirect = true
	c.guard, c.wantKS = c.guardOptions(), true
	c.armKillSwitch()
	c.pauseKillSwitch()
	if c.guard.KillSwitch || !c.guard.DNSRedirect {
		t.Fatalf("paused: %+v", c.guard)
	}
	fail(true)
	c.armKillSwitch()
	if c.guard.KillSwitch || !c.guard.DNSRedirect || c.guardErr == "" {
		t.Fatalf("failed re-arm: %+v err %q", c.guard, c.guardErr)
	}
	if st := readStatus(t, dir); st.KillSwitch || !st.DNSRedirect || st.GuardError == "" {
		t.Fatalf("status: %+v", st)
	}
	// paused again before the retry: the retry must not arm the kill switch
	c.pauseKillSwitch()
	fail(false)
	c.retryGuard()
	if c.guard.KillSwitch || !c.guard.DNSRedirect {
		t.Fatalf("retry armed the kill switch during the pause: %+v", c.guard)
	}
}

// A mainland list that fails to load keeps the old one in c.guard; the
// retry loads the new one.
func TestGuardCNUpdateFailure(t *testing.T) {
	dir, fail := fakeNft(t)
	c := testClient()
	c.cfg.Mode = "smart"
	c.cfg.StateDir, c.cfg.Hook = dir, ""
	c.status = newStatusWriter(dir)
	c.cn, _ = cnip.Parse(strings.NewReader("1.0.1.0/24\n"))
	c.guard, c.wantKS = c.guardOptions(), true
	c.armKillSwitch()
	fail(true)
	l, _ := cnip.Parse(strings.NewReader("1.0.1.0/24\n36.0.0.0/8\n"))
	c.applyCN(l)
	if len(c.guard.CN) != 1 || c.guardPending == nil || len(c.guardPending.CN) != 2 {
		t.Fatalf("guard %v pending %v", c.guard.CN, c.guardPending)
	}
	// shown on the page, saying the old list still works
	if st := readStatus(t, dir); !strings.Contains(st.GuardError, "previous list is still in use") || !st.KillSwitch {
		t.Fatalf("status after the failed update: %+v", st)
	}
	fail(false)
	c.retryGuard()
	if len(c.guard.CN) != 2 || c.guardPending != nil {
		t.Fatalf("after the retry: %v", c.guard.CN)
	}
	if st := readStatus(t, dir); st.GuardError != "" {
		t.Fatalf("red text left after the retry: %q", st.GuardError)
	}
}

// A mode switch whose guard fails is rolled back; nothing of the new mode
// may be loaded later by retryGuard.
func TestGuardSwitchModeFailureNoRetry(t *testing.T) {
	dir, fail := fakeNft(t)
	c := testClient()
	c.cfg.StateDir, c.cfg.Hook, c.cfg.DNS = dir, "", "none"
	c.cfg.CNRouteFile = dir + "/cn.txt"
	c.cfg.CNUpdateFile = dir + "/none"
	_ = os.WriteFile(c.cfg.CNRouteFile, []byte("1.0.1.0/24\n"), 0o644)
	c.status = newStatusWriter(dir)
	c.guard, c.wantKS = c.guardOptions(), true
	c.armKillSwitch()
	fail(true)
	c.cnMu.Lock()
	err := c.switchMode("smart")
	c.cnMu.Unlock()
	if err == nil || c.cfg.Mode != "global" {
		t.Fatalf("switch: err %v mode %s", err, c.cfg.Mode)
	}
	if c.guardPending != nil {
		t.Fatalf("failed switch left a pending guard: %+v", c.guardPending)
	}
	fail(false)
	_ = os.Remove(dir + "/log")
	c.retryGuard()
	if b, _ := os.ReadFile(dir + "/log"); len(b) != 0 || c.guard.CN != nil {
		t.Fatalf("retry loaded the smart mode guard:\n%s", b)
	}
	// a switch that works clears an earlier failure from the page
	c.guardErr = "earlier"
	c.cnMu.Lock()
	err = c.switchMode("smart")
	c.cnMu.Unlock()
	if err != nil || c.guardErr != "" || readStatus(t, dir).GuardError != "" {
		t.Fatalf("err %v guardErr %q", err, c.guardErr)
	}
}

// A pause that failed to lift the kill switch is not undone by a mode
// switch: the switch loads the new mode with the kill switch lifted.
func TestGuardSwitchModeKeepsFailedPause(t *testing.T) {
	dir, fail := fakeNft(t)
	c := testClient()
	c.cfg.StateDir, c.cfg.Hook, c.cfg.DNS = dir, "", "none"
	c.cfg.CNRouteFile = dir + "/cn.txt"
	c.cfg.CNUpdateFile = dir + "/none"
	_ = os.WriteFile(c.cfg.CNRouteFile, []byte("1.0.1.0/24\n"), 0o644)
	c.status = newStatusWriter(dir)
	c.guard, c.wantKS = c.guardOptions(), true
	c.armKillSwitch()
	fail(true)
	c.pauseKillSwitch() // account error, but the kill switch stays loaded
	if !c.guard.KillSwitch || c.guardPending == nil || c.guardPending.KillSwitch {
		t.Fatalf("failed pause: guard %+v pending %+v", c.guard, c.guardPending)
	}
	fail(false)
	_ = os.Remove(dir + "/log")
	c.cnMu.Lock()
	err := c.switchMode("smart")
	c.cnMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if c.guard.KillSwitch || c.guardPending != nil {
		t.Fatalf("switch armed the paused kill switch: guard %+v pending %+v", c.guard, c.guardPending)
	}
	if b, _ := os.ReadFile(dir + "/log"); strings.Contains(string(b), `comment "kill switch"`) {
		t.Fatalf("kill switch loaded by the switch:\n%s", b)
	}
	if st := readStatus(t, dir); st.KillSwitch || st.Mode != "smart" {
		t.Fatalf("status: %+v", st)
	}
}
