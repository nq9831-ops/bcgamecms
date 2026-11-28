# W10 · 前端 web-h5 M3 验收报告

- 验收日期：2026-11-29
- 验收范围：`apps/web-h5/`
- 当前实现：大厅、搜索、游戏详情、真人桌台、注单确认、钱包、充值、提现、投注记录、活动中心、个人中心、代理中心
- 验收结论：**本地前端 M3 可用版本通过验收；W10 合同仍有明确偏差，不能视为后端联调契约已完整实现。**

## 1. 交付概览

### 1.1 应用与共享能力

- React 19 + TypeScript 7 + Vite 8 + Tailwind CSS v4 移动端 H5 架构。
- TanStack Query 负责异步数据；Zustand 负责主题、语言与注单状态；React Hook Form + Zod 负责钱包表单。
- 完成顶栏、底部 Tab、沉浸式桌台布局、路由级代码分割、加载骨架、空态、错误态、Toast 与底部 Sheet。
- 完成主题、语言、金额 minor 单位格式化、服务端时间同步、i18n 键完整性测试等 P0/P1 能力接入。
- 新增共享组件：`Sheet`、`Toast`、`Segmented`、`Tabs`、`Skeleton`、`Empty`、`Badge`、`Switch`、`Progress`、`ListGroup`、`Slider`。

### 1.2 业务域

- **大厅 / 游戏**：Banner 轮播、分类、最近游戏、游戏列表、搜索、游戏详情、百家乐桌台、赔率按钮、封盘倒计时、路单、筹码选择、注单 Dock 与确认投注。
- **钱包**：总资产、可用 / 冻结 / 待入账 / 红利四桶、CNY / USDT 展示与降级、打码进度、按日分组流水、充值四步向导、提现校验与审核状态；充值仅通过订单确认结果入账并展示服务端返回余额。
- **记录 / 活动**：注单状态 Tab、日期筛选、注单详情、活动分类、活动领取状态机。
- **个人 / 代理**：资料与 VIP、KYC 三态、主题与语言、负责任博彩、退出确认、邀请码 / 链接复制、代理统计、报表与下线列表。
- **无障碍 / 移动端**：Sheet 焦点陷阱、背景 inert 与焦点恢复；主要文本对比度、TopBar 安全区、Banner 自动轮播暂停 / 继续与 reduced-motion 适配。

## 2. 页面–接口–mock 对照表

当前页面只依赖 `src/lib/api/index.ts` 导出的 `api.*`；数据由 `src/lib/api/mock/` 提供，带约 200ms 延迟，不依赖真实后端。

