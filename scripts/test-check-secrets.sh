#!/bin/sh
# Regression test for check-secrets.sh in a throwaway repository.
# Fake secrets are assembled at runtime so this file itself does not
# trip the scan it tests.
set -u
src=$(cd "$(dirname "$0")" && pwd)/check-secrets.sh
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cd "$work" || exit 1
git init -q
mkdir scripts key
cp "$src" scripts/
fail=0
expect() { # ok|bad name
	if sh scripts/check-secrets.sh >/dev/null 2>&1; then got=ok; else got=bad; fi
	if [ "$got" = "$1" ]; then
		echo "ok   $2"
	else
		echo "FAIL $2: want $1, got $got"
		fail=1
	fi
}
echo hello >a.txt
git add a.txt scripts/check-secrets.sh
expect ok clean
# the one deliberate exception, untracked and tracked
printf 'BEGIN %s PRIVATE %s\nx\n' RSA KEY >key/km-openwrt.key
expect ok "excepted key file (untracked)"
git add -f key/km-openwrt.key
expect ok "excepted key file (tracked)"
for f in key/km-openwrt.usign.key key/feed-deploy; do
	printf 'BEGIN %s PRIVATE %s\nx\n' RSA KEY >"$f"
	git add -f "$f"
done
expect ok "excepted usign/deploy key files (tracked)"
# the exceptions are exact paths: the same names elsewhere, and a
# new key file inside key/, are still blocked
mkdir sub
printf 'BEGIN %s PRIVATE %s\nx\n' RSA KEY >sub/km-openwrt.key
expect bad "excepted name in another directory"
rm sub/km-openwrt.key
printf 'BEGIN %s PRIVATE %s\nx\n' RSA KEY >key/new.key
expect bad "new .key inside key/"
rm key/new.key
printf 'BEGIN %s PRIVATE %s\nx\n' RSA KEY >sub/feed-deploy
expect bad "feed-deploy name in another directory"
rm sub/feed-deploy
# every GitHub token kind, in an untracked file (before any commit)
for k in p o u s r; do
	printf 'gh%s_%s\n' "$k" AAAAAAAAAAAAAAAAAAAAAAAA >tok.txt
	expect bad "untracked gh${k}_ token"
done
printf 'github_%s_%s\n' pat AAAAAAAAAAAAAAAAAAAAAAAA >tok.txt
expect bad "untracked fine-grained token"
printf 'x\000gh%s_%s\n' p AAAAAAAAAAAAAAAAAAAAAAAA >tok.bin
rm tok.txt
expect bad "token inside a binary file"
rm tok.bin
printf 'gh%s_%s\n' o AAAAAAAAAAAAAAAAAAAAAAAA >"with space.txt"
expect bad "space in file name"
rm "with space.txt"
printf 'gh%s_%s\n' o AAAAAAAAAAAAAAAAAAAAAAAA >./-dash.txt
expect bad "leading dash in file name"
rm ./-dash.txt
echo x >other.key
expect bad "untracked .key file"
rm other.key
# an ignored local secret file is meant to stay local
printf 'feed-token\n' >.gitignore
echo secret >feed-token
expect ok "ignored local feed-token"
exit $fail
