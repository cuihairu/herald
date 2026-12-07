# 配置

## 配置文件

Herald 使用 YAML 配置文件（`config.yaml`）。

## 运行模式

Herald 使用统一二进制，通过子命令区分运行模式：

```bash
# 调度器模式（API + Queue + 本地 Worker）
heraldd serve --config config.yaml

# 远程 Worker 模式（从共享 Queue 消费任务）
heraldd worker --config worker.yaml
```

## 完整配置示例

### 调度器配置（scheduler.yaml）

```yaml
# 服务配置
server:
  addr: ":8080"
  timeout: 30s
  public_base_url: ""              # 可选：serve 被网关前置到独立域名时对外的裸 origin（留空保持相对路径；feed 地址与 RSS 频道链接使用它）

# Provider 配置
providers:
  # 日志 Provider（默认启用）
  log:
    type: log
    enabled: true
    config:
      name: "log"

  # Telegram 机器人
  telegram:
    type: telegram
    enabled: true
    config:
      token: "$TELEGRAM_BOT_TOKEN"
      chat_id: "$TELEGRAM_CHAT_ID"
      # 可选：自建 Bot API 服务器或镜像（默认 https://api.telegram.org）
      # api_url: "https://my-bot-api.example.com"

  # 飞书
  feishu:
    type: feishu
    enabled: false
    config:
      webhook_url: "$FEISHU_WEBHOOK_URL"
      # 可选：卡片模式（投递告警时发带「确认告警」按钮的交互卡片，
      # 需配合 card_callback 回调端点，见「飞书卡片按钮回调（P3）」）
      # interactive_cards: true

  # 企业微信
  wecom:
    type: wecom
    enabled: false
    config:
      webhook_url: "$WECOM_WEBHOOK_URL"

  # 钉钉
  dingtalk:
    type: dingtalk
    enabled: false
    config:
      access_token: "$DINGTALK_ACCESS_TOKEN"
      secret: "$DINGTALK_SECRET"

  # Slack
  slack:
    type: slack
    enabled: false
    config:
      webhook_url: "$SLACK_WEBHOOK_URL"

  # Discord
  discord:
    type: discord
    enabled: false
    config:
      webhook_url: "$DISCORD_WEBHOOK_URL"
      # 或使用 bot API
      bot_token: "$DISCORD_BOT_TOKEN"
      channel_id: "$DISCORD_CHANNEL_ID"
      # 可选：自建/代理 Bot API（默认 https://discord.com/api/v10）
      # api_url: "https://my-discord-api.example.com"

  # 邮件
  email:
    type: email
    enabled: false
    config:
      host: "smtp.gmail.com"
      port: 587
      username: "$EMAIL_USERNAME"
      password: "$EMAIL_PASSWORD"
      from: "$EMAIL_FROM"
      from_name: "Herald"

  # Webhook
  webhook:
    type: webhook
    enabled: false
    config:
      url: "$WEBHOOK_URL"
      method: "POST"

  # 阿里云短信
  aliyunsms:
    type: aliyunsms
    enabled: false
    config:
      access_key_id: "$ALIYUN_ACCESS_KEY_ID"
      access_key_secret: "$ALIYUN_ACCESS_KEY_SECRET"
      sign_name: "$ALIYUN_SMS_SIGN_NAME"
      region: "cn-hangzhou"

  # 腾讯云短信
  tencentsms:
    type: tencentsms
    enabled: false
    config:
      secret_id: "$TENCENT_SECRET_ID"
      secret_key: "$TENCENT_SECRET_KEY"
      app_id: "$TENCENT_SMS_APP_ID"
      region: "ap-guangzhou"

  # 网易云信短信
  neteasesms:
    type: neteasesms
    enabled: false
    config:
      app_key: "$NETEASE_APP_KEY"
      app_secret: "$NETEASE_APP_SECRET"

  # 微信个人推送（Server酱/PushPlus/WxPusher）
  wechat:
    type: wechat
    enabled: false
    config:
      send_key: "$WECHAT_SERVERCHAN_SEND_KEY"

# 路由配置
routes:
  error:
    - log
  warning:
    - log
  info:
    - log

# 队列配置
# queue.type 缺省时默认 redis（多副本形态，设计 §2.5）：此时必须配置
# queue.redis.addr，缺失会直接拒起，不会静默回落单机队列。单机开发请
# 保留下面的显式 memory。
queue:
  type: memory          # memory | redis | nats（缺省默认：redis）
  size: 10000           # 队列容量
  workers: 0            # 本地 Worker 数量（0 = 自动，默认 CPU核心数*2+1）
  # redis:              # type=redis 时需要配置（addr 必填）
  #   addr: "localhost:6379"
  #   password: ""      # 可选
  #   db: 0             # 可选
  #   stream: "herald:tasks"
  #   group: "herald-workers"
  # nats:               # type=nats 时需要配置（addr 必填）
  #   addr: "localhost:4222"
  #   token: ""          # 可选
  #   stream: "HERALD-TASKS"
  #   subject: "herald.tasks"
  #   consumer: "herald-workers"

# 重试配置
retry:
  max: 3
  backoff: exponential
  initial_delay: 1s
  max_delay: 1m

# 去重配置
dedup:
  enabled: true
  window: 5m

# 通知规则种子（可选）
# 规则在去重之后、路由解析之前对每条通知求值；命中 active 规则且调用方
# 未显式指定 channels 时，改走规则的渠道路径；shadow 规则只记录不投递。
rules:
  - id: prod-fail-rate            # 1-64 字符：字母、数字与 . _ -
    match: 'params.fail_rate > 0.05 && params.env == "prod"'
    mode: shadow                  # shadow（默认，观察）| active | off
    for: 3m                       # 可选：持续判定防抖，见「for 持续判定」
    group_by: [env, service]      # 可选：同组事件折叠计数 + 摘要，见「group_by 聚合通知（P2）」
    # group_interval: 10m         # 可选：组静默期，默认 5m，需配合 group_by
    # silence: {start: "22:00", end: "06:00"}   # 可选：每日静默窗，见「silence 静默窗（P2）」
    route:                        # steps 按序求值，首个 match 命中生效
      - match: 'level == "error"'
        channels: [oncall]
      - channels: [devops]        # match 留空 = 恒命中的兜底 step
  - id: leaf-service-unreachable
    match: 'type == "alert" && params.service == "api"'
    mode: active
    inhibit:                      # 可选：根因在场时抑制本规则，见「inhibit 抑制（P2）」
      source: prod-fail-rate      #   根因规则的 id
      equal: [env]                #   这些字段值相同才抑制
      # ttl: 30m                  #   在场条目存活期，默认 30m
    route:
      - channels: [devops]
  - id: prod-disk-down            # 带升级链的规则，见「escalation 升级链（P3）」
    match: 'type == "alert" && params.check == "disk"'
    mode: active
    escalation:                   # ack_timeout 内无确认 → 升级到 to 渠道
      ack_timeout: 5m             #   可选，默认 5m，上限 24h
      to: [phone-bridge]          #   升级渠道（如 webhook 桥接的电话网关）
    route:
      - channels: [oncall]

# 默认策略（可选：allow | deny，默认 allow）
# 无 active 规则命中时通知的去向：allow 保持静态路由，deny 直接扣下。
# rules_default_policy: allow

# 规则持久化文件（可选）
# 设置后通过 API 对规则的新增/修改/删除会落盘到该 JSON 文件，重启自动恢复；
# 不设置时规则仅保存在内存中（rules 种子仍然生效）。
# rules_store: ./data/rules.json

# 规则状态存储（可选，for 持续判定与 group_by 聚合使用）
# type: memory（默认，单实例，进程重启后进行中的窗口重新计时）
# type: redis（多实例/重启共享窗口与组状态，连接参数如下）
# rules_state:
#   type: redis
#   addr: "localhost:6379"
#   # password: "..."
#   # db: 0

# 通知群组种子（可选）：命名受众，任何渠道位都可以写 "group:<id>" 引用
# groups:
#   - id: ops-oncall
#     description: 值班花名册
#     members:
#       - channel: feishu            # 成员渠道（provider 名、channels 块名或静态路由渠道）
#         recipients: ["@zhang"]     # 可选：钉选收件人，覆盖渠道默认目标
#       - channel: sms-duty

# 群组持久化文件（可选）
# 设置后通过 API 对群组的增删改会落盘到该 JSON 文件，重启自动恢复；
# 不设置时群组仅保存在内存中（groups 种子仍然生效）。
# groups_store: ./data/groups.json

# 受众持久化文件（可选）
# 设置后通过 API 对 audiences 的增删改会落盘到该 JSON 文件，重启自动恢复；
# 不设置时 audiences 仅保存在内存中（audiences 种子仍然生效，recipients 始终是纯配置）。
# audiences_store: ./data/audiences.json

# 值班表持久化文件（可选）
# 值班表由外部排班系统通过 API 推送（无 YAML 种子——它是推送数据不是配置）；
# 设置后推送的排班时段落盘到该 JSON 文件，重启自动恢复；
# 不设置时值班表仅保存在内存中（重启后等排班系统重推）。
# rosters_store: ./data/rosters.json

# 升级链待决记录持久化（可选）
# 设置后 escalation 的待决升级落盘到该 JSON 文件，重启时恢复：
# 已过期的补发升级（停机期间的 ack 仍会被尊重），未到期的按剩余时间重建定时器。
# 不设置时待决升级仅保存在内存中（重启即丢，等于放弃升级）。
# escalation_store: ./data/escalations.json

# 事故台账容量（可选，默认 1000）
# 规则路由投递开事故、ack/恢复关事故，见「事故台账与恢复摘要（P3）」。
# 超限只淘汰已关闭的旧事故，open 状态的事故不参与容量淘汰。
# incident_limit: 1000

# 飞书卡片按钮回调（可选）
# 交互卡片的「确认告警」按钮回调到 POST /api/v1/callbacks/feishu，
# 走与 ack API 相同的身份与存储（ack 记录、升级取消、事故台账）。
# encrypt_key 是飞书开放平台配置回调时生成的「Encrypt Key」：
# 加密回调用它解密，卡片动作只有配置后才落账——明文卡片动作无论是否配置一律 401
# （该密钥是端点唯一的凭据）。URL 验证挑战始终应答。
# card_callback:
#   encrypt_key: "$FEISHU_ENCRYPT_KEY"

# Provider 限流（可选，token bucket）
# 投递前按 provider 取令牌；规则引擎会把一条事件扇出到多个渠道，
# 限流是渠道风暴的最后安全阀。不配置 = 不限流。
# providers:
#   oncall:
#     type: feishu
#     config: { webhook_url: "..." }
#     rate_limit:
#       rate: 10      # 每秒补充令牌数
#       burst: 100    # 桶容量（允许的突发量）

# WebSocket 配置（远程 Worker 管理通道）
websocket:
  addr: ":8081"
  # auth_token: "$WORKER_TOKEN"  # 远程 Worker 共享令牌；非回环绑定必填
  read_timeout: 60s
  write_timeout: 60s
  ping_interval: 20s
  max_message_size: 1048576   # 单帧字节上限，默认 1 MiB
  # allowed_origins:       # WebSocket 允许的来源列表
  #   - "https://your-domain.com"
  #   - "*"                 # 允许所有来源（仅开发环境）
  # 未配置时默认允许 localhost/127.0.0.1

# 模板定义
templates:
  # 服务器告警模板
  server_alert:
    name: "服务器告警"
    title: "【告警】{{.Level}} - {{.Service}}"
    level: "error"
    fields:
      - label: "服务器"
        value: "{{.Server}}"
        type: "text"
      - label: "错误信息"
        value: "{{.Error}}"
        type: "text"
      - label: "时间"
        value: "{{.Timestamp}}"
        type: "text"

  # 部署通知模板
  deploy_notify:
    name: "部署通知"
    title: "部署完成: {{.Env}} 环境"
    level: "info"
    fields:
      - label: "环境"
        value: "{{.Env}}"
        type: "text"
      - label: "版本"
        value: "{{.Version}}"
        type: "text"
      - label: "分支"
        value: "{{.Branch}}"
        type: "text"
      - label: "耗时"
        value: "{{.Duration}}"
        type: "text"
```

