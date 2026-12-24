# Muse 2.0 视频和图片接口

| 模型 | 用途 | 输出 |
|---|---|---|
| `muse-video-2.0` | 文字、图片、视频生成视频 | MP4，720p，4–30 秒，带声音 |
| `muse-image-2.0` | 生成图片、按参考图改图 | 约 2K（16:9 为 2048×1152） |

- **接口地址：** `https://birdapi.up.railway.app/v1`
- **鉴权：** 请求头 `Authorization: Bearer <你的 API Key>`。Key 要建在支持这两个模型的分组下。
- **计费：** 视频按秒，图片按张，单价见分组说明。生成失败不收费。

下面的命令都用到这两个变量，先设置好：

```bash
export BASE_URL="https://birdapi.up.railway.app/v1"
export API_KEY="sk-..."
```

> 命令适用于 macOS 和 Linux。在 Windows 命令行里直接写中文，提示词可能变成乱码，导致生成失败，建议用下面的 Python 示例。

## 生成视频

生成视频要一两分钟，所以分三步：**提交任务 → 查询进度 → 下载**。

### 完整示例（Python）

```python
import os, time, requests

BASE_URL = "https://birdapi.up.railway.app/v1"
HEADERS = {"Authorization": f"Bearer {os.environ['API_KEY']}"}

# 1. 提交任务
r = requests.post(f"{BASE_URL}/videos", headers=HEADERS, timeout=60, json={
    "model": "muse-video-2.0",
    "prompt": "清晨，一艘红帆船驶向远处的灯塔，镜头贴着水面跟拍",
    "seconds": "4",
    "aspect_ratio": "16:9",
})
r.raise_for_status()
task_id = r.json()["id"]
print("任务号", task_id)

# 2. 每 5 秒查一次，直到完成或失败
while True:
    time.sleep(5)
    r = requests.get(f"{BASE_URL}/videos/{task_id}", headers=HEADERS, timeout=60)
    if r.status_code >= 500:
        continue  # 临时查不到，稍后再查，不要重新提交
    r.raise_for_status()
    task = r.json()
    print(task["status"], task["progress"], "%")
    if task["status"] == "failed":
        raise SystemExit(task["error"]["message"])
    if task["status"] == "completed":
        break

# 3. 下载
video = requests.get(task["video_url"], timeout=300)
video.raise_for_status()
with open("video.mp4", "wb") as f:
    f.write(video.content)
print("已保存 video.mp4")
```

### 1. 提交任务

`POST /videos`

```bash
curl "$BASE_URL/videos" \
  -H "Authorization: Bearer $API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "muse-video-2.0",
    "prompt": "清晨，一艘红帆船驶向远处的灯塔，镜头贴着水面跟拍",
    "seconds": "8",
    "aspect_ratio": "16:9"
  }'
```

```json
{"id": "task_xxx", "task_id": "task_xxx", "object": "video", "model": "muse-video-2.0",
 "status": "queued", "progress": 0, "seconds": "8", "created_at": 1798000000}
```

保存 `id`，后面查询和下载都要用。

> 提交时遇到超时或 502，任务可能已经开始生成。重新提交会再生成一条，并再收一次费。

### 2. 查询进度

`GET /videos/{id}`，建议每 5 秒查一次。

```bash
curl "$BASE_URL/videos/task_xxx" -H "Authorization: Bearer $API_KEY"
```

```json
{"id": "task_xxx", "status": "completed", "progress": 100, "seconds": "8", "video_url": "https://..."}
```

| `status` | 含义 | 怎么做 |
|---|---|---|
| `queued` | 排队中 | 继续查 |
| `in_progress` | 生成中，进度看 `progress` | 继续查 |
| `completed` | 完成 | 用 `video_url` 下载 |
| `failed` | 失败，不收费 | 原因看 `error.message`，修改后重新提交 |

### 3. 下载

直接打开 `video_url` 就能播放或下载。也可以用任务号下载：

```bash
curl -L "$BASE_URL/videos/task_xxx/content" -H "Authorization: Bearer $API_KEY" -o video.mp4
```

`-L` 不能省，这个地址会跳转到下载链接。

任务号和下载链接的有效期都是 24 小时，请及时下载保存。查询和下载必须用提交任务时的同一个 Key。

## 用图片、视频、声音做参考

素材有三种传法：

- **公网链接**（推荐）：`https://` 开头，不用登录就能打开。
- **直接上传文件**：用 `multipart/form-data`，见下面第一个例子。
- **Data URI**：`data:image/png;base64,...`，适合小图。

上传文件或用 Data URI 时，整个请求不能超过 20 MB，大文件请用链接。

### 让一张本地图片动起来

```bash
curl "$BASE_URL/videos" \
  -H "Authorization: Bearer $API_KEY" \
  -F model=muse-video-2.0 \
  -F prompt="镜头缓慢向前推进，光影轻轻变化" \
  -F first_frame=@./first.png \
  -F seconds=4 \
  -F aspect_ratio=16:9
```

### 指定开头和结尾画面

```json
{
  "model": "muse-video-2.0",
  "prompt": "船的位置不变，天空从晨雾逐渐变成晚霞",
  "first_frame": "https://example.com/morning.png",
  "last_frame": "https://example.com/sunset.png",
  "seconds": "8"
}
```

### 同时参考图片、视频和声音

在提示词里用 `@Image1`、`@Video1`、`@Audio1` 指代素材。每类各自从 1 开始编号，和数组里的顺序一致。

```json
{
  "model": "muse-video-2.0",
  "prompt": "保留 @Image1 的红帆船，模仿 @Video1 的运镜，按 @Audio1 的节奏切换远近景",
  "reference_images": ["https://example.com/boat.png"],
  "reference_videos": ["https://example.com/camera.mp4"],
  "reference_audios": ["https://example.com/music.mp3"],
  "seconds": "12",
  "aspect_ratio": "21:9"
}
```

