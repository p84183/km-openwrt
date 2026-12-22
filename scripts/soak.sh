#!/bin/sh
# Stability ("soak") testing for kmvpn, run from the Mac. Nothing is stored on the router.
#
#   scripts/soak.sh collect    TARGET   every 60s record kmvpn memory/CPU/fds/reconnects to a CSV
#   scripts/soak.sh disconnect TARGET   every 5 min block the VPN server for 30s, record recovery time
#   scripts/soak.sh unblock    TARGET   remove the block now (if disconnect was killed mid-block)
#
# TARGET: vm25 / vm24 (scripts/vm.sh virtual machine) or user@host[:port] (a real router).
# CSVs go to $SOAK_DIR (default ~/git/km-openwrt-soak)/<target>/<date>.csv and <date>-events.csv,
# one file per day; running again the next day just starts/appends to that day's file.
# Settings: INTERVAL=60 (collect), EVERY=300 BLOCK=30 (disconnect). Summary: scripts/soak-report.py
set -u

cmd=${1:-} target=${2:-}
[ -n "$cmd" ] && [ -n "$target" ] || { sed -n '2,13p' "$0"; exit 2; }

SOAK_DIR=${SOAK_DIR:-$HOME/git/km-openwrt-soak}
INTERVAL=${INTERVAL:-60}
EVERY=${EVERY:-300}
BLOCK=${BLOCK:-30}

case "$target" in
vm24) host=root@127.0.0.1 port=2222 ;;
vm25) host=root@127.0.0.1 port=2223 ;;
*:*) host=${target%:*} port=${target##*:} ;;
*) host=$target port=22 ;;
esac
label=$(printf '%s' "$target" | tr -c 'A-Za-z0-9._-' '_')
dir=$SOAK_DIR/$label
mkdir -p "$dir"

rssh() {
	ssh -p "$port" -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o LogLevel=ERROR \
		-o ConnectTimeout=10 -o ServerAliveInterval=10 -o ServerAliveCountMax=3 -o BatchMode=yes \
		"$host" "$@"
}

now() { date '+%Y-%m-%dT%H:%M:%S'; }
today() { date '+%Y-%m-%d'; }

# appendcsv FILE HEADER ROW: write the header only when the file is new (so restarting resumes)
appendcsv() {
	[ -s "$1" ] || printf '%s\n' "$2" >"$1"
	printf '%s\n' "$3" >>"$1"
}

# One sample, printed by the router as a single CSV line (busybox sh + jsonfilter, both standard on OpenWrt).
# shellcheck disable=SC2016
SAMPLE='
pid=
for p in $(pidof kmvpn); do
	tr "\0" " " </proc/$p/cmdline 2>/dev/null | grep -q " run" && { pid=$p; break; }
done
rss= thr= cpu= fds=
if [ -n "$pid" ]; then
	rss=$(awk "/^VmRSS/{print \$2}" /proc/$pid/status)
	thr=$(awk "/^Threads/{print \$2}" /proc/$pid/status)
	cpu=$(awk "{printf \"%.2f\", (\$14+\$15)/100}" /proc/$pid/stat)
	fds=$(ls /proc/$pid/fd | wc -l)
fi
st=$(kmvpn status 2>/dev/null)
j() { echo "$st" | jsonfilter -e "@.$1" 2>/dev/null; }
echo "$pid,$rss,$cpu,$fds,$thr,$(j goroutines),$(j heap_kb),$(j state),$(j reconnects),$(j rx_bytes),$(j tx_bytes),$(awk "/^MemAvailable/{print \$2}" /proc/meminfo),$(cut -d" " -f1 /proc/loadavg),$(cut -d" " -f1 /proc/uptime)"
'
HEADER=time,pid,rss_kb,cpu_sec,fds,threads,goroutines,heap_kb,state,reconnects,rx_bytes,tx_bytes,mem_avail_kb,load1,uptime_sec

