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
	"syscall"
	"time"

	"github.com/p84183/km-openwrt/internal/api"
	"github.com/p84183/km-openwrt/internal/client"
	"github.com/p84183/km-openwrt/internal/cnip"
	"github.com/p84183/km-openwrt/internal/feed"
	"github.com/p84183/km-openwrt/internal/settingsfile"
)

var version = "dev"

const defaultConfig = "/var/etc/kmvpn.json"

func usage() {
	fmt.Fprintf(os.Stderr, `kmvpn %s

用法:
  kmvpn run    [-c config.json]   啟動 VPN（由 /etc/init.d/kmvpn 呼叫）
  kmvpn lines  [-c config.json] [-o file]
                                  取得最新線路清單（JSON），內容有變才寫入快取 /etc/kmvpn/lines.json（或 -o 指定的檔案）
  kmvpn lines -ping [-c config.json]
                                  測量已存清單裡每條線路的延遲（毫秒，JSON；-1 = 逾時），不經過 VPN
  kmvpn status [-c config.json]   顯示目前狀態（JSON）
  kmvpn quota  [-c config.json]   查詢剩餘天數與流量（JSON，也存到 state_dir/quota.json），不連 VPN；
                                  用主程式的 token，沒有才用密碼登入
  kmvpn rules  [-c config.json]   顯示 kill switch／強制區網 DNS／擋 IPv6 的規則（不會套用），
                                  第一行註明會用 nftables 還是 iptables
  kmvpn guard up|down [-c config.json] [-ntp-wan DEV]
                                  只套用／移除上面那些規則，不連 VPN（測試用；kmvpn 執行中不要用）；
                                  -ntp-wan 一併載入 NTP 直連的規則（不含 policy route）
  kmvpn fw-restore [-c config.json]
                                  請執行中的 kmvpn 補回防火牆規則（fw3 重建防火牆後由 include 呼叫）
  kmvpn cleanup [-c config.json]  清除 kmvpn 留下的防火牆規則與 DNS 設定（停止服務時自動執行）
  kmvpn feed version [-url URL] [-channel stable|test]
                                  顯示更新來源（feed）上的版本
  kmvpn feed sync -path apk/<arch> -dir DIR [-url URL] [-channel stable|test]
                                  把 feed 的一個目錄下載到 DIR（由 kmvpn-upgrade 呼叫）
                                  token 由環境變數 KMVPN_FEED_TOKEN 傳入
  kmvpn cnip update [-c config.json]
                                  立即檢查並更新大陸 IP 清單（APNIC），有變更就通知執行中的 kmvpn
  kmvpn cnip status [-c config.json]
                                  顯示大陸 IP 清單的來源、日期、筆數、上次檢查（JSON）
  kmvpn cnip convert < delegated-apnic-latest > cn_ip.txt
                                  把 APNIC 原始檔轉成 cn_ip.txt（scripts/gen-cn-ip.sh 使用）
  kmvpn settings export [-secrets]
                                  匯出設定（JSON，格式見 docs/SETTINGS.md）；-secrets 才含密碼/token
  kmvpn settings import -file FILE [-delete-input]
                                  匯入設定檔：驗證、備份、套用並依 on/off 啟停服務，失敗還原
  kmvpn settings prepare-import   準備 LuCI 上傳設定檔的安全目錄（由頁面呼叫）
  kmvpn version
`, version)
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cnip.UserAgent = "kmvpn/" + version
	cmd, args := os.Args[1], os.Args[2:]
	if cmd == "feed" {
		feedCmd(args)
		return
	}
	if cmd == "settings" {
		os.Exit(settingsCmd(args))
	}
	sub := ""
	if (cmd == "cnip" || cmd == "guard") && len(args) > 0 {
		sub, args = args[0], args[1:]
	}
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	cfgPath := fs.String("c", defaultConfig, "config file")
	outPath := fs.String("o", "", "lines: write the list here instead of the cache")
	ping := fs.Bool("ping", false, "lines: measure the saved lines instead")
	ntpWan := fs.String("ntp-wan", "", "guard up: also load the NTP bypass rules for this WAN device")
	_ = fs.Parse(args)
	log.SetFlags(0)
	log.SetOutput(os.Stdout) // procd logs stdout as daemon.info, stderr as daemon.err

	switch cmd {
	case "run":
		// first of all: an early SIGHUP waits in the channel instead of killing
		// kmvpn. Sent when the list changed (`kmvpn cnip update`) or only the
		// mode did (init script).
		hup := make(chan os.Signal, 1)
		signal.Notify(hup, syscall.SIGHUP)
		// SIGUSR1 (kmvpn fw-restore): the firewall was rebuilt
		usr1 := make(chan os.Signal, 1)
		signal.Notify(usr1, syscall.SIGUSR1)
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		os.Exit(runDaemon(ctx, *cfgPath, hup, usr1))
	case "lines":
		// like the app: fetch the newest list and keep it as a cache that
		// survives reboots; LuCI shows the cache (or the built-in list) first
		cfg := client.LoadConfigLoose(*cfgPath)
		if *ping {
			lines, err := client.SavedLines(cfg)
			if err != nil {
				fmt.Fprintf(os.Stderr, "讀取線路清單失敗: %v\n", err)
				os.Exit(1)
			}
			b, _ := json.Marshal(client.PingLines(cfg, lines))
			fmt.Println(string(b))
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		lines, err := client.New(cfg).API().GetLines(ctx, cfg.Account)
		if err != nil {
			fmt.Fprintf(os.Stderr, "取得線路失敗: %v\n", err)
			os.Exit(1)
		}
		if len(lines) == 0 {
			fmt.Fprintln(os.Stderr, "取得線路失敗: API 沒有回傳任何線路")
			os.Exit(1)
		}
		b, _ := json.MarshalIndent(lines, "", "  ")
		dest := cfg.LinesFile
		if *outPath != "" {
			dest = *outPath
		}
		if err := client.SaveLines(dest, append(b, '\n')); err != nil {
			fmt.Fprintf(os.Stderr, "儲存線路快取失敗: %v\n", err)
		}
		fmt.Println(string(b))
	case "quota":
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		q, err := client.RefreshQuota(ctx, client.LoadConfigLoose(*cfgPath))
		if err != nil {
			fmt.Fprintf(os.Stderr, "查詢剩餘流量失敗: %s\n", api.Text(err))
			os.Exit(1)
		}
		b, _ := json.Marshal(q)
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
		r, err := client.Rules(cfg)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			os.Exit(1)
		}
		fmt.Print(r)
	case "guard":
		if sub != "up" && sub != "down" {
			usage()
			os.Exit(2)
		}
		cfg, err := client.LoadConfig(*cfgPath)
		if cfg == nil {
			fmt.Fprintf(os.Stderr, "設定錯誤: %v\n", err)
			os.Exit(1)
		}
		if err := client.ApplyGuard(cfg, sub == "up", *ntpWan); err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			os.Exit(1)
		}
	case "fw-restore":
		cfg := client.LoadConfigLoose(*cfgPath)
		if err := client.SignalFirewallRestore(cfg); err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			os.Exit(1)
		}
	case "cleanup":
		cfg, err := client.LoadConfig(*cfgPath)
		if cfg == nil {
			log.Printf("cleanup: %v (using defaults)", err)
			cfg = client.DefaultConfig()
		}
		if err := client.Cleanup(cfg); err != nil {
			log.Printf("%v", err)
			os.Exit(1)
		}
	case "cnip":
		cnipCmd(sub, client.LoadConfigLoose(*cfgPath))
	case "version":
		fmt.Println(version)
	default:
		usage()
		os.Exit(2)
	}
}

