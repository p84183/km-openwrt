# 自建更新來源（feed）

裝過一次 kmvpn 後，路由器可以自己下載新版：LuCI「更新」tab、每天自動更新，或指令：

```bash
kmvpn-upgrade check   # 只看有沒有新版
kmvpn-upgrade         # 有新版就下載並安裝（VPN 會中斷幾秒）
```

## 運作方式

- 兩個 channel，同一個 **public** repo `p84183/km-openwrt-feed`（DECISIONS D6j）：**stable** 是 repo 根目錄（推 `v*` tag 時發佈），**test** 是 `test/` 子目錄（push 到 main、或手動 dispatch 選 `publish=test` 時發佈）。每次發佈只覆蓋自己那個 channel、保留另一個，repo 永遠只留 stable 與 test 各最新一版（舊 stable 在 Releases）。不知道 channel 的舊版路由器讀根目錄，照常拿到 stable。
- `kmvpn-upgrade` 經 GitHub API 只下載自己架構的那份（約 3MB）到 `/tmp/kmvpn-feed/`，再交給 apk 或 opkg；公開 feed 不需要 token（自架私有來源才在設定填 token，會以 `Authorization: Bearer` 送出）。不寫進套件來源的原因見 [DECISIONS D6](DECISIONS.md)。
- 驗證（[DECISIONS D6g](DECISIONS.md)）：
  - 只認自己的 pin 公鑰（`/usr/share/kmvpn/km-openwrt-pin.*`），不認 `/etc/apk/keys/`、`/etc/opkg/keys/` 裡的官方鑰。apk 先用 `--keys-dir` 只放 pin 公鑰逐一 `apk verify` 再 `apk add`；opkg 用 `usign -p` 驗 `Packages`，再比對每個 `.ipk` 的 SHA256。
  - 只收 `kmvpn` 與 `luci-app-kmvpn` 各一份，其他套件出現就整批拒絕；套件內部的名稱與版號必須等於 feed 的 `VERSION`。
  - 不降版：feed 比已安裝的舊時不裝（`kmvpn-upgrade -f` 才強制）。
  - `kmvpn-setup`（只裝 LuCI 的首次安裝）用 LuCI 套件內的公鑰，電腦端安裝器用內嵌公鑰。feed 本身不是信任根。
- 公鑰也裝在 `/etc/apk/keys/km-openwrt-kmvpn.pem` 與 `/etc/opkg/keys/<fingerprint>`，給手動安裝與相依解析用（[DECISIONS D6c](DECISIONS.md)）。

feed 的目錄結構（stable 在根目錄，test 是同一份結構放在 `test/` 下）：

```
VERSION                          這一版的版本號（跟 kmvpn version 一樣）
km-openwrt.pem                   apk 公鑰
km-openwrt.usign.pub             opkg（usign）公鑰
apk/<架構>/packages.adb           apk 索引（已簽章）
apk/<架構>/kmvpn-*.apk、luci-app-kmvpn-*.apk、files.txt
ipk/<架構>/Packages(.gz/.sig)     opkg 索引（已簽章）
ipk/<架構>/kmvpn_*.ipk、luci-app-kmvpn_*.ipk、files.txt
installer/kmvpn-installer-windows-amd64.exe  Windows 安裝器
installer/kmvpn-installer-darwin-*   macOS 安裝器（啟動器下載用，不直接連）
installer/kmvpn-installer-macos.command.zip  macOS 啟動器 zip（內含
                                 .command、保留 0755；雙擊後下載對應
                                 CPU 的安裝器並啟動）
installer/kmvpn-installer-linux-*.zip  Linux 安裝器 zip（內含執行檔、
                                 保留 0755）
                                 （以上只有 stable 發佈時更新，下載頁
                                 連這裡；test 發佈不覆寫）
test/…                           test channel，結構同上
```

