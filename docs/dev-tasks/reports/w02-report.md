# W02 完成报告 — 账户安全域（KYC 完整 / 2FA / PII 加密）

- 分支：`feat/w02-auth-security`
- worktree：`/Users/hc/Documents/bcgame-w02`
- 基线：`origin/main` @ `e02eb32`
- 状态：验收命令全绿，未 push、未合并 main、未改 `cmd/auth` 与其他域包

---

## 1. 交付清单

### 1.1 新增包 `internal/cryptox`（AES-256-GCM 字段加密）

| 文件 | 内容 |
|---|---|
| `internal/cryptox/keyring.go` | 多版本 `Keyring`；密文格式 `vN:<base64url nonce>:<base64url ct‖tag>`；`New` / `NewFromEnv` / `Encrypt(String)` / `Decrypt(String)` / `Primary`；错误 `ErrInvalidKeys` / `ErrInvalidCiphertext` / `ErrUnknownVersion` / `ErrDecrypt` |
| `internal/cryptox/keyring_test.go` | 9 个单测：往返、随机 nonce、篡改、错密钥、密钥轮换（v2 读 v1、丢弃 v1 报 `ErrUnknownVersion`）、畸形密文、非法 keyring、env 解析与错误 |

要点：

- 密钥来自环境变量 `PII_ENCRYPTION_KEYS`（默认常量 `cryptox.DefaultKeysEnv`），格式 `v1:<base64-std 32B>,v2:<base64-std 32B>`；**第一条为主版本**（写新数据），所有版本都能解密（04 §5.4 双读单写）。
- 解密失败绝不回退明文（错密钥/篡改一律 `ErrDecrypt`）。

### 1.2 新增包 `internal/twofa`（RFC 6238 TOTP）

| 文件 | 内容 |
|---|---|
| `internal/twofa/totp.go` | SHA1 / 6 位 / 30s；`GenerateSecret`（160-bit，base32 无 padding）、`GenerateCode`、`Verify`（±1 步，返回匹配 step）、`VerifyUnused`（额外拒绝 `step <= lastUsedStep` 的重放）、`ProvisioningURI`（otpauth://） |
| `internal/twofa/totp_test.go` | 7 个单测：RFC 6238 附录 B 的 6 组固定时间向量的 6 位截断、±1 步窗口、窗口外拒绝、错误码、重放拒绝、密钥生成唯一性、URI 字段 |

### 1.3 `internal/auth`（迁移与安全能力）

| 文件 | 内容 |
|---|---|
| `db/auth/migrations/003_security.sql` | `user_2fa`（user_id PK、`secret_enc` 密文、`status` 1待激活/2已启用、`activated_at`、`last_used_step` 重放水位）、`session_tokens`（`token_hash`、`user_id`、`family_id`、`kind` 1access/2refresh、`expires_at`、`revoked_at`、`revoke_reason`、`rotated_from`）、`users.phone_cipher/email_cipher`、`kyc_records.doc_no_cipher/name_cipher`、`kyc_review_logs`（APPROVE/REJECT 只追加留痕） |
| `internal/auth/security.go` | 2FA：`EnrollTOTP`（otpauth URI，秘密只落密文；已激活拒绝重注册）、`ActivateTOTP`（首码确认，记 step）、`LoginWithTOTP`（密码 → TOTP → 签发轮换令牌）；Store：`UserExists`/`TOTPEnabled`/`UpsertTOTPEnrollment`/`GetTOTP`/`ActivateTOTP`/`ConsumeTOTPStep` |
| `internal/auth/session.go` | 会话：`LoginWithSession`、`RefreshSession`（原子轮换 + 重用检测整族吊销）、`RevokeSession`（refresh 吊销整族，access 仅自身）、`ValidateAccessToken`；Store：`GetSessionToken`/`RevokeTokenByID`/`RevokeTokenFamily`；access 15min / refresh 30d（10 号 §9 默认值） |
| `internal/auth/pii.go` | `SetContact`（cryptox 密文 + SHA-256 盲索引）、`GetContact`（按需解密）、`RevealKYCDoc`（合规角色解密 KYC 证件）；邮箱统一小写归一化 |
| `internal/auth/kyc.go`（改） | `SubmitKYC` 在配置 keyring 时额外写 `doc_no_cipher/name_cipher`；`ApproveKYC`/`RejectKYC` 改为事务内「状态迁移 + 追加 `kyc_review_logs`」 |
| `internal/auth/service.go`（改） | 新增 `keys`/`now` 字段、`NewServiceWithKeyring`；抽出共享 `authenticate`；`Login` 在账号启用 2FA 时返回 `Err2FARequired`（经 `user_credentials.totp_enabled` 镜像，001 schema 即可生效，旧路径无法绕过 2FA） |
| `internal/auth/errors.go`（改） | 新增 12 个导出错误（见 §4 API 清单） |
| `internal/auth/auth_test.go`（改） | 测试 helper：应用 001+002+003、注入确定性 keyring、连不上库由 Skip 改为 Fatal（README §1.3 不允许 skip） |

