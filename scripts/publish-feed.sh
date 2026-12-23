#!/bin/sh
# Push dist/feed/ (made by scripts/mkfeed.sh) to one channel of the feed
# repository: CHANNEL=stable (default) is the repository root, tag
# builds; CHANNEL=test is the test/ subdirectory, main builds (see
# docs/FEED.md). A stable publish also puts the PC installers from
# dist/ in installer/ at the root, where the download page links
# them: Windows as the bare .exe, Linux as .zip files (a bare
# extensionless binary loses its execute bit on download), macOS
# as a .command launcher in a .zip (the launcher needs +x to be
# double-clickable, which only the zip preserves; it downloads the
# darwin binary for the Mac's CPU, kept bare beside it for curl,
# chmod +x'es it and starts it); a test publish carries installer/ over untouched, so
# the page always gets the latest stable installer. The other
# channel is carried over from the current feed, and the push is a
# single orphan commit that replaces everything, so the repository
# only ever holds the latest stable and test versions and stays
# small. Run by CI on v* tags (stable) and on main pushes /
# dispatch publish=test (test).
#   FEED_DEPLOY_KEY  SSH private key of a deploy key with write access to FEED_REPO
#   FEED_REPO        owner/name, default p84183/km-openwrt-feed
#   FEED_REMOTE      full git remote, overrides FEED_REPO (tests use a
#                    local bare repository; then no deploy key is needed)
# See docs/FEED.md for the one-time setup.
set -e
cd "$(dirname "$0")/.."
repo=${FEED_REPO:-p84183/km-openwrt-feed}
remote=${FEED_REMOTE:-git@github.com:$repo.git}
channel=${CHANNEL:-stable}
feed=dist/feed
case "$channel" in
stable | test) ;;
*) echo "::error::unknown CHANNEL '$channel' (want stable or test)"; exit 1 ;;
esac

# the CI job checks all secrets before building; this is the backstop
# so a missing deploy key can never look like success
if [ -z "$FEED_REMOTE" ] && [ -z "$FEED_DEPLOY_KEY" ]; then
	echo "::error::secret FEED_DEPLOY_KEY is not set: refusing to publish (see docs/FEED.md)"
	exit 1
fi
# routers refuse unsigned indexes, so never publish one
ls "$feed"/ipk/*/Packages.sig >/dev/null 2>&1 || { echo "::error::opkg index is unsigned (secret OPKG_SIGN_KEY missing)"; exit 1; }
ls "$feed"/apk/*/packages.adb >/dev/null 2>&1 || { echo "::error::no apk feed was built"; exit 1; }
# a stable publish replaces installer/ wholesale: refuse to publish
# (and so delete the download page's files) if any platform is missing
installers="kmvpn-installer-windows-amd64.exe kmvpn-installer-darwin-arm64
kmvpn-installer-darwin-amd64 kmvpn-installer-linux-amd64
kmvpn-installer-linux-arm64"
if [ "$channel" = stable ]; then
	command -v python3 >/dev/null || { echo "::error::python3 missing: cannot zip the Linux installers and macOS launcher"; exit 1; }
	for f in $installers; do
		[ -s "dist/$f" ] || { echo "::error::dist/$f missing or empty: refusing to publish stable without all five installers"; exit 1; }
	done
	[ -s scripts/kmvpn-installer-macos.command ] ||
		{ echo "::error::scripts/kmvpn-installer-macos.command missing: refusing to publish stable without the macOS launcher"; exit 1; }
fi
# apk signing is gated by the CI job, which refuses to build without
# APK_SIGN_KEY; the pinned public key is always in the feed, so its
# presence here proves nothing about the signatures

# build.sh versions sort by X.Y.Z-N (the -g<hash> does not count, so
# the same N with another hash is the same version); same key as
# kmvpn-upgrade's ver_key. Prints nothing and fails for anything else.
ver_key() {
	echo "$1" | awk '
		match($0, /^[0-9]+\.[0-9]+\.[0-9]+(-[0-9]+(-g[0-9a-f]+)?)?(-dirty)?$/) {
			split($0, p, /[.-]/)
			printf "%09d%09d%09d%09d\n", p[1], p[2], p[3], (p[4] ~ /^[0-9]+$/ ? p[4] : 0)
			ok = 1
		}
		END { exit !ok }'
}
new=$(cat "$feed/VERSION")
new_key=$(ver_key "$new") || { echo "::error::feed VERSION '$new' is not a version"; exit 1; }

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
if [ -n "$FEED_DEPLOY_KEY" ]; then
	(umask 077; printf '%s\n' "$FEED_DEPLOY_KEY" > "$tmp/key")
	export GIT_SSH_COMMAND="ssh -i $tmp/key -o IdentitiesOnly=yes -o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=$tmp/known_hosts"
