package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/clientprivacy"
	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"
)

// Muse 2.0 图片 / 视频适配。
//
// 渠道是 Grok 平台的 API Key 账号，base_url 指向上游（含 /v1），model_mapping 里
// 列出下面两个模型名才会参与调度。协议与 xAI 不同，所以请求在进入 Grok 媒体流程前
// 先归一成固定的 JSON 字段，响应只按白名单字段重建，不原样透传上游内容。
const (
	MuseVideoModel = "muse-video-2.0"
	MuseImageModel = "muse-image-2.0"

	museVideoMinSeconds     = 4
	museVideoMaxSeconds     = 30
	museVideoDefaultSeconds = 4
	museVideoMaxImages      = 20
	museVideoMaxVideos      = 5
	museVideoMaxAudios      = 5
	museImageMaxReferences  = 10
	museImageMaxCount       = 4

	// 素材应当用链接传。小图可以直接上传或用 Data URI，但整个请求体不能超过这个大小，
	// 避免大文件经网关转发把出口带宽占满。
	museMediaMaxBodyBytes = 20 << 20
)

// IsMuseVideoModel reports whether model is the Muse video model.
func IsMuseVideoModel(model string) bool {
	return strings.EqualFold(strings.TrimSpace(model), MuseVideoModel)
}

// IsMuseImageModel reports whether model is the Muse image model.
func IsMuseImageModel(model string) bool {
	return strings.EqualFold(strings.TrimSpace(model), MuseImageModel)
}

// IsMuseMediaModel reports whether model only works on the media endpoints.
func IsMuseMediaModel(model string) bool {
	return IsMuseVideoModel(model) || IsMuseImageModel(model)
}

// AccountServesMuseMedia 报告账号的模型映射里是否开通了 Muse 图片或视频。
func AccountServesMuseMedia(account *Account) bool {
	if account == nil || account.Platform != PlatformGrok {
		return false
	}
	for from, to := range account.GetModelMapping() {
		if IsMuseMediaModel(from) || IsMuseMediaModel(to) {
			return true
		}
	}
	return false
}

// MuseMediaRequestTooLargeError 请求体超过素材大小上限。
type MuseMediaRequestTooLargeError struct{}

func (MuseMediaRequestTooLargeError) Error() string {
	return fmt.Sprintf("请求体不能超过 %d MB，请改用素材链接 (request body exceeds %d MB, pass media as URLs instead)",
		museMediaMaxBodyBytes>>20, museMediaMaxBodyBytes>>20)
}

// MuseMediaRequest 是归一后的请求：Body 是发给上游的 JSON，Info 供审核、预留和计费使用。
type MuseMediaRequest struct {
	Endpoint GrokMediaEndpoint
	Body     []byte
	Info     GrokMediaRequestInfo
}

func museInvalid(zh, en string) error {
	return &GrokMediaInputValidationError{Reason: zh + " (" + en + ")"}
}

// NormalizeMuseMediaRequest 校验客户请求并归一成上游 JSON。
// 未知参数一律报错而不是悄悄丢掉：这些请求按次收费，静默忽略会让客户为错误的结果付钱。
func NormalizeMuseMediaRequest(endpoint GrokMediaEndpoint, contentType string, body []byte) (*MuseMediaRequest, error) {
	if len(body) > museMediaMaxBodyBytes {
		return nil, MuseMediaRequestTooLargeError{}
	}
	values, err := readMuseValues(contentType, body)
	if err != nil {
		return nil, err
	}
	model := values.text("model")
	switch endpoint {
	case GrokMediaEndpointVideosGenerations:
		if !IsMuseVideoModel(model) {
			return nil, museInvalid("视频接口请使用 "+MuseVideoModel, "use "+MuseVideoModel+" on the videos endpoint")
		}
		return normalizeMuseVideo(values)
	case GrokMediaEndpointImagesGenerations, GrokMediaEndpointImagesEdits:
		if !IsMuseImageModel(model) {
			return nil, museInvalid("图片接口请使用 "+MuseImageModel, "use "+MuseImageModel+" on the images endpoint")
		}
		return normalizeMuseImage(values, endpoint == GrokMediaEndpointImagesEdits)
	default:
		return nil, museInvalid("该模型请用 POST /v1/videos，续写视频传 previous_video",
			"use POST /v1/videos for this model and pass previous_video to extend a video")
	}
}

// museValues 按出现顺序保存顶层参数；multipart 文件已转成 Data URI 字符串。
type museValues struct {
	names  []string
	values map[string]gjson.Result
}

func (v *museValues) text(name string) string {
	return strings.TrimSpace(v.values[name].String())
}

func (v *museValues) set(name string, value gjson.Result) {
	if _, exists := v.values[name]; !exists {
		v.names = append(v.names, name)
	}
	v.values[name] = value
}

