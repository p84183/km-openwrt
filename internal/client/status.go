package client

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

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

	Mode        string `json:"mode,omitempty"`
	KillSwitch  bool   `json:"kill_switch"`  // kill switch installed
	DNSRedirect bool   `json:"dns_redirect"` // LAN DNS redirect installed
}

type statusWriter struct {
	mu   sync.Mutex
	path string
	s    Status
}

func newStatusWriter(dir string) *statusWriter {
	_ = os.MkdirAll(dir, 0o755)
	return &statusWriter{path: filepath.Join(dir, "status.json")}
}

func (w *statusWriter) update(f func(*Status)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	f(&w.s)
	w.s.Updated = time.Now().Unix()
	b, _ := json.MarshalIndent(w.s, "", "  ")
	tmp := w.path + ".tmp"
	if os.WriteFile(tmp, b, 0o644) == nil {
		_ = os.Rename(tmp, w.path)
	}
}

func ReadStatus(dir string) ([]byte, error) {
	return os.ReadFile(filepath.Join(dir, "status.json"))
}
