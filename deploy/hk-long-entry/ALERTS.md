# 香港入口告警与值班手册

监控范围：Coincoin 的三个 443 入口、BirdAPI 长任务入口的 30373 和 443 两个地址、香港主机资源与续费。架构及切换见[固定入口](README.md)。不调用付费模型，不增加数据库、对外端口或新的企微机器人。

## 两条检查路径

1. **主路径**：香港 `hk-monitor.timer` 每分钟读 `eth0`、根分区和登记到期日，只向本机文件写入时间戳及五个等级。香港 Caddy 在 `https://hk.birdapi.ai/.well-known/hk-monitor-pulse` 发布这个文件，不发布 IP、流量明细或配置。Railway 网关由已有 leader + 共享数据库领取任务（约每分钟一次），并发检查五个 `/health` 和心跳。事件与状态在同一事务写入，沿用运营告警的企业微信队列和重试机制。
2. **独立兜底**：主仓库 `main` 上的 [HK entry monitor](../../.github/workflows/hk-monitor.yml) 计划每 5 分钟从 GitHub 再查一次，失败 30 秒后重试一次。失败看 Actions 记录和个人的 Actions 通知设置；不直接发企微，不读取生产密钥。调度可能延迟，不能保证五分钟内通知。若 Railway 或数据库整体故障，主路径也可能无法投递。

## 如何处理

