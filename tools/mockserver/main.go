// mockserver is a fake KM API + VPN server for testing kmvpn without a real
// account. It answers the API, logs in any account, echoes TEST_SPEED and
// answers ICMP echo (ping) inside the tunnel. Every other packet is dropped.
//
//	go run ./tools/mockserver
//
// API on :18080, VPN on udp :18443 and tcp :18444. The servers it hands out
// point at 10.0.2.2, the host as seen from a QEMU user-network VM.
package main

import (
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"sync/atomic"
)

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
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		log.Printf("api %s %s", r.URL.Path, r.URL.RawQuery)
		switch r.URL.Path {
		case "/Member/Login":
			fmt.Fprint(w, `{"Status":1,"Msg":"","Data":{"Account":123,"Token":"tok123"}}`)
		case "/Member/GetLines":
			fmt.Fprint(w, `{"Status":1,"Msg":"","Data":[{"LineId":7,"LineName":"測試線路","LineNameEN":"Test","Servers":[{"LineServerId":71,"ServerName":"測試伺服器","ServerIP":"10.0.2.2","UdpPort":18443,"TcpPort":18444,"ProtocolPriority":"udp,tcp"}]}]}`)
		case "/Member/CheckAvailable":
			proto := "udp,tcp"
			if r.URL.Query().Get("LineServerId") == "72" {
				proto = "tcp"
			}
			code := 3 // premium
			if r.URL.Query().Get("Account") == "999" {
				code = 7 // account 999: free mode expired, to test account errors
			}
			fmt.Fprintf(w, `{"Status":1,"Msg":"","Data":{"Code":%d,"Value":0,"MemberIP":"1.2.3.4","Timeout":1000,"TryTimes":3,"ServerPriority":0,"Servers":[{"LineServerId":71,"ServerName":"測試伺服器","ServerIP":"10.0.2.2","UdpPort":18443,"TcpPort":18444,"ProtocolPriority":"%s"}]}}`, code, proto)
		default:
			fmt.Fprint(w, `{"Status":0,"Msg":"unknown","Data":null}`)
		}
	})
	go func() { log.Fatal(http.ListenAndServe(":18080", nil)) }()

	go func() {
		ln, err := net.Listen("tcp", ":18444")
		if err != nil {
			log.Fatal(err)
		}
		for {
			c, err := ln.Accept()
			if err != nil {
				continue
			}
			go serveTCP(c)
		}
	}()

	u, err := net.ListenUDP("udp", &net.UDPAddr{Port: 18443})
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
				log.Printf("udp login from %s account=%d type=%d token=%q n=%d", from, acct, b[6], cstr(b[7:263]), n)
				u.WriteToUDP(append([]byte{0, 2}, loginOK...), from)
			case 4:
				log.Printf("udp logout from %s", from)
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

func serveTCP(c net.Conn) {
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
				log.Printf("tcp login account=%d len=%d", binary.BigEndian.Uint32(body), len(body))
				c.Write(frame(0, 2, loginOK))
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
