import test from 'node:test'
import assert from 'node:assert/strict'
import { readFileSync, mkdtempSync, writeFileSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import path from 'node:path'
import { spawnSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'
import { parseManifest, validateDeployment, validateKYCMigrationJob, validateServiceConfig } from './validate-deployment.mjs'

const root = fileURLToPath(new URL('../', import.meta.url))
const manifestPath = path.join(root, 'deploy/k8s/ledger.yaml')
const schemaPath = path.join(root, 'contracts/schemas/config/service/v1.json')
const manifest = readFileSync(manifestPath, 'utf8')
const schema = JSON.parse(readFileSync(schemaPath, 'utf8'))
const validConfig = { version: 1, listenAddress: '0.0.0.0:8080' }

function errorsFor(replacements) {
  let source = manifest
  const pairs = typeof replacements[0] === 'string' ? [replacements] : replacements
  for (const [from, to] of pairs) {
    assert.ok(source.includes(from), `fixture is missing ${from}`)
    source = source.replace(from, to)
  }
  return validateDeployment(source, schema)
}

function fixture(t, contents) {
  const dir = mkdtempSync(path.join(tmpdir(), 'ledger-deployment-'))
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  const file = path.join(dir, 'ledger.yaml')
  writeFileSync(file, contents)
  return { dir, file }
}

test('repository ledger manifest satisfies the deployment contract', () => {
  assert.deepEqual(validateDeployment(manifest, schema), [])
})

test('ServiceConfig validation enforces the versioned schema', () => {
  assert.deepEqual(validateServiceConfig(validConfig, schema), [])
  assert.deepEqual(validateServiceConfig({ version: 1, listenAddress: '127.0.0.1:1' }, schema), [])
  assert.deepEqual(validateServiceConfig({ version: 1, listenAddress: '0.0.0.0:65535' }, schema), [])
  const invalid = [
    null,
    [],
    {},
    { listenAddress: '0.0.0.0:8080' },
    { version: 2, listenAddress: '0.0.0.0:8080' },
    { version: 1, listenAddress: 'localhost:8080' },
    { version: 1, listenAddress: '0.0.0.0:0' },
    { version: 1, listenAddress: '0.0.0.0:65536' },
    { version: 1, listenAddress: '0.0.0.0:08080' },
    { version: 1, listenAddress: '0.0.0.0:8080', secret: 'inline' },
  ]
  for (const value of invalid) {
    assert.ok(validateServiceConfig(value, schema).length > 0, JSON.stringify(value))
  }
})

test('deployment validation rejects malformed and incomplete manifests', () => {
  assert.ok(validateDeployment('apiVersion: v1\nkind: ConfigMap\n', schema).length > 0)
  assert.ok(validateDeployment(`${manifest}\n---\n${manifest.split('\n---\n')[0]}\n`, schema).some((error) => /duplicate/i.test(error)))
  assert.ok(errorsFor([['apiVersion: apps/v1', 'apiVersion: extensions/v1beta1']]).some((error) => /Deployment/.test(error)))
  assert.ok(errorsFor([['  name: ledger-config', '  name: other-config']]).some((error) => /ConfigMap|volume/i.test(error)))
})

test('deployment requires a pinned non-latest GHCR image', () => {
  for (const image of ['ledger:latest', 'ledger', 'example.com/ledger:v1', 'ghcr.io/example/ledger:']) {
    assert.ok(errorsFor([['ghcr.io/nq9831-ops/bcgamecms-ledger:v0.1.0', image]]).some((error) => /image/i.test(error)), image)
  }
})

test('deployment probes must match the ledger HTTP endpoints and port', () => {
  const replacements = [
    [['path: /readyz', 'path: /missing'], /probe/i],
    [['path: /healthz', 'path: /readyz'], /liveness|healthz/i],
    [['              port: http', '              port: 9090'], /probe|port/i],
    [['          startupProbe:', '          # startupProbe:'], /YAML|startup/i],
    [['          readinessProbe:', '          # readinessProbe:'], /YAML|readiness/i],
    [['          livenessProbe:', '          # livenessProbe:'], /YAML|liveness/i],
  ]
  for (const [changes, expected] of replacements) {
    const errors = errorsFor(changes)
    assert.ok(errors.some((error) => expected.test(error)), `${changes[1]}: ${JSON.stringify(errors)}`)
  }
})

test('deployment secrets must be references, never inline credentials', () => {
  assert.ok(errorsFor([['                  name: ledger-db', '                  name: other-db']]).some((error) => /secret|ledger-db/i.test(error)))
  assert.ok(errorsFor([['            - name: LEDGER_DATABASE_URL\n              valueFrom:\n                secretKeyRef:\n                  name: ledger-db\n                  key: url', '            - name: LEDGER_DATABASE_URL\n              value: postgres://inline@db/ledger']]).some((error) => /secret|inline/i.test(error)))
})

test('deployment requires least-privilege pod and container security contexts', () => {
  const cases = [
    [['        runAsNonRoot: true', '        runAsNonRoot: false'], /runAsNonRoot/],
    [['        runAsUser: 65532', '        runAsUser: 0'], /runAsUser/],
    [['      automountServiceAccountToken: false', '      automountServiceAccountToken: true'], /automount/],
    [['            allowPrivilegeEscalation: false', '            allowPrivilegeEscalation: true'], /allowPrivilegeEscalation/],
    [['            readOnlyRootFilesystem: true', '            readOnlyRootFilesystem: false'], /readOnlyRootFilesystem/],
    [['              drop: ["ALL"]', '              drop: ["NET_RAW"]'], /capabilities|ALL/],
    [['          type: RuntimeDefault', '          type: Unconfined'], /seccomp/],
  ]
  for (const [changes, expected] of cases) {
    const errors = errorsFor(changes)
    assert.ok(errors.some((error) => expected.test(error)), `${changes[1]}: ${JSON.stringify(errors)}`)
  }
})

test('deployment requires read-only config mount, resources, and matching service', () => {
  const cases = [
    [['              mountPath: /etc/ledger\n              readOnly: true', '              mountPath: /etc/ledger\n              readOnly: false'], /read.?only/i],
    [['            requests:\n              cpu: 50m\n              memory: 64Mi\n            limits:\n              cpu: 500m\n              memory: 256Mi', ''], /resources/],
    [['    app: ledger\n  ports:', '    app: other\n  ports:'], /Service|selector/],
    [['      targetPort: http', '      targetPort: 9090'], /targetPort|named http port/i],
  ]
  for (const [changes, expected] of cases) {
    const errors = errorsFor(changes)
    assert.ok(errors.some((error) => expected.test(error)), `${changes[1]}: ${JSON.stringify(errors)}`)
  }
})

test('manifest reader rejects duplicate keys and unsupported YAML features', () => {
  assert.throws(() => parseManifest('a: 1\na: 2\n'), /duplicate/i)
  for (const source of ['a: &anchor 1\n', 'a: *anchor\n', 'a: !custom value\n', 'a: >\n  folded\n']) {
    assert.throws(() => parseManifest(source), /unsupported/i)
  }
})

test('deployment validation reports malformed embedded JSON without throwing', () => {
  const errors = errorsFor([['{"version":1,"listenAddress":"0.0.0.0:8080"}', '{"version":1,']])
  assert.ok(errors.some((error) => /config\.json.*invalid JSON/i.test(error)), JSON.stringify(errors))
})

test('CLI validates repository defaults and rejects invalid config with a nonzero exit', (t) => {
  const cli = path.join(root, 'scripts/validate-deployment.mjs')
  const valid = spawnSync(process.execPath, [cli], { encoding: 'utf8' })
  assert.equal(valid.status, 0, valid.stderr)
  assert.match(valid.stdout, /deployment contract valid/i)

  const bad = fixture(t, manifest.replace('"listenAddress":"0.0.0.0:8080"', '"listenAddress":"0.0.0.0:65536"'))
  const invalid = spawnSync(process.execPath, [cli, '--manifest', bad.file], { encoding: 'utf8' })
  assert.equal(invalid.status, 1)
  assert.match(invalid.stderr, /listenAddress/)
})

test('repository KYC migration Job satisfies its least-privilege contract', () => {
  const source = readFileSync(path.join(root, 'deploy/k8s/kyc-migration-job.yaml'), 'utf8')
  assert.deepEqual(validateKYCMigrationJob(source), [])
})

test('KYC migration Job rejects root, writable containers, inline secrets, and unbounded retries', () => {
  const source = readFileSync(path.join(root, 'deploy/k8s/kyc-migration-job.yaml'), 'utf8')
  const cases = [
    [['        runAsNonRoot: true', '        runAsNonRoot: false'], /runAsNonRoot/],
    [['        runAsUser: 65532', '        runAsUser: 0'], /runAsUser/],
    [['            readOnlyRootFilesystem: true', '            readOnlyRootFilesystem: false'], /readOnlyRootFilesystem/],
    [['  backoffLimit: 3', '  backoffLimit: 100'], /backoffLimit|retr/i],
    [['                  name: kyc-migration\n                  key: index-key', '                  name: kyc-migration\n                  key: index-key\n              value: inline-secret'], /Secret|inline/i],
    [['                  name: kyc-migration\n                  key: encryption-keys', '                  name: kyc-migration\n                  key: encryption-keys\n              value: inline-secret'], /Secret|inline/i],
    [['            - name: AUTH_DATABASE_URL\n              valueFrom:\n                secretKeyRef:\n                  name: auth-db\n                  key: url', '            - name: AUTH_DATABASE_URL\n              value: postgres://inline'], /Secret|inline/i],
    [['              drop: ["ALL"]', '              drop: ["NET_RAW"]'], /capabilities|ALL/],
  ]
  for (const [changes, expected] of cases) {
    const [from, to] = changes
    assert.ok(source.includes(from), `fixture is missing ${from}`)
    assert.ok(validateKYCMigrationJob(source.replace(from, to)).some((error) => expected.test(error)), to)
  }
})

test('deployment CLI validates the KYC migration Job by default and accepts an explicit path', (t) => {
  const cli = path.join(root, 'scripts/validate-deployment.mjs')
  const valid = spawnSync(process.execPath, [cli], { encoding: 'utf8' })
  assert.equal(valid.status, 0, valid.stderr)

  const bad = fixture(t, readFileSync(path.join(root, 'deploy/k8s/kyc-migration-job.yaml'), 'utf8').replace('  backoffLimit: 3', '  backoffLimit: 100'))
  const invalid = spawnSync(process.execPath, [cli, '--migration-manifest', bad.file], { encoding: 'utf8' })
  assert.equal(invalid.status, 1)
  assert.match(invalid.stderr, /backoffLimit|retr/i)
})

test('CI builds ledger from SERVICE ARG without registry login or push', () => {
  const workflow = readFileSync(path.join(root, '.github/workflows/ci.yml'), 'utf8')
  assert.match(workflow, /ledger-image:/)
  assert.match(workflow, /docker build[^\n]*--build-arg SERVICE=ledger/)
  assert.match(workflow, /node scripts\/validate-deployment\.mjs/)
  assert.match(workflow, /node --test scripts\/release\/kyc-release\.test\.mjs/)
  assert.match(workflow, /docker build[^\n]*--build-arg SERVICE=kyc-migrate/)
  assert.doesNotMatch(workflow, /docker\/login-action|docker push|ghcr push|--push/)
})
