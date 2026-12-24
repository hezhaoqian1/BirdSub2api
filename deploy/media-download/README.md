# 成片下载服务

网关把上游的图片 / 视频链接加密后交给客户，客户从这里下载，流量不经过网关，也看不到上游地址。

代码在 `backend/cmd/media-download`，加密格式和网关共用 `backend/internal/pkg/medialink`，改格式时两边要一起更新。

## 部署（Railway）

作为单独的服务部署，不要和网关放在同一个容器里。

1. 编译，程序直接生成到本目录：

   ```bash
   cd backend
   CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o ../deploy/media-download/media-download ./cmd/media-download
   ```

2. 新建服务 `media-download`，健康检查路径 `/health`，地区和网关相同，变量如下：

   | 变量 | 值 |
   |---|---|
   | `MEDIA_DOWNLOAD_SECRET` | 至少 32 位的随机密钥 |
   | `MEDIA_DOWNLOAD_LISTEN` | `0.0.0.0:8080` |
   | `PORT` | `8080` |
   | `MEDIA_DOWNLOAD_MAX_MBPS` | 所有下载加起来的带宽上限，默认 `100` |

3. 上传（程序在 `.gitignore` 里，所以要加 `--no-gitignore`）：

   ```bash
   railway up deploy/media-download --path-as-root --no-gitignore -p <项目> -e production -s media-download --detach
   ```

4. 绑定下载域名（目标端口 8080），按提示加 CNAME 和 `_railway-verify` TXT。用 Cloudflare 解析时要关掉代理（灰色云朵）。
5. 在网关设置 `GATEWAY_MEDIA_DOWNLOAD_BASE_URL`（下载域名，带 `https://`）和 `GATEWAY_MEDIA_DOWNLOAD_SECRET`（同一个密钥），重启网关。

停用时删掉网关的这两个变量并重启，视频会改回经网关下载。

程序是单个静态文件，也可以跑在别的服务器上，前面放一个反向代理即可。先从那台服务器实测取上游文件的速度，线路不好的话会很慢。

## 检查

```bash
curl https://下载域名/health   # 返回 ok
```

日志只记录失败的下载。
