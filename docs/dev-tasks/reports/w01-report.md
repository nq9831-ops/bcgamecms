# W01 完成报告 · 网关与统一 API 层

分支：`feat/w01-gateway`（基于 `origin/main` @ e02eb32）
Worktree：`/Users/hc/Documents/bcgame-w01`

## 1. 交付清单

### 1.1 新增包 `internal/api`（HTTP 公共件）

| 文件 | 内容 |
| --- | --- |
| `response.go` | 统一包络：成功 `{"data":...,"meta":{request_id,server_time[,…]}}`；错误严格三字段 `{code,message,request_id}`（任务书口径，覆盖 09 嵌套形式）；错误码常量与 `APIError` |
| `identity.go` | 认证后 `Identity{TenantID,UserID}` 的 context 携带/读取 |
| `middleware.go` | 请求 ID（校验客户端 `X-Request-Id`，不合法则生成 ULID，回写响应头）、结构化访问日志（不含 query/body/PII）、panic 恢复（未写响应时给 500 包络，已写响应不重复写）、`ClientIP` |
| `ratelimit.go` | 进程内令牌桶：tenant/user/IP 三维度独立限流，惰性补充、burst 上限、429 带 `Retry-After` 与 `X-RateLimit-*`；空闲桶周期清理 |
| `pagination.go` | `cursor/limit` 解析：默认 100、上限 500、游标 ≤128 字符 |

### 1.2 新增包 `internal/gateway`（/v1 聚合层）

| 文件 | 内容 |
| --- | --- |
| `config.go` | `Config{DefaultTenant,DefaultCurrency,RateLimits}`、`DefaultConfig()`（L1 默认：tenant 200/s、user 20/s、IP 100/s）、`RateLimitsFromEnv`（`GATEWAY_RATE_{TENANT,USER,IP}_{PER_SECOND,BURST}`，06 L2 覆盖） |
| `stores.go` | 只读读模型（`SessionStore`/`UserStore`/`WalletStore`/`RoundStore`/`BetStore`/`WithdrawalStore`）与会话解析（SHA-256 → `sessions.refresh_hash` + 用户状态） |
| `authn.go` | Bearer 鉴权中间件：无/错 token → 401 `UNAUTHENTICATED`；非激活用户 → 403 `FORBIDDEN` |
| `errors.go` | 领域错误 → HTTP 状态/错误码白名单映射（金额不符、余额不足、轮次未开、收款人未验证等）；未知错误隐藏为 500（不泄漏 SQL） |
| `handlers_auth.go` | 注册/登录/`/v1/me`；注册后尽力初始化主钱包（失败不阻塞注册） |
| `handlers_money.go` | 钱包列表、充值下单、充值回调、提现下单/查询；下单强制 `Idempotency-Key` |
| `handlers_game.go` | 当前轮次、轮次分页、下注（校验必填项与 odds）、注单查询、结算查询（未结算 404） |
| `server.go` | `Options`/`NewServer` 依赖校验、路由注册（见 1.3）、`/healthz`、`/readyz`（2s 超时探测全部 PG 池）、JSON 404/405 兜底、公开路由白名单 `PublicRoutes` |
| `helpers_test.go` | 测试环境：独占 `gw_auth/gw_ledger/gw_deposit/gw_withdraw/gw_game` schema，连库失败即 `Fatalf`（不 skip），显式迁移文件列表 |
| `server_test.go` | 全链路/回调/提现/鉴权/包络/分页校验/readyz 测试 |
| `ratelimit_config_test.go` | 限流 N+1 → 429、默认配置合法、env 覆盖与非法值 |

### 1.3 接口清单（新增，前缀 `/v1`）

