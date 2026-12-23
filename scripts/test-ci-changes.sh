#!/bin/sh
# Tests for scripts/ci-changes.sh: sh scripts/test-ci-changes.sh
set -u
cd "$(dirname "$0")/.." || exit 1
fail=0
check() { # name want-full want-site file...
	name=$1
	want="full=$2
site=$3"
	shift 3
	got=$(printf '%s\n' "$@" | sh scripts/ci-changes.sh)
	if [ "$got" != "$want" ]; then
		echo "FAIL $name: got [$got], want [$want]"
		fail=1
	fi
}
check docs-only false false docs/TODO.md README.md
check site-only false true site/index.html
check site-test-only false true scripts/test-site-detect.js
check docs-and-site false true docs/SITE.md site/index.html
check go true false internal/client/guard.go
check workflow true false .github/workflows/build.yml
check composite true false .github/actions/build/action.yml
check luci true false openwrt/luci-app-kmvpn/htdocs/luci-static/resources/view/kmvpn/settings.js
check installer true false cmd/kmvpn-installer/main.go
check packaged-md true false openwrt/kmvpn/files/usr/share/kmvpn/foo.md
check script true false scripts/mkfeed.sh
check mixed true true docs/TODO.md site/index.html cmd/kmvpn/main.go
check empty true false ""
check docs-non-md false false docs/diagram.png
check bare-site true false site
# zero lines of input at all (check always sends at least one)
got=$(printf '' | sh scripts/ci-changes.sh)
[ "$got" = "full=true
site=false" ] || { echo "FAIL zero-line: got [$got]"; fail=1; }
[ "$fail" = 0 ] && echo "ci-changes: ok"
exit "$fail"
