#!/bin/sh
# Check the kill switch / DNS redirect / IPv6 block rules in a real Linux kernel, with
# network namespaces standing in for a LAN device, the router, the WAN and
# the VPN server. Needs root, iproute2, nftables, ping and python3.
#
#   go build -o /tmp/kmvpn ./cmd/kmvpn && sudo scripts/test-guard-netns.sh /tmp/kmvpn
#
# KMVPN_FW=iptables tests the iptables backend instead (firewall.go; needs
# iptables, ip6tables, ipset): "kmvpn guard up" loads the rules, the way
# kmvpn does on routers without nftables sets / nat (DECISIONS D4h).
#
#   km-lan (10.9.0.2) --br-lan-- km-rt --wan--    km-wan (8.8.8.8, 1.0.1.1)
#                                      --kmvpn0-- km-vpn (8.8.8.8, 1.0.1.1)
#
# 1.0.1.1 is in the mainland China list, 8.8.8.8 is not. "Tunnel up" puts
# the same routes on kmvpn0 that kmvpn does (global: 0/1 + 128/1, smart: the
# China networks); "tunnel down" removes them, like a lost connection.
# IPv6: km-lan fd09::2 / 2001:db8:9::2, km-wan 2001:db8:1::2 (the tunnel
# never carries IPv6, like the real one).
set -u
FW=${KMVPN_FW:-nft}
KMVPN=${1:?usage: $0 <kmvpn binary built for this machine>}
KMVPN=$(cd "$(dirname "$KMVPN")" && pwd)/$(basename "$KMVPN")
ROOT=$(cd "$(dirname "$0")/.." && pwd)
WORK=""
fail=0

cleanup() {
	for n in km-lan km-rt km-wan km-vpn; do
		ip netns pids $n 2>/dev/null | xargs -r kill 2>/dev/null # the UDP servers
		ip netns del $n 2>/dev/null
	done
	[ -z "$WORK" ] || rm -rf "$WORK"
}
trap cleanup EXIT
cleanup 2>/dev/null # leftovers of an interrupted run
WORK=$(mktemp -d)

nsx() { ns=$1; shift; ip netns exec "$ns" "$@"; }

for n in km-lan km-rt km-wan km-vpn; do ip netns add $n; nsx $n ip link set lo up; done
ip link add eth0 netns km-lan type veth peer name br-lan netns km-rt
ip link add wan netns km-rt type veth peer name wan netns km-wan
nsx km-lan ip addr add 10.9.0.2/24 dev eth0
nsx km-lan ip link set eth0 up
nsx km-lan ip route add default via 10.9.0.1
nsx km-rt ip addr add 10.9.0.1/24 dev br-lan
nsx km-rt ip addr add 172.31.0.1/24 dev wan
nsx km-rt ip link set br-lan up
nsx km-rt ip link set wan up
nsx km-rt ip route add default via 172.31.0.2
nsx km-rt sysctl -qw net.ipv4.ip_forward=1
nsx km-wan ip addr add 172.31.0.2/24 dev wan
nsx km-wan ip link set wan up
nsx km-wan ip route add 10.9.0.0/24 via 172.31.0.1
# IPv6 (nodad: usable at once)
nsx km-lan ip addr add 2001:db8:9::2/64 dev eth0 nodad
nsx km-lan ip addr add fd09::2/64 dev eth0 nodad
nsx km-lan ip -6 route add default via 2001:db8:9::1
nsx km-rt ip addr add 2001:db8:9::1/64 dev br-lan nodad
nsx km-rt ip addr add fd09::1/64 dev br-lan nodad
nsx km-rt ip addr add 2001:db8:31::1/64 dev wan nodad
nsx km-rt ip -6 route add default via 2001:db8:31::2
nsx km-rt sysctl -qw net.ipv6.conf.all.forwarding=1
nsx km-wan ip addr add 2001:db8:31::2/64 dev wan nodad
nsx km-wan ip addr add 2001:db8:1::2/128 dev lo nodad
nsx km-wan ip -6 route add 2001:db8:9::/64 via 2001:db8:31::1
# the link-local addresses still go through DAD (about 1-2 s) and the first
# neighbour discovery can cost a single 1 s ping: wait for the plain IPv6
# path (no rules loaded yet) before testing
for i in $(seq 1 20); do
	nsx km-lan ping -c1 -W1 2001:db8:1::2 >/dev/null 2>&1 && break
	sleep 0.25
