#!/bin/sh
# Cross-compile kmvpn for common OpenWrt CPUs and build .ipk files into dist/.
#   ./build.sh                 all targets
#   ./build.sh mipsel aarch64  only these
set -e
cd "$(dirname "$0")"

VERSION=${VERSION:-$(git describe --tags --always --dirty 2>/dev/null | sed 's/^v//')}
VERSION=${VERSION:-0.0.0}
case "$VERSION" in [0-9]*) ;; *) VERSION="0.0.0-$VERSION" ;; esac
export SOURCE_DATE_EPOCH=${SOURCE_DATE_EPOCH:-$(git log -1 --format=%ct 2>/dev/null || date +%s)}

# label  GOARCH  extra env                OpenWrt package archs it fits
TARGETS="
mipsel   mipsle  GOMIPS=softfloat         mipsel_24kc,mipsel_74kc,mipsel_mips32 (MT7621/MT7628...)
mips     mips    GOMIPS=softfloat         mips_24kc,mips_mips32 (ath79/QCA9558...)
armv7    arm     GOARM=7                  arm_cortex-a7/a9/a15/a53 32-bit (IPQ40xx, MT7623, Pi2...)
armv5    arm     GOARM=5                  arm_arm926ej-s,arm_xscale,armv5/v6 舊機
aarch64  arm64   -                        aarch64_cortex-a53/a72/generic (MT7981/MT7986, IPQ807x, Pi3/4...)
x86_64   amd64   -                        x86_64
i386     386     GO386=softfloat          i386_pentium4,i386_pentium-mmx
"

# apk (OpenWrt 25.12+) needs "<x.y.z>[_pN]-r0" versions
APK_VERSION=$(echo "$VERSION" | sed -E 's/^([0-9.]+)-([0-9]+)-g[0-9a-f]+.*/\1_p\2/; s/^([0-9.]+)(_p[0-9]+)?.*/\1\2/')-r0

want="$*"
# dist/luci-keys holds the embedded feed token while packaging;
# never leave it sitting in dist/ afterwards
trap 'rm -rf dist/luci-keys' EXIT
mkdir -p dist/bin
rm -f dist/*.ipk dist/*.apk dist/km-openwrt.pem dist/km-openwrt.usign.pub
go build -o dist/mkipk ./tools/mkipk
go build -o dist/opkgfeed ./tools/opkgfeed
echo "$VERSION" > dist/VERSION   # = "kmvpn version"; scripts/mkfeed.sh publishes it

# The pinned public keys live in the repo (key/km-openwrt.pem and
# key/km-openwrt.usign.pub; updating them: docs/FEED.md). Every build
# ships them -- in the kmvpn package as /usr/share/kmvpn/km-openwrt-pin.*
# for kmvpn-upgrade to verify against, in luci-app-kmvpn for the first
# install, and next to the packages -- signed or not, so an unsigned
# PR build packages the same files a release does. When a signing key
# is present its public half must be the pinned one: a secret that
# does not match the repo keys fails the build instead of silently
# shipping packages routers will refuse.
cp key/km-openwrt.pem dist/km-openwrt.pem
cp key/km-openwrt.usign.pub dist/km-openwrt.usign.pub
fp=$(awk '/public key/ { print $NF }' key/km-openwrt.usign.pub)
case "$fp" in
*[!0-9a-f]* | "") echo "key/km-openwrt.usign.pub: no fingerprint in the public key comment" >&2; exit 1 ;;
esac
[ "${#fp}" = 16 ] || { echo "key/km-openwrt.usign.pub: fingerprint '$fp' is not 16 hex digits" >&2; exit 1; }
opkg_key="dist/km-openwrt.usign.pub:/etc/opkg/keys/$fp"
if [ -n "$APK_SIGN_KEY" ]; then
	openssl ec -in "$APK_SIGN_KEY" -pubout 2>/dev/null | cmp -s - key/km-openwrt.pem ||
		{ echo "APK_SIGN_KEY does not match key/km-openwrt.pem" >&2; exit 1; }
fi
if [ -n "$OPKG_SIGN_KEY" ]; then
	dist/opkgfeed pubkey -key "$OPKG_SIGN_KEY" -out dist/.usign.pub >/dev/null
	cmp -s dist/.usign.pub key/km-openwrt.usign.pub ||
		{ echo "OPKG_SIGN_KEY does not match key/km-openwrt.usign.pub" >&2; exit 1; }
	rm -f dist/.usign.pub
fi
pin_keys="key/km-openwrt.pem:/usr/share/kmvpn/km-openwrt-pin.pem key/km-openwrt.usign.pub:/usr/share/kmvpn/km-openwrt-pin.usign.pub"

echo "$TARGETS" | while read -r label goarch extra fits; do
	[ -n "$label" ] || continue
	if [ -n "$want" ] && ! echo " $want " | grep -q " $label "; then continue; fi
	bin=dist/bin/kmvpn-$label
	echo ">> $label ($goarch $extra)"
	env CGO_ENABLED=0 GOOS=linux GOARCH=$goarch $( [ "$extra" = - ] || echo "$extra" ) \
		go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o "$bin" ./cmd/kmvpn
	# which feed directory (apk/<label>, ipk/<label>) kmvpn-upgrade uses
	echo "$label" > "dist/bin/pkgarch-$label"
	[ -z "$APK" ] || scripts/mkapk.sh "$APK_VERSION" "$label" "$bin"
	dist/mkipk -name kmvpn -version "$VERSION" -arch all \
		-depends "libc, kmod-tun, ca-bundle" \
		-desc "KM VPN client for OpenWrt ($label: $fits)" \
		-conffiles /etc/config/kmvpn:600,/etc/config/kmvpn_feed:600 \
		-preinst openwrt/kmvpn/control/preinst \
		-postinst openwrt/kmvpn/control/postinst -prerm openwrt/kmvpn/control/prerm \
		-out "dist/kmvpn_${VERSION}_${label}.ipk" \
		"$bin:/usr/bin/kmvpn" "dist/bin/pkgarch-$label:/usr/share/kmvpn/pkgarch" openwrt/kmvpn/files:/ $opkg_key $pin_keys
done

# LuCI translations: po/<lang>/kmvpn.po -> /usr/lib/lua/luci/i18n/kmvpn.<lc>.lmo
# (same file names as luci.mk; zh_Hant is "zh-tw" there)
go build -o dist/po2lmo ./tools/po2lmo
rm -rf dist/luci-i18n && mkdir -p dist/luci-i18n/usr/lib/lua/luci/i18n
for po in openwrt/luci-app-kmvpn/po/*/kmvpn.po; do
	lang=$(basename "$(dirname "$po")")
	case $lang in zh_Hant) lc=zh-tw ;; zh_Hans) lc=zh-cn ;; *) lc=$lang ;; esac
	dist/po2lmo "$po" "dist/luci-i18n/usr/lib/lua/luci/i18n/kmvpn.$lc.lmo"
