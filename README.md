# bcgame

在线游戏平台 MVP 的可运行参考实现：Go 领域单体 + 统一 API 网关 + 多端客户端。
后端按业务域拆包、按域拆 PostgreSQL schema；`cmd/gateway` 对外提供统一的 `/v1` 接口。

> **阅读顺序**：本文件负责「怎么跑起来、代码在哪、怎么验证」。产品与领域设计、当前完成状态、开发过程与运维手册见 [§11 文档索引](#11-文档索引)。文档与实现冲突时，**以仓库内代码和契约为准**。

---

## 1. 版本绑定

本文件依据 2026-12-11 的仓库内容整理，工具链与契约版本如下。升级其中任一版本后请复核本文件。

| 项 | 版本 / 来源 |
|---|---|
| Go module | `bcgame`，`go.mod` 声明 `go 1.26.0` |
| Go 构建工具链 | 本地 `go1.27.4`；`Dockerfile` 默认 `GO_VERSION=1.27`；CI 用 `go-version-file: go.mod` |
| 包管理 | `pnpm@12.23.0`（根 `package.json`），workspace 见 `pnpm-workspace.yaml` |
| Node | CI `node-version: 24`（前端与脚本作业） |
| 数据库 | CI `postgres:17`，`POSTGRES_HOST_AUTH_METHOD=trust`，映射 `54329:5432` |
| 客户端契约 | `contracts/fullend/openapi.yaml`，OpenAPI 3.1.0，version `0.1.0` |
| 服务配置契约 | `contracts/schemas/config/service/v1.json`，`version` 必须为 `1` |
| 依赖 | `pgx/v5 v5.13.0`、`ulid/v2 v2.1.2`、`x/crypto v0.59.0`（`go.mod`） |

**状态说明**：仓库目前处于「代码就绪、放量待裁定」阶段。多个用户可见能力以 opt-in 开关默认关闭（见 [§8](#8-配置与环境变量)），本文件不把任何未完成项写成已完成。

---

## 2. 代码结构

```text
bcgame/
├── cmd/                    # 可执行服务（每个目录一个 main）
│   ├── gateway/            # 统一 /v1 API 网关（主入口）
│   ├── admin/              # 运营后台 API
│   ├── scheduler/          # 批处理 / 对账 / GC job
│   ├── auth/ deposit/ withdraw/ ledger/ gamed/   # 领域独立进程
│   ├── kyc-migrate/        # KYC 迁移一次性作业
│   └── loadgen/            # 压测发生器
├── internal/               # 领域实现（api/gateway/auth/ledger/game/cms/...）
│   ├── api/                # HTTP 传输契约：信封、request id、限流、错误码
│   ├── config/             # 版本化服务配置解析
│   └── */                  # 各业务域 Store / Service / Handler
├── db/<域>/migrations/     # 按域分目录的 SQL 迁移（17 个域）
├── contracts/
│   ├── fullend/openapi.yaml              # 前后端共享 API 契约
│   └── schemas/config/service/v1.json   # 服务配置 JSON Schema
├── packages/fullend-contracts/           # 契约生成的 TS 类型包
├── apps/
│   ├── web-h5/             # 玩家端 React 19 + Vite + Vitest
│   ├── web-admin/          # 运营后台 React + Vite
│   └── ios-native/ android-native/ harmony-native/   # 三端原生基线
├── scripts/
│   ├── fullend/            # 全端一致性审计（CI 必跑）
│   ├── ops/ release/ loadtest/          # 运维、发布校验、压测
│   └── validate-deployment.mjs
├── deploy/k8s/             # ledger、kyc-migration-job 样例清单
├── docs/                   # 设计文档、路线图、任务书、报告、runbook（本地资产）
├── Dockerfile              # 多阶段构建，--build-arg SERVICE=<cmd 目录名>
└── .github/workflows/ci.yml
```

---

## 3. 架构

```mermaid
flowchart TB
  subgraph Clients["客户端"]
    H5["apps/web-h5<br/>React 19 + Vite"]
    ADM["apps/web-admin"]
    NAT["apps/ios-native<br/>android-native / harmony-native"]
  end
  subgraph Edge["接入层"]
    GW["cmd/gateway<br/>统一 /v1 + 认证 + 限流"]
    ADMIN["cmd/admin<br/>运营后台 API"]
  end
  subgraph Domain["领域层 internal/*"]
    AUTH["auth / twofa / compliance"]
    MONEY["ledger / deposit / withdraw"]
    GAME["game / tablegame / slot / draw / aviator / racing"]
    OPS["cms / lobby / notify / report / risk / vip / support"]
  end
  subgraph Data["数据层"]
    PG[("PostgreSQL<br/>按域 schema + search_path")]
    FS["filestore / assets"]
  end
  SCH["cmd/scheduler<br/>对账 / 批处理 / GC"]
  H5 -->|/v1| GW
  ADM --> ADMIN
  NAT -->|契约| GW
  GW --> Domain
  ADMIN --> Domain
  SCH --> Domain
  Domain --> PG
  Domain --> FS
```

请求链路与响应信封（`internal/api/response.go` 定义，所有 `/v1` 接口共用）：

```mermaid
sequenceDiagram
  participant C as 客户端
  participant G as gateway
  participant A as 认证链
  participant S as 领域 Store
  participant DB as PostgreSQL
  C->>G: POST /v1/bets (Bearer, Idempotency-Key)
  G->>A: 解析会话得到 api.Identity{tenant,user}
  A->>S: 携带 identity 的 ctx（不信任客户端传参）
  S->>DB: 查询/写入（连接 search_path = 域 schema）
  DB-->>S: rows
  S-->>G: 领域结果
  G-->>C: {"data":...,"meta":{"request_id","server_time"}}
```

---

## 4. 本地快速开始

### 前置依赖

Go 1.27+、pnpm 12、Node 24、Docker（或本机 PostgreSQL 17）。本地开发约定数据库监听 `127.0.0.1:54329`、trust 认证、库名 `bcgame_test`——与 CI 完全一致。

> `packages/fullend-contracts/package.json` 声明 `engines.node >= 24`，CI 使用 Node 24。本机若为 Node 22，`pnpm` 会打印 `Unsupported engine` 警告，但 `tsc -b` / `vitest` 等命令仍可执行；建议统一到 Node 24。

### 步骤 1　启动测试数据库

```bash
docker run --rm -d --name bcgame-pg \
  -e POSTGRES_USER=postgres -e POSTGRES_PASSWORD=postgres \
  -e POSTGRES_DB=bcgame_test -e POSTGRES_HOST_AUTH_METHOD=trust \
  -p 54329:5432 postgres:17

psql 'postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable' -tAc 'select 1'
```

> 跑全量 `go test ./...` 前还需建若干隔离库：`bcgame_test_contract`、`bcgame_test_funds`、`bcgame_test_game`、`bcgame_test_perf` 以及 `bcgame_w60` … `bcgame_w65`（W60–W65 集成测试硬编码了这些库名、无 env 回退）。逐个 `createdb` 后，把 `TEST_DATABASE_URL` 指向 `bcgame_test_perf`（`tablegame` / `canada28` / `slot` 三包强制要求）。CI 的 `test` job 会按同一清单预建这些库（见 `.github/workflows/ci.yml`），本地全量仍需自行补齐。

### 步骤 2　准备表结构

**如果只跑测试，可跳过本步**：测试辅助函数会为每个测试建独立 schema、按域执行 `db/<域>/migrations/*.sql`，并在 `t.Cleanup` 中 DROP。

**如果要手工启动服务并访问业务接口**，用统一迁移 CLI 一次按域、按文件名顺序建好全部表结构：

```bash
# 预览：只读，不建 schema / 不写记录 / 不执行任何迁移 SQL
go run ./cmd/migrate --dir db --dry-run

# 实际应用：默认 DSN 127.0.0.1:54329/bcgame_test，可用 --dsn 或 MIGRATE_DATABASE_URL 覆盖
go run ./cmd/migrate --dir db
```

CLI 扫描 `db/<域>/migrations/NNN_*.sql`（17 域 / 84 文件），为每个文件开一个事务：`SET LOCAL search_path = "<域>"`（缺则建 schema）→ 执行 SQL → 把 `sha256` 记入 `public.bcgame_schema_migrations(domain, filename, checksum, applied_at)`；失败整文件回滚。**重复运行是 no-op**（已应用文件跳过），已应用文件被改写会报 checksum 错误——应新增迁移而不是改旧文件。域名、`--only`、`--schema` 均过 `^[a-z][a-z0-9_]*$` 白名单后才拼进 SQL。

- `--only auth,ledger` 只跑指定域；`--schema <name>` 覆盖目标 schema，**必须与恰好一个 `--only` 域同用**（避免多域混进同一 schema），适用于 `ledger → public` 之类的部署映射。
- 每个 DSN 各自持有一份 `public.bcgame_schema_migrations`；多 DSN 部署按 `--dsn … --only <域>` 逐域运行。
- 迁移文件不硬编码 schema（由 `search_path` 决定，见 `db/auth/migrations/001_init.sql` 头注释），编号必须 `NNN_` 起、同域内连续且不重复；`node scripts/validate-migrations.mjs` 静态校验全部资产。
- **`db/lobby/migrations/002_seed_demo.sql` 默认会执行**（它属于 lobby 域迁移），默认 legacy 数据源依赖它；不想要 seed 时用 `--only` 排除 lobby，或指向一份不含 seed 的 `--dir`。

也可用 psql 手工按域执行（旧方式）：`CREATE SCHEMA IF NOT EXISTS auth;` 后 `PGOPTIONS='-c search_path=auth' psql "$DSN" -f db/auth/migrations/001_init.sql`，其余按文件名顺序执行。

### 步骤 3　写服务配置

`cmd/gateway` 启动时读取 `CONFIG_FILE`（默认 `./config.json`）。该文件被 `.gitignore` 忽略，需自建：

```json
{ "version": 1, "listenAddress": "127.0.0.1:8080" }
```

字段约束见 `contracts/schemas/config/service/v1.json`：`version` 必须为 `1`；`listenAddress` 只能是 `127.0.0.1` 或 `0.0.0.0` + 合法端口；解析拒绝未知字段与尾部多余 JSON。

### 步骤 4　启动网关

```bash
go run ./cmd/gateway
```

`cmd/gateway/main.go` 的 `databasesFromEnv` 为每个域提供默认 DSN，全部指向 `127.0.0.1:54329/bcgame_test`，因此**不配置任何环境变量也能启动**；生产环境用 `<域>_DATABASE_URL` 覆盖（见 §8）。

### 步骤 5　冒烟验证

```bash
curl -i http://127.0.0.1:8080/healthz      # {"status":"ok"}，不查库
curl -i http://127.0.0.1:8080/readyz       # 逐个 ping 连接池，失败返回 503
curl -s  http://127.0.0.1:8080/v1/banners | jq   # 需完成 lobby 域迁移 + seed
```

### 步骤 6　启动前端

```bash
pnpm install --frozen-lockfile
pnpm dev                 # 等价于 pnpm --filter web-h5 dev
```

开发模式默认由 MSW 拦截 `/v1/*` 走本地 mock（`apps/web-h5/src/app/main.tsx`：`import.meta.env.DEV` 且 `VITE_USE_MOCK !== 'false'`），**无需后端即可开发页面**。要连真实网关，先启动网关再关闭 mock 即可——`apps/web-h5/vite.config.ts` 的 `server.proxy` 已把 `/v1`、`/healthz`、`/readyz` 同源转发到 `http://127.0.0.1:8080`，`VITE_API_BASE_URL` 保持默认 `/v1` 即可，无需改成绝对地址：

```bash
VITE_USE_MOCK=false pnpm dev
# 上游不是 127.0.0.1:8080 时，在启动 vite 的 shell 中导出 VITE_DEV_PROXY_TARGET
```

`server.proxy` 仅 dev server 生效，不影响 `vite build` 与 vitest。

---

## 5. 测试与校验

所有 Go 测试连真实 PostgreSQL，不 skip、不并发复用同一 schema，因此统一用 `-p 1`。

```bash
# Go 全量（与 CI 一致）
TEST_DATABASE_URL='postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable' \
  go test ./... -p 1 -count=1

# 静态检查
test -z "$(gofmt -l ./cmd ./internal)" && go vet ./... && go build ./...

# 前端全量聚合命令：typecheck + lint + test + build + test:browser
pnpm check

# 单包/单项
pnpm --filter web-h5 exec vitest run
pnpm --filter web-h5 exec tsc -b
pnpm --filter web-h5 exec oxlint

# 全端一致性与部署契约（CI 必跑）
node --test scripts/fullend/*.test.mjs
node scripts/fullend/audit-fullend.mjs
node scripts/validate-deployment.mjs
(cd apps/web-h5 && node scripts/telemetry/validate-schema.mjs)

# 迁移资产静态校验（CI 必跑）与 API 示例覆盖率（本地文档资产，本地跑）
node --test scripts/validate-migrations.test.mjs
node scripts/validate-migrations.mjs
node --test scripts/validate-api-examples.test.mjs
node scripts/validate-api-examples.mjs

# 迁移 CLI 只读预览
go run ./cmd/migrate --dir db --dry-run
```

`.github/workflows/ci.yml` 的作业：`test`（Go + PG service）、`ledger-image`（部署契约 + 迁移资产静态校验 + 两个镜像构建，不 push）、`frontend`（`pnpm check`）、`native-static`（actionlint、telemetry parity、fullend、API 示例校验器单测、Android/HarmonyOS 静态校验）、`android-build` / `harmony-build` / `ios-build`（工具链缺失时自动 SKIP）、`assets-and-ops`。

---

## 6. API 速览

**传输契约**（`internal/api/response.go`）：

- 成功：`{"data": ..., "meta": {"request_id", "server_time"}}`（分页追加 `next_cursor` / `has_more`）
- 失败：`{"code": "...", "message": "...", "request_id": "..."}`，稳定错误码如 `BAD_REQUEST` / `UNAUTHENTICATED` / `FORBIDDEN` / `CONFLICT` / `RATE_LIMITED` / `INTERNAL`
- 鉴权：`Authorization: Bearer <access_token>`；改变领域状态的操作要求调用方自带 `Idempotency-Key`（`login` / `refresh` / `logout` 豁免，见 OpenAPI `x-idempotency-key-exempt-operations`）
- 金额一律为整数最小单位，时间由服务端产生（RFC3339）

| 分层 | 代表路由 | 注册位置 |
|---|---|---|
| 公开 | `GET /healthz`、`GET /readyz` | `internal/gateway/server.go` |
| 公开业务 | `POST /v1/auth/register`、`/v1/auth/login`、`/v1/auth/refresh`、`GET /v1/banners`、`/v1/categories`、`/v1/games` | `s.public` / `s.publicAuth` |
| 需登录 | `GET /v1/me`、`/v1/wallets`、`/v1/bets`、`/v1/deposits`、`/v1/withdrawals`、`/v1/kyc`、`/v1/auth/2fa` | `s.private` |
| 运营 | `GET /v1/admin/games`、`POST /v1/admin/auth/revoke` | `admin.Authenticate` |
| 用户侧 CMS | `GET /v1/content/{slot}`、`GET /v1/legal/{kind}`、`POST /v1/legal/consents`、`GET /v1/media/signed` | 仅 `GATEWAY_CMS_PUBLIC_ENABLED=true` 时挂到认证链 |

完整客户端契约见 `contracts/fullend/openapi.yaml`（`/auth/*`、`/me`、`/wallets`、`/banners`、`/categories`、`/games`、`/tables`、`/bets`、`/deposits`、`/withdrawals`、`/payment/*`、`/payees`）。**全量 18 个 path / 22 个 operation 的逐条示例**（用途、认证、参数、请求/响应 JSON、错误码与幂等、可复制 curl）见 `docs/api-examples.md`；文档由契约对齐生成，用 `node scripts/validate-api-examples.mjs` 校验覆盖率。`docs/` 按 `.gitignore` 约定是本地文档资产、未入库，入库的是契约与校验脚本。下面给出 4 个可直接照抄的示例；**字段形状来自代码，值为示意**。

### 健康检查

```bash
curl -i http://127.0.0.1:8080/healthz
```

```http
HTTP/1.1 200 OK
Content-Type: application/json

{"status":"ok"}
```

### 注册（`POST /v1/auth/register`）

```bash
curl -sS -X POST http://127.0.0.1:8080/v1/auth/register \
  -H 'Content-Type: application/json' \
  -H 'Idempotency-Key: 01JEXAMPLE0000000000000000' \
  -d '{"tenant_id":"t1","username":"alice","password":"S3cure-pass"}'
```

```json
{
  "data": {
    "user_id": "01J...",
    "access_token": "<jwt>",
    "refresh_token": "<token>",
    "token_type": "Bearer",
    "expires_in": 900
  },
  "meta": { "request_id": "01J...", "server_time": "2026-12-11T08:00:00.000Z" }
}
```

请求体字段为 `tenant_id` / `username` / `password` / `otp_code`，以及可选的 `consent`（仅 `AUTH_CONSENT_REQUIRED=true` 时校验）。成功状态码 `201`。

### 登录（`POST /v1/auth/login`）

```bash
curl -sS -X POST http://127.0.0.1:8080/v1/auth/login \
  -H 'Content-Type: application/json' \
  -d '{"tenant_id":"t1","username":"alice","password":"S3cure-pass"}'
```

```json
{
  "data": {
    "access_token": "<jwt>",
    "refresh_token": "<token>",
    "token_type": "Bearer",
    "expires_in": 900,
    "user": { "id": "01J...", "tenant_id": "t1" }
  },
  "meta": { "request_id": "01J...", "server_time": "2026-12-11T08:00:00.000Z" }
}
```

登录返回 `user`，注册返回 `user_id`（`internal/gateway/handlers_auth.go:writeTokenPair`）。`otp_code` 仅在网关返回 `TOTP_REQUIRED` 时补传；契约定义在 `contracts/fullend/openapi.yaml` 的 `LoginRequest` / `LoginResponse` / `LoginData`。

### 大厅 Banner（`GET /v1/banners`）

```bash
curl -sS http://127.0.0.1:8080/v1/banners
```

```json
{
  "data": [
    {
      "id": "bn-1", "title": "Welcome", "image_url": "/assets/banners/welcome.png",
      "link": "/promo", "link_url": "/promo", "sort": 1,
      "start_at": "2026-01-01T00:00:00Z", "end_at": "2027-01-01T00:00:00Z"
    }
  ],
  "meta": { "request_id": "01J...", "server_time": "2026-12-11T08:00:00.000Z" }
}
```

错误示例（未带令牌访问 `s.private` 路由，文案来自 `internal/gateway/authn.go`）：

```json
{ "code": "UNAUTHENTICATED", "message": "missing or malformed bearer token", "request_id": "01J..." }
```

---

## 7. 数据库约定

- **一域一 schema**（ADR-001）：`db/<域>/migrations/` 下的 SQL 不建 schema、不硬编码 schema 名；由连接串的 `search_path` 决定落点。示例默认 DSN：`postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable&search_path=auth`。
- **跨分片不建外键**：`tenant_id` / `currency` 等跨库引用由应用层保证一致性（见 `db/auth/migrations/001_init.sql` 头注释）；字典表 `tenants` / `currencies` 在 ledger 域。
- **测试隔离**：每个测试建独立 schema + 顺序执行迁移 + `t.Cleanup` DROP；因此 Go 测试必须 `-p 1`，避免并发争用。
- **迁移顺序**：同域内按文件名前缀升序（`001_` → `002_` → …）。新增迁移不要改写已发布文件。
- `db/lobby/migrations/002_seed_demo.sql` 的 banner seed 属于默认 legacy 数据源，`LOBBY_BANNER_SOURCE=cms` 灰度时才不读该表。

---

## 8. 配置与环境变量

### 服务配置

| 键 | 用途 | 默认 |
|---|---|---|
| `CONFIG_FILE` | gateway 读取服务配置的路径 | `config.json` |
| `SERVICE_CONFIG` | `cmd/admin` / `cmd/auth` / `cmd/deposit` / `cmd/scheduler` 的内联 JSON 配置；scheduler 也可用 `--config` 指向文件 | 各服务要求必填（见各自 `main.go` / `config.go`） |
| `APP_ENV` | `production` 时启用生产侧约束（如 KYC 索引、出款聚合） | 空 |
| `ALLOW_SANDBOX_PAYOUT` | 允许沙箱出款 | `false` |

### 数据库连接

`cmd/gateway/main.go:databasesFromEnv` 定义 12 个域：`AUTH_DATABASE_URL`、`LEDGER_DATABASE_URL`、`DEPOSIT_DATABASE_URL`、`WITHDRAW_DATABASE_URL`、`GAME_DATABASE_URL`、`PROMO_DATABASE_URL`、`LOBBY_DATABASE_URL`、`AGENT_DATABASE_URL`、`VIP_DATABASE_URL`、`RISK_DATABASE_URL`、`NOTIFY_DATABASE_URL`、`RESPONSIBLE_DATABASE_URL`；另有 `ADMIN_DATABASE_URL`、`RECON_DATABASE_URL` 等。未设置时全部回落到 `127.0.0.1:54329/bcgame_test`。统一迁移 CLI（`cmd/migrate`）另用 `MIGRATE_DATABASE_URL` / `DATABASE_URL`（优先级 `--dsn` > `MIGRATE_DATABASE_URL` > `DATABASE_URL` > 默认本地测试库），见 §4 步骤 2。`TEST_DATABASE_URL` 及其余 `TEST_*_DATABASE_URL` 仅供测试。

其余密钥/目录类变量（`CMS_SIGNING_KEY`、`CMS_FILESTORE_URL/TOKEN/FILES_DIR`、`EXPORT_SIGNING_KEY`、`KYC_FILES_DIR`、`KYC_INDEX_KEY`、`DRAW_VAULT_PASSWORD`、`DEPOSIT_CALLBACK_SECRETS`、`ADMIN_TOKEN`、`ADMIN_CMS_SCHEMA`、`SCHEDULER_SCHEMA_CMS` 等）以代码中 `os.Getenv("...")` 为准，可用 `grep -rho 'os.Getenv("[A-Z0-9_]*")' cmd internal | sort -u` 取得完整清单。敏感值写入 `.env` / `config.json`（均被 `.gitignore` 忽略），不要入库。

### opt-in 灰度开关（默认全部关闭）

| 开关 | 默认 | 作用 |
|---|---|---|
| `GATEWAY_CMS_PUBLIC_ENABLED` | `false` | 用户侧 CMS 路由挂到 gateway 认证链；需同时给 `GATEWAY_CMS_SCHEMA`，空值按 fail-soft 关闭 |
| `LOBBY_BANNER_SOURCE` | legacy | `cms` 时大厅 Banner 改读 CMS `home.banner` slot |
| `VITE_LOBBY_BANNER_SOURCE` | 走 `/banners`（legacy） | H5 侧对应的灰度开关，仅 `cms` 生效 |
| `AUTH_CONSENT_REQUIRED` | `false` | 注册时按 `consent_required` 校验同意版本/doc |
| `FILESTORE_GC_ENABLED` | `false` | scheduler 注册回收站物理删除 GC；配套 `SCHEDULER_SCHEMA_CMS`、`FILESTORE_GC_RETENTION`（默认 30 天） |
| `VITE_TELEMETRY_ENABLED` | `false` | H5 埋点上报；上报地址由 `TelemetryProvider` 的 `options.endpoint` 注入（默认 `/v1/telemetry/events`），**不是** env 键 |
| `VITE_USE_MOCK` | 开发环境等效 `true` | 设为 `false` 关闭 MSW mock，请求改走 dev proxy |
| `VITE_API_BASE_URL` | `/v1` | 前端 API 基址 |
| `VITE_DEV_PROXY_TARGET` | `http://127.0.0.1:8080` | dev server 同源代理上游，在启动 vite 的 shell 中导出（非 `.env` 注入） |

> 这些开关是「代码就绪、放量待裁定」。开启前需完成身份模型评审、H5 联调、`consent_required` 联调与 GC 真实数据演练，并按灰度 + 可回滚方式推进，详见 `docs/开发路线图.md` §22 与 §26。

---

## 9. 构建与部署

```bash
# 多阶段镜像：SERVICE 指定 cmd/ 下的目录名
docker build --build-arg SERVICE=ledger --tag bcgame-ledger:local .
docker build --build-arg SERVICE=gateway --tag bcgame-gateway:local .
```

- `Dockerfile` 用 `golang:1.27-alpine` 构建、`gcr.io/distroless/static-debian12:nonroot` 运行，`CGO_ENABLED=0`，以 UID 65532 运行。
- `deploy/k8s/ledger.yaml`、`deploy/k8s/kyc-migration-job.yaml` 是已有样例清单；`deploy/trc20/example.env` 是 TRC20 自收款三进程同值注入样例（全部为占位值，上线前替换）。
- 发布/部署校验：`node scripts/validate-deployment.mjs`、`node --test scripts/validate-deployment.test.mjs scripts/release/kyc-release.test.mjs`。
- CI 只构建镜像用于验证，**从不 push 镜像**。

---

## 10. 当前状态与已知未闭环项

当前完成状态以 `docs/开发路线图.md` 为准（每次合流后更新）。截至本文件整理时，明确**尚未闭环**的有：

- 真实支付 / 短信 / KYC / 活体供应商对接；
- Docker/K8s 生产部署与生产规模压测；
- iOS / HarmonyOS 真机归档与构建、原生端真实业务页面、V2 素材最终验收；
- 用户侧身份模型评审与公网放量、banners 与 H5 灰度同批切换、注册同意联调、filestore GC 真实数据演练（§22 裁定）。

---

## 11. 文档索引

`docs/` 是**本地资产**：`.gitignore` 含 `docs/` 与 `*.md`，按仓库约定不进入远端仓库。**唯一例外是本文件**——`.gitignore` 在 `*.md` 之后追加了 `!/README.md`，使仓库根 README 随代码分发；带 `/` 前缀确保只匹配根目录，子目录下的同名 README 仍被忽略。

| 需要什么 | 入口 |
|---|---|
| 文档总索引与分层规则 | `docs/README.md` |
| 产品/系统设计（29 章） | `docs/Bc Game开发文档/README.md` |
| 当前状态、裁定与下一步 | `docs/开发路线图.md` |
| 10 款游戏矩阵与上线规则 | `docs/m7-game-matrix.md` |
| 多窗口任务书与完成报告 | `docs/dev-tasks/README.md` |
| 审计报告 | `docs/audits/` |
| 运维 / 压测手册 | `docs/runbooks/` |
| API 契约 | `contracts/fullend/openapi.yaml` |
| 全量 API 逐条示例（本地资产） | `docs/api-examples.md` |

---

## 12. 待人工补充清单

以下是本 README 有意**不代为编造**的内容，需由维护者按实际情况补齐。阶段 6 闭环根 `.env.example`、H5 dev 同源代理与 `/v1/media/signed` 的 asset 级租户校验；阶段 7 闭环统一迁移 CLI（`cmd/migrate`）与全量 API 示例（`docs/api-examples.md`，本地资产）及两个校验脚本，故原 #1、#3 不再列为待补。

| # | 待补项 | 说明 |
|---|---|---|
| 1 | 各域生产 DSN 与密钥清单 | `.env.example` 已列出从代码提取的键（占位值）；完整生产清单仍需按部署拓扑补充 |
| 2 | 放量裁定 | opt-in 开关的评审结论、灰度批次与回滚记录需写入 `docs/开发路线图.md`；§26 放量前置①（signed URL 租户校验）已由阶段 6 闭环，其余前置仍需裁定 |

---

## 13. 维护约定

- 新文档先判断归属（设计 / 当前状态 / 开发过程 / 审计运行 / 历史归档），不要在根目录散落。
- 现在时文档（路线图、契约、矩阵）随合流更新；历史任务书与报告只追加、不改写既往结论。
- 金额、状态机、错误码以代码与 `docs/Bc Game开发文档/` 28、29 号文档为准；冲突时先修实现或显式记录差异，不静默改口径。
- 本文件随工具链或契约版本升级复核；文中所有命令均以真实退出码验证为准。
