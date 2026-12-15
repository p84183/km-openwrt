#!/bin/sh
# Refresh the built-in line list (the default LuCI shows before the router
# has fetched its own copy) from the API's current /Member/GetLines answer.
# No account needed (Account=0, like the app before login). CI runs this
# before building; when the API cannot be reached the committed file stays.
set -e
cd "$(dirname "$0")/.."
out=openwrt/kmvpn/files/usr/share/kmvpn/lines.json
go run ./cmd/kmvpn lines -c /nonexistent -o "$out" >/dev/null
echo "$out: $(grep -c '"LineId"' "$out") lines"
