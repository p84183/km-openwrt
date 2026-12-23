package client

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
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

func TestSyncCountersWritesOnlyOnChange(t *testing.T) {
	dir := t.TempDir()
	c := &Client{status: newStatusWriter(dir)}
	c.rx.Add(1000)
	c.tx.Add(2000)
	c.syncCounters()
	b, err := ReadStatus(dir)
	if err != nil {
		t.Fatal(err)
	}
	var s Status
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	if s.RxBytes != 1000 || s.TxBytes != 2000 {
		t.Errorf("counters = %d/%d, want 1000/2000", s.RxBytes, s.TxBytes)
	}
	// unchanged counters must not rewrite status.json every second
	path := filepath.Join(dir, "status.json")
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	c.syncCounters()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.ModTime().Equal(old) {
		t.Errorf("status.json rewritten with unchanged counters")
	}
	c.rx.Add(1)
	c.syncCounters()
	fi, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.ModTime().Equal(old) {
		t.Errorf("status.json not rewritten after counter change")
	}
}

// A claim landing while an update is being written wins: allow is
// checked again right before the rename, and no tmp file is left.
func TestStatusWriterAllowRecheck(t *testing.T) {
	dir := t.TempDir()
	w := newStatusWriter(dir)
	calls := 0
	w.allow = func() bool { calls++; return calls == 1 } // claimed mid-write
	if w.update(func(s *Status) { s.State = StateConnected }) {
		t.Fatal("superseded status update reported as written")
	}
	if _, err := ReadStatus(dir); err == nil {
		t.Fatal("superseded status update was renamed into place")
	}
	if tmp, _ := filepath.Glob(filepath.Join(dir, "status.json.tmp.*")); len(tmp) != 0 {
		t.Fatalf("tmp files left behind: %v", tmp)
	}
	w.allow = func() bool { return false }
	if w.update(func(s *Status) { s.State = StateConnected }) {
		t.Fatal("status update with allow=false reported as written")
	}
	w.allow = func() bool { return true }
	blocker := filepath.Join(dir, "status.json.tmp."+strconv.Itoa(os.Getpid()))
	if err := os.Mkdir(blocker, 0o755); err != nil { // the write itself fails
		t.Fatal(err)
	}
	if w.update(func(s *Status) { s.State = StateConnected }) {
		t.Fatal("failed status write reported as written")
	}
	_ = os.Remove(blocker)
	if !w.update(func(s *Status) { s.State = StateConnected }) {
		t.Fatal("status update not reported as written")
	}
	if _, err := ReadStatus(dir); err != nil {
		t.Fatal(err)
	}
	if tmp, _ := filepath.Glob(filepath.Join(dir, "status.json.tmp.*")); len(tmp) != 0 {
		t.Fatalf("tmp files left behind: %v", tmp)
	}
}
