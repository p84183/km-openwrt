#!/bin/sh
# Automatic updates on by default (04:00) for a new install only
# (DECISIONS D6f): preinst records the existing auto_upgrade/upgrade_time,
# postinst restores them after the conffile may have been replaced, and
# writes the defaults on a fresh install. Runs the shipped preinst and
# the marked section of the shipped postinst against a stub uci, and
# sync_cron from kmvpn-upgrade for the 04:00 entry.
#   sh scripts/test-auto-update-default.sh
set -u
root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
fail=0
ok() { echo "ok   $1"; }
bad() { echo "FAIL $1"; fail=1; }

# stub uci backed by files in $UCI_STATE, one per key
mkdir -p "$work/bin" "$work/state"
cat > "$work/bin/uci" <<'STUB'
#!/bin/sh
[ "$1" = -q ] && shift
case "$1" in
get) [ -f "$UCI_STATE/$2" ] || exit 1; cat "$UCI_STATE/$2" ;;
set) printf '%s' "${2#*=}" > "$UCI_STATE/${2%%=*}" ;;
delete) rm -f "$UCI_STATE/$2" ;;
commit) echo x >> "$UCI_STATE/.commits" ;;
*) exit 1 ;;
esac
STUB
chmod +x "$work/bin/uci"
export UCI_STATE="$work/state"
export KMVPN_FEED_MARKER="$work/marker"
export KMVPN_FEED_CONFIG="$work/kmvpn_feed"
PATH="$work/bin:$PATH"

setopt() { printf '%s' "$2" > "$UCI_STATE/kmvpn_feed.feed.$1"; }
getopt() { cat "$UCI_STATE/kmvpn_feed.feed.$1" 2>/dev/null; }
hasopt() { [ -f "$UCI_STATE/kmvpn_feed.feed.$1" ]; }
# what unpacking the new package does to an untouched conffile
ship_defaults() {
	printf 'feed' > "$UCI_STATE/kmvpn_feed.feed"
	setopt auto_upgrade 1
	setopt upgrade_time 04:00
}
postinst_section() {
	eval "$(sed -n '/^# auto-update default: begin/,/^# auto-update default: end/p' \
		"$root/openwrt/kmvpn/control/postinst")"
}
expect() { # description auto time   (time "-" = option absent)
	if [ "$(getopt auto_upgrade)" = "$2" ] &&
	   { [ "$3" = - ] && ! hasopt upgrade_time || [ "$(getopt upgrade_time)" = "$3" ]; }; then
		ok "$1"
	else
		bad "$1: auto=$(getopt auto_upgrade) time=$(getopt upgrade_time)"
	fi
}

# fresh install: no config before, shipped defaults unpacked
rm -rf "$UCI_STATE" "$KMVPN_FEED_CONFIG"; mkdir -p "$UCI_STATE"
sh "$root/openwrt/kmvpn/control/preinst"
ship_defaults
postinst_section
expect "fresh install gets auto on at 04:00" 1 04:00
[ ! -e "$KMVPN_FEED_MARKER" ] && ok "marker cleaned up" || bad "marker left behind"

# fresh install where the shipped config did not land (no section yet)
rm -rf "$UCI_STATE" "$KMVPN_FEED_CONFIG"; mkdir -p "$UCI_STATE"
sh "$root/openwrt/kmvpn/control/preinst"
postinst_section
expect "fresh install without shipped config" 1 04:00

# existing, never touched (old shipped defaults 0/03:00): the conffile
# is replaced by the new defaults during upgrade, must be put back
rm -rf "$UCI_STATE"; mkdir -p "$UCI_STATE"; : > "$KMVPN_FEED_CONFIG"
printf 'feed' > "$UCI_STATE/kmvpn_feed.feed"
setopt auto_upgrade 0; setopt upgrade_time 03:00
sh "$root/openwrt/kmvpn/control/preinst"
ship_defaults
postinst_section
expect "existing off stays off at 03:00" 0 03:00
[ -s "$UCI_STATE/.commits" ] && ok "restore commits" || bad "restore did not commit"

# existing config the package manager kept as-is (user had modified it):
# values already match the record, so nothing is written or committed
rm -rf "$UCI_STATE"; mkdir -p "$UCI_STATE"; : > "$KMVPN_FEED_CONFIG"
printf 'feed' > "$UCI_STATE/kmvpn_feed.feed"
setopt auto_upgrade 0; setopt upgrade_time 03:00
sh "$root/openwrt/kmvpn/control/preinst"
postinst_section
expect "kept config unchanged" 0 03:00
[ ! -e "$UCI_STATE/.commits" ] && ok "kept config not rewritten" || bad "kept config was committed"

# existing, on with a custom time
rm -rf "$UCI_STATE"; mkdir -p "$UCI_STATE"; : > "$KMVPN_FEED_CONFIG"
printf 'feed' > "$UCI_STATE/kmvpn_feed.feed"
setopt auto_upgrade 1; setopt upgrade_time 05:30
sh "$root/openwrt/kmvpn/control/preinst"
ship_defaults
postinst_section
expect "existing custom time kept" 1 05:30

# existing config without the options (old LuCI setup created only the
# section): effective behaviour was off, and stays off
rm -rf "$UCI_STATE"; mkdir -p "$UCI_STATE"; : > "$KMVPN_FEED_CONFIG"
printf 'feed' > "$UCI_STATE/kmvpn_feed.feed"
sh "$root/openwrt/kmvpn/control/preinst"
ship_defaults
postinst_section
if ! hasopt auto_upgrade && ! hasopt upgrade_time; then
	ok "existing config without options stays without"
else
	bad "existing config without options gained defaults"
fi

# no marker (preinst did not run): postinst changes nothing
rm -rf "$UCI_STATE" "$KMVPN_FEED_MARKER"; mkdir -p "$UCI_STATE"
printf 'feed' > "$UCI_STATE/kmvpn_feed.feed"
setopt auto_upgrade 0; setopt upgrade_time 03:00
postinst_section
expect "no marker, nothing changes" 0 03:00

# shipped config carries the new-install defaults, and both package
# formats run preinst
grep -q "option auto_upgrade '1'" "$root/openwrt/kmvpn/files/etc/config/kmvpn_feed" &&
grep -q "option upgrade_time '04:00'" "$root/openwrt/kmvpn/files/etc/config/kmvpn_feed" &&
	ok "shipped config defaults" || bad "shipped config defaults"
grep -q 'pre-install:.*control/preinst' "$root/scripts/mkapk.sh" &&
grep -q 'pre-upgrade:.*control/preinst' "$root/scripts/mkapk.sh" &&
grep -q -- '-preinst openwrt/kmvpn/control/preinst' "$root/build.sh" &&
	ok "preinst wired into apk and ipk" || bad "preinst wiring"

# cron: auto on at 04:00 registers the 04:00 entry, off removes it
eval "$(sed -n '/^sync_cron() {/,/^}/p' "$root/openwrt/kmvpn/files/usr/sbin/kmvpn-upgrade")"
CRONTAB="$work/crontab" MARK='# kmvpn-upgrade auto'
: > "$CRONTAB"
auto=1 time=04:00 sync_cron
grep -qx '0 4 \* \* \* /usr/sbin/kmvpn-upgrade auto # kmvpn-upgrade auto' "$CRONTAB" &&
	ok "cron entry at 04:00" || bad "cron entry: $(cat "$CRONTAB")"
auto=0 time=04:00 sync_cron
grep -qF "$MARK" "$CRONTAB" && bad "cron entry not removed" || ok "cron entry removed when off"

exit $fail
