#!/bin/sh
# kmvpn-setup first install: internal name/version against the feed
# VERSION, exactly one kmvpn (at most one LuCI), pin key refreshed
# for apk add. Extracts the functions from the script itself.
#   sh scripts/test-setup.sh
set -u
root=$(cd "$(dirname "$0")/.." && pwd)
src="$root/openwrt/luci-app-kmvpn/root/usr/libexec/kmvpn-setup"
eval "$(sed -n '/^check_sums() {/,/^}/p; /^pkg_id() {/,/^}/p; /^check_pkg() {/,/^}/p; /^feed_version() {/,/^}/p; /^install_apk() {/,/^}/p; /^install_opkg() {/,/^}/p' "$src")"

fail=0
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
DIR=$work/up KEYS=$work/keys APK_KEYS=$work/apk-keys
mkdir -p "$DIR" "$KEYS" "$APK_KEYS"
echo pin-pem > "$KEYS/km-openwrt.pem"
echo pin-pub > "$KEYS/0123456789abcdef"
echo old-key > "$APK_KEYS/km-openwrt.pem"

apk() {
	echo "apk $*" >> "$work/apk.args"
	case "$1" in
	adbdump) cat "$2" ;;
	--keys-dir) [ -f "$2/km-openwrt.pem" ] ;;
	esac
}
opkg() {
	echo "opkg $*" >> "$work/opkg.args"
	[ "$1" = status ] && echo "Status: install user installed"
	true
}
usign() { return "${usign_rc:-0}"; }
mkipk() { # file package version
	local t
	t=$(mktemp -d)
	printf 'Package: %s\nVersion: %s\n' "$2" "$3" > "$t/control"
	(cd "$t" && tar -czf control.tar.gz ./control && tar -czf "$1" ./control.tar.gz)
	rm -rf "$t"
}
sums() { (cd "$DIR" && sha256sum -- kmvpn* luci* Packages Packages.sig 2>/dev/null) > "$DIR/files.txt"; }

# apk: VERSION 0.3.5-10-g<hash>, packages _p10-r0
rm -rf "$DIR"/*
echo 0.3.5-10-gabcdef0 > "$DIR/VERSION"
printf 'name: kmvpn\nversion: 0.3.5_p10-r0\n' > "$DIR/kmvpn-0.3.5_p10-r0-armv7.apk"
printf 'name: luci-app-kmvpn\nversion: 0.3.5_p10-r0\n' > "$DIR/luci-app-kmvpn-0.3.5_p10-r0.apk"
sums
: > "$work/apk.args"
check_sums && install_apk || { echo "FAIL apk setup install"; fail=1; }
grep -q 'apk add' "$work/apk.args" || { echo "FAIL apk setup add: $(cat "$work/apk.args")"; fail=1; }
[ "$(cat "$APK_KEYS/km-openwrt-kmvpn.pem")" = pin-pem ] && [ "$(cat "$APK_KEYS/km-openwrt.pem")" = old-key ] ||
	{ echo "FAIL apk pin key not refreshed beside hand-placed key"; fail=1; }
echo "ok   setup apk installs, pin key refreshed"

# old signed package under a new VERSION: refused, no add
printf 'name: kmvpn\nversion: 0.3.5-r0\n' > "$DIR/kmvpn-0.3.5_p10-r0-armv7.apk"
sums
: > "$work/apk.args"
if install_apk 2>/dev/null; then echo "FAIL setup old internal apk accepted"; fail=1; fi
grep -q 'apk add' "$work/apk.args" && { echo "FAIL setup add after internal mismatch"; fail=1; }
echo "ok   setup apk internal version != VERSION refused"

# duplicate LuCI, and missing VERSION
printf 'name: kmvpn\nversion: 0.3.5_p10-r0\n' > "$DIR/kmvpn-0.3.5_p10-r0-armv7.apk"
cp "$DIR/luci-app-kmvpn-0.3.5_p10-r0.apk" "$DIR/luci-app-kmvpn-0.3.5_p10-r0-copy.apk"
if install_apk 2>/dev/null; then echo "FAIL setup duplicate luci apk accepted"; fail=1; fi
rm "$DIR/luci-app-kmvpn-0.3.5_p10-r0-copy.apk" "$DIR/VERSION"
if install_apk 2>/dev/null; then echo "FAIL setup without VERSION accepted"; fail=1; fi
echo "ok   setup duplicate/missing VERSION refused"

# opkg: internal version must equal VERSION exactly
rm -rf "$DIR"/*
echo 0.3.5 > "$DIR/VERSION"
mkipk "$DIR/kmvpn_0.3.5_armv7.ipk" kmvpn 0.3.5
mkipk "$DIR/luci-app-kmvpn_0.3.5_all.ipk" luci-app-kmvpn 0.3.5
: > "$DIR/Packages"
for f in "$DIR"/*.ipk; do
	printf 'Filename: %s\nSHA256sum: %s\n\n' "${f##*/}" "$(sha256sum "$f" | cut -d' ' -f1)" >> "$DIR/Packages"
done
echo sig > "$DIR/Packages.sig"
sums
: > "$work/opkg.args"
check_sums && install_opkg || { echo "FAIL opkg setup install"; fail=1; }
grep -q 'opkg install' "$work/opkg.args" || { echo "FAIL opkg setup install args"; fail=1; }
echo "ok   setup opkg installs"

mkipk "$DIR/kmvpn_0.3.5_armv7.ipk" kmvpn 0.3.4
: > "$work/opkg.args"
if install_opkg 2>/dev/null; then echo "FAIL setup old internal ipk accepted"; fail=1; fi
grep -q 'opkg install' "$work/opkg.args" && { echo "FAIL setup opkg install after mismatch"; fail=1; }
mkipk "$DIR/kmvpn_0.3.5_armv7.ipk" kmvpn 0.3.5
mkipk "$DIR/kmvpn_0.3.5_aarch64.ipk" kmvpn 0.3.5
if install_opkg 2>/dev/null; then echo "FAIL setup duplicate kmvpn ipk accepted"; fail=1; fi
echo "ok   setup opkg internal mismatch/duplicate refused"

# unknown uploaded file refused by check_sums
echo x > "$DIR/evil.apk"
if check_sums 2>/dev/null; then echo "FAIL setup unknown file accepted"; fail=1; fi
echo "ok   setup unknown file refused"

exit $fail
