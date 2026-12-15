# 決策紀錄與 TODO

## 決策

### D1. 實作語言：先用 Go（2026-10-21）

- 協定是自訂的明文封包加上 HTTPS/JSON API（見 [PROTOCOL.md](PROTOCOL.md)），不需要特殊函式庫，任何語言都寫得出來，差別在體積與建置成本。
- 實測 `-ldflags "-s -w"` 的執行檔約 5.5–6MB，ipk 約 2.1–2.4MB（gzip），RAM 約 10–15MB（Go 1.22）。
  2026-11-04 升到 Go 1.27（1.22 已停止維護）後，執行檔約 6.5–7.9MB，ipk 約 2.8–3.0MB。
- Go 只要一台電腦就能交叉編譯 mips/mipsel/arm/arm64/x86，不需要 OpenWrt SDK，開發與測試最快。
- 替代方案：
  - **C**：執行檔約 50–100KB、RAM 1MB 以下，但每個架構都要用對應版本的 OpenWrt SDK 編譯，HTTPS/JSON 要接 uclient/json-c，程式量較大。
  - **Rust**：約 1–2MB，但 MIPS 在 2023 年降為 tier 3，主流 MIPS 路由器不好編，不採用。
- 目標機型還沒決定。若之後確定要支援 16MB 快閃以下或 64MB RAM 以下的低階機，再評估改寫成 C（見 TODO）。
  協定層（`internal/proto`）與 API 層（`internal/api`）刻意寫得很薄，方便移植。

### D2. 不依賴 ip-full 等額外套件

- TUN 用 `/dev/net/tun` ioctl，介面位址/MTU 用 ioctl，路由用 netlink，預設路由從 `/proc/net/route` 讀。
- 套件相依只有 `kmod-tun` 與 `ca-bundle`（HTTPS 憑證）。

### D3. ipk 不用 SDK，自行打包

- `tools/mkipk` 產生跟 OpenWrt `ipkg-build` 相同格式的 ipk（外層 tar.gz，內含 `debian-binary`、`control.tar.gz`、`data.tar.gz`）。
- `Architecture: all`，用檔名區分 CPU（`kmvpn_<版本>_<mipsel|mips|armv7|armv5|aarch64|x86_64|i386>.ipk`），安裝時要自己挑對的檔案。
- LuCI 頁面是獨立的 `luci-app-kmvpn_<版本>_all.ipk`。

### D3b. 同時提供 ipk 與 apk（2026-10-21）

- OpenWrt 25.12 已是正式版且改用 apk（apk-tools v3），24.10 以前仍是 ipk，GL.iNet 原廠韌體目前也是 ipk。
- 兩種都產生：ipk 用自製的 `tools/mkipk`（Mac 上就能建），apk 需要 apk-tools v3 的 `mkpkg`，macOS 沒有，所以在 GitHub Actions 用 OpenWrt SDK 內附的 apk 產生。

### D4. 路由器的行為對齊 App

- 預設以 OpenWrt（ClientType=7，伺服器 2026-12 新增的路由器專屬類型）身分登入，可在 LuCI 進階設定改。原本預設是 Android（2）；升級時若設定仍是 2 會自動改成 7。
- 帳號用「帳號 + 密碼」（呼叫 `/Member/Login` 換 token），或直接填 token。
- 兩種模式：全域、智能（只有中國大陸 IP 走 VPN）。
- 大陸 IP 清單用 `scripts/gen-cn-ip.sh` 從 APNIC 公開資料產生，不直接複製 App 內的檔案。
- LAN 流量透過防火牆區域 `kmvpn`（綁定 `kmvpn0`、masquerade、MSS clamping）轉出。

### D4c. NTP 不走 VPN（2026-12-09，預設開啟）