func readMuseValues(contentType string, body []byte) (*museValues, error) {
	out := &museValues{values: make(map[string]gjson.Result)}
	mediaType, params, err := mime.ParseMediaType(strings.TrimSpace(contentType))
	if err == nil && strings.EqualFold(mediaType, "multipart/form-data") {
		return out, readMuseMultipart(out, params["boundary"], body)
	}
	if !gjson.ValidBytes(body) {
		return nil, museInvalid("请求体不是有效的 JSON", "request body is not valid JSON")
	}
	root := gjson.ParseBytes(body)
	if !root.IsObject() {
		return nil, museInvalid("请求体必须是 JSON 对象", "request body must be a JSON object")
	}
	root.ForEach(func(key, value gjson.Result) bool {
		if value.Type != gjson.Null {
			out.set(key.String(), value)
		}
		return true
	})
	return out, nil
}

func readMuseMultipart(out *museValues, boundary string, body []byte) error {
	invalid := museInvalid("表单内容无法解析", "failed to parse multipart form")
	if strings.TrimSpace(boundary) == "" {
		return invalid
	}
	repeated := make(map[string][]string)
	var order []string
	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return invalid
		}
		data, err := io.ReadAll(part)
		_ = part.Close()
		if err != nil {
			return invalid
		}
		name := strings.TrimSpace(part.FormName())
		if open := strings.IndexByte(name, '['); open > 0 && strings.HasSuffix(name, "]") {
			name = name[:open]
		}
		if name == "" {
			continue
		}
		value := string(data)
		if part.FileName() != "" {
			if len(data) == 0 {
				return museInvalid("上传的文件是空的: "+name, "uploaded file is empty: "+name)
			}
			value = museDataURI(part.Header.Get("Content-Type"), data)
		} else if value = strings.TrimSpace(value); value == "" {
			continue
		}
		if _, seen := repeated[name]; !seen {
			order = append(order, name)
		}
		repeated[name] = append(repeated[name], value)
	}
	for _, name := range order {
		var value any = repeated[name]
		if len(repeated[name]) == 1 {
			value = repeated[name][0]
		}
		raw, err := marshalOpenAIUpstreamJSON(value)
		if err != nil {
			return invalid
		}
		out.set(name, gjson.ParseBytes(raw))
	}
	return nil
}

func museDataURI(contentType string, data []byte) string {
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType == "" || mediaType == "application/octet-stream" {
		mediaType, _, _ = mime.ParseMediaType(http.DetectContentType(data))
	}
	return "data:" + mediaType + ";base64," + base64.StdEncoding.EncodeToString(data)
}

type museFieldKind int

const (
	museFieldText museFieldKind = iota
	museFieldTextOrList
	museFieldInteger
	museFieldBool
	museFieldMedia
	museFieldMediaList
	museFieldSpecial // 由调用方单独处理
	museFieldIgnored // 不影响结果，直接丢弃
)

type museField struct {
	name string
	kind museFieldKind
}

var museVideoFields = map[string]museField{
	"model":            {"model", museFieldSpecial},
	"prompt":           {"prompt", museFieldText},
	"seconds":          {"seconds", museFieldSpecial},
	"duration":         {"seconds", museFieldSpecial},
	"aspect_ratio":     {"aspect_ratio", museFieldSpecial},
	"ratio":            {"aspect_ratio", museFieldSpecial},
	"size":             {"aspect_ratio", museFieldSpecial},
	"resolution":       {"resolution", museFieldSpecial},
	"n":                {"n", museFieldSpecial},
	"camera_motion":    {"camera_motion", museFieldText},
	"motion":           {"camera_motion", museFieldText},
	"style_preset":     {"style_preset", museFieldText},
	"custom_style":     {"custom_style", museFieldText},
	"skill_preset":     {"skill_preset", museFieldTextOrList},
	"custom_skill":     {"custom_skill", museFieldText},
	"negative_prompt":  {"negative_prompt", museFieldText},
	"seed":             {"seed", museFieldInteger},
	"mute_voice":       {"mute_voice", museFieldBool},
	"prompt_policy":    {"prompt_policy", museFieldText},
	"first_frame":      {"first_frame", museFieldMedia},
	"input_reference":  {"first_frame", museFieldMedia},
	"last_frame":       {"last_frame", museFieldMedia},
	"previous_video":   {"previous_video", museFieldMedia},
	"reference_images": {"reference_images", museFieldMediaList},
	"images":           {"reference_images", museFieldMediaList},
	"reference_videos": {"reference_videos", museFieldMediaList},
	"videos":           {"reference_videos", museFieldMediaList},
	"reference_audios": {"reference_audios", museFieldMediaList},
	"audios":           {"reference_audios", museFieldMediaList},
	"use_proxy":        {"use_proxy", museFieldIgnored},
	"user":             {"user", museFieldIgnored},
}

