# km-openwrt

KM VPN 的 OpenWrt 路由器版，協定與行為移植自 km-android、km-ios：整台路由器和連上它的裝置走 KM VPN。

- `kmvpn`：常駐程式（Go，靜態編譯）
- `luci-app-kmvpn`：LuCI 設定頁（服務 → KM VPN）

文件：[協定](docs/PROTOCOL.md)、[決策](docs/DECISIONS.md)、[待辦](docs/TODO.md)、[測試](docs/TESTING.md)、[更新來源](docs/FEED.md)、[設定檔格式](docs/SETTINGS.md)、[電腦端安裝器](docs/INSTALLER.md)、[下載頁部署](docs/SITE.md)。

## 建置

需要 Go 1.21 以上（會自動下載 go.mod 指定的 toolchain），不需要 OpenWrt SDK。

```bash
./build.sh            # 全部架構
./build.sh mipsel     # 只建 mipsel
```

產出在 `dist/`：

| 檔案 | OpenWrt 架構（`opkg print-architecture`） | 常見晶片 |
|---|---|---|
| `kmvpn_*_mipsel.ipk` | mipsel_24kc, mipsel_74kc, mipsel_mips32 | MT7621、MT7628、MT7620 |
| `kmvpn_*_mips.ipk` | mips_24kc, mips_mips32 | ath79（QCA9558、AR9344…） |
| `kmvpn_*_armv7.ipk` | arm_cortex-a7/a9/a15… | IPQ40xx、MT7623、Raspberry Pi 2 |
| `kmvpn_*_armv5.ipk` | arm_arm926ej-s、arm_xscale 等 | Kirkwood、舊 NAS |
| `kmvpn_*_aarch64.ipk` | aarch64_cortex-a53/a72、aarch64_generic | MT7981/MT7986、IPQ807x、Raspberry Pi 3/4/5 |
| `kmvpn_*_x86_64.ipk` | x86_64 | 軟路由、VM |
| `kmvpn_*_i386.ipk` | i386_* | 舊 x86 |
| `luci-app-kmvpn_*_all.ipk` | 全部 | |

CI 建置 ipk 與 apk；PR 與 main 的建置不載入 secret、不簽章，只有 `v*` tag 簽章並發 Release（見 [FEED.md](docs/FEED.md)）。本機建 apk 要在 Linux 上設 `APK=<SDK>/staging_dir/host/bin/apk`。

### 簽章金鑰

公鑰正本在 `key/km-openwrt.pem`（apk）與 `key/km-openwrt.usign.pub`（opkg），每次建置都包進套件；私鑰放在 GitHub secret，與正本不符時建置失敗。

```bash
scripts/genkey.sh      # 產生 ~/.km-openwrt-keys/ 下的私鑰（另外備份）
gh secret set APK_SIGN_KEY -R p84183/km-openwrt < ~/.km-openwrt-keys/km-openwrt.key
```

本機建置設 `APK_SIGN_KEY=<私鑰路徑>` 也會簽章。換金鑰見 [FEED.md](docs/FEED.md)。

## 安裝

25.12 以後用 `.apk`，24.10 以前（含 GL.iNet 原廠韌體）用 `.ipk`。三種方式：

1. **只裝 LuCI 套件**（所有架構同一個檔）：打開「服務 → KM VPN」按「安裝」，頁面依 CPU 從 feed 下載 kmvpn 並安裝（[DECISIONS D6b](docs/DECISIONS.md)）。Release／feed 的 LuCI 套件內建唯讀 token，token 欄留空即可；這個套件因此等同密鑰，不要外流。自己建置的套件沒有內建 token，要手動填。路由器要能上網（缺 `kmod-tun`、`ca-bundle` 時從官方來源下載）。
2. **電腦端安裝器**：經 SSH 一次裝好並套用設定，適合批次部署（[INSTALLER.md](docs/INSTALLER.md)）。
3. **手動安裝兩個套件**，見下。

