package client

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"strings"
	"time"
)

// hookTimeout limits one hook run. Restarting dnsmasq takes about 4 s on a
// slow router; without a limit a stuck hook would keep its lock, and block
// every later hook and the service stop. procd's term_timeout (90 s, init
// script) covers a stuck fwWatch hook plus the stop's own unpin hook, so
// kmvpn itself cleans up a stuck hook (DECISIONS D4i).
var hookTimeout = 30 * time.Second

// runHook runs the hook and reports whether it worked. A hook that is
// configured but missing is a failure: for the DNS pin it would mean
// dnsmasq was never pointed at the forwarder, silently. No hook configured
// at all is the user's choice and counts as done.
func (c *Client) runHook(action string, env []string) error {
	if c.cfg.Hook == "" {
		return nil
	}
	if _, err := os.Stat(c.cfg.Hook); err != nil {
		log.Printf("hook %s: %v", action, err)
		return fmt.Errorf("hook %s: %w", action, err)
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
		err = fmt.Errorf("hook %s: not finished after %s %s", action, hookTimeout, strings.TrimSpace(string(out)))
		log.Printf("%v", err)
		return err
	}
	if err != nil {
		err = fmt.Errorf("hook %s: %v %s", action, err, strings.TrimSpace(string(out)))
		log.Printf("%v", err)
		return err
	}
	return nil
}
