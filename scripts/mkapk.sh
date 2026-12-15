#!/bin/sh
# Build OpenWrt 25.12+ .apk packages (apk-tools v3) from the same files as
# the ipk. Needs an apk binary with "mkpkg", e.g. the one in the OpenWrt SDK:
#   APK=<sdk>/staging_dir/host/bin/apk scripts/mkapk.sh <version> <label> <kmvpn-binary>
#   APK=... scripts/mkapk.sh <version> luci
# Set APK_SIGN_KEY to an ECDSA (prime256v1) private key in PEM format to sign
# the packages (needs "fakeroot" unless run as root; see scripts/genkey.sh); without it they are unsigned and the
# router needs "apk add --allow-untrusted".
set -e
: "${APK:?set APK to an apk-tools v3 binary}"
ver=$1 label=$2 bin=$3
root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
as_root=
if [ "$(id -u)" != 0 ]; then
	command -v fakeroot >/dev/null || { echo "mkapk.sh: needs fakeroot (files must belong to root)" >&2; exit 1; }
	as_root=fakeroot
fi

meta() {
	set -- --info "version:$ver" --info "arch:noarch" --info "license:Proprietary" \
		--info "origin:km-openwrt" --info "url:https://github.com/p84183/km-openwrt" \
		--info "maintainer:km-openwrt" "$@"
	[ -z "$APK_SIGN_KEY" ] || set -- --sign "$APK_SIGN_KEY" "$@"
	# apk records the owner of each file. Without root that is the build user,
	# which the router does not know, so everything would belong to "nobody".
	$as_root "$APK" mkpkg "$@"
}

if [ "$label" = luci ]; then
	mkdir -p "$work/files"
	cp -R "$root/openwrt/luci-app-kmvpn/htdocs" "$work/files/www"
	cp -R "$root/openwrt/luci-app-kmvpn/root/." "$work/files/"
	cp -R "$root/dist/luci-i18n/." "$work/files/"  # made by build.sh
	meta --info "name:luci-app-kmvpn" --info "description:LuCI page for KM VPN" \
		--info "depends:kmvpn luci-base" \
		--script "post-install:$root/openwrt/luci-app-kmvpn/control/postinst" \
		--script "post-upgrade:$root/openwrt/luci-app-kmvpn/control/postinst" \
		--files "$work/files" --output "$root/dist/luci-app-kmvpn-$ver.apk"
	exit 0
fi

mkdir -p "$work/files/usr/bin" "$work/files/lib/apk/packages"
cp -R "$root/openwrt/kmvpn/files/." "$work/files/"
cp "$bin" "$work/files/usr/bin/kmvpn"
echo "$label" > "$work/files/usr/share/kmvpn/pkgarch"
chmod 755 "$work/files/usr/bin/kmvpn"
if [ -n "$APK_SIGN_KEY" ] && [ -f "$root/dist/km-openwrt.pem" ]; then
	mkdir -p "$work/files/etc/apk/keys"
	cp "$root/dist/km-openwrt.pem" "$work/files/etc/apk/keys/km-openwrt.pem"
fi
printf '%s\n' /etc/config/kmvpn /etc/config/kmvpn_feed > "$work/files/lib/apk/packages/kmvpn.conffiles"
meta --info "name:kmvpn" --info "description:KM VPN client for OpenWrt ($label)" \
	--info "depends:kmod-tun ca-bundle" \
	--script "post-install:$root/openwrt/kmvpn/control/postinst" \
	--script "post-upgrade:$root/openwrt/kmvpn/control/postinst" \
	--script "pre-deinstall:$root/openwrt/kmvpn/control/prerm" \
	--files "$work/files" --output "$root/dist/kmvpn-$ver-$label.apk"
