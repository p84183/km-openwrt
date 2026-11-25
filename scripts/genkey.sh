#!/bin/sh
# Generate the key pair used to sign the .apk packages (OpenWrt 25.12+).
# Run once, on your own computer:
#   scripts/genkey.sh [directory]      default: ~/.km-openwrt-keys
# Then put the private key into the GitHub secret APK_SIGN_KEY:
#   gh secret set APK_SIGN_KEY < ~/.km-openwrt-keys/km-openwrt.key
# Keep the private key out of the repository. The public key (.pem) is what
# routers install into /etc/apk/keys/; CI also publishes it as km-openwrt.pem.
set -e
dir=${1:-$HOME/.km-openwrt-keys}
key=$dir/km-openwrt.key pub=$dir/km-openwrt.pem
[ ! -e "$key" ] || { echo "$key already exists; not overwriting" >&2; exit 1; }
mkdir -p "$dir"
chmod 700 "$dir"
(umask 077; openssl ecparam -name prime256v1 -genkey -noout -out "$key")
openssl ec -in "$key" -pubout -out "$pub" 2>/dev/null
echo "private key: $key   (secret, back it up somewhere safe)"
echo "public key:  $pub"
echo
echo "next: gh secret set APK_SIGN_KEY -R p84183/km-openwrt < \"$key\""
