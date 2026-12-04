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

- **默认**：`Authorization: Bearer her_sk_...`（现 `appSecret(r)` 通路不变，加 appid 维度后变为 `X-Herald-AppId` + Bearer）。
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

---

## 3. 数据：历史落库（7 天）

### 3.1 决策

- **保留期默认 7 天**（用户拍板），配置项 `history.retention_days`，过期由每日清理 job 删除。
- 内存环形缓冲（logstore/deliverystore）保留，定位**热窗口**；sqlite 为**历史真源**。
- 写路径：投递状态终态（success/failed/dead）时异步落库（带缓冲 channel + 单写协程），不阻塞投递主链；进程退出前 flush 尽力而为。

### 3.2 表（sqlite，internal/store 迁移续写）

```sql
app_secrets(        -- §2.1 凭证（哈希落库，双 key 轮换）
  id TEXT PRIMARY KEY, app_id TEXT NOT NULL,
  secret_hash TEXT NOT NULL,        -- sha256_hex(secret)
  summary TEXT,                     -- 前 8 位摘要（列表展示用，不含可逆信息）
  scopes TEXT NOT NULL,             -- json: ["trigger","query","config"]
  environment TEXT DEFAULT 'default',  -- §0.1 Knock 同构：预留多环境
  status TEXT NOT NULL,             -- active | revoked
  created_at INTEGER NOT NULL, revoked_at INTEGER,
  last_used_at INTEGER);
CREATE INDEX idx_app_secrets_app ON app_secrets(app_id, status);

apps(               -- §2 app 主表
  app_id TEXT PRIMARY KEY,          -- her_xxxx
  owner_user_id TEXT NOT NULL,
  display_name TEXT NOT NULL,
  environment TEXT DEFAULT 'default',  -- 预留，首版恒 'default'
  signature_enabled INTEGER DEFAULT 0, -- §2.2 可选 HMAC 签名开关
  status TEXT NOT NULL,             -- enabled | disabled
  created_at INTEGER NOT NULL);

app_events(          -- 事件面：app 上报的原始事件
  id TEXT PRIMARY KEY, app_id TEXT NOT NULL,
  kind TEXT, target TEXT, urgency TEXT, title TEXT,
  created_at INTEGER NOT NULL);
CREATE INDEX idx_app_events_app_time ON app_events(app_id, created_at);

app_deliveries(      -- 投递面：终态快照（对齐 deliverystore.Delivery 字段）
  id TEXT PRIMARY KEY, app_id TEXT NOT NULL,
  provider TEXT, status TEXT, level TEXT,
  retry_count INTEGER, last_error TEXT,
  audience_id TEXT, category TEXT, source TEXT,
  event_id TEXT, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
CREATE INDEX idx_app_deliveries_app_time ON app_deliveries(app_id, updated_at);

cleanup_state(       -- 清理水位，防重复扫全表
  table_name TEXT PRIMARY KEY, last_run_at INTEGER);
```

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
- app 侧查询强制 `source=appid` 收窄，console 侧强制 owner 校验——**跨 app 不可见**。
- 登录/注册复用 core/auth 登录限流；注册接口单独限流（IP 维度，防灌水）。
- approval 模式下注册用户默认禁用，管理员放行后可建 app。
- 吊销即时生效：credential 查询走 store 实时读（对齐现有 dynamicKeys 模式），不做长缓存。

---

## 8. 里程碑拆分（供 todo 派单）

| 里程碑 | 内容 | 依赖 |
|---|---|---|
| M1 凭证底座 | store 三表迁移（users 扩展/apps/app_secrets）+ Registry runtime 写入面 + appid/secret 生成与双 key 轮换 API | 无 |
| M2 用户注册 | 注册/登录（复用 JWT）+ registration 开关 + 限流 + console 鉴权中间件 | M1 |
| M3 历史落库 | 终态异步落库 + 7 天清理 job + app/console 查询面切 DB∪热窗 | M1 |
| M4 统计面 | console stats API（SQL 聚合）+ Dashboard「我的应用」列表/详情/趋势图 | M3 |
| M5 简报 | core/brief Loop + 失败 TOP 归并 + 自投递 + per-app 开关 | M4 |
| M6 签名增强 | X-Herald-Signature 校验（Stripe 格式）+ per-app 开关 + nonce LRU | M1 |

每个里程碑验收 = 功能走查 + `go test ./...` 全绿 + dashboard 对应页面真机截图。

---

## 9. 明确不做（本期）

- 非对称凭证（RSA/证书）：微信系趋势，但 Herald 集成方规模用不上，留到有第三方生态需求再评估。
- 请求内容加密（AES-GCM）：TLS 已覆盖传输面。
- 计费/配额：无商业化需求。
- 公开 pk/sk 双 key 拆分（Novu inbox 模式）：等订阅者客户端面（inbox）立项时一并设计。
