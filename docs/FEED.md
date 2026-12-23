# 自建更新來源（feed）

裝過一次 kmvpn 後，路由器可以自己下載新版：在 LuCI 按「更新」、開啟每天自動更新，或用指令：

```bash
kmvpn-upgrade check   # 只看有沒有新版
kmvpn-upgrade         # 有新版就下載並安裝（VPN 會中斷幾秒）
```

## 運作方式

- 推 `v*` tag 時，CI 把該版套件推到 **private** repo `p84183/km-openwrt-feed`（只放套件、每次整個覆蓋，舊版在 Releases）。
- `kmvpn-upgrade` 用 token 經 GitHub API 只下載自己架構的那份（約 3MB）到 `/tmp/kmvpn-feed/`，再交給 apk（25.12）或 opkg（24.10）。不寫進套件來源的原因見 [DECISIONS D6](DECISIONS.md)。
- 安全性（pin 公鑰，DECISIONS D6g）：驗證只認我們自己的公鑰，不認 `/etc/apk/keys/`、`/etc/opkg/keys/` 裡的整批鑰（那裡也有 OpenWrt 官方鑰，官方簽的套件不是我們的更新）。apk（25.12，apk-tools v3）先用 `--keys-dir` 只放 pin 公鑰（`/usr/share/kmvpn/km-openwrt-pin.pem`，包在 kmvpn 套件裡）逐一 `apk verify`，通過才 `apk add`（add 本身仍用 `/etc/apk/keys/`，相依套件才能從官方來源來；裝的是已驗過的檔案，放在 0700 下載目錄；verify 通過後先把 pin 公鑰寫到 `/etc/apk/keys/km-openwrt-kmvpn.pem`（套件自帶的那個名字），換鑰後目錄裡只剩舊鑰時 add 才不會以 untrusted 拒絕已驗過的套件，手放的 `km-openwrt.pem` 不覆寫；此換鑰路徑尚未在 25.12 真機驗證）。opkg（24.10 與 19.07，沒有 apk）用 `usign -p /usr/share/kmvpn/km-openwrt-pin.usign.pub` 驗 `Packages` 索引（不再 `-P /etc/opkg/keys`），再比對每個 `.ipk` 的 SHA256。安裝清單只收 `kmvpn` 與 `luci-app-kmvpn` 各恰好一份（同名重複也整批拒絕），其他套件出現就整批拒絕；每個套件內部的名稱與版號必須跟 feed 的 `VERSION` 一致（`VERSION` 與 `files.txt` 沒有簽章，舊的已簽套件不能冒充新版；`kmvpn-upgrade`、`kmvpn-setup`（頁面一併下載 `VERSION` 上傳）與電腦端安裝器三處都查）。降版防護：feed 版號比已安裝的舊時該套件不裝（只裝還沒跟上的那邊），舊 feed 被重播也不能把新版降回去；`kmvpn-upgrade -f` 是明確的降版／重裝覆寫。兩把公鑰另外也包在套件的舊位置（apk 的 `/etc/apk/keys/km-openwrt-kmvpn.pem`，postinst 留一份不屬於套件的 `km-openwrt.pem`，移除 kmvpn 也不會刪，見 DECISIONS D6c；opkg 的 `/etc/opkg/keys/<fingerprint>`），給手動安裝與相依解析用。`kmvpn-setup`（只裝 LuCI 的首次安裝）與電腦端安裝器同樣 pin：前者用 LuCI 套件內的公鑰、後者用內嵌在執行檔裡的公鑰，feed 本身不是信任根。

feed 的目錄結構：

```
VERSION                          這一版的版本號（跟 kmvpn version 一樣）
km-openwrt.pem                   apk 公鑰
km-openwrt.usign.pub             opkg（usign）公鑰
apk/<架構>/packages.adb           apk 索引（已簽章），也可以直接當 apk 套件來源用
apk/<架構>/kmvpn-*.apk、luci-app-kmvpn-*.apk、files.txt
ipk/<架構>/Packages(.gz/.sig)     opkg 索引（已簽章）
ipk/<架構>/kmvpn_*.ipk、luci-app-kmvpn_*.ipk、files.txt
```

`<架構>` 同 Release 檔名（`mipsel`、`aarch64`…），路由器從 `/usr/share/kmvpn/pkgarch` 得知。`files.txt` 是該目錄的 SHA256 清單。

## 一次性設定（在自己的 Mac 上做）

需要 `gh`（GitHub CLI）和 Go。

1. **建立 feed repo**（private，空的就好）：

   ```bash
   gh repo create p84183/km-openwrt-feed --private --description "km-openwrt package feed (CI managed)"
   ```