done
for n in km-wan km-vpn; do
	nsx $n ip addr add 8.8.8.8/32 dev lo
	nsx $n ip addr add 1.0.1.1/32 dev lo
done

# UDP servers that answer with their own name
cat > "$WORK/udp.py" <<'EOF'
import socket, sys
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
s.bind((sys.argv[1], int(sys.argv[2])))
while True:
    d, a = s.recvfrom(512)
    s.sendto(sys.argv[3].encode(), a)
EOF
cat > "$WORK/ask.py" <<'EOF'
import socket, sys
s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
s.settimeout(1)
try:
    s.sendto(b"?", (sys.argv[1], int(sys.argv[2])))
    print(s.recv(512).decode())
except socket.timeout:
    print("timeout")
except OSError as e:
    print("blocked")
EOF
# bound to each address, not 0.0.0.0: the answer must come from the address
# asked, or NAT (the NTP masquerade) cannot match it
for p in 53 123; do
	for a in 8.8.8.8 1.0.1.1; do
		nsx km-wan python3 "$WORK/udp.py" $a $p wan >/dev/null 2>&1 &
		nsx km-vpn python3 "$WORK/udp.py" $a $p vpn >/dev/null 2>&1 &
	done
done
nsx km-rt python3 "$WORK/udp.py" 10.9.0.1 53 router >/dev/null 2>&1 &
sleep 1

tunnel_up() { # $1 = global|smart
	ip link add kmvpn0 netns km-rt type veth peer name kmvpn0 netns km-vpn
	nsx km-rt ip addr add 10.8.0.2/24 dev kmvpn0
	nsx km-rt ip link set kmvpn0 up
	nsx km-vpn ip addr add 10.8.0.1/24 dev kmvpn0
	nsx km-vpn ip link set kmvpn0 up
	nsx km-vpn ip route add 10.9.0.0/24 via 10.8.0.2
	if [ "$1" = global ]; then
		nsx km-rt ip route add 0.0.0.0/1 dev kmvpn0
		nsx km-rt ip route add 128.0.0.0/1 dev kmvpn0
	else
		nsx km-rt ip route add 1.0.1.0/24 dev kmvpn0
	fi
}
tunnel_down() { nsx km-rt ip link del kmvpn0 2>/dev/null; }

load() { # mode kill_switch dns_redirect [block_ipv6]
	cat > "$WORK/cfg.json" <<EOF
{"account":1,"token":"t","mode":"$1","kill_switch":$2,"dns_redirect":$3,"block_ipv6":${4:-false},"ntp_direct":true,
 "lan_devices":["br-lan"],"cn_route_file":"$ROOT/openwrt/kmvpn/files/usr/share/kmvpn/cn_ip.txt","fw_backend":"$FW"}
EOF
	if [ "$FW" = iptables ]; then
		# replaces what the previous load put there, like kmvpn
		nsx km-rt "$KMVPN" guard up -c "$WORK/cfg.json" >/dev/null || { echo "kmvpn guard up failed"; exit 1; }
	else
		nsx km-rt nft delete table ip kmvpn_guard 2>/dev/null
		nsx km-rt nft delete table ip6 kmvpn_guard6 2>/dev/null
		"$KMVPN" rules -c "$WORK/cfg.json" > "$WORK/rules.nft" || { echo "kmvpn rules failed"; exit 1; }
		grep -qv '^#' "$WORK/rules.nft" && nsx km-rt nft -f "$WORK/rules.nft"
	fi
	echo "== [$FW] mode=$1 kill_switch=$2 dns_redirect=$3 block_ipv6=${4:-false}"
}

