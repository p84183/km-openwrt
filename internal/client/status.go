package client

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"runtime/metrics"
	"strconv"
	"sync"
	"time"
)

// rate history: ratePoints samples rateEvery s apart, about 3 minutes
const ratePoints, rateEvery = 60, 3

const (
	StateStarting   = "starting"
	StateConnecting = "connecting"
	StateConnected  = "connected"
	StateRetrying   = "retrying"
	StateError      = "error"
	StateStopped    = "stopped"
)

// Status is published to <state_dir>/status.json for LuCI and `kmvpn status`.
type Status struct {
	State     string `json:"state"`
	Message   string `json:"message,omitempty"`
	LineID    int    `json:"line_id,omitempty"`
	Server    string `json:"server,omitempty"`
	ServerID  int    `json:"server_id,omitempty"`
	Protocol  string `json:"protocol,omitempty"`
	TunnelIP  string `json:"tunnel_ip,omitempty"`
	DNS       string `json:"dns,omitempty"`
	Account   string `json:"account_state,omitempty"`
	Since     int64  `json:"since,omitempty"`
	Updated   int64  `json:"updated"`
	RxBytes   uint64 `json:"rx_bytes"`
	TxBytes   uint64 `json:"tx_bytes"`
	Reconnect int    `json:"reconnects"`
	// Rate: bytes/s [rx, tx] every rateEvery s, oldest first (LuCI chart)
	Rate [][2]uint64 `json:"rate,omitempty"`

	// For the stability scripts (scripts/soak.sh): which address to block,
	// and leak indicators that RSS alone can't show.
	ServerIP   string `json:"server_ip,omitempty"`
	ServerPort int    `json:"server_port,omitempty"`
	Goroutines int    `json:"goroutines"`
	HeapKB     uint64 `json:"heap_kb"`

	Mode        string `json:"mode,omitempty"` // in effect
	ChosenMode  string `json:"chosen_mode,omitempty"`
	KillSwitch  bool   `json:"kill_switch"`  // kill switch installed
	DNSRedirect bool   `json:"dns_redirect"` // LAN DNS redirect installed
	BlockIPv6   bool   `json:"block_ipv6"`   // LAN IPv6 block installed
	// KillSwitchPaused: lifted because of an account error
	KillSwitchPaused bool `json:"kill_switch_paused,omitempty"`

	FWBackend  string `json:"fw_backend,omitempty"`  // nft or iptables (firewall.go)
	GuardError string `json:"guard_error,omitempty"` // why the guard is not installed
	DNSError   string `json:"dns_error,omitempty"`   // DNS forwarder / dnsmasq pin not in place
	NTPError   string `json:"ntp_error,omitempty"`   // why the NTP bypass is not installed
	AccelError string `json:"accel_error,omitempty"` // hardware acceleration not flushed / stopped (accel.go)
	AccelOff   bool   `json:"accel_off,omitempty"`   // hardware acceleration stopped by kmvpn
}

// heapKB is the live Go heap. runtime/metrics doesn't stop the world, unlike
// runtime.ReadMemStats, so it's fine to call on every status update.
func heapKB() uint64 {
	m := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}}
	metrics.Read(m)
	if m[0].Value.Kind() != metrics.KindUint64 {
		return 0
	}
	return m[0].Value.Uint64() / 1024
}

type statusWriter struct {
	mu      sync.Mutex
	path    string
	s       Status
	allow   func() bool // false once a newer kmvpn owns the status file
	lastErr string      // last write failure logged (not every counter sync)
}

func newStatusWriter(dir string) *statusWriter {
	_ = os.MkdirAll(dir, 0o755)
	w := &statusWriter{path: filepath.Join(dir, "status.json")}
	// keep what a previous kmvpn published: cleanup updates the stopped
	// status (clearing or setting the red text) without wiping the rest;
	// Run resets it when a daemon starts
	if b, err := os.ReadFile(w.path); err == nil {
		_ = json.Unmarshal(b, &w.s)
	}
	return w
}

// update writes the status and reports whether it really landed: a
// caller that dedups on "already shown" (guardErrShown) must not mark
// text as published when the write failed or a newer kmvpn owns the
// file, or the red text would never come back once the disk recovers.
// The change is applied to a copy and committed to w.s only once it
// landed, so a failed write cannot leave w.s holding text the dedup
// believes was never shown (or the reverse), for an unrelated later
// update to publish.
func (w *statusWriter) update(f func(*Status)) bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.allow != nil && !w.allow() {
		return false // a newer kmvpn writes the status now
	}
	s := w.s
	f(&s)
	s.Updated = time.Now().Unix()
	s.Goroutines = runtime.NumGoroutine()
	s.HeapKB = heapKB()
	b, _ := json.MarshalIndent(s, "", "  ")
	// the tmp name carries the pid: the old and new kmvpn of a restart
	// must not write the same tmp file, and allow is checked again
	// right before the rename, so a claim that lands while this update
	// is being written still wins
	tmp := w.path + ".tmp." + strconv.Itoa(os.Getpid())
	err := os.WriteFile(tmp, b, 0o644)
	if err == nil && w.allow != nil && !w.allow() {
		_ = os.Remove(tmp)
		return false
	}
	if err == nil {
		err = os.Rename(tmp, w.path)
	}
	if err != nil {
		_ = os.Remove(tmp)
		if msg := err.Error(); msg != w.lastErr {
			w.lastErr = msg
			log.Printf("status not written: %v", err)
		}
		return false
	}
	w.s = s
	w.lastErr = ""
	return true
}

// snapshot is the last status written. Rate is shared, so read only:
// update always gives it a fresh slice.
func (w *statusWriter) snapshot() Status {
	if w == nil {
		return Status{}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.s
}

func ReadStatus(dir string) ([]byte, error) {
	return os.ReadFile(filepath.Join(dir, "status.json"))
}
