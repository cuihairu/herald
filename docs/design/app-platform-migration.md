# App 平台：单机 SQLite → PostgreSQL 数据迁移路径

状态：定稿（随 APP-M1-07 `store.dialect`/`store.dsn` 接线落地）
日期：2026-12-05
范围：存量单机 SQLite 部署（`auth.store_path` 或 sqlite 方言 `store.dsn` 指向文件）升级到 PostgreSQL 的数据迁移、双跑切换与回滚。受众是持有存量 sqlite 文件的部署运维方。

---

## 0. 定位与边界

- 设计 §3.0（app-platform.md:161）曾裁定「不做双写/在线换库工具（新部署选 PG，存量 sqlite 用户停机窗口用 pgloader 自迁）」。本文档把「停机窗口自迁」细化为 herald 专属路径，**仍不引入产品内双写**：影子阶段的增量由独立迁移工具承担，`heraldd` 进程同一时刻只持一个后端（`BackendSQL` 单解，internal/store/dialect.go:55-78）。
- **不用 pgloader 的理由**：目标 schema 必须是 `migrations_postgres.sql` 的正典结构（八表、索引、BOOLEAN/JSONB 列型），pgloader 会按源数据自行推断建表，产出的 schema 与正典不一致，事后仍要 `ALTER` 对齐；且 `api_keys.revoked` 在 PG 侧刻意保持 INTEGER（见 §2.4），通用工具的类型推断恰好会把它转成 BOOLEAN。自写复制器直接向「已由 `OpenDialect` 迁移好的正典 schema」插行，零 schema 漂移。
- **单机 SQLite 字节级兼容是硬约束**：迁移全程对 sqlite 源只发 `SELECT` 与一次 `VACUUM INTO`（产出独立快照文件，不改写源库）。`heraldd` 进程在影子阶段继续以 sqlite 服务，行为与迁移前逐字节一致。
- 前提：部署已升级到含 APP-M1-01/02/07 的版本（双方言迁移脚本 + 配置接缝）。旧版本先原地升级（sqlite 兼容路径不变），再走本文档。

## 1. 源表 → PG 表字段映射（逐字段对拍）

两侧权威来源：`internal/store/migrations_sqlite.sql` 与 `internal/store/migrations_postgres.sql`（`go:embed`，由 `runMigrations` 按方言执行，internal/store/migrations.go:22-31、73-84）。「Go 读写面」列给出该列实际经手的产品代码位置，映射表逐字段与这些位置对拍过：列名、可空性、类型转换与读写方向一致。

列顺序即 `INSERT` 建议顺序；依赖顺序为 users → apps → app_secrets → app_events / app_deliveries / cleanup_state（apps.owner_user_id 与 app_secrets.app_id 有 FK，migrations_postgres.sql:37、48）。

### 1.1 users

| 字段 | sqlite（migrations_sqlite.sql:32-39） | postgres（migrations_postgres.sql:26-33） | 转换 | Go 读写面 |
|---|---|---|---|---|
| user_id | `TEXT PRIMARY KEY`（:33） | `TEXT PRIMARY KEY`（:27） | 直拷 | 写 users.go:35；读 users.go:102 |
| username | `TEXT NOT NULL UNIQUE`（:34） | `TEXT NOT NULL UNIQUE`（:28） | 直拷 | 写 users.go:35；读 users.go:51 |
| password_hash | `TEXT NOT NULL`（:35） | `TEXT NOT NULL`（:29） | 直拷（bcrypt 串原样） | 写 users.go:35 |
| status | `TEXT NOT NULL DEFAULT 'active'`（:36） | 同（:30） | 直拷（active/pending/disabled，users.go:19-23 常量） | 写 users.go:88 |
| created_at | `INTEGER NOT NULL`（:37） | `BIGINT NOT NULL`（:31） | 直拷，unix 秒 | 写 users.go:36 |
| last_login_at | `INTEGER` 可空（:38） | `BIGINT` 可空（:32） | 直拷；NULL 保持 NULL | —（M2 尚未回写，预留列） |

### 1.2 apps（含两处布尔转换）

