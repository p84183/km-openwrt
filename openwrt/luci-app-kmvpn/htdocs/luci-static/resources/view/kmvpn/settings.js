'use strict';
'require view';
'require form';
'require fs';
'require ui';
'require poll';
'require dom';
'require uci';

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
	if (st.kill_switch_paused)
		rows.push(['Kill switch', E('strong', {}, st.state == 'error' ? '已暫停：帳號有問題（原因見上方訊息），VPN 已停止，區網暫時改走一般網路。帳號恢復後會自動連上並重新啟用（每 10 分鐘試一次，修正設定後按「儲存並套用」會馬上重試）。' : '已暫停：啟動後一直連不上 VPN（原因見上方訊息），區網暫時改走一般網路。仍會持續重試，連上後自動重新啟用。')]);
	else if (st.kill_switch) {
		if (st.state == 'connected')
			rows.push(['Kill switch', '待命（VPN 斷線時會擋住區網流量）']);
		else
			rows.push(['Kill switch', E('strong', { 'style': 'color:#c60' },
				st.mode == 'smart' ? '封鎖中：區網裝置暫時連不上大陸網站，VPN 連上後自動恢復'
					: '封鎖中：區網裝置暫時無法上網，VPN 連上後自動恢復')]);
	}
	if (st.dns_redirect) rows.push(['強制區網 DNS', '啟用中']);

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

		// One server dropdown per line, all stored in server_id; only the one
		// matching the selected line is shown, so the list follows the line.
		var serverOption = function(name, lineId, entries) {
			var so = s.taboption('basic', form.ListValue, name, '伺服器');
			so.ucioption = 'server_id';
			so.depends('line_id', lineId);
			so.value('0', '自動');
			entries.forEach(function(e) { so.value(e[0], e[1]); });
			// a server from another line falls back to "auto"
			so.cfgvalue = function(section_id) {
				var v = String(uci.get('kmvpn', section_id, 'server_id') || '0');
				return entries.some(function(e) { return e[0] == v; }) ? v : '0';
			};
			// the hidden dropdowns must not delete the shared option
			so.remove = function() {};
			// compare with what is stored, not with cfgvalue(): after switching
			// lines "auto" is shown but the old server is still stored
			so.parse = function(section_id) {
				if (!this.isActive(section_id))
					return Promise.resolve();
				var v = this.formvalue(section_id);
				if (v != null && v != String(uci.get('kmvpn', section_id, 'server_id') || '0'))
					uci.set('kmvpn', section_id, 'server_id', v);
				return Promise.resolve();
			};
		};
		var serverName = function(srv, i) { return srv.ServerName || srv.ServerNameEN || ('線路 ' + (i + 1)); };
		var all = [];
		lines.forEach(function(l) {
			var entries = [];
			(l.Servers || []).forEach(function(srv, i) {
				if (!srv.LineServerId)
					return;
				entries.push([ String(srv.LineServerId), serverName(srv, i) ]);
				all.push([ String(srv.LineServerId), '%s - %s'.format(l.LineName || l.LineId, serverName(srv, i)) ]);
			});
			serverOption('_server_' + l.LineId, String(l.LineId), entries);
		});
		serverOption('_server_auto', '0', all);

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

		o = s.taboption('basic', form.Flag, 'ntp_direct', 'NTP 校時不走 VPN',
			'路由器本身與區網裝置的校時（NTP，UDP 123 埠）直接走原本的網路。路由器通常沒有電池時鐘，時間不對會讓 VPN 登入失敗，建議保持開啟。');
		o.default = '1';
		o.rmempty = false;

		o = s.taboption('basic', form.Flag, 'kill_switch', 'Kill switch（斷線時擋住流量）',
			'VPN 斷線、重新連線，或帳號出錯時，區網裝置該走 VPN 的流量會被擋下，不會偷偷改走原本的網路（全域模式：所有對外流量；智能模式：只有大陸網站）。DNS 也不會在斷線時改回電信業者的 DNS。路由器自己的連線（登入 VPN、校時）不受影響。取消上方「啟用」就會解除。');
		o.default = '1';
		o.rmempty = false;

		o = s.taboption('basic', form.Flag, 'dns_redirect', '強制區網 DNS',
			'有些手機、電視盒會自己指定 DNS（例如 8.8.8.8），就不會照 VPN 的 DNS 分流。開啟後，區網裝置送往外部的 DNS 查詢（53 埠）一律改由路由器回答。加密 DNS（DoH、DoT）無法攔截。');
		o.default = '0';
		o.rmempty = false;

		o = s.taboption('advanced', form.Flag, 'block_on_crash', '程式當掉時繼續擋住',
			'kmvpn 意外結束（當掉）後，系統約 5 秒會自動重新啟動它。打勾：這段期間 kill switch 繼續擋住流量。取消：比照手機 App，這段期間暫時不擋，流量改走一般網路。只在 Kill switch 開啟時有作用。');
		o.default = '1';
		o.rmempty = false;
		o.depends('kill_switch', '1');

		o = s.taboption('advanced', form.Value, 'foreign_dns', '境外 DNS', 'DNS 分流時，非大陸網域改問這台 DNS（經由原本的網路）。開啟 kill switch 時，VPN 斷線期間所有 DNS 查詢都改問這台，不會用電信業者的 DNS。');
		o.datatype = 'ip4addr';
		o.placeholder = '8.8.8.8';

		o = s.taboption('advanced', form.ListValue, 'protocol', '傳輸協定');
		o.value('auto', '自動（依伺服器設定）');
		o.value('udp', 'UDP');
		o.value('tcp', 'TCP');

		o = s.taboption('advanced', form.ListValue, 'client_type', '用戶端類型', '登入時告訴伺服器的裝置類型，會計入同時連線裝置數。');
		o.value('7', 'OpenWrt（建議）');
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
