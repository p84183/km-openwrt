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
- `.apk` 裡的檔案擁有者原本會變成 nobody（CI 用一般使用者打包），包括 `/usr/bin/kmvpn`、`hook.sh`、`/etc/apk/keys/km-openwrt.pem`；`mkapk.sh` 改成先 `chown 0:0`，CI 會檢查。

### D4. 路由器的行為對齊 App

- 預設以 Android（ClientType=2）身分登入，跟 v0.3.3 一樣，可在 LuCI 進階設定改。PR #5 曾改成 OpenWrt 專屬的 7（沒有發版），實測 VPN 伺服器不接受，使用者 2026-12-15 決定先改回 2。
- 升級不再改動使用者的 `client_type`（拿掉自動轉換）。裝過 main 測試版、設定已變成 7 的路由器要自己改回 2。
- **實測（2026-12-15）**：UZ801（OpenWrt 25.12，aarch64）用真實帳號連正式伺服器，ClientType 7 的 API 登入和 CheckAvailable 都成功；但深圳（47.86.31.43）、香港（47.83.213.154）兩台 VPN 伺服器的 UDP、TCP LOGIN 都回「帳號或 token 錯誤」（result 2）。同一帳號改成 2（Android）立即成功。TCP 那次因程式錯誤送出空的 token（已修），所以只有 UDP 的結果能確定是類型被拒。伺服器支援後再考慮改成 7。
- 帳號用「帳號 + 密碼」（呼叫 `/Member/Login` 換 token），或直接填 token。
- 兩種模式：全域、智能（只有中國大陸 IP 走 VPN）。
- **智能模式只在中國線路分流**（2026-12-17 修正，使用者指出）：比照 Android `BaseFragment.startVpnConnectService` 與 iOS `VPN.swift` 的 `isChina()`，線路的 `LineImage` 是 `CN` 才分流，其他線路（香港等）等同全域：路由、DNS、kill switch、IPv6 封鎖都照全域。線路清單讀 `/etc/kmvpn/lines.json`，沒有就讀套件內建的；清單裡找不到線路時維持使用者選的模式。選了智能模式時，每次連線前會向 API 取最新清單核對旗幟（指定線路時取不到就沿用已存的清單）；旗幟變了就在同一個程序內切換模式：kill switch 的規則一次換掉，中間不放行；DNS 轉發器不關掉，直接換設定，dnsmasq 全程指向它，查詢不會改走 ISP 的 DNS；換到全域時丟掉大陸 IP 清單並停止每日更新。換不成就維持舊模式並重試。清單存檔失敗只記 log，不影響判斷。LuCI 狀態表多一列「模式」顯示實際生效的模式。
- **只改模式不重啟**（2026-12-17 使用者提出）：只有「模式」變更時，Save & Apply 不會重啟 kmvpn，VPN 連線保持著。init script 把模式以外的設定算成雜湊（`/var/etc/kmvpn.restart`）交給 procd 判斷要不要重啟；只有模式不同時改送 SIGHUP，kmvpn 重讀設定後切換。順序是：先加新模式的路由、換 kill switch 規則（一次換掉）、換 DNS 並清掉 dnsmasq 快取、最後才刪舊路由，所以兩種模式都該走 VPN 的流量中途不會外洩。新路由只要有一條沒加成功就整個放棄（缺的那條在刪掉舊路由後會直接走 WAN，kill switch 關著時就會外洩）；DNS 轉發器開不起來也一樣放棄，不讓 dnsmasq 退回 ISP 的 DNS。失敗時退回原本的模式，每 5 秒重試，3 次都失敗就在 LuCI 顯示訊息。換了出口的既有連線會中斷，要由程式自己重連。改線路、帳號等其他設定照舊會重啟。
- 大陸 IP 清單用 `scripts/gen-cn-ip.sh` 從 APNIC 公開資料產生，不直接複製 App 內的檔案。
- LAN 流量透過防火牆區域 `kmvpn`（綁定 `kmvpn0`、masquerade、MSS clamping）轉出。

### D4c. NTP 不走 VPN（2026-12-09，預設開啟）

