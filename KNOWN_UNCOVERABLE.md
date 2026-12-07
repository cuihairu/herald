# KNOWN_UNCOVERABLE — 已登记的不可覆盖块

本文件登记 coverprofile 中**确实无法用测试覆盖**的零计数块，并写明原因。登记是验收契约的一部分：`tools/zero_check.py` 把这里的条目视为豁免，任何**不在本文件**且无就地定性注释的零块都会让核对器以非零码退出；`--gate 100` 门禁下，只有**本文件登记的块**才按已覆盖计（就地注释不算）。

登记格式（核对器解析）：`- \`<import路径>:<块起始行>\` — 原因`。

排除本文件登记项后的等效语句覆盖率为 **100%**（`go test ... -coverprofile` + `tools/covermerge.py` 合并子进程口径后的门禁 profile，`tools/zero_check.py coverage.merged.out --gate 100` 强制）。四个 `main()` 的成功路径入口块已由 `TestMainProcessSuccessPath`（`go build -cover` 子进程 + GOCOVERDIR 转储）实测非零并合并进门禁 profile，不再登记；唯一残余是各 `main()` 的 `os.Exit` 失败分支——exit 跳过 GOCOVERDIR 转储，是 Go 工具链原理性不可测路径。

**登记的行号以 go1.26.6（`go.mod` 钉定的最低工具链；CI 的 `go-version: '1.26'` 浮动版本恒 ≥ 它）发出的 coverprofile 为准。** Go 把 `if` 的条件与分支体切成独立的块，而块边界标注随工具链版本变化：go1.26 对单行 `if` 把分支体块也标在 `if` 那一行起（如 `main.go:49.37,51.3`），go1.27 起才改标到分支体首行。本地默认工具链是 go1.27.1，两边行号整体错一位——本台账一度按 go1.27 的行号登记，在 CI 的 go1.26 之下一条都匹配不上，台账形同虚设，`--gate 100` 立即变红。1.26 线内的补丁升级（1.26.2→1.26.6，2026-09-27 因 govulncheck 的 stdlib 漏洞修复抬版）不改块边界，已用整条门禁链复测实证。所以登记或核对前，用 `GOTOOLCHAIN=go1.26.6 go test -count=1 -race -coverpkg=./... -coverprofile=coverage.out ./...` 重新生成 profile，照它抄起始行，别按源码"看起来是哪行"猜。

**零块按完整块区间 `(文件, 起, 止)` 聚合，起始行相同的块不会互相掩盖。** 核对器曾按 `(文件, 起始行)` 聚合取 max：单行 `if` 的条件块与分支体块起始行相同（`x.go:71.8,71.48` 是条件、`x.go:71.48,74.3` 是分支体），恒被走过的条件块把同起始行的零块 max 成非零，八处真缺口被静默藏出门禁之外。核对器现与 `covermerge` 同口径按完整区间聚合，被掩盖的块重新现身后，本台账据此补齐了 handler_groups、serve 守卫与各 deadline 条目。

## api/handler_groups.go

> 本文件曾登记 `createGroup`/`getGroup` 里两处 `Manager.Get` 之后的 500 守卫（原 `handler_groups.go:71`、`:88`）——`Manager.Get` 只读内存快照、唯一错误是 `ErrNotFound`，当时判定为契约守卫。2026-09-27 按 `writeControl` 先例提为包级 seam `groupsGet`，由 `TestHandleGetGroupInternalErrorIs500` / `TestHandleCreateGroupLookupErrorIs500` 注入非 `ErrNotFound` 错误实测（500 与紧邻 404/409 均有断言），已移出台账。

> 对照：同一文件 `deleteGroup` 里那个形似的 500 分支**不是**死代码。`Manager.Delete` 把 store 的错误原样返回（不像 `Put`/`Reload` 那样包一层上下文），存储故障会真的走到那里，已由 `TestHandleGroupStoreFailureIs500` / `TestHandleGroupStoreFailureStays500OnRetry` 用注入的失败 store 实测覆盖。同形状的分支，一个可达一个不可达，差别在下游契约而不在代码写法。

## api/handler_surfaces.go

