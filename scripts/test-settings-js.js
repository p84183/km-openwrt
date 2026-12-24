// Regression tests for the pure helpers in the LuCI settings page
// (URL/token decisions, rate sampling, install polling, exec and
// table helpers). The functions are lifted out of settings.js so no
// LuCI environment is needed; runSetup must keep using
// httpsUrlValidate rather than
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


// --- sampleRate: rate from counter deltas, keyed off "updated" ---
let RATE_POINTS = 60, rateHist = [], rateLast = null, rateSeen = false;
const sampleRate = eval(extract('sampleRate') + ';sampleRate');
let now = 1000000;
const realNow = Date.now;
Date.now = () => now;
const conn = (rx, tx, extra) => Object.assign({ state: 'connected',
	rx_bytes: rx, tx_bytes: tx, since: 1, reconnects: 0,
	updated: now / 1000 }, extra);
// before the first connection there is nothing to draw
assert.deepStrictEqual(sampleRate({ state: 'stopped' }), { rx: 0, tx: 0 });
assert.strictEqual(rateHist.length, 0);
// first connected sample is only a baseline
assert.deepStrictEqual(sampleRate(conn(3000, 600)), { rx: 0, tx: 0 });
now += 3000;
assert.deepStrictEqual(sampleRate(conn(9000, 1500)), { rx: 2000, tx: 300 });
assert.strictEqual(rateHist.length, 2);
// same "updated" stamp: no new counters, keep the last rate, no point
now += 3000;
assert.deepStrictEqual(sampleRate(conn(9000, 1500,
	{ updated: (now - 3000) / 1000 })), { rx: 2000, tx: 300 });
assert.strictEqual(rateHist.length, 2);
// still no new counters after 7s: the tunnel is idle, drop to zero
now += 5000;
assert.deepStrictEqual(sampleRate(conn(9000, 1500,
	{ updated: (now - 8000) / 1000 })), { rx: 0, tx: 0 });
// new counters again, measured from the idle point
now += 3000;
assert.deepStrictEqual(sampleRate(conn(15000, 2400)), { rx: 2000, tx: 300 });
// counters restarted smaller: zero, not a negative rate
now += 3000;
assert.deepStrictEqual(sampleRate(conn(100, 100)), { rx: 0, tx: 0 });
// reconnected (new "since"): fresh baseline, no spike
now += 3000;
assert.deepStrictEqual(sampleRate(conn(999999, 999999, { since: 2 })),
	{ rx: 0, tx: 0 });
// a gap over 15s (background tab) starts the chart over
now += 60000;
assert.deepStrictEqual(sampleRate(conn(1009999, 1009999, { since: 2 })),
	{ rx: 0, tx: 0 });
assert.strictEqual(rateHist.length, 1);
// disconnected: zero point, and the history is capped
assert.deepStrictEqual(sampleRate({ state: 'stopped' }), { rx: 0, tx: 0 });
for (let i = 0; i < 70; i++)
	sampleRate({ state: 'stopped' });
assert.strictEqual(rateHist.length, RATE_POINTS);
// no counters at all counts as disconnected
assert.deepStrictEqual(sampleRate(conn('x', 'y')), { rx: 0, tx: 0 });
// a sample spanning two poll intervals fills two slots
rateHist = []; rateLast = null; rateSeen = false;
sampleRate(conn(0, 0));
now += 6000;
assert.deepStrictEqual(sampleRate(conn(12000, 6000)), { rx: 2000, tx: 1000 });
assert.strictEqual(rateHist.length, 3);
Date.now = realNow;

