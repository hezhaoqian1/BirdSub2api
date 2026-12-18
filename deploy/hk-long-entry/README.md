# 香港长任务入口

客户地址固定为 `https://api.birdbirdapi.com:30373`。Cloudflare A 记录指向香港 VPS，保持 **仅 DNS**。HAProxy 在 TCP 30373 透传到当前 Railway TCP Proxy，后者转到 `caddy-long:8443`。证书和 DNS-01 续期仍由 Railway Caddy 维护。香港机上的 Coincoin Caddy 独立监听 443。

HAProxy 每 30 秒刷新上游解析，双向空闲上限为 2 小时。网关和模型本身的超时仍然有效。TCP Proxy 不提供原始客户端 IP，使用 IP 白名单的 key 仍然受限。香港机是单点，需关注续费、带宽、流量和证书到期时间。

[告警安装、腾讯云流量包只读权限、排障与回滚](ALERTS.md) · [最近一次切换记录](../railway-migration/2026-12-18.md)

换 Railway 账号后也要检查香港 Caddy 的 `hk.birdapi.ai` 心跳、三个 Coincoin 域名和网关双副本的告警领取时间。不要把心跳路由加到长任务 Caddy。

## 首次部署或更换 VPS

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
