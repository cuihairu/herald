# 移动 API 与自托管推送契约（APP-M7-00）

> 状态：定稿（2026-12-06）。本文是 M7 里程碑的契约面：把「收件人通知列表」与「App owner 投递历史」的授权对象、标识与跳转目标钉死，给出首端（三端 App 第一版）使用的接口清单，并明确各平台推送凭证的持有方。总设计见 [app-platform §8](/design/app-platform)（移动端服务面收窄范围）；管理员统计视图建在 M4-01..04 之上、简报视图建在 M5-01..03 之上——两者均已落库，本文只定契约不改它们。

## 1. 两个列表，两个授权对象（拍板 1）

移动端首版有两个列表页，授权对象**刻意不同**，不共用一个门：

| 列表 | 回答的问题 | 授权对象 | 标识轴 | 现行接口 |
|---|---|---|---|---|
| **收件人通知列表** | 「发给我（我在受众里）的通知」 | JWT 用户本人（core/auth Identity，username 为轴） | `app_deliveries.audience_id ∈ 该用户的受众可见集` | `GET /api/v1/mobile/notifications`（M7-03 落地，本文定契约） |
| **App owner 投递历史** | 「我的 app 发出去的投递」 | app owner（M2-03 owner 门，他人 app 一律 404 不泄露存在） | app_id（per-app 过滤） | `GET /api/v1/console/apps/{id}/deliveries`（M3-04 已落，原样复用） |

**受众可见集**（收件人列表的过滤谓词）：用户的 username 本身（直投 `user:<username>` 引用与简报的 AudienceID=owner）∪ 其在受众注册表所属的每个 audience 名。集合按请求展开注册表现算，不落缓存——受众成员变更即时生效，与注册表单一权威一致。

**为什么复用 console 面**：owner 投递历史在 M3-04 已按 owner 门收口（withAuth + owner 隔离），移动端只是另一个客户端形态，不是新的授权面。console 响应体（`stats_window`、分页、过滤参数）原样进移动端，零服务端改动。

## 2. 标识与跳转目标（拍板 2）

- **通知标识 = 投递行标识**：收件人列表的每行 = 一条 `app_delivery`，id 即跳转与已读去重的键；不复用任务 ID（一通知多设备多投递行，任务 ID 不是列表行标识）。
- **跳转目标 = 服务端下发的 URI，端上只解析不推断**（M3-00 拍板「后端下发前端只渲染」的同型纪律）：
  - 列表行带 `deep_link`：`herald://delivery/{id}`（端内详情）与 `web_url`（`{public_base_url}/my-apps/{app_id}`，无端内详情时的回落）——两个都下发，端上优先深链。
  - 推送点击 = 按 payload 里的同两个 URI 跳转；payload 即列表行同构（id/app_id/title/level/deep_link/web_url），端上不为跳转再造字段。
- **简报/统计跳转**：简报卡跳 `herald://brief/{app_id}`（渲染 M5 预览同文本），统计跳 `herald://stats/{app_id}`（M4-03 详情页）。

## 3. 首端接口清单（拍板 3）

第一版三端一致，全部落在既有或 M7 新增面上：

| 功能 | 接口 | 来源 |
|---|---|---|
| 登录 | `POST /api/v1/auth/login`（JWT） | 已有（M2-01/02） |
| 设备注册/更新 | `POST /api/v1/mobile/register-device` | M7-01 新增 |
| 我的设备列表 | `GET /api/v1/mobile/devices` | M7-01 新增 |
| 退出解绑 | `DELETE /api/v1/mobile/devices/{id}` | M7-01 新增 |
| 收件人通知列表 | `GET /api/v1/mobile/notifications` | M7-03 新增（§1 契约） |
| 我的 app 与投递历史 | `GET /api/v1/console/apps`、`/console/apps/{id}/deliveries` | 已有（M2-03/M3-04） |
| 统计详情 | `GET /api/v1/console/apps/{id}/stats` | 已有（M4-03） |
| 简报预览 | `GET /api/v1/console/apps/{id}/brief/preview` | 已有（M5-02） |
| 用户注册 | `POST /api/v1/auth/register` | 已有（M2-01，registration 开关） |

