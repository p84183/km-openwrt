# 決策紀錄

待辦見 [TODO.md](TODO.md)。

### D1. 實作語言：Go（2026-10-21）

- 協定是明文封包 + HTTPS/JSON（見 [PROTOCOL.md](PROTOCOL.md)），任何語言都能寫，差別在體積與建置成本。
- Go 1.27：執行檔約 6.5–7.9MB，ipk 約 2.8–3.0MB，RAM 約 10–15MB。一台電腦就能交叉編譯所有架構，不需要 OpenWrt SDK。
- 不選 C（每個架構要用 SDK 編，程式量大）、Rust（MIPS 是 tier 3）。若要支援 ≤16MB flash / ≤64MB RAM 的機型再評估改 C；`internal/proto`、`internal/api` 刻意寫薄，方便移植。

### D2. 不依賴 ip-full 等額外套件

- TUN 與介面設定用 ioctl，路由與 policy rule 用 netlink，預設路由讀 `/proc/net/route`。
- 相依只有 `kmod-tun`、`ca-bundle`。

### D3. 不用 SDK，自行打包

- 不做 OpenWrt SDK 用的 `Makefile`（golang-package.mk）：只在上架官方套件庫或編進韌體時需要，我們用自己的套件來源（2026-12-23 使用者決定）。

- `tools/mkipk` 產生與 `ipkg-build` 相同格式的 ipk。`Architecture: all`，用檔名區分 CPU（`kmvpn_<版本>_<mipsel|mips|armv7|armv5|aarch64|x86_64|i386>.ipk`）；LuCI 是獨立的 `luci-app-kmvpn_<版本>_all.ipk`。

### D3b. 同時提供 ipk 與 apk（2026-10-21）

- 25.12 用 apk，24.10 以前與 GL.iNet 原廠韌體用 ipk，兩種都出。
- apk 要用 apk-tools v3 的 `mkpkg`，macOS 沒有，所以在 CI 用 SDK 內附的 apk 產生（`scripts/mkapk.sh`）。打包前先 `chown 0:0`，CI 會檢查檔案擁有者。
- apk 由 CI 用 secret `APK_SIGN_KEY` 簽章；公鑰也包在套件裡（`/etc/apk/keys/km-openwrt-kmvpn.pem`，0.3.5 以前是 `km-openwrt.pem`，見 D6c）。

### D4. 行為對齊 App

- 預設以 Android（ClientType=2）登入，LuCI 進階設定可改。曾改成 OpenWrt 專屬的 7（PR #5，沒有發版）；2026-12-15 在 UZ801 實測：API 接受 7，但深圳、香港 VPN 伺服器的 UDP LOGIN 回 result 2（TCP 那次因 bug 送了空 token，不算數），改成 2 立即成功，使用者決定改回 2（PR #14）。
- 升級不改動既有的 `client_type`；裝過 main 測試版、已變成 7 的路由器要自己改回 2。
- 登入用帳號 + 密碼（`/Member/Login` 換 token），或直接填 token。
- 模式：全域、智能（只有大陸 IP 走 VPN）。
- **智能模式只在中國線路分流**（2026-12-17）：比照 Android `BaseFragment.startVpnConnectService`、iOS `isChina()`，線路 `LineImage` 是 `CN` 才分流，其他線路（香港等）的路由、DNS、kill switch、IPv6 封鎖都照全域；清單裡找不到線路時維持使用者選的模式。選智能模式時，每次連線前向 API 取最新清單核對（取不到就用已存的）；旗幟變了就在同一個程序內切換模式，換到全域時丟掉大陸 IP 清單並停止每日更新。LuCI 狀態表的「模式」顯示實際生效的模式。
- **只改模式不重啟**（2026-12-17）：init script 把模式以外的設定算成雜湊交給 procd；只有模式變時送 SIGHUP。切換順序：加新路由 → 換 kill switch 規則 → 換 DNS 並清 dnsmasq 快取 → 刪舊路由，中途不外洩。新路由任一條失敗或 DNS 轉發器起不來就退回原模式，每 5 秒重試，3 次失敗在 LuCI 顯示。
- **SHOULD_CHANGE_SERVER**：關掉目前連線，立即重新呼叫 CheckAvailable 取新清單（kill switch 不放開）。CheckAvailable 的 `Identity` 固定送 1：Android `connectIdentity`、iOS `CheckAvailable.identity` 都從 0 開始、只在使用者按連線時加 1，重連和換線不變；kmvpn 啟動一次等於按一次連線（2026-12-21 前從 0 開始、每次換線加 1）。2026-12-23 用模擬伺服器（`tools/mockserver -servers 2 -change-after`）在 OpenWrt 24.10 容器測過：換線、指定線路只連那台、指定的不在清單（TESTING.md「換線與指定線路」）；真實伺服器送出的情況未實測。
- 大陸 IP 清單用 `scripts/gen-cn-ip.sh` 從 APNIC 產生，不複製 App 的檔案。
- LAN 流量經防火牆區域 `kmvpn`（綁 `kmvpn0`、masquerade、MSS clamping）轉出。

### D4b. API 網域（2026-10-21）

- 預設只用 `https://kmvpn.net`，LuCI 可改。
- 「備援網域」（預設關）：連不上時依 App 方式試每月的 `*.xyz` 網域，最後再試 kmvpn.net。

### D4c. NTP 不走 VPN（2026-12-09，預設開）

- 路由器多半沒有電池時鐘，開機時間不對會讓 HTTPS 登入失敗；VPN 伺服器只放行大陸流量，國外 NTP 經 VPN 可能不通。
- UCI `ntp_direct`（預設 1，舊設定檔沒有也視為 1）。VPN 連上時：nft 表 `ip kmvpn_ntp` 把 UDP 123、非私有目的地的封包標 fwmark `0x10000000`（避開 mwan3、pbr），policy rule（priority 7123）送到只有 WAN 預設路由的 table 7123，出 WAN 時 masquerade。斷線時清掉。

### D4d. Kill switch 與 DNS 防漏（2026-12-14，預設開）

- UCI `kill_switch`（預設 1，舊設定檔沒有也視為 1）。kmvpn 執行期間都生效（帳號錯誤、從沒連上時暫停，見下表），停止服務才解除。只擋區網轉送（nft forward），路由器自己的連線不擋。
  - 全域：區網 → 非私有位址、出口不是 `kmvpn0` 一律 reject。
  - 智能：只擋大陸 IP（nft interval set）。
  - 例外：私有位址、回覆方向（port forward 不受影響）、NTP（`ntp_direct` 開時）。
  - TCP 回 reset、其他回 ICMP admin-prohibited，讓裝置立刻失敗而不是逾時。