fi

# A stable and a test publish can race: build on top of the feed head
# we read and push with --force-with-lease against it, so the loser
# retries from the winner's head instead of clobbering its channel.
attempt=0
while :; do
	attempt=$((attempt + 1))
	# empty output = empty repository (first publish); a failure here
	# is an access problem and must not become a clobbering publish,
	# so it is checked before cut can swallow the exit code
	if ! head=$(git ls-remote "$remote" refs/heads/main); then
		echo "::error::cannot read the feed repository ($remote)"
		exit 1
	fi
	head=$(printf '%s' "$head" | cut -f1)
	rm -rf "$tmp/tree" "$tmp/old"
	mkdir -p "$tmp/tree"
	if [ -n "$head" ]; then
		git clone -q --depth 1 --branch main "$remote" "$tmp/old"
		# never roll a channel back: an older build finishing late (or
		# an old run re-run by hand) must not overwrite a newer publish
		# of the same channel. The same version may republish.
		old_file=$tmp/old/VERSION
		[ "$channel" = test ] && old_file=$tmp/old/test/VERSION
		if [ -f "$old_file" ]; then
			old=$(cat "$old_file")
			old_key=$(ver_key "$old") || { echo "::error::feed $channel VERSION '$old' is not a version, refusing to publish over it"; exit 1; }
			if [ "$old_key" \> "$new_key" ]; then
				echo "::error::$channel channel already holds $old, refusing to publish older $new"
				exit 1
			fi
		fi
	fi
	if [ "$channel" = test ]; then
		# keep the stable root (installer/ included), replace test/
		if [ -n "$head" ]; then
			(cd "$tmp/old" && tar cf - --exclude .git --exclude ./test .) |
				(cd "$tmp/tree" && tar xf -)
		fi
		mkdir -p "$tmp/tree/test"
		cp -a "$feed"/. "$tmp/tree/test/"
	else
		cp -a "$feed"/. "$tmp/tree/"
		mkdir -p "$tmp/tree/installer"
		cp -a dist/kmvpn-installer-windows-amd64.exe \
			dist/kmvpn-installer-darwin-arm64 dist/kmvpn-installer-darwin-amd64 \
			"$tmp/tree/installer/"
		python3 - "$tmp/tree/installer" dist/kmvpn-installer-linux-amd64 \
			dist/kmvpn-installer-linux-arm64 scripts/kmvpn-installer-macos.command <<'PYEOF'
import os, sys, zipfile
dest, paths = sys.argv[1], sys.argv[2:]
for path in paths:
    name = os.path.basename(path)
    info = zipfile.ZipInfo(name, date_time=(1980, 1, 1, 0, 0, 0))
    info.create_system = 3  # unix, so external_attr carries the mode
    info.external_attr = 0o100755 << 16  # regular file, 0755
    info.compress_type = zipfile.ZIP_DEFLATED
    with open(path, "rb") as fh, \
            zipfile.ZipFile(os.path.join(dest, name + ".zip"), "w") as z:
        z.writestr(info, fh.read())
PYEOF
		# keep the test channel, if one was ever published
		if [ -n "$head" ] && [ -d "$tmp/old/test" ]; then
			cp -a "$tmp/old/test" "$tmp/tree/test"
		fi
	fi
	cat > "$tmp/tree/README.md" <<EOF
# km-openwrt package feed

Built automatically from p84183/km-openwrt. The root is the stable
channel (tag builds$( [ -f "$tmp/tree/VERSION" ] && echo ", $(cat "$tmp/tree/VERSION")" )),
test/ is the test channel (main builds$( [ -f "$tmp/tree/test/VERSION" ] && echo ", $(cat "$tmp/tree/test/VERSION")" )).
Every publish replaces its channel and keeps the other; the repository
holds only the latest of each. installer/ holds the PC installers of
the latest stable (macOS via a .command launcher), linked by the
download page. Do not edit by hand.
Routers use it through \`kmvpn-upgrade\` (see docs/FEED.md in km-openwrt).
EOF
	git -C "$tmp/tree" init -q -b main
	git -C "$tmp/tree" add -A
	git -C "$tmp/tree" -c user.name="km-openwrt CI" -c user.email="ci@km-openwrt.invalid" \
		commit -q -m "kmvpn $(cat "$feed/VERSION") ($channel)"
	if git -C "$tmp/tree" push -q --force-with-lease="main:$head" "$remote" main; then
		break
	fi
	[ "$attempt" -lt 3 ] || { echo "::error::publishing the $channel channel failed after $attempt attempts"; exit 1; }
	echo "feed moved under us (concurrent publish?), retrying"
done
echo "published $(cat "$feed/VERSION") to $repo ($channel channel)"
