# 多窗口并行开发总纲（W01–W10）

> 用法：每个窗口打开本项目 → 读本文件 → 读自己的任务书 `docs/dev-tasks/wNN-*.md` → 先建独立 worktree → 按任务书 TDD 实施 → 写完成报告。窗口内可再派子代理，子代理继承本窗口全部约束。
>
> 主控（lead）在所有窗口完成后做统一审计、按序合并、全量验证、统一提交与推送。

## 0. 启动前提

- 基线：`main` 已包含第 2 轮提交（主动查单 DEP-020、02 契约 + 结算扫单）。**W05/W06 必须等该轮推送后才能开工**；其余窗口从当前最新 `main` 开工。
- 每个窗口必须使用**独立 worktree + 独立分支**，禁止直接在 `main` 工作树上开发：
  ```
  git fetch origin && git worktree add ../bcgame-w<NN> -b feat/w<NN>-<slug> origin/main
  ```
- 不 push、不合并 `main`、不改其他窗口的 worktree。

## 1. 统一开发规范（所有窗口强制）

### 1.1 环境

- `export PATH="/opt/homebrew/bin:$PATH"`（Go 1.27.4，模块声明 go 1.26.0）。
- 测试库：`postgres://postgres@127.0.0.1:54329/bcgame_test?sslmode=disable`（trust 认证）。
- 前端：Node v24 + pnpm，命令在 `apps/web-h5` 内执行。

### 1.2 所有权与冻结区

- **只能修改本窗口任务书「所有权」列出的路径。**
- **冻结区（任何窗口不得修改）**：`internal/ledger/`、`db/ledger/`、`internal/httplog/`、`internal/config/`、`.github/workflows/`、`go.mod`、`go.sum`、`docs/开发路线图.md`、`docs/superpowers/plans/` 下已有文件。
- 需要修改冻结区或新增第三方 Go 依赖：**不要直接改**，在完成报告的「申请」一节说明理由，审计期由 lead 处理。
- 禁止重命名/删除既有导出符号；新功能以新增包、新增文件为主。

### 1.3 测试与数据库

- 强制 TDD：先写失败测试并亲眼确认失败 → 最小实现 → 通过。
- **只跑本窗口所拥有包的测试**；**禁止 `go test ./...`**（会并行运行其他窗口正在修改的包）。
- 测试隔离靠 schema：每个包使用独占 schema（业务 `<module>`，账本 `<public_module>`，故障注入用 `<module>_ledger_down` 等）；测试 helper 自建/自清 schema；新包必须新增独占 schema，禁止复用他人 schema。
- 集成测试必须真实连库执行，**不允许 skip**（连不上库时应报错并排查，而不是跳过）。
- 测试迁移按显式文件列表应用（参照 `internal/deposit/order_test.go`、`internal/game/game_test.go` 的 `runMigration` 循环写法）。
- 前端：`pnpm vitest run` + `pnpm build` 必须通过；组件测试不得依赖真实后端（用 msw/mock）。

### 1.4 数据与资金规则

- 金额一律整数最小单位（minor），时间 UTC；状态枚举与 `28_数据库设计总纲.md`、`29_业务规则与领域模型总纲.md` 对齐（新表先查文档，不自创口径）。
- 跨 schema 不建外键；一致性由应用层保证（ADR-001/002）。
- 跨 schema 资金 Saga：**本地凭证先行 → 账本分录幂等号 `<verb>:<id>` → `ledger.JournalExists` 判真 → 条件更新**；禁止新增第二条入账/退款路径；失败必须可重试且恰好一次。
- 新增迁移：`db/<module>/migrations/NNN_*.sql`，编号递增，`BEGIN; ... COMMIT;`，不硬编码 schema。
- 所有出款/入款/调整都必须走 `internal/ledger`，禁止直接改余额表。

### 1.5 代码与接口规范

