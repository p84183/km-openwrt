#!/bin/sh
# Regenerate the mainland China IPv4 list used by "smart" mode from APNIC.
set -e
out=${1:-openwrt/kmvpn/files/usr/share/kmvpn/cn_ip.txt}
curl -fsSL https://ftp.apnic.net/stats/apnic/delegated-apnic-latest |
awk -F'|' '$2=="CN" && $3=="ipv4" { n=$5; b=32; while (n>1) { n/=2; b-- } print $4"/"b }' > "$out.tmp"
mv "$out.tmp" "$out"
wc -l "$out"