### 远程 Worker 配置（worker.yaml）

远程 Worker 从共享 Queue 消费任务，需要使用 `redis` 类型的队列：

```yaml
# 队列配置（必须与调度器使用相同的 Queue 后端）
queue:
  type: redis
  workers: 0            # Worker 数量（0 = 自动，默认 CPU核心数*2+1）
  redis:
    addr: "localhost:6379"
    stream: "herald:tasks"
    group: "herald-workers"

# Worker 控制面连接（推荐写法：显式给出调度器 WebSocket 地址）
worker:
  id: "worker-01"             # 可选，缺省自动生成
  server_url: "ws://localhost:8081/worker"   # 调度器管理通道（注意带 /worker 路径）
  auth_token: "$WORKER_TOKEN"  # 必须与调度器 websocket.auth_token 一致

# 兼容写法：不配 worker.server_url 时回退到 websocket.addr（自动补 /worker 路径）
websocket:
  addr: "localhost:8081"

# Worker 本地 Provider（可选）
providers:
  wechatmp:
    type: wechatmp
    enabled: true
    config:
      app_id: "$WECHAT_APP_ID"
      app_secret: "$WECHAT_APP_SECRET"
```

## 队列配置说明

| 字段 | 类型 | 默认值 | 说明 |
|------|------|--------|------|
| `type` | string | `redis` | 队列类型：`memory`（单机）、`redis`（分布式，缺省）或 `nats`（JetStream 备选）。`redis` 需 `queue.redis.addr`、`nats` 需 `queue.nats.addr`，缺失拒起 |
| `size` | int | `10000` | 队列容量 |
| `workers` | int | `CPU*2+1` | 本地 Worker 并发数 |

`queue.timeout` 是保留键，当前没有任何队列实现读取它（Redis 队列内部使用固定的
命令超时）；配置了不会生效。

### 部署模式对照

| 场景 | queue.type | 说明 |
|------|-----------|------|
| 单机开发/小规模 | `memory`（显式声明） | 所有 Worker 在同一进程内；零配置库默认值（`config.Default`） |
| 分布式/高可用 | `redis`（`queue.type` 缺省时的默认值） | 调度器和 Worker 可以独立部署；`queue.redis.addr` 必填，缺失拒起 |
| 分布式（NATS JetStream 备选） | `nats` | 同样的独立部署形态；`queue.nats.addr` 必填；该后端的延迟重试等待是进程内的 |

### NATS 队列要求

