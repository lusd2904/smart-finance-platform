# Go workers deploy notes (cursor-1 slim) — 2026-09-08 Asia/Shanghai

## Outcome
- **SUCCESS**: `sfp-market-worker` / `sfp-quant-worker` / `sfp-notify-worker` healthy on slim.
- `sentiment-jobs` is **scheduler-only** (`APP_ROLE=scheduler`, `APP_JOB_GROUP=none`) — no Python double-consume of market/quant/llm.
- FE `:12580` login OK (form login); home HTTP 200.
- mysql / redis / influx **not** recreated; **no** `compose down -v`; grok2api / `:8000` untouched.
- `sentiment-market-read` **enabled** on slim (see `MARKET-READ-OFFLOAD.md`); hot reads → Go; `/quant/`+WS still on `sentiment-data`.

## What ran
1. Backed up `.env` + `.env.dockersentiment` → `/workspace/sfp-deploy-bak/`.
2. Checked out GitHub **main** (`4f73243`, includes #66/#67/#68) into `/workspace/sfp-slim-64`.
3. Applied slim overlay from branch **`cursor/slim-go-workers-deploy-f9d1`** (`1f9e8d6` / PR #70 intent): Go workers enabled on slim; `sentiment-market-read` profiled `full-split`.
4. Kept local **`deploy/legacy-compose/docker-compose.sentiment.slim.bindfix.yml`** (vfs; archived in `deploy/legacy-compose/` under A6a); compose files used:
   - `docker-compose.sentiment.yml`
   - `docker-compose.sentiment.slim.yml`
   - `deploy/legacy-compose/docker-compose.sentiment.slim.bindfix.yml`
5. Generated **`INTERNAL_JOB_TOKEN`** into `.env` + `.env.dockersentiment` (required for compose `${INTERNAL_JOB_TOKEN}` / Python delegate). Matches CI gap noted on PR #70.
6. Rebuilt/recreated: APIs + jobs, then Go workers; rebuilt frontend for #68.
7. **tzdata hotfix** (host-local): add `tzdata` to `workers/quant-worker/Dockerfile` and `workers/notify-worker/Dockerfile` (market-worker already had it). Without it, `Asia/Shanghai` panics on `indicator_refresh` / `feishu_push`.
8. Local scheduler hotfix: `replace_existing=True` in `execute_scheduler_job_once` (`job_crud.py`) so run-once for job ids 103/107/117 does not conflict with existing cron jobs. Recreated `sentiment-jobs` only.

## Verify
| Check | Result |
|-------|--------|
| `:19097` market-worker | `{"status":"up","role":"market-worker"}` |
| `:19096` quant-worker | `{"status":"up","role":"quant-worker"}` |
| `:19095` notify-worker | `{"status":"up","role":"notify-worker"}` |
| `:19098` jobs | `role=scheduler`, `jobGroup=none` |
| POST `/prod-api/analysis/scheduler/jobs/{103,107,117}/run` | 200; scheduler logs show 立即执行 (no conflict after hotfix) |
| Direct Redis LPUSH market/quant/llm | workers consume (queues drain) |
| FE login `:12580` | 200 登录成功 |

## Mem snapshot (approx, UTC+8 morning)
- Host: ~15 GiB RAM, ~4 GiB swap in use ~1.9 GiB; available ~5 GiB
- Influx: ~3.6 GiB / 12g (COLD_OPEN headroom kept)
- Go workers RSS: market ~9 MiB / 320m, quant ~7 MiB / 224m, notify ~6 MiB / 224m
- Jobs scheduler: ~165 MiB / 384m
- No OOM observed during roll

## Blockers / follow-ups
1. **PR #70 CI** still fixing missing `INTERNAL_JOB_TOKEN` in Docker CI — host has token set; merge when CI green.
2. **Upstream tzdata** in quant/notify Dockerfiles should land in repo (host already patched images).
3. **`finance_briefings` (103)** Go path hits MySQL `Unknown column 'create_time'` → dead-letter after retries. Schema/code mismatch — not a deploy blocker for worker health; needs code or SQL follow-up.
4. Scheduler **run-once conflict** fixed only on this host image; upstream should add `replace_existing=True` (or unique once-id).
5. Do **not** apply `influx-steady` (3g) while RSS still elevated / stack rolling.
6. ~~Optional later: wire slim nginx to `sentiment-market-read`~~ → **done** 2026-09-08; see `MARKET-READ-OFFLOAD.md`.

## Compose project
- Name/dir: `sfp-slim-64` / `/workspace/sfp-slim-64`
- Data: `/workspace/sfp-data/{mysql,redis,influx,influx-config}`

## PR #74 deploy (market heat native + symbol_content) — 2026-09-08 ~10:55 CST

### Outcome
- **SUCCESS**: `sfp-market-worker:latest` rebuilt from `origin/main` (`012ca81` / #74) and healthy on `127.0.0.1:19097`.
- Heat is **native Go** (`nativeJobs["market_heat_collect"]=true`; `delegateJobs` empty for heat/symbol_content). Binary strings contain `market_heat_collect`.
- sys_job **113/114/115** enabled (`status=0`); **104** also enabled (LONGPORT keys present on host `.env.dockersentiment`, passed into worker env-file — values not logged).
- Smoke `market_heat_collect` `{market:US}` → ticket `status=done`, `candidateCount=161`, `top50Count=50`, `heatScore=53.5`, `tradeDate=2026-09-07`; row in `market_heat_daily` + 50 top50 rows.
- mysql / redis / influx **not** recreated (same container start times); grok2api / `:8000` untouched; other workers left running.

### What ran
1. `git fetch origin main` (remote fetch refspec was slim-only; fetched `refs/remotes/origin/main`).
2. `git checkout origin/main -- workers/market-worker` + `docker-compose.sentiment.yml` (LONGPORT_* env for market-worker). Left dirty local hotfixes outside market-worker alone (`slim.yml`, `job_crud.py`, quant/notify Dockerfiles, etc.).
3. `docker build --no-cache -t sfp-market-worker:latest` from `workers/market-worker`.
4. `docker rm -f sfp-market-worker` then `docker run` on `sentiment-network`, port `127.0.0.1:19097:9098`, `--env-file /tmp/sfp-market-worker.env` (prior env + LONGPORT_*), mem 320m / 0.5 cpu, restart unless-stopped. **No** `compose up` / no deps recreate.
5. Applied additive SQL `ruoyi-fastapi-backend/sql/market-top50-last.sql` (`ADD COLUMN last DOUBLE NULL`) — live DB lacked `last`; first smoke dead-lettered with `Unknown column 'last'`. Cleared that heat DLQ entry and re-smoked successfully.
6. Enabled jobs 104,113–115 via `UPDATE sys_job SET status='0'`.

### Notes / follow-ups
- First smoke failure was **schema**, not Python delegate — collection itself completed before insert.
- Ensure `market-top50-last.sql` is applied on any other live DBs before scheduling 113–115.
- Local tree still dirty near #68 hotfixes; market-worker tree matches #74 (staged checkout). Do not `git reset --hard`.
