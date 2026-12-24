# 電腦端安裝器

`kmvpn-installer` 在 Windows／macOS／Linux 上經 SSH 把 kmvpn 裝到 OpenWrt 路由器並套用設定，適合批次部署或不想開 LuCI 時用。單一執行檔，Release 附各平台版本（`kmvpn-installer-windows-amd64.exe`、`-darwin-arm64`、`-darwin-amd64`、`-linux-amd64`、`-linux-arm64`）。三種用法：雙擊開網頁表單、給 `-config` 讀設定檔、批次逐台跑 `-config`。

## 設定檔

網頁表單儲存與 CLI 讀取共用目前目錄的 `kmvpn-installer.json`（CLI 用 `-config` 指定）。外層是安裝器自己的資料；`settings` 是 [SETTINGS.md](SETTINGS.md) 的格式（LuCI「備份」tab 匯出的檔案可以直接放進來），原樣交給路由器的 `kmvpn settings import` 驗證套用。

```json
{
  "router": "192.168.1.1",
  "ssh_port": 22,
  "root_password": "",
  "feed_token": "example-feed-token",
  "settings": {
    "format": "kmvpn-settings",
    "version": 2,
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
        "channel": "stable",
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
| `feed_url` | 空 = 預設公開 feed；自訂必須是 `https://` |
| `feed_token` | 選填（僅 CLI）：自架私有 feed 的唯讀 token，預設公開 feed 不用寫；沒寫用 `settings.update.token`（同樣選填）。網頁表單沒有這個欄位、也不沿用或寫回它 |
| `settings` | 共用設定；欄位不存在 = 不動路由器現有值（version 1 檔案的 channel 除外，視同 stable） |

更新 channel 放在 `settings.update.channel`（`stable`／`test`，沒寫 = stable）：安裝器從該 channel 下載套件，同一份 settings 也會把 channel 存到路由器，之後的線上／自動更新跟著它。未知值直接拒絕。網頁表單沒有 channel 欄位，表單安裝用 stable（同其他進階欄位，覆蓋儲存時不保留）。

**這個檔案等同鑰匙**（帳號密碼、feed token，可能還有 root 密碼）。不要外流、不要進版控；macOS／Linux 上 `chmod 600`（權限太寬會警告）。寫了 root 密碼的話，裝完就刪掉。

## 執行

### 網頁表單（雙擊）

不給 `-config` 直接執行（雙擊執行檔）會在本機開網頁表單：只綁 `127.0.0.1` 的隨機 port、網址帶隨機 token，自動開瀏覽器（開不了就印出網址自己貼）。填路由器位址、root 密碼、帳號密碼、線路／模式／四項防護／on-off（預設同 LuCI）後按「安裝」。線路選單開啟時直接抓最新清單（`GetLines` 不需帳號，`Account=0`，同 App 登入前與 `scripts/update-lines.sh`；官方 https 位址，表單不能改），依國家分組：選國家 = 任一線路（`server_id` 0）、選指定伺服器 = 只用那台，語意同 LuCI；抓不到會自動重試（2／5／10 秒間隔，加上首次共四次嘗試），都失敗才顯示原因、手動填 `line_id`／`server_id` 的欄位與「重新抓取」按鈕（按鈕按下同樣走一輪重試，成功後更新選單並帶入手動填的值），頁面顯示進度與成敗；第一次連線的 SSH host key 指紋會顯示在頁面，確認後才送出密碼。裝完按「關閉」結束安裝器，分頁會自動關閉（瀏覽器擋下時頁面會提示手動關閉此分頁）。

