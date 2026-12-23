#!/bin/sh
# publish-feed.sh channel handling, against a local bare repository:
# publishing test keeps stable and vice versa, a stable publish puts
# the installers in installer/ (Linux and the macOS .command
# launcher as zips keeping mode 0755), and a test publish never touches
# them, the repository stays a single orphan commit, an older version
# never overwrites a channel, a lease rejection retries, and a bad
# channel / unsigned feed / stable without all installers is refused.
#   sh scripts/test-publish-feed.sh
set -eu
root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/repo/scripts" "$work/repo/dist/feed/ipk/armv7" "$work/repo/dist/feed/apk/armv7"
cp "$root/scripts/publish-feed.sh" "$root/scripts/kmvpn-installer-macos.command" "$work/repo/scripts/"
git init -q --bare -b main "$work/feed.git"
export FEED_REMOTE="$work/feed.git"
cd "$work/repo"

installers="kmvpn-installer-windows-amd64.exe kmvpn-installer-darwin-arm64
kmvpn-installer-darwin-amd64 kmvpn-installer-linux-amd64
kmvpn-installer-linux-arm64"
mkfeed() { # version marker (mkfeed.sh rebuilds dist/feed from scratch)
	rm -f dist/feed/kmvpn-*.txt
	echo "$1" > dist/feed/VERSION
	echo "$2" > dist/feed/ipk/armv7/Packages.sig
	echo "$2" > dist/feed/apk/armv7/packages.adb
	echo "$2" > "dist/feed/kmvpn-$1.txt"
	for f in $installers; do echo "$2" > "dist/$f"; done
}
publish() { CHANNEL=$1 sh scripts/publish-feed.sh >/dev/null; }
show() { git --git-dir="$work/feed.git" show "main:$1" 2>/dev/null; }
# installer zips: print the single entry's content, checking its name
# and that the entry mode is 0755 (the point of zipping at all)
showzip() { # binary name
	git --git-dir="$work/feed.git" show "main:installer/$1.zip" |
	python3 -c 'import io, sys, zipfile
z = zipfile.ZipFile(io.BytesIO(sys.stdin.buffer.read()))
(name,) = z.namelist()
assert name == sys.argv[1], name
info = z.getinfo(name)
assert info.create_system == 3, info.create_system
mode = info.external_attr >> 16
assert mode == 0o100755, oct(mode)
sys.stdout.write(z.read(name).decode())' "$1"
}
fail() { echo "FAIL $1"; exit 1; }

# first publish ever: stable into an empty repository
mkfeed 0.3.9 stable1
publish stable
[ "$(show VERSION)" = 0.3.9 ] || fail "stable VERSION"
for f in kmvpn-installer-windows-amd64.exe kmvpn-installer-darwin-arm64 \
	kmvpn-installer-darwin-amd64; do
	[ "$(show "installer/$f")" = stable1 ] || fail "installer/$f not published"
done
for f in kmvpn-installer-linux-amd64 kmvpn-installer-linux-arm64; do
	[ "$(showzip "$f")" = stable1 ] || fail "installer/$f.zip not published"
done
showzip kmvpn-installer-macos.command | grep -q 'uname -m' ||
	fail "macOS launcher not published as zip"