| 页面 / 路由 | 主要页面文件 | 调用的前端接口 | Mock 文件 | Mock 行为 |
| --- | --- | --- | --- | --- |
| `/` 大厅 | `src/features/lobby/LobbyPage.tsx` | `api.lobby.getBanners`、`listCategories`、`listGames`、`listRecentGames` | `src/lib/api/mock/lobby.ts` | Banner、分类、最近游戏、游戏列表 |
| `/search` 搜索 | `src/features/lobby/SearchPage.tsx` | `api.lobby.searchGames` | `src/lib/api/mock/lobby.ts` | 按名称 / 提供商 / 分类过滤 |
| `/game/:id` 游戏详情 | `src/features/game/GameDetailPage.tsx` | `api.game.getGame` | `src/lib/api/mock/game.ts` | 游戏详情、赔率说明、维护状态 |
| `/table/:id` 真人桌台 | `src/features/game/TablePage.tsx`、`src/features/betslip/BetSlipDock.tsx` | `api.game.getTable`、`api.game.placeBet` | `src/lib/api/mock/game.ts` | 服务端时间倒计时、赔率、路单、局号 / 封盘 / 限额校验、幂等下单 |
| `/wallet` 钱包 | `src/features/wallet/WalletPage.tsx` | `api.wallet.getSummary`、`listTransactions` | `src/lib/api/mock/wallet.ts` | 四桶余额、打码进度、流水 |
| `/wallet/deposit` 充值 | `src/features/wallet/DepositPage.tsx` | `api.wallet.listDepositChannels`、`createDepositOrder`、`confirmDepositOrder` | `src/lib/api/mock/wallet.ts` | 金额 → 通道 → 待支付 → 确认订单 → 使用服务端余额进入成功页 |
| `/wallet/withdraw` 提现 | `src/features/wallet/WithdrawPage.tsx` | `api.wallet.getSummary`、`listWithdrawMethods`、`submitWithdraw` | `src/lib/api/mock/wallet.ts` | 余额 / 限额校验、模拟审核中 |
| `/records` 投注记录 | `src/features/records/RecordsPage.tsx` | `api.records.listBets`、`getBet` | `src/lib/api/mock/records.ts` | 注单状态筛选、日期筛选、详情 |
| `/promo` 活动中心 | `src/features/promo/PromoPage.tsx` | `api.promo.listPromos`、`claimPromo` | `src/lib/api/mock/promo.ts` | 活动列表、分类、领取 / 已领取 / 过期 |
| `/profile` 个人中心 | `src/features/profile/ProfilePage.tsx` | `api.profile.getProfile` | `src/lib/api/mock/profile.ts` | 资料、VIP、KYC 状态；其余账户能力为本地模拟 |
| `/agent` 代理中心 | `src/features/agent/AgentPage.tsx` | `api.agent.getSummary`、`listDownlines`、`listReport` | `src/lib/api/mock/agent.ts` | 邀请码、统计、下线、日报 / 周报 / 月报 |
| `*` 404 | `src/app/NotFoundPage.tsx` | 无 | 无 | 空态与返回大厅 |

## 3. 验收命令与结果

| 命令 | 结果 |
| --- | --- |
| `pnpm --filter web-h5 typecheck` | 通过，`tsc -b` 退出码 0 |
| `pnpm --filter web-h5 test` | 通过，28 个测试文件、72 个测试全部通过 |
| `pnpm --filter web-h5 lint` | 通过，107 个文件，0 warnings / 0 errors |
| `pnpm --filter web-h5 exec tsc --noEmit` | 通过，退出码 0 |
| `pnpm --filter web-h5 build` | 通过，248 modules；主 JS 454.76 kB / gzip 142.13 kB；CSS 35.09 kB / gzip 7.19 kB |
| `git diff --check` | 通过，无空白错误 |
| 浏览器控制台检查 | 最终检查 0 errors / 0 warnings |

说明：Vitest 全量通过；`src/features/betslip/store.test.ts` 仍会输出 jsdom 未配置 `act(...)` 的环境提示，不影响断言与退出码，属于非阻塞测试环境噪声。

## 4. 浏览器走查记录

此前已通过内置 Browser 完成真实点击 / 表单走查；安全与状态修复后的最终复测使用页面结构快照、等待条件与控制台检查完成（原生视口未附加，未绕过指针操作限制）：

- 底部 Tab 导航，以及大厅 → 游戏详情 → 桌台路径。
- 充值：¥500 预设金额 → 银行卡通道 → 创建订单 `DEP-20261128-0001` → 模拟支付 → 成功页与新余额更新；修复后组件测试确认重复确认不会重复入账，且成功页使用确认接口返回余额。
- 提现：¥2,000 超出余额时显示 `超出可用余额`；¥500 提交成功并进入 `审核中`。
- 投注：¥50 筹码 → 庄 → 注单 Dock → 确认 Sheet → `投注成功`，注单选择清空；修复后测试覆盖稳定幂等键、同键同参重试、同键不同参冲突和部分批次失败保留。
- 桌台倒计时归零后显示 `已封盘`，五个赔率按钮禁用；修复后结构复测再次确认 `00:00` 与全部赔率禁用。
- 记录页状态筛选与详情 Sheet；活动领取后按钮变为禁用的 `已领取`。
- 主题 light / dark 切换并更新 `document.documentElement.dataset.theme`。
- 语言 zh-CN / en-US 切换并更新 `<html lang>` 与页面文案。
- 负责任博彩选择 7 天冷静期并确认，出现成功 Toast。
- 代理邀请码复制出现 `已复制`。
- 搜索 `百家乐` 返回 3 个匹配游戏。
- 钱包结构复测确认可用 / 冻结 / 待入账 / 红利四桶与总资产；大厅结构复测确认 `暂停轮播` 控件存在。
- KYC 行点击弹层由组件回归测试验证：`实名认证行点击后展示当前认证状态弹层`。最终 Browser 自动化复测时原生视口未附加，未重复指针点击；页面逻辑与弹层渲染测试均通过。

