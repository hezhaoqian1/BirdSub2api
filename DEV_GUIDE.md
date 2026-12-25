# 开发指南

给在这个仓库写代码的人和 AI 助手看：怎么在本地跑起来、怎么测试、怎么提交，以及已经踩过的坑。

> 仓库是公开的。密钥、服务器 IP、上游渠道的名称和域名都不要写进代码、文档、提交说明或 PR。

| 项目 | 说明 |
|---|---|
| 仓库 | [hezhaoqian1/BirdSub2api](https://github.com/hezhaoqian1/BirdSub2api)，主分支 `main` |
| 上游 | [Wei-Shaw/sub2api](https://github.com/Wei-Shaw/sub2api) |
| 后端 | Go 1.27.5，Gin + Ent，代码在 `backend/` |
| 前端 | Vue 3 + TypeScript，用 **pnpm 9**，代码在 `frontend/` |
| 依赖服务 | PostgreSQL、Redis，本地用 Docker 启动 |

## 本地运行

需要先装 Go、Node.js 24 和 Docker Desktop。本机 Go 版本低一点没关系，会自动下载 `go.mod` 指定的版本。下面是 PowerShell 命令。

**1. 启动数据库**

```powershell
docker run -d --name sub2api-pg -p 127.0.0.1:5432:5432 -e POSTGRES_USER=sub2api -e POSTGRES_PASSWORD=sub2api -e POSTGRES_DB=sub2api postgres:18.1-alpine3.23
docker run -d --name sub2api-redis -p 127.0.0.1:6379:6379 redis:8.4-alpine
do { Start-Sleep 1; docker exec sub2api-pg pg_isready -U sub2api -h 127.0.0.1 } until ($LASTEXITCODE -eq 0)
```

最后一行会等到数据库可以连接。太早启动后端，它会报 `database connection failed` 并退出。

提示端口被占用时，换一个左边的端口，并同步修改下一步的 `DATABASE_PORT` 或 `REDIS_PORT`。以后再开机，用 `docker start sub2api-pg sub2api-redis`。

**2. 启动后端**（<http://127.0.0.1:8080>）

第一次启动会自动建表并创建管理员：

```powershell
cd backend
$env:AUTO_SETUP='true'; $env:SERVER_MODE='debug'
$env:DATABASE_HOST='127.0.0.1'; $env:DATABASE_PORT='5432'; $env:DATABASE_USER='sub2api'; $env:DATABASE_PASSWORD='sub2api'; $env:DATABASE_DBNAME='sub2api'
$env:REDIS_HOST='127.0.0.1'; $env:REDIS_PORT='6379'
$env:ADMIN_EMAIL='admin@example.com'; $env:ADMIN_PASSWORD='admin12345'
go run ./cmd/server
```

第一次编译要几分钟，之后很快。配置会写到 `backend/config.yaml`，之后直接 `go run ./cmd/server`。想从头再来，删掉 `backend/config.yaml`、`backend/.installed` 和两个容器。

**3. 启动前端**（<http://127.0.0.1:3000>）

```powershell
cd frontend
npx --yes pnpm@9 install --frozen-lockfile
npx --yes pnpm@9 dev
```

前端会把 `/api` 和 `/v1` 转给 8080 端口。后端用了别的端口时，先设置 `$env:VITE_DEV_PROXY_TARGET='http://127.0.0.1:端口'`。

## 改完代码还要做什么

| 改了什么 | 还要做 |
|---|---|
| `backend/ent/schema/` | 在 `backend` 运行 `go generate ./ent`，生成的文件一起提交 |
| 服务的构造函数或依赖关系 | 在 `backend` 运行 `go generate ./cmd/server`，更新 `wire_gen.go` |
| 数据库结构 | 在 `backend/migrations/` 新建下一个编号的 SQL。**已经执行过的迁移文件不能再改**，规则见[迁移说明](backend/migrations/README.md) |
| Go 接口增加了方法 | 给测试里实现这个接口的 stub / mock 补上同名方法 |
| `frontend/package.json` | 用 pnpm 9 重新安装，一起提交 `pnpm-lock.yaml` |
| 界面文字 | 中英文语言文件都要改，用 `pnpm run check:i18n` 检查 |
| 新增模型 | 路由、计费、前端白名单要一起改，见[模型接入说明](docs/model-support.md)。没有价格的模型会按 $0 计费 |
| 请求转发、流式输出、后台任务、内存缓存 | 先看[资源安全规则](docs/agent-resource-safety.md) |
| `docs/` 下新建文件 | `docs/` 默认被 Git 忽略，要用 `git add -f` |
| Go 版本 | 见下面的[升级 Go](#升级-go) |

## 测试和检查

| 检查 | 在哪运行 | 命令 |
|---|---|---|
| 后端单元测试 | `backend` | `go test -tags=unit ./...` |
| 后端集成测试（要开着 Docker） | `backend` | `go test -tags=integration ./...` |
| 后端代码检查 | `backend` | `golangci-lint run ./...` |
| 前端测试 | `frontend` | `npx --yes pnpm@9 test:run` |
| 前端类型和代码检查 | `frontend` | `npx --yes pnpm@9 typecheck`、`npx --yes pnpm@9 lint:check` |

- 写代码时先跑相关的包，例如 `go test -tags=unit ./internal/service -run Muse`；提交前再跑全部。
- `golangci-lint` 用和 CI 一样的版本：`go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.14.0`。
- Windows 没有 `make`，直接用表里的命令。
- 在 Windows 跑全部后端测试时，`PATH` 里要有 Git 的 `usr\bin`（备份测试要用 `sh`）。内存不够时加 `-p 1`。

**最慢的包可以拆开跑。** `internal/service` 整包约 6 分钟，在 Git Bash 里拆成 6 组同时跑约 4 分钟，测试一个不少：

```bash
cd backend
go test -c -tags unit -o /tmp/svc.test.exe ./internal/service && cd internal/service
for p in '^Test[A-C]' '^Test[D-G]' '^Test[H-O]' '^Test[P-R]' '^Test[S-Z]' '^Test[^A-Z]|^(Example|Fuzz)'; do
  ( /tmp/svc.test.exe -test.run "$p" > "/tmp/svc-$(echo "$p" | tr -dc 'A-Za-z').log" 2>&1; echo "$p 退出码 $?" ) &
done; wait
```

退出码都是 0 才算通过，失败时看 `/tmp/svc-*.log`。

## 提交和上线

1. 从最新的 `main` 开一个独立目录，不同任务互不影响：

   ```bash
   git fetch origin
   git worktree add ../BirdSub2Api-xxx -b feat/xxx origin/main
   ```

2. 改代码、跑测试，提交并推送，然后开 PR。
3. 等 CI 跑完再合并。`main` 没有强制检查，要自己确认结果。
4. 合并后删掉目录和分支：`git worktree remove ../BirdSub2Api-xxx`。

**合并不等于上线。** 网关部署在 Railway，不会自动部署，要手动触发。部署后先[检查出口 IP](docs/railway-egress-ip-check.md)，再看线上报错。

### CI 检查了什么

| 检查 | 内容 | 失败时 |
|---|---|---|
| `test` | 后端单元测试和集成测试 | 必须修 |
| `golangci-lint` | 后端代码检查 | 必须修 |
| `frontend` | 前端代码检查、类型检查和关键测试；**不是全部前端测试** | 必须修 |
| `backend-security` | Go 依赖漏洞 | 升级依赖或 Go |
| `frontend-security` | 前端依赖漏洞 | 先看 `main` 是否也失败。依赖新公布漏洞时，没改前端也会失败 |
| `relay`、`release-helpers` | 运维脚本和发布脚本 | 必须修 |
| `shell` | 部署脚本，在 macOS 上跑 | 显示 `cancelled` 是 GitHub 没有空闲机器，重跑即可；显示 `failure` 才是脚本有问题 |

### 升级 Go

下面几处要一起改：

- `backend/go.mod`
- 三个 CI 文件里的版本检查：`backend-ci.yml`（两处）、`security-scan.yml`、`release.yml`
- 三个镜像文件：`Dockerfile`、`deploy/Dockerfile`、`backend/Dockerfile`。**漏改时 CI 不会报错**，到构建镜像时才失败

### 同步上游

仓库没有配置 `upstream`，直接按地址拉取。同样走独立目录和 PR，不要直接推 `main`：

```bash
git fetch https://github.com/Wei-Shaw/sub2api.git main:refs/remotes/upstream/main --tags
git worktree add ../BirdSub2Api-sync -b sync/upstream-vX.Y.Z origin/main
cd ../BirdSub2Api-sync && git merge upstream/main
```

容易出错的地方：

- 上游经常会加上我们已经做过的功能。留一份，别让同一个模型或价格出现两次。
- 国产模型价格以我们的人民币价格卡为准。
- `wire_gen.go` 冲突时，先合并两边的依赖，再运行 `go generate ./cmd/server`。
- 合并后跑完整测试，并看一遍新增的迁移文件。

## 常见坑

**Windows**

- **`pnpm install` 报 `EPERM`：** 以前用 npm 装过。删掉 `frontend/node_modules` 再用 pnpm 装。
- **bcrypt 之类带 `$` 的内容被改坏：** PowerShell 双引号会把 `$2a` 当成变量。用单引号，或写进文件再执行。
- **Docker 报 `mount path must be absolute`：** Git Bash 会改写 `/var/...` 这种路径。在命令前加 `MSYS_NO_PATHCONV=1`，或改用 PowerShell。
- **curl 发出去的中文变成乱码：** 把 JSON 存成 UTF-8 文件，用 `--data-binary @文件名` 发送。
- **C 盘空间越来越少：** Go 编译缓存会涨到几十 GB。用 `go clean -cache` 清理，下次编译会慢一些；也可以用 `go env -w GOCACHE=E:\go-build` 换到别的盘。
- **容器里访问不了外网：** `deploy/docker-compose.dev.yml` 默认走本机 7897 端口的代理。端口不同时设置 `SUB2API_DEV_HTTP_PROXY`、`SUB2API_DEV_HTTPS_PROXY` 和 `SUB2API_DEV_ALL_PROXY`，地址用 `host.docker.internal`。

**账号配置**

- **后台测试正常，客户调用却提示没有可用账号：** 多半是模型映射被改坏了。批量修改时同时选中不同平台的账号，会互相覆盖映射。补回缺少的映射即可；以后批量修改每次只选一个平台。

## 目录

```
backend/
  cmd/server/           主程序
  cmd/media-download/   独立的成片下载服务
  ent/schema/           数据表定义，ent/ 下其余是生成的代码
  internal/handler/     接收请求
  internal/service/     业务逻辑：调度、转发、计费
  internal/repository/  读写数据库和 Redis；service 不能直接引用它
  internal/server/      路由和中间件
  migrations/           数据库迁移
frontend/src/
  api/  components/  views/  stores/  i18n/
deploy/                 部署文件和运维手册
docs/                   专题文档
```

## 专题文档

| 想做什么 | 看哪份 |
|---|---|
| 接入新模型 | [模型接入说明](docs/model-support.md) |
| 查国产模型定价 | [Kimi](docs/KIMI_PRICING.md)、[GLM / MiniMax](docs/GLM_MINIMAX_PRICING.md)、[Qwen / MiMo / 混元](docs/QWEN_MIMO_HUNYUAN_PRICING.md) |
| 用一个 Key 调多个平台 | [组合分组](docs/COMPOSITE_GROUPS.md) |
| Claude 缓存和签名处理 | [自动缓存断点与签名整流](docs/claude-cache-and-signature-rectifier.md) |
| 首字慢、自动换号 | [首字超时与换号](docs/ttft-chat-completions-first-output-timeout.md) |
| Muse 视频 | [客户调用说明](docs/muse-media-api.md)、[站点配置](docs/muse-media-admin.md)、[下载服务](deploy/media-download/README.md) |
| 渠道出错或变慢，优先级怎么调 | [渠道故障诊断推送](docs/channel-incident-alerts.md) |
| 企业微信告警 | [告警说明](docs/wecom-alerts.md) |
| 用量统计变慢 | [小时汇总](docs/admin-usage-rollup.md) |
| 每月迁移 Railway | [迁移手册](deploy/railway-migration/README.md) |
| 所有模型一起变慢 | [检查出口 IP](docs/railway-egress-ip-check.md) |