- `github.com/cuihairu/herald/api/handler_surfaces.go:129` — DELETE 臂里 `Unfollow` 之后转 422 的守卫。到达条件：handler 前置校验放行后 `Unfollow` 仍报错。确定性拒绝不可达：两层校验完全同口径（handler 的 `idPattern`（≡ `audience.ValidID`）+ channel 1-64 界，`Unfollow` 内部同判），`source` 是常量 `audience.SourceAdmin` 恒合法；唯一残余到达路径是 `Unfollow` 内部 `InvalidateFor`/`TerminateFor` 的调度窗口（读与失效/终止之间落进一次并发删除，错误经 `Unfollow` 原样传到本分支）——即 `core/audience/sources.go:140`/`:150` 已登记的那两条窗口，api 层仅是它们的传播点，而 `SourceAdapter` 是具体类型非接口，api 测试无从确定性构造。若日后 `Unfollow` 新增校验维度，此处应随之变为可达并补 422 实测。行号 2026-10-08 随阶段③集成方对接批次（联系面绑定面落地）以 `:82` 登记；2026-10-10 私密 feed token 读口（审计 #22）把 GET 读臂插到 DELETE 臂之上，块整体下移到 :129——同批台账曾把 RSSToken 守卫误标到 :129（实际在 :52，见下），行号错位被 `--gate` 的计数缺陷（`zero_check.py` 恒报 100%）掩盖，该缺陷修复时一并校正。

> 对照：GET 读臂里 `RSSToken` 之后转 500 的守卫（:52）一度按「api 层无注入点」预定登记——实际 `core/audience` 的熵源 seam `randRead` 只差导出一步（「缺 seam」从来不是死因）。2026-10-10 导出为 `audience.RandRead`，由 `TestAudienceSurfacesReadTokenFailure` 注入熵失败实测 500 与失败后重新 mint，移出台账。

## api/handler_sources.go

- `github.com/cuihairu/herald/api/handler_sources.go:237` — `HandleSubscriptions` POST 臂里 `Toggle` 之后转 422 的守卫。到达条件：`checkSourceFields` 放行后注册表仍拒绝——但两者校验完全同口径（受众 id 模式、品类/渠道 1-64 字符，`validateRelation` 之外无其他约束），动作方来源是常量 `preference_center`，且开启路径走 `Subscribe`（强制可退订策略位，不存在 must-deliver 拒绝）。两层校验互为镜像时恒不可达的契约守卫；若日后注册表新增校验维度，此处应随之变为可达并补 422 实测。

## api/handler_console.go

- `github.com/cuihairu/herald/api/handler_console.go:432` — `HandleConsoleAppSecrets` 里 `RotateAppSecret` 之后 `ErrNotFound` 转 404 的守卫。到达条件：`consoleAppForCaller` 刚以同一 appID 装载命中，紧接着的 mint 事务内 `SELECT 1 FROM apps` 却查无此行——即一次并发删除恰好落在同一请求的装载与 mint 之间（pg 部署的 APP-M1-08 并发窗口）。单线程 handler 内两次读无让渡点，确定性构造不可行；窗口语义由真实并发验收（`TestConsoleConcurrentRotationKeepsTwoActiveKeys`）覆盖。行号 2026-12-05 随 CI 100% 覆盖门批次照 go1.26.6 profile 登记（239.40,242.4）；2026-12-06 随 APP-M4-02 批次（consoleListApps 统计窗口段前置插入）整体下移，照 go1.26.6 profile 重抄至 :334（334.40,337.4）；同日随 APP-M4-03 批次（HandleConsoleAppStats 统计脸前置插入 +89 行）整体下移，重抄至 :423（423.40,426.4）；同日随 APP-M5-02 批次（简报脸 import 段前置插入 +2 行）整体下移，重抄至 :425（425.40,428.4）；同日随 APP-M5-03 批次（SetBriefLocation setter 前置插入 +7 行）整体下移，照 go1.26.6 profile 重抄至 :432（432.40,435.4）。

- `github.com/cuihairu/herald/api/handler_console.go:496` — `HandleConsoleAppStatus` 里 `DisableApp`/`EnableApp` 之后 `ErrNotFound` 转 404 的守卫。同型：前置装载刚命中同一 appID，紧随的 `UPDATE apps` 却 0 行命中——请求中并发删除的调度窗口；行在时 sqlite 的 `changes()` 不为 0，单线程下确定性不可构造。存储故障（锁/连接）走的是同函数紧邻的 500 臂，已由 `TestConsoleWriteContentionSurfacesAs500` 实测。行号 2026-12-05 登记（303.40,306.4）；2026-12-06 随 APP-M4-02 批次（统计窗口段前置插入）整体下移，照 go1.26.6 profile 重抄至 :398（398.40,401.4）；同日随 APP-M4-03 批次（HandleConsoleAppStats 统计脸前置插入 +89 行）整体下移，重抄至 :487（487.40,490.4）；同日随 APP-M5-02 批次（简报脸 import 段前置插入 +2 行）整体下移，重抄至 :489（489.40,492.4）；同日随 APP-M5-03 批次（SetBriefLocation setter 前置插入 +7 行）整体下移，照 go1.26.6 profile 重抄至 :496（496.40,499.4）。

