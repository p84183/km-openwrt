package client

import (
	"os"
	"path/filepath"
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
