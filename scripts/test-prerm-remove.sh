#!/bin/sh
# Removing the kmvpn package sets kmvpn.main.enabled=0 (other settings
# kept) so a reinstall does not reconnect by itself; an upgrade must
# not touch it. Runs the shipped prerm -- the ipk prerm and the apk
# pre-deinstall -- against stub uci and init scripts.
#   sh scripts/test-prerm-remove.sh
set -u
root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
fail=0
ok() { echo "ok   $1"; }
bad() { echo "FAIL $1"; fail=1; }

mkdir -p "$work/bin" "$work/initd" "$work/state"
cat > "$work/bin/uci" <<'STUB'
#!/bin/sh
echo "uci $*" >> "$UCI_LOG"
[ "$1" = -q ] && shift
case "$1" in
set) [ -z "${UCI_SET_FAIL:-}" ] || exit 1
	printf '%s' "${2#*=}" > "$UCI_STATE/${2%%=*}" ;;
commit) [ -z "${UCI_COMMIT_FAIL:-}" ] || exit 1 ;;
*) exit 1 ;;
esac
STUB
for s in kmvpn kmvpn-feed; do
	printf '#!/bin/sh\necho "%s $*" >> "%s/initd.log"\n' "$s" "$work" \
		> "$work/initd/$s"
done
chmod +x "$work/bin/uci" "$work/initd/kmvpn" "$work/initd/kmvpn-feed"
export UCI_STATE="$work/state" UCI_LOG="$work/uci.log"
export KMVPN_INIT_DIR="$work/initd"
PATH="$work/bin:$PATH"

# reset <enabled>: a config with the VPN on (or as given) and another
# setting that must survive, empty call logs
reset() {
	rm -rf "$UCI_STATE"; mkdir -p "$UCI_STATE"
	printf '%s' "$1" > "$UCI_STATE/kmvpn.main.enabled"
	printf '12345678' > "$UCI_STATE/kmvpn.main.account"
	: > "$UCI_LOG"; : > "$work/initd.log"
	unset UCI_SET_FAIL UCI_COMMIT_FAIL IPKG_INSTROOT
}
enabled() { cat "$UCI_STATE/kmvpn.main.enabled" 2>/dev/null; }
stopped() {
	grep -qx 'kmvpn stop' "$work/initd.log" &&
		grep -qx 'kmvpn disable' "$work/initd.log" &&
		grep -qx 'kmvpn-feed stop' "$work/initd.log" &&
		grep -qx 'kmvpn-feed disable' "$work/initd.log"
}
prerm() { sh "$root/openwrt/kmvpn/control/prerm" "$@"; }

# opkg remove: enabled off and committed, account kept, services stopped
reset 1
prerm remove 2>"$work/err" && [ ! -s "$work/err" ] && [ "$(enabled)" = 0 ] &&
	grep -qx 'uci -q commit kmvpn' "$UCI_LOG" &&
	[ "$(cat "$UCI_STATE/kmvpn.main.account")" = 12345678 ] && stopped &&
	ok "opkg remove sets enabled=0, keeps other settings" ||
	bad "opkg remove: enabled=$(enabled) uci=$(cat "$UCI_LOG")"

# apk pre-deinstall gets the old version, and only runs on removal
reset 1
prerm 0.3.8-r0 && [ "$(enabled)" = 0 ] && stopped &&
	ok "apk pre-deinstall sets enabled=0" ||
	bad "apk pre-deinstall: enabled=$(enabled)"

# opkg upgrade (also a same-version reinstall): enabled untouched,
# uci not called at all, services still stopped for the upgrade
reset 1
prerm upgrade 0.3.9 && [ "$(enabled)" = 1 ] && [ ! -s "$UCI_LOG" ] &&
	stopped && ok "opkg upgrade leaves enabled alone" ||
	bad "opkg upgrade: enabled=$(enabled) uci=$(cat "$UCI_LOG")"

# an argument neither package manager passes: change nothing
reset 1
prerm deconfigure && [ "$(enabled)" = 1 ] && [ ! -s "$UCI_LOG" ] &&
	ok "unknown argument leaves enabled alone" ||
	bad "unknown argument: enabled=$(enabled)"

# uci set or commit failing must not block the removal
reset 1; UCI_SET_FAIL=1; export UCI_SET_FAIL
prerm remove 2>"$work/err" && grep -q 'could not set' "$work/err" &&
	stopped && ok "uci set failure does not block removal" ||
	bad "uci set failure blocked removal"
reset 1; UCI_COMMIT_FAIL=1; export UCI_COMMIT_FAIL
prerm remove 2>"$work/err" && grep -q 'could not set' "$work/err" &&
	stopped && ok "uci commit failure does not block removal" ||
	bad "uci commit failure blocked removal"

# building an image (IPKG_INSTROOT): touch nothing
reset 1; IPKG_INSTROOT=/image; export IPKG_INSTROOT
prerm remove && [ "$(enabled)" = 1 ] && [ ! -s "$UCI_LOG" ] &&
	[ ! -s "$work/initd.log" ] && ok "IPKG_INSTROOT touches nothing" ||
	bad "IPKG_INSTROOT: enabled=$(enabled)"

# the wiring: prerm ships in the ipk and as the apk pre-deinstall
grep -q -- '-prerm openwrt/kmvpn/control/prerm' "$root/build.sh" &&
	grep -q 'pre-deinstall:.*control/prerm' "$root/scripts/mkapk.sh" &&
	ok "prerm is packaged for ipk and apk" ||
	bad "prerm not packaged for ipk and apk"

exit "$fail"