| 字段 | sqlite（migrations_sqlite.sql:41-50） | postgres（migrations_postgres.sql:35-44） | 转换 | Go 读写面 |
|---|---|---|---|---|
| app_id | `TEXT PRIMARY KEY`（:42） | 同（:36） | 直拷 | 写 apps.go:120；读 apps.go:169 |
| owner_user_id | `TEXT NOT NULL REFERENCES users(user_id)`（:43） | 同（:37） | 直拷；先迁 users | 写 apps.go:120 |
| display_name | `TEXT NOT NULL`（:44） | 同（:38） | 直拷 | 写 apps.go:120 |
| environment | `TEXT NOT NULL DEFAULT 'default'`（:45） | 同（:39） | 直拷 | 读 apps.go:169 |
| signature_enabled | `INTEGER NOT NULL DEFAULT 0`（:46） | `BOOLEAN NOT NULL DEFAULT FALSE`（:40） | **0/1 → false/true**（§2.1） | —（§2.2 HMAC 未实施，列预留） |
| brief_enabled | `INTEGER NOT NULL DEFAULT 1`（:47） | `BOOLEAN NOT NULL DEFAULT TRUE`（:41） | **0/1 → false/true**（§2.1） | —（M5 简报未实施，列预留） |
| status | `TEXT NOT NULL DEFAULT 'enabled'`（:48） | 同（:42） | 直拷（enabled/disabled） | 写 apps.go:194（启停翻转） |
| created_at | `INTEGER NOT NULL`（:49） | `BIGINT NOT NULL`（:43） | 直拷，unix 秒 | 写 apps.go:121 |

### 1.3 app_secrets（含 JSONB 转换）

| 字段 | sqlite（migrations_sqlite.sql:52-63） | postgres（migrations_postgres.sql:46-57） | 转换 | Go 读写面 |
|---|---|---|---|---|
| id | `TEXT PRIMARY KEY`（:53） | 同（:47） | 直拷（`sec_`+hash 前 16 位） | 写 apps.go:130 |
| app_id | `TEXT NOT NULL REFERENCES apps(app_id) ON DELETE CASCADE`（:54） | 同（:48） | 直拷；先迁 apps | 写 apps.go:130 |
| secret_hash | `TEXT NOT NULL UNIQUE`（:55） | 同（:49） | 直拷（sha256 hex，无明文可迁） | 写 apps.go:130；读 apps_secrets.go:127 |
| summary | `TEXT NOT NULL`（:56） | 同（:50） | 直拷（前 8 位摘要） | 写 apps.go:130 |
| scopes | `TEXT NOT NULL`（:57） | `JSONB NOT NULL`（:51） | **TEXT → JSONB**（§2.2） | 写 apps.go:131（字面量 `["trigger","query","config"]`，apps.go:38）；读 apps_secrets.go:184（json.Unmarshal） |
| environment | `TEXT NOT NULL DEFAULT 'default'`（:58） | 同（:52） | 直拷 | — |
| status | `TEXT NOT NULL DEFAULT 'active'`（:59） | 同（:53） | 直拷（active/revoked） | 写 apps_secrets.go:150（吊销） |
| created_at | `INTEGER NOT NULL`（:60） | `BIGINT NOT NULL`（:54） | 直拷，unix 秒 | 写 apps.go:131 |
| revoked_at | `INTEGER` 可空（:61） | `BIGINT` 可空（:55） | 直拷；NULL 保持 NULL | 写 apps_secrets.go:150-152；读 apps_secrets.go:188-191 |
| last_used_at | `INTEGER` 可空（:62） | `BIGINT` 可空（:56） | 直拷；NULL 保持 NULL | 写 apps_secrets.go:137-139（认证触摸）；读 apps_secrets.go:192-195 |

### 1.4 app_events

| 字段 | sqlite（migrations_sqlite.sql:67-75） | postgres（migrations_postgres.sql:61-69） | 转换 | Go 读写面 |
|---|---|---|---|---|
| id | `TEXT PRIMARY KEY`（:68） | 同（:62） | 直拷；**续传游标键**（§5.2） | —（M3-05 未实施；console 统计子查询读 apps_console.go:93） |
| app_id | `TEXT NOT NULL`（:69） | 同（:63） | 直拷 | 同上 |
| kind / target / urgency / title | `TEXT` 可空（:70-73） | 同（:64-67） | 直拷；NULL 保持 NULL | 同上 |
| created_at | `INTEGER NOT NULL`（:74） | `BIGINT NOT NULL`（:68） | 直拷，unix 秒 | 同上 |

### 1.5 app_deliveries

