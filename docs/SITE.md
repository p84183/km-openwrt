# kmvpn-installer 下載頁（site/）

公開靜態下載頁，部署在 Cloudflare Pages。單檔 `site/index.html`（HTML+CSS+一小段
平台偵測 JS，無外部資源、無追蹤），深淺色跟隨系統，手機版面可用。
偵測不確定（例如 macOS 架構拿不到）時不猜，讓使用者自己選；JS 停用時全部平台清單仍可用。
改偵測邏輯或下載連結後跑 `node scripts/test-site-detect.js`。

本文件放在 `docs/`，不要移回 `site/`：部署會上傳整個 `site/`，
裡面只留頁面，部署細節與 private repo 名稱不隨站公開。

頁面公開是刻意的：`kmvpn-installer` 與 LuCI 套件都不含秘密（feed 公開、
不需 token，DECISIONS D6j）。

## 下載連結與檔案

下載檔不在本站、也不進版控：installer 在公開 feed repo 的 `installer/`，
頁面直接連 raw 連結，檔名不寫死版本。macOS 是 `.command` 啟動器的 zip
（裸執行檔與 .command 下載後都失去執行權限、Finder 雙擊不了，zip 內保留
0755；啟動器雙擊後下載對應 CPU 的 darwin 安裝器、chmod +x、清 quarantine
並啟動），Linux 是執行檔的 zip，Windows 是裸 .exe：

```
https://raw.githubusercontent.com/p84183/km-openwrt-feed/main/installer/kmvpn-installer-windows-amd64.exe
https://raw.githubusercontent.com/p84183/km-openwrt-feed/main/installer/kmvpn-installer-macos.command.zip
https://raw.githubusercontent.com/p84183/km-openwrt-feed/main/installer/kmvpn-installer-linux-amd64.zip
https://raw.githubusercontent.com/p84183/km-openwrt-feed/main/installer/kmvpn-installer-linux-arm64.zip
```

stable 發佈（推 `v*` tag）時 `scripts/publish-feed.sh` 會把該版 installer
（與 `scripts/kmvpn-installer-macos.command` 啟動器）一併放進 feed 的 `installer/`，連結自動跟最新 stable；test channel 發佈不覆寫
`installer/`。主 repo 是 private、其 Release 資產未授權下載不到，所以不要改連
Release；LuCI 套件同樣從公開 feed 下載（頁面方式三有說明）。

## 部署（Wrangler 直接上傳）

部署只需要靜態 `site/`，不用先放下載檔，也不需要把 private repo 連到
Cloudflare 或給 Pages 任何 token。在 repo 根目錄執行（第一次會要求登入
Cloudflare）：

```bash
npx wrangler pages deploy site --project-name kmvpn-installer --branch main
```

`--branch main` 不能省：沒指定時 wrangler 依目前 git branch 判斷
production／preview，在功能 branch 上跑會變成 preview、正式網域不更新。
第一次執行會建立 Pages 專案，確認專案的 production branch 是 `main`；
之後每次執行就是一次新部署。

## 更新版本流程

1. 照常發 Release（推 `v*` tag）：CI 把套件與五個 installer 一起發佈到公開
   feed，頁面連結不用改、不用重新部署，自動是新版。
2. 只有頁面內容改了才重新部署（上面的 wrangler 指令）；新增／移除平台時
   同步改 `site/index.html` 的按鈕、`scripts/publish-feed.sh` 的 installer
   清單與 `scripts/test-site-detect.js`。
3. 發佈後驗證五個連結未授權能下載（200）、檔名正確，且是新版（比對檔案
   大小／SHA256 與該版 Release 資產一致）。raw 連結有 CDN 快取，剛發佈時
   可能短暫給舊檔，稍等再驗。

## 自訂網域（可選）

Pages 專案 → Custom domains → 加網域，照指示在 DNS 加 CNAME 即可。
本站全公開，不需要 Cloudflare Access 或其他存取控制。