### 1.4 测试

| 文件 | 覆盖 |
|---|---|
| `internal/auth/security_test.go`（10 个） | enroll 密文落库/无 keyring/跨租户拒绝、activate 成功/错码/未注册、激活后拒绝重注册、`Login` 与 `LoginWithSession` 均被 2FA 拦截、`LoginWithTOTP` 成功/错码/错密码/未注册、重放拒绝 |
| `internal/auth/session_test.go`（11 个） | 签发两行令牌（只存 hash）、轮换与 `rotated_from`、重用检测整族吊销、access 不能当 refresh、过期、`ValidateAccessToken` 过期/未知、吊销 refresh 整族失效、吊销 access 仅自身、未知名、**并发刷新恰好一个赢家** |
| `internal/auth/pii_test.go`（9 个） | 手机/邮箱密文与盲索引、重复手机拒绝、空资料、无 keyring 拒绝、KYC 证件/姓名密文 + 旧 hash 列保留、`RevealKYCDoc`、历史 hash-only 记录返回 `ErrPIIUnavailable`、APPROVE/REJECT 审计行 |
| `internal/auth/flow_test.go`（1 个） | 全链路：enroll → activate → 密码登录被拒 → 2FA 登录 → refresh → 旧 refresh 重放整族失效 → 显式吊销 → 旧 token 失效 → PII 密文落库断言 |

合计：auth 46 个、cryptox 9 个、twofa 7 个，共 **62 个测试全部 PASS，0 SKIP**。

---

## 2. 验证证据（原始输出关键行）

```text
$ export PATH="/opt/homebrew/bin:$PATH"
$ gofmt -l ./internal/auth ./internal/cryptox ./internal/twofa
(无输出)

$ go vet ./internal/auth/ ./internal/cryptox/ ./internal/twofa/
(无输出，退出码 0)

$ go test ./internal/auth/ ./internal/cryptox/ ./internal/twofa/ -count=1
ok  	bcgame/internal/auth	4.852s
ok  	bcgame/internal/cryptox	0.403s
ok  	bcgame/internal/twofa	0.403s

$ go test ./internal/auth/ ./internal/cryptox/ ./internal/twofa/ -count=1 -v | grep -c "^--- SKIP"
0

$ go test ./cmd/auth/ -count=1        # 兼容性验证，未改动该包
ok  	bcgame/cmd/auth	1.484s
```

说明：`cmd/auth` 的测试 helper 只应用 001/002 迁移且构造 `NewService`（无 keyring），本次改动后仍全绿，证明「旧 schema + 旧构造器」路径向后兼容。

环境备注：验收过程中环境里原 54329 转发服务突然消失（connection refused）。按 README 「不允许 skip，应排查」，已用本机 postgresql@17 在 `~/bcgame-test-pgdata` 拉起独立集群（127.0.0.1:54329，trust，`bcgame_test` 库，`LC_ALL=C` 启动以规避 macOS 多线程 locale 报错）。该操作不影响 Homebrew 5432 实例，属本地可逆的基础设施操作，非仓库改动。

TDD 过程：cryptox/twofa 与 auth 全部先写测试并亲眼确认 RED（`undefined: ...` / 编译失败），再最小实现至 GREEN。

---

## 3. 偏差与设计取舍（对照任务书）