- 路由器多半沒有電池時鐘，開機時時間不對，VPN 登入的 HTTPS 會失敗；而 VPN 伺服器看來只放行大陸流量，國外的 NTP 伺服器（pool.ntp.org）經過 VPN 也可能不通。所以預設讓 NTP 直接走 WAN。
- UCI `kmvpn.main.ntp_direct`（預設 1，舊設定檔沒有這個選項也視為 1），LuCI 進階設定的「NTP 校時不走 VPN」。
- 做法（全域、智能模式都一樣，VPN 連上時設定、斷線時清掉）：nftables 表 `ip kmvpn_ntp` 把 UDP 目的埠 123、目的地不是私有位址的封包加上 fwmark `0x10000000`（路由器自己的在 output、LAN 的在 prerouting），policy rule（priority 7123）把它們送到 table 7123，裡面只有 WAN 的預設路由；出 WAN 時 masquerade，修正路由器自己封包原本用的 VPN 來源位址。rule 與路由用 netlink 加，不需要 `ip-full`。
- fwmark 選 `0x10000000`，避開 mwan3（0x3f00）與 pbr（0x00ff0000）。

### D4d. Kill switch 與 DNS 防漏（2026-12-14，kill switch 預設開啟）

- **實測後的修正（2026-12-15）**：
  - 每次啟動都會誤解除 kill switch：hook 重啟 dnsmasq 後、尚未開始聽 53 埠，第一次 API 登入就失敗，被當成「從沒連上」。改成重啟後等 dnsmasq 有回應（最多 10 秒）。
  - 儲存並套用時，舊程序先解除擋住、再花約 4 秒重啟 dnsmasq，這段時間會漏。改成先還原 DNS、最後才解除擋住；procd `term_timeout` 加長（現為 40 秒）；hook 加 lock。實測 reload 完全沒漏、手動 restart 剩不到 1 秒。
  - 路由器關機／重開時，kmvpn 停止後 Wi-Fi 還會運作約 2 秒而漏出流量。改成 init 腳本的 `shutdown()` 留下 `/var/run/kmvpn/shutdown` 標記，kmvpn 會登出但不解除擋住；實測沒有漏。
  - hook 最多跑 30 秒（`hookTimeout`），逾時就結束整個 process group。`lock` 是用背景程序持有鎖，只殺 shell 的話鎖不會放開，之後的 hook 和停止服務都會卡住。`term_timeout` 要比它長，kmvpn 才來得及自己收拾。
  - token 被拒（LOGIN result 2）時，不再拿空 token 去試其他伺服器，改成跟 API 重新拿一次 token；新的也被拒才當帳號錯誤，10 分鐘後重試。**這裡跟 App 不同**：Android（`KmVpnService.kt`）和 iOS（`LoginResultPayload.swift`）收到 result 2 就直接停止，由使用者在畫面上重新登入或重試。路由器沒有人在旁邊操作，而且 UCI 裡存著密碼，token 過期或失效時可以自己換新的，所以多試這一次。直接填 token（沒有用密碼）時沒辦法換，會直接停止。
  - 「伺服器可能還不支援用戶端類型 7」的提示只在 `client_type` 是 7 時顯示，其他類型被拒通常是帳號或 token 的問題。
  - `block_on_crash=0` 時先刪 `kmvpn_guard` 表再做 cleanup，因為 cleanup 現在最後才解除擋住。

- UCI `kmvpn.main.kill_switch`（預設 1，舊設定檔沒有也視為 1），LuCI 進階設定「Kill switch（斷線時擋住流量）」。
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
- 已知空窗：實測 reload 完全沒漏；手動 restart 剩不到 1 秒的空窗（見 D4d 實測後的修正）。
- 為什麼預設開啟：這是 VPN 產品使用者預期的行為。VPN 服務本身長時間連不上時，全域模式下區網會一直沒網路，直到使用者在 LuCI 停用 VPN；LuCI 狀態列會顯示「封鎖中」。
- IPv6 由另一個開關 `block_ipv6` 處理（見 D7）。

### D4e. 大陸 IP 清單線上更新（2026-12-15，預設開啟）

