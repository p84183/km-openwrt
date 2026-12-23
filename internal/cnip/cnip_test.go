package cnip

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func nets(l []*net.IPNet) string {
	var s []string
	for _, n := range l {
		s = append(s, n.String())
	}
	return strings.Join(s, " ")
}

func TestSplitRange(t *testing.T) {
	ip := func(s string) uint64 {
		v := net.ParseIP(s).To4()
		return uint64(v[0])<<24 | uint64(v[1])<<16 | uint64(v[2])<<8 | uint64(v[3])
	}
	for _, c := range []struct {
		start string
		count uint64
		want  string
	}{
		{"1.0.1.0", 256, "1.0.1.0/24"},
		{"1.0.8.0", 2048, "1.0.8.0/21"},
		{"1.0.2.0", 768, "1.0.2.0/23 1.0.4.0/24"}, // not a power of two
		{"1.0.1.0", 768, "1.0.1.0/24 1.0.2.0/23"}, // and not aligned
		{"0.0.0.0", 1 << 32, "0.0.0.0/0"},
		{"10.0.0.3", 1, "10.0.0.3/32"},
	} {
		if got := nets(splitRange(ip(c.start), c.count)); got != c.want {
			t.Errorf("%s+%d = %s, want %s", c.start, c.count, got, c.want)
		}
	}
}

const sample = `# comment
2|apnic|20261214|99|19830613|20261213|+1000
apnic|*|ipv4|*|5|summary
apnic|CN|ipv4|1.0.1.0|256|20110414|allocated
apnic|JP|ipv4|1.0.16.0|4096|20110412|allocated
apnic|CN|ipv4|1.0.2.0|768|20110414|allocated
apnic|CN|ipv6|2001:250::|35|20000426|allocated
apnic|CN|asn|4134|1|20000101|allocated
`

func TestParseAPNIC(t *testing.T) {
	l, err := ParseAPNIC(strings.NewReader(sample), "CN")
	if err != nil {
		t.Fatal(err)
	}
	if l.Date != "20261214" {
		t.Errorf("date %q", l.Date)
	}
	if got := nets(l.Nets); got != "1.0.1.0/24 1.0.2.0/23 1.0.4.0/24" {
		t.Errorf("nets %s", got)
	}
	for ip, want := range map[string]bool{"1.0.1.9": true, "1.0.4.255": true, "1.0.5.0": false, "1.0.16.1": false} {
		if l.Contains(net.ParseIP(ip)) != want {
			t.Errorf("Contains(%s) != %v", ip, want)
		}
	}
	// round trip through the cn_ip.txt format keeps the date
	var b strings.Builder
	_ = l.Write(&b)
	l2, err := Parse(strings.NewReader(b.String()))
	if err != nil || l2.Date != "20261214" || nets(l2.Nets) != nets(l.Nets) {
		t.Errorf("round trip: %v %q %s", err, l2.Date, nets(l2.Nets))
	}
}

// bigSample makes an APNIC file with n /24 CN records.
func bigSample(date string, n int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "2|apnic|%s|%d|19830613|%s|+1000\n", date, n, date)
	for i := 0; i < n; i++ {
		fmt.Fprintf(&b, "apnic|CN|ipv4|%d.%d.%d.0|256|20110414|allocated\n", 1+i/65536, i/256%256, i%256)
	}
	return b.String()
}

type fakeAPNIC struct {
	data      atomic.Value // string
	downloads atomic.Int32
	badMD5    bool
}

func (f *fakeAPNIC) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	data := f.data.Load().(string)
	switch r.URL.Path {
	case "/delegated-apnic-latest.md5":
		sum := md5.Sum([]byte(data))
		if f.badMD5 {
			sum[0]++
		}
		fmt.Fprintf(w, "MD5 (delegated-apnic-latest) = %s\n", hex.EncodeToString(sum[:]))
	case "/delegated-apnic-latest":
		if strings.HasPrefix(r.UserAgent(), "Go-http-client") { // like APNIC
			http.Error(w, "", http.StatusTooManyRequests)
			return
		}
		f.downloads.Add(1)
		fmt.Fprint(w, data)
	default:
		http.NotFound(w, r)
	}
}

func TestUpdater(t *testing.T) {
	f := &fakeAPNIC{}
	f.data.Store(bigSample("20261201", MinNets+10))
	srv := httptest.NewTLSServer(f)
	defer srv.Close()
	dir := t.TempDir()
	u := &Updater{URL: srv.URL + "/delegated-apnic-latest", Client: srv.Client(), Dest: filepath.Join(dir, "etc/cn_ip.txt"), StateFile: filepath.Join(dir, "run/cnip.json")}
	ctx := context.Background()

	l, st, err := u.Update(ctx)
	if err != nil || l == nil || !st.Changed || st.Count != MinNets+10 || st.Date != "20261201" {
		t.Fatalf("first update: %v %v %+v", err, l != nil, st)
	}
	mt := mtime(t, u.Dest)

	// same md5: no download
	l, st, err = u.Update(ctx)
	if err != nil || l != nil || st.Changed || f.downloads.Load() != 1 {
		t.Fatalf("same md5: %v %v %+v downloads=%d", err, l != nil, st, f.downloads.Load())
	}

	// new file date, same networks: downloaded but flash copy untouched
	f.data.Store(bigSample("20261202", MinNets+10))
	l, st, err = u.Update(ctx)
	if err != nil || l != nil || st.Changed || f.downloads.Load() != 2 || mtime(t, u.Dest) != mt {
		t.Fatalf("same nets: %v %v %+v", err, l != nil, st)
	}

	// networks changed: rewritten
	f.data.Store(bigSample("20261203", MinNets+20))
	l, st, err = u.Update(ctx)
	if err != nil || l == nil || !st.Changed || st.Count != MinNets+20 || st.Date != "20261203" {
		t.Fatalf("changed: %v %v %+v", err, l != nil, st)
	}
	if got := u.LoadState(); got.Count != MinNets+20 || got.Checked == 0 {
		t.Errorf("saved state %+v", got)
	}

	// too small: rejected, old file kept
	f.data.Store(bigSample("20261204", 10))
	if _, st, err = u.Update(ctx); err == nil || st.Error == "" || st.Count != MinNets+20 {
		t.Fatalf("small list accepted: %v %+v", err, st)
	}
	if old, _ := Load(u.Dest); len(old.Nets) != MinNets+20 {
		t.Errorf("dest replaced by a broken list")
	}

	// md5 mismatch (truncated download): rejected
	f.data.Store(bigSample("20261205", MinNets+30))
	f.badMD5 = true
	if _, _, err = u.Update(ctx); err == nil || !strings.Contains(err.Error(), "md5") {
		t.Fatalf("md5 mismatch accepted: %v", err)
	}
}

