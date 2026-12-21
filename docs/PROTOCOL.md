# KM VPN 協定筆記

整理自 km-android（`network/vpn/*`、`KmVpnService.kt`、`network/api/*`）與 km-ios（`TunnelProvider/Packet/*`、`PacketTunnelProvider.swift`），兩者行為相同，以 Android 類別名稱為主。

## 1. 連線流程

1. HTTPS `GET /Member/CheckAvailable` 取得帳號狀態、伺服器清單、`MemberIP`、登入重試參數。
2. 依 `ServerPriority` 排出「伺服器 × 協定」候選清單（`SocketTunnel.generateConnectServerList`）。
3. 對候選逐一建立 UDP 或 TCP 連線，送出 `LOGIN`，等 `LOGIN_OK`。
4. 成功後建立 TUN（MTU 1400，位址為伺服器配發的 IP/24，DNS 為配發的 DNS），開始雙向轉送 IP 封包。
5. 斷線時先重連同一台；登入失敗才換下一個候選；清單用完或收到 `SHOULD_CHANGE_SERVER` 就重新呼叫 CheckAvailable。

## 2. HTTP API

- 網域：依序嘗試 `https://NNN.<md5>.xyz`（兩個）與 `https://kmvpn.net`。
  `<md5>` 是 `md5("km{YYYY}y-{MM}m-{WW}")` 十六進位字串中偶數位置的 16 個字元，`WW` 為 01、02，年月以 GMT 計，`NNN` 是三個隨機數字（`Md5DomainManager`）。
- 共通參數：`ClientType`、`Ajax=1`、`Lang`（`zh_tw` / `en`）。
- 回應：`{"Status":1,"Data":...,"Msg":"..."}`，`Status != 1` 代表錯誤。

| 路徑 | 參數 | Data |
|---|---|---|
| `/Member/Login` | `Account`, `LoginPwd`（明文） | `{Account, Token}` |
| `/Member/CheckAccount` | `Account`, `Token`, `DeviceId` | `{Account, Token}` |
| `/Member/GetLines` | `Account` | `[{LineId, LineName, LineNameEN, LineImage, Servers[]}]` |
| `/Member/CheckAvailable` | `Account`, `Token`, `LineId`, `LineServerId`（可省略）, `Identity`, `Version` | `{Code, Value, MemberIP, Servers[], Timeout, TryTimes, ServerPriority}` |

`Server`：`{LineServerId, ServerName, ServerNameEN, ServerIP, UdpPort, TcpPort, ProtocolPriority:"udp,tcp"}`

`Code`（AccountStat）：1 不存在、2 停用、3 付費中、4 流量用完、5 流量與免費額度用完、6 時數用完、7 免費到期。
只有 3、4、6 可以連線。

`ClientType`：0 全部、1 Windows、2 Android、3 Android TV、4 iOS、5 Mac、6 Apple TV、7 OpenWrt。路由器預設用 2（VPN 伺服器還不接受 7，見 DECISIONS D4）。

## 3. 封包格式（全部 big-endian，**沒有加密**）

### UDP

| 種類 | 內容 |
|---|---|
| 指令 | `[0x00][cmd][payload…]` |
| 資料 | 原始 IPv4 封包，沒有標頭（第一個 byte 是 0x45，不會是 0） |

### TCP（串流，逐 frame 讀）

`[version:1][cmd:1][length:2][payload:length]`

- `version=0` 是指令，`version=1, cmd=0` 是資料（payload 為 IP 封包）。

### 指令

| cmd | 名稱 | 方向 | payload |
|---|---|---|---|
| 1 | LOGIN | C→S | account(u32) + clientType(u8) + token(256, 補 0) + memberIP(128, 補 0) = 389 bytes |
| 2 | LOGIN_OK | S→C | result(u8) + ip(u32) + dns(u32) + gateway(u32) |
| 3 | LOGIN_ERR | S→C | result(u8) |
| 4 | LOGOUT | C→S | 無（只有 UDP 會送） |
| 5 | TEST_SPEED | 雙向 | sequence(u32) |
| 6 | NEED_RELOGIN | S→C | |
| 7–14 | 帳號停用、時數/流量用完、須付費、帳號不存在、裝置數上限 | S→C | 需中斷 |
| 15 | SHOULD_CHANGE_SERVER | S→C | 重新呼叫 CheckAvailable |
| 100 | DEBUG | S→C | 忽略 |

LOGIN 的 result：1 成功、2 帳號/token 錯、3 IP 連線數上限、4 無可用連線、5 建立 tun 失敗、6 epoll 失敗、7 帳號連線數上限。
2、3、7 會直接停止，不再換伺服器。

### 登入重試

- UDP：送 `TryTimes` 次（預設 3），每次等 `Timeout` 毫秒（預設 1000）。
- TCP：送 1 次，等 2000 毫秒。

### 保活

Android 在 socket 10 秒收不到東西時送 TEST_SPEED，測速逾時就斷線重連；iOS 在 10 秒沒有封包時送 TEST_SPEED。
路由器版本：10 秒沒收到任何封包就送 TEST_SPEED，再等 3 秒沒回應就重連。

## 4. 路由模式

- 全域：Android 用 `addRoute("0.0.0.0", 0)`；路由器用 `0.0.0.0/1` + `128.0.0.0/1` 指向 kmvpn0，伺服器 IP 另外加 /32 走 WAN。
- 智能（`SpeedUpMode.SMART`）：只把中國大陸 IP 段（`res/raw/cn_ip.txt`）加進 VPN 路由，只用在中國線路（見 DECISIONS D4）。
  DNS 比照 App 的 `DnsInterruptManager`：回應不是大陸 IP 時改用境外 DNS（8.8.8.8）的答案。
