package client

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync/atomic"
	"time"

	"github.com/p84183/km-openwrt/internal/netcfg"
)

// Every external command kmvpn runs (nft, iptables-save/-restore, ipset,
// conntrack; the hook keeps its own longer limit, hook.go) gets the same
// timeout and output cap, so a wedged tool cannot hold guardMu / the guard
// flock forever or fill RAM with its output. 10 s is far above what these
// tools need on a slow router (iptables-restore itself waits up to 5 s for
// the xtables lock, iptRestoreWait) and bounds one guard load to a handful
// of 10 s commands in the worst case (DECISIONS D11). The output cap is
// generous because iptables-save on a busy router is legitimately large;
// past it the command is an error, not a silently truncated half-truth
// the caller parses as the firewall's state.
var (
	extCmdTimeout = 10 * time.Second
	extCmdMaxOut  = 4 << 20
)

// extDeadline is the shutdown budget's wall clock (unix nano, 0 = none):
// once shutdown begins (Client.beginShutdown), every external command,
// hook and route batch gets at most the time left in the current phase,
// so a background round of ten wedged commands cannot hold the join for
// 180 s. Package level because the firewall backends run commands without
// a Client; one daemon per process, and the one-shot commands (cleanup,
// guard up/down) never set it.
var extDeadline atomic.Int64

var errExtDeadline = errors.New("shutdown budget exhausted")

func setExtDeadline(t time.Time) { extDeadline.Store(t.UnixNano()) }
func clearExtDeadline()          { extDeadline.Store(0) }

// extTimeout is normal tightened to the shutdown budget, or an error when
// the budget is already gone (the command does not run at all).
func extTimeout(normal time.Duration) (time.Duration, error) {
	dl := extDeadline.Load()
	if dl == 0 {
		return normal, nil
	}
	if left := time.Until(time.Unix(0, dl)); left > 0 {
		return min(normal, left), nil
	}
	return 0, errExtDeadline
}

// limitBatch caps a route batch at the shutdown budget too.
func limitBatch(rb *netcfg.RouteBatch) {
	if dl := extDeadline.Load(); dl != 0 {
		rb.Limit(time.Unix(0, dl))
	}
}

// cappedBuffer keeps at most max bytes and discards the rest, reporting a
// full write so the command does not die of SIGPIPE for talking too much.
// over records that output was discarded: callers must not parse the rest
// as the truth.
// (a named field, not embedded: bytes.Buffer.ReadFrom would bypass Write)
type cappedBuffer struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	room := b.max - b.buf.Len()
	if len(p) > room {
		b.over = true
	}
	if room > 0 {
		b.buf.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string { return b.buf.String() }

// excerpt is output shortened for an error message, a log line or
// status.json: the full capped output can be 4 MiB.
func excerpt(s string) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > 512 {
		return string(r[:512]) + "…"
	}
	return s
}

// runExternal runs name with stdin and returns its combined output
// (capped; over the cap is an error). A variable for the tests is iptRun
// (guard_ipt.go), which is this function; nft and conntrack call it
// directly.
func runExternal(stdin, name string, args ...string) (string, error) {
	timeout, err := extTimeout(extCmdTimeout)
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	// children of the command may keep the output pipe open past its
	// death: the timeout ends the whole process group, WaitDelay is the
	// backstop
	cmd.WaitDelay = 2 * time.Second
	killAll := killGroup(cmd)
	out := &cappedBuffer{max: extCmdMaxOut}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			killAll()
			err = fmt.Errorf("%v (not finished after %s)", err, timeout)
		}
		return out.String(), fmt.Errorf("%s: %v %s", name, err, excerpt(out.String()))
	}
	if out.over {
		return out.String(), fmt.Errorf("%s: output over %d bytes, not used", name, extCmdMaxOut)
	}
	return out.String(), nil
}
