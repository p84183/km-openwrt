'use strict';
'require view';
'require form';
'require fs';
'require ui';
'require poll';
'require dom';
'require uci';
'require rpc';
'require request';

// Text is English in the source and translated by LuCI (po/zh_Hant ->
// /usr/lib/lua/luci/i18n/kmvpn.zh-tw.lmo); the page follows the LuCI
// language (System -> System -> Language).

var LINES_CACHE = '/etc/kmvpn/lines.json',          // last list from the API (survives reboots)
    LINES_DEFAULT = '/usr/share/kmvpn/lines.json';  // built-in: the API's GetLines answer at build time

// Paragraph line-height and spacing are set here, not left to the
// theme: a theme line-height below the font size makes the wrapped
// lines of a paragraph overlap each other
var para = 'line-height:1.6;margin:0 0 .8em';

var stateText = {
	starting: _('Starting'),
	connecting: _('Connecting'),
	connected: _('Connected'),
	retrying: _('Reconnecting'),
	error: _('Stopped (error)'),
	stopped: _('Not running')
};

// line names: LineName is Chinese, LineNameEN English, like the app
var zh = (document.documentElement.getAttribute('lang') || '').toLowerCase().indexOf('zh') == 0;

function lineName(l) {
	return (zh ? (l.LineName || l.LineNameEN) : (l.LineNameEN || l.LineName)) || ('#' + l.LineId);
}

