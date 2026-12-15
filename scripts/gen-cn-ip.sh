#!/bin/sh
# Regenerate the built-in mainland China IPv4 list used by "smart" mode
# from APNIC (routers also update it online, see `kmvpn cnip update`).
# The conversion is the same Go code the router uses: exact CIDR blocks
# and a "# apnic YYYYMMDD" header.
set -e
cd "$(dirname "$0")/.."
out=${1:-openwrt/kmvpn/files/usr/share/kmvpn/cn_ip.txt}
curl -fsSL https://ftp.apnic.net/apnic/stats/apnic/delegated-apnic-latest |
	go run ./cmd/kmvpn cnip convert > "$out.tmp"
mv "$out.tmp" "$out"
head -1 "$out"
