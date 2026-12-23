#!/bin/sh
# Fail if a secret is about to enter the repository: private keys,
# the feed token, an installer config (it holds passwords/tokens),
# or a GitHub token pasted into a file. Run by CI on every push/PR;
# run it by hand before committing too.
#
# One deliberate exception: key/km-openwrt.key already lives in this
# private repository by the owner's decision and stays there. It is
# excluded by exact path below; every other key file is blocked.
set -u
cd "$(dirname "$0")/.."
fail=0
# the bracket tricks keep this script from matching its own patterns
patterns='BEGIN [A-Z ]*PRIVATE KE[Y]|gh[p]_[A-Za-z0-9]{20,}|github_pa[t]_[A-Za-z0-9_]{20,}'
for f in $(git ls-files); do
	[ "$f" = key/km-openwrt.key ] && continue
	case "$f" in
	*.key | */feed-token | feed-token | */kmvpn-installer.json | kmvpn-installer.json)
		echo "secret file in repo: $f" >&2
		fail=1
		continue
		;;
	esac
	if grep -IqE "$patterns" "$f" 2>/dev/null; then
		echo "possible secret in: $f" >&2
		fail=1
	fi
done
[ "$fail" = 0 ] || {
	echo "check-secrets: remove the secret above (and rotate it: it was committed)" >&2
	exit 1
}
echo "check-secrets: ok"
