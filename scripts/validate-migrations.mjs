#!/usr/bin/env node
// Dependency-free static validation for db/<domain>/migrations/NNN_*.sql assets.
// Migration files must not pin a schema: the connection search_path decides.
// Any unexpected parsing error fails closed (nonzero exit, never a clean report).
import { readdirSync, readFileSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { TextDecoder } from 'node:util'

const repoRoot = fileURLToPath(new URL('../', import.meta.url))
export const DEFAULT_DB_ROOT = path.join(repoRoot, 'db')

// ---------------------------------------------------------------------------
// Known legacy waivers. Auditable and deliberately exact: each entry names one
// domain, one file and one violation code. No wildcards, no whole-domain
// exemptions. Waivers are only ever applied to the repository's own db/ root,
// never to a root injected on the command line (so fixtures cannot be waived).
// Remove the entry as soon as the legacy numbering is repaired.
// ---------------------------------------------------------------------------
export const KNOWN_LEGACY_WAIVERS = [
  {
    domain: 'withdraw',
    file: '006_withdrawal_method_id.sql',
    code: 'duplicate-number',
    reason: '已知遗留：006_recon_indexes.sql 与 006_withdrawal_method_id.sql 共用编号 006。迁移资产静态校验窗口禁止改动/重命名 db/ 下的 SQL，待独立修复窗口补号后删除本条豁免。',
  },
]

const FILE_NAME = /^(\d{3})_([a-z0-9_]+)\.sql$/
const DOMAIN_NAME = /^[a-z0-9_]+$/
const ID = '"?[A-Za-z_][A-Za-z0-9_$]*"?'
const QUALIFIED = `${ID}\\.${ID}`

// Only look for schema-qualified identifiers in positions where a table/object
// name is expected. Alias/record references such as NEW.id or b.bet_id are not
// cross-schema references and must not be reported.
const QUALIFIED_CONTEXTS = [
  '\\bCREATE\\s+(?:OR\\s+REPLACE\\s+)?(?:TEMP(?:ORARY)?\\s+|UNLOGGED\\s+)?(?:TABLE|SEQUENCE|VIEW|MATERIALIZED\\s+VIEW|FUNCTION|PROCEDURE|TYPE|TRIGGER)\\s+(?:IF\\s+NOT\\s+EXISTS\\s+)?',
  '\\bALTER\\s+(?:TABLE|SEQUENCE|VIEW|MATERIALIZED\\s+VIEW|FUNCTION|PROCEDURE|TYPE)\\s+(?:IF\\s+EXISTS\\s+)?(?:ONLY\\s+)?',
  '\\bDROP\\s+(?:TABLE|SEQUENCE|VIEW|MATERIALIZED\\s+VIEW|FUNCTION|PROCEDURE|TYPE|INDEX|TRIGGER)\\s+(?:IF\\s+EXISTS\\s+)?(?:CONCURRENTLY\\s+)?',
  '\\b(?:INSERT\\s+INTO|DELETE\\s+FROM|TRUNCATE(?:\\s+TABLE)?|UPDATE|FROM|JOIN|REFERENCES|ON|INTO|ONLY|LOCK\\s+TABLE|COMMENT\\s+ON\\s+TABLE)\\s+(?:IF\\s+(?:NOT\\s+)?EXISTS\\s+)?(?:ONLY\\s+)?',
]

// Rules on code with comments AND string literals masked out.
const CODE_RULES = [
  { code: 'create-schema', label: 'CREATE SCHEMA', re: /\bCREATE\s+SCHEMA\b/gi },
  { code: 'search-path-assignment', label: 'SET/RESET search_path', re: /\b(?:SET|RESET)\s+(?:SESSION\s+|LOCAL\s+)?search_path\b/gi },
  { code: 'schema-object', label: '显式 SCHEMA 对象操作', re: /\b(?:ALTER|DROP)\s+SCHEMA\b|\bCOMMENT\s+ON\s+SCHEMA\b|\b(?:GRANT|REVOKE)\b[\s\S]{0,40}?\bON\s+SCHEMA\b/gi },
  { code: 'schema-qualified-reference', label: '跨 schema 限定对象名', re: new RegExp(`(?:${QUALIFIED_CONTEXTS.join('|')})(${QUALIFIED})`, 'gi') },
  { code: 'schema-qualified-cast', label: '跨 schema 限定类型', re: new RegExp(`::\\s*(${QUALIFIED})`, 'gi') },
]

// Rules on code with comments masked but string literals intact.
const LITERAL_RULES = [
  { code: 'search-path-set-config', label: "set_config('search_path')", re: /\bset_config\s*\(\s*'search_path'/gi },
]

function violation(at, code, reason) {
  return { path: at, code, reason }
}

function lineOf(text, index) {
  let line = 1
  for (let i = 0; i < index; i++) if (text[i] === '\n') line++
  return line
}

// Produce two aligned views of the SQL (line numbers stay identical to the
// source): noComments keeps string literals, code masks them. Handles line
// comments, nested block comments, single-quoted strings, quoted identifiers
// and dollar-quoted bodies (whose contents remain code and are still checked).
function lexSql(source) {
  let noComments = ''
  let code = ''
  let i = 0
  const blank = (c) => (c === '\n' ? '\n' : ' ')
  while (i < source.length) {
    const c = source[i]
    const next = source[i + 1]
    if (c === '$') {
      const tag = /^\$([A-Za-z_][A-Za-z0-9_]*)?\$/.exec(source.slice(i))
      if (tag) {
        for (const ch of tag[0]) { noComments += blank(ch); code += blank(ch) }
        i += tag[0].length
        continue
      }
    }
    if (c === '-' && next === '-') {
      while (i < source.length && source[i] !== '\n') { noComments += ' '; code += ' '; i++ }
      continue
    }
    if (c === '/' && next === '*') {
      let depth = 0
      while (i < source.length) {
        if (source[i] === '/' && source[i + 1] === '*') { depth++; noComments += '  '; code += '  '; i += 2; continue }
        if (source[i] === '*' && source[i + 1] === '/') { depth--; noComments += '  '; code += '  '; i += 2; if (depth === 0) break; continue }
        const ch = blank(source[i]); noComments += ch; code += ch; i++
      }
      if (depth !== 0) throw new Error('unterminated block comment')
      continue
    }
    if (c === "'") {
      noComments += "'"; code += ' '; i++
      let closed = false
      while (i < source.length) {
        if (source[i] === "'" && source[i + 1] === "'") { noComments += "''"; code += '  '; i += 2; continue }
        if (source[i] === "'") { noComments += "'"; code += ' '; i++; closed = true; break }
        noComments += source[i]; code += blank(source[i]); i++
      }
      if (!closed) throw new Error('unterminated string literal')
      continue
    }
    if (c === '"') {
      noComments += '"'; code += '"'; i++
      let closed = false
      while (i < source.length) {
        if (source[i] === '"' && source[i + 1] === '"') { noComments += '""'; code += '""'; i += 2; continue }
        if (source[i] === '"') { noComments += '"'; code += '"'; i++; closed = true; break }
        noComments += source[i]; code += source[i]; i++
      }
      if (!closed) throw new Error('unterminated quoted identifier')
      continue
    }
    noComments += c; code += c; i++
  }
  return { noComments, code }
}

function inspectContent(at, buffer) {
  const found = []
  if (buffer.length === 0) return [violation(at, 'empty-file', '迁移文件为空')]
  if (buffer[0] === 0xef && buffer[1] === 0xbb && buffer[2] === 0xbf) {
    found.push(violation(at, 'bom', '文件含 UTF-8 BOM'))
  }
  if (buffer.includes(0)) found.push(violation(at, 'nul', '文件含 NUL 字节'))
  let source
  try {
    source = new TextDecoder('utf-8', { fatal: true }).decode(buffer)
  } catch {
    return [...found, violation(at, 'invalid-utf8', '文件不是合法 UTF-8')]
  }
  if (!source.trim()) found.push(violation(at, 'empty-file', '迁移文件仅含空白字符'))
  const { noComments, code } = lexSql(source)
  for (const [text, rules] of [[code, CODE_RULES], [noComments, LITERAL_RULES]]) {
    for (const rule of rules) {
      rule.re.lastIndex = 0
      let match
      while ((match = rule.re.exec(text)) !== null) {
        // PL/pgSQL pseudo-records (NEW.col / OLD.col / TG_*) are record field
        // references, not schema-qualified object names.
        const left = /^"?([A-Za-z_][A-Za-z0-9_$]*)"?\./.exec(match[1] ?? '')
        const isRecordField = rule.code === 'schema-qualified-reference' &&
          left !== null && /^(?:NEW|OLD|TG_[A-Z0-9_]+)$/i.test(left[1])
        const detail = (match[0] || '').replace(/\s+/g, ' ').trim().slice(0, 80)
        if (!isRecordField) found.push(violation(at, rule.code, `硬编码 schema：${rule.label}（第 ${lineOf(text, match.index)} 行，匹配 "${detail}"）`))
        if (match[0].length === 0) rule.re.lastIndex++
      }
    }
  }
  return found
}

function padNumber(n) {
  return String(n).padStart(3, '0')
}

function inspectDomain(root, domain, summary) {
  const relDir = `${domain}/migrations`
  if (!DOMAIN_NAME.test(domain)) summary.violations.push(violation(domain, 'invalid-domain-name', `域名 ${domain} 不符合 ^[a-z0-9_]+$`))
  const dir = path.join(root, domain, 'migrations')
  let entries
  try {
    entries = readdirSync(dir, { withFileTypes: true })
  } catch {
    summary.violations.push(violation(relDir, 'missing-migrations-dir', '域缺少 migrations 目录'))
    return
  }
  if (entries.length === 0) {
    summary.violations.push(violation(relDir, 'empty-domain', '域的 migrations 目录为空'))
    return
  }
  const names = []
  for (const entry of entries.sort((a, b) => a.name.localeCompare(b.name))) {
    const at = `${relDir}/${entry.name}`
    if (!entry.isFile()) {
      summary.violations.push(violation(at, 'unexpected-entry', 'migrations 目录中存在非文件条目'))
      continue
    }
    const match = FILE_NAME.exec(entry.name)
    if (!match) {
      summary.violations.push(violation(at, 'invalid-filename', `文件名不符合 ^\\d{3}_[a-z0-9_]+\\.sql$`))
      continue
    }
    names.push({ name: entry.name, number: Number(match[1]), at })
  }
  summary.files += names.length
  const seen = new Map()
  const duplicates = []
  for (const item of names) {
    if (seen.has(item.number)) duplicates.push({ ...item, other: seen.get(item.number).name })
    else seen.set(item.number, item)
  }
  for (const dup of duplicates) {
    summary.violations.push(violation(dup.at, 'duplicate-number', `编号 ${padNumber(dup.number)} 重复（已存在 ${dup.other}）`))
  }
  // Continuity is only meaningful once the numbers are unique; a duplicate is
  // already reported above and the repair must renumber before gaps are judged.
  if (duplicates.length === 0 && names.length > 0) {
    for (let n = 1; n <= names.length; n++) {
      if (!seen.has(n)) summary.violations.push(violation(relDir, 'missing-number', `编号不连续：缺少 ${padNumber(n)}（应有 001..${padNumber(names.length)}）`))
    }
  }
  for (const item of names) {
    let buffer
    try {
      buffer = readFileSync(path.join(dir, item.name))
    } catch (error) {
      summary.violations.push(violation(item.at, 'unreadable-file', `无法读取文件：${error.message}`))
      continue
    }
    summary.violations.push(...inspectContent(item.at, buffer))
  }
}

function applyWaivers(summary) {
  const used = new Set()
  summary.violations = summary.violations.filter((item) => {
    const index = KNOWN_LEGACY_WAIVERS.findIndex((w, i) =>
      !used.has(i) && w.code === item.code && item.path === `${w.domain}/migrations/${w.file}`)
    if (index === -1) return true
    used.add(index)
    const w = KNOWN_LEGACY_WAIVERS[index]
    summary.waived.push({ path: item.path, code: item.code, reason: item.reason, domain: w.domain, file: w.file, waiver: w.reason })
    return false
  })
  summary.unusedWaivers = KNOWN_LEGACY_WAIVERS.filter((_, i) => !used.has(i))
    .map((w) => ({ domain: w.domain, file: w.file, code: w.code, reason: w.reason }))
}

export function validateMigrations(dbRoot = DEFAULT_DB_ROOT, options = {}) {
  const root = path.resolve(dbRoot)
  const summary = { root, domains: [], files: 0, violations: [], waived: [] }
  let entries
  try {
    entries = readdirSync(root, { withFileTypes: true })
  } catch (error) {
    summary.violations.push(violation(root, 'db-root-unreadable', `无法读取 db 根目录：${error.message}`))
    return summary
  }
  summary.domains = entries.filter((e) => e.isDirectory() && !e.name.startsWith('.')).map((e) => e.name).sort()
  for (const domain of summary.domains) inspectDomain(root, domain, summary)
  if (options.waiversEnabled === true) applyWaivers(summary)
  return summary
}

function main(args) {
  if (args.length > 1) throw new Error('usage: validate-migrations.mjs [DB_ROOT]')
  const dbRoot = args.length === 1 ? path.resolve(args[0]) : DEFAULT_DB_ROOT
  // Legacy waivers describe the repository's own db/ tree only.
  const waiversEnabled = path.resolve(dbRoot) === path.resolve(DEFAULT_DB_ROOT)
  const summary = validateMigrations(dbRoot, { waiversEnabled })
  console.log(JSON.stringify(summary, null, 2))
  if (waiversEnabled && summary.waived.length) {
    console.error(`known legacy waivers applied: ${summary.waived.length} (see waived[] in the JSON summary)`)
  }
  if (summary.violations.length) process.exitCode = 1
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    main(process.argv.slice(2))
  } catch (error) {
    // Fail closed: never emit a clean report when parsing blows up.
    console.log(JSON.stringify({
      root: path.resolve(process.argv[2] ?? DEFAULT_DB_ROOT),
      domains: [], files: 0,
      violations: [violation(path.resolve(process.argv[2] ?? DEFAULT_DB_ROOT), 'validation-error', `校验异常，fail closed：${error.message}`)],
      waived: [],
    }, null, 2))
    process.exitCode = 2
  }
}
