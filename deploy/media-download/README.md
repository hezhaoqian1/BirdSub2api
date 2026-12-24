# 成片下载程序

跑在网关以外的服务器上。网关把上游的图片 / 视频链接加密后交给客户，客户从这里下载，流量不经过网关，也看不到上游地址。

代码在 `backend/cmd/media-download`，加密格式和网关共用 `backend/internal/pkg/medialink`，改格式时两边要一起更新。

## 部署

服务器上要有 Caddy，下载域名的 A 记录指向这台服务器。

```bash
cd backend
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o media-download ./cmd/media-download
```

1. 程序放到 `/usr/local/bin/media-download`，`media-download.service` 放到 `/etc/systemd/system/`。
2. 写 `/etc/media-download.env`（权限 600）：

   ```bash
   MEDIA_DOWNLOAD_SECRET=至少 32 位的随机密钥
   MEDIA_DOWNLOAD_MAX_MBPS=100
   ```

   `MAX_MBPS` 是所有下载加起来的上限，和其他服务共用一台机器时要留出余量。
3. `systemctl enable --now media-download`
4. 把 `media-download.caddy` 里的域名改成实际域名，放到 `/etc/caddy/`，在 Caddyfile 顶层加 `import /etc/caddy/media-download.caddy`，然后 `caddy validate`、`systemctl reload caddy`。
5. 在网关设置 `GATEWAY_MEDIA_DOWNLOAD_BASE_URL`（下载域名，带 `https://`）和 `GATEWAY_MEDIA_DOWNLOAD_SECRET`（同一个密钥），重启网关。

停用时删掉网关的这两个变量并重启，视频会改回经网关下载。

## 检查

```bash
curl https://下载域名/health        # 返回 ok
journalctl -u media-download -n 50  # 只记录失败的下载
```