| 字段 | sqlite（migrations_sqlite.sql:79-93） | postgres（migrations_postgres.sql:73-87） | 转换 | Go 读写面 |
|---|---|---|---|---|
| id | `TEXT PRIMARY KEY`（:80） | 同（:74） | 直拷（任务 ID，幂等键） | upsert deliveries.go:75-90（`ON CONFLICT(id)`）；读 deliveries.go:121-146 |
| app_id | `TEXT NOT NULL`（:81） | 同（:75） | 直拷 | 同上 |
| provider / status / level | `TEXT` 可空（:82-84） | 同（:76-78） | 直拷 | 同上 |
| retry_count | `INTEGER` 可空（:85） | `INT` 可空（:79） | 直拷 | 同上 |
| last_error / audience_id / category / source / event_id | `TEXT` 可空（:86-90） | 同（:80-84） | 直拷；NULL 保持 NULL | 同上 |
| created_at | `INTEGER NOT NULL`（:91） | `BIGINT NOT NULL`（:85） | 直拷，unix 秒 | 写 deliveries.go:107 |
| updated_at | `INTEGER NOT NULL`（:92） | `BIGINT NOT NULL`（:86） | 直拷，unix 秒；**增量水位**（§4.2） | 写 deliveries.go:107（upsert 取最新） |

### 1.6 cleanup_state

| 字段 | sqlite（migrations_sqlite.sql:99-102） | postgres（migrations_postgres.sql:93-96） | 转换 | Go 读写面 |
|---|---|---|---|---|
| table_name | `TEXT PRIMARY KEY`（:100） | 同（:94） | 直拷 | —（M3-02 清理未实施，水位预留） |
| last_run_at | `INTEGER NOT NULL`（:101） | `BIGINT NOT NULL`（:95） | 直拷，unix 秒 | —（同上） |

### 1.7 存量两表 api_keys / user_credentials（必迁，否则切换后登录与仪表盘 API key 失效）

| 字段 | sqlite | postgres | 转换 | Go 读写面 |
|---|---|---|---|---|
| api_keys.id/name/prefix/hash | migrations_sqlite.sql:19-22 | migrations_postgres.sql:13-16 | 直拷（TEXT 族两侧同型） | 写 store.go:155-157；读 store.go:183 |
| api_keys.created_at | `INTEGER`（:23） | `BIGINT`（:17） | 直拷，unix 秒 | 写 store.go:157 |
| api_keys.revoked | `INTEGER NOT NULL DEFAULT 0`（:24） | **`INTEGER NOT NULL DEFAULT 0`（:18，PG 侧同为 INTEGER）** | **直拷，不做布尔转换**（§2.4 特例） | 写 store.go:214（`= 1`）；读 store.go:203（`revoked != 0`） |
| user_credentials.username/hash | migrations_sqlite.sql:27-30 | migrations_postgres.sql:21-24 | 直拷 | 写 store.go:279-281；读 store.go:291 |

对拍方法备注：每行三处核对——① sqlite 列/类型对 `migrations_sqlite.sql` 行号；② PG 列/类型对 `migrations_postgres.sql` 行号；③ 转换规则对 Go 读写面的实际序列化行为（例如布尔列两侧产品代码尚无读写时，以 PG 集成测试 dialect_postgres_test.go:108-113、153-163 的 BOOLEAN 往返为准；scopes 的 JSONB 行为以 dialect_postgres_test.go:117-120、176-178 的 `$n::jsonb` 写入与「解析后比较」为准）。

## 2. 类型转换规则

### 2.1 BOOLEAN：sqlite INTEGER 0/1 → PG BOOLEAN

- 适用列且仅限：`apps.signature_enabled`、`apps.brief_enabled`（§1.2）。迁移时 `0 → false`、`非 0 → true`（与 PG 显式 cast `int::boolean` 同义：0 为 false，其余为 true）。
- Go 复制器里最稳的形态：sqlite 侧 `Scan` 进 `int64`，`v != 0` 得 `bool`，作为参数交给 pgx（原生编码 boolean）。SQL 形态（若走 SQL 侧转换）：`signature_enabled::int::boolean` 或 `signature_enabled <> 0`。
- **PG 不接受整型到布尔的隐式赋值转换**：直接把 `1` 当参数插 BOOLEAN 列会报 `column "..." is of type boolean but expression is of type integer`。凡布尔列必须在 Go 侧转 bool 或在 SQL 侧显式 cast。
- 反向（回滚 PG→sqlite）：`false → 0`、`true → 1`。