// LineImage is a country code (the app's built-in flags) or an image URL
function flagSrc(img) {
	if (/^https?:\/\//.test(img || ''))
		return img;
	if (/^[a-z]{2}$/i.test(img || ''))
		return L.resource('kmvpn/flags/' + img.toLowerCase() + '.png');
	return null;
}

// Signal bars of the app's line list (signal_*.xml) and its limits in ms
// (SpeedStatusUiUseCase). ms: undefined = still measuring, -1 = timeout.
var BARS = [
	'M6,31a5,5 0,0 1,5 5v5H1v-5A5,5 0,0 1,6 31Z',
	'M20,21a5,5 0,0 1,5 5V41H15V26A5,5 0,0 1,20 21Z',
	'M34,11a5,5 0,0 1,5 5V41H29V16A5,5 0,0 1,34 11Z',
	'M48,1a5,5 0,0 1,5 5V41H43V6A5,5 0,0 1,48 1Z'
];

function signalIcon(ms) {
	var n = 0, color = '', text = _('Measuring…'), svg;
	if (ms !== undefined) {
		if (ms > 0 && ms <= 100) { n = 4; color = '#92ff00'; text = _('Very fast'); }
		else if (ms > 0 && ms <= 300) { n = 3; color = '#92ff00'; text = _('Normal'); }
		else if (ms > 0 && ms <= 500) { n = 2; color = '#fbb137'; text = _('Slow'); }
		else if (ms > 0 && ms < 2000) { n = 1; color = '#ff0008'; text = _('Very slow'); }
		else text = _('Timeout');
		if (n) text += ' (%d ms)'.format(ms);
	}
	svg = '<svg viewBox="0 0 54 42" width="18" height="14" role="img" aria-label="%h" style="vertical-align:middle"><title>%h</title>'.format(text, text);
	BARS.forEach(function(d, i) {
		svg += '<path d="' + d + '" fill="' + (i < n ? color : '#6d6d83') + '">' +
			(ms === undefined ? '<animate attributeName="fill" values="#6d6d83;#92ff00;#6d6d83" dur="1.2s" begin="' + (i * .2) + 's" repeatCount="indefinite"/>' : '') + '</path>';
	});
	if (ms !== undefined && !n)
		svg += '<path d="M14,4.5L4.1,14.4M14,14.4L4.1,4.5" stroke="#6d6d83" stroke-width="2" stroke-linecap="round"/>';
	return svg + '</svg>';
}

function pingLines() {
	return fs.exec_direct('/usr/bin/kmvpn', ['lines', '-ping'], 'json');
}

// signal: key of the ping result (LineId, or "s" + LineServerId) or nothing.
// server: a specific line, listed under its country: while the list is open
// it is indented and shows only its own name; closed (the chosen value) it
// shows the flag and "country line" so the choice stays readable.
// The hide-open/hide-close classes come from LuCI's dropdown CSS; the
// elements carrying them get no inline display, which would override them.
function lineLabel(l, signal, server, index) {
	var src = flagSrc(l.LineImage),
	    flag = src ? E('img', { 'src': src, 'width': 20, 'height': 20, 'alt': '', 'style': 'border-radius:50%;flex:none',
		'onerror': function(ev) { ev.target.style.visibility = 'hidden'; } }) : E('span', { 'style': 'width:20px;flex:none' });
	if (server)
		flag.classList.add('hide-open');
	return E('span', { 'style': 'display:inline-flex;align-items:center;gap:.5em' + (signal ? ';width:100%' : '') }, [
		server ? E('span', { 'class': 'hide-close', 'style': 'width:20px;flex:none' }) : '',
		flag,
		server ? E('span', {}, [ E('span', { 'class': 'hide-open' }, lineName(l) + ' '), serverName(server, index) ]) : lineName(l),
		// a country itself: the API picks one of its lines
		(signal && !server) ? E('small', { 'class': 'hide-close', 'style': 'opacity:.6' }, _('any line')) : '',
		// hide-close: only shown while the dropdown is open, like the app
		signal ? E('span', { 'style': 'margin-left:auto;padding-left:1em' },
			E('span', { 'class': 'hide-close', 'data-signal': signal })) : ''
	]);
}

// like iOS Line.DisplayItem: the server's name, else "Line N" (N from 1)
function serverName(s, index) {
	return (zh ? (s.ServerName || s.ServerNameEN) : (s.ServerNameEN || s.ServerName)) || _('Line %d').format(index + 1);
}

function parseLines(raw) {
	try {
		var l = JSON.parse(raw);
		return Array.isArray(l) && l.length ? l : null;
	} catch (e) { return null; }
}

// cache first, then the built-in list, like PreferenceUtil.getLocalLines
function readLines() {
	return L.resolveDefault(fs.read(LINES_CACHE), '').then(function(raw) {
		var l = parseLines(raw);
		return l || L.resolveDefault(fs.read(LINES_DEFAULT), '').then(function(raw) {
			return parseLines(raw) || [];
		});
	});
}

// newest list from the API; kmvpn also writes the cache when it changed
function fetchLines() {
	return fs.exec_direct('/usr/bin/kmvpn', ['lines']).then(function(raw) {
		var l = parseLines(raw);
		if (!l) throw new Error(_('empty line list'));
		return l;
	});
}

function fmtBytes(n) {
	var u = ['B', 'KB', 'MB', 'GB', 'TB'], i = 0;
	n = +n || 0;
	while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
	return n.toFixed(i ? 1 : 0) + ' ' + u[i];
}

function fmtDate(d) {
	return /^\d{8}$/.test(d || '') ? '%s-%s-%s'.format(d.substr(0, 4), d.substr(4, 2), d.substr(6, 2)) : _('unknown date');
}

// one line about the mainland China list (kmvpn cnip status)
function cnipText(c) {
	if (!c || !c.count) return _('list not readable');
	var t = _('%s, %d networks (%s)').format(fmtDate(c.date), c.count, c.downloaded ? _('updated online') : _('built-in'));
	if (c.checked) t += _(', last checked %s').format(new Date(c.checked * 1000).toLocaleString());
	if (c.error) t += _(', last check failed: %s').format(c.error);
	return t;
}

// cnipDesc is assigned through innerHTML (the form description and
// the refresh after "update now"), and c.error inside cnipText comes
// from the network (an APNIC error answer): escape the whole line so
// it can never become markup. cnipText itself stays plain text for
// the notifications, which insert it as a text node.
function escHtml(s) {
	return String(s).replace(/[&<>"']/g, function(ch) {
		return { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[ch];
	});
}

function cnipDesc(c) {
	return _('Fetches the latest mainland China IP list from APNIC, like the app: checked daily while KM VPN runs, downloaded and saved on the router only when it changed.') +
		'<br />' + _('Current list: %s').format(escHtml(cnipText(c)));
}

// Empty means the default; anything else must be an https URL with a
// host (and a numeric port) and no userinfo/query, like the settings
// file and the daemon require: the password/token must never go out
// in clear text. The setup page below uses this same check.
function httpsUrlValidate(section_id, value) {
	if (!value)
		return true;
	return /^https:\/\/(\[[0-9A-Fa-f:]+\]|[A-Za-z0-9._-]+)(:[0-9]{1,5})?(\/[^\s'"`\\?#]*)?$/.test(value) ? true :
		_('Use an https:// URL (without a user name or password), otherwise the password/token would be sent unencrypted.');
}

function readCnip() {
	return L.resolveDefault(fs.exec_direct('/usr/bin/kmvpn', ['cnip', 'status'], 'json'), null);
}

function readStatus() {
	return L.resolveDefault(fs.read('/var/run/kmvpn/status.json'), null).then(function(raw) {
		try { return raw ? JSON.parse(raw) : { state: 'stopped' }; }
		catch (e) { return { state: 'stopped' }; }
	});
}

// Real-time traffic rate chart. renderStatus runs on every 3s poll and
// rebuilds the status block, so the history lives here at module level.
// 60 points at one poll each is about the last 3 minutes; nothing is
// stored on the router and the chart starts empty on every page load.
var RATE_POINTS = 60,
    rateHist = [],      // [{ rx, tx }] in bytes per second, oldest first
    rateLast = null,    // last counters seen while connected
    rateSeen = false;   // connected at least once since the page opened

function fmtRate(n) {
	return fmtBytes(n) + '/s';
}

// One sample per render; the rate uses the real time between samples,
// as a poll can be late (busy router, background tab). kmvpn syncs the
// counters to status.json every second, so a 3s poll sees fresh values
// and steady traffic draws a flat line, not a sawtooth. The sampling
// below also keys off the status "updated" stamp: if it has not moved,
// there is no new counter to sample (an older kmvpn only syncs every
// >5s, and an idle tunnel does not rewrite the file), so the chart
// waits for the next real sample instead of alternating 0 and 2x.
function sampleRate(st) {
	var now = Date.now(), rx = +st.rx_bytes, tx = +st.tx_bytes,
	    since = (+st.since || 0) + '/' + (+st.reconnects || 0),
	    updated = +st.updated || 0,
	    point = { rx: 0, tx: 0 };
	function baseline() {
		rateLast = { t: now, rx: rx, tx: tx, since: since,
		             updated: updated, seenAt: now, point: point };
	}
	function push(p, n) {
		for (var i = 0; i < (n || 1); i++) rateHist.push(p);
		while (rateHist.length > RATE_POINTS) rateHist.shift();
	}
	if (st.state == 'connected' && isFinite(rx) && isFinite(tx)) {
		rateSeen = true;
		if (!rateLast || since != rateLast.since) {
			// first sample, or it reconnected (even if the new
			// counters already passed the old ones): a fresh
			// baseline, not a spike
			baseline();
			push(point);
		} else if (updated && updated == rateLast.updated) {
			// no new counters since the last poll: keep showing
			// the last rate briefly, then the tunnel really is
			// idle and the line drops to zero
			if (now - rateLast.seenAt > 7000) {
				rateLast.t = now;
				rateLast.point = point;
				push(point);
				return point;
			}
			return rateLast.point;
		} else {
			var dt = (now - rateLast.t) / 1000;
			if (dt > 15) {
				// background tab: the gap is not "the last 3 minutes"
				// any more, so start the chart over instead of
				// squeezing a long average into one slot
				rateHist = [];
				baseline();
				push(point);
			} else if (dt > 0) {
				// counters only grow within a connection; a smaller
				// one means they restarted, not a negative rate.
				// Fill one slot per poll interval the sample spans,
				// so a 6s-old counter does not compress time.
				point.rx = rx >= rateLast.rx ? (rx - rateLast.rx) / dt : 0;
				point.tx = tx >= rateLast.tx ? (tx - rateLast.tx) / dt : 0;
				baseline();
				push(point, Math.max(1, Math.min(5, Math.round(dt / 3))));
			} else {
				return rateLast.point;
			}
		}
	} else {
		// disconnected or no counters: the line drops to zero and the
		// next connection starts from its own counters, no spike.
		// Before the first connection there is nothing to draw yet,
		// so do not fill the chart with zeroes while waiting.
		rateLast = null;
		if (!rateSeen) return point;
		push(point);
	}
	return point;
}

function rateChart(st) {
	var cur = sampleRate(st);
	if (!rateSeen) return '';
	var W = 600, H = 120, PAD = 6,
	    max = 0, i;
	for (i = 0; i < rateHist.length; i++)
		max = Math.max(max, rateHist[i].rx, rateHist[i].tx);
	var scale = max > 0 ? max : 1;
	function points(key) {
		return rateHist.map(function(p, i) {
			// right-aligned: the newest point is always at the edge
			var x = W - (rateHist.length - 1 - i) * (W / (RATE_POINTS - 1)),
			    y = H - PAD - (p[key] / scale) * (H - 2 * PAD);
			return x.toFixed(1) + ',' + y.toFixed(1);
		}).join(' ');
	}
	// E() does not guarantee the SVG namespace on old LuCI, so build
	// the chart nodes with createElementNS directly
	function svgEl(tag, attrs, children) {
		var el = document.createElementNS('http://www.w3.org/2000/svg', tag);
		for (var k in attrs) el.setAttribute(k, attrs[k]);
		(children || []).forEach(function(c) { el.appendChild(c); });
		return el;
	}
	function line(key, color) {
		return svgEl('polyline', {
			'points': points(key), 'fill': 'none', 'stroke': color,
			'stroke-width': 2, 'stroke-linejoin': 'round', 'stroke-linecap': 'round',
			'vector-effect': 'non-scaling-stroke'
		});
	}
	function legend(color, label, rate) {
		return E('span', { 'style': 'white-space:nowrap' }, [
			E('span', { 'style': 'display:inline-block;width:1.2em;height:0;border-top:3px solid ' + color + ';vertical-align:middle;margin-right:.35em' }),
			label + ' ' + fmtRate(rate)
		]);
	}
	var grid = [PAD, H / 2, H - PAD].map(function(y) {
		return svgEl('line', {
			'x1': 0, 'x2': W, 'y1': y, 'y2': y,
			'stroke': 'currentColor', 'stroke-opacity': .15,
			'vector-effect': 'non-scaling-stroke'
		});
	});
	return E('div', { 'style': 'margin-top:.6em' }, [
		E('div', { 'style': 'display:flex;flex-wrap:wrap;gap:.4em 1.2em;align-items:baseline' }, [
			E('strong', {}, _('Traffic rate (last 3 minutes)')),
			legend('#2a7fbe', '↓ ' + _('Download'), cur.rx),
			legend('#e67e22', '↑ ' + _('Upload'), cur.tx),
			E('span', { 'style': 'margin-left:auto;opacity:.7;white-space:nowrap' },
				max > 0 ? _('Peak %s').format(fmtRate(max)) : _('Waiting for traffic data…'))
		]),
		svgEl('svg', {
			'viewBox': '0 0 ' + W + ' ' + H,
			'preserveAspectRatio': 'none',
			'role': 'img',
			'aria-label': _('Traffic rate (last 3 minutes)'),
			'style': 'display:block;width:100%;height:120px;margin-top:.3em'
		}, grid.concat([ line('rx', '#2a7fbe'), line('tx', '#e67e22') ]))
	]);
}

// label/value rows; a value may be text, a node or an array (LuCI
// adds array items as text, so feed/package output stays text)
function infoTable(rows, width) {
	return E('table', { 'class': 'table' }, rows.map(function(r) {
		return E('tr', { 'class': 'tr' }, [
			E('td', { 'class': 'td left', 'width': width }, r[0]),
			E('td', { 'class': 'td left' }, r[1])
		]);
	}));
}

function renderStatus(node, st, lines) {
	var color = st.state == 'connected' ? 'green' : (st.state == 'error' ? 'red' : 'inherit');
	var rows = [
		[_('Status'), E('strong', { 'style': 'color:' + color }, stateText[st.state] || st.state)]
	];
	if (st.message) rows.push([_('Message'), st.message]);
	if (st.account_state) rows.push([_('Account'), st.account_state]);
	if (st.line_id) {
		var line = lines.filter(function(l) { return l.LineId == st.line_id; })[0];
		rows.push([_('Line'), line ? lineLabel(line) : '#' + st.line_id]);
	}
	if (st.mode && st.state != 'stopped')
		rows.push([_('Mode'), st.mode == 'smart' ? _('Smart (only mainland China IPs through the VPN)')
			: (st.chosen_mode == 'smart' ? _('Global (smart mode only splits on mainland lines)') : _('Global (all traffic through the VPN)'))]);
	if (st.state == 'connected') {
		rows.push([_('Server'), '%s (%s)'.format(st.server || '-', (st.protocol || '').toUpperCase())]);
		rows.push([_('VPN IP'), st.tunnel_ip || '-']);
		rows.push([_('DNS'), st.dns || '-']);
		rows.push([_('Traffic'), '↓ %s / ↑ %s'.format(fmtBytes(st.rx_bytes), fmtBytes(st.tx_bytes))]);
		if (st.since) rows.push([_('Connected since'), new Date(st.since * 1000).toLocaleString()]);
	}
	if (st.reconnects) rows.push([_('Reconnects'), st.reconnects]);
	if (st.kill_switch_paused)
		rows.push([_('Kill switch'), E('strong', {}, st.state == 'error'
			? _('Paused: account problem (see the message above). The VPN is stopped and LAN devices use the normal network for now. It reconnects and turns the kill switch back on by itself once the account works (tried every 10 minutes; Save & Apply after fixing the settings retries at once).')
			: _('Paused: the VPN has not connected since it started (see the message above). LAN devices use the normal network for now. It keeps retrying and turns the kill switch back on once connected.'))]);
	else if (st.kill_switch) {
		if (st.state == 'connected')
			rows.push([_('Kill switch'), _('Standing by (blocks LAN traffic if the VPN drops)')]);
		else
			rows.push([_('Kill switch'), E('strong', { 'style': 'color:#c60' }, st.mode == 'smart'
				? _('Blocking: LAN devices cannot reach mainland sites until the VPN is back')
				: _('Blocking: LAN devices have no internet until the VPN is back'))]);
	}
	if (st.dns_redirect) rows.push([_('Force LAN DNS'), _('On')]);
	if (st.block_ipv6) rows.push([_('Block IPv6'), _('On (LAN devices use IPv4 through the VPN)')]);
	var warn = function(label, text) {
		rows.push([label, E('strong', { 'style': 'color:#c00' }, text)]);
	};
	// guard_error / dns_error also show while stopped: a stop or cleanup
	// that could not remove the guard or restore dnsmasq leaves them set,
	// and the LAN may still be blocked or pointing at a dead forwarder
	if (st.guard_error)
		warn(_('Protection not active'), st.state == 'stopped' ? st.guard_error
			: _('The rules of the switched-on protections (kill switch, forced LAN DNS, IPv6 block) are not in place, so LAN traffic may leave through the normal network: %s').format(st.guard_error));
	if (st.dns_error)
		warn(_('DNS protection not active'), st.state == 'stopped' ? st.dns_error
			: _('dnsmasq is not using the VPN DNS forwarder, so LAN DNS queries may go to the normal resolver: %s').format(st.dns_error));
	if (st.ntp_error && st.state != 'stopped')
		warn(_('NTP outside the VPN'), _('Not active: %s').format(st.ntp_error));
	if (st.accel_error && st.state != 'stopped')
		warn(_('Hardware acceleration'), _('Could not be cleared, so connections opened before the VPN or a mode change may keep using the normal network until they end: %s').format(st.accel_error));
	else if (st.accel_off && st.state != 'stopped')
		rows.push([_('Hardware acceleration'), _('Off while the VPN service runs')]);
	if (st.fw_backend && st.state != 'stopped')
		rows.push([_('Firewall backend'), st.fw_backend == 'iptables' ? 'iptables + ipset' : 'nftables']);

	dom.content(node, E('div', {}, [
		infoTable(rows, '25%'),
		rateChart(st)
	]));
}

// ---- update source: version check and install (kmvpn-upgrade) -------------

var UPGRADE_CHECK = '/var/run/kmvpn/upgrade-check.json',   // last check
    UPGRADE_STATE = '/var/run/kmvpn/upgrade.json',         // last install
    REPLACED_FILES = '/etc/kmvpn/replaced.json';           // postinst put packaged files back (D6h)

function readJSON(path) {
	return L.resolveDefault(fs.read(path), null).then(function(raw) {
		try { return raw ? JSON.parse(raw) : {}; } catch (e) { return {}; }
	});
}

// { checked, current, ui_current, latest, error, newer } + install state
function readUpgrade() {
	return Promise.all([ readJSON(UPGRADE_CHECK), readJSON(UPGRADE_STATE), readJSON(REPLACED_FILES) ]).then(function(r) {
		return Object.assign({}, r[0], r[1], { replaced: r[2] });
	});
}

function fmtTime(t) {
	return t ? new Date(t * 1000).toLocaleString() : '-';
}

// same version ignoring the commit hash: 0.3.9-5-gabc1234 installed
// and 0.3.9-5-gdef5678 on the feed are equal, not a downgrade
function sameVersion(a, b) {
	var norm = function(v) {
		return String(v || '').replace(/_p([0-9]+)(-r[0-9]+)?$/, '-$1')
			.replace(/-g[0-9a-f]+/, '').replace(/-(r[0-9]+|dirty)$/, '');
	};
	return !!a && norm(a) == norm(b);
}

function canUpgrade(u) {
	// newer: kmvpn-upgrade compares the versions (an older feed is no update)
	return u.latest && !u.error && u.newer && u.state != 'upgrading';
}

// fs.exec resolves even on a non-zero exit; turn that into a throw
// carrying the command's output, so callers can use .catch
function execChecked(cmd, args) {
	return fs.exec(cmd, args).then(function(res) {
		if (res.code)
			throw new Error(((res.stderr || '') + (res.stdout || '')).trim() || ('exit ' + res.code));
		return res;
	});
}

// node: the container; note: optional line shown at the bottom (in progress, errors).
// Versions, errors and messages come from the feed and apk/opkg output: always
// pass them inside an array, so LuCI adds them as text and not as HTML
function renderUpgrade(node, u, note, busy) {
	var result;
	if (!u.checked)
		result = '-';
	else if (u.error)
		result = E('span', { 'style': 'color:red' }, [ u.error ]);
	else if (u.newer)
		result = E('strong', {}, _('New version available'));
	else if (sameVersion(u.latest, u.current))
		// not newer (checked above) and kmvpn matches the feed: the
		// LuCI package is current, newer, absent, or unreadable --
		// none of those is "the source has an older version"
		result = _('Up to date');
	else
		// e.g. switched back to stable while a newer test build is
		// installed: say so, and that nothing downgrades by itself
		result = _('The update source has an older version; it will not downgrade automatically');

	var rows = [
		[ _('Installed KM VPN version'), [ u.current || '-' ] ]
	];
	if (u.ui_current)
		rows.push([ _('Installed LuCI version'), [ u.ui_current ] ]);
	rows.push(
		[ _('Latest version'), [ (u.latest || '-') + (u.channel ? ' (' + u.channel + ')' : '') ] ],
		[ _('Last checked'), E([], [ fmtTime(u.checked), ' · ', result ]) ]
	);
	if (u.state == 'done' || u.state == 'failed')
		rows.push([ _('Last update'), E('span', { 'style': u.state == 'failed' ? 'color:red' : '' },
			[ '%s · %s'.format(fmtTime(u.finished), u.message || '') ]) ]);
	// an update found hand-edited packaged files (e.g. /etc/init.d/kmvpn)
	// and put the packaged version back; say which and where the copy is
	var rep = u.replaced;
	if (rep && Array.isArray(rep.files) && rep.files.length)
		rows.push([ _('Replaced edited files'), E([], rep.files.map(function(f) {
			return E('div', {}, [ fmtTime(rep.time), ' · ', String(f.file || ''),
				f.backup ? ' → ' + _('your copy: %s').format(String(f.backup)) : '' ]);
		})) ]);

	var refreshBtn = E('button', {
		'class': 'cbi-button cbi-button-neutral',
		'disabled': busy ? '' : null,
		'click': ui.createHandlerFn(null, function() { return checkUpgrade(node); })
	}, _('Refresh'));
	var upgradeBtn = E('button', {
		'class': 'cbi-button cbi-button-apply',
		'disabled': (busy || !canUpgrade(u)) ? '' : null,
		'click': function(ev) { ev.preventDefault(); confirmUpgrade(node, u); }
	}, _('Update'));

	dom.content(node, [
		infoTable(rows, '33%'),
		E('div', { 'class': 'right' }, [ refreshBtn, ' ', upgradeBtn ]),
		note ? E('p', { 'style': para }, E('em', {}, [ note ])) : ''
	]);
}

function checkUpgrade(node) {
	return readUpgrade().then(function(u) {
		renderUpgrade(node, u, _('Checking… (uses the saved URL and token)'), true);
		return fs.exec('/usr/sbin/kmvpn-upgrade', [ 'check' ]);
	}).then(function() {
		return readUpgrade();
	}).then(function(u) {
		if (u.state == 'upgrading')
			return waitUpgrade(node);
		renderUpgrade(node, u);
	}).catch(function(e) {
		return readUpgrade().then(function(u) { renderUpgrade(node, u, String(e.message || e)); });
	});
}

function confirmUpgrade(node, u) {
	ui.showModal(_('Update KM VPN'), [
		E('p', { 'style': para }, [ _('Install version %s (now KM VPN %s, LuCI %s)?').format(u.latest, u.current || '-', u.ui_current || '-') ]),
		E('p', { 'style': para }, E('strong', {}, _('The VPN disconnects for a few seconds while the new version is installed (with the kill switch on, LAN devices have no internet during that time).'))),
		E('div', { 'class': 'right' }, [
			E('button', { 'class': 'cbi-button cbi-button-neutral', 'click': ui.hideModal }, _('Cancel')),
			' ',
			E('button', {
				'class': 'cbi-button cbi-button-apply',
				'click': function() {
					ui.hideModal();
					startUpgrade(node);
				}
			}, _('Update'))
		])
	]);
}

function startUpgrade(node) {
	return readUpgrade().then(function(u) {
		renderUpgrade(node, u, _('Updating… the VPN disconnects for a few seconds. This page reloads when done.'), true);
		return execChecked('/usr/sbin/kmvpn-upgrade', [ 'start' ]);
	}).then(function() {
		return waitUpgrade(node);
	}).catch(function(e) {
		return readUpgrade().then(function(u) { renderUpgrade(node, u, String(e.message || e)); });
	});
}

// Polls a state file until a background install ends; installing
// luci-app-kmvpn reloads rpcd (it re-execs, keeping the session), so
// a read may fail briefly around that; keep polling through it.
// decide maps the state to 'reload' | 'finish' | 'wait' (a state
// still 'wait' after 5 minutes becomes 'timeout'); show renders it.
function pollState(read, decide, show) {
	var deadline = Date.now() + 5 * 60 * 1000;
	return new Promise(function(resolve) {
		(function poll() {
			read().then(function(st) {
				var outcome = decide(st);
				if (outcome == 'wait' && Date.now() > deadline)
					outcome = 'timeout';
				show(outcome, st);
				if (outcome == 'wait')
					window.setTimeout(poll, 2000);
				else
					resolve();
			}).catch(function() { window.setTimeout(poll, 2000); });
		})();
	});
}

function upgradeOutcome(u) {
	// installed: the check before the install found a newer version
	// (a "done" without it is the last record, put back because
	// there was nothing to install). No state at all: the file
	// could not be read (rpcd reloading), keep waiting
	if (u.state == 'done' && u.newer)
		return 'reload';
	return u.state && u.state != 'upgrading' ? 'finish' : 'wait';
}

function waitUpgrade(node) {
	return pollState(readUpgrade, upgradeOutcome, function(outcome, u) {
		renderUpgrade(node, u, {
			reload: _('Done, reloading…'),
			timeout: _('Still not finished after 5 minutes. Reload the page later, or check the system log (logread -e kmvpn-upgrade).'),
			wait: _('Updating… the VPN disconnects for a few seconds. This page reloads when done.')
		}[outcome], outcome == 'reload' || outcome == 'wait');
		if (outcome == 'reload')
			window.setTimeout(function() { location.reload(); }, 2000);
	});
}


// ---- settings export/import (shared format: docs/SETTINGS.md) -----------
// The file is produced and consumed by "kmvpn settings export|import" so
// LuCI and the later computer-side installer share one format and one
// validator. Secrets are omitted unless explicitly included; importing
// a file without secrets leaves this router's secrets untouched.

var SETTINGS_IMPORT = '/tmp/kmvpn-settings-import/settings.json',
    SETTINGS_MAX = 64 * 1024;

function downloadSettings(includeSecrets, note) {
	var args = [ 'settings', 'export' ];
	if (includeSecrets)
		args.push('-secrets');
	return execChecked('/usr/bin/kmvpn', args).then(function(res) {
		var blob = new Blob([ res.stdout ], { type: 'application/json' }),
		    a = E('a', { 'href': URL.createObjectURL(blob),
		                 'download': 'kmvpn-settings.json' });
		document.body.appendChild(a);
		a.click();
		a.remove();
		window.setTimeout(function() { URL.revokeObjectURL(a.href); }, 1000);
		note(includeSecrets
			? _('Exported with secrets. Anyone with this file can use your account and update source: keep it like a key.')
			: _('Exported without secrets. Passwords and tokens are not in the file.'));
	}).catch(function(e) {
		note(_('Exporting settings failed: %s').format(String(e.message || e)), true);
	});
}

function confirmExportSecrets(note) {
	ui.showModal(_('Export settings with secrets?'), [
		E('p', { 'style': para }, E('strong', {}, _('The file will contain your account password/token and the update source token. Anyone who gets it can use your account, like a key.'))),
		E('p', { 'style': para }, _('Only export with secrets if you will store the file somewhere safe.')),
		E('div', { 'class': 'right' }, [
			E('button', { 'class': 'cbi-button cbi-button-neutral', 'click': ui.hideModal }, _('Cancel')),
			' ',
			E('button', { 'class': 'cbi-button cbi-button-apply', 'click': function() {
				ui.hideModal();
				downloadSettings(true, note);
			} }, _('Export with secrets'))
		])
	]);
}

function importSettings(file, note) {
	if (file.size > SETTINGS_MAX) {
		note(_('The settings file is too large (limit %d KB).').format(SETTINGS_MAX / 1024), true);
		return Promise.resolve();
	}
	note(_('Importing…'));
	// prepare-import makes a root-owned 0700 upload directory, so a
	// pre-planted symlink at the upload path cannot redirect the file
	return execChecked('/usr/bin/kmvpn', [ 'settings', 'prepare-import' ]).then(function() {
		return uploadBlob(SETTINGS_IMPORT, file);
	}).then(function() {
		return execChecked('/usr/bin/kmvpn',
			[ 'settings', 'import', '-file', SETTINGS_IMPORT, '-delete-input' ]);
	}).then(function(res) {
		var r = {};
		try { r = JSON.parse(res.stdout); } catch (e) {}
		note(r.changed && r.changed.length
			? _('Settings imported. The page reloads now.')
			: _('Settings imported: nothing changed. The page reloads now.'));
		window.setTimeout(function() { location.reload(); }, 1500);
	}).catch(function(e) {
		note(_('Importing settings failed: %s').format(String(e.message || e)), true);
	});
}

function confirmImport(file, note) {
	ui.showModal(_('Import settings?'), [
		E('p', { 'style': para }, [ _('Import %s (%s)?').format(file.name, fmtBytes(file.size)) ]),
		E('p', { 'style': para }, _('The settings in the file replace the current ones (fields the file does not contain, and secrets it does not carry, stay as they are; changing the update source URL without a token clears the saved update token). The current settings are backed up on the router first, and the VPN service is restarted to match the imported on/off state. Save or discard any unsaved changes on this page first: importing reloads the page and unsaved changes are lost.')),
		E('div', { 'class': 'right' }, [
			E('button', { 'class': 'cbi-button cbi-button-neutral', 'click': ui.hideModal }, _('Cancel')),
			' ',
			E('button', { 'class': 'cbi-button cbi-button-apply', 'click': function() {
				ui.hideModal();
				importSettings(file, note);
			} }, _('Import'))
		])
	]);
}

function renderBackup(node) {
	var state = { secrets: false, file: null },
	    noteNode = E('p', { 'style': para });
	var note = function(msg, isError) {
		dom.content(noteNode, E('span',
			{ 'style': isError ? 'color:red' : '' }, [ msg ]));
	};
	var secretsBox = E('input', { 'type': 'checkbox', 'id': 'kmvpn-export-secrets',
		'change': function(ev) { state.secrets = ev.target.checked; } });
	var exportBtn = E('button', { 'type': 'button',
		'class': 'cbi-button cbi-button-action',
		'click': function(ev) {
			ev.preventDefault();
			if (state.secrets)
				confirmExportSecrets(note);
			else
				downloadSettings(false, note);
		} }, _('Export settings'));
	var fileInput = E('input', { 'type': 'file', 'id': 'kmvpn-import-file', 'style': 'max-width:100%',
		'accept': '.json,application/json',
		'change': function(ev) {
			state.file = ev.target.files[0] || null;
			importBtn.disabled = !state.file;
		} });
	var importBtn = E('button', { 'type': 'button',
		'class': 'cbi-button cbi-button-apply', 'disabled': '',
		'click': function(ev) {
			ev.preventDefault();
			if (state.file)
				confirmImport(state.file, note);
		} }, _('Import settings'));
	dom.content(node, [
		E('p', { 'style': para }, _('Export the KM VPN settings (account, line, mode, protections, on/off and update settings) to a file, or import them from one — for example when moving to another router. The same file format is used by the computer-side installer.')),
		E('div', { 'style': 'display:flex;flex-wrap:wrap;align-items:center;gap:.5em' }, [
			exportBtn,
			E('label', { 'for': 'kmvpn-export-secrets' }, [ secretsBox, ' ',
				_('Include secrets (account password/token and update source token)') ])
		]),
		E('div', { 'style': 'display:flex;flex-wrap:wrap;align-items:center;gap:.5em;margin-top:.5em' }, [
			fileInput, importBtn
		]),
		noteNode
	]);
	return node;
}

// ---- first install: download kmvpn for this CPU (kmvpn-setup) -------------
// luci-app-kmvpn is one package for every router. Without kmvpn the page
// asks for the feed token, downloads the kmvpn package for this CPU in the
// browser (the router has no HTTP client that can send the token) and
// uploads it; /usr/libexec/kmvpn-setup checks the signature and installs it.

var SETUP = '/usr/libexec/kmvpn-setup',
    SETUP_DIR = '/tmp/kmvpn-setup',
    SETUP_STATE = '/var/run/kmvpn-setup.json',
    FEED_DEFAULT = 'https://api.github.com/repos/p84183/km-openwrt-feed/contents';

function readSetupInfo() {
	return L.resolveDefault(fs.exec(SETUP, [ 'info' ]), null).then(function(res) {
		try { return JSON.parse(res.stdout); } catch (e) { return null; }
	});
}

// one file from the feed, as a Blob; same headers as kmvpn's own download
function feedGet(base, token, name) {
	var headers = {};
	if (/^https:\/\/api\.github\.com\//.test(base)) {
		headers['Accept'] = 'application/vnd.github.raw';
		headers['X-GitHub-Api-Version'] = '2022-11-28';
	}
	if (token)
		headers['Authorization'] = 'Bearer ' + token;
	return fetch(base.replace(/\/+$/, '') + '/' + name, { headers: headers, cache: 'no-store' }).catch(function(e) {
		throw new Error(_('The browser cannot reach the update source (%s). Check the URL and this computer\'s internet connection.').format(String(e.message || e)));
	}).then(function(r) {
		if (r.ok)
			return r.blob();
		var hint = '';
		if (r.status == 401)
			hint = _('the token is invalid or expired');
		else if (r.status == 404)
			hint = token ? _('wrong URL, or the token cannot read this repository') : _('a private source needs a token');
		throw new Error('%s: HTTP %d%s'.format(name, r.status, hint ? ' (' + hint + ')' : ''));
	});
}

// "<sha256>  <name>" lines; names are checked here too, they become paths
function parseFileList(text) {
	var list = [];
	text.split('\n').forEach(function(line) {
		var f = line.trim().split(/\s+/);
		if (f.length == 2 && /^[0-9a-fA-F]{64}$/.test(f[0]) && /^[A-Za-z0-9][A-Za-z0-9._+~-]*$/.test(f[1]))
			list.push({ sum: f[0].toLowerCase(), name: f[1] });
	});
	return list;
}

// what kmvpn-setup needs: the kmvpn package (and the LuCI one, to match it)
function setupFiles(pm, list) {
	var want = (pm == 'apk')
		? [ /^kmvpn-.+\.apk$/, /^luci-app-kmvpn-.+\.apk$/ ]
		: [ /^Packages$/, /^Packages\.sig$/, /^kmvpn_.+\.ipk$/, /^luci-app-kmvpn_.+\.ipk$/ ];
	var files = list.filter(function(e) {
		return want.some(function(re) { return re.test(e.name); });
	});
	var main = files.filter(function(e) { return /^kmvpn[-_]/.test(e.name); });
	var ui = files.filter(function(e) { return /^luci-app-kmvpn[-_]/.test(e.name); });
	if (main.length != 1 || ui.length > 1)
		throw new Error(_('The update source has no kmvpn package for this router.'));
	return files;
}

// cgi-io upload, like ui.uploadFile but without the file dialog
function uploadBlob(path, blob) {
	var data = new FormData();
	data.append('sessionid', rpc.getSessionID());
	data.append('filename', path);
	data.append('filedata', blob);
	return request.post(L.env.cgi_base + '/cgi-upload', data).then(function(res) {
		var r = res.json();
		if (!res.ok || !r || r.failure)
			throw new Error(_('Upload to the router failed: %s').format(path));
		return r;
	});
}

// info.input holds what is typed (the URL starts from kmvpn_feed),
// so redrawing for progress or after an error keeps it
function renderSetup(node, info, note, busy) {
	var input = info.input || (info.input = { token: '', url: '' });
	var tokenInput = E('input', { 'type': 'password', 'class': 'cbi-input-password', 'id': 'kmvpn-setup-token', 'autocomplete': 'new-password',
		'data-lpignore': 'true', 'data-1p-ignore': '',
		'placeholder': _('Leave empty to use the built-in token'),
		'value': input.token, 'disabled': busy ? '' : null,
		'input': function(ev) { input.token = ev.target.value; } });
	var urlInput = E('input', { 'type': 'text', 'class': 'cbi-input-text', 'id': 'kmvpn-setup-url', 'placeholder': FEED_DEFAULT,
		'value': input.url, 'disabled': busy ? '' : null,
		'input': function(ev) { input.url = ev.target.value; } });
	var btn = E('button', {
		'class': 'cbi-button cbi-button-apply',
		'disabled': (busy || !info.arch) ? '' : null,
		'click': ui.createHandlerFn(null, function() {
			return runSetup(node, info, input.token.trim(), input.url.trim());
		})
	}, _('Install'));

	var rows = [
		[ _('Router CPU'), [ info.arch ? '%s (%s, %s)'.format(info.arch, info.distrib_arch || '-', info.pm) : E('span', { 'style': 'color:red' }, [ _('Not supported: %s').format(info.distrib_arch || '-') ]) ] ],
		[ _('Token'), E([], [ tokenInput, E('div', { 'class': 'cbi-value-description', 'style': 'line-height:1.5;margin-top:.3em' }, _('Leave empty to use the saved token, or the built-in one for the default source. Fill in to use your own token; it is saved on the router for later updates.')) ]) ],
		[ _('URL'), E([], [ urlInput, E('div', { 'class': 'cbi-value-description', 'style': 'line-height:1.5;margin-top:.3em' }, _('Empty = the default private source (GitHub p84183/km-openwrt-feed).')) ]) ]
	];

	dom.content(node, [
		E('p', { 'style': para }, _('KM VPN itself is not installed yet. This page downloads the version for this router and installs it; the VPN can be set up after that. Downloading uses this computer\'s internet connection.')),
		E('p', { 'style': para }, _('On a new install, automatic updates are on by default: every day at 04:00 (the router\'s time zone) a new version is installed if there is one. The VPN disconnects for a few seconds while updating; with the kill switch on, LAN devices have no internet during that time instead of bypassing the VPN. You can change or turn this off afterwards in the KM VPN updates tab.')),
		infoTable(rows, '33%'),
		E('div', { 'class': 'right' }, [ btn ]),
		note ? E('p', { 'style': para }, E('em', {}, [ note ])) : ''
	]);
}

// Feed token fields are password inputs, which browsers and password
// managers fill with a saved login (the router's root password, say) when
// the page opens. Saving the page then stored that as the feed token and
// updates failed (DECISIONS D6d). "new-password" tells them not to fill it;
// LuCI's password widget sets no autocomplete itself.
function noAutofill(node) {
	var inputs = node.querySelectorAll ? node.querySelectorAll('input') : [];
	for (var i = 0; i < inputs.length; i++) {
		inputs[i].setAttribute('autocomplete', 'new-password');
		inputs[i].setAttribute('data-lpignore', 'true');
		inputs[i].setAttribute('data-1p-ignore', '');
	}
	return node;
}

// Spelling the default source out (or a trailing slash) is the same
// choice as leaving it empty: built-in/saved token included
function normalizeFeedUrl(url) {
	if (/^https:\/\//.test(url))
		url = url.replace(/\/+$/, '');
	return url == FEED_DEFAULT ? '' : url;
}

// Which token an install uses, and what to save for later updates:
// a typed token is saved; left empty, a saved token for the same URL
// is used as-is, and with none saved the built-in one serves the
// default source (never written to the config or shown). Changing
// the URL drops the saved token instead of sending it to the new
// source. write is applied only after the download succeeds, so a
// failed attempt leaves the saved source untouched.
function tokenDecision(token, url, savedUrl, savedToken) {
	if (token)
		return { token: token, write: { url: url, token: token }, builtin: false };
	if (url == savedUrl && savedToken)
		return { token: savedToken, write: null, builtin: false };
	return { token: '', builtin: !url,
	         write: url != savedUrl ? { url: url, token: '' } : null };
}

function runSetup(node, info, token, url) {
	url = normalizeFeedUrl(url);
	var base = url || FEED_DEFAULT,
	    dir = (info.pm == 'apk' ? 'apk/' : 'ipk/') + info.arch;
	var say = function(msg) { renderSetup(node, info, msg, true); };
	var pendingWrite = null; // config change, applied after the download
	var files = null; // download list, built across the promise chain below

	// the token goes in a header: never over plain HTTP (and the
	// packages are only signature-checked after download, so a
	// clear-text source could also just refuse service / feed junk)
	if (httpsUrlValidate(null, base) !== true) {
		renderSetup(node, info, _('The URL must start with https://, otherwise the token would be sent unencrypted.'));
		return Promise.resolve();
	}

	say(_('Preparing…'));
	return execChecked(SETUP, [ 'prepare' ]).then(function() {
		return uci.load('kmvpn_feed').catch(function() {
			throw new Error(_('Cannot read the saved update source settings.'));
		});
	}).then(function() {
		var d = tokenDecision(token, url,
			uci.get('kmvpn_feed', 'feed', 'url') || '',
			uci.get('kmvpn_feed', 'feed', 'token') || '');
		token = d.token;
		pendingWrite = d.write;
		if (d.builtin)
			return fs.exec(SETUP, [ 'token' ]).then(function(res) {
				token = (res.stdout || '').trim();
				if (!token)
					throw new Error(_('This package has no built-in token; enter one.'));
			});
	}).then(function() {
		say(_('Reading the file list…'));
		return feedGet(base, token, dir + '/files.txt');
	}).then(function(blob) {
		return blob.text().then(function(text) {
			files = setupFiles(info.pm, parseFileList(text));
			// files.txt too: kmvpn-setup checks every file against it;
			// VERSION (feed root) too: the packages' internal name and
			// version must match it, so an old signed package cannot
			// be served under a new version
			files.unshift({ name: 'files.txt', blob: blob });
			return feedGet(base, token, 'VERSION');
		}).then(function(vblob) {
			files.unshift({ name: 'VERSION', blob: vblob });
			return files.reduce(function(p, f, i) {
				return p.then(function() {
					say(_('Downloading %s (%d/%d)…').format(f.name, i + 1, files.length));
					return f.blob ? f.blob : feedGet(base, token, dir + '/' + f.name);
				}).then(function(b) {
					return uploadBlob(SETUP_DIR + '/' + f.name, b);
				}).then(function(r) {
					if (f.sum && r.sha256sum && r.sha256sum != f.sum)
						throw new Error(_('%s does not match its checksum').format(f.name));
				});
			}, Promise.resolve());
		});
	}).then(function() {
		if (!pendingWrite)
			return null;
		// "kmvpn-setup start" saves it with the uci command line: LuCI's
		// ACLs never grant ubus uci commit (DECISIONS D6b)
		return uploadBlob(SETUP_DIR + '/feed.json',
			new Blob([ JSON.stringify(pendingWrite) ], { type: 'application/json' }));
	}).then(function() {
		say(_('Installing…'));
		return execChecked(SETUP, [ 'start' ]);
	}).then(function() {
		return waitSetup(node, info);
	}).catch(function(e) {
		renderSetup(node, info, String(e.message || e));
	});
}

function setupOutcome(st) {
	if (st.state == 'done')
		return 'reload';
	return st.state == 'failed' ? 'finish' : 'wait';
}

function waitSetup(node, info) {
	return pollState(function() { return readJSON(SETUP_STATE); }, setupOutcome, function(outcome, st) {
		renderSetup(node, info, {
			reload: _('Installed, reloading…'),
			finish: st.message || _('Installation failed'),
			timeout: _('Still not finished after 5 minutes. Reload the page later, or check the system log (logread -e kmvpn-setup).'),
			wait: _('Installing… this takes up to a minute.')
		}[outcome], outcome == 'reload' || outcome == 'wait');
		if (outcome == 'reload')
			window.setTimeout(function() { location.reload(); }, 2000);
	});
}

// One dropdown for the line, with flags and (when open) signal bars, like the
// app's line picker (iOS "group and line"), and the reload button next to it.
// Each country is followed by its lines. Values: "0" automatic, "<LineId>"
// a country (the API picks the server), "<LineId>-<LineServerId>" one of
// its lines (only that server). They are stored as line_id + server_id.
var LineValue = form.ListValue.extend({
	__name__: 'CBI.KmvpnLineValue',

	lines: [],

	cfgvalue: function(section_id) {
		var line = uci.get('kmvpn', section_id, 'line_id') || '0',
		    server = +(uci.get('kmvpn', section_id, 'server_id') || 0);
		return server ? line + '-' + server : line;
	},

	write: function(section_id, value) {
		var p = String(value).split('-');
		uci.set('kmvpn', section_id, 'line_id', p[0]);
		uci.set('kmvpn', section_id, 'server_id', p[1] || '0');
	},

	renderDropdown: function(section_id, cfgvalue) {
		var value = String(cfgvalue != null ? cfgvalue : '0'),
		    choices = { '0': E('span', {}, _('Automatic (first line)')) },
		    order = ['0'];
		// each country, then its lines under it (like the app's "group and
		// line" list). Picking the country lets the API choose the line.
		this.lines.forEach(function(l) {
			choices[String(l.LineId)] = lineLabel(l, String(l.LineId));
			order.push(String(l.LineId));
			(l.Servers || []).forEach(function(srv, i) {
				var key = l.LineId + '-' + srv.LineServerId;
				choices[key] = lineLabel(l, 's' + srv.LineServerId, srv, i);
				order.push(key);
			});
		});
		if (!(value in choices)) { // a stored line the list no longer has
			choices[value] = E('span', {}, '#' + value);
			order.push(value);
		}
		var widget = new ui.Dropdown(value, choices, {
			id: this.cbid(section_id),
			sort: order,
			optional: false
		});
		var node = widget.render();
		node.style.minWidth = '14em';
		// like the app: measure each time the list opens
		new MutationObserver(L.bind(function() {
			if (node.hasAttribute('open'))
				this.measure(node);
		}, this)).observe(node, { attributes: true, attributeFilter: ['open'] });
		return node;
	},

	renderWidget: function(section_id, option_index, cfgvalue) {
		return E('div', { 'style': 'display:flex;flex-wrap:wrap;align-items:center;gap:.5em' }, [
			this.renderDropdown(section_id, cfgvalue),
			E('button', {
				'class': 'btn cbi-button cbi-button-action',
				'click': ui.createHandlerFn(this, 'onreload')
			}, _('Reload lines'))
		]);
	},

	measure: function(node) {
		var show = function(res) {
			node.querySelectorAll('[data-signal]').forEach(function(el) {
				el.innerHTML = signalIcon(res ? (res[el.getAttribute('data-signal')] || -1) : undefined);
			});
		};
		if (node.measuring)
			return;
		node.measuring = true;
		show(null);
		return pingLines().then(show, function() { show({}); }).then(function() { node.measuring = false; });
	},

	// swap in a newer list from the API without reloading the page (keeps
	// the choice). A specific line that is not on it falls back to its
	// country line, like the apps; saved as server_id=0 on Save. Only done
	// with a fresh list: the saved or built-in one may be old.
	setLines: function(section_id, lines) {
		var value = String(this.formvalue(section_id) || '0'),
		    p = value.split('-'),
		    line = p[1] && lines.filter(function(l) { return String(l.LineId) == p[0]; })[0];
		if (line && !(line.Servers || []).some(function(srv) { return String(srv.LineServerId) == p[1]; }))
			value = p[0];
		if (JSON.stringify(lines) == JSON.stringify(this.lines) && value == this.formvalue(section_id))
			return;
		this.lines = lines;
		var old = document.getElementById(this.cbid(section_id));
		if (!old)
			return;
		// widget-change bubbles to the wrapper, where LuCI listens
		old.parentNode.replaceChild(this.renderDropdown(section_id, value), old);
	}
});

return view.extend({
	load: function() {
		return readSetupInfo().then(function(info) {
			// kmvpn not installed: only the installer
			if (info && !info.installed) {
				// the feed URL may be saved from an earlier install; the
				// token field always starts empty (empty = built-in token,
				// never shown)
				return L.resolveDefault(uci.load('kmvpn_feed'), null).then(function() {
					info.input = {
						token: '',
						url: uci.get('kmvpn_feed', 'feed', 'url') || ''
					};
					return { setup: info };
				});
			}
			return Promise.all([
				readLines(),
				readStatus(),
				readCnip()
			]);
		});
	},

	render: function(data) {
		if (data.setup) {
			var setupNode = E('div', {});
			renderSetup(setupNode, data.setup);
			return E([], [
				E('h2', {}, _('KM VPN')),
				E('div', { 'class': 'cbi-section' }, [ E('h3', {}, _('Install KM VPN')), setupNode ])
			]);
		}

		var lines = data[0], m, s, o, lineOpt;

		m = new form.Map('kmvpn', _('KM VPN'), _('Lets the whole router (and every device connected to it) use KM VPN.'));

		s = m.section(form.NamedSection, 'main', 'kmvpn');
		s.tab('basic', _('Basic settings'));
		s.tab('advanced', _('Advanced settings'));
		// not plain 'Updates': LuCI merges every catalog of a language into one
		// table, and the system package manager's 'Updates' (zh-tw: 可升级)
		// can win over ours
		s.tab('update', _('KM VPN updates'));
		s.tab('backup', _('Backup'));

		var backupNode = E('div', {});
		renderBackup(backupNode);
		o = s.taboption('backup', form.DummyValue, '_backup', _('Settings file'));
		o.renderWidget = function() { return backupNode; };

		o = s.taboption('basic', form.Flag, 'enabled', _('Enable'));
		o.rmempty = false;

		o = s.taboption('basic', form.Value, 'account', _('Account'), _('The numeric account on the "Me" page of the app.'));
		o.datatype = 'uinteger';
		o.rmempty = false;

		o = s.taboption('basic', form.Value, 'password', _('Password'), _('The login password set in the app. Can be left empty when a token is set.'));
		o.password = true;

		o = s.taboption('basic', form.Value, 'token', _('Token'), _('Optional. Use the token from the app instead of the password.'));
		o.password = true;

		lineOpt = o = s.taboption('basic', LineValue, 'line_id', _('Line'),
			_('Pick a country: the server is picked for you and changed when it is busy. Pick a line under it: only that server is used. If that line leaves the line list, this menu switches back to its country (takes effect after Save); until then the VPN stops and retries every 10 minutes.'));
		o.lines = lines;

		// the automatic refresh and a click can overlap: apply only the
		// answer of the latest request
		var refreshSeq = 0;
		var refresh = function() {
			var seq = ++refreshSeq;
			return fetchLines().then(function(l) {
				if (seq != refreshSeq)
					return;
				lineOpt.setLines('main', l);
				lines = l;
			}, function(e) {
				if (seq == refreshSeq) // a newer request decides
					throw e;
			});
		};

		lineOpt.onreload = function() {
			return refresh().catch(function(e) {
				ui.addNotification(null, E('p', { 'style': para }, _('Loading lines failed: %s').format(e.message || e)), 'danger');
			});
		};

		o = s.taboption('basic', form.ListValue, 'mode', _('Mode'),
			_('Smart mode works like in the app: it only splits on a mainland line (e.g. Shenzhen). On any other line (e.g. Hong Kong) all traffic goes through the VPN, same as global mode.'));
		o.value('global', _('Global (all traffic through the VPN)'));
		o.value('smart', _('Smart (only mainland China IPs through the VPN)'));

		o = s.taboption('advanced', form.Flag, 'cn_update', _('Update mainland China IP list'), cnipDesc(data[2]));
		o.default = '1';
		o.rmempty = false;
		o.retain = true; // keep it in global mode: a mode change alone needs no VPN restart
		o.depends('mode', 'smart');

		o = s.taboption('advanced', form.Button, '_cnip', ' ');
		o.inputtitle = _('Update mainland China IP list now');
		o.inputstyle = 'action';
		o.depends('mode', 'smart');
		o.onclick = function() {
			return fs.exec('/usr/bin/kmvpn', ['cnip', 'update']).then(function(r) {
				if (r.code != 0)
					throw new Error((r.stderr || r.stdout || '').trim());
				return readCnip().then(function(c) {
					ui.addNotification(null, E('p', { 'style': para }, c && c.changed
						? _('Mainland China IP list updated: %s').format(cnipText(c))
						: _('Mainland China IP list unchanged: %s').format(cnipText(c))), 'info');
					var el = document.querySelector('[data-name="cn_update"] .cbi-value-description');
					if (el) el.innerHTML = cnipDesc(c);
				});
			}).catch(function(e) {
				ui.addNotification(null, E('p', { 'style': para }, _('Updating the mainland China IP list failed: %s').format(e.message || e)), 'danger');
			});
		};

		o = s.taboption('advanced', form.Flag, 'ntp_direct', _('NTP outside the VPN'),
			_('Time sync (NTP, UDP port 123) of the router and LAN devices goes through the normal network. Routers usually have no battery clock and a wrong time makes the VPN login fail, so keep this on.'));
		o.default = '1';
		o.rmempty = false;

		o = s.taboption('advanced', form.Flag, 'kill_switch', _('Kill switch (block when disconnected)'),
			_('While the VPN is disconnected or reconnecting, LAN traffic that should use the VPN is blocked instead of silently going through the normal network (global mode: all traffic; smart mode: mainland sites only). DNS does not fall back to the ISP DNS either. The router\'s own connections (VPN login, time sync) are not affected. Like the app, account problems and a VPN that never connects lift the block. Unticking "Enable" in the basic settings also lifts it.'));
		o.default = '1';
		o.rmempty = false;

		o = s.taboption('advanced', form.Flag, 'block_on_crash', _('Keep blocking if kmvpn crashes'),
			_('If kmvpn exits unexpectedly, the system restarts it after about 5 seconds. Ticked: the kill switch keeps blocking meanwhile. Unticked: like the app, nothing is blocked meanwhile and traffic uses the normal network. Only matters with the kill switch on.'));
		o.default = '1';
		o.rmempty = false;
		o.depends('kill_switch', '1');

		o = s.taboption('advanced', form.Flag, 'accel_off', _('Disable hardware acceleration'),
			_('Only for routers with Qualcomm hardware acceleration (ECM / NSS, e.g. Linksys MBE70). Connections already taken over by the hardware skip the routes and the kill switch. kmvpn clears them whenever the VPN starts, connects, changes mode or updates the mainland list, which is normally enough. Ticked: hardware acceleration is off as long as the VPN service runs (no gap at all, but direct traffic is slower); it comes back when the service stops.'));
		o.default = '0';
		o.rmempty = false;

		o = s.taboption('advanced', form.Flag, 'dns_redirect', _('Force LAN DNS'),
			_('Some phones and TV boxes use their own DNS (e.g. 8.8.8.8) and so skip the VPN / split DNS. When on, DNS queries (port 53) from LAN devices to outside servers are answered by the router. Encrypted DNS (DoH, DoT) cannot be redirected.'));
		o.default = '0';
		o.rmempty = false;

		o = s.taboption('advanced', form.Flag, 'block_ipv6', _('Block IPv6'),
			_('Only when all traffic goes through the VPN (global mode, or smart mode on a line outside the mainland). The VPN carries IPv4 only, so if your ISP provides IPv6, LAN devices could reach dual-stack sites over IPv6 and skip the VPN. When on, the router stops handing out IPv6 addresses of websites (AAAA records) and blocks LAN IPv6 to the internet, so devices use IPv4 through the VPN. Smart mode on a mainland line is not affected: IPv6 of mainland sites is already hidden there and other sites go direct as usual.'));
		o.default = '1';
		o.rmempty = false;

		o = s.taboption('advanced', form.ListValue, 'dns', _('DNS'),
			_('Normally keep "Automatic": like the app, DNS follows the mode. Smart mode needs split DNS: mainland sites must use the VPN DNS to get mainland IPs (and go through the VPN), other sites use the foreign DNS to avoid poisoned answers.'));
		o.value('auto', _('Automatic (split in smart mode, VPN DNS in global mode)'));
		o.value('split', _('Split'));
		o.value('vpn', _('Always the VPN DNS'));
		o.value('none', _('Do not change the router DNS'));

		o = s.taboption('advanced', form.Value, 'foreign_dns', _('Foreign DNS'), _('With split DNS, non-mainland names are resolved by this server (through the normal network). With the kill switch, all DNS queries go here while the VPN is disconnected, never to the ISP DNS.'));
		o.datatype = 'ip4addr';
		o.placeholder = '8.8.8.8';

		o = s.taboption('advanced', form.ListValue, 'protocol', _('Protocol'));
		o.value('auto', _('Automatic (server setting)'));
		o.value('udp', 'UDP');
		o.value('tcp', 'TCP');

		o = s.taboption('advanced', form.ListValue, 'client_type', _('Client type'), _('The device type reported to the server at login; it counts towards simultaneous devices.'));
		o.value('2', _('Android (recommended)'));
		o.value('7', _('OpenWrt (not accepted by the VPN servers yet)'));
		o.value('3', 'Android TV');
		o.value('4', 'iOS');
		o.value('5', 'Mac');
		o.value('1', 'Windows');

		o = s.taboption('advanced', form.Value, 'app_version', _('Reported version'));
		o.placeholder = '1.9';

		o = s.taboption('advanced', form.ListValue, 'lang', _('API language'), _('Language of the messages from the KM server (account state, errors).'));
		o.value('zh_tw', '繁體中文');
		o.value('en', 'English');

		o = s.taboption('advanced', form.Value, 'api_url', _('API URL'), _('Empty = https://kmvpn.net'));
		o.placeholder = 'https://kmvpn.net';
		o.validate = httpsUrlValidate;

		o = s.taboption('advanced', form.Flag, 'domain_fallback', _('Backup domains'),
			_("When the API URL cannot be reached, also try the app's monthly backup domains (*.xyz) and kmvpn.net."));

		o = s.taboption('advanced', form.Value, 'mtu', _('MTU'));
		o.datatype = 'range(576,1500)';
		o.placeholder = '1400';

		// update tab: version, automatic update and the update source. The
		// options live in their own config file, so changing them does not
		// restart the VPN; option names are unchanged (DECISIONS D4f)
		m.chain('kmvpn_feed');
		o = s.taboption('update', form.SectionValue, '_feed', form.NamedSection, 'feed', 'feed');
		var fs_ = o.subsection;
		fs_.uciconfig = 'kmvpn_feed';
		fs_.addremove = false;

		var upgradeNode = E('div', {}, E('em', {}, _('Loading…')));
		o = fs_.option(form.DummyValue, '_upgrade', _('Version'));
		o.renderWidget = function() { return upgradeNode; };

		o = fs_.option(form.ListValue, 'channel', _('Update channel'),
			_('Stable: release versions. Test: the newest main build, which may be unstable. Switching saves immediately and checks that channel; automatic updates follow it. Switching back to stable while a newer test version is installed does not downgrade automatically.'));
		o.value('stable', _('Stable'));
		o.value('test', _('Test'));
		o.default = 'stable';
		o.rmempty = false;
		// kmvpn-upgrade reads the saved config, so persist the choice
		// before re-checking (this also applies any other saved changes)
		o.onchange = function(ev, section_id, value) {
			var prev = uci.get('kmvpn_feed', 'feed', 'channel') || 'stable';
			var saved = false;
			uci.set('kmvpn_feed', 'feed', 'channel', value);
			return uci.save().then(function() { saved = true; return uci.apply(); })
				.then(function() { return checkUpgrade(upgradeNode); })
				.catch(function(e) {
					// not saved: put the select (and the staged value)
					// back and say why, instead of showing a switch
					// that never happened. Once save() succeeded the
					// config file already has the new channel (and
					// kmvpn-upgrade reads it), so an apply() failure
					// keeps the new value on screen to match the file
					// instead of a later form Save writing prev back.
					if (!saved) {
						uci.set('kmvpn_feed', 'feed', 'channel', prev);
						if (ev && ev.target)
							ev.target.value = prev;
					}
					return readUpgrade().then(function(u) {
						renderUpgrade(upgradeNode, u, String(e.message || e));
					});
				});
		};

		o = fs_.option(form.Flag, 'auto_upgrade', _('Automatic update'),
			_('Every day at the time below, install a new version if there is one. <strong>The VPN disconnects for a few seconds while updating</strong>; with the kill switch on, LAN devices have no internet during that time instead of bypassing the VPN. If the update fails, the VPN is started again and it tries again the next day. On a new install this is on by default, at 04:00; routers installed before keep their own setting and time. Keeping it on is recommended, so fixes arrive without you having to check.'));

		o = fs_.option(form.Value, 'upgrade_time', _('Update time'),
			_('HH:MM, in the router\'s time zone (System → System → Timezone).'));
		o.depends('auto_upgrade', '1');
		// a missing option means 03:00 to kmvpn-upgrade too (pre-D6f installs):
		// keep the field in step (new installs get an explicit 04:00)
		o.placeholder = '03:00';
		o.default = '03:00';
		o.rmempty = false;
		o.validate = function(section_id, value) {
			return /^([01]?[0-9]|2[0-3]):[0-5][0-9]$/.test(value) ? true : _('Use HH:MM, e.g. 04:00');
		};

		o = fs_.option(form.Value, 'url', _('Update source URL'),
			_('Where the router downloads new versions of KM VPN (also from SSH: <code>kmvpn-upgrade</code>). Empty = the default private source (GitHub p84183/km-openwrt-feed). For a public source enter its HTTPS URL.'));
		o.placeholder = 'https://api.github.com/repos/p84183/km-openwrt-feed/contents';
		o.validate = httpsUrlValidate;

		o = fs_.option(form.Value, 'token', _('Update source token'), _('Empty = the built-in token for the default source. Fill in to use your own token, or for a custom private source; a public source needs none.'));
		o.password = true;
		o.renderWidget = function(/* ... */) {
			return noAutofill(form.Value.prototype.renderWidget.apply(this, arguments));
		};

		var statusNode = E('div', {}, E('em', {}, _('Loading…')));
		renderStatus(statusNode, data[1], lines);
		poll.add(function() {
			return readStatus().then(function(st) { renderStatus(statusNode, st, lines); });
		}, 3);

		return m.render().then(function(mapNode) {
			// like the app's home page: show the saved list at once, then
			// fetch the newest one in the background
			refresh().catch(function() {});
			// check the update source every time the page opens
			checkUpgrade(upgradeNode);
			return E([], [
				E('div', { 'class': 'cbi-section' }, [ E('h3', {}, _('Connection status')), statusNode ]),
				mapNode
			]);
		});
	}
});
