# W10 前台 web-h5 M3 交付报告

- 分支：`feat/w10-web-m3`
- worktree：`/Users/hc/Documents/bcgame-w10`
- 范围：`apps/web-h5/`（另含本报告）；未改后端、根配置、CI，未 push/合并
- 日期：2026-11-29

## 1. 提交清单

| # | 提交 | 说明 |
|---|---|---|
| 1 | `fe99dbd20309543ce6343d13e2a92ae3cfae9654` | feat(web-h5): 新增 fetch 封装（Bearer/错误包络/超时/重试） |
| 2 | `e83acacc76eecf6a0449a2c0ea15259c5aae3dda` | feat(web-h5): 接入远程 API 契约与 msw handlers |
| 3 | `be05e0c25b43ee68cb698f7ba5af81a6c7a60e32` | feat(web-h5): 记录页充值/提现/注单三 Tab 与游标分页 |
| 4 | `294e3d6cedacb0d3699893e12cbbf2be98f3a766` | feat(web-h5): 投注结果轮询与结算展示 |
| 5 | 本报告所在提交 | docs: W10 前台交付报告 |

交付内容摘要：

- API 客户端：`src/lib/api/http/{client,errors,token,endpoints,wire}.ts`、`contract.ts`、
  `mock/*`、`msw/{handlers,browser,server}.ts`；`api` 按开关在内存 mock 与 fetch 远端实现间切换。
- 页面与路由（`src/app/routes.tsx`）：大厅 `/`、搜索 `/search`、游戏详情 `/game/:id`、
  真人桌台 `/table/:id`、钱包 `/wallet`、充值 `/wallet/deposit`、提现 `/wallet/withdraw`、
  记录 `/records`、活动 `/promo`、个人 `/profile`、代理 `/agent`；底部五 Tab（大厅/钱包/记录/活动/我的）。
- 投注结果轮询（第 4 个提交）：
  - `src/features/betslip/pollBetResult.ts`：注入 `getBet` 的纯轮询器，默认 1.5s 间隔、
    15s 上限；单次失败继续；`AbortSignal` 中止并清理定时器。
  - `src/features/betslip/resultStore.ts`：zustand 内存跟踪（`tracking → won/lost/void/timeout/not_found`），
    最多同时保留 3 笔，刷新后由记录页兜底。
  - `src/features/betslip/BetResultTracker.tsx`：Dock 上方浮层，逐项轮询、pending 展示“结算中”，
    结算后展示赢/输/取消与派彩，可单项关闭；卸载 cleanup 中止轮询。
  - `BetSlipDock.tsx`：`placeBet` 成功且返回 `betId` 后登记跟踪，既有的成功 Toast/清空/关闭流程不变。
  - 测试：`pollBetResult.test.ts`（6）、`resultStore.test.ts`（5）、`BetResultTracker.test.tsx`（5）、
    `BetSlipDock.test.tsx` 增补 1 条“提交成功后展示结算中”。
- i18n：`bet.result.*` 9 个新键（title/pending/won/lost/void/timeout/notFound/payout/dismiss），zh/en 同步。

## 2. 验收证据（worktree 内真实执行）

### 2.1 `cd apps/web-h5 && pnpm vitest run`

```text
Test Files  34 passed (34)
     Tests  92 passed (92)
  Duration  8.52s
vitest exit=0
```

### 2.2 `cd apps/web-h5 && pnpm build`

```text
$ tsc -b && vite build
vite v8.4.0 building client environment for production...
✓ 262 modules transformed.
...
dist/assets/index-B6l37rmh.js   456.21 kB │ gzip: 143.22 kB
✓ built in 178ms
build exit=0
```

### 2.3 `cd apps/web-h5 && pnpm exec tsc -b`

```text
（无输出）
tsc exit=0
```

说明：接线后的首轮 build 曾在 `resultStore.test.ts` 报 `TS18048`（noUncheckedIndexedAccess 下数组下标可能为
undefined），已改为可选链断言后重跑，以上为最终全绿输出。未跳过或删除任何失败测试。