### 2.2 JSONB：sqlite TEXT → PG JSONB

- 适用列且仅限：`app_secrets.scopes`（§1.3）。产品写入的是字面量 `["trigger","query","config"]`（apps.go:38），读出经 `json.Unmarshal`（apps_secrets.go:184）。
- 写入：PG 侧参数带显式 cast `$n::jsonb`（产品 PG 集成测试同款，dialect_postgres_test.go:118）。非法 JSON 会让 cast 直接报错——这是想要的 fail-loud：坏数据在迁移期暴露，而不是留到运行期 `json.Unmarshal` 失败。
- **JSONB 会归一化文本**（去空白、键重排序），**校验不能字节比较**：必须两侧各自动 `json.Unmarshal` 后比较解析值（dialect_postgres_test.go:176-178 的既有实践）。产品当前 scopes 是无重复键的字符串数组，归一化无损。
- 反向（回滚）：JSONB 文本表示（`::text` 或 pgx 扫成 string）直接存回 TEXT 列，`json.Unmarshal` 兼容任意归一化形态。

### 2.3 时间：BIGINT unix 秒，两侧同型，零转换

设计 §3.0 拍板「两侧皆 BIGINT unix 秒，零方言转换」（app-platform.md:148）。sqlite `INTEGER` 即 int64；PG `BIGINT`。所有 `*_at` 列直拷整数值，**不要**过任何时区/字符串变换。可空时间列（`last_login_at`/`revoked_at`/`last_used_at`）NULL 保 NULL，Go 侧经 `sql.NullInt64`（apps_secrets.go:179-195 同款）。

### 2.4 特例：`api_keys.revoked` 在 PG 侧保持 INTEGER 0/1

PG 脚本刻意让存量两表沿用 sqlite 语义（migrations_postgres.sql:7-10 头注），`revoked` 是 `INTEGER`（:18），产品代码两侧都按 int 扫描（store.go:203 `revoked != 0`）与置位（store.go:214 `SET revoked = 1`）。迁移时**直拷 0/1，禁止套用 §2.1 的布尔转换**——转成 BOOLEAN 会让共享扫描层在 PG 上 `Scan` 失败。

### 2.5 TEXT 族与 NULL 语义

TEXT 列两侧同型直拷；`app_events`/`app_deliveries` 的可空描述列（kind/target/…/last_error）NULL 保 NULL，Go 侧 `sql.NullString`（deliveries.go:129-142 同款）。空串与 NULL 在产品读面有语义差（`String()` 还原为 ""），迁移不做归一，原样保真。

## 3. 迁移脚本骨架（Go）

形态：仓库外独立 `main` 包（或 `tools/pgmigrate`），只依赖 `internal/store` 的 `OpenDialect`（借它的幂等迁移）+ 两个驱动。整体流程：

```
pgmigrate -source-creds.db -target-dsn postgres://... [-reverse] [-batch 1000]
  1. sqlite 源快照：VACUUM INTO 'snap.db'（源库只读不动，字节级兼容约束）
  2. 打开快照（只读 SELECT）；打开 PG（OpenDialect → 正典 schema 已就位）
  3. 逐表：keyset 分批读 → 单事务多行 INSERT（ON CONFLICT 幂等）→ 提交后推进游标
  4. 全表 COUNT 对账 → 逐行深比较（JSON/布尔按 §2 口径）→ 差异报告
```

骨架（节选关键函数；错误处理与日志从略）：

