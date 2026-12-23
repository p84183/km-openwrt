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


# upgrade_opkg: a UI-only install must not hold the kill switch or mark
# $LOG.ran (nothing to recover); replacing kmvpn must do both. Stub the
# feed sync, signature check, package manager and the hold itself.
eval "$(sed -n '/^older_than() {/,/^# is there an update/p; /^upgrade_apk() {/,/^}/p; /^upgrade_opkg() {/,/^}/p' "$src" | sed 's|/usr/bin/kmvpn|kmvpn_stub|g')"
work=$(mktemp -d)
trap 'rm -rf "$stub" "$work"' EXIT
DIR=$work
LOG=$work/upgrade.log
url=https://example.invalid
force=
hold_calls=0
hold_kill_switch() { hold_calls=$((hold_calls + 1)); }
echo pin-pem > "$work/pin.pem"
echo pin-pub > "$work/pin.pub"
APK_PIN=$work/pin.pem USIGN_PIN=$work/pin.pub
usign() { echo "$*" > "$work/usign.args"; return "${usign_rc:-0}"; }
# a real .ipk shape: control.tar.gz holding ./control
mkipk() { # file package version
	local t
	t=$(mktemp -d)
	printf 'Package: %s\nVersion: %s\n' "$2" "$3" > "$t/control"
	(cd "$t" && tar -czf control.tar.gz ./control && tar -czf "$1" ./control.tar.gz)
	rm -rf "$t"
}
opkg() {
	case "$1" in
	status) printf 'Package: luci-app-kmvpn\nStatus: install user installed\n' ;;
	install) echo "$*" > "$work/opkg-install.args"; return "${opkg_rc:-0}" ;;
	esac
}
kmvpn_stub() { # feed sync -url U -path <apk|ipk>/ARCH -dir D
	local d= path=
	while [ $# -gt 0 ]; do
		case "$1" in -dir) d=$2 ;; -path) path=$2 ;; esac
		shift
	done
	mkdir -p "$d"
	rm -f "$d"/*.ipk "$d"/*.apk
	case "$path" in
	apk/*)
		# adbdump stub below prints the file: name/version lines
		printf 'name: kmvpn\nversion: %s\n' "${stub_kmvpn_ver:-0.3.5-r0}" > "$d/kmvpn-0.3.5-r0-armv7.apk"
		printf 'name: luci-app-kmvpn\nversion: 0.3.5-r0\n' > "$d/luci-app-kmvpn-0.3.5-r0.apk"
		[ -z "${stub_evil:-}" ] || printf 'name: evil\nversion: 0.3.5-r0\n' > "$d/evil-0.3.5-r0.apk"
		;;
	*)
		: > "$d/Packages"
		mkipk "$d/kmvpn_0.3.5_armv7.ipk" kmvpn "${stub_kmvpn_ver:-0.3.5}"
		mkipk "$d/luci-app-kmvpn_0.3.5_all.ipk" luci-app-kmvpn 0.3.5
		[ -z "${stub_evil:-}" ] || mkipk "$d/evil_0.3.5_all.ipk" evil 0.3.5
		for f in "$d"/*.ipk; do
			# uppercase on purpose: the checksum compare must not care
			printf 'Filename: %s\nSHA256sum: %s\n\n' "${f##*/}" \
				"$(sha256sum "$f" | cut -d' ' -f1 | tr 'a-f' 'A-F')" >> "$d/Packages"
		done
		;;
	esac
}

# UI-only: kmvpn already at the feed version
current=0.3.5 latest=0.3.5 ui_current=0.3.4 opkg_rc=0
rm -f "$LOG.ran"
upgrade_opkg "$url" armv7
[ "$hold_calls" = 0 ] && [ ! -e "$LOG.ran" ] || { echo "FAIL ui-only held kill switch"; fail=1; }
echo "ok   ui-only install does not hold kill switch"
grep -q 'luci-app-kmvpn' "$work/opkg-install.args" && ! grep -q '/kmvpn_0' "$work/opkg-install.args" || { echo "FAIL ui-only install set: $(cat "$work/opkg-install.args")"; fail=1; }
echo "ok   ui-only install set is just the UI package"