## 3. 页面–接口–mock 对照表

`api.*` 为 `src/lib/api/contract.ts` 稳定签名；msw 路由统一挂 `/v1` 前缀；内存 mock 与 msw 复用同一
`src/lib/api/mock/*` 数据源。

| 页面（路由） | api.* 调用 | msw / HTTP 路由 | mock 数据源 |
|---|---|---|---|
| 大厅 `/` | `lobby.getBanners` `listCategories` `listGames` `listRecentGames` | GET `/v1/banners` `/v1/categories` `/v1/games` `/v1/games/recent` | `mock/lobby.ts` |
| 搜索 `/search` | `lobby.searchGames` | GET `/v1/games?search=` | `mock/lobby.ts` |
| 游戏详情 `/game/:id` | `game.getGame` `game.getTable` `lobby.listCategories` | GET `/v1/games/:id` `/v1/tables/:id` `/v1/categories` | `mock/game.ts` `mock/lobby.ts` |
| 桌台 `/table/:id` | `game.getTable`；投注 `game.placeBet`；结果 `records.getBet` | GET `/v1/tables/:id`；POST `/v1/bets`；GET `/v1/bets/:id` | `mock/game.ts` `mock/records.ts` |
| 钱包 `/wallet` | `wallet.getSummary` `listTransactions` | GET `/v1/wallets` `/v1/wallets/wallet-cny/transactions` | `mock/wallet.ts` |
| 充值 `/wallet/deposit` | `wallet.getSummary` `listDepositChannels` `createDepositOrder` | GET `/v1/wallets` `/v1/payment/channels`；POST `/v1/deposits` | `mock/wallet.ts` |
| 提现 `/wallet/withdraw` | `wallet.getSummary` `listWithdrawMethods` `submitWithdraw` | GET `/v1/wallets` `/v1/payment/withdraw-methods`；POST `/v1/withdrawals` | `mock/wallet.ts` |
| 记录 `/records` | 充值/提现 Tab：`wallet.listTransactions`；注单 Tab：`records.listBets` | GET `/v1/wallets/wallet-cny/transactions`（`type`+cursor）；GET `/v1/bets`（status/from+cursor） | `mock/wallet.ts` `mock/records.ts` |
| 活动 `/promo` | `promo.listPromos` `claimPromo` | GET `/v1/promotions`；POST `/v1/promotions/:id/claim` | `mock/promo.ts` |
| 个人 `/profile` | `profile.getProfile` | GET `/v1/me` | `mock/profile.ts` |
| 代理 `/agent` | `agent.getSummary` `listDownlines` `listReport` | GET `/v1/agent/summary` `/v1/agent/subordinates` `/v1/agent/commissions` | `mock/agent.ts` |

注：`records.getBet` 对 404 归一为 `null`；mock 中下单会登记 `PLACED_BETS`，第 2 次轮询按模拟回合结果结算，
与 msw handlers 冒烟测试（“下单 → 轮询 getBet”）一致。

## 4. i18n 键清单概要

资源按命名空间拆文件（`src/lib/i18n/locales/<lng>/<ns>.ts`），key 扁平点分；`index.test.ts` 断言
zh-CN 与 en-US 键集合严格一致。

| 命名空间 | 文件 | zh-CN 键数 | en-US 键数 | 覆盖 |
|---|---|---:|---:|---|
| common | `common.ts` | 32 | 32 | 导航、页面标题、通用动作、主题 |
| lobby | `lobby.ts` | 21 | 21 | 大厅、搜索、快捷入口 |
| game | `game.ts` | 64 | 64 | 注单/桌台/赔率/投注结果轮询 |
| wallet | `wallet.ts` | 104 | 104 | 钱包四桶、充值、提现 |
| records | `records.ts` | 48 | 48 | 记录三 Tab、状态、分页 |
| promo | `promo.ts` | 26 | 26 | 活动列表/领取 |
| profile | `profile.ts` | 49 | 49 | 个人中心、KYC/2FA 占位 |
| agent | `agent.ts` | 36 | 36 | 代理概览/下级/佣金 |
| auth | `auth.ts` | 4 | 4 | 登录/注册/2FA |
| **合计** | | **384** | **384** | |

