#!/bin/sh
# Check how apk (OpenWrt 25.12+) treats our public key in /etc/apk/keys, with
# throwaway packages in a scratch root (no router needed; DECISIONS D6c):
#   old: the package ships km-openwrt.pem, the same name users put there by
#        hand; removing the package deletes the hand-placed key
#   new: the package ships km-openwrt-kmvpn.pem; the hand-placed key stays
#   upgrade: old -> new, then the postinst puts km-openwrt.pem back
#
#   sudo env APK=<sdk>/staging_dir/host/bin/apk scripts/test-apk-keys.sh   (root: apk's database)
set -u
: "${APK:?set APK to an apk-tools v3 binary}"
ROOT=$(cd "$(dirname "$0")/.." && pwd)
W=$(mktemp -d)
trap 'rm -rf "$W"' EXIT
fail=0
ok() { echo "  ok: $*"; }
bad() { echo "  FAIL: $*"; fail=1; }

openssl ecparam -name prime256v1 -genkey -noout -out "$W/k.key" 2>/dev/null
openssl ec -in "$W/k.key" -pubout -out "$W/k.pem" 2>/dev/null

# pkg <name> <version> <key file name or ->
pkg() {
	d=$W/files-$1-$2
	mkdir -p "$d/usr/share/$1"
	echo "$2" > "$d/usr/share/$1/version"
	if [ "$3" != - ]; then
		mkdir -p "$d/etc/apk/keys"
		cp "$W/k.pem" "$d/etc/apk/keys/$3"
	fi
	"$APK" mkpkg --info "name:$1" --info "version:$2" --info "arch:noarch" \
		--info "description:test" --info "license:none" --info "origin:test" \
		--sign "$W/k.key" --files "$d" --output "$W/$1-$2.apk" || exit 1
}
pkg kmtest 1-r0 km-openwrt.pem          # like kmvpn 0.3.5 and older
pkg kmtest 2-r0 km-openwrt-kmvpn.pem    # like kmvpn after this change
pkg luci-test 1-r0 -                    # stands in for luci-app-kmvpn

# a scratch root with the key put there by hand (README / TESTING.md)
newroot() {
	R=$W/root-$1
	mkdir -p "$R/etc/apk/keys"
	cp "$W/k.pem" "$R/etc/apk/keys/km-openwrt.pem"
	"$APK" --root "$R" --initdb add --no-network --no-scripts || { echo "initdb failed"; exit 1; }
}
a() { "$APK" --root "$R" --no-network --no-scripts "$@"; }

# the key lines of the real postinst, run against the scratch root
postinst_keys() {
	sed -n '/^# apk key: begin/,/^# apk key: end/p' "$ROOT/openwrt/kmvpn/control/postinst" |
		sed "s|/etc/apk/keys|$R/etc/apk/keys|g" > "$W/postinst-keys"
	[ -s "$W/postinst-keys" ] || { bad "no apk key lines in the postinst"; return; }
	sh -e "$W/postinst-keys"
}

echo "== old package (ships km-openwrt.pem)"
newroot old
a add "$W/kmtest-1-r0.apk" || bad "add"
a info -L kmtest 2>/dev/null | grep keys
a del kmtest || bad "del"
# the bug this change works around (DECISIONS D6c): if apk ever stops doing
# this, the test fails so the workaround can be reviewed
[ ! -f "$R/etc/apk/keys/km-openwrt.pem" ] && ok "(old bug) removing the package deleted the hand-placed key" ||
	bad "removing the old package kept the hand-placed key: apk changed, review D6c"
if a add "$W/luci-test-1-r0.apk" >"$W/out" 2>&1; then
	bad "(old bug) next install trusted: apk changed, review D6c"
else
	grep -q UNTRUSTED "$W/out" && ok "(old bug) next install: UNTRUSTED signature" || { bad "next install failed otherwise"; cat "$W/out"; }
fi

echo "== new package (ships km-openwrt-kmvpn.pem)"
newroot new
a add "$W/kmtest-2-r0.apk" || bad "add"
postinst_keys
a del kmtest || bad "del"
[ -f "$R/etc/apk/keys/km-openwrt.pem" ] && ok "hand-placed key kept" || bad "hand-placed key deleted"
[ ! -f "$R/etc/apk/keys/km-openwrt-kmvpn.pem" ] && ok "package key removed with the package" || bad "package key left behind"
a add "$W/luci-test-1-r0.apk" >/dev/null 2>&1 && ok "next install trusted" || bad "next install untrusted"

echo "== new package alone (apk add --allow-untrusted, no hand-placed key)"
R=$W/root-alone
mkdir -p "$R/etc/apk/keys"
"$APK" --root "$R" --initdb add --no-network --no-scripts || { echo "initdb failed"; exit 1; }
a add --allow-untrusted "$W/kmtest-2-r0.apk" || bad "add"
postinst_keys
[ -f "$R/etc/apk/keys/km-openwrt.pem" ] && ok "postinst added km-openwrt.pem" || bad "no km-openwrt.pem"
a del kmtest || bad "del"
a add "$W/luci-test-1-r0.apk" >/dev/null 2>&1 && ok "trusted after removing the package" || bad "untrusted after removing the package"

echo "== upgrade old -> new"
newroot up
a add "$W/kmtest-1-r0.apk" || bad "add old"
a add --upgrade "$W/kmtest-2-r0.apk" || bad "upgrade"
[ -f "$R/etc/apk/keys/km-openwrt.pem" ] && echo "  km-openwrt.pem kept by the upgrade" || echo "  the upgrade removed km-openwrt.pem (owned by the old package)"
[ -f "$R/etc/apk/keys/km-openwrt-kmvpn.pem" ] && ok "package key installed" || bad "no package key"
postinst_keys
[ -f "$R/etc/apk/keys/km-openwrt.pem" ] && ok "km-openwrt.pem there after the postinst" || bad "km-openwrt.pem missing after the postinst"
a del kmtest || bad "del"
[ -f "$R/etc/apk/keys/km-openwrt.pem" ] && ok "km-openwrt.pem kept after removal" || bad "km-openwrt.pem deleted by removal"
a add "$W/luci-test-1-r0.apk" >/dev/null 2>&1 && ok "next install trusted" || bad "next install untrusted"

exit $fail
