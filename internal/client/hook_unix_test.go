//go:build unix

package client

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A stuck hook is stopped together with its background processes (one of
// them holds the hook's lock), even when they ignore SIGTERM.
func TestHookTimeout(t *testing.T) {
	old := hookTimeout
	defer func() { hookTimeout = old }()
	hookTimeout = time.Second

	for name, trap := range map[string]string{"normal": "", "ignores TERM": "trap '' TERM\n"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			hook, pidFile := filepath.Join(dir, "hook.sh"), filepath.Join(dir, "pid")
			script := "#!/bin/sh\n" + trap + "sleep 60 &\necho $! > " + pidFile + "\nwait\n"
			if err := os.WriteFile(hook, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			c := &Client{cfg: &Config{Hook: hook}}
			start := time.Now()
			c.runHook("dns", nil)
			if d := time.Since(start); d < time.Second || d > 10*time.Second {
				t.Fatalf("hook ran for %s", d)
			}
			b, err := os.ReadFile(pidFile)
			if err != nil {
				t.Fatal(err)
			}
			pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; alive(pid); i++ {
				if i == 50 {
					t.Fatalf("background process %d is still running", pid)
				}
				time.Sleep(100 * time.Millisecond)
			}
		})
	}
}

// alive: a zombie waiting for init to collect it counts as gone
func alive(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	return err != nil || !strings.Contains(string(b), ") Z ")
}
