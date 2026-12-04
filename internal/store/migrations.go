// Schema migrations, split per dialect (APP-M1-02). The DDL lives in two
// embedded scripts selected by the Dialect seam from dialect.go, so the
// postgres target and the sqlite fallback run behind one migration path
// with identical semantics (design §3.2: differences limited to
// BOOLEAN↔INTEGER and JSONB↔TEXT).
package store

import (
	"database/sql"
	_ "embed"
	"fmt"
	"strings"
)

//go:embed migrations_postgres.sql
var migrationsPostgres string

//go:embed migrations_sqlite.sql
var migrationsSQLite string

// scriptFor returns the embedded DDL for a dialect.
func scriptFor(d Dialect) (string, error) {
	switch d {
	case DialectPostgres:
		return migrationsPostgres, nil
	case DialectSQLite:
		return migrationsSQLite, nil
	default:
		return "", fmt.Errorf("store: unknown dialect %q", d)
	}
}

// splitStatements cuts an embedded script into Exec-able statements at
// semicolons that terminate a line. Both schema files keep to one statement
// per block and hold no semicolons inside comments or string literals, so
// this line scan stays exact without a real SQL tokenizer.
func splitStatements(script string) []string {
	var stmts []string
	var cur strings.Builder
	flush := func() {
		s := strings.TrimSpace(cur.String())
		cur.Reset()
		if s != "" {
			stmts = append(stmts, s)
		}
	}
	for _, line := range strings.Split(script, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasSuffix(trimmed, ";") {
			cur.WriteString(strings.TrimSuffix(trimmed, ";"))
			flush()
			continue
		}
		cur.WriteString(trimmed)
		cur.WriteString("\n")
	}
	flush()
	return stmts
}

// migrateFunc 是迁移接缝：生产路径即 runMigrations（按方言选脚本）。
// IF NOT EXISTS 让同名表冲突静默通过，真实失败只能来自损坏/只读的库或
// 不可达的服务端；测试在此注入失败以覆盖 Open 的迁移错误分支。
var migrateFunc = func(d Dialect, ex executor) error { return runMigrations(d, ex) }

// executor 是迁移的依赖接缝：生产传 *sql.DB，测试传失败桩。
type executor interface {
	Exec(query string, args ...any) (sql.Result, error)
}

// runMigrations applies the dialect script; every statement is
// IF NOT EXISTS so repeated opens are idempotent.
func runMigrations(d Dialect, ex executor) error {
	script, err := scriptFor(d)
	if err != nil {
		return err
	}
	for _, stmt := range splitStatements(script) {
		if _, err := ex.Exec(stmt); err != nil {
			return fmt.Errorf("store: migrate: %w", err)
		}
	}
	return nil
}
