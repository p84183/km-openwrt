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

### D4e. 大陸 IP 清單線上更新（2026-12-15，預設開啟）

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
- PR #8 的 kill switch 合併後，它的 nft 大陸 IP set 也要在更新時一起換掉（目前 kill switch 的表在整個執行期間不變）。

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
- **DNS 選項移到進階設定**：App 只有「模式」，DNS 跟著模式自動決定；路由器版預設「自動」效果相同，只在排除問題時才需要改。

### D4b. API 網域（2026-10-21）

- 預設只用 `https://kmvpn.net`，LuCI 可改成其他網址。
- 「備援網域」開關（預設關）：開啟後連不上時，依 App 的方式改試每月產生的 `*.xyz` 網域，最後再試 kmvpn.net。
- 2026-10 實測：當月兩個 `.xyz` 網域都查不到 DNS 記錄，只有 kmvpn.net 有回應。

### D5. 程式碼放在 GitHub private repo

- `p84183/km-openwrt`：private。
- `p84183/km-android`、`p84183/km-ios`：使用者希望也推到 GitHub（private），方便跨電腦。
  原始 origin 是公司 gitlab，使用者已於 2026-10-21 自行推送，兩個 repo 都是 private（另加 `github` remote，不更動 origin）。

### D7. 不處理 IPv6（2026-12-14）

- 使用者決定不做 IPv6：不透過 VPN 傳送 IPv6，也不額外封鎖 LAN 的 IPv6。kmvpn 只處理 IPv4。
- 目前的行為：智能模式下，大陸網域的 AAAA 查詢回空，讓這些網站改用 IPv4 走 VPN；全域模式不處理 AAAA。

## TODO

最後整理：2026-12-15（對照 main 與 PR #1–#9）。最新正式版是 v0.3.3（2026-11-25）；之後合併的 NTP 直連（#4）、ClientType 7（#5）還沒有發新版。

### 已完成

- [x] 虛擬機測試（步驟見 TESTING.md）（2026-10-21，QEMU ARM64，OpenWrt 24.10.8 用 ipk、25.12.6 用 apk，搭配本機模擬伺服器）：安裝與相依套件、防火牆區域、UDP/TCP 登入、全域/智能路由、封包往返、斷線偵測與重連、停止後清除路由、LuCI 狀態與線路載入都正常。
- [x] 真實帳號測試（2026-10-21，虛擬機連正式伺服器）：API 登入、自動選線路、UDP 與 TCP 都連得上；全域模式對外 IP 變成深圳阿里雲，大陸網站正常，國外網站（Google 等）連不上（伺服器端看來只放行大陸流量）。
- [x] 智能模式的 DNS 分流（v0.3.0）：kmvpn 內建 DNS 轉發（127.0.0.1:53535），dnsmasq 連線時改轉給它；A 查詢同時問 VPN 的 DNS 與境外 DNS（預設 8.8.8.8），VPN 的答案是大陸 IP 就用它（走 VPN），否則用境外答案（走原本網路）；大陸網域的 AAAA 回空，避免 IPv6 繞過 VPN。實測百度、bilibili 走 VPN，Google、YouTube 走原本網路且都能開。
- [x] OpenWrt 25.12 改用 apk：CI 用官方 SDK 裡的 `apk mkpkg` 產生 `.apk`（`scripts/mkapk.sh`）。
- [x] apk 套件簽章（PR #2，v0.3.3 起）：路由器裝一次 `km-openwrt.pem` 後就不用 `--allow-untrusted`。
- [x] NTP 校時不走 VPN（PR #4，見 D4c）。
- [x] 路由器改用專屬 ClientType 7（PR #5，見 D4）。
- [x] CI 改用 Node 24 版 Actions、artifact 只留 3 天（PR #3、#6）。
- [x] 穩定度測試腳本（PR #7，`scripts/soak.sh`、`scripts/soak-report.py`，步驟見 TESTING.md「D. 穩定度測試」）。實際跑測要等實體路由器（見下方「實體路由器完整測試」）。
- [x] 大陸 IP 清單線上更新（見 D4e）。待在虛擬機與實體路由器照 TESTING.md「確認大陸 IP 清單線上更新」實測。
- [x] LuCI 線路選單比照 App（預設值＋快取＋背景更新）、國旗、英文名稱、中英切換，DNS 移到進階（見 D4f）。待在虛擬機與實體路由器的 LuCI 照 TESTING.md「確認 LuCI 線路選單與語言」實際看過。

### 已寫好、等合併（PR 開著，都可以直接合併）

- [ ] Kill switch 與強制區網 DNS（PR #8，設計見 PR 裡的 D4d）。cloud CI 已用網路命名空間測過 19 種情況；合併後還要在虛擬機與實體路由器照 TESTING.md「確認 kill switch」實測。
- [ ] 自建私有更新來源 feed 與 `kmvpn-upgrade`（PR #9，設計見 PR 裡的 D6 與 FEED.md）。合併後使用者要自己建 `p84183/km-openwrt-feed`、設定 `OPKG_SIGN_KEY`、`FEED_DEPLOY_KEY` 兩個 secret。
- 注意：#8、#9 也改到這份文件，合併後可能要解衝突（我會處理）。

### 待辦（依建議順序）

1. [ ] 發新版本：使用者看完、合併上面的 PR 後，再決定何時打 tag（tag 要在使用者的 Mac 上推，cloud 不能推 tag）。
2. [ ] **實體路由器完整測試**（建議 MT7981 機型，例如 GL.iNet MT3000）：LAN 裝置經 NAT 走 VPN（虛擬機只測了路由器本身的流量）、kill switch、NTP 直連、DNS 分流。使用者的測試機每天要關機，長時間測試改成每天 8–10 小時分段做（`scripts/soak.sh`，每天 8–10 小時、連續 3–5 天）。
3. [ ] **伺服器要求換線**：用真實帳號觸發 `SHOULD_CHANGE_SERVER`，確認會自動換到別的伺服器（登入、資料轉送已在 2026-10-21 測過）。
4. [ ] **MIPS 機型實測**：目前只在 ARM64 虛擬機測過，`mips`／`mipsel` 套件只有編譯，沒在真的 MIPS 路由器跑過（記憶體用量、效能）。
5. [ ] **自訂分流規則**：讓使用者在 LuCI 指定某些網域／IP 一定走 VPN 或一定直連（智能模式補強）。
6. [ ] 確定目標機型；若有低階機（≤16MB flash / ≤64MB RAM）需求，評估改寫成 C，或用 UPX 壓縮 Go 執行檔。
7. [ ] 加上 OpenWrt SDK 用的 `Makefile`（golang-package.mk），讓套件可以進正式 feed、對應精確的 Architecture（自建 feed 做好後優先度低）。

### 不做

- IPv6（見 D7）。