// --- poll outcomes and the shared poll loop ---
const upgradeOutcome = eval(extract('upgradeOutcome') + ';upgradeOutcome');
const setupOutcome = eval(extract('setupOutcome') + ';setupOutcome');
assert.strictEqual(upgradeOutcome({ state: 'done', newer: true }), 'reload');
assert.strictEqual(upgradeOutcome({ state: 'done' }), 'finish');
assert.strictEqual(upgradeOutcome({ state: 'failed' }), 'finish');
assert.strictEqual(upgradeOutcome({ state: 'upgrading' }), 'wait');
assert.strictEqual(upgradeOutcome({}), 'wait');
assert.strictEqual(setupOutcome({ state: 'done' }), 'reload');
assert.strictEqual(setupOutcome({ state: 'failed' }), 'finish');
assert.strictEqual(setupOutcome({ state: 'installing' }), 'wait');
assert.strictEqual(setupOutcome({}), 'wait');
assert(src.includes('pollState(readUpgrade, upgradeOutcome'), 'waitUpgrade uses pollState');
assert(src.includes('setupOutcome, function(outcome, st)'), 'waitSetup uses pollState');
// busy while reloading/waiting, in both waitUpgrade and waitSetup
assert((src.match(/outcome == 'reload' \|\| outcome == 'wait'/g) || []).length == 2,
	'busy is set for reload and wait outcomes');
assert(src.includes('pendingWrite = d.write;'),
	'tokenDecision write is kept for after the download');

// a thenable that settles synchronously, so the promise code below
// can be tested without making the whole file async
const settled = (value, error) => ({
	then: fn => {
		if (error) return settled(null, error);
		try { return settled(fn(value)); }
		catch (e) { return settled(null, e); }
	},
	catch: fn => error ? settled(fn(error)) : settled(value)
});
let timers = [];
const window = { setTimeout: fn => timers.push(fn) };
const pollState = eval(extract('pollState') + ';pollState');
function runPoll(states, decide) {
	const shown = [];
	timers = [];
	pollState(() => {
		const st = states.shift();
		return st instanceof Error ? settled(null, st) : settled(st);
	}, decide, outcome => shown.push(outcome));
	return shown;
}
// wait, wait, finish; a timer is queued only while waiting
let shown = runPoll([{ state: 'upgrading' }, { state: 'upgrading' },
	{ state: 'failed' }], upgradeOutcome);
assert.deepStrictEqual(shown, ['wait']);
assert.strictEqual(timers.length, 1);
timers.shift()();
assert.deepStrictEqual(shown, ['wait', 'wait']);
timers.shift()();
assert.deepStrictEqual(shown, ['wait', 'wait', 'finish']);
assert.strictEqual(timers.length, 0);
// a failed read (rpcd reloading) is retried, not an outcome
shown = runPoll([new Error('rpcd'), { state: 'done' }], setupOutcome);
assert.deepStrictEqual(shown, []);
timers.shift()();
assert.deepStrictEqual(shown, ['reload']);
// still waiting after 5 minutes: timeout; but a finished install
// after the deadline is still finished, not a timeout
now = 2000000;
Date.now = () => now;
shown = runPoll([{ state: 'upgrading' }, { state: 'upgrading' }], upgradeOutcome);
now += 6 * 60 * 1000;
timers.shift()();
assert.deepStrictEqual(shown, ['wait', 'timeout']);
now = 2000000;
shown = runPoll([{ state: 'upgrading' }, { state: 'done', newer: true }],
	upgradeOutcome);
now += 6 * 60 * 1000;
timers.shift()();
assert.deepStrictEqual(shown, ['wait', 'reload']);
Date.now = realNow;

// --- execChecked: non-zero exit becomes a throw with the output ---
let execArgs = null, execResult = null;
fs.exec = (cmd, args) => { execArgs = [cmd, args]; return settled(execResult); };
const execChecked = eval(extract('execChecked') + ';execChecked');
execResult = { code: 0, stdout: 'ok' };
let got = null, err = null;
execChecked('/usr/bin/kmvpn', ['settings', 'export']).then(r => { got = r; });
assert.deepStrictEqual(execArgs, ['/usr/bin/kmvpn', ['settings', 'export']]);
assert.strictEqual(got, execResult);
execResult = { code: 1, stderr: 'oops\n', stdout: 'detail\n' };
execChecked('x', []).catch(e => { err = e; });
assert.strictEqual(err.message, 'oops\ndetail');
execResult = { code: 3, stderr: '', stdout: '' };
execChecked('x', []).catch(e => { err = e; });
assert.strictEqual(err.message, 'exit 3');
// a null result throws, like the old direct res.code reads did
execResult = null; err = null;
execChecked('x', []).catch(e => { err = e; });
assert(err instanceof TypeError);

