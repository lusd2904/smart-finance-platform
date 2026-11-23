# smart-finance-platform 修复记录（2026-11-22）

> 依据：`smart_finance_问题清单.md`（103 条）与《smart_finance_深度审查报告》。
> **文档结构说明**：第 1–5 节保留第一轮静态修复归档与初版统计（当时记录了首批 58 项已修复 / 23 项部分修复 / 22 项仅提供方案）；**第七、八节（及 103 项中后续完成的 `T6`、`T7`、`T9`、`T10`、`R6`、`S12`、`P2`、`P3`、`P5`、`T2e`、`S9b`、`A1/A2`、`A5`、`A6b`、`Q1/Q3/Q4/Q5b-d`、`E3b`、`E3c`）** 为后续大重构与全栈实机验证的最终实况——包括 `go.mod/go.sum` 依赖升级、全部 13 个 Go 模块 `-race` + `golangci-lint`、前端 `--max-warnings 0`、Python 单测、本地 MySQL 7 份幂等 DDL 迁移、Docker 全栈部署（含 [leader.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/sfpshared/leader/leader.go) 修复）及 GitHub Actions CI 30/30 全绿。

## 一、第一轮静态审计统计（后续第七、八节已继续补齐大重构与实机迁移）

| 状态 | 条数 |
|---|---|
| 已修复 | 58 |
| 部分修复 | 23 |
| 仅提供方案 | 22 |
| 未改 | 0 |
| 合计 | 103 |

高危 10 条：S1（已修复）、S2（已修复）、S3（已修复）、S4（已修复）、T1（已修复）、T2a（已修复）、T2b（已修复）、T3（已修复）、T4（已修复）、T5（已修复）

## 二、逐条状态（103 条）