- **后端**：NATS JetStream（durable pull consumer，多 Worker 竞争同一 durable 消费者 = consumer group 语义）
- **投递裁决**：可重试 Nack 映射 NAK（即时重投），终态 Nack 映射 TERM（永不再投）
- **延迟重试等待**（`Schedule`）在该后端是进程内的：到期条目由下一次 `Pop` 发布；重启会放弃尚未到期的等待（redis 后端会持久化它们）

### Redis 队列要求

- **最低版本**：Redis 6.2+（Streams 与 Consumer Groups 需 5.0+，延迟重试的 `ZRANGE ... BYSCORE` 需 6.2+）
- Redis Streams 的 `XADD`、`XREADGROUP`、`XACK` 命令是核心依赖

## 环境变量

provider config 里以 `$` 开头的字符串值会在加载时展开为同名环境变量的值：

```yaml
providers:
  telegram:
    config:
      token: "$TELEGRAM_BOT_TOKEN"
```

> 注意：`"${VAR_NAME}"` 带花括号的写法**不会被展开**：Herald 按首个 `$` 之后的全部字符作为变量名查找（即 `{VAR_NAME}`），找不到时原样保留。请使用 `$VAR_NAME` 形式。

## 规则配置说明

`rules` 是可选配置；不配置时通知行为与静态路由完全一致。

### 表达式环境

| 标识符 | 含义 |
|--------|------|
| `type` | 通知类型（`Notification.Type`） |
| `level` | 通知级别 |
| `title` / `body` | 内联内容（模板渲染前的直接内容；模板渲染产物不参与匹配） |
| `params` | 模板参数 map，如 `params.fail_rate` |

### 安全边界

- 表达式在加载/保存时**编译一次**，语法或类型错误直接拒绝（启动失败/保存失败），运行期只执行编译产物
- 长度 ≤ 2048 字符、AST ≤ 256 节点
- 内置函数与 `range` 操作符被禁用。表达式是对通知环境的纯比较/逻辑运算，无函数调用、无循环

### 影子模式

- 新规则默认 `mode: shadow`：每次通知照常求值，但只记录不投递
- 命中写入投递日志（状态 `shadow`，含 `rule_id`、`would_fire` 与本应走到的渠道），按规则采样（首条 + 每 100 条记录一条），命中总数计入日志统计
- 规则列表的「影子命中」列是累计计数；`GET /api/v1/rules/{id}` 的 `shadow_stats`（控制台「详情」抽屉）另提供近 24 小时/近 7 天窗口计数与最近 20 条命中样本：每条影子命中都进样本环（不受日志采样影响），窗口按整点小时桶累计；同是进程内状态，重启归零
- 观察真实命中量符合预期后切 `mode: active` 生效

### 决策层：动作、优先级与默认策略

- 规则的动作 `action` 决定命中后的去向：`route`（默认，改道到规则的路由渠道）、`allow`（放行，保持原渠道）、`suppress`（抑制，不入队不投递）
- 非路由动作不与有状态语义组合（`for` / `group_by` / `inhibit` / `escalation` / `silence`）。持续判定与聚合都在改道路由上工作，组合只会造成歧义，保存时直接拒绝
- `priority`（可选，默认 0，可为负）：数值大的先求值，同优先级按创建顺序（稳定排序）；第一条 active 命中即为裁决，后续规则不再看
- 默认策略 `rules_default_policy`：一条 active 规则都没命中时，`allow`（默认）保持静态路由，`deny` 把通知扣下（按采样记入投递日志，状态 `suppressed`，无 `rule_id`；「默认策略扣下」与「规则抑制」在日志里可区分）
- 抑制（规则的 `suppress` 或默认策略 `deny`）对显式 `channels` 的通知不生效，显式意图优先；与静默/for/抑制的既有语义一致

### for 持续判定（P2）

- 规则可带 `for: <时长>`（如 `for: 3m`，Go duration 语法，上限 24h）：同一逻辑告警的条件**持续成立达到时长**才真正触发，过滤单点闪断噪声
- 归组粒度：默认通知的完整内容（类型/级别/标题/正文/参数）相同才算同一组，每组独立计时；配置 `group_by` 后改按字段值归组（见下一节）；窗口从组内首条命中起算，后续每次命中判定「首条至今是否已满时长」；调用方显式指定 `channels` 的通知不受 for 拦截（显式意图优先）
- 触发一次后同组静默（不再重复投递），状态过期（`for` + 1 小时）或规则被修改/删除后重新计时；注意：事件驱动判定无法感知「无恢复事件」的闪断；配置 `group_by` 后，静默期内的后续命中会转入组折叠计数，摘要仍然有效
- active 规则的窗口未满时事件被拦下（不入队、不投递，类似去重命中），每次拦下按规则采样记入投递日志（状态 `pending`）；shadow 规则只记录「窗口已满」的命中，影子期看到的就是真实触发节奏
- 窗口状态默认存进程内存（重启后进行中的窗口重新计时）；`rules_state.type: redis` 让多实例共享状态（key 形如 `rule:{id}:state:{group}`，带 TTL 自动回收）
- 状态存储故障时规则按「求值失败」处理（跳过该规则），路由不受影响

### group_by 聚合通知（P2）

- 规则可带 `group_by: [env, service]`（字段取 `params` 里的值，1-8 个，用于归组的字段值相同即同一组；省略 group_by 退回完整内容哈希归组）：**同组的新事件不再逐条投递**，而是折叠计数进当前轮
- 首条事件照常投递并开新一轮；`group_interval`（默认 5m，上限 24h）静默期内的后续事件全部折叠（不入队、不投递，按规则采样记入投递日志，状态 `folded`）
- 静默期结束后**下一事件到来时**结算上一轮：该事件照常投递，同时附带一条合成摘要通知（标题含组标签与折叠总数，正文含起止时间），摘要与事件走相同的渠道路径；纯事件驱动、无后台定时器。若之后再无事件，最后一轮的摘要会在下次事件到来时补上
- 摘要是规则引擎自己产出的合成通知：不再过规则求值（避免宽匹配规则把摘要折回组里）也不过去重
- 调用方显式指定 `channels` 的通知不折叠（显式意图优先）；shadow 规则不模拟折叠（影子只观察条件命中）
- 与 `for` 组合时 for 判定在前：窗口未满事件被拦且不开组轮；触发一次后进入静默的事件转入组折叠计数，摘要计数包含触发首条
- 组状态与 for 窗口同库存放（key 形如 `rule:{id}:group:{group}`，带 TTL 自动回收），存储故障同样按「求值失败」fail-open

### inhibit 抑制（P2）

- 集群挂了会带出几十条「服务不可达」子告警，都是真的，但根因在场时没有行动价值。被抑制规则配置 `inhibit: {source: <根因规则id>, equal: [字段...]}`：**source 规则真实投递时**，把该通知的 equal 字段值组合记为「在场」（key 形如 `rule:{id}:inhibit:{值哈希}`，存 `rules_state`），本规则后续命中且 equal 字段值相同的事件被拦下（不入队，按规则采样记入投递日志，状态 `inhibited`）
- 在场条目按 `ttl`（默认 30m，上限 24h）过期，source 每次投递都续期。事件驱动无定时器：根因停止投递后条目自然过期、抑制解除；「根因恢复后补发摘要」依赖 P3 的恢复感知，本批次不包含
- 判定顺序在 for / group_by 之前：被抑制事件不开组轮、不计时，根因在场时子告警的持续判定与折叠没有意义
- 归组粒度：equal 字段值组合精确匹配（缺字段视为空值）；不同字段值组合互不影响
- source 允许前向引用（先建被抑制规则、后建根因规则，索引自动接上）；禁止自己抑制自己
- 显式 `channels` 的通知不受抑制（显式意图优先）；shadow 规则不检查抑制（影子只观察条件命中）
- 在场读取故障按「求值失败」fail-open（跳过该规则）；写入故障不阻断 source 自己的投递（宁可多投不漏投，错误计入观测）

