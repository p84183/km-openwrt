# 電腦端安裝器

`kmvpn-installer` 在 Windows／macOS／Linux 上執行，經 SSH 把 kmvpn
裝到 OpenWrt 路由器並套用設定，適合批次部署或不想開 LuCI 的時候。
單一執行檔、免安裝，Release 附各平台版本
（`kmvpn-installer-windows-amd64.exe`、`-darwin-arm64`、`-darwin-amd64`、
`-linux-amd64`、`-linux-arm64`）。

## 設定檔

預設讀目前目錄的 `kmvpn-installer.json`（`-config` 可改路徑）。
外層是安裝器自己的資料，`settings` 裡是共用設定文件
（[SETTINGS.md](SETTINGS.md) 的格式，LuCI「備份」tab 匯出的檔案
可以直接放進來），原樣交給路由器端的 `kmvpn settings import`
驗證套用，安裝器不另做一份驗證。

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
        "kill_switch": true,
        "dns_redirect": false,
        "block_ipv6": true,
        "ntp_direct": true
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
| `ssh_port` | SSH port，預設 22 |
| `root_password` | 選填：有寫就用，沒寫執行時輸入（不回顯、不落地） |
| `feed_url` | 更新來源，空 = 預設私有 feed；自訂來源必須是 `https://` 網址（安裝器會擋 http，token 不能明文送出） |
| `feed_token` | 私有 feed 的唯讀 token；沒寫時用 `settings.update.token` |
| `settings` | 共用設定文件；欄位不存在 = 不動路由器現有值 |

**這個檔案等同鑰匙**：含帳號密碼、feed token，可能還有 root 密碼。
不要外流、不要進版控；macOS／Linux 上建議 `chmod 600`
（權限太寬時安裝器會警告）。批次部署把 root 密碼寫進去最方便，
也最危險，裝完就刪掉檔案或至少移出共用目錄。

## 執行

```bash
./kmvpn-installer                 # 讀 ./kmvpn-installer.json
./kmvpn-installer -config 家裡.json
```

流程：

1. SSH 連路由器（root 密碼登入），偵測 CPU 架構與套件管理員
   （apk／opkg）、目前 kmvpn 與 LuCI 版本。
2. 用 feed token 從私有 feed 下載對應架構的 `kmvpn` +
   `luci-app-kmvpn` 最新版（`files.txt` 校驗，見 [FEED.md](FEED.md)）。
   已是最新版就跳過下載安裝，只套用設定（重跑冪等）。
3. 上傳到路由器暫存目錄（連 `files.txt` 一起），路由器端再驗一次：
   `files.txt` SHA256（大小寫不拘），apk 用內嵌在安裝器執行檔裡的
   pin 公鑰逐一 `apk --keys-dir … verify`（只認這把鑰；verify 通過後
   把 pin 公鑰寫到 `/etc/apk/keys/km-openwrt-kmvpn.pem`，換鑰後
   `apk add` 才不會被舊鑰擋下，手放的 `km-openwrt.pem` 不覆寫；
   尚未在 25.12 真機驗證），opkg 用內嵌的 usign 公鑰驗簽章過的
   `Packages` 索引再比對每個 `.ipk`（全新路由器的 `/etc/opkg/keys/`
   只有 OpenWrt 官方公鑰，不能拿來驗我們的索引）。兩條路都查每個
   套件內部的名稱與版號跟 feed `VERSION` 一致、且各恰好一份，
   舊的已簽套件不能冒充新版。公鑰不從 feed 下載：feed 不是信任根。
   安裝失敗時服務回到安裝前的啟停狀態，原本關閉的 VPN 不會被打開；
   路由器版本比 feed 新時會警告並降版重裝。
   缺 `kmod-tun`／`ca-bundle` 時先更新套件清單，路由器要能上網。
   安裝期間 kill switch 維持封鎖（同更新流程，見 DECISIONS D6），
   VPN 會中斷幾秒。
4. 上傳 `settings` 並執行 `kmvpn settings import`：驗證、備份、
   失敗還原、依 on/off 啟停都由它負責。
5. 讀 `kmvpn status` 回報連線狀態；防護／NTP 直連／硬體加速
   任一沒生效、設定開啟卻是 stopped、或逾時還沒連上時，
   以非零碼結束。

秘密不進 log、不進指令參數：密碼只用在 SSH 登入，設定檔經 SSH
通道寫入路由器 0600 的暫存檔，匯入後即刪。

## SSH host key

第一次連線把路由器 host key 指紋記錄在
`~/.kmvpn-installer-known-hosts`（`-known-hosts` 可改），之後指紋
不符就中止——設定裡有秘密，不能送到另一台機器。換了路由器
（或重刷韌體換了 host key）時，刪掉檔案裡那一行再跑。

## 限制

- 只支援 root 密碼登入（OpenWrt 預設），不支援 SSH 金鑰登入。
- 路由器要能 SSH（Dropbear 即可，不需要 sftp）。
- 公鑰內嵌在安裝器執行檔裡（正本是 repo 的 `key/`，換鑰流程見
  FEED.md）；驗證一律用內嵌的 pin 公鑰，verify 通過後把 pin 公鑰
  寫到 `/etc/apk/keys/km-openwrt-kmvpn.pem`（手放的
  `km-openwrt.pem` 不覆寫），所以換鑰後用新版安裝器即可，不必先
  手動更新路由器上的公鑰（尚未在 25.12 真機驗證）。opkg 每次用
  內嵌公鑰驗索引。
