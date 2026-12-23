//go:build linux

// Package netcfg creates the TUN device and manages addresses and routes
// with plain ioctl/netlink, so the router needs no extra packages (ip-full).
package netcfg

import (
	"bufio"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Tun is an open TUN device (IFF_TUN | IFF_NO_PI).
type Tun struct {
	*os.File
	Name string
}

func OpenTun(name string) (*Tun, error) {
	fd, err := unix.Open("/dev/net/tun", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open /dev/net/tun (kmod-tun 是否已安裝？): %w", err)
	}
	ifr, err := unix.NewIfreq(name)
	if err != nil {
		unix.Close(fd)
		return nil, err
	}
	ifr.SetUint16(unix.IFF_TUN | unix.IFF_NO_PI)
	if err := unix.IoctlIfreq(fd, unix.TUNSETIFF, ifr); err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("TUNSETIFF: %w", err)
	}
	if err := unix.SetNonblock(fd, true); err != nil {
		unix.Close(fd)
		return nil, err
	}
	// a non-blocking fd is registered with the Go poller, so Close() unblocks Read()
	return &Tun{File: os.NewFile(uintptr(fd), "/dev/net/tun"), Name: ifr.Name()}, nil
}

// ConfigureLink sets the IPv4 address/prefix and MTU, then brings the link up.
func ConfigureLink(name string, ip net.IP, prefix int, mtu int) error {
	s, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(s)

	set := func(req uint, fill func(*unix.Ifreq) error) error {
		ifr, err := unix.NewIfreq(name)
		if err != nil {
			return err
		}
		if err := fill(ifr); err != nil {
			return err
		}
		return unix.IoctlIfreq(s, req, ifr)
	}
	if err := set(unix.SIOCSIFADDR, func(r *unix.Ifreq) error { return r.SetInet4Addr(ip.To4()) }); err != nil {
		return fmt.Errorf("SIOCSIFADDR: %w", err)
	}
	mask := net.IP(net.CIDRMask(prefix, 32))
	if err := set(unix.SIOCSIFNETMASK, func(r *unix.Ifreq) error { return r.SetInet4Addr(mask.To4()) }); err != nil {
		return fmt.Errorf("SIOCSIFNETMASK: %w", err)
	}
	if err := set(unix.SIOCSIFMTU, func(r *unix.Ifreq) error { r.SetUint32(uint32(mtu)); return nil }); err != nil {
		return fmt.Errorf("SIOCSIFMTU: %w", err)
	}
	ifr, err := unix.NewIfreq(name)
	if err != nil {
		return err
	}
	if err := unix.IoctlIfreq(s, unix.SIOCGIFFLAGS, ifr); err != nil {
		return fmt.Errorf("SIOCGIFFLAGS: %w", err)
	}
	ifr.SetUint16(ifr.Uint16() | unix.IFF_UP | unix.IFF_RUNNING)
	if err := unix.IoctlIfreq(s, unix.SIOCSIFFLAGS, ifr); err != nil {
		return fmt.Errorf("SIOCSIFFLAGS: %w", err)
	}
	return nil
}

// Route is an IPv4 route. Gateway may be nil for a device route.
type Route struct {
	Dst     *net.IPNet
	Gateway net.IP
	Dev     string
	Metric  int
	Table   uint32 // 0 = main
}

func (r Route) String() string {
	s := r.Dst.String()
	if r.Gateway != nil {
		s += " via " + r.Gateway.String()
	}
	s += " dev " + r.Dev
	if r.Table != 0 {
		s += fmt.Sprintf(" table %d", r.Table)
	}
	return s
}

// DefaultRoute returns the current IPv4 default route, ignoring the device
// named exclude (our own tunnel).
func DefaultRoute(exclude string) (Route, error) {
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return Route{}, err
	}
	defer f.Close()
	best := Route{Metric: -1}
	sc := bufio.NewScanner(f)
	sc.Scan() // header
	for sc.Scan() {
		fl := strings.Fields(sc.Text())
		if len(fl) < 8 || fl[0] == exclude {
			continue
		}
		if fl[1] != "00000000" || fl[7] != "00000000" {
			continue
		}
		var metric int
		fmt.Sscanf(fl[6], "%d", &metric)
		if best.Metric >= 0 && metric >= best.Metric {
			continue
		}
		gw := procHexIP(fl[2])
		if gw.Equal(net.IPv4zero) {
			gw = nil
		}
		best = Route{Dst: &net.IPNet{IP: net.IPv4zero.To4(), Mask: net.CIDRMask(0, 32)}, Gateway: gw, Dev: fl[0], Metric: metric}
	}
	if best.Metric < 0 {
		return Route{}, fmt.Errorf("找不到 IPv4 預設路由（WAN 是否已連線？）")
	}
	return best, nil
}

// procHexIP decodes an address printed by /proc/net/route, which dumps the
// in-memory (network order) value as a host-order integer.
func procHexIP(s string) net.IP {
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 4 {
		return net.IPv4zero
	}
	v := binary.BigEndian.Uint32(b)
	ip := make(net.IP, 4)
	binary.NativeEndian.PutUint32(ip, v)
	return ip
}