var museImageFields = map[string]museField{
	"model":           {"model", museFieldSpecial},
	"prompt":          {"prompt", museFieldText},
	"aspect_ratio":    {"aspect_ratio", museFieldSpecial},
	"ratio":           {"aspect_ratio", museFieldSpecial},
	"size":            {"aspect_ratio", museFieldSpecial},
	"images":          {"images", museFieldMediaList},
	"image":           {"images", museFieldMediaList},
	"style":           {"style", museFieldText},
	"negative_prompt": {"negative_prompt", museFieldText},
	"seed":            {"seed", museFieldInteger},
	"n":               {"n", museFieldSpecial},
	"output_format":   {"output_format", museFieldSpecial},
	"response_format": {"response_format", museFieldSpecial},
	"background":      {"background", museFieldSpecial},
	"async":           {"async", museFieldSpecial},
	"stream":          {"stream", museFieldSpecial},
	"quality":         {"quality", museFieldIgnored},
	"moderation":      {"moderation", museFieldIgnored},
	"user":            {"user", museFieldIgnored},
}

// collectMuseFields 按字段表转换普通字段，返回上游 payload 和需要单独处理的字段。
func collectMuseFields(values *museValues, fields map[string]museField) (map[string]any, map[string]gjson.Result, error) {
	payload := make(map[string]any)
	special := make(map[string]gjson.Result)
	source := make(map[string]string)
	for _, name := range values.names {
		field, known := fields[name]
		if !known {
			return nil, nil, museInvalid("不支持的参数: "+name, "unsupported parameter: "+name)
		}
		if field.kind == museFieldIgnored {
			continue
		}
		if previous, duplicate := source[field.name]; duplicate {
			return nil, nil, museInvalid(previous+" 和 "+name+" 只能传一个", "pass either "+previous+" or "+name+", not both")
		}
		source[field.name] = name
		value := values.values[name]
		if field.kind == museFieldSpecial {
			special[field.name] = value
			continue
		}
		converted, err := convertMuseField(name, value, field.kind)
		if err != nil {
			return nil, nil, err
		}
		if converted != nil {
			payload[field.name] = converted
		}
	}
	if prompt, _ := payload["prompt"].(string); prompt == "" {
		return nil, nil, museInvalid("prompt 不能为空", "prompt is required")
	}
	return payload, special, nil
}

func convertMuseField(name string, value gjson.Result, kind museFieldKind) (any, error) {
	switch kind {
	case museFieldText:
		if value.Type != gjson.String {
			return nil, museInvalid(name+" 必须是字符串", name+" must be a string")
		}
		if text := strings.TrimSpace(value.String()); text != "" {
			return text, nil
		}
		return nil, nil
	case museFieldTextOrList:
		if value.Type == gjson.String {
			return convertMuseField(name, value, museFieldText)
		}
		return museStringList(name, value)
	case museFieldInteger:
		number, ok := museInteger(value)
		if !ok {
			return nil, museInvalid(name+" 必须是整数", name+" must be an integer")
		}
		return number, nil
	case museFieldBool:
		flag, ok := museBool(value)
		if !ok {
			return nil, museInvalid(name+" 必须是 true 或 false", name+" must be a boolean")
		}
		return flag, nil
	case museFieldMedia:
		list, err := museMediaList(name, value)
		if err != nil {
			return nil, err
		}
		if len(list) > 1 {
			return nil, museInvalid(name+" 只能传一个", name+" accepts a single item")
		}
		if len(list) == 0 {
			return nil, nil
		}
		return list[0], nil
	case museFieldMediaList:
		list, err := museMediaList(name, value)
		if err != nil || len(list) == 0 {
			return nil, err
		}
		return list, nil
	default:
		return nil, museInvalid("不支持的参数: "+name, "unsupported parameter: "+name)
	}
}

func museStringList(name string, value gjson.Result) ([]string, error) {
	invalid := museInvalid(name+" 必须是字符串或字符串数组", name+" must be a string or an array of strings")
	if value.Type == gjson.String {
		if text := strings.TrimSpace(value.String()); text != "" {
			return []string{text}, nil
		}
		return nil, nil
	}
	if !value.IsArray() {
		return nil, invalid
	}
	var list []string
	for _, item := range value.Array() {
		if item.Type != gjson.String || strings.TrimSpace(item.String()) == "" {
			return nil, invalid
		}
		list = append(list, strings.TrimSpace(item.String()))
	}
	return list, nil
}

// museMediaList 接受链接或 Data URI，兼容 {"url": "..."} / {"image_url": ...} 写法。
func museMediaList(name string, value gjson.Result) ([]string, error) {
	items := []gjson.Result{value}
	if value.IsArray() {
		items = value.Array()
	}
	var list []string
	for _, item := range items {
		link := extractGrokMediaImageURL(item)
		if link == "" {
			if item.Type == gjson.String && !value.IsArray() {
				continue
			}
			return nil, museInvalid(name+" 必须是素材链接或 Data URI", name+" must be a URL or data URI")
		}
		lower := strings.ToLower(link)
		if !strings.HasPrefix(lower, "https://") && !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "data:") {
			return nil, museInvalid(name+" 必须是素材链接或 Data URI", name+" must be a URL or data URI")
		}
		list = append(list, link)
	}
	return list, nil
}

func museInteger(value gjson.Result) (int64, bool) {
	switch value.Type {
	case gjson.Number:
		if number := value.Float(); number == math.Trunc(number) && math.Abs(number) <= 1<<53 {
			return int64(number), true
		}
	case gjson.String:
		if number, err := strconv.ParseInt(strings.TrimSpace(value.String()), 10, 64); err == nil {
			return number, true
		}
	}
	return 0, false
}

