package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Wei-Shaw/sub2api/internal/pkg/claude"
	"github.com/Wei-Shaw/sub2api/internal/pkg/openai_compat"
)

// 用渠道自己的 Key 直接发一句「hi」，看它现在能不能用、首字多久。只用在两处：推荐一个最近没有
// 流量的备用渠道之前，和判断没有流量的坏渠道好了没有。
//
// 不走后台「测试连接」：那个接口遇到 401 / 403 会把账号标记为错误。这里只读结果，不改账号状态。

const (
	incidentProbeTimeout   = 20 * time.Second
	incidentProbeBodyLimit = 256 << 10
)

type incidentProber struct {
	*channelFidelityProber
}

func newIncidentProber(p *channelFidelityProber) *incidentProber {
	if p == nil {
		return nil
	}
	return &incidentProber{p}
}

// channels 所有渠道（包括暂停、停用的）的当前配置。
func (p *incidentProber) channels(ctx context.Context) (map[int64]*incidentChannel, error) {
	accounts, err := p.accounts.ListAllWithFilters(ctx, "", "", "", "", 0, "")
	if err != nil {
		return nil, err
	}
	out := make(map[int64]*incidentChannel, len(accounts))
	for i := range accounts {
		a := &accounts[i]
		vendor := incidentVendor(a.GetCredential("base_url"))
		if vendor == "" {
			vendor = a.Platform + "-" + a.Type
		}
		out[a.ID] = &incidentChannel{
			ID: a.ID, Name: a.Name, Platform: a.Platform, Vendor: vendor, Priority: a.Priority, Groups: a.GroupIDs,
			Enabled: a.IsActive() && a.Schedulable, Available: a.IsSchedulable(),
			Models: len(a.GetModelMapping()), Supports: a.IsModelSupported,
		}
	}
	return out, nil
}

// run 并行执行一批测试请求。
func (p *incidentProber) run(ctx context.Context, list []incidentProbe) map[incidentProbe]incidentProbeResult {
	out := make(map[incidentProbe]incidentProbeResult, len(list))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, item := range list {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := p.probeOne(ctx, item)
			mu.Lock()
			out[item] = res
			mu.Unlock()
		}()
	}
	wg.Wait()
	return out
}

func (p *incidentProber) probeOne(ctx context.Context, item incidentProbe) incidentProbeResult {
	account, err := p.accounts.GetByID(ctx, item.AccountID)
	if err != nil || account == nil {
		return incidentProbeResult{}
	}
	ctx, cancel := context.WithTimeout(ctx, incidentProbeTimeout)
	defer cancel()
	ctx = WithHTTPUpstreamRedirectsDisabled(ctx)
	req, ok := p.buildRequest(ctx, account, item.Model)
	if !ok {
		return incidentProbeResult{}
	}
	fail := func(msg string) incidentProbeResult { return incidentProbeResult{Supported: true, Error: msg} }
	proxyURL := ""
	if account.ProxyID != nil && p.proxies != nil {
		proxy, err := p.proxies.GetByID(ctx, *account.ProxyID)
		if err != nil || proxy == nil {
			return incidentProbeResult{}
		}
		proxyURL = proxy.URL()
	}
	started := time.Now()
	resp, err := p.http.Do(req, proxyURL, account.ID, 1)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fail(fmt.Sprintf("%d 秒没有回应", int(incidentProbeTimeout/time.Second)))
		}
		return fail("连不上")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
		msg := fmt.Sprintf("HTTP %d", resp.StatusCode)
		if cause := classifyUpstreamFailure(resp.StatusCode, string(raw)); cause != incidentCauseNone {
			msg += "，" + cause.label()
		}
		return fail(msg)
	}
	switch text, errText := readFirstToken(io.LimitReader(resp.Body, incidentProbeBodyLimit)); {
	case text:
		return incidentProbeResult{Supported: true, OK: true, Seconds: time.Since(started).Seconds()}
	case errText != "":
		return fail("返回 200 但报错：" + sanitizeSecurityText(errText, 60))
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return fail(fmt.Sprintf("%d 秒没有出字", int(incidentProbeTimeout/time.Second)))
	default:
		return fail("返回 200 但内容是空的")
	}
}

// buildRequest 按渠道类型构造请求；图片、视频模型和 OAuth 账号不自动测。
func (p *incidentProber) buildRequest(ctx context.Context, a *Account, model string) (*http.Request, bool) {
	if a.Type != AccountTypeAPIKey || model == "" {
		return nil, false
	}
	upstream := strings.TrimSpace(a.GetMappedModel(model))
	if upstream == "" {
		upstream = model
	}
	if isOpenAIImageModel(upstream) || isImageGenerationModel(upstream) {
		return nil, false
	}
	switch {
	case a.Platform == PlatformAnthropic:
		return p.buildAnthropic(ctx, a, upstream)
	case a.Platform == PlatformGemini:
		return p.buildGemini(ctx, a, upstream)
	case a.Platform == PlatformOpenAI || a.IsCNProvider():
		return p.buildOpenAI(ctx, a, upstream)
	default:
		return nil, false
	}
}