- APNIC 對 Go 預設的 User-Agent（`Go-http-client`）下載完整檔案時回 HTTP 429，所以改用 `kmvpn/<版本>`。實測更新成功，8796 筆、日期 20261215。
- 比照 App（km-android `KmApplicationModel.initIPTable` → `RouteTableManager.processRemoteWebData`）：先抓 `delegated-apnic-latest.md5`，跟上次不同才下載 `delegated-apnic-latest`，取出 `CN|ipv4` 的行。
- 跟 App 不同的地方：
  - 筆數不是 2 的次方時，正確拆成多個 CIDR（App 和舊的 `gen-cn-ip.sh` 只取一個近似的區塊）。
  - 下載的同時比對 md5，不符就不用；少於 3000 筆也不用，避免把壞掉的清單寫進去。
  - 只有網段真的改變才寫入 `/etc/kmvpn/cn_ip.txt`（快閃記憶體能寫的次數有限；APNIC 檔案每天都會變，但大陸的網段很少變）。上次檢查的時間與結果放在 `/var/run/kmvpn/cnip.json`（RAM，重開機會清掉，所以開機後第一次檢查一定會下載一次）。
  - 檔案第一行記錄 APNIC 日期（`# apnic YYYYMMDD, N networks`）。啟動時比較下載的清單與套件內建的 `/usr/share/kmvpn/cn_ip.txt`，用日期比較新的那份（套件升級可能帶來更新的內建清單）；目前內建的清單沒有日期，視為最舊。
- 時機：只有用到清單時（智能模式或 DNS 分流）才自動檢查；kmvpn 啟動 2 分鐘後檢查一次（先讓 NTP 校好時間、通道連上），之後每 24 小時；失敗 6 小時後重試。也可以 `kmvpn cnip update` 或按 LuCI 的「立即更新」。
- 下載一定走 WAN：用 `SO_BINDTODEVICE` 把連線綁在預設路由的介面上。全域模式的 `0.0.0.0/1`、`128.0.0.0/1` 指向通道，而 VPN 伺服器看來只放行大陸流量，APNIC（澳洲）走 VPN 會不通。已用網路命名空間在 Linux 核心上確認：不綁時連線被送進通道而逾時，綁 WAN 時正常下載。
- 套用不用重新連線：kmvpn 換掉 DNS 分流用的清單，智能模式的路由只加減差異。`kmvpn cnip update`（LuCI 按鈕）在另一個程序執行，更新後經由 procd（`ubus call service signal`）送 SIGHUP 通知執行中的 kmvpn 重新讀檔。
- UCI：`kmvpn.main.cn_update`（預設 1）、`cn_update_url`（預設 APNIC，可換成鏡像站）。
- Kill switch（D4d）的 nft 大陸 IP set 在清單更新時一起換掉（`nft -f` 整張表在同一個交易裡替換，不會有空窗）。

### D4f. LuCI 線路選單、國旗、語言（2026-12-15）

- **線路清單比照 App 的三層**（km-android `PreferenceUtil.getLocalLines`／`HomePageViewModel.getVpnLines`）：
  1. 預設值：套件內建一份 API `/Member/GetLines` 的最新回應（不用 App 的 `local_line_config`，使用者 2026-12-15 決定），裝在 `/usr/share/kmvpn/lines.json`。由 `scripts/update-lines.sh` 產生（`Account=0`，不需要帳號）；CI 每次建置前都會重抓一次，抓不到就用 repo 裡的那份。
  2. 快取：每次成功取得清單（`kmvpn lines`，或 kmvpn 未指定線路時向 API 查詢）都存到 `/etc/kmvpn/lines.json`，放在快閃記憶體上，重開機還在；內容沒變就不寫入。原本放在 `/var/run`（RAM），重開機就清空，所以一打開是空的。
  3. 更新：LuCI 頁面先顯示快取（沒有就用預設值），再到背景抓最新清單，抓到後直接換掉選單、不重新整理頁面，跟 App 每次回到首頁就更新一樣。「重新載入線路」按鈕保留（使用者要求）。
  - 跟 App 一樣，沒登入也能抓清單（`Account=0`，App 的 `getAccountIdForStaticApi`）。
