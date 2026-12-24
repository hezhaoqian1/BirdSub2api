# Muse 2.0 图片 / 视频接口

模型：`muse-image-2.0`（图片）、`muse-video-2.0`（视频，固定 720p）。这两个模型只能用下面的接口，不能用于聊天接口。

```bash
export BASE_URL="https://你的站点/v1"
export API_KEY="sk-..."
```

## 生成视频

提交任务，立刻返回任务号：

```bash
curl "$BASE_URL/videos" \
  -H "Authorization: Bearer $API_KEY" -H "Content-Type: application/json" \
  -d '{
    "model": "muse-video-2.0",
    "prompt": "清晨的湖面上，一只纸船慢慢漂远",
    "seconds": "8",
    "aspect_ratio": "16:9"
  }'
```

```json
{"id":"task_xxx","task_id":"task_xxx","object":"video","model":"muse-video-2.0","status":"queued","progress":0,"seconds":"8","created_at":1798000000}
```

每 5–10 秒查一次，直到 `completed` 或 `failed`：

```bash
curl "$BASE_URL/videos/task_xxx" -H "Authorization: Bearer $API_KEY"
```

```json
{"id":"task_xxx","status":"completed","progress":100,"seconds":"8","video_url":"https://..."}
```

下载（`-L` 不能省，链接可能会跳转）：

```bash
curl -L "$BASE_URL/videos/task_xxx/content" -H "Authorization: Bearer $API_KEY" -o video.mp4
```

- 提交、查询、下载要用同一个 Key。任务号 24 小时内有效，请及时下载保存。
- 状态有四种：`queued` 排队、`in_progress` 生成中、`completed` 完成、`failed` 失败。失败不收费，原因在 `error.message`。
- 提交遇到超时或 502 时，任务可能已经开始，重新提交会生成第二条。

| 参数 | 说明 |
|---|---|
| `prompt` | 必填 |
| `seconds` | 4–30 的整数，默认 4；也可以写 `duration` |
| `aspect_ratio` | `16:9` `9:16` `1:1` `4:3` `3:4` `21:9`；也可以用 `size` 传像素，如 `1280x720` |
| `first_frame` / `last_frame` | 首帧 / 尾帧图片 |
| `reference_images` | 参考图数组，连首尾帧一共最多 20 张 |
| `reference_videos` / `reference_audios` | 参考视频 / 音频数组，各最多 5 个 |
| `previous_video` | 要续写的上一段视频 |
| `negative_prompt` | 不想出现的内容 |
| `camera_motion` | 运镜 |
| `style_preset` / `custom_style` | 预设风格 / 自定义风格 |
| `skill_preset` / `custom_skill` | 预设技法 / 自定义技法 |
| `mute_voice` | `true` 时不生成人声 |
| `seed` | 随机种子 |
| `prompt_policy` | 提示词处理方式 |

素材请用公网能访问的 `https` 链接。小图也可以用 `data:image/png;base64,...`，或用 `multipart/form-data` 直接上传，整个请求不能超过 20 MB。

## 生成图片

直接返回结果，不用查询：

```bash
curl "$BASE_URL/images/generations" \
  -H "Authorization: Bearer $API_KEY" -H "Content-Type: application/json" \
  -d '{"model":"muse-image-2.0","prompt":"白色桌面上的一个红苹果","n":1,"aspect_ratio":"1:1"}'
```

```json
{"created":1798000000,"data":[{"url":"https://..."}]}
```

| 参数 | 说明 |
|---|---|
| `prompt` | 必填 |
| `n` | 1–4，默认 1，按实际返回张数收费 |
| `aspect_ratio` | `1:1` `16:9` `9:16` `4:3` `3:4` `3:2` `2:3`；也可以用 `size` 传像素 |
| `images` | 参考图数组，最多 10 张 |
| `output_format` | `webp` `png` `jpeg` |
| `response_format` | `url` 或 `b64_json` |

改图用 `POST /images/edits`，写法和 OpenAI 一样（`-F image=@a.png`）。不支持 `mask`、透明背景和流式返回。图片链接会过期，请及时保存。

---

## 站点配置（管理员）

1. 新建 **Grok 平台、API Key 类型** 的账号，Base URL 填上游地址（带 `/v1`），模型映射里写上 `muse-image-2.0` 和 `muse-video-2.0`。没有这样的账号时，这套功能不起作用。
2. 建一个单独的 Grok 分组放这个账号，打开「允许图片生成」。不要和普通 Grok 账号混在一个分组。
3. 在分组里填价格：视频填 `muse-video-2.0` 的 720p 每秒价格，图片 1K / 2K / 4K 三档都填同一个每张价格。没填时会按代码里的默认价收费。
4. 账号的「测试」按钮只检查 Key 和模型列表，不会生成内容，也不花钱。

**扣费**：视频完成后按提交的秒数扣一次。网关会在后台盯着任务，客户不来查询也会扣；任务没结束前，这笔钱会从可用余额里先占住。网关重启会让后台盯任务中断，之后由客户查询或下载时补扣。

**下载不走网关**：视频大，经网关转发会挤占其他接口的带宽，正式对外前应部署 [`deploy/media-download-worker`](../deploy/media-download-worker/README.md)，再配置：

| 环境变量 | 说明 |
|---|---|
| `GATEWAY_MEDIA_DOWNLOAD_BASE_URL` | 下载域名，如 `https://dl.example.com` |
| `GATEWAY_MEDIA_DOWNLOAD_SECRET` | 至少 32 位的随机密钥，和 Worker 里的一致 |
| `GATEWAY_MEDIA_DOWNLOAD_LINK_TTL_HOURS` | 链接有效小时数 |

没配置时，视频经网关下载；图片链接会原样返回上游地址，客户能看到上游域名。
