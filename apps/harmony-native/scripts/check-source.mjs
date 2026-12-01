import assert from 'node:assert/strict'
import { readFile, readdir } from 'node:fs/promises'
import { dirname, extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const appRoot = resolve(dirname(fileURLToPath(import.meta.url)), '..')

async function collectFiles(directory) {
  const files = []
  for (const entry of await readdir(directory, { withFileTypes: true })) {
    const path = join(directory, entry.name)
    if (entry.isDirectory()) {
      files.push(...await collectFiles(path))
    } else {
      files.push(path)
    }
  }
  return files
}

function parseJson5Subset(source, label) {
  let uncommented = ''
  let quote = ''
  let escaped = false
  let lineComment = false
  let blockComment = false
  for (let index = 0; index < source.length; index++) {
    const character = source[index]
    const next = source[index + 1]
    if (lineComment) {
      if (character === '\n') {
        lineComment = false
        uncommented += character
      } else {
        uncommented += ' '
      }
      continue
    }
    if (blockComment) {
      if (character === '*' && next === '/') {
        blockComment = false
        uncommented += '  '
        index++
      } else {
        uncommented += character === '\n' ? '\n' : ' '
      }
      continue
    }
    if (quote !== '') {
      uncommented += character
      if (escaped) {
        escaped = false
      } else if (character === '\\') {
        escaped = true
      } else if (character === quote) {
        quote = ''
      }
      continue
    }
    if (character === '"' || character === "'") {
      quote = character
      uncommented += character
      continue
    }
    if (character === '/' && next === '/') {
      lineComment = true
      uncommented += '  '
      index++
      continue
    }
    if (character === '/' && next === '*') {
      blockComment = true
      uncommented += '  '
      index++
      continue
    }
    uncommented += character
  }
  assert.equal(quote, '', `${label}: unterminated string`)
  assert.equal(blockComment, false, `${label}: unterminated block comment`)

  let withoutTrailingCommas = ''
  quote = ''
  escaped = false
  for (let index = 0; index < uncommented.length; index++) {
    const character = uncommented[index]
    if (quote !== '') {
      withoutTrailingCommas += character
      if (escaped) {
        escaped = false
      } else if (character === '\\') {
        escaped = true
      } else if (character === quote) {
        quote = ''
      }
      continue
    }
    if (character === '"' || character === "'") {
      quote = character
      withoutTrailingCommas += character
      continue
    }
    if (character === ',') {
      let lookahead = index + 1
      while (/\s/.test(uncommented[lookahead] ?? '')) lookahead++
      if (uncommented[lookahead] === '}' || uncommented[lookahead] === ']') continue
    }
    withoutTrailingCommas += character
  }
  return JSON.parse(withoutTrailingCommas)
}

const files = await collectFiles(appRoot)
const jsonFiles = files.filter((file) => ['.json', '.json5'].includes(extname(file)))
const sourceFiles = files.filter((file) => ['.ets', '.ts'].includes(extname(file)))
const pngs = files.filter((file) => file.endsWith('.png'))
// App icons are the top-level PNGs of each module's resources/base/media directory.
// Game art lives outside resources/base/media (rawfile/media) and must not be counted here.
const icons = pngs.filter((file) => file.split('\\').join('/').match(/\/resources\/base\/media\/[^/]+\.png$/))
assert.equal(jsonFiles.length, 11, 'unexpected JSON/JSON5 file count')
assert.equal(icons.length, 3, 'unexpected PNG icon count')

for (const file of jsonFiles) {
  const source = await readFile(file, 'utf8')
  const parsed = parseJson5Subset(source, file)
  assert.ok(parsed && typeof parsed === 'object', `${file}: expected an object`)
}

for (const file of sourceFiles) {
  const source = await readFile(file, 'utf8')
  assert.doesNotMatch(source, /\b(?:any|unknown)\b/, `${file}: ArkTS-forbidden type token`)
  assert.doesNotMatch(
    source,
    /:\s*[A-Za-z_$][\w$]*\s+is\s+[A-Za-z_$]/,
    `${file}: ArkTS-forbidden type predicate`,
  )
  assert.doesNotMatch(
    source,
    /constructor\s*\([^)]*\b(?:private|public|protected|readonly)\b/,
    `${file}: ArkTS-forbidden constructor parameter property`,
  )
  for (const match of source.matchAll(/\bfrom\s+['"](\.[^'"]+)['"]/g)) {
    const target = resolve(dirname(file), match[1])
    await readFile(target, 'utf8')
  }
}

const mainSources = sourceFiles.filter((file) => file.includes('/entry/src/main/'))
for (const file of mainSources) {
  const source = await readFile(file, 'utf8')
  assert.doesNotMatch(source, /WebView|Capacitor|http:\/\/|BEGIN (?:RSA |EC |OPENSSH )?PRIVATE KEY/i, file)
  assert.doesNotMatch(source, /@ohos\/hypium|api\.example\.invalid|test-access-token/, file)
}

const module = parseJson5Subset(
  await readFile(join(appRoot, 'entry/src/main/module.json5'), 'utf8'),
  'entry/src/main/module.json5',
)
assert.equal(module.module.usesCleartextTraffic, false)
assert.deepEqual(module.module.requestPermissions, [{ name: 'ohos.permission.INTERNET' }])

for (const png of pngs) {
  const bytes = await readFile(png)
  assert.deepEqual([...bytes.subarray(0, 8)], [137, 80, 78, 71, 13, 10, 26, 10], `${png}: PNG signature`)
}
for (const icon of icons) {
  const bytes = await readFile(icon)
  assert.equal(bytes.readUInt32BE(16), 192, `${icon}: width`)
  assert.equal(bytes.readUInt32BE(20), 192, `${icon}: height`)
}

console.log(`PASS JSON5/source checks: ${jsonFiles.length} JSON files, ${sourceFiles.length} ArkTS files, ${icons.length} app icons, ${pngs.length} PNG files total`)
console.log('PASS security checks: native-only, HTTPS-only, INTERNET-only, no secret markers, test framework isolated')
