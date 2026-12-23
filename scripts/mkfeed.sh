#!/bin/sh
# Assemble the package feed (see docs/FEED.md) from dist/ into dist/feed/:
#   VERSION, km-openwrt.pem, km-openwrt.usign.pub
#   apk/<label>/  kmvpn + luci-app-kmvpn .apk, packages.adb (signed), files.txt
#   ipk/<label>/  kmvpn + luci-app-kmvpn .ipk, Packages(.gz/.sig), files.txt
# Run after build.sh (all targets), with the same APK / APK_SIGN_KEY /
# OPKG_SIGN_KEY environment:
#   scripts/mkfeed.sh
# Without APK (no .apk built) only the ipk half is made; without the keys the
# indexes are unsigned (fine for a test, routers will refuse them).
set -e
cd "$(dirname "$0")/.."
[ -f dist/VERSION ] || { echo "run build.sh first" >&2; exit 1; }
out=dist/feed
rm -rf dist/feed
mkdir -p "$out"
cp dist/VERSION "$out/VERSION"
for k in km-openwrt.pem km-openwrt.usign.pub; do
	[ ! -f "dist/$k" ] || cp "dist/$k" "$out/"
done

# "<sha256>  <name>" for every file, what "kmvpn feed sync" downloads
list() {
	(cd "$1" && sha256sum -- *) > dist/files.txt.tmp
	mv dist/files.txt.tmp "$1/files.txt"
}

for ipk in dist/kmvpn_*.ipk; do
	[ -f "$ipk" ] || { echo "no .ipk in dist/, run build.sh first" >&2; exit 1; }
	# kmvpn_<version>_<label>.ipk; the label may contain "_" (x86_64)
	label=${ipk#dist/kmvpn_*_}
	label=${label%.ipk}
	d=$out/ipk/$label
	mkdir -p "$d"
	cp "$ipk" dist/luci-app-kmvpn_*_all.ipk "$d/"
	dist/opkgfeed index "$d"
	[ -z "$OPKG_SIGN_KEY" ] || dist/opkgfeed sign -key "$OPKG_SIGN_KEY" "$d/Packages"
	list "$d"

	[ -n "$APK" ] || continue
	apk=$(ls dist/kmvpn-*-"$label".apk 2>/dev/null || true)
	[ -n "$apk" ] || continue
	d=$out/apk/$label
	mkdir -p "$d"
	cp "$apk" dist/luci-app-kmvpn-*.apk "$d/"
	# mkndx checks the packages' signatures: trust our own key for that
	set -- --output "$d/packages.adb"
	if [ -n "$APK_SIGN_KEY" ] && [ -f dist/km-openwrt.pem ]; then
		mkdir -p dist/apk-keys
		cp dist/km-openwrt.pem dist/apk-keys/
		set -- "$@" --keys-dir "$PWD/dist/apk-keys" --sign-key "$APK_SIGN_KEY"
	else
		set -- "$@" --allow-untrusted
	fi
	"$APK" mkndx "$@" "$d"/*.apk
	list "$d"
done
# the LuCI packages may carry the embedded feed token
find "$out" -name 'luci-app-kmvpn*' -exec chmod 600 {} +
find "$out" -type f | sort
du -sh "$out"