expect_ping() { # ns target ok|blocked what
	if nsx "$1" ping -c1 -W1 "$2" >/dev/null 2>&1; then got=ok; else got=blocked; fi
	if [ "$got" = "$3" ]; then echo "  pass: $4 -> $got"; else echo "  FAIL: $4 -> $got (want $3)"; fail=1; fi
}
expect_udp() { # target port answer what
	got=$(nsx km-lan python3 "$WORK/ask.py" "$1" "$2")
	if [ "$got" = "$3" ]; then echo "  pass: $4 -> $got"; else echo "  FAIL: $4 -> $got (want $3)"; fail=1; fi
}

load global true false
expect_ping km-lan 8.8.8.8 blocked "斷線：區網 -> 國外 IP"
expect_ping km-lan 1.0.1.1 blocked "斷線：區網 -> 大陸 IP"
expect_ping km-lan 172.31.0.2 ok "斷線：區網 -> WAN 端私有位址（數據機等）"
expect_udp 8.8.8.8 123 wan "斷線：區網 NTP 直接走 WAN"
expect_ping km-rt 8.8.8.8 ok "斷線：路由器自己的連線"
tunnel_up global
expect_ping km-lan 8.8.8.8 ok "連線：區網 -> 國外 IP（走 VPN）"
expect_ping km-lan 1.0.1.1 ok "連線：區網 -> 大陸 IP（走 VPN）"
expect_udp 1.0.1.1 53 vpn "連線：區網 UDP 走 VPN"
tunnel_down
expect_ping km-lan 1.0.1.1 blocked "再次斷線：區網 -> 大陸 IP"

load smart true false
expect_ping km-lan 8.8.8.8 ok "斷線：區網 -> 國外 IP（智能模式本來就直連）"
expect_ping km-lan 1.0.1.1 blocked "斷線：區網 -> 大陸 IP"
tunnel_up smart
expect_ping km-lan 1.0.1.1 ok "連線：區網 -> 大陸 IP（走 VPN）"
expect_udp 1.0.1.1 53 vpn "連線：大陸 IP 的 UDP 走 VPN"
expect_udp 8.8.8.8 53 wan "連線：國外 IP 的 UDP 直連"
tunnel_down

load global false false
expect_ping km-lan 1.0.1.1 ok "kill switch 關閉：斷線時流量改走 WAN（舊行為）"

load global false true
expect_udp 8.8.8.8 53 router "強制區網 DNS：問 8.8.8.8 改由路由器回答"
expect_ping km-lan 8.8.8.8 ok "強制區網 DNS：其他流量不受影響"

load global true true
expect_udp 8.8.8.8 53 router "kill switch + 強制 DNS：斷線時 DNS 仍由路由器回答"
expect_udp 1.0.1.1 123 wan "kill switch + 強制 DNS：NTP 仍可用"

load global false false false
expect_ping km-lan 2001:db8:1::2 ok "IPv6 不擋：區網 IPv6 直接走 WAN（繞過 VPN）"

load global true false true
expect_ping km-lan 2001:db8:1::2 blocked "擋住 IPv6：區網 -> 外部 IPv6"
expect_ping km-lan fd09::1 ok "擋住 IPv6：區網內部 IPv6（ULA）"
expect_ping km-rt 2001:db8:1::2 ok "擋住 IPv6：路由器自己的 IPv6"
expect_ping km-lan 8.8.8.8 blocked "擋住 IPv6 + kill switch：IPv4 仍由 kill switch 處理"
tunnel_up global
expect_ping km-lan 8.8.8.8 ok "擋住 IPv6，連線中：區網 IPv4 走 VPN"
expect_ping km-lan 2001:db8:1::2 blocked "擋住 IPv6，連線中：區網 IPv6 仍被擋"
tunnel_down

