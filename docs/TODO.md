# TODO

最新正式版 v0.3.3（2026-11-25），之後合併的變更尚未發版。

## 待辦（依建議順序）

1. [ ] VPN 伺服器支援 ClientType 7 後，再決定預設要不要改成 7（見 DECISIONS D4）。
2. [ ] 建立 feed：使用者自己建 `p84183/km-openwrt-feed`，設定 secret `OPKG_SIGN_KEY`、`FEED_DEPLOY_KEY`（步驟見 FEED.md；尚未確認是否已完成）。
   - 2026-12-21：已建好並設定，用暫時分支驗證發佈、checksum、簽章都通過。feed repo 的預設分支要由使用者改回 `main`、刪掉 `verify` 分支。
   - LuCI 更新介面（自動檢查、刷新／更新按鈕、自動更新排程，見 D6）做好後，要在路由器上實測一次更新與自動更新。 更新設定已搬到獨立的「更新」tab（12-22），實測時順便在真的瀏覽器看一次排版和儲存。
   - 自動更新新安裝預設開啟（D6f）要在 24.10 和 25.12 各實測一次：全新安裝後 `auto_upgrade=1`、`upgrade_time=04:00` 且 cron 有 04:00 排程；既有關閉／自訂時間的路由器升級後設定不變；順便確認 preinst 記錄失敗時 opkg／apk 的實際行為（apk pre-upgrade 只標 broken、postinst 應強制關閉自動更新），以及 postinst commit 失敗後重開機再重裝同版號（可能要 `--force-reinstall`）能完成還原、手動 enable kmvpn-feed 排不了 cron。
   - 只裝 LuCI 套件、由頁面下載 kmvpn（D6b）要在 24.10 和 25.12 各實測一次：瀏覽器能否跨來源下載 GitHub API（只在本機模擬過）、25.12 移除 kmvpn 後 `/etc/apk/keys/km-openwrt.pem` 還在（D6c，暫存 root 已驗證）、`/etc/config/kmvpn_feed` 先存在時 opkg／apk 是否保留 token、裝完 LuCI 套件、`rpcd reload`（postinst 已改 reload，保留登入 session）後頁面會不會自動重新整理且不需重新登入（PR 21 的更新也一樣）。
3. [ ] 發新版本：使用者決定時機，tag 在使用者的 Mac 上推（cloud 不能推 tag）。
4. [ ] **實體路由器長時間測試**：UZ801 已測過區網 NAT、kill switch、NTP 直連、DNS 分流、IPv6 阻擋、開關機阻擋、清單更新、強制區網 DNS。穩定度只跑了兩天，目標連續 3–5 天。也建議再測一台 MT7981（如 GL.iNet MT3000）。
   - 12-17（香港，不斷線）：7 小時 41 分，0 次斷線，記憶體 11–14 MB 持平。
   - 12-18（每 5 分鐘擋 30 秒）：59 次全部自己連回，香港 0–8 秒，深圳 8–18 秒（中位數 9 秒）。記錄程式 14:48 停止，原因不明。
5. [ ] **伺服器要求換線**：用真實帳號觸發 `SHOULD_CHANGE_SERVER`，確認會換到別台。
6. [ ] **指定線路實測**：LuCI 選一台指定線路，確認只連那台、訊號格正確；國家線路行為不變。依國家分組的選單（12-22）要在 Bootstrap 和實際用的主題各看一次：展開時線路縮排、收起時顯示「國家 線路名」。
7. [ ] **OpenWrt 19.07 實測**（MBE70，D4g）：kill switch、強制區網 DNS、IPv6 阻擋、NTP 直連在 nft 0.9.2 + 4.14 核心生效；`nft list tables` 要看到 kmvpn_guard、kmvpn_ntp，DNS 轉向和 NTP masquerade 是 nat 鏈，要確認跟 fw3（iptables）的 nat 並存正常。
8. [ ] **MIPS 實測**：`mips`／`mipsel` 只有編譯過，沒在真機上跑（記憶體、效能）。
9. [ ] **自訂分流規則**：LuCI 指定網域／IP 一定走 VPN 或一定直連。
10. [ ] 確定目標機型；有低階機（≤16MB flash / ≤64MB RAM）需求時評估改 C 或 UPX 壓縮。
11. [ ] OpenWrt SDK 用的 `Makefile`（golang-package.mk），進正式 feed、對應精確 Architecture（優先度低）。
12. [ ] **路由衝突**：加路由用 replace，會蓋掉其他 VPN 的同網段路由（如 `0.0.0.0/1`），且不會還原。要與其他 VPN 並存時再處理。

## 不做

- IPv6 走 VPN（協定只有 IPv4，見 DECISIONS D7）。
