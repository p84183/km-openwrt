# KM VPN 設定檔格式

LuCI「備份」tab 的匯入／匯出與[電腦端安裝器](INSTALLER.md)共用這個格式。路由器端由 `kmvpn settings export|import`（`internal/settingsfile`）產生與套用，安裝器不另創欄位。

## 檔案

JSON，UTF-8，上限 64 KiB。範例（秘密是假值）：

```json
{
  "format": "kmvpn-settings",
  "version": 2,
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
      "channel": "stable",
      "auto_upgrade": true,
      "upgrade_time": "04:00"
    }
  }
}
```

## 欄位

`settings.vpn` 對應 `/etc/config/kmvpn` 的 `main`，`settings.update` 對應 `/etc/config/kmvpn_feed` 的 `feed`，欄位名與 UCI option 相同。型別嚴格：開關是 JSON boolean，`line_id`／`server_id`／`client_type`／`mtu` 是整數，其餘是字串（不接受 `"1"` 這種混寫）。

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
| `vpn.foreign_dns` | 非本機的 IPv4 位址（loopback 或路由器自己的位址會和 dnsmasq 遞迴查詢） |
| `vpn.ntp_direct` | 防護：NTP 直連 |
| `vpn.kill_switch` | 防護：kill switch |
| `vpn.block_on_crash` | kmvpn 當掉期間繼續封鎖 |
| `vpn.dns_redirect` | 防護：強制區網 DNS |
| `vpn.block_ipv6` | 防護：擋 IPv6 |
| `vpn.fw_backend` | `auto`、`nft`、`iptables` |
| `vpn.accel_off` | 停用硬體加速 |
| `vpn.cn_update`、`vpn.cn_update_url` | 大陸 IP 清單線上更新 |
| `update.url` | 更新來源，空 = 預設公開 feed；否則 `https://` 網址 |
| `update.token` | 秘密：自架私有 feed 的唯讀 token（選填，預設公開 feed 不用） |
| `update.channel` | `stable`（正式版）或 `test`（main 最新版），見 [FEED.md](FEED.md) |
| `update.auto_upgrade` | 自動更新開關 |
| `update.upgrade_time` | `HH:MM`（匯入接受 `H:MM`，存成補零格式） |

## 秘密

- `vpn.password`、`vpn.token`、`update.token` 是秘密。`secrets_included: false` 時這三個欄位不能出現，出現就是格式錯誤。LuCI 匯出預設不含秘密。
- 含秘密的檔案等同鑰匙：拿到的人能登入帳號（有填自架 feed token 的話也能下載該私有 feed）。匯出前 LuCI 會警告。
- 匯入時秘密欄位不存在或為空 = 不動現有秘密，所以不含秘密的檔案不會洗掉路由器上的秘密。匯入不能清除秘密（要清 feed token 用 SSH：`uci set kmvpn_feed.feed.token=''; uci commit kmvpn_feed`）。
- 例外：網址改了、檔案又沒帶對應的秘密時，匯入會清掉舊秘密，不把它送到另一台伺服器。`update.url` 改了清 feed token；`vpn.api_url` 改了清 VPN 密碼與 token（檔案有帶的那個留下）。清完若 `vpn.enabled` 為 true 卻沒有密碼／token，拒絕匯入。

## 匯入語意

- 欄位不存在 = 不動現有值，可以只帶部分設定。匯出一律寫出全部欄位（秘密除外），值是目前生效的值。
- 非秘密欄位的 `""` = 沒設定（用預設值）：路由器上有值就清掉。
- 未知欄位、重複 key、型別錯誤、超出範圍、字串含控制字元、網址含帳密，一律拒絕，不部分套用。
- `vpn.enabled` 為 true 時，帳號與密碼／token（含路由器上保留的）必須齊全。
- 套用前把兩個 config 備份到 `/etc/kmvpn/settings-backup/`（0700／0600，只留最新一份）；寫入、commit 或啟停服務任一步失敗，就還原備份並回到原本的服務狀態（寫入失敗時服務還沒動，不重啟）。
- 套用後只重新啟動設定有變的服務：`vpn.*` 變了重啟 `kmvpn`（依 `vpn.enabled` 決定跑不跑，關閉時清掉防護規則），`update.*` 變了重啟 `kmvpn-feed`（重排自動更新）。全部沒變就什麼都不做。
- 拒絕匯入：`kmvpn`／`kmvpn_feed` 有未 commit 的 UCI 變更；自動更新設定待還原（`/etc/kmvpn-feed-prev` 存在，見 DECISIONS D6f）。LuCI 頁面上沒儲存的變更偵測不到，匯入前先儲存或捨棄。

## 版本相容

- `version` 目前是 2（新增 `update.channel`）。匯出一律寫 2 並帶 channel；讀取端接受 1 與 2，拒絕其他版本。
- version 1 檔案沒有 channel，匯入視同 `stable`（在 test 的路由器上也會切回 stable；降版防護仍在，不會自動裝較舊的 stable）。version 1 檔案若帶 channel 是格式錯誤。version 2 檔案沒帶 channel 則不動現有值（一般欄位不存在語意）。channel 不是 `stable`／`test` 一律拒絕，不猜。
- 新增欄位或放寬驗證都要升 `version`：舊讀取端會拒絕未知欄位，寧可明確失敗也不要默默漏套。
- 安裝器自己的資料（路由器位址、root 密碼等）放在外層，不塞進 `settings`；`settings` 必須能原樣交給 `kmvpn settings import`。

## LuCI 上傳路徑

LuCI 先呼叫 `kmvpn settings prepare-import` 建立 root 擁有、0700 的 `/tmp/kmvpn-settings-import/`（預置的 symlink、檔案或別人的目錄會重建），再上傳到其中的 `settings.json`。讀取端不跟隨 symlink、只收一般檔案、最多讀 64 KiB + 1 byte，讀完即刪。
