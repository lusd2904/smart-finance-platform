# Smart Finance Platform

- 勿执行 `docker compose down -v`；勿修改历史 `sql/*.sql` 文件内容，数据库变更仅追加新的幂等增量 SQL。
- 长桥模拟/实盘由数据库用户 token 决定，严禁回退 `user_id=1` 凭据，风控/校验一律 fail-closed。
- 禁止改动 `.env*` 或执行 `git push`。
- 验证命令：`go vet ./... && go test -race ./...`、`python3 scripts/repo_guard.py`、`python3 scripts/sql_migrate.py apply --dry-run`。
