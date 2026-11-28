# web-h5 · BC Game 移动端（M3 前台）

纯前端 React H5 工程：游戏大厅、真人桌台、注单、钱包、记录、活动、代理与个人中心。
视觉规范见 `博彩平台开发文档/03_前端UI设计规范.md` 与 `27_视觉风格与后台体验规范.md`。

## 技术栈

- React 19 + TypeScript（严格模式：`verbatimModuleSyntax` / `noUnusedLocals` / `erasableSyntaxOnly`）
- Vite 8（`@vitejs/plugin-react`、Tailwind CSS v4 的 `@tailwindcss/vite`）
- 路由 `react-router-dom`（BrowserRouter + 路由级 `React.lazy` 代码分割）
- 服务端数据 `@tanstack/react-query`（retry 1 / staleTime 30s / 不随窗口聚焦刷新）
- 全局 UI 状态 `zustand`（主题、语言、注单）；表单 `react-hook-form` + `zod`
- 测试 Vitest + @testing-library/react（jsdom）；规范检查 oxlint

## 脚本（仓库根执行）

| 命令 | 说明 |
|---|---|
| `pnpm --filter web-h5 dev` | 本地开发（`--host 127.0.0.1 --port 4199` 可指定地址） |
| `pnpm --filter web-h5 typecheck` | `tsc -b` 类型检查 |
| `pnpm --filter web-h5 test` | Vitest 单测 |
| `pnpm --filter web-h5 build` | `tsc -b && vite build` 产物到 `dist/` |
| `pnpm --filter web-h5 lint` | oxlint |

## 目录

```
src/
├── app/                 # 路由、布局、Providers、全局 store
│   ├── App.tsx          # <AppProviders><BrowserRouter><AppRoutes/></...>
│   ├── routes.tsx       # 固定路由表（React.lazy + 内联骨架 Suspense）
│   ├── providers.tsx    # QueryClientProvider（预留 ToastProvider 由主控集成）
│   ├── layout/          # AppLayout / TopBar / TabBar / BetSlipDock 挂载
│   ├── stores/          # theme / locale（zustand persist）
│   └── NotFoundPage.tsx
├── components/          # 通用组件（共享组件库，无业务）
├── features/            # lobby / game / betslip / wallet / records / promo / profile / agent
├── lib/
│   ├── api/             # 数据层：types.ts + mock/ + api 命名空间
│   ├── i18n/            # i18next + ICU，按命名空间拆分的文案
│   ├── money/           # formatMoney（金额格式化唯一入口）
│   ├── time/            # serverNow（服务端时钟，封盘判断唯一依据）
│   ├── ws/  telemetry/  # 预留（WS 连接、埋点）
├── styles/tokens.css    # 设计令牌 → CSS 变量 → Tailwind @theme 映射
└── test/                # setup + renderWithProviders
```

## 路由

`/` 大厅 · `/search` 搜索 · `/game/:id` 游戏详情 · `/table/:id` 真人桌台（沉浸式，隐藏 TopBar/TabBar）·
`/wallet` 钱包 · `/wallet/deposit` 充值 · `/wallet/withdraw` 提现 · `/records` 记录 ·
`/promo` 活动 · `/profile` 我的 · `/agent` 代理 · `*` 404。

## 设计令牌

唯一来源 `src/design/theme.json`（27 §2.1），落地为 `src/styles/tokens.css`：

- `:root` 亮色、`[data-theme="dark"]` 深色（C 端默认 dark，首帧由 `stores/theme.ts` 写入 `<html data-theme>`）。
- `@theme inline` 映射工具类：`bg-base / bg-surface / bg-surface-2 / text-ink / ink-2 / ink-3 / border-separator / accent / success / warning / danger / info / banker / player / tie / selected`。
- 圆角：`rounded-card`(14) / `rounded-control`(10) / `rounded-sheet`(20) / `rounded-pill`(999)；数字金额赔率用 `font-num`。
- **禁止**组件内写死颜色/字号/圆角，只用令牌工具类。

## 国际化

- i18next + i18next-icu，`t()` 统一入口；资源按命名空间拆分：
  `src/lib/i18n/locales/{zh-CN,en-US}/{common,lobby,game,wallet,records,promo,profile,agent}.ts`，
  各目录 `index.ts` 聚合成单份 translation。zh-CN 为基准，en-US key 必须严格一致（有测试守护）。
- 变量/复数用 ICU MessageFormat，如 `records.count`。
- 语言状态在 `app/stores/locale.ts`（persist `bc.locale`），变更同步 `<html lang>` 并调用 `changeLocale`。

## 数据层（当前为 mock）

`src/lib/api/index.ts` 导出 `api` 命名空间，页面只依赖它：

- `api.lobby`：getBanners / listCategories / listGames / listRecentGames / searchGames
- `api.game`：getGame / getTable / placeBet（`{ ok, ... }` 形态）
- `api.wallet`：getSummary / listTransactions / listDepositChannels / createDepositOrder / listWithdrawMethods / submitWithdraw
- `api.records`：listBets / getBet
- `api.promo`：listPromos / claimPromo
- `api.profile`：getProfile
- `api.agent`：getSummary / listDownlines / listReport

约定：金额一律整数分（`formatMoney` 才做展示），时间一律毫秒时间戳（生成用 `serverNow()`），
失败结果的 `message` 是 i18n key（由 UI 用 `t()` 翻译）。mock 位于 `src/lib/api/mock/`（约 200ms 延迟，
文件头标注「示例数据」），接入真实接口时保持函数签名不变、只替换实现。

## 测试

`pnpm --filter web-h5 test`。页面测试优先复用 `src/test/render.tsx` 的 `renderWithProviders(ui, { route })`（MemoryRouter + AppProviders）。