```go
// 表驱动：列清单与 §1 映射表一一对应。boolCols/jsonbCols 标记 §2 的转换点。
type tableSpec struct {
	name     string
	pk       string   // keyset 游标键（续传用，全部是 TEXT 主键）
	cols     []string // INSERT 列序 = §1 表格列序
	boolCols map[string]bool   // {signature_enabled, brief_enabled}，仅 apps
	jsonCols map[string]bool   // {scopes}，仅 app_secrets
	fragile  bool              // api_keys.revoked 等「禁止自动类型猜测」的提醒位
}

var order = []tableSpec{users, apps, appSecrets, appEvents, appDeliveries, cleanupState, apiKeys, userCredentials}

const pgBatch = 1000 // 14 列 × 1000 行 = 14000 参数 < PG 65535 上限；batch 上调前先算列数×行数

func migrateTable(dst *sql.DB, src *sql.DB, t tableSpec) error {
	// 游标从目标侧推导：中断重启后 SELECT max(pk) 即续传点，无需外部状态文件。
	cursor := maxPK(dst, t) // "" 起步
	for {
		rows := readBatch(src, t, cursor, pgBatch) // WHERE pk > ? ORDER BY pk LIMIT ?
		if len(rows) == 0 {
			return nil
		}
		if err := writeBatch(dst, t, rows); err != nil {
			return err // 批内单事务：要么全落要么全不落，游标不会停在半批
		}
		cursor = rows[len(rows)][t.pkIdx]
	}
}

func writeBatch(dst *sql.DB, t tableSpec, rows [][]any) error {
	// 多语句（多行 VALUES）单 INSERT + ON CONFLICT DO NOTHING：
	//   - 初迁/续传幂等：重跑不重不漏（行已到即跳过）
	//   - 增量/合流阶段换 ON CONFLICT DO UPDATE 全字段（与产品
	//     SaveAppDeliveries 的 upsert 同形，deliveries.go:75-90：新快照胜出）
	// 布尔列：rows 装载时已按 §2.1 转 bool；JSON 列：占位符写 $n::jsonb（§2.2）。
	valueRows := make([]string, len(rows))
	args := make([]any, 0, len(rows)*len(t.cols))
	for i, r := range rows {
		ph := placeholders(len(t.cols), len(args), t.jsonCols) // $1..$n，jsonb 列附 ::jsonb
		valueRows[i] = "(" + ph + ")"
		args = append(args, r...)
	}
	tx, _ := dst.Begin()
	_, err := tx.Exec(`INSERT INTO `+t.name+` (`+strings.Join(t.cols, ", ")+`) VALUES `+
		strings.Join(valueRows, ", ")+` ON CONFLICT (`+t.pk+`) DO NOTHING`, args...)
	if err != nil {
		return tx.Rollback() // 整批回滚，游标停在批前 → 续传从本批重开
	}
	return tx.Commit()
}
```

校验与差异报告（迁移工具的收尾步骤，独立于写入路径）：

1. **行数对账**：八表逐表 `SELECT COUNT(*)`，sqlite 快照 vs PG，不等即 fail。
2. **逐行深比较**：两侧按 pk 同序流式读全列，投影到比较口径——布尔统一 `0/1`、scopes 两侧 `json.Unmarshal` 后比较解析值（§2.2）、unix 秒直比、NULL 直比。输出差异报告：每表（源行数/目标行数/缺失主键样本/不匹配主键样本/不匹配字段与两侧值），任何非零差异以非零退出码收场。
3. 报告落盘（`migrate-report.txt`），作为切换前「零差异」验收的存档证据。

## 4. 双跑与切换步骤

### 4.0 演练（切换前必做）

用生产 sqlite 的拷贝在 `deploy/postgres-compose.yml`（5433 端口）上全流程演练：初迁 → 校验报告零差异 → 用一个 `store.dialect: postgres` 的 heraldd 实例连演练库跑通「登录 → console 建 app → app token 发通知」。演练 PG 数据不保留。

### 4.1 批量初迁（在线，业务不中断）

- `VACUUM INTO` 取源库一致快照（在线读事务，不锁写者），从快照做 §3 的批量初迁。sqlite 主库与 heraldd 完全不动——**单机 SQLite 字节级兼容**在此兑现。
- 初迁用 `ON CONFLICT DO NOTHING`。

### 4.2 影子同步（在线，周期增量）

- heraldd 仍以 sqlite 为权威后端服务（设计 §3.0:161 不做产品内双写；「影子写」由本工具的周期任务承担，不在 heraldd 进程里）。
- 增量口径（全部幂等 upsert，`DO UPDATE` 全字段）：
  - `app_deliveries`：按 `updated_at` 水位取增量，与产品 upsert 同形取最新快照（deliveries.go:79-90）；
  - `users`/`apps`/`app_secrets`/`cleanup_state`：小表，直接全量重放（upsert 幂等，行数以百计时代价可忽略）；
  - `app_events`/`api_keys`/`user_credentials`：`created_at` 水位或全量重放（不可变行，DO NOTHING 即可）。
- 每轮同步后跑 §3 校验，报告应收敛到零差异。

### 4.3 停机切换（维护窗口，分钟级）

