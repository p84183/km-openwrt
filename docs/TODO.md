# TODO

## 待辦

1. [ ] 深圳線路 API 回直連 IP 時大封包被丟：等伺服器端查。

## 不做

- ClientType 改成 7：伺服器拒絕，維持 2（D4）。
- IPv6 走 VPN：協定只有 IPv4（D7）。
- MIPS 真機測試：沒有機器，有再測。
- MT7981 機型（如 GL.iNet MT3000）實測：目前只支援 MBE70 和 UZ801，要支援新機型再加回來。
- OpenWrt SDK 用的 `Makefile`：用自己的套件來源（D3）。
- 自訂分流規則、與其他 VPN 的路由衝突：有需要再說（D10）。