### silence 静默（P2：静默窗与值班表）

- 规则可带 `silence: {start: "22:00", end: "06:00"}`（HH:MM；可选 `tz` 指定窗口所按时区，缺省进程本地时区）：窗口内该规则**整体冻结**：事件被拦（不入队，按规则采样记入投递日志，状态 `silenced`），for 窗口不计时、组轮不开
- `end` 独占（22:00-06:00 静默到 06:00 整）；`start < end` 为当日窗口，`start > end` 自动理解为跨午夜窗口；零长度窗口（start == end）会被校验拒绝
- 可选 `tz` 为 IANA 时区名（如 `silence: {start: "22:00", end: "06:00", tz: "Asia/Shanghai"}`），窗口按该时区换算，部署在 UTC 容器里也能写「北京时间 22 点后静默」，不必再靠容器 `TZ` 兜底；时区名无法解析（`time.LoadLocation` 不认识）在规则保存时即拒绝。发行镜像已带 `tzdata`（Dockerfile `apk add tzdata`），自建精简镜像时注意保留时区库
- 可选 `match` 表达式限定静默范围，如 `silence: {start: "22:00", end: "06:00", match: 'level != "critical"'}`，窗口内只静默非 critical 事件，critical 照常投递；match 编译失败在规则校验时即拒绝
- **排班对接占位**：静默的日程来源二选一：每日窗口（上面的 start/end/tz）或值班表（`silence: {roster: "ops-oncall"}`，不与 start/end/tz 同用，同用保存即拒绝）。值班表是外部排班系统通过 API 推进 herald 的**绝对时段表**（见下方「值班表 rosters」）；排班轮换、值班人管理都在 herald 之外，herald 只存与判定推送来的时段
- 值班表来源 fail-open：引用的值班表从未推送（前向引用合法）、已被删除、或部署压根没配值班表时，静默门**保持打开**：缺日程数据绝不等于该静默，静默必须是运维显式做的决定，不能是推送管道坏了的副作用
- 日程驱动、无状态：不进 `rules_state`，判定只看当前时刻，不依赖进程重启前后的一致性
- 判定顺序在最前（先于 inhibit / for / group_by）：静默是「整段日程不吵」，与根因在场、持续判定都是不同层面的语义
- 显式 `channels` 的通知不受静默（显式意图优先）；shadow 规则不检查静默（影子只观察条件命中）

### 规则存储与 API（热加载）

- 默认规则只存在内存中（来自 `rules` 种子）；设置 `rules_store: <path>` 后，通过 API 的增删改会原子落盘到该 JSON 文件（tmp + rename），重启自动恢复
- 规则增删改即热加载：保存时编译，编译产物即时替换进活表，下一条通知就用新规则求值，无需重启
- 文件损坏（非法 JSON / 版本不识别）时启动失败并保留现场，不会静默丢弃规则

**API：**

```bash
# 列出规则
curl http://localhost:8080/api/v1/rules

# 创建规则（重复 id 返回 409；表达式编译失败返回 400）
curl -X POST http://localhost:8080/api/v1/rules \
  -H 'Content-Type: application/json' \
  -d '{"id":"p1","match":"level == \"error\"","mode":"active","route":[{"channels":["oncall"]}]}'

# 查看 / 更新 / 删除（URL 中的 id 优先于 body）
curl http://localhost:8080/api/v1/rules/p1
curl -X PUT http://localhost:8080/api/v1/rules/p1 -d '{...}'
curl -X DELETE http://localhost:8080/api/v1/rules/p1
```

**实现偏离说明**：设计文档原定持久化以 SQLite 起步；P1 实际采用 JSON 文件存储（实现同一 `Store` 接口）。理由：规则规模 <100 条、单写者进程、无查询需求，SQLite 的 15MB cgo 依赖不成比例；待 P2 ACK 状态需要真实查询能力时再引入 SQLite，届时接口不变、只换实现。

### 通知群组（`group:` 引用与受众管理）

- 群组是**命名受众**：`id` + 成员列表；每个成员是一个渠道（provider 实例名、`channels` 块名或静态路由渠道）加可选的 `recipients` 钉选（投给该渠道时覆盖默认目标）
- 任何渠道位都可以写 `group:<id>`：通知的显式 `channels`、规则路由渠道、escalation 升级渠道、静态路由目标，投递计划时统一展开成成员渠道列表（见上方完整示例）
- 展开是**单点、扁平**的：成员渠道不允许再写 `group:`（不嵌套，保存时拒绝）；去重键保留 `group:` 引用本身，花名册变更不影响进行中的去重窗口
- 未配置群组管理器（`groups`/`groups_store` 均未设置）时引用 `group:` 即报错，宁可快速失败也不静默丢目标；引用不存在的群组按渠道级失败处理（记入本次投递的 `failed`，不阻断其他目标）
- 群组与规则解耦：规则照常路由到 `group:ops-oncall`，值班换人只改群组花名册，规则不动

**API：**

```bash
# 列出群组
curl http://localhost:8080/api/v1/groups

# 创建群组（重复 id 返回 409；校验失败——空成员/嵌套引用/字段超限——返回 400）
curl -X POST http://localhost:8080/api/v1/groups \
  -H 'Content-Type: application/json' \
  -d '{"id":"ops-oncall","members":[{"channel":"feishu"}],"description":"值班花名册"}'

# 查看 / 更新（整体替换花名册）/ 删除（URL 中的 id 优先于 body）
curl http://localhost:8080/api/v1/groups/ops-oncall
curl -X PUT http://localhost:8080/api/v1/groups/ops-oncall \
  -H 'Content-Type: application/json' \
  -d '{"members":[{"channel":"feishu","recipients":["@zhang"]},{"channel":"sms-duty"}]}'
curl -X DELETE http://localhost:8080/api/v1/groups/ops-oncall
```

- 增删改即时生效（活表替换），下一条通知就用新花名册；持久化与热加载语义同规则存储（`groups_store` 落盘、文件损坏启动失败）

### 值班表 rosters（silence 排班对接占位）

- 值班表是**命名时段表**：`id` + 可选描述 + 排班时段列表（`periods`，每段为绝对时间 `start`/`end`，RFC3339，`end` 独占）。规则的 `silence: {roster: <id>}` 在任一时段内生效，时段覆盖的每一刻该规则整体冻结，语义与静默窗完全一致
- herald **不做排班**：轮换规则、换班、谁在值班都是外部排班系统的事；排班系统算出时段后整表推给 herald（PUT 全量替换），herald 只存、只判。时段乱序推送会被自动排序（Normalize），时段重叠、缺时间戳、零长度时段在保存时拒绝。两次推送抢同一时刻是排班系统的 bug，值得一次响亮的失败而不是静默合并
- 每表至多 512 段（数年的每周维护窗按次推送也够用；超长列表几乎总意味着把历史当排班推了）；清空排班用 DELETE，不用推空表（空表保存会被拒绝）
- 静默门读活表：推送即时生效，下一条通知就按新排班判定；删除值班表后引用它的静默立即失效（fail-open，见上），不会丢告警，只会恢复投递

