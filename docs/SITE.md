# kmvpn-installer 下載頁（site/）

公開靜態下載頁，部署在 Cloudflare Pages。單檔 `site/index.html`（HTML+CSS+一小段
平台偵測 JS，無外部資源、無追蹤），深淺色跟隨系統，手機版面可用。
偵測不確定（例如 macOS 架構拿不到）時不猜，讓使用者自己選；JS 停用時全部平台清單仍可用。
改偵測邏輯後跑 `node scripts/test-site-detect.js`。

本文件放在 `docs/`，不要移回 `site/`：部署會上傳整個 `site/`，
裡面只留頁面與 `downloads/.gitignore`（下載檔部署時放入），
部署細節與 private repo 名稱不隨站公開。

頁面公開是刻意的：`kmvpn-installer` 與 LuCI 套件都不含秘密（feed 公開、
不需 token，DECISIONS D6j）。LuCI 套件目前不在本站提供下載，頁面只註明
向管理員索取；改連公開 Release 是之後的步驟。

## 下載連結與檔案

頁面連到同站 `/downloads/` 下的檔案，檔名比照 Release 產物，頁面不寫死版本：

```
downloads/kmvpn-installer-windows-amd64.exe
downloads/kmvpn-installer-darwin-arm64
downloads/kmvpn-installer-darwin-amd64
downloads/kmvpn-installer-linux-amd64
downloads/kmvpn-installer-linux-arm64
```

這些二進位檔**不進版控**（`site/downloads/.gitignore` 已擋），由部署流程放入。
只部署 repo 內容的話 `/downloads/` 會是 404，部署前務必先放檔案（見下）。

## 部署方式 A：Wrangler 直接上傳（推薦）

不需要把 private repo 連到 Cloudflare，也不需要任何 token 進 Pages。

1. 從 GitHub Release 下載上述五個 installer 檔（或本機建置產物），放進 `site/downloads/`。
2. 確認五個檔名與上面清單完全一致（改名會讓頁面連結 404）。
3. 在 repo 根目錄執行（第一次會要求登入 Cloudflare）：

   ```bash
   npx wrangler pages deploy site --project-name kmvpn-installer --branch main
   ```

   `--branch main` 不能省：沒指定時 wrangler 依目前 git branch 判斷
   production／preview，在功能 branch 上跑會變成 preview、正式網域不更新。
   第一次執行會建立 Pages 專案，確認專案的 production branch 是 `main`；
   之後每次執行就是一次新部署。
4. 開部署網址，逐一點五個下載按鈕確認能下載、檔名正確。

## 部署方式 B：Cloudflare Pages 連 GitHub（private repo）

頁面內容想跟著 repo 自動更新時用這個；但下載檔不在 repo 裡，
建置時要從 private Release 抓，需要給 Pages 一個唯讀 token。

1. Cloudflare Dashboard → Workers & Pages → Create → Pages →
   Connect to Git，授權 GitHub 並選 private repo `p84183/km-openwrt`。
   （授權範圍只給這個 repo 即可。）
2. 建置設定：
   - Production branch：`main`
   - Build command：見下方腳本（抓最新 Release 的 installer 檔進 `site/downloads/`）
   - Build output directory：`site`
3. 在 Pages 專案的 Settings → Environment variables 加 secret，
   **只加在 Production 環境，不要給 Preview**，並勾選加密（secret）而非明文變數：
   - `GITHUB_TOKEN`：fine-grained PAT，只給 `p84183/km-openwrt` 的
     Contents: Read-only（抓 Release 資產只需要這個），設到期日並記得輪換。
     token 只放 Pages secret，不要寫進 repo 或 build command 明文。
   Preview build 拿不到 token 而失敗是預期的，不要為了讓它過而把 token 也給 Preview
   （等於每個 branch 的 preview build 都能用這支 token）。
4. Build command（需要 `curl` 與 `jq`，Pages 建置環境內建）：

   ```bash
   set -euo pipefail; \
   mkdir -p site/downloads; \
   curl -fsSL -H "Authorization: Bearer $GITHUB_TOKEN" \
     https://api.github.com/repos/p84183/km-openwrt/releases/latest \
   | jq -r '.assets[] | select(.name | startswith("kmvpn-installer-")) | "\(.name) \(.url)"' \
   | while read -r name url; do \
       curl -fsSL -H "Authorization: Bearer $GITHUB_TOKEN" \
         -H "Accept: application/octet-stream" "$url" -o "site/downloads/$name" || exit 1; \
     done; \
   for f in kmvpn-installer-windows-amd64.exe kmvpn-installer-darwin-arm64 \
       kmvpn-installer-darwin-amd64 kmvpn-installer-linux-amd64 \
       kmvpn-installer-linux-arm64; do \
     test -s "site/downloads/$f" || { echo "missing: $f" >&2; exit 1; }; \
   done; \
   ls -l site/downloads
   ```

   `set -euo pipefail` 與結尾逐檔 `test -s` 不能省：PAT 失效、單一資產下載失敗，
   或 Release 少了某個平台檔時，build 必須失敗、不要部署出下載 404 的頁面。
   注意：`releases/latest` 是最新正式版；還沒發過 Release 時建置會失敗。
   要固定某版就把 `latest` 換成 `tags/vX.Y.Z`。
5. 部署後同樣逐一點五個下載按鈕驗證。

方式 B 的代價是多一個放在 Cloudflare 的 GitHub token；沒有自動更新需求的話用方式 A。

## 更新版本流程

1. 照常發 Release（tag 觸發，產物含五個 installer 檔）。
2. 方式 A：重新下載五個檔覆蓋 `site/downloads/`，再跑一次
   `npx wrangler pages deploy site --project-name kmvpn-installer --branch main`。
   方式 B：在 Pages 專案按 Retry deployment（或推任何 commit 觸發重建），
   建置會抓最新 Release。
3. 頁面本身不用改（不寫死版本，也因此不標版本／SHA256，免得跟實際檔案脫節）；
   只有新增／移除平台時才改 `site/index.html` 的按鈕與上方 build command 的檔名清單。
4. 部署後驗證五個連結都能下載，且是新版：同檔名覆蓋更新時 Pages CDN 與瀏覽器
   快取可能短暫給舊檔，驗證時用無痕視窗或在網址後加 `?v=<時間>` 繞過快取，
   並比對下載檔大小／SHA256 與 Release 資產一致（或實際執行看版本行為）。

## 自訂網域（可選）

Pages 專案 → Custom domains → 加網域，照指示在 DNS 加 CNAME 即可。
本站全公開，不需要 Cloudflare Access 或其他存取控制。
