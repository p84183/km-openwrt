//go:build linux

package netcfg

import (
	"encoding/binary"
	"errors"
	"net"
	"testing"
	"time"

	"golang.org/x/sys/unix"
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

// The socket timeout is clamped to at least 1 ms: a sub-microsecond
// remainder (or a negative one) must not become timeval {0,0}, which
// the kernel reads as no timeout at all.
func TestSockTimeoutClamp(t *testing.T) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err != nil {
		t.Skipf("socketpair: %v", err)
	}
	defer unix.Close(fds[0])
	defer unix.Close(fds[1])
	for _, d := range []time.Duration{0, -time.Second, 500 * time.Nanosecond} {
		if err := setSockTimeout(fds[0], unix.SO_RCVTIMEO, d); err != nil {
			t.Fatalf("setSockTimeout(%s): %v", d, err)
		}
		tv, err := unix.GetsockoptTimeval(fds[0], unix.SOL_SOCKET, unix.SO_RCVTIMEO)
		if err != nil {
			t.Fatal(err)
		}
		if got := time.Duration(tv.Sec)*time.Second + time.Duration(tv.Usec)*time.Microsecond; got <= 0 || got > 10*time.Millisecond {
			t.Errorf("setSockTimeout(%s) left RCVTIMEO %s", d, got)
		}
	}
}

// A setsockopt failure aborts the batch (sticky) instead of leaving
// the old socket timeout in place for every remaining route.
func TestRouteBatchSetsockoptSticky(t *testing.T) {
	_, dst, _ := net.ParseCIDR("1.0.1.0/24")
	r := Route{Dst: dst, Dev: "lo"}
	b := &RouteBatch{fd: -1, deadline: time.Now().Add(time.Hour)}
	if err := b.Add(r); err == nil {
		t.Fatal("add on a bad fd succeeded")
	}
	if b.err == nil {
		t.Fatal("setsockopt failure not sticky")
	}
	if err := b.Add(r); err != b.err {
		t.Fatalf("second add: %v, want the sticky %v", err, b.err)
	}
}

// Stray messages with the wrong seq do not extend the ACK wait past
// the batch deadline: each round re-checks and re-bounds it.
func TestRouteBatchAckWrongSeqDeadline(t *testing.T) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_DGRAM, 0)
	if err != nil {
		t.Skipf("socketpair: %v", err)
	}
	defer unix.Close(fds[0])
	defer unix.Close(fds[1])
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		msg := make([]byte, unix.SizeofNlMsghdr+4)
		binary.NativeEndian.PutUint32(msg[0:4], uint32(len(msg)))
		binary.NativeEndian.PutUint16(msg[4:6], unix.NLMSG_ERROR)
		binary.NativeEndian.PutUint32(msg[8:12], 999) // wrong seq
		for {
			select {
			case <-stop:
				return
			default:
			}
			_ = unix.Send(fds[1], msg, 0)
			time.Sleep(10 * time.Millisecond)
		}
	}()
	b := &RouteBatch{fd: fds[0], seq: 1, deadline: time.Now().Add(100 * time.Millisecond)}
	start := time.Now()
	if err := b.ack(); !errors.Is(err, ErrBatchTimeout) {
		t.Fatalf("ack with only wrong-seq messages: %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("ack ran %s past its 100ms deadline", d)
	}
}
