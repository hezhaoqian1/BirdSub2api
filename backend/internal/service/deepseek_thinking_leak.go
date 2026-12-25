package service

import (
	"context"
	"database/sql"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/ctxkey"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// DeepSeek 关思考被动检测：客户要求关闭思考的真实请求里，上游有没有照样思考。
// 主动体检每 15 分钟只发一道题，只在部分线路、部分写法上出现的问题很容易漏掉。
//
// 「要求关思考」按最终发给上游的请求体判断（包含账号开关改写之后的写法）；
// 「照样思考」指回复里有非空的 reasoning_content / reasoning，或 reasoning_tokens > 0。
//
// 性能：只对 DeepSeek 账号上要求关思考的 Chat Completions 请求生效；分块先用
// strings.Contains 过滤再做定点 gjson 读取；计数攒在内存里按
// (账号, 模型, 用户, 5 分钟桶) 合并，后台每分钟写库，请求路径上不碰数据库。

const (
	thinkingOffBucket     = 5 * time.Minute
	thinkingOffFlushEvery = time.Minute
	thinkingOffMaxKeys    = 5000
	thinkingOffRetention  = 7 * 24 * time.Hour
	thinkingOffCtxKey     = "deepseek_thinking_off_observer"
)

// deepSeekChatAsksThinkingOff 报告发给上游的 Chat Completions 请求是否要求关闭思考。
// thinking.type 是总开关，带了它就以它为准；没带时 reasoning_effort=none 等价于关闭。
func deepSeekChatAsksThinkingOff(body []byte) bool {
	res := gjson.GetManyBytes(body, "thinking.type", "reasoning_effort")
	if mode := strings.TrimSpace(res[0].String()); mode != "" {
		return strings.EqualFold(mode, "disabled")
	}
	return strings.EqualFold(strings.TrimSpace(res[1].String()), "none")
}

// ---- 单个请求的观察器 ----

// thinkingOffObserver 观察一次回复（非流式一个 body，流式多个分块）。nil 安全。
type thinkingOffObserver struct {
	sawOutput bool
	leaked    bool
}

// observe 读一个响应体或流式分块（Chat Completions JSON，未经网关改写）。
func (o *thinkingOffObserver) observe(raw string) {
	if o == nil || o.leaked || raw == "" {
		return
	}
	if strings.Contains(raw, `"reasoning`) {
		if gjson.Get(raw, "usage.completion_tokens_details.reasoning_tokens").Int() > 0 {
			o.leaked = true
			return
		}
		for _, path := range [...]string{"choices.0.delta", "choices.0.message"} {
			part := gjson.Get(raw, path)
			if !part.IsObject() {
				continue
			}
			for _, field := range [...]string{"reasoning_content", "reasoning"} {
				if v := part.Get(field); v.Type == gjson.String && strings.TrimSpace(v.String()) != "" {
					o.leaked = true
					return
				}
			}
		}
	}
	if o.sawOutput {
		return
	}
	for _, path := range [...]string{"choices.0.delta", "choices.0.message"} {
		part := gjson.Get(raw, path)
		if part.Get("content").String() != "" || part.Get("tool_calls.0").Exists() {
			o.sawOutput = true
			return
		}
	}
}

// beginThinkingOffObservation 给「DeepSeek 账号 + 要求关思考」的请求挂观察器；其余情况返回 nil
// （后续调用全部空操作），并清掉同一请求换号前留下的观察器。
func beginThinkingOffObservation(c *gin.Context, account *Account, upstreamBody []byte) *thinkingOffObserver {
	if c == nil {
		return nil
	}
	var obs *thinkingOffObserver
	if account != nil && account.Platform == PlatformDeepseek && thinkingOffStats.Load() != nil &&
		deepSeekChatAsksThinkingOff(upstreamBody) {
		obs = &thinkingOffObserver{}
	}
	if obs == nil {
		if _, exists := c.Get(thinkingOffCtxKey); !exists {
			return nil
		}
	}
	c.Set(thinkingOffCtxKey, obs)
	return obs
}

func thinkingOffObserverFromContext(c *gin.Context) *thinkingOffObserver {
	if c == nil {
		return nil
	}
	v, ok := c.Get(thinkingOffCtxKey)
	if !ok {
		return nil
	}
	obs, ok := v.(*thinkingOffObserver)
	if !ok {
		return nil
	}
	return obs
}

// finishThinkingOffObservation 把这次回复计入统计。既没有正文也没有思考内容的回复
// （上游报错、客户端一开始就断开）无法判断，不计。
func finishThinkingOffObservation(ctx context.Context, obs *thinkingOffObserver, accountID int64, model string) {
	if obs == nil || (!obs.leaked && !obs.sawOutput) {
		return
	}
	rec := thinkingOffStats.Load()
	if rec == nil {
		return
	}
	userID, _ := ctx.Value(ctxkey.UserID).(int64)
	rec.record(accountID, model, userID, obs.leaked)
}

// ---- 记录器 ----

type thinkingOffKey struct {
	accountID int64
	model     string
	userID    int64
	bucket    int64
}

type thinkingOffCounts struct {
	Responses int64
	Leaked    int64
}

type thinkingOffRecorder struct {
	db      *sql.DB
	now     func() time.Time
	mu      sync.Mutex
	pending map[thinkingOffKey]*thinkingOffCounts
	dropped atomic.Int64
}

var thinkingOffStats atomic.Pointer[thinkingOffRecorder]

func newThinkingOffRecorder(db *sql.DB) *thinkingOffRecorder {
	if db == nil {
		return nil
	}
	return &thinkingOffRecorder{db: db, now: time.Now, pending: map[thinkingOffKey]*thinkingOffCounts{}}
}

func (r *thinkingOffRecorder) record(accountID int64, model string, userID int64, leaked bool) {
	key := thinkingOffKey{
		accountID: accountID,
		model:     truncateRunes(strings.TrimSpace(model), 100),
		userID:    userID,
		bucket:    r.now().Truncate(thinkingOffBucket).Unix(),
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	cur, ok := r.pending[key]
	if !ok {
		if len(r.pending) >= thinkingOffMaxKeys {
			r.dropped.Add(1)
			return
		}
		cur = &thinkingOffCounts{}
		r.pending[key] = cur
	}
	cur.Responses++
	if leaked {
		cur.Leaked++
	}
}

// flush 把内存里的计数累加进数据库（失败的这批丢弃：只是监控数据）。
func (r *thinkingOffRecorder) flush(ctx context.Context) {
	r.mu.Lock()
	batch := r.pending
	r.pending = map[thinkingOffKey]*thinkingOffCounts{}
	r.mu.Unlock()
	if n := r.dropped.Swap(0); n > 0 {
		slog.Warn("[ThinkingOff] dropped observations, too many distinct keys", "count", n)
	}
	for key, c := range batch {
		if _, err := r.db.ExecContext(ctx, `INSERT INTO deepseek_thinking_off_stats(account_id, model, user_id, bucket_start, responses, leaked)
 VALUES ($1, $2, $3, to_timestamp($4), $5, $6)
 ON CONFLICT (account_id, model, user_id, bucket_start) DO UPDATE SET
 responses = deepseek_thinking_off_stats.responses + EXCLUDED.responses,
 leaked = deepseek_thinking_off_stats.leaked + EXCLUDED.leaked`,
			key.accountID, key.model, key.userID, key.bucket, c.Responses, c.Leaked); err != nil {
			slog.Warn("[ThinkingOff] flush failed", "account_id", key.accountID, "error", err)
		}
	}
}

// run 每分钟写一次库；停止时最后再写一次。
func (r *thinkingOffRecorder) run(stop <-chan struct{}) {
	ticker := time.NewTicker(thinkingOffFlushEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			r.flush(ctx)
			cancel()
		case <-stop:
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			r.flush(ctx)
			cancel()
			return
		}
	}
}
