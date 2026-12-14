// kmvpn is the KM VPN client for OpenWrt routers.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/p84183/km-openwrt/internal/client"
)

var version = "dev"

const defaultConfig = "/var/etc/kmvpn.json"

func usage() {
	fmt.Fprintf(os.Stderr, `kmvpn %s

用法:
  kmvpn run    [-c config.json]   啟動 VPN（由 /etc/init.d/kmvpn 呼叫）
  kmvpn lines  [-c config.json]   取得線路清單（JSON），同時寫入 <state_dir>/lines.json
  kmvpn status [-c config.json]   顯示目前狀態（JSON）
  kmvpn rules  [-c config.json]   顯示 kill switch／強制區網 DNS 的 nftables 規則（不會套用）
  kmvpn cleanup [-c config.json]  清除 kmvpn 留下的防火牆規則與 DNS 設定（停止服務時自動執行）
  kmvpn version
`, version)
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd := os.Args[1]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	cfgPath := fs.String("c", defaultConfig, "config file")
	_ = fs.Parse(os.Args[2:])
	log.SetFlags(0)
	log.SetOutput(os.Stdout) // procd logs stdout as daemon.info, stderr as daemon.err

	switch cmd {
	case "run":
		cfg := mustConfig(*cfgPath)
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		log.Printf("kmvpn %s starting, account=%d mode=%s protocol=%s", version, cfg.Account, cfg.Mode, cfg.Protocol)
		_ = client.New(cfg).Run(ctx)
		log.Printf("kmvpn stopped")
	case "lines":
		cfg := mustConfig(*cfgPath)
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		lines, err := client.New(cfg).API().GetLines(ctx, cfg.Account)
		if err != nil {
			fmt.Fprintf(os.Stderr, "取得線路失敗: %v\n", err)
			os.Exit(1)
		}
		b, _ := json.MarshalIndent(lines, "", "  ")
		_ = os.MkdirAll(cfg.StateDir, 0o755)
		_ = os.WriteFile(filepath.Join(cfg.StateDir, "lines.json"), b, 0o644)
		fmt.Println(string(b))
	case "status":
		dir := "/var/run/kmvpn"
		if cfg, err := client.LoadConfig(*cfgPath); err == nil {
			dir = cfg.StateDir
		}
		b, err := client.ReadStatus(dir)
		if err != nil {
			fmt.Println(`{"state":"stopped"}`)
			return
		}
		fmt.Println(string(b))
	case "rules":
		cfg, err := client.LoadConfig(*cfgPath)
		if cfg == nil {
			fmt.Fprintf(os.Stderr, "設定錯誤: %v\n", err)
			os.Exit(1)
		}
		r, err := client.GuardRuleset(cfg)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			os.Exit(1)
		}
		fmt.Print(r)
	case "cleanup":
		cfg, err := client.LoadConfig(*cfgPath)
		if cfg == nil {
			log.Printf("cleanup: %v (using defaults)", err)
			cfg = client.DefaultConfig()
		}
		client.Cleanup(cfg)
	case "version":
		fmt.Println(version)
	default:
		usage()
		os.Exit(2)
	}
}

func mustConfig(path string) *client.Config {
	cfg, err := client.LoadConfig(path)
	if err != nil {
		fmt.Fprintf(os.Stderr, "設定錯誤: %v\n", err)
		os.Exit(1)
	}
	return cfg
}