**API：**

```bash
# 列出值班表
curl http://localhost:8080/api/v1/rosters

# 推送 / 全量替换值班表（重复 id 返回 409；时段校验失败返回 400）
curl -X POST http://localhost:8080/api/v1/rosters \
  -H 'Content-Type: application/json' \
  -d '{"id":"ops-oncall","description":"周末值班","periods":[
        {"start":"2026-10-10T09:00:00+08:00","end":"2026-10-10T18:00:00+08:00"},
        {"start":"2026-10-11T09:00:00+08:00","end":"2026-10-11T18:00:00+08:00"}]}'

# 查看 / 替换 / 删除（URL 中的 id 优先于 body）
curl http://localhost:8080/api/v1/rosters/ops-oncall
curl -X PUT http://localhost:8080/api/v1/rosters/ops-oncall -d '{...}'
curl -X DELETE http://localhost:8080/api/v1/rosters/ops-oncall
```

- 持久化与热加载语义同规则存储（`rosters_store` 落盘、文件损坏启动失败）；未配置 `rosters_store` 时仅内存保存

### ACK 告警确认（P3）

`POST /api/v1/alerts/{id}/ack` 记录告警确认（把「通知已送达」和「事故有人负责」区分开：前者是投递系统的职责，后者是告警系统的职责）：

```bash
# 确认告警（acked_by 可选，记录确认人）
curl -X POST http://localhost:8080/api/v1/alerts/incident-123/ack \
  -H 'Content-Type: application/json' \
  -d '{"acked_by": "alice"}'

# 查询确认状态
curl http://localhost:8080/api/v1/alerts/incident-123
```

- `{id}` 是调用方的告警身份：调用方在通知 params 里带的业务告警 id，同一告警的多次通知用同一 id 确认一次即可
- 确认是幂等的：同一 id 重复确认保留首次记录（确认时间是事实，不是计数器）

### 飞书卡片按钮回调（P3）

飞书 provider 配置 `interactive_cards: true` 后，**带告警身份的投递**改为交互卡片：级别着色标题 + 正文 + 「确认告警」按钮（按钮 payload 携带投递任务里的 alert_id）。点击按钮，飞书把动作回调到 `POST /api/v1/callbacks/feishu`：

- 回调端点**不在 API token 鉴权之后**（调用方是飞书服务器，凭据是回调加密密钥）；未配置 ack store 时返回 503
- 首次在飞书开放平台配置回调地址时的 URL 验证挑战（`url_verification`）自动应答
- 回调体只以加密模式携带动作（`encrypt` 字段，用 `card_callback.encrypt_key` 的 SHA-256 做 AES-256-CBC 解密）；加密回调在未配置密钥时折叠为统一 400，明文卡片动作无论是否配置密钥一律 401——该密钥是本端点唯一的凭据，未配置时不存在任何经认证的路径（URL 验证挑战始终应答）
- 按钮确认与 ack API 走完全相同的链路：同一条 ack 记录（幂等，首认获胜）、取消待决升级、标记事故台账；`acked_by` 记录点击人的 open_id，来源标记 `feishu_card`
- 没有 alert_id 的投递（或交互开关关闭）保持纯文本消息不变，卡片只为确认按钮而生

### escalation 升级链（P3）

规则可带 `escalation: {ack_timeout: 5m, to: [phone-bridge]}`：ack_timeout 内无人确认时把告警重投到更宽的 to 渠道（电话渠道以 webhook 桥接外部电话网关实现，herald 不内置运营商集成）。

- 告警身份取通知 `params.alert_id`（调用方的业务 id，与 ack API 同一身份空间）；未提供时退回内容指纹（同内容告警身份一致，但显式提供 alert_id 才好确认）
- 规则路由的投递出去后开一个 ack_timeout 窗口；同一告警再次投递会重置窗口（升级看的是「最新一条也没人看」）；窗口内通过 ack API 确认则升级取消
- 到点未确认 → 合成升级通知投递到 to 渠道（标题 `[Escalation]` + 原标题，正文含规则、告警 id 与超时时长）；升级通知不过规则求值也不过去重：升级的本意就是重复一条已发出的告警
- **超时判定是定时器语义**（P2 全部语义都是事件驱动，唯独升级必须在没有后续事件时也能动作）：待决升级持久化到 `escalation_store`，重启时恢复：已过期的补发升级（停机期间的 ack 仍被尊重），未到期的按剩余时间重建定时器；不配置 `escalation_store` 时重启即放弃待决升级
- 双重保险：ack 请求若与升级触发同时刻竞争，即使升级定时器已经触发，触发时的 ack 复查仍会让它放弃投递
- 显式 `channels` 的调用不挂升级链（规则的升级只作用于规则自己的路由）；被 for/组折叠/抑制/静默拦下的事件本来就没投递，自然不挂

### 事故台账与恢复摘要（P3）

规则路由的每笔投递都会在内存台账里开一个事故（incident）：`GET /api/v1/incidents` 列出全部事故（新→旧），`GET /api/v1/incidents/{id}` 返回单条完整时间线。

```bash
# 全部事故（可过滤 status=open|acked|resolved、rule_id、alert_id，limit 1-1000 默认 100）
curl 'http://localhost:8080/api/v1/incidents?status=open&limit=50'

# 单条事故（含 ack、升级、恢复时间线）
curl http://localhost:8080/api/v1/incidents/6f1c...
```

- **身份**：台账同时记 `rule_id` + 组键（引擎定位事故组）与 `alert_id`（业务告警 id，与 ack API 同一身份空间）；`alert_id` 未提供时退回内容指纹
- **生命周期**：规则路由投递时开（同告警重复投递刷新上下文不重开；恢复后复发是**新事故**）→ ack API 确认时标记（首认获胜）→ 组恢复时关闭（记录事件数与持续时长）。open 状态的事故不参与容量淘汰；容量上限 `incident_limit`（默认 1000，0=默认）只淘汰已关闭的旧事故
- **恢复是事件驱动的**：对 group_by 规则，同一组的后续事件级别回落到不再匹配规则（如 prod 从 error 变 info）时，引擎视为该组恢复。组键按 group_by 字段值计算，资源还在上报就有恢复信号；**无 group_by 的规则组键是内容指纹，恢复事件永远组不上，其 for 窗口到期后靠 TTL 静默回收、不发恢复摘要**
- 恢复摘要投递到事故原渠道（标题 `[Resolved]` + 原标题，正文含告警 id、期间事件数与持续时长）；摘要投递失败记入时间线（`resolve_delivery_failed`）但不影响事故关闭
- **恢复事件本身仍是普通通知**：不匹配规则的事件走静态路由投递，调用方需为该类型配好路由；升级触发与投递失败也记入时间线（`escalation_fired` / `escalation_failed`）
- 与 dedup 的次序：规则求值（含恢复观测）在前、dedup 在投递前最后把关。重复投递被去重，但告警的 for 窗口、组计数与恢复信号不会被 dedup 中断


### 投递限流与重试

**限流**（`providers.<name>.rate_limit`，可选）：投递前按 provider 取令牌（token bucket），等待发生在实际调用之前；等待被取消（关停）时该次投递记为失败。限流是规则扇出的最后一道闸：一条错误规则不该演变成渠道风暴。

**重试**：投递失败是否重试由错误类型决定：