func museBool(value gjson.Result) (bool, bool) {
	switch value.Type {
	case gjson.True:
		return true, true
	case gjson.False:
		return false, true
	case gjson.String:
		switch strings.ToLower(strings.TrimSpace(value.String())) {
		case "true", "1":
			return true, true
		case "false", "0":
			return false, true
		}
	}
	return false, false
}

var (
	museVideoRatios = []string{"16:9", "9:16", "1:1", "4:3", "3:4", "21:9"}
	museImageRatios = []string{"1:1", "16:9", "9:16", "4:3", "3:4", "3:2", "2:3"}
)

// museAspectRatio 接受比例（16:9）或像素尺寸（1280x720），像素尺寸取误差 5% 以内最接近的比例。
func museAspectRatio(value gjson.Result, allowed []string) (string, error) {
	text := strings.ToLower(strings.TrimSpace(value.String()))
	if text == "" || text == "auto" {
		return "", nil
	}
	for _, ratio := range allowed {
		if text == ratio {
			return ratio, nil
		}
	}
	if width, height, ok := parseImageBillingDimensions(text); ok && width > 0 && height > 0 {
		best, bestError := "", 0.05
		for _, ratio := range allowed {
			left, right, _ := strings.Cut(ratio, ":")
			w, _ := strconv.ParseFloat(left, 64)
			h, _ := strconv.ParseFloat(right, 64)
			if diff := math.Abs(float64(width)/float64(height)/(w/h) - 1); diff <= bestError {
				best, bestError = ratio, diff
			}
		}
		if best != "" {
			return best, nil
		}
	}
	list := strings.Join(allowed, ", ")
	return "", museInvalid("画面比例只支持 "+list, "aspect_ratio must be one of "+list)
}

func museList(payload map[string]any, name string) []string {
	list, _ := payload[name].([]string)
	return list
}

func normalizeMuseVideo(values *museValues) (*MuseMediaRequest, error) {
	payload, special, err := collectMuseFields(values, museVideoFields)
	if err != nil {
		return nil, err
	}
	seconds := int64(museVideoDefaultSeconds)
	if value, given := special["seconds"]; given {
		number, ok := museInteger(value)
		if !ok || number < museVideoMinSeconds || number > museVideoMaxSeconds {
			return nil, museInvalid(fmt.Sprintf("seconds 必须是 %d 到 %d 的整数", museVideoMinSeconds, museVideoMaxSeconds),
				fmt.Sprintf("seconds must be an integer from %d to %d", museVideoMinSeconds, museVideoMaxSeconds))
		}
		seconds = number
	}
	if value, given := special["n"]; given {
		if number, ok := museInteger(value); !ok || number != 1 {
			return nil, museInvalid("一次只能生成 1 个视频", "n must be 1")
		}
	}
	if value, given := special["resolution"]; given {
		if tier, ok := LookupVideoBillingResolution(value.String()); !ok || tier != VideoBillingResolution720P {
			return nil, museInvalid("清晰度固定为 720p", "resolution is fixed at 720p")
		}
	}
	ratio, err := museAspectRatio(special["aspect_ratio"], museVideoRatios)
	if err != nil {
		return nil, err
	}

	images := append([]string(nil), museList(payload, "reference_images")...)
	for _, name := range []string{"first_frame", "last_frame"} {
		if frame, _ := payload[name].(string); frame != "" {
			images = append(images, frame)
		}
	}
	if len(images) > museVideoMaxImages {
		return nil, museInvalid(fmt.Sprintf("参考图（含首尾帧）最多 %d 张", museVideoMaxImages),
			fmt.Sprintf("at most %d reference images including first and last frames", museVideoMaxImages))
	}
	if len(museList(payload, "reference_videos")) > museVideoMaxVideos {
		return nil, museInvalid(fmt.Sprintf("参考视频最多 %d 段", museVideoMaxVideos),
			fmt.Sprintf("at most %d reference videos", museVideoMaxVideos))
	}
	if len(museList(payload, "reference_audios")) > museVideoMaxAudios {
		return nil, museInvalid(fmt.Sprintf("参考音频最多 %d 段", museVideoMaxAudios),
			fmt.Sprintf("at most %d reference audios", museVideoMaxAudios))
	}

	payload["model"] = MuseVideoModel
	payload["seconds"] = strconv.FormatInt(seconds, 10)
	if ratio != "" {
		payload["aspect_ratio"] = ratio
	}
	body, err := marshalOpenAIUpstreamJSON(payload)
	if err != nil {
		return nil, err
	}
	prompt, _ := payload["prompt"].(string)
	return &MuseMediaRequest{
		Endpoint: GrokMediaEndpointVideosGenerations,
		Body:     body,
		Info: GrokMediaRequestInfo{
			Model: MuseVideoModel, Prompt: prompt, N: 1, AspectRatio: ratio,
			Resolution: VideoBillingResolution720P, DurationSeconds: int(seconds), InputImageURLs: images,
		},
	}, nil
}

