#!/bin/sh
# With the real opkg of OpenWrt 24.10 (docker image openwrt/rootfs):
# when the kmvpn preinst refuses (DECISIONS D6f: the update-settings
# record cannot be written), an upgrade or a forced downgrade with
# --force-downgrade must leave the installed kmvpn in place.
# --force-reinstall removes it before preinst runs, which is why the
# installer and "kmvpn-upgrade -f" only use it for the same version.
#   scripts/test-opkg-abort.sh      (after ./build.sh x86_64)
set -eu
cd "$(dirname "$0")/.."
img=${IMAGE:-openwrt/rootfs:x86-64-24.10.5}
new=$(ls dist/kmvpn_*_x86_64.ipk | head -1)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/old/usr/bin"
printf '#!/bin/sh\necho old\n' > "$tmp/old/usr/bin/kmvpn"
# older (plain upgrade) and newer (forced downgrade) than the build
go run ./tools/mkipk -name kmvpn -version 0.0.1 -arch x86_64 -out "$tmp/old-up.ipk" "$tmp/old/usr/bin/kmvpn:/usr/bin/kmvpn" >/dev/null
go run ./tools/mkipk -name kmvpn -version 99.0.0 -arch x86_64 -out "$tmp/old-down.ipk" "$tmp/old/usr/bin/kmvpn:/usr/bin/kmvpn" >/dev/null
go run ./tools/mkipk -name kmod-tun -version 99 -arch x86_64 -out "$tmp/kmod-tun.ipk" >/dev/null
cp "$new" "$tmp/new.ipk"
cat > "$tmp/inner.sh" <<'IN'
set -u
fail() { echo "FAIL: $*"; exit 1; }
mkdir -p /var/lock   # no procd/boot here
opkg install /t/kmod-tun.ipk >/dev/null 2>&1 || fail "stub kmod-tun"
for opts in "" --force-downgrade; do
  opkg remove kmvpn >/dev/null 2>&1
  old=/t/old-up.ipk; [ -n "$opts" ] && old=/t/old-down.ipk
  opkg install $old >/tmp/o 2>&1 || { cat /tmp/o; fail "old package"; }
  grep -q "echo old" /usr/bin/kmvpn 2>/dev/null || fail "old package not installed"
  # preinst cannot clear/write its record: non-empty directories in the way
  mkdir -p /etc/kmvpn-feed-prev/x /tmp/kmvpn-feed-prev/x
  if opkg install $opts /t/new.ipk >/tmp/out 2>&1; then cat /tmp/out; fail "install with a refusing preinst succeeded ($opts)"; fi
  grep -q 'kmvpn preinst' /tmp/out || { cat /tmp/out; fail "preinst did not refuse ($opts)"; }
  grep -q "echo old" /usr/bin/kmvpn 2>/dev/null || fail "old kmvpn gone after an aborted install ($opts)"
  rm -rf /etc/kmvpn-feed-prev /tmp/kmvpn-feed-prev
  echo "ok   aborted install keeps the old kmvpn (opkg install ${opts:-<plain>})"
done
IN
docker run --rm -v "$tmp:/t:ro" "$img" sh /t/inner.sh
