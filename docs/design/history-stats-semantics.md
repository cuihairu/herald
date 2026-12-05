# 历史与统计口径定稿（APP-M3-00）

本文定稿 app-platform 的事件、投递与统计语义，是 APP-M3-03/04/05、M4-01/02/03、M5-01/02 的共同依据。表结构与存储选型见 `app-platform.md` §3（六表中的 `app_events` / `app_deliveries` / `cleanup_state`）；本文只定口径，不改表结构。

## 1. 对象定义：事件 ≠ 投递任务 ≠ 尝试次数

| 对象 | 定义 | 落库形态 | 标识 |
|---|---|---|---|
| **事件（event）** | 一次被接受的触发请求：API 校验通过（category 已注册、urgency 合法）后的那一次 dispatch。与受众数、渠道数无关，一次触发恒为一个事件。 | `app_events` 一行（app_id, kind, target, urgency, title, created_at） | 外部传入的 `event_id`（`dispatchBody.EventID`/`externalEventBody.ID`），未传则进程内生成 |
| **投递任务（delivery task）** | 事件经折叠（受众交集 × 渠道计划 × 去重门）后的一个 provider 绑定任务。同一事件扇出 1..N 个任务（N = 命中的 (受众， 渠道) 组合数）。 | `app_deliveries` 一行（终态快照，M3-01 persister 异步写） | 任务 ID（`deliverystore.Delivery.ID`，跨重试稳定不变）；`event_id` 列回链事件 |
| **尝试次数（attempt）** | 同一任务内的一次 provider 调用。重试不产生新任务、不产生新行，只递增 `retry_count` 并刷新 `updated_at`/`last_error`。 | `app_deliveries.retry_count`（int，已尝试次数），无独立尝试历史行 | (任务 ID, 递增序号)；序号不落库，由 retry_count 推断 |

折叠与去重的位置（§11 gate 先于任何任务创建，`core/service/dispatch.go` 的 `s.gate.Decide` → `Suppress` 直接返回 `out.Suppressed=true`）：**被去重拦截的触发不产生投递任务，也不产生投递行**——历史里「事件存在但无投递」就是拦截语义本身，不需要额外状态列（若日后要区分「从未折叠」与「折叠后拦截」，再扩列，本期不做）。

## 2. 状态机与成功语义

任务状态机沿用 `core/types.go` 的 `DeliveryStatus`（accepted → queued → delivering → retrying → **delivered | failed | dead**）。终态集合 = {delivered, failed, dead}（`core/deliverystore/deliverystore.go` 的 `Status` 校验同集合）。

**两个成功必须分开说**（todo 原文「区分 Provider 调用成功与渠道确认送达」）：

- **Provider 调用成功（provider-accepted）**：worker 对渠道 API 的本次调用返回成功——即渠道方受理了消息（Telegram 200、webhook 2xx 等）。任务状态 `delivered` 的唯一含义就是这个，`retry_count` 停在成功那次尝试上。
- **渠道确认送达（channel-confirmed）**：终端用户实际收到/已读。Herald 现阶段没有任何渠道提供送达回执（无 webhook 回调确认面），**v1 口径：不测量、不承诺**。统计里的一切「成功」均指 provider-accepted，文档与 UI 文案不得写成「已送达」语义（用「已投递/发送成功」）。

`failed` = 不可重试失败立即终态；`dead` = 可重试错误耗尽全部尝试后的终态。两者在统计里都是失败侧，不区分展示（`last_error` 与 `retry_count` 供钻取，M3-04 消费）。

## 3. 时间字段

| 面 | 时间字段 | 语义 | 产生点 |
|---|---|---|---|
| 事件 | `app_events.created_at` | 触发请求被接受的墙钟时刻 | API 接受 dispatch 时 |
| 投递任务 | `app_deliveries.created_at` | 任务首次创建（首次入队）时刻 | 折叠产出任务时 |
| 投递任务 | `app_deliveries.updated_at` | 任务最近一次状态变更（含每次重试），终态时即终态时刻 | worker 每次状态推进 |
| 清理 | 两者各自的过期键 | 见 §5 | 每日清理 job |

**统计分桶统一按 `created_at`**（事件按事件 created_at，任务按任务 created_at）：桶回答「何时发生的」，不是「何时结束的」。`updated_at` 只用于排序（M3-03 稳定排序键之一）、终态时延钻取与任务过期。一天内创建、次日才终态的任务，统计上属于创建那天——两个窗口的对比因此不受处理延迟漂移污染。

## 4. 桶边界与时区

- **24h 窗口**：1h 桶 × 24。**7d 窗口**：1d 桶 × 7。桶宽不随请求参数变化（§4.2 设计已定 bucket 维度，不再开放任意桶宽）。
- **对齐**：桶边界对齐到自然小时/自然日的墙钟边界（`15:00:00`，不是 `14:32:17` 起算的滚动 24h）；窗口终点向上取整到当前桶边界。
- **时区**：日桶边界按部署配置的 IANA 时区计算，配置项沿用 digest 翻转已有的 `digest.location`（`config/config.go` DigestConfig.Location，默认 `Asia/Shanghai`）——**统计不新增时区配置**，统计日界与简报日界同用一个时区口径。1h 桶无时区歧义（任何整点偏移都是整小时），只有日桶受时区影响。
- 桶时间戳 `ts` = 桶起点（unix 秒）。空桶必须出现在序列里（计数 0），缺口是数据不是错误。
- 跨时区语义：`ts` 恒为绝对时刻，改配置时区只改变日桶的**切分位置**，历史行不重算——切分变更前后的 7d 趋势图接受接缝。