| 方法/路径 | 鉴权 | 说明 |
| --- | --- | --- |
| `POST /v1/auth/register` | 公开 | 201 `{user_id}`；重复用户名 409 `USERNAME_TAKEN` |
| `POST /v1/auth/login` | 公开 | 200 `{access_token,token_type,expires_in,user}` |
| `GET /v1/me` | Bearer | 用户资料 |
| `GET /v1/wallets` | Bearer | 四桶余额列表（整数 minor） |
| `POST /v1/deposits` | Bearer | 201 充值单；缺 `Idempotency-Key` → 400 |
| `POST /v1/deposits/callback` | 公开 | 通道回调，成功 200 `{"status":"ok"}` |
| `POST /v1/withdrawals` | Bearer | 201 提现单；缺 `Idempotency-Key` → 400 |
| `GET /v1/withdrawals/{id}` | Bearer | 仅本人可见（他人 404） |
| `GET /v1/tables/{id}/rounds/current` | Bearer | 最新轮次 |
| `GET /v1/tables/{id}/rounds` | Bearer | 分页 `cursor/limit`（新→旧，游标为 `round_no`） |
| `POST /v1/bets` | Bearer | 201 下注；`Idempotency-Key` 必填，重放同 id |
| `GET /v1/bets/{id}` | Bearer | 注单（含 `settled`） |
| `GET /v1/bets/{id}/settlement` | Bearer | 结算意图；未结算 404 |
| `GET /healthz` | 公开 | 存活 |
| `GET /readyz` | 公开 | 就绪（PG 探测，失败 503） |

### 1.4 `cmd/gateway`

- `main.go` 重写：`CONFIG_FILE`（默认 `config.json`，复用冻结的 `internal/config`）→ 5 个领域 PG 池（`AUTH/LEDGER/DEPOSIT/WITHDRAW/GAME_DATABASE_URL`，默认指向本地测试库并带各自 `search_path`，ledger 与既有命令一致走默认 schema）→ 组装 Store/Options → `net.Listen` + 带超时的 `http.Server` → `signal.NotifyContext` 优雅关闭（10s 排水）。
- `main_test.go`：env 解析（默认/覆盖/非法值）、DSN 解析、HTTP 超时、配置文件加载、真实 listener 下 `run` 取消退出，均不依赖数据库、不 skip。

### 1.5 迁移

无新增迁移；网关不拥有数据，只读写各域既有表（只读查询在新包内，未改任何领域包）。

### 1.6 测试名清单

- `cmd/gateway`：`TestGatewayConfigFromEnvDefaults`、`TestGatewayConfigFromEnvOverrides`、`TestGatewayConfigFromEnvInvalidLimit`、`TestDatabasesFromEnvDefaultsAndOverrides`、`TestNewHTTPServerCarriesHandlerAndTimeouts`、`TestLoadServiceConfig`、`TestRunServesUntilContextCancel`
- `internal/gateway`：`TestFullChainAuthBetBalance`、`TestDepositOrderAndCallback`、`TestWithdrawCreateAndQuery`、`TestPrivateRoutesRequireAuthentication`、`TestErrorEnvelopeConsistency`、`TestRoundsPaginationValidation`、`TestReadyzProbesPostgres`、`TestRateLimitRejectsNthPlusOne`、`TestDefaultConfigIsValid`、`TestRateLimitsFromEnv`
- `internal/api`：`TestWriteErrorEnvelopeHasFixedFields`、`TestWriteErrorGeneratesRequestIDWhenAbsent`、`TestWriteDataEnvelope`、`TestWritePageEnvelope`、`TestWriteAPIError`、`TestWriteAPIErrorHidesUnknownErrors`、`TestRequestIDMiddlewareGeneratesAndPropagates`、`TestRequestIDMiddlewareKeepsValidClientID`、`TestRequestIDMiddlewareReplacesMalformedClientID`、`TestRecoverMiddlewareWritesEnvelope`、`TestRecoverMiddlewareKeepsWrittenResponse`、`TestLoggingMiddlewareRecordsRequestID`、`TestClientIP`、`TestLimiterBurstAndRefill`、`TestLimiterDimensionsAreIndependent`、`TestLimiterMiddlewareWrites429`、`TestParsePage`

