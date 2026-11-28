# W01 · 网关与统一 API 层

> 启动前：读 `docs/dev-tasks/README.md`（统一约束）与本文件；先建独立 worktree：`git worktree add ../bcgame-w01 -b feat/w01-gateway origin/main`。

## 目标

把现有各域 HTTP 处理从独立 cmd 收敛到统一网关：`/v1` 公共 API + 认证中间件 + 请求 ID/结构化日志 + 统一错误包络 + 限流 + 健康/就绪，供前台与后续后台复用。

## 背景文档（先读）

- `博彩平台开发文档/09_接口规范与数据模型.md`（路径/错误码/分页/时间与金额约定）
- `博彩平台开发文档/08_高并发与DDoS防护.md`（限流维度）
- `博彩平台开发文档/06_配置中心与零硬编码规范.md`（限流参数走配置）
- 代码：`cmd/gateway/`、`internal/gateway/`、`cmd/deposit/main.go`、`cmd/withdraw/main.go`、`cmd/auth/main.go`、`internal/auth/`（了解现有登录/会话模型后再定认证中间件）

## 所有权（只能修改）

- `cmd/gateway/`、`internal/gateway/`、新增 `internal/api/`
- 测试 schema 使用 `gw_*` 前缀（如 `gw_auth`、`gw_deposit`、`gw_ledger`、`gw_game`），迁移从 `db/*/migrations/` 读取应用；**不得复用** `auth`/`deposit`/`public_deposit` 等他人 schema

## 交付物

1. `internal/api`：请求 ID 中间件、恢复 panic、统一错误响应（09 号包络：`{"code","message","request_id"}`）、限流中间件（内存令牌桶，按 tenant/user/IP 三维度，参数来自 config）。
2. `internal/gateway`：`/v1` 路由聚合——认证（注册/登录）、充值（下单、回调）、提现（创建、查询）、游戏（回合查询、投注、结算查询）挂载到各域 `Store`；`/healthz`、`/readyz`（探测 PG）。
3. `cmd/gateway`：装配配置/日志/连接池/各 Store/中间件；优雅关闭。
4. 认证中间件：基于 `internal/auth` 现有会话/令牌实现，保护 `/v1/me/*`、`/v1/wallet/*` 等私有路由；公开路由白名单显式列出。
5. 测试：httptest 全链路（认证→投注→余额）、限流（第 N+1 请求 429）、错误包络一致性、readyz 探活。

## 接口契约（供其他窗口/前端依赖）

- 公共路径前缀 `/v1`；认证头 `Authorization: Bearer <token>`；错误响应固定字段 `code/message/request_id`。
- 分页参数 `cursor/limit`（limit 默认 100，上限 500，遵循 09 号）。
- 所有金额为整数 minor，响应中标注 `currency`。

## 验收

- `export PATH="/opt/homebrew/bin:$PATH"; gofmt -l ./cmd/gateway ./internal/gateway ./internal/api` 无输出
- `go vet ./cmd/gateway/ ./internal/gateway/ ./internal/api/`
- `go test ./cmd/gateway/ ./internal/gateway/ ./internal/api/ -count=1` 全绿且不 skip

## 禁止

- 不修改各域 `internal/*` 业务代码与迁移；不改 `internal/ledger`；不新增第三方依赖；不跑 `go test ./...`；不 push、不合并 main。

## 报告

`docs/dev-tasks/reports/w01-report.md`（格式见 README §1.6）。
