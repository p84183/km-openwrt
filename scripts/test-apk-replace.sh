#!/bin/sh
# Check that an upgrade puts our packaged files back when they were edited by
# hand (DECISIONS D6h), with throwaway packages in a scratch root (no router):
#   apk keeps an edited file under /etc and writes the new one as .apk-new;
#   the "packaged files" lines of the real postinst then back the edited copy
#   up to /etc/kmvpn/backup/, install the packaged version and write
#   /etc/kmvpn/replaced.json. /etc/config/kmvpn is never touched.
#
#   sudo env APK=<sdk>/staging_dir/host/bin/apk scripts/test-apk-replace.sh   (root: apk's database)
set -u
: "${APK:?set APK to an apk-tools v3 binary}"
ROOT=$(cd "$(dirname "$0")/.." && pwd)
W=$(mktemp -d)
trap 'rm -rf "$W"' EXIT
fail=0
ok() { echo "  ok: $*"; }
bad() { echo "  FAIL: $*"; fail=1; }

# pkg <version>: the /etc files kmvpn ships, plus a conffile
pkg() {
	d=$W/files-$1
	mkdir -p "$d/etc/init.d" "$d/etc/config" "$d/etc/uci-defaults" "$d/lib/apk/packages"
	printf '#!/bin/sh /etc/rc.common\n# kmvpn %s\n' "$1" > "$d/etc/init.d/kmvpn"
	printf '#!/bin/sh /etc/rc.common\n# kmvpn-feed %s\n' "$1" > "$d/etc/init.d/kmvpn-feed"
	chmod 755 "$d/etc/init.d/kmvpn" "$d/etc/init.d/kmvpn-feed"
	mkdir -p "$d/etc/apk/keys"
	echo "packaged key" > "$d/etc/apk/keys/km-openwrt-kmvpn.pem"
	echo "# defaults $1" > "$d/etc/uci-defaults/90-kmvpn"
	echo "config kmvpn 'main' # $1" > "$d/etc/config/kmvpn"
	echo /etc/config/kmvpn > "$d/lib/apk/packages/kmtest.conffiles"
	"$APK" mkpkg --info "name:kmtest" --info "version:$1" --info "arch:noarch" \
		--info "description:test" --info "license:none" --info "origin:test" \
		--files "$d" --output "$W/kmtest-$1.apk" || exit 1
}
pkg 1-r0
pkg 2-r0
pkg 3-r0

newroot() {
	R=$W/root-$1
	mkdir -p "$R/etc/apk"
	"$APK" --root "$R" --initdb add --no-network --no-scripts --allow-untrusted || { echo "initdb failed"; exit 1; }
}
a() { "$APK" --root "$R" --no-network --no-scripts --allow-untrusted "$@"; }

# the "packaged files" lines of the real postinst, run against the scratch root
postinst_files() {
	sed -n '/^# packaged files: begin/,/^# packaged files: end/p' "$ROOT/openwrt/kmvpn/control/postinst" > "$W/postinst-files"
	[ -s "$W/postinst-files" ] || { bad "no packaged-files lines in the postinst"; return; }
	KMVPN_ROOT=$R sh -e "$W/postinst-files" 2>"$W/postinst.err" || { bad "postinst lines failed"; cat "$W/postinst.err"; }
}

echo "== edited service script and config, then upgrade"
newroot edited
a add "$W/kmtest-1-r0.apk" >/dev/null || bad "add 1"
echo "# edited by hand" >> "$R/etc/init.d/kmvpn"
echo "option account '123'" >> "$R/etc/config/kmvpn"
rm -f "$R/etc/uci-defaults/90-kmvpn"   # the real postinst deletes it after running it
a add "$W/kmtest-2-r0.apk" >/dev/null || bad "add 2"
# apk behaviour this relies on: if it changes, review D6h
[ -f "$R/etc/init.d/kmvpn.apk-new" ] && ok "(apk) edited service script kept, new one as .apk-new" ||
	bad "apk did not write /etc/init.d/kmvpn.apk-new: review D6h"
grep -q '2-r0' "$R/etc/init.d/kmvpn-feed" && ok "(apk) untouched file upgraded in place" || bad "untouched file not upgraded"
[ -f "$R/etc/uci-defaults/90-kmvpn" ] && ok "(apk) deleted uci-defaults file installed again" || bad "deleted uci-defaults file not reinstalled"
postinst_files
grep -q '# kmvpn 2-r0' "$R/etc/init.d/kmvpn" && ! grep -q 'edited by hand' "$R/etc/init.d/kmvpn" &&
	ok "service script is the packaged version" || bad "service script not replaced"
