# Claude：转换路径自动缓存断点 与 thinking 签名整流

本文说明网关对 Claude（Anthropic 平台）请求做的两项自动处理：什么时候生效、怎么确认生效、出问题怎么关。

| 功能 | 解决的问题 | 生效路径 | 开关 |
|---|---|---|---|
| 自动缓存断点 | OpenAI 协议的客户端（如 Codex）用 Claude 时完全不缓存，每次请求按全价输入计费 | `/v1/responses`、`/v1/chat/completions` → Anthropic API Key 账号 | 默认开；环境变量 `SUB2API_CONVERTED_CACHE_BREAKPOINTS_DISABLED=1` 关闭 |
| 签名整流 | 上游返回 `Invalid signature in thinking block` 的 400，客户端直接报错 | `/v1/messages`（含自动透传）、`/v1/responses`、`/v1/chat/completions`、count_tokens | 全局：「系统设置 → 网关服务 → 请求整流器」；单个账号：「编辑账号 → 签名整流」 |

## 一、自动缓存断点

### 背景

Claude 的 prompt cache 是「显式断点」模型：请求里必须在内容块上带 `cache_control`，上游才会缓存并按缓存价计费；不带就整段按全价输入算。

- Claude Code 走 `/v1/messages`，自己会带断点，不受影响。
- OpenAI 协议（Responses / Chat Completions）没有这个概念，网关转换出来的 Anthropic 请求体不带任何断点。OAuth 账号有 Claude Code 伪装链路补断点，API Key 账号（中转上游）此前不补，是否缓存完全取决于上游自己有没有做自动缓存。

缓存用量（`cache_read` / `cache_creation`）始终是上游返回的数字，网关只是照抄用于计费。所以这项功能改的不是统计方式，而是发给上游的请求内容。

以 `claude-fable-5-2` 为例（美元 / 百万 token）：普通输入 8，5 分钟缓存写入 10，缓存读取 0.20。Codex 每轮都会重发全部历史，一段 15 万 token 的对话连续 10 次请求，无断点约 $12，有断点约 $2。

### 行为

转换后的请求体里没有任何 `cache_control` 时，网关注入最多 4 个断点（Anthropic 上限）：

1. `tools` 中最后一个非延迟加载的工具
2. `system` 最后一个非空 text 块（字符串形式的 system 会先升级成 text 块）
3. 最后一条 message 的最后一个可缓存块
4. messages ≥ 4 条时，倒数第二条 user message 的最后一个可缓存块

细节：

- 只对「Anthropic 平台 + API Key 账号 + Claude 模型」生效。OAuth 账号、Bedrock / Vertex 账号、走 Anthropic 兼容端点的 DeepSeek / Kimi / GLM 等模型保持原行为。
- 写入的是不带 `ttl` 的 `{"type":"ephemeral"}`，即默认 5 分钟（每次命中自动续期）。不写 `ttl` 是因为中转上游背后可能是 Bedrock / Vertex，对显式 `ttl` 的支持不一。
- `thinking` / `redacted_thinking` 块和空 text 块不能带断点，遇到会向前找。
- 客户端自己带了任何 `cache_control`（部分 Chat Completions 客户端会透传）时完全不介入。

### 计费上的变化

- 每段对话的第一次请求是缓存写入，比全价输入贵 25%；之后重复的上下文按缓存读取价计费。
- 对话中途停顿超过 5 分钟，下一次请求会重新写入一次。
- 只发一两次就结束的短对话基本不省钱；长对话、工具循环省得最多。
- 客户和上游都按同样的分档计费，利润比例不变。

### 怎么确认生效

按入口和账号看缓存命中：

```sql
SELECT inbound_endpoint, account_id, count(*) AS n,
       sum(input_tokens) AS input_tok,
       sum(cache_read_tokens) AS cache_read,
       sum(cache_creation_tokens) AS cache_write
FROM usage_logs
WHERE created_at > now() - interval '1 hour'
  AND inbound_endpoint IN ('/v1/responses', '/v1/chat/completions')
  AND model LIKE 'claude-%'
GROUP BY 1, 2 ORDER BY n DESC;
```

正常情况下 `cache_read` 应远大于 `input_tok`。如果某个账号上 `cache_read` 和 `cache_write` 都是 0，说明该上游不认 `cache_control`（带了断点也不缓存），应换上游或向上游确认。

### 应急关闭

给网关服务设置环境变量 `SUB2API_CONVERTED_CACHE_BREAKPOINTS_DISABLED=1` 并重启，恢复为不注入断点。

## 二、thinking 签名整流

### 背景

开启 thinking 的 Claude 对话，历史里的 thinking 块带有签名。上游校验不通过时返回：

```
400 messages.N.content.0: Invalid `signature` in `thinking` block
```

常见原因：

- 会话中途换了渠道（failover、粘性会话重新绑定），新渠道不认旧渠道签发的签名。
- 混池型上游在池内切换账号，池内账号之间的签名不互认。这种情况我们这边没有换渠道也会偶发，而且同一段对话重试又能通过。
- 客户自己的中转在多个供应商之间切换。

下游如果套了一层 New API，报错会被打码成 `***.***.content.0: Invalid ...`。

### 行为

收到这类 400 后，网关把请求里的历史 thinking 块降级成普通文本（空的丢弃）、去掉本次请求的 thinking 配置，在**同一个账号**上重试一次。成功则客户端无感知。

| 路径 | 说明 |
|---|---|
| `/v1/messages` 普通转发 | 原有功能 |
| `/v1/messages` 自动透传（账号开了「自动透传」） | 透传分支唯一会改写请求体的重试；不整流时保持纯透传 |
| `/v1/responses`、`/v1/chat/completions` 转换路径 | 同上逻辑 |
| `/v1/messages/count_tokens` | 同样过滤 thinking 后重试一次（不受 4 分钟预算限制） |

