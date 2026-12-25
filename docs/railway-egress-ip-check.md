# 部署后检查出口 IP（所有模型一起变慢时先看这里）

**一句话：每次部署后，Railway 会重新给每台网关分配一个固定出口 IP。如果分到线路差的 IP，所有模型都会一起变慢。用下面的命令查一下，分到坏的就把同一个版本再部署一次。**

适用于在 Railway 上开了固定出口 IP（Static Outbound IPs）、有多台副本的网关。

## 当前已知情况（2026-12-24）

| 出口 IP | TCP 重传率 | 结论 |
|---|---|---|
| 208.77.246.240 | 0.02%–0.04% | 正常 |
| 208.77.246.241 | 0.10%（只测了 1 次） | 正常 |
| 208.77.246.242 | 3.2%–4.1%（测了 5 次） | **丢包，避开** |

Railway 修好或更换 `.242` 之后，请更新这张表。

## 网关会自己测

每台网关每分钟测一次自己出口的丢包。丢包 ≥1% 持续 5 分钟，企业微信会推「我们自己的服务器出口丢包，别调优先级」，写明是哪个 IP。收到后直接看[怎么处理](#怎么处理)。

想马上看结果，查数据库，不用进容器：

```sql
SELECT instance_id, egress_ip, loss_percent, segments, updated_at
FROM gateway_egress_health
WHERE updated_at > NOW() - INTERVAL '5 minutes';
```

- 每台副本一行。少一行，说明那台流量太少（一分钟不到 2000 个包）或刚启动，过几分钟再查。
- **部署后仍要主动查一次**：丢包不到 1% 时不会推送，但也比正常线路差。

## 什么时候查

- **每次部署之后**，包括只是重新部署同一个版本。
- 不相关的几家上游**同时**变慢，或同时出现 `connection timed out`、`http2: client connection lost`。

只有一家上游变慢，多半是那家上游的问题，不是出口。

## 怎么手动查

数据库里没有结果，或想核对时用这个办法。

1. 找到当前部署的每一台副本。Railway 控制台里能看到；也可以用 GraphQL 查 `deployment(id){ instances { id status } }`。
2. 逐台进入容器：

   ```sh
   railway ssh -p <项目ID> -s <服务名> -e production -d <副本ID>
   ```

3. 粘贴下面这段，约 35 秒出结果。镜像里没有 curl，所以用 wget：

   ```sh
   snap() { grep '^Tcp:' /proc/net/snmp | tail -1 | awk '{print $12" "$13}'; }
   ip=$(wget -q -T 8 -O - https://www.cloudflare.com/cdn-cgi/trace | grep '^ip=')
   a=$(snap); sleep 30; b=$(snap)
   echo "$a $b" | awk -v ip="$ip" '{n=$3-$1; if (n<1) {print "no traffic"; exit} printf "%s retrans=%.2f%% segs=%d\n", ip, ($4-$2)*100/n, n}'
   ```

4. 看结果：
   - `retrans` 低于 0.5%：正常。
   - 高于 1%：这个出口有问题。
   - `segs` 只有几百：流量太少，结果不准，过一会儿再测。

**每台都要查。** 副本各走各的出口，常见的情况是一台好、一台坏，表现为一部分请求慢、一部分正常。

## 怎么处理

1. 把**同一个 commit** 再部署一次，出口会重新分配。有现成镜像，约 35 秒。
2. 再查一遍出口 IP。还有副本在坏的 IP 上，就重复第 1 步。
3. 都正常后，看几分钟真实流量的首字时间，确认恢复。
4. 把坏的 IP、重传率和开始时间发给 Railway 客服。

注意：

- 每次重新部署可能打断少量正在进行的长请求。12-24 那次，每次最多十来个。
- 重新部署只是绕开坏的出口，并没有修好它，下次部署还可能分到。
- 不要为了绕开它直接关掉固定出口 IP。如果有上游按这 3 个 IP 做了白名单，关掉后会被拒绝。

发给 Railway 的模板：

> Our service in asia-southeast1 (Singapore) uses static outbound IPs. Traffic leaving via `<bad IP>` has `<x>`% TCP retransmission, while the other assigned IPs are under 0.1%. Reproduced across several deployments since `<time>` UTC. Please check or replace `<bad IP>`.

## 容易误判的地方

- **先别怪上游。** 首字变慢时，先把几家不相关的上游放在一起比。12-24 一开始看起来像某个渠道坏了，其实 GPT、Claude 也在同一时间变慢。
- **CPU、内存、出口流量都正常，也可能是出口问题。** 丢包不会体现在这些图上，要看重传率。
- **Railway 状态页显示正常不代表没问题。** 它只公布大范围故障。
- **变慢紧跟在一次部署之后，不一定是新代码的问题。** 部署也会换出口，两样都要查。

## 2026-12-24 事故记录（北京时间）

- 11:03 部署新版本。
- 11:08 起，各家模型的首字时间变成平时的 2–10 倍，少量请求返回空内容。
- 11:35 进容器测得重传率约 4%，CPU、内存、流量都正常。
- 11:39–11:47 重新部署同一版本 4 次。对比各副本的出口 IP 后，确认丢包都出在 `.242`。
- 11:47 两台分别分到 `.241` 和 `.240`，几分钟内首字时间基本恢复。