collect() {
	echo ">> recording every ${INTERVAL}s to $dir/<date>.csv (Ctrl+C to stop)"
	while :; do
		start=$(date +%s)
		row=$(rssh "$SAMPLE" </dev/null 2>/dev/null | tail -1)
		case "$row" in
		*,*,*,*,*,*,*,*,*,*,*,*,*,*) ;;
		*) row=",,,,,,,unreachable,,,,,," ;; # router off / ssh failed: keep a row so the gap is visible
		esac
		appendcsv "$dir/$(today).csv" "$HEADER" "$(now),$row"
		echo "$(now) $row"
		left=$((INTERVAL - ($(date +%s) - start)))
		[ "$left" -gt 0 ] && sleep "$left"
	done
}

# Runs on the router: drop the packets it sends to the VPN server for BLOCK seconds, on every port, so
# kmvpn cannot just switch between UDP and TCP. Then wait until kmvpn reports "connected" again and
# print how long that took. TCP replies from the router's own services still pass: with the mock
# server, ssh and LuCI come from that same IP. kmvpn itself uses UDP or a TCP port from 32768 up, so
# it stays blocked even when conntrack takes a late server packet for a new incoming connection.
# The router removes the block by itself even if this ssh connection dies, so it can never stay blocked.
# shellcheck disable=SC2016
BLOCKER='
ip=$1 secs=$2
nft delete table inet kmvpn_soak 2>/dev/null
# a file, not "nft -f -": OpenWrt 19.07 has no /dev/stdin
cat > /tmp/kmvpn_soak.nft <<EOF
table inet kmvpn_soak {
	chain out {
		type filter hook output priority 0; policy accept;
		tcp sport < 32768 ct direction reply accept
		ip daddr $ip drop
	}
}
EOF
nft -f /tmp/kmvpn_soak.nft || exit 1
rm -f /tmp/kmvpn_soak.nft
(sleep $secs; nft delete table inet kmvpn_soak 2>/dev/null) </dev/null >/dev/null 2>&1 &
sleep $secs
while nft list table inet kmvpn_soak >/dev/null 2>&1; do sleep 1; done
t=0 st=
while [ $t -lt 300 ]; do
	st=$(kmvpn status 2>/dev/null | jsonfilter -e @.state 2>/dev/null)
	[ "$st" = connected ] && break
	sleep 1; t=$((t+1))
done
echo "$t,$st"
'
EVHEADER=time,server_ip,server_port,protocol,block_sec,recover_sec,result

unblock() { rssh </dev/null 'nft delete table inet kmvpn_soak 2>/dev/null; true'; }

disconnect() {
	trap 'echo; echo ">> removing block"; unblock; exit 0' INT TERM
	unblock 2>/dev/null
	echo ">> every ${EVERY}s block the VPN server for ${BLOCK}s; results in $dir/<date>-events.csv (Ctrl+C to stop)"
	while :; do
		start=$(date +%s)
		info=$(rssh </dev/null 'kmvpn status | jsonfilter -e @.state -e @.server_ip -e @.server_port -e @.protocol' 2>/dev/null | tr '\n' ' ')
		# shellcheck disable=SC2086
		set -- $info
		ev="$(today)-events.csv"
		if [ "${1:-}" != connected ] || [ $# -lt 4 ]; then
			row="$(now),,,,$BLOCK,,skipped:${1:-unreachable}"
		else
			ip=$2 sport=$3 proto=$4
			case "$ip$sport" in *[!0-9.]*) echo "unexpected status: $info" >&2; exit 1 ;; esac
			echo "$(now) blocking $proto $ip:$sport for ${BLOCK}s"
			t0=$(now)
			res=$(printf '%s\n' "$BLOCKER" | rssh "sh -s $ip $BLOCK" 2>/dev/null | tail -1)
			rec=${res%%,*} st=${res#*,}
			if [ "$st" = connected ]; then result=ok; else result="fail:${st:-ssh}"; rec=; fi
			row="$t0,$ip,$sport,$proto,$BLOCK,$rec,$result"
		fi
		appendcsv "$dir/$ev" "$EVHEADER" "$row"
		echo "$(now) $row"
		left=$((EVERY - ($(date +%s) - start)))
		[ "$left" -gt 0 ] && sleep "$left"
	done
}

case "$cmd" in
collect) collect ;;
disconnect) disconnect ;;
unblock) unblock && echo "block removed" ;;
*) sed -n '2,13p' "$0"; exit 2 ;;
esac
