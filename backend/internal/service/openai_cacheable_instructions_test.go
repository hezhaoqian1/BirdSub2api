package service

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

var longInstructions = strings.Repeat("Keep this rule stable. ", 120)

func cacheableInstructionsAccount(value any, extra map[string]any) *Account {
	account := &Account{
		ID: 601, Name: "relay", Platform: PlatformOpenAI, Type: AccountTypeAPIKey, Concurrency: 1,
		Credentials: map[string]any{"api_key": "sk-test", "base_url": "https://relay.example"},
		Extra:       map[string]any{"openai_responses_supported": true},
		Status:      StatusActive, Schedulable: true, RateMultiplier: f64p(1),
	}
	if value != nil {
		account.Extra[openAICacheableInstructionsExtraKey] = value
	}
	for k, v := range extra {
		account.Extra[k] = v
	}
	return account
}

func TestApplyOpenAICacheableInstructions(t *testing.T) {
	on := cacheableInstructionsAccount(true, nil)
	long := `"` + longInstructions + `"`

	for name, tc := range map[string]struct{ body, want string }{
		"string input": {
			`{"model":"gpt-6.3-astra","prompt_cache_key":"mine","instructions":` + long + `,"input":"What is 2+3?","store":false}`,
			`{"model":"gpt-6.3-astra","prompt_cache_key":"mine","input":[{"role":"developer","content":` + long + `},{"role":"user","content":"What is 2+3?"}],"store":false}`,
		},
		"list input keeps order and items": {
			`{"model":"gpt-6.2-sol","prompt_cache_key":"mine","input":[{"role":"user","content":"a"},{"type":"reasoning","encrypted_content":"x"}],"instructions":` + long + `}`,
			`{"model":"gpt-6.2-sol","prompt_cache_key":"mine","input":[{"role":"developer","content":` + long + `},{"role":"user","content":"a"},{"type":"reasoning","encrypted_content":"x"}]}`,
		},
		"null conversation and empty previous response": {
			`{"model":"gpt-6.2-astra","prompt_cache_key":"mine","previous_response_id":"","conversation":null,"instructions":` + long + `,"input":"hi"}`,
			`{"model":"gpt-6.2-astra","prompt_cache_key":"mine","previous_response_id":"","conversation":null,"input":[{"role":"developer","content":` + long + `},{"role":"user","content":"hi"}]}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			require.JSONEq(t, tc.want, string(applyOpenAICacheableInstructions(nil, on, []byte(tc.body))))
		})
	}

	escaped := `"` + strings.Repeat(`规则\n\"引号\"\t`, 200) + `"`
	moved := applyOpenAICacheableInstructions(nil, on, []byte(`{"model":"gpt-6.3-astra","instructions":`+escaped+`,"input":"hi"}`))
	require.Equal(t, escaped, gjson.GetBytes(moved, "input.0.content").Raw, "text must reach the upstream byte for byte")

	for name, body := range map[string]string{
		"older model caches instructions already": `{"model":"gpt-6.1-sol","instructions":` + long + `,"input":"hi"}`,
		"short instructions":                      `{"model":"gpt-6.3-astra","instructions":"Be brief.","input":"hi"}`,
		"no instructions":                         `{"model":"gpt-6.3-astra","input":"hi"}`,
		"instructions as a list":                  `{"model":"gpt-6.3-astra","instructions":[{"role":"developer","content":` + long + `}],"input":"hi"}`,
		"continues a stored response":             `{"model":"gpt-6.3-astra","previous_response_id":"resp_1","instructions":` + long + `,"input":"hi"}`,
		"continues a conversation":                `{"model":"gpt-6.3-astra","conversation":{"id":"conv_1"},"instructions":` + long + `,"input":"hi"}`,
		"empty input":                             `{"model":"gpt-6.3-astra","instructions":` + long + `,"input":[]}`,
		"missing input":                           `{"model":"gpt-6.3-astra","instructions":` + long + `}`,
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, body, string(applyOpenAICacheableInstructions(nil, on, []byte(body))))
		})
	}
}

func TestApplyOpenAICacheableInstructionsRequiresAccountSwitch(t *testing.T) {
	body := `{"model":"gpt-6.3-astra","instructions":"` + longInstructions + `","input":"hi"}`
	oauth := cacheableInstructionsAccount(true, nil)
	oauth.Type = AccountTypeOAuth
	otherPlatform := cacheableInstructionsAccount(true, nil)
	otherPlatform.Platform = PlatformDeepseek
	for name, account := range map[string]*Account{
		"nil account":    nil,
		"missing":        cacheableInstructionsAccount(nil, nil),
		"false":          cacheableInstructionsAccount(false, nil),
		"string ignored": cacheableInstructionsAccount("true", nil),
		"oauth":          oauth,
		"other platform": otherPlatform,
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, body, string(applyOpenAICacheableInstructions(nil, account, []byte(body))))
		})
	}

	mapped := cacheableInstructionsAccount(true, nil)
	mapped.Credentials["model_mapping"] = map[string]any{"my-alias": "gpt-6.3-astra"}
	moved := applyOpenAICacheableInstructions(nil, mapped, []byte(`{"model":"my-alias","instructions":"`+longInstructions+`","input":"hi"}`))
	require.Equal(t, "developer", gjson.GetBytes(moved, "input.0.role").String(), "the upstream model decides")
}

func TestApplyOpenAICacheableInstructionsFillsPromptCacheKey(t *testing.T) {
	on := cacheableInstructionsAccount(true, nil)
	key := func(apiKeyID int64, model, instructions, question string) string {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Set("api_key", &APIKey{ID: apiKeyID})
		body := `{"model":"` + model + `","prompt_cache_key":" ","instructions":"` + instructions + `","input":"` + question + `"}`
		return gjson.GetBytes(applyOpenAICacheableInstructions(c, on, []byte(body)), "prompt_cache_key").String()
	}
	base := key(1, "gpt-6.3-astra", longInstructions, "2+3")
	require.Len(t, base, 36)
	require.Equal(t, base, key(1, "gpt-6.3-astra", longInstructions, "7-4"), "a new question keeps the key")
	require.NotEqual(t, base, key(2, "gpt-6.3-astra", longInstructions, "2+3"), "customers do not share a key")
	require.NotEqual(t, base, key(1, "gpt-6.2-astra", longInstructions, "2+3"))
	require.NotEqual(t, base, key(1, "gpt-6.3-astra", longInstructions+"x", "2+3"))
}

func TestOpenAIGatewayService_CacheableInstructions_OmittedEchoIsRestored(t *testing.T) {
	body := func(stream string) string {
		return `{"model":"gpt-6.3-astra","stream":` + stream + `,"instructions":"` + longInstructions + `","input":"Hi"}`
	}
	upstream := func() *httpUpstreamRecorder {
		return &httpUpstreamRecorder{resp: &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
			Body: io.NopCloser(strings.NewReader(strings.Join([]string{
				`data: {"type":"response.output_text.delta","delta":"OK"}`,
				"",
				`data: {"type":"response.completed","response":{"id":"r","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"OK"}]}],"usage":{"input_tokens":11,"output_tokens":5,"total_tokens":16}}}`,
				"", "data: [DONE]", "",
			}, "\n"))),
		}}
	}
	for name, extra := range map[string]map[string]any{"native": nil, "passthrough": {"openai_passthrough": true}} {
		t.Run(name, func(t *testing.T) {
			_, rec, err := instructionsEchoForward(t, cacheableInstructionsAccount(true, extra), upstream(), body("true"))
			require.NoError(t, err)
			require.Equal(t, longInstructions, sseResponseInstructions(t, rec.Body.String(), "response.completed").String())
			require.Contains(t, rec.Body.String(), `{"type":"response.output_text.delta","delta":"OK"}`)

			_, rec, err = instructionsEchoForward(t, cacheableInstructionsAccount(true, extra), upstream(), body("false"))
			require.NoError(t, err)
			require.Equal(t, longInstructions, gjson.Get(rec.Body.String(), "instructions").String())
		})
	}
}

