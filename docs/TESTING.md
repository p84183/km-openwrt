# 自己測試 kmvpn

分三個階段，由簡單到真實，最後再做穩定度測試：

| 階段 | 需要 | 驗證什麼 |
|---|---|---|
| A. 虛擬機 + 模擬伺服器 | 只要這台 Mac | 安裝、設定、LuCI、連線流程 |
| B. 虛擬機 + 真實帳號 | 一組 KM 帳號（會佔用 1 個裝置名額） | 跟正式伺服器真的連得上、真的能上網 |
| C. 實體路由器 | 一台裝了 OpenWrt 的路由器 | 家裡的手機、電腦透過路由器走 VPN |
| D. 穩定度測試 | A 或 C 的環境，每天 8–10 小時 | 跑久了記憶體不會一直增加、斷線上百次都能自己連回來 |

以下指令都在 Mac 的「終端機」執行，`#` 開頭的是說明，不用打。

## 準備（只做一次）

```bash
brew install qemu go gh
git clone https://github.com/p84183/km-openwrt.git ~/git/km-openwrt   # 已經有就略過
cd ~/git/km-openwrt
# 下載已建好的套件（ARM64 版 + LuCI 頁面）到 dist/
gh release download --clobber -D dist -p '*aarch64*' -p 'luci-app-kmvpn*' -p 'km-openwrt.pem'
```

`km-openwrt.pem` 是 `.apk` 套件的簽章公鑰，OpenWrt 25.12 要靠它確認套件是我們發佈的（見 C 的第 3 步）。

## A. 虛擬機 + 模擬伺服器

`scripts/vm.sh` 會在 Mac 上開一台 OpenWrt 虛擬機。`25` 是 OpenWrt 25.12（用 `.apk`），`24` 是 24.10（用 `.ipk`），建議兩個都測。

```bash
cd ~/git/km-openwrt

# 1. 開機（第一次會下載約 15MB 的 OpenWrt，約 1 分鐘）
scripts/vm.sh start 25

# 2. 安裝套件（dist/ 裡有 km-openwrt.pem 時會先把它裝進虛擬機，等於一併測簽章）
scripts/vm.sh install 25 dist/kmvpn-*-aarch64.apk dist/luci-app-kmvpn-*.apk
#    24 版用：scripts/vm.sh install 24 dist/kmvpn_*_aarch64.ipk dist/luci-app-kmvpn_*_all.ipk

# 3. 另開一個終端機視窗，啟動模擬伺服器（測試期間保持開著）
cd ~/git/km-openwrt && go run ./tools/mockserver
```

4. 用瀏覽器打開 <http://127.0.0.1:8081>（24 版是 8080），帳號 `root`、密碼留空，按 Log in。
5. 上方選單 **Services → KM VPN**，填：
   - 啟用：打勾
   - 帳號：`123`（任何數字都可以）
   - 密碼：`test`（隨便填）
   - 進階設定 → API 網址：`http://10.0.2.2:18080`（模擬伺服器）
6. 按右下 **Save & Apply**，幾秒後重新整理頁面，上方「連線狀態」應該是綠色的「已連線」。
7. 按「載入線路」，線路下拉選單會出現「測試線路」。

確認封包有走 VPN：

```bash
scripts/vm.sh ssh 25 'kmvpn status; ping -c 3 8.8.8.8'
```

模擬伺服器只會回應 ping，所以 ping 有回應就代表封包經過了 VPN；開網頁會失敗是正常的。模擬伺服器的視窗也會印出 `udp login` 和 `pings answered`。

可以再試試：

- 進階設定把傳輸協定改成 **TCP**，Save & Apply 後狀態的伺服器後面會顯示（TCP）。
- 模式改成 **智能**、線路選**深圳**（中國線路才會分流；香港等同全域），Save & Apply 後 `scripts/vm.sh ssh 25 'ip route | wc -l'` 會變成 8000 多條。
- 在模擬伺服器的視窗按 `Ctrl+C` 關掉它：約 13 秒後狀態變成「重新連線中」，重新執行 `go run ./tools/mockserver` 後會自己連回來。

## B. 虛擬機 + 真實帳號

虛擬機本身就能上網，所以不用路由器也能測正式伺服器。