### 续写一段视频

```json
{
  "model": "muse-video-2.0",
  "previous_video": "https://example.com/part1.mp4",
  "prompt": "接着上一段，帆船缓缓驶入港湾，镜头升高",
  "seconds": "6"
}
```

## 视频参数

只有 `model` 和 `prompt` 必填。

| 参数 | 类型 | 说明 |
|---|---|---|
| `prompt` | 字符串 | 画面、动作、声音和镜头 |
| `seconds` | 字符串或整数 | 4–30 的整数，默认 `4`。也可以写成 `duration` |
| `aspect_ratio` | 字符串 | `16:9` `9:16` `1:1` `4:3` `3:4` `21:9`。也可以用 `size` 传像素，如 `1280x720` |
| `first_frame` | 素材 | 第一帧图片 |
| `last_frame` | 素材 | 最后一帧图片 |
| `reference_images` | 素材数组 | 参考图，连同首尾帧最多 20 张 |
| `reference_videos` | 素材数组 | 参考视频，最多 5 段 |
| `reference_audios` | 素材数组 | 参考音频，最多 5 段 |
| `previous_video` | 素材 | 要续写的视频，只能传 1 段 |
| `negative_prompt` | 字符串 | 不想出现的内容 |
| `mute_voice` | 布尔 | `true` 去掉人物说话声，保留环境音和音乐；默认 `false` |
| `camera_motion` | 字符串 | 运镜，如 `zoom_in` `orbit` `pan_left` `static` `tracking_shot` |
| `style_preset` | 字符串 | 画风，如 `cinematic_realistic` `2d_anime`；`none` 表示不用预设 |
| `custom_style` | 字符串 | 用文字描述画风，可以和 `style_preset` 一起用 |
| `skill_preset` | 字符串或数组 | 转场和镜头技法，如 `match_cut` `whip_pan` |
| `custom_skill` | 字符串 | 用文字描述运镜、分镜或转场 |
| `prompt_policy` | 字符串 | `preserve_intent`（默认）、`strict` 或 `creative_adaptation` |
| `seed` | 整数 | 随机种子 |

清晰度固定 720p（16:9 为 1280×720），不能调整，每次生成 1 条。传了表里没有的参数会返回 400。

## 生成图片

`POST /images/generations`，一般几十秒内直接返回结果，不用查询。客户端超时建议设为 3 分钟以上。

```bash
curl "$BASE_URL/images/generations" \
  -H "Authorization: Bearer $API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "muse-image-2.0",
    "prompt": "湖面上停着一艘红帆船，远处是白色灯塔，清晨薄雾",
    "aspect_ratio": "16:9"
  }'
```

```json
{"created": 1798000000, "data": [{"url": "https://..."}]}
```

图片链接 24 小时内有效，请及时保存。

### 按参考图生成

图片有公网链接时，用 `images` 传，最多 10 张：

```json
{
  "model": "muse-image-2.0",
  "prompt": "保留第一张图的船，放到第二张图的海湾里",
  "images": ["https://example.com/boat.png", "https://example.com/bay.png"]
}
```

本地图片用 `POST /images/edits` 上传，多张图就重复写 `image[]`：

```bash
curl "$BASE_URL/images/edits" \
  -H "Authorization: Bearer $API_KEY" \
  -F model=muse-image-2.0 \
  -F prompt="保持主体不变，把背景换成傍晚的海边" \
  -F "image[]=@./first.png"
```

### 图片参数

只有 `model` 和 `prompt` 必填。

| 参数 | 类型 | 说明 |
|---|---|---|
| `prompt` | 字符串 | 画面描述或修改要求 |
| `n` | 整数 | 1–4 张，默认 1；按实际返回的张数收费 |
| `aspect_ratio` | 字符串 | `1:1` `16:9` `9:16` `4:3` `3:4` `3:2` `2:3`。也可以用 `size` 传像素，如 `1024x1024` |
| `images` | 素材数组 | 参考图，最多 10 张 |
| `style` | 字符串 | 如 `photorealistic` `anime` `cinematic` `3d` `vivid` `natural` |
| `negative_prompt` | 字符串 | 不想出现的内容 |
| `output_format` | 字符串 | `webp` `png` `jpeg` |
| `response_format` | 字符串 | `url`（默认）或 `b64_json` |
| `seed` | 整数 | 随机种子 |

不支持 `mask` 局部重绘、透明背景、流式返回和 `async`。

## 报错

```json
{"error": {"type": "invalid_request_error", "message": "seconds 必须是 4 到 30 的整数 (seconds must be an integer from 4 to 30)"}}
```

| 状态码 | 含义 | 怎么做 |
|---|---|---|
| 400 | 参数不对 | 按 `message` 修改 |
| 401 | Key 不对 | 检查 Key 和 `Authorization` 请求头 |
| 403 | 余额不足，或 Key 没有权限 | 充值，或检查 Key 所在的分组 |
| 404 | 任务不存在或超过 24 小时；也可能是 Key 所在分组不支持这个模型 | 检查任务号，并确认用的是提交时的 Key |
| 409 | 视频还没生成完就下载 | 等状态变成 `completed` |
| 413 | 请求超过 20 MB | 大文件改用链接 |
| 429 | 请求太频繁，或 Key 的额度用完 | 稍后重试，或调高 Key 的额度 |
| 502 / 503 | 服务暂时不可用 | 查询和下载可以直接重试；提交前先看上面的提醒。提示 `No eligible Grok media accounts` 时，检查 Key 所在的分组 |
