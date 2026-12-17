# App 平台：自助注册、凭证、历史与统计简报

状态：设计定稿（待实现拆单）
日期：2026-12-04
范围：用户自助注册 → 创建 app → appid/secret 凭证 → 带 appid 调 API → 按 app 的推送历史、数据统计与简报。

---

## 0.1 头部产品 Dashboard/UI 设计基准（参考实现）

> 结论先行：**数据可视化与凭证管理的交互范式直接对标 Novu/Knock/SuprSend/Courier**，Herald Dashboard（React+antd+echarts）按 Operate 模式做——扫读性、一致性、任务完成效率优先，克制的品牌表达。

### 统计面（对标 Novu Analytics Dashboard / SuprSend Analytics）

Novu Analytics Dashboard（2025-09 发布）的四要素，全部采纳：

1. **全渠道总量指标卡**：各渠道送达总量 + 订阅者活跃增长，顶部一行 KPI 卡。
2. **环比对比（period-over-period）**：每个指标自动带「较上期 ±x%」——趋势感知不靠用户心算。**Herald 采纳**：所有指标卡带 7d vs 前 7d 对比。
3. **可视化趋势分解**：按渠道分色堆叠的量趋势图 + Top workflow 排行 + Top provider 排行。**Herald 采纳**：按渠道堆叠面积/柱状（ChartLine 扩展）+ 失败 TOP 列表。
4. **智能生命周期状态（delivery lifecycle）**：pending→sent→delivered→interacted 分层，多渠道取最高优先级状态展示（email 弹了但 push 送达 → 显示 Sent 而非失败细节）。**Herald 简化采纳**：单通知主状态 = 最好终态，失败明细进详情，不在列表页淹没。
5. **灵活时间窗**：免费档 24h/7d。**Herald 对齐**：默认 24h/7d 两档（与 7 天保留期自洽——**保留期即分析窗上限**，这是把「7 天」从限制变成产品逻辑：所有趋势图窗口 ≤ 7d，超窗置灰提示）。

SuprSend Analytics 的维度设计，部分采纳：

- **维度**：Channel performance / Notification volume（防过量推送）/ Unsubscription trends / Workflow breakdown / Errors 五维。Herald 取 **Channel / Volume / Errors** 三维（订阅者退订与 workflow 拆解 Herald 架构暂无对应实体，不做假图表）。
- **指标口径表**（Delivered/Seen/Clicked/Failed/Blocked 逐渠道标注）——Herald 渠道少（IM/邮件/webhook/push），做**精简口径表**在统计页脚注，避免「成功率」歧义（送达=provider 终态确认，非发送成功）。
- **Errors 独立入口**：错误不只混在趋势里，单独可钻取（点失败段 → 错误明细列表，复用 errclass 归并）。**采纳进 M4/M5**。
- 每图带**全局过滤器**（workflow/tenant/date range）——Herald 对应 app/category/时间窗三枚全局过滤器置顶。

### 凭证管理面（对标 Knock API keys / SaaSframe API Key 模式库）

Knock 的设定（Novu 同构）：

- **环境隔离**：每个环境一套独立 key（development/production）。**Herald 简化采纳**：首版不做多环境，appid 全局唯一；表结构预留 `environment` 字段（text 默认 'default'），后续加列不迁移。
- **pk_/sk_ 前缀自解释**：public key `pk_` 可暴露、secret key `sk_` 必须保密——**前缀即文档**。Herald 采纳：appid `her_`、secret `her_sk_`（与 §2.1 一致）。
- **每环境任意数量 key**：不限于 2 把。Herald 维持 2 把上限（滚动轮换足够，减状态空间）。
- **设置页形态**（SaaSUI Knock settings 实拍 5 屏）：左侧锚点导航（Account / Notifications / Developer），key 管理是 Developer 区一张表 + 「Generate key」按钮，行内操作 = 遮罩显示（masked by default）+ reveal/copy/rotate 三个动作。**Herald 采纳**：App 详情页内嵌「凭证」卡片，同布局——表格（创建时间/前 8 位摘要/状态/最后使用时间）+ 行内 reveal/copy/rotate/revoke，revoke 走重型确认（输 appid 确认，SaaSUI destructive-action 模式：摩擦与爆炸半径匹配）。
- **API Key 展示通用范式**（SaaSframe 86 例归纳）：Reveal 默认遮罩、Copy 一键、Regenerate 必带确认、**一次性展示警示条**（"你不会再看到这个 secret"）。Herald 全部采纳。

### 布局与导航范式

- 左侧主导航（Herald 已有）+ **每 app 详情页顶部 tab**（Overview / Deliveries / Credentials / Settings）——对标 Knock/Novu 的资源详情页形态，不新开导航层级。
- 空状态：新用户无 app → 引导卡「创建你的第一个应用」（Knock onboarding 模式：一步动作 + 示例代码块）。
- 简报预览：简报文案在 dashboard 上提供「预览本期」按钮（不发真通知，渲染 HTML）——Novu changelog 同款 preview 思路。