- 路由器多半沒有電池時鐘，開機時時間不對，VPN 登入的 HTTPS 會失敗；而 VPN 伺服器看來只放行大陸流量，國外的 NTP 伺服器（pool.ntp.org）經過 VPN 也可能不通。所以預設讓 NTP 直接走 WAN。
- UCI `kmvpn.main.ntp_direct`（預設 1，舊設定檔沒有這個選項也視為 1），LuCI 基本設定的「NTP 校時不走 VPN」。
- 做法（全域、智能模式都一樣，VPN 連上時設定、斷線時清掉）：nftables 表 `ip kmvpn_ntp` 把 UDP 目的埠 123、目的地不是私有位址的封包加上 fwmark `0x10000000`（路由器自己的在 output、LAN 的在 prerouting），policy rule（priority 7123）把它們送到 table 7123，裡面只有 WAN 的預設路由；出 WAN 時 masquerade，修正路由器自己封包原本用的 VPN 來源位址。rule 與路由用 netlink 加，不需要 `ip-full`。
- fwmark 選 `0x10000000`，避開 mwan3（0x3f00）與 pbr（0x00ff0000）。

### D4d. Kill switch 與 DNS 防漏（2026-12-14，kill switch 預設開啟）

- UCI `kmvpn.main.kill_switch`（預設 1，舊設定檔沒有也視為 1），LuCI 基本設定「Kill switch（斷線時擋住流量）」。
- 範圍：kmvpn 執行期間（從啟動、第一次連線前、重新連線中、到帳號錯誤等待重試）都生效，停止服務才解除。只擋「區網轉送出去」的流量（nftables forward hook），路由器自己的連線（API 登入、NTP、通道本身）不擋，否則會連不回去。
  - 全域模式：區網 → 非私有位址、且出口不是 `kmvpn0` 的封包一律 reject。
  - 智能模式：只擋目的地在大陸 IP 清單（nft interval set，約 8800 筆）的封包；其他流量本來就設計成直連。
  - 例外：私有／本地位址、回覆方向的封包（WAN 的 port forward 不受影響）、NTP（`ntp_direct` 開啟時）。
  - TCP 用 reset、其他用 ICMP admin-prohibited 拒絕，讓 App 立刻知道連不上，而不是等逾時。
