// mockserver is a fake KM API + VPN server for testing kmvpn without a real
// account. It answers the API, logs in any account, echoes TEST_SPEED and
// answers ICMP echo (ping) inside the tunnel. Every other packet is dropped.
//
//	go run ./tools/mockserver
//
// API on https :18081 (kmvpn only takes https; self-signed certificate
// mockserver.crt + .key, made on first start, see docs/TESTING.md) and http :18080,
// VPN on udp :18443 and tcp :18444. The servers it hands out
// point at 10.0.2.2, the host as seen from a QEMU user-network VM (-ip to
// change it).
//
// Testing server changes (docs/TESTING.md "換線與指定線路"):
//
//	-servers 2        a second server on the line, 73 "測試伺服器 2" on
//	                  udp :18453 / tcp :18454
//	-change-after 20s each VPN server sends SHOULD_CHANGE_SERVER that long
//	                  after a login; CheckAvailable then lists the other
//	                  server first, like a server moving its users away
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/pem"
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type server struct {
	id       int
	name     string
	udp, tcp int
}

var (
	servers = []server{
		{71, "測試伺服器", 18443, 18444},
		{73, "測試伺服器 2", 18453, 18454},
	}
	serverIP    = flag.String("ip", "10.0.2.2", "server IP handed out by the API")
	nServers    = flag.Int("servers", 1, "servers on the line (1 or 2)")
	changeAfter = flag.Duration("change-after", 0, "send SHOULD_CHANGE_SERVER this long after each login (0 = never)")
	first       atomic.Int64 // index of the server CheckAvailable lists first
	udpArmed    sync.Map     // "<idx> <client addr>" -> change timer started
)

// serverList is the JSON server array, starting at index first.
func serverList(start int, proto func(server) string) string {
	var parts []string
	for i := 0; i < *nServers; i++ {
		s := servers[(start+i)%*nServers]
		parts = append(parts, fmt.Sprintf(`{"LineServerId":%d,"ServerName":"%s","ServerIP":"%s","UdpPort":%d,"TcpPort":%d,"ProtocolPriority":"%s"}`,
			s.id, s.name, *serverIP, s.udp, s.tcp, proto(s)))
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// askChange sends SHOULD_CHANGE_SERVER after -change-after and makes the
// API list the next server first.
func askChange(idx int, send func()) {
	if *changeAfter <= 0 {
		return
	}
	time.AfterFunc(*changeAfter, func() {
		first.Store(int64((idx + 1) % *nServers))
		log.Printf("server %d: SHOULD_CHANGE_SERVER", servers[idx].id)
		send()
	})
}

var pings, logins atomic.Int64

func csum(b []byte) uint16 {
	var s uint32
	for i := 0; i+1 < len(b); i += 2 {
		s += uint32(binary.BigEndian.Uint16(b[i:]))
	}
	if len(b)%2 == 1 {
		s += uint32(b[len(b)-1]) << 8
	}
	for s>>16 != 0 {
		s = s&0xffff + s>>16
	}
	return ^uint16(s)
}

// echoReply turns an ICMP echo request into a reply, or returns nil.
func echoReply(p []byte) []byte {
	if len(p) < 28 || p[0]>>4 != 4 || p[9] != 1 {
		return nil
	}
	ihl := int(p[0]&0xf) * 4
	if p[ihl] != 8 {
		return nil
	}
	r := append([]byte(nil), p...)
	copy(r[12:16], p[16:20])
	copy(r[16:20], p[12:16])
	r[10], r[11] = 0, 0
	binary.BigEndian.PutUint16(r[10:], csum(r[:ihl]))
	r[ihl] = 0
	r[ihl+2], r[ihl+3] = 0, 0
	binary.BigEndian.PutUint16(r[ihl+2:], csum(r[ihl:]))
	pings.Add(1)
	return r
}

var loginOK = []byte{1, 10, 99, 0, 2, 10, 99, 0, 1, 10, 99, 0, 1}

func main() {
	flag.Parse()
	if *nServers < 1 || *nServers > len(servers) {
		log.Fatalf("-servers must be 1..%d", len(servers))
	}
	if ip := net.ParseIP(*serverIP); ip == nil || ip.To4() == nil {
		log.Fatalf("-ip %q is not an IPv4 address", *serverIP)
	}
	if *changeAfter < 0 {
		log.Fatal("-change-after must be 0 (never) or positive")
	}
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		log.Printf("api %s %s", r.URL.Path, r.URL.RawQuery)
		switch r.URL.Path {
		case "/Member/Login":
			if r.URL.Query().Get("LoginPwd") == "wrong" {
				fmt.Fprint(w, `{"Status":0,"Msg":"帳號或密碼錯誤","Data":null}`)
				return
			}
			fmt.Fprint(w, `{"Status":1,"Msg":"","Data":{"Account":123,"Token":"tok123"}}`)
		case "/Member/GetLines":
			fmt.Fprintf(w, `{"Status":1,"Msg":"","Data":[{"LineId":7,"LineName":"測試線路","LineNameEN":"Test","Servers":%s}]}`,
				serverList(0, func(server) string { return "udp,tcp" }))
		case "/Member/CheckAvailable":
			proto := "udp,tcp"
			if r.URL.Query().Get("LineServerId") == "72" {
				proto = "tcp"
			}
			code := 3 // premium
			if r.URL.Query().Get("Account") == "999" {
				code = 7 // account 999: free mode expired, to test account errors
			}
			// all servers, whatever LineServerId asks for: kmvpn must
			// filter a specified server itself (like the apps)
			fmt.Fprintf(w, `{"Status":1,"Msg":"","Data":{"Code":%d,"Value":0,"MemberIP":"1.2.3.4","Timeout":1000,"TryTimes":3,"ServerPriority":0,"Servers":%s}}`,
				code, serverList(int(first.Load()), func(server) string { return proto }))
		case "/Member/GetLeftDayAndData":
			if r.URL.Query().Get("Token") != "tok123" {
				fmt.Fprint(w, `{"Status":0,"Msg":"登入已失效，請重新登入","Data":null}`)
				return
			}
			fmt.Fprint(w, `{"Status":1,"Msg":"","Data":{"LeftDayStr":"30天","LeftDataStr":"9.53GB"}}`)
		default:
			fmt.Fprint(w, `{"Status":0,"Msg":"unknown","Data":null}`)
		}
	})
	go func() { log.Fatal(http.ListenAndServe(":18080", nil)) }()
	go func() {
		cert := tlsCert(*serverIP)
		srv := &http.Server{Addr: ":18081", TLSConfig: &tls.Config{Certificates: []tls.Certificate{cert}}}
		log.Fatal(srv.ListenAndServeTLS("", ""))
	}()
	for i := 1; i < *nServers; i++ {
		go serve(i)
	}
	serve(0)
}

