package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Extra positional arguments are rejected before any side effect
// (export/import/prepare-import must not run).
func TestSettingsCmdRejectsExtraArgs(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"export", "extra"},
		{"export", "-secrets", "extra"},
		{"import", "-file", "x.json", "extra"},
		{"import", "extra"},
		{"prepare-import", "extra"},
		{"bogus"},
	} {
		if code := settingsCmd(args); code != 2 {
			t.Errorf("settingsCmd(%v) = %d, want 2", args, code)
		}
	}
}

// A config that does not validate does not exit into a respawn loop with
// the LAN direct: runDaemon arms the guard, shows the error and waits
// until stopped, then exits 0.
func TestRunDaemonConfigErrorBlocks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs sh")
	}
	dir := t.TempDir()
	nftLog := filepath.Join(dir, "log")
	_ = os.WriteFile(filepath.Join(dir, "nft"), []byte("#!/bin/sh\ncat \"$2\" >> "+nftLog+"\n"), 0o755)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	cfg := filepath.Join(dir, "config.json")
	conf := `{"account":0,"mode":"global","dns":"none","fw_backend":"nft","hook":"","state_dir":` +
		strconv.Quote(dir) + `}`
	if err := os.WriteFile(cfg, []byte(conf), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- runDaemon(ctx, cfg, make(chan os.Signal, 1), make(chan os.Signal, 1)) }()
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, _ := os.ReadFile(filepath.Join(dir, "status.json"))
		if strings.Contains(string(b), `"kill_switch": true`) && strings.Contains(string(b), "設定錯誤") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("guard not armed with the config error showing: %s", b)
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case code := <-done:
		t.Fatalf("runDaemon exited on config error with code %d", code)
	default:
	}
	if b, _ := os.ReadFile(nftLog); !strings.Contains(string(b), `comment "kill switch"`) {
		t.Fatalf("kill switch not loaded:\n%s", b)
	}
	cancel()
	if code := <-done; code != 0 {
		t.Fatalf("runDaemon after stop = %d, want 0", code)
	}
}