[ -x "$R/etc/init.d/kmvpn" ] && ok "service script executable" || bad "service script lost its mode"
[ ! -e "$R/etc/init.d/kmvpn.apk-new" ] && ok "no .apk-new left in /etc/init.d" || bad ".apk-new left in /etc/init.d"
b=$(ls "$R/etc/kmvpn/backup/" 2>/dev/null | grep '^etc_init.d_kmvpn\.')
[ -n "$b" ] && grep -q 'edited by hand' "$R/etc/kmvpn/backup/$b" && ok "edited copy backed up: /etc/kmvpn/backup/$b" || bad "no backup of the edited copy"
ls "$R/etc/init.d/" | grep -qv '^kmvpn$\|^kmvpn-feed$' && bad "extra file in /etc/init.d" || ok "nothing else in /etc/init.d"
grep -q "option account '123'" "$R/etc/config/kmvpn" && ok "user config untouched" || bad "user config changed"
grep -q '"file":"/etc/init.d/kmvpn"' "$R/etc/kmvpn/replaced.json" 2>/dev/null &&
	grep -q "\"backup\":\"/etc/kmvpn/backup/$b\"" "$R/etc/kmvpn/replaced.json" && ok "replaced.json names the file and backup" || bad "replaced.json missing or wrong"
grep -q 'replaced the edited /etc/init.d/kmvpn' "$W/postinst.err" && ok "message printed" || bad "no message"
if command -v python3 >/dev/null; then
	python3 -c 'import json,sys; json.load(open(sys.argv[1]))' "$R/etc/kmvpn/replaced.json" && ok "replaced.json is valid JSON" || bad "replaced.json invalid"
fi

echo "== edited packaged key, then upgrade"
newroot key
a add "$W/kmtest-1-r0.apk" >/dev/null || bad "add 1"
echo "old key" > "$R/etc/apk/keys/km-openwrt-kmvpn.pem"
cp "$R/etc/apk/keys/km-openwrt-kmvpn.pem" "$R/etc/apk/keys/km-openwrt.pem"   # what the apk key block copied
a add "$W/kmtest-2-r0.apk" >/dev/null || bad "add 2"
postinst_files
grep -q 'packaged key' "$R/etc/apk/keys/km-openwrt-kmvpn.pem" && ok "packaged key put back" || bad "packaged key not replaced"
cmp -s "$R/etc/apk/keys/km-openwrt.pem" "$R/etc/apk/keys/km-openwrt-kmvpn.pem" && ok "km-openwrt.pem follows the packaged key" || bad "km-openwrt.pem still the old key"
ls "$R/etc/apk/keys/" | grep -q apk-new && bad ".apk-new left in /etc/apk/keys" || ok "no .apk-new in /etc/apk/keys"
grep -q '"file":"/etc/apk/keys/km-openwrt.pem"' "$R/etc/kmvpn/replaced.json" && ok "replaced.json names km-openwrt.pem" || bad "replaced.json misses km-openwrt.pem"

echo "== note cleared by an install that replaced nothing"
R=$W/root-edited
postinst_files
[ ! -e "$R/etc/kmvpn/replaced.json" ] && ok "replaced.json cleared" || bad "stale replaced.json kept"

echo "== next upgrade after the replacement"
a add "$W/kmtest-3-r0.apk" >/dev/null || bad "add 3"
grep -q '# kmvpn 3-r0' "$R/etc/init.d/kmvpn" && [ ! -e "$R/etc/init.d/kmvpn.apk-new" ] &&
	ok "apk upgrades the restored script in place" || bad "restored script still treated as edited"

echo "== nothing edited"
newroot clean
a add "$W/kmtest-1-r0.apk" >/dev/null || bad "add 1"
a add "$W/kmtest-2-r0.apk" >/dev/null || bad "add 2"
postinst_files
[ ! -e "$R/etc/kmvpn/replaced.json" ] && [ ! -d "$R/etc/kmvpn/backup" ] && ok "no backup, no note" || bad "postinst acted without .apk-new"

[ "$fail" = 0 ] && echo "PASS" || echo "FAILED"
exit "$fail"
