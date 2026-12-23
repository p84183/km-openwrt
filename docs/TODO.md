# TODO

最新正式版 v0.3.8（2026-12-23 台北時間）。發版時機由使用者決定，tag 在使用者的 Mac 上推（cloud 不能推 tag）。

## 待辦（依建議順序）

1. [ ] **更新流程實機測試**（D6、D6b、D6e、D6f）。MBE70（19.07，opkg）12-22 已確認：頁面「更新」按鈕可用（0.3.5 → 0.3.6）、16:00 自動更新成功（0.3.6 → 0.3.7）。還沒測的：
   - 24.10、25.12 各更新一次；「更新」tab 在實際瀏覽器看一次排版和儲存。
   - 自動更新新安裝預設開啟（D6f），24.10 和 25.12 各一次：全新安裝後 `auto_upgrade=1`、`upgrade_time=04:00` 且 cron 有 04:00 排程；既有關閉／自訂時間的路由器升級後設定不變；preinst 記錄失敗時 opkg／apk 的實際行為（apk pre-upgrade 只標 broken、postinst 應強制關閉自動更新）；postinst commit 失敗後重開機再重裝同版號（可能要 `--force-reinstall`）能完成還原、手動 enable kmvpn-feed 排不了 cron。
   - 只裝 LuCI 套件、由頁面下載 kmvpn（D6b），24.10 和 25.12 各一次：瀏覽器能否跨來源下載 GitHub API（只在本機模擬過）、25.12 移除 kmvpn 後 `/etc/apk/keys/km-openwrt.pem` 還在（D6c，暫存 root 已驗證）、`/etc/config/kmvpn_feed` 先存在時 opkg／apk 是否保留 token。
   - 更新 LuCI 套件後（postinst 改 `rpcd reload`，D6e）頁面自動重新整理且不用重新登入，含 MBE70 廠商 rpcd。
   - feed repo 的 `verify` 暫存分支是否已刪（預設分支已改回 `main`）。
2. [ ] **實體路由器長時間測試**：UZ801 已測過區網 NAT、kill switch、NTP 直連、DNS 分流、IPv6 阻擋、開關機阻擋、清單更新、強制區網 DNS。穩定度只跑了兩天，目標連續 3–5 天。也建議再測一台 MT7981（如 GL.iNet MT3000）。
   - 12-17（香港，不斷線）：7 小時 41 分，0 次斷線，記憶體 11–14 MB 持平。
   - 12-18（每 5 分鐘擋 30 秒）：59 次全部自己連回，香港 0–8 秒，深圳 8–18 秒（中位數 9 秒）。記錄程式 14:48 停止，原因不明。
