# 25 · 会员等级与 VIP 体系 开发文档

> 覆盖：成长值、等级、权益、升级/保级/降级、专属服务、与限额/返水/提现的联动。
> 关联：10（账号）、11（限额）、13（提现）、15（返水/生日礼）、18（专属客服）、23（指标）。
> 底线：**等级只能由可复算的成长值决定，不能手工随意改级；所有权益必须可配置、可追溯。**

---

## 1. 等级模型

| 等级 | 名称 | 成长值门槛（示例） | 定位 |
|---|---|---|---|
| 0 | 普通 | 0 | 新用户 |
| 1 | 铜 | 1,000 | 轻度 |
| 2 | 银 | 5,000 | 常规 |
| 3 | 金 | 20,000 | 活跃 |
| 4 | 铂金 | 60,000 | 高活跃 |
| 5 | 钻石 | 150,000 | 高价值 |
| 6 | 黑卡 | 400,000 | VIP |
| 7 | 私享 | 1,000,000 | 超高价值 |

**规则**

- 门槛必须单调递增，由配置定义。
- 等级变更由系统计算，人工调整需双人审批并留原因。
- 等级只影响"权益参数"，不影响资金真相。

---

## 2. 成长值

### 2.1 来源与权重

| 来源 | 计算 | 权重（示例） | 上限 |
|---|---|---|---|
| 有效投注 | 每 100 元有效投注 = 1 成长值 | 1.0 | 无 |
| 充值 | 每 100 元净充值 = 1 成长值 | 0.5 | 单月上限 |
| 活跃 | 每日有效登录 +1 | 固定 | 31/月 |
| 活动 | 特定活动奖励 | 配置 | 按活动 |

**口径**

- 有效投注与返水/打码口径一致（排除和局、撤销、低赔率）。
- 净充值 = 充值 − 提现，按到账时间。
- 退款/撤单/撤销注单 → 扣减对应成长值。
- 多币种按折算币种计算，汇率快照。

### 2.2 计算

| 项 | 规则 |
|---|---|
| 频率 | T+1 批量；关键事件可实时累加（可选） |
| 幂等 | 按 `(user_id, source_type, source_id)` 唯一 |
| 迟到事件 | 允许补算，窗口 7 天 |
| 重算 | 可按周期全量重算，结果覆盖但不改历史流水 |
| 精度 | 整数成长值；小数四舍五入规则固定 |

---

## 3. 升级、保级、降级

| 项 | 规则 |
|---|---|
| 升级 | 达到门槛即时升级（T+1 生效）；发晋级礼 + 通知 |
| 保级 | 按自然月/90 天周期考核；达到保级线保留 |
| 降级 | 未达保级线 → 次月降 1 级；不跨级下降 |
| 保护期 | 新等级 30 天内不降级 |
| 手工调整 | 仅主管 + 财务双人审批；必须写原因 |
| 权益生效 | 升级即时；降级在下周期首日 |
| 历史 | 每次变更写 `vip_history`，可追溯 |

**保级线** = 当前等级门槛 × 保级系数（如 60%），按周期内新增成长值计算。

---

## 4. 权益矩阵

| 权益 | 说明 | 联动 |
|---|---|---|
| 返水加成 | 基础返水 × (1 + 加成) | 15 |
| 提现额度 | 单笔/单日上限提升 | 13 |
| 提现次数 | 单日次数提升 | 13 |
| 审核加速 | 进入优先队列 | 13 |
| 专属客服 | 专属坐席/通道 | 18 |
| 生日礼 | 生日当月可领 | 15 |
| 晋级礼 | 升级一次性 | 15 |
| 专属活动 | 仅 VIP 可见 | 15/19 |
| 限额提升 | 投注/充值限额 | 11/12 |
| 汇率优惠 | 点差减免 | 11 |

**要求**：权益以参数形式存在（数值/开关），不得在代码中写 `if vip >= 5` 的业务分支；统一由权益服务返回。

---

## 5. 功能点明细

| ID | 功能 | 规则 | 异常/边界 | 验收 |
|---|---|---|---|---|
| VIP-001 | 等级配置 | 门槛、名称、图标、多语言 | 门槛非递增 → 拒绝 | 校验 |
| VIP-002 | 权益配置 | 按等级配置参数；支持灰度 | 缺省 → 用下级 | 可回滚 |
| VIP-003 | 成长值累计 | 事件驱动 + T+1 批量；幂等 | 重复 → 忽略 | 准确 |
| VIP-004 | 撤销扣减 | 注单撤销/退款 → 扣减 | 不足 → 扣到 0 | 不为负 |
| VIP-005 | 升级 | 达阈值即时；发礼 + 通知 | 并发升级 → 幂等 | 只升一次 |
| VIP-006 | 保级考核 | 周期任务；计算新增成长值 | 数据延迟 → 顺延 | 准确 |
| VIP-007 | 降级 | 次月降 1 级；保护期 | 手工冻结等级 → 跳过 | 规则生效 |
| VIP-008 | 权益查询 | 返回当前等级与全部权益 | 缓存 ≤ 5min | 一致 |
| VIP-009 | 进度展示 | 当前成长值/下一级差额 | — | 准确 |
| VIP-010 | 手工调整 | 双人审批 + 原因 + 审计 | 无审批 → 拒绝 | 留痕 |
| VIP-011 | 到期提醒 | 保级期结束前 7 天提醒 | — | 到达 |
| VIP-012 | 专属客服 | 按等级路由 | 无坐席 → 兜底 | 生效 |

