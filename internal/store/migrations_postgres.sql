-- Herald store schema, PostgreSQL dialect (target backend, design §3.0).
-- Statement discipline: one statement per block, every statement ends at a
-- semicolon terminating its own line; keep semicolons out of comment text
-- and string literals so the line-based splitter in migrations.go stays
-- exact without a real SQL tokenizer.
--
-- Legacy tables (api_keys/user_credentials) keep their sqlite-era column
-- semantics (BIGINT unix seconds, INTEGER 0/1 booleans) so the shared scan
-- layer needs no dialect branch; only the six app-platform tables (design
-- §3.2) use the postgres-native BOOLEAN and JSONB types.

CREATE TABLE IF NOT EXISTS api_keys (
	id         TEXT PRIMARY KEY,
	name       TEXT NOT NULL DEFAULT '',
	prefix     TEXT NOT NULL,
	hash       TEXT NOT NULL UNIQUE,
	created_at BIGINT NOT NULL,
	revoked    INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS user_credentials (
	username TEXT PRIMARY KEY,
	hash     TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS users (
	user_id       TEXT PRIMARY KEY,
	username      TEXT NOT NULL UNIQUE,
	password_hash TEXT NOT NULL,
	status        TEXT NOT NULL DEFAULT 'active',
	created_at    BIGINT NOT NULL,
	last_login_at BIGINT
);

CREATE TABLE IF NOT EXISTS apps (
	app_id            TEXT PRIMARY KEY,
	owner_user_id     TEXT NOT NULL REFERENCES users(user_id),
	display_name      TEXT NOT NULL,
	environment       TEXT NOT NULL DEFAULT 'default',
	signature_enabled BOOLEAN NOT NULL DEFAULT FALSE,
	brief_enabled     BOOLEAN NOT NULL DEFAULT TRUE,
	status            TEXT NOT NULL DEFAULT 'enabled',
	created_at        BIGINT NOT NULL
);

CREATE TABLE IF NOT EXISTS app_secrets (
	id           TEXT PRIMARY KEY,
	app_id       TEXT NOT NULL REFERENCES apps(app_id) ON DELETE CASCADE,
	secret_hash  TEXT NOT NULL UNIQUE,
	summary      TEXT NOT NULL,
	scopes       JSONB NOT NULL,
	environment  TEXT NOT NULL DEFAULT 'default',
	status       TEXT NOT NULL DEFAULT 'active',
	created_at   BIGINT NOT NULL,
	revoked_at   BIGINT,
	last_used_at BIGINT
);

CREATE INDEX IF NOT EXISTS idx_app_secrets_app ON app_secrets(app_id, status);

CREATE TABLE IF NOT EXISTS app_events (
	id         TEXT PRIMARY KEY,
	app_id     TEXT NOT NULL,
	kind       TEXT,
	target     TEXT,
	urgency    TEXT,
	title      TEXT,
	created_at BIGINT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_app_events_app_time ON app_events(app_id, created_at);

CREATE TABLE IF NOT EXISTS app_deliveries (
	id          TEXT PRIMARY KEY,
	app_id      TEXT NOT NULL,
	provider    TEXT,
	status      TEXT,
	level       TEXT,
	retry_count INT,
	last_error  TEXT,
	audience_id TEXT,
	category    TEXT,
	source      TEXT,
	event_id    TEXT,
	created_at  BIGINT NOT NULL,
	updated_at  BIGINT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_app_deliveries_app_time ON app_deliveries(app_id, updated_at);

CREATE INDEX IF NOT EXISTS idx_app_deliveries_status ON app_deliveries(app_id, status, updated_at);

CREATE INDEX IF NOT EXISTS idx_app_events_created_at ON app_events(created_at);

CREATE INDEX IF NOT EXISTS idx_app_deliveries_updated_at ON app_deliveries(updated_at);

CREATE TABLE IF NOT EXISTS cleanup_state (
	table_name  TEXT PRIMARY KEY,
	last_run_at BIGINT NOT NULL
);

-- §5 简报发送台账（APP-M5-02）：one row per app×window delivery
-- attempt; the (app_id, window_until) uniqueness is the send dedup —
-- a repeated trigger lands on the existing row. Ages on window_until
-- with the stats data it summarizes.
CREATE TABLE IF NOT EXISTS app_briefs (
	id           TEXT PRIMARY KEY,
	app_id       TEXT NOT NULL,
	window_until BIGINT NOT NULL,
	mode         TEXT NOT NULL,
	status       TEXT NOT NULL,
	detail       TEXT,
	sent_at      BIGINT NOT NULL,
	UNIQUE (app_id, window_until)
);

CREATE INDEX IF NOT EXISTS idx_app_briefs_until ON app_briefs(window_until);

-- §8 移动端设备表（APP-M7-01）：one row per push_token; the token
-- uniqueness IS the rebind — a token re-registering under another user
-- moves the row (the latest login owns the device's pushes).
CREATE TABLE IF NOT EXISTS user_devices (
	id           TEXT PRIMARY KEY,
	username     TEXT NOT NULL,
	platform     TEXT NOT NULL,
	push_token   TEXT NOT NULL,
	environment  TEXT NOT NULL DEFAULT 'production',
	app_version  TEXT,
	status       TEXT NOT NULL DEFAULT 'active',
	created_at   BIGINT NOT NULL,
	last_seen_at BIGINT NOT NULL,
	UNIQUE (push_token)
);

CREATE INDEX IF NOT EXISTS idx_user_devices_user ON user_devices(username);