## 0. 调研结论（外部对标）

### 通知赛道（Herald 同类）

| 产品 | 凭证模型 | 请求签名 | 轮换 |
|---|---|---|---|
| Novu（开源头部） | App Identifier（公开，客户端用）+ Secret Key（服务端 Bearer） | 无 | 双 key 并存滚动轮换（上限 2 把） |
| Knock | Secret key（后端）+ Public key（客户端） | 无 | 有 |
| MagicBell | API Key + Secret Key；HMAC 只用于浏览器 inbox 的用户身份面 | 仅用户面 | 有 |
| SuprSend | API key + RBAC + 吊销 | 无 | 有 |

**结论：通知赛道无一家对 API 调用做请求级 HMAC 签名**，静态 secret（走 TLS）是行业标准。请求级签名是支付/云厂商档位。

### 应用注册平台

- **Auth0**：Dashboard/Management API 建 app → client_id + client_secret，secret 轮换一等操作。
- **Logto**：Application ID 自动生成，配 client secret。
- **Stripe**：`pk_`（公开）/`sk_`（机密）/`rk_`（受限可配权限），test/live 隔离，secret 只显示一次。

### 请求签名档位

- 微信支付 v3：**非对称**（`Authorization: WECHATPAY2-SHA256-RSA2048 mchid=…,serial_no=…,nonce_str=…,timestamp=…,signature=…`，商户 RSA 私钥签名，平台证书验签），AppSecret 只做管理面凭证。
- 微信小程序 2026 新版：同样演进到 RSA/SM2 + AES256_GCM 内容加密 + 平台证书。
- Stripe webhook：`Stripe-Signature: t=<unix>,v1=hex(HMAC-SHA256(secret, t + "." + rawbody))`，验签窗口 5 分钟——**若做 HMAC，直接采用此格式，不自创协议**。

### 采纳决策

1. 默认凭证 = appid + secret 静态 Bearer（对标 Novu/Knock）。
2. HMAC-SHA256 签名为**可选增强**（`X-Herald-Signature: t=<unix>,v1=<hex>`，Stripe 格式，窗口 ±300s），不默认强制。
3. secret 只显示一次、sha256 哈希落库、双 key 滚动轮换、吊销即时生效。

---

## 1. 现状盘点（读码结论）

| 资产 | 位置 | 现状 | 对本设计 |
|---|---|---|---|
| 集成方 App 概念 | `core/apps` | App+Token(scopes)，**仅 config YAML 启动 seed**，运行期只读 | 需加 DB-backed 运行期写入 |
| app 自查历史 | `api/handler_apps.go:642` `/apps/{app}/deliveries` | 已有（query scope，limit 50-500） | 保留，数据源换 DB |
| app 事件上报 | `/apps/{app}/events` `/apps/{app}/dispatch` | 已有（trigger scope） | 不动 |
| 事件/投递历史 | `core/logstore` `core/deliverystore` | **纯内存环形缓冲**，limit 截断，重启即失 | **核心缺口：落库** |
| 查询维度 | `Filter.Source/AudienceID/Category/Status/Provider/Level/Since/Until` | 已有 | app 隔离直接用 Source=appid |
| 统计原料 | `Stats{Total,ByStatus,ByProvider,ByLevel}` + `Timeseries(window,bucket)` | 进程内窗口 | 聚合改走 SQL |
| 用户体系 | `core/auth`（JWT/bcrypt/限流）+ `internal/store`（sqlite，API key 已哈希落库） | 单管理员 | 扩多用户 + 注册 |
| Dashboard | 17 页 React+antd+echarts（LoginPage/AppsPage/ApiKeysPage/ChartLine 齐备） | 有 | 加用户侧页面 |
| 通知聚合 | `core/digest`（Daily/Weekly 翻窗，AudienceID×Category 键，FlipLoop 定时） | 通知内容聚合 | **与统计简报是两回事，命名避开** |
| 投递通道 | 19 个 provider（feishu/wecom/email/webhook…） | 有 | 简报自投递复用 |

---

## 2. 身份与凭证模型

```
User（console 注册/登录；bcrypt + JWT，复用 core/auth）
  └─ App（appid 全局唯一；owner_user_id；display_name；状态 enabled/disabled）
       └─ Credential（secret；sha256 哈希落库；最多 2 把并存；可轮换/吊销；scopes 沿用 trigger/query/config）
```

### 2.1 appid / secret

| 项 | 规则 |
|---|---|
| appid | `her_` + 16 位 crockford base32 随机，全局唯一，公开可见（对标 Novu App Identifier 定位） |
| secret | 32 字节 CSPRNG → base64url（43 字符），`her_sk_` 前缀；**仅创建/轮换时返回一次**；落库只存 `sha256_hex(secret)`（与 store 现有 API key 同法） |
| scopes | 沿用现有三值不动；seed app（config YAML）行为不变 |
| 双 key 轮换 | 每 app 至多 2 把 active secret；新 key 创建后旧 key 仍有效，由用户确认后吊销——零停机轮换（Novu 模式） |
| 上限 | 每 app 2 把 active；每用户 app 数默认 20（可配） |

