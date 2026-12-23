# KM VPN 設定檔格式

LuCI「備份」tab 的匯入／匯出，與之後的電腦端安裝器共用這個格式。
路由器端由 `kmvpn settings export|import` 產生與套用
（`internal/settingsfile`），安裝器應直接使用同一份格式定義與驗證規則，
不要另創欄位。

## 檔案

JSON，UTF-8，上限 64 KiB。範例（秘密是假值）：

```json
{
  "format": "kmvpn-settings",
  "version": 1,
  "secrets_included": true,
  "settings": {
    "vpn": {
      "enabled": true,
      "account": "12345",
      "password": "example-password",
      "token": "",
      "line_id": 7,
      "server_id": 0,
      "mode": "smart",
      "protocol": "auto",
      "client_type": 2,
      "lang": "zh_tw",
      "app_version": "1.9",
      "api_url": "",
      "domain_fallback": false,
      "mtu": 1400,
      "dns": "auto",
      "foreign_dns": "8.8.8.8",
      "ntp_direct": true,
      "kill_switch": true,
      "block_on_crash": true,
      "dns_redirect": false,
      "block_ipv6": true,
      "fw_backend": "auto",
      "accel_off": false,
      "cn_update": true,
      "cn_update_url": ""
    },
    "update": {
      "url": "",
      "token": "example-feed-token",
      "auto_upgrade": true,
      "upgrade_time": "04:00"
    }
  }
}
```

## 欄位

`settings.vpn` 對應 UCI `/etc/config/kmvpn` 的 `main` section，
`settings.update` 對應 `/etc/config/kmvpn_feed` 的 `feed` section，
欄位名與 UCI option 名相同。型別嚴格：開關是 JSON boolean、
`line_id`／`server_id`／`client_type`／`mtu` 是整數、其餘是字串，
不接受字串形式的 `"1"` 之類的混寫。

| 欄位 | 值 |
|---|---|
| `vpn.enabled` | VPN on/off |
| `vpn.account` | 數字帳號（字串，最多 16 位） |
| `vpn.password`、`vpn.token` | 秘密：登入密碼或 App token，擇一 |
| `vpn.line_id`、`vpn.server_id` | 線路與指定伺服器，0 = 自動 |
| `vpn.mode` | `global`（全域）或 `smart`（智能） |
| `vpn.protocol` | `auto`、`udp`、`tcp` |
| `vpn.client_type` | 1、2、3、4、5、7（見 LuCI 進階設定） |
| `vpn.lang` | `zh_tw`、`en` |
| `vpn.app_version` | 回報的 App 版本字串 |
| `vpn.api_url` | 空 = 預設；否則必須是 `https://` 網址 |
| `vpn.domain_fallback` | API 備援網域開關 |
| `vpn.mtu` | 576–1500 |
| `vpn.dns` | `auto`、`split`、`vpn`、`none` |
| `vpn.foreign_dns` | IPv4 位址 |
| `vpn.ntp_direct` | 防護：NTP 直連 |
| `vpn.kill_switch` | 防護：kill switch |
| `vpn.block_on_crash` | kmvpn 當掉期間繼續封鎖 |
| `vpn.dns_redirect` | 防護：強制區網 DNS |
| `vpn.block_ipv6` | 防護：擋 IPv6 |
| `vpn.fw_backend` | `auto`、`nft`、`iptables` |
| `vpn.accel_off` | 停用硬體加速 |
| `vpn.cn_update`、`vpn.cn_update_url` | 大陸 IP 清單線上更新 |
| `update.url` | 更新來源，空 = 預設私有 feed；否則 `https://` 網址 |
| `update.token` | 秘密：私有 feed 的唯讀 token |
| `update.auto_upgrade` | 自動更新開關 |
| `update.upgrade_time` | `HH:MM`（匯入接受 `H:MM`，存成補零格式） |

## 秘密