3. [ ] **伺服器要求換線**：用真實帳號觸發 `SHOULD_CHANGE_SERVER`，確認會換到別台。
4. [ ] **指定線路實測**：LuCI 選一台指定線路，確認只連那台、訊號格正確；國家線路行為不變。依國家分組的選單（12-22）要在 Bootstrap 和實際用的主題各看一次：展開時線路縮排、收起時顯示「國家 線路名」。
5. [ ] **OpenWrt 19.07 實測**（MBE70，D4g、D4h）：nft 規則在這台核心載不進去，0.3.8 起自動改用 iptables（0.3.7 以前防護都沒生效）。12-23 已確認（唯讀）：0.3.8 後端是 iptables，kill switch、NTP 直連規則載入成功，`kmvpn_cn` 8795 筆。還沒確認：實際斷線擋住、強制區網 DNS 與擋 IPv6（這台目前沒開／不是全域模式）、fw3 reload、NTP 計數、硬體加速。在 MBE70 上依序確認（結果貼回來）：
   - 後端：`logread | grep -e firewall: -e guard -e "hardware acceleration"`，要看到 `firewall: iptables (nftables probe failed ...)`、`guard (iptables): kill switch on ...`；LuCI 狀態表有「防火牆後端：iptables + ipset」、沒有紅字。
   - 規則：`iptables -S FORWARD | head -3`（第一條是 `-i br-lan -j kmvpn_guard`）、`iptables -t nat -S | grep kmvpn`、`ip6tables -S FORWARD | head -2`、`iptables -t mangle -S | grep kmvpn`；`ipset list kmvpn_cn | head -8`（智能模式，Number of entries 約 8800）。
   - 斷線擋住：連線中把 VPN 伺服器擋掉（或 `kill -STOP $(pidof kmvpn)`，記得 `kill -CONT`），區網電腦開國外網站要立刻失敗，不會改走原本的網路。
   - fw3 reload：`iptables -S FORWARD | head -3; fw3 reload; iptables -S FORWARD | head -3; sleep 11; iptables -S FORWARD | head -3`（`-t nat -S PREROUTING`、`-t mangle -S PREROUTING`、`-t mangle -S OUTPUT`、`-t nat -S POSTROUTING` 也各看一次）。kmvpn 的 jump 要排在第一條（`-P` 那行之後），不能只是還在。第二次就在最前面表示 include 生效；第三次才在最前面表示靠 10 秒檢查，`logread | grep "rules were missing"`。
   - NTP 直連：連線中 `logread | grep "ntp bypass"`；`iptables -t mangle -S kmvpn_ntp_mark | tail -1` 的計數在校時後會增加（`iptables -t mangle -L kmvpn_ntp_mark -v -n`）；路由器 `ntpd -q -p pool.ntp.org` 能校時；區網電腦校時（Windows：`w32tm /resync`）成功。
   - ipset 載入時間：智能模式下 `logread` 看 `guard (iptables)` 和前一行的時間差；`kmvpn cnip update` 後看更新時有沒有斷線。
   - mark 有沒有撞：`iptables-save -t mangle | grep -i mark; ip rule`，除了 kmvpn 的 0x10000000/0x10000000 以外，不要有別的規則用到 0x10000000 這個 bit。
   - 硬體加速：`logread | grep "hardware acceleration"` 要看到 flushed。先停 kmvpn，在區網電腦開一個大檔下載（國外網站），再用全域模式啟動 kmvpn：下載應該斷掉或卡住後從 VPN 重新開始；如果繼續全速跑完，就是加速的連線漏出去了，請貼 `cat /sys/kernel/debug/ecm/ecm_db/connection_count_simple` 和 log。
6. [ ] **查清楚 UDP 測速逾時**：MBE70 0.3.7 在 12-22 17:18 到 12-23 09:50 重連 41 次（19:00–23:00 最密，每次約 1 秒恢復），原因全是 `[udp 47.86.31.43:35678] 伺服器無回應（測速逾時）`。要分清楚是伺服器／線路真的沒回應，還是 kmvpn 的判定太敏感。kmvpn：10 秒沒收到伺服器封包送一次測速，3 秒沒回就重連；Android（peng-ev 上的 Kotlin 原始碼）：socket 讀取 10 秒逾時送一次測速，2 秒沒回就關掉重連，所以 kmvpn 比 App 寬鬆。iOS 未比對。
7. [x] ~~**nft 檢查失敗不要洗 log**：iptables 機器（MBE70）每次啟動先跑 nft 檢查，log 留一串 nft 錯誤才改用 iptables，功能正常但看起來像故障。改成一行摘要。~~ 已由 PR 35 修好（12-23）。
8. [ ] **MIPS 實測**：`mips`／`mipsel` 只有編譯過，沒在真機上跑（記憶體、效能）。
9. [ ] **自訂分流規則**：LuCI 指定網域／IP 一定走 VPN 或一定直連。
10. [ ] 確定目標機型；有低階機（≤16MB flash / ≤64MB RAM）需求時評估改 C 或 UPX 壓縮。
11. [ ] OpenWrt SDK 用的 `Makefile`（golang-package.mk），進正式 feed、對應精確 Architecture（優先度低）。
12. [ ] **路由衝突**：加路由用 replace，會蓋掉其他 VPN 的同網段路由（如 `0.0.0.0/1`），且不會還原。要與其他 VPN 並存時再處理。

13. [ ] **設定匯入／匯出實機驗證**（DECISIONS D8）：真路由器匯出（不含／含秘密）後匯入另一台或同台，確認欄位、秘密保留、備份目錄權限、服務依 on/off 啟停；故意匯入損壞檔案確認設定不變；19.07 主題下「備份」tab 排版（桌面／手機）。

## 不做

- ClientType 改成 7：VPN 伺服器拒絕 7，維持 2（DECISIONS D4）。伺服器日後支援時再議。
- IPv6 走 VPN（協定只有 IPv4，見 DECISIONS D7）。
