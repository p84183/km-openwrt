package cnip

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"math/bits"
	"net"
	"strconv"
	"strings"
)

// ParseAPNIC reads an APNIC delegated statistics file
// (https://ftp.apnic.net/apnic/stats/apnic/delegated-apnic-latest) and
// returns the IPv4 networks of country cc (e.g. "CN") together with the
// file date (YYYYMMDD) from the version line.
//
// Record lines look like "apnic|CN|ipv4|1.0.1.0|256|20110414|allocated":
// a start address and an address count. The count is not always a power
// of two, so each range is split into exact CIDR blocks (the app and the
// old gen-cn-ip.sh rounded such ranges to one block).
func ParseAPNIC(r io.Reader, cc string) (*List, error) {
	l := &List{}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	first := true
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "|")
		if first {
			first = false
			// version line: 2|apnic|20261214|<records>|<start>|<end>|<utc offset>
			if len(f) >= 3 && f[1] == "apnic" {
				l.Date = f[2]
				continue
			}
		}
		if len(f) < 7 || f[1] != cc || f[2] != "ipv4" {
			continue
		}
		ip := net.ParseIP(f[3]).To4()
		count, err := strconv.ParseUint(f[4], 10, 64)
		if ip == nil || err != nil || count == 0 || count > 1<<32 {
			return nil, fmt.Errorf("bad apnic record %q", line)
		}
		start := uint64(binary.BigEndian.Uint32(ip))
		if start+count > 1<<32 {
			return nil, fmt.Errorf("bad apnic record %q", line)
		}
		for _, n := range splitRange(start, count) {
			if err := l.add(n); err != nil {
				return nil, err
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	l.sort()
	return l, nil
}

// splitRange covers [start, start+count) with the fewest CIDR blocks.
func splitRange(start, count uint64) []*net.IPNet {
	var out []*net.IPNet
	for count > 0 {
		// largest block aligned at start ...
		size := uint64(1) << 32
		if start != 0 {
			size = uint64(1) << bits.TrailingZeros64(start)
		}
		// ... that still fits
		for size > count {
			size >>= 1
		}
		ip := make(net.IP, 4)
		binary.BigEndian.PutUint32(ip, uint32(start))
		ones := 32 - bits.TrailingZeros64(size)
		out = append(out, &net.IPNet{IP: ip, Mask: net.CIDRMask(ones, 32)})
		start += size
		count -= size
	}
	return out
}

// Write writes the list in the cn_ip.txt format: a "# apnic YYYYMMDD"
// header (when the date is known) and one CIDR per line.
func (l *List) Write(w io.Writer) error {
	bw := bufio.NewWriter(w)
	if l.Date != "" {
		fmt.Fprintf(bw, "# apnic %s, %d networks\n", l.Date, len(l.Nets))
	}
	for _, n := range l.Nets {
		bw.WriteString(n.String())
		bw.WriteByte('\n')
	}
	return bw.Flush()
}