- `secrets_included: false` 時，`vpn.password`、`vpn.token`、
  `update.token` 三個欄位必須完全不存在；出現就是格式錯誤。
  LuCI 匯出預設不含秘密。
- 含秘密的檔案等同鑰匙：拿到的人能用帳號登入、也能下載私有 feed。
  匯出時 LuCI 會先警告；檔案要放在安全的地方。
- 匯入時，秘密欄位不存在或為空字串 = 不動路由器上現有的秘密。
  匯入只能設定秘密，不能清除秘密（要清除請在 LuCI 欄位手動清空）。
  這讓「不含秘密的檔案匯入已設定好的路由器」不會把秘密洗掉。
- 例外：改網址但檔案沒有帶對應的非空秘密時，匯入會清除已存的
  秘密——`update.url` 改了清 feed token（與 LuCI 安裝流程改 URL
  不沿用舊 token 一致），`vpn.api_url` 改了清 VPN 密碼與 token
  （各自判斷：檔案有帶的那個視為新伺服器的，沒帶的清除）。
  為某個伺服器存的秘密不能送到另一個伺服器；只改 `api_url`
  指向別台伺服器、不帶秘密的檔案，不得把現有密碼送過去。
  清除後若 `vpn.enabled` 為 true 且密碼／token 都沒了，依下一節
  拒絕匯入（現有設定原封不動）。

## 匯入語意

- 欄位不存在 = 不動現有值，所以檔案可以只帶一部分設定
  （安裝器之後產生部分設定檔也適用）。匯出則一律寫出全部欄位
  （不含秘密時除外），值是目前的生效值（option 不存在時用預設值）。
- 未知欄位、重複的 JSON key、型別錯誤、超出範圍的值一律拒絕，
  不會部分套用。字串不得含控制字元，網址不得含帳號密碼。
- 匯入後若 `vpn.enabled` 為 true，帳號與密碼／token 必須齊全
  （含路由器上保留的秘密），否則拒絕匯入。
- 套用前先把 `/etc/config/kmvpn` 與 `/etc/config/kmvpn_feed`
  備份到 `/etc/kmvpn/settings-backup/`（目錄 0700、檔案 0600，
  只留最新一份）。寫入、儲存或啟停服務任一步失敗，
  都還原備份並重新啟停服務到原本狀態。
- 套用後重新啟動 `kmvpn`（init script 依 `vpn.enabled` 決定跑不跑，
  關閉時一併清防護規則）與 `kmvpn-feed`（重生自動更新排程）。
- `kmvpn` 或 `kmvpn_feed` 有未 commit 的 UCI 變更時拒絕匯入，
  先 commit 或 revert。LuCI 頁面上還沒儲存的變更偵測不到：
  匯入前先儲存或捨棄，匯入完成重新整理頁面後未儲存變更會消失。自動更新設定在待還原狀態
  （`/etc/kmvpn-feed-prev` 記錄存在，見 DECISIONS D6f）時也拒絕，
  先完成更新或重裝套件。

## 版本相容

- `version` 目前是 1。讀取端只接受自己支援的版本，
  未來版本一律拒絕並說明，不猜測欄位意思。
- 新增欄位或放寬驗證都要升 `version`，因為舊讀取端會拒絕未知欄位；
  這是刻意的：寧可明確失敗，也不要默默漏套設定。
- 安裝器若要在設定檔外加自己的資料（路由器位址、root 密碼等），
  放在檔案的另一層，不要塞進 `settings`；`settings` 的內容
  必須能原樣交給 `kmvpn settings import`。

## LuCI 上傳路徑

LuCI 匯入先呼叫 `kmvpn settings prepare-import` 建立 root 擁有、
0700 的 `/tmp/kmvpn-settings-import/`（預置的 symlink、檔案或
他人擁有的目錄會被移除重建），再上傳到其中的 `settings.json`。
讀取端不跟隨 symlink、只接受一般檔案、最多讀 64 KiB + 1 byte，
讀完即刪，不留秘密在 /tmp。
