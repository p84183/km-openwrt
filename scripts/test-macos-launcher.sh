#!/bin/sh
# kmvpn-installer-macos.command with fake uname/curl/xattr: arch
# mapping, download URL, quarantine clear, and clear errors for an
# unsupported CPU or a failed download. No Mac needed.
#   sh scripts/test-macos-launcher.sh
set -eu
root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/bin"
cp "$root/scripts/kmvpn-installer-macos.command" "$work/"
cat > "$work/bin/uname" <<'EOS'
#!/bin/sh
echo "$FAKE_ARCH"
EOS
cat > "$work/bin/curl" <<'EOS'
#!/bin/sh
[ -n "${CURL_FAIL:-}" ] && exit 22
out= url=
while [ $# -gt 0 ]; do
	case "$1" in
	-o) out=$2; shift 2 ;;
	*) url=$1; shift ;;
	esac
done
echo "curl $url" >> "$LOG"
printf '#!/bin/sh\necho installer-started\n' > "$out"
EOS
cat > "$work/bin/xattr" <<'EOS'
#!/bin/sh
echo "xattr $*" >> "$LOG"
EOS
chmod +x "$work/bin/"*
cd "$work"
fail() { echo "FAIL $1"; exit 1; }
run() { LOG="$work/log" FAKE_ARCH=$1 PATH="$work/bin:$PATH" sh ./kmvpn-installer-macos.command; }

: > log
out=$(run arm64) || fail "arm64 run"
echo "$out" | grep -q installer-started || fail "arm64 did not start installer"
grep -q 'curl .*/installer/kmvpn-installer-darwin-arm64$' log || fail "arm64 URL"
grep -q 'xattr -dr com.apple.quarantine kmvpn-installer-darwin-arm64' log ||
	fail "arm64 quarantine not cleared"
[ -x kmvpn-installer-darwin-arm64 ] || fail "arm64 not executable"
echo "ok   arm64 downloads, clears quarantine, starts"

: > log
out=$(run x86_64) || fail "x86_64 run"
grep -q 'curl .*/installer/kmvpn-installer-darwin-amd64$' log || fail "x86_64 URL"
echo "ok   x86_64 maps to amd64"

run ppc 2>err && fail "unsupported arch accepted" || true
grep -q '不支援的 CPU' err || fail "unsupported arch message"
echo "ok   unsupported arch refused clearly"

CURL_FAIL=1 run arm64 2>err && fail "failed download accepted" || true
grep -q '下載失敗' err || fail "download failure message"
[ ! -e kmvpn-installer-darwin-arm64.tmp ] || fail "tmp left behind"
echo "ok   download failure reported, tmp cleaned"
echo "test-macos-launcher: ok"
