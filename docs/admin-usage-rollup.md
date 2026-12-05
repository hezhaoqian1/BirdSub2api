# 管理端用量分析小时汇总（usage_admin_hourly_rollups）

## 背景

管理台「使用记录」和仪表盘的所有聚合口径（/admin/usage/stats、/admin/dashboard/trend|models|groups|accounts|users-ranking|users-trend|api-keys-trend|user-breakdown）此前每次请求都直接扫 `usage_logs`。

2026-12 时 `usage_logs` 已超过 2900 万行（2026-09 起累计），实测：

| 查询 | 改造前 |
| --- | --- |
| 24h + 单分组统计 | 9.6 s |
| 24h + 单分组模型分布 | 11.5 s |
| 30d + 单分组 | > 45 s（前端 30 s 超时） |
| 24h 全部分组统计 | 1.4 – 3.8 s |
| 明细列表（分页） | 0.6 – 1.2 s（正常，不动） |

也就是说页面「加载中 / 全 0」不是前端 bug，而是聚合 SQL 在 30 s 前端超时后拿不到数据。

## 方案

按小时预聚合成一张表，读时「整点小时走汇总表 + 区间两端不足整点的部分走原表」，与 259 号迁移的 `/v1/usage` 按 key 汇总完全同一套模式，只是维度换成了管理端分析需要的全集。

- 迁移：`backend/migrations/260_usage_admin_hourly_rollups.sql`
- 同步任务：`backend/internal/repository/usage_admin_rollup.go`
- 读取实现：`backend/internal/repository/usage_admin_rollup_readers.go`
- 定时驱动：`backend/internal/service/usage_admin_rollup_service.go`（`ProvideDashboardAggregationService` 里启动）

### 表结构与存储的维度

`usage_admin_hourly_rollups` 主键是「小时 + 全部维度」，度量列是可加的（requests、各类 token、三种费用、duration 的 sum/count）。维度在写入时就已经折算成「与原查询 WHERE 完全等价」的取值：

| 列 | 折算规则（必须与 raw SQL 一致） |
| --- | --- |
| `requested_model` | `COALESCE(NULLIF(TRIM(requested_model),''), model)` |
| `upstream_model` | 同上，用 `upstream_model` |
| mapping 维度 | 不落库，读时 `requested || ' -> ' || upstream` 现算 |
| `inbound_endpoint` / `upstream_endpoint` | `COALESCE(NULLIF(TRIM(x),''), 'unknown')` |
| `request_type` | 0 按 `openai_ws_mode` → 3 / `stream` → 2 / 否则 1 折算（与 `buildRequestTypeFilterCondition` 一致） |
| `billing_mode` | NULL/'' 时按 `image_count > 0` 折成 `image` / `token` |
| `upstream_model_mismatch` | -1 = NULL、0 = false、1 = true |
| `group_id` | `COALESCE(group_id, 0)` |
| `account_cost` | `SUM(COALESCE(account_stats_cost, total_cost) * COALESCE(account_rate_multiplier, 1))` |

生产 24h 只有约 **450 个不同的全维度组合**（3484 个「小时 × 组合」行），所以 90 天大约 32 万行 —— 相对 2900 万行的明细表是两个数量级的差异。

### 水位（watermark）

`usage_admin_rollup_state` 单行：

- `closed_before`：小于它的整点小时都已在汇总表里完整。
- `covered_from`：大于等于它的整点小时完整；为 NULL 表示历史已经回溯到最早一条 `usage_logs`。
- 两个都为 NULL / `covered_from > closed_before` 时读侧直接走原表，不读汇总表。

### 同步任务

`UsageAdminRollupService` 每 5 分钟跑一次（启动后 45s 首跑），Redis 单实例 leader 锁 + `pg_advisory_xact_lock` 双保险，单次 4 分钟预算，每小时一个事务：

1. 首跑：先补最近 `usageAdminRollupSeedHours = 24` 小时，全部成功后才一次性发布 `covered_from/closed_before`（不然会发布一个没建好的窗口）。
2. 每轮重算「最近一个已关闭的小时」，接收迟到写入。
3. 向前补：关机/部署期间错过的小时逐个补齐并推进 `closed_before`。
4. 向后回溯：`covered_from` 每小时往前一格，直到覆盖到 `usage_logs` 最早一行，然后置 `covered_from = NULL`。
5. 删除早于 `MIN(created_at)` 的汇总行（保留期清理之后）。
6. 重算「脏小时」：`usage_logs` 的 DELETE / UPDATE 语句级触发器把受影响的小时写进 `usage_admin_rollup_dirty_hours`，下一轮重算。

