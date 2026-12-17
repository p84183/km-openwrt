package client

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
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
	if err := os.WriteFile(filepath.Join(dir, "nft"), []byte("#!/bin/sh\n[ -e "+dir+"/fail ] && exit 1\n(echo ---; cat) >> "+nftLog+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	cn := filepath.Join(dir, "cn.txt")
	_ = os.WriteFile(cn, []byte("1.0.1.0/24\n"), 0o644)

	flag, calls := "HK", 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		if err := c.loadCN(); err != nil {
			t.Fatal(err)
		}
		c.setupDNS()
		proxy := c.dns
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
			if c.dns == nil || c.dns != proxy || !c.dnsPinned || (c.cn != nil) != cnSet || c.dns.VPNOnly != (want == "global") || c.dns.NoAAAA != (want == "global") {
				t.Fatalf("%s: dns forwarder %+v", want, c.dns)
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

		c.dns.Close()
	}
	if calls != 8 {
		t.Errorf("%d line requests", calls)
	}
}