25.12 預設只信任官方金鑰：第一次要把 `km-openwrt.pem` 放進 `/etc/apk/keys/`，否則會 `UNTRUSTED signature`（之後升級不用再放）。`apk add --allow-untrusted` 也能裝，但不檢查竄改，只建議測試用。不用 SSH 的做法見 [TESTING.md](docs/TESTING.md) C 段。

```bash
# 25.12+
scp -O km-openwrt.pem kmvpn-*-aarch64.apk luci-app-kmvpn-*.apk root@192.168.1.1:/tmp/
ssh root@192.168.1.1
cp /tmp/km-openwrt.pem /etc/apk/keys/      # 只有第一次
apk update
apk add /tmp/kmvpn-*.apk /tmp/luci-app-kmvpn-*.apk

# 24.10 以前
scp dist/kmvpn_*_mipsel.ipk dist/luci-app-kmvpn_*_all.ipk root@192.168.1.1:/tmp/
ssh root@192.168.1.1
opkg update
opkg install /tmp/kmvpn_*.ipk /tmp/luci-app-kmvpn_*.ipk
```

相依 `kmod-tun`、`ca-bundle`，約佔 6.5–8MB。安裝時建立防火牆區域 `kmvpn` 與 `lan → kmvpn` 轉送。

防護規則（kill switch、強制區網 DNS、擋 IPv6、NTP 直連）預設用 nftables；核心不支援 nftables set／nat 的機器（例如 Linksys MBE70 的 19.07 廠商韌體）自動改用 iptables + ipset，LuCI 狀態表會顯示用哪一個（[DECISIONS D4h](docs/DECISIONS.md)）。

之後在 LuCI「更新」tab 更新，或開自動更新，見 [FEED.md](docs/FEED.md)。

移除 `kmvpn` 套件（`opkg remove kmvpn`／`apk del kmvpn`）會把 `kmvpn.main.enabled` 設為 `0`，其他設定保留：之後重裝不會自己連上，要在 LuCI 或用 `uci` 重新啟用。升級與重裝不動 `enabled`；只移除 `luci-app-kmvpn` 不影響 kmvpn。寫入失敗時移除照常進行，警告會印出來。

## 設定

LuCI **服務 → KM VPN**：填帳號、密碼、選線路，儲存並套用。

這個頁面的 rpcd ACL 是**管理員等級**：能讀寫密碼與 token、匯出含秘密的設定、執行安裝，等同 root。不要授權給非管理員的 LuCI 帳號。

或用指令：

```bash
uci set kmvpn.main.account='12345678'
uci set kmvpn.main.password='你的密碼'
uci set kmvpn.main.mode='global'      # 或 smart：只有大陸 IP 走 VPN
uci set kmvpn.main.enabled='1'
uci commit kmvpn
/etc/init.d/kmvpn restart
```

```bash
kmvpn status
kmvpn lines           # 取得最新線路清單
kmvpn cnip status     # 大陸 IP 清單狀態
kmvpn cnip update     # 立即更新大陸 IP 清單（不斷線）
logread -e kmvpn
```

## 程式結構

```
cmd/kmvpn/               主程式
cmd/kmvpn-installer/     電腦端安裝器（Windows/macOS/Linux，雙擊網頁表單或 -config，SSH 安裝到路由器）
internal/proto/          封包格式
internal/api/            HTTP API 與網域備援
internal/tunnel/         UDP / TCP 傳輸
internal/netcfg/         TUN、ioctl、netlink 路由與 rule
internal/client/         連線主迴圈、重連、kill switch、NTP、狀態檔
internal/dnsproxy/       內建 DNS 轉發
internal/cnip/           大陸 IP 清單更新
internal/feed/           更新來源（kmvpn-upgrade）
internal/settingsfile/   設定檔匯入／匯出
openwrt/kmvpn/           init script、UCI 設定、防火牆、hook
openwrt/luci-app-kmvpn/  LuCI 頁面
tools/mkipk/             ipk 打包
tools/opkgfeed/          opkg 索引與 usign 簽章
tools/po2lmo/            翻譯檔編譯
tools/mockserver/        模擬 KM API 與 VPN 伺服器
scripts/                 vm.sh（測試虛擬機）、soak.sh（穩定度測試）、gen-cn-ip.sh 等
```