- `github.com/cuihairu/herald/api/handler_console.go:507` — 状态翻转提交后 `AppByAppID` 重读转 500 的守卫。到达条件：写入与重读之间同一行变得不可读——跨进程的并发损坏/删除（调度窗口），或存储整体失效（那会先让前置装载与写入失败，走不到这里）。行级损坏会在前置装载处先失败（同一查询同一行，确定性同结果），故本分支需两次访问之间状态变化，确定性构造不可行。行号 2026-12-05 登记（314.16,317.3）；2026-12-06 随 APP-M4-02 批次（统计窗口段前置插入）整体下移，照 go1.26.6 profile 重抄至 :409（409.16,412.3）；同日随 APP-M4-03 批次（HandleConsoleAppStats 统计脸前置插入 +89 行）整体下移，重抄至 :498（498.16,501.3）；同日随 APP-M5-02 批次（简报脸 import 段前置插入 +2 行）整体下移，重抄至 :500（500.16,503.3）；同日随 APP-M5-03 批次（SetBriefLocation setter 前置插入 +7 行）整体下移，照 go1.26.6 profile 重抄至 :507（507.16,510.3）。

- `github.com/cuihairu/herald/api/handler_console.go:593` — `HandleConsoleAppBrief` 里 `SetAppBriefEnabled` 之后 `ErrNotFound` 转 404 的守卫（APP-M5-02）。同型：前置 `consoleAppForCaller` 刚以同一 appID 装载命中，紧随的 `UPDATE apps SET brief_enabled` 却 0 行命中——请求中并发删除的调度窗口；行在时 sqlite 的 `changes()` 不为 0，单线程下确定性不可构造。存储故障臂（500）已由 `TestConsoleBriefStorageFaultsAre500` 去 brief_enabled 列重建 apps 保行实测。行号 2026-12-06 随 APP-M5-02 批次照 go1.26.6 profile 登记（586.40,589.4）；同日随 APP-M5-03 批次（SetBriefLocation setter 前置插入 +7 行）整体下移，重抄至 :593（593.40,596.4）。
- `github.com/cuihairu/herald/api/handler_console.go:639` — `HandleConsoleAppBriefPreview` 里 `AppBriefRef` 之后 `ErrNotFound` 转 404 的守卫（APP-M5-02）。同型：前置装载刚命中同一 appID（两读同扫 apps/users），紧随的重读却查无此行——请求中并发删除的调度窗口，单线程 handler 内两次读无让渡点，确定性构造不可行。非 NotFound 存储故障臂（500）已由 `TestConsoleBriefStorageFaultsAre500`（DROP users / DROP app_deliveries）实测。行号 2026-12-06 随 APP-M5-02 批次照 go1.26.6 profile 登记（632.40,635.4）；同日随 APP-M5-03 批次（SetBriefLocation setter 前置插入 +7 行）整体下移，重抄至 :639（639.40,642.4）。
## api/handler_mobile.go

- `github.com/cuihairu/herald/api/handler_mobile.go:192` — `visibleAudiences` 里 `audiencesManager.List` 失败降级守卫（APP-M7-03）。`audience.Manager.List` 只读构造时建好的内存快照表，恒返回 nil 错误（无 I/O、无注入点），且 handler 持有的是具体类型 `*audience.Manager` 而非 seam 接口，api 测试无从构造失败。降级语义（读失败仍保底 username 直属行）与正常路径已由 `TestMobileNotificationsFace` 实测。行号 2026-12-06 随 APP-M8-02 批次（visibleAudiences 双词汇重构）平移重登记（192.16,194.3）；同函数 nil-manager 臂由 `TestMobileNotificationsNoAudienceManager` 实测。
- `github.com/cuihairu/herald/api/handler_mobile.go:185` — `visibleAudiences` 内 `add` 闭包的 ref-形状直通臂（APP-M8-02）：入参已带 `user:` 前缀时不重复加前缀。两个生产词表都进不去——受众 id 走 `idPattern`（`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,63}$`，无冒号），注册用户名走 `validUsername`（同字集），即调用点的 id/username 恒为裸形状；该臂是对未来 ref 形状输入的范式保持防御。正常路径（裸 id 加前缀 + 已加前缀行的双词汇匹配）由 `TestMobileNotificationsFace` 的 ref 形状种子行实测。行号 2026-12-06 随 APP-M8-02 批次照 go1.26.6 profile 登记（185.3,185.17）。