// RouteBatch adds/deletes many routes over one netlink socket.
type RouteBatch struct {
	fd       int
	seq      uint32
	deadline time.Time
	err      error // sticky: the batch was aborted, later calls fail at once
}

// ackTimeout bounds waiting for one netlink ACK (SO_RCVTIMEO) and
// batchTimeout the whole batch: a wedged kernel path must not hang route
// changes (and the locks they hold) for 5 s times 8800 routes. One ACK
// normally arrives at once and a whole mainland list takes well under a
// second of ACKs, so both limits only fire when something is stuck; an
// ACK timeout is systemic, so it aborts the batch instead of retrying
// every remaining route. Callers count the rest as failed and retry the
// change later (applyCN pending, DECISIONS D11).
const ackTimeout = 5 * time.Second

var batchTimeout = 15 * time.Second

// ErrBatchTimeout: the batch deadline passed or an ACK timed out.
var ErrBatchTimeout = errors.New("netlink route batch timed out")

func NewRouteBatch() (*RouteBatch, error) {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_ROUTE)
	if err != nil {
		return nil, err
	}
	if err := unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		unix.Close(fd)
		return nil, err
	}
	return &RouteBatch{fd: fd, deadline: time.Now().Add(batchTimeout)}, nil
}

// setSockTimeout sets SO_RCVTIMEO/SO_SNDTIMEO, clamped to at least
// 1 ms: a sub-microsecond duration would become timeval {0,0}, which
// the kernel reads as no timeout at all.
func setSockTimeout(fd, opt int, d time.Duration) error {
	tv := unix.NsecToTimeval(max(d, time.Millisecond).Nanoseconds())
	return unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, opt, &tv)
}

// timeout is how long the next send/recv may block: one ACK's limit,
// tightened to what is left of the batch. Past the deadline it aborts
// the batch (sticky, like check).
func (b *RouteBatch) timeout() (time.Duration, error) {
	if err := b.check(); err != nil {
		return 0, err
	}
	if b.deadline.IsZero() {
		return ackTimeout, nil
	}
	if left := time.Until(b.deadline); left > 0 {
		return min(ackTimeout, left), nil
	}
	b.err = ErrBatchTimeout
	return 0, b.err
}

// bound sets opt to timeout(), aborting the batch if that fails: with
// the old (or no) socket timeout left in place, one ACK could block
// far past the batch deadline, per remaining route.
func (b *RouteBatch) bound(opt int) error {
	d, err := b.timeout()
	if err == nil {
		err = setSockTimeout(b.fd, opt, d)
	}
	if err != nil && b.err == nil {
		b.err = err
	}
	return err
}

// Limit shortens the batch deadline (shutdown: the batch must end inside
// the shutdown budget, client exec.go).
func (b *RouteBatch) Limit(t time.Time) {
	if t.Before(b.deadline) {
		b.deadline = t
	}
}

// check reports the sticky abort, or aborts when the deadline passed.
func (b *RouteBatch) check() error {
	if b.err == nil && !b.deadline.IsZero() && time.Now().After(b.deadline) {
		b.err = ErrBatchTimeout
	}
	return b.err
}

func (b *RouteBatch) Close() error { return unix.Close(b.fd) }

func (b *RouteBatch) Add(r Route) error {
	if err := b.check(); err != nil {
		return err
	}
	err := b.do(unix.RTM_NEWROUTE, unix.NLM_F_CREATE|unix.NLM_F_REPLACE, r)
	return err
}

func (b *RouteBatch) Del(r Route) error {
	if err := b.check(); err != nil {
		return err
	}
	err := b.do(unix.RTM_DELROUTE, 0, r)
	if err == unix.ESRCH || err == unix.ENOENT {
		return nil
	}
	return err
}

func (b *RouteBatch) do(typ uint16, flags uint16, r Route) error {
	var ifIndex int
	if r.Dev != "" { // optional for deletes
		ifi, err := net.InterfaceByName(r.Dev)
		if err != nil {
			return fmt.Errorf("interface %s: %w", r.Dev, err)
		}
		ifIndex = ifi.Index
	}
	ones, _ := r.Dst.Mask.Size()

	rtm := unix.RtMsg{
		Family:  unix.AF_INET,
		Dst_len: uint8(ones),
		Table:   unix.RT_TABLE_MAIN,
	}
	if r.Table != 0 {
		// tables above 255 only fit in RTA_TABLE
		rtm.Table = unix.RT_TABLE_UNSPEC
	}
	if typ == unix.RTM_NEWROUTE {
		rtm.Type = unix.RTN_UNICAST
		rtm.Protocol = unix.RTPROT_STATIC
		rtm.Scope = unix.RT_SCOPE_UNIVERSE
		if r.Gateway == nil {
			rtm.Scope = unix.RT_SCOPE_LINK
		}
	} else {
		rtm.Scope = unix.RT_SCOPE_NOWHERE
	}

	var attrs []byte
	attrs = appendAttr(attrs, unix.RTA_DST, r.Dst.IP.To4())
	if r.Gateway != nil {
		attrs = appendAttr(attrs, unix.RTA_GATEWAY, r.Gateway.To4())
	}
	if ifIndex != 0 {
		oif := make([]byte, 4)
		binary.NativeEndian.PutUint32(oif, uint32(ifIndex))
		attrs = appendAttr(attrs, unix.RTA_OIF, oif)
	}
	if r.Metric > 0 {
		m := make([]byte, 4)
		binary.NativeEndian.PutUint32(m, uint32(r.Metric))
		attrs = appendAttr(attrs, unix.RTA_PRIORITY, m)
	}
	if r.Table != 0 {
		t := make([]byte, 4)
		binary.NativeEndian.PutUint32(t, r.Table)
		attrs = appendAttr(attrs, unix.RTA_TABLE, t)
	}

	body := (*[unix.SizeofRtMsg]byte)(unsafe.Pointer(&rtm))[:]
	return b.send(typ, flags, body, attrs)
}