1. **旧 `Login` 原样保留，新增 `LoginWithSession` 签发可轮换令牌**：`cmd/auth/main_test.go` 只应用 001/002 迁移（该包不在本窗口所有权内，不可改），若 `Login` 直接写 `session_tokens` 会打爆旧 schema 测试。因此旧 `Login` 保持「sessions 表 + 不透明 token」语义；新网关走 `LoginWithSession`/`LoginWithTOTP`。**迁移说明**：旧 `Login` 产生的 token 没有 `session_tokens` 记录，无法 refresh/revoke/Validate，客户端需重新登录换取新令牌（已写入 GoDoc）。
2. **2FA 拦截放在旧 `Login` 也生效**：为避免旧接口绕过 2FA，激活时事务内镜像 `user_credentials.totp_enabled=true`（001 已有列），旧路径只查该列即可拦截，不依赖 003。
3. **`user_2fa.status` 口径**：10 号文档未给 2FA 专属状态码，采用 `1待激活 / 2已启用` 并在迁移注释中写明；KYC 状态沿用 002 的 `1待审 2通过 3拒绝 4过期`。
4. **TOTP 重放拒绝分两层**：`twofa.VerifyUnused` 为纯函数（可单测），auth 层把匹配 step 原子条件更新进 `user_2fa.last_used_step`（`WHERE last_used_step < $step`），保证跨进程/重启的持久防重放；并发登录只允许一个成功。
5. **`cryptox` 密文格式不含 AAD 字段**：任务书给定 `v1:<nonce>:<ciphertext>`，因此未做字段级 AAD 绑定（跨列互换密文在库内攻击面内不设防，GCM tag 仍保证完整性与防篡改）。升级到 `v2` 时可把 AAD（列名/用途）纳入格式；已按版本前缀预留算法敏捷性。
6. **PII 加密对 keyring 可选**：`NewService`（无 keyring）保持旧行为、旧 schema 可跑；生产/新网关必须用 `NewServiceWithKeyring`。KYC 旧列 `doc_no_enc/name_enc` 仍写 SHA-256（`uq_kyc_doc` 唯一索引与跨租户判定依赖 `doc_no_hash`），新增 `*_cipher` 为明文载荷。
7. **吊销语义**：吊销 refresh = 吊销整条 family（access 立即失效，满足 AUTH-025「踢出 ≤1s」）；吊销单个 access 只影响自身；重复吊销幂等。
8. **KYC 审核留痕**：`kyc_review_logs` 与状态迁移同事务，只追加；`RevealKYCDoc` 的解密审计事件留待事件总线（见 §5）。
9. **测试 helper 从 Skip 改 Fatal**：README §1.3 明确禁止集成测试 skip；本窗口 auth 测试已遵守。

---

## 4. 新增 / 变更的导出 API 清单（供 W01/W10 对齐）

### 4.1 新增导出（`internal/auth`）

| 符号 | 签名 | 用途 |
|---|---|---|
| `NewServiceWithKeyring` | `(store *Store, keys *cryptox.Keyring) *Service` | 生产构造器（2FA/PII 必需） |
| `(*Service).EnrollTOTP` | `(ctx, tenantID, userID string) (secret, otpauthURI string, err error)` | 2FA 注册，返回 otpauth URI；secret 仅此一次展示 |
| `(*Service).ActivateTOTP` | `(ctx, userID, code string) error` | 首码确认激活 |
| `(*Service).LoginWithTOTP` | `(ctx, tenantID, username, password, code string) (access, refresh string, err error)` | 2FA 登录挑战，签发轮换令牌 |
| `(*Service).LoginWithSession` | `(ctx, tenantID, username, password string) (access, refresh string, err error)` | 无 2FA 登录，签发轮换令牌（有 2FA 返回 `Err2FARequired`） |
| `(*Service).RefreshSession` | `(ctx, refreshToken string) (access, newRefresh string, err error)` | 轮换；重用 → 整族吊销 + `ErrSessionRevoked` |
| `(*Service).RevokeSession` | `(ctx, token string) error` | 登出/踢出；refresh 吊销整族 |
| `(*Service).ValidateAccessToken` | `(ctx, accessToken string) (userID string, err error)` | 网关鉴权中间件用 |
| `(*Service).SetContact` | `(ctx, userID, phone, email string) error` | PII 加密写入（空值不改） |
| `(*Service).GetContact` | `(ctx, userID string) (phone, email string, err error)` | 按需解密 |
| `(*Service).RevealKYCDoc` | `(ctx, recordID string) (docNo, name string, err error)` | 合规角色查看完整证件 |
| `(*Store).UserExists` / `TOTPEnabled` / `UpsertTOTPEnrollment` / `GetTOTP` / `ActivateTOTP` / `ConsumeTOTPStep` | — | 2FA 存储层 |
| `(*Store).GetSessionToken` / `RevokeTokenByID` / `RevokeTokenFamily` | — | 会话令牌存储层 |