func normalizeMuseImage(values *museValues, edit bool) (*MuseMediaRequest, error) {
	if _, given := values.values["mask"]; given {
		return nil, museInvalid("该模型不支持 mask 局部重绘", "mask is not supported by this model")
	}
	payload, special, err := collectMuseFields(values, museImageFields)
	if err != nil {
		return nil, err
	}
	for _, name := range []string{"async", "stream"} {
		if value, given := special[name]; given {
			if enabled, ok := museBool(value); !ok || enabled {
				return nil, museInvalid("该模型不支持 "+name+"，请直接等待返回结果", name+" is not supported by this model")
			}
		}
	}
	count := int64(1)
	if value, given := special["n"]; given {
		number, ok := museInteger(value)
		if !ok || number < 1 || number > museImageMaxCount {
			return nil, museInvalid(fmt.Sprintf("n 必须是 1 到 %d 的整数", museImageMaxCount),
				fmt.Sprintf("n must be an integer from 1 to %d", museImageMaxCount))
		}
		count = number
	}
	if value, given := special["background"]; given {
		if text := strings.ToLower(strings.TrimSpace(value.String())); text == "transparent" {
			return nil, museInvalid("该模型不支持透明背景", "transparent background is not supported by this model")
		}
	}
	for name, allowed := range map[string][]string{
		"output_format":   {"webp", "png", "jpeg"},
		"response_format": {"url", "b64_json"},
	} {
		value, given := special[name]
		if !given {
			continue
		}
		text := strings.ToLower(strings.TrimSpace(value.String()))
		if text == "jpg" {
			text = "jpeg"
		}
		valid := false
		for _, candidate := range allowed {
			valid = valid || text == candidate
		}
		if !valid {
			list := strings.Join(allowed, ", ")
			return nil, museInvalid(name+" 只支持 "+list, name+" must be one of "+list)
		}
		payload[name] = text
	}
	ratio, err := museAspectRatio(special["aspect_ratio"], museImageRatios)
	if err != nil {
		return nil, err
	}
	images := museList(payload, "images")
	if len(images) > museImageMaxReferences {
		return nil, museInvalid(fmt.Sprintf("参考图最多 %d 张", museImageMaxReferences),
			fmt.Sprintf("at most %d reference images", museImageMaxReferences))
	}
	if edit && len(images) == 0 {
		return nil, museInvalid("编辑图片至少要传一张图", "at least one image is required for edits")
	}

	payload["model"] = MuseImageModel
	payload["n"] = count
	if ratio != "" {
		payload["aspect_ratio"] = ratio
	}
	body, err := marshalOpenAIUpstreamJSON(payload)
	if err != nil {
		return nil, err
	}
	prompt, _ := payload["prompt"].(string)
	return &MuseMediaRequest{
		// 上游的生成接口同样接受参考图，统一走它就不用再拼 multipart。
		Endpoint: GrokMediaEndpointImagesGenerations,
		Body:     body,
		Info: GrokMediaRequestInfo{
			Model: MuseImageModel, Prompt: prompt, N: int(count), AspectRatio: ratio,
			SizeTier: NormalizeImageBillingTierOrDefault(""), InputImageURLs: images,
		},
	}, nil
}

// MuseVideoStatus 是上游任务状态归一后的结果。
type MuseVideoStatus struct {
	Status       string // queued / in_progress / completed / failed
	Progress     int
	VideoURL     string
	ErrorCode    string
	ErrorMessage string
	Seconds      int
	CompletedAt  int64
}

const (
	MuseVideoQueued     = "queued"
	MuseVideoInProgress = "in_progress"
	MuseVideoCompleted  = "completed"
	MuseVideoFailed     = "failed"
)

func normalizeMuseVideoStatusName(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "completed", "complete", "succeeded", "success", "done":
		return MuseVideoCompleted
	case "failed", "failure", "error", "cancelled", "canceled", "expired":
		return MuseVideoFailed
	case "", "queued", "pending", "submitted", "not_start":
		return MuseVideoQueued
	default:
		return MuseVideoInProgress
	}
}

func parseMuseVideoStatus(body []byte) (MuseVideoStatus, error) {
	root := gjson.ParseBytes(body)
	if !gjson.ValidBytes(body) || !root.IsObject() {
		return MuseVideoStatus{}, errors.New("video status is not a JSON object")
	}
	if data := root.Get("data"); data.IsObject() && data.Get("status").Exists() {
		root = data
	}
	if !root.Get("status").Exists() {
		return MuseVideoStatus{}, errors.New("video status response has no status")
	}
	status := MuseVideoStatus{
		Status:      normalizeMuseVideoStatusName(root.Get("status").String()),
		CompletedAt: root.Get("completed_at").Int(),
	}
	if progress, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimSpace(root.Get("progress").String()), "%"), 64); err == nil {
		status.Progress = int(math.Max(0, math.Min(100, progress)))
	}
	if seconds, ok := museInteger(root.Get("seconds")); ok && seconds >= museVideoMinSeconds && seconds <= museVideoMaxSeconds {
		status.Seconds = int(seconds)
	}
	switch status.Status {
	case MuseVideoCompleted:
		status.Progress = 100
		for _, path := range []string{"video_url", "url", "data.0.url", "metadata.url", "video.url", "proxy_url"} {
			if link := strings.TrimSpace(root.Get(path).String()); strings.HasPrefix(link, "https://") || strings.HasPrefix(link, "http://") {
				status.VideoURL = link
				break
			}
		}
	case MuseVideoFailed:
		status.ErrorCode = strings.TrimSpace(root.Get("error.code").String())
		for _, path := range []string{"error.message", "fail_reason", "error", "message"} {
			if value := root.Get(path); value.Type == gjson.String && strings.TrimSpace(value.String()) != "" {
				status.ErrorMessage = strings.TrimSpace(value.String())
				break
			}
		}
	}
	return status, nil
}