- **只重试一次**：重试后仍然 400，把错误返回给客户端。
- **时间预算 4 分钟**：从首次请求发出起 4 分钟内收到 400 才会整流重试（普通重试预算是 10 秒）。混池上游常在池内自己重试 20~50 秒后才返回 400，按 10 秒算整流永远不会触发。
- 客户端已断开时不重试。

### 什么时候整流

按顺序判断，任一步不满足就不整流，把 400 原样返回：

1. **模型**：只对 Claude 模型整流。DeepSeek / Kimi / GLM 等要求原样回传 thinking 的模型不整流。
2. **账号设置**：账号的「签名整流」选了「关闭」，不整流。
3. **开关**：

   | 账号「签名整流」 | API Key 账号（中转上游） | OAuth 等其他账号 |
   |---|---|---|
   | 跟随全局（默认） | 总开关和「API Key 签名整流」都开 | 总开关和「Thinking 签名整流」都开 |
   | 始终开启 | 不看全局开关 | 不看全局开关 |

4. **错误内容**：
   - API Key 账号：命中内置签名错误规则，或命中「自定义匹配关键词」。关键词在全局设置里配置，账号选「始终开启」时也生效。
   - OAuth 等其他账号：只认内置规则。

Antigravity 平台不受账号设置影响，仍只看全局开关。

### 怎么设置

**全局**：「系统设置 → 网关服务 → 请求整流器」。

- 「启用请求整流器」：总开关。
- 「Thinking 签名整流」：OAuth 等账号。
- 「API Key 签名整流」：API Key 账号。新部署默认关闭，需要手动开启。可配置额外的匹配关键词。

**单个账号**：「账号管理 → 编辑账号 → 签名整流」（在「上游认证方式」上方），值保存在 `accounts.extra.signature_rectifier`。

| 选项 | 字段值 | 效果 |
|---|---|---|
| 跟随全局（默认） | 不写字段 | 按全局开关 |
| 关闭 | `disabled` | 这个账号永不整流，签名 400 原样返回 |
| 始终开启 | `enabled` | 全局开关关着也整流 |

- 下拉框只在 **Anthropic 平台的 API Key 账号**上显示。创建账号的弹窗里没有，建好后再编辑。
- 其他类型的账号要单独设置，只能直接改 `accounts.extra`。
- 存量账号都没有这个字段，即「跟随全局」。上线不改变任何现有行为。

常见用法：

| 场景 | 做法 |
|---|---|
| 0 注入真假测试账号，要看到上游真实的签名 400 | 该账号选「关闭」，全局保持开启，其他账号不受影响 |
| 某个上游签名 400 特别多，但不想对所有 API Key 账号打开整流 | 该账号选「始终开启」 |
| 其他 | 保持「跟随全局」 |

> **注意**：选了「关闭」的账号如果和其他上游在同一个分组，会话从别的账号切过来时，签名 400 会直接到客户手里。测试账号最好单独建分组，只给测试用的 Key。

查看哪些账号做了单独设置：

```sql
SELECT id, name, schedulable, extra->>'signature_rectifier' AS mode
FROM accounts
WHERE deleted_at IS NULL AND extra ? 'signature_rectifier'
ORDER BY id;
```

### 代价

- 每次整流多发一次上游请求。
- 历史 thinking 变成文本后缓存前缀改变，这一轮会重写缓存。
- 这一轮回答不带 thinking。
- 整流会让被篡改的签名也通过，「篡改签名」类的渠道真伪测试会失真。测试前把被测账号设为「关闭」，不要动全局开关。

### 怎么看整流有没有发生

整流成功的请求在运维错误日志里是一条 `status_code < 400` 的「Recovered upstream error」记录；客户端可见的失败是 `status_code >= 400`：

```sql
SELECT account_id,
       count(*) FILTER (WHERE status_code < 400)  AS rectified,
       count(*) FILTER (WHERE status_code >= 400) AS client_visible
FROM ops_error_logs
WHERE created_at > now() - interval '24 hours'
  AND error_message ILIKE '%signature%'
GROUP BY 1 ORDER BY 2 DESC;
```

网关日志关键字：`thinking blocks have invalid signature, retrying with filtered blocks`。

某个账号 `client_visible` 很多时，依次检查：

1. 账号的「签名整流」是不是被设成了「关闭」（上面的 SQL）。
2. 账号是「跟随全局」时，对应的全局开关是否开启（API Key 账号看「API Key 签名整流」）。
3. 这个 400 是不是超过 4 分钟才返回。
4. 重试后是否仍然 400。这是上游自身的问题，应联系上游。

## 相关代码

- `backend/internal/service/gateway_converted_cache_breakpoints.go`：自动缓存断点
- `backend/internal/service/gateway_upstream_response.go`：`shouldRectifySignatureError`，所有路径共用的「要不要整流」判断（模型、账号设置、全局开关、错误匹配）
- `backend/internal/service/account.go`：`GetSignatureRectifierMode`（读账号的 `extra.signature_rectifier`）
- `backend/internal/service/gateway_signature_rectify_retry.go`：透传与转换路径的签名整流入口
- `backend/internal/service/gateway_forward.go`：`/v1/messages` 普通转发的签名整流
- `backend/internal/service/gateway_count_tokens.go`：count_tokens 的签名整流
- `backend/internal/service/gateway_request.go`：`FilterThinkingBlocksForRetry`（thinking 降级）
- `frontend/src/components/account/EditAccountModal.vue`：账号的「签名整流」下拉框