- **只有一個線路選單**：拿掉原本另外做的「伺服器」選單（App 沒有這個功能），伺服器交給 API 決定。luci-app 安裝／升級時把舊的 `server_id` 設回 0。`kmvpn` 本身仍支援 UCI `server_id`，只是 LuCI 不再提供。
- **國旗**：`LineImage` 是兩個字母的國碼（App 用它挑內建國旗圖）或 `http` 開頭的圖片網址。國旗圖取自 App 的 `drawable-xhdpi/*_flag_img.png`，縮成 40×40、64 色，共 70 張約 56KB，放在 `/www/luci-static/resources/kmvpn/flags/`。沒用 emoji，因為 Windows 上的 Chrome／Edge 不顯示國旗 emoji。瀏覽器原生的 `<select>` 放不了圖片，所以線路選單改用 LuCI 的 `ui.Dropdown`。
- **語言**：頁面文字改成 LuCI 標準的多語系，原始碼是英文，繁體中文翻譯在 `openwrt/luci-app-kmvpn/po/zh_Hant/kmvpn.po`，建置時用 `tools/po2lmo`（Go 版，輸出與 luci-base 的 po2lmo 逐位元組相同）編成 `/usr/lib/lua/luci/i18n/kmvpn.zh-tw.lmo`。語言跟著 LuCI「系統 → 系統 → 語言」切換；luci-app 安裝時會把「正體中文」加進語言清單（沒裝 `luci-i18n-base-zh-tw` 也能選）。線路名稱也跟著語言顯示 `LineName` 或 `LineNameEN`。
  - kmvpn 自己產生的訊息（狀態區的「訊息」、帳號狀態、錯誤原因）仍是中文；帳號狀態以外的伺服器訊息依「API 語言」設定。
- **基本設定只留帳號、線路、模式**（2026-12-17 使用者決定）：大陸 IP 清單自動更新（含立即更新按鈕）、NTP 校時不走 VPN、Kill switch、強制區網 DNS、更新來源都移到進階設定；「擋住 IPv6」跟它們同類，一起移過去。只改位置，預設值不變。更新來源仍存在自己的設定檔 `kmvpn_feed`，用 `form.SectionValue` 加 `uciconfig` 放進分頁，改了不會重啟 VPN。
- **訊號格**（2026-12-17）：比照 App，每次展開線路選單就量一次，收起時不顯示。LuCI 執行 `kmvpn lines -ping`，同時對已存清單裡的每台伺服器量延遲：UDP 送測速指令（最多 2 次、各等 2 秒），沒回應改量 TCP 連線時間，同一條線路取最快的伺服器。沒登入時伺服器回的是 `need relogin`，跟 App 一樣有回應就算數。分級同 App：100 毫秒以內 4 格、300 以內 3 格、500 以內 2 格（橘）、2000 以內 1 格（紅）、其餘打叉。量測綁在 WAN 介面上，不經過 VPN；WAN 介面只查一次，因為智能模式有 8 千多條路由，每次查要 0.1 秒，會灌水延遲。沿用既有的 `kmvpn lines *` 執行權限，不用改 ACL。
- 「重新載入線路」按鈕放在線路選單右側；「回報版本」排在「用戶端類型」下面（2026-12-17 使用者決定）。
- **DNS 選項移到進階設定**：App 只有「模式」，DNS 跟著模式自動決定；路由器版預設「自動」效果相同，只在排除問題時才需要改。

### D4b. API 網域（2026-10-21）

- 預設只用 `https://kmvpn.net`，LuCI 可改成其他網址。
- 「備援網域」開關（預設關）：開啟後連不上時，依 App 的方式改試每月產生的 `*.xyz` 網域，最後再試 kmvpn.net。
- 2026-10 實測：當月兩個 `.xyz` 網域都查不到 DNS 記錄，只有 kmvpn.net 有回應。

### D5. 程式碼放在 GitHub private repo

- `p84183/km-openwrt`：private。
- `p84183/km-android`、`p84183/km-ios`：使用者希望也推到 GitHub（private），方便跨電腦。
  原始 origin 是公司 gitlab，使用者已於 2026-10-21 自行推送，兩個 repo 都是 private（另加 `github` remote，不更動 origin）。

### D6. 自建更新來源（feed）放在另一個 private repo（2026-12-14）