---

## 6. 状态机

```
等级：
  L_n ──成长值达 L_{n+1} 门槛──▶ L_{n+1}（即时）
  L_n ──周期考核未达保级线──▶ L_{n-1}（次月）
  L_n ──手工冻结──▶ L_n（冻结，跳过考核）
  L_n ──手工调整──▶ L_m（审批后）
```

---

## 7. 数据模型

```sql
CREATE TABLE vip_levels (
  level         smallint PRIMARY KEY,
  code          text NOT NULL UNIQUE,
  name_i18n     jsonb NOT NULL,
  threshold     bigint NOT NULL,
  keep_ratio_bp int NOT NULL DEFAULT 6000,   -- 保级系数
  icon_url      text,
  status        smallint NOT NULL DEFAULT 1
);

CREATE TABLE vip_benefits (
  level         smallint NOT NULL REFERENCES vip_levels(level),
  benefit_key   text NOT NULL,               -- rebate_bonus_bp / withdraw_max_minor ...
  value         jsonb NOT NULL,
  effective_at  timestamptz NOT NULL,
  PRIMARY KEY (level, benefit_key, effective_at)
);

CREATE TABLE vip_progress (
  user_id       text PRIMARY KEY,
  level         smallint NOT NULL,
  growth_total  bigint NOT NULL DEFAULT 0,
  growth_period bigint NOT NULL DEFAULT 0,   -- 当前考核周期
  period_start  date NOT NULL,
  period_end    date NOT NULL,
  level_since   timestamptz NOT NULL,
  protected_until timestamptz,
  updated_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE vip_growth_ledger (
  id            bigserial PRIMARY KEY,
  user_id       text NOT NULL,
  source_type   text NOT NULL,               -- turnover/deposit/active/promo/adjust
  source_id     text NOT NULL,
  growth        bigint NOT NULL,             -- 可为负（撤销）
  created_at    timestamptz NOT NULL DEFAULT now(),
  UNIQUE (user_id, source_type, source_id)
);
CREATE INDEX ON vip_growth_ledger (user_id, created_at DESC);

CREATE TABLE vip_history (
  id            bigserial PRIMARY KEY,
  user_id       text NOT NULL,
  from_level    smallint NOT NULL,
  to_level      smallint NOT NULL,
  reason        text NOT NULL,               -- upgrade/downgrade/manual/keep
  operator_id   text,
  created_at    timestamptz NOT NULL DEFAULT now()
);
```

---

## 8. 接口

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/v1/me/vip` | 当前等级、成长值、进度、权益 |
| GET | `/v1/me/vip/history` | 等级变更历史 |
| GET | `/v1/vip/levels` | 等级与权益说明（公开） |
| GET | `/v1/admin/vip/levels` | 后台配置 |
| POST | `/v1/admin/vip/levels` | 修改等级/权益 |
| POST | `/v1/admin/vip/{user_id}/adjust` | 手工调整（审批） |
| GET | `/v1/admin/vip/progress` | 批量查询 |

**权益响应**

```json
{
  "data": {
    "level": 4,
    "name": "铂金",
    "growth_total": 72300,
    "next_level": 5,
    "next_threshold": 150000,
    "benefits": {
      "rebate_bonus_bp": 1500,
      "withdraw_max_minor": 20000000,
      "withdraw_daily_count": 10,
      "priority_review": true,
      "dedicated_support": true
    }
  }
}
```

---

## 9. 配置键

| 键 | 默认 | 说明 |
|---|---|---|
| `vip.growth.turnover_per_point` | 10000 | 每多少最小单位 = 1 成长值 |
| `vip.growth.deposit_weight_bp` | 5000 | 充值权重 |
| `vip.growth.active_daily` | 1 | 每日活跃成长值 |
| `vip.keep.cycle` | `monthly` | 考核周期 |
| `vip.keep.ratio_bp` | 6000 | 保级系数 |
| `vip.protect_days` | 30 | 新等级保护期 |
| `vip.downgrade.max_steps` | 1 | 单次最多降级 |
| `vip.calc.delay_days` | 1 | 计算延迟 |
| `vip.benefit.cache_ttl_sec` | 300 | 权益缓存 |

---

## 10. 验收清单

- [ ] 成长值可复算，口径与有效投注/净充值一致
- [ ] 撤销注单/退款可扣减成长值，且不为负
- [ ] 升级幂等，只发一次晋级礼
- [ ] 保级考核准确，降级只降一级
- [ ] 新等级保护期生效
- [ ] 权益全部配置化，无代码硬编码等级判断
- [ ] 手工调级需双人审批 + 审计
- [ ] 权益变更 ≤ 5min 生效
- [ ] 等级历史可追溯
- [ ] 专属客服路由生效，无坐席有兜底