## cmd/heraldd/main.go

- `github.com/cuihairu/herald/cmd/heraldd/main.go:43` — `if code := run(os.Args); code != 0` 的失败分支块（`os.Exit(code)`）。`os.Exit` 跳过 GOCOVERDIR 转储，任何以 exit 结尾的路径都无法留下覆盖数据。错误退出码语义已由 `run()`/`serveCmd` 返回码的单测覆盖（main 只是转发该返回码）。行号 2026-10-08 随文档一致性审计批次核对（原 49，main() 定义随批次 10-11 的 import 与注释增长整体下移到 :59，块起始行 60），2026-11-05 随凭据存储启动接线批（faa2891 的 import 与构造块）再下移 2 行（现 62），2026-11-09 随 LAY-001 拆分（serveCmd 装配子步骤抽入 serve.go + import 剪枝）main() 整体上移，自 main.go:62 迁至 :41；块起始行照 go1.26.6 profile 重抄（41.37,43.3）；2026-12-06 随 APP-M5-03 批次（main.go brief+service 两条 import 前置插入 +2 行）整体下移，重抄至 :43（43.37,45.3）。

> 本文件曾登记 `serveCmd`/`workerCmd` 两个注册循环里的 `manager.RegisterProvider` 重复名守卫（原 `main.go:130`、`main.go:381`）——按结构不可达（factories 与 providers 分属两个 map、`cfg.Providers` 键唯一）。2026-10-01 按 `writeControl` 先例提为包级 seam `registerProvider`，由 `TestDuplicateNameGuardAbortsRegistration` 注入失败实测两处 return 1 分支（均在绑端口/起 worker 前退出），已移出台账。

## cmd/heraldd/serve.go

- `github.com/cuihairu/herald/cmd/heraldd/serve.go:562` — §13.1 集成者命名空间注册表构建失败分支（`apps.NewRegistry` 报错即拒起）。到达条件：某个 apps 种子通过了 `config.Validate` 却在 `NewRegistry` 失败——不可能：Validate 内部调用的就是同一个构造器（config.go 的校验循环把同一批种子原样喂给 `apps.NewRegistry`），种子在 Validate 阶段就会被同一条校验拒掉（`main_cover_test.go` 错误表 `app scope invalid` 已实测拒起点在 Load）；到达本分支需要同一构造器对同一输入先过后拒。两次喂入仅顺序不同（Validate 按 map 迭代、装配按 sort 后列表），而构造器的全部约束都是逐 app 或全局集合性的，与顺序无关。行号 2026-11-09 随 LAY-001 拆分（serveCmd 装配子步骤抽入 serve.go）自 main.go:460 迁入本文件（443.16,446.3）；2026-12-05 随 M1-07/09/10 批次（store 接线、public_base_url、app_rate_limit 装配）装配体整体下移，照 go1.26.6 profile 重抄至 :480（480.16,483.3）；同日随 HERALD-MERGE-001（imac 线 18 提交并入 main，Mirror 装配段入装配体）再下移，重抄至 :516；2026-12-06 随 APP-M4-02 批次（digest 时区解析提出 Enabled 门，装配体 +3 行）下移，照 go1.26.6 profile 重抄至 :519（519.16,522.3）；同日随 APP-M1-11 批次（roles 装配门 +5 行）下移，重抄至 :524（524.16,527.3）；同日随 APP-M5-03 批次（deps 简报四字段 +10 行、装配体简报段 +28 行）整体下移，照 go1.26.6 profile 重抄至 :562（562.16,565.3）。

