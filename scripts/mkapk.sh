#!/bin/sh
# Build OpenWrt 25.12+ .apk packages (apk-tools v3) from the same files as
# the ipk. Needs an apk binary with "mkpkg", e.g. the one in the OpenWrt SDK:
#   APK=<sdk>/staging_dir/host/bin/apk scripts/mkapk.sh <version> <label> <kmvpn-binary>
#   APK=... scripts/mkapk.sh <version> luci
# Set APK_SIGN_KEY to an ECDSA (prime256v1) private key in PEM format to sign
# the packages (see scripts/genkey.sh); without it they are unsigned and the
# router needs "apk add --allow-untrusted". Uses sudo when not run as root.
set -e
: "${APK:?set APK to an apk-tools v3 binary}"
ver=$1 label=$2 bin=$3
root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
as_root=
[ "$(id -u)" = 0 ] || as_root=sudo
trap '$as_root rm -rf "$work"' EXIT

meta() {
	set -- --info "version:$ver" --info "arch:noarch" --info "license:Proprietary" \
		--info "origin:km-openwrt" --info "url:https://github.com/p84183/km-openwrt" \
		--info "maintainer:km-openwrt" "$@"
	[ -z "$APK_SIGN_KEY" ] || set -- --sign "$APK_SIGN_KEY" "$@"
	# apk records the owner of each file. Without root that is the build user,
	# which the router does not know, so everything would belong to "nobody".
	# (fakeroot does not work with the SDK's apk, which brings its own libc.)
	$as_root chown -R 0:0 "$work/files"
	# mkpkg also runs as root: the embedded feed-token is 0600, so after
	# the chown above an unprivileged mkpkg cannot read it
	$as_root "$APK" mkpkg "$@"
	# hand the package back to the build user
	out=
	while [ $# -gt 0 ]; do
		[ "$1" = --output ] && out=$2
		shift
	done
	[ -z "$as_root" ] || [ -z "$out" ] || $as_root chown "$(id -u):$(id -g)" "$out"
}

if [ "$label" = luci ]; then
	mkdir -p "$work/files"
	cp -R "$root/openwrt/luci-app-kmvpn/htdocs" "$work/files/www"
	cp -R "$root/openwrt/luci-app-kmvpn/root/." "$work/files/"
	cp -R "$root/dist/luci-i18n/." "$work/files/"  # made by build.sh
	cp -R "$root/dist/luci-keys/." "$work/files/"  # made by build.sh
	meta --info "name:luci-app-kmvpn" --info "description:LuCI page for KM VPN" \
		--info "depends:luci-base" \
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
mkdir -p "$work/files/etc/apk/keys" "$work/files/usr/share/kmvpn"
# not km-openwrt.pem: that is the name users put there by hand (README),
# and apk deletes a package's files when it is removed (DECISIONS D6c).
# Shipped signed or not: the pinned keys come from key/ in the repo.
cp "$root/key/km-openwrt.pem" "$work/files/etc/apk/keys/km-openwrt-kmvpn.pem"
cp "$root/key/km-openwrt.pem" "$work/files/usr/share/kmvpn/km-openwrt-pin.pem"
cp "$root/key/km-openwrt.usign.pub" "$work/files/usr/share/kmvpn/km-openwrt-pin.usign.pub"
printf '%s\n' /etc/config/kmvpn /etc/config/kmvpn_feed > "$work/files/lib/apk/packages/kmvpn.conffiles"
# the UCI configs hold the password/token: root-only in the package
chmod 600 "$work/files/etc/config/kmvpn" "$work/files/etc/config/kmvpn_feed"
meta --info "name:kmvpn" --info "description:KM VPN client for OpenWrt ($label)" \
	--info "depends:kmod-tun ca-bundle" \
	--script "pre-install:$root/openwrt/kmvpn/control/preinst" \
	--script "pre-upgrade:$root/openwrt/kmvpn/control/preinst" \
	--script "post-install:$root/openwrt/kmvpn/control/postinst" \
	--script "post-upgrade:$root/openwrt/kmvpn/control/postinst" \
	--script "pre-deinstall:$root/openwrt/kmvpn/control/prerm" \
	--files "$work/files" --output "$root/dist/kmvpn-$ver-$label.apk"
