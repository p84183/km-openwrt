#!/bin/sh
# Classify changed files for CI: one path per line on stdin,
# prints full=true/false and site=true/false.
#
# full=false only when every file is documentation or the
# download page, which cannot change the packages: docs/,
# a root-level *.md, site/ and the site test itself. Anything
# else is a full build -- including an empty list, so a failed
# diff lookup builds in full instead of skipping. site=true
# when the download page or its test changed, so a site-only
# change still runs the site detect test.
full=false
site=false
seen=false
while IFS= read -r f; do
	[ -n "$f" ] || continue
	seen=true
	case "$f" in
	site/* | scripts/test-site-detect.js) site=true ;;
	docs/*) ;;
	# a *.md deeper in the tree can be packaged (openwrt/.../files/)
	*.md) case "$f" in */*) full=true ;; esac ;;
	*) full=true ;;
	esac
done
[ "$seen" = true ] || full=true
echo "full=$full"
echo "site=$site"
