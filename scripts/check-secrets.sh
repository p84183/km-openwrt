#!/bin/sh
# Fail if a secret is about to enter the repository: private keys,
# the feed token, an installer config (it holds passwords/tokens),
# or a GitHub token pasted into a file. Run by CI on every push/PR;
# run it by hand before committing too.
#
# Tracked and untracked files are scanned, so a new secret file is
# caught before it is committed. Ignored files are not: a local
# feed-token or installer config is meant to stay local and cannot
# be committed by accident (a forced add makes it tracked, and then
# it is scanned). Binary files are scanned too (grep -a); only file
# names are printed, never the match itself.
#
# Deliberate exceptions: the existing signing/deploy private keys in
# key/ live in this private repository by the owner's decision and
# stay there. They are excluded by exact path below; every other key
# file (and any new secret anywhere else) is blocked. Main went red
# when they were added after the scan landed with only one exception.
set -u
cd "$(dirname "$0")/.."
fail=0
# the bracket tricks keep this script from matching its own patterns;
# gh[opusr]_ covers the classic/OAuth/user/server/refresh token kinds
patterns='BEGIN [A-Z ]*PRIVATE KE[Y]|gh[opusr]_[A-Za-z0-9]{20,}|github_pa[t]_[A-Za-z0-9_]{20,}'
files=$(git ls-files --cached --others --exclude-standard)
bad=$(printf '%s\n' "$files" |
	grep -E '(^|/)(feed-token|kmvpn-installer\.json)$|\.key$' |
	grep -vxE 'key/(km-openwrt\.key|km-openwrt\.usign\.key|feed-deploy)' || true)
if [ -n "$bad" ]; then
	printf '%s\n' "$bad" | while IFS= read -r f; do
		echo "secret file in repo: $f" >&2
	done
	fail=1
fi
# -z + xargs -0: file names with spaces, newlines or a leading dash
# are scanned as themselves, not split or read as grep options
hits=$(git ls-files -z --cached --others --exclude-standard -- . ':!key/km-openwrt.key' ':!key/km-openwrt.usign.key' ':!key/feed-deploy' |
	xargs -0 grep -alE -- "$patterns" 2>/dev/null || true)
if [ -n "$hits" ]; then
	printf '%s\n' "$hits" | while IFS= read -r f; do
		echo "possible secret in: $f" >&2
	done
	fail=1
fi
[ "$fail" = 0 ] || {
	echo "check-secrets: remove the secret above (and rotate it if it was committed)" >&2
	exit 1
}
echo "check-secrets: ok"
