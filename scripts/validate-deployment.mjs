#!/usr/bin/env node
// Dependency-free contract checks for the ledger deployment. The YAML reader
// intentionally supports only plain mappings, sequences, scalars, flow lists,
// and literal blocks; unsupported YAML features fail closed.
import { readFileSync } from 'node:fs'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

const root = fileURLToPath(new URL('../', import.meta.url))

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

function splitOutside(text, separator) {
  const parts = []
  let quote = null
  let depth = 0
  let start = 0
  for (let i = 0; i < text.length; i++) {
    const char = text[i]
    if (quote) {
      if (char === quote && text[i - 1] !== '\\') quote = null
    } else if (char === '"' || char === "'") {
      quote = char
    } else if (char === '[' || char === '{') {
      depth++
    } else if (char === ']' || char === '}') {
      depth--
    } else if (char === separator && depth === 0) {
      parts.push(text.slice(start, i))
      start = i + 1
    }
    if (depth < 0) throw new Error('unbalanced flow collection')
  }
  if (quote || depth !== 0) throw new Error('unterminated quote or flow collection')
  parts.push(text.slice(start))
  return parts
}

function mappingPair(text) {
  const parts = splitOutside(text, ':')
  if (parts.length < 2) throw new Error(`expected mapping entry: ${text}`)
  const key = parts.shift().trim()
  if (!/^[A-Za-z0-9_.-]+$/.test(key)) throw new Error(`unsupported mapping key: ${key}`)
  return [key, parts.join(':').trim()]
}

function scalar(text) {
  if (text === '') return null
  if (text.startsWith('"')) return JSON.parse(text)
  if (text.startsWith("'")) {
    if (!text.endsWith("'")) throw new Error('unterminated single-quoted scalar')
    return text.slice(1, -1).replaceAll("''", "'")
  }
  if (text === 'true') return true
  if (text === 'false') return false
  if (text === 'null' || text === '~') return null
  if (/^-?(0|[1-9][0-9]*)$/.test(text)) return Number(text)
  if (text.startsWith('[')) {
    if (!text.endsWith(']')) throw new Error('unterminated flow sequence')
    const body = text.slice(1, -1).trim()
    return body ? splitOutside(body, ',').map((item) => scalar(item.trim())) : []
  }
  if (/^[&*!]/.test(text) || /^[|>][-+]?$/.test(text)) throw new Error(`unsupported YAML feature: ${text}`)
  return text
}