- 使用者決定 feed 維持私有：CI 在 `v*` tag 時把套件推到 private repo `p84183/km-openwrt-feed`（只放套件、每次整個覆蓋），路由器用只能讀這個 repo 的 fine-grained token 下載。
- 不公開的原因：kmvpn 程式內含 API 位址與協定。代價是 token 有期限，到期要在路由器上換。
- 路由器由 `kmvpn feed sync`（Go）帶 `Authorization` header 下載，再交給 apk/opkg 安裝，而不是把網址寫進 apk/opkg 的套件來源：opkg 的 uclient-fetch 只在 401 後才送帳密，GitHub 對私有 repo 回 404。
- 來源網址和 token 放在獨立的 `/etc/config/kmvpn_feed`（LuCI 可改），隨時可以換成別的網址或公開來源；跟 VPN 設定分開，改了不會重啟 VPN。
- opkg 的索引用 usign 簽章（`tools/opkgfeed`，Go 實作，格式與 OpenWrt 的 usign 相容，已用 usign 原始碼交叉驗證），公鑰包在 ipk 裡裝到 `/etc/opkg/keys/`。
- 詳細步驟見 [FEED.md](FEED.md)。

### D7. IPv6：全域模式擋住，不透過 VPN 傳送（2026-12-14 決定不做，2026-12-15 改為擋住）

- 協定只有 IPv4：登入成功時伺服器只給 IPv4 的地址、DNS、閘道；Android 只設 IPv4 路由，iOS 的 IPv6 設定被註解掉。要讓 IPv6 走 VPN 得先改伺服器與協定，所以不做。
- 2026-12-14 使用者原本決定完全不處理；2026-12-15 使用者同意改成「擋掉」。
- UCI `block_ipv6`（預設 1，只在全域模式生效）：
  - 防火牆：獨立的 `table ip6 kmvpn_guard6`，在 forward 擋住區網裝置往外的 IPv6（TCP 回 reset、其他回 ICMPv6 admin-prohibited，裝置會立刻改用 IPv4）。區網內部位址（ULA fc00::/7、fe80::/10、多播）不擋；路由器本身的 IPv6 不擋。和 kill switch 同一個 nft 腳本一次套用，kmvpn 執行期間一直存在（連線中、重連中、帳號錯誤暫停 kill switch 時都在），停止時移除。
  - DNS：全域模式改經過內建 DNS 轉發（即使 kill switch 關閉），AAAA 查詢一律回空（NOERROR、沒有紀錄），裝置拿不到網站的 IPv6 地址。
- 智能模式不擋：非大陸網站本來就直連，IPv6 也照常可用；大陸網域的 AAAA 本來就在分流 DNS 回空（v0.3.0）。
- 已知限制：智能模式下，VPN 斷線期間分流 DNS 直接問境外 DNS，大陸網域的 AAAA 會照常回傳；加密 DNS（DoH/DoT）拿到的 AAAA 也攔不到，但全域模式的防火牆仍會擋住實際連線。

## TODO

最後整理：2026-12-15（對照 main 與 PR #1–#9）。最新正式版是 v0.3.3（2026-11-25）；之後合併的 NTP 直連（#4）、ClientType 7（#5）還沒有發新版。

### 已完成

- [x] 虛擬機測試（步驟見 TESTING.md）（2026-10-21，QEMU ARM64，OpenWrt 24.10.8 用 ipk、25.12.6 用 apk，搭配本機模擬伺服器）：安裝與相依套件、防火牆區域、UDP/TCP 登入、全域/智能路由、封包往返、斷線偵測與重連、停止後清除路由、LuCI 狀態與線路載入都正常。
- [x] 真實帳號測試（2026-10-21，虛擬機連正式伺服器）：API 登入、自動選線路、UDP 與 TCP 都連得上；全域模式對外 IP 變成深圳阿里雲，大陸網站正常，國外網站（Google 等）連不上（伺服器端看來只放行大陸流量）。
- [x] 智能模式的 DNS 分流（v0.3.0）：kmvpn 內建 DNS 轉發（127.0.0.1:53535），dnsmasq 連線時改轉給它；A 查詢同時問 VPN 的 DNS 與境外 DNS（預設 8.8.8.8），VPN 的答案是大陸 IP 就用它（走 VPN），否則用境外答案（走原本網路）；大陸網域的 AAAA 回空，避免 IPv6 繞過 VPN。實測百度、bilibili 走 VPN，Google、YouTube 走原本網路且都能開。
- [x] OpenWrt 25.12 改用 apk：CI 用官方 SDK 裡的 `apk mkpkg` 產生 `.apk`（`scripts/mkapk.sh`）。
- [x] apk 套件簽章（PR #2，v0.3.3 起）：路由器裝一次 `km-openwrt.pem` 後就不用 `--allow-untrusted`。
- [x] NTP 校時不走 VPN（PR #4，見 D4c）。
- [x] ClientType 7（PR #5）改回 2（PR #14，見 D4）。
- [x] CI 改用 Node 24 版 Actions、artifact 只留 3 天（PR #3、#6）。
- [x] 穩定度測試腳本（PR #7，`scripts/soak.sh`、`scripts/soak-report.py`，步驟見 TESTING.md「D. 穩定度測試」）。實際跑測要等實體路由器（見下方「實體路由器完整測試」）。
- [x] 大陸 IP 清單線上更新（見 D4e）。待在虛擬機與實體路由器照 TESTING.md「確認大陸 IP 清單線上更新」實測。
- [x] LuCI 線路選單比照 App（預設值＋快取＋背景更新）、國旗、英文名稱、中英切換，DNS 移到進階（見 D4f）。已在 UZ801 的 LuCI 看過：選單國旗、中英切換都正常。