// runDaemon is "kmvpn run". A config that does not load or validate does
// not exit into a procd respawn loop with the LAN direct: the client arms
// the guard from the loose config, shows the error and waits for a restart
// with fixed settings. A Run error exits non-zero; the guard stays in
// place for the respawn (see Client.Run).
func runDaemon(ctx context.Context, cfgPath string, hup, usr1 chan os.Signal) int {
	cfg, err := client.LoadConfig(cfgPath)
	if cfg == nil {
		cfg = client.LoadConfigLoose(cfgPath)
	}
	mode := cfg.Mode
	if cfg.ChosenMode != mode {
		mode = fmt.Sprintf("%s (%s only splits on mainland lines)", mode, cfg.ChosenMode)
	}
	log.Printf("kmvpn %s starting, account=%d mode=%s protocol=%s", version, cfg.Account, mode, cfg.Protocol)
	c := client.New(cfg)
	if err != nil {
		log.Printf("設定錯誤: %v", err)
		c.SetConfigError(err)
	}
	go func() {
		for range hup {
			c.ReloadCN()
			c.ReloadMode(ctx, cfgPath)
		}
	}()
	go func() {
		for range usr1 {
			c.RestoreFirewall()
		}
	}()
	if err := c.Run(ctx); err != nil {
		log.Printf("kmvpn stopped with error: %v", err)
		return 1
	}
	log.Printf("kmvpn stopped")
	return 0
}

