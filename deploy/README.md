# deploy

- `docker compose -f deploy/postgres-compose.yml up -d` starts a local PostgreSQL 15 (host port 5433, volume `./.pgdata`) for the store's postgres-dialect test leg: `HERALD_TEST_PG_DSN=postgres://postgres:postgres@127.0.0.1:5433/postgres?sslmode=disable go test ./internal/store/ -run TestPostgres -v` (DSN unreachable = test skips).