- `github.com/cuihairu/herald/cmd/heraldd/serve.go:646` — 来源对账探测件构建失败分支（§8，`NewProbe` 报错即拒起）。到达条件：某个 telegram/wechatmp provider 通过了工厂创建、其探测件却构建失败——不可能：探测件对 provider config 的要求是工厂要求的严格子集（telegram 探测件要 `token` ⊂ 工厂的 `token`+`chat_id`；wechatmp 探测件要 `app_id`+`app_secret` ⊂ 工厂的 `app_id`+`app_secret`+`template_id`），而扫描循环只在工厂全部成功之后运行。探测件配置残缺的拒起在 provider 创建阶段先行发生（`main_cover_test.go` 错误表已实测）。行号 2026-11-09 随 LAY-001 拆分（serveCmd 装配子步骤抽入 serve.go）自 main.go:513 迁入本文件（496.18,499.5）；2026-12-05 随 M1-07/09/10 批次装配体整体下移，照 go1.26.6 profile 重抄至 :564（564.18,567.5）；同日随 HERALD-MERGE-001（imac 线 18 提交并入 main）再下移，重抄至 :600；2026-12-06 随 APP-M4-02 批次（digest 时区解析提出 Enabled 门）下移，照 go1.26.6 profile 重抄至 :603（603.18,606.5）；同日随 APP-M1-11 批次（roles 装配门 +5 行）下移，重抄至 :608（608.18,611.5）；同日随 APP-M5-03 批次（deps 简报四字段 +10 行、装配体简报段 +28 行）整体下移，照 go1.26.6 profile 重抄至 :646（646.18,649.5）。

- `github.com/cuihairu/herald/cmd/heraldd/serve.go:231` — 启动镜像配置管理员凭证进库（APP-M1-07 `SeedAdminPasswordStore`）失败即拒起的装配分支。到达条件：装配打开的真实 sqlite 库里 `SELECT hash FROM user_credentials` 读失败或镜像写入失败——不可能经配置到达：装配从 config 给定的 sqlite 路径开库，迁移保证表结构齐全，合法路径上读/写均无故障注入点（驱动级故障注入走 scriptDB，只存在于测试进程，进不了装配路径）。故障语义已在 core/auth 层实测钉死：读失败与写失败分别由 `TestSeedAdminPasswordStoreFaultArms` 两臂断言返回包装错误，装配侧仅是同一错误的拒起传播点。行号 2026-12-05 随 HERALD-MERGE-001（imac 线 18 提交并入 main，M1-07 装配段整体下移）照 go1.26.6 profile 登记；2026-12-06 随 APP-M5-03 批次（serveDeps 简报四字段前置插入 +10 行）整体下移，照 go1.26.6 profile 重抄至 :231（231.61,234.4）。

## core/auth/auth_register.go

- `github.com/cuihairu/herald/core/auth/auth_register.go:137` — `user.HashPassword` 失败转 400 的守卫。到达条件：密码先通过 handler 的 8-72 字节校验、再被 bcrypt 拒绝——`bcrypt.GenerateFromPassword` 的唯一错误路径是 >72 字节（`ErrPasswordTooLong`），与 handler 的上界完全同口径（恰 72 字节两侧都放行）。两层互为镜像时恒不可达的契约守卫；若日后 bcrypt 成本或上限变化，此处应随之复核并补实测。行号 2026-12-05 随 CI 100% 覆盖门批次照 go1.26.6 profile 登记（132.16,135.3）；同日随 HERALD-MERGE-001（本线 M1-07 重启回退批在注册路径上方插入 admin 复用校验注释块）下移 5 行，重抄至 :137。

## core/limiter/limiter.go

- `github.com/cuihairu/herald/core/limiter/limiter.go:198` — `Wait` 复用分支里 drain `select` 的 `case <-timer.C:` 接收臂。到达条件：`timer.Stop()` 返回 false 且 timer.C 仍有缓冲值。不可能——进 else 复用分支前，循环顶部的 `select` 已经消费了本 timer 的触发值（`case <-timerC:`），`Stop()` 恒返回 false（timer 已触发）时 C 恒空，接收臂走 `default:`。该臂是防御性死代码（标准 drain 惯用法），行为已由 `TestWaitReusesTimerAcrossSpins` 实测（future-lastTime 桶迫使 Wait 多次重旋，else/Stop-false/default 全命中、该接收臂恒零）。2026-11-02 登记；2026-11-04 行号自 :184 更正为 :198——块随 limiter.go 早前批次的注释/守卫改动整体下移 14 行，照 go1.26.6 profile 重抄。

- `github.com/cuihairu/herald/providers/builtin/wechatmp/wechatmp.go:312` — `GetToken` 写锁内双检的命中分支。到达条件：并发调用方的读检查落在「缓存已过期且无人持写锁」的窗口内，且其写锁申请排在刷新胜者之后——窗口是读检查到加锁之间的微秒级间隙，能否命中完全取决于调度，确定性构造不可行（RWMutex 下读者会被持写锁者挡住，无法从外部制造该窗口）。分支**行为**已由 `TestTokenCacheConcurrentSingleFetch` 与 `TestTokenCacheDoubleCheckUnderContention` 每轮确定性断言：并发下恰好一次取 token、败者复用胜者结果；语句命中是偶发的（部分轮次的 profile 里该块非零，此时本条目自然不参与豁免）。

