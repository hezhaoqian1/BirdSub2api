# 香港长任务入口

客户地址有两个，长期同时有效：

- **`https://api.birdbirdapi.com`**：对外推荐，标准 443 端口。
- `https://api.birdbirdapi.com:30373`：老客户在用，不要下线。

Cloudflare A 记录指向香港 VPS，保持 **仅 DNS**。HAProxy 在 TCP 30373 透传到当前 Railway TCP Proxy，后者转到 `caddy-long:8443`。30373 的证书和 DNS-01 续期仍由 Railway Caddy 维护。

443 由香港机的 Caddy 监听，按域名分流：Coincoin 的三个域名转到 clawfather；`api.birdbirdapi.com`（配置见 [birdapi.caddy](birdapi.caddy)）转到本机 HAProxy 的 30373，再走同一条线路。所以换 Railway 账号时只改 HAProxy，两个地址一起切换。443 的证书由香港 Caddy 自动签发，依赖 80 端口。

HAProxy 每 30 秒刷新上游解析，双向空闲上限为 2 小时。网关和模型本身的超时仍然有效。TCP Proxy 不提供原始客户端 IP，使用 IP 白名单的 key 仍然受限。香港机是单点，需关注续费、带宽、流量和证书到期时间。

[告警安装、腾讯云流量包只读权限、排障与回滚](ALERTS.md) · [Railway 切换记录](../railway-migration/2026-12-18.md)

换 Railway 账号后也要检查香港 Caddy 的 `hk.birdapi.ai` 心跳、三个 Coincoin 域名和网关双副本的告警领取时间。不要把心跳路由加到长任务 Caddy。

## 当前主机

腾讯云轻量应用服务器，中国香港，**锐驰型** 2 核 4 GB，峰值 200 Mbps，不限流量。IP、实例 ID、密码和私钥不写入仓库。峰值带宽不是腾讯云的承诺指标。

2026-12-23 从入门型（30 Mbps、2048 GB/月）换到这台。原因是长任务入口的客户上传跑满 30 Mbps，10 MB 以上请求的耗时中位数从 19 秒升到 42 秒，当时 CPU 和内存都很空闲。入门型和通用型**不能原地升级到锐驰型**，只能新购后迁移。

## 更换 VPS（不停机）

新旧两台同时运行，只改 DNS。按顺序做，任何一步不通过都不要切 DNS。

