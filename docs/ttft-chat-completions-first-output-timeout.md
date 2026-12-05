# 上游首字（TTFT）优化：Chat Completions 首字超时与换号

> 适用版本：PR #107 之后
> 相关开关：`gateway.openai_chat_first_output_timeout_seconds`
> 状态：默认关闭，需显式开启

---

## 1. 问题现象

DeepSeek 渠道（group 42）大量请求首字（TTFT）异常：p50 达 30–48 秒，p90 超过 2 分钟，
而同一时刻在上游中继自己的看板上，同样的请求首字只有 1.4 秒。

一条可对照的真实请求（2026-12-05 04:40，用户 43）：

| 观测点 | 入/出 token | 缓存 | 上游成本 | 首字 | 总耗时 |
|---|---|---|---|---|---|
| 上游中继看板 | 14,115 / 182 | 61.1K | $0.004819 | **1.40s** | 2.00s |
| 我们的网关 | 14,115 / 182 | 61.1K | $0.004819（A 列） | **47.77s** | 51.91s |

token 数、缓存命中数、上游成本完全一致 —— 这是同一个请求，不是两次调用。
上游用 1.4 秒处理完了，我们却记录了 47.77 秒的首字。

按小时统计同一账号（157）与备用账号（161）：

| 时段 (BJ) | 账号 | 请求数 | 首字 p50 | p90 | >30s 占比 |
|---|---|---|---|---|---|
| 12-04 19 | 157 | 7,354 | **47.99s** | 129s | 64.5% |
| 12-04 19 | 161 | 1,584 | 7.48s | 73s | 21.0% |
| 12-04 21 | 157 | 20,857 | 5.03s | 47s | 13.7% |
| 12-04 21 | 161 | 1,670 | 3.24s | 22s | 4.4% |
| 12-05 04 | 157 | 36,582 | 2.48s | 20s | 5.0% |
| 12-05 05 | 157 | 24,229 | 1.98s | 8.6s | 2.3% |

同账号内的波动与请求量强相关；同一时刻另一个上游账号明显更好。

---

## 2. 根因定位

### 2.1 首字计时从哪里开始

`gateway_forward.go` / `openai_gateway_chat_completions_raw.go` 里都在**转发入口**取
`startTime := time.Now()`，即：

```
鉴权 → 读请求体 → 选账号 → 等并发槽位 → [startTime] → 建上游请求 → 发上游 → 等首字节
```

**账号选择、并发排队、客户端上传都不计入首字**。所以 47.77s 不可能是调度或上传造成的，
只能花在"我们发出请求 → 上游返回第一个语义 chunk"这一段。

### 2.2 上游侧的计时起点与我们不同

上游看板记的是**它开始处理请求之后**的耗时。中继的排队阶段（请求已进入其入口，
但还没被调度到模型上）不计入它们的首字。两边差的 46 秒，正是请求停在中继入口排队的时间。

### 2.3 为什么排队会这么长

- 该渠道账号并发配置为 `1000`（等于不设限），实际峰值在途请求 140–340；
- 我们的出口是 3 个固定 IP，全部压到同一台中继；
- 中继承受不住时**既不拒绝也不报错**，只是把连接挂着 —— 于是我们既看不到错误，
  也没有任何触发失败切换的信号，只能干等。

### 2.4 不是哪些原因

| 已排除 | 依据 |
|---|---|
| PR #103 改了首字定义 | 它只改 Claude 路径，且只会让首字**变小**，不可能把 1.4s 变成 47.77s |
| 客户端网络/上传慢 | 我们自己的探针（小 prompt、不同客户端 IP）在同一时段同样 40–168s |
| 网关整体故障 | 同分钟 Claude(111) 2–4s、GPT(100/182/225) 1.5–7s 全部正常 |
| 最近发版回归 | 12-04 09:00 首字台阶式恶化，前一次发版是 12-04 00:38，且 05:00 负载下降后**无发版即恢复** |
| 连接池打满 | 每主机上限 1024，实际峰值 340；`MaxConnsPerHost` 未触顶 |

