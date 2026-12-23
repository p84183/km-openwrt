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

# Stub uci like the real one: set stages a delta, get reads it over
# the disk state, commit moves it to disk. uci and init.d share one
# log, so their order can be asserted.
mkdir -p "$work/bin" "$work/initd" "$work/state" "$work/delta"
cat > "$work/bin/uci" <<'STUB'
#!/bin/sh
echo "uci $*" >> "$UCI_LOG"
[ "$1" = -q ] && shift
case "$1" in
get) cat "$UCI_DELTA/$2" 2>/dev/null || cat "$UCI_STATE/$2" 2>/dev/null ;;
set) [ -z "${UCI_SET_FAIL:-}" ] || exit 1
	printf '%s' "${2#*=}" > "$UCI_DELTA/${2%%=*}" ;;
commit) [ -z "${UCI_COMMIT_FAIL:-}" ] || exit 1
	for f in "$UCI_DELTA"/*; do [ -e "$f" ] && mv "$f" "$UCI_STATE/"; done ;;
*) exit 1 ;;
esac
STUB
for s in kmvpn kmvpn-feed; do
	printf '#!/bin/sh\necho "%s $*" >> "%s/calls.log"\n' "$s" "$work" \
		> "$work/initd/$s"
done
chmod +x "$work/bin/uci" "$work/initd/kmvpn" "$work/initd/kmvpn-feed"
export UCI_STATE="$work/state" UCI_DELTA="$work/delta"
export UCI_LOG="$work/calls.log" KMVPN_INIT_DIR="$work/initd"
export KMVPN_CONFIG="$work/config"
PATH="$work/bin:$PATH"

# reset <enabled>: a config with the VPN on (or as given) and another
# setting that must survive, a loose-mode config file, empty call log
reset() {
	rm -rf "$UCI_STATE" "$UCI_DELTA"
	mkdir -p "$UCI_STATE" "$UCI_DELTA"
	printf '%s' "$1" > "$UCI_STATE/kmvpn.main.enabled"
	printf '12345678' > "$UCI_STATE/kmvpn.main.account"
	printf 'config\n' > "$KMVPN_CONFIG"; chmod 644 "$KMVPN_CONFIG"
	: > "$UCI_LOG"
	unset UCI_SET_FAIL UCI_COMMIT_FAIL IPKG_INSTROOT
}
enabled() { cat "$UCI_STATE/kmvpn.main.enabled" 2>/dev/null; }
mode() { stat -c %a "$KMVPN_CONFIG"; }
no_uci() { ! grep -q '^uci ' "$UCI_LOG"; }
no_set() { ! grep -q '^uci -q set' "$UCI_LOG"; }
stopped() {
	grep -qx 'kmvpn stop' "$UCI_LOG" &&
		grep -qx 'kmvpn disable' "$UCI_LOG" &&
		grep -qx 'kmvpn-feed stop' "$UCI_LOG" &&
		grep -qx 'kmvpn-feed disable' "$UCI_LOG"
}
prerm() { sh "$root/openwrt/kmvpn/control/prerm" "$@"; }

# opkg remove: enabled off and committed before the services stop,
# account kept, kept config tightened to 600
reset 1
prerm remove 2>"$work/err" && [ ! -s "$work/err" ] && [ "$(enabled)" = 0 ] &&
	grep -qx 'uci -q commit kmvpn' "$UCI_LOG" &&
	awk '/^uci -q commit kmvpn$/ && !c{c=NR} /^kmvpn stop$/ && !s{s=NR}
		END{exit !(c && s && c < s)}' "$UCI_LOG" &&
	[ "$(mode)" = 600 ] &&
	[ "$(cat "$UCI_STATE/kmvpn.main.account")" = 12345678 ] && stopped &&
	ok "opkg remove sets enabled=0, keeps other settings" ||
	bad "opkg remove: enabled=$(enabled) calls=$(cat "$UCI_LOG")"

# apk pre-deinstall gets the old version, and only runs on removal
reset 1
prerm 0.3.8-r0 && [ "$(enabled)" = 0 ] && stopped &&
	ok "apk pre-deinstall sets enabled=0" ||
	bad "apk pre-deinstall: enabled=$(enabled)"

# a boolean form config_get_bool accepts is still turned off
reset true
prerm remove && [ "$(enabled)" = 0 ] && stopped &&
	ok "enabled=true sets enabled=0" ||
	bad "enabled=true: enabled=$(enabled)"

# already off, or no config/section at all: no set (an untouched
# conffile is not rewritten; a reinstall gets the shipped 0), no warning
reset 0
prerm remove 2>"$work/err" && [ ! -s "$work/err" ] && [ "$(enabled)" = 0 ] &&
	no_set && [ "$(mode)" = 600 ] && stopped &&
	ok "already disabled: config not rewritten" ||
	bad "already disabled: calls=$(cat "$UCI_LOG")"
reset 1; rm "$UCI_STATE/kmvpn.main.enabled" "$KMVPN_CONFIG"
prerm remove 2>"$work/err" && [ ! -s "$work/err" ] && no_set && stopped &&
	ok "missing config/section: no warning" ||
	bad "missing config: err=$(cat "$work/err")"

# a staged enabled=0 over a disk 1: get skips the set, but the
# commit must flush the delta or the disk 1 revives on reboot
reset 1; printf '0' > "$UCI_DELTA/kmvpn.main.enabled"
prerm remove 2>"$work/err" && [ ! -s "$work/err" ] &&
	[ "$(enabled)" = 0 ] && no_set && stopped &&
	ok "staged enabled=0 is committed over disk 1" ||
	bad "staged delta: enabled=$(enabled) calls=$(cat "$UCI_LOG")"

# opkg upgrade (also a same-version reinstall): enabled untouched,
# uci not called at all, services still stopped for the upgrade
reset 1
prerm upgrade 0.3.9 && [ "$(enabled)" = 1 ] && no_uci &&
	[ "$(mode)" = 644 ] && stopped &&
	ok "opkg upgrade leaves enabled alone" ||
	bad "opkg upgrade: enabled=$(enabled) calls=$(cat "$UCI_LOG")"

# an argument neither package manager passes: change nothing
reset 1
prerm deconfigure && [ "$(enabled)" = 1 ] && no_uci &&
	ok "unknown argument leaves enabled alone" ||
	bad "unknown argument: enabled=$(enabled)"

# uci set or commit failing must not block the removal; the disk
# value stays 1, and the warning says to set and commit by hand
reset 1; UCI_SET_FAIL=1; export UCI_SET_FAIL
prerm remove 2>"$work/err" &&
	grep -q 'could not set.*uci commit kmvpn' "$work/err" &&
	[ "$(enabled)" = 1 ] && stopped &&
	ok "uci set failure does not block removal" ||
	bad "uci set failure blocked removal"
reset 1; UCI_COMMIT_FAIL=1; export UCI_COMMIT_FAIL
prerm remove 2>"$work/err" &&
	grep -q 'could not set.*uci commit kmvpn' "$work/err" &&
	[ "$(enabled)" = 1 ] && stopped &&
	ok "uci commit failure does not block removal" ||
	bad "uci commit failure blocked removal"

# building an image (IPKG_INSTROOT): touch nothing
reset 1; IPKG_INSTROOT=/image; export IPKG_INSTROOT
prerm remove && [ "$(enabled)" = 1 ] && [ ! -s "$UCI_LOG" ] &&
	[ "$(mode)" = 644 ] && ok "IPKG_INSTROOT touches nothing" ||
	bad "IPKG_INSTROOT: enabled=$(enabled)"

# the wiring: prerm ships in the ipk and as the apk pre-deinstall
# only, never pre-/post-install/upgrade -- their version argument
# would match [0-9]* and turn the VPN off on every apk upgrade
grep -q -- '-prerm openwrt/kmvpn/control/prerm' "$root/build.sh" &&
	! grep -q -- '-postinst openwrt/kmvpn/control/prerm' "$root/build.sh" &&
	grep -q 'pre-deinstall:.*control/prerm' "$root/scripts/mkapk.sh" &&
	! grep -Eq '(pre|post)-(install|upgrade):.*control/prerm' "$root/scripts/mkapk.sh" &&
	ok "prerm is packaged for ipk and apk removal only" ||
	bad "prerm not packaged for ipk and apk removal only"

exit "$fail"