// send sends one netlink request and waits for its ACK.
func (b *RouteBatch) send(typ uint16, flags uint16, body, attrs []byte) error {
	if err := b.bound(unix.SO_SNDTIMEO); err != nil {
		return err
	}
	b.seq++
	msgLen := unix.SizeofNlMsghdr + len(body) + len(attrs)
	msg := make([]byte, msgLen)
	hdr := (*unix.NlMsghdr)(unsafe.Pointer(&msg[0]))
	hdr.Len = uint32(msgLen)
	hdr.Type = typ
	hdr.Flags = unix.NLM_F_REQUEST | unix.NLM_F_ACK | flags
	hdr.Seq = b.seq
	copy(msg[unix.SizeofNlMsghdr:], body)
	copy(msg[unix.SizeofNlMsghdr+len(body):], attrs)

	for {
		err := unix.Sendto(b.fd, msg, 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK})
		if err == unix.EINTR {
			if err := b.bound(unix.SO_SNDTIMEO); err != nil {
				return err
			}
			continue
		}
		if err == unix.EAGAIN || err == unix.EWOULDBLOCK {
			b.err = fmt.Errorf("%w: send blocked", ErrBatchTimeout)
			return b.err
		}
		if err != nil {
			return err
		}
		break
	}
	return b.ack()
}

func (b *RouteBatch) ack() error {
	buf := make([]byte, 4096)
	for {
		// every round, not just the first: EINTR and stray messages
		// (wrong seq) must not each get a fresh full timeout past
		// the batch deadline
		if err := b.bound(unix.SO_RCVTIMEO); err != nil {
			return err
		}
		n, _, err := unix.Recvfrom(b.fd, buf, 0)
		if err != nil {
			if err == unix.EINTR {
				continue
			}
			if err == unix.EAGAIN || err == unix.EWOULDBLOCK {
				b.err = fmt.Errorf("%w: no ACK", ErrBatchTimeout)
				return b.err
			}
			return err
		}
		msgs, err := syscall.ParseNetlinkMessage(buf[:n])
		if err != nil {
			return err
		}
		for _, m := range msgs {
			if m.Header.Seq != b.seq || m.Header.Type != unix.NLMSG_ERROR || len(m.Data) < 4 {
				continue
			}
			code := int32(binary.NativeEndian.Uint32(m.Data[0:4]))
			if code == 0 {
				return nil
			}
			return unix.Errno(-code)
		}
	}
}

func appendAttr(b []byte, typ uint16, data []byte) []byte {
	l := unix.SizeofRtAttr + len(data)
	a := make([]byte, (l+unix.RTA_ALIGNTO-1) & ^(unix.RTA_ALIGNTO-1))
	binary.NativeEndian.PutUint16(a[0:2], uint16(l))
	binary.NativeEndian.PutUint16(a[2:4], typ)
	copy(a[unix.SizeofRtAttr:], data)
	return append(b, a...)
}

// BindWAN returns a net.Dialer Control function that binds each socket to
// the device of the current default route (skipping exclude, our tunnel)
// with SO_BINDTODEVICE, so the connection leaves through the WAN even in
// global mode, where 0.0.0.0/1 and 128.0.0.0/1 point into the tunnel.
func BindWAN(exclude string) func(network, address string, c syscall.RawConn) error {
	return func(network, address string, c syscall.RawConn) error {
		wan, err := DefaultRoute(exclude)
		if err != nil {
			return nil // no WAN default route: use normal routing
		}
		return BindDevice(wan.Dev)(network, address, c)
	}
}

// BindDevice is BindWAN for a device that is already known.
func BindDevice(dev string) func(network, address string, c syscall.RawConn) error {
	return func(_, _ string, c syscall.RawConn) error {
		var serr error
		if err := c.Control(func(fd uintptr) {
			serr = unix.BindToDevice(int(fd), dev)
		}); err != nil {
			return err
		}
		return serr
	}
}
