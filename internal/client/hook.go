package client

import (
	"context"
	"log"
	"os"
	"os/exec"
	"strings"
	"time"
)

// hookTimeout limits one hook run. Restarting dnsmasq takes about 4 s on a
// slow router; without a limit a stuck hook would keep its lock, and block
// every later hook and the service stop. Keep it below procd's term_timeout
// (init script), so kmvpn itself cleans up a stuck hook.
var hookTimeout = 30 * time.Second

func (c *Client) runHook(action string, env []string) {
	if c.cfg.Hook == "" {
		return
	}
	if _, err := os.Stat(c.cfg.Hook); err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), hookTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.cfg.Hook, action)
	cmd.Env = append(os.Environ(), env...)
	// children of the hook may keep the output pipe open
	cmd.WaitDelay = 2 * time.Second
	killAll := killGroup(cmd)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil && err != nil {
		killAll()
		log.Printf("hook %s: stopped, not finished after %s %s", action, hookTimeout, strings.TrimSpace(string(out)))
		return
	}
	if err != nil {
		log.Printf("hook %s: %v %s", action, err, strings.TrimSpace(string(out)))
	}
}
