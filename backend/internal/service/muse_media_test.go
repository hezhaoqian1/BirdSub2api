//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"
)

const museJSON = "application/json"

func museTestAccount() *Account {
	return &Account{ID: 7, Platform: PlatformGrok, Type: AccountTypeAPIKey, Credentials: map[string]any{
		"api_key": "upstream-key", "base_url": "https://vendor.example/v1",
		"model_mapping": map[string]any{MuseVideoModel: MuseVideoModel, MuseImageModel: MuseImageModel},
	}}
}

func museResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": []string{museJSON}}, Body: io.NopCloser(strings.NewReader(body))}
}

func museContext() (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(recorder)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/videos", nil)
	return c, recorder
}

func TestNormalizeMuseVideoRequest(t *testing.T) {
	tests := []struct{ name, body, want string }{
		{"defaults", `{"model":"muse-video-2.0","prompt":" a "}`,
			`{"model":"muse-video-2.0","prompt":"a","seconds":"4"}`},
		{"documented fields", `{"model":"muse-video-2.0","prompt":"a","seconds":"30","aspect_ratio":"21:9","camera_motion":"orbit","style_preset":"none","custom_style":"x","skill_preset":["match_cut","whip_pan"],"custom_skill":"y","negative_prompt":"z","seed":7,"mute_voice":true,"prompt_policy":"strict","first_frame":"https://a/1.png","last_frame":"data:image/png;base64,AA==","reference_images":["https://a/2.png"],"reference_videos":["https://a/v.mp4"],"reference_audios":["https://a/a.mp3"],"previous_video":"https://a/p.mp4"}`,
			`{"model":"muse-video-2.0","prompt":"a","seconds":"30","aspect_ratio":"21:9","camera_motion":"orbit","style_preset":"none","custom_style":"x","skill_preset":["match_cut","whip_pan"],"custom_skill":"y","negative_prompt":"z","seed":7,"mute_voice":true,"prompt_policy":"strict","first_frame":"https://a/1.png","last_frame":"data:image/png;base64,AA==","reference_images":["https://a/2.png"],"reference_videos":["https://a/v.mp4"],"reference_audios":["https://a/a.mp3"],"previous_video":"https://a/p.mp4"}`},
		{"aliases", `{"model":"MUSE-video-2.0","prompt":"a","duration":12,"size":"1280x720","motion":"static","images":["https://a/1.png"],"videos":["https://a/2.mp4"],"audios":["https://a/3.mp3"],"n":1,"resolution":"720p","use_proxy":true,"user":"u"}`,
			`{"model":"muse-video-2.0","prompt":"a","seconds":"12","aspect_ratio":"16:9","camera_motion":"static","reference_images":["https://a/1.png"],"reference_videos":["https://a/2.mp4"],"reference_audios":["https://a/3.mp3"]}`},
		{"openai sdk size", `{"model":"muse-video-2.0","prompt":"a","size":"1024x1792","input_reference":{"image_url":"https://a/1.png"}}`,
			`{"model":"muse-video-2.0","prompt":"a","seconds":"4","aspect_ratio":"9:16","first_frame":"https://a/1.png"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			request, err := NormalizeMuseMediaRequest(GrokMediaEndpointVideosGenerations, museJSON, []byte(tt.body))
			require.NoError(t, err)
			require.JSONEq(t, tt.want, string(request.Body))
			require.Equal(t, VideoBillingResolution720P, request.Info.Resolution)
			require.Equal(t, gjson.Get(tt.want, "seconds").String(), strings.TrimSpace(gjson.GetBytes(request.Body, "seconds").String()))
			require.EqualValues(t, gjson.Get(tt.want, "seconds").Int(), request.Info.DurationSeconds)
		})
	}
}

func TestNormalizeMuseRequestRejects(t *testing.T) {
	video, image := GrokMediaEndpointVideosGenerations, GrokMediaEndpointImagesGenerations
	many := func(n int) string { return strings.TrimSuffix(strings.Repeat(`"https://a/1",`, n), ",") }
	tests := []struct {
		endpoint   GrokMediaEndpoint
		body, want string
	}{
		{video, `{"model":"muse-video-2.0"}`, "prompt"},
		{video, `{"model":"muse-video-2.0","prompt":"a","seconds":3}`, "seconds"},
		{video, `{"model":"muse-video-2.0","prompt":"a","seconds":"31"}`, "seconds"},
		{video, `{"model":"muse-video-2.0","prompt":"a","seconds":4.5}`, "seconds"},
		// 计费按 seconds，两个时长同时出现时上游用哪个不确定。
		{video, `{"model":"muse-video-2.0","prompt":"a","seconds":4,"duration":30}`, "seconds"},
		// 套在 metadata 里的参数可能绕过计费。
		{video, `{"model":"muse-video-2.0","prompt":"a","metadata":{"duration":30}}`, "metadata"},
		{video, `{"model":"muse-video-2.0","prompt":"a","n":2}`, "n must be 1"},
		{video, `{"model":"muse-video-2.0","prompt":"a","resolution":"1080p"}`, "720p"},
		{video, `{"model":"muse-video-2.0","prompt":"a","aspect_ratio":"5:1"}`, "aspect_ratio"},
		{video, `{"model":"muse-video-2.0","prompt":"a","first_frame":"/etc/passwd"}`, "first_frame"},
		{video, `{"model":"muse-video-2.0","prompt":"a","previous_video":["https://a/1","https://a/2"]}`, "previous_video"},
		{video, `{"model":"muse-video-2.0","prompt":"a","first_frame":"https://a/1","reference_images":[` + many(20) + `]}`, "20"},
		{video, `{"model":"muse-video-2.0","prompt":"a","reference_videos":[` + many(6) + `]}`, "5"},
		{video, `{"model":"muse-video-2.0","prompt":"a","reference_audios":[` + many(6) + `]}`, "5"},
		{video, `{"model":"muse-image-2.0","prompt":"a"}`, MuseVideoModel},
		{GrokMediaEndpointVideosEdits, `{"model":"muse-video-2.0","prompt":"a"}`, "previous_video"},
		{image, `{"model":"muse-video-2.0","prompt":"a"}`, MuseImageModel},
		{image, `{"model":"muse-image-2.0","prompt":"a","async":true}`, "async"},
		{image, `{"model":"muse-image-2.0","prompt":"a","stream":true}`, "stream"},
		{image, `{"model":"muse-image-2.0","prompt":"a","n":5}`, "1 to 4"},
		{image, `{"model":"muse-image-2.0","prompt":"a","background":"transparent"}`, "transparent"},
		{image, `{"model":"muse-image-2.0","prompt":"a","mask":"https://a/1"}`, "mask"},
		{image, `{"model":"muse-image-2.0","prompt":"a","output_format":"gif"}`, "output_format"},
		{image, `{"model":"muse-image-2.0","prompt":"a","images":[` + many(11) + `]}`, "10"},
		{GrokMediaEndpointImagesEdits, `{"model":"muse-image-2.0","prompt":"a"}`, "image"},
	}
	for _, tt := range tests {
		_, err := NormalizeMuseMediaRequest(tt.endpoint, museJSON, []byte(tt.body))
		var invalid *GrokMediaInputValidationError
		require.ErrorAs(t, err, &invalid, tt.body)
		require.Contains(t, err.Error(), tt.want, tt.body)
	}
	_, err := NormalizeMuseMediaRequest(video, museJSON, make([]byte, museMediaMaxBodyBytes+1))
	require.ErrorAs(t, err, &MuseMediaRequestTooLargeError{})
}

func TestNormalizeMuseMultipart(t *testing.T) {
	build := func(fields [][2]string, files []string) (string, []byte) {
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)
		for _, field := range fields {
			require.NoError(t, writer.WriteField(field[0], field[1]))
		}
		for _, name := range files {
			part, err := writer.CreateFormFile(name, "a.png")
			require.NoError(t, err)
			_, _ = part.Write([]byte("\x89PNG\r\n\x1a\n"))
		}
		require.NoError(t, writer.Close())
		return writer.FormDataContentType(), body.Bytes()
	}
	const png = "data:image/png;base64,iVBORw0KGgo="

	contentType, body := build([][2]string{{"model", MuseVideoModel}, {"prompt", "a"}, {"seconds", "6"}, {"seed", "9"}, {"mute_voice", "true"}}, []string{"first_frame"})
	request, err := NormalizeMuseMediaRequest(GrokMediaEndpointVideosGenerations, contentType, body)
	require.NoError(t, err)
	require.JSONEq(t, `{"model":"muse-video-2.0","prompt":"a","seconds":"6","seed":9,"mute_voice":true,"first_frame":"`+png+`"}`, string(request.Body))
	require.Equal(t, []string{png}, request.Info.InputImageURLs)

	contentType, body = build([][2]string{{"model", MuseImageModel}, {"prompt", "a"}, {"size", "1536x1024"}}, []string{"image[]", "image[]"})
	request, err = NormalizeMuseMediaRequest(GrokMediaEndpointImagesEdits, contentType, body)
	require.NoError(t, err)
	require.Equal(t, GrokMediaEndpointImagesGenerations, request.Endpoint)
	require.JSONEq(t, `{"model":"muse-image-2.0","prompt":"a","n":1,"aspect_ratio":"3:2","images":["`+png+`","`+png+`"]}`, string(request.Body))
}

func TestParseMuseVideoStatus(t *testing.T) {
	tests := []struct {
		body string
		want MuseVideoStatus
	}{
		{`{"task_id":"t","status":"queued","progress":0}`, MuseVideoStatus{Status: MuseVideoQueued}},
		{`{"status":"in_progress","progress":"45%"}`, MuseVideoStatus{Status: MuseVideoInProgress, Progress: 45}},
		{`{"status":"completed","progress":100,"video_url":"https://c/v.mp4","seconds":"8"}`, MuseVideoStatus{Status: MuseVideoCompleted, Progress: 100, VideoURL: "https://c/v.mp4", Seconds: 8}},
		{`{"status":"completed","video_url":"","data":[{"url":"https://c/d.mp4"}]}`, MuseVideoStatus{Status: MuseVideoCompleted, Progress: 100, VideoURL: "https://c/d.mp4"}},
		{`{"status":"completed","metadata":{"url":"https://c/m.mp4"}}`, MuseVideoStatus{Status: MuseVideoCompleted, Progress: 100, VideoURL: "https://c/m.mp4"}},
		{`{"code":"success","data":{"status":"SUCCESS","progress":"100%","video_url":"https://c/w.mp4"}}`, MuseVideoStatus{Status: MuseVideoCompleted, Progress: 100, VideoURL: "https://c/w.mp4"}},
		{`{"status":"failed","error":{"code":"blocked","message":"no"}}`, MuseVideoStatus{Status: MuseVideoFailed, ErrorCode: "blocked", ErrorMessage: "no"}},
		{`{"status":"failed","fail_reason":"bad"}`, MuseVideoStatus{Status: MuseVideoFailed, ErrorMessage: "bad"}},
	}
	for _, tt := range tests {
		got, err := parseMuseVideoStatus([]byte(tt.body))
		require.NoError(t, err, tt.body)
		require.Equal(t, tt.want, got, tt.body)
	}
	for _, body := range []string{``, `<html>`, `{"error":"x"}`} {
		_, err := parseMuseVideoStatus([]byte(body))
		require.Error(t, err, body)
	}
}

func TestForwardMuseVideoCreate(t *testing.T) {
	upstream := &grokMediaContentUpstreamStub{responses: []*http.Response{museResponse(200, `{"task_id":"task_1","status":"queued","vendor":"secret"}`)}}
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	account := museTestAccount()
	account.Credentials["model_mapping"] = map[string]any{MuseVideoModel: "vendor-video"}
	c, recorder := museContext()
	result, err := svc.ForwardGrokMedia(context.Background(), c, account, GrokMediaEndpointVideosGenerations, "",
		[]byte(`{"model":"muse-video-2.0","prompt":"a","seconds":"30"}`), museJSON)
	require.NoError(t, err)
	require.Equal(t, "https://vendor.example/v1/videos", upstream.request.URL.String())
	require.Equal(t, "Bearer upstream-key", upstream.request.Header.Get("Authorization"))
	sent, _ := io.ReadAll(upstream.request.Body)
	require.Equal(t, "vendor-video", gjson.GetBytes(sent, "model").String())
	require.Equal(t, "task_1", result.ResponseID)
	require.Equal(t, 30, result.VideoDurationSeconds)
	require.Equal(t, "720p", result.VideoResolution)
	require.Equal(t, MuseVideoModel, result.BillingModel)
	require.Zero(t, result.VideoCount)
	require.Equal(t, "queued", gjson.Get(recorder.Body.String(), "status").String())
	require.Equal(t, MuseVideoModel, gjson.Get(recorder.Body.String(), "model").String())
	require.NotContains(t, recorder.Body.String(), "secret")
}

func TestForwardMuseImage(t *testing.T) {
	cfg := &config.Config{}
	cfg.Gateway.MediaDownload = config.MediaDownloadConfig{BaseURL: "https://dl.example.com/", Secret: strings.Repeat("s", 32)}
	upstream := &grokMediaContentUpstreamStub{responses: []*http.Response{museResponse(200, `{"data":[{"url":"https://cdn.vendor.example/a.png"},{"b64_json":"QUJD"}],"vendor":"secret"}`)}}
	svc := &OpenAIGatewayService{cfg: cfg, httpUpstream: upstream}
	c, recorder := museContext()
	result, err := svc.ForwardGrokMedia(context.Background(), c, museTestAccount(), GrokMediaEndpointImagesGenerations, "", []byte(`{"model":"muse-image-2.0","prompt":"a","n":2}`), museJSON)
	require.NoError(t, err)
	require.Equal(t, 2, result.ImageCount)
	require.Equal(t, "https://vendor.example/v1/images/generations", upstream.request.URL.String())
	require.True(t, strings.HasPrefix(gjson.Get(recorder.Body.String(), "data.0.url").String(), "https://dl.example.com/"))
	require.True(t, strings.HasSuffix(gjson.Get(recorder.Body.String(), "data.0.url").String(), "/image-1.png"))
	require.Equal(t, "QUJD", gjson.Get(recorder.Body.String(), "data.1.b64_json").String())
	require.NotContains(t, recorder.Body.String(), "vendor")
}

func TestForwardMuseErrors(t *testing.T) {
	run := func(responses ...*http.Response) (*httptest.ResponseRecorder, error, int) {
		upstream := &grokMediaContentUpstreamStub{responses: responses}
		svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
		c, recorder := museContext()
		_, err := svc.ForwardGrokMedia(context.Background(), c, museTestAccount(), GrokMediaEndpointVideosGenerations, "", []byte(`{"model":"muse-video-2.0","prompt":"a","seconds":"4"}`), museJSON)
		return recorder, err, len(upstream.requests)
	}
	var failover *UpstreamFailoverError

	recorder, err, _ := run(museResponse(400, `{"code":"invalid_seconds","message":"bad seconds"}`))
	require.Error(t, err)
	require.NotErrorAs(t, err, &failover)
	require.Equal(t, 400, recorder.Code)
	require.Equal(t, "invalid_seconds", gjson.Get(recorder.Body.String(), "error.code").String())

	recorder, err, _ = run(museResponse(403, `{"error":{"code":"insufficient_user_quota","message":"用户额度不足"}}`))
	require.ErrorAs(t, err, &failover)
	require.Zero(t, recorder.Body.Len())

	// 5xx 和缺任务号都可能已经接单：不重试、不换渠道，也不把上游内容给客户。
	broken := museResponse(200, "")
	broken.Body = io.NopCloser(iotest.ErrReader(errors.New("vendor.example reset")))
	for _, response := range []*http.Response{museResponse(500, `{"error":{"message":"vendor.example broke"}}`), museResponse(200, `{"vendor":"x"}`), broken} {
		failover = nil
		recorder, err, calls := run(response)
		require.Error(t, err)
		require.NotErrorAs(t, err, &failover)
		require.Equal(t, 502, recorder.Code)
		require.Equal(t, 1, calls)
		require.NotContains(t, recorder.Body.String(), "vendor")
	}
}

func TestStreamMuseVideoNeverSendsUpstreamKeyToFileHost(t *testing.T) {
	file := museResponse(206, "abc")
	file.Header = http.Header{"Content-Type": []string{"video/mp4"}, "Content-Disposition": []string{`attachment; filename="vendor.mp4"`}}
	redirect := museResponse(302, "")
	redirect.Header.Set("Location", "https://cdn.vendor.example/v.mp4")
	upstream := &grokMediaContentUpstreamStub{responses: []*http.Response{redirect, file}}
	redirect.Request = httptest.NewRequest(http.MethodGet, "https://vendor.example/v1/videos/task_1/content", nil)
	svc := &OpenAIGatewayService{cfg: &config.Config{}, httpUpstream: upstream}
	c, recorder := museContext()
	c.Request.Header.Set("Range", "bytes=0-2")
	require.NoError(t, svc.StreamMuseVideo(context.Background(), c, museTestAccount(), "task_1", MuseVideoStatus{Status: MuseVideoCompleted}))
	require.Equal(t, "https://vendor.example/v1/videos/task_1/content", upstream.requests[0].URL.String())
	require.Equal(t, "https://cdn.vendor.example/v.mp4", upstream.requests[1].URL.String())
	require.Empty(t, upstream.requests[1].Header.Get("Authorization"))
	require.True(t, HTTPUpstreamPublicHostsOnly(upstream.requests[1].Context()))
	require.Equal(t, "bytes=0-2", upstream.requests[1].Header.Get("Range"))
	require.Equal(t, 206, recorder.Code)
	require.Equal(t, `attachment; filename="task_1.mp4"`, recorder.Header().Get("Content-Disposition"))

	for _, link := range []string{"http://127.0.0.1/x", "https://169.254.169.254/x", "https://localhost/x"} {
		svc.httpUpstream = &grokMediaContentUpstreamStub{}
		c, _ = museContext()
		require.Error(t, svc.StreamMuseVideo(context.Background(), c, museTestAccount(), "t", MuseVideoStatus{VideoURL: link}), link)
	}
}

func TestMuseVideoDurationIsNotCappedByGrokLimit(t *testing.T) {
	require.Equal(t, 30, NormalizeVideoBillingDurationForModel(MuseVideoModel, 30))
	require.Equal(t, 30, NormalizeVideoBillingDurationForModel(MuseVideoModel, 99))
	require.Equal(t, 4, NormalizeVideoBillingDurationForModel(MuseVideoModel, 0))
	require.Equal(t, 15, NormalizeVideoBillingDurationForModel("grok-imagine-video", 30))
	prices := &VideoPriceConfig{ModelPrices: NormalizeVideoModelPrices(map[string]map[string]float64{MuseVideoModel: {"720p": 0.1}})}
	cost := (&BillingService{}).CalculateVideoCost(MuseVideoModel, "720p", 1, 30, prices, 2)
	require.InDelta(t, 3.0, cost.TotalCost, 1e-9)
	require.InDelta(t, 6.0, cost.ActualCost, 1e-9)
}

func TestMediaDownloadLink(t *testing.T) {
	cfg := config.MediaDownloadConfig{BaseURL: "https://dl.example.com", Secret: "test-secret-test-secret-test-secret!"}
	link, err := buildMediaDownloadURL(cfg, "https://cdn.vendor.example/a/b.mp4?sig=1&x=2", "task_1.mp4", time.Now())
	require.NoError(t, err)
	require.NotContains(t, link, "vendor")
	// deploy/media-download-worker 的测试用它验证两边加密格式一致。
	if path := os.Getenv("GATEWAY_LINK_FILE"); path != "" {
		require.NoError(t, os.WriteFile(path, []byte(link), 0o600))
	}
	for _, blocked := range []string{"http://127.0.0.1/a", "ftp://cdn.example/a", "https://10.0.0.1/a"} {
		_, err = buildMediaDownloadURL(cfg, blocked, "a.mp4", time.Now())
		require.Error(t, err, blocked)
	}
	require.False(t, config.MediaDownloadConfig{BaseURL: "https://dl.example.com", Secret: "short"}.Active())
	require.False(t, config.MediaDownloadConfig{Secret: cfg.Secret}.Active())
}

func TestMuseAccountTestOnlyListsModels(t *testing.T) {
	upstream := &grokMediaContentUpstreamStub{responses: []*http.Response{museResponse(200, `{"data":[{"id":"muse-video-2.0"},{"id":"muse-spark"}]}`)}}
	svc := &AccountTestService{cfg: &config.Config{}, httpUpstream: upstream}
	c, recorder := museContext()
	require.NoError(t, svc.testGrokAccountConnection(c, museTestAccount(), "", "", "video", AccountTestOptions{}))
	require.Len(t, upstream.requests, 1)
	require.Equal(t, http.MethodGet, upstream.request.Method)
	require.Equal(t, "https://vendor.example/v1/models", upstream.request.URL.String())
	require.Contains(t, recorder.Body.String(), "test_complete")
}

func TestMuseModerationSeesFrames(t *testing.T) {
	request, err := NormalizeMuseMediaRequest(GrokMediaEndpointVideosGenerations, museJSON, []byte(`{"model":"muse-video-2.0","prompt":"a","first_frame":"https://a/1.png","reference_images":["https://a/2.png"]}`))
	require.NoError(t, err)
	var body struct {
		Images []map[string]string `json:"images"`
	}
	require.NoError(t, json.Unmarshal(request.Info.ModerationBody(), &body))
	require.Len(t, body.Images, 2)
}