func TestOpenAIGatewayService_CacheableInstructions(t *testing.T) {
	body := `{"model":"gpt-6.3-astra","stream":true,"store":false,"instructions":"` + longInstructions + `","input":[{"type":"message","role":"user","content":"Hi"}]}`
	for name, extra := range map[string]map[string]any{
		"native":      nil,
		"passthrough": {"openai_passthrough": true},
	} {
		t.Run(name, func(t *testing.T) {
			upstream := instructionsEchoUpstream("null")
			result, rec, err := instructionsEchoForward(t, cacheableInstructionsAccount(true, extra), upstream, body)
			require.NoError(t, err)
			require.NotNil(t, result)
			require.Equal(t, http.StatusOK, rec.Code)
			require.False(t, gjson.GetBytes(upstream.lastBody, "instructions").Exists())
			require.Equal(t, int64(2), gjson.GetBytes(upstream.lastBody, "input.#").Int())
			require.Equal(t, "developer", gjson.GetBytes(upstream.lastBody, "input.0.role").String())
			require.Equal(t, longInstructions, gjson.GetBytes(upstream.lastBody, "input.0.content").String())
			require.Equal(t, "user", gjson.GetBytes(upstream.lastBody, "input.1.role").String())
			require.Equal(t, longInstructions, sseResponseInstructions(t, rec.Body.String(), "response.completed").String(),
				"the client still sees the instructions it sent")

			upstream = instructionsEchoUpstream(`"` + longInstructions + `"`)
			_, _, err = instructionsEchoForward(t, cacheableInstructionsAccount(nil, extra), upstream, body)
			require.NoError(t, err)
			require.Equal(t, longInstructions, gjson.GetBytes(upstream.lastBody, "instructions").String())
			require.Equal(t, int64(1), gjson.GetBytes(upstream.lastBody, "input.#").Int())
		})
	}
}
