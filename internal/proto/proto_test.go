package proto

import (
	"bytes"
	"testing"
)

func TestLoginPayload(t *testing.T) {
	p := LoginPayload(0x01020304, 2, "tok", "1.2.3.4")
	if len(p) != 389 {
		t.Fatalf("len=%d", len(p))
	}
	if !bytes.Equal(p[:5], []byte{1, 2, 3, 4, 2}) {
		t.Fatalf("head=%v", p[:5])
	}
	if string(p[5:8]) != "tok" || p[8] != 0 {
		t.Fatalf("token field wrong")
	}
	if string(p[261:268]) != "1.2.3.4" || p[268] != 0 {
		t.Fatalf("ip field wrong")
	}
}

func TestUDPCommand(t *testing.T) {
	b := EncodeUDPCommand(CmdLogin, LoginPayload(1, 2, "t", ""))
	if len(b) != 391 || b[0] != 0 || b[1] != 1 {
		t.Fatalf("bad udp login: %v", b[:4])
	}
	if b := EncodeUDPCommand(CmdLogout, nil); !bytes.Equal(b, []byte{0, 4}) {
		t.Fatalf("logout=%v", b)
	}
}

func TestTCPFrames(t *testing.T) {
	b := EncodeTCPCommand(CmdLogin, make([]byte, LoginPayloadLen))
	if !bytes.Equal(b[:4], []byte{0, 1, 0x01, 0x85}) || len(b) != 393 {
		t.Fatalf("tcp login header=%v len=%d", b[:4], len(b))
	}
	d := EncodeTCPData([]byte{0x45, 0, 0, 20})
	h := ParseTCPHeader(d)
	if h.Version != VersionData || h.Command != 0 || h.Length != 4 {
		t.Fatalf("data header=%+v", h)
	}
}

func TestParseLoginOK(t *testing.T) {
	dg := []byte{0, 2, 1, 10, 8, 0, 5, 8, 8, 8, 8, 10, 8, 0, 1}
	isData, msg, err := SplitUDP(dg)
	if err != nil || isData || msg.Command != CmdLoginOK {
		t.Fatalf("split: %v %v %v", isData, msg, err)
	}
	li, err := msg.ParseLogin()
	if err != nil {
		t.Fatal(err)
	}
	if li.Result != ResultLoginOK || li.IP.String() != "10.8.0.5" || li.DNS.String() != "8.8.8.8" || li.Gateway.String() != "10.8.0.1" {
		t.Fatalf("login=%+v", li)
	}
}

func TestSplitData(t *testing.T) {
	isData, _, err := SplitUDP([]byte{0x45, 0, 0, 0})
	if err != nil || !isData {
		t.Fatal("expected data")
	}
}