// --- infoTable: label/value rows at the given label width ---
const E = (tag, attrs, children) => ({ tag, attrs, children });
const infoTable = eval(extract('infoTable') + ';infoTable');
const table = infoTable([['A', '1'], ['B', ['x']]], '33%');
assert.strictEqual(table.tag, 'table');
assert.strictEqual(table.attrs.class, 'table');
assert.strictEqual(table.children.length, 2);
assert.strictEqual(table.children[0].children[0].attrs.width, '33%');
assert.strictEqual(table.children[0].children[0].children, 'A');
assert.deepStrictEqual(table.children[1].children[1].children, ['x']);

// --- feed URL normalization and the token decision tree ---
const FEED_DEFAULT = src.match(/FEED_DEFAULT = '([^']+)'/)[1];
const normalizeFeedUrl = eval(extract('normalizeFeedUrl') + ';normalizeFeedUrl');
const feedUrlChanged = eval(extract('feedUrlChanged') + ';feedUrlChanged');
const tokenDecision = eval(extract('tokenDecision') + ';tokenDecision');
assert.strictEqual(normalizeFeedUrl(''), '');
assert.strictEqual(normalizeFeedUrl(FEED_DEFAULT), '');
assert.strictEqual(normalizeFeedUrl(FEED_DEFAULT + '/'), '');
assert.strictEqual(normalizeFeedUrl('https://example.com/feed///'),
	'https://example.com/feed');
assert.strictEqual(normalizeFeedUrl('https://example.com'),
	'https://example.com');
// same URL, saved token: used as-is, nothing written
assert.deepStrictEqual(tokenDecision('https://a', 'https://a', 'saved'),
	{ token: 'saved', write: null });
assert.deepStrictEqual(tokenDecision('', '', 'saved'),
	{ token: 'saved', write: null });
// default source, nothing saved: no token at all (the default
// source is public; there is no built-in token to fetch)
assert.deepStrictEqual(tokenDecision('', '', ''),
	{ token: '', write: null });
assert(!src.includes("SETUP, [ 'token' ]"), 'setup must not fetch a built-in token');
// URL changed: the saved token is dropped, never sent to the
// new source, including back to the default source
assert.deepStrictEqual(tokenDecision('https://new', 'https://old', 'saved'),
	{ token: '', write: { url: 'https://new', token: '' } });
assert.deepStrictEqual(tokenDecision('', 'https://old', 'saved'),
	{ token: '', write: { url: '', token: '' } });
// same custom URL, nothing saved: a public source, no token
assert.deepStrictEqual(tokenDecision('https://a', 'https://a', ''),
	{ token: '', write: null });
// no feed token field anywhere on the page (the basic tab's app
// token is a different field and stays)
assert(!src.includes("'Update source token'"), 'update tab has no token field');
// backup/export wording mentions only the account password/token:
// there is no update source token field for the user to include
assert(!src.includes('update source token') &&
	!src.includes('account and update source'),
	'backup wording has no update source token');
// checking automatic update writes the default time 04:00
// (the field default), same as the new-install default
assert(src.includes("o.default = '04:00'") &&
	src.includes("o.placeholder = '04:00'") &&
	!src.includes('03:00'),
	'update time default is 04:00');
assert(!src.includes('kmvpn-setup-token'), 'install page has no token field');
assert(src.includes("uci.set('kmvpn_feed', 'feed', 'token', '')"),
	'changing the update URL clears the saved token');
