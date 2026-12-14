# 自己測試 kmvpn

分三個階段，由簡單到真實：

| 階段 | 需要 | 驗證什麼 |
|---|---|---|
| A. 虛擬機 + 模擬伺服器 | 只要這台 Mac | 安裝、設定、LuCI、連線流程 |
| B. 虛擬機 + 真實帳號 | 一組 KM 帳號（會佔用 1 個裝置名額） | 跟正式伺服器真的連得上、真的能上網 |
| C. 實體路由器 | 一台裝了 OpenWrt 的路由器 | 家裡的手機、電腦透過路由器走 VPN |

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
- 模式改成 **智能**，Save & Apply 後 `scripts/vm.sh ssh 25 'ip route | wc -l'` 會變成 8000 多條。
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

注意：路由器會以 OpenWrt 裝置（ClientType=7）的身分登入（可在進階設定改），會佔用帳號 1 個裝置名額。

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

LuCI 的 **Services → KM VPN → 基本設定**有「NTP 校時不走 VPN」，預設打勾。打勾時，路由器自己和區網裝置的校時封包（UDP 123 埠）會直接走原本的網路，不經過 VPN。VPN 連線中可以這樣確認（SSH 進路由器）：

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

再試兩種情況：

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

有些裝置會自己指定 DNS（例如手機手動設成 8.8.8.8、部分電視盒寫死在系統裡），它們的 DNS 查詢不經過路由器，就不會照 VPN／分流 DNS 走。在 LuCI 基本設定勾選「強制區網 DNS」後，區網裝置送往外部 DNS（53 埠）的查詢都會改由路由器回答。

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

IPv6 不在 kill switch 的範圍內（目前整個 VPN 只處理 IPv4）。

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
- **安裝時 `UNTRUSTED signature`**：路由器還沒有我們的公鑰，照 C 的第 3 步把 `km-openwrt.pem` 放進 `/etc/apk/keys/`。如果已經放了還是出現，代表套件是用別把金鑰簽的（或沒簽章），請確認公鑰和套件來自同一個 Release。
- **`scripts/vm.sh start` 卡住**：執行 `scripts/vm.sh reset 25` 再重來。