## 5. i18n 键清单

zh-CN / en-US 共 8 个业务命名空间、365 个键；`src/lib/i18n/index.test.ts` 对双语键完整性做断言。语言名称 `简体中文` / `English` 按惯例保留原文，不参与翻译。

### common (32)

```text
nav.lobby, nav.wallet, nav.records, nav.promo, nav.profile, page.lobby, page.search, page.gameDetail, page.table, page.wallet, page.deposit, page.withdraw, page.records, page.promo, page.profile, page.agent, page.notFound, common.tabBar, common.back, common.retry, common.empty, common.loading, common.notFound, common.cancel, common.confirm, common.comingSoon, theme.toggle, theme.toLight, theme.toDark, button.secondary, button.ghost, button.danger
```

### lobby (23)

```text
lobby.title, lobby.search, lobby.recent, lobby.all, lobby.empty, lobby.banner, lobby.bannerSlide, lobby.bannerCta, lobby.bannerPause, lobby.bannerResume, lobby.quickDeposit, lobby.quickWithdraw, lobby.quickPromo, lobby.quickSupport, lobby.supportToast, lobby.categories, lobby.games, lobby.hot, lobby.new, lobby.loadError, lobby.searchTip, lobby.searchEmpty, lobby.searchEmptyHint
```

### game (57)

```text
bet.confirm, bet.confirmAction, bet.selectedCount, bet.total, bet.banker, bet.player, bet.tie, bet.bankerPair, bet.playerPair, bet.odds, bet.market, bet.stake, bet.potentialWin, bet.remove, bet.sheetTitle, bet.submitting, bet.success, bet.error.limit, bet.error.submit, bet.error.idempotencyConflict, table.limit, table.limitLabel, table.locked, table.statusOpen, table.round, table.networkGood, table.video, table.roadmap, table.roadmapEmpty, table.expand, table.collapse, table.chip, table.chipHint, table.customAmount, table.customInvalid, countdown.label, game.provider, game.category, game.status, game.statusOnline, game.maintenance, game.about, game.howToPlay, game.oddsTitle, game.oddsHint, game.notFound, game.backToLobby, game.playNow, game.maintenanceHint, game.compliance, game.complianceAge, game.complianceResponsible, game.complianceRegion, game.error.stakeOutOfRange, game.error.tableNotFound, game.error.tableLocked, game.error.roundClosed
```

### wallet (108)

