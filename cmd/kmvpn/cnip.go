package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/p84183/km-openwrt/internal/client"
	"github.com/p84183/km-openwrt/internal/cnip"
)

// cnipStatus is printed by `kmvpn cnip status` for LuCI.
type cnipStatus struct {
	File        string `json:"file"`                   // list in use
	Downloaded  bool   `json:"downloaded"`             // File is the online copy
	Date        string `json:"date,omitempty"`         // APNIC date of File (YYYYMMDD)
	Count       int    `json:"count"`                  // networks in File
	BuiltinDate string `json:"builtin_date,omitempty"` // date of the shipped list
	AutoUpdate  bool   `json:"auto_update"`
	Checked     int64  `json:"checked,omitempty"` // last online check (unix), lost on reboot
	Error       string `json:"error,omitempty"`   // error of the last check
	Changed     bool   `json:"changed,omitempty"` // the last check rewrote the list
}

func cnipCmd(sub string, cfg *client.Config) {
	switch sub {
	case "update":
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		l, st, err := cfg.CNUpdater().Update(ctx)
		if err != nil {
			fmt.Fprintf(os.Stderr, "更新失敗：%v\n", err)
			os.Exit(1)
		}
		if l == nil {
			fmt.Printf("清單沒有變更（%d 筆，%s）\n", st.Count, st.Date)
			return
		}
		fmt.Printf("已更新：%d 筆，APNIC 日期 %s\n", st.Count, st.Date)
		// tell the running daemon (procd delivers the signal; harmless if stopped)
		uctx, ucancel := context.WithTimeout(context.Background(), 10*time.Second)
		cmd := exec.CommandContext(uctx, "ubus", "call", "service", "signal", `{"name":"kmvpn","signal":1}`)
		cmd.WaitDelay = 2 * time.Second
		_ = cmd.Run()
		ucancel()
	case "status":
		l, file, err := cfg.CNList()
		st := cnipStatus{File: file, Downloaded: file == cfg.CNUpdateFile, AutoUpdate: cfg.CNAutoUpdate()}
		if err == nil {
			st.Date, st.Count = l.Date, len(l.Nets)
		}
		if b, err := cnip.Load(cfg.CNRouteFile); err == nil {
			st.BuiltinDate = b.Date
		}
		last := cfg.CNUpdater().LoadState()
		st.Checked, st.Error, st.Changed = last.Checked, last.Error, last.Changed
		b, _ := json.Marshal(st)
		fmt.Println(string(b))
	case "convert":
		l, err := cnip.ParseAPNIC(os.Stdin, "CN")
		if err == nil && len(l.Nets) < cnip.MinNets {
			err = fmt.Errorf("only %d networks", len(l.Nets))
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		_ = l.Write(os.Stdout)
	default:
		usage()
		os.Exit(2)
	}
}
