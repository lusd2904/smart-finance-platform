# 金融平台只读舆情接口（sfp.luapi.top）

给盘中巡检等程序用的**只读**舆情数据。只能读，不能写，也不涉及交易。

## 快速使用
```bash
/home/box/shared/sfp-sentiment/fetch_sentiment.sh market            # 大盘舆情（最新一批 + 均值）
/home/box/shared/sfp-sentiment/fetch_sentiment.sh news 6 50         # 近 6 小时研判批次 + 资讯 + 个股突增事件
/home/box/shared/sfp-sentiment/fetch_sentiment.sh symbols AAPL,MRVL # 个股舆情分
```
成功时输出一行 compact JSON，退出码 0；失败时输出 `{"code":<HTTP码>,"msg":"request failed",...}`，退出码 1；参数错误退出码 2。
遇到 502/503/530/超时（可能正在主备切换）会自动重试 3 次（间隔 5s/10s/15s）。

## 凭证
- 令牌在 `/home/box/shared/sfp-sentiment/.env`（权限 600），变量 `SFP_SENTIMENT_TOKEN`、`SFP_SENTIMENT_BASE`。**不要打印、不要贴到聊天、不要提交 git。**
- 服务器只保存令牌的 SHA-256 哈希（`OPEN_SENTIMENT_TOKEN_SHA256`，写在 sfp-intel 镜像环境变量里），随主备切换的 release 同步到新主机。
- 也可以自己调接口：请求头 `X-Sentiment-Token: <令牌>`。

## 接口（全部 GET，基址 `https://sfp.luapi.top/prod-api/open/sentiment`）
公网地址固定，主机切换（v/v2/v3/v4/v5）对调用方透明。

| 路径 | 参数 | 内容 |
|---|---|---|
| `/market` | 无 | `latest` 最新一批实时 AI 舆情研判（不含补分析批次）；`usAvg` 近 1h/6h/24h 美股分均值和批次数；`recent` 最近 12 批的美股分 |
| `/news` | `hours` 1–48（默认 6），`limit` 1–200（默认 50），`market` US/HK/CN（只过滤 events） | `batches` 时间窗内的研判批次（含摘要、美股理由、风险事件）；`news` 资讯标题、来源、链接、发布时间（最新在前）；`events` 近 2 天个股资讯量突增（≥7 日均值 3 倍） |
| `/symbols` | `symbols=AAPL,MRVL`（≤100 个，可带或不带 `.US`）；或 `market=US&limit=30` 取当天资讯最多的前 N 只（limit 1–100，默认 30） | `asOf` 数据日期，`items` 个股舆情分，`missing` 当天没有数据的代码 |

### 字段说明
- 研判批次：`time`（北京时间），`usScore`/`hkScore`/`aScore` 取值 **-10~10**（正=利多），`usDirection` 利多/利空/中性，`newsCount` 本批资讯数，`summary`，`usReason`，`riskEvents`（风险事件文本），`backfill`（是否补分析批次）。
- 个股：`score` **-100~100**（近 72 小时资讯情感、按时间衰减），`newsCount` 提及次数，`lastTitle` 最新相关资讯，`updatedAt` 计算时间。
- 资讯本身没有单条情感分；情感在批次层面（`batches`），个股层面看 `/symbols`。

### 示例（已截断）
```json
{"cacheTtlSec":60,"code":200,"generatedAt":"2026-11-03T16:41:43+08:00","data":{
 "latest":{"id":4592,"time":"2026-11-03T16:40:36+08:00","newsCount":50,"backfill":false,"usDirection":"利空","usScore":-2,
   "usReason":"苹果目标价下调、Coinbase评级遭减持压制科技与加密板块……","hkScore":4,"aScore":2,"summary":"……","riskEvents":"……"},
 "usAvg":{"1h":-0.5,"1hBatches":6,"6h":0.4,"6hBatches":33,"24h":0.8,"24hBatches":130},
 "recent":[{"time":"2026-11-03T16:40:36+08:00","usScore":-2,"usDirection":"利空","newsCount":50}]}}
```
```json
{"code":200,"data":{"asOf":"2026-11-03","scoreRange":"-100~100","missing":["AAPL"],
 "items":[{"symbol":"NVDA","market":"US","name":"英伟达","score":4.6,"newsCount":24,"lastTitle":"……","asOf":"2026-11-03","updatedAt":"2026-11-03T16:19:54+08:00"}]}}
```

## 更新频率与新鲜度
- 研判批次：实时轮每 10 分钟一次（只分析近 30 分钟新入库资讯），通常每 10 分钟 1–3 批。
- 资讯：持续采集，部分来源会晚到几十分钟到几小时。
- 个股舆情分：每 30 分钟重算一次（`updatedAt`）。
- 服务端缓存 60 秒（响应头 `X-Cache: HIT/MISS`），所以每 5 分钟拉一次足够，不需要更频繁。

## 限流与错误码
- 全局按令牌限流 **60 次/分钟**，超出返回 429（带 `Retry-After`）。
- 401 令牌缺失或错误；404 路径错误；405 非 GET；502 数据库查询失败；503 服务端未配置令牌。
- 查询全部走索引并限制行数，对数据库负担很小。

## 回滚（运维用）
在当前主机上：
```bash
docker tag sfp-intel:before-opensentiment-20261103 sfp-intel:latest
cd /data/sfp/slim && docker compose -p sfp-instabox -f docker-compose.sentiment.yml -f docker-compose.sentiment.slim.yml \
  -f docker-compose.sentiment.slim.bindfix.yml -f docker-compose.sentiment.instabox.yml \
  -f /data/sfp/failover/web-local.yml -f /data/sfp/failover/web-ports.yml up -d --no-build --no-deps sfp-intel
# release 也回退，避免切换后又带过去：
rm -rf /data/sfp/release && cp -a /data/sfp/backups/opensentiment-20261103/release-before /data/sfp/release
```
源码备份：`/data/sfp/backups/opensentiment-20261103/sfp-intel-src-before.tgz`。
更换令牌：生成新令牌写入 `.env`，把它的 SHA-256 写进 sfp-intel 镜像的 `OPEN_SENTIMENT_TOKEN_SHA256` 后重建、更新 release。
