import assert from 'node:assert/strict'
import { mkdtemp, mkdir, readFile, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { stripTypeScriptTypes } from 'node:module'

const appRoot = resolve(dirname(fileURLToPath(import.meta.url)), '..')
const sourceFiles = [
  'entry/src/main/ets/core/Money.ets',
  'entry/src/main/ets/core/ServerTime.ets',
  'entry/src/main/ets/core/ApiClient.ets',
  'entry/src/test/ets/test/ContractsTest.ets',
  'entry/src/test/ets/test/List.test.ets',
]

const hypiumStub = `
import assert from 'node:assert/strict'
const tests = []
let suite = ''
export function describe(name, body) {
  const previous = suite
  suite = previous ? previous + ' > ' + name : name
  body()
  suite = previous
}
export function it(name, timeout, body) {
  tests.push({ name: suite + ' > ' + name, body })
}
export function expect(actual) {
  return {
    assertEqual(expected) { assert.deepStrictEqual(actual, expected) },
    assertTrue() { assert.strictEqual(actual, true) },
    assertFalse() { assert.strictEqual(actual, false) },
    assertDefined() { assert.notStrictEqual(actual, undefined) },
    assertUndefined() { assert.strictEqual(actual, undefined) },
    assertInstanceOf(expected) {
      const name = actual === null || actual === undefined ? '' : actual.constructor?.name
      assert.ok(actual instanceof globalThis[expected] || name === expected,
        'expected ' + name + ' to be an instance of ' + expected)
    },
  }
}
export function getTests() { return tests }
`

const networkStub = `
export default {
  RequestMethod: { GET: 'GET', POST: 'POST', PUT: 'PUT', PATCH: 'PATCH', DELETE: 'DELETE' },
  HttpDataType: { STRING: 'STRING' },
  createHttp() { throw new Error('Native HTTP factory must be injected in source tests') },
}
`

const clockStub = `
export const systemDateTime = {
  TimeType: { STARTUP: 'STARTUP' },
  getTime() { return Date.now() },
  getUptime() { return 0 },
}
`

const arktsStub = `
export const util = { generateRandomUUID() { return 'generated-request-123' } }
`

function replaceImports(source, file, stubs) {
  const replacements = new Map([
    ["'@ohos/hypium'", stubs.hypium],
    ["'@kit.NetworkKit'", stubs.network],
    ["'@kit.BasicServicesKit'", stubs.clock],
    ["'@kit.ArkTS'", stubs.arkts],
  ])
  let transformed = source
  for (const [specifier, target] of replacements) {
    transformed = transformed.replaceAll(specifier, JSON.stringify(pathToFileURL(target).href))
  }
  transformed = transformed.replace(/(from\s+['"])(\.[^'"]+)\.ets(['"])/g, (_match, before, specifier, after) => {
    const target = resolve(dirname(file), `${specifier}.mjs`)
    return `${before}${pathToFileURL(target).href}${after}`
  })
  transformed = transformed.replace(/(import\s+['"])(\.[^'"]+)\.ets(['"])/g, (_match, before, specifier, after) => {
    const target = resolve(dirname(file), `${specifier}.mjs`)
    return `${before}${pathToFileURL(target).href}${after}`
  })
  return transformed
}

const temporaryRoot = await mkdtemp(join(tmpdir(), 'harmony-source-harness-'))
try {
  const stubs = {
    hypium: join(temporaryRoot, 'hypium.mjs'),
    network: join(temporaryRoot, 'network.mjs'),
    clock: join(temporaryRoot, 'clock.mjs'),
    arkts: join(temporaryRoot, 'arkts.mjs'),
  }
  await Promise.all([
    writeFile(stubs.hypium, hypiumStub),
    writeFile(stubs.network, networkStub),
    writeFile(stubs.clock, clockStub),
    writeFile(stubs.arkts, arktsStub),
  ])

  for (const sourceFile of sourceFiles) {
    const input = join(appRoot, sourceFile)
    const output = join(temporaryRoot, sourceFile.replace(/\.ets$/, '.mjs'))
    await mkdir(dirname(output), { recursive: true })
    const source = await readFile(input, 'utf8')
    const transformed = replaceImports(source, output, stubs)
    const executable = stripTypeScriptTypes(transformed, { mode: 'strip', sourceUrl: input })
    await writeFile(output, executable)
  }

  const listUrl = pathToFileURL(join(temporaryRoot, 'entry/src/test/ets/test/List.test.mjs')).href
  const { default: runList } = await import(listUrl)
  runList()
  const { getTests } = await import(pathToFileURL(stubs.hypium).href)
  const tests = getTests()
  let passed = 0
  for (const test of tests) {
    try {
      await test.body()
      passed++
    } catch (error) {
      console.error(`FAIL ${test.name}`)
      console.error(error)
      process.exitCode = 1
      break
    }
  }
  if (process.exitCode !== 1) {
    console.log(`PASS Hypium source harness: ${passed} tests`)
  }
} finally {
  await rm(temporaryRoot, { recursive: true, force: true })
}