1. **购买**：中国香港、Debian 纯系统镜像。云防火墙放通 TCP 22、80、443、30373。80 用于 443 站点的证书续期。
2. **登录**：核对并保存 SSH 主机指纹，装入公钥，确认密钥可登录后再关闭密码登录，并验证密码登录被拒绝。
3. **安装**：`haproxy`、`python3`、`unattended-upgrades` 用系统源，`caddy` 用官方 apt 源。开启 BBR。
4. **复制**：从旧机直接复制 `/etc/haproxy/haproxy.cfg`、`/etc/caddy/`（含 `birdapi.caddy`）、`/var/lib/caddy/`（含证书私钥，不要落到本地磁盘）。随后 `chown -R caddy:caddy /var/lib/caddy /var/log/caddy`。带上证书，切换前就能完整验证 HTTPS。
5. **监控**：按[安装步骤](ALERTS.md#主机安装--升级)部署，`host.env` 写新机的到期日、带宽和流量。不要复制旧机的 `state.json`。
6. **切换前验证**：对四个域名的 443 和 `api.birdbirdapi.com:30373` 分别用 `curl --resolve <域名>:<端口>:<新IP>` 请求 `/health`，预期 200 且证书有效。`api.birdbirdapi.com` 两个端口匿名请求 `/v1/models` 都应为 401。心跳时间戳应每分钟更新。
7. **切换**：先保存旧记录，再把 `hk.birdapi.ai`、`api.birdapi.ai`、`birdapi.ai`、`api.birdbirdapi.com` 的 A 记录改为新 IP，保持仅 DNS、TTL 60。
8. **切换后验证**：运行 `python -I deploy/hk-long-entry/monitor/monitor.py external`，并确认新机有真实客户连接、`caddy-long` 日志没有新增 4xx/5xx。
9. **收尾**：更新本机 `migration.json` 的 `long_entry.relay_ipv4`，否则下次换 Railway 账号会改到旧机。客户端会复用旧连接，HTTP/2 长连接可能几天不断。用相同配置强制重载 `caddy-long`（容器内取 `127.0.0.1:2019/config/`，带 `Cache-Control: must-revalidate` 原样 POST 回 `/load`），它会通知客户端重连，进行中的请求会正常跑完。等旧机 `ss -Htn state established '( sport = :30373 or sport = :443 )'` 清空后再退机。

回滚：把四条 A 记录改回旧 IP。退掉旧机后不能再这样回滚。

## 首次部署 HAProxy

1. 在 Debian 上安装 `haproxy`、`curl`、`python3`，核对 SSH 主机指纹。示例模板适用于独立 HAProxy 服务，已有其他站点时请合并配置。备份 `/etc/haproxy/haproxy.cfg`。
2. 把 `haproxy.cfg.in` 的 `@RAILWAY_TCP@` 替换为当前 `caddy-long` 对应的 `<名称>.proxy.rlwy.net:<分配端口>`，保存到 `/etc/haproxy/haproxy.cfg`。使用客户域名作目标会造成转发循环。
3. 执行 `haproxy -c -f /etc/haproxy/haproxy.cfg`。通过后执行 `systemctl enable --now haproxy` 和 `systemctl reload haproxy`。云防火墙只需新增 TCP 30373 入站。
4. 从外网执行 `curl --resolve api.birdbirdapi.com:30373:<VPS_IP> https://api.birdbirdapi.com:30373/health`，预期证书有效且返回 200。匿名请求 `/v1/models` 应返回 401。核对 Coincoin 的 `/health` 仍返回 200。
5. 备份原始 DNS 记录，验收通过后把 `api.birdbirdapi.com` 改为上述 A 记录。待缓存刷新，再去掉 `--resolve` 复测。若首次切换失败且旧端口仍为 30373，可恢复备份的仅 DNS CNAME。日后 Railway 改用其他端口，恢复 CNAME 无法保留 30373。

## 换 Railway 账号

在 `deploy/railway-migration/work/migration.json` 中填入 `long_entry.relay_ipv4`、`ssh_key`、`ssh_known_hosts`，保留示例的域名和 `public_port`。不提交实际配置、私钥或服务变量。在 `deploy/railway-migration/` 下运行以下命令。

- 新旧项目映射就绪、停旧网关前，运行 `python -X utf8 scripts/12_long_entry.py --check`。检查 DNS、SSH、旧目标和固定入口。需要旧项目读取权限。
- 新网关就绪后，运行 `python -X utf8 scripts/12_long_entry.py`。脚本需要读取新旧项目的 TCP Proxy。它通过 SSH 发送 `switch.py`，仅修改 `server railway` 的目标，先核对旧目标并预检新后端，校验配置后原子替换并平滑重载。重复执行会验证已生效的配置。
- 本机公网验证失败时，先排查 DNS、网络和 HAProxy 实际目标。`python -X utf8 scripts/20_verify.py` 也会检查目标与新项目是否一致。旧连接会保留在旧 worker，停掉旧网关或旧 Railway 项目仍会中断这些连接。

## 回滚

新目标预检失败时配置保持原样。若替换后重载或香港机本地检查失败，脚本尝试恢复旧配置并再次重载。若 SSH 中断，先核对 `/etc/haproxy/haproxy.cfg`、`systemctl status haproxy` 和 `journalctl -u haproxy`，确认实际状态。

手动回切前确认旧网关和数据库仍可安全接收流量。`haproxy.cfg.previous` 只保存上一份配置，核对其中的目标后在香港机执行以下命令。切换转发目标不会回滚数据库或启动旧网关。

```sh
cd /etc/haproxy && haproxy -c -f haproxy.cfg.previous &&
  cp -p haproxy.cfg.previous haproxy.cfg.rollback &&
  mv haproxy.cfg.rollback haproxy.cfg && systemctl reload haproxy
```

再次验证固定域名的 TLS、200 和 401。保持 DNS、443 和客户端配置不变。