## 2. 验证证据

```
$ export PATH="/opt/homebrew/bin:$PATH"
$ gofmt -l ./cmd/gateway ./internal/gateway ./internal/api
（无输出）

$ go vet ./cmd/gateway/ ./internal/gateway/ ./internal/api/
（无输出）

$ go test ./cmd/gateway/ ./internal/gateway/ ./internal/api/ -count=1
ok  	bcgame/cmd/gateway	0.544s
ok  	bcgame/internal/gateway	1.843s
ok  	bcgame/internal/api	0.336s
```

测试输出逐条 `--- PASS`，无 `SKIP`；集成测试连真实 PG（`127.0.0.1:54329/bcgame_test`），连不上时 `t.Fatalf`。

## 3. 偏差与设计取舍

1. **Bearer 凭证使用 refresh token**：`internal/auth` 只持久化 `refresh_hash`，access token 不可服务端校验。登录响应把 refresh token 作为 `access_token` 下发，鉴权按 SHA-256 查 `sessions`。W02 落地 access-token 会话后应切换校验路径（见申请）。
2. **错误包络取任务书口径**：`{code,message,request_id}` 平铺三字段，覆盖 09 的嵌套形式；成功响应仍用 09 的 `data/meta`。
3. **赔率由客户端提交**：行情/赔率服务未就绪，`POST /v1/bets` 只校验 `odds` 为正十进制，未做服务端取价校验（W03/行情接入后补齐）。
4. **限流参数走网关自有配置**：`internal/config` 为冻结区且 schema 只允许 `version/listenAddress`，故按 06 的 L1 代码默认 + L2 `GATEWAY_RATE_*` env 实现；未改冻结区。
5. **轮次接口需鉴权**：tenant 从会话取，不新增自造的 tenant 头/参数；代价是公开行情浏览暂不可匿名访问。
6. **读模型直连领域表**：为不改领域包，`internal/gateway/stores.go` 以只读 SQL 读取 auth/ledger/game/withdraw 表；跨 schema 无外键与一致性由各域命令保证，与 ADR-001/002 一致。
7. **`cmd/gateway` 去掉原 config 热更新 watch**：原 `provider.Watch` 更新后的 provider 无人消费；现改为启动快照 + 优雅关闭，职责更清晰。
8. **新增错误码**：`USERNAME_TAKEN`、`ACCOUNT_LOCKED`、`INVALID_CREDENTIALS`、`CALLBACK_REJECTED`、`INSUFFICIENT_BALANCE`、`PAYEE_NOT_VERIFIED`、`CHANNEL_NOT_FOUND`、`ROUND_NOT_OPEN` 等，均沿用 `SCREAMING_SNAKE` 风格；回调失败按可重试性区分：账本类未知错误 → 500（通道重试），金额不符/无单/状态错 → 422（差异池已记录，人工处理）。

## 4. 遗留 / 申请

1. **W02 接线申请**：请 W02 提供可校验的 access token（或复用 `sessions` 的兼容 token 表/字段），W01 登录/鉴权切换到该凭证；在此之前 W01 以 refresh token 充当 Bearer。
2. **跨窗口接线**：生产部署需为网关设置 5 个 `*_DATABASE_URL`；默认值仅供本地联调（auth/deposit/withdraw/game 带各自 `search_path`，ledger 与既有命令一致走默认 schema）。
3. **限流为单实例内存实现**：多副本需共享计数（08 的 Redis/网关层方案），当前满足单实例验收。
4. **无冻结区改动、无新依赖**（`go.mod`/`go.sum` 未动）；无迁移。

## 5. 分支与 worktree

- 分支：`feat/w01-gateway`
- Worktree：`/Users/hc/Documents/bcgame-w01`
- 未 push、未合并 `main`。