```text
wallet.title, wallet.total, wallet.balance, wallet.available, wallet.locked, wallet.pending, wallet.bonus, wallet.deposit, wallet.withdraw, wallet.transfer, wallet.transferUnavailable, wallet.transactions, wallet.channels, wallet.methods, wallet.currencySwitch, wallet.usdtUnavailable, wallet.copy, wallet.copySuccess, wallet.copyFailed, wallet.support, wallet.supportComingSoon, wallet.wager.title, wallet.wager.remaining, wallet.group.today, wallet.group.yesterday, wallet.group.earlier, wallet.tx.empty, wallet.tx.emptyDescription, wallet.tx.goDeposit, wallet.tx.pending, wallet.tx.balanceAfter, wallet.tx.error, wallet.txType.deposit, wallet.txType.withdraw, wallet.txType.bet, wallet.txType.win, wallet.txType.bonus, wallet.txType.commission, wallet.error.required, wallet.error.integer, wallet.error.positive, wallet.error.loadFailed, wallet.error.amountOutOfRange, wallet.error.channelNotFound, wallet.error.orderNotFound, wallet.error.methodNotFound, wallet.error.insufficient, wallet.deposit.step.amount, wallet.deposit.step.channel, wallet.deposit.step.pending, wallet.deposit.step.success, wallet.deposit.preset, wallet.deposit.amountLabel, wallet.deposit.payAmount, wallet.deposit.amountPlaceholder, wallet.deposit.creditAmount, wallet.deposit.creditHint, wallet.deposit.next, wallet.deposit.prev, wallet.deposit.submit, wallet.deposit.creating, wallet.deposit.fee, wallet.deposit.feeFree, wallet.deposit.feeRateAmount, wallet.deposit.eta, wallet.deposit.limit, wallet.deposit.outOfRange, wallet.deposit.currencyUnavailable, wallet.deposit.channels.empty, wallet.deposit.error.createFailed, wallet.deposit.error.confirmFailed, wallet.deposit.pending.title, wallet.deposit.pending.orderId, wallet.deposit.pending.amount, wallet.deposit.pending.expiry, wallet.deposit.pending.paid, wallet.deposit.pending.confirming, wallet.deposit.pending.back, wallet.deposit.success.title, wallet.deposit.success.amount, wallet.deposit.success.newBalance, wallet.deposit.success.goBet, wallet.deposit.success.backToWallet, wallet.deposit.success.mockNote, wallet.withdraw.amountLabel, wallet.withdraw.amountPlaceholder, wallet.withdraw.available, wallet.withdraw.fee, wallet.withdraw.receive, wallet.withdraw.submit, wallet.withdraw.submitting, wallet.withdraw.eta, wallet.withdraw.limit, wallet.withdraw.error.min, wallet.withdraw.error.max, wallet.withdraw.error.insufficient, wallet.withdraw.error.submitFailed, wallet.withdraw.methods.empty, wallet.withdraw.status.title, wallet.withdraw.status.desc, wallet.withdraw.status.requestId, wallet.withdraw.status.amount, wallet.withdraw.status.fee, wallet.withdraw.status.receive, wallet.withdraw.status.etaLabel, wallet.withdraw.status.eta, wallet.withdraw.status.records, wallet.withdraw.status.backToWallet
```

### records (34)

```text
records.title, records.count, records.empty, records.emptyDesc, records.emptyAction, records.error, records.errorDesc, records.tab.all, records.tab.pending, records.tab.settled, records.tab.void, records.range.label, records.range.7d, records.range.30d, records.range.all, records.result.won, records.result.lost, records.result.pending, records.result.void, records.field.betId, records.field.time, records.field.game, records.field.table, records.field.round, records.field.market, records.field.odds, records.field.stake, records.field.payout, records.field.profit, records.field.status, records.field.settlementRule, records.detail.title, records.detail.appeal, records.detail.appealToast
```

### promo (26)

```text
promo.title, promo.claim, promo.claimed, promo.empty, promo.error.notFound, promo.error.alreadyClaimed, promo.error.expired, promo.error.notCompleted, promo.error.unknown, promo.error.load, promo.error.loadDesc, promo.all, promo.categoryLabel, promo.tag.firstDeposit, promo.tag.rebate, promo.tag.checkIn, promo.tag.task, promo.tag.coupon, promo.tag.invite, promo.reward, promo.endsAt, promo.progress, promo.goComplete, promo.claimNow, promo.expired, promo.claiming
```

### profile (49)

```text
profile.title, profile.nickname, profile.id, profile.vipLevel, profile.vipBadge, profile.betsCount, profile.kyc, profile.security, profile.language, profile.theme, profile.agent, profile.logout, profile.group.funds, profile.group.account, profile.group.preferences, profile.group.other, profile.funds.wallet, profile.funds.deposit, profile.funds.withdraw, profile.account.devices, profile.preferences.currency, profile.other.responsible, profile.other.support, profile.other.terms, profile.other.privacy, profile.kyc.none, profile.kyc.pending, profile.kyc.verified, profile.kyc.verify, profile.kyc.description, profile.kyc.privacy, profile.kyc.pendingHint, profile.kyc.verifiedHint, profile.kyc.submitted, profile.toast.unavailable, profile.toast.currencyUnavailable, profile.toast.support, profile.rg.dailyLimit, profile.rg.coolingTitle, profile.rg.cooling24h, profile.rg.cooling7d, profile.rg.cooling30d, profile.rg.note, profile.rg.confirm, profile.rg.saved, profile.rg.coolingConfirmed, profile.logout.confirmText, profile.logout.confirm, profile.logout.done
```