# UI-only failure: still no hold, no recover marker
opkg_rc=1
rm -f "$LOG.ran"
if upgrade_opkg "$url" armv7; then echo "FAIL ui-only failure reported success"; fail=1; fi
[ "$hold_calls" = 0 ] && [ ! -e "$LOG.ran" ] || { echo "FAIL ui-only failure held kill switch"; fail=1; }
echo "ok   ui-only failure leaves service untouched"

# kmvpn itself is replaced: hold + recover marker, both packages
current=0.3.4 latest=0.3.5 ui_current=0.3.4 opkg_rc=0
rm -f "$LOG.ran"
upgrade_opkg "$url" armv7
[ "$hold_calls" = 1 ] && [ -e "$LOG.ran" ] || { echo "FAIL kmvpn install did not hold kill switch"; fail=1; }
echo "ok   kmvpn install holds kill switch"
grep -q '/kmvpn_0' "$work/opkg-install.args" && grep -q 'luci-app-kmvpn' "$work/opkg-install.args" || { echo "FAIL kmvpn install set: $(cat "$work/opkg-install.args")"; fail=1; }
echo "ok   kmvpn install set is both packages"

# pinned usign: -p our key, never -P the whole /etc/opkg/keys
grep -q -- "-p $USIGN_PIN" "$work/usign.args" && ! grep -q -- '-P ' "$work/usign.args" ||
	{ echo "FAIL usign not pinned: $(cat "$work/usign.args")"; fail=1; }
echo "ok   opkg index verified against the pinned key only"

# a package that is not ours in the feed: refuse everything
stub_evil=1
if upgrade_opkg "$url" armv7 2>/dev/null; then echo "FAIL evil ipk accepted"; fail=1; fi
echo "ok   unknown ipk in feed refused"
stub_evil=

# internal version older than the feed VERSION (replayed old package
# under a new VERSION): refuse
stub_kmvpn_ver=0.3.4
if upgrade_opkg "$url" armv7 2>/dev/null; then echo "FAIL old internal version accepted"; fail=1; fi
echo "ok   ipk internal version != feed version refused"
stub_kmvpn_ver=

# feed older than kmvpn but newer than the UI: install the UI only,
# never roll kmvpn back, and do not hold the kill switch
current=0.3.6 latest=0.3.5 ui_current=0.3.4 opkg_rc=0
before=$hold_calls
rm -f "$LOG.ran"
upgrade_opkg "$url" armv7
grep -q 'luci-app-kmvpn' "$work/opkg-install.args" && ! grep -q '/kmvpn_0' "$work/opkg-install.args" ||
	{ echo "FAIL downgrade install set: $(cat "$work/opkg-install.args")"; fail=1; }
[ "$hold_calls" = "$before" ] && [ ! -e "$LOG.ran" ] || { echo "FAIL downgrade held kill switch"; fail=1; }
echo "ok   older feed does not downgrade kmvpn"

# apk path: pinned --keys-dir verify of both packages before add,
# unknown package refused, internal version checked
apk() {
	echo "apk $*" >> "$work/apk.args"
	case "$1" in
	adbdump) cat "$2" ;;
	info) return 0 ;;
	--keys-dir) [ -f "$2/km-openwrt.pem" ] && [ "$(cat "$2/km-openwrt.pem")" = pin-pem ] ;;
	add) return "${apk_rc:-0}" ;;
	esac
}
current=0.3.4 latest=0.3.5 ui_current=0.3.4 apk_rc=0
: > "$work/apk.args"
before=$hold_calls
rm -f "$LOG.ran"
upgrade_apk "$url" armv7
grep -q "apk --keys-dir $DIR/apk/keys verify $DIR/apk/kmvpn-0.3.5-r0-armv7.apk" "$work/apk.args" &&
	grep -q "apk --keys-dir $DIR/apk/keys verify $DIR/apk/luci-app-kmvpn-0.3.5-r0.apk" "$work/apk.args" &&
	grep -q 'apk add --upgrade' "$work/apk.args" ||
	{ echo "FAIL apk pinned verify: $(cat "$work/apk.args")"; fail=1; }
