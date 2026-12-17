# 自建更新來源（feed）

裝過一次 kmvpn 以後，路由器可以自己下載新版升級，不用再手動上傳套件：

```bash
kmvpn-upgrade check   # 只看有沒有新版
kmvpn-upgrade         # 有新版就下載並安裝（VPN 會中斷幾秒）
```

## 運作方式

- 每次推 `v*` tag，CI 除了建立 GitHub Release，還會把這一版的套件整理成「feed」，推到另一個 **private** repo `p84183/km-openwrt-feed`。
  這個 repo 只放打包好的套件，不含原始碼，而且每次都整個換掉，只保留最新一版，所以不會越來越大（舊版仍在 km-openwrt 的 Releases）。
- 路由器上的 `kmvpn-upgrade` 用設定好的 token 讀這個 repo（經由 GitHub API），只下載自己 CPU 架構的那一份（約 3MB）到 `/tmp/kmvpn-feed/`，然後交給 apk（25.12）或 opkg（24.10）安裝。
- 為什麼不直接把網址寫進 apk/opkg 的套件來源設定：私有 repo 需要帶 token，而 opkg 的下載工具只有在伺服器回 401 時才會送帳密，GitHub 對沒權限的請求回 404，所以 opkg 讀不到。改成由 kmvpn 自己下載就沒有這個問題，apk 和 opkg 也能用同一套流程。
- 安全性：
  - apk 會用 `/etc/apk/keys/km-openwrt.pem` 檢查每個 `.apk` 的簽章。
  - opkg 的 `.ipk` 本身沒有簽章，所以 `kmvpn-upgrade` 先用 `usign` 和 `/etc/opkg/keys/` 裡我們的公鑰檢查 feed 的 `Packages` 索引簽章，再比對每個 `.ipk` 的 SHA256 是不是跟索引裡的一樣。
  - 兩把公鑰都包在 kmvpn 套件裡，第一次安裝後就有了。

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

`<架構>` 是 `mipsel`、`mips`、`armv7`、`armv5`、`aarch64`、`x86_64`、`i386`，跟 Release 檔名一樣；路由器從已安裝的套件（`/usr/share/kmvpn/pkgarch`）知道自己是哪一個。`files.txt` 是這個目錄所有檔案的 SHA256 清單。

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

   私鑰請跟 apk 私鑰一起備份。換了金鑰，路由器要重新安裝一次新版套件（裡面帶新公鑰）。

3. **讓 CI 可以推到 feed repo**：產生一把 SSH 金鑰，公鑰設成 feed repo 的 deploy key（要勾寫入權限），私鑰存成 km-openwrt 的 secret：

   ```bash
   ssh-keygen -t ed25519 -N '' -C km-openwrt-ci -f /tmp/feed-deploy
   gh repo deploy-key add /tmp/feed-deploy.pub -R p84183/km-openwrt-feed --allow-write --title km-openwrt-ci
   gh secret set FEED_DEPLOY_KEY -R p84183/km-openwrt < /tmp/feed-deploy
   rm /tmp/feed-deploy /tmp/feed-deploy.pub
   ```

   這把金鑰只能寫 feed repo，碰不到 km-openwrt 本身。

4. **產生路由器用的唯讀 token**：到 GitHub → Settings → Developer settings → Personal access tokens → **Fine-grained tokens** → Generate new token：
   - Repository access：Only select repositories → 只選 `km-openwrt-feed`
   - Permissions → Repository permissions → **Contents: Read-only**（其他都不用）
   - Expiration：自己決定；到期後產生新的，再到路由器上換掉即可

   這個 token 就算外流，也只能下載打包好的套件，看不到原始碼。

5. 推下一個 `v*` tag，CI 跑完後 feed repo 裡就會有東西。沒設 `FEED_DEPLOY_KEY` 時 CI 只會顯示警告、不會推 feed；設了但缺少簽章金鑰時，CI 會失敗，避免發佈路由器不接受的 feed。

## 路由器設定

路由器上必須已經裝了「有 `kmvpn-upgrade` 的版本」（這個功能加入之後的版本），第一次還是要用以前的方式手動安裝（見 README）。

LuCI：**服務 → KM VPN → 進階設定**，最下方的「更新來源」：

- **網址**：留空就是預設的私有 feed。
- **Token**：貼上第 4 步的 token。
- 按「儲存並套用」，再按「檢查新版」確認讀得到。改這裡不會重新啟動 VPN。

或用指令：

```bash
uci set kmvpn_feed.feed.token='github_pat_xxxx'
uci commit kmvpn_feed
kmvpn-upgrade check
```

設定存在 `/etc/config/kmvpn_feed`，升級時會保留。

## 換更新來源

來源隨時可以換，換完不用重裝：

```bash
# 換成別的網址（例如改成公開的 GitHub Pages，或自己的伺服器）
uci set kmvpn_feed.feed.url='https://example.com/km-openwrt-feed'
uci set kmvpn_feed.feed.token=''          # 公開的來源不需要 token
uci commit kmvpn_feed

# 回到預設的私有 feed
uci set kmvpn_feed.feed.url=''
uci commit kmvpn_feed
```

任何 HTTPS 伺服器都可以當來源，只要放的是同樣的目錄結構（`VERSION`、`apk/<架構>/…`、`ipk/<架構>/…`）。有 token 時會以 `Authorization: Bearer <token>` 送出。

要讓 CI 推到別的 GitHub repo，在 km-openwrt 設定 Actions 變數 `FEED_REPO`（例如 `gh variable set FEED_REPO -R p84183/km-openwrt -b 帳號/repo`），並把 deploy key 加到那個 repo。

如果之後 feed 改成公開網址，25.12 的路由器也可以不用 `kmvpn-upgrade`，直接把它加進 apk 的套件來源：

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
| `Packages 簽章驗證失敗` | `/etc/opkg/keys/` 裡沒有我們的公鑰（舊版套件沒帶），先手動裝一次新版 |
| `UNTRUSTED signature` | `/etc/apk/keys/km-openwrt.pem` 不見了或金鑰換過 |
| `x509: certificate has expired or is not yet valid` | 路由器時間不對，等 NTP 校時完再試 |
