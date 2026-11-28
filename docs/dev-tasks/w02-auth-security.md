# W02 · 账户安全域（KYC 完整 / 2FA / PII 加密）

> 启动前：读 `docs/dev-tasks/README.md`；worktree：`git worktree add ../bcgame-w02 -b feat/w02-auth-security origin/main`。

## 目标

在既有注册/登录/KYC 骨架上补齐安全能力：PII 字段级加密、TOTP 两步验证、会话令牌轮换与吊销、KYC 审核留痕。保持 `internal/auth` 既有导出 API 向后兼容（其他窗口/网关依赖）。

## 背景文档（先读）

- `博彩平台开发文档/10_账户与身份域.md`（KYC 等级、状态机）
- `博彩平台开发文档/04_通信加密与密钥体系.md`（字段加密与密钥分层）
- `博彩平台开发文档/29_业务规则与领域模型总纲.md`（账户/KYC 状态口径）
- 代码：`internal/auth/`（auth.go、kyc、迁移 001/002）、`db/auth/migrations/`

## 所有权（只能修改）

- `internal/auth/`、`db/auth/`、新增 `internal/cryptox/`、新增 `internal/twofa/`
- 测试 schema：沿用 `auth`，新增独立测试用 `auth_2fa`/`cryptox`/`twofa` 等前缀

## 交付物

1. `internal/cryptox`：AES-256-GCM 字段加密（密钥来自环境变量，格式 `v1:<nonce>:<ciphertext>`），Encrypt/Decrypt + 密钥轮换读取（多版本密钥表，按前缀解密）；单测覆盖篡改/错密钥/轮换。
2. `internal/twofa`：RFC 6238 TOTP（SHA1/6 位/30s），生成密钥、生成/校验验证码（±1 步窗口 + 重放拒绝），单测用固定时间向量。
3. `internal/auth`：
   - 迁移 `003_security.sql`：`user_2fa`（user_id PK、secret 加密、status、activated_at）、`session_tokens`（token_hash、user_id、expires_at、revoked_at、rotated_from）等，按 10 号口径命名；
   - 2FA 流程：enroll（返回 otpauth URI）→ activate（首码确认）→ 登录 challenge 校验；
   - 会话：登录签发可轮换令牌，refresh 作废旧令牌、吊销接口；旧接口保持兼容（旧 token 仍可用或给出明确迁移说明）。
   - PII：新增手机号/邮箱/证件号密文列（经 `cryptox`），查询按需解密；**日志与错误信息不得输出明文 PII**。
4. 测试：crypto/totp 单测；auth 集成测试（enroll→activate→登录 challenge→refresh→revoke→旧令牌失效；PII 密文落库断言）。

## 验收

- `export PATH="/opt/homebrew/bin:$PATH"; gofmt -l ./internal/auth ./internal/cryptox ./internal/twofa` 无输出
- `go vet ./internal/auth/ ./internal/cryptox/ ./internal/twofa/`
- `go test ./internal/auth/ ./internal/cryptox/ ./internal/twofa/ -count=1` 全绿且不 skip

## 禁止

- 不修改 `cmd/auth`（W01 会改造网关层；如需路由改动写入报告申请）；不改其他域包；不新增第三方依赖（TOTP 自行实现）；不打印 PII；不跑 `go test ./...`；不 push。

## 报告

`docs/dev-tasks/reports/w02-report.md`；并列出「新增/变更的导出 API」清单供 W01/W10 对齐。