export function parseManifest(source) {
  const rows = source.replaceAll('\r\n', '\n').split('\n').map((raw, index) => {
    if (raw.includes('\t')) throw new Error(`line ${index + 1}: tabs are not supported`)
    const content = stripComment(raw).trimEnd()
    if (!content.trim() || content.trim() === '---') return null
    const indent = content.match(/^ */)[0].length
    return { indent, text: content.slice(indent), line: index + 1 }
  }).filter(Boolean)

  function block(index, indent) {
    const sequence = rows[index].text === '-' || rows[index].text.startsWith('- ')
    const value = sequence ? [] : {}
    while (index < rows.length && rows[index].indent === indent) {
      const row = rows[index]
      const isItem = row.text === '-' || row.text.startsWith('- ')
      if (isItem !== sequence) throw new Error(`line ${row.line}: cannot mix mapping and sequence entries`)
      if (sequence) {
        const rest = row.text.slice(1).trim()
        index++
        if (!rest) {
          if (index >= rows.length || rows[index].indent <= indent) throw new Error(`line ${row.line}: missing sequence value`)
          const child = block(index, rows[index].indent)
          value.push(child.value)
          index = child.index
        } else if (splitOutside(rest, ':').length > 1) {
          const item = {}
          const [key, raw] = mappingPair(rest)
          if (Object.hasOwn(item, key)) throw new Error(`line ${row.line}: duplicate mapping key ${key}`)
          if (!raw && index < rows.length && rows[index].indent > indent + 2) {
            const child = block(index, rows[index].indent)
            item[key] = child.value
            index = child.index
          } else {
            item[key] = scalar(raw)
          }
          if (index < rows.length && rows[index].indent > indent) {
            if (rows[index].indent !== indent + 2) throw new Error(`line ${rows[index].line}: unexpected sequence mapping indentation`)
            const extra = block(index, rows[index].indent)
            for (const [key, child] of Object.entries(extra.value)) {
              if (Object.hasOwn(item, key)) throw new Error(`line ${rows[index].line}: duplicate mapping key ${key}`)
              item[key] = child
            }
            index = extra.index
          }
          value.push(item)
        } else {
          value.push(scalar(rest))
        }
      } else {
        const [key, raw] = mappingPair(row.text)
        if (Object.hasOwn(value, key)) throw new Error(`line ${row.line}: duplicate mapping key ${key}`)
        index++
        if (raw === '|') {
          const lines = []
          while (index < rows.length && rows[index].indent > indent) {
            lines.push(' '.repeat(rows[index].indent - indent - 2) + rows[index].text)
            index++
          }
          value[key] = lines.length ? `${lines.join('\n')}\n` : ''
        } else if (raw) {
          value[key] = scalar(raw)
        } else {
          if (index >= rows.length || rows[index].indent <= indent) {
            value[key] = null
          } else {
            const child = block(index, rows[index].indent)
            value[key] = child.value
            index = child.index
          }
        }
      }
      if (index < rows.length && rows[index].indent > indent) throw new Error(`line ${rows[index].line}: unexpected indentation`)
    }
    return { value, index }
  }

  if (!rows.length) throw new Error('manifest is empty')
  if (rows[0].indent !== 0) throw new Error('manifest must start at indentation zero')
  const document = block(0, 0)
  if (document.index !== rows.length) throw new Error(`line ${rows[document.index].line}: unexpected document content`)
  return document.value
}

export function validateServiceConfig(value, schema) {
  const errors = []
  function check(input, rule, at) {
    if (rule.type === 'object') {
      if (!input || typeof input !== 'object' || Array.isArray(input)) {
        errors.push(`${at}: must be an object`)
        return
      }
      for (const key of rule.required ?? []) {
        if (!Object.hasOwn(input, key)) errors.push(`${at}.${key}: required property is missing`)
      }
      for (const [key, child] of Object.entries(input)) {
        if (rule.additionalProperties === false && !Object.hasOwn(rule.properties ?? {}, key)) {
          errors.push(`${at}.${key}: additional property is not allowed`)
        } else if (rule.properties?.[key]) {
          check(child, rule.properties[key], `${at}.${key}`)
        }
      }
    } else if (rule.type === 'integer') {
      if (!Number.isInteger(input)) errors.push(`${at}: must be an integer`)
    } else if (rule.type === 'string') {
      if (typeof input !== 'string') {
        errors.push(`${at}: must be a string`)
      } else if (rule.pattern && !(new RegExp(rule.pattern).test(input))) {
        errors.push(`${at}: ${JSON.stringify(input)} does not match ${rule.pattern}`)
      }
    }
    if (Object.hasOwn(rule, 'const') && input !== rule.const) errors.push(`${at}: must equal ${JSON.stringify(rule.const)}`)
  }
  check(value, schema, 'config')
  return errors
}

function isObject(value) {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
}

