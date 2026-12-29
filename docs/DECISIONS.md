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

- 預設以 Android（ClientType=2）登入，LuCI 進階設定可改。2026-12-15 在 UZ801 實測 OpenWrt 專屬的 7：API 接受，但深圳、香港 VPN 伺服器 LOGIN 回 result 2，改回 2 立即成功，使用者決定維持 2。升級不改既有的 `client_type`。
- 登入用帳號 + 密碼（`/Member/Login` 換 token），或直接填 token。
- 模式：全域、智能（只有大陸 IP 走 VPN，只有大陸線路生效）。
- **智能模式只在大陸線路分流**（2026-12-17）：比照 Android `BaseFragment.startVpnConnectService`、iOS `isChina()`，線路 `LineImage` 是 `CN` 才分流，其他線路的路由、DNS、kill switch、IPv6 封鎖都照全域；清單裡找不到線路時照使用者選的。每次連線前向 API 取最新清單核對（取不到用已存的），旗幟變了就在同一個程序內切換模式。LuCI「模式」顯示實際生效的模式。
- **只改模式不重啟**（2026-12-17）：init script 把模式以外的設定算成雜湊交給 procd，只有模式變時送 SIGHUP。切換順序：加新路由 → 換 kill switch 規則 → 換 DNS 並清 dnsmasq 快取 → 刪舊路由，中途不外洩。任一步失敗就退回原模式，每 5 秒重試，3 次失敗在 LuCI 顯示。
- **SHOULD_CHANGE_SERVER**：關掉目前連線，立即重新呼叫 CheckAvailable（kill switch 不放開）。`Identity` 固定送 1：App 只在使用者按連線時加 1，kmvpn 啟動一次等於按一次。模擬伺服器測過（TESTING.md「換線與指定線路」），真實伺服器送出的情況未實測。
- 大陸 IP 清單用 `scripts/gen-cn-ip.sh` 從 APNIC 產生，不複製 App 的檔案。
- LAN 流量經防火牆區域 `kmvpn`（綁 `kmvpn0`、masquerade、MSS clamping）轉出。
- **MTU 維持 1400，跟 App 一樣**（2026-12-24）：深圳線路 API 回直連 IP（不經代理）時，通道內大於約 1250 的封包被丟，全域模式檢查更新 TLS 逾時；走代理、香港、MBE70 都過得了 1400，直連重現不了、上限也不精確，App 會遇到同樣的事，所以請伺服器端查。臨時可在 LuCI「進階」改 MTU（最低 1228，QUIC 需要）。2026-12-28 重測更正：直連不是只丟大封包，而是各大小都掉約 15–40%（代理 1–5%），通道外 ping 該 IP 也掉 5–14%，問題在這個入口，與 MTU 無關，MTU 照舊 1400。

### D4b. API 網域（2026-10-21）

- 預設只用 `https://kmvpn.net`，LuCI 可改。
- 「備援網域」（預設關）：連不上時依 App 方式試每月的 `*.xyz` 網域，最後再試 kmvpn.net。

### D4c. NTP 不走 VPN（2026-12-09，預設開）

- 路由器多半沒有電池時鐘，開機時間不對會讓 HTTPS 登入失敗；VPN 伺服器只放行大陸流量，國外 NTP 經 VPN 可能不通。
- UCI `ntp_direct`（預設 1，舊設定檔沒有也視為 1）。VPN 連上時：nft 表 `ip kmvpn_ntp` 把 UDP 123、非私有目的地的封包標 fwmark `0x10000000`（避開 mwan3、pbr），policy rule（priority 7123）送到只有 WAN 預設路由的 table 7123，出 WAN 時 masquerade。斷線時清掉。

### D4d. Kill switch 與 DNS 防漏（2026-12-14，預設開）

- UCI `kill_switch`（預設 1）。kmvpn 執行期間都生效（帳號錯誤、從沒連上時暫停，見下表），停止服務才解除。只擋區網轉送，路由器自己的連線不擋。
  - 全域：區網 → 非私有位址、出口不是 `kmvpn0` 一律 reject。
  - 智能：只擋大陸 IP。
  - 例外：私有位址、回覆方向（port forward 不受影響）、NTP（`ntp_direct` 開時）。
  - TCP 回 reset、其他回 ICMP admin-prohibited，讓裝置立刻失敗而不是逾時。
- 做法：nft 表 `ip kmvpn_guard`（priority filter - 1），啟動時建立、結束時刪除，重連不動防火牆，fw4 reload 不影響。區網裝置用 `fw4 -q zone lan`，退回 `network.lan.device`、`br-lan`。iptables 後端見 D4h。
- DNS：開 kill switch 時 dnsmasq 全程轉給內建轉發器（127.0.0.1:53535），斷線期間改問境外 DNS（`foreign_dns`，預設 8.8.8.8），不回到 ISP 的 DNS。不能直接讓 DNS 失敗，因為路由器自己查 API 網域也靠它。
- 強制區網 DNS：UCI `dns_redirect`（預設 0），把區網往外部 53 埠的查詢轉到路由器。預設關，因為會改變裝置行為；DoH/DoT 攔不到。
- 清理：`service_stopped` 執行 `kmvpn cleanup`。`/var/run/kmvpn/owner.pid` 避免舊程序刪掉新程序的規則。停止時先還原 DNS，最後才解除封鎖；procd `term_timeout` 90 秒（D11 關機預算）；hook 最多 30 秒（逾時殺整個 process group）。
- 開機：啟動順序 21（防火牆 19、網路 20 之後）。hook 重啟 dnsmasq 後等它有回應（最多 10 秒）再登入。關機時 `shutdown()` 留下標記，kmvpn 登出但不解除封鎖。
- token 被拒（LOGIN result 2）：用密碼重新取一次 token，再被拒才算帳號錯誤。App 會直接停止；路由器旁沒人，所以多試一次。只填 token 時直接停止。
- 與 App 對照（依原始碼）：

  | 情況 | Android | iOS | 路由器 |
  |---|---|---|---|
  | 連上過後斷線 | 無限重試，重連時流量走一般網路 | 無限重試，流量被擋 | 無限重試，擋住 |
  | 帳號錯誤（到期、停用、裝置數上限等） | 顯示原因並停止 | 顯示原因並停止 | 暫停 kill switch、還原 DNS（強制區網 DNS 不受影響）、顯示原因；每 10 分鐘重試，成功後恢復（2026-12-15 使用者決定） |
  | 啟動後一直沒連上 | 試一輪就停止 | 試一輪就停止 | 手動啟動：第一次失敗（約 6 秒）就暫停 kill switch 直到第一次連上（2026-12-23 使用者決定保留）；開機：寬限 2 分鐘。都在背景重試（2 秒到 1 分鐘） |
  | 開機 | 不自動連 | On Demand 自動連 | 自動連，防火牆之後就擋 |
  | 程式當掉 | 系統重啟服務，期間不擋 | On Demand 重啟，期間不擋 | procd 5 秒後重啟；預設期間仍擋，`block_on_crash=0` 時不擋 |
  | 使用者手動停止 | 不擋 | 不擋 | 不擋 |

- 已知空窗：reload 沒有；手動 restart 不到 1 秒。
- 預設開啟的理由：這是 VPN 使用者預期的行為。代價是 VPN 長時間連不上時全域模式區網沒網路，LuCI 顯示「封鎖中」。

### D4e. 大陸 IP 清單線上更新（2026-12-15，預設開）

- 比照 App（`RouteTableManager.processRemoteWebData`）：先抓 `delegated-apnic-latest.md5`，變了才下載，取 `CN|ipv4`。
- 與 App 不同：非 2 次方的筆數正確拆成多個 CIDR；下載時比對 md5、少於 3000 筆不用；網段真的變了才寫 `/etc/kmvpn/cn_ip.txt`（省 flash 寫入）；與套件內建清單比較日期，用新的（內建清單沒有日期，視為最舊）。上次檢查結果存在 `/var/run/kmvpn/cnip.json`（RAM），所以開機後第一次一定會下載。
- User-Agent 用 `kmvpn/<版本>`（APNIC 對 `Go-http-client` 回 429）。
- 只在用到清單時（智能模式或 DNS 分流）檢查：啟動 2 分鐘後一次、之後每 24 小時、失敗 6 小時後重試；也可 `kmvpn cnip update` 或 LuCI「立即更新」。
- 下載用 `SO_BINDTODEVICE` 綁 WAN 介面（APNIC 在澳洲，走 VPN 不通）。
- 套用不重連：路由只加減差異，kill switch 的 nft set 在同一個交易內替換。`kmvpn cnip update` 經 procd 送 SIGHUP 通知執行中的 kmvpn。
- UCI `cn_update`（預設 1）、`cn_update_url`（預設 APNIC）。

### D4f. LuCI（2026-12-15、12-17）