test 版號就是 `git describe` 的拼法：上一個 tag 之後第 N 個 commit 是 `0.3.9-N-g<hash>`（apk 拼成 `0.3.9_pN-r0`、opkg 保持原樣）。所以版號跨 channel 可直接比：test 版比它的 stable 新、比下一個 stable 舊。切回 stable 時若目前的 test 版較新，頁面與指令會提示、不會自動降版（`kmvpn-upgrade -f` 才強制降版重裝）。同一個 N、不同 hash 的兩個 test 版版號視為相等，不會互相更新；要更新就推到 main 讓 N 增加。

`<架構>` 同 Release 檔名（`mipsel`、`aarch64`…），路由器從 `/usr/share/kmvpn/pkgarch` 得知。`files.txt` 是該目錄的 SHA256 清單。

## CI

| 觸發 | job | secret | 產出 |
|---|---|---|---|
| PR | plain | 無（未簽章） | artifact，不發佈 |
| main push | test | 全部 | 推 feed test channel |
| 手動 dispatch（`publish=verify`，預設；非 main ref 選 test 也走這裡） | verify | 簽章鑰（只檢查） | 無，不發佈 |
| 手動 dispatch（`publish=test`、main ref） | test | 全部 | 推 feed test channel |
| `v*` tag push | release | 全部 | Release、推 feed stable channel |

只有 release 有 repo 寫入權限，PR 的程式碼碰不到簽章鑰與 deploy key。test 與 release 的簽章規則相同（同一把鑰；test 不上傳 artifact，feed 是它的散佈管道）。套件不含任何秘密（D6j），test／release 的產物跟 PR 的一樣可以公開。main push 現在會帶著 secret 建置——main 上的程式碼本來就是合併過的，跟 tag 同級信任。缺任何 secret 時在建置前失敗，不會留下半套發佈。想先驗證 secret 不用打 tag：手動觸發 build（dispatch，`publish=verify`）。stable 只能由 tag push 發佈，dispatch 與 main 最多只能發 test；dispatch 選 test 也只接受 main ref，未合併的分支程式碼拿不到 deploy key、也不能發佈——它會落回 verify，仍拿到簽章鑰只做檢查（既有的 verify 設計；它的 N 若比 main 大，之後 main 的 test 版還會被降版防護擋住）。test 發佈有 concurrency（只保留最新一個 pending，latest-wins）；release 不排隊，連打 tag 每版都有 GitHub Release。兩者發佈前都檢查版號單調：比 channel 現有版舊的拒絕（同版重發可以），舊 run 重跑不會把 channel 倒退。

## 一次性設定（在自己的 Mac 上做）

需要 `gh` 和 Go。

