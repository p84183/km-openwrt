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
7. [ ] **OpenWrt 19.07 實測**（MBE70，D4g、D4h）：nft 規則在這台核心載不進去，下一版起應自動改用 iptables。在 MBE70 上依序確認（結果貼回來）：
   - 後端：`logread | grep -e firewall: -e guard -e "hardware acceleration"`，要看到 `firewall: iptables (nftables probe failed ...)`、`guard (iptables): kill switch on ...`；LuCI 狀態表有「防火牆後端：iptables + ipset」、沒有紅字。
   - 規則：`iptables -S FORWARD | head -3`（第一條是 `-i br-lan -j kmvpn_guard`）、`iptables -t nat -S | grep kmvpn`、`ip6tables -S FORWARD | head -2`、`iptables -t mangle -S | grep kmvpn`；`ipset list kmvpn_cn | head -8`（智能模式，Number of entries 約 8800）。
   - 斷線擋住：連線中把 VPN 伺服器擋掉（或 `kill -STOP $(pidof kmvpn)`，記得 `kill -CONT`），區網電腦開國外網站要立刻失敗，不會改走原本的網路。
   - fw3 reload：`iptables -S FORWARD | head -3; fw3 reload; iptables -S FORWARD | head -3; sleep 11; iptables -S FORWARD | head -3`（`-t nat -S PREROUTING`、`-t mangle -S PREROUTING`、`-t mangle -S OUTPUT`、`-t nat -S POSTROUTING` 也各看一次）。kmvpn 的 jump 要排在第一條（`-P` 那行之後），不能只是還在。第二次就在最前面表示 include 生效；第三次才在最前面表示靠 10 秒檢查，`logread | grep "rules were missing"`。
   - NTP 直連：連線中 `logread | grep "ntp bypass"`；`iptables -t mangle -S kmvpn_ntp_mark | tail -1` 的計數在校時後會增加（`iptables -t mangle -L kmvpn_ntp_mark -v -n`）；路由器 `ntpd -q -p pool.ntp.org` 能校時；區網電腦校時（Windows：`w32tm /resync`）成功。
   - ipset 載入時間：智能模式下 `logread` 看 `guard (iptables)` 和前一行的時間差；`kmvpn cnip update` 後看更新時有沒有斷線。
   - mark 有沒有撞：`iptables-save -t mangle | grep -i mark; ip rule`，除了 kmvpn 的 0x10000000/0x10000000 以外，不要有別的規則用到 0x10000000 這個 bit。
   - 硬體加速：`logread | grep "hardware acceleration"` 要看到 flushed。先停 kmvpn，在區網電腦開一個大檔下載（國外網站），再用全域模式啟動 kmvpn：下載應該斷掉或卡住後從 VPN 重新開始；如果繼續全速跑完，就是加速的連線漏出去了，請貼 `cat /sys/kernel/debug/ecm/ecm_db/connection_count_simple` 和 log。
8. [ ] **MIPS 實測**：`mips`／`mipsel` 只有編譯過，沒在真機上跑（記憶體、效能）。
9. [ ] **自訂分流規則**：LuCI 指定網域／IP 一定走 VPN 或一定直連。
10. [ ] 確定目標機型；有低階機（≤16MB flash / ≤64MB RAM）需求時評估改 C 或 UPX 壓縮。
11. [ ] OpenWrt SDK 用的 `Makefile`（golang-package.mk），進正式 feed、對應精確 Architecture（優先度低）。
12. [ ] **路由衝突**：加路由用 replace，會蓋掉其他 VPN 的同網段路由（如 `0.0.0.0/1`），且不會還原。要與其他 VPN 並存時再處理。

## 不做

- IPv6 走 VPN（協定只有 IPv4，見 DECISIONS D7）。