- 做法：nft 表 `ip kmvpn_guard`（priority filter - 1），啟動時建立、結束時刪除，內容整段執行期間不變，重連不動防火牆。區網裝置用 `fw4 -q zone lan`，退回 `network.lan.device`、`br-lan`。fw4 reload 不影響這張表。
- DNS：開 kill switch 時 dnsmasq 全程轉給內建轉發器（127.0.0.1:53535），斷線期間改問境外 DNS（`foreign_dns`，預設 8.8.8.8），不會回到 ISP 的 DNS；不能直接讓 DNS 失敗，因為路由器自己查 API 網域也靠它。DNS 模式 `vpn` 在開 kill switch 時也改走這個轉發器。
- 強制區網 DNS：UCI `dns_redirect`（預設 0），把區網送往外部 53 埠的查詢 dstnat 到路由器。預設關，因為會改變裝置行為；DoH/DoT 攔不到。
- 清理：`service_stopped` 執行 `kmvpn cleanup`，被強制結束也會清掉；用 `/var/run/kmvpn/owner.pid` 避免舊程序刪掉新程序的規則。停止時先還原 DNS 最後才解除擋住；procd `term_timeout` 40 秒；hook 最多 30 秒（逾時殺整個 process group，否則 lock 不會放開）。
- 開機：啟動順序 21（防火牆 19、網路 20 之後），區網裝置上線前就生效。hook 重啟 dnsmasq 後等它有回應（最多 10 秒）再登入。關機時 `shutdown()` 留下標記，kmvpn 登出但不解除擋住。
- token 被拒（LOGIN result 2）：用密碼向 API 重新取一次 token，再被拒才當帳號錯誤。**與 App 不同**：App 收到 result 2 直接停止；路由器旁沒人，所以多試一次。只填 token 時直接停止。「伺服器可能還不支援用戶端類型 7」的提示只在 `client_type=7` 時顯示。
- 與 App 對照（依原始碼）：

  | 情況 | Android | iOS | 路由器 |
  |---|---|---|---|
  | 連上過後斷線 | 無限重試，重連時流量走一般網路 | 無限重試，通道保留，流量被擋 | 無限重試，擋住 |
  | 帳號錯誤（到期、停用、裝置數上限等） | 顯示原因並停止 | 顯示原因並停止 | 暫停 kill switch、還原 DNS（強制區網 DNS 不受影響）、顯示原因；每 10 分鐘重試，成功後恢復（2026-12-15 使用者決定） |
  | 啟動後一直沒連上 | 試一輪就停止 | 試一輪就停止 | 手動啟動：第一次失敗（約 6 秒）就暫停 kill switch，直到第一次連上（2026-12-23 使用者決定保留）；開機：寬限 2 分鐘。都在背景重試（2 秒到 1 分鐘） |
  | 開機 | 不自動連 | On Demand 自動連 | 自動連，防火牆之後就擋 |
  | 程式當掉 | 系統重啟服務，期間不擋 | On Demand 重啟，期間不擋 | procd 5 秒後重啟；預設期間仍擋，`block_on_crash=0` 時不擋（經 `run-unguarded.sh` 執行 cleanup） |
  | 使用者手動停止 | 不擋 | 不擋 | 不擋 |

- 已知空窗：reload 沒有；手動 restart 不到 1 秒。
- 預設開啟的理由：這是 VPN 使用者預期的行為；VPN 長時間連不上時全域模式區網會沒網路，LuCI 顯示「封鎖中」。

### D4e. 大陸 IP 清單線上更新（2026-12-15，預設開）

- 比照 App（`RouteTableManager.processRemoteWebData`）：先抓 `delegated-apnic-latest.md5`，變了才下載，取 `CN|ipv4`。
- 與 App 不同：非 2 次方的筆數正確拆成多個 CIDR；下載時比對 md5、少於 3000 筆不用；網段真的變了才寫 `/etc/kmvpn/cn_ip.txt`（省 flash 寫入）；與套件內建清單比較日期，用新的（內建清單沒有日期，視為最舊）。上次檢查結果存在 `/var/run/kmvpn/cnip.json`（RAM），所以開機後第一次一定會下載。
- User-Agent 用 `kmvpn/<版本>`（APNIC 對 `Go-http-client` 回 429）。
- 只在用到清單時（智能模式或 DNS 分流）檢查：啟動 2 分鐘後一次、之後每 24 小時、失敗 6 小時後重試；也可 `kmvpn cnip update` 或 LuCI「立即更新」。
- 下載用 `SO_BINDTODEVICE` 綁 WAN 介面（APNIC 在澳洲，走 VPN 不通）。
- 套用不重連：路由只加減差異，kill switch 的 nft set 在同一個交易內替換。`kmvpn cnip update` 經 procd 送 SIGHUP 通知執行中的 kmvpn。
- UCI `cn_update`（預設 1）、`cn_update_url`（預設 APNIC）。

### D4f. LuCI（2026-12-15、12-17）

- **線路清單三層**（比照 Android `PreferenceUtil.getLocalLines`）：套件內建 `/usr/share/kmvpn/lines.json`（`scripts/update-lines.sh` 以 `Account=0` 抓 `/Member/GetLines`，CI 每次重抓；**不用 App 的 `local_line_config`**，使用者決定）→ 快取 `/etc/kmvpn/lines.json`（內容變了才寫）→ 頁面打開後背景更新、直接換選單。沒登入也能抓。「重新載入線路」按鈕保留（使用者要求），放在選單右側。
- **一個線路選單，依國家分組**：每個國家底下列出它的線路（2026-12-22 使用者要求，取代 12-21 的「國家線路」「指定線路」兩段；App 是「分組／線路／分組與線路」切換，內容相同）。展開時國家列有國旗和「任一線路」，線路縮排、只顯示線路名稱；收起時顯示「國旗 國家 線路名」。國家列（國家線路）也能選：`server_id=0`，伺服器交給 API。指定線路：列出每台伺服器，存成 `line_id` + `server_id`，CheckAvailable 帶 `LineServerId`，候選清單只留那一台，不退回整條線路（同 iOS `filteredServers`、Android `KmVpnService`）。
  - 名稱：伺服器名稱空白（null 或空字串）時顯示「線路N」；iOS 只處理 null，空字串會只剩線路名。中英文名稱互相 fallback（iOS 不會）。
  - 指定的伺服器不在 CheckAvailable 清單：顯示「當前線路繁忙，請嘗試其它線路」並停止（kill switch 放開）。**與 App 不同**：App 停止後不重試（例外：iOS tunnel 已登入過時會立刻重打 API，無延遲無上限，不照抄）；路由器旁沒人，照帳號錯誤的方式每 10 分鐘重試。
  - 線路清單更新後指定的伺服器不見了：從 API 抓到新清單後，選單改選同一條線路的國家線路，存檔時寫回 `server_id=0`；頁面先畫的已存／內建清單可能過舊，不做這個判斷，抓取失敗也不改（同 iOS `Subjects`、Android `HomePageViewModel`）。12-15 曾以「App 沒有伺服器選單」為由拿掉並在安裝時清成 0，那是誤判，已還原。
- 國旗：取自 App 的 `*_flag_img.png`，縮成 40×40、64 色，約 56KB。不用 emoji（Windows 的 Chrome/Edge 不顯示）。選單改用 `ui.Dropdown` 才放得了圖。
- 語言：LuCI 標準 i18n，原文英文，繁中在 `po/zh_Hant/kmvpn.po`，建置時用 `tools/po2lmo`（Go 版，輸出與 luci-base 相同）編譯。安裝時把「正體中文」加進語言清單。kmvpn 自己產生的訊息仍是中文。
- 基本設定只留帳號、線路、模式（2026-12-17 使用者決定）；其他（清單更新、NTP、kill switch、強制 DNS、IPv6、DNS 模式）都在進階設定。DNS 放進階的理由：App 沒有 DNS 選項、跟著模式走，路由器預設「自動」效果相同。
- 更新相關的設定獨立成第三個「更新」tab（2026-12-22 使用者決定，原本在進階設定最下方的「更新來源」）：版本與刷新／更新按鈕、自動更新、更新時間、更新來源網址、更新來源 token，版本排最上面。設定仍存在 `kmvpn_feed`（選項名稱不變，舊設定照用），改了不重啟 VPN。
- 「回報版本」排在「用戶端類型」下面（使用者決定）。
- 訊號格：比照 App，展開選單時 `kmvpn lines -ping` 量每台伺服器（UDP 測速最多 2 次、各 2 秒，沒回應改量 TCP 連線），每條線路取最快，指定線路顯示該台（鍵 `s<LineServerId>`）；分級同 App（≤100ms 4 格、≤300 3 格、≤500 2 格、≤2000 1 格、其餘打叉）。量測綁 WAN 介面。