### agent (36)

```text
agent.title, agent.code, agent.downlines, agent.report, agent.commission, agent.monthBet, agent.empty, agent.level, agent.inviteLink, agent.copy, agent.copyCode, agent.copyLink, agent.copied, agent.copyFailed, agent.qr, agent.qrHint, agent.stats.downlines, agent.stats.monthBet, agent.stats.monthCommission, agent.availableCommission, agent.withdrawCommission, agent.report.daily, agent.report.weekly, agent.report.monthly, agent.report.date, agent.report.bets, agent.report.betAmount, agent.report.commission, agent.downline.joined, agent.downline.monthBet, agent.material.title, agent.material.banner, agent.material.landing, agent.material.bannerText, agent.copyBanner, agent.copyLanding
```

## 6. 与 W10 合同的偏差

| W10 要求 | 当前实现 | 影响 / 后续 |
| --- | --- | --- |
| `src/api/` fetch 客户端：baseURL、Bearer、错误包络、超时 / 重试 | 使用 `src/lib/api/index.ts` + 内存 mock | 真实后端联调前必须替换或补齐客户端层 |
| msw handler 覆盖全部接口 | 使用本地 async mock 函数 | 离线开发可用，但不等同于 msw 契约测试 |
| `/v1/*`、`{code,message,request_id}`、cursor 分页 | 无 HTTP 请求与错误包络 | 需在 W01 网关合并后对齐 09 号契约 |
| `/game/:tableId`、`/promotions` | 使用 `/game/:id`、`/table/:id`、`/promo` | 需确认路由兼容或调整 |
| 钱包四桶 `available/frozen/pending/bonus_locked` | 已展示可用 / 冻结 / 待入账 / 红利四桶，但 `bonus_locked` 未单独建模 | 前端展示已补齐 pending；真实联调需对齐后端四桶字段语义 |
| 记录页 Tab：充值 / 提现 / 注单，cursor 分页 | 当前为注单状态 Tab：全部 / 未结算 / 已结算 / 已取消，无 cursor | 需按合同扩展数据类型与分页 |
| 投注生成 ULID / UUID 幂等键 | 已为每个注单选择生成稳定 UUID，重试复用；离开 / 换局清空旧选择 | 本地 mock 已防重；真实联调需确认后端幂等键格式与冲突响应 |
| 投注结果轮询 / 展示 | 当前为模拟下单成功 Toast | 需接真实结算查询与轮询 |
| 独立 `bcgame-w10` worktree / 分支 | 当前工作在主工作区 `main` | 流程偏差；本次未执行 commit / push / checkout / reset / stash |
| KYC、2FA、真实支付网关、退出、部分钱包 / 代理行为 | 以本地状态、mock 确认接口或 Toast 模拟 | 可交付演示，不可视为生产功能 |
| 代理日报 / 周报 / 月报 | 三个区间共用同一组 mock 行 | 数据展示占位，需接真实报表接口 |
| 深色主题对比度 | 主要正文与按钮文字已达 AA；accent 文字位于 `bg-surface-2` 时仍约 3.07:1 | 后续调整深色 accent token 或该组合的文字色 |
| 移动端触控目标 | 共享 `Segmented` 高度 32px | 建议后续提升到 44px 最小触控目标 |

## 7. 后续建议

1. 后端联调前先补 `src/api/` 客户端与 msw handler，统一 `/v1/*`、错误包络、鉴权、超时与重试策略。
2. 将本地幂等键、钱包 pending / bonus_locked 与投注结果轮询对齐真实接口合同。
3. 将 KYC、真实支付、提现审核、2FA、退出与代理报表从模拟状态替换为真实接口。
4. 对 `Segmented` 等小型控件做一次触控目标与无障碍复核。
5. Qoder Sites 预览 / 发布按用户要求推迟到本地验收之后，本次未执行发布。
