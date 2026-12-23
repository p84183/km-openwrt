// Regression tests for the pure helpers in the LuCI settings page.
// The functions are lifted out of settings.js so no LuCI environment
// is needed; runSetup must keep using httpsUrlValidate rather than
// its own weaker check (a userinfo URL once slipped past it and the
// feed token went to the attacker's host).
'use strict';
const fs = require('fs');
const assert = require('assert');
const src = fs.readFileSync(__dirname +
	'/../openwrt/luci-app-kmvpn/htdocs/luci-static/resources/view/kmvpn/settings.js', 'utf8');
assert(src.includes('httpsUrlValidate(null, base)'), 'runSetup must use httpsUrlValidate');
function extract(name) {
	const m = src.match(new RegExp('function ' + name + '\\([\\s\\S]*?\\n\\}\\n'));
	assert(m, name + ' not found');
	return m[0];
}
const _ = s => s;
const httpsUrlValidate = eval(extract('httpsUrlValidate') + ';httpsUrlValidate');
const parseFileList = eval(extract('parseFileList') + ';parseFileList');
const setupFiles = eval(extract('setupFiles') + ';setupFiles');

for (const u of ['', 'https://example.com', 'https://example.com/feed/',
	'https://example.com:8443/x', 'https://[::1]:8443/x',
	'https://api.github.com/repos/p84183/km-openwrt-feed/contents'])
	assert.strictEqual(httpsUrlValidate(null, u), true, u);
for (const u of ['http://example.com', 'https://api.github.com@evil.example/x',
	'https://user:pass@example.com', 'https://example.com:bad',
	'https://example.com?x=1', "https://example.com/x'y",
	'https://exa mple.com', 'https:///x', 'ftp://example.com'])
	assert.notStrictEqual(httpsUrlValidate(null, u), true, u);

const sum = 'AB'.repeat(32);
assert.deepStrictEqual(parseFileList(sum + '  x.apk\n' + sum + '  ../evil\n'),
	[{ sum: sum.toLowerCase(), name: 'x.apk' }]);
const entry = name => ({ sum: sum.toLowerCase(), name });
assert.strictEqual(setupFiles('apk', [entry('kmvpn-1-r0-a.apk'), entry('luci-app-kmvpn-1-r0.apk')]).length, 2);
assert.throws(() => setupFiles('apk', [entry('kmvpn-1-r0-a.apk'), entry('kmvpn-1-r0-b.apk')]));
assert.throws(() => setupFiles('opkg', [entry('kmvpn_1_a.ipk'), entry('luci-app-kmvpn_1_all.ipk'), entry('luci-app-kmvpn_1_all2.ipk')]));
assert(src.includes("feedGet(base, token, 'VERSION')"), 'setup must upload the feed VERSION');
assert(src.includes('st.dns_error'), 'status must show dns_error in red');
console.log('test-settings-js: ok');
