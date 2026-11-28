# web-admin

W17 运营后台，独立 Vite + React 19 + TypeScript 应用。仅新增于 `apps/web-admin/`，不依赖 H5 运行时代码，也不引入 UI/图表组件库。

## 启动

```bash
cd apps/web-admin
pnpm install --ignore-workspace
pnpm dev
```

- 前端默认地址：<http://127.0.0.1:5174>
- `VITE_ADMIN_API_BASE` 默认：`http://127.0.0.1:8085`
- 开发环境默认启用 MSW 契约 mock，输入任意非空 Token 即可登录。
- 连接真实后端时设置 `VITE_ADMIN_USE_MOCK=false`：

```bash
VITE_ADMIN_USE_MOCK=false VITE_ADMIN_API_BASE=/admin-api pnpm dev
```

推荐使用 `/admin-api` 同源代理连接真实后端，Vite 会将请求转发到 `http://127.0.0.1:8085` 并去掉 `/admin-api` 前缀，避免本地 Go 服务未开启 CORS 导致的跨域失败。也可将 `VITE_ADMIN_API_BASE` 设为绝对地址，但需由后端或网关提供 CORS。

## 管理端端口说明

已核对 `cmd/admin/main.go`：服务没有代码内置默认监听地址，必须通过 `SERVICE_CONFIG` 提供 `listenAddress`，且只允许 `127.0.0.1:<port>`。任务约定使用 8085，因此启动示例如下：

```bash
export SERVICE_CONFIG='{"version":1,"listenAddress":"127.0.0.1:8085","adminToken":"replace-me","adminActor":"admin"}'
go run ./cmd/admin
```

数据库 URL 默认读取 `postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable`，可通过 `ADMIN_DATABASE_URL` 覆盖。

## 环境变量

| 变量 | 默认值 | 用途 |
|---|---|---|
| `VITE_ADMIN_API_BASE` | `http://127.0.0.1:8085` | 管理 API 根地址，不含 `/v1`；本地联调可设为 `/admin-api` |
| `VITE_ADMIN_USE_MOCK` | 开发环境 `true`，生产 `false` | 显式 `false` 优先，用于关闭浏览器 MSW |

## 质量命令

```bash
pnpm typecheck
pnpm test
pnpm build
pnpm lint
```

Token 仅保存在 `sessionStorage`。所有 401 都会清空 Token 并回到登录页。列表采用 `{items,next_cursor}` 游标分页；金额按 currency scale 展示，时间从 UTC 转为浏览器本地时区。

## 契约边界

- KYC 审核：W14。
- 提现审批/打款、对账聚合：W20。
- `/v1/admin/metrics` 当前返回指标字典，不是实时金额汇总；总览金额来自 `/v1/admin/reports/daily`，待审/差异数展示 `limit=1` 首屏计数。
- 提现待审状态为 `1/2`，已通过为 `3`，打款中为 `4`；审批与打款按 `cmd/withdraw` 现有处理器发送 `tenant_id/operator_id/channel`，打款结果按 `PayoutAttempt` 展示。
- 对账导入发送 `tenant_id/channel_id/biz_date`，关闭发送 `tenant_id/operator_id/resolution`；客户端兼容现有数组响应与 W20 聚合后的 `{items,next_cursor}`。
- KYC 按 W14 契约使用整数状态与 `created_at`，待审查询为 `status=1`。
- 当前操作人标识固定为 `web-admin`，打款通道固定为后端已注册的 `sandbox`。
- §3.2 未定义差异关闭写接口，因此差异池保持只读，不私造路径；W20 明确契约后可接入。
