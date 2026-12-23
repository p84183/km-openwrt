#!/bin/sh
# Settings export -> import with the real uci of OpenWrt 25.12 and 24.10
# (docker images openwrt/rootfs), with and without secrets. The unit
# tests use an in-memory uci; this one caught that uci drops an option
# set to '' (an export re-imported after any change always failed).
#   scripts/test-settings-uci.sh [image ...]
set -eu
cd "$(dirname "$0")/.."
images=${*:-openwrt/rootfs:x86-64-25.12.6 openwrt/rootfs:x86-64-24.10.5}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o "$tmp/kmvpn" ./cmd/kmvpn
cp openwrt/kmvpn/files/etc/config/kmvpn "$tmp/kmvpn.conf"
cp openwrt/kmvpn/files/etc/config/kmvpn_feed "$tmp/"
cat > "$tmp/inner.sh" <<'IN'
set -u
fail() { echo "FAIL: $*"; exit 1; }
cp /t/kmvpn /usr/bin/kmvpn
cp /t/kmvpn_feed /etc/config/kmvpn_feed; cp /t/kmvpn.conf /etc/config/kmvpn
# stub init scripts: record which services an import restarts
for s in kmvpn kmvpn-feed; do
  printf '#!/bin/sh\necho %s >> /tmp/restarts\n' "$s" > /etc/init.d/$s
  chmod 755 /etc/init.d/$s
done
. /etc/openwrt_release; echo "== $DISTRIB_RELEASE"
uci set kmvpn.main.account=12345; uci set kmvpn.main.password="p@ss'word"; uci commit kmvpn
for secrets in "" -secrets; do
  kmvpn settings export $secrets > /tmp/e.json || fail "export $secrets"
  grep -q '"cn_update_url": ""' /tmp/e.json || fail "export has no empty field"
  # unchanged: nothing applied, nothing restarted
  rm -f /tmp/restarts
  kmvpn settings import -file /tmp/e.json >/dev/null || fail "import unchanged $secrets"
  [ ! -e /tmp/restarts ] || fail "unchanged import restarted $(cat /tmp/restarts)"
  # one VPN field changed: applied, only kmvpn restarted
  uci set kmvpn.main.mode=smart; uci commit kmvpn
  kmvpn settings import -file /tmp/e.json || fail "import after change $secrets"
  [ "$(uci get kmvpn.main.mode)" = global ] || fail "mode not restored"
  [ "$(uci -q get kmvpn.main.password)" = "p@ss'word" ] || fail "password lost"
  [ "$(cat /tmp/restarts)" = kmvpn ] || fail "restarts: $(cat /tmp/restarts)"
  # an update field changed: only kmvpn-feed restarted
  rm -f /tmp/restarts
  uci set kmvpn_feed.feed.upgrade_time=05:30; uci commit kmvpn_feed
  kmvpn settings import -file /tmp/e.json >/dev/null || fail "import update change $secrets"
  [ "$(uci get kmvpn_feed.feed.upgrade_time)" = 04:00 ] || fail "upgrade_time not restored"
  [ "$(cat /tmp/restarts)" = kmvpn-feed ] || fail "restarts: $(cat /tmp/restarts)"
  # a set field cleared by "" in the file
  uci set kmvpn.main.cn_update_url=https://example.com/cn.txt; uci commit kmvpn
  kmvpn settings import -file /tmp/e.json >/dev/null || fail "import clearing $secrets"
  [ -z "$(uci -q get kmvpn.main.cn_update_url)" ] || fail "cn_update_url not cleared"
  echo "ok ${secrets:-no secrets}"
done
IN
for img in $images; do
  docker run --rm -v "$tmp:/t:ro" "$img" sh /t/inner.sh
done