- **線路清單三層**（比照 Android `PreferenceUtil.getLocalLines`）：套件內建 `/usr/share/kmvpn/lines.json`（`scripts/update-lines.sh` 以 `Account=0` 抓 `/Member/GetLines`，CI 每次重抓，不用 App 的 `local_line_config`）→ 快取 `/etc/kmvpn/lines.json`（內容變了才寫）→ 頁面打開後背景更新。沒登入也能抓。「重新載入線路」按鈕放在選單右側（使用者要求）。
- **一個線路選單，依國家分組**（2026-12-22 使用者要求）：國家列有國旗和「任一線路」，底下的線路縮排；收起時顯示「國旗 國家 線路名」。
  - 選國家：`server_id=0`，伺服器交給 API。
  - 選線路：存成 `line_id` + `server_id`，CheckAvailable 帶 `LineServerId`，只連那一台，不退回整條線路（同 iOS `filteredServers`、Android `KmVpnService`）。
  - 伺服器名稱空白時顯示「線路N」；中英文名稱互相 fallback。
  - 指定的伺服器不在 CheckAvailable 清單：顯示「當前線路繁忙，請嘗試其它線路」並停止（kill switch 放開）。App 停止後不重試；路由器旁沒人，照帳號錯誤每 10 分鐘重試。
  - 從 API 抓到的新清單裡指定的伺服器不見了：改選同一條線路的國家列，存檔時寫回 `server_id=0`。抓取失敗或只有舊清單時不改（同 iOS `Subjects`、Android `HomePageViewModel`）。
- 狀態區塊的訊息（伺服器回的登入錯誤、帳號狀態、伺服器名稱、防護錯誤）一律當文字顯示：LuCI 的 `E()` 收到單一字串會當 HTML，伺服器訊息帶 `<img onerror>` 會在管理頁面執行（2026-12-24 25.12 容器實測，修正後顯示成文字）。
- 國旗：取自 App 的 `*_flag_img.png`，縮成 40×40、64 色，約 56KB。不用 emoji（Windows 的 Chrome/Edge 不顯示），所以選單用 `ui.Dropdown`。
- 語言：LuCI 標準 i18n，原文英文，繁中在 `po/zh_Hant/kmvpn.po`，用 `tools/po2lmo` 編譯。安裝時把「正體中文」加進語言清單。kmvpn 自己產生的訊息是中文。英文 msgid 避開系統也有的通用字：LuCI 把同語言的翻譯檔合成一張表，別的套件的翻譯可能蓋過我們的（25.12 的「Updates」被翻成「可升级」，所以 tab 標題用 `KM VPN updates`，2026-12-23）。
- 三個 tab（使用者決定）：
  - 基本設定：帳號、線路、模式。
  - 進階設定：清單更新、NTP、kill switch、強制 DNS、IPv6、DNS 模式（App 沒有 DNS 選項，預設「自動」效果相同）等；「回報版本」在「用戶端類型」下面。
  - 更新（2026-12-22）：版本與刷新／更新按鈕、自動更新、更新時間、來源網址、token。設定存在 `kmvpn_feed`，改了不重啟 VPN。
- 訊號格：比照 App，展開選單時 `kmvpn lines -ping` 量每台伺服器（UDP 測速最多 2 次、各 2 秒，沒回應改量 TCP 連線，綁 WAN 介面），每條線路取最快。分級同 App：≤100ms 4 格、≤300 3 格、≤500 2 格、≤2000 1 格、其餘打叉。

### D4g. 支援 OpenWrt 19.07（nft 0.9.2）（2026-12-22）

- MBE70（19.07）上防護規則都沒生效：`nft -f -` 會去開 `/dev/stdin`，19.07 沒有這個檔。改成先寫進 `/tmp/kmvpn-*.nft` 再 `nft -f <檔案>`，載入完就刪。
- 規則語法以 nft 0.9.2 為準：強制區網 DNS 的 `th dport` 可能比 0.9.2 新，改成 udp、tcp 各一條；其他語法 0.9.2 都能載。
- CI `nft-0-9-2` job：編 libnftnl 1.1.4 + nftables 0.9.2，在 network namespace 載入每組規則並跑 `scripts/test-guard-netns.sh`。驗不到 19.07 的 4.14 核心與 kmod。

### D4h. 核心跑不了 nftables 規則時改用 iptables；清除硬體加速（2026-12-22）

- 起因：MBE70 廠商核心 5.4.213 沒有 `CONFIG_NF_TABLES_SET`（set 不能用）和 `nft_chain_nat`（nat 鏈不能用），也不能裝 OpenWrt 的 kmod。iptables 1.8.3 + ipset 7.3 都在。
- 選後端（`firewall.go`）：啟動時 `nft -c -f` 檢查一段規則（不載入），kmvpn 用到的每種語法都有一條。過了就照舊用 nftables；沒過或沒有 nft 就改用 iptables；兩邊都沒有就記 `NOT active`。整組切換，不分功能混用（peng 12-22），否則清理和除錯都多一倍。UCI `fw_backend`（auto／nft／iptables）可強制指定，只放設定檔。nft 檢查失敗時 log 只記一行（2026-12-23）。
- iptables 規則（`guard_ipt.go`）只用自己的 chain，不碰 fw3 的：
  - kill switch：filter `kmvpn_guard`，每個區網裝置在 FORWARD 第 1 條插 jump。放行 `-o kmvpn0`、回覆方向、私有網段、NTP，智能模式放行非大陸，最後 tcp-reset／icmp-admin-prohibited。
  - 大陸清單：ipset `kmvpn_cn`（hash:net），先填 `kmvpn_cn_new` 再 `ipset swap`，規則不會看到空清單。沒有 ipset 時智能模式 kill switch 載入失敗、頁面紅字，不加套件相依（D2）。
  - 強制區網 DNS：nat `kmvpn_dns`，先放行私有目的地，再 53 埠 REDIRECT。
  - 擋 IPv6：ip6tables 同樣結構。
  - NTP 直連：mangle 打 `0x10000000` 這個 bit（`--or-mark`，不動 mwan3、pbr 用的 bit），nat 只對帶這個 bit 的 MASQUERADE。
  - 載入：比對 `iptables-save` 算出差異，每個表一次 `iptables-restore --noflush` 交易，最後才插 jump，不會跳到空 chain。jump 少了、重複或被擠到後面，就全部刪掉再插回第 1 條。
  - 載入失敗就換回之前的版本，kmvpn 記的狀態和頁面跟實際規則一致。
- 載入失敗（兩個後端）：記下想要的設定，每分鐘重試，成功就清掉紅字。頁面照實際還在生效的規則顯示，不會全部顯示成關閉。切換模式失敗時整個切換回滾，不留待重試的新模式規則。
- fw3 reload 會清掉規則，include 最後才跑，空窗沒辦法完全消除。補回有兩層：`/usr/share/kmvpn/firewall.include` 呼叫 `kmvpn fw-restore`（SIGUSR1 叫 kmvpn 馬上補），加上每 10 秒用 `iptables-save` 檢查 jump 位置與 chain 內容，不對就整組重載。這台 iptables 的寫法比不上時改成只比規則數。補不回時頁面紅字。新增 LAN 裝置要等 kmvpn 重啟（同 nft）。
- 換後端或升級時先上新規則再清舊的：兩套並存只會更嚴。新防護裝成功才清另一個後端的殘留；裝失敗時舊的留著繼續擋。`kmvpn cleanup` 兩個後端都清。
- 頁面：狀態表平常顯示「防火牆後端」；防護、NTP 直連、硬體加速清除失敗時紅字顯示原因（peng 12-22）。
- 硬體加速（`accel.go`）：MBE70 有高通 ECM／NSS／SFE。新連線照樣被 kill switch 擋，但之前已直連 WAN 並被加速的連線會繼續走 WAN。所以在 kmvpn 啟動、通道連上、切換模式、大陸清單更新時寫 1 到 `/sys/kernel/debug/ecm/ecm_db/defunct_all`；寫不進去就 `conntrack -D --src-nat --reply-dst <WAN 位址>`（只刪直連 WAN 的連線）；都失敗才紅字（peng 12-22）。MBE70 實測（12-23）：10 MB/s 的加速下載，切到全域後 5 秒內降到 0。沒有 ECM 的路由器什麼都不做。
- UCI `accel_off`（預設 0）：kmvpn 執行期間寫 1 到 `front_end_ipv4_stop`／`front_end_ipv6_stop`，停止時恢復。先寫 `/var/run/kmvpn/accel-stopped` 標記再停（寫不進標記就不停）；恢復失敗時標記留著，下次 cleanup 或啟動再試。
- 測試：`kmvpn guard up|down [-ntp-wan DEV]` 只套用／移除規則不連 VPN。CI `iptables-legacy` job 用 `KMVPN_FW=iptables` 跑 `scripts/test-guard-netns.sh`，含 jump 被刪、chain 被清空後補回，兩個後端都有 NTP 直連的封包測試。驗不到：廠商核心、真的 fw3 reload、ECM（TODO）。

### D4i. kill switch 靜默失效群：失敗往斷網倒、而且看得見（2026-12-23）