- 做法：nftables 表 `ip kmvpn_guard`（priority filter - 1），kmvpn 啟動時建立、結束時刪除。表格內容在整個執行期間不變（通道名稱固定），所以重新連線不用動防火牆，也不會有空窗。區網裝置用 `fw4 -q zone lan` 取得（找不到時用 `br-lan`）。fw4 reload 只重建自己的 `inet fw4` 表，不影響這張表。
- DNS 漏洞 1（斷線時改回 ISP DNS）：開 kill switch 時，dnsmasq 從 kmvpn 啟動到停止都轉給 kmvpn 內建的 DNS 轉發（127.0.0.1:53535），斷線期間轉發器改問境外 DNS（`foreign_dns`，預設 8.8.8.8），不會用 ISP 的 DNS。DNS 模式 `vpn`（全域模式的預設）在開 kill switch 時也改走這個轉發器（連線中全部問 VPN 的 DNS）。路由器自己查 API 網域也靠這個，所以不能在斷線時直接讓 DNS 失敗。
- DNS 漏洞 2（裝置自己指定 DNS）：UCI `dns_redirect`（預設 0），開啟後同一張表加一條 dstnat 規則，把區網送往非私有位址的 53 埠（TCP/UDP）轉給路由器。預設關閉，因為會改變使用者裝置的行為；DoH/DoT 無法攔截。
- 停止服務時 `/etc/init.d/kmvpn` 的 `service_stopped` 會執行 `kmvpn cleanup`，就算 kmvpn 被強制結束也會清掉；`/etc/init.d/kmvpn restart` 時新舊程序可能重疊，用 `/var/run/kmvpn/owner.pid` 確保舊程序不會刪掉新程序的規則。
- 帳號錯誤（2026-12-15 使用者決定，比照 App）：帳號到期、停用、裝置數上限、密碼錯誤等「重試也沒用」的錯誤，App 會停止 VPN 並顯示原因（Android `runCommand` → DISCONNECTING，iOS `cancelTunnelWithCheckOnDemand`）。路由器版同樣暫停 kill switch、DNS 改回原本的，LuCI 顯示原因與「Kill switch 已暫停」；但繼續每 10 分鐘自動重試（路由器旁邊通常沒有人），登入成功就重新啟用 kill switch。強制區網 DNS 不受影響。
- 開機（2026-12-15）：kmvpn 的啟動順序從 95 提早到 21（防火牆 19、網路 20 之後），讓 kill switch 在區網裝置上線前就生效；kmvpn 自己會等 WAN 通。這時防火牆可能還不知道 lan 區域的裝置，所以退回用 `network.lan.device`，再退回 `br-lan`。
- 尚未連上過（2026-12-15，比照 App）：App 啟動後第一次連線若 API 失敗或所有伺服器都登入失敗，只跑一輪就停止並提示「連線失敗，請試其他線路」，不會擋。手動啟動（LuCI 啟用、儲存並套用、init 腳本）時同 App：第一次嘗試失敗就暫停 kill switch，LuCI 顯示原因。開機時（系統開機不到 5 分鐘）WAN、時間、DNS 可能還沒好，給 2 分鐘寬限才暫停。兩種情況都繼續在背景重試（2 秒到 1 分鐘），連上後重新啟用 kill switch。
- 與 App 的逐項對照（2026-12-15，依原始碼）：

  | 情況 | Android | iOS | 路由器 |
  |---|---|---|---|
  | 連上過之後斷線（伺服器沒回應、連線錯誤） | 無限重試（`RECONNECT_TIMES`=999999、CheckAvailable `infinityRetry`）；重連時關掉 VPN 介面，流量走一般網路 | 無限重試（`UInt.max`，每 2 秒）；保留通道（reasserting），流量被擋 | 無限重試；kill switch 擋住（同 iOS） |
  | 換伺服器、重新登入 | 短暫重連 | 短暫重連 | 短暫重連，擋住 |
  | 帳號錯誤 | 顯示原因並停止 | 顯示原因並停止 | 暫停 kill switch、顯示原因；另外每 10 分鐘重試（路由器旁通常沒人） |
  | 從啟動起一直沒連上 | 試一輪就停止並提示 | 試一輪就停止並提示 | 手動啟動：第一次失敗就暫停 kill switch 並顯示原因；開機：寬限 2 分鐘；都繼續背景重試 |
  | 開機 | 不會自動連（除非系統「永久連線的 VPN」） | iOS 預設開啟「自動連線」（On Demand），開機自動連 | 自動連；kill switch 在防火牆之後就生效 |
  | 程式當掉 | 系統重新啟動服務（`START_REDELIVER_INTENT`），期間不擋 | On Demand 重新啟動，期間不擋 | procd 5 秒後重啟（init 腳本 `respawn 3600 5 0`：等 5 秒、不限次數）；預設期間仍擋，進階設定「程式當掉時繼續擋住」（UCI `block_on_crash`）取消後比照 App 不擋 |
  | 使用者手動停止 | 停止，不擋 | 停止，不擋 | 停止，不擋 |

- 當掉期間（2026-12-15 使用者要求加開關）：UCI `block_on_crash`（預設 1）。設成 0 時，init 腳本改用 `/usr/share/kmvpn/run-unguarded.sh` 啟動 kmvpn：這個小 shell 腳本在 kmvpn 自己結束（不是被 procd 停止）時執行 `kmvpn cleanup`，解除擋住並還原 DNS，然後 procd 照常 5 秒後重啟。預設的 1 不經過這個腳本，行為不變。
- 已知空窗：LuCI「儲存並套用」或 `/etc/init.d/kmvpn restart` 時，新舊程序交接約 1 秒沒有規則。
- 為什麼預設開啟：這是 VPN 產品使用者預期的行為。VPN 服務本身長時間連不上時，全域模式下區網會一直沒網路，直到使用者在 LuCI 停用 VPN；LuCI 狀態列會顯示「封鎖中」。
- 不包含 IPv6（使用者 2026-12-14 決定不做 IPv6）。

