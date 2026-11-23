# Market-read offload (cursor-1 slim) — 2026-09-08 ~12:15 Asia/Shanghai

## Outcome
- **SUCCESS**: `sentiment-market-read` healthy on `sentiment-network` (`:8080` internal).
- Slim nginx routes hot market reads to Go; catch-all `/market/`, `/quant/`, `/ws/` stay on `sentiment-data`.
- FE `:12580` still HTTP 200; `sentiment-data` left running (not stopped).
- mysql / redis / influx **not** recreated; **no** `compose down -v`; grok2api / `:8000` untouched.

## What ran
1. Confirmed `services/market-read` matches `origin/main` (`388e578` / #66 tree id `d1005a97…`) — no checkout needed.
2. Local overlay: removed `profiles: [full-split]` for `sentiment-market-read` in `docker-compose.sentiment.slim.yml`.
3. Patched `ruoyi-fastapi-frontend/bin/nginx.dockersentiment.slim.conf` with same hot-read locations as full conf:
   - `market/kline`, `board/quotes`, `heat/{daily,trend,dates,config}`, `index/quotes`, `symbols/*/history`
   - for both `/docker-api/` and `/prod-api/` → `http://sentiment-market-read:8080/...`
4. `docker compose … build sentiment-market-read` → image `sentiment-market-read:latest`.
5. `docker compose … up -d --no-deps --no-build sentiment-market-read` (env from `.env.dockersentiment` + compose overrides `DB_HOST=ruoyi-mysql`, `REDIS_HOST=ruoyi-redis`, `INFLUX_URL=http://sentiment-influxdb:8086`, `LISTEN_ADDR=:8080`, mem_limit 256m).
6. Frontend already bind-mounts slim nginx conf → `nginx -t && nginx -s reload` only (no FE recreate).

## Smoke
| Check | Result |
|-------|--------|
| `wget` inside market-read `/health` | `service=market-read status=ok` |
| FE → market-read `/health` | OK |
| `:12580/prod-api/market/board/quotes` | HTTP 200 body `code=401` (auth) — **not** 502 |
| `:12580/docker-api/market/heat/dates` | same 401 from upstream |
| `sentiment-data` `/health` | healthy (`module=data`) |
| FE `/` | 200 |

## docker stats
| Container | Before | After |
|-----------|--------|-------|
| sentiment-data | 425.1MiB / 512MiB | 423.9MiB / 512MiB |
| sentiment-market-read | (not running) | ~2.3MiB / 256MiB |
| sentiment-frontend | 7.4MiB / 64MiB | ~11MiB / 64MiB |

## Skipped
- **Did not** lower `sentiment-data` mem_limit 512→384: live RSS ~424MiB would OOM under 384m. Revisit after more traffic shifts off Python or RSS drops.

## Compose note
```bash
cd /workspace/sfp-slim-64
export SFP_DATA_ROOT=/workspace/sfp-data
docker compose -f docker-compose.sentiment.yml \
  -f docker-compose.sentiment.slim.yml \
  -f deploy/legacy-compose/docker-compose.sentiment.slim.bindfix.yml \
  up -d --no-deps sentiment-market-read
```
