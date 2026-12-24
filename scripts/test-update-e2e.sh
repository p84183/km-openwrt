#!/bin/sh
# The built packages, installed on real OpenWrt (docker openwrt/rootfs with
# procd), can update themselves again: the LuCI way (ubus file exec) of
# "kmvpn-upgrade check", then "kmvpn-upgrade -f" from a local HTTPS feed,
# keeping the auto-update cron entry. 0.4.1 installed fine but could never
# update again (DECISIONS D6n, D6o); only this kind of test sees that.
#   scripts/test-update-e2e.sh        (after build.sh x86_64 + mkfeed.sh;
#                                      APK=<apk-tools v3> also tests 25.12)
# Unsigned PR builds are fine: the feed copy is re-signed with throwaway
# keys, which replace the pinned keys inside the container.
set -eu
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
net=kmvpn-e2e-$$
srv=
cleanup() {
	[ -z "$srv" ] || kill "$srv" 2>/dev/null
	docker rm -f "$net-24" "$net-25" >/dev/null 2>&1
	docker network rm "$net" >/dev/null 2>&1
	rm -rf "$tmp"
}
trap cleanup EXIT

# feed copy, re-signed with throwaway keys
f=$tmp/www/f
mkdir -p "$f"
cp dist/feed/VERSION "$f/"
dist/opkgfeed keygen -out "$tmp" >/dev/null
openssl ecparam -name prime256v1 -genkey -noout -out "$tmp/apk.key"
openssl ec -in "$tmp/apk.key" -pubout -out "$tmp/apk.pem" 2>/dev/null
for d in ipk apk; do
	[ -d "dist/feed/$d/x86_64" ] || continue
	mkdir -p "$f/$d" && cp -r "dist/feed/$d/x86_64" "$f/$d/"
	cd "$f/$d/x86_64"
	if [ $d = ipk ]; then
		"$OLDPWD/dist/opkgfeed" sign -key "$tmp/km-openwrt.usign.key" Packages
	else
		for p in *.apk packages.adb; do
			"$APK" adbsign --allow-untrusted --reset-signatures --sign-key "$tmp/apk.key" "$p"
		done
	fi
	rm files.txt && sha256sum -- * > "$tmp/files.txt" && mv "$tmp/files.txt" files.txt
	cd "$OLDPWD"
done

docker network create --subnet 172.30.99.0/24 "$net" >/dev/null
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 -subj /CN=e2e \
	-addext subjectAltName=IP:172.30.99.1 -keyout "$tmp/tls.key" -out "$tmp/tls.pem" 2>/dev/null
python3 - "$tmp" <<'PY' &
import http.server, ssl, sys, functools
t = sys.argv[1]
class H(http.server.SimpleHTTPRequestHandler):
    def log_message(self, *a): pass
h = functools.partial(H, directory=t + "/www")
s = http.server.HTTPServer(("172.30.99.1", 18090), h)
c = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER); c.load_cert_chain(t + "/tls.pem", t + "/tls.key")
s.socket = c.wrap_socket(s.socket, server_side=True)
s.serve_forever()
PY
srv=$!
i=0
until curl -sf --cacert "$tmp/tls.pem" -o /dev/null https://172.30.99.1:18090/f/VERSION; do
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
fail() { echo "FAIL ($pm): $*"; logread 2>/dev/null | tail -n 30; exit 1; }
pm=$1
cat /t/tls.pem >> /etc/ssl/certs/ca-certificates.crt
if [ "$pm" = ipk ]; then
	opkg install /t/kmod-tun.ipk /t/f/ipk/x86_64/kmvpn_*.ipk /t/f/ipk/x86_64/luci-app-kmvpn_*.ipk >/tmp/o 2>&1 ||
		{ cat /tmp/o; fail "install"; }
	cp /t/km-openwrt.usign.pub /usr/share/kmvpn/km-openwrt-pin.usign.pub
else
	apk add --allow-untrusted --no-network /t/kmod-tun.apk /t/f/apk/x86_64/kmvpn-*.apk \
		/t/f/apk/x86_64/luci-app-kmvpn-*.apk >/tmp/o 2>&1 || { cat /tmp/o; fail "install"; }
	cp /t/apk.pem /usr/share/kmvpn/km-openwrt-pin.pem
fi
uci set kmvpn_feed.feed.url=https://172.30.99.1:18090/f && uci commit kmvpn_feed
cron_ok() { grep -qF '# kmvpn-upgrade auto' /etc/crontabs/root 2>/dev/null; }
cron_ok || fail "no auto-update cron entry after a fresh install"
# what the LuCI page runs
# (the LuCI postinst just reloaded rpcd: its file object may be back late)
i=0
until out=$(ubus call file exec '{"command":"/usr/sbin/kmvpn-upgrade","params":["check"]}' 2>&1) ||
	! echo "$out" | grep -q 'Not found' || [ $i -ge 10 ]; do i=$((i + 1)); sleep 1; done
echo "$out" | grep -q '"code": 0' || fail "LuCI check: $out"
# reinstall from the feed (cron runs it the same way: exec, not sh)
/usr/sbin/kmvpn-upgrade -f >/tmp/o 2>&1 || { cat /tmp/o; fail "kmvpn-upgrade -f"; }
grep -q '"state": "done"' /var/run/kmvpn/upgrade.json || fail "after -f: $(cat /var/run/kmvpn/upgrade.json)"
cron_ok || fail "auto-update cron entry gone after an update"
[ -x /usr/sbin/kmvpn-upgrade ] || fail "kmvpn-upgrade not executable after an update"
echo "ok   $pm: LuCI check, update from the feed, cron entry kept"
IN

run() { # name image pm
	docker create --name "$1" --privileged --network "$net" --ip 172.30.99.2 "$2" /sbin/init >/dev/null
	docker cp "$tmp/network" "$1:/etc/config/network"
	docker start "$1" >/dev/null
	i=0
	until docker exec "$1" ubus list file >/dev/null 2>&1; do
		i=$((i + 1)); [ $i -lt 60 ] || { echo "FAIL ($3): procd did not come up"; exit 1; }
		sleep 1
	done
	tar -C "$tmp" -cf - inner.sh tls.pem km-openwrt.usign.pub apk.pem kmod-tun.ipk \
		$( [ -f "$tmp/kmod-tun.apk" ] && echo kmod-tun.apk ) -C www f |
		docker exec -i "$1" sh -c 'mkdir -p /t && tar -xf - -C /t'
	docker exec "$1" sh /t/inner.sh "$3"
	docker rm -f "$1" >/dev/null
}
run "$net-24" "${IMAGE_24:-openwrt/rootfs:x86-64-24.10.5}" ipk
if [ -n "${APK:-}" ] && [ -d "$f/apk" ]; then
	run "$net-25" "${IMAGE_25:-openwrt/rootfs:x86-64-25.12.6}" apk
fi