## core/audience/reconcile.go

- `github.com/cuihairu/herald/core/audience/reconcile.go:127` — 对账纠正扫尾里 `TerminateFor` 的失败分支。同 `sources.go:150`:扫尾只迭代 subscription 关系（must-deliver 拒绝不可达），剩余到达条件是 `RelationsByType` 快照到终止之间的并发删除——调度窗口；守卫保证单条失败不中断本轮纠正。

- `github.com/cuihairu/herald/core/audience/reconcile.go:118` — 对账纠正路径里 `InvalidateFor` 的失败分支。到达条件：快照读到 `active` 之后、调用失效之前的窗口内，另一个入口（并发的取关事件或对账轮次）已把同一联系面置为 `invalid`——窗口是微秒级读写间隙，能否命中完全取决于调度，确定性构造不可行（与 wechatmp `GetToken` 双检同型）。分支语义（已失效的联系面不重复纠正）由 `Unfollow` 幂等测试与对账快照过滤测试共同保证。

## core/audience/sources.go

- `github.com/cuihairu/herald/core/audience/sources.go:140` — `Unfollow` 里 `InvalidateFor` 的失败分支。守卫刚读过联系面状态（非 `invalid` 才调用），到达条件是读与调用之间落进一次并发失效——调度窗口，同上型。

- `github.com/cuihairu/herald/core/audience/sources.go:150` — `Unfollow` 全停扫尾里 `TerminateFor` 的失败分支。扫尾只迭代 subscription 关系，而 `Subscribe` 强制可退订策略位，must-deliver 拒绝不可达；剩余到达条件是快照到终止之间一次并发删除（`ErrRelationNotFound`）——调度窗口。守卫语义（单条失败不中断全停）由 `/stop` 全停测试保证。

## core/feeds/rss.go

- `github.com/cuihairu/herald/core/feeds/rss.go:73` — `RenderRSS` 里 `xml.MarshalIndent` 的失败分支。被序列化的 `rssXML` 只含 string/bool 字段与同构嵌套 struct/slice；`encoding/xml` 对字符串值里的非法 XML 字符（`\x00`、孤立 `\xff`、U+FFFE）是**转义成字符引用**而不是报错（2026-10-07 用 go1.26.6 实测：含全部三类字符的文档 `MarshalIndent` 恒 nil），编码器唯一错误源是底层 writer——这里是 `bytes.Buffer`，写入恒成功。恒不可达的防御分支，不需要任何测试。

## core/websocket/server.go

- `github.com/cuihairu/herald/core/websocket/server.go:464` — `state.conn.SetWriteDeadline` 的失败分支。gorilla v1.5.3 的 `SetWriteDeadline` 是纯字段赋值 `c.writeDeadline = t; return nil`，**任何**输入下都不返回错误（与 `SetReadDeadline` 不同，后者才转发给 `net.Conn`）。这一行是恒 nil，不需要任何测试；真实的发送失败在紧随其后的 `WriteMessage` 里报出，那里已有实测覆盖。（行号 2026-11-02 随 `8bcb8db` 在 `handleWebSocket` 加 `SetReadLimit` 下移 12 行自 370 更正 382，同日后随 worker-auth/停机闸门 SEC 批次（955e11b、3b0696f、55d690b、566a704）再加 59 行，更正为 441，同日随 register ack 移出 hub 锁的重构再下移 13 行，更正为 454；2026-11-04 照 go1.26.6 profile 再自 :454 更正为 :464——块随后续 websocket 批次（ack 序列化 hunk 等）整体下移 10 行，登记时仅凭就地注释被计为 annotated，`--gate` 下不参与豁免才暴露。）

## internal/store/deliveries.go

- `github.com/cuihairu/herald/internal/store/deliveries.go:237` — `ListDeliveriesForAudiences` 扫描循环内 `scanAppDelivery` 失败臂（APP-M7-03）。行来自刚成功的 SELECT，行级损坏需驱动故障注入（store 层无 scriptDB 类注入器）；`scanAppDelivery` 的错误翻译语义与同族扫描臂已由 `TestScanDeviceErrorArms`（devices.go 同型桩）实测。行号 2026-12-06 随 APP-M7-03 批次照 go1.26.6 profile 登记（237.17,239.4）。

