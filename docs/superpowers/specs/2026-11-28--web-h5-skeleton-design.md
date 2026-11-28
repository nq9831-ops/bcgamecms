# Web H5 前端工程骨架 · 设计规格

> 日期：2026-11-28 · 状态：设计已获批准，待转实施计划
> 归属：M3 前台 · 第一波（工程地基）

## 1. 需求提炼

在纯 Go 后端（M0/M1 已完成）之上，建立 M3 前台的前端工程地基：搭一个能 `dev` 启动、`build` 通过、`test`/`typecheck` 全绿的 React 工程骨架，并把已定稿的设计令牌（`27 §2.1`）落地为可用的 CSS 变量与 Tailwind 映射。

**非目标（本波不做）**：shadcn/Konsta 组件接入、Storybook、基础组件库、真实页面（大厅/投注/钱包）、路由、数据请求、i18n、抽取 `packages/` 共享包。

## 2. 依据（锚点已核实）

| 来源 | 锚点 | 内容 |
|---|---|---|
| `博彩平台开发文档/README.md` | 一页决策摘要 | 前端 React 19 + TS + Vite；后台 React + shadcn/Radix；视觉 iOS/macOS 简约 |
| `03_前端UI设计规范.md` | §12 | `apps/web-h5/src/` 目录结构：app/components/features/lib/design/styles/schema-renderer |
| `27_视觉风格与后台体验规范.md` | §2.1 | 明暗两套令牌色值（bg/text/accent/semantic/庄闲和） |
| `27_视觉风格与后台体验规范.md` | §11.1 | 令牌到代码：tokens.json → tokens.css（明暗两套）→ tailwind preset |

## 3. 架构

```mermaid
flowchart LR
    TOKENS[tokens.json<br/>唯一来源 27§2.1] --> CSS[tokens.css<br/>:root 亮 + data-theme=dark 深]
    TOKENS --> TW[Tailwind 映射<br/>@theme 或 preset.js]
    CSS --> APP[冒烟首页 App.tsx<br/>验证令牌生效]
    TW --> APP
    APP --> BUILD[pnpm dev / build / test / typecheck]
    subgraph repo[apps/web-h5]
        TOKENS
        CSS
        TW
        APP
    end
```

## 4. 仓库形态

pnpm monorepo，本次只建 `apps/web-h5`；`packages/` 与 `apps/admin` 预留不建。

```
bcgame/
├── pnpm-workspace.yaml        # packages: apps/*, packages/*
├── package.json               # 根：workspace 统一脚本
├── tsconfig.base.json         # 共享 TS 严格配置
├── .npmrc / .gitignore        # 追加前端条目
└── apps/web-h5/
    ├── index.html
    ├── vite.config.ts
    ├── tsconfig.json
    ├── package.json
    └── src/
        ├── app/               # main.tsx + App.tsx（不装 router）
        ├── components/        # Button / BalancePill / OddsButton 雏形
        ├── features/          # 预留：lobby/wallet/game/betslip/records/promo/agent/profile
        ├── lib/               # 预留：api/ws/money/time/i18n/telemetry
        ├── design/            # tokens.json
        └── styles/            # tokens.css + tailwind 入口
```

## 5. 关键设计决策

### 5.1 设计令牌落地
- `design/tokens.json`：唯一来源，色值取 `27 §2.1`（明暗两套 + 庄/闲/和固定语义色）。
- `styles/tokens.css`：`:root` 亮色、`[data-theme="dark"]` 深色；`html` 默认 `data-theme="dark"`（C 端暗色优先，`03 §10`）。
- Tailwind 映射：实施时以 `pnpm view tailwindcss version` 核实最新稳定版——v4 用 CSS-first `@theme`，v3 用 `preset.js`；选型记录在实施回执。
- 不引入 style-dictionary（单套令牌手写产物即可，YAGNI；注释标注扩展路径）。

### 5.2 冒烟首页
一个 App 页：顶部余额 Pill + Button 四变体 + 一张卡片 + 庄/闲/和 OddsButton 雏形 + 明暗切换按钮。目的仅验证 dev/build/双主题令牌生效，**不是视觉验收对象**（本阶段无产品 DOM 可抄，visual-acceptance 不适用）。

### 5.3 测试
Vitest + @testing-library/react + jsdom；一个冒烟测试断言关键元素渲染。

### 5.4 依赖边界
- 装：react、react-dom、vite、typescript、tailwindcss、vitest、@testing-library/react、@testing-library/jest-dom、jsdom。
- 暂不装：React Router、TanStack Query、Zustand、React Hook Form、Zod、shadcn、Konsta、Storybook。

## 6. 验收标准

1. `pnpm install` 成功
2. `pnpm dev` 启动，首页可见令牌生效 UI
3. `pnpm build` 通过
4. `pnpm test` 全绿
5. `pnpm typecheck`（tsc --noEmit）通过

## 7. 风险与备注

- 环境：node/npm/pnpm 在 `/opt/homebrew/bin`（node@26），当前非交互 shell 的 PATH 未含该目录，命令须以 `export PATH="/opt/homebrew/bin:$PATH"` 前缀。
- Tailwind 版本漂移：文档 §11.1 写的是 v3 的 `preset.js` 产物；若实际安装 v4，则改用等价 CSS-first `@theme`，语义一致、产物不同，须在实施回执记录。
