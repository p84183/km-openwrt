package client

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/p84183/km-openwrt/internal/api"
	"github.com/p84183/km-openwrt/internal/netcfg"
)

func TestSmartModeOnlyOnMainlandLines(t *testing.T) {
	dir := t.TempDir()
	lines := filepath.Join(dir, "lines.json")
	if err := os.WriteFile(lines, []byte(`[
		{"LineId":1,"LineImage":"cn","Servers":[{"LineServerId":108}]},
		{"LineId":2,"LineImage":"HK","Servers":[{"LineServerId":101}]},
		{"LineId":3}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgFile := filepath.Join(dir, "config.json")
	for _, tc := range []struct{ name, opts, mode, dns string }{
		{"mainland line", `"mode":"smart","line_id":1`, "smart", "split"},
		{"Hong Kong line", `"mode":"smart","line_id":2`, "global", "vpn"},
		{"line without flag", `"mode":"smart","line_id":3`, "global", "vpn"},
		{"unknown line", `"mode":"smart","line_id":9`, "smart", "split"},
		{"automatic", `"mode":"smart"`, "smart", "split"},
		{"automatic, HK server", `"mode":"smart","server_id":101`, "global", "vpn"},
		{"global", `"mode":"global","line_id":1`, "global", "vpn"},
	} {
		if err := os.WriteFile(cfgFile, []byte(`{"account":1,"token":"t","lines_file":"`+filepath.ToSlash(lines)+`",`+tc.opts+`}`), 0o644); err != nil {
			t.Fatal(err)
		}
		c, err := LoadConfig(cfgFile)
		if err != nil {
			t.Fatal(err)
		}
		if c.Mode != tc.mode || c.DNSMode() != tc.dns || c.BlockIPv6Effective() != (tc.mode == "global") {
			t.Errorf("%s: mode %s dns %s", tc.name, c.Mode, c.DNSMode())
		}
	}
}

// The fresh list moves the line to another country: the mode follows in the
// same run, the kill switch table is replaced and never just removed, and a
// list that cannot be saved does not matter.
func TestSwitchMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	dir := t.TempDir()
	nftLog := filepath.Join(dir, "log")
	if err := os.WriteFile(filepath.Join(dir, "nft"), []byte("#!/bin/sh\n[ -e "+dir+"/fail ] && exit 1\n(echo ---; cat \"$2\") >> "+nftLog+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	cn := filepath.Join(dir, "cn.txt")
	_ = os.WriteFile(cn, []byte("1.0.1.0/24\n"), 0o644)

	flag, calls := "HK", 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		fmt.Fprintf(w, `{"Status":1,"Data":[{"LineId":2,"LineImage":%q}]}`, flag)
	}))
	defer srv.Close()

	for _, lineID := range []int{0, 2} {
		flag = "HK"
		cfg := &Config{Account: 1, Token: "t", LineID: lineID, Mode: "smart", ChosenMode: "smart", APIURL: srv.URL,
			StateDir: dir, CNRouteFile: cn, CNUpdateFile: filepath.Join(dir, "none"), DNSListen: "127.0.0.1:0",
			LinesFile: filepath.Join(cn, "cannot", "save")}
		cfg.setDefaults()
		c := New(cfg)
		c.api.HTTP = srv.Client()
		if err := c.loadCN(); err != nil {
			t.Fatal(err)
		}
		if err := c.setupDNS(); err != nil {
			t.Fatal(err)
		}
		proxy := c.dns.Load()
		c.guard, c.wantKS = c.guardOptions(), true
		c.dnsWait = 0
		c.armKillSwitch()
		_ = os.Remove(nftLog)

		step := func(want string, cnSet bool) {
			t.Helper()
			id, err := c.lineID(context.Background())
			if err != nil || id != 2 || c.cfg.Mode != want {
				t.Fatalf("line %d mode %s err %v, want %s", id, c.cfg.Mode, err, want)
			}
			b, _ := os.ReadFile(nftLog)
			_ = os.Remove(nftLog)
			if n := strings.Count(string(b), "---"); n != 1 || !strings.Contains(string(b), "reject with tcp reset") || strings.Contains(string(b), "@cn") != cnSet {
				t.Fatalf("%s: %d nft calls:\n%s", want, n, b)
			}
			if c.dns.Load() == nil || c.dns.Load() != proxy || !c.dnsPinned.Load() || (c.cn != nil) != cnSet || c.dns.Load().VPNOnly != (want == "global") || c.dns.Load().NoAAAA != (want == "global") {
				t.Fatalf("%s: dns forwarder %+v", want, c.dns.Load())
			}
		}
		step("global", false)
		flag = "cn"
		step("smart", true)

		// nft fails: old mode and old table stay, the caller retries
		flag = "HK"
		_ = os.WriteFile(filepath.Join(dir, "fail"), nil, 0o644)
		if _, err := c.lineID(context.Background()); err == nil || c.cfg.Mode != "smart" {
			t.Fatalf("mode %s err %v", c.cfg.Mode, err)
		}
		_ = os.Remove(filepath.Join(dir, "fail"))
		step("global", false)

		c.dns.Load().Close()
	}
	if calls != 8 {
		t.Errorf("%d line requests", calls)
	}
}

// Only the mode changes in the config (SIGHUP) while connected: the tunnel
// stays, new routes come before the kill switch and old ones go last.
func TestReloadModeWhileConnected(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	dir := t.TempDir()
	write := func(name, s string, perm os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(s), perm); err != nil {
			t.Fatal(err)
		}
		return p
	}
	events := filepath.Join(dir, "events")
	write("nft", "#!/bin/sh\n[ -e "+dir+"/fail ] && exit 1\ncat \"$2\" >/dev/null || exit 1; echo guard >> "+events+"\n", 0o755)
	hook := write("hook", "#!/bin/sh\necho hook $1 $DNS_SERVER >> "+events+"\n", 0o755)
	cn := write("cn.txt", "1.0.1.0/24\n9.9.9.0/24\n", 0o644)
	lines := write("lines.json", `[{"LineId":1,"LineImage":"CN"},{"LineId":2,"LineImage":"HK"}]`, 0o644)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	defer func(f func(string, []*net.IPNet, []*net.IPNet) (int, error)) { changeRoutes = f }(changeRoutes)
	failing := 0 // how many of the routes to add fail
	stuck := 0   // how many times deleting fails
	changeRoutes = func(_ string, add, del []*net.IPNet) (int, error) {
		f, err := os.OpenFile(events, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			return 0, err
		}
		defer f.Close()
		_, err = fmt.Fprintln(f, "routes", add, del)
		if len(del) > 0 && stuck > 0 {
			stuck--
			return 1, err
		}
		return min(failing, len(add)), err
	}

	for _, tc := range []struct {
		ks            bool
		smart, global string
	}{
		// kill switch: dnsmasq stays on the forwarder the whole time
		{ks: true,
			global: "routes [0.0.0.0/1 128.0.0.0/1] []\nguard\nhook flush\nroutes [] [1.0.1.0/24]\n",
			smart:  "routes [1.0.1.0/24] []\nguard\nhook flush\nroutes [] [0.0.0.0/1 128.0.0.0/1]\n"},
		// without it dnsmasq moves between the forwarder and the VPN's DNS
		{ks: false,
			global: "routes [0.0.0.0/1 128.0.0.0/1] []\nguard\nhook dns 8.8.8.8\nhook flush\nroutes [] [1.0.1.0/24]\n",
			smart:  "routes [1.0.1.0/24] []\nguard\nhook dns 127.0.0.1#0\nhook flush\nroutes [] [0.0.0.0/1 128.0.0.0/1]\n"},
	} {
		conf := func(mode string) string {
			return write("config.json", fmt.Sprintf(`{"account":1,"token":"t","line_id":1,"mode":%q,"kill_switch":%v,"block_ipv6":false,
				"hook":%q,"state_dir":%q,"cn_route_file":%q,"cn_update_file":%q,"lines_file":%q,"dns_listen":"127.0.0.1:0"}`,
				mode, tc.ks, hook, dir, cn, dir+"/none", lines), 0o644)
		}
		cfg, err := LoadConfig(conf("smart"))
		if err != nil {
			t.Fatal(err)
		}
		c := New(cfg)
		c.dnsWait = 0
		if err := c.loadCN(); err != nil {
			t.Fatal(err)
		}
		if err := c.setupDNS(); err != nil {
			t.Fatal(err)
		}
		c.guard, c.wantKS = c.guardOptions(), tc.ks
		c.armKillSwitch()
		up := &upState{c: c, serverIP: net.IPv4(9, 9, 9, 9), tun: &netcfg.Tun{Name: "kmvpn0"}, vpnDNS: net.IPv4(8, 8, 8, 8)}
		up.pointDNSLocked()
		c.setUp(up)
		_ = os.Remove(events)

		reload := func(mode, want string) {
			t.Helper()
			c.ReloadMode(context.Background(), conf(mode))
			b, _ := os.ReadFile(events)
			_ = os.Remove(events)
			if c.cfg.Mode != mode || string(b) != want || (c.cn != nil) != (mode == "smart") {
				t.Fatalf("kill switch %v, mode %s (want %s):\n%swant\n%s", tc.ks, c.cfg.Mode, mode, b, want)
			}
		}
		armed := make(chan struct{})
		go func() { c.armKillSwitch(); close(armed) }() // for the race detector
		reload("global", tc.global)
		<-armed
		reload("global", "")
		reload("smart", tc.smart)

		// old routes cannot be deleted: one retry, then it shows in the status
		for n, want := range []bool{1: false, 2: true} {
			if n == 0 {
				continue
			}
			mode := []string{1: "global", 2: "smart"}[n]
			stuck = n
			if err := c.chooseMode(mode, mode); err != nil || c.cfg.Mode != mode {
				t.Fatalf("mode %s err %v", c.cfg.Mode, err)
			}
			b, _ := os.ReadFile(events)
			_ = os.Remove(events)
			if got := strings.Count(string(b), "routes [] ["); got != 2 || (c.status.s.Message != "") != want {
				t.Fatalf("%d deletes, message %q\n%s", got, c.status.s.Message, b)
			}
		}

		// one of the new routes fails: nothing changes
		failing = 1
		if err := c.chooseMode("global", "global"); err == nil {
			t.Fatal("no error with a route missing")
		}
		failing = 0
		b, _ := os.ReadFile(events)
		_ = os.Remove(events)
		if want := "routes [0.0.0.0/1 128.0.0.0/1] []\nroutes [] [0.0.0.0/1 128.0.0.0/1]\n"; string(b) != want || c.cfg.Mode != "smart" || c.cfg.ChosenMode != "smart" || c.cn == nil {
			t.Fatalf("route failed: mode %s\n%s", c.cfg.Mode, b)
		}

		// the kill switch table cannot be replaced: back to the old routes
		write("fail", "", 0o644)
		if err := c.chooseMode("global", "global"); err == nil && tc.ks {
			t.Fatal("no error")
		}
		_ = os.Remove(filepath.Join(dir, "fail"))
		b, _ = os.ReadFile(events)
		if want := "routes [0.0.0.0/1 128.0.0.0/1] []\nroutes [] [0.0.0.0/1 128.0.0.0/1]\n"; tc.ks && (string(b) != want || c.cfg.Mode != "smart" || c.cfg.ChosenMode != "smart" || c.cn == nil) {
			t.Fatalf("after a failure: mode %s\n%s", c.cfg.Mode, b)
		}
		_ = os.Remove(events)

		// another line in use (Hong Kong): smart and global are the same
		if tc.ks {
			if err := c.checkLine(&api.Line{LineID: 2, LineImage: "HK"}); err != nil || c.cfg.Mode != "global" {
				t.Fatalf("mode %s err %v", c.cfg.Mode, err)
			}
			_ = os.Remove(events)
			reload("global", "")
			c.ReloadMode(context.Background(), conf("smart"))
			if b, _ := os.ReadFile(events); c.cfg.Mode != "global" || c.cfg.ChosenMode != "smart" || len(b) > 0 {
				t.Fatalf("mode %s chosen %s\n%s", c.cfg.Mode, c.cfg.ChosenMode, b)
			}
		}
		if c.dns.Load() != nil {
			c.dns.Load().Close()
		}
	}
}

// The DNS forwarder cannot start: stay in the old mode, or dnsmasq would end
// up at the ISP's DNS.
func TestSwitchModeNeedsDNSForwarder(t *testing.T) {
	busy, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	defer func(f func(string, []*net.IPNet, []*net.IPNet) (int, error)) { changeRoutes = f }(changeRoutes)
	changeRoutes = func(string, []*net.IPNet, []*net.IPNet) (int, error) {
		t.Error("routes changed")
		return 0, nil
	}
	cn := filepath.Join(t.TempDir(), "cn.txt")
	_ = os.WriteFile(cn, []byte("1.0.1.0/24\n"), 0o644)
	off := false
	cfg := &Config{Account: 1, Token: "t", Mode: "global", ChosenMode: "global", KillSwitch: &off, BlockIPv6: &off,
		StateDir: t.TempDir(), CNRouteFile: cn, CNUpdateFile: cn + ".none", DNSListen: busy.LocalAddr().String()}
	cfg.setDefaults()
	c := New(cfg)
	c.setUp(&upState{c: c, serverIP: net.IPv4(9, 9, 9, 9), tun: &netcfg.Tun{Name: "kmvpn0"}, vpnDNS: net.IPv4(8, 8, 8, 8)})
	if err := c.chooseMode("smart", "smart"); err == nil {
		t.Fatal("no error")
	}
	if c.cfg.Mode != "global" || c.cfg.ChosenMode != "global" || c.dns.Load() != nil || c.cn != nil {
		t.Fatalf("mode %s chosen %s dns %v", c.cfg.Mode, c.cfg.ChosenMode, c.dns.Load())
	}
}