func (s *OpenAIGatewayService) museURL(account *Account, endpoint GrokMediaEndpoint, taskID string) (string, error) {
	target, err := buildGrokMediaURL(account, s.cfg, endpoint, taskID)
	if err != nil {
		return "", err
	}
	if endpoint == GrokMediaEndpointVideosGenerations {
		// 上游的创建地址是 /videos，不是 xAI 的 /videos/generations。
		target = strings.TrimSuffix(target, "/generations")
	}
	return target, nil
}

func (s *OpenAIGatewayService) doMuseRequest(ctx context.Context, account *Account, method, target string, body []byte, accept string) (*http.Response, error) {
	token := strings.TrimSpace(account.GetCredential("api_key"))
	if account.Type != AccountTypeAPIKey || token == "" {
		return nil, errors.New("muse media requires an API key account")
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	// 请求带着上游密钥，禁止跟随跳转，避免密钥被带到别的站点。
	req, err := http.NewRequestWithContext(WithHTTPUpstreamRedirectsDisabled(ctx), method, target, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", accept)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	account.ApplyHeaderOverrides(req.Context(), req.Header)
	return s.httpUpstream.Do(req, museProxyURL(account), account.ID, account.Concurrency)
}

func museProxyURL(account *Account) string {
	if account.ProxyID != nil && account.Proxy != nil {
		return account.Proxy.URL()
	}
	return ""
}

// forwardMuseMedia 提交归一后的图片 / 视频请求。body 必须来自 NormalizeMuseMediaRequest。
func (s *OpenAIGatewayService) forwardMuseMedia(ctx context.Context, c *gin.Context, account *Account, endpoint GrokMediaEndpoint, body []byte) (*OpenAIForwardResult, error) {
	started := time.Now()
	target, err := s.museURL(account, endpoint, "")
	if err != nil {
		return nil, err
	}
	model := strings.TrimSpace(gjson.GetBytes(body, "model").String())
	upstreamModel := model
	if mapped := strings.TrimSpace(account.GetMappedModel(model)); mapped != "" && mapped != model {
		upstreamModel = mapped
		if body, err = replaceMuseModel(body, mapped); err != nil {
			return nil, err
		}
	}
	SetOpsUpstreamModel(c, upstreamModel)

	// 上游收到请求就开始生成并计费，客户端断开不能把它取消掉。
	upstreamCtx, release := detachUpstreamContext(ctx)
	defer release()
	resp, err := s.doMuseRequest(upstreamCtx, account, http.MethodPost, target, body, "application/json")
	SetOpsLatencyMs(c, OpsUpstreamLatencyMsKey, time.Since(started).Milliseconds())
	if err != nil {
		return nil, s.museUncertainError(c, account, err.Error())
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= http.StatusMultipleChoices {
		return nil, s.handleMuseUpstreamError(ctx, c, account, resp)
	}
	responseBody, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		if errors.Is(err, ErrUpstreamResponseBodyTooLarge) {
			return nil, err
		}
		return nil, s.museUncertainError(c, account, err.Error())
	}

	result := &OpenAIForwardResult{
		RequestID: strings.TrimSpace(resp.Header.Get("x-request-id")), UpstreamHeaders: resp.Header, ResponseHeaders: resp.Header.Clone(),
		Model: model, BillingModel: model, UpstreamModel: upstreamModel,
	}
	if endpoint == GrokMediaEndpointVideosGenerations {
		taskID := extractGrokMediaVideoRequestID(responseBody)
		if taskID == "" {
			return nil, s.museUncertainError(c, account, "video create response has no task id: "+truncateString(string(responseBody), 512))
		}
		seconds, _ := museInteger(gjson.GetBytes(body, "seconds"))
		result.ResponseID = taskID
		result.VideoResolution = VideoBillingResolution720P
		result.VideoDurationSeconds = int(seconds)
		c.JSON(http.StatusOK, gin.H{
			"id": taskID, "task_id": taskID, "object": "video", "model": model,
			"status": MuseVideoQueued, "progress": 0, "seconds": strconv.FormatInt(seconds, 10), "created_at": started.Unix(),
		})
		result.Duration = time.Since(started)
		return result, nil
	}

	data := s.museImageData(responseBody)
	if len(data) == 0 {
		return nil, s.museUncertainError(c, account, "upstream returned no image: "+truncateString(string(responseBody), 512))
	}
	result.ImageEndpoint = true
	result.ImageCount = len(data)
	result.ImageSize = NormalizeImageBillingTierOrDefault("")
	c.JSON(http.StatusOK, gin.H{"created": started.Unix(), "data": data})
	result.Duration = time.Since(started)
	return result, nil
}

func replaceMuseModel(body []byte, model string) ([]byte, error) {
	rewritten, _, err := rewriteOpenAIImagesModel(body, "application/json", model)
	return rewritten, err
}

func (s *OpenAIGatewayService) museImageData(body []byte) []gin.H {
	var data []gin.H
	for _, item := range gjson.GetBytes(body, "data").Array() {
		entry := gin.H{}
		if link := strings.TrimSpace(item.Get("url").String()); link != "" {
			entry["url"] = s.signedMediaDownloadURL(link, "image-"+strconv.Itoa(len(data)+1)+museImageExtension(link))
		}
		if encoded := item.Get("b64_json").String(); encoded != "" {
			entry["b64_json"] = encoded
		}
		if len(entry) > 0 {
			data = append(data, entry)
		}
	}
	return data
}

func museImageExtension(link string) string {
	if parsed, err := url.Parse(link); err == nil {
		path := strings.ToLower(parsed.Path)
		for _, extension := range []string{".png", ".jpg", ".jpeg", ".webp"} {
			if strings.HasSuffix(path, extension) {
				return extension
			}
		}
	}
	return ""
}

const museTemporaryFailure = "上游服务暂时不可用，请稍后重试 (upstream service is temporarily unavailable, please retry later)"

func (s *OpenAIGatewayService) recordMuseUpstreamError(c *gin.Context, account *Account, status int, kind, message string) {
	message = sanitizeUpstreamErrorMessage(message)
	setOpsUpstreamError(c, status, message, "")
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		ProxyID: opsUpstreamProxyID(account), ProxyName: opsUpstreamProxyName(account),
		Platform: account.Platform, AccountID: account.ID, AccountName: account.Name,
		UpstreamStatusCode: status, Kind: kind, Message: message,
	})
}

