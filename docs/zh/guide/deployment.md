# 部署

## 运行模式

Herald 使用统一二进制 `heraldd`，通过子命令区分运行模式：

```bash
heraldd serve    # 调度器模式（API + Queue + 本地 Worker）
heraldd worker   # 远程 Worker 模式（从共享 Queue 消费）
```

## 单机部署

单机模式使用 `memory` 队列，所有 Worker 在同一进程内运行。
请显式声明 `queue.type: memory`——这是开发选项（设计 §2.5）；`queue.type` 缺省时默认 `redis`（多副本形态）。

```bash
# 构建
make build

# 启动
./bin/heraldd serve --config config.yaml
```

配置示例：

```yaml
server:
  addr: ":8080"
  timeout: 30s

queue:
  type: memory
  workers: 0    # 自动：CPU核心数*2+1

providers:
  telegram:
    type: telegram
    enabled: true
    config:
      token: "$TELEGRAM_BOT_TOKEN"
      chat_id: "$TELEGRAM_CHAT_ID"
```

## 分布式部署

分布式模式使用 `redis` 队列，调度器和 Worker 可以独立部署。
`queue.type` 缺省时默认 `redis`（设计 §2.5），此时 `queue.redis.addr` 必填——缺失会直接拒起，不会静默回落单机队列。

### 调度器节点

```bash
./bin/heraldd serve --config scheduler.yaml
```

配置示例（scheduler.yaml）：

```yaml
server:
  addr: ":8080"
  timeout: 30s

queue:
  type: redis
  workers: 4
  redis:
    addr: "redis:6379"
    stream: "herald:tasks"
    group: "herald-workers"

websocket:
  addr: ":8081"

providers:
  telegram:
    type: telegram
    enabled: true
    config:
      token: "$TELEGRAM_BOT_TOKEN"
      chat_id: "$TELEGRAM_CHAT_ID"
```

### Worker 节点

```bash
./bin/heraldd worker --config worker.yaml
```

配置示例（worker.yaml）：

```yaml
queue:
  type: redis
  workers: 0
  redis:
    addr: "redis:6379"
    stream: "herald:tasks"
    group: "herald-workers"

worker:
  id: "wechat-worker-01"
  server_url: "ws://scheduler:8081/worker"   # 不写时回落到 websocket.addr 自动拼接

providers:
  wechatmp:
    type: wechatmp
    enabled: true
    config:
      app_id: "$WECHAT_APP_ID"
      app_secret: "$WECHAT_APP_SECRET"
```

## Docker 部署

### 使用 Docker Compose

1. 复制环境变量模板：

```bash
cp .env.example .env
```

2. 编辑 `.env` 文件，填入你的配置。

3. 启动服务：

```bash
docker-compose up -d
```

### 手动构建 Docker 镜像

```bash
docker build -t herald:latest .
```

调度器：

```bash
docker run -d \
  -p 8080:8080 -p 8081:8081 \
  -v $(pwd)/config.yaml:/app/config.yaml:ro \
  -e TELEGRAM_BOT_TOKEN=your_token \
  --name herald \
  herald:latest serve --config config.yaml
```

远程 Worker：

```bash
docker run -d \
  -v $(pwd)/worker.yaml:/app/worker.yaml:ro \
  --name herald-worker \
  herald:latest worker --config worker.yaml
```

## 二进制部署

### 构建

```bash
make build
```

### 运行调度器

```bash
./bin/heraldd serve --config config.yaml
```

### 运行远程 Worker

```bash
./bin/heraldd worker --config worker.yaml
```

## 系统服务 (systemd)

### 调度器服务

创建 `/etc/systemd/system/herald.service`：

```ini
[Unit]
Description=Herald Notification Scheduler
After=network.target

[Service]
Type=simple
User=herald
WorkingDirectory=/opt/herald
ExecStart=/opt/herald/bin/heraldd serve --config /etc/herald/config.yaml
Restart=always
RestartSec=5

EnvironmentFile=/etc/herald/herald.conf

[Install]
WantedBy=multi-user.target
```

### Worker 服务

创建 `/etc/systemd/system/herald-worker.service`：

```ini
[Unit]
Description=Herald Remote Worker
After=network.target

[Service]
Type=simple
User=herald
WorkingDirectory=/opt/herald
ExecStart=/opt/herald/bin/heraldd worker --config /etc/herald/worker.yaml
Restart=always
RestartSec=5

EnvironmentFile=/etc/herald/worker.conf

[Install]
WantedBy=multi-user.target
```

启动服务：

```bash
sudo systemctl daemon-reload
sudo systemctl enable herald herald-worker
sudo systemctl start herald herald-worker
```

## 网关前置（APISIX）

`heraldd serve` 可以被 API 网关前置到独立域名：客户端访问 `https://notify.example.com`，
网关终结 TLS 并把流量转进内部绑定的监听地址。Herald 既不绑定也不广播这个公网域名——
它只需要知道这个域名，用来拼自己输出的 URL。

### 配置

```yaml
server:
  addr: ":8080"                       # 网关的上游；绑定在内网/回环地址
  public_base_url: "https://notify.example.com"   # 客户端实际使用的域名
```

`server.public_base_url` 必须是不带路径、查询或片段的裸 origin——herald 会在它后面
拼接固定路径。配置后，`GET /api/v1/feeds` 返回仪表盘可直接复制的绝对 feed 地址，
且 `feeds.link` 未设置时 RSS 频道的 `<link>` 默认取它。留空（默认值）则所有公开
URL 保持相对路径，与该字段存在之前完全一致。

### APISIX 路由配置

可直接渲染的 standalone 配置样例在 `docs/deploy/apisix/apisix.yaml.template`。
从你的配置渲染并生成路由表：

```bash
go run ./tools/apisixgen -config config.yaml -out apisix.yaml -routes routes.md
```

该命令不会启动 APISIX：它渲染模板（上游节点取自 `server.addr`，`hosts` 块取自
`server.public_base_url`），并校验覆盖率——`api/server.go` 注册的每一个 HTTP 面都必须
被某条网关路由承载，所以落后于 API 面的路由在这里失败，而不是在生产环境 404。
生成的路由表列出每个注册路径、守卫它的鉴权面，以及承载它的网关路由。

样例只把 `/api/v1/*` 和 `/feeds/*` 路由给 herald。websocket 管理通道
（`websocket.addr`，默认 `:8081`）刻意不入网关：它是 worker 控制面，留在自己的监听
地址上并要求 `websocket.auth_token`（配置校验会拒绝无 token 的非回环绑定）。

### 网关后的限速语义

- Herald 的按 App Redis 配额对超额 App 返回 `429` + `Retry-After`，配额后端不可达时
  返回 `503`。APISIX 原样转发上游状态行和响应头，SDK 契约穿过网关后保持不变。
  除非接受网关自己的 429 响应体取代 herald 的契约，否则不要在 API 路由上挂
  `limit-count` / `limit-req`。
- Herald 的按 IP 登录/注册限速以直接连接对端为准，网关之后所有外部客户端共享
  网关 IP 的配额桶。这是有记录的已知限制，不是透传缺口：herald 今天不信任
  `X-Forwarded-For`——在没有可信代理约定的情况下信任它，等于允许客户端伪造
  身份绕过限速器。

## 健康检查

```bash
curl http://localhost:8080/api/v1/status
```

返回示例：

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "status": "running",
    "providers": [
      {
        "name": "telegram",
        "type": "telegram",
        "status": "available"
      }
    ]
  }
}
```
