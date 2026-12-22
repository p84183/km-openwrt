#!/bin/sh
# Version comparison in kmvpn-upgrade: the feed version against both
# installed pieces (kmvpn and luci-app-kmvpn). Extracts the functions
# from the script itself, so it tests what ships.
#   sh scripts/test-upgrade-version.sh
set -u
root=$(cd "$(dirname "$0")/.." && pwd)
src="$root/openwrt/kmvpn/files/usr/sbin/kmvpn-upgrade"

# ver_key, norm_ver, newer_than, is_newer, ui_version
eval "$(sed -n '/^ver_key() {/,/^}/p; /^norm_ver() {/,/^}/p; /^newer_than() {/,/^}/p; /^is_newer() {/,/^}/p; /^ui_version() {/,/^}/p' "$src")"

fail=0
check() { # description expected(0=newer,1=not) latest current ui_current
	latest=$3 current=$4 ui_current=$5
	if is_newer; then got=0; else got=1; fi
	if [ "$got" = "$2" ]; then
		echo "ok   $1"
	else
		echo "FAIL $1: latest=$3 current=$4 ui=$5 expected newer=$2 got $got"
		fail=1
	fi
}

check "both current"            1 0.3.5 0.3.5 0.3.5
check "kmvpn old"               0 0.3.5 0.3.4 0.3.5
check "ui old (the bug)"        0 0.3.5 0.3.5 0.3.4
check "both old"                0 0.3.5 0.3.4 0.3.3
check "feed older than both"    1 0.3.4 0.3.5 0.3.5
check "feed older, ui older"    0 0.3.4 0.3.5 0.3.3
check "commits after tag"       0 0.3.5-10-gabcdef0 0.3.5-2-g1234567 0.3.5-10
check "ui apk _p spelling"      1 0.3.5-10-gabcdef0 0.3.5-10-gabcdef0 0.3.5_p10-r0
check "ui apk old _p"           0 0.3.5-10-gabcdef0 0.3.5-10-gabcdef0 0.3.5_p2-r0
check "ui apk -r suffix"        1 0.3.5 0.3.5 0.3.5-r0
check "ui ipk spelling"         1 0.3.5-10-gabcdef0 0.3.5-10-gabcdef0 0.3.5-10-gabcdef0
check "ui not installed"        1 0.3.5 0.3.5 ""
check "ui unreadable"           1 0.3.5 0.3.5 "unknown"
check "ui unreadable, kmvpn old" 0 0.3.5 0.3.4 "unknown"
check "kmvpn unreadable differs" 0 0.3.5 "dev" 0.3.5
check "dirty build"             1 0.3.5 0.3.5-dirty 0.3.5
check "no latest"               1 "" 0.3.5 0.3.4

# norm_ver display spelling
[ "$(norm_ver 0.3.5_p10-r0)" = "0.3.5-10" ] || { echo "FAIL norm_ver _p"; fail=1; }
[ "$(norm_ver 0.3.5-r0)" = "0.3.5" ] || { echo "FAIL norm_ver -r"; fail=1; }
[ "$(norm_ver 0.3.5-10-gabcdef0)" = "0.3.5-10-gabcdef0" ] || { echo "FAIL norm_ver ipk"; fail=1; }
echo "ok   norm_ver"

# ui_version parsing, with stub package managers first in PATH
stub=$(mktemp -d)
trap 'rm -rf "$stub"' EXIT
cat > "$stub/apk" <<'EOF'
#!/bin/sh
echo "luci-app-kmvpn-0.3.5_p10-r0 noarch {luci-app-kmvpn} (Proprietary) [installed]"
EOF
chmod +x "$stub/apk"
got=$(PATH="$stub:$PATH" ui_version)
[ "$got" = "0.3.5-10" ] || { echo "FAIL ui_version apk: $got"; fail=1; }
echo "ok   ui_version apk"

# opkg path: hide apk by using a PATH with only the stub dir + coreutils
rm "$stub/apk"
cat > "$stub/opkg" <<'EOF'
#!/bin/sh
printf 'Package: luci-app-kmvpn\nVersion: 0.3.4-5-g1234567\nStatus: install user installed\n'
EOF
chmod +x "$stub/opkg"
# command -v apk must fail: run with a PATH that has no apk. awk/sed are
# needed, so link them in.
for c in awk sed; do ln -s "$(command -v $c)" "$stub/$c"; done
got=$(PATH="$stub" ui_version)
[ "$got" = "0.3.4-5-g1234567" ] || { echo "FAIL ui_version opkg: $got"; fail=1; }
echo "ok   ui_version opkg"

cat > "$stub/opkg" <<'EOF'
#!/bin/sh
printf 'Package: luci-app-kmvpn\nVersion: 0.3.4\nStatus: unknown ok not-installed\n'
EOF
got=$(PATH="$stub" ui_version)
[ -z "$got" ] || { echo "FAIL ui_version opkg not-installed: $got"; fail=1; }
echo "ok   ui_version opkg not-installed"

exit $fail
