// Package tunnel carries the KM protocol over UDP or TCP.
package tunnel

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/p84183/km-openwrt/internal/proto"
)

// Conn is one connection to a VPN server.
type Conn interface {
	// SendCommand sends a command packet.
	SendCommand(cmd proto.Command, payload []byte) error
	// SendData sends one IP packet.
	SendData(packet []byte) error
	// Receive returns either an IP packet (msg == nil) or a command.
	// The returned packet is only valid until the next call.
	Receive(deadline time.Time) (packet []byte, msg *proto.Message, err error)
	Protocol() string
	RemoteIP() net.IP
	Close() error
}

func Dial(protocol, ip string, port int, timeout time.Duration) (Conn, error) {
	return DialControl(protocol, ip, port, timeout, nil)
}

// DialControl is Dial with a net.Dialer Control function (may be nil).
func DialControl(protocol, ip string, port int, timeout time.Duration, control func(network, address string, c syscall.RawConn) error) (Conn, error) {
	d := net.Dialer{Timeout: timeout, Control: control}
	addr := net.JoinHostPort(ip, strconv.Itoa(port))
	switch protocol {
	case "udp":
		c, err := d.Dial("udp4", addr)
		if err != nil {
			return nil, err
		}
		return &udpConn{c: c.(*net.UDPConn), buf: make([]byte, 65535)}, nil
	case "tcp":
		c, err := d.Dial("tcp4", addr)
		if err != nil {
			return nil, err
		}
		tc := c.(*net.TCPConn)
		_ = tc.SetNoDelay(true)
		_ = tc.SetKeepAlive(true)
		return &tcpConn{c: tc, r: bufio.NewReaderSize(tc, 64<<10), buf: make([]byte, 65535)}, nil
	}
	return nil, fmt.Errorf("unknown protocol %q", protocol)
}

type udpConn struct {
	c   *net.UDPConn
	buf []byte
}

func (u *udpConn) Protocol() string { return "udp" }
func (u *udpConn) RemoteIP() net.IP { return u.c.RemoteAddr().(*net.UDPAddr).IP }
func (u *udpConn) Close() error     { return u.c.Close() }

func (u *udpConn) SendCommand(cmd proto.Command, payload []byte) error {
	_, err := u.c.Write(proto.EncodeUDPCommand(cmd, payload))
	return err
}

func (u *udpConn) SendData(packet []byte) error {
	_, err := u.c.Write(packet)
	return err
}

func (u *udpConn) Receive(deadline time.Time) ([]byte, *proto.Message, error) {
	_ = u.c.SetReadDeadline(deadline)
	n, err := u.c.Read(u.buf)
	if err != nil {
		return nil, nil, err
	}
	isData, msg, err := proto.SplitUDP(u.buf[:n])
	if err != nil {
		return nil, nil, nil // ignore garbage
	}
	if isData {
		return u.buf[:n], nil, nil
	}
	return nil, &msg, nil
}

type tcpConn struct {
	c   *net.TCPConn
	r   *bufio.Reader
	buf []byte
	wmu sync.Mutex
}

func (t *tcpConn) Protocol() string { return "tcp" }
func (t *tcpConn) RemoteIP() net.IP { return t.c.RemoteAddr().(*net.TCPAddr).IP }
func (t *tcpConn) Close() error     { return t.c.Close() }

func (t *tcpConn) write(b []byte) error {
	t.wmu.Lock()
	defer t.wmu.Unlock()
	_ = t.c.SetWriteDeadline(time.Now().Add(10 * time.Second))
	_, err := t.c.Write(b)
	return err
}

func (t *tcpConn) SendCommand(cmd proto.Command, payload []byte) error {
	return t.write(proto.EncodeTCPCommand(cmd, payload))
}

func (t *tcpConn) SendData(packet []byte) error {
	return t.write(proto.EncodeTCPData(packet))
}

func (t *tcpConn) Receive(deadline time.Time) ([]byte, *proto.Message, error) {
	_ = t.c.SetReadDeadline(deadline)
	hb := t.buf[:proto.TCPHeaderLen]
	if _, err := io.ReadFull(t.r, hb); err != nil {
		return nil, nil, err
	}
	h := proto.ParseTCPHeader(hb)
	if int(h.Length) > proto.MTU+100 {
		// same guard as the Android client: the stream is out of sync
		return nil, nil, fmt.Errorf("tcp payload length %d bigger than mtu", h.Length)
	}
	body := t.buf[:h.Length]
	// a header was read; finish the frame even if the deadline passes
	_ = t.c.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.ReadFull(t.r, body); err != nil {
		return nil, nil, err
	}
	if h.Version == proto.VersionCustom {
		return nil, &proto.Message{Command: proto.Command(h.Command), Payload: body}, nil
	}
	return body, nil, nil
}
