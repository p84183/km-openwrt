package client

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/p84183/km-openwrt/internal/netcfg"
	"github.com/p84183/km-openwrt/internal/proto"
	"github.com/p84183/km-openwrt/internal/tunnel"
)

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

// probeConn answers Receive from a script (true = a TEST_SPEED reply,
// false = timeout) without waiting, and records each wait and probe.
type probeConn struct {
	tunnel.Conn
	script []bool
	waits  []time.Duration
	probes int
}

func (p *probeConn) SendCommand(cmd proto.Command, _ []byte) error {
	if cmd == proto.CmdTestSpeed {
		p.probes++
	}
	return nil
}

func (p *probeConn) Receive(deadline time.Time) ([]byte, *proto.Message, error) {
	p.waits = append(p.waits, (time.Until(deadline)+time.Second-1)/time.Second*time.Second) // round up: a slow scheduler only shortens it
	answer := p.script[0]
	p.script = p.script[1:]
	if answer {
		return nil, &proto.Message{Command: proto.CmdTestSpeed}, nil
	}
	return nil, nil, timeoutErr{}
}

// Like iOS (configTimeoutTask): 10 s idle -> TEST_SPEED, 2 s -> one more,
// 2 s -> reconnect; a reply in between starts over.
func TestForwardProbeLikeIOS(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	// idle, 1st reply lost, 2nd answered; idle, both lost
	conn := &probeConn{script: []bool{false, false, true, false, false, false}}
	_, err = testClient().forward(context.Background(), conn, &netcfg.Tun{File: r})
	if err == nil || !strings.Contains(err.Error(), "測速逾時") {
		t.Fatalf("err = %v, want 測速逾時", err)
	}
	s := time.Second
	want := []time.Duration{10 * s, 2 * s, 2 * s, 10 * s, 2 * s, 2 * s}
	if conn.probes != 4 || len(conn.script) != 0 || !slices.Equal(conn.waits, want) {
		t.Fatalf("probes = %d, waits = %v, want 4, %v", conn.probes, conn.waits, want)
	}
}