| 错误类型 | 可重试 | 说明 |
|----------|--------|------|
| 网络传输失败（连接拒绝、超时） | ✅ | HTTP 客户端统一标记 |
| HTTP 408 / 429 / 5xx | ✅ | 上游过载或临时故障 |
| HTTP 其它 4xx（400/401/403/404） | ❌ | 确定性客户端错误，重试无意义 |
| 渠道业务失败（如短信 body 错误码） | 视 provider | 各渠道自行标记 |

重试按 `retry` 配置退避（默认指数退避，最多 3 次）；429 附带 `Retry-After` 时按其等待、封顶 `max_delay`。退避等待发生在队列侧——任务带 `next_retry_at` 重新入队，到点再投，期间 worker 不被占住。注意：短信类渠道「HTTP 200 但业务码失败」的错误由 provider 判定 body 后返回，部分渠道标记为可重试（如腾讯云 API 错误），部分不重试（如发送状态中运营商拒收）。

## 动态配置

### 启用/禁用 Provider

**通过 API：**

```bash
# 启用
curl -X POST http://localhost:8080/api/v1/providers/telegram/enable

# 禁用
curl -X POST http://localhost:8080/api/v1/providers/telegram/disable
```

**通过 Dashboard：**

在 Dashboard 的 Providers 页面中，点击每个 Provider 卡片的启用/禁用按钮。

### 配置优先级

1. API 调用（运行时修改）
2. 配置文件（启动时加载）
3. 默认配置

### 领域模型与配置块

配置与领域模型一一对应（关系与边界见 [受众领域模型总纲](/design-audience-model)）：

| 配置块 | 领域角色 | 状态 |
|--------|---------|------|
| `server` / `queue` / `retry` / `dedup` | 平台底座 | ✅ 已实现 |
| `providers` | Channel 的投递实现（Provider） | ✅ 已实现 |
| `routes` / `level_routes` | Channel → Provider 的路由映射 | ✅ 已实现 |
| `groups` | Audience 的 `group:` 形态（命名受众） | ✅ 已实现 |
| `channels` | Channel 独立配置块（`channels: {ci: {providers: [...]}}`） | ✅ 已实现 |
| `audiences` / `recipients` | `user:` 级受众与多 Endpoint（`audiences: {ops: {recipients: [alice]}}` + `recipients: {alice: {endpoints: [...]}}`） | ✅ 已实现 |
| `digest` | Digest 时间窗聚合（窗口/时区/可选 redis 租约选主），旁路于主投递管道 | ✅ 已实现 |
| `feeds` | RSS 拉式渠道（§9）：`/feeds/<品类>.xml` 公共 feed 与 `/feeds/private/<token>.xml` 私密 feed，投递记录拉式投影，可见性读取时判定 | ✅ 已实现 |
| `sources` | 来源适配器（关系详设 §8）：bot/公众号/应用内三个订阅入口 + 外部状态定期对账，凭据即分入口开关 | ✅ 已实现 |
| `delivery` | 投递策略件（§6）：品类默认紧急度/渠道强度/品类模式三张覆盖表 + 电话门配置侧同意；app 覆盖叠加其上 | ✅ 已实现 |
| `apps` | 集成方命名空间（§13.1）：app 名 → 启动 token 种子（secret + scopes），无运行时铸造 API | ✅ 已实现 |

