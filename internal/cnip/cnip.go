// Package cnip holds the mainland China IPv4 list used by smart mode
// (km-android res/raw/cn_ip.txt, RouteTableManager).
package cnip

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"sort"
	"strings"
)

// MaxNets caps the list (about 8800 networks today): a broken or hostile
// download must not turn into unbounded routes, nft set elements and
// ipset entries. MinNets (update.go) is the lower bound.
const MaxNets = 30000

// nonPublic networks may never be on the list: routing or blocking them
// as "mainland" would capture the LAN, loopback or everything (a record
// covering the whole IPv4 space splits into 0.0.0.0/0, which overlaps
// all of these). One such network rejects the whole list, so the copy
// already in use stays.
var nonPublic = func() []span {
	var out []span
	for _, s := range []string{
		"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8",
		"169.254.0.0/16", "172.16.0.0/12", "192.0.2.0/24", "192.168.0.0/16",
		"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/3",
	} {
		_, n, _ := net.ParseCIDR(s)
		lo := binary.BigEndian.Uint32(n.IP.To4())
		ones, _ := n.Mask.Size()
		out = append(out, span{lo, lo | uint32(uint64(1)<<(32-ones)-1)})
	}
	return out
}()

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
		if err := l.add(n); err != nil {
			return nil, err
		}
	}
	l.sort()
	return l, sc.Err()
}

func (l *List) add(n *net.IPNet) error {
	if len(l.Nets) >= MaxNets {
		return fmt.Errorf("清單超過 %d 筆，不採用", MaxNets)
	}
	lo := binary.BigEndian.Uint32(n.IP.To4())
	ones, _ := n.Mask.Size()
	hi := lo | uint32(uint64(1)<<(32-ones)-1)
	for _, p := range nonPublic {
		if lo <= p.hi && p.lo <= hi {
			return fmt.Errorf("清單含私有／保留網段 %s，不採用", n)
		}
	}
	l.Nets = append(l.Nets, n)
	l.spans = append(l.spans, span{lo, hi})
	return nil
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