- 原則（使用者定）：寧可區網斷網也不漏。全面 review 的 Must 5 逐條改成 fail-closed + status 紅字 + 重試：
  - **restart TOCTOU**：舊程序查完 owner 後慢慢還原 DNS（hook 可達 30 秒），新程序這段期間 claim+arm，舊程序接著拆掉新 guard；`cleanup` 甚至不查 owner。改成 claim／arm／remove／cleanup／guard 變更都在同一個 flock（`guard.lock`）臨界區內，進去後重查 owner，不是自己的不動；`cleanup` 與 `guard up|down` 在 kmvpn 執行中直接不做事。被取代的舊程序不再寫 status、不再連線，退出碼非零。`run-unguarded.sh` 不再自己 `nft delete` 繞過 owner 檢查。
  - **啟動 fail-open**：先 arm guard（智能模式清單未載入時先全域封鎖），再 loadCN／setupDNS；失敗保持封鎖、紅字（`guard_error`／新 `dns_error`）、每 5 秒重試，不退出、不連線。設定檔錯誤也一樣（寬鬆設定 arm + pin，紅字等修正後 Save & Apply）。`main` 不再吞 `Run` error：非零退出，guard 與 pin 留給 procd respawn 接手。
  - **shutdown marker**：guard 真的載入、啟動完成、且需要 pin 時 dnsmasq 已 pin 成功才刪（`maybeReleaseHoldLocked`）；D6 的更新 hold 因此涵蓋新程序啟動失敗。
  - **hook／DNS pin 失敗不吞**：`runHook` 回傳 error（hook 設定了但檔案不見也是失敗）；`dnsPinned` 只在 hook 成功後設，失敗寫 `dns_error` 紅字，fwWatch 每 10 秒重試 pin／unpin；暫停時 guard 沒真的解除就不 unpin。hook.sh 寫不進去、沒有 dnsmasq 目錄、restart 失敗都回非零。LuCI 與安裝器都顯示 `dns_error`。
  - **nft 週期 ensure**：nft 後端記住載入的 guard／NTP，fwWatch 每 10 秒 `nft list table` 檢查，缺了重裝、補不回來紅字（比照 iptables；list 不顯示 comment 時只查表，避免每 10 秒重載）。`fw-restore` 訊號也涵蓋 nft。
- 帳號錯誤與「一直沒連上」暫停 kill switch 是先前決定（D4 對照表），維持。
- PR #43 review 修復（同日）：「檔案寫對」不等於「dnsmasq 已生效」——hook.sh 加 applied marker（restart 前刪、成功後才寫），restart 失敗或被 hook timeout 砍在中途，重試一定真的再 restart；dnsmasq 不回應時 Go 端以 `DNS_FORCE` 強制 restart 拉回，不只留紅字。dnsmasq 指向改成 desired-state 對帳（want／have／known）：新程序啟動時狀態未知，一律對帳一次，所以舊 pin 在新設定關 kill switch／`dns=none` 時會被主動解除；非 kill switch 的 pointDNS（split／vpn DNS）失敗也由 fwWatch 重試。ensure／其他後端殘留／flock／claim 的失敗都是狀態的一部分併入 `guard_error` 紅字，不被其他 status 更新蓋掉，直到真的修好；claim 失敗不假裝接手（marker 不放、fwWatch 重試 claim）。stop／cleanup 的移除失敗回傳 error 並留在 stopped 紅字，cleanup 成功才清。owner 判定加查 cmdline 的 argv[1] 是 `run`，pid 被 kmvpn 子命令（或參數恰好是 `run`）重用不誤判。re-review 再補交錯：claim 重試不從更新的 kmvpn 搶回 ownership（記下 takeOver 前的 owner pid，分辨舊程序與新程序），claim 持續失敗期間 ensure／DNS 對帳照跑；另一後端殘留要等選用後端 guard 真的載入才清、之前 otherErr 紅字保留並重試；tunnel down 切模式也重算 dnsWant 並對帳（forwarder 關閉前）；紅字去重只認 status 真的寫入成功，cleanup 拿不到 flock／關機中 NTP 移除失敗也寫 stopped 紅字；marker 釋放也要 dnsmasq 真的回應。re-review 再補：status 更新在副本上套用、寫入成功才 commit 記憶體狀態，寫入失敗不污染去重（紅字不因無關更新消失或復活）；switchMode 載入 guard 後也清另一後端殘留、guard 未就緒時不重跑其 NTP 移除；cleanup 清殘留的 dns／accel 紅字欄位；prevOwner 只比 pid 的重用窗口記錄在程式碼註解（接受）。
- **持鎖上限**：flock＋guardMu 臨界區最壞是一次 hook（30 秒 timeout）＋等 dnsmasq 回應（10 秒）＋firewall 外部命令（ensure／guard 載入，本身無 timeout，屬 PR D 的命令 timeout 範圍）。stop 排在 fwWatch 一輪後面、自己再跑 unpin hook，SIGTERM 到完成最壞約 70 秒＋命令時間，所以 init script `term_timeout` 由 40 拉到 90；這是估算不是保證：arm／pause 若排在 stop 前面，每段還可再加 hook 30 秒＋等 dnsmasq 10 秒，排隊段數沒有上限；這段時間 kill switch 一直在（往斷網倒），正常 stop 仍是數秒。flock 公平性無保證：hook 每輪掛滿時 arm／pause／stop 理論上可被 fwWatch 反覆插隊，實務上每輪間隔 10 秒且 hook 掛滿代表 dnsmasq 已壞、紅字可見，先接受。

### D5. 程式碼放在 GitHub private repo

- `p84183/km-openwrt`：private。

### D6. 自建更新來源（feed）放在另一個 private repo（2026-12-14；feed 公開見 D6j）

- 使用者決定 feed 維持私有：`v*` tag 時 CI 把套件推到 `p84183/km-openwrt-feed`，路由器用只能讀這個 repo 的 fine-grained token 下載。不公開是因為程式內含 API 位址與協定；代價是 token 到期要換。
- `kmvpn feed sync` 帶 `Authorization` 下載再交給 apk/opkg，不寫進套件來源：opkg 的 uclient-fetch 只在 401 後送帳密，GitHub 對私有 repo 回 404。
- 來源網址與 token 在獨立的 `/etc/config/kmvpn_feed`。細節見 [FEED.md](FEED.md)。
- 更新介面（2026-12-21 使用者決定）：進頁面自動檢查；feed 比目前新才算有新版、才能按「更新」，自動更新也一樣（`kmvpn-upgrade -f` 才裝舊版）。「上次更新」只記真的安裝過的結果。按下先確認，背景安裝，完成後自動重新整理。自動更新用 cron；安裝失敗時重新啟動 VPN 和 `kmvpn-feed`，隔天再試。預設值見 D6f。
- **更新期間 kill switch 繼續封鎖**（2026-12-21 使用者決定），寧可區網斷網幾秒也不漏：
  - apk/opkg 執行前留下 `/var/run/kmvpn/shutdown` 標記，舊 kmvpn 停止與 `kmvpn cleanup` 都不解除封鎖。
  - 新 kmvpn 取得 owner、guard 真的載入、啟動完成、且 DNS 已 pin 成功後才刪標記（D4i）。init script 啟動時不刪，因為舊 kmvpn 可能還在結束。
  - 裝完後 `kmvpn-upgrade` 最多等 120 秒；逾時就自己刪標記，沒有 kmvpn 在跑時解除封鎖並還原 DNS，避免區網一直斷網。更新程式中途被中斷時，下次檢查或安裝前同樣處理。
  - `block_on_crash=0` 時，新 kmvpn 接手前當掉，`run-unguarded.sh` 看到標記也不解除。

### D6b. 只裝 LuCI 套件，由頁面下載 kmvpn 主程式（2026-12-21）

- 使用者要的流程：先裝一個小、不分架構的 `luci-app-kmvpn`，打開後依路由器架構從 feed 下載 kmvpn 並安裝。`luci-app-kmvpn` 因此不相依 `kmvpn`；沒有 `/usr/bin/kmvpn` 時頁面只顯示安裝畫面。
- **由瀏覽器下載**：私有 feed 要送 `Authorization`，uclient-fetch 做不到，kmvpn 又還沒裝。所以頁面在瀏覽器裡向 GitHub API 下載（允許跨來源），再經 cgi-upload 傳到路由器 `/tmp/kmvpn-setup/`。不加裝 curl。
- 路由器端 `/usr/libexec/kmvpn-setup` 跟 kmvpn-upgrade 同樣檢查（SHA256、pin 公鑰簽章、版號），在背景安裝，頁面輪詢結果。feed 上的 `luci-app-kmvpn` 也一起裝，讓兩者版本一致。
- 架構對應 `DISTRIB_ARCH`：`mipsel_*`、`mips_*`、`aarch64_*`、`x86_64`、`i386_*`、`arm_cortex-a*` → armv7、`arm_arm926ej-s`／`xscale`／`arm1176jzf-s`／`mpcore` → armv5；其他顯示不支援。
- token 與網址存進 `/etc/config/kmvpn_feed`，由 `kmvpn-setup start` 用 uci 寫入（下載成功後才寫）。不用 rpcd 的 ubus `uci`：LuCI 的 ACL 沒開 `commit`（MBE70 實際遇到 Access denied）。token 不放在指令參數；有未 commit 的 `kmvpn_feed` 變更時拒絕寫入。
- **token 內建進 LuCI 套件**（2026-12-21 使用者決定；2026-12-23 拿掉，見 D6j），只裝 UI 就好：tag 建置時 CI 注入 `/usr/share/kmvpn-setup/feed-token`，不寫進設定、不顯示。token 欄留空且網址是預設來源時用內建的，填了或自訂網址就用填的。代價：套件等同密鑰，拿到的人能抽出 token 下載 feed，所以用專門的唯讀 token、PR／main 建置不包、套件不外流。25.12 第一次裝 UI 套件仍要先放公鑰（內建公鑰驗不了套件自己）。

