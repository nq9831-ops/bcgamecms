#!/usr/bin/env node
// Dependency-free release gate for the KYC HMAC index migration.
import { spawnSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'
import path from 'node:path'

const root = fileURLToPath(new URL('../../', import.meta.url))
const migrationPath = path.join(root, 'db/auth/migrations/006_kyc_index_hmac.sql')
const jobManifest = path.join(root, 'deploy/k8s/kyc-migration-job.yaml')
const jobName = 'kyc-index-migrate'

export const migrationStateSQL = `
SELECT to_regclass('auth.kyc_index_state') IS NOT NULL
 AND EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = 'auth' AND table_name = 'kyc_records' AND column_name = 'doc_no_hash_version')
 AND EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = 'auth' AND table_name = 'kyc_doc_registry' AND column_name = 'doc_no_hash_version')
 AND EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'kyc_reject_legacy_approval' AND tgrelid = 'auth.kyc_records'::regclass AND NOT tgisinternal);
`.trim()

function decodeBase64Key(value) {
  if (!/^[A-Za-z0-9+/]+={0,2}$/.test(value)) return null
  let decoded
  try {
    decoded = Buffer.from(value, 'base64')
  } catch {
    return null
  }
  return decoded.length === 32 && decoded.toString('base64') === value ? decoded : null
}

function validKYCIndexKey(value) {
  const raw = value.trim()
  if (/^[0-9a-fA-F]{64}$/.test(raw)) return true
  return decodeBase64Key(raw) !== null
}

function validPIIKeyring(value) {
  const entries = value.split(',').map((entry) => entry.trim()).filter(Boolean)
  if (entries.length === 0) return false
  return entries.every((entry) => {
    const match = /^(v[0-9]+):([^:]+)$/.exec(entry)
    return match !== null && decodeBase64Key(match[2]) !== null
  })
}

function positiveInt64(value) {
  if (!/^\+?[0-9]+$/.test(value.trim())) return false
  try {
    const number = BigInt(value.trim())
    return number > 0n && number <= 9223372036854775807n
  } catch {
    return false
  }
}

export function validateReleaseEnvironment(env) {
  const errors = []
  if (!env.AUTH_DATABASE_URL?.trim()) errors.push('AUTH_DATABASE_URL is required')
  if (!env.KYC_INDEX_KEY?.trim()) errors.push('KYC_INDEX_KEY is required')
  else if (!validKYCIndexKey(env.KYC_INDEX_KEY)) errors.push('KYC_INDEX_KEY must be 32 bytes as standard base64 or 64 hex characters')
  if (!env.PII_ENCRYPTION_KEYS?.trim()) errors.push('PII_ENCRYPTION_KEYS is required')
  else if (!validPIIKeyring(env.PII_ENCRYPTION_KEYS)) errors.push('PII_ENCRYPTION_KEYS must contain v<number>:<base64-32-byte-key> entries')
  for (const key of ['COMPLIANCE_MAX_PER_TX_MINOR', 'COMPLIANCE_MAX_DAILY_MINOR']) {
    if (!positiveInt64(env[key] ?? '')) errors.push(`${key} must be a positive int64 in production`)
  }
  return errors
}

function psqlEnvironment(env) {
  let url
  try {
    url = new URL(env.AUTH_DATABASE_URL)
  } catch {
    throw new Error('AUTH_DATABASE_URL must be a valid PostgreSQL URL')
  }
  if (!['postgres:', 'postgresql:'].includes(url.protocol)) throw new Error('AUTH_DATABASE_URL must be a PostgreSQL URL')
  const database = decodeURIComponent(url.pathname.replace(/^\//, ''))
  if (!database) throw new Error('AUTH_DATABASE_URL must include a database name')
  const child = { ...env, PGDATABASE: database }
  delete child.AUTH_DATABASE_URL
  if (url.hostname) child.PGHOST = url.hostname
  if (url.port) child.PGPORT = url.port
  if (url.username) child.PGUSER = decodeURIComponent(url.username)
  if (url.password) child.PGPASSWORD = decodeURIComponent(url.password)
  const sslmode = url.searchParams.get('sslmode')
  if (sslmode) child.PGSSLMODE = sslmode
  const options = []
  const searchPath = url.searchParams.get('search_path')
  const rawOptions = url.searchParams.get('options')
  if (searchPath) options.push(`-c search_path=${searchPath}`)
  if (rawOptions) options.push(rawOptions)
  if (options.length) child.PGOPTIONS = [env.PGOPTIONS, ...options].filter(Boolean).join(' ')
  return child
}

function execute(command, args, env) {
  const result = spawnSync(command, args, {
    env: command === 'psql' ? psqlEnvironment(env) : env,
    encoding: 'utf8',
    maxBuffer: 1024 * 1024,
  })
  if (result.error || result.status !== 0) {
    // Child output is deliberately discarded: database URLs and Secret values must
    // never reach release logs, including errors produced by psql or kubectl.
    throw new Error(`${command} ${args.includes('-f') ? 'migration' : args[0] === 'apply' ? 'apply' : args[0] === 'wait' ? 'wait' : 'preflight'} failed`)
  }
  return result.stdout.trim()
}

function migrationApplied(env) {
  const state = execute('psql', ['-X', '-q', '-A', '-t', '-v', 'ON_ERROR_STOP=1', '-c', migrationStateSQL], env)
  if (state !== 't' && state !== 'f') throw new Error('could not verify 006_kyc_index_hmac.sql state')
  return state === 't'
}

function requireMigration(env) {
  if (migrationApplied(env)) return
  execute('psql', ['-X', '-q', '-v', 'ON_ERROR_STOP=1', '-f', migrationPath], env)
  if (!migrationApplied(env)) throw new Error('006_kyc_index_hmac.sql did not produce the required schema')
}

function runJob(env, namespace) {
  const scope = ['--namespace', namespace]
  execute('kubectl', [...scope, 'delete', 'job', jobName, '--ignore-not-found'], env)
  execute('kubectl', [...scope, 'apply', '-f', jobManifest], env)
  execute('kubectl', [...scope, 'wait', '--for=condition=complete', '--timeout=300s', `job/${jobName}`], env)
}

class UsageError extends Error {}

function parseArgs(args) {
  if (args.length === 0) throw new UsageError('usage: kyc-release.mjs check|migrate [--dry-run] [--namespace NAME]')
  const command = args[0]
  if (!['check', 'migrate'].includes(command)) throw new UsageError('usage: kyc-release.mjs check|migrate [--dry-run] [--namespace NAME]')
  const options = { dryRun: false, namespace: 'default' }
  for (let index = 1; index < args.length; index++) {
    const flag = args[index]
    if (flag === '--dry-run') options.dryRun = true
    else if (flag === '--namespace' && args[index + 1]) options.namespace = args[++index]
    else throw new UsageError('usage: kyc-release.mjs check|migrate [--dry-run] [--namespace NAME]')
  }
  return { command, ...options }
}

function printPlan() {
  console.log('1. Apply and verify db/auth/migrations/006_kyc_index_hmac.sql')
  console.log('2. Run Kubernetes Job kyc-index-migrate and wait for completion')
  console.log('3. Deploy new code only after the release check succeeds')
}

function main(args) {
  const { command, dryRun, namespace } = parseArgs(args)
  const errors = validateReleaseEnvironment(process.env)
  if (errors.length) throw new Error(errors.join('\n'))
  if (dryRun) {
    if (command === 'migrate') printPlan()
    else console.log('dry-run: would verify 006_kyc_index_hmac.sql and release prerequisites')
    return
  }
  if (command === 'migrate') {
    requireMigration(process.env)
    runJob(process.env, namespace)
    console.log('KYC schema and data migration completed; new code may now be deployed')
  } else {
    if (!migrationApplied(process.env)) throw new Error('006_kyc_index_hmac.sql must be applied before deploying new code')
    console.log('KYC release preflight valid; migration precedes new code')
  }
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    main(process.argv.slice(2))
  } catch (error) {
    console.error(error.message)
    process.exitCode = error instanceof UsageError ? 2 : 1
  }
}