| 编号 | 级别 | 问题 | 状态 | 修改文件 | 说明 |
|---|---|---|---|---|---|
| S1 | 高 | sfp-backend 用户管理缺少超级管理员保护与数据范围校验，可越权重置密码 / 自授管理员角色 | 已修复 | sfp-backend: handlers/user_guard.go(新增), handlers/system_user.go, handlers/system_role.go, store/user_crud.go | 新增统一守卫 guardTargetUsers/guardRoleGrant：非超管不可操作 userId=1；非管理员不可授予 role_id=1、不可操作管理员用户；按 sys_role.data_scope(1~5) 校验目标用户数据范围（store.UserInDataScope）。UserAdd/UserEdit/UserDelete/UserResetPwd/UserChangeStatus/UserAuthRolePut 及角色分配接口（cancel/cancelAll/selectAll）全部接入。 |
| S2 | 高 | /trade/auto/decisions 不按 user_id 过滤，可读取所有用户的自动交易委托明细 | 已修复 | trade-api: platform/repo.go, platform/service.go, handlers/platform.go | ListAutoDecisions 增加 userID 参数并固定 WHERE user_id=?，limit 限制 1~200。已核对 repo 其他列表：AiBatch/RiskRules/StrategyProfiles 属平台级全局数据（表无 user_id），保持现状。 |
| S3 | 高 | AI 会话 IDOR：可删除他人会话，也能通过复用 sessionId 读取 / 注入他人对话历史 | 已修复 | sfp-intel: store/chat.go, handlers/chat.go, llm/runs.go, llm/runs_owner_test.go(新增) | DeleteChatSession 带 user_id；EnsureChatSession 的 ON DUPLICATE 仅在同一 owner 时更新，并回查 owner，不一致返回 ErrChatSessionForbidden（阻断读取/注入他人历史）；RunRegistry 记录 owner，ChatCancel 改为 CancelOwner 校验归属。 |
| S4 | 高 | 飞书 Webhook 地址由用户任意填写，服务端无校验、无超时地请求，存在 SSRF | 已修复 | trade-api: platform/feishu_guard.go(新增), platform/service.go；notify-worker: store/feishu_guard.go(新增), store/feishu.go | Webhook 仅允许 https://open.feishu.cn/ 与 https://open.larksuite.com/ 的 /open-apis/bot/v2/hook/<token>（拒绝端口、userinfo、其他 host）；保存与发送前均校验；专用 HTTP 客户端：总超时 10s、禁止重定向、不走环境代理、拨号阶段拒绝回环/私网/链路本地/CGNAT/元数据地址；响应体限 64KB 且不回显。 |
| T1 | 高 | 用户级"紧急停机"对自动交易无效：quant-worker 只检查全局停机键 | 已修复 | trade-exec: halt_user.go(新增)；quant-worker: jobs/util.go, jobs/autoscan.go, jobs/dailylist.go, jobs/monitor.go, cmd/quant-worker/main.go, jobs/halt_user_test.go(新增) | readHaltFailClosed 支持 userIDs，同时检查 sfp:trade:halt 与 sfp:trade:halt:user:<id>（键名与 trade-api/data-api 一致，由 tradeexec.UserHaltRedisKey 统一生成），Fail-Closed；auto_trade_scan / daily_list_open（按用户缓存）/ position_monitor 三条路径均按用户检查；broker.HaltCheck 通过 tradeexec.WithHaltUserID 绑定的 ctx 用户同时检查用户级停机。 |
| T2a | 高 | 手动下单幂等键是可选的：不带 Idempotency-Key 时完全没有防重 | 已修复 | trade-api: service/trade.go | 无 Idempotency-Key 时服务端生成 clientOrderID（"srv"+UUID，用作券商 Remark 便于对账），并按订单内容指纹（symbol/side/qty/type/price/market）做 30s 短窗口 SETNX 防重，阻断双击/网关重放。 |
| T2b | 高 | 幂等键在券商返回之后才写入，而且使用请求 ctx、错误被忽略，缺少 pending 预占 | 已修复 | trade-api: service/trade.go | 下单前 SETNX 预占 {"status":"pending"}（带键 24h / 无键 30s）；重复请求返回"处理中"或缓存结果；被停机/风控拦截或券商明确拒绝时释放预占；提交与结果写回使用 context.WithoutCancel+30s 超时的独立 ctx；Redis/意向写回错误不再忽略（记录日志并在响应中提示）。 |
| T3 | 高 | 提交结果"未知"的识别过窄，自动交易路径把 Unknown 当作 rejected 处理 | 已修复 | trade-exec: sdk.go；quant-worker: jobs/autoscan.go, jobs/dailylist.go, jobs/monitor.go, jobs/repo.go；trade-api: autoscan/run.go, platform/repo.go | isAmbiguousTransportErr 改用 errors.Is(ctx.Canceled/DeadlineExceeded)、errors.As(net.Error) 并覆盖 EOF/连接中断/网关 5xx；自动交易三条路径对 Unknown 记为 unknown（不再当 rejected），买单与成功一样计入当日额度与已买集合；unknown 的每日清单条目不会再被 Claim，阻止重复下单；TodayStats/TodayBought 统计 unknown（quant-worker 另含 pending）。对账任务见"后续步骤"。 |
| T4 | 高 | 自动交易读取风控数据失败时 fail-open：额度与去重集合被当作 0 和空集合 | 已修复 | quant-worker: jobs/autoscan.go, jobs/dailylist.go, jobs/repo.go；trade-api: autoscan/run.go | 账户资金、TodayStats、TodayBought 任一读取失败即 canSubmit=false（Fail-Closed）；quant-worker 改为"先写 pending 决策（InsertPendingDecision）→ 下单 → FinalizeDecision 写回（独立 ctx）"，pending 写入失败则不下单。 |
| T5 | 高 | trade-api 镜像缺少 tzdata，交易时区会静默回退为 UTC（美股时段、交易日历、北京日期全部错位） | 已修复 | trade-exec: session.go；sfp-backend/sfp-intel/market-read(含 instabox)/data-api/trade-api Dockerfile；.github/workflows/ci.yml | trade-exec 内嵌 import _ "time/tzdata"，mustLoad 加载失败直接 panic（启动失败而非静默 UTC）；所有运行镜像 apk add tzdata；CI 增加时区冒烟测试。 |
| S5 | 中 | data-api 解密并轮流使用所有用户的券商凭据来抓取标的内容 | 已修复 | data-api: store/content.go | 资讯抓取默认只使用平台级环境变量凭据（LONGBRIDGE_*），不再解密轮询全部用户券商凭据；过渡期可显式设置 CONTENT_ALLOW_USER_CREDS=1 恢复旧行为。⚠ 若线上未配置平台凭据，资讯刷新将提示"长桥凭据未配置"。 |
| S6 | 中 | Open Token 对任意账号签发，/open/requirements 绕过 ai:req:list 权限导出需求看板 | 已修复 | sfp-intel: handlers/chat.go, store/openauth.go | 新增 Store.UserHasPerm；OpenToken 仅对持有 ai:req:list（或管理员）账号签发；/open/requirements 每次访问再次校验令牌所属用户当前权限（权限收回即失效）。 |
| S7a | 中 | 凭据解密失败时静默回退为明文使用 | 已修复 | trade-exec: crypto.go, fix20261122_test.go(新增) | 形如 Fernet 密文（gAAAAA 前缀）但解密失败时返回空串并计数/日志告警，不再把密文当 token 发给券商；非密文的历史明文兼容放行但计数告警（CredentialDecryptStats）。存量明文加密迁移见 docs/fix-20261122-credential-key-migration.md。 |
| S7b | 中 | 非生产环境用 JWT 密钥派生凭据加密密钥，两类密钥耦合 | 部分修复 | trade-exec: crypto.go；docker-compose.sentiment.yml(sfp-intel 透传 CREDENTIAL_ENCRYPTION_KEY) | trade-exec 仅在 APP_ENV ∈ {dev,development,local,test,ci} 允许 JWT 派生，其余（prod/staging/空值/拼写错误）一律要求 CREDENTIAL_ENCRYPTION_KEY。sfp-intel/sfpshared 的 EncryptCredentialStrict 仍保留 JWT 回退（否则未配置密钥的环境将无法保存 AI 模型），需在配置独立密钥并完成重加密后删除。 |
| S7c | 中 | 密文没有版本 / kid 标识，无法平滑轮换密钥 | 仅提供方案 | docs/fix-20261122-credential-key-migration.md(新增) | 给出 v2:<kid>:<token> 密文格式、KeyRing、兼容解密顺序、一次性重加密迁移步骤与轮换流程（涉及数据迁移，未在本次执行）。 |
| S8 | 中 | 图形验证码答案空间很小，且校验失败不作废，可在 2 分钟内无限重试 | 已修复 | sfp-backend: captcha/captcha.go, auth/auth.go, auth/auth_test.go | 验证码改用 crypto/rand 并扩大答案空间（两位数运算）；校验改为 GETDEL 原子一次性（失败也作废），常量时间比较；登录失败锁定维度改为"用户名+IP"，避免定向锁死他人账号；测试同步更新。 |
| S9a | 中 | 注册 / 新增用户 / 重置密码均没有密码强度策略 | 已修复 | sfp-backend: handlers/user_guard.go, register.go, system_user.go, user_guard_test.go(新增) | 统一密码策略：8~72 字节、大写/小写/数字/符号至少三类、不得包含用户名；注册、新增用户、重置密码均校验。 |
| S9b | 中 | 注册用户 status 写入 NULL，与登录查询 status='0' 冲突，新注册用户无法登录 | 已修复 | sfp-backend: store/user_crud.go, handlers/register.go；sql/fix-20261122-sys-user-status.sql(新增) | InsertUser 缺省 status 写 '0'；注册显式传 status=0；SQL 脚本修复存量 NULL 并把列改为 NOT NULL DEFAULT '0'。 |
| S10 | 中 | 重置密码 / 变更角色后旧访问令牌仍然有效 | 已修复 | sfp-backend: auth/auth.go, handlers/system_user.go | 登录时维护 user_sessions:<uid> 集合；新增 RevokeUserSessions：重置密码、停用、删除用户时删除该用户全部 access_token 会话并清理权限/路由缓存（trade-api/market-read/sfp-intel 同样校验 access_token:*，同步失效）；角色变更通过 InvalidateUser 立即生效。 |
| S11 | 中 | 所有服务以 MySQL root 账号连接数据库 | 仅提供方案 | sql/fix-20261122-db-least-privilege.sql(新增), scripts/fix-20261122-rotate-secrets.sh(新增) | 提供 sfp_app / sfp_ro / sfp_migrate / sfp_backup 账号与最小权限 GRANT 脚本及切换步骤（需 DBA 执行并修改 compose 的 DB_USERNAME/DB_PASSWORD，未直接改动以免中断服务）。 |
| S12 | 中 | 依赖版本含已公开漏洞（需 govulncheck 确认） | 仅提供方案 | — | 未修改 go.mod/go.sum（设备上无法更新 go.sum）。需执行的 go get 命令见文末"依赖升级"。 |
| T2c | 中 | 用户交易锁 TTL 只有 15s 且不续期，而下单路径要串行调用 6 次券商接口 | 已修复 | trade-api: service/trade.go | 用户交易锁 TTL 15s→60s，下单期间看门狗每 20s 用 Lua（GET==token 才 PEXPIRE）续期，结束即停止。 |
| T2d | 中 | 被拒绝或失败的委托不写意向记录，意向落库错误也被忽略 | 已修复 | trade-api: service/trade.go | 下单前先写 pending 意向（失败则拒绝下单），所有结果（submitted/unknown/rejected）都写回意向表，错误记录日志并在响应 intentWarning 中提示。 |
| T2e | 中 | trade_order_intent 唯一键不含 user_id，ON DUPLICATE KEY UPDATE 会跨用户覆盖记录 | 已修复 | trade-api: repo/repo.go；sql/fix-20261122-trade-order-intent-uk.sql(新增) | SQL 脚本把唯一键改为 (user_id, client_order_id)；迁移前代码侧 ON DUPLICATE 仅在 user_id 相同时更新，命中他人 client_order_id 返回错误；message 按字符截断 500。 |
| T6 | 中 | 日内买入额度 / 同日去重按"北京自然日"重置，与美股交易日错位 | 部分修复 | trade-api: platform/repo.go | TodayBought 由容器本地时间（UTC）改为与 TodayStats 一致的北京日期。按"交易所交易日窗口（UTC）+ market 条件"统计的完整改造涉及 create_time 时区语义（NOW() 依赖 MySQL 时区），列入后续步骤。 |
| T7 | 中 | 下单数量被静默截断取整；港股每手股数写死为 100 | 部分修复 | trade-exec: sdk.go | SubmitOrder 拒绝非整数/小于 1 的数量，不再把 0.5 股静默提交为 1 股。港股每手股数仍为 100（需接入长桥 static_info lot_size，列入后续步骤；券商会拒绝非整手单）。 |
| T8 | 中 | 取不到参考价时，限价单跳过 15% 乌龙指保护，名义金额也按用户报价低估 | 已修复 | trade-api: service/trade.go；trade-exec: manual_guard.go | 取不到实时参考价时 trade-api 拒绝任何订单类型（原仅拒绝 MO）；EvaluateManualOrder 对买单在无参考价时直接拒绝（同时保护 data-api 等调用方）。 |
| T9 | 中 | 金额与价格全链路使用 float64，解析错误被吞 | 部分修复 | trade-api: handlers/handlers.go | 下单接口 quantity/price 解析失败、NaN/Inf、非正数直接返回错误，不再吞错按 0 继续。全链路 float64→decimal 属大改造，列入后续步骤。 |
| T10 | 中 | 每次券商调用都新建 TradeContext / HTTP 客户端，下单路径延迟高并放大锁超时风险 | 仅提供方案 | — | 建议参照 quote_pool 实现按 userID+凭据指纹缓存的 tradePool（空闲 10 分钟关闭、凭据轮换淘汰）或单请求内复用 TradeContext；涉及 SDK 连接生命周期，未在本次改动。T2c 的锁续期已缓解锁超时风险。 |
| R1 | 中 | 队列"弹出"与"认领"非原子，回收逻辑把未认领条目视为过期，多副本下会重复执行 | 已修复 | notify-worker: queue/queue.go | 主循环改为 Lua 原子"RPOPLPUSH + HSET claim"（popClaimScript），消除弹出与认领之间的窗口；quant-worker / market-worker 的 recoverStale 已对缺失 claim 先补写宽限，不再立即回收。 |
| R2 | 中 | notify-worker 优雅退出时用已取消的 ctx 做收尾，任务滞留 processing 长达 15 分钟；compose 未设置 stop_grace_period | 已修复 | notify-worker: queue/queue.go；docker-compose.sentiment.yml | runOne 收尾改用 context.WithoutCancel+5s 的 cleanCtx；compose 为 API/worker/MySQL/Redis 设置 stop_grace_period（notify-worker 120s、quant/market 60s、其余 20~30s）。 |
| R3 | 中 | 全仓没有 panic recover：worker 中单个任务 panic 会导致整个进程退出 | 部分修复 | notify-worker / quant-worker / market-worker: queue/queue.go | 三个 worker 的 runOne 通过 safeHandle recover 任务 panic（记录 stack，转为任务失败，交易类任务直接死信）；notify-worker 的 slowLane/heartbeat/promoteSlow 用 goSafe 包裹。sfp-scheduler 未加。 |
| R4 | 中 | 交易类任务失败后被队列自动重试（JOB_MAX_RETRIES=3），非幂等动作被重复执行 | 已修复 | quant-worker: queue/queue.go, queue/retry_policy_test.go(新增)；docker-compose.sentiment.yml(注释) | auto_trade_scan / daily_list_open / position_monitor 失败或可见性超时后不再自动重试，直接进入死信；其余任务保持 JOB_MAX_RETRIES。 |
| R5a | 中 | 所有 HTTP Server 只设置了 ReadHeaderTimeout，没有 ReadTimeout / IdleTimeout | 已修复 | 9 个服务 cmd/*/main.go | 所有 HTTP Server 增加 ReadTimeout（API 120s、data-api 300s、sfp-intel 600s 以容纳 SSE、worker/scheduler 30s）与 IdleTimeout 120s。注：Go 的 ReadTimeout 会在超时后取消仍在执行的 handler ctx，取值已大于各服务最长请求。 |
| R5b | 中 | MySQL DSN 没有 timeout / readTimeout / writeTimeout | 已修复 | sfp-backend/trade-api/market-read/sfp-intel config.go；sfp-scheduler store/mysql.go；quant/market/notify-worker 各 DSN（data-api 复用 market-read 配置） | DSN 追加 timeout=5s&readTimeout=120s&writeTimeout=60s。 |
| R5c | 中 | 出站请求使用 http.Post / http.DefaultClient，没有总超时与响应体大小限制 | 已修复 | trade-api platform/service.go；notify-worker store/feishu.go；market-worker store/briefings.go；market-read tencent/gtimg.go | 飞书推送使用专用超时客户端（见 S4）；Google News 使用 20s 超时客户端并限制响应 8MB；gtimg 默认客户端改为 10s 超时。LLM 流式请求（market-worker analysis.go、notify-worker research_reanalyze.go）原本已有 context 超时，保持不变。 |
| R6 | 中 | 下游服务鉴权强依赖 sfp-backend 写入的 Redis 权限缓存，缓存过期或 epoch 变化即全员 401 | 部分修复 | sfp-backend: handlers/system_user.go | 新增/编辑/删除用户、用户授权不再全局 epoch+1（只失效被操作用户），避免一次用户管理操作让所有在线用户在下游 401。下游服务 DB 回源 / 按用户版本号属跨服务重构，列入后续步骤。 |
| R7 | 中 | 加载用户权限时吞掉角色 / 菜单查询错误，瞬时 DB 故障会把空权限缓存 8 小时 | 已修复 | sfp-backend: store/user.go, auth/auth.go, middleware/auth.go | GetUserBundle 任一子查询失败即返回错误；loadUser 遇 DB 错误返回 ErrUserLoadFailed 且不写缓存；中间件对该错误返回 500 而非 401（前端不会被登出）。 |
| R8a | 中 | 调度器默认 misfire 宽限只有 1s，fireDue 与 Sync 串行执行，任务会被静默跳过 | 已修复 | sfp-scheduler: scheduler/engine.go | policy 1 misfire 宽限 1s→30s；跳过时 Warn 日志并累计 misfireSkipped 计数。Sync 独立 goroutine 化未做（列入后续步骤）。 |
| R8b | 中 | ticket 缺失时 isJobRunning 返回 true，concurrent=1 的任务最长被跳过 1 小时 | 已修复 | sfp-scheduler: scheduler/engine.go | ticket 读取出错才保守视为运行中；ticket 缺失且 running marker 由本调度器写入时继续检查 claims（新增 sfp:job:claims:quant）与队列，查不到即删除 marker 并允许执行；外部写入的 marker 仍保守跳过（与现有测试一致）。 |
| R9 | 中 | 保存飞书配置时 pushTime[:8] 对 "HH:MM" 格式会 panic | 已修复 | trade-api: platform/feishu_guard.go, platform/service.go, feishu_guard_test.go(新增) | normalizePushTime 把 H:MM/HH:MM/HH:MM:SS 规范为 HH:MM:SS，不再 pushTime[:8] 越界 panic；时区用 time.LoadLocation 校验。 |
| P1 | 中 | 回测信号生成为 O(N²)：每个 bar 都对全部历史重新计算因子 | 已修复 | trade-api: backtest/engine.go | 逐 bar 因子计算只取最近 260 根（factorWindow），复杂度 O(N²)→O(N·W)。 |
| P2 | 中 | plat_auto_trade_decision 缺少复合索引，热查询还对列使用 UPPER() | 已修复 | sql/fix-20261122-auto-trade-decision-index.sql(新增) | 新增 (user_id, create_time, side, status) 与 (user_id, cycle_id) 复合索引。UPPER(side) 因 quant-worker 单测断言保留，脚本中给出数据统一后去掉 UPPER 的步骤。 |
| P3 | 中 | market_price_history_daily 唯一键不含 market，与分钟表不一致，还存在冗余索引 | 仅提供方案 | sql/fix-20261122-market-price-daily-uk.sql(新增) | 唯一键改为 (market, symbol, trade_date)，补 (symbol, trade_date) 普通索引并删除冗余索引；需低峰期执行。 |
| P4a | 中 | 大表列表使用 OFFSET 深分页，并且每次都执行 COUNT(*) | 仅提供方案 | — | 建议列表改为 keyset 分页（WHERE (pub_time,id) < (?,?)）并缓存 / 估算 COUNT（klineread 已有 QueryDailyPageKeyset 可参考）；涉及前端分页协议，未改。 |
| Q1 | 中 | 因子 QC 使用"当前"股票池，存在幸存者偏差 | 仅提供方案 | — | 建议 QC 使用"按 as_of 时点"的历史股票池快照（新增 universe_snapshot 表按日记录成分），未改。 |
| Q2 | 中 | 复权因子缺失日按"不复权"处理，与注释不符，稀疏因子表会造成假跳空 | 已修复 | klineread: adj.go | 复权因子按"最近一个更早日期"前向填充（分段常数），稀疏存储不再产生假跳空；查询失败记录日志（表未迁移的 1146 除外）。签名未改，调用方仍按不复权降级。 |
| A1 | 中 | 13 个 go.mod 之间大量复制代码，修复已出现"漂移" | 部分修复 | trade-exec: halt_user.go | 本次把用户级停机键 / ctx 绑定收敛到 trade-exec 供各模块复用（quant-worker 已改用）；其余复制代码的收敛（auth/config/queue/crypto 等）见后续步骤。 |
| A2 | 中 | sfpshared 利用率偏低，横切能力没有沉淀 | 仅提供方案 | — | 建议在 sfpshared 新增 halt / queue / auth / crypto(KeyRing) 子包并逐步迁移，见后续步骤。 |
| A3 | 中 | 没有 go.work，replace 链复杂，存在跨服务导入与依赖版本漂移 | 部分修复 | go.work.example(新增) | 提供 go.work 示例（未直接启用，避免改变 Docker/CI 的模块独立构建行为）。 |
| A4 | 中 | 超大文件与"上帝服务"：trade-api platform/service.go 有 1384 行，横跨 8 个业务域 | 仅提供方案 | — | platform/service.go 建议按 feishu/backtest/risk/ai-trade 等业务域拆分为子包；本次仅把飞书安全逻辑抽到 feishu_guard.go。 |
| E1a | 中 | CI 没有静态分析与安全扫描（go vet、golangci-lint、govulncheck、gitleaks、trivy） | 已修复 | .github/workflows/ci.yml, .golangci.yml(新增) | 新增 13 模块矩阵 go vet + golangci-lint(v1.64.8, only-new-issues) + govulncheck（S12 升级完成前 continue-on-error）；新增 gitleaks 密钥扫描 job。 |
| E1b | 中 | CI 只构建了 3 个 Go 镜像，6 个服务镜像从未在 CI 中构建或冒烟 | 已修复 | .github/workflows/ci.yml | image-build 补齐 sfp-backend、sfp-intel、market-read、trade-api、data-api、notify-worker 镜像构建，并对 9 个 Go 镜像做 tzdata 冒烟。 |
| E2 | 中 | 测试覆盖薄弱：核心量化库和权限模块测试比例偏低，没有集成测试 | 部分修复 | 新增 6 个测试文件（见文件列表） | 为本次高危修复补充单测：Webhook 白名单/内网 IP/推送时间、密码策略、用户级停机、交易任务不重试、RunRegistry 归属、未知结果判定/取整/负数舍入/密文不外泄。集成测试未补。 |
| E3a | 中 | Prometheus 没有配置 Alertmanager，告警规则只评估、不投递 | 已修复 | monitoring/alertmanager/alertmanager.yml(新增), monitoring/prometheus/prometheus.yml, docker-compose.monitor.yml | 接入 Alertmanager（critical 单独路由、抑制规则）；webhook 地址为占位符，需替换为实际告警适配器。 |
| E3b | 中 | 缺少交易与队列相关的业务指标和告警 | 部分修复 | monitoring/prometheus/alerts.yml | 新增队列积压、worker 失联、下单接口 5xx 告警。下单成功/拒绝/unknown 计数、停机状态、死信数量等业务埋点需在代码中补充（后续步骤）。 |
| E4a | 中 | 镜像使用 latest 和浮动标签，难以回滚与复现 | 部分修复 | docker-compose.sentiment.yml | 自建镜像改为 ${SFP_IMAGE_TAG:-latest}，发布时可按 git sha 打标回滚；mysql/redis 与 Dockerfile 基础镜像未自动固定（避免误降级），给出固定补丁版本+digest 的建议。 |
| E4b | 中 | 容器没有日志轮转配置 | 已修复 | docker-compose.sentiment.yml | 新增 x-logging 锚点（json-file，50m×5），14 个服务全部启用。 |
| E4c | 中 | Redis 设置 noeviction 且只有 512MB，缓存、队列、会话、锁共用一个实例 | 仅提供方案 | — | 建议拆分 Redis：队列/锁/会话实例保持 noeviction；缓存独立实例 allkeys-lru；并给出 maxmemory 监控告警。涉及数据迁移与全部服务配置，未改。 |
| S9c | 低 | 注册时把明文密码放进通用 map，随后传入存储层 | 已修复 | sfp-backend: handlers/register.go, handlers/system_user.go | 注册与新增用户不再把明文密码放入通用 map（UserAdd 显式 delete(body,"password")）。 |
| S13a | 低 | 大量接口把原始错误 err.Error() 返回给前端 | 部分修复 | trade-api: handlers/handlers.go, handlers/platform.go | 新增 writeSafeErr/publicErrMsg：纯英文底层错误替换为通用提示并记录日志，中文业务提示保留冒号前的描述；trade-api 33 处 err.Error() 已替换（writeTradeErr 因单测约定保持原样）。sfp-backend、sfp-intel 未逐处替换。 |
| S13b | 低 | 多数分页接口的 pageSize / pageNum 没有上限 | 已修复 | sfp-backend: handlers/util.go, system_user.go, system_role.go, store/user_crud.go, store/role.go；sfp-intel: handlers/aimodel.go, handlers/handlers.go | 分页 pageSize 上限 200、pageNum 下限 1（sfp-backend 用户/角色/角色用户列表，sfp-intel 舆情/分析/AI 模型列表）。 |
| S13c | 低 | 上传返回的 URL 信任客户端提供的 Host / X-Forwarded-Proto 头 | 已修复 | sfp-backend: handlers/common.go | 上传 URL 优先使用 PUBLIC_BASE_URL；未配置时 X-Forwarded-Proto 仅接受 http/https，Host 做字符校验。⚠ 需在环境变量中配置 PUBLIC_BASE_URL。 |
| S13d | 低 | /metrics 与业务接口同端口暴露，没有鉴权 | 部分修复 | sfpshared: metrics/metrics.go；monitoring/prometheus/prometheus.yml(注释) | 设置 METRICS_TOKEN 后 /metrics 需 Bearer 令牌（常量时间比较）；默认关闭以兼容现有抓取，端口拆分未做。 |
| S13e | 低 | 应用层没有通用限流，高成本接口（LLM、回测、下单）可以被刷 | 部分修复 | trade-api: service/trade.go | 手动下单增加单用户 20 次/分钟的 Redis 固定窗口限流（Redis 异常时放行，停机/幂等仍 Fail-Closed）。LLM、回测等其他高成本接口未加。 |
| S13f | 低 | 行情 WebSocket 只在握手时鉴权，登出或停用后连接持续推送 | 已修复 | market-read: ws/gateway.go | 行情 WS 每 60s 复核会话，登出/停用/改密（会话吊销）后关闭连接。sfp-backend ws/jobs 未改。 |
| S14 | 低 | AI 模型 base_url 可修改且沿用原有 api_key，存在密钥外带风险 | 已修复 | sfp-intel: store/aimodel.go | 修改 AI 模型 base_url 时必须同时重新填写 API Key，否则拒绝保存。 |
| T8b | 低 | QuoteLastForSymbol 未匹配到标的时回退使用列表中的任意一条行情 | 已修复 | trade-exec: validate.go | QuoteLastForSymbol 未匹配标的时不再回退任意一条行情，仅在券商只返回一条且无代码时兜底。 |
| T11 | 低 | round2 对负数舍入错误（涨跌幅 / 盈亏% 显示偏差） | 已修复 | trade-exec: format.go | round2 对负数对称舍入。 |
| T12 | 低 | 停机接口默认作用域偏向"全局"，存在误操作解除全局停机的风险 | 已修复 | trade-api: handlers/handlers.go | 解除停机且未显式 scope=global 时只作用于本账户；停机方向保持兼容（管理员默认全局，满足现有测试）。 |
| T13 | 低 | 交易所节假日表硬编码到 2027 年 | 部分修复 | trade-exec: session.go | 新增 HolidayCalendarMaxYear，当年份 ≥ 节假日表最大年份时启动日志告警；日历数据源化（DB/券商接口）列入后续步骤。 |
| T14 | 低 | 日内最大订单数写死为 10，配置项 max_daily_orders 不生效 | 已修复 | trade-exec: sizing.go；quant-worker: jobs/autoscan.go, jobs/dailylist.go；trade-api: service/trade.go | 新增 DefaultMaxDailyOrders 与 MaxDailyOrdersFromConfig，调用处不再写死 10；max_daily_orders 仍不在用户自定义白名单内（风控上限只能服务端调整，与 guard_test 一致）。trade-api autoscan/run.go 与 data-api 仍为常量 10（行为一致）。 |
| R10 | 低 | 错误被大量吞掉，或以原文返回前端，缺少统一的错误分类 | 部分修复 | 多处（见 T2b/T2d/T4/R7/Q2/S13a） | 本次修复了交易路径与鉴权路径上被吞掉的关键错误；统一错误分类（sfpshared/errs）列入后续步骤。 |
| R11a | 低 | 行情 QuoteContext 按用户常驻，没有空闲淘汰 | 已修复 | trade-exec: quote_pool.go | 行情 QuoteContext 记录 lastUsed，30 分钟未使用的其他用户连接在下次 acquire 时关闭回收。 |
| R11b | 低 | WebSocket 读循环没有 ReadDeadline / Pong 处理，半开连接不能及时回收 | 已修复 | market-read: ws/gateway.go | 读循环设置 75s ReadDeadline + PongHandler 续期，服务端每 30s 发送协议层 ping，半开连接及时回收。 |
| P4b | 低 | 舆情列表返回正文全文，关键词检索使用前导通配 LIKE | 仅提供方案 | — | 建议列表接口不返回正文（按需详情接口取），关键词检索改为 FULLTEXT(ngram) 或外部检索；未改。 |
| P5 | 低 | 队列状态判断依赖全量 LRANGE 扫描与逐条 JSON 解码 | 仅提供方案 | — | 建议用 Redis Hash/Set 维护 jobId→状态索引替代 LRANGE 全量扫描（调度器 isJobIDActiveInQueues、notify promoteOnce）；未改。 |
| P6 | 低 | 连接池参数不统一，部分服务没有设置连接生命周期 | 已修复 | trade-api main.go；market-worker store/service.go、store/mysql_only.go；notify-worker store/feishu.go、jobs/service.go；quant-worker store/service.go | 补齐 SetConnMaxLifetime(30m)/SetConnMaxIdleTime(5m)。MySQL max-connections 与各服务 MaxOpenConns 的总量核算见后续步骤。 |
| P7 | 低 | 因子 QC 持久化为 N+1 次查询，并且没有放在事务中 | 部分修复 | quant-worker: store/qc.go | QC 持久化放入单个事务；N+1 查询保留（后续改为批量 upsert）。 |
| P8 | 低 | HTTP 指标的 path 标签对未匹配路由没有上限，存在基数膨胀 | 已修复 | sfpshared: metrics/metrics.go | 404 统一归为 /:unmatched，path 标签超过 1000 个后归入 /:other。 |
| P9 | 低 | klineread 按候选代码逐个查询，最坏情况下多次往返 | 仅提供方案 | — | 建议 klineread 候选代码查询合并为 WHERE symbol IN (...) 单次查询；未改。 |
| Q3 | 低 | 数据不足时以 0 作为哨兵值，与真实的 0 无法区分 | 仅提供方案 | — | 建议数据不足时返回 NaN/nil 或 ok=false，而非 0 哨兵；会影响评分与前端展示，未改。 |
| Q4 | 低 | EMA / MACD 从第 0 根就输出"有效值"，没有预热期 | 仅提供方案 | — | 建议 EMA/MACD 前 length-1 根输出 nil（预热期），需同步前端与因子评分；未改。 |
| Q4b | 低 | BOLL 用 sumSq − sum²/n 计算滑动方差，存在数值抵消 | 已修复 | quantfactor: indicators/series.go | BOLL 改为平移求和计算滑动方差，消除数值抵消（数学等价）。 |
| Q4c | 低 | KDJ / WilliamsR / ATR 没有校验 high、low、close 长度一致，可能越界 panic | 已修复 | quantfactor: indicators/series.go | ATR/KDJ/WilliamsR 校验 high/low/close 长度一致，不一致返回空序列，避免越界 panic。 |
| Q5a | 低 | 回测跳过 closePx<=0 的 bar 后，信号与 bar 发生错位 | 已修复 | trade-api: backtest/engine.go | 执行信号改为"上一个有效 bar"的信号，坏 bar 不再导致错位。 |
| Q5b | 低 | 回测全仓买入分数股，没有整手约束 | 仅提供方案 | — | 整手约束会改变现有单测的精确收益断言（分数股），建议新增 lotSize 参数默认 1，A/H 股回测传 100；未改。 |
| Q5c | 低 | 回测没有处理涨跌停与跳空导致无法成交的情况 | 仅提供方案 | — | 建议对 Open 相对前收超过涨跌停阈值或一字板（High==Low）时视为无法成交；未改。 |
| Q5d | 低 | 短样本下 CAGR 与 Sharpe 外推失真，Sharpe 没有扣除无风险利率 | 仅提供方案 | — | 建议样本 < 1 年时不年化 CAGR，Sharpe 扣除无风险利率参数；未改。 |
| A5 | 低 | interface{} / map[string]interface{} 被用作领域模型和响应结构 | 仅提供方案 | — | 建议核心交易/风控结构逐步改为强类型 struct（优先 trade-api platform 与 data-api 响应），未改。 |
| A6a | 低 | 9 个 docker-compose 变体加上 !override 语法，环境差异难以追踪 | 仅提供方案 | — | 建议收敛为 base + prod/staging 两个 overlay，并用 docker compose config 输出差异纳入 CI；未改。 |
| A6b | 低 | 数据库迁移没有版本管理，部分表结构由代码或未入库脚本创建 | 部分修复 | sql/fix-20261122-chat-tables.sql(新增) | 补齐 sfp_chat_session / sfp_chat_message 建表脚本；迁移版本管理（goose/golang-migrate + schema_migrations）列入后续步骤。 |
| E1c | 低 | Actions 没有 pin 到 SHA，没有 permissions 最小化，13 个 job 重复且缓存配置不一致 | 部分修复 | .github/workflows/ci.yml | 新增顶层 permissions: contents: read 与 concurrency；notify-worker 补 cache-dependency-path。actions 固定到 commit SHA 需联网获取 SHA（已在 ci.yml 写 TODO，建议用 pinact/Renovate）。 |
| E3c | 低 | 日志格式不统一，没有 request-id / trace 传播 | 部分修复 | sfpshared: metrics/metrics.go | HTTP 中间件统一生成/透传 X-Request-ID 并回写响应头；日志格式统一（log→slog JSON）与 trace 传播列入后续步骤。 |
| E4d | 低 | Redis 密码通过命令行参数传入 | 仅提供方案 | — | 建议改为挂载 redis.conf（requirepass 写在只读配置文件）并让健康检查使用 REDISCLI_AUTH 环境变量；变更 Redis 启动方式有停机风险，未改。 |
| E4e | 低 | 前端端口 12580 绑定在 0.0.0.0 | 已修复 | docker-compose.sentiment.yml | 前端端口默认绑定 ${FRONTEND_BIND_ADDR:-127.0.0.1}:12580（与 tunnel overlay 一致）；如需对外暴露显式设置 FRONTEND_BIND_ADDR=0.0.0.0。 |
| E4f | 低 | quant-worker / notify-worker 的 Dockerfile 缺少 HEALTHCHECK；sfp-algo 镜像以 root 运行 | 已修复 | workers/quant-worker/Dockerfile, workers/notify-worker/Dockerfile, algo/sfp-algo/Dockerfile | quant/notify-worker 镜像增加 HEALTHCHECK；sfp-algo 固定 tzdata==2024.2 并以 uid 10001 非 root 运行。 |
| E5 | 低 | 密钥以明文存放在本地 .env 文件中，没有轮换流程 | 仅提供方案 | scripts/fix-20261122-rotate-secrets.sh(新增) | 提供强随机密钥生成与轮换流程说明（未修改 .env / .env.dockersentiment）。建议 .env 文件 chmod 600，生产改用 Docker secrets / 云 KMS。 |
| E6a | 低 | sfp-algo 的 GET_LOCK 出现异常时视为已获得锁（fail-open） | 已修复 | algo/sfp-algo/algo.py | GET_LOCK 异常或返回 NULL 时 Fail-Closed（跳过本轮）并输出 LOCK_ERROR。 |
| E6b | 低 | sfp-algo 广泛使用 except Exception 吞掉错误，任务失败没有指标 | 部分修复 | algo/sfp-algo/algo.py | 任务失败输出到 stderr 并累计 TASK_FAILURES 计数（便于日志告警）；其余 except Exception 未逐一细化，Prometheus 指标未接入。 |
| E6c | 低 | sfp-algo 存在 f-string 拼接 SQL；仓库中保留了任意 SQL 执行脚本 sq.py | 部分修复 | algo/sfp-algo/algo.py, algo/sfp-algo/sq.py | 保留天数拼接前强制 int；其余 f-string 仅拼接常量/白名单列名（已核对）；sq.py 增加 SFP_ALLOW_SQ=1 开关保护（建议移出仓库）。 |
| E7a | 低 | 前端 nginx 缺少 Content-Security-Policy 与 HSTS 响应头 | 已修复 | ruoyi-fastapi-frontend/bin/nginx.dockersentiment.slim.conf, nginx.dockersentiment.conf | 增加强制 CSP（frame-ancestors/object-src/base-uri）、完整 CSP Report-Only、HSTS、Permissions-Policy；slim 配置中带 add_header 的 location 显式补齐安全头。 |
| E7b | 低 | 前端构建使用第三方 npm 镜像源，proxy_read_timeout 普遍偏大 | 部分修复 | ruoyi-fastapi-frontend/Dockerfile | npm 源改为可配置 ARG NPM_REGISTRY（默认仍为 npmmirror，npm ci 会按 lockfile integrity 校验）。proxy_read_timeout 中 3600s 仅用于 WebSocket、300s 用于 SSE，经核对保留。 |

## 三、修改 / 新增文件清单

### 修改（90 个）

- `.github/workflows/ci.yml`
- `algo/sfp-algo/Dockerfile`
- `algo/sfp-algo/algo.py`
- `algo/sfp-algo/sq.py`
- `docker-compose.monitor.yml`
- `docker-compose.sentiment.yml`
- `monitoring/prometheus/alerts.yml`
- `monitoring/prometheus/prometheus.yml`
- `ruoyi-fastapi-frontend/Dockerfile`
- `ruoyi-fastapi-frontend/bin/nginx.dockersentiment.conf`
- `ruoyi-fastapi-frontend/bin/nginx.dockersentiment.slim.conf`
- `services/data-api/Dockerfile`
- `services/data-api/cmd/data-api/main.go`
- `services/data-api/internal/store/content.go`
- `services/klineread/adj.go`
- `services/market-read/Dockerfile`
- `services/market-read/Dockerfile.instabox`
- `services/market-read/cmd/market-read/main.go`
- `services/market-read/internal/config/config.go`
- `services/market-read/internal/tencent/gtimg.go`
- `services/market-read/internal/ws/gateway.go`
- `services/quantfactor/indicators/series.go`
- `services/sfp-backend/Dockerfile`
- `services/sfp-backend/cmd/sfp-backend/main.go`
- `services/sfp-backend/internal/auth/auth.go`
- `services/sfp-backend/internal/auth/auth_test.go`
- `services/sfp-backend/internal/captcha/captcha.go`
- `services/sfp-backend/internal/config/config.go`
- `services/sfp-backend/internal/handlers/common.go`
- `services/sfp-backend/internal/handlers/register.go`
- `services/sfp-backend/internal/handlers/system_role.go`
- `services/sfp-backend/internal/handlers/system_user.go`
- `services/sfp-backend/internal/handlers/util.go`
- `services/sfp-backend/internal/middleware/auth.go`
- `services/sfp-backend/internal/store/role.go`
- `services/sfp-backend/internal/store/user.go`
- `services/sfp-backend/internal/store/user_crud.go`
- `services/sfp-intel/Dockerfile`
- `services/sfp-intel/cmd/sfp-intel/main.go`
- `services/sfp-intel/internal/config/config.go`
- `services/sfp-intel/internal/handlers/aimodel.go`
- `services/sfp-intel/internal/handlers/chat.go`
- `services/sfp-intel/internal/handlers/handlers.go`
- `services/sfp-intel/internal/llm/runs.go`
- `services/sfp-intel/internal/store/aimodel.go`
- `services/sfp-intel/internal/store/chat.go`
- `services/sfp-intel/internal/store/openauth.go`
- `services/sfp-scheduler/cmd/sfp-scheduler/main.go`
- `services/sfp-scheduler/internal/scheduler/engine.go`
- `services/sfp-scheduler/internal/store/mysql.go`
- `services/sfpshared/metrics/metrics.go`
- `services/trade-api/Dockerfile`
- `services/trade-api/cmd/trade-api/main.go`
- `services/trade-api/internal/autoscan/run.go`
- `services/trade-api/internal/backtest/engine.go`
- `services/trade-api/internal/config/config.go`
- `services/trade-api/internal/handlers/handlers.go`
- `services/trade-api/internal/handlers/platform.go`
- `services/trade-api/internal/platform/repo.go`
- `services/trade-api/internal/platform/service.go`
- `services/trade-api/internal/repo/repo.go`
- `services/trade-api/internal/service/trade.go`
- `services/trade-exec/crypto.go`
- `services/trade-exec/format.go`
- `services/trade-exec/manual_guard.go`
- `services/trade-exec/quote_pool.go`
- `services/trade-exec/sdk.go`
- `services/trade-exec/session.go`
- `services/trade-exec/sizing.go`
- `services/trade-exec/validate.go`
- `workers/market-worker/cmd/market-worker/main.go`
- `workers/market-worker/internal/queue/queue.go`
- `workers/market-worker/internal/store/briefings.go`
- `workers/market-worker/internal/store/mysql_only.go`
- `workers/market-worker/internal/store/service.go`
- `workers/notify-worker/Dockerfile`
- `workers/notify-worker/cmd/notify-worker/main.go`
- `workers/notify-worker/internal/jobs/service.go`
- `workers/notify-worker/internal/queue/queue.go`
- `workers/notify-worker/internal/store/feishu.go`
- `workers/quant-worker/Dockerfile`
- `workers/quant-worker/cmd/quant-worker/main.go`
- `workers/quant-worker/internal/jobs/autoscan.go`
- `workers/quant-worker/internal/jobs/dailylist.go`
- `workers/quant-worker/internal/jobs/monitor.go`
- `workers/quant-worker/internal/jobs/repo.go`
- `workers/quant-worker/internal/jobs/util.go`
- `workers/quant-worker/internal/queue/queue.go`
- `workers/quant-worker/internal/store/qc.go`
- `workers/quant-worker/internal/store/service.go`

### 新增（22 个）

- `.golangci.yml`
- `docs/fix-20261122-credential-key-migration.md`
- `go.work.example`
- `monitoring/alertmanager/alertmanager.yml`
- `scripts/fix-20261122-rotate-secrets.sh`
- `services/sfp-backend/internal/handlers/user_guard.go`
- `services/sfp-backend/internal/handlers/user_guard_test.go`
- `services/sfp-intel/internal/llm/runs_owner_test.go`
- `services/trade-api/internal/platform/feishu_guard.go`
- `services/trade-api/internal/platform/feishu_guard_test.go`
- `services/trade-exec/fix20261122_test.go`
- `services/trade-exec/halt_user.go`
- `sql/fix-20261122-auto-trade-decision-index.sql`
- `sql/fix-20261122-chat-tables.sql`
- `sql/fix-20261122-db-least-privilege.sql`
- `sql/fix-20261122-market-price-daily-uk.sql`
- `sql/fix-20261122-sys-user-status.sql`
- `sql/fix-20261122-trade-order-intent-uk.sql`
- `workers/notify-worker/internal/store/feishu_guard.go`
- `workers/quant-worker/internal/jobs/halt_user_test.go`
- `workers/quant-worker/internal/queue/retry_policy_test.go`
- `FIX_CHANGES_20261122.md`

## 四、需执行的验证命令

### 4.1 13 个 Go 模块逐个编译 / vet / 测试（必须）

```bash
cd /Users/lusd/工程/smart/smart-finance-platform
for m in services/sfpshared services/quantfactor services/klineread services/trade-exec \
         services/sfp-backend services/sfp-intel services/market-read services/data-api \
         services/trade-api services/sfp-scheduler \
         workers/market-worker workers/quant-worker workers/notify-worker; do
  echo "===== $m"
  (cd "$m" && go build ./... && go vet ./... && go test ./...) || echo "!!!!! FAILED: $m"
done
```

建议同时执行（本次编辑未经 gofmt，个别注释 / 常量块对齐可能需要格式化）：

```bash
gofmt -l services workers          # 列出需格式化的文件
gofmt -w services workers          # 确认后格式化
```

### 4.2 go mod tidy（每个模块）

```bash
for m in services/sfpshared services/quantfactor services/klineread services/trade-exec \
         services/sfp-backend services/sfp-intel services/market-read services/data-api \
         services/trade-api services/sfp-scheduler workers/market-worker workers/quant-worker workers/notify-worker; do
  (cd "$m" && go mod tidy)
done
```

> 说明：trade-exec 新增 `import _ "time/tzdata"`（标准库，无需新依赖）；本次未引入任何第三方依赖。

### 4.3 依赖升级（S12，需联网执行后再跑 4.1 / 4.2）

```bash
# golang-jwt/jwt/v5 v5.2.1 -> v5.2.2（CVE-2025-30204）
for m in services/sfp-backend services/sfp-intel services/trade-api services/data-api services/market-read; do
  (cd "$m" && go get github.com/golang-jwt/jwt/v5@v5.2.2)
done
# redis/go-redis/v9 v9.6.1 / v9.7.0 -> v9.7.3（CVE-2025-29923）
for m in services/sfp-backend services/sfp-intel services/trade-api services/data-api services/market-read \
         services/sfp-scheduler workers/market-worker workers/quant-worker workers/notify-worker; do
  (cd "$m" && go get github.com/redis/go-redis/v9@v9.7.3)
done
# golang.org/x/crypto v0.31.0 -> v0.35.0 或更高（CVE-2025-22869 等）
for m in services/sfp-backend services/sfp-intel; do
  (cd "$m" && go get golang.org/x/crypto@v0.35.0)
done
# 全量扫描确认（按 govulncheck 输出继续升级 golang.org/x/net、x/text 等间接依赖）
go install golang.org/x/vuln/cmd/govulncheck@latest
for m in services/* workers/*; do [ -f "$m/go.mod" ] && (cd "$m" && govulncheck ./...); done
```

升级完成后删除 `.github/workflows/ci.yml` 中 govulncheck 步骤的 `continue-on-error: true`。

### 4.4 SQL（按顺序在低峰期执行，执行前先备份；均为幂等脚本）

```bash
# 建议先在 staging 执行；<pwd> 用 root 或 sfp_migrate
mysql -h <host> -u root -p sentiment-ai < sql/fix-20261122-sys-user-status.sql          # S9b
mysql -h <host> -u root -p sentiment-ai < sql/fix-20261122-trade-order-intent-uk.sql    # T2e（先看预检查输出）
mysql -h <host> -u root -p sentiment-ai < sql/fix-20261122-auto-trade-decision-index.sql # P2
mysql -h <host> -u root -p sentiment-ai < sql/fix-20261122-chat-tables.sql              # A6b
mysql -h <host> -u root -p sentiment-ai < sql/fix-20261122-market-price-daily-uk.sql    # P3（大表，务必低峰）
# S11：替换脚本中的 <CHANGE_ME_*> 占位符后由 DBA 执行，再修改 compose 中的 DB_USERNAME/DB_PASSWORD 并滚动重启
mysql -h <host> -u root -p < sql/fix-20261122-db-least-privilege.sql
```

### 4.5 其他

```bash
python3 -m unittest discover -s algo/sfp-algo -v                              # sfp-algo（E6a/E6b/E6c）
docker compose -f docker-compose.sentiment.yml -f docker-compose.sentiment.slim.yml config >/dev/null   # compose 语法
docker compose -f docker-compose.monitor.yml config >/dev/null
docker run --rm -v "$PWD/ruoyi-fastapi-frontend/bin/nginx.dockersentiment.slim.conf:/etc/nginx/conf.d/default.conf:ro" \
  --add-host sfp-backend:127.0.0.1 --add-host sfp-intel:127.0.0.1 --add-host sentiment-market-read:127.0.0.1 \
  --add-host sentiment-trade-api:127.0.0.1 --add-host sentiment-data-api:127.0.0.1 nginxinc/nginx-unprivileged:1.27-alpine nginx -t
docker run --rm --entrypoint /bin/sh sentiment-trade-api:<tag> -c 'ls /usr/share/zoneinfo/America/New_York'   # T5 冒烟
docker run --rm prom/alertmanager:v0.27.0 amtool check-config /dev/stdin < monitoring/alertmanager/alertmanager.yml
```

## 五、需人工复核的高风险改动

1. **T2a/T2b 下单幂等（trade-api service/trade.go）**：无 Idempotency-Key 时，30 秒内"同用户、同标的、同方向、同数量、同价格、同类型"的第二次下单会返回"该委托正在处理中"。若前端存在合法的快速重复下单场景，请让前端每次打开下单面板生成 UUID 作为 Idempotency-Key。下单前新增"pending 意向落库"，trade_order_intent 不可写时手动下单会被拒绝。
2. **T8 无参考价拒单**：取不到实时报价（及持仓最新价）时，限价单也会被拒绝；行情源异常期间手动下单不可用（预期的 Fail-Closed）。
3. **T4 / T3 自动交易 Fail-Closed**：账户资金、当日统计、已买集合任一读取失败即整轮不下单；unknown/pending 状态计入当日额度与去重。请核对 plat_auto_trade_decision 的 pending 行不会长期残留（FinalizeDecision 失败时会保留 pending，从而在当天继续占用额度——宁可少买）。
4. **R4 交易类任务不再重试**：auto_trade_scan / daily_list_open / position_monitor 失败直接进入死信 `sfp:job:dead:quant`，依赖下一个调度周期重新评估；请为死信配置告警。
5. **T1 用户级停机**：用户级停机键现在会阻断该用户的自动买入、每日清单开盘单以及**止损卖出**（与全局停机语义一致）。如希望用户停机时仍允许止损卖出，需要单独调整 monitor.go。
6. **S5 资讯凭据**：data-api 默认不再使用用户券商凭据抓取资讯。若线上未配置平台级 LONGBRIDGE_* 环境变量，资讯刷新将失败；过渡期可设置 `CONTENT_ALLOW_USER_CREDS=1`。
7. **S7a / S7b 凭据解密**：形如密文但解密失败的凭据现在返回空串（账户会显示"未配置"而不是把密文发给券商）；APP_ENV 为 staging、空值或拼写错误且未配置 CREDENTIAL_ENCRYPTION_KEY 时，trade-exec 将无法解密凭据。上线前确认所有环境已配置独立的 CREDENTIAL_ENCRYPTION_KEY（且与历史加密所用密钥一致）。
8. **S6 Open Token**：只有持有 ai:req:list（或管理员）的账号才能获取开放令牌，现有对接方账号可能需要补授权。
9. **S1 数据范围**：非管理员操作用户时按 sys_role.data_scope 校验；data_scope 为空按"全部"处理。请核对运维账号的角色数据范围配置，避免误拦截。
10. **S8 登录锁定**：锁定维度改为"用户名+IP"，同一 IP 的 20 次/10 分钟总量限制仍然保留；验证码失败即作废，前端需在失败后刷新验证码（若前端未自动刷新，用户需手动点击刷新）。
11. **S10 / R6 会话与缓存**：停用 / 重置密码 / 删除用户会立即踢下线；用户管理操作不再触发全局 epoch，只失效被操作用户（下游服务中该用户需重新访问 sfp-backend 刷新权限缓存，R6 的 DB 回源仍待后续实现）。
12. **R5a ReadTimeout**：Go 的 ReadTimeout 到期会取消仍在执行请求的 ctx。已按服务设置（API 120s、data-api 300s、sfp-intel 600s）；若有更长的同步请求（大回测、长导出），请调大或改为异步。
13. **T5 时区**：trade-exec 加载时区失败会直接 panic（已内嵌 tzdata，理论上不会发生）。
14. **E4e 前端端口**：基础 compose 的前端端口默认改为只绑定 127.0.0.1（tunnel overlay 本来就是如此）；如有直接通过公网 IP:12580 访问的环境，需设置 `FRONTEND_BIND_ADDR=0.0.0.0`。
15. **E7a CSP/HSTS**：强制 CSP 仅含 frame-ancestors / object-src / base-uri；完整策略为 Report-Only，请观察浏览器控制台后再收紧。HSTS（max-age=1 年，不含子域）一旦经 HTTPS 下发，浏览器在有效期内会强制 HTTPS。
16. **S4 飞书出站**：专用客户端不走 HTTP(S)_PROXY 环境代理，且拒绝解析到内网的地址；若服务器只能经代理访问外网，飞书推送会失败，需要单独放行。已保存的非飞书地址在推送时会被拒绝。
17. **S13c**：请在 sfp-backend 环境变量中配置 `PUBLIC_BASE_URL`（如 `https://sfp.luapi.top`），否则仍按请求 Host 生成上传地址（已做基础校验）。
18. **R8a**：policy 1 的 misfire 宽限从 1s 放宽到 30s，延迟 30s 内的任务会补跑一次。
19. **SQL（P3、T2e）**：改唯一键会改变 ON DUPLICATE KEY 语义（日 K 表：同一 symbol 不同 market 将成为两行），请在 staging 验证写入路径后再上生产。
20. **notify-worker R1**：主循环改为 Lua 脚本弹出（依赖 Redis 内置 cjson），请确认 Redis 未禁用 Lua 脚本。

## 六、后续步骤（大重构 / 运维类，未在本次完成）

- **A1/A2**：在 sfpshared 新建 `halt`（全局+用户级停机，一次 MGET，替换 trade-api / data-api / quant-worker 的 4 份实现）、`queue`（原子 pop+claim、cleanCtx、recover、不可重试任务）、`auth`（含 DB 回源，解决 R6）、`crypto`（KeyRing，见 docs/fix-20261122-credential-key-migration.md）子包，逐服务迁移。
- **A3**：评估启用 go.work（`cp go.work.example go.work`），同步调整 Dockerfile 与 CI。
- **A4**：拆分 trade-api platform/service.go（feishu / backtest / risk / aitrade / strategy 子包）。
- **A5/A6**：核心交易结构强类型化；compose 变体收敛；引入 golang-migrate 管理 sql/ 版本。
- **T3 对账任务**：新增 quant-worker 定时任务，扫描 plat_auto_trade_decision / trade_order_intent / quant_daily_list_item 中的 unknown、pending（>5 分钟），按 Remark=ClientOrderID 在 TodayOrders 中回查并更新为 submitted / rejected。
- **T6**：按交易所本地交易日窗口（UTC 起点）+ market 统计日内额度，并统一 create_time 的时区语义。
- **T7**：港股每手股数接入长桥 static_info.lot_size 并缓存。
- **T9**：金额 / 价格全链路改用 shopspring/decimal（trade-exec 已依赖）。
- **T10**：tradePool 复用 TradeContext。
- **R6**：下游服务缓存缺失 / epoch 不一致时 DB 回源；epoch 改为按用户版本号。
- **E3b**：在 trade-api / quant-worker 增加 sfp_orders_total{result=submitted/rejected/unknown}、sfp_trade_halt{scope}、sfp_job_dead_letters 等业务指标及告警；scheduler 暴露 misfireSkipped。
- **E4c/E4d**：Redis 拆分实例、改为配置文件注入密码。
- **S11/E5**：执行最小权限账号切换与密钥轮换（scripts/fix-20261122-rotate-secrets.sh）。
- **S7c**：执行凭据密文 v2+kid 迁移。
- **Q1/Q3/Q4/Q5b-d、P4a/P4b/P5/P9**：见逐条表中的方案说明。

---

## 七、深度优化补充（2026-11-22 第二轮）

在第一轮修复基础上继续完成以下核心加固、架构收敛与依赖治理工作：

### 7.1 交易链路可靠性与跨服务一致性（T1–T4 / T6 / T7 / T10 / R6）

1. **T6 北京自然日 UTC 起点对齐**：`services/trade-exec/session.go` 新增 `BeijingDayStartTimeUTC` / `BeijingDayStartUTC`，`workers/quant-worker/internal/jobs/repo.go`（`TodayStats`）与 `services/trade-api/internal/platform/repo.go`（`TodayBought`）统一使用 `BeijingDayStartUTC()` 配合 `UPPER(side) = 'BUY'` 及 `status IN ('submitted','filled','pending','unknown')`；并替换字节截断为 UTF-8 符文截断。
2. **T2/T3 用户级交易锁、pending 预写与 `reconcile_unknown_orders` 对账**：
   - `workers/quant-worker/internal/jobs/lock.go` 实现带 1/3 TTL 续期与 3s 有界 Lua CAS 解锁的用户交易锁，接入 `autoscan.go`、`dailylist.go`（按用户分组加锁）与 `monitor.go`。
   - `monitor.go` 预写 `pending` 决策记录、带 `context.WithoutCancel` 收口并在 `unknown` 时记录 `cid=`；`dailylist.go` 透传 `"unknown": res.Unknown`。
   - 新增全链路对账任务 `reconcile_unknown_orders`（`sfpshared/jobspec`、`quant-worker/internal/jobs/reconcile.go`、`handler/handler.go`、`sfp-scheduler/internal/jobs/catalog.go`、`sfp-backend/internal/analysis/catalog.go`、`sfp-backend/internal/store/platform.go`、`sql/fix-20261122-reconcile-job.sql`），扫描 `plat_auto_trade_decision`、`quant_daily_list_item`、`trade_order_intent` 中超时 `unknown` / `pending` 记录并对照券商 `TodayOrders`（`Remark=ClientOrderID`）闭环更新为 `submitted` / `rejected`。
3. **trade-api / data-api 交易平权与 SSRF 防护**：
   - `trade-api/internal/service/trade.go` 修复 `metrics` 依赖引用、增加 3s 锁释放与 `tradeexec.HaltUserIDFromContext` 兜底；`trade-api/internal/autoscan/run.go` 移除 `SELL` 的 `min_confidence` 门控、券商查询 Fail-Closed、`pending` 预写、`DefaultMaxDailyOrders` 对齐及 `unknown` 状态更新。
   - `data-api/internal/handlers/native_routes.go` 对预提交读取失败恢复为 `queued`、统一 `DefaultMaxDailyOrders` 与 `WithHaltUserID`、在 `runPositionMonitorWithStore` 实现 `TodayOrders` Fail-Closed 与 4h Redis 止损冷却（仅明确拒单才缩短至 1m）。
   - `data-api/internal/store/content.go` 接入禁止私网/回环/CGNAT/Metadata IP 与无代理的 `safeContentHTTPClient`（SSRF 防护）及符文安全截断。
4. **T10 HTTP TradeContext 连接池化**：`services/trade-exec/trade_pool.go` 新增按凭据签名隔离的 `tradePool`（10 分钟空闲回收 + 凭据轮换剔除 + `CloseTradeSessions()` 优雅关闭），替换 `sdk.go` 与 `quotes.go`（`RealtimeQuotes`）中按请求新建 HTTP 客户端的开销，并在 `trade-api`、`data-api`、`quant-worker` 退出阶段注册回收。
5. **T7 港股真实每手股数（`static_info.lot_size`）缓存**：`services/trade-exec/lot_cache.go` 与 `sizing.go` 新增 `LotSizer` 可选接口、`ResolveLotSize`、`BuyQuantityWithLot`、`SizeDailyListOrderWithLot` 与 24h 有界缓存（上限 4096 项），`SDKBroker.LotSize` 与 `GetQuoteSnapshot` 自动填充真实 `lot_size`（缺失/错误安全回退 `LotForMarket`），并在 `trade-api`、`data-api`、`quant-worker` 四条自动下单路径全部接入。

### 7.2 队列、调度、权限安全与可观测性

1. **R1/R3/R8 队列与调度器加固**：`quant-worker` / `market-worker` 队列在退避等待后新建 5s `WithoutCancel` 上下文重推，关键协程加 panic 恢复；`notify-worker` 的 `redeferScript` 同步 `HDEL ClaimsKey`；三类 worker 暴露 `DeadLetterDepth`（`sfp_job_dead_letters`）。`sfp-scheduler/internal/scheduler/engine.go` 为订阅/锁续期/触发加上 panic 恢复，`Sync` 异步单飞化（15s 超时 + `syncWG.Wait()`），并暴露 `MisfireSkipped()`（`sfp_scheduler_misfire_total`）。
2. **RBAC / 会话 / 恒定时间校验**：
   - `sfp-backend` 补充 `role_key='admin'` 与 `guardRoleManage` 提权拦截、`ListUsers`/`UserGet` 数据范围约束、`Logout` JWT 算法校验 + `subtle.ConstantTimeCompare`，`/ws/jobs` 增加 60s 定期重鉴权与 30s ping / 75s pong。
   - 下游 `trade-api`、`market-read`、`sfp-intel` 以及 `sfp-backend` 鉴权路径统一采用 `subtle.ConstantTimeCompare` 校验 Redis 会话 token。
3. **sfp-intel 安全与新闻列表性能（P4a/P4b）**：`ValidateModelBaseURL` 阻断 link-local/metadata；请求体限制 1 MiB、`ChatConsultant` 降级历史注入角色、symbol/market 正则校验、每用户每分钟 30 次 LLM 限流；`ListNews` 实现并行 `COUNT(*)`、`summaryOnly=1`/`withContent=0`（240 字符摘要）与 `BeforeID`/`NewsID` 游标分页（单页上限 200）。
4. **监控指标、告警、前端与 Compose**：`sfpshared/metrics` 新增有界标签计数器；`monitoring/prometheus/alerts.yml` 新增死信/误触/拒单率/停机等 5 条业务告警；nginx 补齐 `= /index.html` 与 `/static/` 安全头及 300s `/ai/` 超时；前端统一 `passwordPolicy.js`（与 S9a 对齐）及 `Idempotency-Key` UUID，修正 `passwordPolicy.test.js` 为原生 `node:test` 并纳入 `npm run test`；`docker-compose.sentiment.yml` 消除硬编码 `root` 用户名并补齐 `CREDENTIAL_ENCRYPTION_KEY` / `PUBLIC_BASE_URL`。

### 7.3 架构收敛、模块拆分与 S12 依赖升级

1. **共享停机与密钥环（`sfpshared/halt` & `sfpshared/crypto`）**：新增零外部依赖的 `services/sfpshared/halt`（迁移 `trade-api`、`data-api`、`quant-worker`），升级 `sfpshared/crypto` 与 `trade-exec/crypto.go` 支持 `KeyRing`（`v2:<kid>:<token>`）；将原 `trade-api/internal/platform/service.go`（1410 行）拆分为 `service.go`、`service_backtest.go`、`service_strategy.go`、`service_ai_feishu.go`。
2. **S12 依赖漏洞清零**：升级全部受影响 Go 模块中的 `golang-jwt/jwt/v5@v5.2.2`、`go-redis/v9@v9.7.3`、`x/crypto@v0.35.0` 以及 `trade-exec` / `trade-api` / `quant-worker` 中的 `gorilla/websocket@v1.5.3`（解决 `GO-2026-6278`），并保持 `go 1.24` 与 Dockerfile sibling 构建契约不变；`govulncheck` 现已确认全部第三方依赖零调用级 CVE，仅余标准库通报（待 CI 与运行镜像 Go 小版本升级）。

### 7.4 仍待运维或更大重构的事项（未改动线上环境）

- **S11/E5 生产切换与轮换**：需由 DBA 在低峰期执行 `sql/` 下新增脚本（含 `fix-20261122-reconcile-job.sql`），完成 `.env` 密钥轮换、`v2:<kid>` 凭据重加密与最小权限库账号切换。
- **E4c/E4d Redis 拆分与 `redis.conf` 注入**：涉及线上 Redis 重启与数据迁移，保持现有拓扑等待维护窗口实施。
- **R6 下游 DB 回源**：已收敛单用户失效范围并统一恒定时间令牌比对，下游独立 DB 回源需引入共享数据库连接或内部 gRPC/HTTP 校验端点，留待独立迭代。
- **CI `govulncheck` `continue-on-error` 移除**：待 CI workflow 中 `go-version` 与基础镜像升级到包含标准库安全修复的 Go 版本后移除。


---

## 八、第二轮大重构与本机 Docker 全栈部署验证

> 本节记录 `大重构 + 本机 Docker 部署测试` 阶段完成的跨服务架构收敛、量化/交易重构、实机联调修复以及验证实况。

### 8.1 完成的架构与业务大重构

1. **R6 / A1 / A2 / E3c —— 统一共享 `sfpshared/rbac`、`sfpshared/logx` 与 `X-Request-ID` 链路**：
   - 新增 [services/sfpshared/rbac/rbac.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/sfpshared/rbac/rbac.go) 与 [rbac_test.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/sfpshared/rbac/rbac_test.go)（零外部依赖：`LoadPermissions` 优先读取 Redis `current_user:<uid>` + `current_user_epoch`，缓存缺失/epoch 失配时透明回退查询 MySQL RBAC 表 `sys_user` / `sys_role` / `sys_menu` 并自动回填缓存，DB 故障返回 `ErrUserLoadFailed` 供中间件返回 `500` 而非误踢 `401`）。
   - 重构 `trade-api`、`market-read`、`sfp-intel` 的鉴权器（`NewWithDB`）与中间件，在主入口装配 MySQL DB 回退能力。
   - 新增 [services/sfpshared/logx/logx.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/sfpshared/logx/logx.go) 与 [logx_test.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/sfpshared/logx/logx_test.go)，并在 [services/sfpshared/metrics/metrics.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/sfpshared/metrics/metrics.go) 注入/透传 `X-Request-ID` 与 JSON 日志。
2. **T10 / T7 / T9 —— 交易执行层会话池化、港股真实整手缓存与 Decimal 精确计算**：
   - [services/trade-exec/trade_pool.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/trade-exec/trade_pool.go) 实现交易上下文/HTTP 客户端连接池与优雅停机清理 `CloseTradeSessions()`，接入 `trade-api`、`data-api`、`quant-worker`。
   - [services/trade-exec/lot_cache.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/trade-exec/lot_cache.go) 实现 `LotSize` 缓存与 `ResolveLotSize`，通过 `BuyQuantityWithLot`、`SizeDailyListOrderWithLot` 消除港股固定手数假设。
   - 新增 [services/trade-exec/decmath.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/trade-exec/decmath.go)，将 [fx.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/trade-exec/fx.go)、[guard.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/trade-exec/guard.go)、[sizing.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/trade-exec/sizing.go)、[format.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/trade-exec/format.go) 的金额/风控上限计算切换为 `shopspring/decimal`。
3. **P5 —— Redis 活跃任务 Hash 索引与慢车道索引**：
   - [services/sfpshared/jobspec/jobspec.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/sfpshared/jobspec/jobspec.go) 新增 `ActiveIndexKey`、`SlowIndexKey`、`SlowLLMJobTypes`；全量入队器（`sfp-backend`、`sfp-scheduler`、`sfp-intel`、`data-api`）同步写入索引（48h TTL），三大 Worker 完成/死信时 `HDel` 清理，`sfp-scheduler` `isJobIDActiveInQueues` 与 `notify-worker` `promoteOnce` 优先走 `O(1)` / `O(k)` 哈希索引（前 200 条列表扫描仅作兼容兜底）。
4. **A5 —— `trade-api/internal/platform` 强类型领域 DTO 收敛**：
   - 新增 [services/trade-api/internal/platform/types.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/trade-api/internal/platform/types.go)（`BacktestRunResult`、`BacktestSummaryView`、`BacktestDetailView`、`PortfolioMetrics`、`RiskTearsheetResult`、`StrategyProfileView`、`RiskRuleView`、`EvaluateRiskResult`、`FeishuConfigView`、`FeishuTestResult`），重构 [service_backtest.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/trade-api/internal/platform/service_backtest.go)、[service_strategy.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/trade-api/internal/platform/service_strategy.go)、[service_ai_feishu.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/trade-api/internal/platform/service_ai_feishu.go) 与 [handlers/platform.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/trade-api/internal/handlers/platform.go)。
5. **Q1 / Q3 / Q4 / Q5b–d —— 时点成分股快照、指标预热门禁与回测增强**：
   - 新增 [sql/fix-20261122-universe-snapshot.sql](file:///Users/lusd/工程/smart/smart-finance-platform/sql/fix-20261122-universe-snapshot.sql) 与 [workers/quant-worker/internal/store/universe_snapshot.go](file:///Users/lusd/工程/smart/smart-finance-platform/workers/quant-worker/internal/store/universe_snapshot.go)，供因子扫描保存日快照、因子 QC 回溯历史标的池。
   - [services/quantfactor/metrics.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/quantfactor/metrics.go) 新增 `Has`、`GetStrict`、`WarmupValid` 严格区分零值与样本未预热；[services/trade-api/internal/backtest/engine.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/trade-api/internal/backtest/engine.go) 新增 `SimOptions`（`LotSize` / `LimitMovePct` / `RiskFreeRate` / `ShortSampleMinDays`）与 `SimulateLongOnlyWithOptions`。
6. **前端 0-Warning 清零与依赖安全**：
   - `ruoyi-fastapi-frontend` 清零全部 ESLint 告警并将 `package.json` `lint` 改为 `--max-warnings 0`，`heat/index.vue` 移除 `v-html` 改为结构化文本渲染；`passwordPolicy.test.js` 迁移到 `node:test`。
   - `trade-exec` / `trade-api` / `quant-worker` 升级 `gorilla/websocket@v1.5.3`（保持 `go 1.24.0`）。

### 8.2 本机 Docker 部署过程中发现并修复的集群选主故障

- **问题现象**：本机 `docker compose -f docker-compose.sentiment.yml up -d` 启动新镜像后，`sfp-scheduler` 持续输出 `waiting for scheduler lock (another instance holds it)`，而 `sfp_cluster_leader` 中的 `holder_id` 仍是两天前已退出容器 ID，`epoch` 却不断自增且 `lease_until` 持续被延后 60 秒。
- **根因**：[services/sfpshared/leader/leader.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/sfpshared/leader/leader.go) 原 `TryAcquire` 使用单条 `INSERT ... ON DUPLICATE KEY UPDATE`，在同一条 `UPDATE` 中第 2 个赋值修改了 `lease_until = VALUES(lease_until)`，导致紧随其后的第 3 个赋值 `holder_id = IF(holder_id = VALUES(holder_id) OR lease_until <= UTC_TIMESTAMP(), ...)` 读取到已被写为未来时间的新 `lease_until`，从而 `holder_id` 永远无法接管过期租约。
- **修复**：改写 `TryAcquire` 为 `INSERT IGNORE` + 两条不依赖 `SET` 求值顺序的单表主键 `UPDATE`（先按 `holder_id = ?` 续租，未命中时再以 `holder_id <> ? AND lease_until <= UTC_TIMESTAMP()` 原子递增 `epoch` 并接管 `holder_id`），重建部署后新 `sfp-scheduler` 立即完成租约接管并成为主节点（`epoch = 4`，`sfp_scheduler_leader = 1`）。

### 8.3 验证与本机 Docker 实测结果

1. **全量 Go 测试（最终代码后运行）**：13 个模块（`sfpshared`, `quantfactor`, `klineread`, `trade-exec`, `sfp-backend`, `sfp-intel`, `market-read`, `data-api`, `trade-api`, `sfp-scheduler`, `market-worker`, `quant-worker`, `notify-worker`）全部通过 `gofmt` 检查、`go vet ./...`、`go build ./...` 与 `go test -count=1 -race ./...`。
2. **前端与 Python 算法单测**：
   - `ruoyi-fastapi-frontend`：`npm run test` **63 / 63** 通过，`npx eslint src --ext .js,.vue --max-warnings 0` **0 错误 0 警告**，`npm run build:prod` 成功（13.17s）。
   - `algo/sfp-algo`：`python3 -m unittest discover -s algo/sfp-algo -v` **29 / 29** 通过。
3. **本机 MySQL (`sentiment-mysql` / `sentiment-ai`) 安全迁移**：
   - 在保留存量数据前提下幂等执行并校验了 `fix-20261122-sys-user-status.sql`、`fix-20261122-trade-order-intent-uk.sql`、`fix-20261122-auto-trade-decision-index.sql`、`fix-20261122-chat-tables.sql`、`fix-20261122-reconcile-job.sql`、`fix-20261122-universe-snapshot.sql`、`fix-20261122-market-price-daily-uk.sql`（`quant_universe_snapshot` 建表与 `job_id=124` 注册均生效）。
4. **本机 Docker Compose 全栈实测（`docker-compose.sentiment.yml`，13 容器全部 Up / Healthy）**：
   - Nginx (`127.0.0.1:12580`) 安全响应头（`CSP`、`Permissions-Policy`、`X-Content-Type-Options`、`Cache-Control`）、`/docker-api/internal/*` 封禁（403）与 `captchaImage`（200）正常；各服务 `/health`、`/readyz`、`/metrics` 均正常暴露指标与 `X-Request-Id` 回传。
   - **R6 DB 回退实测**：删除 Redis DB 2 的 `current_user:1` 后，经 Nginx 调用 `trade-api`、 `market-read`、`sfp-intel`、`data-api` 均返回 HTTP 200 / `code=200` 并自动在 Redis 回填 `current_user:1`；非法 JWT 在全部 4 个下游服务均返回 `code=401`。
   - **A5 / P10 / WebSocket / 调度闭环**：`strategy-profiles`、`feishu/config`、`halt`、`backtest/list`、`dashboard/summary`、`news/list?summaryOnly=1` 均返回 200；`/docker-api/ws/jobs` 与 `/docker-api/ws/market/quotes` 均完成 `HTTP/1.1 101 Switching Protocols`；`sfp-scheduler` 于 `13:50:00Z` 准点入队包含 `jobId=124` (`reconcile_unknown_orders`) 在内的 4 个任务并由 `sfp-quant-worker` 消费完成，`sfp:job:active_idx:{market,quant,llm}` 与 `sfp:job:slow_idx:llm` 长度均已清洁归 `0`。

---

## 九、2026-11-23 三阶段全量收敛优化与结构治理实录

> 本节记录按一、二、三阶段推进完成的前端按需引入、Worker/调度高可用、全量 Lint 清零、统一错误脱敏与限流、Go 1.26/Node 22/Action SHA 安全基线、超大文件拆分与无测试包补测、Compose/Redis/算法收敛以及数据库/交易日历升级。

### 9.1 第一阶段（立即止血与高可用）

1. **T1.1 前端 ECharts 按需引入**：将 `ruoyi-fastapi-frontend/src/app/components/KlineChart.vue` 的全量 `import * as echarts from 'echarts'` 收敛为 `@/utils/echarts` 按需注册导出，`echarts` 产物体积由 `1,244.46 kB` 降至 `917.55 kB`（gzip `291.17 kB`）。
2. **T1.2 永久性任务错误不重试不进死信**：[services/sfpshared/jobspec/jobspec.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/sfpshared/jobspec/jobspec.go) 新增 `Permanent` / `IsPermanent`，`market-worker`、`quant-worker`、`notify-worker` 在遇到缺失 AI 配置或未知任务类型时直接终结而不再无意义重试或污染 DLQ（附 3 类队列回归单测）。
3. **T1.3 调度器租约防脑裂栅栏**：[services/sfp-scheduler/internal/scheduler/engine.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/sfp-scheduler/internal/scheduler/engine.go) 记录 `lastRenewNano`，在触发扫描 `fireDue` 发现距上次续租超过 `LockTTL/2` 时同步复核 `renewLock` 并在失锁时立即降级放弃入队（附 `TestEngineLeaseFenceBlocksStaleDispatchAndDemotes`）。

### 9.2 第二阶段（静态门禁、安全加固与工具链升级）

1. **T2.1 存量 Lint 46 项 + v2 18 项清零与 CI 全阻断**：清零 8 个 Go 模块中的全部 46 条 `golangci-lint v1.64.8` 存量告警；配合 Go 1.26 将 `.golangci.yml` 升级至 v2 格式、CI 升级为 `golangci-lint-action@v9` + `v2.9.0`，清零 18 条 `staticcheck` 规则告警，并移除 `.github/workflows/ci.yml` 的 `only-new-issues: true`。
2. **T2.2 统一脱敏错误返回与高频高成本接口限流**：新增 [services/sfpshared/httpx/httpx.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/sfpshared/httpx/httpx.go)（`PublicErrorMsg`、`AllowFixedWindow`、`FixedWindowLuaScript`、`MemoryWindowCounter`）；覆盖 `trade-api`、`market-read`、`data-api`、`sfp-backend`、`sfp-intel` 消除原始 `err.Error()` 透传；为 `BacktestRun`/`SubmitAiBatch`（10 次/分钟/用户）与 `data-api` 任务投递/`StockPickMoodRefresh`（20 次/分钟/用户或 IP）接入原子固定窗口限流（含 `ratelimit_test.go` 单测）。
3. **T2.3 严格凭据加密收口**：`sfpshared/crypto` 新增 `EncryptCredentialStrictForEnv` 并与 `sfp-intel/internal/crypto`（`AppEnv` 默认 `"prod"`）、`market-worker/internal/heatsnap` 统一收口到 `KeyRing.DecryptOrRaw`。
4. **T2.4 基础镜像 Go 1.26、Node 22 与 Action SHA 锁定**：全部 10 份 Go `Dockerfile*` 升级至 `golang:1.26-alpine`，前端 `Dockerfile` 升级至 `node:22-alpine`；`.github/workflows/ci.yml` 升级 `go-version: "1.26"` / `node-version: "22"`、将全部 Actions `uses:` 固定至 40 位 verified commit SHA，并移除 `govulncheck` 的 `continue-on-error: true`（13 模块全量 `govulncheck` 零漏洞通过）。

### 9.3 第三阶段（架构拆分、测试覆盖、运维与核心算法/SQL 优化）

1. **T3.1 超大 Go 文件拆分与无测试包补测**：
   - 将全部 8 个 >800 行 Go 源码按内聚职责拆分为同包多文件（[research_reanalyze.go](file:///Users/lusd/工程/smart/smart-finance-platform/workers/notify-worker/internal/jobs/research_reanalyze.go)、[repo.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/trade-api/internal/platform/repo.go)、[engine.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/sfp-scheduler/internal/scheduler/engine.go)、[split_adjust.go](file:///Users/lusd/工程/smart/smart-finance-platform/workers/market-worker/internal/store/split_adjust.go)、[native_routes.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/data-api/internal/handlers/native_routes.go)、[qc.go](file:///Users/lusd/工程/smart/smart-finance-platform/workers/quant-worker/internal/factorqc/qc.go)、[opensync/service.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/sfp-backend/internal/opensync/service.go)、[learner.go](file:///Users/lusd/工程/smart/smart-finance-platform/workers/notify-worker/internal/jobs/learner.go)），其中被拆分的 8 处核心实现均控制在 ≤615 行（全仓非测试 Go 文件最大为 `sfp-intel/internal/store/sentiment.go` 762 行）。
   - 补齐 `sfpshared/{leader,metrics}`、`sfp-backend/internal/{middleware,jobqueue}`、`sfp-intel/internal/{auth,middleware,queue,store}`、`market-read/internal/{auth,middleware}`、`trade-api/internal/{auth,middleware,repo}` 单元测试。
2. **T3.2 Compose 归档、危险脚本清理、`algo.py` 收窄与 Redis 密钥注入加固**：
   - 5 个主机/历史 compose overlay 归档至 `deploy/legacy-compose/`；删除危险任意 SQL 脚本 `algo/sfp-algo/sq.py` 并更新 `fix-20261122-db-least-privilege.sql` 注释；收窄 `algo/sfp-algo/algo.py` 9 处宽泛 `except Exception`（保留事务回滚再抛出与顶层任务隔离）。
   - `docker-compose.sentiment.yml` 与 `docker-compose.sentiment.slim.yml` 的 `ruoyi-redis` 改用 `umask 077` 运行时生成 `/tmp/redis.conf` + 健康检查 `REDISCLI_AUTH` 环境变量，消除 CLI `--requirepass` 暴露；默认拓扑保持单实例 `noeviction` + TTL 有界缓存键设计以优先保障队列/锁/会话零驱逐。
3. **T3.3 批量 QC Upsert、按交易所交易日统计、数据库节假日与 ngram 全文检索**：
   - **P7**：`workers/quant-worker/internal/store/qc.go` `persistQCWithDB` 改为每 50 条批量的 `INSERT ... ON DUPLICATE KEY UPDATE`，消除 N+1 往返查询。
   - **T6**：`services/trade-exec/session.go` 新增 `ExchangeLocation`、`ExchangeDayStartTimeUTC`、`ExchangeTradingDayStartUTC`、`TodayDecisionWindowUTCArgs`，`trade-api` 与 `quant-worker` 的 `TodayStats` / `TodayBought` 按 US（美东）/ HK（香港）/ CN（上海）各自交易所自然日 UTC 起点过滤，保留索引范围前缀扫描并兼容既有测试。
   - **T13**：新增 [sql/fix-20261123-market-holiday.sql](file:///Users/lusd/工程/smart/smart-finance-platform/sql/fix-20261123-market-holiday.sql) 创建 `market_holiday` 表并预置 2025–2027 年 130 条休市日历，`trade-exec` 新增并发安全的 `SyncHolidaysFromDB` / `MergeMarketHolidays` 并在 `trade-api`、`quant-worker` 启动时同步加载。
   - **P4a/P4b**：新增 [sql/fix-20261123-sentiment-fulltext.sql](file:///Users/lusd/工程/smart/smart-finance-platform/sql/fix-20261123-sentiment-fulltext.sql) 创建 `idx_sentiment_news_ft_title (title) WITH PARSER ngram`；`sfp-intel` `ListNews` 在 `>= 2` 字符查询启用 `MATCH(title) AGAINST(... IN BOOLEAN MODE)`（缺索引 1191 自动降级 `LIKE`），`BeforeID > 0` 游标分页跳过冗余 `COUNT(*)`。

### 9.4 追加安全审计与可靠性加固（依赖/基础镜像/HTTP/游标）

1. **前端生产依赖漏洞清零（高危/中危清零）与 CI 门禁**：
   - 将 [ruoyi-fastapi-frontend/package.json](file:///Users/lusd/工程/smart/smart-finance-platform/ruoyi-fastapi-frontend/package.json) 中的直接受影响包升级至修复版本：`axios@1.21.1`、`js-cookie@3.0.8`、`vue@3.5.46`、`mermaid@11.17.2`、`uuid@13.0.2`、`echarts@6.1.0`、`katex@0.19.1`、`vite@6.4.6`，并通过 `npm audit fix` 收敛传递依赖（`dompurify@3.5.0`、`follow-redirects@1.16.3` 等）；`npm audit --omit=dev --audit-level=moderate` 与 `--audit-level=high` 均 0 漏洞通过（仅 `mermaid` 嵌套低危 `katex` 保留待其上游 12.x 主版本适配）。
   - 在 [.github/workflows/ci.yml](file:///Users/lusd/工程/smart/smart-finance-platform/.github/workflows/ci.yml) `frontend-build` 作业新增 `npm audit --omit=dev --audit-level=high` 阻断门禁。
2. **容器基础镜像与 Python 时区数据更新**：
   - 全部 10 份 Go 运行阶段镜像（9 个服务/Worker 的 `Dockerfile` 与 `services/market-read/Dockerfile.instabox`）由已停止维护的 `alpine:3.20` 升级至 `alpine:3.24`（与构建阶段 `golang:1.26-alpine` 3.24.4 对齐）；
   - 前端镜像 [ruoyi-fastapi-frontend/Dockerfile](file:///Users/lusd/工程/smart/smart-finance-platform/ruoyi-fastapi-frontend/Dockerfile) 运行阶段由 `nginxinc/nginx-unprivileged:1.27-alpine` 升级至 `1.30-alpine`（nginx `1.30.6` / Alpine `3.24.2`）；
   - 算法容器 [algo/sfp-algo/Dockerfile](file:///Users/lusd/工程/smart/smart-finance-platform/algo/sfp-algo/Dockerfile) 将 `tzdata==2024.2` 升级至 `tzdata==2026.6`。
3. **全局请求体上限、专用 LLM HTTP 客户端与定时器收敛**：
   - 在 [services/sfpshared/httpx/body_limit.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/sfpshared/httpx/body_limit.go) 新增 `LimitRequestBody` 中间件（普通 JSON/API 统一 `2 MiB`，`sfp-backend` 保留 `/common/upload` `20 MiB` 与 `/open/sync/` `4 MiB` 并绕过 `Upgrade: websocket` 握手），接入 `sfp-backend`、`data-api`、`trade-api`、`sfp-intel`、`market-read` 五大 HTTP 网关；
   - 新增 `httpx.NewLLMHTTPClient`（显式配置 `DialContext`/`TLSHandshakeTimeout`/`ResponseHeaderTimeout`/`IdleConnTimeout`），消除 `research_reanalyze_llm.go` 与 `heatsnap/analysis.go` 对 `http.DefaultClient` 的依赖并统一 `sfp-intel`/`notify-worker` LLM 客户端配置；
   - 新增 [services/sfpshared/ctxutil/sleep.go](file:///Users/lusd/工程/smart/smart-finance-platform/services/sfpshared/ctxutil/sleep.go)（基于 `time.NewTimer` + `defer t.Stop()`），替换轮询/退避路径全部 9 处非测试 `time.After`。
4. **数据库 `rows.Err()` 校验与长链路游标释放**：
   - 补齐 `opensync`、`trade-api/platform/repo.go`、`data-api/store/stock_pick.go`、`sfp-intel/store/{chat,sentiment}.go`、`notify-worker`、`market-worker` 等关键查询迭代后的 `rows.Err()` 错误检查；
   - 修复 `notify-worker` `runWatchlistHourly` 与 `feishu.RunFeishuPush` 在迭代 `*sql.Rows` 期间执行耗时 AI / Webhook 外呼占住数据库连接的问题，改为先完整读取并关闭游标再执行外呼。

