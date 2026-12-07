# Deployment

## Run Modes

Herald uses a single binary, `heraldd`, with subcommands distinguishing the run mode:

```bash
heraldd serve    # Scheduler mode (API + Queue + local workers)
heraldd worker   # Remote worker mode (consumes from the shared Queue)
```

## Single-Node Deployment

Single-node mode uses the `memory` queue; all workers run inside the same process.
Declare `queue.type: memory` explicitly — it is the development option (design §2.5);
an omitted `queue.type` defaults to `redis` for the multi-replica form.

```bash
# Build
make build

# Start
./bin/heraldd serve --config config.yaml
```

Example configuration:

```yaml
server:
  addr: ":8080"
  timeout: 30s

queue:
  type: memory
  workers: 0    # Automatic: CPU cores * 2 + 1

providers:
  telegram:
    type: telegram
    enabled: true
    config:
      token: "$TELEGRAM_BOT_TOKEN"
      chat_id: "$TELEGRAM_CHAT_ID"
```

## Distributed Deployment

Distributed mode uses the `redis` queue; the scheduler and workers can be deployed independently.
An omitted `queue.type` resolves to `redis` (design §2.5), and `queue.redis.addr` is then
mandatory — heraldd refuses to start without it rather than silently falling back to a
single-process queue.

### Scheduler Node

```bash
./bin/heraldd serve --config scheduler.yaml
```

Example configuration (scheduler.yaml):

```yaml
server:
  addr: ":8080"
  timeout: 30s

queue:
  type: redis
  workers: 4
  redis:
    addr: "redis:6379"
    stream: "herald:tasks"
    group: "herald-workers"

websocket:
  addr: ":8081"

providers:
  telegram:
    type: telegram
    enabled: true
    config:
      token: "$TELEGRAM_BOT_TOKEN"
      chat_id: "$TELEGRAM_CHAT_ID"
```

### Worker Node

```bash
./bin/heraldd worker --config worker.yaml
```

Example configuration (worker.yaml):

```yaml
queue:
  type: redis
  workers: 0
  redis:
    addr: "redis:6379"
    stream: "herald:tasks"
    group: "herald-workers"

worker:
  id: "wechat-worker-01"
  server_url: "ws://scheduler:8081/worker"   # When omitted, auto-assembled from websocket.addr

providers:
  wechatmp:
    type: wechatmp
    enabled: true
    config:
      app_id: "$WECHAT_APP_ID"
      app_secret: "$WECHAT_APP_SECRET"
```

## Docker Deployment

### Using Docker Compose

1. Copy the environment variable template:

```bash
cp .env.example .env
```

2. Edit the `.env` file and fill in your configuration.

3. Start the services:

```bash
docker-compose up -d
```

### Building the Docker Image Manually

```bash
docker build -t herald:latest .
```

Scheduler:

```bash
docker run -d \
  -p 8080:8080 -p 8081:8081 \
  -v $(pwd)/config.yaml:/app/config.yaml:ro \
  -e TELEGRAM_BOT_TOKEN=your_token \
  --name herald \
  herald:latest serve --config config.yaml
```

Remote worker:

```bash
docker run -d \
  -v $(pwd)/worker.yaml:/app/worker.yaml:ro \
  --name herald-worker \
  herald:latest worker --config worker.yaml
```

## Binary Deployment

### Build

```bash
make build
```

### Run the Scheduler

```bash
./bin/heraldd serve --config config.yaml
```

### Run a Remote Worker

```bash
./bin/heraldd worker --config worker.yaml
```

## System Services (systemd)

### Scheduler Service

Create `/etc/systemd/system/herald.service`:

```ini
[Unit]
Description=Herald Notification Scheduler
After=network.target

[Service]
Type=simple
User=herald
WorkingDirectory=/opt/herald
ExecStart=/opt/herald/bin/heraldd serve --config /etc/herald/config.yaml
Restart=always
RestartSec=5

EnvironmentFile=/etc/herald/herald.conf

[Install]
WantedBy=multi-user.target
```

### Worker Service

Create `/etc/systemd/system/herald-worker.service`:

```ini
[Unit]
Description=Herald Remote Worker
After=network.target

[Service]
Type=simple
User=herald
WorkingDirectory=/opt/herald
ExecStart=/opt/herald/bin/heraldd worker --config /etc/herald/worker.yaml
Restart=always
RestartSec=5

EnvironmentFile=/etc/herald/worker.conf

[Install]
WantedBy=multi-user.target
```

Start the services:

```bash
sudo systemctl daemon-reload
sudo systemctl enable herald herald-worker
sudo systemctl start herald herald-worker
```

## Behind an API Gateway (APISIX)

`heraldd serve` can sit behind an API gateway on its own domain: clients
reach `https://notify.example.com`, the gateway terminates TLS and routes
into the internal bind address. Herald neither binds nor advertises the
public domain — it only needs to know it for the URLs it prints.

### Configuration

```yaml
server:
  addr: ":8080"                       # the gateway's upstream; bind to a private interface
  public_base_url: "https://notify.example.com"   # the domain clients use
```

`server.public_base_url` must be a bare origin (no path, query, or
fragment) — herald appends fixed paths to it. When set, `GET /api/v1/feeds`
returns absolute feed addresses the dashboard can copy, and the RSS channel
`<link>` defaults to it when `feeds.link` is unset. Empty (the default)
keeps every public URL relative, exactly as before the field existed.

### APISIX route configuration

A ready-to-render standalone sample lives at
`docs/deploy/apisix/apisix.yaml.template`. Render it from your config and
generate the route table:

```bash
go run ./tools/apisixgen -config config.yaml -out apisix.yaml -routes routes.md
```

The command never starts APISIX. It renders the template (the upstream
node from `server.addr`, the `hosts` block from `server.public_base_url`)
and proves coverage: every HTTP face registered in `api/server.go` must be
served by a gateway route, so a route that lags the API surface fails here
instead of 404ing in production. The generated table lists each registered
path, the auth surface guarding it, and the gateway route carrying it.

The sample routes `/api/v1/*` and `/feeds/*` to herald. The websocket
management channel (`websocket.addr`, default `:8081`) is deliberately not
routed: it is the worker control plane and stays on its own bind with
`websocket.auth_token` (config validation refuses a non-loopback bind
without one).

### Rate limits behind the gateway

- Herald's per-app Redis quotas answer `429` with `Retry-After` on an
  over-quota app and `503` when the quota backend is unreachable. APISIX
  forwards upstream status lines and headers untouched, so the SDK
  contract survives the gateway. Do not attach `limit-count` /
  `limit-req` to the API route unless you accept the gateway's own 429
  body replacing herald's on those responses.
- Herald's per-IP login/register limits key on the direct connection
  peer, so behind a gateway every external client shares the gateway's
  IP bucket. That is a documented limitation, not a passthrough gap:
  herald does not trust `X-Forwarded-For` today, because honoring it
  without a trusted-proxy contract would let clients spoof their way
  past the limiter.

## Health Check

```bash
curl http://localhost:8080/api/v1/status
```

Example response:

```json
{
  "code": 0,
  "message": "ok",
  "data": {
    "status": "running",
    "providers": [
      {
        "name": "telegram",
        "type": "telegram",
        "status": "available"
      }
    ]
  }
}
```
