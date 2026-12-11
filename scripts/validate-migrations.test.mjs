import test from 'node:test'
import assert from 'node:assert/strict'
import { mkdtempSync, mkdirSync, writeFileSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { spawnSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'
import { DEFAULT_DB_ROOT, KNOWN_LEGACY_WAIVERS, validateMigrations } from './validate-migrations.mjs'

const root = fileURLToPath(new URL('../', import.meta.url))
const cli = path.join(root, 'scripts/validate-migrations.mjs')

const SQL = '-- 说明：schema 由连接 search_path 决定，本迁移不硬编码 schema。\nCREATE TABLE widgets (id bigint PRIMARY KEY);\n'

// Build an isolated db root. domains = { name: { filename: content } | null }.
// null means an existing but empty migrations directory.
function fixture(t, domains) {
  const dir = mkdtempSync(path.join(tmpdir(), 'migration-assets-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  for (const [domain, files] of Object.entries(domains)) {
    const migrations = path.join(dir, domain, 'migrations')
    mkdirSync(migrations, { recursive: true })
    for (const [name, content] of Object.entries(files ?? {})) writeFileSync(path.join(migrations, name), content)
  }
  return dir
}

function runCli(dbRoot) {
  const args = dbRoot === undefined ? [cli] : [cli, dbRoot]
  const result = spawnSync(process.execPath, args, { encoding: 'utf8' })
  let summary = null
  try { summary = JSON.parse(result.stdout) } catch { /* reported by the assertions below */ }
  return { status: result.status, stdout: result.stdout, stderr: result.stderr, summary }
}

function codes(summary) {
  return summary.violations.map((v) => v.code)
}

test('全通过：合法的域清单、连续编号与不含硬编码 schema 的 SQL', (t) => {
  const dir = fixture(t, {
    auth: {
      '001_init.sql': SQL,
      '002_kyc.sql': '-- SET search_path 仅出现在注释里\nALTER TABLE widgets ADD COLUMN kyc text;\n',
      '003_security.sql': "INSERT INTO permissions(code) VALUES ('games.view');\n",
    },
    ledger: {
      '001_init.sql': 'DO $$\nBEGIN\n  IF NEW.id IS DISTINCT FROM OLD.id THEN\n    RAISE NOTICE \'changed\';\n  END IF;\nEND $$;\n',
    },
  })
  const summary = validateMigrations(dir)
  assert.deepEqual(summary.violations, [])
  assert.deepEqual(summary.domains, ['auth', 'ledger'])
  assert.equal(summary.files, 4)
  const result = runCli(dir)
  assert.equal(result.status, 0, result.stdout + result.stderr)
  assert.equal(result.summary.files, 4)
  assert.deepEqual(result.summary.violations, [])
})

test('非法文件名：不符合 ^\\d{3}_[a-z0-9_]+\\.sql$ 的文件逐条上报', (t) => {
  const dir = fixture(t, {
    auth: {
      // MACOS filesystems are case-insensitive: do not pair 001_init.sql with
      // 001_Init.sql in one directory or one silently overwrites the other.
      '002_good.sql': SQL,
      '01_init.sql': SQL,
      '001_Init.sql': SQL,
      '001_bad-name.sql': SQL,
      'notes.txt': SQL,
    },
  })
  const summary = validateMigrations(dir)
  assert.equal(codes(summary).filter((c) => c === 'invalid-filename').length, 4)
  for (const name of ['01_init.sql', '001_Init.sql', '001_bad-name.sql', 'notes.txt']) {
    assert.ok(summary.violations.some((v) => v.path === `auth/migrations/${name}` && /文件名/.test(v.reason)), name)
  }
  assert.equal(runCli(dir).status, 1)
})

test('编号缺号：001、003 时必须报缺少 002', (t) => {
  const dir = fixture(t, { auth: { '001_init.sql': SQL, '003_security.sql': SQL } })
  const summary = validateMigrations(dir)
  assert.ok(summary.violations.some((v) => v.code === 'missing-number' && /002/.test(v.reason)), JSON.stringify(summary.violations))
  assert.equal(runCli(dir).status, 1)
})

test('编号重号：重复 006 必须上报，且注入根目录不受真实仓库豁免影响', (t) => {
  // Same domain / filenames as the real legacy case: proves waivers are gated
  // to the repository db root and cannot silently hide fixture violations.
  const dir = fixture(t, {
    withdraw: {
      '001_init.sql': SQL,
      '002_payout.sql': SQL,
      '006_recon_indexes.sql': SQL,
      '006_withdrawal_method_id.sql': SQL,
    },
  })
  const summary = validateMigrations(dir)
  assert.ok(summary.violations.some((v) => v.code === 'duplicate-number' &&
    v.path === 'withdraw/migrations/006_withdrawal_method_id.sql' && /006/.test(v.reason)), JSON.stringify(summary.violations))
  assert.deepEqual(summary.waived, [])
  const result = runCli(dir)
  assert.equal(result.status, 1)
  assert.deepEqual(result.summary.waived, [])
})

test('硬编码 schema：逐类模式均被检出', (t) => {
  const cases = [
    ['CREATE SCHEMA foo;\n', 'create-schema'],
    ['SET search_path TO foo;\n', 'search-path-assignment'],
    ['SET LOCAL search_path = foo;\n', 'search-path-assignment'],
    ['ALTER ROLE app SET search_path = foo;\n', 'search-path-assignment'],
    ["SELECT set_config('search_path', 'foo', false);\n", 'search-path-set-config'],
    ['CREATE TABLE foo.widgets (id bigint);\n', 'schema-qualified-reference'],
    ['ALTER TABLE foo.widgets ADD COLUMN x text;\n', 'schema-qualified-reference'],
    ['ALTER TABLE IF EXISTS "foo"."widgets" ADD COLUMN x text;\n', 'schema-qualified-reference'],
    ['INSERT INTO foo.widgets (id) VALUES (1);\n', 'schema-qualified-reference'],
    ['SELECT * FROM foo.widgets;\n', 'schema-qualified-reference'],
    ['CREATE INDEX idx ON foo.widgets (id);\n', 'schema-qualified-reference'],
    ['DROP TABLE IF EXISTS foo.widgets;\n', 'schema-qualified-reference'],
    ['COMMENT ON SCHEMA foo IS \'x\';\n', 'schema-object'],
    ['SELECT 1::foo.mytype;\n', 'schema-qualified-cast'],
  ]
  for (const [content, code] of cases) {
    const dir = fixture(t, { auth: { '001_init.sql': content } })
    const summary = validateMigrations(dir)
    assert.ok(summary.violations.some((v) => v.code === code || v.code === 'schema-qualified-reference'),
      `${code} <- ${content.trim()}: ${JSON.stringify(summary.violations)}`)
    assert.equal(runCli(dir).status, 1, content.trim())
  }
})

test('硬编码 schema 排除注释与字符串字面量中的说明文字', (t) => {
  const dir = fixture(t, {
    auth: {
      '001_init.sql': [
        '-- CREATE SCHEMA foo; SET search_path TO foo;',
        '-- 与 001_init.sql 相同：schema 由连接 search_path 决定，本迁移不硬编码。',
        '/* CREATE TABLE foo.bar (id int); */',
        '-- 文档：docs/superpowers/specs/2026-12-01-design.md §3.2',
        SQL,
        "INSERT INTO permissions(code) VALUES ('games.view'), ('cms.home.banner');\n",
        'CREATE FUNCTION f() RETURNS trigger LANGUAGE plpgsql AS $$\n',
        'BEGIN\n  IF NEW.id IS DISTINCT FROM OLD.id THEN RETURN NEW; END IF;\nEND $$;\n',
      ].join('\n'),
    },
  })
  assert.deepEqual(validateMigrations(dir).violations, [])
  assert.equal(runCli(dir).status, 0)
})

test('空文件：零字节与纯空白都算不合法', (t) => {
  const dir = fixture(t, { auth: { '001_init.sql': '' }, ledger: { '001_init.sql': '  \n\n' } })
  const summary = validateMigrations(dir)
  assert.equal(codes(summary).filter((c) => c === 'empty-file').length, 2)
  assert.equal(runCli(dir).status, 1)
})

test('空域目录：migrations 目录存在但没有任何迁移', (t) => {
  const dir = fixture(t, { auth: null })
  const summary = validateMigrations(dir)
  assert.ok(summary.violations.some((v) => v.code === 'empty-domain' && v.path === 'auth/migrations'), JSON.stringify(summary.violations))
  assert.equal(runCli(dir).status, 1)
})

test('根目录不存在：输出合法 JSON 摘要并非零退出', (t) => {
  const dir = fixture(t, {})
  const missing = path.join(dir, 'absent-db')
  const result = runCli(missing)
  assert.equal(result.status, 1)
  assert.equal(result.summary.domains.length, 0)
  assert.equal(result.summary.files, 0)
  assert.ok(result.summary.violations.some((v) => v.code === 'db-root-unreadable' && v.path === missing))
})

test('BOM、NUL 与非法 UTF-8 均被拒绝', (t) => {
  const dir = fixture(t, {
    auth: { '001_init.sql': Buffer.concat([Buffer.from([0xef, 0xbb, 0xbf]), Buffer.from(SQL)]) },
    ledger: { '001_init.sql': Buffer.from(`${SQL}\0`) },
    report: { '001_init.sql': Buffer.from([0x41, 0xff, 0xfe, 0x0a]) },
  })
  const found = codes(validateMigrations(dir))
  assert.ok(found.includes('bom'))
  assert.ok(found.includes('nul'))
  assert.ok(found.includes('invalid-utf8'))
  assert.equal(runCli(dir).status, 1)
})

test('解析异常 fail closed：未闭合的字符串/块注释以非零退出且输出 JSON', (t) => {
  for (const content of ["SELECT 'unterminated;\n", '/* unterminated\nSELECT 1;\n']) {
    const dir = fixture(t, { auth: { '001_init.sql': content } })
    const result = runCli(dir)
    assert.equal(result.status, 2, content)
    assert.ok(result.summary.violations.some((v) => v.code === 'validation-error' && /fail closed/.test(v.reason)))
  }
})

test('真实仓库 db/：17 域 84 文件，无 violations，遗留豁免精确且可审计', () => {
  const result = runCli()
  assert.equal(result.status, 0, result.stdout + result.stderr)
  const summary = result.summary
  assert.equal(summary.domains.length, 17)
  assert.equal(summary.files, 84)
  assert.deepEqual(summary.violations, [])
  assert.equal(summary.waived.length, 1)
  assert.deepEqual(summary.unusedWaivers, [])
  assert.equal(KNOWN_LEGACY_WAIVERS.length, 1)
  const waiver = KNOWN_LEGACY_WAIVERS[0]
  assert.equal(waiver.domain, 'withdraw')
  assert.equal(waiver.file, '006_withdrawal_method_id.sql')
  assert.equal(waiver.code, 'duplicate-number')
  assert.equal(summary.waived[0].path, `${waiver.domain}/migrations/${waiver.file}`)
  assert.equal(summary.waived[0].waiver, waiver.reason)
  assert.ok(/006/.test(waiver.reason))
  for (const value of [waiver.domain, waiver.file, waiver.code]) {
    assert.ok(!/[*?]/.test(value), '豁免项不得使用通配符')
  }
  assert.match(result.stderr, /known legacy waivers applied: 1/)
})

test('默认根目录指向仓库自身 db/', () => {
  assert.equal(path.resolve(DEFAULT_DB_ROOT), path.join(root, 'db'))
})
