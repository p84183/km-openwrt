# 測試 kmvpn

| 階段 | 需要 | 驗證什麼 |
|---|---|---|
| A. 虛擬機 + 模擬伺服器 | Mac | 安裝、設定、LuCI、連線流程 |
| B. 虛擬機 + 真實帳號 | KM 帳號（佔 1 個裝置名額） | 連得上正式伺服器 |
| C. 實體路由器 | 裝了 OpenWrt 的路由器 | 區網裝置透過路由器走 VPN |
| D. 穩定度 | A 或 C，每天 8–10 小時 | 記憶體不持續增加、斷線能自己連回 |

指令都在 Mac 終端機執行。

## 準備

```bash
brew install qemu go gh
git clone https://github.com/p84183/km-openwrt.git ~/git/km-openwrt
cd ~/git/km-openwrt
gh release download --clobber -D dist -p '*aarch64*' -p 'luci-app-kmvpn*' -p 'km-openwrt.pem'
```

## A. 虛擬機 + 模擬伺服器

`scripts/vm.sh` 開 OpenWrt 虛擬機：`25` 是 25.12（apk），`24` 是 24.10（ipk）。

```bash
scripts/vm.sh start 25
scripts/vm.sh install 25 dist/kmvpn-*-aarch64.apk dist/luci-app-kmvpn-*.apk
#   24 版：scripts/vm.sh install 24 dist/kmvpn_*_aarch64.ipk dist/luci-app-kmvpn_*_all.ipk
cd ~/git/km-openwrt && go run ./tools/mockserver   # 另開視窗，測試期間保持開著
# kmvpn 只接受 https：讓虛擬機信任模擬伺服器的自簽憑證（第一次啟動時產生 mockserver.crt；重裝 ca-bundle 或換 -ip 後再做一次）
scripts/vm.sh ssh 25 'cat >> /etc/ssl/certs/ca-certificates.crt' < mockserver.crt
```

1. 瀏覽器開 <http://127.0.0.1:8081>（24 版 8080），帳號 `root`、密碼空白。
2. **Services → KM VPN**：啟用、帳號 `123`、密碼隨意，進階設定 → API 網址 `https://10.0.2.2:18081`。
3. Save & Apply，狀態應為「已連線」，線路選單有「測試線路」。

```bash
scripts/vm.sh ssh 25 'kmvpn status; ping -c 3 8.8.8.8'   # 模擬伺服器只回 ping，有回應 = 走了 VPN
```

開網頁會失敗是正常的。

其他可試：

- 傳輸協定改 **TCP**：狀態的伺服器後面顯示（TCP）。
- 模式改**智能**、線路選**深圳**：`ip route | wc -l` 變成 8000 多條（香港線路等同全域）。
- 關掉模擬伺服器：約 13 秒後「重新連線中」，再開會自己連回。

## B. 虛擬機 + 真實帳號

1. LuCI 填真實帳號密碼，進階設定 → API 網址清空。
2. Save & Apply，選線路再 Save & Apply。
3. 確認：

```bash
scripts/vm.sh ssh 25 'kmvpn status'
scripts/vm.sh ssh 25 'wget -qO- https://api.ipify.org; echo'   # 全域模式應為 VPN 伺服器 IP
```

取消「啟用」後同一指令應顯示原本的 IP。

## C. 實體路由器

