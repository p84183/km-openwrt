# 自建更新來源（feed）

裝過一次 kmvpn 後，路由器可以自己下載新版：LuCI「更新」tab、每天自動更新，或指令：

```bash
kmvpn-upgrade check   # 只看有沒有新版
kmvpn-upgrade         # 有新版就下載並安裝（VPN 會中斷幾秒）
```

## 運作方式

- 推 `v*` tag 時，CI 把套件推到 **private** repo `p84183/km-openwrt-feed`（每次整個覆蓋，舊版在 Releases）。
- `kmvpn-upgrade` 用 token 經 GitHub API 只下載自己架構的那份（約 3MB）到 `/tmp/kmvpn-feed/`，再交給 apk 或 opkg。不寫進套件來源的原因見 [DECISIONS D6](DECISIONS.md)。
- 驗證（[DECISIONS D6g](DECISIONS.md)）：
  - 只認自己的 pin 公鑰（`/usr/share/kmvpn/km-openwrt-pin.*`），不認 `/etc/apk/keys/`、`/etc/opkg/keys/` 裡的官方鑰。apk 先用 `--keys-dir` 只放 pin 公鑰逐一 `apk verify` 再 `apk add`；opkg 用 `usign -p` 驗 `Packages`，再比對每個 `.ipk` 的 SHA256。
  - 只收 `kmvpn` 與 `luci-app-kmvpn` 各一份，其他套件出現就整批拒絕；套件內部的名稱與版號必須等於 feed 的 `VERSION`。
  - 不降版：feed 比已安裝的舊時不裝（`kmvpn-upgrade -f` 才強制）。
  - `kmvpn-setup`（只裝 LuCI 的首次安裝）用 LuCI 套件內的公鑰，電腦端安裝器用內嵌公鑰。feed 本身不是信任根。
- 公鑰也裝在 `/etc/apk/keys/km-openwrt-kmvpn.pem` 與 `/etc/opkg/keys/<fingerprint>`，給手動安裝與相依解析用（[DECISIONS D6c](DECISIONS.md)）。

feed 的目錄結構：

```
VERSION                          這一版的版本號（跟 kmvpn version 一樣）
km-openwrt.pem                   apk 公鑰
km-openwrt.usign.pub             opkg（usign）公鑰
apk/<架構>/packages.adb           apk 索引（已簽章）
apk/<架構>/kmvpn-*.apk、luci-app-kmvpn-*.apk、files.txt
ipk/<架構>/Packages(.gz/.sig)     opkg 索引（已簽章）
ipk/<架構>/kmvpn_*.ipk、luci-app-kmvpn_*.ipk、files.txt
```

`<架構>` 同 Release 檔名（`mipsel`、`aarch64`…），路由器從 `/usr/share/kmvpn/pkgarch` 得知。`files.txt` 是該目錄的 SHA256 清單。

## CI

| 觸發 | job | secret | 產出 |
|---|---|---|---|
| PR、main push | plain | 無（未簽章、不包 token） | artifact |
| 手動 dispatch | verify | 簽章鑰、token（只檢查） | 無 |
| `v*` tag push | release | 全部 | Release、推 feed |

只有 release 有寫入權限，PR 的程式碼碰不到簽章鑰與 token。tag 建置缺任何 secret 時在建置前失敗，不會留下半套發佈。想先驗證 secret 不用打 tag：手動觸發 build（dispatch）。

## 一次性設定（在自己的 Mac 上做）

需要 `gh` 和 Go。

1. **建立 feed repo**：

   ```bash
   gh repo create p84183/km-openwrt-feed --private --description "km-openwrt package feed (CI managed)"
   ```

2. **opkg 簽章金鑰**（`genkey.sh` 保留已有的 apk 金鑰，只補缺的）：

   ```bash
   scripts/genkey.sh
   gh secret set OPKG_SIGN_KEY -R p84183/km-openwrt < ~/.km-openwrt-keys/km-openwrt.usign.key
   ```

   私鑰跟 apk 私鑰一起備份。

3. **讓 CI 推到 feed repo**：

   ```bash
   ssh-keygen -t ed25519 -N '' -C km-openwrt-ci -f /tmp/feed-deploy
   gh repo deploy-key add /tmp/feed-deploy.pub -R p84183/km-openwrt-feed --allow-write --title km-openwrt-ci
   gh secret set FEED_DEPLOY_KEY -R p84183/km-openwrt < /tmp/feed-deploy
   rm /tmp/feed-deploy /tmp/feed-deploy.pub
   ```

4. **內建用的唯讀 token**：GitHub → Settings → Developer settings → Fine-grained tokens，只選 `km-openwrt-feed`，權限只開 **Contents: Read-only**，到期最長一年。這把專門給內建用，不要貼到聊天、issue 或 commit。

   ```bash
   gh secret set FEED_TOKEN -R p84183/km-openwrt < ~/.km-openwrt-keys/feed-token
   ```

   tag 建置把它包進 `luci-app-kmvpn`（`/usr/share/kmvpn-setup/feed-token`，0600）。本機建置要內建就設 `FEED_TOKEN_FILE=<路徑>`。