「儲存設定檔」把表單寫到 `./kmvpn-installer.json`（權限 0600，Windows 盡力；覆蓋既有檔案前會先問）。儲存一律包含秘密（root 密碼、帳號密碼），不另外詢問；feed token 不寫入（表單沒有欄位，既有檔案裡的也不沿用，覆蓋儲存後就沒了，私有 feed 改用 CLI 設定檔）。下次開啟表單會自動讀取預填：非秘密欄位直接填好；root 密碼也直接預填（欄位旁的眼睛可切換顯示／隱藏，清空送出就不使用已儲存的密碼），帳號密碼則留空並提示「已儲存，留空沿用」，由安裝器沿用已儲存的值（只沿用給同一帳號）。取捨：root 密碼是唯一會經本機 token 路徑的 prefill API 進到頁面的秘密——不進頁面原始碼、URL 或 log，`autocomplete` 關閉，CSP／Host／Origin／no-store 防護不變——換來不用每次重打、也能確認存的是哪一組；其餘秘密維持不進頁面，暴露範圍只放大這一個欄位。改了路由器位址或 SSH port 又沒動預填的 root 密碼時，表單會提示、安裝器也會拒絕沿用，要清空欄位重新輸入，避免舊密碼被帶到另一台路由器（手打的同值放行）。只有 `router`（或再加 `feed_token`）、沒有 `settings` 的手寫檔案也能預填（設定由表單補上，`feed_token` 表單不沿用；CLI 仍需要 `settings`）。設定檔損壞時頁面顯示錯誤，可重新填寫覆蓋。表單只管理上面列的欄位，覆蓋時檔案裡其他設定（例如進階欄位）不會保留；`feed_url` 例外，會沿用已儲存的值。

### CLI 設定檔

```bash
./kmvpn-installer -config kmvpn-installer.json
./kmvpn-installer -config 家裡.json
```

給了 `-config` 就走 CLI，行為與之前相同：`root_password` 沒寫就執行時輸入（不回顯）。

### 批次

每台路由器一份設定檔，逐台跑（失敗以非零碼結束，可用 shell 判斷）：

```bash
for f in router-*.json; do ./kmvpn-installer -config "$f" || echo "$f 失敗"; done
```

### 安裝流程（三種用法共用）

1. SSH 連路由器，偵測 CPU 架構、套件管理員（apk／opkg）、目前版本。
2. 從 feed 下載對應架構的 `kmvpn` + `luci-app-kmvpn`。已是最新版就跳過，只套用設定（重跑結果一樣）；路由器比 feed 新時警告後降版重裝。
3. 上傳到路由器，路由器端再驗一次：`files.txt` SHA256，加上內嵌 pin 公鑰的簽章（apk 逐一 verify、opkg 驗 `Packages`），套件名稱與版號要等於 feed `VERSION`。公鑰不從 feed 下載（[DECISIONS D6g](DECISIONS.md)）。安裝期間 kill switch 維持封鎖，VPN 中斷幾秒；失敗時服務回到安裝前的啟停狀態。
4. 上傳 `settings` 並執行 `kmvpn settings import`（驗證、備份、失敗還原、依 on/off 啟停）。
5. 讀 `kmvpn status`：防護、NTP 直連、硬體加速有錯誤，設定開啟卻沒在跑，或逾時沒連上，都以非零碼結束。

秘密不進 log、不進指令參數：設定檔經 SSH 寫成路由器上 0600 的暫存檔，匯入後即刪。

## SSH host key

第一次連線把 host key 指紋記在 `~/.kmvpn-installer-known-hosts`（`-known-hosts` 可改），之後不符就中止，因為設定裡有秘密。網頁表單第一次連線先在頁面顯示指紋、確認後才記錄並送出密碼；CLI 維持記錄後印出指紋。換了路由器或重刷韌體時，刪掉那一行再跑。

## 限制

- 只支援 root 密碼登入（OpenWrt 預設），不支援 SSH 金鑰。
- 路由器要能 SSH（Dropbear 即可，不需要 sftp），也要能上網（缺 `kmod-tun`／`ca-bundle` 時從官方來源下載）。
- 換金鑰後用新版安裝器即可，它會把新公鑰寫到 `/etc/apk/keys/km-openwrt-kmvpn.pem`（25.12 真機未驗證）。