新增导出错误：`Err2FARequired`、`Err2FAInvalidCode`、`Err2FANotEnrolled`、`Err2FAAlreadyActive`、`ErrKeyringMissing`、`ErrSessionInvalid`、`ErrSessionRevoked`、`ErrSessionExpired`、`ErrUserNotFound`、`ErrContactTaken`、`ErrKYCRecordNotFound`、`ErrPIIUnavailable`。

### 4.2 签名不变、行为增强

| 符号 | 变化 |
|---|---|
| `(*Service).Login` | 启用 2FA 的账号返回 `Err2FARequired`（不再签发 token）；其余语义不变，旧 token 兼容（不可 refresh/revoke，见 §3.1） |
| `(*Service).SubmitKYC` | 配 keyring 时额外写 `doc_no_cipher/name_cipher`；无 keyring 走旧语句（兼容 001/002 schema） |
| `(*Service).ApproveKYC` / `RejectKYC` | 同事务追加 `kyc_review_logs` |

### 4.3 新增包导出

- `internal/cryptox`：`Keyring`、`New`、`NewFromEnv`、`(*Keyring).Primary/Encrypt/EncryptString/Decrypt/DecryptString`、`DefaultKeysEnv`、`ErrInvalidKeys/ErrInvalidCiphertext/ErrUnknownVersion/ErrDecrypt`
- `internal/twofa`：`GenerateSecret`、`GenerateCode`、`Verify`、`VerifyUnused`、`ProvisioningURI`、`Digits`、`Period`、`ErrInvalidSecret`

### 4.4 数据库

- 新表：`user_2fa`、`session_tokens`、`kyc_review_logs`
- 新列：`users.phone_cipher`、`users.email_cipher`、`kyc_records.doc_no_cipher`、`kyc_records.name_cipher`

---

## 5. 遗留项 / 需要 lead 处理的申请

1. **W01 路由接线（申请）**：本窗口未改 `cmd/auth`。建议网关按 09 号规范挂载：
   - `POST /v1/auth/2fa/enroll` → `EnrollTOTP`（返回 otpauth URI）
   - `POST /v1/auth/2fa/activate` → `ActivateTOTP`
   - `POST /v1/auth/login`：无 2FA → `LoginWithSession`；`Err2FARequired` → 客户端补码 → `LoginWithTOTP`
   - `POST /v1/auth/refresh` → `RefreshSession`；`POST /v1/auth/logout`、`DELETE /v1/auth/sessions/{id}` → `RevokeSession`
   - 鉴权中间件 → `ValidateAccessToken`
   - `PATCH /v1/me`（联系方式）→ `SetContact`；`GET /v1/me` → `GetContact`；`GET /v1/admin/kyc/{id}/doc` → `RevealKYCDoc`
2. **密钥注入（申请/运维）**：部署配置需注入 `PII_ENCRYPTION_KEYS`（KMS/Secret，勿入 git）。轮换流程：前置新版本为主版本（`v2:...,v1:...`）→ 双读单写 → 懒迁移完再摘除 v1。`config` 包属冻结区，本窗口未接入。
3. **未实现（明确超出本窗口任务书）**：10 个一次性恢复码（AUTH-022）、设备信任/异地 step-up（AUTH-024）、密钥轮换的后台再加密任务（04 §5.4 步骤 3）、`session_tokens` 过期归档、`RevealKYCDoc` 解密审计事件（等 W04 事件总线）。
4. **测试库供给（环境）**：原 54329 转发服务消失，已在本机拉起 `~/bcgame-test-pgdata`（见 §2 备注）；lead 统一审计前请确认各窗口共享该实例，或恢复原容器方案。本进程不会自动随会话退出，如不需要可 `pg_ctl -D ~/bcgame-test-pgdata stop`。
5. **无冻结区改动、无新依赖**（TOTP 标准库自研；`go.mod` 未动），无 push。

---

## 6. 分支与 worktree

- 分支：`feat/w02-auth-security`（基于 `origin/main` `e02eb32`）
- worktree：`/Users/hc/Documents/bcgame-w02`
- 提交：本报告随窗口提交一起落在该分支（`feat(auth): ...`），未 push。