### D4g. 支援 OpenWrt 19.07（nft 0.9.2）（2026-12-22）

- Linksys MBE70（19.07，nft 0.9.2）上 kill switch、強制區網 DNS、IPv6 阻擋、NTP 直連都沒生效，log 是 `nft: Could not open file "/dev/stdin"`：kmvpn 用 `nft -f -` 從 stdin 載入，nft 會去開 `/dev/stdin`，19.07 沒有這個檔。改成先寫進暫存檔（`/tmp/kmvpn-*.nft`，RAM）再 `nft -f <檔案>`，載入完就刪。`scripts/soak.sh` 在路由器上的那段也改成檔案。
- 規則語法以 nft 0.9.2 為準：強制區網 DNS 原本用 `meta l4proto { tcp, udp } th dport 53`，`th` 可能比 0.9.2 新，改成 udp、tcp 各一條。其他（命名 priority 加減、`!= { }`、interval set 的 `auto-merge`、`ct direction`、`reject with icmp(v6) type`、`masquerade`、`type route`）0.9.2 都能載。
- CI 新增 `nft-0-9-2` job：從 netfilter.org 編 libnftnl 1.1.4 + nftables 0.9.2，在 network namespace 載入每一組規則（含 NTP 表），再用它跑 `scripts/test-guard-netns.sh`。限制：runner 是新核心，19.07 的 4.14 核心與所需 kmod-nft-* 模組沒有驗到；19.07 的防火牆是 iptables（fw3），nft 的 nat 鏈（DNS 轉向、NTP masquerade）能否和它並存也只能在路由器上確認。

### D4h. 核心跑不了 nftables 規則時改用 iptables；清除硬體加速（2026-12-22）

- 起因：MBE70 換上 0.3.6 後 nft 讀得到規則，但核心拒絕：廠商核心 5.4.213 沒有 `CONFIG_NF_TABLES_SET`（匿名 set、interval set 都不能用，log 是 `No space left on device`）、沒有 `nft_chain_nat`（`type nat` 鏈 `No such file or directory`）。廠商核心不能裝 OpenWrt 的 kmod。iptables 1.8.3 + ipset 7.3 都在。
- 選後端（`firewall.go`）：啟動時用 `nft -c -f` 檢查一段規則（只檢查不載入），kmvpn 會用到的每一種都有一條：ip 與 ip6、匿名與命名 interval set、`ct direction`、兩種 reject、redirect、route 鏈、mark、masquerade（審查 12-22：原本只測匿名 set + nat，ip6 或 set 型別缺一樣時整組交易會失敗而不會改用 iptables）。過了就照舊走 nftables，內容完全不變；沒過或沒有 nft 就改用 iptables；兩邊都沒有照舊記 `NOT active`。整組切換，不分功能混用（peng 12-22 同意）：混用時兩套規則同時存在，清理和除錯都多一倍。UCI `fw_backend`（auto／nft／iptables，預設 auto）可強制指定，只放設定檔，不放頁面；其他值設定檢查會擋下（kmvpn 不啟動，log 說明）。
- iptables 規則（`guard_ipt.go`）只用自己的 chain，fw3 的不碰：
  - kill switch：filter `kmvpn_guard`，每個區網裝置一條 `-I FORWARD 1 -i <lan>`。順序：`-o kmvpn0`、`--ctdir REPLY`、私有網段、NTP（開時）、智能模式 `-m set ! --match-set kmvpn_cn dst` 放行，最後 tcp-reset／icmp-admin-prohibited。
  - 大陸清單：ipset `kmvpn_cn`（hash:net）。每次更新先填 `kmvpn_cn_new` 再 `ipset swap`，規則不會看到空清單。沒有 ipset 時智能模式的 kill switch 載入失敗，頁面紅字，不加套件相依（D2）。
  - 強制區網 DNS：nat `kmvpn_dns`（PREROUTING），先放行私有目的地，再 udp／tcp 53 REDIRECT。iptables 一條規則不能排除多個網段，所以要獨立 chain。
  - 擋 IPv6：ip6tables 同樣結構，`icmp6-adm-prohibited`。
  - NTP 直連：mangle `kmvpn_ntp_pre`／`kmvpn_ntp_out` 打 mark（`--or-mark 0x10000000`，只動這個 bit；mwan3 用 0x3f00、pbr 用 0x00ff0000，fw3 本身不用 mark），nat `kmvpn_ntp_nat` 只對帶這個 bit 的封包 MASQUERADE。policy routing 不變。mangle OUTPUT 改了 mark，核心會重新選路由（等同 nft 的 `type route`）。
  - 載入：先 `iptables-save` 看現況，算出差異，用 `iptables-restore --noflush` 一個表一次交易：先刪不要的 jump，宣告（建立或清空）chain 再填內容，最後才插 jump，不會有跳到空 chain 的時候。一個內建 chain 裡 kmvpn 的 jump 只要不是「每條各一次、全部排在最前面」（少了、重複、被 fw3 的規則擠到後面），就全部刪掉再插回第 1 條。
  - 載入失敗就換回之前載入的版本（一個表可能已經 commit、另一個失敗），所以 kmvpn 自己記的狀態（`c.guard`、頁面）和實際規則一致，10 秒檢查只維持真的載得進去的規則，不會每 10 秒重試一個裝不上的版本（審查 12-22）。
  - 載入失敗時，想要的設定記下來，每分鐘重試一次（兩個後端都是；失敗不再寫 log，第一次失敗時已記），成功就更新狀態、清掉紅字。不然只開 DNS 轉向／擋 IPv6 時，一次暫時性的失敗要等 kmvpn 重啟才會恢復。重新啟用 kill switch 或更新大陸清單失敗時，頁面和 `c.guard` 照實際還在生效的規則（例如暫停期間保留的 DNS 轉向、舊的大陸清單），不會全部顯示成關閉；帳號錯誤暫停 kill switch 時，等待重試的設定也會一起改成不啟用 kill switch（再審 12-22）。只有啟用／暫停 kill switch 和大陸清單更新的失敗會等待重試；切換模式失敗時整個切換已回滾（路由、模式），不留下要重試的新模式規則，否則一分鐘後會裝上新模式的 kill switch（例如還在全域模式卻只擋大陸），切換成功則清掉之前的失敗和紅字。大陸清單載入失敗也顯示紅字，註明舊清單仍在使用（第三輪審查 12-22）。切換模式時 kill switch 照「想要的」狀態載入：暫停（帳號錯誤）解除失敗後切換成功，新模式的 kill switch 也是解除的，不會一直擋到下次登入（第四輪審查 12-22）。
