[English](README.md) | [中文](README.zh.md)

<div align="center">
  <img src="docs/public/logo.svg" width="64" height="64" alt="Herald logo" />

  # Herald

  **Lightweight Notification Orchestration & Delivery Infrastructure**

[![Go Version](https://img.shields.io/badge/Go-1.26+-00ADD8?logo=go&logoColor=white)](https://go.dev/) [![License](https://img.shields.io/badge/License-Apache%202.0-blue.svg)](https://github.com/cuihairu/herald/blob/main/LICENSE) [![codecov](https://codecov.io/gh/cuihairu/herald/graph/badge.svg)](https://codecov.io/gh/cuihairu/herald) [![Coverage Gate](https://img.shields.io/badge/coverage%20gate-100%25%20excl.%20ledger-brightgreen)](./docs/architecture/coverage.md) <a href="https://cuihairu.github.io/herald/zh/"><img src="https://img.shields.io/badge/%E6%96%87%E6%A1%A3-blue" alt="docs"></a>
</div>

Herald 是一个轻量的通知编排与投递基础设施：业务只描述「发生了什么、通知什么」，谁、什么时候、通过什么渠道、以什么强度收到、是否聚合、是否过滤、是否升级，由 Herald 编排收口；被通知者做主——谁在什么渠道、以什么频率收到什么品类，由受众自己的订阅关系与偏好决定，而不是由调用方写死。

## 两种使用形态

Herald 可以作为独立服务运行，也可以作为 Go 库嵌入你的进程，二者共享同一套核心管道（队列、路由、去重、模板、Provider）：

**CLI 网关** — 独立进程部署，REST API + Dashboard，适合作为组织级通知网关（见下方[快速开始](#快速开始)）：

```bash
curl -X POST http://localhost:8080/api/v1/notify \
  -H "Content-Type: application/json" \
  -d '{"type": "deploy", "channels": ["feishu-ops"], "title": "v1.2.0 已发布"}'
```

**Go 库** — 一个 `App` 完成入队与投递，零配置即可运行（内存队列 + 本地 worker 池），适合把通知能力直接嵌进自己的服务：

```go
import (
    "github.com/cuihairu/herald"
    "github.com/cuihairu/herald/core"
)

app, _ := herald.New(nil) // 默认：内存队列、后台投递池、去重
defer app.Close()

app.Dispatch(ctx, &core.Notification{
    Type:     "deploy",
    Channels: []string{"log"},
    Content:  &core.DirectContent{Title: "v1.2.0 已发布"},
})
```

完整导出面与嵌入指南见 [docs/library-usage.md](docs/library-usage.md)，可运行示例见 [examples/quickstart](examples/quickstart/main.go)。

## 特性

- **统一订阅与投递中枢** - 受众是唯一跨系统身份（应用只持 `user:<id>`/`group:<id>`，不碰渠道凭据）；订阅/指派两类关系承载退订权与必达底线，取关即全停
- **联系面绑定** - 受众在运行时绑定可达渠道（TG chat、邮箱、公众号、RSS token），deep-link 一次性 token 换绑，失效即停投
- **偏好中心** - 品类×渠道×频率三元组（实时/每日/每周/不收），品类默认策略表打底；营销默认每周汇总，告警可降频不可静默
- **关系过滤** - 渠道×关系矩阵（订阅全开、必达拒拉式、营销限邮件/站内信）+ 发送前四步交集复核，交集为空不投并审计
- **投递编排** - 表达式规则引擎（shadow 先观察后生效，for/group_by/inhibit/silence/escalation）、Digest 时间窗聚合（每日/每周摘要、实时豁免、可选 redis 租约选主）、内容折叠去重与请求幂等
- **RSS 拉式渠道** - 每品类公共 feed + 每受众带 token 的私密 feed（`/feeds/**`），投递记录就地投影为拉式条目，可见性读取时判定、取关即从下一次拉取起消失；Herald 不推，天然无骚扰
- **投递审计** - 关系/联系面变更流水、去重折叠明细（为什么这条没投）、关系类型与入口来源快照进任务与日志
- **集成者命名空间** - 每应用一枚 token，`config` / `trigger` / `query` 三档权限：品类注册、命名空间隔离模板、策略覆盖、与全链同一套去重/摘要/状态机、投递与审计查询、映射自有词汇的事件适配面、签名且至少一次的回调回流
- **可选 API 鉴权** - `auth.enabled` 给管理面挂 Bearer / X-API-Key 凭证；app token 走自己的开关鉴权 app 面，`/status` 与 `/feeds/**` 始终匿名
- **HTTP First** - curl 友好，REST API；官方 Go 客户端随仓库提供（`apps-sdk/go`），任何 HTTP 客户端都能直接接
- **Queue as Backbone** - Queue 是唯一的任务分发通道，支持 memory/redis
- **Unified Worker** - 统一 Worker 模型，local/remote 只区分部署方式
- **Template System** - 与渠道无关的模板系统，一次定义多渠道复用
- **Multi-channel** - 统一接口对接 19 个内置通知渠道
- **Dashboard** - Web 管理界面
- **Config First** - 通过配置文件加载 Provider、路由和模板

## 支持的 Provider

| Provider             | 类型     | 状态 |
| -------------------- | -------- | ---- |
| Log                  | Builtin  | ✅   |
| Telegram             | Builtin  | ✅   |
| Feishu               | Builtin  | ✅   |
| WeChat Work          | Builtin  | ✅   |
| Email (SMTP)         | Builtin  | ✅   |
| Generic Webhook      | Builtin  | ✅   |
| Discord              | Builtin  | ✅   |
| Slack                | Builtin  | ✅   |
| DingTalk             | Builtin  | ✅   |
| AliyunSMS            | Builtin  | ✅   |
| TencentSMS           | Builtin  | ✅   |
| NetEaseSMS           | Builtin  | ✅   |
| FCM                  | Builtin  | ✅   |
| Apple Push (APNs)    | Builtin  | ✅   |
| JPush                | Builtin  | ✅   |
| Getui                | Builtin  | ✅   |
| WeChat Push          | Builtin  | ✅   |
| WeChat Official (MP) | Builtin  | ✅   |
| Worker (remote)      | Builtin  | ✅   |
| Bark (iOS push)      | Builtin  | ✅   |

The `worker` type is the local placeholder for a remote worker node: its local
`Deliver` is a no-op and the scheduler routes the task to the node named by
`target` (see [Provider reference](./docs/providers/overview.md)).

## 快速开始

### Docker 部署（推荐）

```bash
# 复制环境变量
cp .env.example .env

# 编辑 .env 文件
vim .env

# 启动服务
docker-compose up -d herald
```

### OpenWrt / iStoreOS (opkg)

滚动 nightly 构建面向两种架构（x86_64 / aarch64）提供一套三个 `.ipk` 包：
按架构区分的 `herald-nightly-openwrt-<arch>.ipk`（静态 heraldd 二进制、
procd init、UCI 配置与默认完整配置），加上不分架构的
`herald-nightly-openwrt-luci-app.ipk`（LuCI 设置 + 状态页）与
`herald-nightly-openwrt-app-meta.ipk`（iStore 元数据；安装它经依赖拉起前
两个）：

```bash
opkg install herald-nightly-openwrt-<arch>.ipk
opkg install herald-nightly-openwrt-luci-app.ipk
opkg install herald-nightly-openwrt-app-meta.ipk   # 可选；依赖自动拉齐
```

安装后服务默认不启用。在 LuCI「服务 → Herald 通知」打开（设置页本身的
标题是「Herald 通知编排」；或
`uci set herald.general.enabled='1' && uci commit herald &&
/etc/init.d/herald start`）。两种配置模式：

- **简单**（默认）：每次启动由 UCI 渲染配置——HTTP 绑定/端口、SQLite 凭据
  库、API key、Telegram 通道最小字段（token + chat id）。启用 Telegram 后
  各级别路由 log + telegram。
- **高级**：heraldd 直接跑 `/etc/herald/config.yaml`（conffile：升级包绝不
  覆盖）。LuCI 设置页内置 round-trip 编辑器，承载完整配置面——provider、
  规则、模板、RSS 等全部字段。

包内不内嵌任何凭据：所有字段出厂为空。HTTP 绑定非回环地址必须配置 API
key（否则拒绝启动——与 heraldd 在 config.yaml 上强制的 fail-closed 规则
一致）。

### 通用二进制（Linux / Windows / macOS）

滚动 nightly 构建同时提供通用主机的 heraldd 裸二进制：
`herald-nightly-linux-<arch>.tar.gz`（x86_64 / aarch64）、
`herald-nightly-windows-x86_64.zip` 与 `herald-nightly-macos-<arch>.tar.gz`
（arm64 / x86_64）。每个包内含 `heraldd`、一份开箱可跑但休眠的
`config.yaml`（回环绑定、关闭鉴权、仅 log provider）、LICENSE 与本
README：

```bash
tar xzf herald-nightly-linux-x86_64.tar.gz   # Windows 用 Expand-Archive 解压
heraldd serve --config config.yaml
```

探活：`curl http://127.0.0.1:8080/api/v1/status`。非回环绑定仍必须开启
`auth.enabled: true` 并配置真实 API key（fail-closed）。下载后请对照
release 页的 `SHA256SUMS` 校验。

### 本地运行

```bash
# 构建
make build

# 导出 .env 中的密钥；heraldd 不会自动读取 .env
set -a
source .env
set +a

# 启动调度器
./bin/heraldd serve --config config.yaml

# 启动远程 Worker（分布式部署时）
# worker.yaml 是你自己的文件——示例见 docs/guide/deployment.md
./bin/heraldd worker --config worker.yaml

# 启动 Dashboard（另一个终端）
make dashboard-dev
```

Dashboard 登录使用 `config.yaml` 的 `auth.admin_user`——出厂配置把 `admin` 映射到
`$HERALD_ADMIN_PASSWORD`，请在 `.env` 中导出真实口令（见 `.env.example`），否则
`/auth/login` 无账号可鉴、Dashboard 无法登录（真实路径
`/api/v1/auth/login`）。

### 访问 Dashboard

```
http://localhost:3000
```

登录后侧边栏可用的页面：概览、发送、Providers、Workers、受众、通知群组、值班表、通知模板、通知规则、Apps、事件台账、日志、投递状态、RSS、API Keys、设置。其中「通知规则」与「通知群组」对应规则引擎与命名受众的完整 CRUD，也是配置路由与改道的主入口——Dashboard 保存规则时**同时编译表达式**，非法表达式当场被拒，不会等到派发时才发现。

## 使用

### 发送通知

```bash
curl -X POST http://localhost:8080/api/v1/notify \
  -H "Content-Type: application/json" \
  -d '{
    "title": "Node Offline",
    "body": "node-17 is offline",
    "level": "error",
    "channels": ["telegram", "email"]
  }'
```

### 使用模板发送

```bash
curl -X POST http://localhost:8080/api/v1/notify \
  -H "Content-Type: application/json" \
  -d '{
    "template": "server_alert",
    "params": {
      "Level": "CRITICAL",
      "Service": "order-service",
      "Server": "order-01",
      "Error": "CPU 使用率 95%"
    },
    "channels": ["email", "telegram"]
  }'
```

### 查看状态

```bash
curl http://localhost:8080/api/v1/status
```

### 查看 Providers

```bash
# /api/v1/providers 挂在鉴权后（与匿名的 /api/v1/status 不同）：带上 key
curl http://localhost:8080/api/v1/providers \
  -H "Authorization: Bearer $HERALD_API_KEY"
```

## 架构

```mermaid
graph TB
    Client["External Client<br/>curl / CI/CD / SDK"]

    subgraph Orchestration["编排层"]
        API["HTTP API<br/>(规则 + 模板渲染)"]
        Filter["受众层：关系过滤<br/>订阅/指派 × 渠道矩阵"]
        Fold["去重/频控 · 投递模式"]
    end

    Digest["Digest 时间窗聚合<br/>(旁路：实时豁免不入窗)"]
    RSS["RSS 拉式出口<br/>/feeds/**（读取时判定可见性）"]

    Queue["Queue<br/>memory / redis"]

    subgraph Workers["Worker Pool"]
        W1["Worker<br/>mode: local"]
        W3["Worker<br/>mode: remote"]
    end

    subgraph Providers
        P1["Telegram / Email"]
        P3["WeChat MP / ..."]
    end

    Client -->|POST /api/v1/notify| API
    API --> Filter
    Filter --> Fold
    Fold -.->|"低频偏好事件入窗"| Digest
    Digest -.->|"窗口到点，摘要走同一管道"| Queue
    Fold -.->|"rss 类渠道就地投影"| RSS
    Fold -->|"展开成投递任务"| Queue
    Queue -->|Pop + Ack/Nack| W1
    Queue -->|Pop + Ack/Nack| W3
    W1 --> P1
    W3 --> P3
```

关系过滤的交集为空时不投，原因写入投递审计；命令与部署形态不变：

| 命令 | 模式 | 说明 |
|------|------|------|
| `heraldd serve` | 调度器 | API + Queue + local workers |
| `heraldd worker` | 远程 Worker | 从共享 Queue 消费，独立部署 |

### 部署模式

**单机**（显式 `memory` 队列——开发选项；`queue.type` 缺省默认 `redis`，此时必须配置 `queue.redis.addr`）：

```yaml
queue:
  type: memory
  workers: 0    # 自动：CPU核心数*2+1
```

**分布式**（redis 队列，调度器和 Worker 独立部署，需要 Redis 6.2+）：

```yaml
queue:
  type: redis
  workers: 4
  redis:
    addr: "localhost:6379"
    stream: "herald:tasks"
    group: "herald-workers"
```

## 配置

详见 [配置文档](./docs/guide/configuration.md)。

```yaml
server:
  addr: ":8080"
  timeout: 30s

providers:
  telegram:
    type: telegram
    enabled: true
    config:
      token: "$TELEGRAM_BOT_TOKEN"     # 环境变量只支持 $VAR 写法（${VAR} 不展开）
      chat_id: "$TELEGRAM_CHAT_ID"

queue:
  type: memory
  workers: 0

routes:
  error: [telegram, email]

# level_routes（可选）：type 路由未命中时按 level 兜底
# level_routes:
#   warning: [email]

# 渠道块（可选）：给渠道组合起名，channels/channel 字段写块名即展开成成员 provider
# channels:
#   ci:
#     providers: [telegram, email]

# 规则引擎（可选）：按表达式决定 放行/抑制/改道，未命中回落静态路由
# rules:
#   - id: prod-payment-failure
#     priority: 100
#     match: 'params.fail_rate > 0.05 && env == "prod"'
#     mode: active                # shadow 先观察，active 生效
#     route:
#       - channels: [feishu-oncall]
# rules_default_policy: allow     # 无 active 规则命中时：allow 保留静态路由，deny 扣下

# 通知群组（可选）：命名受众，任何渠道位都可写 "group:<id>"
# groups:
#   - id: ops-oncall
#     members:
#       - channel: feishu
#         recipients: ["@zhang"]
#       - channel: sms-duty

# Digest 时间窗聚合（可选）：低频偏好事件按 受众×品类 收成每日/每周摘要
# digest:
#   enabled: true
#   daily: "09:00"                 # 每日翻转时刻（默认 09:00）
#   weekly: "Mon 09:00"            # 每周翻转时刻（默认 Mon 09:00）
#   location: Asia/Shanghai        # 翻转时刻时区（默认 Asia/Shanghai）
#   redis_addr: "localhost:6379"   # 可选：多实例租约选主；不配则单机进程内定时器直跑

# RSS 拉式渠道（可选）：公共 feed /feeds/<品类>.xml + 私密 feed /feeds/private/<token>.xml
# feeds:
#   enabled: true
#   title: "Herald 通知"           # RSS channel 标题（默认 Herald 通知）
#   link: "https://herald.example" # feed 主页链接
#   description: "通知 feed"       # feed 描述
#   max_items: 500                 # 每品类条目留存上限（默认 500）

# API 鉴权：公网/通配地址必须启用并配置 api key，否则 heraldd 拒绝启动；
# 关闭鉴权时 server.addr 只能是 loopback（127.0.0.1、[::1] 或 localhost）。
# /status 与 /feeds/** 始终匿名。
auth:
  enabled: true
  api_keys:                        # key -> 描述；以 "$VAR" 作 key 时从环境变量读取
    "$ADMIN_API_KEY": "operator"   # Authorization: Bearer <key> 或 X-API-Key: <key>
#   secret_key: "$JWT_SECRET"      # 可选：JWT 签名密钥（不配则用每进程随机密钥）
#   admin_user:
#     admin: "$ADMIN_PASSWORD"     # 可选：控制台登录

# Worker 管理通道（websocket.addr ":8081" 或非回环绑定）：
# websocket:
#   addr: ":8081"
#   auth_token: "$WORKER_TOKEN"    # 非回环绑定必填；远程 Worker 发送该令牌

# 集成者命名空间（可选）：应用名 -> 引导 token。scope 三档：config（品类/模板/策略/回调）、
# trigger（dispatch/事件）、query（deliveries/审计）；一枚 token 一个权限集。
# apps:
#   demo-app:
#     tokens:
#       - secret: "$DEMO_TOKEN"
#         scopes: [config, trigger, query]
```

## 文档

完整文档请访问 [docs/](./docs/)

- [接入指南](./docs/guide/integration.md)（外部系统：从服务地址到第一条告警、app 命名空间、签名回调——自助接完，不用来问）
- Go SDK（官方客户端，一枚 token 一个 `Client`；[`apps-sdk/go/example`](./apps-sdk/go/example/main.go) 是可运行自检——配 `HERALD_URL` / `HERALD_APP` / `HERALD_TOKEN` 后 `go run` 走完五个面）
- [Worker SDK](./docs/runtime/sdk.md)（自建远端 Worker 节点：注册、消费任务、心跳；也可直接跑内置 `heraldd worker` 二进制）
- [事件与告警模型](./docs/guide/events.md)（level 词汇表、去重与幂等、至少一次投递保证）
- [应用接入 API](./docs/api/apps.md)（`/apps/{app}/**` 命名空间逐端点参考）· [OpenAPI 规范](./docs/api/openapi.yaml)（喂给代码生成器）
- [配置指南](./docs/guide/configuration.md)（规则引擎、通知群组、受众与联系面、Digest、队列、Provider 全量配置项）
- [Provider 文档](./docs/providers/overview.md)（各渠道单页：Telegram / 飞书 / 企业微信 / 钉钉 / Slack / Discord / 微信 / 微信公众号 / 阿里云短信 / 腾讯云短信 / 网易云信短信 / Email / FCM / APNs / Bark / 极光推送 / 个推 / Webhook / Log，附 [短信对比](./docs/providers/sms.md)）
- [受众领域模型（总纲）](./docs/design-audience-model.md) · [受众订阅与投递中枢（关系详设）](./docs/design-audience-relations.md) · [概念边界与分层审计](./docs/design-audience-boundaries.md)
- [规则引擎决策层设计](./docs/design-rule-engine.md) · [通知群组设计](./docs/design-notification-groups.md)

## 开发

```bash
# 安装依赖
go mod download

# 运行测试
make test

# 构建
make build

# 运行文档服务
make docs-dev

# 运行 Dashboard
make dashboard-dev
```

## 底座来源

Herald 基于开源组件构建，核心外部依赖见 [go.mod](./go.mod)：

- [gorilla/websocket](https://github.com/gorilla/websocket) - 远程 Worker 的 WebSocket 传输
- [redis/go-redis](https://github.com/redis/go-redis) - Redis Stream 分布式队列客户端
- [expr-lang/expr](https://github.com/expr-lang/expr) - 规则引擎的表达式求值
- [gopkg.in/yaml.v3](https://gopkg.in/yaml.v3) - 配置文件解析
- Dashboard 基于 React + Ant Design（Vite 构建），文档站基于 VitePress

路由、规则引擎、队列抽象、模板与 19 个渠道 Provider 的业务代码在仓库内实现。

## 许可证

[Apache License 2.0](./LICENSE)