## internal/store/devices.go

> APP-M7-01 设备表（契约拍板 4）。错误臂分三类：sqlite 驱动恒不失败的（RowsAffected 纯读 changes()）、熵源失败（crypto/rand）与并发首注册竞态（INSERT 唯一冲突重试，单进程测试无法确定性构造交错）。扫描错误翻译臂（ErrNoRows→ErrNotFound、其他错误透传）已由 `TestScanDeviceErrorArms` 以桩实测，不在账。以下行号 2026-12-06 随 APP-M7-03 批次（归属轴 user_id→username，注释与列名同步 +3 行）整体下移，照 go1.26.6 profile 重抄。

- `github.com/cuihairu/herald/internal/store/devices.go:76` — UpsertDevice 更新臂 `res.RowsAffected()` 失败分支（76.47,78.4）。sqlite 驱动的 RowsAffected 是纯 `changes()` 读，连接存活时恒 nil 错误；无注入点。
- `github.com/cuihairu/herald/internal/store/devices.go:83` — `randomToken(16)` 失败分支（83.17,85.4）。crypto/rand 读 /dev/urandom 失败是系统级故障（熵源不可用），单测无注入点。
- `github.com/cuihairu/herald/internal/store/devices.go:90` — 设备 INSERT 错误条件块（90.46,91.30）。仅当 INSERT 报错才求值：唯一冲突（并发首注册）或驱动故障；单线程测试里 INSERT 恒成功（7 次实测非零）。
- `github.com/cuihairu/herald/internal/store/devices.go:91` — `isUniqueViolation` 命中转重试的 continue 臂（91.30,92.13）。到达条件：两个进程/请求对同一 push_token 并发首注册，本请求的 INSERT 恰落进对方提交之后——单进程测试无法确定性构造该交错（本表路径无 scriptDB 类驱动故障注入器）；重试语义由循环结构保证（attempt 0..1）。
- `github.com/cuihairu/herald/internal/store/devices.go:94` — INSERT 非 Unique 违约的错误返回臂（94.4,94.59）。存储级故障（锁/连接失效）经驱动到达；同类故障语义已由 api 面 `TestMobileStorageFaultsAre500`（DROP TABLE）在 handler 层实测 500，store 层仅是错误包装传播点。
- `github.com/cuihairu/herald/internal/store/devices.go:98` — 两次 attempt 均撞唯一冲突后的耗尽返回（98.2,98.85）。需同一 token 在两次 INSERT 之间被并发注册两次——比 :91 更深一层的调度窗口，确定性构造不可行；循环界保证了不会无限重试。
- `github.com/cuihairu/herald/internal/store/devices.go:106` — `deviceByToken` 重读失败分支（106.16,108.3）。重读发生在同一调用刚写/刚命中之后，行变不可读需两次语句间并发删除的调度窗口（同 handler_console.go:432 类）；happy 臂 12 次实测非零。
- `github.com/cuihairu/herald/internal/store/devices.go:125` — ListDevicesByUser 扫描循环内 `scanDevice` 失败臂（125.17,127.4）。行来自刚成功的 SELECT，行级损坏需驱动故障注入；错误翻译语义已由 `TestScanDeviceErrorArms` 桩实测。
- `github.com/cuihairu/herald/internal/store/devices.go:142` — DeleteDevice 的 `RowsAffected` 失败分支（142.16,144.3）。同 :76，sqlite 驱动纯读恒不失败。
- `github.com/cuihairu/herald/internal/store/devices.go:157` — MarkDeviceInvalid 的 UPDATE 失败臂（157.43,159.3）。未知 token 是 0 行命中的成功（`TestMarkDeviceInvalidUnknownToken` 已测），只有驱动级故障能到达本分支；存储故障在 api 面已实测（DROP TABLE→500）。

## apps-sdk/go/example/main.go

- `github.com/cuihairu/herald/apps-sdk/go/example/main.go:36` — `if err := run(ctx, loadDemoConfig()); err != nil` 失败分支块（`fmt.Fprintln` + `os.Exit(1)`），同上：exit 路径跳过 GOCOVERDIR 转储。失败语义已由 `run()` 层的 `TestRunRefusesWithoutToken` / `TestRunStepFailures` 覆盖。行号 2026-10-10 随 apps-sdk 可运行示例批次（第四个门禁入口）登记。

