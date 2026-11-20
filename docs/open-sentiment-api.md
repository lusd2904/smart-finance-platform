# 金融平台只读舆情接口（sfp.luapi.top）

给外部程序用的**只读**舆情数据。只能读，不能写，也不涉及交易。

> 完整字段说明与调用示例（含令牌）由运维单独交付，不进 git。仓库内本文不含密钥。

## 鉴权
请求头任选其一：
- `Authorization: Bearer <token>`
- `X-API-Token: <token>`
- `X-Sentiment-Token: <token>`（兼容旧客户端）

服务端只保存令牌的 SHA-256（环境变量 `OPEN_SENTIMENT_TOKEN_SHA256`）。未配置则接口返回 503。

## 接口（全部 GET，基址 `https://sfp.luapi.top/prod-api/open/sentiment`）

| 路径 | 说明 |
|---|---|
| `/market` | 最新一批实时 AI 舆情研判 + 近 1h/6h/24h 美股分均值 |
| `/news` | 原始舆情监控数据（含来源）+ 可附带 AI 分析结果；支持分页与类型过滤 |
| `/analysis` | AI 分析批次列表（分页） |
| `/symbols` | 个股舆情分 |

### `/news` 参数
| 参数 | 说明 |
|---|---|
| `hours` / `limit` / `market` | 兼容旧模式：返回 batches + news + events |
| `page` / `page_size` | 分页模式（page_size 最大 200） |
| `start` / `end` | 按 `pub_time` 过滤（北京时间或 RFC3339） |
| `updated_since` | 按 `create_time` 增量拉取 |
| `source` | 来源渠道代码，如 `sina`、`wallstreetcn` |
| `skip_analysis` | `0`=单条资讯，`1`=早报 |
| `type` | `single`/`brief`（等同 skip_analysis 0/1） |

### 资讯字段要点
- `source` / `url`：来源渠道与原文链接
- `skipAnalysis` / `newsType`：`1`/`早报` 不需 AI；`0`/`单条` 需 AI
- `analysis`：早报恒为 `null`；单条未分析为 `null` 且 `analysisStatus=pending`；已分析为所属批次结果且 `ready`
- 时间字段均为北京时间 `+08:00`

### 缓存与限流错误码
- 服务端默认缓存 60 秒（响应头 `X-Cache: HIT/MISS`），命中缓存不消耗限流配额。
- 全局按令牌限流 **60 次/分钟**（可通过 `OPEN_SENTIMENT_RATE_PER_MIN` 配置），超出返回 429（带 `Retry-After`）。
- 401 令牌缺失/错误；404 路径错误；405 非 GET；429 限流；502 查询失败；503 未配置令牌。

站点仪表盘「新闻总数 / 今日 / 未分析 / 最新资讯」以及简报、市场复盘拉取 `sentiment_news` 时均已过滤 `skip_analysis = 0`（早报不计入）。
