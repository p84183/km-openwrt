//go:build unix

package client

import (
	"os"
	"os/exec"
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

// The shipped hook.sh: a dnsmasq restart that fails (or is killed by
// the hook timeout in the middle) must be retried with a real restart,
// even though the snippet file is already right. Paths in the script
// are pointed at a temp dir; the dnsmasq init script is a stub.
func TestHookDNSRestartRetry(t *testing.T) {
	dir := t.TempDir()
	dnsDir := filepath.Join(dir, "dnsmasq.d")
	bin := filepath.Join(dir, "bin")
	for _, d := range []string{dnsDir, bin} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"lock", "logger"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	restartLog := filepath.Join(dir, "restarts")
	init := "#!/bin/sh\necho restart >> " + restartLog + "\n" +
		"[ -e " + dir + "/fail-restart ] && exit 1\n" +
		"if [ -e " + dir + "/block-restart ]; then touch " + dir + "/restart-started; " +
		"while [ ! -e " + dir + "/release ]; do sleep 0.05; done; fi\n"
	if err := os.WriteFile(filepath.Join(dir, "dnsmasq-init"), []byte(init), 0o755); err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile("../../openwrt/kmvpn/files/usr/share/kmvpn/hook.sh")
	if err != nil {
		t.Fatal(err)
	}
	script := string(src)
	for old, new := range map[string]string{
		"ls -d /tmp/dnsmasq.d /tmp/dnsmasq.cfg*.d": "ls -d " + dnsDir,
		"/var/lock/kmvpn-dns.lock":                 filepath.Join(dir, "dns.lock"),
		"/var/lock/kmvpn-dns.applied":              filepath.Join(dir, "applied"),
		"/etc/init.d/dnsmasq":                      filepath.Join(dir, "dnsmasq-init"),
	} {
		if !strings.Contains(script, old) {
			t.Fatalf("hook.sh no longer contains %q; update this test", old)
		}
		script = strings.ReplaceAll(script, old, new)
	}
	hook := filepath.Join(dir, "hook.sh")
	if err := os.WriteFile(hook, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(server string, force bool) error {
		cmd := exec.Command(hook, "dns")
		env := append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "DNS_SERVER="+server)
		if force {
			env = append(env, "DNS_FORCE=1")
		}
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Logf("hook dns %q force=%v: %v %s", server, force, err, out)
		}
		return err
	}
	restarts := func() int {
		b, _ := os.ReadFile(restartLog)
		return strings.Count(string(b), "restart\n")
	}
	snippet := filepath.Join(dnsDir, "kmvpn.conf")

	// pin: restart fails, snippet is written; the retry must restart
	// again, not call the already-right snippet success
	_ = os.WriteFile(filepath.Join(dir, "fail-restart"), nil, 0o644)
	if err := run("127.0.0.1#53535", false); err == nil {
		t.Fatal("pin with a failing restart reported success")
	}
	if _, err := os.Stat(snippet); err != nil {
		t.Fatal("snippet not written")
	}
	if err := run("127.0.0.1#53535", false); err == nil || restarts() != 2 {
		t.Fatalf("pin retry: err=%v restarts=%d, want a second restart attempt", err, restarts())
	}
	_ = os.Remove(filepath.Join(dir, "fail-restart"))
	if err := run("127.0.0.1#53535", false); err != nil || restarts() != 3 {
		t.Fatalf("pin retry after the failure: err=%v restarts=%d", err, restarts())
	}
	// applied now: no restart; DNS_FORCE restarts anyway
	if err := run("127.0.0.1#53535", false); err != nil || restarts() != 3 {
		t.Fatalf("already-applied pin restarted dnsmasq: err=%v restarts=%d", err, restarts())
	}
	if err := run("127.0.0.1#53535", true); err != nil || restarts() != 4 {
		t.Fatalf("forced pin did not restart: err=%v restarts=%d", err, restarts())
	}
	// unpin: same on the way back
	_ = os.WriteFile(filepath.Join(dir, "fail-restart"), nil, 0o644)
	if err := run("", false); err == nil {
		t.Fatal("unpin with a failing restart reported success")
	}
	if _, err := os.Stat(snippet); err == nil {
		t.Fatal("snippet not removed")
	}
	if err := run("", false); err == nil || restarts() != 6 {
		t.Fatalf("unpin retry: err=%v restarts=%d, want a second restart attempt", err, restarts())
	}
	_ = os.Remove(filepath.Join(dir, "fail-restart"))
	if err := run("", false); err != nil || restarts() != 7 {
		t.Fatalf("unpin retry after the failure: err=%v restarts=%d", err, restarts())
	}
	if err := run("", false); err != nil || restarts() != 7 {
		t.Fatalf("already-applied unpin restarted dnsmasq: err=%v restarts=%d", err, restarts())
	}

	// killed in the middle of the restart (the hook timeout): the
	// retry must restart again
	_ = os.WriteFile(filepath.Join(dir, "block-restart"), nil, 0o644)
	cmd := exec.Command(hook, "dns")
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "DNS_SERVER=127.0.0.1#53535")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "blocked restart", func() bool { return fileExists(filepath.Join(dir, "restart-started")) })
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	_ = cmd.Wait()
	_ = os.Remove(filepath.Join(dir, "block-restart"))
	if err := run("127.0.0.1#53535", false); err != nil || restarts() != 9 {
		t.Fatalf("retry after a killed restart: err=%v restarts=%d, want the restart redone", err, restarts())
	}
}