5. 推下一個 `v*` tag。

### 換金鑰

1. `scripts/genkey.sh` 產生新鑰。
2. 新公鑰覆蓋 `key/` 兩檔，再複製到 `cmd/kmvpn-installer/` 同名兩檔（Go 測試會擋兩邊不一致）。
3. 新私鑰更新 `APK_SIGN_KEY`／`OPKG_SIGN_KEY`，推 tag。

舊版路由器 pin 舊公鑰，會拒絕新鑰簽的更新：每台要先手動裝一次新版（或用新版安裝器），之後恢復自動更新。

### 換 token

產生新 token → 更新 `FEED_TOKEN` → 在舊 token 到期前推新 tag，路由器更新 LuCI 套件後就用新的。路由器已經更新不了時，在「更新」tab 手動貼新 token，不用重裝。

## 路由器設定

第一次仍要手動安裝（見 README）。LuCI **服務 → KM VPN → 更新**：

- **版本**：打開頁面自動檢查，顯示 KM VPN 與 LuCI 的版本、最新版本、上次檢查的結果。主程式或 LuCI 套件任一比 feed 舊就算有新版。
  - 「刷新」：重新檢查（用已儲存的網址和 token）。
  - 「更新」：有新版才能按；VPN 中斷幾秒，完成後頁面自動重新整理，不用重新登入。
- **自動更新**：新安裝預設開、04:00（路由器時區）；已安裝的升級後維持原設定。有新版就安裝；開 kill switch 時那幾秒區網無法上網，不會繞過 VPN。失敗時重新啟動 VPN，隔天再試。
- **更新來源網址**：留空為預設的私有 feed。
- **更新來源 token**：留空就用內建的；手動填的存在設定檔，套件升級不會覆寫。改網址不會把舊 token 送去新來源。

改這些設定不會重啟 VPN。自動更新由 cron 執行（`/etc/crontabs/root` 標記 `# kmvpn-upgrade auto` 那行）。結果記在 `/var/run/kmvpn/upgrade-check.json`、`upgrade.json`，過程看 `logread -e kmvpn-upgrade`。

安裝時若還原自動更新設定失敗（例如 overlay 滿了），安裝會報錯、自動更新保持關閉，並留下待還原記錄 `/etc/kmvpn-feed-prev`。修好儲存問題後重裝 kmvpn 套件即可；只手動啟用 `kmvpn-feed` 沒用。記錄落在 `/tmp/kmvpn-feed-prev` 時重開機就消失，要在重開機前重裝（[DECISIONS D6f](DECISIONS.md)）。

指令：

```bash
uci set kmvpn_feed.feed.token='github_pat_xxxx'
uci set kmvpn_feed.feed.auto_upgrade='1'
uci set kmvpn_feed.feed.upgrade_time='04:00'
uci commit kmvpn_feed
/etc/init.d/kmvpn-feed reload                 # 用指令改要自己套用排程
kmvpn-upgrade check
```

設定存在 `/etc/config/kmvpn_feed`，升級時保留。

## 換更新來源

```bash
uci set kmvpn_feed.feed.url='https://example.com/km-openwrt-feed'
uci set kmvpn_feed.feed.token=''          # 公開來源不需要 token
uci commit kmvpn_feed
# 回到預設：url 設回空字串
```

任何 HTTPS 伺服器只要目錄結構相同都能當來源；有 token 時以 `Authorization: Bearer <token>` 送出。CI 要推到別的 repo：設 Actions 變數 `FEED_REPO`（`gh variable set FEED_REPO -R p84183/km-openwrt -b 帳號/repo`），並把 deploy key 加到那個 repo。

公開的 feed 在 25.12 也能直接當 apk 套件來源：

```bash
echo 'https://example.com/km-openwrt-feed/apk/aarch64/packages.adb' > /etc/apk/repositories.d/kmvpn.list
apk update && apk upgrade
```

## 常見錯誤

| 訊息 | 原因 |
|---|---|
| `HTTP 404（私有 feed 需要設定 token）` | 還沒設定 token |
| `HTTP 401（token 無效或已過期）` | token 打錯或過期 |
| `HTTP 404（網址錯誤，或 token 沒有這個 repo 的讀取權限）` | token 沒選到 `km-openwrt-feed`，或 feed 還沒發佈過 |
| `Packages 簽章驗證失敗` | 舊版套件沒有 pin 公鑰，或金鑰換過；先手動裝一次新版 |
| `UNTRUSTED signature` | `/etc/apk/keys/km-openwrt.pem` 不見了（0.3.5 以前移除 kmvpn 會一起刪，見 DECISIONS D6c）或金鑰換過，再放一次 |
| `x509: certificate has expired or is not yet valid` | 路由器時間不對，等 NTP 校時完再試 |