1. **刷機**：[Firmware Selector](https://firmware-selector.openwrt.org/) 找型號（GL.iNet 出廠就有 OpenWrt）。LuCI 在 <http://192.168.1.1>（GL.iNet 是 192.168.8.1 的進階設定）。
2. **確認架構**：`grep -E 'RELEASE|ARCH' /etc/openwrt_release`，`DISTRIB_ARCH` 對照 README 表格；25.12 以後用 `.apk`。
3. **安裝**：

   ```bash
   scp -O dist/km-openwrt.pem dist/kmvpn-*-aarch64.apk dist/luci-app-kmvpn-*.apk root@192.168.1.1:/tmp/
   ssh root@192.168.1.1 'cp /tmp/km-openwrt.pem /etc/apk/keys/'     # 只有第一次
   ssh root@192.168.1.1 'apk update && apk add /tmp/kmvpn-*.apk /tmp/luci-app-kmvpn-*.apk'
   # ipk：ssh root@192.168.1.1 'opkg update && opkg install /tmp/*.ipk'
   ```

   不用 SSH：System → Software 先按「Update lists」，安裝官方 `luci-app-filemanager`，用 System → File Manager 把 `km-openwrt.pem` 傳到 `/etc/apk/keys/`，再到 System → Software「Upload Package」依序上傳 `kmvpn-*.apk`、`luci-app-kmvpn-*.apk`。

4. **設定**：同 B。
5. **驗證**：連路由器 Wi-Fi 的手機開 <https://api.ipify.org>，應為 VPN 伺服器 IP（智能模式只有大陸網站走 VPN）。

### NTP 不走 VPN

```bash
ip rule | grep 7123                   # fwmark 0x10000000 lookup 7123（需要 ip-full）
nft list table ip kmvpn_ntp           # prerouting / output / postrouting
logread -e kmvpn | grep 'ntp bypass'
ntpd -n -q -N -p pool.ntp.org         # 看到 setting time 即成功
```

沒有 ip-full 時看 `nft` 與 `logread` 兩項即可。取消「NTP 校時不走 VPN」後以上都會消失。

### Kill switch

VPN 斷線、重連期間，區網本來該走 VPN 的流量會被擋（全域：全部；智能：只擋大陸 IP）。路由器自己的連線、私有位址、NTP 不擋。DNS 一直指向 kmvpn，斷線時改問境外 DNS。LuCI 狀態的 Kill switch 顯示「待命」或「封鎖中」。CI 用 `scripts/test-guard-netns.sh` 在網路命名空間跑過規則。

#### 虛擬機（模擬伺服器）

虛擬機沒有區網裝置，先用網路命名空間做一台假電腦 `pc`。貼進 `scripts/vm.sh ssh 25`（24 版第一行改 `opkg update && opkg install ip-full kmod-veth`）：

```sh
apk update && apk add ip-full kmod-veth
ip netns add pc
ip link add veth-pc type veth peer name eth0 netns pc
ip addr add 192.168.77.1/24 dev veth-pc && ip link set veth-pc up
ip netns exec pc sh -c 'ip link set lo up; ip addr add 192.168.77.2/24 dev eth0; ip link set eth0 up; ip route add default via 192.168.77.1'
uci add_list firewall.@zone[0].device='veth-pc' && uci commit firewall && /etc/init.d/firewall reload
nft add table ip pctest
nft add chain ip pctest post '{ type nat hook postrouting priority srcnat; }'
nft add rule ip pctest post ip saddr 192.168.77.0/24 oifname br-lan masquerade
/etc/init.d/kmvpn restart
```

全域模式、已連線時：

```sh
kmvpn status | grep kill_switch            # true
nft list table ip kmvpn_guard              # 有 "kill switch" reject 規則
ip netns exec pc ping -c 3 8.8.8.8         # 通
```

關掉模擬伺服器，約 15 秒後：

```sh
ip netns exec pc ping -c 3 8.8.8.8         # 失敗（Packet filtered）
ping -c 3 8.8.8.8                          # 路由器自己仍通
cat /tmp/dnsmasq.d/kmvpn.conf              # 仍是 server=127.0.0.1#53535
```

重開模擬伺服器，連回後 `ip netns exec pc ping -c 3 8.8.8.8` 又會通。

再試：

- 帳號改 `999`（模擬「免費模式已到期」）：狀態「已停止（錯誤）」、Kill switch「已暫停」，`kmvpn_guard` 沒有 "kill switch" 規則，`pc` 能通。改回 `123` 恢復「待命」。
- 智能模式、關掉模擬伺服器：`ping 1.0.1.1`（大陸）失敗，`ping 8.8.8.8` 通。
- 取消 Kill switch、關掉模擬伺服器：`pc` 能通，`kmvpn_guard` 表不存在。

拆掉假電腦（或 `scripts/vm.sh reset 25`）：

```sh
ip netns del pc; ip link del veth-pc 2>/dev/null; nft delete table ip pctest
uci del_list firewall.@zone[0].device='veth-pc' && uci commit firewall && /etc/init.d/firewall reload
```

#### 實體路由器（真實帳號）

```sh
logread -e kmvpn | grep 'login ok' | tail -1     # 取得伺服器 IP，例如 1.2.3.4
nft add table ip kmtest
nft add chain ip kmtest out '{ type filter hook output priority 0; }'
nft add rule ip kmtest out ip daddr 1.2.3.4 drop  # 多台伺服器的線路要都擋
```

約 15 秒後 Kill switch「封鎖中」：全域模式手機上不了網；智能模式百度打不開、Google 正常。`nft delete table ip kmtest` 後自動連回。

#### 強制區網 DNS（預設關）

LuCI 進階設定勾選「強制區網 DNS」，Save & Apply 後（沿用假電腦 `pc`）：

```sh
ip netns exec pc nslookup baidu.com 8.8.8.8         # 實際由路由器回答
nft list table ip kmvpn_guard | grep 'dns redirect' # counter 增加
```

DoH/DoT（Chrome 安全 DNS、Android 私人 DNS）攔不到。

#### 排查

```sh
kmvpn rules                       # 印出會套用的規則
nft list table ip kmvpn_guard     # 實際生效的規則
kmvpn cleanup                     # 手動清除規則與 DNS 設定
```

### 擋住 IPv6

```sh
ip -6 route | grep default               # 沒輸出 = 沒有 IPv6，測不出效果
nft list table ip6 kmvpn_guard6          # 有 "ipv6 block" 規則
nslookup -type=AAAA baidu.com 127.0.0.1  # 沒有 IPv6 地址
```

區網裝置開 https://test-ipv6.com 應顯示沒有 IPv6。取消「擋住 IPv6」後又有。

### 大陸 IP 清單線上更新

```bash
kmvpn cnip status                       # file=/etc/kmvpn/cn_ip.txt、downloaded=true
kmvpn cnip update                       # 沒變會顯示「清單沒有變更」
head -1 /etc/kmvpn/cn_ip.txt            # "# apnic 2026xxxx, 8xxx networks"
logread -e kmvpn | grep 'mainland list'
```

全域模式 + DNS「分流」下 `kmvpn cnip update` 也要成功（下載綁 WAN）。

### LuCI 線路選單與語言

- 剛裝好未填帳號：線路選單已有內建線路與國旗，幾秒後換成最新清單；`/etc/kmvpn/lines.json` 存在，重開機還在，重新整理不會一直改寫。
- 深圳線路連上後只改「模式」：`pidof kmvpn` 與連線時間不變，狀態表的「模式」換成新的；`ip route | grep -c kmvpn0` 智能 8000 多、全域個位數。
- 展開選單顯示訊號格，收起不顯示；`kmvpn lines -ping` 看毫秒數（-1 = 逾時）。
- System → System → Language 切 English，頁面與線路名稱變英文。

### 換線與指定線路（模擬伺服器）

模擬伺服器開第二台並定時要求換線：

```bash
go run ./tools/mockserver -servers 2 -change-after 20s
```

同一條「測試線路」有 71「測試伺服器」（udp 18443／tcp 18444）和 73「測試伺服器 2」（udp 18453／tcp 18454）。每次登入 20 秒後伺服器送 `SHOULD_CHANGE_SERVER`，之後 CheckAvailable 把另一台排第一。CheckAvailable 一律回兩台，不管 `LineServerId`，指定線路要靠 kmvpn 自己過濾。

| 設定（`uci set kmvpn.main.server_id=…`） | 預期（同 App，DECISIONS D4、D4f） |
|---|---|
| `0`（國家線路） | log 每 20 秒 `server asked to change server`，1 秒內連上另一台；模擬伺服器 log 的 CheckAvailable `Identity=1` 不變；`nft list table ip kmvpn_guard` 全程都在 |
| `73`（指定線路） | CheckAvailable 帶 `LineServerId=73`；換線後仍只連 73，不換到 71 |
| `99`（不在清單） | 狀態 `error`「當前線路繁忙，請嘗試其它線路」，`kill_switch_paused: true`，10 分鐘後重試 |

虛擬機以外（例如 Docker 跑的 OpenWrt）伺服器位址不是 10.0.2.2 時加 `-ip <主機位址>`，UDP 回覆的來源位址要和 kmvpn 連的位址相同。

## D. 穩定度測試

每天 8–10 小時、連續 3–5 天；看一天內記憶體是否持續上升，並每 5 分鐘故意斷線一次。數據存在 Mac 的 `~/git/km-openwrt-soak/`。需要 `kmvpn status` 有 `server_ip`、`goroutines`、`heap_kb` 欄位的版本（`scripts/vm.sh ssh 25 'kmvpn status'` 確認）；沒有 `server_ip` 時故意斷線會全部略過（記為 skipped），不是恢復成功。

```bash
# 視窗 1（三個視窗都先 cd ~/git/km-openwrt）
scripts/vm.sh start 25 && go run ./tools/mockserver
# 視窗 2：每 60 秒記錄
caffeinate -i scripts/soak.sh collect vm25
# 視窗 3：每 5 分鐘斷線 30 秒
caffeinate -i scripts/soak.sh disconnect vm25
```

- 收工：視窗 2、3 按 `Ctrl+C`，`scripts/vm.sh stop 25`。每天的數據存成當天日期的新檔。
- 實體路由器把 `vm25` 換成 `root@192.168.1.1`（非 22 埠寫 `root@192.168.1.1:2222`），並先在 LuCI **System → Administration → SSH-Keys** 貼上 `~/.ssh/id_ed25519.pub`（沒有就先 `ssh-keygen -t ed25519`）。
- 間隔：`INTERVAL=30`；斷線頻率與長度：`EVERY=600 BLOCK=60`。
- 建議第 1 天只開視窗 2 當基準。
- 斷線方式：路由器上丟掉送往 VPN 伺服器 IP 的所有封包（只擋一個埠 kmvpn 會立刻換 UDP/TCP），由路由器自己倒數解除；ssh、LuCI 不受影響。手動解除：`scripts/soak.sh unblock vm25`。kmvpn 不在「已連線」時該輪略過。

### 看結果

```bash
python3 scripts/soak-report.py ~/git/km-openwrt-soak/vm25          # 加 --plot 產生圖（先 python3 -m pip install --user matplotlib）
```

| 項目 | 有問題的樣子 |
|---|---|
| 記憶體 RSS | 持續上升（每小時 >100 KB 且最後一小時比第一小時多 >500 KB） |
| Go heap | 跟 RSS 一起變大 |
| goroutine | 每次斷線增加、不回落（多 20 個以上） |
| 開啟的檔案 | 持續增加（多 10 個以上） |
| kmvpn 重新啟動 | 不是 0 |
| 斷線恢復 | 有「失敗」（5 分鐘內沒連回） |

開頭幾十分鐘記憶體上升後持平是正常的。有警告時把整個資料夾傳給我。

CSV 欄位：`<日期>.csv` 每分鐘一列（`time`、`pid`、`rss_kb`、`cpu_sec`、`fds`、`threads`、`goroutines`、`heap_kb`、`state`、`reconnects`、`rx_bytes`、`tx_bytes`、`mem_avail_kb`、`load1`、`uptime_sec`）；`<日期>-events.csv` 每次斷線一列（`time`、`server_ip`、`server_port`、`protocol`、`block_sec`、`recover_sec`、`result`）。

## 回報問題

```bash
ssh root@192.168.1.1 'kmvpn version; kmvpn status; logread -e kmvpn | tail -50'   # 虛擬機用 scripts/vm.sh ssh 25 '...'
```

記錄不含密碼與 token。

## 收尾

```bash
scripts/vm.sh stop 25        # 關機，保留設定
scripts/vm.sh reset 25       # 丟掉，下次全新
```

虛擬機檔案在 `~/git/km-openwrt-vm`（約 1GB）。

## 常見問題

- **一直「重新連線中」**：看 `logread -e kmvpn`。`connection refused` = 模擬伺服器沒開；`登入逾時` = 伺服器沒回應。
- **「已停止（錯誤）」**：帳號問題，訊息欄有原因；修正後 Save & Apply。
- **提示伺服器可能不支援用戶端類型 7**：進階設定把用戶端類型改回 Android。
- **`UNTRUSTED signature`**：`/etc/apk/keys/` 沒有公鑰，或公鑰與套件不是同一個 Release。
- **`scripts/vm.sh start` 卡住**：`scripts/vm.sh reset 25` 後重來。