[ "$hold_calls" = $((before + 1)) ] && [ -e "$LOG.ran" ] || { echo "FAIL apk install did not hold kill switch"; fail=1; }
echo "ok   apk packages verified against the pinned key only"

stub_evil=1
if upgrade_apk "$url" armv7 2>/dev/null; then echo "FAIL evil apk accepted"; fail=1; fi
echo "ok   unknown apk in feed refused"
stub_evil=

stub_kmvpn_ver=0.3.4-r0
if upgrade_apk "$url" armv7 2>/dev/null; then echo "FAIL old apk internal version accepted"; fail=1; fi
echo "ok   apk internal version != feed version refused"
stub_kmvpn_ver=

# apk UI-only over an older feed: no kmvpn downgrade, no hold
current=0.3.6 latest=0.3.5 ui_current=0.3.4
: > "$work/apk.args"
before=$hold_calls
rm -f "$LOG.ran"
upgrade_apk "$url" armv7
grep -q 'apk add --upgrade .*/luci-app-kmvpn-' "$work/apk.args" &&
	! grep -q 'apk add --upgrade .*/kmvpn-0' "$work/apk.args" ||
	{ echo "FAIL apk downgrade install set: $(cat "$work/apk.args")"; fail=1; }
[ "$hold_calls" = "$before" ] && [ ! -e "$LOG.ran" ] || { echo "FAIL apk UI-only held kill switch"; fail=1; }
echo "ok   older feed does not downgrade kmvpn (apk)"

# prepare_feed_dir: a pre-planted symlink/file/stale directory at the
# predictable /tmp path is replaced by a fresh 0700 directory, and the
# symlink target is never touched
die() { echo "die: $*" >&2; exit 1; }
eval "$(sed -n '/^prepare_feed_dir() {/,/^}/p' "$src")"
victim=$work/victim
mkdir -p "$victim"
echo keep > "$victim/keep"
DIR=$work/feed
ln -s "$victim" "$DIR"
prepare_feed_dir
[ -d "$DIR" ] && [ ! -L "$DIR" ] && [ "$(cat "$victim/keep")" = keep ] &&
	[ -z "$(ls -A "$DIR")" ] || { echo "FAIL symlink feed dir not replaced"; fail=1; }
echo "ok   symlinked feed dir replaced, target untouched"
mode=$(stat -c %a "$DIR" 2>/dev/null || stat -f %Lp "$DIR")
[ "$mode" = 700 ] || { echo "FAIL feed dir mode $mode, want 700"; fail=1; }
echo "ok   feed dir is 0700"
# planted contents (e.g. a .part symlink) do not survive either
mkdir -p "$DIR/apk"
ln -s "$victim/keep" "$DIR/apk/x.apk.part"
prepare_feed_dir
[ -z "$(ls -A "$DIR")" ] && [ "$(cat "$victim/keep")" = keep ] ||
	{ echo "FAIL planted feed dir contents survived"; fail=1; }
echo "ok   planted feed dir contents removed"
# a regular file where the directory should be
rm -rf "$DIR"
echo x > "$DIR"
prepare_feed_dir
[ -d "$DIR" ] && [ ! -L "$DIR" ] || { echo "FAIL file feed dir not replaced"; fail=1; }
echo "ok   file at feed dir replaced"
# a directory that cannot be created returns nonzero instead of
# exiting, so do_install can mark the install failed right away
DIR=$victim/keep/feed
if prepare_feed_dir 2>/dev/null; then
	echo "FAIL uncreatable feed dir accepted"
	fail=1
else
	echo "ok   uncreatable feed dir returns nonzero"
fi

exit $fail
