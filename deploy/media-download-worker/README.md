# 成片下载服务

跑在 Cloudflare Worker 上。网关把上游的图片 / 视频链接加密后交给客户，客户从这里下载，流量不经过网关，也看不到上游地址。

## 部署

1. 把 `wrangler.toml` 里的 `dl.example.com` 换成实际下载域名（域名要在同一个 Cloudflare 账号里）。
2. 生成密钥并写入 Worker：

   ```bash
   openssl rand -hex 32
   npx wrangler secret put MEDIA_DOWNLOAD_SECRET
   npx wrangler deploy
   ```

3. 在网关设置 `GATEWAY_MEDIA_DOWNLOAD_BASE_URL`（下载域名）和 `GATEWAY_MEDIA_DOWNLOAD_SECRET`（同一个密钥），重启网关。

停用时删掉网关的这两个变量即可，视频会改回经网关下载。

## 测试

```bash
npm test
```

链接格式由 `backend/internal/service/media_download_link.go` 生成，改格式要两边一起改。验证两边一致：

```bash
(cd ../../backend && GATEWAY_LINK_FILE="$PWD/link.txt" go test -tags unit -run TestMediaDownloadLink ./internal/service/)
GATEWAY_LINK="$(cat ../../backend/link.txt)" npm test
```
