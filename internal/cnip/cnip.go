// Package cnip holds the mainland China IPv4 list used by smart mode
// (km-android res/raw/cn_ip.txt, RouteTableManager).
package cnip

import (
	"bufio"
	"encoding/binary"
	"io"
	"net"
	"os"
	"sort"
	"strings"
)

type span struct{ lo, hi uint32 }

// List is a sorted set of IPv4 networks.
type List struct {
	Nets []*net.IPNet
	// Date is the APNIC file date (YYYYMMDD) from a "# apnic YYYYMMDD"
	// header line; empty for lists without the header.
	Date  string
	spans []span
}

func Load(path string) (*List, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return Parse(f)
}

// Parse reads one CIDR per line; blank lines and # comments are skipped.
func Parse(r io.Reader) (*List, error) {
	l := &List{}
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			if f := strings.Fields(line); len(f) >= 3 && f[1] == "apnic" && l.Date == "" {
				l.Date = strings.TrimRight(f[2], ",")
			}
			continue
		}
		_, n, err := net.ParseCIDR(line)
		if err != nil || n.IP.To4() == nil {
			continue
		}
		l.add(n)
	}
	l.sort()
	return l, sc.Err()
}

func (l *List) add(n *net.IPNet) {
	l.Nets = append(l.Nets, n)
	lo := binary.BigEndian.Uint32(n.IP.To4())
	ones, _ := n.Mask.Size()
	l.spans = append(l.spans, span{lo, lo | uint32(uint64(1)<<(32-ones)-1)})
}

func (l *List) sort() {
	sort.Slice(l.spans, func(i, j int) bool { return l.spans[i].lo < l.spans[j].lo })
}

// Contains reports whether ip is in the list.
func (l *List) Contains(ip net.IP) bool {
	v4 := ip.To4()
	if l == nil || v4 == nil {
		return false
	}
	v := binary.BigEndian.Uint32(v4)
	i := sort.Search(len(l.spans), func(i int) bool { return l.spans[i].lo > v })
	return i > 0 && v <= l.spans[i-1].hi
}