1. 在 LuCI 的 KM VPN 頁面：
   - 帳號、密碼：填 App「我的」頁面上的帳號，以及在 App 設定的登入密碼
   - 進階設定 → API 網址：改回 `https://kmvpn.net`（或清空，效果相同）
2. Save & Apply，按「載入線路」選一條線路，再 Save & Apply。
3. 確認：

```bash
scripts/vm.sh ssh 25 'kmvpn status'
# 全域模式下，路由器對外的 IP 應該變成 VPN 伺服器的 IP
scripts/vm.sh ssh 25 'wget -qO- https://api.ipify.org; echo'
```

在 LuCI 把「啟用」取消再 Save & Apply，同一個指令應該顯示你家原本的 IP。

注意：路由器會以 Android 裝置（ClientType=2）的身分登入（可在進階設定改），會佔用帳號 1 個裝置名額。

## C. 實體路由器

1. **準備路由器**：到 [OpenWrt Firmware Selector](https://firmware-selector.openwrt.org/) 搜尋型號，照該型號 wiki 的說明刷機（GL.iNet 出廠就有 OpenWrt，可以跳過）。電腦用網路線接 LAN 埠，打開 <http://192.168.1.1>（GL.iNet 是 192.168.8.1，進階設定裡才是 LuCI）。
2. **確認 CPU 架構與套件格式**：LuCI 首頁 Status → Overview 的「Architecture」，或 SSH 進去執行：

   ```bash
   cat /etc/openwrt_release | grep -E 'RELEASE|ARCH'
   ```

   `DISTRIB_ARCH` 決定要用哪個檔案（對照 README 的表格，例如 `aarch64_cortex-a53` → `aarch64`，`mipsel_24kc` → `mipsel`）；版本 25.12 以後用 `.apk`，24.10 以前用 `.ipk`。
3. **安裝**（電腦上，把 IP 換成你的路由器）：

   ```bash
   scp -O dist/km-openwrt.pem dist/kmvpn-*-aarch64.apk dist/luci-app-kmvpn-*.apk root@192.168.1.1:/tmp/
   # 第一次：信任我們的簽章公鑰（之後就不用了）
   ssh root@192.168.1.1 'cp /tmp/km-openwrt.pem /etc/apk/keys/'
   ssh root@192.168.1.1 'apk update && apk add /tmp/kmvpn-*.apk /tmp/luci-app-kmvpn-*.apk'
   # .ipk 版：ssh root@192.168.1.1 'opkg update && opkg install /tmp/*.ipk'
   ```

   為什麼要公鑰：OpenWrt 25.12 的 apk 只安裝「用 `/etc/apk/keys/` 裡的金鑰簽過」的套件，預設只有 OpenWrt 官方的金鑰。不先放我們的公鑰，就會出現 `ERROR: ...: UNTRUSTED signature`（從 LuCI 的 System → Software 上傳也一樣）。公鑰放好以後，用 LuCI 上傳 `.apk` 安裝也可以。另一種做法是第一次直接 `apk add --allow-untrusted`：kmvpn 套件裡已經附了這把公鑰，裝完路由器就會信任它，之後的升級一樣可以用 LuCI 上傳。

   **完全不用 SSH 的做法**（只用 LuCI）：System → Software 先按「Update lists」，搜尋並安裝官方的 `luci-app-filemanager`（官方套件有簽章，可以直接裝），重新整理後到 System → File Manager，把 `km-openwrt.pem` 上傳到 `/etc/apk/keys/`。之後回到 System → Software 的「Upload Package」上傳 `kmvpn-*.apk`，再上傳 `luci-app-kmvpn-*.apk`。

   比較舊、沒簽章的 build 只能用 `apk add --allow-untrusted ...` 安裝。這個參數會略過簽章檢查，apk 就無法發現檔案被調包，只適合自己下載、自己傳進路由器的測試情境。

4. **設定**：同 B 的步驟 1–2。
5. **驗證**：用連在這台路由器 Wi-Fi 的手機打開 <https://api.ipify.org>，應該看到 VPN 伺服器的 IP；智能模式下則是只有大陸網站走 VPN。也試試看 App 平常會用到的影音網站。

### 確認 NTP 校時不走 VPN（預設開啟）

LuCI 的 **Services → KM VPN → 進階設定**有「NTP 校時不走 VPN」，預設打勾。打勾時，路由器自己和區網裝置的校時封包（UDP 123 埠）會直接走原本的網路，不經過 VPN。VPN 連線中可以這樣確認（SSH 進路由器）：

```bash
ip rule | grep 7123                 # 有一行 "fwmark 0x10000000/0x10000000 lookup 7123"
nft list table ip kmvpn_ntp         # 有 prerouting / output / postrouting 三段規則
logread -e kmvpn | grep 'ntp bypass' # 有 "ntp bypass: udp/123 -> ... dev <WAN>"
ntpd -n -q -N -p pool.ntp.org       # 立刻校時一次，看到 "ntpd: setting time" 之類的訊息就是成功
```

`ip rule` 指令是 OpenWrt 的 `ip-full` 套件才有；沒有也沒關係，看 `nft` 與 `logread` 兩項即可。取消打勾按 Save & Apply 後，上面三項都會消失，校時封包改走 VPN。停止 VPN 時也會全部清掉。

### 確認 kill switch（斷線時擋住流量，預設開啟）

**Kill switch 是什麼**：VPN 斷線、重新連線，或帳號出錯（到期、裝置數滿）的期間，區網裝置「本來該走 VPN 的流量」會被路由器擋下，而不是偷偷改走原本的網路（電信業者的線路）。

- 全域模式：區網裝置的對外流量全部擋住（看起來就是「暫時沒網路」），VPN 一連上自動恢復。
- 智能模式：只擋大陸 IP，其他網站本來就直連，不受影響。
- 不擋的：路由器自己的連線（登入 VPN、校時）、區網內部與私有位址（例如光世代數據機 192.168.1.254）、NTP 校時（「NTP 校時不走 VPN」打勾時）。
- 斷線期間 DNS 不會改回電信業者的 DNS：路由器的 DNS 一直指向 kmvpn，VPN 沒連上時改問「境外 DNS」（預設 8.8.8.8）。
- 什麼時候解除：在 LuCI 取消「啟用」並 Save & Apply（VPN 停止），或取消「Kill switch」選項。

LuCI 上方的「連線狀態」會多一行 **Kill switch**：連線中顯示「待命」，沒連上時顯示橘色的「封鎖中」。

雲端已用 Linux 網路命名空間（network namespace，可以想成在一台電腦裡隔出好幾台虛擬的電腦和網路線）把規則實際跑過一次，結果全部符合預期（`sudo scripts/test-guard-netns.sh <kmvpn>`，CI 每次都會跑）。下面是在虛擬機與實體路由器上的確認方式。

#### 在虛擬機測（搭配模擬伺服器）

虛擬機只有一張網卡，沒有「區網裝置」，所以先在虛擬機裡用網路命名空間做一台假的電腦 `pc`（IP 192.168.77.2），讓它經過路由器上網。以下整段貼進 `scripts/vm.sh ssh 25`（24 版把第一行換成 `opkg update && opkg install ip-full kmod-veth`）：

```sh
apk update && apk add ip-full kmod-veth
ip netns add pc
ip link add veth-pc type veth peer name eth0 netns pc
ip addr add 192.168.77.1/24 dev veth-pc && ip link set veth-pc up
ip netns exec pc sh -c 'ip link set lo up; ip addr add 192.168.77.2/24 dev eth0; ip link set eth0 up; ip route add default via 192.168.77.1'
# 把 veth-pc 加進防火牆的 lan 區域（等於把這台假電腦接在 LAN 埠上）
uci add_list firewall.@zone[0].device='veth-pc' && uci commit firewall && /etc/init.d/firewall reload
# 虛擬機的「區網」其實也是它的上網線，假電腦出去要另外做 NAT
nft add table ip pctest
nft add chain ip pctest post '{ type nat hook postrouting priority srcnat; }'
nft add rule ip pctest post ip saddr 192.168.77.0/24 oifname br-lan masquerade
/etc/init.d/kmvpn restart
```

接著（模式選全域，模擬伺服器開著，狀態是「已連線」）：

```sh
kmvpn status | grep kill_switch            # "kill_switch": true
nft list table ip kmvpn_guard              # 看得到 chain forward 與 "kill switch" 兩條 reject
ip netns exec pc ping -c 3 8.8.8.8         # 有回應：假電腦經過 VPN（模擬伺服器只回 ping）
```

在 Mac 上模擬伺服器的視窗按 `Ctrl+C` 關掉它，等約 15 秒（狀態變「重新連線中」），再：

```sh
ip netns exec pc ping -c 3 8.8.8.8         # 失敗，訊息是 "Packet filtered" 或 "Destination Net Prohibited" → 被 kill switch 擋下
ping -c 3 8.8.8.8                          # 路由器自己仍然通（不擋路由器自己的連線）
nft list table ip kmvpn_guard | grep counter   # reject 規則的 packets 數字變大
cat /tmp/dnsmasq.d/kmvpn.conf              # 仍然是 server=127.0.0.1#53535：DNS 沒有改回電信業者的
```

重新執行 `go run ./tools/mockserver`，連回來後 `ip netns exec pc ping -c 3 8.8.8.8` 又會通。

再試三種情況：

- **帳號錯誤會解除封鎖（比照 App）**：模擬伺服器把帳號 `999` 當成「免費模式已到期」。帳號改成 `999`，Save & Apply。幾秒後狀態變「已停止（錯誤）」、訊息是「帳號無法使用：免費模式已到期」，Kill switch 顯示「已暫停」；這時 `nft list table ip kmvpn_guard` 裡沒有 "kill switch" 規則，`ip netns exec pc ping -c 3 8.8.8.8` 會通（改走一般網路）。帳號改回 `123` 再 Save & Apply，連上後 Kill switch 又變「待命」。

- 模式改**智能**、Save & Apply，關掉模擬伺服器：`ip netns exec pc ping -c 3 1.0.1.1`（大陸 IP）失敗，`ip netns exec pc ping -c 3 8.8.8.8`（國外 IP）可以通。
- 取消 **Kill switch**、Save & Apply，關掉模擬伺服器：`ip netns exec pc ping -c 3 8.8.8.8` 會通（改走原本網路，這就是以前的行為），`nft list table ip kmvpn_guard` 顯示找不到表格。

測完把假電腦拆掉（或直接 `scripts/vm.sh reset 25`）：

```sh
ip netns del pc; ip link del veth-pc 2>/dev/null; nft delete table ip pctest
uci del_list firewall.@zone[0].device='veth-pc' && uci commit firewall && /etc/init.d/firewall reload
```

#### 在實體路由器測（真實帳號）

用一支連路由器 Wi-Fi 的手機，加上 SSH。先讓 VPN 連上，記下伺服器 IP：

```sh
logread -e kmvpn | grep 'login ok' | tail -1     # 例如 [udp 1.2.3.4:5000] login ok ...
```

用防火牆暫時擋掉這台伺服器，製造斷線（把 1.2.3.4 換成上面看到的 IP；有多台伺服器的線路會改連別台，可以都擋）：

```sh
nft add table ip kmtest
nft add chain ip kmtest out '{ type filter hook output priority 0; }'
nft add rule ip kmtest out ip daddr 1.2.3.4 drop
```

約 15 秒後 LuCI 狀態變「重新連線中」、Kill switch 顯示「封鎖中」。這時：

- 全域模式：手機開任何網站都打不開。
- 智能模式：手機開百度、bilibili 打不開；Google、YouTube 正常。

恢復：`nft delete table ip kmtest`，幾秒後自動連回，手機恢復正常。

#### 強制區網 DNS（預設關閉）

有些裝置會自己指定 DNS（例如手機手動設成 8.8.8.8、部分電視盒寫死在系統裡），它們的 DNS 查詢不經過路由器，就不會照 VPN／分流 DNS 走。在 LuCI 進階設定勾選「強制區網 DNS」後，區網裝置送往外部 DNS（53 埠）的查詢都會改由路由器回答。

虛擬機上確認（沿用上面的假電腦 `pc`）：

```sh
ip netns exec pc nslookup baidu.com 8.8.8.8         # 看起來是 8.8.8.8 回答，其實是路由器
nft list table ip kmvpn_guard | grep 'dns redirect' # counter 的 packets 數字變大
```

限制：加密 DNS（DoH、DoT，例如 Chrome 的「安全 DNS」、Android 的「私人 DNS」）攔不到，需要在裝置上關閉。區網內部的 DNS（例如自架的 Pi-hole 在 192.168.x.x）不受影響。

#### 有問題時

```sh
kmvpn rules                       # 印出 kmvpn 會套用的規則（不會真的套用）
nft list table ip kmvpn_guard     # 目前實際生效的規則
kmvpn cleanup                     # 手動清除 kmvpn 的防火牆規則與 DNS 設定（停止服務時會自動做）
```

IPv6 由另一個開關「擋住 IPv6」處理，見下一段。

#### 擋住 IPv6（全域模式，預設開啟）

VPN 只走 IPv4。網路業者有給 IPv6 時，區網裝置可能改走 IPv6 直接出去，繞過 VPN。全域模式下 kmvpn 會：路由器不回傳網站的 IPv6 地址，並擋住區網裝置往外的 IPv6。

先確認你家網路有沒有 IPv6（在路由器上）：

```sh
ip -6 route | grep default    # 沒有任何輸出 = 沒有 IPv6，這項對你家沒有影響，也測不出效果
```

有 IPv6 的話，在路由器上確認規則和 DNS：

```sh
nft list table ip6 kmvpn_guard6          # 有 "ipv6 block" 兩行規則
nslookup -type=AAAA baidu.com 127.0.0.1  # 沒有 IPv6 地址（只有 IPv4 的 A 也照常回答）
```

在區網的電腦或手機上，用瀏覽器開 https://test-ipv6.com ：應該顯示「沒有 IPv6」，而且 IPv4 位址是 VPN 伺服器的。改成智能模式或在 LuCI 取消「擋住 IPv6」後，再開一次應該又看得到 IPv6。

### 確認大陸 IP 清單線上更新（智能模式）

智能模式下，kmvpn 啟動約 2 分鐘後會去 APNIC 檢查一次，之後每天一次。SSH 進路由器：

```bash
kmvpn cnip status                       # file 是 /etc/kmvpn/cn_ip.txt、downloaded 是 true，date 是最近的日期
kmvpn cnip update                       # 立即檢查；沒變會顯示「清單沒有變更」
head -1 /etc/kmvpn/cn_ip.txt            # "# apnic 2026xxxx, 8xxx networks"
logread -e kmvpn | grep 'mainland list' # 啟動時用哪個檔案、更新了幾筆路由
```

全域模式也要能下載（APNIC 在澳洲，VPN 伺服器不放行）：把模式切到全域、DNS 設成「分流」再跑一次 `kmvpn cnip update`，應該一樣成功。LuCI 的進階設定在智能模式下會顯示「目前清單」與「立即更新大陸 IP 清單」按鈕。

### 確認 LuCI 線路選單與語言

- 剛裝好、還沒填帳號時打開 **Services → KM VPN**：「線路」選單應該已經有內建的線路（建置時 API 回傳的清單，2026-12-15 是深圳、香港 2 條），每條前面有國旗。
- 幾秒後選單會自動換成伺服器的最新清單（不用重新整理）；SSH 進去 `ls -l /etc/kmvpn/lines.json` 應該有這個檔，重開機後還在。
- 重新整理頁面幾次，`/etc/kmvpn/lines.json` 的修改時間不應該一直變（內容沒變就不寫入）。
- 用深圳線路連上後只改「模式」、Save & Apply：狀態表的「連線時間」和 `pidof kmvpn` 都不變，「模式」換成新的；`ip route | grep -c kmvpn0` 在智能是 8000 多、全域是個位數。
- 展開「線路」選單：每條線路右邊先跑動畫，接著顯示訊號格，滑鼠停在上面會顯示毫秒數；收起後不顯示。SSH 可以用 `kmvpn lines -ping` 看數字（-1 = 逾時）。
- **System → System → Language** 切成 English 再回來看：頁面文字與線路名稱都變英文；切回「正體中文」變回中文。

## D. 穩定度測試（長時間跑、反覆斷線）

目的：確認 kmvpn 跑久了不會越吃越多記憶體（俗稱「記憶體洩漏」），斷線很多次以後也都能自己連回來。

路由器每天都要關機也沒關係：每天跑 8–10 小時、連續 3–5 天就夠了。我們看的是「一天之內記憶體有沒有一直往上爬」，不需要連續開兩天。斷線也不用等它自然發生，腳本會每 5 分鐘故意弄斷一次，一天就能累積上百次。

所有數據都由 Mac 透過 ssh 讀取、存在 Mac 上（`~/git/km-openwrt-soak/`），不會寫進路由器。

### 需要的版本

`kmvpn status` 要有 `server_ip`、`goroutines`、`heap_kb` 這幾個欄位（加入穩定度測試之後的版本才有）。舊版也能收集記憶體、CPU 和重連次數，但「故意斷線」會因為不知道伺服器 IP 而全部略過。

```bash
scripts/vm.sh ssh 25 'kmvpn status'   # 確認有 "server_ip"
```

### 每天的步驟（以虛擬機 + 模擬伺服器為例）

早上開三個終端機視窗：

```bash
# 視窗 1：開虛擬機、開模擬伺服器（照 A 的步驟，LuCI 裡已經設定好就不用再設）
cd ~/git/km-openwrt
scripts/vm.sh start 25
go run ./tools/mockserver

# 視窗 2：每 60 秒記錄一次
cd ~/git/km-openwrt
caffeinate -i scripts/soak.sh collect vm25

# 視窗 3：每 5 分鐘故意斷線 30 秒
cd ~/git/km-openwrt
caffeinate -i scripts/soak.sh disconnect vm25
```

`caffeinate -i` 是 macOS 內建的指令，讓 Mac 在腳本執行期間不要進入睡眠（螢幕可以關）。睡著了腳本就會停住，數據會出現空白。

晚上要關機前：在視窗 2、3 按 `Ctrl+C`，再執行 `scripts/vm.sh stop 25`。隔天重複同樣的步驟就好，數據會自動存到當天日期的新檔案，不會蓋掉前一天的。

- 實體路由器把 `vm25` 換成 `root@192.168.1.1`（ssh 埠不是 22 的話寫成 `root@192.168.1.1:2222`）。腳本不會問密碼，所以要先設定 ssh 金鑰登入：把 Mac 上 `~/.ssh/id_ed25519.pub` 的內容貼到 LuCI 的 **System → Administration → SSH-Keys**（沒有這個檔案就先執行 `ssh-keygen -t ed25519`，一路按 Enter）。
- 想改間隔：`INTERVAL=30 scripts/soak.sh collect vm25`；斷線頻率與長度：`EVERY=600 BLOCK=60 scripts/soak.sh disconnect vm25`。
- 建議第 1 天只跑視窗 2（不故意斷線），當作「平常狀態」的基準；第 2 天起三個視窗都開。

### 故意斷線是怎麼做的

腳本在路由器上加一條防火牆規則，把路由器「送往 VPN 伺服器那個 IP」的封包（不分埠）丟掉 30 秒，對 kmvpn 來說就像網路突然斷了。30 秒後規則移除，腳本每秒看一次 `kmvpn status`，記錄過了幾秒才回到「已連線」。

- 擋整個 IP，不是只擋目前用的埠：只擋一個埠的話，kmvpn 會馬上在 UDP 和 TCP 之間切換，等於沒斷線。
- 只擋路由器主動送往 VPN 伺服器的封包，路由器自己的 TCP 服務（埠低於 32768）照常回應，所以 ssh、LuCI 都不受影響（模擬伺服器跟 ssh 來自同一個 IP 時也一樣）。
- 解除封鎖是路由器自己倒數執行的，就算 Mac 睡著或 ssh 斷掉，30 秒後一樣會解除；路由器重開機也會清掉。萬一還是想手動解除：`scripts/soak.sh unblock vm25`。
- kmvpn 不是「已連線」狀態時，這一輪會略過（記錄為 skipped）。

### 看結果

```bash
python3 scripts/soak-report.py ~/git/km-openwrt-soak/vm25
```

每天印一段摘要，例如：

```
=== 2026-12-15  (540 筆) ===
時間 09:00 – 17:59（9.0 小時）  連不到路由器 0 次  kmvpn 沒在跑 0 次  kmvpn 重新啟動 0 次
重新連線 107 次  CPU 平均 0.17%
以最長一段連續執行（9.0 小時）判斷：
  記憶體 RSS    第一小時 7,987 KB  最後一小時 7,997 KB  最高 8,200 KB  每小時變化 1.5 KB
  ...
斷線測試 107 次：恢復 107、失敗 0、略過 0；恢復時間 中位數 12 秒、最慢 1 成 19 秒、最久 20 秒
結論：沒有發現明顯異常。
```

各項的意思：

| 項目 | 說明 | 有問題的樣子 |
|---|---|---|
| 記憶體 RSS | kmvpn 實際佔用的記憶體 | 一整天穩定往上爬（每小時多 100 KB 以上，且最後一小時比第一小時多 500 KB 以上） |
| Go heap | 程式裡還在使用的資料 | 跟 RSS 一起一直變大 |
| goroutine | 程式裡同時在跑的工作數 | 每斷線一次就多幾個、不會減少（多 20 個以上） |
| 開啟的檔案 | 連線、檔案的數量 | 一直增加（多 10 個以上），代表有連線沒關掉 |
| kmvpn 重新啟動 | 程式當掉後被系統自動重開 | 不是 0 就要看記錄 |
| 斷線恢復時間 | 斷線解除後幾秒連回來 | 有「失敗」（5 分鐘內沒連回來） |

記憶體一開始幾十分鐘會先長到一個高度再持平，這是正常的；要看的是「持平以後還會不會繼續爬」。結論出現警告時，把整個 `~/git/km-openwrt-soak/vm25` 資料夾傳給我。

想看圖：先 `python3 -m pip install --user matplotlib`，再加 `--plot`，每天會在同一個資料夾產生一張 PNG（灰色直線是故意斷線的時間點）。

### CSV 欄位

`<日期>.csv`（每分鐘一列）：`time`、`pid`（kmvpn 的行程編號，改變代表重新啟動）、`rss_kb`、`cpu_sec`（累計 CPU 秒數）、`fds`、`threads`、`goroutines`、`heap_kb`、`state`（`unreachable` 代表 ssh 連不上路由器）、`reconnects`、`rx_bytes`、`tx_bytes`、`mem_avail_kb`（整台路由器剩餘記憶體）、`load1`、`uptime_sec`。

`<日期>-events.csv`（每次斷線一列）：`time`、`server_ip`、`server_port`、`protocol`、`block_sec`、`recover_sec`、`result`（`ok` / `fail:...` / `skipped:...`）。

## 出問題時要給我的資訊

```bash
# 虛擬機
scripts/vm.sh ssh 25 'kmvpn version; kmvpn status; logread -e kmvpn | tail -50'
# 實體路由器
ssh root@192.168.1.1 'kmvpn version; kmvpn status; logread -e kmvpn | tail -50'
```

記錄裡不會出現密碼和 token。

## 收尾

```bash
scripts/vm.sh stop 25        # 關機，下次 start 會保留設定
scripts/vm.sh reset 25       # 整台丟掉，下次 start 是全新的 OpenWrt
```

虛擬機檔案在 `~/git/km-openwrt-vm`（約 1GB），不需要時可以整個資料夾刪掉。

## 常見問題

- **LuCI 顯示「No password set」**：測試用虛擬機可以忽略；實體路由器請到 System → Administration 設定密碼。
- **狀態一直是「重新連線中」**：看 `logread -e kmvpn`。`connection refused` 代表模擬伺服器沒開；`登入逾時` 代表伺服器沒回應（防火牆或伺服器 IP、port 不對）。
- **狀態是「已停止（錯誤）」**：帳號問題（不存在、到期、裝置數上限），訊息欄會寫原因；修正後在 LuCI 按 Save & Apply 或執行 `/etc/init.d/kmvpn restart`。
- 訊息寫「剛取得的 token 也不被接受，伺服器可能還不支援用戶端類型 7」時，到進階設定把「用戶端類型」改成 Android 再儲存並套用。
- **安裝時 `UNTRUSTED signature`**：路由器還沒有我們的公鑰，照 C 的第 3 步把 `km-openwrt.pem` 放進 `/etc/apk/keys/`。如果已經放了還是出現，代表套件是用別把金鑰簽的（或沒簽章），請確認公鑰和套件來自同一個 Release。
- **`scripts/vm.sh start` 卡住**：執行 `scripts/vm.sh reset 25` 再重來。