// saved URL spelled out / trailing slash is the same source: the
// saved token is reused, not dropped (settings import / SSH can
// store it that way); feedUrlChanged is what the update tab's
// write/remove use to decide clearing
assert.deepStrictEqual(tokenDecision('', FEED_DEFAULT, 'saved'),
	{ token: 'saved', write: null });
assert.deepStrictEqual(tokenDecision('https://a/feed', 'https://a/feed/', 'saved'),
	{ token: 'saved', write: null });
assert.strictEqual(feedUrlChanged('', FEED_DEFAULT + '/'), false);
assert.strictEqual(feedUrlChanged('https://a/feed/', 'https://a/feed'), false);
assert.strictEqual(feedUrlChanged('https://b', 'https://a'), true);
assert.strictEqual(feedUrlChanged('', 'https://a'), true);

// paragraphs set their own line-height instead of trusting the
// theme (a small theme line-height overlaps wrapped lines)
assert(src.includes("var para = 'line-height:1.6;margin:0 0 .8em'"),
	'paragraphs set line-height explicitly');
assert((src.match(/\{ 'style': para \}/g) || []).length >= 15,
	'all paragraphs use it');
assert(!src.includes("E('p', {},") && !src.includes("E('p', {})") &&
	!src.includes("E('p', _") && !src.includes("E('p', c &&"),
	'no bare paragraph without the shared style');
assert((src.match(/line-height:1\.5/g) || []).length >= 1,
	'install field descriptions set line-height explicitly');

const sum = 'AB'.repeat(32);
assert.deepStrictEqual(parseFileList(sum + '  x.apk\n' + sum + '  ../evil\n'),
	[{ sum: sum.toLowerCase(), name: 'x.apk' }]);
const entry = name => ({ sum: sum.toLowerCase(), name });
assert.strictEqual(setupFiles('apk', [entry('kmvpn-1-r0-a.apk'), entry('luci-app-kmvpn-1-r0.apk')]).length, 2);
assert.throws(() => setupFiles('apk', [entry('kmvpn-1-r0-a.apk'), entry('kmvpn-1-r0-b.apk')]));
assert.throws(() => setupFiles('opkg', [entry('kmvpn_1_a.ipk'), entry('luci-app-kmvpn_1_all.ipk'), entry('luci-app-kmvpn_1_all2.ipk')]));
assert(src.includes("feedGet(base, token, 'VERSION')"), 'setup must upload the feed VERSION');
assert(src.includes('st.dns_error'), 'status must show dns_error in red');
assert(src.includes("form.ListValue, 'channel'"), 'update tab must offer the channel');
assert(src.includes("uci.set('kmvpn_feed', 'feed', 'channel', value)"),
	'switching channel must save it before re-checking');
assert(src.includes('checkUpgrade(upgradeNode)'), 'switching channel must re-check');
assert(src.includes('will not downgrade automatically'),
	'older feed must say it will not downgrade');
// same N, another hash is up to date, not an older feed
const sameVersion = eval(extract('sameVersion') + ';sameVersion');
assert.strictEqual(sameVersion('0.3.9-5-gdef5678', '0.3.9-5-gabc1234'), true);
assert.strictEqual(sameVersion('0.3.9', '0.3.9-5-gabc1234'), false);
assert.strictEqual(sameVersion('0.3.9-5-gdef5678', '0.3.9-5'), true);
assert.strictEqual(sameVersion('', ''), false);
assert(src.includes('sameVersion(u.latest, u.current)'),
	'renderUpgrade must treat same-N as up to date');
// a failed channel save restores the select and shows the error;
// a failed apply after a successful save must not (the config file
// already has the new channel)
assert(src.includes('ev.target.value = prev'),
	'channel onchange must restore the select on failure');
assert(src.includes('saved = true') && src.includes('if (!saved)'),
	'channel onchange must keep the new value when only apply fails');
console.log('test-settings-js: ok');