func feedCmd(args []string) {
	if len(args) < 1 {
		usage()
		os.Exit(2)
	}
	fs := flag.NewFlagSet("feed "+args[0], flag.ExitOnError)
	url := fs.String("url", feed.DefaultURL, "feed base URL")
	channel := fs.String("channel", feed.ChannelStable, "update channel: stable or test")
	sub := fs.String("path", "", "feed directory, e.g. apk/aarch64")
	dir := fs.String("dir", "", "local directory")
	_ = fs.Parse(args[1:])
	base, err := feed.ChannelURL(*url, *channel)
	if err != nil {
		fmt.Fprintf(os.Stderr, "更新來源: %v\n", err)
		os.Exit(1)
	}
	c := &feed.Client{URL: base, Token: os.Getenv("KMVPN_FEED_TOKEN")}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	switch args[0] {
	case "version":
		var v string
		if v, err = c.Version(ctx); err == nil {
			fmt.Println(v)
		}
	case "sync":
		if *sub == "" || *dir == "" {
			usage()
			os.Exit(2)
		}
		err = c.Sync(ctx, *sub, *dir, func(f string, a ...any) { fmt.Fprintf(os.Stderr, f+"\n", a...) })
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "更新來源: %v\n", err)
		os.Exit(1)
	}
}

func settingsCmd(args []string) int {
	if len(args) < 1 {
		usage()
		return 2
	}
	m := &settingsfile.Manager{}
	switch args[0] {
	case "export":
		fs := flag.NewFlagSet("settings export", flag.ExitOnError)
		secrets := fs.Bool("secrets", false, "include password/token and feed token")
		_ = fs.Parse(args[1:])
		if fs.NArg() != 0 {
			usage()
			return 2
		}
		b, err := m.Export(*secrets)
		if err != nil {
			fmt.Fprintf(os.Stderr, "匯出設定失敗: %v\n", err)
			return 1
		}
		fmt.Print(string(b))
	case "import":
		fs := flag.NewFlagSet("settings import", flag.ExitOnError)
		file := fs.String("file", "", "settings file to import")
		deleteInput := fs.Bool("delete-input", false, "delete the input file after reading it (LuCI upload)")
		_ = fs.Parse(args[1:])
		if *file == "" || fs.NArg() != 0 {
			usage()
			return 2
		}
		// bounded, no symlink following; the upload may contain
		// secrets, so -delete-input removes it before parsing
		b, err := settingsfile.ReadImportFile(*file, *deleteInput)
		if err != nil {
			fmt.Fprintf(os.Stderr, "讀取設定檔失敗: %v\n", err)
			return 1
		}
		res, err := m.Import(b)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			return 1
		}
		out, _ := json.Marshal(res)
		fmt.Println(string(out))
	case "prepare-import":
		if len(args) != 1 {
			usage()
			return 2
		}
		if _, err := settingsfile.PrepareImportDir(settingsfile.ImportDir); err != nil {
			fmt.Fprintf(os.Stderr, "準備匯入目錄失敗: %v\n", err)
			return 1
		}
	default:
		usage()
		return 2
	}
	return 0
}