| 信号 | 规则 | 排查 |
|---|---|---|
| 公网 / 心跳 | 单次 10 秒；TLS、HTTP 200、JSON `status=ok`，443 还须为 `coincoin-proxy`。心跳过期 10 分钟、超前 2 分钟或格式不合法也算失败。连续两轮失败合并报严重，持续异常约 30 分钟再报，连续两轮正常恢复 | 对照 `clawfather.up.railway.app/health` 和 `birdapi.up.railway.app/health`。仅 443 查香港 Caddy；`api.birdbirdapi.com` 两个端口都异常查 HAProxy、TCP Proxy 和 `caddy-long`，只有它的 443 异常查 `birdapi.caddy`；全部异常先查 DNS、香港网络和主机。心跳失联不清除资源告警 |
| TLS | 每域名证书剩余 ≤7 / ≤2 天 | 443 检查香港 Caddy；30373 检查 Railway Caddy 和 DNS-01 权限 |
| 出站带宽 | 达到 `HK_PEAK_MBPS` 的 80% 持续 5 分钟；低于 70% 持续 10 分钟恢复（200 Mbps 即 160 / 140） | 按[带宽排查](#带宽排查)定位方向和客户 |
| 月流量 | 85% 预警、95% 严重；数据源见下。不限流量套餐不报 | 核对腾讯云剩余量、重置时间及超额费用，先确认再调整套餐 |
| 出站趋势 | 连续两个整点，前 24 个完整小时出站均超过 `HK_QUOTA_GIB`/31。不限流量套餐不报 | 网卡趋势独立于计费，不代表当月必然超额 |
| 根磁盘 | ≥85% 15 分钟；低于 80% 5 分钟恢复 | 查日志与磁盘，保留 Caddy 数据和证书 |
| 主机续费 | 登记日期前 14 天、3 天，过期保持严重 | 在控制台核实实际到期日，续费后更新 `HK_EXPIRY`，不能从流量周期推断已续费 |

## 主机套餐参数

`/etc/hk-monitor/host.env` 是阈值的唯一来源，换套餐或换机时同步修改，下一分钟生效，无需重启。

| 变量 | 含义 | 当前主机（锐驰型） | 未设置时 |
|---|---|---|---|
| `HK_EXPIRY` | 控制台显示的到期日 | `2027-01-23` | 必填，缺失则心跳停更 |
| `HK_PEAK_MBPS` | 套餐峰值带宽 | `200` | 30 |
| `HK_QUOTA_GIB` | 月流量包，`0` 为不限流量 | `0` | 2048 |

自动续费不会更新 `HK_EXPIRY`。每次续费后在控制台核对新日期并改写，否则到期前 14 天起会提醒。

## 带宽排查

1. 看历史：`journalctl -u hk-monitor.service | grep -E '预警|恢复'`，每小时出站量在 `/var/lib/hk-monitor/state.json` 的 `hours`。首个小时包含开机以来的累计值，不能当作速率。
2. 看方向和来源：`ss -Htin state established '( sport = :30373 )'`，隔 15 秒取两次 `bytes_received` / `bytes_sent` 做差。转发会让客户上传同时计入本机出站。
3. 看客户：30373 不带原始 IP，网关 `usage_logs.ip_address` 为 `100.64.*`，按 `user_id` 汇总。请求体大小看 `caddy-long` 访问日志的 `bytes_read`。日志可能含客户 `X-Api-Key`，先脱敏再保存。
4. 看是否已到上限：速率贴近峰值且 `TcpRetransSegs` 占比明显上升，而空闲时接近 0，即为套餐限速，不是线路故障。

## 月流量：腾讯云 Lighthouse，只读可选

当前主机为不限流量套餐，不需要配置本节。仅在换回有流量包的套餐时使用。

不是财务账单 API。使用 [DescribeInstancesTrafficPackages](https://cloud.tencent.com/document/product/1207/48681)（`2020-03-24`，[香港 `ap-hongkong`](https://cloud.tencent.com/document/product/1207/47564)），[字段定义](https://cloud.tencent.com/document/product/1207/47576) 为字节、UTC。指定单一 `InstanceIds`，只接受当前周期的唯一匹配记录，通过 `TrafficUsed / TrafficPackageTotal` 分档，同时报告剩余、超额及北京时间的周期结束时间。不是每月 1 号重置。申请查询权限无需购买账单服务。

- **未配置**：只使用近 31 天网卡出站估算，告警注明非账单。初始计数、重启、私网流量、滚动窗口与实际重置时刻均可能产生偏差。
- **配置后**：约每小时查一次官方套餐；带宽与日趋势继续用网卡。认证失败、配置不全、周期缺失或多条匹配会单报计量故障，附可用的估算档位，不会用估算消除官方流量告警。查询恢复后再按官方数据判断。`sweep:hk_quota` 仅说明曾领取，不证明查询成功。
- **原生备用**：轻量应用服务器控制台 → 服务器详情 → 用量与监控 → 设置流量包告警，进入腾讯云可观测平台。可单独选通知对象，不等于已启用企微投递。

由管理员在 CAM 创建仅编程访问的专用子用户，按[资源级授权列表](https://cloud.tencent.com/document/product/1207/56101)和[策略语法](https://cloud.tencent.com/document/product/1207/56102)替换以下占位符。不要附加其他策略、财务权限或主账号密钥。

```json
{
  "version": "2.0",
  "statement": [{
    "effect": "allow",
    "action": ["lighthouse:DescribeInstancesTrafficPackages"],
    "resource": ["qcs::lighthouse:ap-hongkong:uin/<主账号UIN>:instance/<lhins-实例ID>"]
  }]
}
```

只在 Railway **BirdSub2api 服务**受保护的变量中一次配置 `HK_LIGHTHOUSE_INSTANCE_ID`、`HK_LIGHTHOUSE_SECRET_ID`、`HK_LIGHTHOUSE_SECRET_KEY`。不放在香港机、GitHub、命令行、截图、聊天或代码中。先在 API Explorer 用该身份、该实例核对一条当前记录，再按已批准的生产提交部署；切勿因设置变量顺带上线其他版本。换号迁移时单独核验密封变量，不能假设导出可读。撤销时移除三项并重新部署，确认估算模式后撤销专用凭据。

## 主机安装 / 升级

Debian 上使用 Python 3 标准库。先备份当前 Caddyfile、同名文件和 unit，再从 `deploy/hk-long-entry/monitor` 目录执行：

```sh
id hk-monitor >/dev/null 2>&1 || useradd --system --user-group --shell /usr/sbin/nologin hk-monitor
install -d -m 0755 /opt/hk-monitor
install -d -m 0700 /etc/hk-monitor
install -m 0644 monitor.py /opt/hk-monitor/
install -m 0644 hk-monitor.service hk-monitor.timer /etc/systemd/system/
install -m 0644 pulse.caddy /etc/caddy/
# 首装时按控制台写入 host.env 三项：HK_EXPIRY、HK_PEAK_MBPS、HK_QUOTA_GIB；更新代码时保留现有配置
test -s /etc/hk-monitor/host.env && systemctl daemon-reload && systemctl start hk-monitor.service && systemctl enable --now hk-monitor.timer
cat /run/hk-pulse/pulse
```

只在香港 `hk.birdapi.ai` 站点、与兜底 `handle` 同级添加 `import /etc/caddy/pulse.caddy`，不要动 Railway Caddy。`caddy validate --config /etc/caddy/Caddyfile && systemctl reload caddy`。服务禁外联，`/var/lib/hk-monitor/state.json` 为私有状态，升级时不要删除。

## 网关启用、验收与回滚

- **启用**：网关 `HK_ENTRY_MONITOR_ENABLED=1`，安全告警总开关开启，已有企微机器人可正常投递。未开环境变量时不探测。双副本使用同一套变量。发布后检查两个副本和实际提交号。
- **验收**：仓库根目录执行 `python -I deploy/hk-long-entry/monitor/monitor.py external`。在香港检查 `systemctl is-active caddy haproxy hk-monitor.timer`、`systemctl show hk-monitor.service -p Result -p ExecMainStatus` 和 `journalctl -u hk-monitor.service`。隔两分钟复查下列 SQL，确认领取时间在走、没有持续投递失败。不要在生产停机演练或给群发模拟故障。

```sql
SELECT subject, level, updated_at FROM security_alert_state
WHERE subject LIKE 'hk:%' OR subject IN ('sweep:hk_entry','sweep:hk_quota');
SELECT created_at, severity, sent_at, attempts FROM security_alert_events
WHERE kind='hk_entry' ORDER BY id DESC LIMIT 10;
```

- **回滚**：先关网关开关并重新部署原生产版本，按需暂停外部工作流，再移除心跳 import 并校验、平滑重载 Caddy，最后 `systemctl disable --now hk-monitor.timer`。不改 DNS、30373、HAProxy 后端或数据库。主机单独升级失败则恢复备份重跑 service。