2. **產生 opkg 用的簽章金鑰**並存成 secret（apk 的金鑰之前已經設定過，`genkey.sh` 會保留它，只補上缺的那把）：

   ```bash
   cd ~/git/km-openwrt
   scripts/genkey.sh
   gh secret set OPKG_SIGN_KEY -R p84183/km-openwrt < ~/.km-openwrt-keys/km-openwrt.usign.key
   ```

   私鑰跟 apk 私鑰一起備份。換金鑰後路由器要重裝一次新版套件。

   **公鑰的正本在 repo 的 `key/km-openwrt.pem` 與 `key/km-openwrt.usign.pub`**：每次建置都把這兩把包進套件（pin 公鑰、LuCI 首次安裝用、Release／feed 旁邊的那份），有簽章私鑰時還會檢查私鑰的公鑰半部跟正本一致，不符就建置失敗。換金鑰的流程：`scripts/genkey.sh` 產生新鑰 → 新公鑰覆蓋 `key/` 兩檔、再複製到 `cmd/kmvpn-installer/` 同名兩檔（安裝器內嵌的副本，Go 測試會擋兩邊不一致）→ 新私鑰更新 GitHub secrets `APK_SIGN_KEY`／`OPKG_SIGN_KEY` → 推 tag 發版。舊版路由器 pin 的是舊公鑰，會拒絕新鑰簽的更新，所以換鑰後每台都要先手動裝一次新版套件（或用新版安裝器），之後才恢復自動更新。

3. **讓 CI 可以推到 feed repo**：產生一把 SSH 金鑰，公鑰設成 feed repo 的 deploy key（要勾寫入權限），私鑰存成 km-openwrt 的 secret：

   ```bash
   ssh-keygen -t ed25519 -N '' -C km-openwrt-ci -f /tmp/feed-deploy
   gh repo deploy-key add /tmp/feed-deploy.pub -R p84183/km-openwrt-feed --allow-write --title km-openwrt-ci
   gh secret set FEED_DEPLOY_KEY -R p84183/km-openwrt < /tmp/feed-deploy
   rm /tmp/feed-deploy /tmp/feed-deploy.pub
   ```

4. **產生內建用的唯讀 token**：到 GitHub → Settings → Developer settings → Personal access tokens → **Fine-grained tokens** → Generate new token：
   - Repository access：Only select repositories → 只選 `km-openwrt-feed`
   - Permissions → Repository permissions → **Contents: Read-only**（其他都不用）
   - Expiration：自訂（最長一年），到期前要換新的（見下）
   - 這把專門給內建用，跟手動貼的 token 分開；不要把 token 貼到聊天、issue 或 commit 裡。

   存成 km-openwrt 的 Actions secret（在自己電腦上執行，token 從檔案讀，不進 shell history）：

   ```bash
   gh secret set FEED_TOKEN -R p84183/km-openwrt < ~/.km-openwrt-keys/feed-token
   ```

   推 `v*` tag 時 CI 把它包進 `luci-app-kmvpn`（`/usr/share/kmvpn-setup/feed-token`），所以只裝 LuCI 套件、打開頁面按「安裝」就好。內建 token 不寫進設定檔、也不顯示在頁面上：token 欄留空且設定裡沒有存過 token 時，頁面才向路由器要內建的來下載（有存過就用存的那個，不寫設定），之後 `kmvpn-upgrade` 在設定 token 為空時也用它。代價是這個套件等同密鑰：拿到套件的人能抽出 token 下載 feed 的 binary，不要把 Release／feed 的 LuCI 套件外流。PR 和 main 的建置不包 token；tag 建置缺 `FEED_TOKEN` secret 時 CI 直接失敗，不發沒有 token 的版本。想先驗證 secret 和打包不用打 tag：在 GitHub Actions 手動觸發 build（workflow_dispatch），它一樣注入 token、檢查套件裡 feed-token 是 0600、確認 secret 讀得到 feed repo，但不上傳 artifact、不發 Release、不推 feed（在 tag 上 dispatch 也一樣，發佈只認 tag push）。CI 分三個 job：PR 與 main push 是 plain（不載入任何 secret、未簽章、不包 token、`contents: read`）、dispatch 是 verify（載入簽章鑰與 token 只檢查、不發佈、`contents: read`）、`v*` tag push 是 release（簽章、Release、推 feed，唯一 `contents: write` 的 job）；PR 的程式碼因此碰不到簽章鑰與 token。本機建置要內建就設 `FEED_TOKEN_FILE=<token 檔路徑>`。

   **內建只是預設，網址和 token 都能改**：安裝頁面和「更新」tab 照樣能填自訂 repo 網址和自己的 token，手動填的 token 存在設定檔裡，不會被套件升級覆寫。token 留空時先用設定裡存的那個，沒有存過（或空字串）且網址是預設來源時用內建的；改網址不會把舊 token 送去新來源，自訂網址用填的那個 token，公開來源留空即可。

   **換 token**：產生新 token → 更新 `FEED_TOKEN` secret → 在舊 token 到期／撤銷前推新 tag。路由器更新到新版 LuCI 套件後，內建 token 就換成新的（手動填的不動）。token 若已洩漏或過期、路由器更新不了，在 LuCI 的「更新」tab 手動貼新 token 即可，不用重裝。

5. 推下一個 `v*` tag。verify／release 缺任何一把需要的 secret（release 含 `FEED_DEPLOY_KEY`）時 CI 在建置前就失敗，不會留下「Release 有、feed 沒更新」的半套狀態。

## 路由器設定

