# Smart Finance Platform

基于 Go 微服务（`services/`、`workers/`）、Python 算法信号（`algo/sfp-algo`）与 Vue3 前端（`ruoyi-fastapi-frontend/`）的投研与交易辅助平台。

- 静态门禁：`python3 scripts/repo_guard.py`
- SQL 迁移预览：`python3 scripts/sql_migrate.py apply --dry-run`
- 服务测试：进入对应模块目录执行 `go test -race ./...`