- [x] Kill switch 與強制區網 DNS（PR #8，見 D4d），已在 UZ801 實測。
- [x] 自建私有更新來源 feed 與 `kmvpn-upgrade`（PR #9，見 D6 與 FEED.md）。使用者還要自己建 `p84183/km-openwrt-feed`、設定 `OPKG_SIGN_KEY`、`FEED_DEPLOY_KEY` 兩個 secret。

### 待辦（依建議順序）

1. [ ] VPN 伺服器支援 ClientType 7 後，再決定要不要把預設改成 7。
2. [ ] 發新版本：使用者看完後再決定何時打 tag（tag 要在使用者的 Mac 上推，cloud 不能推 tag）。
3. [ ] **實體路由器完整測試**：UZ801 已測過區網 NAT、kill switch、NTP 直連、DNS 分流、IPv6 阻擋、開機與關機阻擋、清單更新、強制區網 DNS；長時間穩定度測了兩天（2026-12-17、18，見下），還沒做到連續 3–5 天。也建議再測一台 MT7981 機型，例如 GL.iNet MT3000。
   - 2026-12-17（香港線路，不故意斷線）：連著 7 小時 41 分，0 次斷線，記憶體 11–14 MB，沒有持續增加。
   - 2026-12-18（每 5 分鐘擋 30 秒）：59 次有效封鎖全部自己連回來，香港 6 次 0–8 秒，深圳 53 次 8–18 秒、中位數 9 秒。記錄程式在 14:48 停了，原因不明，之後沒有斷線數據。
   - 斷線測試改成擋整個伺服器 IP：只擋使用中的埠時，kmvpn 會馬上在 UDP 和 TCP 之間切換，測不到真正的斷線。
4. [ ] **伺服器要求換線**：用真實帳號觸發 `SHOULD_CHANGE_SERVER`，確認會自動換到別的伺服器（登入、資料轉送已在 2026-10-21 測過）。
5. [ ] **MIPS 機型實測**：目前只在 ARM64 虛擬機測過，`mips`／`mipsel` 套件只有編譯，沒在真的 MIPS 路由器跑過（記憶體用量、效能）。
6. [ ] **自訂分流規則**：讓使用者在 LuCI 指定某些網域／IP 一定走 VPN 或一定直連（智能模式補強）。
7. [ ] 確定目標機型；若有低階機（≤16MB flash / ≤64MB RAM）需求，評估改寫成 C，或用 UPX 壓縮 Go 執行檔。
8. [ ] 加上 OpenWrt SDK 用的 `Makefile`（golang-package.mk），讓套件可以進正式 feed、對應精確的 Architecture（自建 feed 做好後優先度低）。
9. [ ] **路由衝突**：加路由用 replace，若路由器上已有相同網段的路由（例如另一個 VPN 的 `0.0.0.0/1`），會蓋掉它，切換模式失敗退回或斷線時也不會還原。kmvpn 一開始就是這樣，不是 PR #16 造成的；真的要跟其他 VPN 並存時再處理。

### 不做

- 讓 IPv6 走 VPN（伺服器協定只有 IPv4，見 D7）。
