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
quiet=
[ "$1" = -q ] && { quiet=1; shift; }
case "$1" in
get)
	if [ -n "${UCI_PARSE_ERROR:-}" ]; then
		echo "uci: Parse error (invalid command) at line 1, byte 1" >&2; exit 1
	fi
	[ -f "$UCI_STATE/$2" ] || { [ -n "$quiet" ] || echo "uci: Entry not found" >&2; exit 1; }
	cat "$UCI_STATE/$2" ;;
set) [ -n "${UCI_SET_FAIL:-}" ] && exit 1
	printf '%s' "${2#*=}" > "$UCI_STATE/${2%%=*}" ;;
delete) rm -f "$UCI_STATE/$2" ;;
commit) echo x >> "$UCI_STATE/.commit-attempts"
	[ -n "${UCI_COMMIT_FAIL:-}" ] && exit 1
	echo x >> "$UCI_STATE/.commits" ;;
*) exit 1 ;;
esac
STUB
chmod +x "$work/bin/uci"
export UCI_STATE="$work/state"
export KMVPN_FEED_MARKER="$work/marker"
export KMVPN_FEED_MARKER_FALLBACK="$work/marker-fallback"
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
# the marked section plus the tail that disables/enables kmvpn-feed
# and decides the install's exit status, with a stub init.d
postinst_tail() {
	( KMVPN_INIT_DIR="$work/initd" eval "$(sed -n '/^# auto-update default: begin/,$p' \
		"$root/openwrt/kmvpn/control/postinst")" )
}
postinst_section() {
	# in a subshell so "$@" is the postinst's (apk post-upgrade: new old;
	# opkg: configure old), as on the router
	( eval "$(sed -n '/^# auto-update default: begin/,/^# auto-update default: end/p' \
		"$root/openwrt/kmvpn/control/postinst")" )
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
# values already match the record, so nothing is staged -- but the
# commit is still forced before the record is cleared, because uci
# get also reads the delta: the recorded values could exist only in
# an uncommitted delta while the disk config carries the shipped
# auto_upgrade=1. With no delta staged, uci commit does not rewrite
# the config, so its comments survive.
rm -rf "$UCI_STATE"; mkdir -p "$UCI_STATE"; : > "$KMVPN_FEED_CONFIG"
printf 'feed' > "$UCI_STATE/kmvpn_feed.feed"
setopt auto_upgrade 0; setopt upgrade_time 03:00
sh "$root/openwrt/kmvpn/control/preinst"
postinst_section
expect "kept config unchanged" 0 03:00
[ -s "$UCI_STATE/.commits" ] && ok "kept config still commits before clearing the record" || bad "kept config cleared the record without committing"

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

# --- fail closed: recording failure must not silently turn updates on ---

# marker cannot be written anywhere (both paths in a missing directory):
# preinst exits non-zero, for an existing config and for a fresh install
rm -rf "$UCI_STATE"; mkdir -p "$UCI_STATE"; : > "$KMVPN_FEED_CONFIG"
printf 'feed' > "$UCI_STATE/kmvpn_feed.feed"
setopt auto_upgrade 0; setopt upgrade_time 03:00
if KMVPN_FEED_MARKER="$work/nope/marker" KMVPN_FEED_MARKER_FALLBACK="$work/nope/fallback" \
	sh "$root/openwrt/kmvpn/control/preinst" 2>/dev/null; then
	bad "existing config, marker unwritable: preinst succeeded"
else
	ok "existing config, marker unwritable: preinst fails"
fi
rm -f "$KMVPN_FEED_CONFIG"
if KMVPN_FEED_MARKER="$work/nope/marker" KMVPN_FEED_MARKER_FALLBACK="$work/nope/fallback" \
	sh "$root/openwrt/kmvpn/control/preinst" 2>/dev/null; then
	bad "fresh install, marker unwritable: preinst succeeded"
else
	ok "fresh install, marker unwritable: preinst fails"
fi

# opkg upgrade: old prerm already stopped the services before preinst,
# so a recording failure must restart them before aborting
mkdir -p "$work/initd"
for svc in kmvpn kmvpn-feed; do
	printf '#!/bin/sh\necho "%s $1" >> "%s/initd.log"\n' "$svc" "$work" > "$work/initd/$svc"
	chmod +x "$work/initd/$svc"
done
rm -rf "$UCI_STATE"; mkdir -p "$UCI_STATE"; : > "$KMVPN_FEED_CONFIG"
printf 'feed' > "$UCI_STATE/kmvpn_feed.feed"
setopt auto_upgrade 0; setopt upgrade_time 03:00
: > "$work/initd.log"
if KMVPN_INIT_DIR="$work/initd" KMVPN_FEED_MARKER="$work/nope/marker" \
	KMVPN_FEED_MARKER_FALLBACK="$work/nope/fallback" \
	sh "$root/openwrt/kmvpn/control/preinst" upgrade 0.3.7 2>/dev/null; then
	bad "opkg upgrade, marker unwritable: preinst succeeded"
elif grep -qx 'kmvpn start' "$work/initd.log" && grep -qx 'kmvpn-feed start' "$work/initd.log"; then
	ok "opkg upgrade abort restarts services"
else
	bad "opkg upgrade abort did not restart services: $(cat "$work/initd.log")"
fi


# primary marker unwritable but fallback works: record lands in fallback
rm -rf "$UCI_STATE"; mkdir -p "$UCI_STATE"; : > "$KMVPN_FEED_CONFIG"
printf 'feed' > "$UCI_STATE/kmvpn_feed.feed"
setopt auto_upgrade 0; setopt upgrade_time 03:00
KMVPN_FEED_MARKER="$work/nope/marker" sh "$root/openwrt/kmvpn/control/preinst" &&
	[ -f "$KMVPN_FEED_MARKER_FALLBACK" ] &&
	ok "fallback marker used" || bad "fallback marker not used"
ship_defaults
KMVPN_FEED_MARKER="$work/nope/marker" postinst_section
expect "fallback record restored" 0 03:00
[ ! -e "$KMVPN_FEED_MARKER_FALLBACK" ] && ok "fallback marker cleaned up" ||
	bad "fallback marker left behind"

# a pre-planted symlink at the marker path is not followed, and the
# marker preinst creates is a regular 0600 file
rm -rf "$UCI_STATE" "$KMVPN_FEED_MARKER"; mkdir -p "$UCI_STATE"; : > "$KMVPN_FEED_CONFIG"
printf 'feed' > "$UCI_STATE/kmvpn_feed.feed"
setopt auto_upgrade 0; setopt upgrade_time 03:00
echo sentinel > "$work/victim"
ln -s "$work/victim" "$KMVPN_FEED_MARKER"
sh "$root/openwrt/kmvpn/control/preinst"
if [ "$(cat "$work/victim")" = sentinel ] && [ -f "$KMVPN_FEED_MARKER" ] &&
   [ ! -L "$KMVPN_FEED_MARKER" ] &&
   [ "$(stat -c %a "$KMVPN_FEED_MARKER" 2>/dev/null || stat -f %Lp "$KMVPN_FEED_MARKER")" = 600 ]; then
	ok "marker symlink not followed, created 0600"
else
	bad "marker symlink handling: victim=$(cat "$work/victim") mode=$(stat -c %a "$KMVPN_FEED_MARKER" 2>/dev/null)"
fi
ship_defaults
postinst_section
expect "record after symlink attempt restored" 0 03:00

# config exists but uci cannot parse it: fail, do not record "absent"
rm -rf "$UCI_STATE" "$KMVPN_FEED_MARKER" "$KMVPN_FEED_MARKER_FALLBACK"
mkdir -p "$UCI_STATE"; : > "$KMVPN_FEED_CONFIG"
if UCI_PARSE_ERROR=1 sh "$root/openwrt/kmvpn/control/preinst" 2>/dev/null; then
	bad "unparsable config: preinst succeeded"
else
	ok "unparsable config: preinst fails"
fi
[ ! -e "$KMVPN_FEED_MARKER" ] && [ ! -e "$KMVPN_FEED_MARKER_FALLBACK" ] &&
	ok "unparsable config: no marker written" || bad "unparsable config: marker written"

# apk pre-upgrade failure does not abort the upgrade, so postinst on an
# upgrade (old version argument) with no record forces updates off
rm -rf "$UCI_STATE" "$KMVPN_FEED_MARKER" "$KMVPN_FEED_MARKER_FALLBACK"
mkdir -p "$UCI_STATE"
ship_defaults
postinst_section 0.3.8 0.3.7 2>/dev/null
expect "upgrade without record forces off" 0 04:00

# same for a record that is not valid, and for a symlinked marker
rm -rf "$UCI_STATE"; mkdir -p "$UCI_STATE"
ship_defaults
printf 'existing\nauto_upgrade=1\n' > "$KMVPN_FEED_MARKER"
postinst_section configure 0.3.7 2>/dev/null
expect "upgrade with truncated record forces off" 0 04:00
rm -rf "$UCI_STATE" "$KMVPN_FEED_MARKER"; mkdir -p "$UCI_STATE"
ship_defaults
printf 'existing\nauto_upgrade=1\nupgrade_time=04:00\n' > "$work/victim"
ln -s "$work/victim" "$KMVPN_FEED_MARKER"
postinst_section 0.3.8 0.3.7 2>/dev/null
expect "upgrade with symlinked marker forces off" 0 04:00


# stale marker from an earlier install that stopped after preinst,
# then an early recording failure (uci parse error): preinst must
# clear the stale record first, so the apk upgrade that proceeds
# anyway sees no record and forces updates off instead of applying
# the old "fresh"/on record
rm -rf "$UCI_STATE"; mkdir -p "$UCI_STATE"; : > "$KMVPN_FEED_CONFIG"
printf 'feed' > "$UCI_STATE/kmvpn_feed.feed"
setopt auto_upgrade 0; setopt upgrade_time 03:00
printf 'fresh\n' > "$KMVPN_FEED_MARKER"
printf 'existing\nauto_upgrade=1\nupgrade_time=04:00\n' > "$KMVPN_FEED_MARKER_FALLBACK"
if UCI_PARSE_ERROR=1 sh "$root/openwrt/kmvpn/control/preinst" 2>/dev/null; then
	bad "stale marker, early failure: preinst succeeded"
else
	ok "stale marker, early failure: preinst fails"
fi
[ ! -e "$KMVPN_FEED_MARKER" ] && [ ! -e "$KMVPN_FEED_MARKER_FALLBACK" ] &&
	ok "stale markers cleared on early failure" ||
	bad "stale marker survived early failure"
ship_defaults
postinst_section 0.3.8 0.3.7 2>/dev/null
expect "apk upgrade after early failure forces off, stale record not applied" 0 04:00

# a successful record at the primary path clears a stale fallback
rm -rf "$UCI_STATE"; mkdir -p "$UCI_STATE"; : > "$KMVPN_FEED_CONFIG"
printf 'feed' > "$UCI_STATE/kmvpn_feed.feed"
setopt auto_upgrade 0; setopt upgrade_time 03:00
printf 'fresh\n' > "$KMVPN_FEED_MARKER_FALLBACK"
sh "$root/openwrt/kmvpn/control/preinst"
[ -f "$KMVPN_FEED_MARKER" ] && [ ! -e "$KMVPN_FEED_MARKER_FALLBACK" ] &&
	ok "record at primary clears stale fallback" ||
	bad "stale fallback survived successful record"
ship_defaults
postinst_section
expect "primary record restored, stale fallback ignored" 0 03:00

# a stale marker that cannot be cleared (a directory in the way)
# fails preinst instead of being left for postinst to misread
rm -rf "$UCI_STATE" "$KMVPN_FEED_MARKER" "$KMVPN_FEED_MARKER_FALLBACK"
mkdir -p "$UCI_STATE" "$KMVPN_FEED_MARKER"; : > "$KMVPN_FEED_CONFIG"
printf 'feed' > "$UCI_STATE/kmvpn_feed.feed"
setopt auto_upgrade 0; setopt upgrade_time 03:00
if sh "$root/openwrt/kmvpn/control/preinst" 2>/dev/null; then
	bad "unclearable stale marker: preinst succeeded"
else
	ok "unclearable stale marker: preinst fails"
fi
rmdir "$KMVPN_FEED_MARKER"

# uci commit failure in postinst: retried once, then the record is
# marked retrying, kmvpn-feed is disabled and the install fails, so
# a reboot cannot fall back to the shipped auto_upgrade=1. Runs the
# real postinst tail against the stub init.d.
rm -rf "$UCI_STATE"; mkdir -p "$UCI_STATE"; : > "$KMVPN_FEED_CONFIG"
printf 'feed' > "$UCI_STATE/kmvpn_feed.feed"
setopt auto_upgrade 0; setopt upgrade_time 03:00
sh "$root/openwrt/kmvpn/control/preinst"
ship_defaults
: > "$work/initd.log"
if UCI_COMMIT_FAIL=1 postinst_tail 2>/dev/null; then
	bad "commit failure: postinst succeeded"
else
	ok "commit failure: postinst exits non-zero"
fi
[ "$(wc -l < "$UCI_STATE/.commit-attempts")" = 2 ] &&
	ok "commit failure retried once" ||
	bad "commit attempts: $(cat "$UCI_STATE/.commit-attempts" 2>/dev/null | wc -l)"
grep -qx 'kmvpn-feed disable' "$work/initd.log" &&
	! grep -qx 'kmvpn-feed enable' "$work/initd.log" &&
	ok "commit failure disables kmvpn-feed" ||
	bad "commit failure init.d calls: $(cat "$work/initd.log")"
[ -f "$KMVPN_FEED_MARKER" ] && grep -qx 'state=retrying' "$KMVPN_FEED_MARKER" &&
	ok "commit failure keeps the record marked retrying" ||
	bad "commit failure record: $(cat "$KMVPN_FEED_MARKER" 2>/dev/null)"

# recovery: reboot (uci delta gone, disk config is the shipped
# auto_upgrade=1 again), then reinstall. preinst must preserve the
# retrying record instead of re-recording the shipped defaults, and
# postinst must restore the original off/03:00 and re-enable feed.
ship_defaults
sh "$root/openwrt/kmvpn/control/preinst"
grep -qx 'state=retrying' "$KMVPN_FEED_MARKER" &&
	grep -qx 'auto_upgrade=0' "$KMVPN_FEED_MARKER" &&
	ok "reinstall preinst preserves the retrying record" ||
	bad "reinstall preinst record: $(cat "$KMVPN_FEED_MARKER" 2>/dev/null)"
ship_defaults
: > "$work/initd.log"
if postinst_tail; then
	ok "reinstall postinst succeeds"
else
	bad "reinstall postinst failed"
fi
expect "reboot + reinstall restores off at 03:00" 0 03:00
[ ! -e "$KMVPN_FEED_MARKER" ] &&
	grep -qx 'kmvpn-feed enable' "$work/initd.log" &&
	grep -qx 'kmvpn-feed start' "$work/initd.log" &&
	ok "recovery clears the record and re-enables kmvpn-feed" ||
	bad "recovery left marker or feed disabled: $(cat "$work/initd.log")"

# recovery without rebooting first: the failed postinst already put
# the restored values in the uci delta, so on reinstall uci get shows
# them and nothing looks changed -- but the config on disk is still
# the shipped auto_upgrade=1 and the delta dies on reboot. The
# retrying recovery must commit anyway before clearing the record.
rm -rf "$UCI_STATE"; mkdir -p "$UCI_STATE"; : > "$KMVPN_FEED_CONFIG"
printf 'feed' > "$UCI_STATE/kmvpn_feed.feed"
setopt auto_upgrade 0; setopt upgrade_time 03:00
sh "$root/openwrt/kmvpn/control/preinst"
ship_defaults
if UCI_COMMIT_FAIL=1 postinst_tail 2>/dev/null; then
	bad "no-reboot recovery setup: postinst succeeded"
fi
# delta still holds the restored values; disk still shipped defaults
expect "failed commit leaves restored values in delta" 0 03:00
rm -f "$UCI_STATE/.commit-attempts" "$UCI_STATE/.commits"
sh "$root/openwrt/kmvpn/control/preinst"
: > "$work/initd.log"
if postinst_tail; then
	ok "no-reboot reinstall postinst succeeds"
else
	bad "no-reboot reinstall postinst failed"
fi
[ -s "$UCI_STATE/.commits" ] &&
	ok "retrying recovery commits even when delta already matches" ||
	bad "retrying recovery cleared the record without committing"
[ ! -e "$KMVPN_FEED_MARKER" ] &&
	ok "no-reboot recovery clears the record after committing" ||
	bad "no-reboot recovery left the record behind"
# reboot: the delta is gone, the committed config is what remains
expect "after reboot the committed restore stays off" 0 03:00

# uci set failure is likewise not ignored: tail fails, feed disabled,
# record marked retrying
rm -rf "$UCI_STATE"; mkdir -p "$UCI_STATE"; : > "$KMVPN_FEED_CONFIG"
printf 'feed' > "$UCI_STATE/kmvpn_feed.feed"
setopt auto_upgrade 0; setopt upgrade_time 03:00
sh "$root/openwrt/kmvpn/control/preinst"
ship_defaults
: > "$work/initd.log"
if UCI_SET_FAIL=1 postinst_tail 2>/dev/null; then
	bad "set failure: postinst succeeded"
elif grep -qx 'kmvpn-feed disable' "$work/initd.log" &&
	grep -qx 'state=retrying' "$KMVPN_FEED_MARKER"; then
	ok "set failure fails install, disables feed, marks retrying"
else
	bad "set failure handling: $(cat "$work/initd.log") $(cat "$KMVPN_FEED_MARKER" 2>/dev/null)"
fi
rm -f "$KMVPN_FEED_MARKER"

# forced-off path (upgrade, no record) with a commit failure also
# leaves a retrying record, so reboot + reinstall cannot turn on
rm -rf "$UCI_STATE" "$KMVPN_FEED_MARKER" "$KMVPN_FEED_MARKER_FALLBACK"
mkdir -p "$UCI_STATE"
ship_defaults
if UCI_COMMIT_FAIL=1 postinst_tail 0.3.8 0.3.7 2>/dev/null; then
	bad "forced off, commit failure: postinst succeeded"
else
	ok "forced off, commit failure: postinst exits non-zero"
fi
grep -qx 'state=retrying' "$KMVPN_FEED_MARKER" &&
	grep -qx 'auto_upgrade=0' "$KMVPN_FEED_MARKER" &&
	ok "forced off, commit failure leaves retrying record" ||
	bad "forced off record: $(cat "$KMVPN_FEED_MARKER" 2>/dev/null)"
ship_defaults
sh "$root/openwrt/kmvpn/control/preinst"
ship_defaults
postinst_tail 0.3.8 0.3.7
expect "forced off recovery stays off" 0 -

# a damaged retrying record is not cleared and re-recorded from the
# shipped defaults: preinst fails and leaves it for postinst/manual
# recovery, which forces updates off on an upgrade
rm -rf "$UCI_STATE"; mkdir -p "$UCI_STATE"; : > "$KMVPN_FEED_CONFIG"
ship_defaults
printf 'existing\nauto_upgrade=1\nstate=retrying\n' > "$KMVPN_FEED_MARKER"
if sh "$root/openwrt/kmvpn/control/preinst" 2>/dev/null; then
	bad "damaged retrying record: preinst succeeded"
else
	ok "damaged retrying record: preinst fails"
fi
[ -f "$KMVPN_FEED_MARKER" ] &&
	ok "damaged retrying record preserved" ||
	bad "damaged retrying record was cleared"
postinst_section 0.3.8 0.3.7 2>/dev/null
expect "damaged retrying record forces off" 0 04:00
rm -f "$KMVPN_FEED_MARKER"

# damaged retrying, reinstall without rebooting first: the previous
# failed postinst already put auto_upgrade=0 in the uci delta, so
# set_opt sees nothing to change -- but the config on disk is still
# the shipped auto_upgrade=1. The forced-off path must commit anyway
# before clearing the record and enabling kmvpn-feed, or the delta
# dies on reboot and automatic updates silently turn on.
rm -rf "$UCI_STATE"; mkdir -p "$UCI_STATE"; : > "$KMVPN_FEED_CONFIG"
ship_defaults
setopt auto_upgrade 0
printf 'existing\nauto_upgrade=1\nstate=retrying\n' > "$KMVPN_FEED_MARKER"
: > "$work/initd.log"
if postinst_tail 0.3.8 0.3.7 2>/dev/null; then
	ok "damaged retrying, delta already off: postinst succeeds"
else
	bad "damaged retrying, delta already off: postinst failed"
fi
[ -s "$UCI_STATE/.commits" ] &&
	ok "damaged retrying forced off commits even when delta already off" ||
	bad "damaged retrying cleared the record without committing"
[ ! -e "$KMVPN_FEED_MARKER" ] &&
	grep -qx 'kmvpn-feed enable' "$work/initd.log" &&
	ok "damaged retrying clears the record and enables feed after committing" ||
	bad "damaged retrying left marker or feed disabled: $(cat "$work/initd.log")"
# reboot: the delta is gone, the committed config is what remains
expect "after reboot damaged-retrying forced off stays off" 0 04:00

# same, but the forced commit fails: the record must stay (marked
# retrying, holding the safe state), kmvpn-feed stays disabled and
# the install fails, so reboot + reinstall cannot turn updates on
rm -rf "$UCI_STATE"; mkdir -p "$UCI_STATE"; : > "$KMVPN_FEED_CONFIG"
ship_defaults
setopt auto_upgrade 0
printf 'existing\nauto_upgrade=1\nstate=retrying\n' > "$KMVPN_FEED_MARKER"
: > "$work/initd.log"
if UCI_COMMIT_FAIL=1 postinst_tail 0.3.8 0.3.7 2>/dev/null; then
	bad "damaged retrying, commit failure: postinst succeeded"
else
	ok "damaged retrying, commit failure: postinst exits non-zero"
fi
grep -qx 'state=retrying' "$KMVPN_FEED_MARKER" &&
	grep -qx 'auto_upgrade=0' "$KMVPN_FEED_MARKER" &&
	ok "damaged retrying, commit failure keeps a retrying record" ||
	bad "damaged retrying, commit failure record: $(cat "$KMVPN_FEED_MARKER" 2>/dev/null)"
grep -qx 'kmvpn-feed disable' "$work/initd.log" &&
	! grep -qx 'kmvpn-feed enable' "$work/initd.log" &&
	ok "damaged retrying, commit failure disables kmvpn-feed" ||
	bad "damaged retrying, commit failure init.d calls: $(cat "$work/initd.log")"
rm -f "$KMVPN_FEED_MARKER"

# fresh retrying recovery: a fresh install whose postinst could not
# commit the defaults; on reinstall the delta already shows 1/04:00,
# and the retrying path must still commit before clearing the record
rm -rf "$UCI_STATE"; mkdir -p "$UCI_STATE"; : > "$KMVPN_FEED_CONFIG"
ship_defaults
printf 'fresh\nstate=retrying\n' > "$KMVPN_FEED_MARKER"
: > "$work/initd.log"
if postinst_tail; then
	ok "fresh retrying reinstall postinst succeeds"
else
	bad "fresh retrying reinstall postinst failed"
fi
[ -s "$UCI_STATE/.commits" ] &&
	ok "fresh retrying recovery commits even when delta already matches" ||
	bad "fresh retrying recovery cleared the record without committing"
expect "fresh retrying recovery keeps defaults" 1 04:00
[ ! -e "$KMVPN_FEED_MARKER" ] &&
	grep -qx 'kmvpn-feed enable' "$work/initd.log" &&
	ok "fresh retrying recovery clears the record and enables feed" ||
	bad "fresh retrying recovery left marker or feed disabled: $(cat "$work/initd.log")"

# a stale "recorded" record (install stopped after preinst) is still
# cleared and the current settings recorded afresh
rm -rf "$UCI_STATE"; mkdir -p "$UCI_STATE"; : > "$KMVPN_FEED_CONFIG"
printf 'feed' > "$UCI_STATE/kmvpn_feed.feed"
setopt auto_upgrade 0; setopt upgrade_time 03:00
printf 'fresh\nstate=recorded\n' > "$KMVPN_FEED_MARKER"
sh "$root/openwrt/kmvpn/control/preinst"
grep -qx 'auto_upgrade=0' "$KMVPN_FEED_MARKER" &&
	ok "stale recorded record replaced by current settings" ||
	bad "stale recorded record: $(cat "$KMVPN_FEED_MARKER" 2>/dev/null)"
ship_defaults
postinst_section
expect "stale recorded record not applied" 0 03:00

# while a retrying record exists kmvpn-upgrade treats auto as off,
# so manually enabling kmvpn-feed cannot schedule updates
eval "$(sed -n '/^pending_restore() {/,/^}/p' \
	"$root/openwrt/kmvpn/files/usr/sbin/kmvpn-upgrade")"
printf 'existing\nauto_upgrade=0\nupgrade_time=03:00\nstate=retrying\n' \
	> "$KMVPN_FEED_MARKER"
pending_restore &&
	ok "pending_restore sees the retrying record" ||
	bad "pending_restore missed the retrying record"
grep -q 'if pending_restore; then auto=0; fi' \
	"$root/openwrt/kmvpn/files/usr/sbin/kmvpn-upgrade" &&
	ok "feed_config forces auto off while restore pending" ||
	bad "feed_config pending guard missing"
rm -f "$KMVPN_FEED_MARKER"
pending_restore &&
	bad "pending_restore true without a record" ||
	ok "pending_restore clear after recovery"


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
# a malformed time falls back to the default 04:00, not 03:00
auto=1 time=bad sync_cron 2>/dev/null
grep -qx '0 4 \* \* \* /usr/sbin/kmvpn-upgrade auto # kmvpn-upgrade auto' "$CRONTAB" &&
	ok "cron entry falls back to 04:00" || bad "cron fallback entry: $(cat "$CRONTAB")"
auto=0 time=04:00 sync_cron
grep -qF "$MARK" "$CRONTAB" && bad "cron entry not removed" || ok "cron entry removed when off"

exit $fail
