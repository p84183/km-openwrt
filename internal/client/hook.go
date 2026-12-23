package client

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"time"
)

// hookTimeout limits one hook run. Restarting dnsmasq takes about 4 s on a
// slow router; without a limit a stuck hook would keep its lock, and block
// every later hook and the service stop. During shutdown it is tightened
// to the shutdown budget (exec.go), which with procd's term_timeout 90 s
// (init script, DECISIONS D4i/D11) leaves kmvpn itself to end a stuck hook.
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
	timeout, err := extTimeout(hookTimeout)
	if err != nil {
		err = fmt.Errorf("hook %s: skipped, %w", action, err)
		log.Printf("%v", err)
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.cfg.Hook, action)
	cmd.Env = append(os.Environ(), env...)
	// children of the hook may keep the output pipe open
	cmd.WaitDelay = 2 * time.Second
	killAll := killGroup(cmd)
	buf := &cappedBuffer{max: extCmdMaxOut}
	cmd.Stdout, cmd.Stderr = buf, buf
	err = cmd.Run()
	out := excerpt(buf.String())
	if ctx.Err() != nil && err != nil {
		killAll()
		err = fmt.Errorf("hook %s: not finished after %s %s", action, timeout, out)
		log.Printf("%v", err)
		return err
	}
	if err != nil {
		err = fmt.Errorf("hook %s: %v %s", action, err, out)
		log.Printf("%v", err)
		return err
	}
	return nil
}