[ "$(git --git-dir="$work/feed.git" ls-tree --name-only main installer/ | sort)" = "installer/kmvpn-installer-darwin-amd64
installer/kmvpn-installer-darwin-arm64
installer/kmvpn-installer-linux-amd64.zip
installer/kmvpn-installer-linux-arm64.zip
installer/kmvpn-installer-macos.command.zip
installer/kmvpn-installer-windows-amd64.exe" ] ||
	fail "installer/ file list is not exactly the six expected files"
show test/VERSION >/dev/null && fail "test channel appeared" || true
for f in kmvpn-installer-linux-amd64 kmvpn-installer-linux-arm64 \
	kmvpn-installer-macos.command; do
	show "installer/$f" >/dev/null &&
		fail "bare installer/$f published alongside the zip" || true
done
echo "ok   first stable publish"

# test publish keeps stable
mkfeed 0.3.9-5-gabc1234 test1
publish test
[ "$(show VERSION)" = 0.3.9 ] || fail "stable lost on test publish"
[ "$(show test/VERSION)" = 0.3.9-5-gabc1234 ] || fail "test VERSION"
[ "$(show test/kmvpn-0.3.9-5-gabc1234.txt)" = test1 ] || fail "test files"
[ "$(show kmvpn-0.3.9.txt)" = stable1 ] || fail "stable files lost"
[ "$(showzip kmvpn-installer-linux-amd64)" = stable1 ] ||
	fail "test publish overwrote the stable installer"
echo "ok   test publish keeps stable"

# stable publish keeps test, replaces stable files
mkfeed 0.4.0 stable2
publish stable
[ "$(show VERSION)" = 0.4.0 ] || fail "stable VERSION not replaced"
[ "$(show test/VERSION)" = 0.3.9-5-gabc1234 ] || fail "test lost on stable publish"
show kmvpn-0.3.9.txt >/dev/null && fail "old stable file kept" || true
[ "$(show installer/kmvpn-installer-windows-amd64.exe)" = stable2 ] ||
	fail "stable publish did not replace the installer"
show README.md | grep -q "stable" && show README.md | grep -q "0.3.9-5-gabc1234" ||
	fail "README does not name both channels"
echo "ok   stable publish keeps test"

# still one orphan commit, however often we publish
[ "$(git --git-dir="$work/feed.git" rev-list --count main)" = 1 ] ||
	fail "feed history grew"
echo "ok   feed stays a single commit"

# a channel never rolls back: an older build finishing late (or an
# old run re-run) is refused, the same version may republish
mkfeed 0.3.9-3-gabc1234 test-old
CHANNEL=test sh scripts/publish-feed.sh 2>/dev/null && fail "older test published" || true
[ "$(show test/VERSION)" = 0.3.9-5-gabc1234 ] || fail "older test overwrote the channel"
mkfeed 0.3.9-5-gdef5678 test1
publish test
[ "$(show test/VERSION)" = 0.3.9-5-gdef5678 ] || fail "same-version test republish refused"
mkfeed 0.3.9 stable-old
CHANNEL=stable sh scripts/publish-feed.sh 2>/dev/null && fail "older stable published" || true
[ "$(show VERSION)" = 0.4.0 ] || fail "older stable overwrote the channel"
echo "ok   older publish refused, same version republishes"

# lease retry: the other channel publishes between our read and our
# push, so the first push is rejected; the retry must keep the
# winner's stable and still land our test
mkdir -p "$work/race/scripts" "$work/race/dist/feed/ipk/armv7" "$work/race/dist/feed/apk/armv7" "$work/bin"
cp "$root/scripts/publish-feed.sh" "$root/scripts/kmvpn-installer-macos.command" "$work/race/scripts/"
echo 0.4.1 > "$work/race/dist/feed/VERSION"
echo stable3 > "$work/race/dist/feed/ipk/armv7/Packages.sig"
echo stable3 > "$work/race/dist/feed/apk/armv7/packages.adb"
echo stable3 > "$work/race/dist/feed/kmvpn-0.4.1.txt"
for f in $installers; do echo stable3 > "$work/race/dist/$f"; done
real_git=$(command -v git)
cat > "$work/bin/git" <<EOF
#!/bin/sh
# first push of the raced publish: let stable win, then reject ours
# the way --force-with-lease would
if [ -n "\$RACE" ] && [ ! -e "$work/raced" ]; then
	case " \$* " in
	*" push "*)
		touch "$work/raced"
		(cd "$work/race" && RACE= CHANNEL=stable sh scripts/publish-feed.sh >/dev/null)
		exit 1
		;;
	esac
fi
exec "$real_git" "\$@"
EOF
chmod +x "$work/bin/git"
mkfeed 0.3.9-9-gabc1234 test2
RACE=1 PATH="$work/bin:$PATH" CHANNEL=test sh scripts/publish-feed.sh >/dev/null
[ -e "$work/raced" ] || fail "race never happened"
[ "$(show VERSION)" = 0.4.1 ] || fail "retry clobbered the winning stable"
[ "$(show test/VERSION)" = 0.3.9-9-gabc1234 ] || fail "retry did not publish test"
[ "$(show installer/kmvpn-installer-darwin-arm64)" = stable3 ] ||
	fail "retry lost the winning stable installer"
[ "$(git --git-dir="$work/feed.git" rev-list --count main)" = 1 ] ||
	fail "feed history grew after retry"
echo "ok   lease rejection retries from the winner's head"

# a stable publish missing an installer is refused whole: the feed
# (and the download page's files) stay at the previous stable
mkfeed 0.4.2 stable4
rm dist/kmvpn-installer-linux-arm64
CHANNEL=stable sh scripts/publish-feed.sh 2>/dev/null &&
	fail "stable without all installers published" || true
[ "$(show VERSION)" = 0.4.1 ] || fail "refused stable still published"
[ "$(showzip kmvpn-installer-linux-arm64)" = stable3 ] ||
	fail "refused stable dropped an installer"
echo "ok   stable without all five installers refused"

# refused: unknown channel, unsigned index
CHANNEL=beta sh scripts/publish-feed.sh 2>/dev/null && fail "beta channel accepted" || true
rm dist/feed/ipk/armv7/Packages.sig
CHANNEL=test sh scripts/publish-feed.sh 2>/dev/null && fail "unsigned feed published" || true
echo "ok   unknown channel and unsigned feed refused"
echo "test-publish-feed: ok"
