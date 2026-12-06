package store

import (
	"database/sql"
	"fmt"
	"time"
)

// §8 移动端设备面（APP-M7-01，契约 docs/design/mobile-push-contract.md
// 拍板 4）：设备行按 push_token 全局唯一，注册即 upsert——同 token 同
// 用户是刷新，异用户是转绑（token 是设备属性，最新登录者持有该设备的
// 推送），invalid 行再注册复活。下发反馈的无效 token 标 status 跳过，
// 不物理删（保诊断）。

// Device platforms and push environments. Unknown values refuse — the
// vocabulary is fixed by the contract, like config.Validate's enums.
const (
	PlatformAndroid = "android"
	PlatformIOS     = "ios"
	PlatformHarmony = "harmony"

	EnvDevelopment = "development"
	EnvProduction  = "production"

	DeviceStatusActive  = "active"
	DeviceStatusInvalid = "invalid"
)

// ValidPlatform reports whether the platform name is in the contract's
// vocabulary.
func ValidPlatform(p string) bool {
	return p == PlatformAndroid || p == PlatformIOS || p == PlatformHarmony
}

// ValidEnvironment reports whether the environment name is in the
// contract's vocabulary.
func ValidEnvironment(e string) bool {
	return e == EnvDevelopment || e == EnvProduction
}

// UserDevice is one registered client device. Username is the JWT user
// the push belongs to — the audience-system axis (user:<name> refs,
// brief owner binding), the only identity that spans both auth worlds
// (config admins have generated ids, store users have users-table ids).
// PushToken is unique across the table and moving it to another user is
// the rebind.
type UserDevice struct {
	ID          string `json:"id"`
	Username    string `json:"username"`
	Platform    string `json:"platform"`
	PushToken   string `json:"push_token"`
	Environment string `json:"environment"`
	AppVersion  string `json:"app_version,omitempty"`
	Status      string `json:"status"`
	CreatedAt   int64  `json:"created_at"`
	LastSeenAt  int64  `json:"last_seen_at"`
}

// UpsertDevice registers or refreshes one device by its push token.
// A token already on file is updated in place — same user refreshes
// version and last-seen, another user takes the row over (转绑), and an
// invalid row revives (the platform re-issued it). A fresh token inserts
// with a minted id; a concurrent insert of the same token races on the
// uniqueness and retries the update once.
func (db *DB) UpsertDevice(username, platform, token, environment, appVersion string) (*UserDevice, error) {
	now := time.Now().Unix()
	for attempt := 0; attempt < 2; attempt++ {
		res, err := db.exec(`UPDATE user_devices
			SET username = ?, platform = ?, environment = ?, app_version = ?,
			    status = ?, last_seen_at = ?
			WHERE push_token = ?`,
			username, platform, environment, appVersion, DeviceStatusActive, now, token)
		if err != nil {
			return nil, fmt.Errorf("store: upsert device: %w", err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return nil, fmt.Errorf("store: upsert device: rows affected: %w", err)
		} else if n > 0 {
			return db.deviceByToken(token)
		}

		id, err := randomToken(16)
		if err != nil {
			return nil, err
		}
		if _, err := db.exec(`INSERT INTO user_devices
			(id, username, platform, push_token, environment, app_version, status, created_at, last_seen_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			"dev_"+id, username, platform, token, environment, appVersion,
			DeviceStatusActive, now, now); err != nil {
			if isUniqueViolation(err) {
				continue // concurrent first register: retry as an update
			}
			return nil, fmt.Errorf("store: upsert device: %w", err)
		}
		return db.deviceByToken(token)
	}
	return nil, fmt.Errorf("store: upsert device: token %q raced on uniqueness", token)
}

// deviceByToken loads the row the upsert just wrote.
func (db *DB) deviceByToken(token string) (*UserDevice, error) {
	d, err := scanDevice(db.queryRow(`SELECT id, username, platform, push_token,
		environment, app_version, status, created_at, last_seen_at
		FROM user_devices WHERE push_token = ?`, token))
	if err != nil {
		return nil, fmt.Errorf("store: upsert device: reload: %w", err)
	}
	return d, nil
}

// ListDevicesByUser returns the user's devices, newest first, invalid
// rows included — the owner diagnoses a dead device from the status.
func (db *DB) ListDevicesByUser(username string) ([]UserDevice, error) {
	rows, err := db.query(`SELECT id, username, platform, push_token,
		environment, app_version, status, created_at, last_seen_at
		FROM user_devices WHERE username = ? ORDER BY created_at DESC, id`, username)
	if err != nil {
		return nil, fmt.Errorf("store: list devices: %w", err)
	}
	defer func() { _ = rows.Close() }()
	out := []UserDevice{}
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, fmt.Errorf("store: list devices: %w", err)
		}
		out = append(out, *d)
	}
	return out, rows.Err()
}

// DeleteDevice unbinds one device on logout. ErrNotFound when the id is
// unknown or belongs to another user — the owner gate is the username
// predicate, mirroring the console faces.
func (db *DB) DeleteDevice(username, id string) error {
	res, err := db.exec(`DELETE FROM user_devices WHERE id = ? AND username = ?`, id, username)
	if err != nil {
		return fmt.Errorf("store: delete device: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("store: delete device: rows affected: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// MarkDeviceInvalid records the push platform's verdict that a token no
// longer works (M7-03's send loop feeds provider errors here). Unknown
// tokens are a no-op: the row may already be gone, and the next register
// recreates it fresh.
func (db *DB) MarkDeviceInvalid(token string) error {
	if _, err := db.exec(`UPDATE user_devices SET status = ? WHERE push_token = ?`,
		DeviceStatusInvalid, token); err != nil {
		return fmt.Errorf("store: mark device invalid: %w", err)
	}
	return nil
}

// scanDevice reads one device row from a rows-like cursor.
func scanDevice(row interface{ Scan(...any) error }) (*UserDevice, error) {
	var (
		d                          UserDevice
		appVersion, status         sql.NullString
		createdAt, lastSeenAt      int64
	)
	if err := row.Scan(&d.ID, &d.Username, &d.Platform, &d.PushToken,
		&d.Environment, &appVersion, &status, &createdAt, &lastSeenAt); err != nil {
		if err == sql.ErrNoRows {
			return nil, ErrNotFound
		}
		return nil, err
	}
	d.AppVersion, d.Status = appVersion.String, status.String
	d.CreatedAt, d.LastSeenAt = createdAt, lastSeenAt
	return &d, nil
}