### D6c. 套件自帶的 apk 公鑰改名（2026-12-22）

- 問題：0.3.5 以前的 apk 套件自帶 `/etc/apk/keys/km-openwrt.pem`，跟使用者手動放的公鑰同名。apk 安裝時把手動放的檔案收編成套件的檔案，`apk del kmvpn` 就一起刪掉，之後安裝出現 `UNTRUSTED signature`。
- 做法：套件改帶 `km-openwrt-kmvpn.pem`（apk v3 依公鑰內容比對，檔名不影響）。postinst 在 `km-openwrt.pem` 不存在時複製一份，不屬於任何套件，移除 kmvpn 也留著。從 0.3.5 升級時 apk 會刪掉舊檔，postinst 再補回。已經在舊版移除過的路由器要再放一次公鑰。
- 代價：移除 kmvpn 後路由器仍信任我們的公鑰。CI 用 `scripts/test-apk-keys.sh` 測。

### D6d. 更新來源 token 欄位不讓瀏覽器自動填入（2026-12-22）

- 問題：LuCI 密碼欄沒設 `autocomplete`，瀏覽器或密碼管理器會把存過的密碼（例如 root 密碼）填進 token 欄；按儲存就存成 feed token，之後下載失敗。
- 做法：更新 tab 和安裝頁的 token 欄設 `autocomplete="new-password"`（另加 LastPass、1Password 的忽略屬性）。已存進去的值用 `uci delete kmvpn_feed.feed.token; uci commit kmvpn_feed` 清掉。沒在真的密碼管理器上驗證。

### D6e. LuCI 套件 postinst 改 `rpcd reload`，更新後不用重新登入（2026-12-22）

- 問題：postinst 原本 `rpcd restart`，清掉所有 session，每次更新都被踢出 LuCI。
- 做法：照官方 `luci.mk`，清 `/tmp/luci-indexcache*`、`/tmp/luci-modulecache` 後 `rpcd reload`。rpcd 保存 session 後重新執行自己再還原，session 不變，新 ACL 直接生效。19.07 的 rpcd 也是同樣機制。
- 代價：重新執行的瞬間 ubus 請求可能失敗一次，頁面輪詢本來就會重試。廠商 19.07 的 rpcd 未實測（TODO）。
- 2026-12-23 模擬實測（無頭瀏覽器開著 KM VPN 頁面時更新 LuCI 套件）：25.12 不會被登出；19.07（rpcd 2020-05-26）會跳「Session expired」。19.07 的 rpcd 還原 session 時把權限（ACL）整個清空，所以「19.07 也是同樣機制」不成立。改用 `/usr/libexec/kmvpn-rpcd-reload`：有 Lua 和 ubus 模組時（19.07 的 LuCI 是 Lua；24.10 之後沒有 Lua，照舊只 reload），reload 前記下每個 session 的權限，rpcd 一回來就加回去，原本有 `luci-app-kmvpn` 群組的 session 再補上新版 ACL 檔給的權限。等 rpcd 時不用 `sleep`（19.07 busybox 只能睡整秒），否則中間那一秒的輪詢就會跳登出。修正後 19.07 連測 4 次都不會登出。廠商 MBE70 的 rpcd 版本未確認，仍待實機看一次。

### D6f. 自動更新新安裝預設開啟，04:00（2026-12-22）

- 使用者決定：新安裝預設開、04:00（路由器時區）；已安裝的維持原設定，關閉的人升級後不會被打開。理由：更新常是防護修復。代價是半夜那幾秒 VPN 斷線、開 kill switch 時區網沒網路，安裝頁和更新 tab 都寫明。
- 不能只改套件內建的 `/etc/config/kmvpn_feed`：它是 conffile，升級時沒改過的副本會被新檔取代，預設關閉、沒動過的人就被默默打開。做法：
  - `preinst`（ipk preinst、apk pre-install／pre-upgrade）解包前把原值記到 `/etc/kmvpn-feed-prev`（寫不進去時用 `/tmp/kmvpn-feed-prev`；noclobber、0600、不跟隨 symlink）。
  - postinst 依記錄還原；config 原本不存在才寫 1／04:00。
  - 記錄失敗就 fail-closed：preinst 失敗會中止安裝；apk pre-upgrade 失敗不會中止，所以 postinst 在升級卻沒有有效記錄時強制關閉自動更新並警告。
  - postinst 寫入失敗時，記錄標成 `state=retrying`、停用 `kmvpn-feed` 並讓安裝失敗。這個狀態下 `kmvpn-upgrade` 一律當自動更新關閉；修好儲存問題後重裝 kmvpn 套件才完成還原。
  - 只裝 LuCI 的流程：`kmvpn-setup prepare` 第一次建立 `feed` section 時寫入預設值。
- 選項不存在時的 fallback 仍是關閉／03:00：舊版 LuCI 安裝流程建立的 config 沒有這兩個選項，改 fallback 等於替他們打開。
- opkg 升級中止時 preinst 會重新啟用兩個服務，可能打開使用者刻意停用的服務；取捨是升級失敗後 VPN 停著更糟。
- 驗證：`scripts/test-auto-update-default.sh`（CI）用 stub uci 跑真的 preinst／postinst。24.10 容器模擬（2026-12-23）：升級保留設定與 token、cron 自動更新、沒動過的 0／03:00 維持、全新安裝 1／04:00、只裝 LuCI 的流程。未實測：25.12、24.10 真機。
- 實測（2026-12-23，雲端 25.12 apk／24.10 opkg 容器，真的套件管理器）：preinst 記錄不了時，apk 照樣升級並強制關自動更新，opkg 中止升級；postinst commit 失敗時記錄改成 retrying、kmvpn-feed 停用，模擬重開機後手動啟用也不排程，修好後重裝會還原原值。發現：opkg 的 `--force-reinstall` 會先移除舊套件才跑 preinst，preinst 一拒絕路由器上就沒有 kmvpn。安裝器改用 `--force-downgrade`，`kmvpn-upgrade -f` 只在同版本才加 `--force-reinstall`；`scripts/test-opkg-abort.sh` 在 CI 用真的 opkg 確認中止後舊版還在。

### D6g. CI 拆分與簽章信任 pin 公鑰（2026-12-23）

- 問題（全面 review）：CI 單一 job 有寫入權限，PR 的程式碼跟簽章 secret 在同一個 job；更新驗證信任 `/etc/apk/keys/`、`/etc/opkg/keys/` 的整批鑰，官方鑰簽的套件也會被當更新裝；feed 裡多什麼裝什麼；`VERSION`／`files.txt` 沒簽章，舊的已簽套件可以冒充新版；安裝器的公鑰從 feed 下載。
- CI 拆三個 job（`.github/actions/build` 共用）：PR／main push = plain（無 secret、未簽章、`contents: read`）；dispatch = verify（只檢查 secret，不發佈）；`v*` tag push = release（唯一有寫入權限）。代價：main 的 artifact 是未簽章版。
- pin 公鑰正本在 `key/`，每次建置包進套件（`/usr/share/kmvpn/km-openwrt-pin.*`）。`kmvpn-upgrade`：apk 用 `--keys-dir` 只放 pin 公鑰逐一 `apk verify` 後才 `apk add`（add 仍用 `/etc/apk/keys/`，相依套件才能從官方來源來）；opkg 用 `usign -p` 驗 `Packages`。`kmvpn-setup` 用 LuCI 套件內的公鑰；安裝器把公鑰內嵌進執行檔（Go 測試擋與 `key/` 不一致）。verify 通過後把 pin 公鑰寫到 `/etc/apk/keys/km-openwrt-kmvpn.pem`，換鑰後 add 才不會被擋（25.12 真機未驗）。
- 安裝清單只收 `kmvpn`／`luci-app-kmvpn`，其他套件出現整批拒絕；套件內部名稱與版號必須等於 feed `VERSION`。不降版：feed 比已安裝舊的不裝（UI 落後時只裝 UI），`-f` 才強制。安裝器是使用者主動執行，降版警告後照裝。
- 未實機驗證：25.12 的 `apk --keys-dir verify` 與 adbdump 讀法、完整更新流程、安裝器真機。

### D6h. 更新時換回被手動改過的套件檔（2026-12-23，使用者同意）

