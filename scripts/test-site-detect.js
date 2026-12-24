// Regression tests for the platform detection in site/index.html.
// detect() is lifted out of the page so no browser is needed:
//   node scripts/test-site-detect.js
'use strict';
const fs = require('fs');
const assert = require('assert');
const src = fs.readFileSync(__dirname + '/../site/index.html', 'utf8');
const m = src.match(/function detect\([\s\S]*?\n  \}\n/);
assert(m, 'detect not found');
const detect = eval(m[0] + ';detect');

// [platform, arch, bitness, ua, expected]
const cases = [
	// Windows: userAgentData, UA fallback, and ARM64 (no such build)
	['Windows', 'x86', '64', 'Mozilla/5.0 (Windows NT 10.0; Win64; x64)', 'windows-amd64'],
	['Windows', 'x86', '32', 'Mozilla/5.0 (Windows NT 10.0; Win64; x64)', null],
	['Windows', 'x86', '', 'Mozilla/5.0 (Windows NT 10.0; Win64; x64)', 'windows-amd64'],
	['Windows', 'arm', '64', 'Mozilla/5.0 (Windows NT 10.0; Win64; ARM64)', null],
	['', '', '', 'Mozilla/5.0 (Windows NT 10.0; Win64; ARM64; rv:128.0) Gecko/20100101 Firefox/128.0', null],
	['', '', '', 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/126.0', 'windows-amd64'],
	['', '', '', 'Mozilla/5.0 (Windows NT 10.0; WOW64) AppleWebKit/537.36 Chrome/126.0', 'windows-amd64'],
	['', '', '', 'Mozilla/5.0 (Windows NT 10.0) AppleWebKit/537.36 Chrome/126.0', null],
	// macOS: arch from userAgentData only, never guessed from the frozen UA
	['macOS', 'arm', '64', 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)', 'darwin-arm64'],
	['macOS', 'x86', '64', 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)', 'darwin-amd64'],
	['', '', '', 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 Safari/605.1.15', 'mac'],
	['', '', '', 'Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15', null],
	['', '', '', 'Mozilla/5.0 (iPad; CPU OS 17_0 like Mac OS X) AppleWebKit/605.1.15', null],
	// Linux / others
	['Linux', 'x86', '64', 'Mozilla/5.0 (X11; Linux x86_64)', 'linux-amd64'],
	['Linux', 'x86', '', 'Mozilla/5.0 (X11; Linux x86_64)', 'linux-amd64'],
	['Linux', 'arm', '64', 'Mozilla/5.0 (X11; Linux aarch64)', 'linux-arm64'],
	['Linux', 'arm', '', 'Mozilla/5.0 (X11; Linux aarch64)', 'linux-arm64'],
	['Linux', 'arm', '32', 'Mozilla/5.0 (X11; Linux armv7l)', null],
	['', '', '', 'Mozilla/5.0 (X11; Linux i686) AppleWebKit/537.36 Chrome/126.0', null],
	['', '', '', 'Mozilla/5.0 (Linux; Android 14; Pixel 8) AppleWebKit/537.36 Chrome/126.0', null],
	['', '', '', 'Mozilla/5.0 (X11; CrOS x86_64 14541.0.0) AppleWebKit/537.36 Chrome/126.0', null],
];
for (const [platform, arch, bitness, ua, want] of cases)
	assert.strictEqual(detect(platform, arch, bitness, ua), want,
		JSON.stringify([platform, arch, bitness, ua]));
// Download links point at the public feed's installer/ (latest
// stable, no token); the static list and the detect button share it.
const base = 'https://raw.githubusercontent.com/p84183/km-openwrt-feed/main/installer/';
assert(src.includes(`var BASE = '${base}';`), 'detect BASE');
for (const f of ['kmvpn-installer-windows-amd64.exe',
	'kmvpn-installer-macos.command.zip', 'kmvpn-installer-linux-amd64.zip',
	'kmvpn-installer-linux-arm64.zip'])
	assert(src.includes(`href="${base}${f}"`), f), assert(src.includes(`'${f}']`), `FILES ${f}`);
assert(!src.includes('/downloads/'), 'stale /downloads link');
// both macOS arches share the one launcher zip in FILES
assert.strictEqual(src.split("'kmvpn-installer-macos.command.zip']").length - 1, 2,
	'FILES macOS launcher entries');
// 方式二 CLI 指令：每平台一塊（data-platform 同 FILES key），JS 停用
// 時全部顯示；偵測到平台時其餘收進展開區。
const cliCmds = {
	'windows-amd64': '.\\kmvpn-installer-windows-amd64.exe -config kmvpn-installer.json',
	'linux-amd64': './kmvpn-installer-linux-amd64 -config kmvpn-installer.json',
	'linux-arm64': './kmvpn-installer-linux-arm64 -config kmvpn-installer.json',
};
for (const arch of ['arm64', 'amd64'])
	cliCmds[`darwin-${arch}`] = `curl -fLO ${base}kmvpn-installer-darwin-${arch}\n` +
		`chmod +x kmvpn-installer-darwin-${arch}\n` +
		`./kmvpn-installer-darwin-${arch} -config kmvpn-installer.json`;
for (const [key, cmd] of Object.entries(cliCmds)) {
	const block = src.split(`data-platform="${key}"`)[1];
	assert(block, `cli ${key}`);
	assert(block.split('</div>')[0].includes(cmd), `cli cmd ${key}`);
}
// filterCli 對應：mac 架構不明留兩塊，其餘單塊
assert(src.includes("filterCli(['darwin-arm64', 'darwin-amd64'])"), 'filterCli mac');
assert(src.includes('filterCli([key])'), 'filterCli single');
assert(src.includes('id="cli-others" hidden'), 'cli others collapsed');
assert(!/data-platform=/.test(src.split('id="cli-others"')[1].split('</details>')[0]),
	'cli blocks start outside details');
console.log(`detect: ${cases.length} cases ok`);