- fw3 reload：fw3 會先清規則、重建所有表，include 一定最後才跑，所以空窗沒辦法完全消除（從 fw3 清表到 include 跑完）。補回有兩層：`/usr/share/kmvpn/firewall.include`（uci-defaults 在有 fw3 的機器加 `config include`，`reload 1`）呼叫 `kmvpn fw-restore`，用 SIGUSR1 叫執行中的 kmvpn 馬上補；另外 kmvpn 每 10 秒用 `iptables-save` 檢查：jump 在不在、是不是在最前面，chain 的規則內容一不一樣（照 iptables-save 的寫法比對；若這台 iptables 的寫法不同，重載一次後仍比不上，就改成只比規則數並記一行 log，避免每 10 秒重載），不對就整組重載。補不回來時 log 只在錯誤改變時寫一次，頁面紅字顯示「規則被防火牆拿掉且補不回」，補回後恢復原本的狀態。fw3 會不會清掉別人加的 jump 要在 MBE70 上確認（TODO 7），不會的話就沒有空窗。jump 用介面名稱比對，介面晚點才 up 或重建都不用補；新增 LAN 裝置跟 nft 一樣要等 kmvpn 重啟。
- 新舊規則順序（升級、改後端）：先上新的再清舊的。兩套同時存在時封包要兩邊都通過，只會更嚴；NTP mark 重複設是同一個 bit，masquerade／REDIRECT 第一條命中就停。kmvpn 啟動時新防護裝成功（或設定本來就沒開任何防護）才清另一個後端的防護殘留；裝失敗時舊後端還擋著的就留著（審查 12-22）。設定把三項防護全關、或 NTP 直連改關時，啟動時也會清掉選中後端自己的舊規則。`kmvpn cleanup` 兩個後端都清。
- log：nft 檢查失敗時只記一行（第一個 `Error:` 加其餘幾個），不再整段貼 nft 的多行輸出（2026-12-23，MBE70 每次啟動都留一大串，看起來像故障）。
- 頁面：狀態表平常顯示「防火牆後端」（peng 12-22：平常也低調顯示）；防護、NTP 直連、硬體加速清除失敗時紅字顯示原因（以前防護失敗頁面什麼都不顯示）。
- 硬體加速（`accel.go`）：MBE70 載入了高通 ECM／NSS／SFE。ECM 等連線頭幾個封包通過防火牆後才接手，所以新連線照樣被 kill switch 擋，進 kmvpn0（TUN）的流量也不會被加速；但之前已直連 WAN 並被加速的連線，在 kmvpn 啟動、通道連上、切換模式、大陸清單更新後會繼續走 WAN 直到結束。這些時間點都寫 1 到 `/sys/kernel/debug/ecm/ecm_db/defunct_all`，讓連線回到一般路徑重新判斷；寫不進去就 `conntrack -D --src-nat --reply-dst <WAN 位址>`（只刪 masquerade 成 WAN 位址的直連連線，ECM 會跟著丟掉；走 VPN 的連線回覆位址是通道 IP，不受影響）；都失敗才紅字（peng 12-22：失敗要顯示）。MBE70 實測（2026-12-23）：ECM 加速中、約 10 MB/s 的直連下載，擋住伺服器並切到全域模式後 5 秒內從 ECM 消失、降到 0 並維持 30 秒。沒有 ECM（`/sys/module/ecm`）的路由器什麼都不做。UCI `accel_off`（預設 0，進階設定「停用硬體加速」）：kmvpn 執行期間寫 1 到 `front_end_ipv4_stop`／`front_end_ipv6_stop`，停止服務時恢復（只恢復 kmvpn 自己停掉的）。先寫 `/var/run/kmvpn/accel-stopped` 標記再停，寫不進標記就不停（否則沒人會恢復）；恢復失敗時標記留著，`kmvpn cleanup` 和下次啟動會再試（審查 12-22）。
- 測試：`kmvpn guard up|down [-ntp-wan DEV]` 只套用／移除防護（和 NTP 直連）規則，不連 VPN。CI 新增 `iptables-legacy` job：用 iptables-legacy + ipset 在 network namespace 載入每組規則（含 NTP），檢查規則內容與 iptables-save 相符、jump 被刪或被擠下去會補回，再用 `KMVPN_FW=iptables` 跑 `scripts/test-guard-netns.sh`，含重複載入、jump 被刪、chain 被清空後補回。`test-guard-netns.sh` 兩個後端都多一段 NTP 直連的封包測試：連線中區網和路由器自己的 NTP 走 WAN（mark、policy route、masquerade），其他 UDP 仍走 VPN；測試用的 UDP 伺服器改成綁各自的位址，回覆的來源才對得上 NAT。驗不到：MBE70 的廠商核心、真的 fw3 reload、ECM 的實際行為（TODO 7）。

### D5. 程式碼放在 GitHub private repo

- `p84183/km-openwrt`：private。

### D6. 自建更新來源（feed）放在另一個 private repo（2026-12-14）

- 使用者決定 feed 維持私有：`v*` tag 時 CI 把套件推到 private repo `p84183/km-openwrt-feed`（每次整個覆蓋），路由器用只能讀這個 repo 的 fine-grained token 下載。不公開是因為程式內含 API 位址與協定；代價是 token 到期要換。
- 由 `kmvpn feed sync` 帶 `Authorization` 下載再交給 apk/opkg，不把網址寫進套件來源：opkg 的 uclient-fetch 只在 401 後送帳密，GitHub 對私有 repo 回 404。
- 來源網址與 token 在獨立的 `/etc/config/kmvpn_feed`，可隨時換。
- opkg 索引用 usign 簽章（`tools/opkgfeed`），公鑰裝到 `/etc/opkg/keys/`。細節見 [FEED.md](FEED.md)。
- 2026-12-21 使用者決定的 LuCI 更新介面：進頁面自動檢查；「刷新」「更新」兩個按鈕，feed 版本比目前新才算有新版、才能按更新（依 build.sh 的版本格式比大小；看不懂的格式只要不同就算），自動更新也一樣，比目前舊不裝（`kmvpn-upgrade -f` 才會裝）；「上次更新」只記真的安裝過的結果，已是最新版不覆蓋（2026-12-21 使用者決定），按下先確認（提醒 VPN 會斷幾秒），在背景安裝（`kmvpn-upgrade start`，不受 rpcd reload 影響），完成後自動重新整理；顯示上次檢查的時間與結果。自動更新可勾選，預設不勾，時間預設 03:00（路由器時區；新安裝 12-22 改成預設開、04:00，見 D6f），旁邊註明 VPN 會斷幾秒；用 cron 執行；安裝失敗時重新啟用並啟動 VPN、重新 start `kmvpn-feed`（補回 cron 排程和 procd 的設定變更 trigger；postinst 也是 start 而不只 enable，否則裝完不重開機時在 LuCI 改自動更新不會生效）（24.10 的 opkg 會先跑舊版 prerm 停掉服務並移除排程，失敗也不會復原），隔天再試。
- 2026-12-21 使用者決定：**更新期間 kill switch 繼續封鎖**，寧可區網斷網幾秒也不漏。做法：apk/opkg 執行前留下關機用的 `/var/run/kmvpn/shutdown` 標記，舊 kmvpn 停止與 `kmvpn cleanup` 都不解除封鎖。標記由**新 kmvpn 在 Go 裡**刪：取得 owner、重新封鎖並把 DNS 指回轉發器之後才刪（`takeOver`）；init script 啟動時不再刪（只在 `enabled=0` 時刪），因為 25.12 的 postinst restart 時舊 kmvpn 可能還在結束，標記太早刪會讓它拆掉封鎖。裝完後 `kmvpn-upgrade` 最多等 120 秒讓新 kmvpn 刪標記；逾時就自己刪，若沒有 owner 的 kmvpn 在跑（安裝失敗又起不來）就解除封鎖並還原 DNS，避免區網一直斷網。`/usr/bin/kmvpn` 不在時直接刪 nft 表、移除 dnsmasq 設定。更新程式在封鎖期間被中斷時，下次檢查（`fix_interrupted`）或下次安裝開始前也用同樣方式處理。`block_on_crash=0` 時，新 kmvpn 在接手前當掉，`run-unguarded.sh` 看到標記也不解除，交給 procd 重啟或上面的逾時處理。
- 「更新」tab 的英文標題用 `KM VPN updates`，不用 `Updates`（2026-12-23）：LuCI 把同一語言的翻譯檔合成一張表，25.12 系統軟體管理頁也有 `Updates`（繁中翻成「可升级」），會蓋過我們的「更新」。