- 問題：25.12 的 apk 保護整個 `/etc`。套件自帶、被手動改過的檔案，升級時保留舊的、新版另存成 `<檔名>.apk-new`，不報錯（25.12.6 實測）。UZ801 的 `/etc/init.d/kmvpn` 因此一直停在 12-17 手動改的版本，之後腳本的修正都沒套上。opkg（19.07、24.10）只保護 conffiles，會直接覆蓋，沒有這個問題。
- 這些是我們的程式檔，不是使用者設定：`/etc/init.d/kmvpn`、`/etc/init.d/kmvpn-feed`、`/etc/uci-defaults/90-kmvpn`、`/etc/apk/keys/km-openwrt-kmvpn.pem`。kmvpn 的 postinst（apk post-upgrade 也跑）看到 `.apk-new` 就：把改過的版本複製到 `/etc/kmvpn/backup/<路徑>.<時間>`（不放 `/etc/init.d`，免得被當成服務）、用 `.apk-new` 換掉、寫 log 與 `/etc/kmvpn/replaced.json`，LuCI「更新」分頁顯示換了哪個檔、備份在哪。在 restart 之前做，所以 VPN 直接用新腳本重啟。換回公鑰時，`km-openwrt.pem` 若和套件公鑰不同也一起換（先備份），不留舊鑰同時被信任。備份檔名帶時間與 PID；備份失敗就不換（不丟手改版）。`replaced.json` 只記最近一次安裝，沒換檔的安裝會清掉。`/etc/config/kmvpn`、`kmvpn_feed`（conffiles）不碰，它們的 `.apk-new` 留著。
- 從舊版升上來那一次也有效：apk 先寫好 `.apk-new` 才跑新版的 post-upgrade（25.12.6 實測順序）。只更新 LuCI 套件不涉及這些檔；手動 `apk upgrade`、`kmvpn-upgrade`、LuCI 安裝流程都走同一個 postinst。
- 換回後 apk 資料庫的檢查碼與檔案一致，下次升級直接覆蓋（不再產生 `.apk-new`）。
- 代價：想自訂服務腳本的人每次升級都會被換回，只能從備份手動比對。
- 驗證：`scripts/test-apk-replace.sh`（CI，SDK 的 apk 在暫存 root 跑真的 postinst 片段）：改過→升級→換回、備份、使用者設定不動、replaced.json、下一次升級正常覆蓋、沒改過時不動作。未實測：真路由器（UZ801 已手動換回，要找台故意改過的再升一次）。
- 同時修正更新時間說明（D6f）：錯誤提示的範例改成 04:00，說明補「之前裝的維持原本的設定和時間」。讀不到設定時的備用值維持 03:00（kmvpn-upgrade 與 LuCI 欄位的預設值、placeholder 一致，避免頁面和實際排程不同）。

### D6i. 更新 channel：stable／test（2026-12-23，使用者決定）

- feed 分兩個 channel：stable 在 feed repo 根目錄（tag push 發佈，舊版路由器照常讀這裡），test 在 `test/` 子目錄（main push、或在 main ref dispatch 選 `publish=test` 發佈；未合併分支拿不到 deploy key、不能發佈，dispatch 選 test 會落回 verify，仍拿到簽章鑰只做檢查）。不用分支或第二個 repo：同一個 deploy key、同樣的 pin 公鑰簽章，路由器只是多讀一層路徑（`kmvpn feed -channel`，`internal/feed.ChannelURL` 是唯一拼法）。發佈只覆蓋自己的 channel、保留另一個，仍是單一 orphan commit；stable／test 同時發佈用 `--force-with-lease` 擋，輸的從贏家的新 head 重做，不會蓋掉對方的 channel；test 另有 concurrency（只保留最新 pending，latest-wins）；release 不排隊（GitHub concurrency 只留一個 pending，連打三個 tag 中間版會被取消、沒有 Release），靠發佈前版號單調檢查與 lease 保證 feed 不倒退，舊 build／舊 run 重跑不覆寫新版。
- CI：PR = plain（無 secret、不發佈，D6g 拆分不變）；main push 與 dispatch test = test job（全部 secret，簽章比照 release，但不上傳 artifact、沒有 GitHub Release）；dispatch verify = 只檢查；tag push = release（stable）。stable 只能由 tag push 發佈。代價：main push 現在帶 secret 建置，信任等級等同 tag——main 是合併過的程式碼，使用者接受。
- 路由器：`kmvpn_feed.feed.channel`（預設 stable）。LuCI 更新 tab 切換即儲存並重新檢查該 channel；自動更新跟著所選 channel。驗證不放寬：pin 公鑰、白名單、套件內部名稱／版號檢查與 stable 完全相同。test 版號是 `git describe` 的 `X.Y.Z-N-g<hash>`（apk `_pN`），跨 channel 直接可比；切回 stable 且目前較新時提示、不靜默降版，`-f` 才強制（D6g 降版防護原樣）。同 N 不同 hash 視為相等，不互相更新。
- 設定檔升 version 2 加 `update.channel`（D8 的升版規則）：匯出寫 2 並帶 channel；version 1 檔案匯入視同 stable（切回 stable，降版防護仍在），帶 channel 的 version 1 與未知 channel 值一律拒絕。安裝器讀 `settings.update.channel` 從該 channel 下載，同一份 settings 把 channel 存進路由器。LuCI 首次安裝（D6b）維持只裝 stable，裝完再切 channel 更新。
- 升級不蓋 channel：`kmvpn_feed` 是 conffile，改過 channel 的檔案升級時保留；沒改過的換上新預設 stable，正是原意，所以不進 D6f 的還原記錄。
- 驗證：Go 測試（ChannelURL、settings 相容、安裝器 channel）、shell 測試（跨 channel 版號、降版防護、channel 傳到下載、publish 保留另一 channel）、headless Chromium 點更新 tab 切換。未實測：真路由器、真的 publish 到 feed repo。

### D6j. feed 公開，拿掉內建 token（2026-12-23，使用者決定）

- feed repo `p84183/km-openwrt-feed` 改公開，LuCI 套件不再內建唯讀 token（D6b 的內建做法退場）：`build.sh` 不再嵌入（`FEED_TOKEN_FILE` 移除）、CI 不再需要 `FEED_TOKEN` secret（發佈 feed 的 `FEED_DEPLOY_KEY` 不變）、`kmvpn-setup token` 子命令與 ACL 一併移除、`kmvpn-upgrade` 與安裝頁面沒有內建 fallback。token 欄位保留給自架私有來源：填了照送 `Authorization` 並存進 `kmvpn_feed`，留空就不送；手動存的 token、換網址清 token 的行為不變。電腦端安裝器的 `feed_token`／`settings.update.token` 改選填（`settings` 本身仍必填），token-only 設定檔預填（D9）不變。
- 順序不可反：先合併本變更、發版，之後才把 feed 轉公開。發版與轉公開之間的空窗裡，新版在預設來源沒填 token 會 404，所以兩步要接著做；舊版路由器靠內建／手動 token 更新到新版不受影響。手動存過 token 的路由器更新後照樣送出舊 token，公開 feed 不受影響；舊唯讀 token 撤銷前要先清掉那些存著的 token，否則 401（見 FEED.md）。
- 本 repo 維持 private（內有簽章私鑰，使用者決定保留、不刪不換），公開的只有 feed。套件從此不含秘密，Release／feed 的 LuCI 套件可以公開下載。
- 代價：feed 內容公開（套件本來就簽章驗證，feed 不是信任根，D6g）；未帶 token 的 GitHub API 下載受未驗證速率限制（每 IP 每小時 60 次），更新檢查加下載一份約用個位數次，正常使用不會碰到；真的碰到時錯誤訊息會顯示 HTTP 狀態，稍後再試即可。
- 驗證：Go 測試（安裝器空 token 設定檔／表單、feed client 空 token 不送 Authorization、有 token 照送）、shell 測試（`feed_config` 空 token 不匯出、存了照匯出）、settings.js 測試（tokenDecision 空 token 不取內建）、CI 檢查 LuCI 套件不含 feed-token。未實測：feed 轉公開後的真路由器首次安裝與自動更新。

### D6k. LuCI 拿掉 feed token 欄位（2026-12-24，使用者決定）

- 取代 D6j 的「token 欄位保留」：安裝頁與更新 tab 都不再有 token 欄位（同 D9 安裝器表單，預設 feed 公開、欄位只讓人困惑）。後端不動：以前存的 token（或經 SSH `uci set kmvpn_feed.feed.token`／設定檔 `update.token` 存的）同網址照樣送出；安裝頁或更新 tab 改網址會清掉已存 token，不送去新來源。自架私有來源改走 SSH／設定檔／安裝器 CLI。
- D6d 的防自動填入（`noAutofill`）隨欄位一起移除。
- 驗證：settings.js node 測試（tokenDecision 簡化、頁面無 token 欄位、改網址清 token）、headless Chromium 驗安裝頁／更新 tab。未實測：真路由器。

### D6l. 移除時等 kmvpn 結束才刪檔（2026-12-24）

- 問題：VPN 開著時移除套件，prerm 的 `stop` 只讓 procd 送 SIGTERM 就返回，套件管理器接著刪掉 `hook.sh`，kmvpn 收尾時還原不了 dnsmasq，LAN 的 DNS 一直指向已不存在的 `127.0.0.1:53535`（MBE70 實測，github 等新網址都查不到）。opkg 與 apk 都是先跑 prerm／pre-deinstall 再刪檔，兩邊相同。
- 做法：prerm 在 `stop` 後等 `pidof kmvpn` 消失，最多 95 秒（procd `term_timeout` 90 秒會先 SIGKILL，所以不會卡住移除）；正常幾秒內結束。opkg 升級也會等，舊程序收尾完才換檔；apk 升級不跑 pre-deinstall，不受影響。
- 不另外加：90 秒被 SIGKILL 的極端情況不再補跑 cleanup。

### D6m. 更新時間預設一律 04:00（2026-12-24，使用者決定）