本轮新增仅 `game` 命名空间 9 键（`bet.result.title/pending/won/lost/void/timeout/notFound/payout/dismiss`）。

## 5. 与任务书偏差与假设

1. **msw + fetch 双通道开关**
   - `src/lib/api/index.ts`：`(VITE_USE_MOCK ?? String(import.meta.env.DEV)) !== 'false'` 时用内存
     `mockApi`，否则用 `remoteApi`（fetch 封装）。
   - 开发环境且未显式关闭时，`main.tsx` 动态启动 msw browser worker 拦截 `/v1/*`；页面代码只走
     `remoteApi` 的 fetch 路径，即“同一套 HTTP 客户端 + msw 离线后端”。生产构建 `DEV=false` 不再引入 msw，
     直接请求 `VITE_API_BASE_URL`（默认 `/v1`）。
   - 测试：页面测试默认用内存 `mockApi`；`handlers.test.ts` 用 `remoteApi` + setup 注入的
     `VITE_API_BASE_URL=http://api.test/v1` 验证 msw 契约。
2. **路由与任务书差异**：任务书写 `/game/:tableId` 投注页；实际拆为 `/game/:id`（游戏详情/入口）与
   `/table/:id`（真人桌台，沉浸式隐藏 TopBar/TabBar）。活动为 `/promo`（Tab 五项），另增 `/search`、
   `/wallet/deposit`、`/wallet/withdraw`、`/agent`。
3. **轮询接口归属**：接续说明写作 `api.game.getBet`；按 09 §2.5 注单详情为 `GET /v1/bets/{id}`，实现落在
   `api.records.getBet`，未重复暴露 `game.getBet`，语义等价。
4. **轮询参数**：任务书未规定间隔/上限。采用 1.5s 间隔、15s 上限、最多同时跟踪 3 笔；超时提示到记录页确认，
   避免无限轮询。轮询用时长为本地 elapsed（非封盘判定），桌台倒计时/记录筛选才用 `src/lib/time` 的
   `serverNow`；组件测试统一假定时器。
5. **充值 pay_url**：契约已返回 `payUrl`（`POST /v1/deposits`），页面当前停在“等待支付”页展示订单号供复制，
   未自动 `location` 跳转（与任务书“跳转 pay_url”有差异，见遗留项）。
6. **认证令牌**：`http/token.ts` 用 sessionStorage 存 access token 以满足 Bearer 注入（09 建议 HttpOnly
   Cookie + 刷新轮换），属本窗口临时方案。
7. **依赖**：仅新增开发依赖 `msw`（第 1 个提交），无图表/UI 重型依赖；未提交 `node_modules`、`dist`。

## 6. 遗留问题

1. **W01 网关联调**：`remoteApi` 按 09 文档 + msw 契约实现；真实网关合并后需联调路径/字段（snake_case 映射）、
   错误码映射（`errorKey`）、CORS 与各环境 `VITE_API_BASE_URL`。`handlers.test.ts` 可作为契约冒烟基线。
2. **充值收银台跳转与到账确认**：补 `payUrl` 打开（新窗口/同窗策略）与支付回调/主动查单后的到账轮询
   （DEP 系列已有后端查单，前端记录页目前仅 mock 展示）。
3. **多选注单部分失败**：当前逐项提交，若后续项失败会提前返回，已成功的注单不会登记跟踪（选择也保留以防
   丢失）；真实批量下单建议后端提供批量端点或前端逐项登记跟踪。
4. **账户安全占位**：登录/2FA 为 mock 流程，token 存 sessionStorage 无刷新；KYC 提交仅本地状态，待 W02 接口接入。
5. **验证边界**：只有 jsdom 组件测试与构建验证，未做真机/浏览器 E2E 与视觉回归；真机安全区（safe-area）
   与 msw worker 首启时延需在联调环境复核。