### D6b. 只裝 LuCI 套件，由頁面下載 kmvpn 主程式（2026-12-21）

- 使用者要的流程：先裝一個很小、不分架構的 `luci-app-kmvpn`，打開後填 token，依路由器架構從 feed 下載 kmvpn 並安裝。代價：第一次安裝多一步填 token，裝好之前 VPN 不能用；簽章公鑰也要包在 LuCI 套件裡。
- `luci-app-kmvpn` 不再相依 `kmvpn`；選單不再要求 `/etc/config/kmvpn`。沒有 `/usr/bin/kmvpn` 時頁面只顯示安裝畫面。
- **由瀏覽器下載**：feed 是私有的，要送 `Authorization` 標頭，路由器預設的 uclient-fetch 做不到（見 D6），kmvpn 本身又還沒裝。所以頁面在瀏覽器裡帶 token 向 GitHub API 下載（GitHub API 允許跨來源請求），再經 LuCI 的 cgi-upload 傳到路由器 `/tmp/kmvpn-setup/`。不加裝 curl 等套件。
- 路由器端 `/usr/libexec/kmvpn-setup` 檢查後安裝，跟 kmvpn-upgrade 同樣的檢查：每個檔案比對 `files.txt` 的 SHA256；opkg 用套件內的 usign 公鑰（`/usr/share/kmvpn-setup/keys/`）驗 `Packages` 再比對每個 `.ipk`；apk 先把公鑰放進 `/etc/apk/keys/km-openwrt.pem`（沒有時才放，不屬於任何套件，見 D6c），由 apk 驗簽章。依賴套件不在時先 `opkg update`／`apk update`。在背景安裝，頁面輪詢結果，完成後重新整理。feed 上的 `luci-app-kmvpn` 也一起裝，讓兩者版本一致。
- 架構對應 `DISTRIB_ARCH`：`mipsel_*`、`mips_*`、`aarch64_*`、`x86_64`、`i386_*`、`arm_cortex-a*` → armv7、`arm_arm926ej-s`／`xscale`／`arm1176jzf-s`／`mpcore` → armv5；其他（含 ARMv4 的 `arm_fa526`、riscv64、mips64）顯示不支援。
- token 存進 `/etc/config/kmvpn_feed`（不存在就先建立），之後 kmvpn-upgrade 沿用。
- 2026-12-22：頁面不再用 rpcd 的 `uci set`/`uci commit` 存 token 和網址，改成上傳 `/tmp/kmvpn-setup/feed.json`，由 `kmvpn-setup start` 用 uci 指令寫入後刪除（下載成功後才寫，同前）。原因：LuCI 各版（19.07 到 master）的 ACL 都只開 ubus `uci` 的 add/apply/confirm/delete/order/rename/set，沒有 `commit`（LuCI 自己走 apply 流程），uhttpd 在 ACL 這層就回 -32002 Access denied，所以安裝頁填了 token 一定失敗（留空用內建 token 時不寫設定，才沒發現）；MBE70 實際遇到。不在 ACL 加 `commit`：rpcd 在 apply 等待確認期間也會拒絕 commit。寫入時 token 不放在指令參數（`jshn -R` 讀檔、`uci batch` 從 stdin），先檢查暫存的值再 commit（`uci batch` 有指令失敗也回 0），不符就還原並在安裝前停下。命令列已有未提交的 `kmvpn_feed` 變更時拒絕寫入（提示先 commit 或 revert），不碰別人的暫存；LuCI 的暫存在 rpcd 各 session 的目錄，不受影響。已知限制：檢查到 commit 之間若有人同時用命令列改 `kmvpn_feed`，會一起被提交或還原。
- 2026-12-21 使用者決定**把 token 內建進 LuCI 套件**，只裝 UI 就好：tag 建置時 CI 從 secret `FEED_TOKEN` 注入 `/usr/share/kmvpn-setup/feed-token`，內建 token 不寫進設定檔、也不顯示：安裝頁面和進階設定的 token 欄留空（預設網址）就用內建的，填了就用填的，自訂網址用填的那個。代價：套件等同密鑰，拿到的人能抽出 token 下載 feed binary（D6 不公開的理由就只剩不外流），所以用專門的唯讀 token、PR／main 建置不包、套件不外流；token 到期前要換 secret 並推新 tag，路由器更新 LuCI 套件後自動用新 token。簽章私鑰永遠不包，公鑰本來就在套件裡；25.12 第一次裝 UI 套件仍要先放公鑰或 `--allow-untrusted`，內建公鑰驗不了套件自己。

### D6c. 套件自帶的 apk 公鑰改名（2026-12-22）

- 問題：kmvpn 0.3.5 以前的 apk 套件自帶 `/etc/apk/keys/km-openwrt.pem`，跟 README 要使用者手動放的公鑰同名。apk 安裝時把手動放的檔案收編成套件的檔案，`apk del kmvpn` 就一起刪掉，之後裝 `luci-app-kmvpn`（或再裝 kmvpn）出現 `UNTRUSTED signature`。`scripts/test-apk-keys.sh` 用 SDK 的 apk 在暫存 root 重現：手動放公鑰 → 裝舊版 → 移除 → 公鑰不見、下一個套件 UNTRUSTED。安裝時 apk 直接蓋過手動放的同名檔，不報衝突（TODO 裡 25.12 公鑰衝突那一項的答案）；`luci-app-kmvpn` 的 kmvpn-setup 先放的公鑰也一樣被收編。
- 做法：套件改帶 `/etc/apk/keys/km-openwrt-kmvpn.pem`（apk v3 依公鑰本身比對簽章，檔名不影響）。postinst 在 apk 系統上，`km-openwrt.pem` 不存在時從套件那份複製一份，這份不屬於任何套件，移除 kmvpn 也留著。
- 舊版升級：從 0.3.5 升上來時 apk 會刪掉舊版擁有的 `km-openwrt.pem`（新版沒有這個檔），postinst（post-upgrade 也跑）再補回來，所以升級後移除 kmvpn 也不會 UNTRUSTED。已經在舊版移除過、公鑰被刪的路由器，要照 README 再放一次公鑰。
- 代價：移除 kmvpn 後路由器仍信任我們的公鑰，跟 README 手動放公鑰、kmvpn-setup 先放公鑰的結果一樣。CI 每次跑 `scripts/test-apk-keys.sh`（舊版行為、新版、只用 `--allow-untrusted` 安裝、舊版升新版四種情況）。