func (p *incidentProber) post(ctx context.Context, a *Account, target string, payload []byte) (*http.Request, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(payload))
	if err != nil {
		return nil, false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "text/event-stream")
	if ua := strings.TrimSpace(a.GetOpenAIUserAgent()); ua != "" {
		req.Header.Set("User-Agent", ua)
	}
	return req, true
}

func (p *incidentProber) buildOpenAI(ctx context.Context, a *Account, model string) (*http.Request, bool) {
	key := strings.TrimSpace(a.GetOpenAIProtocolAPIKey())
	base, err := cnValidateProbeURL(p.cfg, a.GetOpenAIBaseURL())
	if key == "" || err != nil {
		return nil, false
	}
	responses := a.Platform == PlatformOpenAI && openai_compat.ShouldUseResponsesAPI(a.Extra)
	target, body := buildOpenAIChatCompletionsURL(base), createOpenAIChatCompletionsTestPayload(model, "")
	if responses {
		target, body = buildOpenAIResponsesURLForPlatform(a.Platform, base), createOpenAITestPayload(model, false)
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, false
	}
	req, ok := p.post(ctx, a, target, payload)
	if !ok {
		return nil, false
	}
	if responses {
		applyOpenAICodexProbeHeaders(req.Header)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	a.ApplyHeaderOverrides(ctx, req.Header)
	return req, true
}

func (p *incidentProber) buildAnthropic(ctx context.Context, a *Account, model string) (*http.Request, bool) {
	key := strings.TrimSpace(a.GetCredential("api_key"))
	raw := a.GetBaseURL()
	if raw == "" {
		raw = "https://api.anthropic.com"
	}
	base, err := cnValidateProbeURL(p.cfg, raw)
	if key == "" || err != nil || a.IsBedrock() {
		return nil, false
	}
	body, err := createClaudeAccountTestPayload(a, model)
	if err != nil {
		return nil, false
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, false
	}
	req, ok := p.post(ctx, a, buildAnthropicMessagesURL(base), payload)
	if !ok {
		return nil, false
	}
	req.Header.Set("anthropic-version", "2023-06-01")
	if !shouldUseStandardAnthropicAPIKeyProbe(a) {
		// 不少中转只放行 Claude Code 客户端，和后台测试用同一套头。
		for name, value := range claude.DefaultHeaders() {
			req.Header.Set(name, value)
		}
		req.Header.Set("anthropic-beta", claude.APIKeyBetaHeader)
	}
	setAnthropicAPIKeyAuthHeader(req.Header, a, key, a.GetBaseURL())
	a.ApplyHeaderOverrides(ctx, req.Header)
	return req, true
}

func (p *incidentProber) buildGemini(ctx context.Context, a *Account, model string) (*http.Request, bool) {
	key := strings.TrimSpace(a.GetCredential("api_key"))
	base, err := cnValidateProbeURL(p.cfg, a.GetGeminiBaseURL("https://generativelanguage.googleapis.com"))
	if key == "" || err != nil {
		return nil, false
	}
	target, err := buildGeminiAIStudioModelActionURL(base, model, "streamGenerateContent", true)
	if err != nil {
		return nil, false
	}
	req, ok := p.post(ctx, a, target, createGeminiTestPayload(model, "hi"))
	if !ok {
		return nil, false
	}
	req.Header.Set("x-goog-api-key", key)
	a.ApplyHeaderOverrides(ctx, req.Header)
	return req, true
}

// readFirstToken 读到第一段真正的文字（或思考）为止。有的上游排队时先发占位帧，那些不算出字。
func readFirstToken(r io.Reader) (text bool, errText string) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64<<10), incidentProbeBodyLimit)
	for scanner.Scan() {
		data, ok := strings.CutPrefix(strings.TrimSpace(scanner.Text()), "data:")
		if !ok {
			continue
		}
		event := gjson.Parse(strings.TrimSpace(data))
		if !event.IsObject() {
			continue
		}
		kind := event.Get("type").String()
		if msg := event.Get("error.message").String(); msg != "" || kind == "error" || kind == "response.failed" {
			if msg == "" {
				msg = event.Get("response.error.message").String()
			}
			if msg == "" {
				msg = "上游没给原因"
			}
			return false, msg
		}
		for _, path := range []string{
			"choices.0.delta.content", "choices.0.delta.reasoning_content", "choices.0.delta.reasoning", // Chat Completions
			"delta.text", "delta.thinking", // Anthropic
			"candidates.0.content.parts.#.text|0", // Gemini
		} {
			if event.Get(path).String() != "" {
				return true, ""
			}
		}
		if strings.HasPrefix(kind, "response.") && strings.HasSuffix(kind, "text.delta") && event.Get("delta").String() != "" { // Responses
			return true, ""
		}
	}
	return false, ""
}