### 2.5 真正的缺陷

**Chat Completions 路径没有任何首字保护。** OpenAI Responses 路径早就有
`gateway.openai_first_output_timeout_seconds`：上游迟迟不出语义输出就取消并换号。
而 raw CC 直转（DeepSeek / Kimi / GLM 等 OpenAI 兼容上游）走的是另一条代码路径，
只受传输层 `response_header_timeout`（默认 300 秒）约束 —— 中继挂起时上游连响应头都不发，
300 秒内网关完全无感。

结果就是：坏上游持续吃掉请求，客户首字几十秒，我们账单照扣、日志无错误。

---

## 3. 改动

### 3.1 新增配置

```yaml
gateway:
  # 原生 Chat Completions 直转（raw CC 路径）的首次输出超时（秒）
  # 0 = 禁用（默认）；合法区间 30–600
  openai_chat_first_output_timeout_seconds: 60
```

环境变量（viper `AutomaticEnv` + `.`→`_` 替换，无自定义前缀）：

```
OPENAI_CHAT_FIRST_OUTPUT_TIMEOUT_SECONDS=60
```

校验：`0` 或 `30–600`，否则启动失败并报
`gateway.openai_chat_first_output_timeout_seconds must be 0 or between 30-600 seconds`。

### 3.2 两段式期限

```
发起上游请求 ──[阶段一：等响应头]──> 收到 200 响应头 ──[阶段二：等首个语义 chunk]──> 首字
        │                                    │
        └─ 超时 → 取消 + 换号 ───────────────┘
```

| 阶段 | 触发条件 | 处理 |
|---|---|---|
| 等响应头 | 超过期限仍未返回响应头 | 取消上游请求，返回 `first_output_timeout` failover |
| 等首个语义数据行 | 已回 200 但迟迟没有非 usage-only 的 `data:` 行 | 同上 |
| 首个语义 chunk 到达 | — | **立即解除计时器**，后续长生成完全不受影响 |

关键点：

- **仅对流式请求生效。** 非流式请求的响应头要等整段生成结束才返回，
  "等响应头"等价于"等整个响应"，用首字期限拦它会误杀长回答。
- **触发时客户端还没收到任何字节**（`clientOutputStarted == false`），
  所以能透明换号，客户端完全无感。
- 若首字期限在**已写出字节之后**触发（理论上不该发生，因为首个 chunk 到达即解除），
  退化为流读取错误，不会尝试换号。

### 3.3 代码位置

| 文件 | 作用 |
|---|---|
| `internal/config/config.go` | 新配置项、默认值、校验 |
| `internal/service/openai_chat_first_output_timeout.go` | `chatFirstOutputGuard`（计时器 + 取消）、超时错误构造、Ops 事件 |
| `internal/service/openai_gateway_cc_pipeline.go` | `buildCCUpstreamRequest`（从 `sendCCUpstreamRequest` 抽出）、`sendCCUpstreamRequestGuarded` |
| `internal/service/openai_gateway_chat_completions_raw.go` | 接入守卫、首个语义 chunk 处解除、超时分支 |
| `internal/service/openai_chat_first_output_timeout_test.go` | 5 个用例 |

抽取 `buildCCUpstreamRequest` 后，`sendCCUpstreamRequest` 保持逐字节相同的出站行为，
Responses→Chat 回退、Messages→Chat 回退两条路径**行为不变**。

### 3.4 可观测性

超时会在 `ops_error_logs` 记录一条 `kind=first_output_timeout` 的上游事件，
`detail` 带 `phase`（`response_header` / `first_data_line`）、`elapsed_ms`、`timeout_ms`，
account_id / account_name / upstream_model 齐全，可直接按账号聚合看哪个上游在拖。

---

## 4. 上线与验证

### 4.1 上线步骤