done

# luci-app-kmvpn installs kmvpn itself when it is missing (kmvpn-setup), so it
# does not depend on it and carries the public keys that check the download.
# With FEED_TOKEN_FILE set it also carries the private feed's read-only token
# as the default (never shown or written to the config; the token field is
# left empty to use it), so installing the LuCI package alone is enough.
# That makes the LuCI package itself a secret; CI embeds it on tag
# (stable), main (test) and verify dispatch builds (verify only
# checks it, never uploads or publishes), never on PR builds
# (secret FEED_TOKEN, see docs/FEED.md).
rm -rf dist/luci-keys && mkdir -p dist/luci-keys/usr/share/kmvpn-setup/keys
cp dist/km-openwrt.pem dist/luci-keys/usr/share/kmvpn-setup/keys/km-openwrt.pem
cp dist/km-openwrt.usign.pub "dist/luci-keys/usr/share/kmvpn-setup/keys/$fp"
if [ -n "$FEED_TOKEN_FILE" ]; then
	[ -s "$FEED_TOKEN_FILE" ] || { echo "FEED_TOKEN_FILE=$FEED_TOKEN_FILE is empty or missing" >&2; exit 1; }
	cp "$FEED_TOKEN_FILE" dist/luci-keys/usr/share/kmvpn-setup/feed-token
	chmod 600 dist/luci-keys/usr/share/kmvpn-setup/feed-token
	echo "embedding the feed token in luci-app-kmvpn (the package is now a secret)"
fi

dist/mkipk -name luci-app-kmvpn -version "$VERSION" -arch all -section luci \
	-depends "luci-base" \
	-desc "LuCI page for KM VPN" \
	-postinst openwrt/luci-app-kmvpn/control/postinst \
	-out "dist/luci-app-kmvpn_${VERSION}_all.ipk" \
	openwrt/luci-app-kmvpn/htdocs:/www openwrt/luci-app-kmvpn/root:/ dist/luci-i18n:/ dist/luci-keys:/

[ -z "$APK" ] || scripts/mkapk.sh "$APK_VERSION" luci

# with the feed token embedded the LuCI packages are secrets
if [ -n "$FEED_TOKEN_FILE" ]; then
	chmod 600 dist/luci-app-kmvpn_*.ipk dist/luci-app-kmvpn-*.apk 2>/dev/null || true
fi

ls -l dist/*.ipk dist/*.apk dist/*.pem 2>/dev/null || true
