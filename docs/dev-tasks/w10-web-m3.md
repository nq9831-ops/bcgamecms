# W10 · 前台 web-h5 M3（大厅 / 投注 / 钱包 / 记录 / 个人中心 / 活动）

> 启动前：读 `docs/dev-tasks/README.md`；worktree：`git worktree add ../bcgame-w10 -b feat/w10-web-m3 origin/main`。
> 后端联调建议在 W01（网关）合并后进行；本窗口先按 09 号契约 + msw mock 开发，不受后端阻塞。

## 目标

把 web-h5 从骨架推进到可用前台：大厅（游戏列表/入口）、投注页（赔率/倒计时/下单/结算结果）、钱包页（余额四桶/充值/提现入口）、记录页（充值/提现/注单）、个人中心（KYC/2FA 入口占位）、活动页（优惠展示占位）；完善 i18n 与移动端适配。

## 背景文档（先读）

- `博彩平台开发文档/03_前端UI设计规范.md`（视觉/组件/移动端）
- `博彩平台开发文档/09_接口规范与数据模型.md`（API 路径/错误包络/分页/时间金额）
- 代码：`apps/web-h5/`（现有骨架、P0 money/time/i18n 三 lib）、根 `pnpm-workspace.yaml`/`package.json`

## 所有权（只能修改）

- `apps/web-h5/`
- 不改后端任何文件；不改根配置（确需改根 package.json 写报告申请）

## 交付物

1. API 客户端层：`src/api/`（fetch 封装：baseURL 环境变量、Bearer token 注入、错误包络解析、超时/重试），按 09 号路径实现 auth/deposit/withdraw/game/wallet 接口函数；msw handler 覆盖全部接口用于测试与离线开发。
2. 页面与路由（react-router 或现有路由方案）：`/` 大厅、`/game/:tableId` 投注页、`/wallet`、`/records`（Tab：充值/提现/注单）、`/profile`、`/promotions`；底部 Tab 导航移动端布局。
3. 投注页：桌台信息、倒计时（用 `src/lib/time`）、赔率按钮（用 `OddsButton`）、金额输入（用 `formatMoney`）、下单提交 + 幂等键生成（client ULID/uuid）、结果轮询/展示。
4. 钱包页：四桶余额展示（available/frozen/pending/bonus_locked）、充值下单跳转 pay_url、提现表单（含余额校验）。
5. 记录页：三个 Tab 的分页列表（cursor 分页），金额/时间本地化（用 `src/lib/money`、`src/lib/time`）。
6. i18n：新增文案全部走 `src/lib/i18n`，zh-CN/en-US 双语键完整（缺失键测试断言）；不硬编码中文到组件。
7. 测试：组件测试（投注提交、余额展示、分页列表、i18n 缺失键）；`pnpm build` 通过；页面不依赖真实后端。

## 接口契约

- 所有请求 `/v1/*`，响应错误 `{code,message,request_id}`；分页 `cursor/limit`；时间为 RFC3339 UTC；金额整数 minor + currency。
- 与 W01 网关对齐：`/v1/auth/*`、`/v1/deposit-orders`、`/v1/withdrawals`、`/v1/game/*`、`/v1/wallet/*`（若 W01 未合并，以 09 号文档 + msw mock 为准，并在报告列出假设）。

## 验收

- `cd apps/web-h5 && pnpm vitest run` 全绿
- `cd apps/web-h5 && pnpm build` 成功
- `cd apps/web-h5 && pnpm exec tsc --noEmit`（如有）通过

## 禁止

- 不改后端、不改根配置、不新增重型依赖（图表/UI 库需在报告中申请）；不提交 node_modules；不 push。

## 报告

`docs/dev-tasks/reports/w10-report.md`；附「页面–接口–mock」对照表与 i18n 键清单。