export function validateDeployment(source, schema) {
  let docs
  try {
    docs = source.split(/^---\s*$/m).filter((part) => part.trim()).map((part) => parseManifest(part))
  } catch (error) {
    return [`YAML: ${error.message}`]
  }
  const errors = []
  const fail = (condition, message) => { if (!condition) errors.push(message) }
  const kinds = new Map()
  for (const doc of docs) {
    fail(isObject(doc), 'document must be an object')
    if (!isObject(doc)) continue
    const label = doc.kind ?? 'document'
    fail(typeof doc.apiVersion === 'string' && doc.apiVersion.length > 0, `${label}: apiVersion is required`)
    fail(typeof doc.metadata?.name === 'string' && doc.metadata.name.length > 0, `${label}: metadata.name is required`)
    fail(!kinds.has(label), `${label}: duplicate resource kind`)
    kinds.set(label, doc)
  }
  for (const kind of ['ConfigMap', 'ServiceAccount', 'Deployment', 'Service']) {
    fail(kinds.has(kind), `${kind}: required resource is missing`)
  }

  const configMap = kinds.get('ConfigMap')
  const config = configMap?.data?.['config.json']
  let parsedConfig
  try {
    parsedConfig = typeof config === 'string' ? JSON.parse(config) : undefined
  } catch (error) {
    errors.push(`ConfigMap config.json: invalid JSON: ${error.message}`)
  }
  if (typeof config === 'string' && parsedConfig !== undefined) {
    errors.push(...validateServiceConfig(parsedConfig, schema).map((error) => `ConfigMap ${error}`))
  } else if (typeof config !== 'string') {
    errors.push('ConfigMap config.json: required string is missing')
  }

  const account = kinds.get('ServiceAccount')
  fail(account?.automountServiceAccountToken === false, 'ServiceAccount: automountServiceAccountToken must be false')

  const service = kinds.get('Service')
  const deployment = kinds.get('Deployment')
  fail(deployment?.apiVersion === 'apps/v1', 'Deployment: apiVersion must be apps/v1')
  const pod = deployment?.spec?.template?.spec
  const labels = deployment?.spec?.template?.metadata?.labels
  fail(JSON.stringify(deployment?.spec?.selector?.matchLabels) === JSON.stringify(labels), 'Deployment: selector must match pod labels')
  fail(labels?.app === 'ledger', 'Deployment: pod label app must be ledger')
  fail(pod?.serviceAccountName === account?.metadata?.name, 'Deployment: serviceAccountName must reference ledger ServiceAccount')
  fail(pod?.automountServiceAccountToken === false, 'Deployment: automountServiceAccountToken must be false')
  const podSecurity = pod?.securityContext ?? {}
  fail(podSecurity.runAsNonRoot === true, 'Deployment: pod runAsNonRoot must be true')
  fail(podSecurity.runAsUser === 65532, 'Deployment: pod runAsUser must be 65532')
  fail(podSecurity.seccompProfile?.type === 'RuntimeDefault', 'Deployment: pod seccompProfile must be RuntimeDefault')
  const containers = pod?.containers ?? []
  fail(containers.length === 1 && containers[0].name === 'ledger', 'Deployment: exactly one ledger container is required')
  const container = containers[0] ?? {}
  fail(/^ghcr\.io\/[^/\s]+\/[^/\s]+:(?!latest$)[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$/.test(container.image ?? '') || /^ghcr\.io\/[^/\s]+\/[^/\s]+@sha256:[a-f0-9]{64}$/.test(container.image ?? ''), 'Deployment: image must be a pinned non-latest GHCR tag or digest')
  fail(container.imagePullPolicy === 'IfNotPresent' || container.imagePullPolicy === 'Always', 'Deployment: imagePullPolicy must be explicit')
  const httpPort = container.ports?.find((port) => port.name === 'http')
  fail(httpPort?.containerPort === 8080, 'Deployment: named http containerPort must be 8080')
  const configEnv = container.env?.find((entry) => entry.name === 'CONFIG_FILE')
  const mount = container.volumeMounts?.find((entry) => entry.name === 'config')
  const volume = pod?.volumes?.find((entry) => entry.name === 'config')
  fail(configEnv?.value === '/etc/ledger/config.json', 'Deployment: CONFIG_FILE must point to /etc/ledger/config.json')
  fail(mount?.mountPath === '/etc/ledger' && mount.readOnly === true, 'Deployment: config volume mount must be read-only at /etc/ledger')
  fail(volume?.configMap?.name === configMap?.metadata?.name, 'Deployment: config volume must reference the validated ConfigMap')
  const database = container.env?.find((entry) => entry.name === 'LEDGER_DATABASE_URL')
  fail(database?.value === undefined && database?.valueFrom?.secretKeyRef?.name === 'ledger-db' && database.valueFrom.secretKeyRef.key === 'url', 'Deployment: LEDGER_DATABASE_URL must use Secret ledger-db key url, never an inline value')
  for (const [name, endpoint] of [['startupProbe', '/readyz'], ['readinessProbe', '/readyz'], ['livenessProbe', '/healthz']]) {
    const probe = container[name]
    fail(probe?.httpGet?.path === endpoint && probe.httpGet.port === 'http', `Deployment: ${name} must use HTTP ${endpoint} on port http`)
    fail(Number.isInteger(probe?.periodSeconds) && probe.periodSeconds > 0, `Deployment: ${name} requires a positive periodSeconds`)
    fail(Number.isInteger(probe?.timeoutSeconds) && probe.timeoutSeconds > 0, `Deployment: ${name} requires a positive timeoutSeconds`)
    fail(Number.isInteger(probe?.failureThreshold) && probe.failureThreshold > 0, `Deployment: ${name} requires a positive failureThreshold`)
  }
  const security = container.securityContext ?? {}
  fail(security.allowPrivilegeEscalation === false, 'Deployment: allowPrivilegeEscalation must be false')
  fail(security.readOnlyRootFilesystem === true, 'Deployment: readOnlyRootFilesystem must be true')
  fail(security.capabilities?.drop?.includes('ALL') === true, 'Deployment: all Linux capabilities must be dropped')
  const resources = container.resources ?? {}
  for (const section of ['requests', 'limits']) {
    for (const resource of ['cpu', 'memory']) {
      fail(typeof resources[section]?.[resource] === 'string' && resources[section][resource].length > 0, `Deployment: resources.${section}.${resource} is required`)
    }
  }
  fail(service?.apiVersion === 'v1', 'Service: apiVersion must be v1')
  fail(JSON.stringify(service?.spec?.selector) === JSON.stringify({ app: 'ledger' }), 'Service: selector must match ledger pods')
  const servicePort = service?.spec?.ports?.find((port) => port.name === 'http')
  fail(servicePort?.port === 8080 && servicePort.targetPort === 'http', 'Service: HTTP port 8080 must target the named http port')
  return errors
}

export function validateKYCMigrationJob(source) {
  let docs
  try {
    docs = source.split(/^---\s*$/m).filter((part) => part.trim()).map((part) => parseManifest(part))
  } catch (error) {
    return [`KYC migration YAML: ${error.message}`]
  }
  const errors = []
  const fail = (condition, message) => { if (!condition) errors.push(message) }
  const account = docs.find((doc) => doc?.kind === 'ServiceAccount')
  const job = docs.find((doc) => doc?.kind === 'Job')
  fail(docs.length === 2 && docs.every(isObject), 'KYC migration: exactly one ServiceAccount and one Job are required')
  fail(account?.apiVersion === 'v1', 'KYC migration ServiceAccount: apiVersion must be v1')
  fail(account?.metadata?.name === 'kyc-migrate', 'KYC migration ServiceAccount: metadata.name must be kyc-migrate')
  fail(account?.automountServiceAccountToken === false, 'KYC migration ServiceAccount: automountServiceAccountToken must be false')
  fail(job?.apiVersion === 'batch/v1', 'KYC migration Job: apiVersion must be batch/v1')
  fail(job?.metadata?.name === 'kyc-index-migrate', 'KYC migration Job: metadata.name must be kyc-index-migrate')
  fail(Number.isInteger(job?.spec?.backoffLimit) && job.spec.backoffLimit >= 1 && job.spec.backoffLimit <= 5, 'KYC migration Job: backoffLimit must be a bounded retry count from 1 to 5')
  fail(Number.isInteger(job?.spec?.activeDeadlineSeconds) && job.spec.activeDeadlineSeconds > 0 && job.spec.activeDeadlineSeconds <= 3600, 'KYC migration Job: activeDeadlineSeconds must be positive and at most one hour')

  const pod = job?.spec?.template?.spec
  fail(pod?.serviceAccountName === account?.metadata?.name, 'KYC migration Job: serviceAccountName must reference kyc-migrate ServiceAccount')
  fail(pod?.automountServiceAccountToken === false, 'KYC migration Job: automountServiceAccountToken must be false')
  fail(pod?.restartPolicy === 'Never', 'KYC migration Job: restartPolicy must be Never so backoffLimit bounds retries')
  const podSecurity = pod?.securityContext ?? {}
  fail(podSecurity.runAsNonRoot === true, 'KYC migration Job: pod runAsNonRoot must be true')
  fail(podSecurity.runAsUser === 65532, 'KYC migration Job: pod runAsUser must be 65532')
  fail(podSecurity.seccompProfile?.type === 'RuntimeDefault', 'KYC migration Job: pod seccompProfile must be RuntimeDefault')
  const containers = pod?.containers ?? []
  fail(containers.length === 1 && containers[0].name === 'kyc-migrate', 'KYC migration Job: exactly one kyc-migrate container is required')
  const container = containers[0] ?? {}
  fail(/^ghcr\.io\/[^/\s]+\/[^/\s]+:(?!latest$)[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$/.test(container.image ?? '') || /^ghcr\.io\/[^/\s]+\/[^/\s]+@sha256:[a-f0-9]{64}$/.test(container.image ?? ''), 'KYC migration Job: image must be a pinned non-latest GHCR tag or digest')
  fail(container.imagePullPolicy === 'IfNotPresent' || container.imagePullPolicy === 'Always', 'KYC migration Job: imagePullPolicy must be explicit')
  const batch = /^-batch=([1-9][0-9]*)$/.exec(container.args?.length === 1 ? container.args[0] : '')
  fail(batch !== null && Number(batch[1]) <= 10000, 'KYC migration Job: args must contain one bounded positive -batch value')
  for (const [name, secretName, key] of [
    ['AUTH_DATABASE_URL', 'auth-db', 'url'],
    ['KYC_INDEX_KEY', 'kyc-migration', 'index-key'],
    ['PII_ENCRYPTION_KEYS', 'kyc-migration', 'encryption-keys'],
  ]) {
    const entry = container.env?.find((item) => item.name === name)
    fail(entry?.value === undefined && entry?.valueFrom?.secretKeyRef?.name === secretName && entry.valueFrom.secretKeyRef.key === key, `KYC migration Job: ${name} must use Secret ${secretName} key ${key}, never an inline value`)
  }
  const security = container.securityContext ?? {}
  fail(security.allowPrivilegeEscalation === false, 'KYC migration Job: allowPrivilegeEscalation must be false')
  fail(security.readOnlyRootFilesystem === true, 'KYC migration Job: readOnlyRootFilesystem must be true')
  fail(security.capabilities?.drop?.includes('ALL') === true, 'KYC migration Job: all Linux capabilities must be dropped')
  const resources = container.resources ?? {}
  for (const section of ['requests', 'limits']) {
    for (const resource of ['cpu', 'memory']) {
      fail(typeof resources[section]?.[resource] === 'string' && resources[section][resource].length > 0, `KYC migration Job: resources.${section}.${resource} is required`)
    }
  }
  return errors
}

function main(args) {
  const options = {
    manifest: path.join(root, 'deploy/k8s/ledger.yaml'),
    migrationManifest: path.join(root, 'deploy/k8s/kyc-migration-job.yaml'),
    schema: path.join(root, 'contracts/schemas/config/service/v1.json'),
  }
  for (let i = 0; i < args.length; i += 2) {
    const flag = args[i]
    const value = args[i + 1]
    if (!['--manifest', '--migration-manifest', '--schema'].includes(flag) || !value) throw new Error('usage: validate-deployment.mjs [--manifest PATH] [--migration-manifest PATH] [--schema PATH]')
    options[flag === '--migration-manifest' ? 'migrationManifest' : flag.slice(2)] = value
  }
  const errors = [
    ...validateDeployment(readFileSync(options.manifest, 'utf8'), JSON.parse(readFileSync(options.schema, 'utf8'))),
    ...validateKYCMigrationJob(readFileSync(options.migrationManifest, 'utf8')),
  ]
  if (errors.length) {
    console.error(errors.map((error) => `- ${error}`).join('\n'))
    process.exitCode = 1
  } else {
    console.log('ledger deployment contract valid; KYC migration Job contract valid')
  }
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  try {
    main(process.argv.slice(2))
  } catch (error) {
    console.error(error.message)
    process.exitCode = 2
  }
}