### D6d. 更新來源 token 欄位不讓瀏覽器自動填入（2026-12-22）

- 使用者發現進階設定「更新來源」的 token 好像被預填。程式不會預填：`/etc/config/kmvpn_feed` 的 token 預設是空的，內建 token 只在下載時讀出、不寫進設定也不顯示（D6b）。原因是 LuCI 的密碼欄（`password = true`）沒有設定 `autocomplete`，瀏覽器或密碼管理器會把存過的登入密碼（例如路由器 root 密碼）填進去，前面的「網址」欄被當成帳號欄；這時按儲存，填入的值就存成 feed token，之後更新改用它而不是內建 token，下載失敗。
- 做法：更新來源 token 欄和安裝頁的 token 欄設 `autocomplete="new-password"`（另加 LastPass、1Password 的忽略屬性）。已經被存進去的值要清掉：`uci delete kmvpn_feed.feed.token; uci commit kmvpn_feed`，或在頁面清空 token 欄後儲存。沒在真的瀏覽器加密碼管理器上驗證；基本設定的帳號密碼／token 欄沒有改。

### D6e. LuCI 套件 postinst 改 `rpcd reload`，更新後不用重新登入（2026-12-22）

- 問題：`luci-app-kmvpn` 的 postinst 原本跑 `/etc/init.d/rpcd restart`，rpcd 重啟清掉所有 ubus session，每次更新 UI（正常更新流程兩個套件一起裝）使用者就被踢出 LuCI 要重新登入。
- 做法：改成官方 `luci.mk` 預設 postinst 的寫法，清 `/tmp/luci-indexcache*`、`/tmp/luci-modulecache` 後 `/etc/init.d/rpcd reload`。reload 送 SIGHUP，rpcd 把 session freeze 到 `/var/run/rpcd/sessions/` 後 re-exec 自己、再 thaw 還原，session id 不變；還原時用目前的 `acl.d` 重算權限，所以新 ACL 對已登入的 session 直接生效，選單靠清 indexcache 更新。19.07 的 rpcd 原始碼也是同樣機制。
- 代價：re-exec 瞬間（毫秒級）進行中的 ubus 請求可能失敗一次；頁面的 `waitUpgrade`／`waitSetup` 輪詢本來就會容忍讀取失敗、2 秒後重試。廠商 19.07 韌體的 rpcd 是否原版行為、實機更新後真的不重登，尚未實測（見 TODO）。

### D6f. 自動更新新安裝預設開啟，04:00（2026-12-22）

- 使用者決定：新安裝自動更新預設開、時間 04:00（路由器時區）；已安裝的維持原設定，明確關閉的人升級後不能被打開。理由：更新常是防護修復，不更新等於沒修；代價是半夜更新那幾秒 VPN 斷線、kill switch 期間區網沒網路，安裝頁和更新 tab 都寫明。
- 區分新舊安裝不能只改套件內建的 `/etc/config/kmvpn_feed` 預設值：它是 conffile，升級時使用者沒改過的副本會被新版檔案取代（opkg／apk 都是），原本預設關閉、沒動過的人就會被默默打開。做法：kmvpn 套件新增 `preinst`（ipk 的 preinst、apk 的 pre-install／pre-upgrade），解包前記錄 config 是否已存在與 `auto_upgrade`／`upgrade_time` 的原值（含「選項不存在」）到 `/etc/kmvpn-feed-prev`（寫不進去時備援 `/tmp/kmvpn-feed-prev`，皆以 noclobber 建立、0600，不跟隨預置 symlink）；postinst 依記錄還原原值，全新安裝（config 不存在）才寫 `auto_upgrade=1`、`upgrade_time=04:00`，之後 `kmvpn-feed` start 依設定產生 cron。記錄失敗 fail-closed：preinst 非零退出——opkg 與 apk pre-install 會中止安裝，apk pre-upgrade 失敗只標 broken 且升級照常進行，所以 postinst 在升級（有舊版號參數）卻沒有有效記錄時強制關閉自動更新並印警告，絕不默默打開；uci 解析錯誤也算記錄失敗，不記成「選項不存在」。全新安裝沒有記錄時 postinst 不改任何設定（套件預設本來就是開）。只裝 LuCI 的流程：`kmvpn-setup prepare` 第一次建立 `feed` section 時就寫入預設值，已有 section 不動；安裝頁明寫預設開啟與斷線代價。
- 沒有改「選項不存在」時的 fallback（`kmvpn-upgrade` 與 LuCI 欄位預設仍是關閉／03:00）：舊版 LuCI 安裝流程建立的 config 沒有這兩個選項，有效行為是關閉，改 fallback 等於替這些既有使用者打開。新安裝一律有明確寫入的值，不靠 fallback。
- 驗證：`scripts/test-auto-update-default.sh`（CI）用 stub uci 跑真的 preinst 與 postinst 段落：全新安裝得到 1／04:00、既有關閉（0／03:00）與自訂時間升級後不變、選項不存在的既有 config 不被補上、cron 產生 04:00 排程、記錄寫不進去時 preinst 失敗（新裝與既有皆然）、備援 marker、symlink 不跟隨、config 無法解析時失敗、升級無有效記錄時強制關閉、殘留 marker 在早期失敗時被清掉不誤用、commit/set 失敗真跑 postinst 尾段驗 exit 1、停用 kmvpn-feed、記錄標記 retrying，之後模擬重開機（delta 消失、config 回到套件預設 1）再重裝仍還原原值；CI 另斷言實際 dist ipk 的 control 含 preinst、apk 的 pre-install／pre-upgrade 是記錄腳本。preinst 開頭先清掉兩個 marker 路徑（清不掉就失敗）、寫入成功後清掉另一路徑，避免上次安裝殘留的記錄在早期記錄失敗時被 postinst 誤用；postinst 的 uci set/commit 失敗不忽略——commit 重試一次，仍失敗就把記錄原地標記 `state=retrying`（同長度覆寫，不需新配置空間）、停用 kmvpn-feed 並讓安裝失敗。retrying 記錄是待還原狀態：preinst 重裝時保留它而不是清掉後依磁碟上已回到套件預設的 config 重新記錄，`kmvpn-upgrade` 在它存在期間一律把自動更新當關閉（手動 enable kmvpn-feed 也排不了 cron）；恢復步驟是修好儲存問題後重裝 kmvpn 套件完成還原，不能只手動 enable。損壞的 retrying 記錄 preinst 不清、直接失敗，postinst 升級路徑強制關閉。opkg 升級中止時 preinst 無條件 enable+start 兩個服務：舊 prerm 已先 disable、preinst 無從得知使用者原本是否刻意停用，中止的升級可能把刻意停用的服務打開，這是取捨——升級失敗後 VPN 停著更糟。24.10 模擬（2026-12-23，OpenWrt 24.10.5 x86-64 容器、正式 0.3.5／0.3.7／0.3.8 x86_64 ipk、本機測試 feed 用測試 usign 金鑰簽）：`kmvpn-upgrade` 0.3.5 → 0.3.8 保留 kmvpn／kmvpn_feed 設定（含 token、自訂 05:30）、/etc/opkg/keys 不變、LuCI 一起更新、cron 排程不變；cron 時間到自動從 0.3.7 更新到 0.3.8；沒動過的 0.3.5 設定（0／03:00）用 opkg 直接升級後維持 0／03:00、沒有 cron；全新安裝 1／04:00 且有 04:00 cron；只裝 LuCI 後 `kmvpn-setup` 先建 1／04:00、裝完保留頁面填的網址與 token。opkg 會留下 `/etc/config/kmvpn-opkg`、`kmvpn_feed-opkg`（新版預設檔，不影響）。未實測：25.12、24.10 真機。

