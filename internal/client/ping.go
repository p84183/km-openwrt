package client

import (
	"encoding/json"
	"log"
	"os"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/p84183/km-openwrt/internal/api"
	"github.com/p84183/km-openwrt/internal/netcfg"
	"github.com/p84183/km-openwrt/internal/proto"
	"github.com/p84183/km-openwrt/internal/tunnel"
)

// same numbers as the Android app (TestSocketUseCase)
var (
	pingTimeout = 2 * time.Second
	pingGood    = 500 * time.Millisecond // no second try below this
)

type control = func(network, address string, c syscall.RawConn) error

const pingAtOnce = 32 // servers measured at the same time

// Total bounds as well as concurrency: a huge line list must not keep
// the lines command measuring for minutes. Servers past the cap or the
// budget stay -1 (not measured).
var (
	pingMaxTotal = 1024
	pingBudget   = 30 * time.Second
)

const defaultLinesFile = "/usr/share/kmvpn/lines.json"

// SavedLines returns the cached line list, or the one from the package.
func SavedLines(cfg *Config) ([]api.Line, error) {
	var err error
	for _, f := range []string{cfg.LinesFile, defaultLinesFile} {
		var b []byte
		if b, err = os.ReadFile(f); err != nil {
			continue
		}
		var lines []api.Line
		if err = json.Unmarshal(b, &lines); err == nil && len(lines) > 0 {
			return lines, nil
		}
	}
	return nil, err
}

// PingLines measures every line at the same time, like the app does when its
// line list opens: milliseconds to the fastest server of each line (key
// LineId) and to each server (key "s" + LineServerId), -1 when none answers. It needs no login. The sockets bypass the tunnel, otherwise
// global mode would measure the way through the current VPN server.
func PingLines(cfg *Config, lines []api.Line) map[string]int {
	// look the WAN up once: with the mainland routes it takes 0.1 s, which
	// must not count as latency
	var bind control
	if wan, err := netcfg.DefaultRoute(cfg.Device); err == nil {
		bind = netcfg.BindDevice(wan.Dev)
	}
	return pingLines(bind, lines)
}

func pingLines(bind control, lines []api.Line) map[string]int {
	out := make(map[string]int, len(lines))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, l := range lines { // before any goroutine writes
		out[strconv.Itoa(l.LineID)] = -1
		for _, s := range l.Servers {
			out["s"+strconv.Itoa(s.LineServerID)] = -1
		}
	}
	slots := make(chan struct{}, pingAtOnce)
	deadline := time.Now().Add(pingBudget)
	timer := time.NewTimer(pingBudget)
	defer timer.Stop()
	measured := 0
	stopping := func() {
		log.Printf("ping: stopping at %d servers (cap %d, budget %s), the rest stay unmeasured", measured, pingMaxTotal, pingBudget)
	}
feed:
	for _, l := range lines {
		id := strconv.Itoa(l.LineID)
		for _, s := range l.Servers {
			if measured >= pingMaxTotal || time.Now().After(deadline) {
				stopping()
				break feed
			}
			// the slot first, then the goroutine: a huge server list
			// must not spawn a goroutine per server just to wait.
			// The timer wakes a feeder blocked on slots at the
			// budget, so it does not spawn one more past it.
			select {
			case slots <- struct{}{}:
			case <-timer.C:
				stopping()
				break feed
			}
			if time.Now().After(deadline) { // slot and timer both ready
				<-slots
				stopping()
				break feed
			}
			measured++
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { <-slots }()
				ms := pingServer(bind, s)
				mu.Lock()
				defer mu.Unlock()
				if ms > 0 && (out[id] < 0 || ms < out[id]) {
					out[id] = ms
				}
				if ms > 0 {
					out["s"+strconv.Itoa(s.LineServerID)] = ms
				}
			}()
		}
	}
	wg.Wait()
	return out
}

// pingServer: speed test command over UDP, up to two tries; when UDP gets no
// answer, the time of a TCP connect.
func pingServer(bind control, s api.Server) int {
	d := pingUDP(bind, s)
	if d < 0 {
		start := time.Now()
		c, err := tunnel.DialControl("tcp", s.ServerIP, s.TCPPort, pingTimeout, bind)
		if err != nil {
			return -1
		}
		d = time.Since(start)
		c.Close()
	}
	return max(int(d.Milliseconds()), 1)
}

func pingUDP(bind control, s api.Server) time.Duration {
	c, err := tunnel.DialControl("udp", s.ServerIP, s.UDPPort, pingTimeout, bind)
	if err != nil {
		return -1
	}
	defer c.Close()
	best := time.Duration(-1)
	for range 2 {
		start := time.Now()
		if c.SendCommand(proto.CmdTestSpeed, nil) != nil {
			break
		}
		for {
			_, msg, err := c.Receive(start.Add(pingTimeout))
			if err != nil {
				break
			}
			if msg != nil { // any answer counts: without a login it is "need relogin"
				if d := time.Since(start); best < 0 || d < best {
					best = d
				}
				break
			}
		}
		if best >= 0 && best <= pingGood {
			break
		}
	}
	return best
}