load smart true false true
expect_ping km-lan 2001:db8:1::2 blocked "智能模式也擋住 IPv6"
load smart true false false
expect_ping km-lan 2001:db8:1::2 ok "智能模式 IPv6 不擋：照常直連"

if [ "$FW" = iptables ]; then
	# loaded twice: one jump, not two
	load global true true true
	load global true true true
	n=$(nsx km-rt iptables -S FORWARD | grep -c -- '-j kmvpn_guard')
	[ "$n" = 1 ] && echo "  pass: 重複載入：FORWARD 只有一條 jump" || { echo "  FAIL: $n jumps in FORWARD"; fail=1; }
	# fw3 reload drops the jumps; kmvpn (fw-restore, 10 s check) puts them back
	nsx km-rt iptables -D FORWARD -i br-lan -j kmvpn_guard
	nsx km-rt iptables -t nat -D PREROUTING -i br-lan -j kmvpn_dns
	nsx km-rt ip6tables -D FORWARD -i br-lan -j kmvpn_guard
	expect_ping km-lan 8.8.8.8 ok "模擬 fw3 清掉 jump：補回前沒擋"
	nsx km-rt "$KMVPN" guard up -c "$WORK/cfg.json" >/dev/null
	expect_ping km-lan 8.8.8.8 blocked "補回 jump 後：區網 -> 國外 IP"
	expect_ping km-lan 2001:db8:1::2 blocked "補回 jump 後：區網 -> 外部 IPv6"
	expect_udp 8.8.8.8 53 router "補回 jump 後：強制區網 DNS"
	# a flushed chain is refilled too
	nsx km-rt iptables -F kmvpn_guard
	nsx km-rt "$KMVPN" guard up -c "$WORK/cfg.json" >/dev/null
	expect_ping km-lan 8.8.8.8 blocked "chain 被清空後補回：區網 -> 國外 IP"
fi

# NTP direct while connected: kmvpn's mark / masquerade rules, and the
# policy route the way kmvpn adds it (ntp.go)
load global true false
nsx km-rt "$KMVPN" guard up -ntp-wan wan -c "$WORK/cfg.json" >/dev/null || { echo "kmvpn guard up -ntp-wan failed"; exit 1; }
nsx km-rt ip rule add fwmark 0x10000000/0x10000000 lookup 7123 priority 7123
nsx km-rt ip route add default via 172.31.0.2 dev wan table 7123
tunnel_up global
expect_udp 8.8.8.8 123 wan "NTP 直連，連線中：區網 NTP 走 WAN"
expect_udp 8.8.8.8 53 vpn "NTP 直連，連線中：區網其他 UDP 仍走 VPN"
got=$(nsx km-rt python3 "$WORK/ask.py" 8.8.8.8 123)
if [ "$got" = wan ]; then echo "  pass: NTP 直連，連線中：路由器自己的 NTP 走 WAN（masquerade） -> $got"; else echo "  FAIL: 路由器自己的 NTP -> $got (want wan)"; fail=1; fi
tunnel_down
nsx km-rt ip rule del priority 7123
nsx km-rt ip route flush table 7123
nsx km-rt "$KMVPN" guard down -c "$WORK/cfg.json" >/dev/null

load global false false false
if [ "$FW" = iptables ]; then
	for t in iptables ip6tables; do
		nsx km-rt $t-save | grep -q kmvpn_ && { echo "  FAIL: $t rules left behind"; nsx km-rt $t-save | grep kmvpn_; fail=1; }
	done
	nsx km-rt ipset list -n | grep -q kmvpn_ && { echo "  FAIL: ipset left behind"; fail=1; }
else
	nsx km-rt nft list table ip kmvpn_guard >/dev/null 2>&1 && { echo "  FAIL: table left behind"; fail=1; }
	nsx km-rt nft list table ip6 kmvpn_guard6 >/dev/null 2>&1 && { echo "  FAIL: ip6 table left behind"; fail=1; }
fi

[ $fail = 0 ] && echo "ALL PASSED" || echo "SOME TESTS FAILED"
exit $fail