路由器要先裝有 `kmvpn-upgrade` 的版本（v0.3.3 之後），第一次仍要手動安裝（見 README）。

LuCI：**服務 → KM VPN → 更新**（基本設定、進階設定旁的第三個 tab）：

- **版本**：每次打開頁面會自動檢查一次，顯示目前版本（KM VPN 與 LuCI 分開列）、最新版本、上次檢查的時間與結果（例如 token 錯誤、連不上）。判定有沒有新版時主程式和 LuCI 套件版號都跟 feed 比，任一較舊就算有新版（手動只更新其中一邊，另一邊也會被提示更新）；自動更新同理。
  - 「刷新」：重新檢查（用已儲存的網址和 token，改了要先儲存）。
  - 「更新」：有新版時才能按；確認後在背景安裝，VPN 會中斷幾秒，完成後頁面自動重新整理（不用重新登入 LuCI）。
- **自動更新**：新安裝預設開啟，時間 04:00（路由器的時區，見「系統 → 系統 → 時區」）；已經裝好的路由器升級時維持原設定（原本關閉的不會被打開，時間也不變）。每天在「更新時間」檢查，有新版就安裝。更新時 VPN 會中斷幾秒，開啟 kill switch 時這段時間區網會暫時無法上網（不會繞過 VPN）；失敗時會把 VPN 重新啟用並啟動，隔天再試。若安裝時還原更新設定失敗（例如 overlay 滿了、uci commit 失敗），安裝會報錯、自動更新保持關閉並留下一份待還原記錄（`/etc/kmvpn-feed-prev`）；修好儲存問題後重裝 kmvpn 套件即可完成還原，不要只手動啟用 `kmvpn-feed`——記錄還在時自動更新不會被排程。若 `/etc` 寫不進去、記錄只能落在備援路徑 `/tmp/kmvpn-feed-prev`，它重開機就會消失，必須在重開機前完成重裝，否則還原保證不成立。
- **更新來源網址**：留空為預設的私有 feed。
- **更新來源 token**：第 4 步的 token。改網址、token、自動更新都不會重啟 VPN。

自動更新由 cron 執行（`/etc/crontabs/root` 裡標記 `# kmvpn-upgrade auto` 的那一行，`/etc/init.d/kmvpn-feed` 依設定自動加入或移除）。上次檢查與上次安裝的結果分別記在 `/var/run/kmvpn/upgrade-check.json`、`upgrade.json`，詳細過程用 `logread -e kmvpn-upgrade` 查看。

或用指令：

```bash
uci set kmvpn_feed.feed.token='github_pat_xxxx'
uci set kmvpn_feed.feed.auto_upgrade='1'      # 自動更新（可省略）
uci set kmvpn_feed.feed.upgrade_time='04:00'
uci commit kmvpn_feed
/etc/init.d/kmvpn-feed reload                 # 用指令改時要自己套用排程
kmvpn-upgrade check
```

設定存在 `/etc/config/kmvpn_feed`，升級時會保留（自動更新的開關和時間也一樣，見 DECISIONS D6f）。

## 換更新來源

```bash
# 換成別的網址（例如改成公開的 GitHub Pages，或自己的伺服器）
uci set kmvpn_feed.feed.url='https://example.com/km-openwrt-feed'
uci set kmvpn_feed.feed.token=''          # 公開的來源不需要 token
uci commit kmvpn_feed

# 回到預設的私有 feed
uci set kmvpn_feed.feed.url=''
uci commit kmvpn_feed
```

任何 HTTPS 伺服器只要目錄結構相同都能當來源；有 token 時以 `Authorization: Bearer <token>` 送出。

要讓 CI 推到別的 GitHub repo，在 km-openwrt 設定 Actions 變數 `FEED_REPO`（例如 `gh variable set FEED_REPO -R p84183/km-openwrt -b 帳號/repo`），並把 deploy key 加到那個 repo。

feed 若改成公開網址，25.12 也可以直接加進 apk 套件來源：

```bash
echo 'https://example.com/km-openwrt-feed/apk/aarch64/packages.adb' > /etc/apk/repositories.d/kmvpn.list
apk update && apk upgrade
```

## 常見錯誤

| 訊息 | 原因 |
|---|---|
| `HTTP 404（私有 feed 需要設定 token）` | 還沒設定 token |
| `HTTP 401（token 無效或已過期）` | token 打錯或過期，產生新的換上 |
| `HTTP 404（網址錯誤，或 token 沒有這個 repo 的讀取權限）` | token 沒選到 `km-openwrt-feed`，或 feed 還沒發佈過 |
| `Packages 簽章驗證失敗` | pin 公鑰不存在或與索引簽章不符（舊版套件沒帶 pin 公鑰），先手動裝一次新版 |
| `UNTRUSTED signature` | `/etc/apk/keys/km-openwrt.pem` 不見了（0.3.5 以前移除 kmvpn 會一起刪掉，見 DECISIONS D6c）或金鑰換過，再放一次 |
| `x509: certificate has expired or is not yet valid` | 路由器時間不對，等 NTP 校時完再試 |