func serve(idx int) {
	srv := servers[idx]
	go func() {
		ln, err := net.Listen("tcp", fmt.Sprintf(":%d", srv.tcp))
		if err != nil {
			log.Fatal(err)
		}
		for {
			c, err := ln.Accept()
			if err != nil {
				continue
			}
			go serveTCP(idx, c)
		}
	}()

	u, err := net.ListenUDP("udp", &net.UDPAddr{Port: srv.udp})
	if err != nil {
		log.Fatal(err)
	}
	buf := make([]byte, 65535)
	for {
		n, from, err := u.ReadFromUDP(buf)
		if err != nil {
			continue
		}
		b := buf[:n]
		if b[0] == 0 {
			switch b[1] {
			case 1:
				logins.Add(1)
				acct := binary.BigEndian.Uint32(b[2:6])
				log.Printf("server %d: udp login from %s account=%d type=%d token=%q n=%d", srv.id, from, acct, b[6], cstr(b[7:263]), n)
				u.WriteToUDP(append([]byte{0, 2}, loginOK...), from)
				// login retries come from the same socket: one timer for it
				// (the key is dropped when it fires, so a later login from
				// the same address arms a new one)
				key := fmt.Sprint(idx, from)
				if _, dup := udpArmed.LoadOrStore(key, true); !dup {
					askChange(idx, func() {
						udpArmed.Delete(key)
						u.WriteToUDP([]byte{0, 15}, from)
					})
				}
			case 4:
				log.Printf("server %d: udp logout from %s", srv.id, from)
			case 5:
				u.WriteToUDP(b, from)
			}
			continue
		}
		if r := echoReply(b); r != nil {
			u.WriteToUDP(r, from)
			if pings.Load()%5 == 1 {
				log.Printf("udp pings answered: %d", pings.Load())
			}
		}
	}
}

func serveTCP(idx int, c net.Conn) {
	defer c.Close()
	h := make([]byte, 4)
	for {
		if _, err := io.ReadFull(c, h); err != nil {
			return
		}
		body := make([]byte, binary.BigEndian.Uint16(h[2:]))
		if _, err := io.ReadFull(c, body); err != nil {
			return
		}
		frame := func(ver, cmd byte, p []byte) []byte {
			f := []byte{ver, cmd, 0, 0}
			binary.BigEndian.PutUint16(f[2:], uint16(len(p)))
			return append(f, p...)
		}
		if h[0] == 0 {
			switch h[1] {
			case 1:
				logins.Add(1)
				log.Printf("server %d: tcp login account=%d len=%d", servers[idx].id, binary.BigEndian.Uint32(body), len(body))
				c.Write(frame(0, 2, loginOK))
				askChange(idx, func() { c.Write(frame(0, 15, nil)) })
			case 5:
				c.Write(frame(0, 5, body))
			}
			continue
		}
		if r := echoReply(body); r != nil {
			c.Write(frame(1, 0, r))
			if pings.Load()%5 == 1 {
				log.Printf("tcp pings answered: %d", pings.Load())
			}
		}
	}
}

func cstr(b []byte) string {
	for i, c := range b {
		if c == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}

// tlsCert loads the self-signed certificate mockserver.crt/.key, or makes
// a new one for ip and 127.0.0.1 when there is none or it does not cover
// ip. It stays the same across restarts, so the VM only has to trust it once.
func tlsCert(ip string) tls.Certificate {
	if c, err := tls.LoadX509KeyPair("mockserver.crt", "mockserver.key"); err == nil && c.Leaf.VerifyHostname(ip) == nil {
		return c
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		log.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: "kmvpn mockserver"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().AddDate(10, 0, 0),
		IPAddresses:           []net.IP{net.ParseIP(ip), net.IPv4(127, 0, 0, 1)},
		BasicConstraintsValid: true,
		IsCA:                  true, // trusted as its own root in the VM's CA bundle
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		log.Fatal(err)
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		log.Fatal(err)
	}
	cb := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	kp := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb})
	if os.WriteFile("mockserver.crt", cb, 0o644) != nil || os.WriteFile("mockserver.key", kp, 0o600) != nil {
		log.Fatal("cannot write mockserver.crt/.key")
	}
	log.Printf("new certificate mockserver.crt: the VM must trust it again (docs/TESTING.md)")
	c, err := tls.X509KeyPair(cb, kp)
	if err != nil {
		log.Fatal(err)
	}
	return c
}
