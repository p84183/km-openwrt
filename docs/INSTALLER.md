# 電腦端安裝器

`kmvpn-installer` 在 Windows／macOS／Linux 上經 SSH 把 kmvpn 裝到 OpenWrt 路由器並套用設定，適合批次部署或不想開 LuCI 時用。單一執行檔，Release 附各平台版本（`kmvpn-installer-windows-amd64.exe`、`-darwin-arm64`、`-darwin-amd64`、`-linux-amd64`、`-linux-arm64`）。

## 設定檔

預設讀目前目錄的 `kmvpn-installer.json`（`-config` 可改）。外層是安裝器自己的資料；`settings` 是 [SETTINGS.md](SETTINGS.md) 的格式（LuCI「備份」tab 匯出的檔案可以直接放進來），原樣交給路由器的 `kmvpn settings import` 驗證套用。

```json
{
  "router": "192.168.1.1",
  "ssh_port": 22,
  "root_password": "",
  "feed_token": "example-feed-token",
  "settings": {
    "format": "kmvpn-settings",
    "version": 1,
    "secrets_included": true,
    "settings": {
      "vpn": {
        "enabled": true,
        "account": "12345",
        "password": "example-password",
        "line_id": 7,
        "mode": "smart",
        "kill_switch": true
      },
      "update": {
        "auto_upgrade": true,
        "upgrade_time": "04:00"
      }
    }
  }
}
```

| 欄位 | 說明 |
|---|---|
| `router` | 路由器位址（必填） |
| `ssh_port` | 預設 22 |
| `root_password` | 選填；沒寫就執行時輸入（不回顯） |
| `feed_url` | 空 = 預設私有 feed；自訂必須是 `https://` |
| `feed_token` | 私有 feed 的唯讀 token；沒寫用 `settings.update.token` |
| `settings` | 共用設定；欄位不存在 = 不動路由器現有值 |

**這個檔案等同鑰匙**（帳號密碼、feed token，可能還有 root 密碼）。不要外流、不要進版控；macOS／Linux 上 `chmod 600`（權限太寬會警告）。寫了 root 密碼的話，裝完就刪掉。

## 執行

```bash
./kmvpn-installer                 # 讀 ./kmvpn-installer.json
./kmvpn-installer -config 家裡.json
```

1. SSH 連路由器，偵測 CPU 架構、套件管理員（apk／opkg）、目前版本。
2. 從 feed 下載對應架構的 `kmvpn` + `luci-app-kmvpn`。已是最新版就跳過，只套用設定（重跑結果一樣）；路由器比 feed 新時警告後降版重裝。
3. 上傳到路由器，路由器端再驗一次：`files.txt` SHA256，加上內嵌 pin 公鑰的簽章（apk 逐一 verify、opkg 驗 `Packages`），套件名稱與版號要等於 feed `VERSION`。公鑰不從 feed 下載（[DECISIONS D6g](DECISIONS.md)）。安裝期間 kill switch 維持封鎖，VPN 中斷幾秒；失敗時服務回到安裝前的啟停狀態。
4. 上傳 `settings` 並執行 `kmvpn settings import`（驗證、備份、失敗還原、依 on/off 啟停）。
5. 讀 `kmvpn status`：防護、NTP 直連、硬體加速有錯誤，設定開啟卻沒在跑，或逾時沒連上，都以非零碼結束。

秘密不進 log、不進指令參數：設定檔經 SSH 寫成路由器上 0600 的暫存檔，匯入後即刪。

## SSH host key

第一次連線把 host key 指紋記在 `~/.kmvpn-installer-known-hosts`（`-known-hosts` 可改），之後不符就中止，因為設定裡有秘密。換了路由器或重刷韌體時，刪掉那一行再跑。

## 限制

- 只支援 root 密碼登入（OpenWrt 預設），不支援 SSH 金鑰。
- 路由器要能 SSH（Dropbear 即可，不需要 sftp），也要能上網（缺 `kmod-tun`／`ca-bundle` 時從官方來源下載）。
- 換金鑰後用新版安裝器即可，它會把新公鑰寫到 `/etc/apk/keys/km-openwrt-kmvpn.pem`（25.12 真機未驗證）。