- 错误风格 `fmt.Errorf("<module>: ...")`；HTTP 层沿用现有 `writeJSON` / 400/500 约定；09 号接口规范为准（新端点路径 `/v1/...`，admin 走 `/v1/admin/...`）。
- 不打印 PII（证件号/手机号/银行卡）明文日志；密钥/盐不入库明文、不入 git。
- 注释只写「为什么」，不写流水账；导出符号必须有简短 GoDoc。
- gofmt 必须干净；`go vet` 必须通过。
- 统一提交格式：`feat(<module>): 摘要` / `fix(<module>): 摘要`；`git add` 只加本窗口文件；小步提交。

### 1.6 完成报告（每窗口必交）

在**本窗口分支**内新增 `docs/dev-tasks/reports/wNN-report.md`，内容：

1. 交付清单（文件/接口/迁移/测试名）；
2. 验证证据（gofmt/vet/测试命令与结果摘要，原始输出关键行）；
3. 偏差与设计取舍（对照任务书）；
4. 遗留项 / 需要 lead 处理的申请（冻结区改动、新依赖、跨窗口接线）；
5. 分支名与 worktree 路径。

### 1.7 统一审计（全部窗口完成后由 lead 执行）

1. 逐分支 review diff（对照任务书验收项）；
2. 按依赖顺序合并（W01/W02/W03/W04/W05/W06/W07/W08/W09 → W10 前端最后）；
3. 合并后 `gofmt -l ./cmd ./internal`、`go vet ./...`、`go test ./... -p 1 -count=1`（串行，避免 schema 竞态）；
4. 跨域集成检查：路由挂载、事件订阅、风控钩子、前端构建；
5. 更新 `docs/开发路线图.md`、统一提交并推送。

## 2. 窗口与所有权矩阵

| 窗口 | 大任务 | 所有权（可修改路径） | 并行依赖 |
|---|---|---|---|
| W01 | 网关与统一 API 层 | `cmd/gateway/`、`internal/gateway/`、新增 `internal/api/` | 无（最先合并） |
| W02 | 账户安全域（KYC 完整/2FA/PII 加密） | `internal/auth/`、`db/auth/`、新增 `internal/cryptox/`、`internal/twofa/` | 无 |
| W03 | 风控与反作弊基础 | 新增 `internal/risk/`、`db/risk/` | 无 |
| W04 | 消息与通知中心 | 新增 `internal/notify/`、`internal/events/`、`db/notify/` | 无 |
| W05 | 资金运营闭环（对账/差异运营/提现打款后半段） | `internal/deposit/`、`internal/withdraw/`、`cmd/deposit/`、`cmd/withdraw/`、新增 `internal/recon/`、`db/recon/` | **等第 2 轮推送** |
| W06 | 游戏内核扩展（回合状态机/桌台/官方游戏/注单后台） | `internal/game/`、`db/game/`、新增 `internal/plugin/` | **等第 2 轮推送** |
| W07 | 营销活动与优惠引擎 | 新增 `internal/promo/`、`db/promo/` | 无 |
| W08 | 代理佣金与 VIP 体系 | 新增 `internal/agent/`、`internal/vip/`、`db/agent/`、`db/vip/` | 无 |
| W09 | 运营后台/报表/工单 | 新增 `internal/admin/`、`internal/report/`、`internal/support/`、`cmd/admin/`、`db/report/`、`db/support/` | 无（只读他域表） |
| W10 | 前台 web-h5 M3 | `apps/web-h5/` | 建议 W01 完成后合并前联调 |

## 3. 冲突预防补充

- 新包名独占（见矩阵），禁止在他人包内加文件。
- 跨域调用一律「接口定义在本窗口包内，集成在审计期接线」；例如风控钩子由 W03 定义 `risk.Engine` 接口，资金域在审计期注入。
- 共享的「事件」契约以 W04 的 `internal/events` 为准，其他窗口只 import，不修改。
- 若两个窗口必须改同一文件（预期为零）：停下并在报告中提出，由 lead 仲裁，不得自行合并。
