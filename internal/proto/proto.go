// Package proto implements the KM VPN wire protocol, as used by the
// km-android (SocketTunnel/UdpSocket/TcpSocket) and km-ios
// (TunnelProvider/Packet) clients.
//
// UDP framing:
//
//	command: [version=0][command][payload...]
//	data:    raw IPv4 packet (first byte is 0x4X, so never 0)
//
// TCP framing (stream of frames):
//
//	[version][command][length uint16 BE][payload(length)]
//	version=0 -> command frame, version=1/command=0 -> payload is an IP packet
package proto

import (
	"encoding/binary"
	"fmt"
	"net"
)

const (
	VersionCustom byte = 0 // HV_CUSTOM: command packet
	VersionData   byte = 1 // HV_DATA: data packet (TCP only)

	MTU = 1400

	TCPHeaderLen = 4
	UDPHeaderLen = 2

	// account(4) + clientType(1) + token(256) + clientIp(128)
	LoginPayloadLen = 4 + 1 + 256 + 128
)

type Command byte

const (
	CmdLogin              Command = 1
	CmdLoginOK            Command = 2
	CmdLoginErr           Command = 3
	CmdLogout             Command = 4
	CmdTestSpeed          Command = 5
	CmdNeedRelogin        Command = 6
	CmdAccountDisabled    Command = 7
	CmdBuyTimeLimit       Command = 8
	CmdFreeTimeLimit      Command = 9
	CmdBuyDataLimit       Command = 10
	CmdFreeDataLimit      Command = 11
	CmdMustPay            Command = 12
	CmdAccountNotFound    Command = 13
	CmdAccountLimit       Command = 14
	CmdShouldChangeServer Command = 15
	CmdDebug              Command = 100
)

var commandText = map[Command]string{
	CmdLogin:              "login",
	CmdLoginOK:            "login ok",
	CmdLoginErr:           "login error",
	CmdLogout:             "logout",
	CmdTestSpeed:          "test speed",
	CmdNeedRelogin:        "need relogin",
	CmdAccountDisabled:    "帳號已被停用",
	CmdBuyTimeLimit:       "已達購買時長限制",
	CmdFreeTimeLimit:      "已達免費時長限制",
	CmdBuyDataLimit:       "已達購買流量限制",
	CmdFreeDataLimit:      "已達免費流量限制",
	CmdMustPay:            "請購買後使用",
	CmdAccountNotFound:    "帳號不存在",
	CmdAccountLimit:       "同一帳號同時使用的裝置數已達上限",
	CmdShouldChangeServer: "should change server",
	CmdDebug:              "debug",
}

func (c Command) String() string {
	if s, ok := commandText[c]; ok {
		return s
	}
	return fmt.Sprintf("command(%d)", byte(c))
}

type Result byte

const (
	ResultLoginOK            Result = 1
	ResultAccountPasswordErr Result = 2
	ResultIPConnectionLimit  Result = 3
	ResultNoFreeConnection   Result = 4
	ResultCreateTunFailed    Result = 5
	ResultEpollCtlFailed     Result = 6
	ResultAccountConnLimit   Result = 7
)

var resultText = map[Result]string{
	ResultLoginOK:            "登入成功",
	ResultAccountPasswordErr: "帳號或 token 錯誤",
	ResultIPConnectionLimit:  "IP 連線數已達上限",
	ResultNoFreeConnection:   "伺服器沒有可用連線",
	ResultCreateTunFailed:    "伺服器建立 tun 失敗",
	ResultEpollCtlFailed:     "伺服器 epoll 失敗",
	ResultAccountConnLimit:   "帳號連線數已達上限",
}

func (r Result) String() string {
	if s, ok := resultText[r]; ok {
		return s
	}
	return fmt.Sprintf("result(%d)", byte(r))
}

// Fatal reports whether retrying another server is pointless
// (the Android client force-disconnects on these).
func (r Result) Fatal() bool {
	return r == ResultAccountPasswordErr || r == ResultIPConnectionLimit || r == ResultAccountConnLimit
}

// LoginPayload builds the 389 byte login payload.
func LoginPayload(account uint32, clientType byte, token, clientIP string) []byte {
	b := make([]byte, LoginPayloadLen)
	binary.BigEndian.PutUint32(b[0:4], account)
	b[4] = clientType
	copy(b[5:5+256], token)
	copy(b[5+256:], clientIP)
	return b
}

// SpeedTestPayload builds the 4 byte sequence payload of a speed test command.
func SpeedTestPayload(seq uint32) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, seq)
	return b
}

// EncodeUDPCommand returns [0][cmd][payload].
func EncodeUDPCommand(cmd Command, payload []byte) []byte {
	b := make([]byte, UDPHeaderLen+len(payload))
	b[0] = VersionCustom
	b[1] = byte(cmd)
	copy(b[UDPHeaderLen:], payload)
	return b
}

// EncodeTCPCommand returns [0][cmd][len][payload].
func EncodeTCPCommand(cmd Command, payload []byte) []byte {
	return encodeTCP(VersionCustom, byte(cmd), payload)
}

// EncodeTCPData wraps an IP packet into a TCP data frame.
func EncodeTCPData(packet []byte) []byte {
	return encodeTCP(VersionData, 0, packet)
}

func encodeTCP(version, cmd byte, payload []byte) []byte {
	b := make([]byte, TCPHeaderLen+len(payload))
	b[0] = version
	b[1] = cmd
	binary.BigEndian.PutUint16(b[2:4], uint16(len(payload)))
	copy(b[TCPHeaderLen:], payload)
	return b
}

// Message is a decoded command coming from the server.
type Message struct {
	Command Command
	Payload []byte
}

// LoginInfo is the payload of LOGIN_OK.
type LoginInfo struct {
	Result  Result
	IP      net.IP
	DNS     net.IP
	Gateway net.IP
}

// ParseLogin decodes the payload of LOGIN_OK (13 bytes) or LOGIN_ERR (1 byte).
func (m Message) ParseLogin() (LoginInfo, error) {
	var li LoginInfo
	if len(m.Payload) < 1 {
		return li, fmt.Errorf("login payload too short: %d", len(m.Payload))
	}
	li.Result = Result(m.Payload[0])
	if m.Command != CmdLoginOK {
		return li, nil
	}
	if len(m.Payload) < 13 {
		return li, fmt.Errorf("login ok payload too short: %d", len(m.Payload))
	}
	li.IP = net.IP(append([]byte(nil), m.Payload[1:5]...))
	li.DNS = net.IP(append([]byte(nil), m.Payload[5:9]...))
	li.Gateway = net.IP(append([]byte(nil), m.Payload[9:13]...))
	return li, nil
}

// SplitUDP classifies a received UDP datagram. It returns either an IP
// packet (isData) or a command message.
func SplitUDP(b []byte) (isData bool, msg Message, err error) {
	if len(b) == 0 {
		return false, msg, fmt.Errorf("empty datagram")
	}
	if b[0] != VersionCustom {
		return true, msg, nil
	}
	if len(b) < UDPHeaderLen {
		return false, msg, fmt.Errorf("short command datagram")
	}
	return false, Message{Command: Command(b[1]), Payload: b[UDPHeaderLen:]}, nil
}

// TCPHeader is the 4 byte TCP frame header.
type TCPHeader struct {
	Version byte
	Command byte
	Length  uint16
}

func ParseTCPHeader(b []byte) TCPHeader {
	return TCPHeader{Version: b[0], Command: b[1], Length: binary.BigEndian.Uint16(b[2:4])}
}
