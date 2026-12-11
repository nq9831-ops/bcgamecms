#!/usr/bin/env node
// Dependency-free coverage check between contracts/fullend/openapi.yaml and
// docs/api-examples.md. The YAML reader is a deliberately narrow line/indent
// parser for the top-level `paths` mapping; unsupported YAML features fail
// closed instead of being guessed at.
import { readFileSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

export const DEFAULT_ROOT = fileURLToPath(new URL('../', import.meta.url))
export const CONTRACT_FILE = 'contracts/fullend/openapi.yaml'
export const DOC_FILE = 'docs/api-examples.md'
export const API_PREFIX = '/v1'

const HTTP_METHODS = ['get', 'post', 'put', 'patch', 'delete', 'head', 'options', 'trace']
const METHOD_SET = new Set(HTTP_METHODS)
const UPPER_METHOD_SET = new Set(HTTP_METHODS.map((method) => method.toUpperCase()))
// Non-operation keys allowed directly under a Path Item Object.
const PATH_ITEM_FIELDS = new Set(['$ref', 'summary', 'description', 'servers', 'parameters'])

function stripComment(line) {
  let quote = null
  for (let i = 0; i < line.length; i++) {
    const char = line[i]
    if (quote) {
      if (char === quote && line[i - 1] !== '\\') quote = null
    } else if (char === '"' || char === "'") {
      quote = char
    } else if (char === '#' && (i === 0 || /\s/.test(line[i - 1]))) {
      return line.slice(0, i)
    }
  }
  return line
}

function failClosed(body, line) {
  if (/^(?:---|\.\.\.|%)/.test(body)) {
    throw new Error(`line ${line}: unsupported YAML feature (document marker or directive): ${body}`)
  }
  if (/<<:/.test(body) || /^\?\s/.test(body)) {
    throw new Error(`line ${line}: unsupported YAML mapping feature: ${body}`)
  }
  if (/(?:^|[\s:[{,\-])[&*!][A-Za-z0-9_.-]/.test(body)) {
    throw new Error(`line ${line}: unsupported YAML anchor, alias or tag: ${body}`)
  }
}

/**
 * Parse the top-level `paths` mapping of the OpenAPI contract.
 * Returns { prefix, paths, operations } with prefixed paths and uppercase methods.
 * Throws on anything the narrow parser cannot represent (fail closed).
 */
export function parseContractOperations(source) {
  const rows = []
  source.replaceAll('\r\n', '\n').split('\n').forEach((raw, index) => {
    const line = index + 1
    if (raw.includes('\t')) throw new Error(`line ${line}: tabs are not supported`)
    const content = stripComment(raw).trimEnd()
    if (!content.trim()) return
    const indent = content.match(/^ */)[0].length
    if (indent % 2 !== 0) throw new Error(`line ${line}: indentation must use two spaces: ${content.trim()}`)
    failClosed(content.slice(indent), line)
    rows.push({ indent, body: content.slice(indent), line })
  })
  if (!rows.length) throw new Error('contract is empty')
  if (rows[0].indent !== 0) throw new Error('contract must start at indentation zero')

  // The documented prefix comes from servers[0].url, not from a hard-coded guess.
  let prefix = null
  for (let i = 0; i < rows.length; i++) {
    if (rows[i].indent !== 0 || rows[i].body !== 'servers:') continue
    for (let j = i + 1; j < rows.length && rows[j].indent > 0; j++) {
      const match = /^- url: (\S+)$/.exec(rows[j].body)
      if (rows[j].indent === 2 && match) {
        prefix = prefix ?? match[1]
      }
    }
  }
  if (prefix === null) throw new Error('unsupported YAML feature: servers[0].url is missing')
  if (prefix !== API_PREFIX) throw new Error(`unsupported server prefix ${prefix}; expected ${API_PREFIX}`)

  const pathRows = rows.filter((row) => row.indent === 0 && row.body === 'paths:')
  if (pathRows.length !== 1) throw new Error(`expected exactly one top-level paths mapping, found ${pathRows.length}`)
  const start = rows.indexOf(pathRows[0])

  const paths = []
  const operations = []
  const seenPaths = new Set()
  const seenOperations = new Set()
  let current = null
  for (let i = start + 1; i < rows.length; i++) {
    const row = rows[i]
    if (row.indent === 0) break
    const text = `${' '.repeat(row.indent)}${row.body}`
    if (row.indent === 2) {
      const match = /^  (\/\S*):$/.exec(text)
      if (!match) throw new Error(`line ${row.line}: unsupported paths entry (quoted key, inline value or flow mapping): ${row.body}`)
      const rawPath = match[1]
      if (!/^\/[A-Za-z0-9_.{}~/-]*$/.test(rawPath)) {
        throw new Error(`line ${row.line}: unsupported path key: ${rawPath}`)
      }
      if (seenPaths.has(rawPath)) throw new Error(`line ${row.line}: duplicate path key ${rawPath}`)
      seenPaths.add(rawPath)
      current = `${prefix}${rawPath}`
      paths.push(current)
    } else if (row.indent === 4) {
      const match = /^    ([A-Za-z$][A-Za-z0-9_-]*):$/.exec(text)
      if (!match) throw new Error(`line ${row.line}: unsupported path item entry (inline value or flow mapping): ${row.body}`)
      const key = match[1]
      if (!METHOD_SET.has(key) && !PATH_ITEM_FIELDS.has(key)) {
        throw new Error(`line ${row.line}: unsupported path item key: ${key}`)
      }
      if (!METHOD_SET.has(key) || current === null) continue
      const method = key.toUpperCase()
      const operation = `${method} ${current}`
      if (seenOperations.has(operation)) throw new Error(`line ${row.line}: duplicate operation ${operation}`)
      seenOperations.add(operation)
      operations.push({ method, path: current })
    }
    // indent >= 6 is operation content (parameters, requestBody, responses, ...);
    // only structural hazards need checking, which failClosed already did.
  }
  if (!paths.length || !operations.length) throw new Error('paths mapping contains no operations')
  return { prefix, paths, operations }
}

/** Parse `### <METHOD> <path>` sections, ignoring fenced code blocks. */
export function parseExampleHeadings(source) {
  const headings = []
  let inFence = false
  source.replaceAll('\r\n', '\n').split('\n').forEach((raw, index) => {
    const line = index + 1
    if (/^\s*(?:```|~~~)/.test(raw)) {
      inFence = !inFence
      return
    }
    if (inFence) return
    const match = /^### (.+?)\s*$/.exec(raw)
    if (!match) return
    const parts = match[1].trim().split(/\s+/)
    const errors = []
    const [method = '', sectionPath = ''] = parts
    if (parts.length !== 2) {
      errors.push(`line ${line}: heading must be "### <METHOD> <path>": ${raw.trim()}`)
    } else {
      if (!/^[A-Z]+$/.test(method)) errors.push(`line ${line}: METHOD must be uppercase: ${method}`)
      else if (!UPPER_METHOD_SET.has(method)) errors.push(`line ${line}: unsupported HTTP method: ${method}`)
      if (!sectionPath.startsWith(`${API_PREFIX}/`)) {
        errors.push(`line ${line}: path must use the ${API_PREFIX}/ prefix: ${sectionPath}`)
      }
    }
    headings.push({ method, path: sectionPath, line, errors })
  })
  return headings
}

/** Produce the JSON summary; parse failures become violations (fail closed). */
export function validateApiExamples(contractSource, docSource) {
  let contract
  try {
    contract = parseContractOperations(contractSource)
  } catch (error) {
    return { paths: 0, operations: 0, covered: 0, violations: [`contract_parse_failed: ${error.message}`] }
  }
  const violations = []
  const expected = new Set(contract.operations.map(({ method, path }) => `${method} ${path}`))
  const actual = new Set()
  for (const heading of parseExampleHeadings(docSource)) {
    for (const error of heading.errors) violations.push(`invalid_heading: ${error}`)
    if (heading.errors.length) continue
    const operation = `${heading.method} ${heading.path}`
    if (actual.has(operation)) violations.push(`duplicate_section: line ${heading.line}: ${operation}`)
    actual.add(operation)
  }
  for (const operation of expected) {
    if (!actual.has(operation)) violations.push(`missing_section: ${operation}`)
  }
  for (const operation of actual) {
    if (!expected.has(operation)) violations.push(`extra_section: ${operation}`)
  }
  return {
    paths: contract.paths.length,
    operations: contract.operations.length,
    covered: [...expected].filter((operation) => actual.has(operation)).length,
    violations,
  }
}

export function resolveRoot(args = []) {
  if (!args.length) return DEFAULT_ROOT
  if (args.length === 1 && !args[0].startsWith('--')) return path.resolve(args[0])
  if (args.length === 2 && args[0] === '--root') return path.resolve(args[1])
  throw new Error('usage: validate-api-examples.mjs [REPO_ROOT | --root REPO_ROOT]')
}

export function summaryForRoot(root) {
  let contractSource
  let docSource
  const violations = []
  try {
    contractSource = readFileSync(path.join(root, CONTRACT_FILE), 'utf8')
  } catch (error) {
    violations.push(`contract_read_failed: ${error.message}`)
  }
  try {
    docSource = readFileSync(path.join(root, DOC_FILE), 'utf8')
  } catch (error) {
    violations.push(`doc_read_failed: ${error.message}`)
  }
  if (violations.length) return { paths: 0, operations: 0, covered: 0, violations }
  return validateApiExamples(contractSource, docSource)
}

function main(args) {
  const summary = summaryForRoot(resolveRoot(args))
  console.log(JSON.stringify(summary, null, 2))
  if (summary.violations.length) process.exitCode = 1
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    main(process.argv.slice(2))
  } catch (error) {
    console.error(error.message)
    process.exitCode = 2
  }
}