1. **优雅停服**：SIGINT/SIGTERM → heraldd 退出路径先关 manager 再 flush 投递落库协程（APP-M3-01 的退出刷盘尽力而为；cmd/heraldd/serve.go shutdown 序）。投递终态在停服前尽力落 sqlite。
2. **末次增量**：写入已停，跑一轮 §4.2 增量 + §3 校验，拿到**零差异报告**存档。
3. **配置翻转**：
   ```yaml
   store:
     dialect: postgres
     dsn: $HERALD_STORE_DSN   # ExpandEnv 展开；未解析的 $VAR 被 Validate 拒起（config/config.go:681-693）
   # auth.store_path 原样保留：postgres 方言下 BackendSQL 不再读它
   # （internal/store/dialect.go:60-68），它是回滚锚点。
   ```
4. **启动验收**：日志出现 `credential store opened dialect=postgres`（serve 侧只记方言不记 DSN，cmd/heraldd/serve.go:197）；走查 register → login → console 列表（应用俱在、secret 摘要俱在）→ 旧 app token 发一条通知成功（验证 `VerifyAppSecret` 实时读面，apps_secrets.go:123-144）→ 投递历史可查（`AppDeliveryByID`，deliveries.go:121）。
5. **sqlite 侧处置**：源文件改权限为只读防误写，**至少保留 7 天**（用户拍板的回滚窗口）。

### 4.4 回滚

- **计划内回滚**（PG 方案性放弃）：停服 → 用 `-reverse` 跑反向增量（同一骨架换向：BOOLEAN→INTEGER 0/1、JSONB→TEXT，§2.1/§2.2 反向）→ 配置翻回 `dialect: sqlite`（或删掉 store 节走 `auth.store_path` 兜底）→ 启动。
- **计划外回滚**（PG 故障）：先判断 PG 数据是否完好。数据完好优先修 PG（连接池/容量/网络），回滚成本高于修复；数据损坏才反向重建，此时接受「切换后写入 PG 的增量」需要从 PG 残库抢救或按丢失窗口处理的现实。
- 7 天窗口过后 sqlite 视为过期：回滚等同于「从 PG 反向全量重建 + 接受窗口损失」。

## 5. 失败恢复

### 5.1 批次原子性

每批一个事务（§3 `writeBatch`）：中断（进程被杀、网络断、PG 重启）时本批要么整体未落、要么整体已落，不存在半批。游标推进只在提交成功之后。

### 5.2 按 `app_events.id` 续传（幂等 upsert）

- 续传游标 = 目标库 `SELECT max(id) FROM app_events`（TEXT 主键字典序，与 `ORDER BY id` keyset 同序）。工具重启时不读外部状态文件，直接从目标侧推导各表游标。
- 幂等由两层保证：① keyset `WHERE id > 游标` 跳过已迁前缀；② 万一游标回退或重放，`ON CONFLICT DO NOTHING`（不可变表）保证重放行被跳过、`DO UPDATE`（可变表）保证后写胜出——与产品 `SaveAppDeliveries` 的任务 ID 幂等同构（deliveries.go:79-90）。
- 其余七表同机制，各自以本表 TEXT 主键续传（users.user_id / apps.app_id / app_secrets.id / app_deliveries.id / cleanup_state.table_name / api_keys.id / user_credentials.username）。

### 5.3 故障注入演练清单（工具发布前自测）

- 批中途 kill 进程 → 重启 → 行数对账仍零差异；
- 同批重放两次 → 目标无重复行（DO NOTHING）/ 状态取最新（DO UPDATE）；
- 源含非法 JSON 的 scopes 行 → `::jsonb` cast 报错 → 工具以该行主键点名 fail-loud，不静默丢行；
- 目标 PG 短暂断连 → 当前批回滚，重试后从批前游标续传。

## 6. 验收清单（切换完成判据）

- [ ] §3 差异报告零差异（八表行数相等 + 逐行深比较通过）
- [ ] 切换后 `heraldd serve` 日志 `dialect=postgres`，无迁移报错
- [ ] 存量用户登录成功（user_credentials/api_keys 迁移有效）
- [ ] console 应用列表与迁移前一致，secret 摘要一致
- [ ] 迁移前签发的 app token（含 revoked 状态）认证行为不变：active 通过、revoked 立即 401、disabled app 立即失败
- [ ] 迁移前 7 天内的投递历史在 PG 侧可查
- [ ] sqlite 源文件只读保留 ≥ 7 天，回滚步骤（§4.4）演练过一遍