func mtime(t *testing.T, p string) int64 {
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.ModTime().UnixNano()
}

func TestPick(t *testing.T) {
	dir := t.TempDir()
	builtin := filepath.Join(dir, "builtin.txt")
	down := filepath.Join(dir, "down.txt")
	write := func(p, date string, n int) {
		l, _ := ParseAPNIC(strings.NewReader(bigSample(date, n)), "CN")
		if date == "" {
			l.Date = ""
		}
		var b strings.Builder
		_ = l.Write(&b)
		os.WriteFile(p, []byte(b.String()), 0o644)
	}
	write(builtin, "", MinNets) // the shipped list has no date header yet
	if _, p, _ := Pick(down, builtin); p != builtin {
		t.Errorf("no download: picked %s", p)
	}
	write(down, "20261201", MinNets)
	if _, p, _ := Pick(down, builtin); p != down {
		t.Errorf("download vs undated builtin: picked %s", p)
	}
	write(builtin, "20261210", MinNets)
	if _, p, _ := Pick(down, builtin); p != builtin {
		t.Errorf("newer builtin: picked %s", p)
	}
	write(down, "20261211", 10)
	if _, p, _ := Pick(down, builtin); p != builtin {
		t.Errorf("tiny download: picked %s", p)
	}
}

// Private/reserved/full-cover networks reject the whole list, and the
// count is capped: a broken download must not capture the LAN or turn
// into unbounded routes.
func TestListRejectsNonPublicAndTooMany(t *testing.T) {
	for _, s := range []string{
		"0.0.0.0/0\n", "0.0.0.0/1\n", "10.0.0.0/8\n", "192.168.1.0/24\n",
		"127.0.0.0/8\n", "100.64.0.0/10\n", "169.254.0.0/16\n",
		"172.16.0.0/12\n", "224.0.0.0/4\n", "1.0.1.0/24\n10.1.0.0/16\n",
		"8.0.0.0/5\n", // overlaps 10/8
	} {
		if _, err := Parse(strings.NewReader(s)); err == nil {
			t.Errorf("Parse accepted %q", s)
		}
	}
	// the same through APNIC records, incl. the whole IPv4 space
	for _, rec := range []string{
		"apnic|CN|ipv4|0.0.0.0|4294967296|20110414|allocated\n",
		"apnic|CN|ipv4|192.168.0.0|65536|20110414|allocated\n",
		"apnic|CN|ipv4|10.0.0.0|16777216|20110414|allocated\n",
	} {
		if _, err := ParseAPNIC(strings.NewReader(rec), "CN"); err == nil {
			t.Errorf("ParseAPNIC accepted %q", rec)
		}
	}
	if _, err := ParseAPNIC(strings.NewReader(bigSample("20261201", MaxNets+1)), "CN"); err == nil {
		t.Error("ParseAPNIC accepted more than MaxNets")
	}
	var b strings.Builder
	for i := 0; i <= MaxNets; i++ {
		fmt.Fprintf(&b, "%d.%d.%d.0/24\n", 1+i/65536, i/256%256, i%256)
	}
	if _, err := Parse(strings.NewReader(b.String())); err == nil {
		t.Error("Parse accepted more than MaxNets")
	}
}

// An oversized download is refused by size, before parsing.
func TestUpdaterRejectsOversizedDownload(t *testing.T) {
	old := maxDownload
	defer func() { maxDownload = old }()
	maxDownload = 1024
	f := &fakeAPNIC{}
	f.data.Store(bigSample("20261201", MinNets+10))
	srv := httptest.NewTLSServer(f)
	defer srv.Close()
	dir := t.TempDir()
	u := &Updater{URL: srv.URL + "/delegated-apnic-latest", Client: srv.Client(),
		Dest: filepath.Join(dir, "cn_ip.txt"), StateFile: filepath.Join(dir, "cnip.json")}
	if _, _, err := u.Update(context.Background()); err == nil || !strings.Contains(err.Error(), "太大") && !strings.Contains(err.Error(), "超過") {
		t.Fatalf("oversized download: %v", err)
	}
	if _, err := os.Stat(u.Dest); !os.IsNotExist(err) {
		t.Error("oversized download was written")
	}
}
