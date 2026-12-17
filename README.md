# km-openwrt

KM VPN 的 OpenWrt 路由器版本。協定、API 與連線行為移植自 km-android 和 km-ios，讓整台路由器（和連上它的所有裝置）走 KM VPN。

- `kmvpn`：常駐程式（Go，靜態編譯，無額外相依）
- `luci-app-kmvpn`：LuCI 設定頁（服務 → KM VPN）

協定說明見 [docs/PROTOCOL.md](docs/PROTOCOL.md)，更新來源（feed）見 [docs/FEED.md](docs/FEED.md)，設計決策與待辦見 [docs/DECISIONS.md](docs/DECISIONS.md)，自己測試的步驟見 [docs/TESTING.md](docs/TESTING.md)。

## 建置

需要 Go 1.26 以上；go.mod 指定 toolchain go1.27.4，本機的 Go（1.21 以後）會自動下載這個版本，不需要 OpenWrt SDK。

```bash
./build.sh            # 全部架構
./build.sh mipsel     # 只建 mipsel
```

產出在 `dist/`：

| 檔案 | 適用的 OpenWrt 架構（`opkg print-architecture`） | 常見晶片 |
|---|---|---|
| `kmvpn_*_mipsel.ipk` | mipsel_24kc, mipsel_74kc, mipsel_mips32 | MT7621、MT7628、MT7620 |
| `kmvpn_*_mips.ipk` | mips_24kc, mips_mips32 | ath79（QCA9558、AR9344…） |
| `kmvpn_*_armv7.ipk` | arm_cortex-a7/a9/a15… | IPQ40xx、MT7623、Raspberry Pi 2 |
| `kmvpn_*_armv5.ipk` | arm_arm926ej-s、arm_xscale 等舊 ARM | Kirkwood、舊 NAS |
| `kmvpn_*_aarch64.ipk` | aarch64_cortex-a53/a72、aarch64_generic | MT7981/MT7986、IPQ807x、Raspberry Pi 3/4/5 |
| `kmvpn_*_x86_64.ipk` | x86_64 | 軟路由、VM |
| `kmvpn_*_i386.ipk` | i386_* | 舊 x86 |
| `luci-app-kmvpn_*_all.ipk` | 全部 | |

push 到 GitHub 時 Actions 會自動建置 ipk 與 apk；打 `v*` tag 會把它們附在 Release 上。本機要建 apk 時，設定 `APK=<OpenWrt SDK>/staging_dir/host/bin/apk`（只能在 Linux 上）。

### apk 簽章金鑰

CI 用 GitHub secret `APK_SIGN_KEY`（ECDSA prime256v1 私鑰，PEM 格式）簽 `.apk`，並把對應的公鑰輸出成 `dist/km-openwrt.pem`。沒設定 secret 時一般 build 會產生未簽章的套件並顯示警告，打 `v*` tag 則會直接失敗，避免發佈未簽章的版本。

第一次設定（在自己的電腦上做，私鑰不要放進 repo）：

```bash
scripts/genkey.sh                       # 產生 ~/.km-openwrt-keys/km-openwrt.key 與 .pem
gh secret set APK_SIGN_KEY -R p84183/km-openwrt < ~/.km-openwrt-keys/km-openwrt.key
```

私鑰請另外備份。換了金鑰，所有路由器都要重新安裝新的公鑰。本機建置時設定 `APK_SIGN_KEY=<私鑰路徑>` 也會簽章。

## 安裝

OpenWrt 25.12 以後用 `.apk`，24.10 以前（以及 GL.iNet 原廠韌體）用 `.ipk`。`.apk` 只能在 GitHub Actions 產生（見 Releases）。

OpenWrt 25.12+：

`.apk` 套件由 CI 用本專案的金鑰簽章。路由器預設只信任 OpenWrt 官方金鑰，所以第一次要先把我們的公鑰 `km-openwrt.pem`（跟套件一起放在 Release 裡）裝進 `/etc/apk/keys/`，否則安裝會出現 `UNTRUSTED signature`。公鑰只要裝一次，之後升級（包括從 LuCI 的 System → Software 上傳安裝）都不用再處理。