### 2.2 认证协议

- 默认继续使用 `/api/v1/apps/{app}/…` 和 `Authorization: Bearer her_sk_...`。路径中的 `{app}` 选定命名空间，Herald 校验凭证和 endpoint scope。独立域名沿用现有路径与鉴权方式，SDK 通过 base URL 切换入口。
- **可选签名**（per-app 开关，默认关）：
  ```
  X-Herald-AppId: her_xxxx
  X-Herald-Timestamp: <unix 秒>
  X-Herald-Nonce: <≥16 字符随机串>
  X-Herald-Signature: t=<unix>,v1=<hex>
  # v1 = hex(HMAC-SHA256(secret, t + "." + sha256_hex(rawbody)))
  ```
  校验：时间窗 ±300s + `hmac.Equal` 常量比较；nonce 去重缓存（内存 LRU + 5min TTL）。签名开启的 app 拒绝纯 Bearer 请求。
- config seed 存量 app：继续纯 Bearer，不迁移。

### 2.3 与 Registry 的关系

`core/apps.Registry` 增加 runtime 写入面（`AddApp` / `AddToken` / `RevokeToken` / `DisableApp`），锁纪律沿用现有 `RWMutex`；internal/store 作为真源，启动时 seed = config YAML ∪ DB（同名冲突 DB 覆盖需在实现时明确——**采用 config 优先，DB 拒绝重名**）。

### 2.4 独立 App API 与水平扩展

#### 域名与运行角色

- `api.herald.example.com` 是 App API 的示例域名。由 APISIX 终止 TLS，把经过显式允许的 `/api/v1/apps/{app}/…` 路由转发给私网 API 上游。`GET /api/v1/apps` 是管理面列表，应由 Console 域名提供。登录、注册、审批、全局管理和 Worker 控制入口各自留在相应入口。
- `console.herald.example.com` 提供 Dashboard、登录与管理 API。App API、Console、Worker 可以沿用同一构建产物，通过运行角色分别部署。第一步可让两个域名指向同一服务的不同路由，之后再拆分进程。保留现有单进程部署方式。
- API 接入流量增加时扩容 API 副本。发送队列积压时按渠道容量扩容 Worker。多实例使用共享 Redis Streams 传递投递任务，定时任务由独立调度角色或协调机制执行。

#### 按 AppID 限速