### D4b. API 網域（2026-10-21）

- 預設只用 `https://kmvpn.net`，LuCI 可改成其他網址。
- 「備援網域」開關（預設關）：開啟後連不上時，依 App 的方式改試每月產生的 `*.xyz` 網域，最後再試 kmvpn.net。
- 2026-10 實測：當月兩個 `.xyz` 網域都查不到 DNS 記錄，只有 kmvpn.net 有回應。

### D5. 程式碼放在 GitHub private repo

- `p84183/km-openwrt`：private。
- `p84183/km-android`、`p84183/km-ios`：使用者希望也推到 GitHub（private），方便跨電腦。
  原始 origin 是公司 gitlab，使用者已於 2026-10-21 自行推送，兩個 repo 都是 private（另加 `github` remote，不更動 origin）。

## TODO

- [x] 虛擬機測試（步驟見 TESTING.md）（2026-10-21，QEMU ARM64，OpenWrt 24.10.8 用 ipk、25.12.6 用 apk，搭配本機模擬伺服器）：安裝與相依套件、防火牆區域、UDP/TCP 登入、全域/智能路由、封包往返、斷線偵測與重連、停止後清除路由、LuCI 狀態與線路載入都正常。
- [x] 真實帳號測試（2026-10-21，虛擬機連正式伺服器）：API 登入、自動選線路、UDP 與 TCP 都連得上；全域模式對外 IP 變成深圳阿里雲，大陸網站正常，國外網站（Google 等）連不上（伺服器端看來只放行大陸流量）。
- [x] 智能模式的 DNS 分流（v0.3.0）：kmvpn 內建 DNS 轉發（127.0.0.1:53535），dnsmasq 連線時改轉給它；A 查詢同時問 VPN 的 DNS 與境外 DNS（預設 8.8.8.8），VPN 的答案是大陸 IP 就用它（走 VPN），否則用境外答案（走原本網路）；大陸網域的 AAAA 回空，避免 IPv6 繞過 VPN。實測百度、bilibili 走 VPN，Google、YouTube 走原本網路且都能開。
- [ ] 實體路由器測試（建議 MT7981 機型，例如 GL.iNet MT3000），以及 LAN 裝置經由 NAT 走 VPN（虛擬機只測了路由器本身的流量）。
- [ ] 用真實帳號對正式伺服器測試登入、資料轉送、`SHOULD_CHANGE_SERVER` 換伺服器。
- [ ] 確定目標機型；若有低階機（≤16MB flash / ≤64MB RAM）需求，評估改寫成 C，或用 UPX 壓縮 Go 執行檔。
- [x] OpenWrt 25.12（已是正式版）改用 apk：CI 用官方 SDK 裡的 `apk mkpkg` 產生 `.apk`（`scripts/mkapk.sh`），目前未簽章，安裝要加 `--allow-untrusted`。
- [ ] apk 套件簽章，以及自建套件來源（feed）讓使用者不用 `--allow-untrusted`。
- [ ] 穩定度測試（`scripts/soak.sh`，步驟見 TESTING.md「D. 穩定度測試」）：每天 8–10 小時、連續 3–5 天，搭配每 5 分鐘故意斷線，確認記憶體、goroutine、開啟檔案數不會一直增加，斷線都能自己恢復。
- [x] 斷線重連期間 LAN 流量會走 WAN：加上 kill switch（見 D4d，2026-12-14）。實際流量驗證待虛擬機與實體路由器測試（TESTING.md）。
- [ ] IPv6：目前只處理 IPv4，LAN 的 IPv6 流量不會經過 VPN。
- [ ] 加上 OpenWrt SDK 用的 `Makefile`（golang-package.mk），讓套件可以進正式 feed、對應精確的 Architecture。
- [ ] 大陸 IP 清單改成可線上更新（App 有 `RouteTableManager.processRemoteWebData`）。
- [ ] LuCI：顯示線路的國旗／英文名稱，切換語言。