- 取代 D6f 的「選項不存在 fallback 03:00」：LuCI 更新時間欄位的 default／placeholder（勾選自動更新時自動寫入的值）、`kmvpn-upgrade` 缺值與格式錯誤時的 fallback、設定檔匯出的有效預設，全部改 04:00，和新安裝預設一致。`auto_upgrade` 缺值 fallback 維持關閉，不替舊安裝打開自動更新；已存的明確時間（包括舊的 03:00）不動。
- D6f／D6i 裡的 03:00 是當時的決策紀錄，保留不改，以本條為準。

### D6n. 腳本執行權限由 build 檢查（2026-12-24）

- 0.4.0-3／0.4.1：3aadcac 把 `kmvpn-upgrade` 改成 644，ipk／apk 照 git 權限打包，路由器上檢查更新、更新、自動更新全部失敗（`start` 卡「準備中」）。
- `build.sh` 打包前檢查 `openwrt/`、`scripts/`：開頭是 `#!` 卻沒有執行權限就失敗。不在打包時自動補權限：git 裡的錯要在 PR 就看到。
- 已裝 0.4.1 的路由器自己更新不了，要下一版：重跑電腦端安裝器，或 SSH 執行 `sh /usr/sbin/kmvpn-upgrade`；或先 `chmod 755 /usr/sbin/kmvpn-upgrade` 再從頁面更新（剛卡在「準備中」要等 1 分鐘；模擬 19.07／25.12 實測）。

### D6o. 更新後檢查能不能再更新（2026-12-24）

- 0.4.1 裝得上、頁面顯示「已更新」，卻再也更新不了（D6n）；opkg 路由器從 0.4.0 更新到 0.4.1 時，自動更新排程也被刪掉（舊 prerm 停了 `kmvpn-feed`，新的執行不了），一樣顯示成功。
- `kmvpn-upgrade` 安裝成功後再檢查：`kmvpn-upgrade` 可執行；VPN 有啟用時 kmvpn 在跑（等最多 15 秒；使用者關掉 VPN 時不檢查）；自動更新開著時排程存在。不對就記成失敗，頁面紅字顯示「已更新到 X，但…」。只在從含這段的版本更新時生效。不自動退回舊版。
- CI `scripts/test-update-e2e.sh`：把剛建好的 x86_64 套件裝進 24.10（opkg）、25.12（apk）容器（procd 在跑），用頁面同樣的 `ubus call file exec` 跑 `kmvpn-upgrade check`，再從本機 HTTPS feed `kmvpn-upgrade -f`，確認狀態 done、排程還在、腳本仍可執行。feed 用臨時鑰重簽並換掉容器裡的 pin 公鑰，PR 建置不需要 secret。用 0.4.1 的壞法（kmvpn-upgrade 644）跑，測試失敗。沒測：VPN 連線中的更新（要模擬伺服器）、19.07。
- `kmvpn-upgrade -f` 同版本在 opkg 用 `--force-reinstall`，opkg 會以 `remove` 跑我們的 prerm，把 VPN 關掉（19.07 容器實測）。改成記下原本的 `enabled`，裝完被關掉就開回來並重啟。

### D6p. 更新後不能用就裝回舊版（2026-12-28，使用者同意）

- 取代 D6o 的「不自動退回舊版」：新版一啟動就壞時，kill switch 會讓整個區網斷網，所以 D6o 的檢查不過就裝回更新前的版本。kmvpn 每 5 秒重啟一次（6 秒後原本的 `kmvpn run` 一個都不在）也算不能用；只看 `kmvpn run`，暫時跑的 `kmvpn quota` 等指令不算，也不靠 ubus。
- 舊版套件存在路由器上（`/usr/lib/kmvpn-prev/`，約 3 MB），不從網路下載：feed 只留最新版，而且出事時可能連不上網。每次頁面更新／自動更新成功、電腦端安裝器裝完後，把剛驗證過的套件和驗證它的 apk 公鑰存起來，只存版本跟已安裝一致的。overlay 剩不到 1 MB 就不存，記在 log。移除套件時刪掉。
- 安裝失敗但版本沒變（套件管理器中途停下）維持原本的處理：重新啟動服務，不裝回。版本變了才裝回；存的 kmvpn 版本跟更新前不同就不裝，記成失敗。LuCI 套件也只裝回跟更新前同版的存檔。
- 裝回用 `opkg install --force-downgrade`／`apk add` 存的檔案，設定（conffile）不動，kill switch 照 D6 hold。新版 16 秒都沒有 `kmvpn run`、或 pid 換過（重啟），就不等滿 120 秒、直接結束 hold 去裝回；啟動慢但 pid 不變的照樣等滿（19.07 容器：一啟動就當掉的版本從 262 秒縮到 40 秒，正常更新 7 秒不受影響）。存檔 600。頁面紅字「…；已裝回 X」或「…；裝回 X 失敗」；apk 放不回保存的公鑰、`/etc/apk/keys` 也沒有時直接寫明原因、不裝。
- 要先有存檔：含這段的版本成功更新過一次，或用電腦端安裝器裝過。從還沒有這段的版本（目前最新 0.4.2 以前）更新上來那次不會存（跑的是舊腳本），SSH 手動裝的也沒有。`kmvpn-upgrade -f` 同版本在 opkg 會跑 prerm `remove`，存檔被刪，之後成功才重存。
- CI `test-update-e2e.sh` 加一步：更新到壞掉的 99.0.0（只有會回報版號的 kmvpn、沒有 kmvpn-upgrade），24.10／25.12 都要裝回原版、排程還在。

### D6q. apk 更新不順便升級官方套件；裝回後的檢查容許一次重啟（2026-12-29）

- UZ801（25.12）實測：`apk add --upgrade` 會把相依的官方套件（luci-base）一起升到官方最新。apk 逐個下載安裝，kmvpn 的 post-upgrade 重啟 VPN 後才去抓 luci-base；全域模式下路由器自己的流量也走 kmvpn0，換手那 1～2 秒送不出去（EPERM），整次失敗、裝回。kill switch 只管轉發，不是原因。
- 改成不加 `--upgrade`：已滿足的相依不動，新版真的需要的新相依照樣裝，而且排在 kmvpn 之前（VPN 還在）。opkg（19.07、24.10）的 `opkg install` 本來就不升級已滿足的相依；電腦端安裝器、`kmvpn-setup` 都沒加 `--upgrade`，不受影響。
- 裝回後檢查太早：取樣可能抓到正被重啟停掉的 kmvpn，誤報「VPN 一直重新啟動」。改成 pid 換掉時再取樣一次（各自最多等 15 秒出現），兩次都換才算一直重啟（每 5 秒重啟的崩潰仍判失敗，19.07 容器驗過）。
- 0.4.3 的 25.12 路由器跑的是舊更新程式，新套件或 feed 改不了它的指令：官方有新 luci-base 時，頁面更新／自動更新會失敗並裝回 0.4.3（VPN 照常用，紅字可能誤報裝回失敗）。用電腦端安裝器裝一次新版就好，之後的更新都是新程式。要用頁面更新的話，先在「系統 → 軟體套件」把 luci-base 升到最新，或暫時關 VPN 再更新（更新期間區網不走 VPN）。切智能模式推斷可避開（官方網站不走 VPN），但重啟時 dnsmasq 也會重啟，沒實測，不建議依賴。opkg 路由器不受影響。
- 測試：`test-update-e2e.sh` 加一個本地官方 repo（luci-base 99 列在索引裡但下載不到、`kmvpn-newdep`），24.10／25.12 都要更新成功、luci-base 不變，需要新相依的版本要裝上它；目前 main 在 25.12 重現失敗。`test-upgrade-version.sh` 用假時鐘測檢查：穩定、重啟一次、慢啟動後重啟通過，一直重啟、沒在跑失敗（舊寫法重啟一次就失敗）。測試裡的壞版本補上 post-upgrade 停掉 kmvpn，跟真的套件一樣。

### D7. IPv6：兩種模式都擋（2026-12-15，智能模式 2026-12-23）

- App 對 IPv6（2026-12-23 讀原始碼，未用手機實測）：Android 只設 IPv4、沒呼叫 `allowFamily`，依官方文件系統會擋掉 IPv6，智能、全域都擋；iOS 只設 `ipv4Settings`、沒開 `includeAllNetworks`，推論 IPv6 走原本網路、不擋。路由器比照 Android，兩種模式都擋。
- 協定只有 IPv4（伺服器只配 IPv4，App 也只設 IPv4 路由），不做 IPv6 走 VPN（2026-12-14 使用者決定）；2026-12-15 使用者同意改為擋住。
- UCI `block_ipv6`（預設 1，兩種模式都生效）：
  - nft 表 `ip6 kmvpn_guard6` 擋區網往外的 IPv6（TCP reset、其他 ICMPv6 admin-prohibited），ULA、link-local、多播與路由器本身不擋。與 kill switch 一起套用，kmvpn 執行期間一直存在。
  - DNS 一律經內建轉發器（kill switch 關閉時也是），AAAA 回空。