- APISIX 对入口做限流，例如按来源 IP 和路由约束突发访问。首版 App 配额由 Herald 执行。Herald 校验 App 凭证和 scope 后，从鉴权结果取得命名空间，作为配额键中的 App 身份。无效凭证、缺少 scope 的请求不消耗 App 配额。
- 为 App 配置默认配额和单 App 覆盖值，按触发、查询和配置请求分别计数。`dispatch` 与 `events` 共用触发配额。同一 App 的两把轮换凭证、不同入口副本共用对应计数，创建、轮换和吊销凭证均不重置计数。超限返回 HTTP `429` 和 `Retry-After`。一条请求可生成多条投递任务，Worker 继续应用投递渠道的限速配置。
- 多 API 副本通过 Redis 原子计数统一执法。启用 App 限流时，计数服务故障返回可重试的 `503` 并记录指标，避免在故障期间放开配额。多 APISIX 节点需要共享入口配额时，同样使用 Redis 计数。后续若将 App 配额移到网关，需先打通可信的 Consumer 身份，并明确凭证轮换和吊销的权威来源，再让网关按 Consumer 计数。 [APISIX 上游](https://apisix.apache.org/docs/apisix/terminology/upstream/) · [APISIX 限流](https://apisix.apache.org/docs/apisix/plugins/limit-count/)

#### 扩容前的状态与验收

当前 `heraldd serve` 同时启动 HTTP API、Worker 池和定时任务。App Registry 在启动时加载，受众关系、联系面和去重仍有进程内状态。共享队列仅覆盖任务分发，API 多副本需满足以下条件。

| 状态 | 多副本要求 |
|---|---|
| App 生命周期、凭证和配额策略 | PostgreSQL 为 DB App 的权威数据源。创建、策略变更、吊销、禁用与恢复在各 API 副本按同一规则生效，配置种子 App 保持兼容。 |
| 模板、受众规则、偏好和去重 | 为开放的 API 路由共享所需状态，或统一交由具备一致状态的编排组件处理。按 App 和事件标识协调跨副本重试，同时保持现有触发响应契约。 |
| 投递查询与定时工作 | Worker 的投递终态写入共享历史，API 从各副本均可查询。Digest 等定时工作由明确的调度角色或选主机制执行，需共享其处理的数据。 |

用同一域名下的两个 API 副本做真实 HTTP 验收。验证同 App 跨副本共用配额、另一 App 的额度独立、轮换中的两把 key 共用额度、吊销后两副本都拒绝、同一事件跨副本重试只产生一次预期的投递计划，以及任一副本可查到 Worker 的终态。测试重试与入队失败的恢复边界，投递仍遵循现有队列语义。

### 2.5 消息队列门面（多副本投递底座）

#### 现状与定位

投递队列的门面已经存在并被全链使用：`core.Queue` 接口（`Push/Pop/Ack/Nack` + 可选 `Scheduler` 延迟重试）是 API 触发面（`core/service/enqueue.go`）与 Worker 池（`core/worker`）之间唯一的解耦点；`queue.NewQueue` 工厂按 `queue.type` 分派 `memory` 与 `redis`（Redis Streams + consumer group + ZSET 延迟重试）两个实现。本节把这一现状收编为显式架构契约，并补齐「可配置其他消息队列」的扩展面。

#### 契约

- **一切跨副本投递必须过队列门面**：API 副本禁止直接调用 provider 或直接写投递终态；入队失败按现有语义重试并暴露指标，不静默丢弃。
- **默认实现 = redis**（用户拍板 2026-12-07）：多副本部署是目标形态，默认值从 `memory` 改为 `redis` 时必须同时校验 `queue.redis.addr` 非空——缺连接配置直接启动失败并给出可操作报错，禁止回落单机队列静默续跑。`memory` 保留为显式开发/单进程选项（本地默认 compose、测试与 `HERALD_DEV=1` 场景用 memory 的路径在部署文档声明），不删除。
- **可替换后端的扩展契约**：新增实现（候选：NATS JetStream、RabbitMQ、Kafka）= ①实现 `core.Queue`（+`Scheduler` 语义映射到对应 broker 的延迟机制）②工厂注册一个 `queue.type` 字符串（`registerQueueType`，重复注册 panic）③在 `QueueConfig` 下挂自己的连接配置段④提供与 redis 版同型的契约测试（复用 `core/queue/contract_test.go` 的共享语义套件：Push/Pop/Ack/Nack 重试/终态分流/并发/关闭幂等，在 `contractBackends` 加一条即接入）。禁止实现绕过接口扩展私有动词。
- **多副本消费语义沿用 Redis 版已验证的行为**：consumer group 竞争消费、pending 认领（Ack/Nack + taskID 映射）、同一任务不双投；后端不具备等价能力时不准接入（如无 group 语义的队列需在实现层补齐幂等键）。
- **吞吐与顺序**：跨渠道不保证全局顺序；同渠道按 channel 前缀分流的排序需求出现时再做 keyed partition，不在门面层预造。

#### 与 §2.4 的关系

§2.4 的「多实例使用共享 Redis Streams」即本门面的 redis 实现；本节生效后该句读作「共享队列（默认 redis，可替换）」。digest/定时任务的调度角色选主仍归 §2.4 表格的第三行，不并入队列门面。

#### 验收口径

1. 配置 `queue.type` 未设或设 `redis` 且 addr 齐全 → 两副本共享一条流，同事件跨副本重试只产生一次投递计划（复用 §2.4 验收第 5 条）。
2. 配置 `redis` 但 addr 缺失 → 启动失败，报错含「queue.redis.addr 未配置」指引。
3. 显式 `memory` → 单进程行为与今天完全一致（现有测试全绿）。
4. 工厂对未知 type 的报错列出全部已注册实现名。

---

## 3. 数据：历史落库（7 天，PostgreSQL）

### 3.0 存储选型（用户令 2026-12-04：数据库改为 PostgreSQL，至少支持）

- **目标库：PostgreSQL**（默认与推荐）。凭据（apps/app_secrets/users）、事件与投递历史、清理水位全部落 PG。
- **sqlite 保留为嵌入式兜底**（零配置单机跑通），通过驱动接缝切换，与现有 `store.Open` 的 `sqliteDriver` 接缝同构：
  ```go
  // internal/store 已有 driver seam（store.go:70 sqliteDriver var），
  // 扩展为: store.Open(dialect, dsn) —— dialect: "postgres" | "sqlite"
  // 迁移 SQL 按 dialect 分文件: migrations_postgres.sql / migrations_sqlite.sql
  ```
- **方言差异处置**（迁移里实际用到的差异点）：
  | 项 | sqlite（现状） | PostgreSQL（目标） |
  |---|---|---|
  | 时间 | `INTEGER` unix 秒 | `TIMESTAMPTZ`（读写在扫描层转换）或统一 `BIGINT` unix 秒（**采用**：两侧皆 `BIGINT`，零方言转换） |
  | 主键 | `TEXT PRIMARY KEY` | `TEXT PRIMARY KEY`（一致） |
  | 布尔 | `INTEGER 0/1` | `BOOLEAN`（扫描层 `int` ↔ `bool` 各自映射） |
  | 连接池 | `SetMaxOpenConns(1)` + busy_timeout | 默认池（MaxOpen 10）+ `pool_max_conns` |
  | JSON 列 | `TEXT` 存 json 串 | `JSONB`（scopes/policies 查询友好） |
- **依赖**：`pgx/v5/pgxpool`（stdlib 兼容模式可直接配 `database/sql`，最小侵入）；sqlite 驱动 modernc（现有）不动。
- **配置**：
  ```yaml
  store:
    dialect: postgres            # postgres | sqlite
    dsn: postgres://herald:***@localhost:5432/herald?sslmode=disable
  ```
  dsn 为空且 dialect=sqlite 时回退现行为（`auth.store_path`），存量部署零迁移成本。
- **不做**的：跨库 ORM（继续手写 SQL）；双写/在线换库工具（新部署选 PG，存量 sqlite 用户停机窗口用 pgloader 自迁）。

### 3.1 决策

- **保留期默认 7 天**（用户拍板），配置项 `history.retention_days`，过期由每日清理 job 删除。
- 内存环形缓冲（logstore/deliverystore）保留，定位**热窗口**；PG 为**历史真源**。
- 写路径：投递状态终态（success/failed/dead）时异步落库（带缓冲 channel + 单写协程），不阻塞投递主链；进程退出前 flush 尽力而为。
- 清理 job 在 PG 用 `DELETE ... WHERE created_at < $1` 分批（LIMIT 5000 循环），sqlite 同逻辑；`cleanup_state` 水位防重扫。

### 3.2 表（PostgreSQL 方言；sqlite 兜底版同步维护，差异仅 BOOLEAN↔INTEGER、JSONB↔TEXT）

```sql
-- §2 用户（复用 user_credentials，扩注册面）
CREATE TABLE IF NOT EXISTS users (
  user_id      TEXT PRIMARY KEY,          -- usr_ 前缀随机
  username     TEXT NOT NULL UNIQUE,
  password_hash TEXT NOT NULL,            -- bcrypt（core/auth 现行）
  status       TEXT NOT NULL DEFAULT 'active',   -- active | pending | disabled（approval 模式入 pending）
  created_at   BIGINT NOT NULL,
  last_login_at BIGINT
);

-- §2 app 主表
CREATE TABLE IF NOT EXISTS apps (
  app_id        TEXT PRIMARY KEY,          -- her_xxxx
  owner_user_id TEXT NOT NULL REFERENCES users(user_id),
  display_name  TEXT NOT NULL,
  environment   TEXT NOT NULL DEFAULT 'default',  -- §0.1 Knock 同构：预留多环境
  signature_enabled BOOLEAN NOT NULL DEFAULT FALSE,  -- §2.2 可选 HMAC 签名开关
  brief_enabled BOOLEAN NOT NULL DEFAULT TRUE,       -- §5 per-app 简报开关
  status        TEXT NOT NULL DEFAULT 'enabled',     -- enabled | disabled
  created_at    BIGINT NOT NULL
);

-- §2.1 凭证（哈希落库，双 key 轮换）
CREATE TABLE IF NOT EXISTS app_secrets (
  id           TEXT PRIMARY KEY,
  app_id       TEXT NOT NULL REFERENCES apps(app_id) ON DELETE CASCADE,
  secret_hash  TEXT NOT NULL UNIQUE,      -- sha256_hex(secret)
  summary      TEXT NOT NULL,             -- 前 8 位摘要（列表展示，不含可逆信息）
  scopes       JSONB NOT NULL,            -- ["trigger","query","config"]
  environment  TEXT NOT NULL DEFAULT 'default',
  status       TEXT NOT NULL DEFAULT 'active',   -- active | revoked
  created_at   BIGINT NOT NULL,
  revoked_at   BIGINT,
  last_used_at BIGINT
);
CREATE INDEX IF NOT EXISTS idx_app_secrets_app ON app_secrets(app_id, status);

-- §3 事件面
CREATE TABLE IF NOT EXISTS app_events (
  id         TEXT PRIMARY KEY,
  app_id     TEXT NOT NULL,
  kind       TEXT, target TEXT, urgency TEXT, title TEXT,
  created_at BIGINT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_app_events_app_time ON app_events(app_id, created_at);

-- §3 投递面（终态快照，对齐 deliverystore.Delivery）
CREATE TABLE IF NOT EXISTS app_deliveries (
  id          TEXT PRIMARY KEY,
  app_id      TEXT NOT NULL,
  provider    TEXT, status TEXT, level TEXT,
  retry_count INT,
  last_error  TEXT,
  audience_id TEXT, category TEXT, source TEXT,
  event_id    TEXT,
  created_at  BIGINT NOT NULL,
  updated_at  BIGINT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_app_deliveries_app_time ON app_deliveries(app_id, updated_at);
CREATE INDEX IF NOT EXISTS idx_app_deliveries_status ON app_deliveries(app_id, status, updated_at);

-- §3 清理水位
CREATE TABLE IF NOT EXISTS cleanup_state (
  table_name  TEXT PRIMARY KEY,
  last_run_at BIGINT NOT NULL
);
```

统计聚合（§4.2）在 PG 直接 `GROUP BY` + `date_trunc` 按天桶；sqlite 兜底用整数除法桶（`created_at/86400`）。

### 3.3 查询面

- app 侧（现有路由不变）：`GET /api/v1/apps/{app}/deliveries` 数据源由内存 store 改为「内存热窗 ∪ DB」，合并去重后按 updated_at 排序；分页/过滤参数不变。
- console 侧（新）：`GET /api/v1/console/apps` 列表（含统计摘要）、`GET /api/v1/console/apps/{id}/deliveries`（owner 鉴权）。

---

## 4. 统计面

### 4.1 API（console 鉴权 = JWT；app 不能看别人的）

```
GET /api/v1/console/apps                     → 我的 app 列表（appid/名称/状态/创建时间 + 今日量摘要）
GET /api/v1/console/apps/{id}/stats?window=24h|7d&bucket=1h
  → { total, by_status, by_provider, by_level, by_day:[{ts,total,success,failed}], success_rate }
GET /api/v1/console/apps/{id}/deliveries?offset&limit&status&provider&since&until
  → 与 app 侧 deliveries 同构（复用 Filter）
```

### 4.2 聚合实现

- SQL 聚合（`GROUP BY status/provider/level` + 按天桶），**不在 Go 内存里扫全量**。
- `Timeseries` 语义沿用 logstore 现有 bucket 定义，换数据源。
- 结果不落库，实时算（7 天窗口 × 单 app 量级 < 10⁶ 行，SQLite 可承受；将来量级上来再加预聚合表）。

### 4.3 Dashboard

- 新增「我的应用」区（用户登录后）：
  - App 列表页：卡片或表格 + 今日/7 日量摘要 + 状态徽标；
  - App 详情页：成功/失败趋势（ChartLine 折线，复用 echarts）、渠道分布（饼或条）、状态分布、最近投递表（可按状态/渠道过滤，跳详情）；
  - 凭证管理：创建 app 弹窗（一次性展示 secret + 复制警示）、轮换（新旧并存提示）、吊销（二次确认）、签名开关。
- 管理员视角的 AppsPage 保持不变（全局面）；用户视角是它的收窄。

---

## 5. 简报（数据统计简报，非通知聚合）

### 5.1 定位

- `core/digest` 已占「通知内容聚合」（同窗口多条合并成一条）。本模块命名 **`core/brief`（简报）**，数据统计面，两不相干。

### 5.2 内容（每 app 一段）

```
[Herald 周报] app=ordersvc (her_ab12…)
时间窗: 12-01 ~ 12-07
发送 1,204 ｜ 成功 98.6% ｜ 失败 17 ｜ 去重拦下 89
渠道: feishu 612 / email 401 / webhook 191
失败 TOP: feishu timeout ×12, smtp relay denied ×5
趋势: 较上周 +12%（附 mini 趋势行）
```

### 5.3 机制

- 触发：`brief.Loop`（模式对齐 digest.FlipLoop：daily/weekly + HH:MM + 时区；默认关，`brief.enabled` 开）。
- 聚合：SQL 按 app × 窗口算 §4.1 同款指标 + 失败 TOP（last_error 归并，复用 `core/errclass` 归类）。
- 投递：**Herald 自己推给自己**——简报作为一条普通通知走现有 provider 链（飞书/wecom/email webhook 任配，收件人=owner 用户绑定的渠道），dogfood 一次打通「数据面→通知面」。
- 用户可 per-app 开关简报与渠道（默认继承用户级设置）。

---

## 6. 配置项汇总（config.yaml 新增）

```yaml
# 存储（用户令 2026-12-04：PostgreSQL 优先，sqlite 兜底）
store:
  dialect: postgres            # postgres | sqlite
  dsn: postgres://herald:***@localhost:5432/herald?sslmode=disable
  max_open_conns: 10

# App 平台（用户自助注册 + 凭证 + 历史 + 统计简报）
app_platform:
  registration: open          # open | approval（默认 open）
  max_apps_per_user: 20
  secret_signature_default: false   # 新 app 是否默认启用 HMAC 签名
history:
  retention_days: 7           # 用户拍板：默认 7 天
brief:
  enabled: false
  schedule: { mode: weekly, weekday: mon, time: "09:00", tz: Asia/Shanghai }
  channel: feishu             # 简报自投递渠道（复用 provider）
```

---

## 7. 安全边界

- secret 哈希落库（sha256），明文仅创建/轮换响应出现一次；日志/错误面永不落 secret。
- App 侧查询按 `source=app:<命名空间>` 收窄，Console 侧强制 owner 校验，保持跨 App 隔离。
- 公共 App API 域名仅暴露 App 路由，按认证后的 App 身份执行配额。鉴权、共享计数和副本验收见 §2.4。
- 登录/注册复用 core/auth 登录限流；注册接口单独限流（IP 维度，防灌水）。
- approval 模式下注册用户默认禁用，管理员放行后可建 app。
- 吊销即时生效：credential 查询走 store 实时读（对齐现有 dynamicKeys 模式），不做长缓存。

---

## 8. 里程碑拆分（供 todo 派单）

| 里程碑 | 内容 | 依赖 |
|---|---|---|
| M1 凭证底座与独立接入 | PostgreSQL 正式启动、六表迁移、双 key 轮换与凭证实时生效、独立 App API 域名和按 AppID 的共享配额，随后验证多副本鉴权及触发一致性 | 无 |
| M2 用户注册 | 注册/登录（复用 JWT）+ registration 开关 + 限流 + console 鉴权中间件 | M1 |
| M3 历史落库 | 终态异步落库、7 天清理、App／Console 查询合并数据库与热窗，以及 Worker 终态的跨副本查询验收 | M1 |
| M4 统计面 | console stats API（SQL 聚合）+ Dashboard「我的应用」列表/详情/趋势图 | M3 |
| M5 简报 | core/brief Loop + 失败 TOP 归并 + 自投递 + per-app 开关 | M4 |
| M6 签名增强 | X-Herald-Signature 校验（Stripe 格式）+ per-app 开关 + nonce LRU | M1 |
| M7 移动端服务面 | `POST /api/v1/mobile/register-device`（user JWT + platform + push_token 绑 user）+ `hmspush` provider（鸿蒙 Push Kit，AGC REST 上行）+ 设备表（user_devices） | M2 |
| M8 Android 客户端 | `apps/android`：Kotlin + Jetpack Compose；FCM（海外）/JPush（国内）；登录/通知列表/统计/推送接收 | M7 |
| M9 iOS 客户端 | `apps/ios`：Swift + SwiftUI；APNs；功能同 M8 | M7 |
| M10 鸿蒙客户端 | `apps/harmony`：ArkTS + ArkUI（HarmonyOS NEXT 纯血）；Push Kit；功能同 M8 | M7 |

每个里程碑验收 = 功能走查 + `go test ./...` 全绿 + dashboard 对应页面真机截图；移动端里程碑验收 = **Android/鸿蒙模拟器**跑通登录收推送 + 列表/统计页模拟器截图（iOS 无 CI，用户真机自验）。

---

## 8.1 移动端（Android / iOS / 鸿蒙，原生三端）

用户令 2026-12-04：移动端 Android / iOS / 鸿蒙全部**原生开发**，不用跨端框架（Flutter/RN/uni-app 均否）。

### 目录结构

```
apps/                      # 移动端（原生三端，每端独立工程）
├── android/               # Kotlin + Jetpack Compose（Gradle/AGP）
├── ios/                   # Swift + SwiftUI（Xcode/SwiftPM）
├── harmony/               # ArkTS + ArkUI（DevEco Studio/hvigor）
└── shared/                # 三端共享物：API 约定、推送协议、设计 tokens
```

- `apps/` 与 `apps-sdk/`（服务端 Go 集成 SDK）职责不同、互不引用；README 注明避免混淆。
- Go CI 零改动（`go build ./...` 天然忽略非 Go 目录）；三端 CI 接线（用户令 2026-12-04：iOS 不做 CI 测试，Android/鸿蒙用模拟器/模拟器跑测试）：
  - android：GitHub Actions ubuntu（`./gradlew assembleDebug`）+ **Android Emulator** 跑 instrumented test（connectedDebugAndroidTest）
  - ios：**不做 CI 测试**（无 mac runner 需求时仅本机 Xcode 本地验证；构建/发布由用户手工触发，不占 CI 腿）
  - harmony：**自托管 runner**（fleet 的 Windows 机装 DevEco CLI，`hvigorw assembleHap`）+ **HarmonyOS 模拟器/Emulator** 跑测试（DevEco 自带）；GitHub 无预装鸿蒙工具链

### 三端技术栈与推送通道

| 端 | 语言/UI | 推送 | 构建 |
|---|---|---|---|
| Android | Kotlin + Jetpack Compose | FCM（海外）/ JPush·个推（国内，服务端已有 provider） | Gradle + AGP |
| iOS | Swift + SwiftUI | APNs（服务端已有 provider） | Xcode + SwiftPM |
| 鸿蒙 | ArkTS + ArkUI（HarmonyOS NEXT 纯血） | **Push Kit（华为 AGC）**——服务端缺此 provider，M7 补 `hmspush` | DevEco + hvigor |

鸿蒙要点：HarmonyOS NEXT 脱离 AOSP，Android APK 无法安装，必须独立 ArkTS 工程；Push Kit 需华为开发者账号 + AppGallery Connect 配置。

### 第一版功能范围（三端一致，刻意收窄）

1. 登录（用户账号，复用 core/auth JWT——移动端是 Herald 的**客户端**，不是集成方 app，不走 appid/secret 签名）
2. 通知列表（app 推送历史，复用 console deliveries API）
3. 统计与简报查看（复用 console stats API）
4. 推送接收 + 点击跳转（device token 绑 user_id）

**不做进端上**：渠道模板管理、创建 app、策略配置——管理动作留在 Web Console。

### 服务端新增面（M7）

- `POST /api/v1/mobile/register-device`：user JWT 鉴权，body = platform(android/ios/harmony) + push_token + app_version；落 `user_devices` 表（user_id, platform, push_token, last_seen_at）
- `hmspush` provider：对齐 AGC Push Kit REST（OAuth2 服务端凭证 + 消息上行），配置字段 `{project_id, client_id, client_secret, endpoint}`
- 下发路由：按 user 的 devices 逐端分发（同一用户多设备全推，与现有 audience 渠道选择正交）

---

## 9. 明确不做（本期）

- 非对称凭证（RSA/证书）：微信系趋势，但 Herald 集成方规模用不上，留到有第三方生态需求再评估。
- 请求内容加密（AES-GCM）：TLS 已覆盖传输面。
- 计费/配额：无商业化需求。
- 公开 pk/sk 双 key 拆分（Novu inbox 模式）：等订阅者客户端面（inbox）立项时一并设计。
- MySQL/MongoDB 等其他库：只保 PG + sqlite 两档（用户令「至少支持 PG」），不加第三方言。
- 在线 sqlite→PG 迁移工具：存量用户用 pgloader 一次性自迁，不开发迁移器。
- 跨端移动框架（Flutter/React Native/uni-app/KMP）：用户令 2026-12-04，三端一律原生。
- 鸿蒙兼容 HarmonyOS 4 及以下（可跑 APK 的版本）：只做 HarmonyOS NEXT 纯血 ArkTS，双工程不维护。

---

## 10. 组织多租户（2026-12-18 用户令：团队共享）

对标 Vercel Teams / GitHub Orgs 的「组织拥有资源、成员按角色共享」。与 Novu/Knock 通知分组键 "tenant" 概念无关，本层统一命名 org 避免撞名。

### 10.1 数据模型（双方言迁移，纪律同 §3.2）

- `orgs`：`org_id TEXT PK`（`org_` 前缀，复用 M1-03 crockford 生成器）、`name TEXT NOT NULL`、`created_by TEXT NOT NULL`（username）、`created_at BIGINT NOT NULL`
- `org_members`：`(org_id, user_id)` 复合主键、`role TEXT NOT NULL`（owner|admin|developer|viewer）、`created_at`；两侧 FK ON DELETE CASCADE
- `apps` 增列 `org_id TEXT NULL REFERENCES orgs(org_id)`：NULL=个人 app（owner_user_id 语义原样，存量零迁移），非空=归组织
- 拍板（2026-12-18）：角色四档够用，不做 org 内 per-app 细粒度 ACL

### 10.2 角色权限矩阵

| 动作 | owner | admin | developer | viewer |
|---|---|---|---|---|
| 看统计/历史/简报 | ✅ | ✅ | ✅ | ✅ |
| 建 app / 轮换吊销凭证 | ✅ | ✅ | ✅ | ❌ |
| 成员管理 / 删 app | ✅ | ✅ | ❌ | ❌ |
| 删组织 | ✅ | ❌ | ❌ | ❌ |

### 10.3 鉴权改造（唯一触点）

M2-03 的 `consoleAppForCaller` owner 门扩一条分支：`app.org_id` 非空 → 查 `org_members(org_id, caller)` 取角色判权；NULL 走原 owner 路径。个人 app 与全部现有测试零改动。投递链、队列、provider 全不动。成员关系查询失败 fail-closed（拒绝而非放行）。

### 10.4 跨 AppID 聚合统计

`GET /api/v1/console/orgs/{org}/stats?window=24h|7d`

- 复用 M4-01 `AppDeliveryStats` 聚合，过滤从单 app 改 `app_id IN (SELECT app_id FROM apps WHERE org_id = ?)`
- 响应增 per-app 分解（逐 app total/delivered/failed/success_rate）
- 口径/时区/环比沿用 M3-00 与 M4-03（24h 带前窗环比、7d 仅趋势）
- 鉴权 = org_members viewer 及以上；非成员 404 不泄漏存在性

### 10.5 组织级简报（拍板 2026-12-18：不配置默认发 owner+admin）

- `core/brief` 增 org 模式：汇总头（组织全量指标+环比）+ per-app 段落（复用 §5.2 文案）
- 收件人默认 = org owner + admin；org 可显式配置额外接收人（`org_brief_recipients` 预留字段）
- 去重台账：`org_briefs UNIQUE(org_id, window_until)` 与 app_briefs 同型，跨副本语义同 §5.3
- per-org 开关（默认关）+ 预览只渲染不发送

### 10.6 Dashboard

- 侧栏组织切换器（个人 / 各 org）+ 成员管理页（邀请 / 改角色 / 移除）
- 组织总览页：跨 app KPI 卡（带环比）+ 渠道堆叠趋势 + per-app 排行（量/失败率），复用 M4-03 图表组件与下钻跳转

### 10.7 明确不做（首版）

- org 内 per-app 细粒度 ACL（四档角色够用）；跨 org 聚合；计费/配额按 org；org 级 API key（凭证仍挂 app 不挂 org）