### D6g. CI 拆分與簽章信任 pin 公鑰（2026-12-23）

- 問題（全面 review）：CI 單一 job、`contents: write`，PR 的程式碼跟簽章 secret 在同一個 job 跑；更新驗證信任整批鑰（apk 看 `/etc/apk/keys/`、opkg `usign -P /etc/opkg/keys`），OpenWrt 官方鑰簽的套件也會被當更新裝；安裝清單不挑，feed 裡多什麼裝什麼；`VERSION`／`files.txt` 無簽章，舊的已簽套件可以冒充新版或被重播降版；安裝器的信任根（公鑰）從 feed 下載，且它沒把 `files.txt` 上傳到路由器、路由器端 script 的 checksum 比對沒轉小寫，校驗必失敗（PR #40 re-review minor）。
- CI 拆三個 job 共用 composite action（`.github/actions/build`）：PR 與 main push = plain（不傳任何 secret、未簽章、不包 feed token、checkout `persist-credentials: false`、`contents: read`，CI 另斷言套件內沒有 feed-token）；workflow_dispatch = verify（傳簽章鑰與 token 只檢查、feed token 0600 與 feed repo 可讀性照舊驗，不上傳 artifact、不發 Release、不推 feed、`contents: read`，在 tag 上 dispatch 也一樣）；`v*` tag push = release（全部 secret、簽章、Release、推 feed，唯一 `contents: write`）。發佈條件只認 tag push，dispatch 不會誤發。代價：main 的 artifact 從此是未簽章版（本來就不包 token），要簽章版就打 tag 或 dispatch 驗證。
- pin 公鑰正本是 repo 的 `key/km-openwrt.pem` 與 `key/km-openwrt.usign.pub`：每次建置（簽章或 not）都包進套件，kmvpn 套件帶 `/usr/share/kmvpn/km-openwrt-pin.pem` 與 `km-openwrt-pin.usign.pub`，LuCI 套件帶首次安裝用的那份，Release／feed 旁邊也放；有簽章私鑰時 build 檢查私鑰的公鑰半部與正本一致，不符失敗。`kmvpn-upgrade`：apk（只有 25.12 有，apk-tools v3）用 `--keys-dir` 只放 pin 公鑰逐一 `apk verify` 後才 `apk add`（add 仍用 `/etc/apk/keys/` 讓相依套件能從官方來源來，裝的是 0700 目錄裡驗過的檔案）；opkg（24.10／19.07）`usign -p` pin 公鑰驗 `Packages`。`kmvpn-setup` 用 LuCI 套件內的公鑰同樣 pin；安裝器把公鑰內嵌進執行檔（`cmd/kmvpn-installer/` 的副本，Go 測試擋與 `key/` 不一致），不再從 feed 下載信任根。換鑰流程見 FEED.md；舊版 pin 舊鑰，換鑰後要手動裝一次新版。
- 安裝清單只收 `kmvpn`／`luci-app-kmvpn`，feed 出現其他套件整批拒絕；每個套件內部名稱與版號（ipk control、apk adbdump 第一組 name/version，CI 用真的建置套件斷言這個讀法）必須等於 feed `VERSION`（apk 拼法換算）。降版／重播防護選「已安裝版號單調性」：feed 比已安裝舊的套件不裝（UI 落後時只裝 UI，不把 kmvpn 降回去，也不再 hold kill switch），加上版號一致與 pin 簽章，舊 feed 重播降不了版；`-f` 是明確覆寫。安裝器是使用者主動執行，降版維持警告後照裝。
- 附帶修安裝器：`internal/feed` Sync 把 `files.txt` 一併寫進下載目錄（安裝器上傳整個目錄，路由器端才有得驗），路由器端 script 的 `files.txt`／`Packages` checksum 比對轉小寫、檔案白名單、apk 先 pin verify；Go 測試在暫存目錄用 stub 套件管理器真跑路由器端 script（大寫 sha、兩條路徑、verify 在 add 之前）。
- 驗證：workflow YAML 與 event×ref 組合推演（PR／branch push／tag push／dispatch on branch/tag）；shell 測試（pin 參數、白名單拒絕、內部版號不符拒絕、降版跳過、uppercase checksum）；Go 測試（Sync 保留 files.txt、內嵌公鑰與 `key/` 一致、路由器端 script 模擬）；CI plain job 無 secret 仍綠、且斷言套件內部名稱／版號與 pin 公鑰存在、無 feed-token。未實機驗證：25.12 真機 `apk --keys-dir verify` 與 adbdump 讀法、upgrade 全流程（apk／opkg）、安裝器真機。

### D6h. 更新時換回被手動改過的套件檔（2026-12-23，使用者同意）

- 問題：25.12 的 apk 保護整個 `/etc`。套件自帶、被手動改過的檔案，升級時保留舊的、新版另存成 `<檔名>.apk-new`，不報錯（25.12.6 實測）。UZ801 的 `/etc/init.d/kmvpn` 因此一直停在 12-17 手動改的版本，之後腳本的修正都沒套上。opkg（19.07、24.10）只保護 conffiles，會直接覆蓋，沒有這個問題。
- 這些是我們的程式檔，不是使用者設定：`/etc/init.d/kmvpn`、`/etc/init.d/kmvpn-feed`、`/etc/uci-defaults/90-kmvpn`、`/etc/apk/keys/km-openwrt-kmvpn.pem`。kmvpn 的 postinst（apk post-upgrade 也跑）看到 `.apk-new` 就：把改過的版本複製到 `/etc/kmvpn/backup/<路徑>.<時間>`（不放 `/etc/init.d`，免得被當成服務）、用 `.apk-new` 換掉、寫 log 與 `/etc/kmvpn/replaced.json`，LuCI「更新」分頁顯示換了哪個檔、備份在哪。在 restart 之前做，所以 VPN 直接用新腳本重啟。換回公鑰時，`km-openwrt.pem` 若和套件公鑰不同也一起換（先備份），不留舊鑰同時被信任。備份檔名帶時間與 PID；備份失敗就不換（不丟手改版）。`replaced.json` 只記最近一次安裝，沒換檔的安裝會清掉。`/etc/config/kmvpn`、`kmvpn_feed`（conffiles）不碰，它們的 `.apk-new` 留著。
- 從舊版升上來那一次也有效：apk 先寫好 `.apk-new` 才跑新版的 post-upgrade（25.12.6 實測順序）。只更新 LuCI 套件不涉及這些檔；手動 `apk upgrade`、`kmvpn-upgrade`、LuCI 安裝流程都走同一個 postinst。
- 換回後 apk 資料庫的檢查碼與檔案一致，下次升級直接覆蓋（不再產生 `.apk-new`）。
- 代價：想自訂服務腳本的人每次升級都會被換回，只能從備份手動比對。
- 驗證：`scripts/test-apk-replace.sh`（CI，SDK 的 apk 在暫存 root 跑真的 postinst 片段）：改過→升級→換回、備份、使用者設定不動、replaced.json、下一次升級正常覆蓋、沒改過時不動作。未實測：真路由器（UZ801 已手動換回，要找台故意改過的再升一次）。
- 同時修正更新時間說明（D6f）：錯誤提示的範例改成 04:00，說明補「之前裝的維持原本的設定和時間」。讀不到設定時的備用值維持 03:00（kmvpn-upgrade 與 LuCI 欄位的預設值、placeholder 一致，避免頁面和實際排程不同）。