- 智能模式也擋（2026-12-23 使用者決定）：原本只靠分流 DNS 隱藏大陸網域的 AAAA，斷線期間、DoH/DoT、手動 IPv6 DNS、非「自動」DNS 模式都會讓大陸網站走 IPv6 直連，繞過 VPN 與 kill switch。代價：非大陸網站也只走 IPv4，純 IPv6 服務連不上。關掉時分流 DNS 仍隱藏大陸網域的 AAAA（舊行為）。
- 已知限制：DoH/DoT 拿到的 AAAA 攔不到，但防火牆仍會擋實際連線。

### D8. 共用設定檔格式與 LuCI 匯入／匯出（2026-12-23）

- 使用者決定：LuCI 匯入／匯出與電腦端安裝器共用一個格式，先做 LuCI 端。格式見 [SETTINGS.md](SETTINGS.md)，欄位對應現有 UCI，不發明新設定。
- 產生與套用都由 kmvpn 本體做（`kmvpn settings export|import`），LuCI 只負責下載／上傳與確認：驗證、備份、還原只有一份實作。代價：只更新 LuCI、主程式還是舊版時匯入／匯出會失敗。
- 匯出預設不含秘密，勾選含秘密要先確認警告。匯入不能清除秘密；欄位不存在 = 不動現有值；任何驗證錯誤一律拒絕、不部分套用；失敗時還原備份。
- 驗證：Go 測試（往返、秘密保留、損壞與惡意檔案、失敗還原）、headless Chromium 以 LuCI stub 點匯出入流程。未實測：真路由器（TODO）。
- 0.3.9 修正（2026-12-23，UZ801 實測發現）：匯出把沒設定的欄位寫成 `""`，真的 uci 把設成 `''` 當成刪除，寫完回頭檢查找不到就判定失敗，所以只要有任何欄位不同，匯入自己的匯出檔一定失敗。現在 `""` = 沒設定：目前有值就 delete，沒有就不動；舊匯出檔照樣能匯入。測試的假 uci 沒有這個行為所以沒抓到，已改成跟真的一樣，另加 `scripts/test-settings-uci.sh` 在 25.12、24.10 容器用真的 uci 跑匯出再匯入（含／不含秘密），進 CI。
- 匯入只重啟設定有變的服務（`vpn.*` → kmvpn、`update.*` → kmvpn-feed）；寫入失敗時服務還沒重啟、仍跑舊設定，只還原檔案不重啟（原本會多斷 VPN 約 20 秒）。重啟後才失敗的，還原時只重啟那些服務。

### D9. 電腦端安裝器（2026-12-23）

- 使用者決定一鍵安裝走電腦端，不做路由器端 bundle：路由器上的 script 用不了瀏覽器下載路徑（D6b），bundle 要包主程式又很快過期；電腦端每次從 feed 下載最新版。設定重用 D8 的格式，不重寫驗證。細節見 [INSTALLER.md](INSTALLER.md)。
- Go 單一執行檔，CI 交叉編譯、隨 Release 附上，約 5MB，不含秘密。SSH 用 `golang.org/x/crypto/ssh`，密碼輸入用 `golang.org/x/term`。
- host key 第一次記錄、之後比對，不符中止，因為設定含秘密。只支援 root 密碼登入（OpenWrt 預設）。
- 驗證同 D6g（內嵌 pin 公鑰）；`feed_url` 強制 https。安裝期間 kill switch 維持封鎖，失敗還原到安裝前的服務狀態。
- 驗證：單元測試、CI 交叉編譯五個目標。未實測：真路由器（TODO）。
- 0.3.9 修正（2026-12-23）：雲端 OpenWrt 25.12／24.10 容器實跑，release 版每台都裝不了：feed 目錄裡的 `packages.adb`、`Packages.gz` 被當成不認識的檔案拒絕；`apk --keys-dir keys` 相對路徑被 apk 當成 `/keys`，簽章永遠不過；opkg 路由器下載 `opkg/<arch>`，feed 是 `ipk/<arch>`。單元測試用假 apk/opkg 和手做的檔案，四個都沒抓到。現在 CI 在建好 feed 後，用安裝器的下載流程抓實際 feed、跑真的 `apk verify`／`adbdump`（只假裝 add；PR 建置沒有簽章鑰，先用臨時鑰重簽一份 feed），假 apk 也比照真的拒絕相對 `--keys-dir`。修正後兩個容器都裝成功、重跑只套設定、host key 不符與密碼錯都中止。
- 表單預填（2026-12-23）：只有 `router`／`feed_token` 的設定檔原本被當成損壞，現在可以預填，方便事先發給使用者只含 token 的檔案；CLI 安裝仍要求 `settings`。
- root 密碼預填（2026-12-23，使用者決定「不用留空，給個眼睛就好」）：prefill API 回傳已儲存的 root 密碼預填欄位，眼睛圖示切換顯示／隱藏；帳號密碼與 feed token 維持留空沿用、不進頁面，秘密暴露範圍只放大 root 這一個欄位（仍只經 127.0.0.1 隨機 port＋token 路徑，不進頁面原始碼／URL／log，`autocomplete` 關閉）。清空欄位送出＝不用已儲存的密碼（報錯要填，不再留空沿用）；未改的預填值在換 router／port 時拒絕沿用、要清空重新輸入，手打的同值放行。
- 表單儲存一律含秘密（2026-12-23，使用者決定）：拿掉「儲存時包含秘密」勾選與警告說明、直接存，成功訊息只顯示「已儲存到 kmvpn-installer.json」；檔案權限維持 0600，覆蓋既有檔案前仍先確認。
- 按關閉後 terminal 一起關（2026-12-24，使用者決定）：Windows exe 是 console 程式，結束即關、本來就符合；Linux 雙擊執行檔不開 terminal（從 terminal 啟動的是使用者自己的 shell，不關）；Mac `.command` 啟動器改為安裝器正常結束後用 AppleScript 依 tty 關自己的 Terminal 分頁（失敗保留視窗看錯誤；macOS 可能問一次自動化權限，拒絕就只是不自動關）。
- 表單 refresh 保留＋摘要（2026-12-24，使用者決定）：路由器位址不預填預設值（有已儲存 config 仍帶入儲存值）；頁面把表單狀態送回安裝器記在記憶體（密碼只在本機記憶體、不寫檔），refresh 後還原已填內容；安裝按鈕上方一行即時摘要「將安裝到 {位址} · {線路} · {模式}」。
- KM 密碼預填（2026-12-24，使用者決定「改成跟路由器密碼的處理方式一樣」）：prefill API 也回傳已儲存的 KM 密碼預填欄位，眼睛切換顯示／隱藏，取代留空沿用；清空送出＝不用已儲存的密碼（VPN 開啟時報錯要填），未改的預填值在換帳號時拒絕沿用、要清空重新輸入，手打同值放行。暴露範圍同 root 密碼（127.0.0.1 隨機 port＋token 路徑，CSP／Host／Origin／no-store 不變，不進頁面原始碼／URL／log）。
- 表單拿掉 feed token 欄位（2026-12-24，使用者決定）：預設 feed 已公開，欄位只讓人困惑。表單不讀、不沿用、不寫回既有設定檔的 `feed_token`／`settings.update.token`，覆蓋儲存後 token 就沒了；自架私有 feed 改走 CLI 設定檔的 `feed_token`（後端保留，程式碼最少）。路由器上已存的 token 不受影響（settings 省略 token = 不動現值）。
- 表單「關閉」自動關分頁（2026-12-23）：`window.close()` 實測 Chromium 在 history=1（安裝器開的分頁）可關、history>1 被擋，`window.open('','_self').close()` 等寫法結果相同；被擋時 fallback 顯示「可以關閉此分頁」。

- 錯誤提示（2026-12-29，使用者同意）：按「安裝」先用設定的 KM 帳密打一次 Login（官方 API，或設定檔的 `vpn.api_url`），伺服器明確拒絕就擋下、路由器不動；電腦連不到 API 只顯示警告、繼續安裝（路由器可能連得到）。已套用設定但 VPN 沒連上時寫「已裝好並套用設定，但 VPN 沒有連上：原因」，不再是「安裝失敗」；kill switch 暫停時一併說明。錯誤來自匯入後才啟動的 kmvpn（status `since` 晚於匯入前）就馬上結束，不等滿 30 秒；匯入前的舊錯誤不算。30 秒沒連上只顯示路由器的 message，不貼整串 JSON。SSH 的連不上／root 密碼錯改成中文。免費模式連上後提醒。頁面錯誤不再加「安裝失敗：」前綴（訊息本身已說明）。驗證：Go 測試；無頭瀏覽器點安裝器（模擬 API＋OpenWrt 25.12 容器的 SSH）：KM 密碼錯、root 密碼錯、API 與路由器都連不上，以及裝完後 VPN 沒連上（帳號到期約 5 秒結束、API 連不上等滿 30 秒）。未實測：Windows／macOS 執行檔、真路由器。審查 minor 補修：設定關閉 VPN 時不檢查帳密（不會登入，不該擋安裝）；匯入前讀不到 status 就不提早結束（避免把舊錯誤當新的）；路由器只開金鑰登入時說「不接受密碼登入」並指到 LuCI 的 SSH Access，不再誤報 root 密碼錯（依 SSH 實際嘗試過的方法判斷）；密碼被拒時訊息同時涵蓋「密碼錯」與「沒允許 root 密碼登入」（dropbear 只關後者時仍宣告 password，client 分不出來）。