1. **建立 feed repo**：

   ```bash
   gh repo create p84183/km-openwrt-feed --public --description "km-openwrt package feed (CI managed)"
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

4. 推下一個 `v*` tag。feed 是公開的，不需要唯讀 token（D6j）；CI 寫入 feed 只靠上面的 deploy key。

### 換金鑰

1. `scripts/genkey.sh` 產生新鑰。
2. 新公鑰覆蓋 `key/` 兩檔，再複製到 `cmd/kmvpn-installer/` 同名兩檔（Go 測試會擋兩邊不一致）。
3. 新私鑰更新 `APK_SIGN_KEY`／`OPKG_SIGN_KEY`，推 tag。

舊版路由器 pin 舊公鑰，會拒絕新鑰簽的更新：每台要先手動裝一次新版（或用新版安裝器），之後恢復自動更新。

### 舊版的內建 token

D6j 之前 LuCI 套件內建唯讀 token，舊版路由器靠它或手動存的 token 下載。更新到拿掉內建 token 的版本後，套件裡的 token 檔會被移除；手動存過的 token 還留在 `kmvpn_feed` 設定裡、照樣送出，公開 feed 不受影響。舊的唯讀 token 若要撤銷，先確認路由器都更新過、且手動存的 token 已清掉（LuCI 已無 token 欄，用 SSH：`uci set kmvpn_feed.feed.token=''; uci commit kmvpn_feed`；或在更新 tab 改一次網址也會清），否則存著已撤銷 token 的路由器會收到 401、更新不了（清掉即可恢復）。

## 路由器設定

第一次仍要手動安裝（見 README）。LuCI **服務 → KM VPN → 更新**：

- **更新 channel**：stable（預設，正式版）或 test（main 最新版，可能不穩定）。切換會立即儲存並重新檢查該 channel，自動更新也跟著所選 channel。切回 stable 且目前版本較新時只提示、不自動降版。
- **版本**：打開頁面自動檢查，顯示 KM VPN 與 LuCI 的版本、最新版本（含 channel）、上次檢查的結果。主程式或 LuCI 套件任一比 feed 舊就算有新版。
  - 「刷新」：重新檢查（用已儲存的網址）。
  - 「更新」：有新版才能按；VPN 中斷幾秒，完成後頁面自動重新整理，不用重新登入。
- **自動更新**：新安裝預設開、04:00（路由器時區）；已安裝的升級後維持原設定。有新版就安裝；開 kill switch 時那幾秒區網無法上網，不會繞過 VPN。失敗時重新啟動 VPN；新版裝上卻不能用時裝回舊版（[DECISIONS D6p](DECISIONS.md)），隔天再試。
- **更新來源網址**：留空為預設的公開 feed。填自訂網址時填 feed 根目錄，test channel 自動讀它下面的 `test/`。
- 沒有 token 欄位：預設 feed 是公開的。以前手動存的 token（或經 SSH／設定檔匯入存的）同網址照樣送出，改網址會自動清掉，不會把舊 token 送去新來源。自架私有來源的 token 用 SSH（`uci set kmvpn_feed.feed.token=...`）或設定檔 `update.token` 設定。

改這些設定不會重啟 VPN。自動更新由 cron 執行（`/etc/crontabs/root` 標記 `# kmvpn-upgrade auto` 那行）。結果記在 `/var/run/kmvpn/upgrade-check.json`、`upgrade.json`，過程看 `logread -e kmvpn-upgrade`。

安裝時若還原自動更新設定失敗（例如 overlay 滿了），安裝會報錯、自動更新保持關閉，並留下待還原記錄 `/etc/kmvpn-feed-prev`。修好儲存問題後重裝 kmvpn 套件即可；只手動啟用 `kmvpn-feed` 沒用。記錄落在 `/tmp/kmvpn-feed-prev` 時重開機就消失，要在重開機前重裝（[DECISIONS D6f](DECISIONS.md)）。

指令：

```bash
uci set kmvpn_feed.feed.token='github_pat_xxxx'
uci set kmvpn_feed.feed.channel='stable'      # 或 'test'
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

任何 HTTPS 伺服器只要目錄結構相同（含 `test/`）都能當來源；有 token 時以 `Authorization: Bearer <token>` 送出。CI 要推到別的 repo：設 Actions 變數 `FEED_REPO`（`gh variable set FEED_REPO -R p84183/km-openwrt -b 帳號/repo`），並把 deploy key 加到那個 repo。

公開的 feed 在 25.12 也能直接當 apk 套件來源：

```bash
echo 'https://example.com/km-openwrt-feed/apk/aarch64/packages.adb' > /etc/apk/repositories.d/kmvpn.list
apk update && apk upgrade
```

## 常見錯誤

| 訊息 | 原因 |
|---|---|
| `HTTP 404（網址錯誤，或私有來源（token 只能經 SSH 或設定檔設定））` | 網址打錯，或自架私有來源還沒設定 token |
| `HTTP 401（已存的 token 無效或已過期）` | 已存的 token 錯誤或過期（改網址或用 SSH 清掉） |
| `HTTP 404（網址錯誤，或已存的 token 沒有這個 repo 的讀取權限）` | 自架私有來源的 token 沒選到該 repo，或 feed 還沒發佈過 |
| `Packages 簽章驗證失敗` | 舊版套件沒有 pin 公鑰，或金鑰換過；先手動裝一次新版 |
| `UNTRUSTED signature` | `/etc/apk/keys/km-openwrt.pem` 不見了（0.3.5 以前移除 kmvpn 會一起刪，見 DECISIONS D6c）或金鑰換過，再放一次 |
| `x509: certificate has expired or is not yet valid` | 路由器時間不對，等 NTP 校時完再試 |
