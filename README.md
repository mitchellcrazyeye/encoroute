# Encoroute by Signal Media

A self-hosted media server and visual signal router. Design: [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md).

**Status:** Step 2 of 5. The control plane is in place: auth, users, API keys, storage targets, events,
audit log, WebSocket and the Docker stack. Media routing arrives in Step 3.

## Run with Docker

```sh
cd deploy
cp .env.example .env        # set ENCOROUTE_DOMAIN, and ideally ENCOROUTE_MASTER_KEY + admin credentials
docker compose up -d --build
# with a local S3 server (SeaweedFS) for testing (uncomment the dev S3 lines in .env first):
docker compose --profile dev up -d --build
```

Then open `https://<ENCOROUTE_DOMAIN>/api/docs`.

If you didn't set `ENCOROUTE_ADMIN_EMAIL` / `ENCOROUTE_ADMIN_PASSWORD`, read the one-time setup token
from the logs and create the first owner:

```sh
docker compose logs encoroute | grep setup_token
curl -X POST https://localhost/api/v1/setup -H 'Content-Type: application/json' \
  -d '{"setup_token":"…","email":"you@example.com","password":"a long password"}'
```

## Run without Docker

```sh
go run ./cmd/encoroute genkey     # optional: a master key for ENCOROUTE_MASTER_KEY
make run                          # http://localhost:8080, data in ./data
```

On Windows PowerShell:

```powershell
$env:ENCOROUTE_DATA_DIR="./data"; $env:ENCOROUTE_COOKIE_SECURE="false"; $env:ENCOROUTE_LOG_FORMAT="text"; go run ./cmd/encoroute
```

## API keys

```sh
# as a logged-in owner/admin (access token from /api/v1/auth/login)
curl -X POST https://localhost/api/v1/api-keys -H "Authorization: Bearer $TOKEN" \
  -H 'Content-Type: application/json' \
  -d '{"name":"CI","scopes":["inputs:read","stats:read"],"expires_in_days":90}'
# → { "key": "enc_live_…", ... }   shown once; only a hash is stored

curl https://localhost/api/v1/auth/me -H "Authorization: Bearer enc_live_…"
```

`GET /api/v1/scopes` lists every scope and what each role (owner, admin, operator, viewer) gets.

## Configuration

| Variable | Default | Meaning |
|---|---|---|
| `ENCOROUTE_DOMAIN` | `localhost` | Public hostname. Caddy gets its certificate; Encoroute reuses it for RTMPS/RTSPS |
| `ENCOROUTE_MASTER_KEY` | generated in `/data/master.key` | 32-byte base64 key. Encrypts stored credentials and signs sessions. **Back it up** |
| `ENCOROUTE_ADMIN_EMAIL` / `_PASSWORD` | — | Creates the first owner on first start |
| `ENCOROUTE_DATA_DIR` | `/data` | Database, DVR, recordings, clips |
| `ENCOROUTE_HTTP_ADDR` | `:8080` | Internal HTTP listener (behind Caddy) |
| `ENCOROUTE_COOKIE_SECURE` | `true` | Set `false` only for plain-HTTP local runs |
| `ENCOROUTE_ACCESS_TTL` / `_REFRESH_TTL` | `15m` / `720h` | Session token lifetimes |
| `ENCOROUTE_TRUSTED_PROXIES` | private ranges | Peers whose `X-Forwarded-For` is believed |
| `ENCOROUTE_S3_*` | — | Seeds a default S3 storage target on first start |
| `ENCOROUTE_LOG_LEVEL` / `_FORMAT` | `info` / `json` | Logging |

## Development

```sh
go test ./...
go vet ./...
```
