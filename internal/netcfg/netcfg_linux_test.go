//go:build linux

package netcfg

import (
	"errors"
	"net"
	"testing"
	"time"
)

// A batch past its deadline (or aborted by an ACK timeout) fails every
// later call at once instead of waiting per route: 8800 routes at one
// 5 s ACK timeout each would hold cnMu for hours.
func TestRouteBatchDeadlineSticky(t *testing.T) {
	_, dst, _ := net.ParseCIDR("1.0.1.0/24")
	r := Route{Dst: dst, Dev: "lo"}

	b := &RouteBatch{fd: -1, deadline: time.Now().Add(-time.Second)}
	start := time.Now()
	for i := 0; i < 100; i++ {
		if err := b.Add(r); !errors.Is(err, ErrBatchTimeout) {
			t.Fatalf("add past deadline: %v", err)
		}
		if err := b.Del(r); !errors.Is(err, ErrBatchTimeout) {
			t.Fatalf("del past deadline: %v", err)
		}
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("aborted batch took %s for 200 calls", d)
	}

	// Limit only shortens
	b = &RouteBatch{fd: -1, deadline: time.Now().Add(time.Hour)}
	b.Limit(time.Now().Add(2 * time.Hour))
	if time.Until(b.deadline) > time.Hour {
		t.Fatal("Limit extended the deadline")
	}
	b.Limit(time.Now().Add(-time.Second))
	if err := b.Add(r); !errors.Is(err, ErrBatchTimeout) {
		t.Fatalf("add after Limit into the past: %v", err)
	}
}