## examples/quickstart/main.go

- `github.com/cuihairu/herald/examples/quickstart/main.go:23` — `if err := run(ctx); err != nil` 失败分支块（`fmt.Fprintln` + `os.Exit(1)`），同上：exit 路径跳过 GOCOVERDIR 转储。失败语义已由 `run()` 层的 `TestRunCanceledContext` 覆盖。

## worker-sdk/go/client.go

- `github.com/cuihairu/herald/worker-sdk/go/client.go:276` — `writeControl` 里 `conn.SetWriteDeadline` 的失败分支。gorilla v1.5.3 的 `SetWriteDeadline` 是纯字段赋值 `c.writeDeadline = t; return nil`，**任何**输入下都不会返回错误（与 `SetReadDeadline` 不同，后者才转发给 `net.Conn`）。真实传输失败由 `WriteMessage` 返回，已由 `TestRegisterWriteControlFailure` 覆盖。（行号 2026-11-02 随 worker-auth SEC 批次自 275 下移 1 行，更正为 276。）

> 登记行号会被注释改动顶掉：本文件里 `client.go:275`、`server.go:370` 各块上方都压着多行注释，增删一行整块位移，而 `zero_check` 按 `文件:起始行` 匹配，一对上路块就退回"未定性"并让门禁变红——所以**改动这些块附近的注释后要重跑门禁**（且必须用 go1.26.6，见页首纪律），别只看测试是否通过。

> 对照：`client.go:175` 那个**形状看起来一样**的 `SetReadDeadline` 失败分支一度也躺在本台账里，其实是可达的——`writeControl` 是包级变量，测试可以注入"报告成功但先 Close 掉连接"的实现，它转发的 `net.Conn` 随即返回 `use of closed network connection`。已由 `TestRegisterReadDeadlineFailsOnClosedConn` 实测覆盖并移出台账。教训是别按"形状像"登记：先查被调方在目标版本下的真实实现（`SetWriteDeadline` 恒 nil、`SetReadDeadline` 转发），再判断有没有可达路径。同款模式已应用两次：`cmd/heraldd/main.go` 的 `registerRemoteWorker` 读 ack 的 `SetReadDeadline` 失败分支（原登记 `main.go:556`）与本条目同族——本文件原登记的 `client.go:197`（清 ack 截止时间）已于 2026-09-27 各提出包级 seam `setReadDeadline`、由 `TestRegisterRemoteWorkerReadDeadlineFailure` / `TestRegisterClearDeadlineFailure` 注入失败实测覆盖并移出台账。"缺 seam"从来不是死因，是待办。

## worker-sdk/go/example/main.go

- `github.com/cuihairu/herald/worker-sdk/go/example/main.go:35` — `if err := run(ctx, demoConfig()); err != nil` 失败分支块（`fmt.Printf` + `os.Exit(1)`），同上：exit 路径跳过 GOCOVERDIR 转储。失败语义已由 `run()` 层的 `TestRunFailsFastWhenCoreUnreachable` 覆盖。

## tools/apisixgen/main.go

- `github.com/cuihairu/herald/tools/apisixgen/main.go:20` — `if err := run(...); err != nil` 失败分支块（`fmt.Fprintln` + `os.Exit(1)`），同上：exit 路径跳过 GOCOVERDIR 转储。失败语义已由 `run()` 层的 `TestRunRefusesBrokenInputs` 逐臂实测；main 只是转发该错误退出码。行号 2026-12-05 随 CI 100% 覆盖门批次照 go1.26.6 profile 登记（20.63,23.3）。

## core/queue/nats.go

- `github.com/cuihairu/herald/core/queue/nats.go:91` — `jetstream.New(conn)` 失败分支块（`conn.Close()` + 包装报错）。到达条件：`nats.Connect` 成功后、`jetstream.New` 执行的窗口内连接死亡——`NewNATSQueue` 在同一函数内顺序执行 Connect→jetstream.New，外部无注入点（嵌入 server 可控的是启停时机，关停竞态不确定，无法确定性驱动）；`jetstream.New` 本身只做客户端侧包装（异步订阅），对活连接不产生服务端往返错误。防御语义必要：js 为 nil 的后续解引用不可接受。同型的 JS 初始化错误在 JetStream 未启用 server 上由 stream 创建臂（`failed to create stream`，TestNewNATSQueueServerFailures 实测）承担暴露。行号 2026-12-08 随 APP-Q-003 批次照 go1.26.6 profile 登记（91.16,94.3）。
