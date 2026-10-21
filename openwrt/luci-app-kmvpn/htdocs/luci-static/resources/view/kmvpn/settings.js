'use strict';
'require view';
'require form';
'require fs';
'require ui';
'require poll';
'require dom';

var stateText = {
	starting: '啟動中',
	connecting: '連線中',
	connected: '已連線',
	retrying: '重新連線中',
	error: '已停止（錯誤）',
	stopped: '未執行'
};

function fmtBytes(n) {
	var u = ['B', 'KB', 'MB', 'GB', 'TB'], i = 0;
	n = +n || 0;
	while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
	return n.toFixed(i ? 1 : 0) + ' ' + u[i];
}

function readStatus() {
	return L.resolveDefault(fs.read('/var/run/kmvpn/status.json'), null).then(function(raw) {
		try { return raw ? JSON.parse(raw) : { state: 'stopped' }; }
		catch (e) { return { state: 'stopped' }; }
	});
}

function renderStatus(node, st) {
	var color = st.state == 'connected' ? 'green' : (st.state == 'error' ? 'red' : 'inherit');
	var rows = [
		['狀態', E('strong', { 'style': 'color:' + color }, stateText[st.state] || st.state)]
	];
	if (st.message) rows.push(['訊息', st.message]);
	if (st.account_state) rows.push(['帳號狀態', st.account_state]);
	if (st.state == 'connected') {
		rows.push(['伺服器', '%s（%s）'.format(st.server || '-', (st.protocol || '').toUpperCase())]);
		rows.push(['VPN IP', st.tunnel_ip || '-']);
		rows.push(['DNS', st.dns || '-']);
		rows.push(['流量', '↓ %s / ↑ %s'.format(fmtBytes(st.rx_bytes), fmtBytes(st.tx_bytes))]);
		if (st.since) rows.push(['連線時間', new Date(st.since * 1000).toLocaleString()]);
	}
	if (st.reconnects) rows.push(['重新連線次數', st.reconnects]);

	dom.content(node, E('table', { 'class': 'table' }, rows.map(function(r) {
		return E('tr', { 'class': 'tr' }, [
			E('td', { 'class': 'td left', 'width': '25%' }, r[0]),
			E('td', { 'class': 'td left' }, r[1])
		]);
	})));
}

return view.extend({
	load: function() {
		return Promise.all([
			L.resolveDefault(fs.read('/var/run/kmvpn/lines.json'), '[]'),
			readStatus()
		]);
	},

	render: function(data) {
		var lines = [];
		try { lines = JSON.parse(data[0]) || []; } catch (e) {}

		var m, s, o;
		m = new form.Map('kmvpn', 'KM VPN', '讓整台路由器（以及連到它的裝置）使用 KM VPN 連線。');

		s = m.section(form.NamedSection, 'main', 'kmvpn');
		s.tab('basic', '基本設定');
		s.tab('advanced', '進階設定');

		o = s.taboption('basic', form.Flag, 'enabled', '啟用');
		o.rmempty = false;

		o = s.taboption('basic', form.Value, 'account', '帳號', 'App「我的」頁面上的數字帳號。');
		o.datatype = 'uinteger';
		o.rmempty = false;

		o = s.taboption('basic', form.Value, 'password', '密碼', '在 App 設定的登入密碼。若填了 token 可以留空。');
		o.password = true;

		o = s.taboption('basic', form.Value, 'token', 'Token', '可選。直接使用 App 的 token，就不需要密碼。');
		o.password = true;

		o = s.taboption('basic', form.ListValue, 'line_id', '線路',
			lines.length ? null : '尚未載入線路清單。請先填好帳號密碼、按「儲存並套用」，再按下方「載入線路」。');
		o.value('0', '自動（第一條線路）');
		lines.forEach(function(l) {
			o.value(String(l.LineId), l.LineName || l.LineNameEN || ('#' + l.LineId));
		});

		o = s.taboption('basic', form.ListValue, 'server_id', '伺服器');
		o.value('0', '自動');
		lines.forEach(function(l) {
			(l.Servers || []).forEach(function(srv, i) {
				if (srv.LineServerId)
					o.value(String(srv.LineServerId), '%s - %s'.format(l.LineName || l.LineId, srv.ServerName || ('線路 ' + (i + 1))));
			});
		});

		o = s.taboption('basic', form.Button, '_lines', '線路清單');
		o.inputtitle = '載入線路';
		o.inputstyle = 'action';
		o.onclick = function() {
			return fs.exec_direct('/usr/bin/kmvpn', ['lines']).then(function() {
				window.location.reload();
			}).catch(function(e) {
				ui.addNotification(null, E('p', '載入線路失敗：' + (e.message || e)), 'danger');
			});
		};

		o = s.taboption('basic', form.ListValue, 'mode', '模式');
		o.value('global', '全域（所有流量走 VPN）');
		o.value('smart', '智能（只有中國大陸 IP 走 VPN）');

		o = s.taboption('basic', form.ListValue, 'dns', 'DNS',
			'智能模式需要分流：大陸網站用 VPN 的 DNS 才會拿到大陸 IP 而走 VPN，國外網站用境外 DNS 才不會被污染。');
		o.value('auto', '自動（智能模式分流，全域模式用 VPN 的 DNS）');
		o.value('split', '分流');
		o.value('vpn', '全部用 VPN 的 DNS');
		o.value('none', '不更改路由器的 DNS');

		o = s.taboption('advanced', form.Value, 'foreign_dns', '境外 DNS', 'DNS 分流時，非大陸網域改問這台 DNS（經由原本的網路）。');
		o.datatype = 'ip4addr';
		o.placeholder = '8.8.8.8';

		o = s.taboption('advanced', form.ListValue, 'protocol', '傳輸協定');
		o.value('auto', '自動（依伺服器設定）');
		o.value('udp', 'UDP');
		o.value('tcp', 'TCP');

		o = s.taboption('advanced', form.ListValue, 'client_type', '用戶端類型', '登入時告訴伺服器的裝置類型，會計入同時連線裝置數。');
		o.value('2', 'Android');
		o.value('3', 'Android TV');
		o.value('4', 'iOS');
		o.value('5', 'Mac');
		o.value('1', 'Windows');

		o = s.taboption('advanced', form.ListValue, 'lang', 'API 語言');
		o.value('zh_tw', '繁體中文');
		o.value('en', 'English');

		o = s.taboption('advanced', form.Value, 'api_url', 'API 網址', '留空 = https://kmvpn.net');
		o.placeholder = 'https://kmvpn.net';

		o = s.taboption('advanced', form.Flag, 'domain_fallback', '備援網域',
			'API 網址連不上時，改試 App 的每月備援網域（*.xyz）與 kmvpn.net。');

		o = s.taboption('advanced', form.Value, 'app_version', '回報版本');
		o.placeholder = '1.9';

		o = s.taboption('advanced', form.Value, 'mtu', 'MTU');
		o.datatype = 'range(576,1500)';
		o.placeholder = '1400';

		var statusNode = E('div', {}, E('em', {}, '讀取中…'));
		renderStatus(statusNode, data[1]);
		poll.add(function() {
			return readStatus().then(function(st) { renderStatus(statusNode, st); });
		}, 3);

		return m.render().then(function(mapEl) {
			return E([], [
				E('div', { 'class': 'cbi-section' }, [ E('h3', {}, '連線狀態'), statusNode ]),
				mapEl
			]);
		});
	}
});
