# 归档历史/特定主机 Compose 叠加配置

本目录存放从仓库根目录归档的历史叠加文件（A6a 整理），日常标准部署请优先使用仓库根目录的：
- `docker-compose.sentiment.yml`（全量栈）
- `docker-compose.sentiment.slim.yml`（精简生产栈，配合 base 使用：`docker compose -f docker-compose.sentiment.yml -f docker-compose.sentiment.slim.yml`）
- `docker-compose.monitor.yml`（可选 Prometheus 监控栈）

## 归档清单
- `docker-compose.sentiment.instabox-jobs.yml`：Instabox 环境历史 jobs 配置
- `docker-compose.sentiment.lustone-realtime.yml`：Lustone 实时流历史叠加
- `docker-compose.sentiment.slim.bindfix.yml`：旧主机 VFS 挂载修正叠加
- `docker-compose.sentiment.staging-mem.yml`：历史 staging 内存上限调整叠加
- `docker-compose.sentiment.tunnel-12580.yml`：历史 12580 端口隧道叠加

若仍需从仓库根目录临时叠加，请显式传入 `-f deploy/legacy-compose/<file>.yml`。
