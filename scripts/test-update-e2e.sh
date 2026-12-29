#!/bin/sh
# The built packages, installed on real OpenWrt (docker openwrt/rootfs with
# procd), can update themselves again: the LuCI way (ubus file exec) of
# "kmvpn-upgrade check", then "kmvpn-upgrade -f" from a local HTTPS feed,
# keeping the auto-update cron entry. 0.4.1 installed fine but could never
# update again (DECISIONS D6n, D6o); only this kind of test sees that.
# Then an update to a broken version (no kmvpn-upgrade, kmvpn that only
# says its version) must put the kept old version back (D6p), with the
# VPN and its kill switch on, without waiting out the whole handoff.
#   scripts/test-update-e2e.sh        (after build.sh x86_64 + mkfeed.sh;
#                                      APK=<apk-tools v3> also tests 25.12)
# Unsigned PR builds are fine: the feed copy is re-signed with throwaway
# keys, which replace the pinned keys inside the container.
# A hang must become a diagnosable failure, not a silent wait: main run
# 52254003482 attempt 1 sat 23 minutes after the ipk stage with no output
# at all (the apk image pull inside "docker create", a wedged feed
# server, apk/postinst and kmvpn-upgrade were all unbounded and
# invisible). Every stage now says where it is and every command that
# can block has a bound far past its normal time; on a timeout the
# container state is dumped. The assertions are unchanged.
set -eu
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
net=kmvpn-e2e-$$
srv=
step() { echo "== $*"; }
# tout secs cmd...: the host's timeout(1) when there is one (CI), plain
# otherwise, so a wedged docker cannot hold the job either
if command -v timeout >/dev/null 2>&1; then
	tout() { _s=$1; shift; timeout -k 5 "$_s" "$@"; }
elif command -v gtimeout >/dev/null 2>&1; then
	tout() { _s=$1; shift; gtimeout -k 5 "$_s" "$@"; }
else
	tout() { shift; "$@"; }
fi
cleanup() {
	[ -z "$srv" ] || kill "$srv" 2>/dev/null
	tout 30 docker rm -f "$net-24" "$net-25" >/dev/null 2>&1
	tout 30 docker network rm "$net" >/dev/null 2>&1
	rm -rf "$tmp"
}
trap cleanup EXIT