触发器是语句级（`REFERENCING OLD TABLE`），10k 行的保留期批量删除只产生一次 upsert；触发器内部异常只 `RAISE WARNING`，绝不阻塞删除。迁移里没有 `DROP TRIGGER`（那会拿 `usage_logs` 的 ACCESS EXCLUSIVE 锁，把网关读写一起卡住），只用 `CREATE TRIGGER`（SHARE ROW EXCLUSIVE）+ `lock_timeout = '10s'`。

> 迁移 061 的 `request_type` 回填只跑了 8 秒就退出，历史行里仍有 `request_type = 0`。所以汇总表必须自己折算 0，不能直接存原值。

### 读侧回退

每个 reader 都返回 `ok=false` 就调用原始未改动的 SQL。以下情况刻意走原表：

- `USAGE_ADMIN_ROLLUP_DISABLED` 打开、水位为空、区间内没有任何完整小时。
- `RequestID` 过滤（明细语义，不属于分析维度）。
- 不指定 model source 的旧版 `model` 过滤（走原始 `model` 列语义）。
- `request_type = unknown`（0 在汇总表里已被折算，不存在）。
- 端点的字面值 `unknown`（原列上 NULL/空也匹配这个折叠值，汇总表存的已是折叠后的字符串，无法区分）。
- path 端点、mapping 模型在「用户下钻」里的过滤。

任何 SQL 执行/扫描错误都会打 `slog.Warn` 并回退，读路径不会因为汇总表而报错。

## 运维

### 看水位与体量

```sql
SELECT covered_from, closed_before, updated_at FROM usage_admin_rollup_state WHERE id = 1;
SELECT count(*) AS rows, count(DISTINCT bucket_start) AS hours,
       min(bucket_start), max(bucket_start) FROM usage_admin_hourly_rollups;
SELECT count(*) FROM usage_admin_rollup_dirty_hours;
```

日志关键字：`usage admin rollup: synced`（带 hours / backfill_hours / dirty_hours / closed_before / behind / backfill_done / elapsed），失败是 `usage admin rollup: sync failed`。

### 紧急关闭

```
USAGE_ADMIN_ROLLUP_DISABLED=1
```

同时关闭同步任务和所有 reader 快路径，立即回到原表口径（慢，但正确）。改完需要重启服务。

### 手动重建某个小时

```sql
BEGIN;
SELECT pg_advisory_xact_lock(6148329677985369173); -- 0x55534144524F4C55
DELETE FROM usage_admin_hourly_rollups WHERE bucket_start = '<小时 boundary, UTC>';
-- 用同步任务的同一段 INSERT ... SELECT，参数为该小时起止
COMMIT;
```
简单做法是直接把该小时插进 `usage_admin_rollup_dirty_hours`，等下一轮（≤5 分钟）自动重算：

```sql
INSERT INTO usage_admin_rollup_dirty_hours (bucket_start)
VALUES ('2026-12-05T03:00:00Z')
ON CONFLICT (bucket_start) DO UPDATE SET marked_at = clock_timestamp();
```

### 从头重建（慎用，历史约 90 天）

```sql
UPDATE usage_admin_rollup_state SET covered_from = NULL, closed_before = NULL WHERE id = 1;
TRUNCATE usage_admin_hourly_rollups;
TRUNCATE usage_admin_rollup_dirty_hours;
```
下一轮会从最近 24h 重新 seed，然后每小时往前回溯（按 24h/轮 估算，90 天约 90 轮，即 ~7.5 小时补齐，期间近期数据正常）。回溯期间 `covered_from` 之前的历史继续走原表，结果始终正确，只是那部分慢。

## 验证

- 单元测试：`backend/internal/repository/usage_admin_rollup_test.go`（区间切分、过滤折算、UNION 构建、占位符移位、折算表达式与 GROUP BY 契约）。
- 集成测试：`backend/internal/repository/usage_admin_rollup_integration_test.go`（`-tags=integration`）——同一批数据分别走汇总与 `USAGE_ADMIN_ROLLUP_DISABLED` 原表，逐字段对比 stats / trend / models×3 / groups / accounts / ranking / users-trend / api-keys-trend / user-breakdown；随后删行验证脏小时重算仍然一致。
- 生产核对：部署后先看 `usage_admin_rollup_state`，再对同一区间用 `nocache=1` 与 `USAGE_ADMIN_ROLLUP_DISABLED` 两种口径对数字。
