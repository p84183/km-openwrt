#!/bin/sh
# kmvpn installer launcher for macOS: download the installer for this
# Mac's CPU from the public feed, make it executable, clear the
# quarantine flag, and start it (it opens the install form in your
# browser). Double-click this file in Finder to run it.
set -u
cd "$(dirname "$0")" || exit 1

case "$(uname -m)" in
arm64) arch=arm64 ;;
x86_64) arch=amd64 ;;
*)
	echo "不支援的 CPU 架構：$(uname -m)（只支援 Apple Silicon 與 Intel）" >&2
	exit 1
	;;
esac

file="kmvpn-installer-darwin-$arch"
url="https://raw.githubusercontent.com/p84183/km-openwrt-feed/main/installer/$file"
echo "下載 $file ..."
if ! curl -fL --progress-bar -o "$file.tmp" "$url"; then
	rm -f "$file.tmp"
	echo "下載失敗：$url" >&2
	echo "請確認網路連線後，再雙擊一次這個檔案。" >&2
	exit 1
fi
mv "$file.tmp" "$file" && chmod +x "$file" || {
	echo "無法寫入 $file，請確認這個資料夾可以寫入。" >&2
	exit 1
}
# curl does not set quarantine, but clear it anyway in case the file
# was replaced by a browser download earlier
xattr -dr com.apple.quarantine "$file" 2>/dev/null || true
echo "啟動安裝器（會自動開瀏覽器表單）..."
"./$file"
status=$?
# Clean exit means the user pressed 關閉 in the form: close this
# Terminal window too. A failure keeps the window so the error
# stays readable. Matching by tty closes only our own window;
# macOS may ask once for Automation permission, and if denied
# the window simply stays open.
if [ "$status" -eq 0 ]; then
	osascript -e "tell application \"Terminal\"
		repeat with w in windows
			repeat with t in tabs of w
				if tty of t is \"$(tty)\" then close w
			end repeat
		end repeat
	end tell" >/dev/null 2>&1 &
fi
exit "$status"