1. 合并 PR #107，部署（Railway 手动部署或审批部署）；
2. 加环境变量 `OPENAI_CHAT_FIRST_OUTPUT_TIMEOUT_SECONDS=60`（建议先用 60，观察后再调）；
3. 重启实例，确认启动日志无配置校验错误；
4. **不加变量时行为与改动前完全一致**，可安全先合并再开。

### 4.2 验证 SQL

```sql
-- 首字超时是否真的在触发
select to_char(date_trunc('hour', created_at), 'MM-DD HH24') hr,
       account_id, count(*) n,
       left(min(detail), 80) sample
from ops_error_logs
where kind = 'first_output_timeout'
  and created_at > now() - interval '6 hours'
group by 1, 2 order by 1 desc;

-- DeepSeek 首字分位是否下降
select to_char(date_trunc('hour', u.created_at), 'MM-DD HH24') hr,
       u.account_id, count(*) n,
       round(percentile_cont(0.5) within group (order by coalesce(u.first_token_ms, u.duration_ms))::numeric/1000, 2) p50,
       round(percentile_cont(0.9) within group (order by coalesce(u.first_token_ms, u.duration_ms))::numeric/1000, 2) p90,
       round(100.0 * avg(case when coalesce(u.first_token_ms, u.duration_ms) > 30000 then 1 else 0 end), 1) pct_gt30s
from usage_logs u
where u.created_at > now() - interval '12 hours'
  and (u.model ilike '%deepseek%' or u.upstream_model ilike '%deepseek%')
group by 1, 2 having count(*) > 20
order by 1, 2;
```

### 4.3 判断标准

| 指标 | 期望 |
|---|---|
| DS 首字 p50 | 从 30–48s 回到 2–3s |
| >30s 占比 | 从 50–65% 降到 <5% |
| `first_output_timeout` 事件数 | 只在坏窗口出现，正常时应接近 0 |
| 客户可见错误率 | **不应上升**（超时发生在写字节之前，客户端无感） |
| 长回答（>60s 生成） | 不受影响 |

### 4.4 参数选择

- **60s**：推荐起始值。正常 DS 首字 2–3s，p99 约 20s；60s 既不会误杀，
  又能把"排队几十秒"的请求摘走。
- **30s**：激进，适合已知上游基线很快的渠道；首字本就 20s+ 的渠道会误杀。
- **120s**：保守，只能拦住最严重的卡死，客户仍会等两分钟。

---

## 5. 这不是全部

首字超时是**止损**，不是**治本**：

1. **换号只在还有可用账号时有效。** group 42 的备份 161 优先级 3，实际只分到
   1.5k/h（157 是 36k/h），坏窗口里 161 自己也会慢（p50 7.5s）。
   真正要解决，得给 157 配一个**不同来源**的备份，并让两者同优先级分摊负载
   —— 12-03 的观测已经证明：157 和 161 同时慢时，那是 DeepSeek 源站排队，
   换号也救不了。
2. **账号并发上限形同虚设。** 所有上游账号都是 `concurrency = 1000`。
   中继实际能吃多少并发是未知数，建议对 157 做压测后设一个真实上限，
   而不是让 340 个在途请求全压上去。
3. **监控探针应当走流式。** 现有 34 号探针是非流式 + 30s 超时，对首字不敏感；
   改成 `stream: true` 并测首 chunk 才能真实反映客户体验。

---

## 6. 附：相关历史

| 日期 | 事件 |
|---|---|
| 11-26 | 161 慢 → 切 157 → 157 崩；结论：同优先级分摊优于整体切换 |
| 12-01 | 157 余额不足 → 403 → 全部压到 161 → 20–25% 首字 >30s |
| 12-03 | 157 池模式绕过自动暂停 → 每请求 4 次尝试；DS 源站排队导致两个上游同时慢 |
| 12-04 19 | 157 首字 p50 48s、64.5% >30s；确认无首字保护是结构性缺陷 |
| 12-05 | PR #107：Chat Completions 首字超时 + 换号 |
