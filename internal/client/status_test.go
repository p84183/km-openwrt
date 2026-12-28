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
	c.syncCounters(false)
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
	c.syncCounters(false)
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !fi.ModTime().Equal(old) {
		t.Errorf("status.json rewritten with unchanged counters")
	}
	c.rx.Add(1)
	c.syncCounters(false)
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

// A failed status write must not pollute the in-memory status: when
// the red text returns to the guardErrShown value, the publish dedups
// and writes nothing, so an unrelated later update would otherwise
// publish the failed write's text -- clearing red text that is back
// (disappear), or reviving red text that is gone, deduped forever.
func TestGuardErrorWriteFailureDoesNotPollute(t *testing.T) {
	dir := t.TempDir()
	c := &Client{status: newStatusWriter(dir)}
	blocker := filepath.Join(dir, "status.json.tmp."+strconv.Itoa(os.Getpid()))
	setErr := func(msg string) {
		c.guardMu.Lock()
		c.ensureErr = msg
		c.guardMu.Unlock()
		c.publishGuardError()
	}
	unrelated := func() { // a counters/cycle update that lands
		if !c.status.update(func(s *Status) { s.RxBytes++ }) {
			t.Fatal("unrelated status update not written")
		}
	}

	// revive: publishing A fails, A clears (deduped, nothing written),
	// an unrelated update must not bring A back
	_ = os.Mkdir(blocker, 0o755)
	setErr("ensure failed for test")
	setErr("")
	_ = os.Remove(blocker)
	unrelated()
	if st := statusOf(t, dir); st.GuardError != "" {
		t.Fatalf("cleared red text revived by an unrelated update: %+v", st)
	}

	// disappear: A is published, clearing it fails to write, A comes
	// back (deduped), an unrelated update must not clear it
	setErr("ensure failed for test")
	if st := statusOf(t, dir); st.GuardError != "ensure failed for test" {
		t.Fatalf("red text not published: %+v", st)
	}
	_ = os.Mkdir(blocker, 0o755)
	setErr("")
	setErr("ensure failed for test")
	_ = os.Remove(blocker)
	unrelated()
	if st := statusOf(t, dir); st.GuardError != "ensure failed for test" {
		t.Fatalf("red text cleared by an unrelated update after a failed clear: %+v", st)
	}
}

// The chart history: one point per sample from the first connection on,
// capped at ratePoints, and an idle tunnel stops rewriting the file once
// the history is all zeroes.
func TestRateHistory(t *testing.T) {
	dir := t.TempDir()
	c := &Client{status: newStatusWriter(dir)}
	read := func() Status {
		var s Status
		b, _ := ReadStatus(dir)
		_ = json.Unmarshal(b, &s)
		return s
	}
	path := filepath.Join(dir, "status.json")
	old := time.Now().Add(-time.Hour)
	unchanged := func() bool {
		fi, _ := os.Stat(path)
		return fi.ModTime().Equal(old)
	}
	// connecting for longer than the history: no writes, no points
	c.status.update(func(s *Status) { s.State = StateConnecting })
	_ = os.Chtimes(path, old, old)
	for i := 0; i <= ratePoints; i++ {
		c.syncCounters(true)
	}
	if !unchanged() {
		t.Errorf("status.json rewritten before the first connection")
	}
	// connected without traffic: the chart starts at once
	c.status.update(func(s *Status) { s.State = StateConnected })
	c.syncCounters(true)
	if r := read().Rate; len(r) != 1 || r[0] != [2]uint64{} {
		t.Fatalf("rate after connecting with no traffic = %v", r)
	}
	c.rateAt = time.Now().Add(-2 * time.Second)
	c.rx.Add(4000)
	c.tx.Add(2000)
	c.syncCounters(true)
	r := read().Rate
	if len(r) != 2 || r[1][0] < 1900 || r[1][0] > 2000 || r[1][1] < 950 || r[1][1] > 1000 {
		t.Fatalf("rate = %v, want about [[0 0] [2000 1000]]", r)
	}
	c.status.update(func(s *Status) { s.State = StateRetrying })
	for i := 0; i < ratePoints; i++ {
		c.syncCounters(true)
	}
	if r := read().Rate; len(r) != ratePoints || r[ratePoints-1] != [2]uint64{} {
		t.Fatalf("rate after a drop = %d points, last %v", len(r), r[len(r)-1])
	}
	_ = os.Chtimes(path, old, old)
	c.syncCounters(true)
	c.syncCounters(true)
	if !unchanged() {
		t.Errorf("status.json rewritten with an all-zero history")
	}
}
