package client

import (
	"encoding/json"
	"testing"
)

func TestStatusLeakIndicators(t *testing.T) {
	dir := t.TempDir()
	w := newStatusWriter(dir)
	w.update(func(s *Status) { s.State, s.ServerIP, s.ServerPort = StateConnected, "10.0.2.2", 18443 })
	b, err := ReadStatus(dir)
	if err != nil {
		t.Fatal(err)
	}
	var s Status
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	if s.Goroutines < 1 || s.HeapKB == 0 {
		t.Errorf("goroutines=%d heap_kb=%d, want both > 0", s.Goroutines, s.HeapKB)
	}
	if s.ServerIP != "10.0.2.2" || s.ServerPort != 18443 {
		t.Errorf("server = %s:%d", s.ServerIP, s.ServerPort)
	}
}