移动端是 Herald 的**客户端**：一律走用户 JWT，不走 appid/secret、不走 M6 签名协议（那是集成方 app 的面）。管理动作（渠道模板、创建 app、策略配置）不进端上。

## 4. 设备注册与生命周期（拍板 4，M7-01 的实现契约）

- **表**：`user_devices(id, user_id, platform, push_token, environment, app_version, status, created_at, last_seen_at)`；`push_token` 全局唯一。
- **注册即 upsert（按 push_token）**，四种生命周期情形单一入口解决：
  - **token 更新**：同用户同 token 再注册 → 刷新 `app_version`/`last_seen_at`，行不变；
  - **设备转绑**：同 token 不同用户再注册 → `user_id` 改绑新用户（设备易主/换账号登录的语义：token 是设备属性不是账号属性，最新登录者持有该设备的推送）；
  - **重复绑定**：同用户多设备 = 多行（platform+token 仍唯一），多设备全推；
  - **退出解绑**：`DELETE /api/v1/mobile/devices/{id}`，仅删自己的行（owner 门同 console 语义）。
- **无效 token 清理**：下发时 provider 报 token 无效（各平台错误归类进 provider 错误语义）→ 行 `status='invalid'`，下发循环跳过 invalid 行，不物理删（保诊断）；再注册同 token 复活该行。物理老化不做——设备行量级 = 用户×设备数，不构成 M3-02 那类清理需求。
- **platform 词表**：`android / ios / harmony`，未知值拒绝注册（对齐 config.Validate 的词表纪律）。
- **environment 词表**：`development / production`。APNs 沙箱/生产是两套推送面，设备行声明其端上环境；FCM/JPush/Push Kit 单环境，字段照填 `production`。下发时服务端按 provider 配置路由，设备行环境是声明与诊断信息，不做双环境 fan-out（自托管部署者一套凭证一套环境）。

## 5. 推送凭证持有与部署（拍板 5）

- **全部平台凭证由服务端持有**（self-hosted 部署者的 `providers:` 配置段），端上**永不**持有任何平台凭证——端上只有运行时从平台 SDK 换来的 push_token（一次性、可轮换、作用域仅该设备）。
- 各端凭证形态（部署者配置，非本仓库分发）：

| 平台 | provider 名 | 凭证（服务端 config） |
|---|---|---|
| Android（海外） | `fcm`（已有） | 服务账号 JSON |
| Android（国内） | `jpush`/`getui`（已有） | appkey + master secret |
| iOS | `apns`（已有） | .p8 密钥 + key id + team id（或证书） |
| 鸿蒙 | `hmspush`（M7-02 新增） | AGC `{project_id, client_id, client_secret, endpoint}`（总设计 §8 同款字段） |

- 凭证轮换 = 改配置重启（自托管现状），不做在线轮换面；泄露处置 = 平台侧吊销 + 服务端换新。

## 6. 下发路由与受众渠道正交（拍板 6，M7-03 的实现契约）

- 移动投递是**用户级 fan-out**：受众规则选中移动通道后，按收件人 user 的合资格设备（status 非 invalid）逐端分发——同一用户多设备全推，设备间无择优。
- 与现有渠道选择**正交**：受众规则（渠道/模板/策略）决定「走不走移动」，设备表决定「推到哪几台」；移动通道不进渠道模板系统，模板管理留在 Web Console（§8 收窄范围）。
- 投递行照落 `app_deliveries`（provider = 各推送 provider 名），收件人列表（§1）天然可见——推送下发不造旁路账本。

## 7. 威胁边界

- push_token 不是凭证：拿到 token 不能登录、不能读列表（列表走 JWT）；token 只在服务端下发时有用。
- 设备注册/解绑/列表全部要求用户 JWT；匿名注册面不存在。
- JWT 过期后设备行仍在（设备属性），但刷新注册与一切读面随鉴权失败而拒绝——转绑语义（§4）保证换账号后旧账号不再收到该设备上的推送。