## 5. 过期边界与保留

- 保留期默认 7 天（`history.retention_days`，M3-02 已落：`internal/store/history.go`，每日 job，批次 DELETE，`cleanup_state` 水位）。
- **过期键按存储列值**（M3-02 教训，非入库墙钟）：`app_events` 按 `created_at`，`app_deliveries` 按 **终态 `updated_at`**——延迟写入的旧快照仍带旧终态戳，下轮必清。
- 谓词严格 `<` 截点：恰在第 7 天边界的行存活。
- **查询窗口钳制到保留视界**：任何 stats/明细查询的有效下界 = `max(请求窗口起点, 现存最早行)`。7d 趋势在刚过保留期的部署上左侧缺桶——按 §4 空桶语义呈现为 0/缺数据标记，**不回填、不伪造**。
- 明细（deliveries 列表）默认排序与分页不受保留影响；7 天外即无数据，无归档。

## 6. 成功率分母

```
success_rate = delivered / (delivered + failed + dead)
```

- **分母只含终态任务**：accepted/queued/delivering/retrying（在途）不进分子也不进分母——在途任务的结果未定，计入会把「还没发完」污染成「失败率」。
- 窗口内终态为零（全新 app、全在途）：`success_rate` 返回 **null（字段缺席），不是 0%**——0% 是「都失败了」，null 是「还没有可判定的结果」，UI 分别呈现。
- 比较窗口（环比）两侧独立按本式计算，分母不同的两侧不做配对。
- 被去重拦截的触发不出现在任何投递统计里（无任务无行）；它们只体现在事件计数上（若 UI 展示「触发→投递」漏斗，差值即拦截量）。

## 7. 窗口与环比（首版范围）

- **明细保留 7 天**（§5），统计查询支持 `window=24h|7d`（§4.1 API 面）。
- **首版只做「近 24h 对前 24h」**：当前窗口 `[today00:00, now)` 不用——两个完整、等长、不重叠的窗口 `W1 = [now-24h取整, now取整)` 与 `W0 = [now-48h取整, now-24h取整)`，各自按 §6 算总量/分组/成功率，差值与变化方向由 UI 呈现。
- **7d 视图只做趋势**（桶序列 + 各桶成功率的曲线），**不做 7d 对 7d 环比**：等 M4-01 的聚合桶能覆盖两个完整 7d 窗口（即部署满 14 天）后再安排——todo M4-01 行已写明此边界，本文将其明确为口径而非实现遗留。
- 「今日量摘要」（console 列表、M4-02）= 当前自然日（配置时区）至现在的计数，非滚动 24h。

## 8. 实现锚点（实现者对拍用）

| 口径点 | 现有落点 |
|---|---|
| 任务状态机 | `core/types.go` DeliveryStatus 七值 |
| 终态集合 | `core/deliverystore/deliverystore.go` Status 分支（delivered/failed/dead） |
| 任务行落库（含 event_id/retry_count/updated_at） | `internal/store/deliveries.go`（M3-01 persister 异步写） |
| 事件行落库（接受即写，拦截事件也有行） | `internal/store/events.go`（APP-M3-05：SaveAppEvent，ON CONFLICT DO NOTHING 首次接受不动） |
| 事件→投递关联读（扇出/拦截两用） | `internal/store/events.go`（AppDeliveriesByEvent：拦截=空集） |
| 触发面事件写入点 | `api/handler_apps.go` runDispatch（去重门之前、尽力而为；未传 id 进程铸号） |
| 去重拦截先于任务创建 | `core/service/dispatch.go` §11 gate（Suppress → 无任务） |
| 保留清理与过期键 | `internal/store/history.go`（M3-02：events.created_at / deliveries.updated_at，严格 `<`，批次 5000） |
| 内存热窗桶语义先例 | `core/logstore/logstore.go` Timeseries（bucket 宽度上限防护） |
| 时区配置 | `config/config.go` DigestConfig.Location（IANA，默认 Asia/Shanghai，yaml 键 `digest.location`） |
| 表结构 | `app-platform.md` §3.2（app_events / app_deliveries / cleanup_state） |

## 9. 拍板记录（2026-12-05）

1. 统计分桶按 `created_at`，`updated_at` 只服务排序/终态/过期——分桶不随处理延迟漂移。
2. 「成功」一律指 provider-accepted；渠道确认送达 v1 不测量，文案禁用「已送达」。
3. 成功率分母只含终态；零终态返回 null 而非 0%。
4. 时区复用 `digest.location`（统计日界=简报日界），统计不新增时区配置项。
5. 24h 环比取两个对齐的完整滚动窗口（非自然日）；7d 只做趋势，7d 环比待满 14 天数据再排。
6. 去重拦截的事件不产生投递行，拦截语义由「事件有、投递无」表达，不加状态列。