// museUncertainError 用于「上游可能已经接单」的失败：不换渠道也不重试，避免重复生成、重复付费。
func (s *OpenAIGatewayService) museUncertainError(c *gin.Context, account *Account, message string) error {
	s.recordMuseUpstreamError(c, account, 0, "request_error", message)
	MarkResponseCommitted(c)
	writeGrokMediaErrorResponse(c, http.StatusBadGateway, "upstream_error", museTemporaryFailure, "")
	return fmt.Errorf("muse upstream request failed: %s", sanitizeUpstreamErrorMessage(message))
}

func (s *OpenAIGatewayService) handleMuseUpstreamError(ctx context.Context, c *gin.Context, account *Account, resp *http.Response) error {
	body := s.readUpstreamErrorBody(resp)
	message := strings.TrimSpace(grokUpstreamErrorMessage(body))
	if message == "" {
		message = fmt.Sprintf("upstream returned status %d", resp.StatusCode)
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden, http.StatusTooManyRequests, http.StatusServiceUnavailable:
		// 这些状态说明上游没有接单，可以换下一个渠道。
		s.recordMuseUpstreamError(c, account, resp.StatusCode, "failover", message)
		if !account.IsPoolMode() {
			switch resp.StatusCode {
			case http.StatusUnauthorized:
				s.tempUnscheduleGrok(ctx, account, 10*time.Minute, "muse upstream credentials unauthorized")
			case http.StatusPaymentRequired, http.StatusForbidden:
				if resp.StatusCode == http.StatusPaymentRequired || isMuseBalanceError(body, message) {
					s.tempUnscheduleGrok(ctx, account, 10*time.Minute, "muse upstream balance is insufficient")
				}
			}
		}
		return &UpstreamFailoverError{StatusCode: resp.StatusCode, ResponseBody: body, ResponseHeaders: resp.Header.Clone()}
	}
	if resp.StatusCode >= 400 && resp.StatusCode < 500 {
		s.recordMuseUpstreamError(c, account, resp.StatusCode, "http_error", message)
		MarkResponseCommitted(c)
		writeGrokMediaErrorResponse(c, resp.StatusCode, grokMediaErrorType(resp.StatusCode), clientprivacy.Text(message), grokUpstreamErrorCode(body))
		return fmt.Errorf("muse upstream error: %d %s", resp.StatusCode, sanitizeUpstreamErrorMessage(message))
	}
	return s.museUncertainError(c, account, fmt.Sprintf("status %d: %s", resp.StatusCode, message))
}

