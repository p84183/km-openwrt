package client

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/p84183/km-openwrt/internal/proto"
)

// tokenServer is an API plus one VPN server (UDP and TCP) that refuses
// every token.
func tokenServer(t *testing.T) (c *Client, logins, tcp *atomic.Int32) {
	logins, tcp = new(atomic.Int32), new(atomic.Int32)
	reject := byte(proto.ResultAccountPasswordErr)
	u, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { u.Close() })
	go func() {
		buf := make([]byte, 2000)
		for {
			_, from, err := u.ReadFromUDP(buf)
			if err != nil {
				return
			}
			_, _ = u.WriteToUDP([]byte{0, 3, reject}, from)
		}
	}()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			tcp.Add(1)
			conn.Close()
		}
	}()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Member/Login":
			fmt.Fprintf(w, `{"Status":1,"Data":{"Account":42,"Token":"new%d"}}`, logins.Add(1))
		case "/Member/CheckAvailable":
			fmt.Fprintf(w, `{"Status":1,"Data":{"Code":3,"Servers":[{"LineServerId":1,"ServerIP":"127.0.0.1","UdpPort":%d,"TcpPort":%d,"ProtocolPriority":"udp,tcp"}]}}`,
				u.LocalAddr().(*net.UDPAddr).Port, l.Addr().(*net.TCPAddr).Port)
		}
	}))
	t.Cleanup(srv.Close)
	cfg := &Config{Account: 42, Password: "pw", LineID: 1, APIURL: srv.URL, StateDir: t.TempDir()}
	cfg.setDefaults()
	c = New(cfg)
	c.api.HTTP = srv.Client()
	c.dnsWait = 0
	return c, logins, tcp
}

// An old token is refused: get a new one at once instead of offering the
// remaining servers an empty token. When the new one is refused too, it is
// an account error (the apps stop there), not something to retry quickly.
func TestTokenRejected(t *testing.T) {
	c, logins, tcp := tokenServer(t)
	c.token = "old"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := c.cycle(ctx); !errors.Is(err, errTokenRejected) {
		t.Fatalf("old token: %v", err)
	}
	if c.token != "" || tcp.Load() != 0 {
		t.Fatalf("token=%q, tcp connections=%d", c.token, tcp.Load())
	}
	var fe *fatalError
	if err := c.cycle(ctx); !errors.As(err, &fe) {
		t.Fatalf("new token: want fatal, got %v", err)
	}
	if logins.Load() != 1 || tcp.Load() != 0 {
		t.Fatalf("logins=%d tcp=%d", logins.Load(), tcp.Load())
	}
	if strings.Contains(fe.Error(), "用戶端類型") {
		t.Fatalf("client type %d: %v", c.cfg.ClientType, fe)
	}
}

// Only type 7 is known to be refused by the VPN servers.
func TestTokenRejectedClientType7(t *testing.T) {
	c, _, _ := tokenServer(t)
	c.cfg.ClientType = 7
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var fe *fatalError
	if err := c.cycle(ctx); !errors.As(err, &fe) || !strings.Contains(fe.Error(), "用戶端類型 7") {
		t.Fatalf("got %v", err)
	}
}

// waitDNS returns as soon as something answers.
func TestWaitDNS(t *testing.T) {
	old := dnsmasqAddr
	defer func() { dnsmasqAddr = old }()
	l, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	a := l.LocalAddr().(*net.UDPAddr)
	dnsmasqAddr = a.String()
	l.Close() // "restarting"
	go func() {
		time.Sleep(400 * time.Millisecond)
		s, err := net.ListenUDP("udp4", a)
		if err != nil {
			return
		}
		defer s.Close()
		b := make([]byte, 512)
		n, from, err := s.ReadFromUDP(b)
		if err == nil {
			_, _ = s.WriteToUDP(b[:n], from)
		}
	}()
	start := time.Now()
	waitDNS(8 * time.Second)
	if d := time.Since(start); d < 300*time.Millisecond || d > 6*time.Second {
		t.Fatalf("waited %s", d)
	}
}