### D10. 支援機型與範圍（2026-12-23，使用者決定）

- 正式支援：Linksys MBE70（廠商 OpenWrt 19.07，armv7，iptables 後端）、UZ801（OpenWrt 25.12，aarch64，apk）。有新機器再加。其他架構照樣建置，但沒實機驗證。語言維持 Go（D1），不評估改 C。
- 自訂分流規則（指定網域／IP 一定走 VPN 或直連）：先不做，有需要再說。
- 與其他 VPN 的路由衝突（kmvpn 用 replace 加 `0.0.0.0/1` 等路由，會蓋掉別的 VPN 同網段路由且不還原）：不處理，除非真的同時跑別的 VPN。

### D11. 正確性與上限（2026-12-23，全面 review Must 7/8）

- 外部命令一律有逾時與輸出上限，不再無限等：nft／iptables-save／-restore／ipset／conntrack／ubus 每個 10 秒、輸出 4MiB（iptables-restore 自己等 xtables lock 上限 5 秒，所以給 10 秒；正常每個遠低於 1 秒；全部逾時的最壞情況一次 iptables guard 載入約 10 個命令串行、rollback 再約 8 個，逾時方向是維持封鎖，不是漏）；hook 維持 30 秒；設定匯入的 uci 10 秒、init restart 150 秒（要等舊 kmvpn 的 procd term_timeout 90 秒加新程序啟動，150 秒到時 procd 早已自己 SIGKILL 舊程序，殺 init script 的 process group 不會切斷停止流程）、輸出各 1MiB。輸出超過上限是錯誤、不當真相解析（iptables-save／uci 截斷的半份狀態不採用），錯誤訊息只帶一小段輸出。
- netlink 路由整批有上界：單條 send／ACK 的 socket 逾時 5 秒、整批 15 秒（每輪 EINTR／錯 seq 都重查 deadline，逾時值夾最小 1ms 不會變成無逾時）；ACK 逾時是系統性失敗，整批中止、剩下算失敗，不逐條各等 5 秒（8800 條持 cnMu 數小時）。中止後走 pending＋紅字＋每分鐘重試（清單更新、bringUp 部分失敗都一樣）。
- 關機預算（接在 D4i 的 flock 之上：`stopped` 只留一份、SIGTERM 當下就設；join 不持 flock 等 fwWatch 的 flock 段結束，之後 `shutdownGuard` 才進 flock 還原 DNS pin＋移除 guard；`retryCNRoutes` 在 fwTick 的 flock 段之外跑，鎖序 cnMu→guardMu 不與 applyCN 的 cnMu→flock→guardMu 相反）：SIGTERM 起算，session 拆除＋背景 goroutine join 35 秒、之後移除到總共 80 秒；期間每個外部命令／hook／路由批次的逾時都收緊到該階段剩餘時間，預算用完就不再啟動新命令，join 另有 deadline 保底。所以關機最壞約 80 秒＋命令 WaitDelay，procd `term_timeout` 90 秒（D4i 同值），kmvpn 自己收尾完、不被 SIGKILL 在移除中途；正常停止只要幾秒。預算耗盡時 guard 可能留著（維持封鎖），`service_stopped` 的 cleanup 再清。
- 輸入上限：大陸清單下載 32MiB、最多 30000 筆，含私有／保留／全覆蓋網段整份拒絕（舊清單保留）；feed 單檔 32MiB、一次同步總量 128MiB／64 檔，總量含目錄既有檔案、下載前用 Content-Length 對剩餘額度先驗（未知長度靠串流上限），同步失敗也清掉未列出的舊檔；DNS 轉發同時 128 個查詢、每一種失敗 log 每分鐘至多一行（per-kind 去重，不以網域名去重，A/AAAA 交替失敗也不洪水）；ping 同時 32 台、總共最多 1024 台／30 秒，且不先 spawn 再等。
- 伺服器參數上限：TryTimes 最多 10、登入等待最多 5 秒（先夾毫秒再轉 Duration，天文數字不溢位）、候選伺服器最多 64 個；SHOULD_CHANGE_SERVER 重啟至少間隔 10 秒。`foreign_dns` 拒 loopback 與路由器自己的位址（會和 dnsmasq 遞迴；LAN 上別台的 Pi-hole 不拒）。
- 大陸清單路由先加後刪，失敗保留舊路由、紅字、每分鐘重試；全域模式不動多餘的大陸路由（清單只餵分流 DNS），有 smart 時期的 pending 才 merge 處理。關機以 `stopped` 旗標（SIGTERM 當下就設）加鎖序加背景 join 擋裝回，pending 綁 tunnel 的 upState 指標本身，不用 generation 計數器。

### D12. 測速逾時同 iOS（2026-12-24，2026-12-29 使用者決定改同 iOS）

- 閒置 10 秒送測速，2 秒沒回再送 1 次，再 2 秒沒回才重連（iOS `configTimeoutTask`；Android 只送 1 次、2 秒）。原本 3 秒、不重試。逾時多在通道閒置時發生，伺服器本身都有回應（MBE70 實測），多送一次可少掉單包遺失造成的重連。
- UZ801 全域模式各約 3 小時：香港逾時 1 次、深圳 5 次（其中 3 次可能受電腦 Wi-Fi 閃斷和測試影響），都在 1–2 秒恢復，維持現狀。

### D13. 顯示剩餘天數與流量（2026-12-24，使用者決定）

- 同 App 打 `/Member/GetLeftDayAndData`（Account＋Token），伺服器回的 `LeftDayStr`／`LeftDataStr` 原樣顯示。App 只在購買頁、開頁時查，沒有刷新按鈕；我們放在 LuCI 狀態區塊「帳號」下面，加刷新按鈕。CheckAvailable 沒有流量欄位，所以要多打這支。免費模式剩餘分鐘不做。
- 查詢是唯讀 API，不是 Login／CheckAvailable，不影響連線。主程式在 CheckAvailable 成功後查（至少隔 10 分鐘，流量用完停下時也會查），結果存 `state_dir/quota.json`。
- 刷新按鈕跑 `kmvpn quota`，VPN 開關都能用、不啟動 VPN：先用設定的 token 或主程式登入後存的 `state_dir/token`（0600，tmpfs），沒有或被拒才用密碼 `/Member/Login`。這和 kmvpn 每次啟動的登入相同（App 只在輸入密碼時 Login，平常用 CheckAccount），沒有多出別的影響；Login 會不會讓同帳號其他裝置的 token 失效無法從這邊確認。VPN 開著時刷新不會登入。帳密與 token 不經過瀏覽器、不寫 log；頁面載入只讀 quota.json，不登入。
- 安裝器（2026-12-24 使用者要求改）：表單帳號密碼下有「查詢剩餘流量」按鈕，按了才查、可重按刷新，不用先安裝。由安裝器程序用表單帳密 Login 再查（沒填密碼時用設定檔裡同帳號的 token），打設定檔 `vpn.api_url`（空 = 預設）；帳密與 token 不回傳頁面、不寫 log，失敗顯示伺服器原文或連線錯誤。裝完「VPN 已連線」後也跑一次 `kmvpn quota`，失敗印出原因；舊版 kmvpn 沒這指令就略過。
- 安裝器版號：視窗標題、頁面標題、終端機第一行顯示建置版號（release `0.3.14`，測試版 `0.3.14-3-gabc1234`），分得出新舊。
- 驗證：Go 測試（token 檔優先、被拒才登入、token 檔 0600、伺服器錯誤原文、安裝器輸出、安裝器查詢按鈕與版號）。無頭瀏覽器點安裝器按鈕：成功、密碼錯、API 連不上（模擬伺服器）。雲端模擬 19.07.10／25.12.6 容器＋模擬伺服器，無頭瀏覽器測 VPN 關閉刷新、查詢失敗、已連線自動查與刷新（不登入）、帳號錯誤停止時仍顯示。未實測：真路由器、真伺服器回的字串格式。

### D14. 流量速率圖由主程式記最近 3 分鐘（2026-12-28，使用者要求）

- 原本頁面自己輪詢算速率，每次打開都從零開始。改成 kmvpn 每 3 秒記一點（實際間隔算速率），最多 60 點，放記憶體和 `status.json`（tmpfs，不寫快閃記憶體）；頁面直接畫，打開就有最近 3 分鐘。kmvpn 重啟就清空。
- 第一次連上前不記（連上就算沒流量也開始畫）；斷線記 0。計數沒變且 60 點全是 0 時不再寫檔。VPN 停止時不顯示圖（不再取樣，資料是舊的）。
- 舊版 kmvpn 沒有 `rate` 欄位時不顯示圖（套件一起更新）。

### D15. 模擬伺服器提供 HTTPS（2026-12-29）

- kmvpn 的 API 網址只收 https（2026-12-23 起），TESTING.md 填的 `http://10.0.2.2:18080` 連不上。模擬伺服器另開 https :18081，自簽憑證第一次啟動產生 `mockserver.crt`／`.key`（之後沿用，`-ip` 不在憑證內才重做），虛擬機把它附加到 `/etc/ssl/certs/ca-certificates.crt`。kmvpn 不加測試用的略過驗證開關。http :18080 保留給不經 kmvpn 的工具。
