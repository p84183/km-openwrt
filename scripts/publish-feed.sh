#!/bin/sh
# Push dist/feed/ (made by scripts/mkfeed.sh) to the feed repository as a
# single commit that replaces everything, so the repository only ever holds
# the latest version and stays small. Run by CI on v* tags.
#   FEED_DEPLOY_KEY  SSH private key of a deploy key with write access to FEED_REPO
#   FEED_REPO        owner/name, default p84183/km-openwrt-feed
# See docs/FEED.md for the one-time setup.
set -e
cd "$(dirname "$0")/.."
repo=${FEED_REPO:-p84183/km-openwrt-feed}
feed=dist/feed

# the release job checks all four secrets before building; this is
# the backstop so a missing deploy key can never look like success
if [ -z "$FEED_DEPLOY_KEY" ]; then
	echo "::error::secret FEED_DEPLOY_KEY is not set: refusing to publish (see docs/FEED.md)"
	exit 1
fi
# routers refuse unsigned indexes, so never publish one
ls "$feed"/ipk/*/Packages.sig >/dev/null 2>&1 || { echo "::error::opkg index is unsigned (secret OPKG_SIGN_KEY missing)"; exit 1; }
ls "$feed"/apk/*/packages.adb >/dev/null 2>&1 || { echo "::error::no apk feed was built"; exit 1; }
# apk signing is gated by the CI release job, which refuses to build
# without APK_SIGN_KEY; the pinned public key is always in the feed,
# so its presence here proves nothing about the signatures

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
(umask 077; printf '%s\n' "$FEED_DEPLOY_KEY" > "$tmp/key")
export GIT_SSH_COMMAND="ssh -i $tmp/key -o IdentitiesOnly=yes -o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=$tmp/known_hosts"

cat > "$feed/README.md" <<EOF
# km-openwrt package feed

Built automatically from p84183/km-openwrt $(cat "$feed/VERSION"); every
release replaces the whole content. Do not edit by hand.
Routers use it through \`kmvpn-upgrade\` (see docs/FEED.md in km-openwrt).
EOF

git -C "$feed" init -q -b main
git -C "$feed" add -A
git -C "$feed" -c user.name="km-openwrt CI" -c user.email="ci@km-openwrt.invalid" \
	commit -q -m "kmvpn $(cat "$feed/VERSION")"
git -C "$feed" push -q --force "git@github.com:$repo.git" main
rm -rf "$feed/.git"
echo "published $(cat "$feed/VERSION") to $repo"