`audiences` / `recipients` 与 `groups` 一样是受众的本地配置形态（`user:` 一级；audiences 有运行时写口，接收人/端点表仍无——改 recipients = 改 YAML + 重启）：任何渠道位上的 `user:<id>` 引用优先在 `audiences` 表解析，未命中再回落到 `recipients` 表；展开出的端点**按 provider 合并**：同一 provider 的多个端点捆绑进一个投递任务（例如两个接收人都配了飞书，只产生一个带两个目标的飞书任务）。配置非法（audience 引用未知接收人、接收人没有端点、端点 type/target 为空）会在**启动时报错拒起**，而不是投递时才炸。这张静态表同时是运行时**联系面**（`ContactSurface`）的静态种子——绑定、换绑、失效等运行时动作走受众层注册表，静态表语义不变，见[受众领域模型总纲 §5](/design-audience-model#_5-受众层)。

```yaml
recipients:
  alice:
    endpoints:
      - type: feishu
        target: "@alice"
      - type: email
        target: alice@example.com
  bob:
    endpoints:
      - type: feishu
        target: "@bob"
      - type: sms-duty
        target: "13900000000"
audiences:
  ops:
    recipients: [alice, bob]
```

例如 `channels: ["user:ops"]` 展开为 3 个投递任务：feishu（@alice 与 @bob 捆绑）、email、sms-duty。

audiences 支持**运行时写口**（语义同群组：`audiences:` YAML 是引导种子，启动时灌入后与存储并存，同 id 时配置种子覆盖存储条目）：

```bash
# 列出受众（含存储与种子合并后的活表）
curl http://localhost:8080/api/v1/audiences

# 创建受众（重复 id 返回 409；校验失败——非法 id/空接收人/引用未知接收人——返回 400）
curl -X POST http://localhost:8080/api/v1/audiences \
  -H 'Content-Type: application/json' \
  -d '{"id":"ops","recipients":["alice","bob"]}'

# 查看 / 整体替换 / 删除（URL 中的 id 优先于 body）
curl http://localhost:8080/api/v1/audiences/ops
curl -X PUT http://localhost:8080/api/v1/audiences/ops \
  -H 'Content-Type: application/json' \
  -d '{"recipients":["alice"]}'
curl -X DELETE http://localhost:8080/api/v1/audiences/ops
```

- 增删改即时生效（活表替换），下一条通知就用新受众；持久化与热加载语义同规则/群组存储（`audiences_store` 落盘、文件损坏启动失败）
- 写口只覆盖 audiences 实体；recipients（接收人/端点表）与 channels 块仍是纯配置，写口留批
- 被删除受众的 `user:<id>` 引用在展开时显式失败（unknown），不会静默解析为空

`channels` 块为命名渠道声明其投递 providers（设计 §27）。渠道位上的**裸名称按优先级解析**：显式 provider 实例 > `channels` 块 > `routes` 表（`routes` 只在通知未指定任何渠道时按 type/level 路由）。名字既不是 provider 实例、也不在任何配置块中时，保持原有的「投递时按 provider 缺失失败」语义。群组成员的渠道名走同一条解析链——成员写块名即扇出到块的 providers：

```yaml
channels:
  ci:
    providers: [telegram, feishu]   # channels: [ci] → 两个投递任务

groups:
  - id: ops
    members:
      - channel: ci                # 成员渠道为块名 → 同样两个投递任务
```

配置非法（渠道没有 providers、引用了未配置的 provider 名）会在**启动时报错拒起**。`channels` 块只展开一层，其条目必须是 provider 实例而非其他渠道。

配置解析为宽松模式：未知键被静默忽略、不会报错，配置键拼写错误不会在启动时暴露（上表已落地各块的**内部**结构错误会在启动校验时报错拒起）。

## 来源适配器配置（sources）

订阅入口（[关系详设 §8](/design-audience-relations#_8-订阅入口-来源适配器)）：bot webhook、公众号服务器回调、应用内勾选把平台侧动作收敛为注册表变更。`enabled` 是总开关，**凭据即分入口开关**——secret/token 为空时对应端点 404，即使 `enabled: true`：

```yaml
sources:
  enabled: true
  bot:
    secret: "$TELEGRAM_WEBHOOK_SECRET"   # Telegram webhook secret 头比对值；空 = 该端点 404
    default_categories: ["notices"]      # /start 换绑成功后的默认订阅组；空 = 只绑联系面
  wechat_mp:
    token: "$WECHAT_MP_VERIFY_TOKEN"     # 签名与控制台验证用 token；空 = 该端点 404
    default_categories: ["notices"]      # 关注事件落的默认订阅组；空 = 只注册联系面
  reconcile:
    enabled: true                        # 外部状态定期对账（rule 3：只信自己登记的关系）
    interval: 1h                         # 扫描间隔，零值默认 1h
    lease_ttl: 1m                        # redis 领导租约 TTL，零值默认 1m；连接参数复用 digest 的
                                         # redis_addr / redis_password / redis_db，不配 redis 则单实例运行
```

| 端点 | 门禁 | 作用 |
|------|------|------|
| `POST /api/v1/callbacks/bot` | webhook secret 头（常量时间比对） | `/start <token>` 一次性换绑、`/stop` 取关回流全停 |
| `POST /api/v1/callbacks/wechat-mp` | sha1 签名；GET 带 `echostr` 为控制台验证挑战 | `subscribe` / `unsubscribe` 关注事件收敛 |
| `POST` / `DELETE /api/v1/audiences/{id}/subscriptions` | API token（与操作面同级） | 应用内勾选开/关；关掉 must-deliver 报 409 |

对账的 probe 从 `providers:` 块按 `type: telegram|wechatmp` 构建：`enabled: false` 的 provider 不探，缺凭据（配置残缺）**启动即拒**；probe 报错的目标准确跳过——对账不猜平台状态。多实例经 redis 租约每轮只扫一次。

## 投递策略配置（delivery）

运营方的全局投递策略表（[事件与告警模型](/guide/events) 的强度与模式词汇表）。三张表都是可选覆盖——缺表回落到品类默认档（system=once 频控、alerts=throttle、其余窗口节流）；**不可解析的值启动即拒起**：

```yaml
delivery:
  category_urgency:
    incidents: critical        # 品类 → routine/normal/urgent/critical
  channel_intensity:
    sms: L4                    # 渠道名 → L0..L5
  category_mode:
    incidents: escalation      # 品类 → fixed/escalation/parallel
  allow_phone: true            # 电话门配置侧同意（受众侧同意 = 绑定电话联系面）
```

| 字段 | 类型 | 默认 | 说明 |
|------|------|------|------|
| `category_urgency` | map | 空 | 品类 → 紧急度档，决定未带 `urgency` 的触发按哪档强度窗口匹配 |
| `channel_intensity` | map | 空 | 渠道名 → 强度档 L0–L5（渠道默认值见事件模型页） |
| `category_mode` | map | 空 | 品类 → 投递模式 fixed/escalation/parallel |
| `allow_phone` | bool | false | 电话默认禁用的配置侧开关：开了之后 L5 渠道仍要求受众侧已绑定电话联系面（双重同意缺一不可） |

app 命名空间的策略覆盖（`/api/v1/apps/{app}/policies/*`）叠加在这三张表之上；**手机闸门不可被 app 覆盖**，渠道×关系矩阵是安全底线。

## Digest 聚合配置（digest）

时间窗聚合（[受众领域模型总纲 §10](/design-audience-model)）：窗口内事件不直投，开窗时合并成一条摘要走全投递链。`enabled` 关掉则聚合器不运行：

```yaml
digest:
  enabled: true
  interval: 1m                  # flip-loop tick（到期窗口检查频率），零值默认 1m
  daily: "09:00"                # 日聚合开窗时刻，零值默认 "09:00"
  weekly: "Mon 09:00"           # 周聚合开窗时刻，零值默认 "Mon 09:00"
  location: Asia/Shanghai       # IANA 时区，零值默认 Asia/Shanghai
  redis_addr: ""                # 非空则经 redis 租约选主（多实例每轮只 flush 一次）
  redis_password: ""
  redis_db: 0
  lease_ttl: 1m                 # 领导租约 TTL，零值默认 60s；持有期间每 tick 续约
```

| 字段 | 类型 | 默认 | 说明 |
|------|------|------|------|
| `enabled` | bool | false | 总开关 |
| `interval` | duration | 1m | flip-loop tick |
| `daily` / `weekly` | string | `09:00` / `Mon 09:00` | 开窗时刻，`daily` 为 `HH:MM`、`weekly` 为 `Weekday HH:MM` |
| `location` | string | `Asia/Shanghai` | IANA 时区名；非法时区**启动即拒** |
| `redis_addr` / `redis_password` / `redis_db` | | 空 | 领导租约选主；空 redis_addr = 单实例无锁直跑 |
| `lease_ttl` | duration | 60s | 租约 TTL |

开窗时刻或时区非法、redis 连不上，一律**启动即拒起**（`cmd/heraldd/main.go` digest 接线），不带病运行。

## 简报配置（brief）

按应用的周期性统计简报（设计 §5，APP-M5-01..03）：每个关闭的窗口，为每个开启简报的应用渲染一条文本块——总量、成功率、失败 Top、去重拦下数——推给**应用归属人**绑定的渠道。应用是否参与由每应用开关决定（`brief_enabled`，默认开；控制台开关在 `POST /api/v1/console/apps/{id}/brief`），不在本段配置。`enabled` 关掉则简报循环不运行：

```yaml
brief:
  enabled: true
  schedule: "daily 09:00"       # "daily HH:MM" 或 "weekly Weekday HH:MM"；零值默认 "daily 09:00"
  location: Asia/Shanghai       # IANA 时区；零值回退 digest.location
  interval: 1m                  # tick（检查下一个窗口的频率）；零值默认 1m；负值启动即拒
```

| 字段 | 类型 | 默认 | 说明 |
|------|------|------|------|
| `enabled` | bool | false | 简报循环总开关 |
| `schedule` | string | `daily 09:00` | 单一字符串（非 daily/weekly 分键）：`"daily HH:MM"` 或 `"weekly Weekday HH:MM"` |
| `location` | string | digest 的 | IANA 时区名；为空回退 `digest.location`（其自身默认 `Asia/Shanghai`）；非法时区**启动即拒** |
| `interval` | duration | 1m | 循环 tick |

说明：

- **渠道来自归属人的受众绑定**（`audiences`/`recipients` 种子与受众 API），不在本段配置：应用的 `owner` 用户按 `user:` 引用同样的方式展开为端点。设计草图里的全局 `channel` 键有意缺席——绑定按归属人走，一份配置服务所有应用。
- **不重复投递**：每个窗口投递前先在 `app_briefs` 台账占位。第二个副本（或重启后重收同一窗口）占位失败即保持沉默——台账就是跨副本门，无需领导租约。归属人未绑定任何渠道时记 `skipped` 并带诊断，不重试。
- 调度串或时区非法一律**启动即拒起**（digest 先例），不带病运行。
- 循环只在 **scheduler** 角色下运行（与 digest flip 循环一致）；控制台预览面（`GET /api/v1/console/apps/{id}/brief/preview`）用同一时区渲染，归属人看到的就是循环要发的窗口。

## RSS 拉式配置（feeds）

拉式投影（[受众领域模型总纲 §9](/design-audience-model)）：投递到 rss 类渠道时就地投影成 feed 条目，读者按品类/按受众自己来拉。`enabled` 关掉则 feed 端点关闭、rss 渠道按未知 provider 处理（投递报 provider 缺失失败）：

```yaml
feeds:
  enabled: true
  title: "Herald 通知"          # 频道标题，零值默认 "Herald 通知"（渲染器拒绝空标题）
  link: "https://example.com"   # 首页链接，空则省略 <link> 元素
  description: ""               # 频道描述，空则省略
  max_items: 500                 # 每品类条目 FIFO 上限，零值默认 500
```

| 字段 | 类型 | 默认 | 说明 |
|------|------|------|------|
| `enabled` | bool | false | 总开关；关 = 端点关闭 + rss 渠道按未知 provider |
| `title` | string | `Herald 通知` | 频道标题 |
| `link` / `description` | string | 空 | 空则省略对应 RSS 元素 |
| `max_items` | int | 500 | 每品类条目 FIFO 上限，最旧的先丢 |

公共 feed 地址 `/feeds/<品类>.xml`（品类名须匹配 `^[a-zA-Z0-9._-]{1,64}$`，否则 404）；私密 feed `/feeds/private/<rss_token>.xml`，token 随受众稳定签发，取关即从下一次拉取起消失。端点语义详见 [REST API](/api/rest#feeds-public)。

## 集成方命名空间配置（apps）

集成方接入的种子（[接入指南](/guide/integration) 有完整播种走查）。**没有运行时铸造 token 的 API**——app 与 token 只能在这里种子，heraldd 启动时校验（scope 拼写超出三级词汇、app 名非法、secret 重复或为空均**拒起**）：

```yaml
apps:
  demo-app:
    tokens:
      - secret: "demo-config-token-0123456789abcdef"
        scopes: [config]          # config 改配置 / trigger 触发投递 / query 读状态与审计
```

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `tokens` | list | 至少一枚 | 每个元素一个 token |
| `tokens[].secret` | string | 是 | 全局不可重复，非空即可（无长度下限） |
| `tokens[].scopes` | list | 是 | `config` / `trigger` / `query` 三档，互不继承 |

### 应用限速（`app_rate_limit`）

app 面有一个可选的 Redis 配额，默认关闭。开启后，每一个通过鉴权与 scope 校验的请求都会在其 app 对应操作组的桶里扣一个名额，按分钟计数。

```yaml
app_rate_limit:
  enabled: true                  # false（默认）表示不限速
  addr: 127.0.0.1:6379           # 默认 localhost:6379
  password: ""
  db: 0
  defaults:                     # 对每个 app 生效的每分钟配额
    trigger_rpm: 120
    query_rpm: 600
    config_rpm: 120
  overrides:                    # 按 app 名的单 app 覆盖
    billing:
      trigger_rpm: 5
```

| 字段 | 类型 | 必填 | 说明 |
|------|------|------|------|
| `enabled` | bool | 否 | `false`（默认）时该面不限速、完全不碰 Redis |
| `addr` | string | 否 | 默认 `localhost:6379` |
| `password` | string | 否 | 可写 `$VAR` 引用，与其他 Redis 密码一样展开 |
| `db` | int | 否 | Redis 逻辑库 |
| `defaults` | map | 否 | `trigger_rpm` / `query_rpm` / `config_rpm`；缺省落到内置的 120 / 600 / 120 |
| `overrides` | map | 否 | app 名 → 同三个配额；`0` 表示该组沿用默认值 |

优先级为 `overrides` → `defaults` → 内置值。桶按 app 本身做键，绝不按出示的凭证做键，所以轮换期间两把同时有效的 secret 共用一份额度；`trigger` 由 dispatch 与 events 两条路由共用，`query` 与 `config` 各自独立计数。超限返回 429 并带秒级 `Retry-After`；限流器连不上 Redis 时返回 503，而不是放行。鉴权失败（401）与 scope 不足（403）都不扣配额，错误 secret 无法饿死 app 自己的流量。负配额、无 app 名的覆盖项、未展开的 `$VAR` 密码都在启动时被拒；后端连不上同样拒启动，而不是等到第一条 dispatch 才返回 503。

## Provider 类型

| 类型 | 说明 | 配置示例 |
|------|------|---------|
| `log` | 日志输出 | `type: log` |
| `telegram` | Telegram Bot | `type: telegram` |
| `feishu` | 飞书机器人 | `type: feishu` |
| `wecom` | 企业微信机器人 | `type: wecom` |
| `dingtalk` | 钉钉机器人 | `type: dingtalk` |
| `slack` | Slack | `type: slack` |
| `discord` | Discord | `type: discord` |
| `email` | SMTP 邮件 | `type: email` |
| `webhook` | 通用 Webhook | `type: webhook` |
| `aliyunsms` | 阿里云短信 | `type: aliyunsms` |
| `tencentsms` | 腾讯云短信 | `type: tencentsms` |
| `neteasesms` | 网易云信短信 | `type: neteasesms` |
| `fcm` | Firebase 推送（Android/Web） | `type: fcm` |
| `apns` | Apple 推送（iOS/macOS） | `type: apns` |
| `bark` | Bark 推送到自己的 iPhone（经 bark-server） | `type: bark` |
| `jpush` | 极光推送（Android/iOS/鸿蒙） | `type: jpush` |
| `getui` | 个推（Android/iOS/鸿蒙） | `type: getui` |
| `wechat` | 微信个人推送 | `type: wechat` |
| `wechatmp` | 微信公众号模板消息 | `type: wechatmp` |
| `worker` | 远程 Worker 本地占位（转发到 Worker 节点） | `type: worker` |

各渠道的凭据申请与 config 明细见 [Provider 手册](/providers/overview)。

## 认证配置（auth）

API 认证为可选项；开启后除登录/刷新与飞书卡片回调外，所有端点需要凭据（Bearer
token 或 API Key）。`enabled: true` 时 `api_keys` 必须至少配置一条，否则**启动报
错拒起**：

```yaml
auth:
  enabled: true
  api_keys:                 # key -> 描述（Dashboard/API 调用方使用）
    "$HERALD_ADMIN_API_KEY": "operator"   # 以 "$VAR" 作 key 时从环境变量读取；未解析的引用会拒绝启动
    "hk-xxxxxxxx": "CI 管道"               # 字面量 key 原样使用
  secret_key: "$HERALD_JWT_SECRET"   # 可选：JWT 签名密钥（不配则用每进程随机密钥，重启后旧 token 失效）
  login_rate: 0                    # 可选：每客户端+用户名登录次数/分；0=默认 5
  login_burst: 3                   # 可选：突发额度；0=默认 5
  admin_user:               # 可选：Dashboard 登录账号（用户名 -> 密码）
    admin: "$HERALD_ADMIN_PASSWORD"
```

## Worker 配置（worker）

远程 Worker 节点（`heraldd worker`）通过 WebSocket 连到调度器的管理通道：

| 字段 | 默认值 | 说明 |
|------|--------|------|
| `id` | 自动生成 | Worker 标识（`/api/v1/workers` 里的 `worker_id`） |
| `server_url` | — | 调度器管理通道地址，形如 `ws://host:8081/worker`；不配时回退 `websocket.addr`（自动补 `/worker` 路径），两者皆无则不上报控制面 |
| `heartbeat_interval` | `20s` | 心跳间隔 |
| `reconnect_delay` | `5s` | 断线重连间隔 |
| `capabilities` | `["*"]` | 能力标签，调度器据此选择 Worker |

### 模板配置

详见 [模板系统](/guide/templates)。