func isMuseBalanceError(body []byte, message string) bool {
	text := strings.ToLower(grokUpstreamErrorCode(body) + " " + message)
	for _, marker := range []string{"insufficient_user_quota", "insufficient_quota", "insufficient balance", "余额不足", "额度不足"} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

// ErrMuseVideoNotFound 表示上游查不到这个任务。
var ErrMuseVideoNotFound = errors.New("video task not found upstream")

// FetchMuseVideoStatus 查询一次任务状态，不写客户端响应，也不改动账号状态。
func (s *OpenAIGatewayService) FetchMuseVideoStatus(ctx context.Context, account *Account, taskID string) (MuseVideoStatus, error) {
	target, err := s.museURL(account, GrokMediaEndpointVideoStatus, taskID)
	if err != nil {
		return MuseVideoStatus{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	resp, err := s.doMuseRequest(ctx, account, http.MethodGet, target, nil, "application/json")
	if err != nil {
		return MuseVideoStatus{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return MuseVideoStatus{}, err
	}
	if resp.StatusCode == http.StatusNotFound || strings.EqualFold(gjson.GetBytes(body, "code").String(), "task_not_exist") {
		return MuseVideoStatus{}, ErrMuseVideoNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return MuseVideoStatus{}, fmt.Errorf("video status returned %d: %s", resp.StatusCode, truncateString(grokUpstreamErrorMessage(body), 256))
	}
	return parseMuseVideoStatus(body)
}

// MuseVideoAccount 取任务创建时绑定的账号。
// 不走调度：账号被暂停或限流时，已经生成的视频也必须能查到、能下载。
func (s *OpenAIGatewayService) MuseVideoAccount(ctx context.Context, groupID *int64, taskID string, userID, apiKeyID int64) (*Account, error) {
	accountID, err := s.ResolveGrokMediaVideoRequestAccount(ctx, groupID, taskID, userID, apiKeyID)
	if err != nil {
		return nil, err
	}
	if accountID <= 0 {
		return nil, ErrMuseVideoNotFound
	}
	account, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil {
		return nil, err
	}
	if account == nil || account.Platform != PlatformGrok {
		return nil, ErrMuseVideoNotFound
	}
	return account, nil
}

// MuseVideoDownloadURL 返回独立下载域名的签名链接；没有配置下载域名时返回空。
func (s *OpenAIGatewayService) MuseVideoDownloadURL(taskID string, status MuseVideoStatus) string {
	if status.VideoURL == "" || !s.mediaDownloadActive() {
		return ""
	}
	return s.signedMediaDownloadURL(status.VideoURL, museVideoFileName(taskID))
}

func museVideoFileName(taskID string) string {
	name := strings.Map(func(r rune) rune {
		if r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			return r
		}
		return -1
	}, taskID)
	if name == "" {
		name = "video"
	}
	return name + ".mp4"
}

// StreamMuseVideo 经网关把成片传给客户端，支持断点续传。只在没有配置下载域名时使用。
func (s *OpenAIGatewayService) StreamMuseVideo(ctx context.Context, c *gin.Context, account *Account, taskID string, status MuseVideoStatus) error {
	resp, err := s.openMuseVideo(ctx, c, account, taskID, status)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		return fmt.Errorf("video download returned status %d", resp.StatusCode)
	}
	resp.Header.Set("Content-Disposition", `attachment; filename="`+museVideoFileName(taskID)+`"`)
	return writeGrokMediaContentResponse(c, resp)
}

func (s *OpenAIGatewayService) openMuseVideo(ctx context.Context, c *gin.Context, account *Account, taskID string, status MuseVideoStatus) (*http.Response, error) {
	link := status.VideoURL
	if link == "" {
		target, err := s.museURL(account, GrokMediaEndpointVideoContent, taskID)
		if err != nil {
			return nil, err
		}
		resp, err := s.doMuseRequest(ctx, account, http.MethodGet, target, nil, "*/*")
		if err != nil {
			return nil, err
		}
		if resp.StatusCode < 300 || resp.StatusCode >= 400 {
			return resp, nil
		}
		location, err := resp.Location()
		_ = resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("video download redirect: %w", err)
		}
		link = location.String()
	}
	// 链接来自上游响应，只允许访问公网地址，也不带上游密钥。
	link, err := s.validateOutboundURL(link)
	if err != nil {
		return nil, fmt.Errorf("invalid video url: %w", err)
	}
	if err := rejectPrivateImageHost(link); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(WithHTTPUpstreamPublicHostsOnly(ctx), http.MethodGet, link, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "*/*")
	if byteRange := strings.TrimSpace(c.GetHeader("Range")); byteRange != "" {
		req.Header.Set("Range", byteRange)
	}
	return s.httpUpstream.Do(req, museProxyURL(account), account.ID, account.Concurrency)
}

// KeepAlive 续期一次预留，供处理函数返回后仍在等待异步结果的任务使用。
func (r *InflightReservation) KeepAlive(ctx context.Context) {
	if r == nil || r.refs.Load() <= 0 {
		return
	}
	if renewer, ok := r.cache.(InflightBalanceReservationRenewer); ok && renewer != nil {
		ctx, cancel := context.WithTimeout(ctx, inflightReservationRenewTimeout)
		defer cancel()
		_, _ = renewer.RenewInflightBalance(ctx, r.userID, r.requestID, r.ttl)
	}
}