step "signed feed copy + broken 99.0.0 feed"
# feed copy, re-signed with throwaway keys
f=$tmp/www/f
mkdir -p "$f"
cp dist/feed/VERSION "$f/"
dist/opkgfeed keygen -out "$tmp" >/dev/null
openssl ecparam -name prime256v1 -genkey -noout -out "$tmp/apk.key"
openssl ec -in "$tmp/apk.key" -pubout -out "$tmp/apk.pem" 2>/dev/null
sign() { # dir pm
	if [ $2 = ipk ]; then
		dist/opkgfeed index "$1" && dist/opkgfeed sign -key "$tmp/km-openwrt.usign.key" "$1/Packages"
	else
		for p in "$1"/*.apk "$1"/packages.adb; do
			[ -f "$p" ] || continue
			"$APK" adbsign --allow-untrusted --reset-signatures --sign-key "$tmp/apk.key" "$p"
		done
	fi
	rm -f "$1/files.txt" && (cd "$1" && sha256sum -- *) > "$tmp/files.txt" && mv "$tmp/files.txt" "$1/files.txt"
}
for d in ipk apk; do
	[ -d "dist/feed/$d/x86_64" ] || continue
	mkdir -p "$f/$d" && cp -r "dist/feed/$d/x86_64" "$f/$d/"
	sign "$f/$d/x86_64" $d
done
# the broken update: feed b, version 99.0.0, kmvpn only
b=$tmp/www/b
mkdir -p "$b/ipk/x86_64" "$b/apk/x86_64" "$tmp/broken/usr/bin"
echo 99.0.0 > "$b/VERSION"
printf '#!/bin/sh\n[ "$1" = version ] && echo 99.0.0\n' > "$tmp/broken/usr/bin/kmvpn"
chmod 755 "$tmp/broken/usr/bin/kmvpn"
# a real release's post-upgrade restarts kmvpn; the broken one cannot start
# it again (opkg: the old prerm stops it)
printf '#!/bin/sh\nkillall kmvpn 2>/dev/null\nexit 0\n' > "$tmp/stop.sh"
go run ./tools/mkipk -name kmvpn -version 99.0.0 -arch x86_64 -out "$b/ipk/x86_64/kmvpn_99.0.0_x86_64.ipk" \
	"$tmp/broken/usr/bin/kmvpn:/usr/bin/kmvpn" >/dev/null
sign "$b/ipk/x86_64" ipk
if [ -n "${APK:-}" ]; then
	"$APK" mkpkg --info name:kmvpn --info version:99.0.0-r0 --info arch:noarch \
		--script "post-upgrade:$tmp/stop.sh" --files "$tmp/broken" --output "$b/apk/x86_64/kmvpn-99.0.0-r0.apk"
	sign "$b/apk/x86_64" apk
fi
# repo r, like the official one on a day it has news: luci-base 99, listed
# but not downloadable, and kmvpn-newdep 1; feed d, version 99.0.2 (also
# broken), needs kmvpn-newdep. The update must not take luci-base along,
# and must still install a dependency it really needs.
r=$tmp/www/r d=$tmp/www/d
mkdir -p "$r/ipk" "$r/apk" "$d/ipk/x86_64" "$d/apk/x86_64" "$tmp/nd/usr/share" "$tmp/empty" "$tmp/rkeys"
echo 99.0.2 > "$d/VERSION"
echo nd > "$tmp/nd/usr/share/kmvpn-newdep"
sed -i 's/99.0.0/99.0.2/' "$tmp/broken/usr/bin/kmvpn"
go run ./tools/mkipk -name kmvpn-newdep -version 1 -arch x86_64 -out "$r/ipk/kmvpn-newdep_1_x86_64.ipk" \
	"$tmp/nd/usr/share/kmvpn-newdep:/usr/share/kmvpn-newdep" >/dev/null
go run ./tools/mkipk -name luci-base -version 99 -out "$r/ipk/luci-base_99_all.ipk" \
	"$tmp/nd/usr/share/kmvpn-newdep:/usr/share/luci-base-99" >/dev/null
dist/opkgfeed index "$r/ipk" && rm "$r/ipk/luci-base_99_all.ipk"
go run ./tools/mkipk -name kmvpn -version 99.0.2 -arch x86_64 -depends kmvpn-newdep \
	-out "$d/ipk/x86_64/kmvpn_99.0.2_x86_64.ipk" "$tmp/broken/usr/bin/kmvpn:/usr/bin/kmvpn" >/dev/null
sign "$d/ipk/x86_64" ipk
if [ -n "${APK:-}" ]; then
	"$APK" mkpkg --info name:kmvpn-newdep --info version:1-r0 --info arch:noarch \
		--files "$tmp/nd" --output "$r/apk/kmvpn-newdep-1-r0.apk"
	"$APK" mkpkg --info name:luci-base --info version:99-r0 --info arch:noarch \
		--files "$tmp/empty" --output "$r/apk/luci-base-99-r0.apk"
	sign "$r/apk" apk && rm "$r/apk/files.txt"
	cp "$tmp/apk.pem" "$tmp/rkeys/"
	"$APK" mkndx --keys-dir "$tmp/rkeys" --sign-key "$tmp/apk.key" --output "$r/apk/packages.adb" "$r"/apk/*.apk
	rm "$r/apk/luci-base-99-r0.apk"
	"$APK" mkpkg --info name:kmvpn --info version:99.0.2-r0 --info arch:noarch --info depends:kmvpn-newdep \
		--script "post-upgrade:$tmp/stop.sh" --files "$tmp/broken" --output "$d/apk/x86_64/kmvpn-99.0.2-r0.apk"
	sign "$d/apk/x86_64" apk
fi

step "docker network + local HTTPS feed server"
tout 60 docker network create --subnet 172.30.99.0/24 "$net" >/dev/null
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 -subj /CN=e2e \
	-addext subjectAltName=IP:172.30.99.1 -keyout "$tmp/tls.key" -out "$tmp/tls.pem" 2>/dev/null
python3 - "$tmp" <<'PY' &
import http.server, ssl, sys, functools
t = sys.argv[1]
class H(http.server.SimpleHTTPRequestHandler):
    def log_message(self, *a): pass
h = functools.partial(H, directory=t + "/www")
# threading: one stalled TLS handshake or keep-alive on a single-threaded
# server blocks every later feed request, and the feed client waits up
# to 5 minutes per file, so one wedge stacks into tens of minutes
s = http.server.ThreadingHTTPServer(("172.30.99.1", 18090), h)
c = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER); c.load_cert_chain(t + "/tls.pem", t + "/tls.key")
s.socket = c.wrap_socket(s.socket, server_side=True)
s.serve_forever()
PY
srv=$!
i=0
until curl -sf --max-time 2 --cacert "$tmp/tls.pem" -o /dev/null https://172.30.99.1:18090/f/VERSION; do
	i=$((i + 1)); [ $i -lt 20 ] || { echo "FAIL: feed server did not start"; exit 1; }
	sleep 0.5
done

cat > "$tmp/network" <<'EOF'
config interface 'loopback'
	option device 'lo'
	option proto 'static'
	option ipaddr '127.0.0.1'
	option netmask '255.0.0.0'
config device
	option name 'br-lan'
	option type 'bridge'
	option bridge_empty '1'
config interface 'lan'
	option device 'br-lan'
	option proto 'static'
	option ipaddr '192.168.1.1'
	option netmask '255.255.255.0'
config interface 'wan'
	option device 'eth0'
	option proto 'static'
	option ipaddr '172.30.99.2'
	option netmask '255.255.255.0'
	option gateway '172.30.99.1'
EOF
mkdir -p "$tmp/stub/usr/share"
echo stub > "$tmp/stub/usr/share/kmod-tun-stub"
go run ./tools/mkipk -name kmod-tun -version 99 -arch x86_64 -out "$tmp/kmod-tun.ipk" \
	"$tmp/stub/usr/share/kmod-tun-stub:/usr/share/kmod-tun-stub" >/dev/null
[ -z "${APK:-}" ] || "$APK" mkpkg --info name:kmod-tun --info version:99-r0 --info arch:noarch \
	--files "$tmp/stub" --output "$tmp/kmod-tun.apk"

cat > "$tmp/inner.sh" <<'IN'
set -u
pm=$1
step() { echo "== $pm: $*"; }
dump() {
	echo "-- ps"; ps w 2>/dev/null || ps
	echo "-- upgrade.json"; cat /var/run/kmvpn/upgrade.json 2>/dev/null; echo
	echo "-- last command output (/tmp/o, tail)"; tail -n 30 /tmp/o 2>/dev/null
	echo "-- logread (tail)"; logread 2>/dev/null | tail -n 30
}
fail() { echo "FAIL ($pm): $*"; dump; exit 1; }
# timed secs label cmd...: busybox timeout is not guaranteed in the
# rootfs, so poll the child (a zombie still answers kill -0, hence the
# /proc state). Output stays where the caller put it (/tmp/o), so a
# timeout dumps it instead of the stage vanishing into a redirect.
timed() {
	local secs=$1 label=$2 pid i
	shift 2
	step "$label (timeout ${secs}s)"
	"$@" & pid=$!
	i=0
	while [ -d "/proc/$pid" ] && [ "$(cut -d' ' -f3 "/proc/$pid/stat" 2>/dev/null)" != Z ]; do
		if [ $i -ge $secs ]; then
			echo "FAIL ($pm): $label timed out after ${secs}s"
			dump
			kill -9 "$pid" 2>/dev/null
			exit 1
		fi
		sleep 1; i=$((i + 1))
	done
	wait "$pid"
}
cat /t/tls.pem >> /etc/ssl/certs/ca-certificates.crt
if [ "$pm" = ipk ]; then
	install() { opkg install /t/kmod-tun.ipk /t/f/ipk/x86_64/kmvpn_*.ipk /t/f/ipk/x86_64/luci-app-kmvpn_*.ipk >/tmp/o 2>&1; }
	pin() { cp /t/km-openwrt.usign.pub /usr/share/kmvpn/km-openwrt-pin.usign.pub; }
else
	install() { apk add --allow-untrusted --no-network /t/kmod-tun.apk /t/f/apk/x86_64/kmvpn-*.apk /t/f/apk/x86_64/luci-app-kmvpn-*.apk >/tmp/o 2>&1; }
	pin() { cp /t/apk.pem /usr/share/kmvpn/km-openwrt-pin.pem; }
fi
timed 120 install install || { cat /tmp/o; fail "install"; }
pin
uci set kmvpn_feed.feed.url=https://172.30.99.1:18090/f && uci commit kmvpn_feed
cron_ok() { grep -qF '# kmvpn-upgrade auto' /etc/crontabs/root 2>/dev/null; }
cron_ok || fail "no auto-update cron entry after a fresh install"
# what the LuCI page runs
# (the LuCI postinst just reloaded rpcd: its file object may be back late)
check_once() { ubus call file exec '{"command":"/usr/sbin/kmvpn-upgrade","params":["check"]}' >/tmp/o 2>&1; }
i=0
until timed 30 "LuCI check" check_once || ! grep -q 'Not found' /tmp/o || [ $i -ge 10 ]; do
	i=$((i + 1)); sleep 1
done
out=$(cat /tmp/o)
echo "$out" | grep -q '"code": 0' || fail "LuCI check: $out"
# reinstall from the feed (cron runs it the same way: exec, not sh)
# 240 s: past the 120 s kill-switch handoff wait, so a legit slow
# handoff still finishes (or fails its own assertions) first
upgrade_f() { /usr/sbin/kmvpn-upgrade -f >/tmp/o 2>&1; }
timed 240 "kmvpn-upgrade -f" upgrade_f || { cat /tmp/o; fail "kmvpn-upgrade -f"; }
grep -q '"state": "done"' /var/run/kmvpn/upgrade.json || fail "after -f: $(cat /var/run/kmvpn/upgrade.json)"
cron_ok || fail "auto-update cron entry gone after an update"
[ -x /usr/sbin/kmvpn-upgrade ] || fail "kmvpn-upgrade not executable after an update"
echo "ok   $pm: LuCI check, update from the feed, cron entry kept"
ls /usr/lib/kmvpn-prev/kmvpn[-_]* >/dev/null || fail "no kept package after an update"
v=$(kmvpn version)
pin   # the update put the package's own key back
uci set kmvpn_feed.feed.url=https://172.30.99.1:18090/b && uci commit kmvpn_feed
running() { for p in $(pidof kmvpn); do tr '\0' ' ' 2>/dev/null </proc/$p/cmdline | grep -q ' run ' && return 0; done; return 1; }
# no server: kmvpn keeps retrying, which is enough to hold the kill switch
uci set kmvpn.main.enabled=1 && uci set kmvpn.main.account=12345 && uci set kmvpn.main.password=x &&
	uci commit kmvpn
timed 60 "kmvpn restart (VPN + kill switch on)" /etc/init.d/kmvpn restart
i=0; until running || [ $i -ge 15 ]; do i=$((i + 1)); sleep 1; done
running || fail "kmvpn not running before the broken update"
# 150 s: past the <100 s assertion below, so 100-150 s still fails as
# "rollback took N s" with its numbers, not as a bare timeout
upgrade_broken() { /usr/sbin/kmvpn-upgrade >/tmp/o 2>&1; }
t0=$(date +%s)
timed 150 "update to the broken version" upgrade_broken &&
	{ cat /tmp/o; fail "update to the broken version succeeded"; }
t=$(($(date +%s) - t0))
grep -q "已裝回 $v" /var/run/kmvpn/upgrade.json || { cat /tmp/o; fail "no rollback: $(cat /var/run/kmvpn/upgrade.json)"; }
[ "$(kmvpn version)" = "$v" ] || fail "version after rollback: $(kmvpn version)"
[ -x /usr/sbin/kmvpn-upgrade ] || fail "kmvpn-upgrade not executable after rollback"
cron_ok || fail "auto-update cron entry gone after rollback"
[ "$(uci -q get kmvpn.main.enabled)" = 1 ] || fail "VPN turned off by the rollback"
i=0; until running || [ $i -ge 15 ]; do i=$((i + 1)); sleep 1; done
running || fail "VPN not running after rollback"
ls -l /usr/lib/kmvpn-prev/kmvpn[-_]* | grep -q "^-rw------- " || fail "kept package not 600"
# the handoff wait is 120 s; a new kmvpn that never runs must not use it up
[ $t -lt 100 ] || fail "rollback took $t s"
echo "ok   $pm: broken update rolled back to $v in $t s, VPN back on"

step "official luci-base news that cannot be downloaded, a new dependency that can"
if [ "$pm" = ipk ]; then
	echo "src/gz e2e https://172.30.99.1:18090/r/ipk" >> /etc/opkg/customfeeds.conf
	sed -i '/check_signature/d' /etc/opkg.conf
	opkg update >/dev/null 2>&1
	lb() { opkg status luci-base | awk '$1 == "Version:" { print $2 }'; }
else
	echo https://172.30.99.1:18090/r/apk/packages.adb > /etc/apk/repositories.d/e2e.list
	cp /t/apk.pem /etc/apk/keys/e2e.pem
	lb() { apk list --installed luci-base | awk '{ print $1 }'; }
fi
lb0=$(lb)
pin
uci set kmvpn_feed.feed.url=https://172.30.99.1:18090/f && uci commit kmvpn_feed
timed 240 "kmvpn-upgrade -f with luci-base news" upgrade_f || { cat /tmp/o; fail "update with luci-base news: $(cat /var/run/kmvpn/upgrade.json)"; }
grep -q '"state": "done"' /var/run/kmvpn/upgrade.json || fail "with luci-base news: $(cat /var/run/kmvpn/upgrade.json)"
[ "$(lb)" = "$lb0" ] || fail "luci-base changed: $lb0 -> $(lb)"
echo "ok   $pm: update done, luci-base left at $lb0"
pin
uci set kmvpn_feed.feed.url=https://172.30.99.1:18090/d && uci commit kmvpn_feed
timed 150 "update needing a new dependency" upgrade_broken && { cat /tmp/o; fail "broken 99.0.2 succeeded"; }
grep -q '已更新到 99.0.2，但.*已裝回' /var/run/kmvpn/upgrade.json || { cat /tmp/o; fail "new dependency: $(cat /var/run/kmvpn/upgrade.json)"; }
# installed with 99.0.2; the rollback may remove it again as orphaned
grep -qE "(Configuring|Installing) kmvpn-newdep" /tmp/o || { cat /tmp/o; fail "kmvpn-newdep not installed"; }
echo "ok   $pm: new dependency installed with the update"
IN

diag() { # container: what was it doing when it wedged
	echo "-- docker ps -a"; tout 30 docker ps -a 2>&1 || true
	echo "-- docker logs (tail)"; tout 30 docker logs --tail 50 "$1" 2>&1 || true
	echo "-- in-container state"
	tout 30 docker exec "$1" sh -c 'ps w 2>/dev/null || ps; echo "-- upgrade.json"; cat /var/run/kmvpn/upgrade.json 2>/dev/null; echo; echo "-- logread (tail)"; logread 2>/dev/null | tail -n 30' 2>&1 || true
}
run() { # name image pm
	# pull on its own line with its progress shown: "docker create" pulls
	# a missing image silently, which is one place the apk stage could
	# sit for 23 minutes with no output at all
	# only when missing: a cached image must not gain a registry
	# dependency (and a registry outage must not fail a local run)
	if ! tout 30 docker image inspect "$2" >/dev/null 2>&1; then
		step "$3: docker pull $2 (timeout 300s)"
		tout 300 docker pull "$2" || { echo "FAIL ($3): docker pull $2"; tout 30 docker ps -a || true; return 1; }
	fi
	step "$3: create + start container"
	tout 60 docker create --name "$1" --privileged --network "$net" --ip 172.30.99.2 "$2" /sbin/init >/dev/null ||
		{ echo "FAIL ($3): docker create"; diag "$1"; return 1; }
	tout 60 docker cp "$tmp/network" "$1:/etc/config/network" ||
		{ echo "FAIL ($3): docker cp"; diag "$1"; return 1; }
	tout 60 docker start "$1" >/dev/null ||
		{ echo "FAIL ($3): docker start"; diag "$1"; return 1; }
	step "$3: wait for procd (90s)"
	t0=$(date +%s)
	until tout 10 docker exec "$1" ubus list file >/dev/null 2>&1; do
		[ $(($(date +%s) - t0)) -lt 90 ] ||
			{ echo "FAIL ($3): procd did not come up in 90s"; diag "$1"; return 1; }
		sleep 1
	done
	step "$3: copy test files in"
	tar -C "$tmp" -cf - inner.sh tls.pem km-openwrt.usign.pub apk.pem kmod-tun.ipk \
		$( [ -f "$tmp/kmod-tun.apk" ] && echo kmod-tun.apk ) -C www f |
		tout 60 docker exec -i "$1" sh -c 'mkdir -p /t && tar -xf - -C /t' ||
		{ echo "FAIL ($3): copy test files in"; diag "$1"; return 1; }
	# backstop only (960 s is past the sum of the inner bounds): the
	# inner stages time out first, with their own dump; this catches a
	# wedged docker exec / container itself
	step "$3: inner test (timeout 960s)"
	rc=0
	tout 960 docker exec "$1" sh /t/inner.sh "$3" || rc=$?
	if [ $rc -ne 0 ]; then
		echo "FAIL ($3): inner test exited $rc (124/137 = outer timeout)"
		diag "$1"
		return $rc
	fi
	tout 60 docker rm -f "$1" >/dev/null
	step "$3: done"
}
run "$net-24" "${IMAGE_24:-openwrt/rootfs:x86-64-24.10.5}" ipk
if [ -n "${APK:-}" ] && [ -d "$f/apk" ]; then
	run "$net-25" "${IMAGE_25:-openwrt/rootfs:x86-64-25.12.6}" apk
fi
