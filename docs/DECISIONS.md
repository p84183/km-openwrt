# 決策紀錄與 TODO

## 決策

### D1. 實作語言：先用 Go（2026-10-21）

- 協定是自訂的明文封包加上 HTTPS/JSON API（見 [PROTOCOL.md](PROTOCOL.md)），不需要特殊函式庫，任何語言都寫得出來，差別在體積與建置成本。
- 實測 `-ldflags "-s -w"` 的執行檔約 5.5–6MB，ipk 約 2.1–2.4MB（gzip），RAM 約 10–15MB。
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

### D4. 路由器的行為對齊 App

- 預設以 Android（ClientType=2）身分登入，可在 LuCI 進階設定改。
- 帳號用「帳號 + 密碼」（呼叫 `/Member/Login` 換 token），或直接填 token。
- 兩種模式：全域、智能（只有中國大陸 IP 走 VPN）。
- 大陸 IP 清單用 `scripts/gen-cn-ip.sh` 從 APNIC 公開資料產生，不直接複製 App 內的檔案。
- LAN 流量透過防火牆區域 `kmvpn`（綁定 `kmvpn0`、masquerade、MSS clamping）轉出。

### D5. 程式碼放在 GitHub private repo

- `p84183/km-openwrt`：private。
- `p84183/km-android`、`p84183/km-ios`：使用者希望也推到 GitHub（private），方便跨電腦。
  原始 origin 是公司 gitlab，使用者已於 2026-10-21 自行推送，兩個 repo 都是 private（另加 `github` remote，不更動 origin）。

## TODO

- [ ] **實機測試**：還沒在真的 OpenWrt 上跑過。先用 ARM64 VM（QEMU + armsr/armv8 映像，Apple Silicon 可硬體加速、與 MT7981 同架構）或手邊路由器驗證：安裝、TUN 建立、netlink 路由、防火牆 NAT、LuCI 頁面。
- [ ] 用真實帳號對正式伺服器測試登入、資料轉送、`SHOULD_CHANGE_SERVER` 換伺服器。
- [ ] 確定目標機型；若有低階機（≤16MB flash / ≤64MB RAM）需求，評估改寫成 C，或用 UPX 壓縮 Go 執行檔。
- [ ] OpenWrt 24.10 之後的 snapshot／25.x 改用 apk 套件格式，需要另外產生 `.apk`。
- [ ] 智能模式的 DNS 處理（App 的 `DnsInterruptManager`：非大陸 IP 的 DNS 回應改問 8.8.8.8）。
- [ ] 斷線重連期間 LAN 流量會走 WAN（沒有 kill switch），評估是否加選項。
- [ ] IPv6：目前只處理 IPv4，LAN 的 IPv6 流量不會經過 VPN。
- [ ] 加上 OpenWrt SDK 用的 `Makefile`（golang-package.mk），讓套件可以進正式 feed、對應精確的 Architecture。
- [ ] 大陸 IP 清單改成可線上更新（App 有 `RouteTableManager.processRemoteWebData`）。
- [ ] LuCI：顯示線路的國旗／英文名稱，切換語言。
