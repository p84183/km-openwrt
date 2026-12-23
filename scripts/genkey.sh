#!/bin/sh
# Generate the key pairs used to sign the packages:
#   km-openwrt.key / .pem              ECDSA, signs .apk packages (OpenWrt 25.12+)
#   km-openwrt.usign.key / .usign.pub  usign, signs the opkg feed index (24.10 and older)
# Run once, on your own computer:
#   scripts/genkey.sh [directory]      default: ~/.km-openwrt-keys
# Then put the private keys into the GitHub secrets APK_SIGN_KEY / OPKG_SIGN_KEY:
#   gh secret set APK_SIGN_KEY < ~/.km-openwrt-keys/km-openwrt.key
#   gh secret set OPKG_SIGN_KEY < ~/.km-openwrt-keys/km-openwrt.usign.key
# A key that already exists is kept, so running it again only adds the missing one.
# Keep the private key out of the repository. The public keys' home is
# key/km-openwrt.pem and key/km-openwrt.usign.pub in the repo (every
# build ships them as the pinned keys, and CI refuses a signing secret
# that does not match them); after generating new keys, copy the public
# halves there and to cmd/kmvpn-installer/ (the installer's embedded
# copies) -- see docs/FEED.md.
set -e
dir=${1:-$HOME/.km-openwrt-keys}
key=$dir/km-openwrt.key pub=$dir/km-openwrt.pem
mkdir -p "$dir"
chmod 700 "$dir"
if [ -e "$key" ]; then
	echo "$key already exists; kept"
else
	(umask 077; openssl ecparam -name prime256v1 -genkey -noout -out "$key")
	openssl ec -in "$key" -pubout -out "$pub" 2>/dev/null
	echo "private key: $key   (secret, back it up somewhere safe)"
	echo "public key:  $pub"
	echo "next: gh secret set APK_SIGN_KEY -R p84183/km-openwrt < \"$key\""
fi
echo
if [ -e "$dir/km-openwrt.usign.key" ]; then
	echo "$dir/km-openwrt.usign.key already exists; kept"
else
	(cd "$(dirname "$0")/.." && go run ./tools/opkgfeed keygen -out "$dir")
	echo "next: gh secret set OPKG_SIGN_KEY -R p84183/km-openwrt < \"$dir/km-openwrt.usign.key\""
fi