不想用 SSH 的話，可以在 LuCI 安裝官方的 `luci-app-filemanager`，用它把公鑰上傳到 `/etc/apk/keys/`（步驟見 docs/TESTING.md 的 C 段）。

`kmvpn` 套件本身也帶著這把公鑰（安裝到 `/etc/apk/keys/km-openwrt.pem`），所以第一次也可以不先複製公鑰，直接用 `apk add --allow-untrusted` 安裝；裝完之後路由器就信任我們的金鑰了。

```bash
scp -O km-openwrt.pem kmvpn-*-aarch64.apk luci-app-kmvpn-*.apk root@192.168.1.1:/tmp/
ssh root@192.168.1.1
cp /tmp/km-openwrt.pem /etc/apk/keys/      # 只有第一次需要
apk update
apk add /tmp/kmvpn-*.apk /tmp/luci-app-kmvpn-*.apk
```

沒有公鑰時（例如本機建的未簽章套件），可以用 `apk add --allow-untrusted ...` 跳過檢查，但這樣 apk 不會發現檔案被竄改，只建議測試時用。

OpenWrt 24.10 以前：

```bash
scp dist/kmvpn_*_mipsel.ipk dist/luci-app-kmvpn_*_all.ipk root@192.168.1.1:/tmp/
ssh root@192.168.1.1
opkg update
opkg install /tmp/kmvpn_*.ipk /tmp/luci-app-kmvpn_*.ipk
```

需要的套件（opkg 會自動安裝）：`kmod-tun`、`ca-bundle`。安裝後大約多佔 6.5–8MB 空間（依架構：aarch64 約 6.7MB，mips/mipsel 約 8MB）。

安裝時會自動建立防火牆區域 `kmvpn`（masquerade + MSS clamping）以及 `lan → kmvpn` 的轉送規則。

### 之後升級

裝過一次之後，可以讓路由器自己從私有的更新來源（feed）下載新版：在 LuCI「服務 → KM VPN → 進階設定」最下方的「更新來源」填上唯讀 token，然後在路由器上執行 `kmvpn-upgrade`。來源網址隨時可以改。設定步驟見 [docs/FEED.md](docs/FEED.md)。

## 設定

LuCI：**服務 → KM VPN**，填帳號、密碼、選線路，按「儲存並套用」。線路清單一開始就有（套件內建建置當時 API 回傳的清單），打開頁面時會在背景更新成最新的。頁面語言跟著 LuCI 的「系統 → 系統 → 語言」（繁體中文／English）。

或用指令：

```bash
uci set kmvpn.main.account='12345678'
uci set kmvpn.main.password='你的密碼'
uci set kmvpn.main.mode='global'      # 或 smart：只有中國大陸 IP 走 VPN
uci set kmvpn.main.enabled='1'
uci commit kmvpn
/etc/init.d/kmvpn restart
```

查看狀態與記錄：

```bash
kmvpn status
kmvpn lines           # 取得最新線路清單，有變才寫入快取 /etc/kmvpn/lines.json
kmvpn cnip status     # 大陸 IP 清單：來源、日期、筆數、上次線上檢查
kmvpn cnip update     # 立即檢查 APNIC，清單有變就更新並套用（不會斷線）
logread -e kmvpn
```

## 程式結構

```
cmd/kmvpn/            主程式（run / lines / status）
internal/proto/       封包格式
internal/api/         HTTP API 與網域備援
internal/tunnel/      UDP / TCP 傳輸
internal/netcfg/      TUN、ioctl、netlink 路由（Linux）
internal/client/      連線主迴圈、重連、狀態檔
openwrt/kmvpn/        init script、UCI 設定、防火牆、hook
openwrt/luci-app-kmvpn/  LuCI 頁面
tools/mkipk/          不用 SDK 的 ipk 打包工具
scripts/gen-cn-ip.sh  從 APNIC 產生大陸 IP 清單
scripts/vm.sh         開 OpenWrt 虛擬機測試
tools/mockserver/     模擬的 KM API 與 VPN 伺服器
```