### D7. IPv6：全域模式擋住（2026-12-15）

- App 對 IPv6（2026-12-23 讀原始碼，未用手機實測）：Android 只設 IPv4、沒呼叫 `allowFamily`，依官方文件系統會擋掉 IPv6，智能、全域都擋；iOS 只設 `ipv4Settings`、沒開 `includeAllNetworks`，推論 IPv6 走原本網路、不擋。路由器：全域擋、智能不擋。
- 協定只有 IPv4（伺服器只配 IPv4，App 也只設 IPv4 路由），不做 IPv6 走 VPN（2026-12-14 使用者決定）；2026-12-15 使用者同意改為擋住。
- UCI `block_ipv6`（預設 1，只在全域生效）：
  - nft 表 `ip6 kmvpn_guard6` 擋區網往外的 IPv6（TCP reset、其他 ICMPv6 admin-prohibited），ULA、link-local、多播與路由器本身不擋。與 kill switch 一起套用，kmvpn 執行期間一直存在。
  - DNS 一律經內建轉發器（kill switch 關閉時也是），AAAA 回空。
- 智能模式不擋：非大陸網站本來就直連；大陸網域的 AAAA 已在分流 DNS 回空。
- 已知限制：智能模式斷線期間大陸網域的 AAAA 會照常回傳；DoH/DoT 拿到的 AAAA 攔不到（全域模式的防火牆仍會擋實際連線）。

### D8. 共用設定檔格式與 LuCI 匯入／匯出（2026-12-23）

- 使用者決定：LuCI 設定匯入／匯出與之後的電腦端安裝器共用同一設定檔格式，先做格式與 LuCI 端，安裝器第二步。格式定義在 [SETTINGS.md](SETTINGS.md)：JSON、`format: kmvpn-settings`、`version: 1`，欄位對應現有 UCI（`kmvpn.main` 與 `kmvpn_feed.feed` 全部 option），不發明不存在的設定。
- 產生與套用都由 kmvpn 本體做（`kmvpn settings export|import`，`internal/settingsfile`），LuCI 只負責下載／上傳與確認對話框：驗證、備份、還原只有一份實作，安裝器之後重用同一套規則。代價：只更新 LuCI、主程式還是舊版時匯入／匯出會失敗（版本判定會提示主程式有新版）。
- 秘密：匯出預設不含帳號密碼/token 與 feed token（欄位完全省略），勾選含秘密要先確認警告「檔案等同鑰匙」。匯入時秘密欄位不存在或為空 = 不動現有秘密，匯入不能清除秘密。`secrets_included: false` 卻帶秘密欄位視為格式錯誤。
- 匯入語意：欄位不存在 = 不動現有值（部分設定檔可用）；未知欄位、重複 key、型別錯誤、超範圍、控制字元、非 https 網址一律拒絕不部分套用；檔案上限 64 KiB。套用前備份兩個 UCI config 到 `/etc/kmvpn/settings-backup/`（0700/0600，只留最新），寫入、commit 或啟停服務失敗就還原備份並回到原本服務狀態。套用後重啟 kmvpn（依 `enabled` 決定跑不跑）與 kmvpn-feed（重生排程）。有未 commit 的 UCI 變更、或自動更新記錄待還原（D6f）時拒絕匯入。
- 驗證：Go 測試涵蓋匯出→匯入往返、含/不含秘密且匯入不洗掉既有秘密、損壞與惡意檔案（未知/重複欄位、型別、範圍、控制字元、超大）、commit 與服務失敗還原、未 commit 變更與待還原記錄拒絕；headless Chromium 以 LuCI stub 點匯出（含秘密警告）與匯入流程，桌面與手機寬度。未實測：真路由器匯入後服務啟停與備份還原（TODO）。

### D9. 電腦端安裝器（2026-12-23）

- 使用者決定一鍵安裝走電腦端而不是路由器端 bundle：路由器上的 script 用不了 LuCI 的瀏覽器下載路徑（D6b），bundle 就得包主程式又很快過期；電腦端安裝器每次從 feed 下載最新版。LuCI 設定匯入／匯出（D8）先做、共用格式，安裝器第二步重用：外層放路由器位址、feed token、root 密碼（選填，有寫就用、沒寫執行時輸入不回顯），`settings` 原樣交給 `kmvpn settings import`，不重寫驗證。細節見 [INSTALLER.md](INSTALLER.md)。
- Go 單一執行檔（Windows/macOS/Linux，CI 交叉編譯、隨 Release 附上）。SSH 用 `golang.org/x/crypto/ssh`（標準庫沒有 SSH client），密碼不回顯用 `golang.org/x/term`；選與既有 `x/sys` 對齊的版本，不連帶升級路由器 binary 的依賴。執行檔約 5MB，不含任何秘密（token 在使用者的設定檔裡，檔案等同鑰匙，文件警告）。
- host key 第一次記錄指紋、之後比對，不符中止；不無條件信任，因為設定含秘密。只支援 root 密碼登入（OpenWrt 預設），不做 SSH 金鑰。
- 下載與驗證比照既有流程：`internal/feed` 同步（files.txt 校驗）、路由器端再驗 checksum + apk 簽章／usign 簽章索引；公鑰內嵌在執行檔裡 pin 驗證（D6g，原本從 feed 下載），apk verify 通過後把 pin 公鑰寫到套件自帶名的 `km-openwrt-kmvpn.pem`（手放名不覆寫，換鑰後 add 不被舊鑰擋，真機未驗），opkg 一律用內嵌公鑰驗索引（全新機 `/etc/opkg/keys/` 只有官方公鑰，審查 2026-12-23）。`feed_url` 強制 https，token 不明文。安裝期間 kill switch 維持封鎖（D6），失敗還原到安裝前的服務啟停狀態（原本關閉的不打開）；status 判定帶 enabled 期望，guard／ntp／accel error 與連線逾時都非零結束。已是最新版只套用設定，重跑冪等；比 feed 新會警告降版。
- 驗證：單元測試（config 解析、架構對照、版本比較、host key 記錄／不符中止、假 remote 的偵測與套用流程）、CI 交叉編譯五個目標。未實測：真路由器 SSH 安裝（TODO）。

### D10. 支援機型與範圍（2026-12-23，使用者決定）

- 正式支援：Linksys MBE70（廠商 OpenWrt 19.07，armv7，iptables 後端）、UZ801（OpenWrt 25.12，aarch64，apk）。有新機器再加。其他架構照樣建置，但沒實機驗證。語言維持 Go（D1），不評估改 C。
- 自訂分流規則（指定網域／IP 一定走 VPN 或直連）：先不做，有需要再說。
- 與其他 VPN 的路由衝突（kmvpn 用 replace 加 `0.0.0.0/1` 等路由，會蓋掉別的 VPN 同網段路由且不還原）：不處理，除非真的同時跑別的 VPN。
