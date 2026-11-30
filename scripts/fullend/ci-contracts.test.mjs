import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import test from 'node:test'

const repositoryRoot = new URL('../../', import.meta.url)
const workflow = parseWorkflow(
  await readFile(new URL('.github/workflows/ci.yml', repositoryRoot), 'utf8'),
)
const rootPackage = JSON.parse(await readFile(new URL('package.json', repositoryRoot), 'utf8'))

// Dependency-free parser for the YAML subset used by this workflow: indented
// mappings/sequences, quoted/plain scalars, inline arrays, and block scalars.
function parseWorkflow(source) {
  const lines = source.split('\n').map((raw) => {
    const withoutComment = stripYamlComment(raw)
    return { raw, indent: withoutComment.match(/^ */)[0].length, text: withoutComment.trim() }
  })

  function nextContent(index) {
    while (index < lines.length && (lines[index].text === '' || lines[index].text.startsWith('#'))) index++
    return index
  }

  function splitEntry(text) {
    let quote = ''
    let escaped = false
    for (let index = 0; index < text.length; index++) {
      const character = text[index]
      if (quote !== '') {
        if (escaped) escaped = false
        else if (character === '\\') escaped = true
        else if (character === quote) quote = ''
      } else if (character === '"' || character === "'") {
        quote = character
      } else if (character === ':' && (index + 1 === text.length || /\s/.test(text[index + 1]))) {
        return [text.slice(0, index).trim(), text.slice(index + 1).trim()]
      }
    }
    return null
  }

  function scalar(text) {
    if (text.startsWith('"')) return JSON.parse(text)
    if (text.startsWith("'")) return text.slice(1, -1).replaceAll("''", "'")
    if (text.startsWith('[') && text.endsWith(']')) {
      const inner = text.slice(1, -1).trim()
      return inner === '' ? [] : inner.split(',').map((value) => scalar(value.trim()))
    }
    if (text === 'true') return true
    if (text === 'false') return false
    if (text === 'null' || text === '~') return null
    if (/^-?\d+(?:\.\d+)?$/.test(text)) return Number(text)
    return text
  }

  function value(raw, index, parentIndent) {
    if (raw === '') {
      const child = nextContent(index)
      return child < lines.length && lines[child].indent > parentIndent
        ? block(child, lines[child].indent)
        : [null, index]
    }
    if (/^[|>][+-]?$/.test(raw)) {
      const child = nextContent(index)
      if (child >= lines.length || lines[child].indent <= parentIndent) return ['', index]
      const contentIndent = lines[child].indent
      const content = []
      index = child
      while (index < lines.length) {
        const line = lines[index]
        if (line.text !== '' && line.indent <= parentIndent) break
        content.push(line.indent >= contentIndent ? line.raw.slice(contentIndent) : '')
        index++
      }
      const text = content.join('\n').replace(/\n+$/, '')
      return [raw.startsWith('>') ? text.replace(/\n+/g, ' ') : text, index]
    }
    return [scalar(raw), index]
  }

  function mapping(index, indent) {
    const result = {}
    while (index < lines.length) {
      index = nextContent(index)
      if (index >= lines.length || lines[index].indent < indent) break
      assert.equal(lines[index].indent, indent, `unexpected YAML indentation: ${lines[index].raw}`)
      assert.ok(!lines[index].text.startsWith('- '), `expected mapping: ${lines[index].raw}`)
      const entry = splitEntry(lines[index].text)
      assert.ok(entry, `expected key/value mapping: ${lines[index].raw}`)
      const [key, raw] = entry
      assert.ok(!Object.hasOwn(result, key), `duplicate YAML key: ${key}`)
      let parsed
      ;[parsed, index] = value(raw, index + 1, indent)
      result[key] = parsed
    }
    return [result, index]
  }

  function sequence(index, indent) {
    const result = []
    while (index < lines.length) {
      index = nextContent(index)
      if (index >= lines.length || lines[index].indent < indent) break
      assert.equal(lines[index].indent, indent, `unexpected YAML indentation: ${lines[index].raw}`)
      assert.ok(lines[index].text.startsWith('- '), `expected sequence item: ${lines[index].raw}`)
      const content = lines[index].text.slice(2).trim()
      const entry = splitEntry(content)
      if (entry === null) {
        result.push(scalar(content))
        index++
        continue
      }
      const [key, raw] = entry
      const itemIndent = indent + 2
      let parsed
      ;[parsed, index] = value(raw, index + 1, itemIndent)
      const item = { [key]: parsed }
      const child = nextContent(index)
      if (child < lines.length && lines[child].indent > indent) {
        assert.equal(lines[child].indent, itemIndent, `unexpected sequence indentation: ${lines[child].raw}`)
        let remainder
        ;[remainder, index] = mapping(child, itemIndent)
        Object.assign(item, remainder)
      }
      result.push(item)
    }
    return [result, index]
  }

  function block(index, indent) {
    return lines[index].text.startsWith('- ')
      ? sequence(index, indent)
      : mapping(index, indent)
  }

  const start = nextContent(0)
  const [document, end] = block(start, lines[start].indent)
  assert.equal(nextContent(end), lines.length, 'unparsed workflow content')
  return document
}

function stripYamlComment(raw) {
  let quote = ''
  let escaped = false
  for (let index = 0; index < raw.length; index++) {
    const character = raw[index]
    if (quote !== '') {
      if (escaped) escaped = false
      else if (character === '\\') escaped = true
      else if (character === quote) quote = ''
    } else if (character === '"' || character === "'") {
      quote = character
    } else if (character === '#' && (index === 0 || /\s/.test(raw[index - 1]))) {
      return raw.slice(0, index)
    }
  }
  return raw
}

function job(name, document = workflow) {
  assert.ok(document.jobs?.[name], `missing CI job: ${name}`)
  return document.jobs[name]
}

function steps(name, document = workflow) {
  const result = job(name, document).steps
  assert.ok(Array.isArray(result) && result.length > 0, `missing CI steps: ${name}`)
  return result
}

function step(name, stepName) {
  const result = steps(name).find((candidate) => candidate.name === stepName)
  assert.ok(result, `missing CI step: ${name} / ${stepName}`)
  return result
}

function commandLines(name, document = workflow) {
  return commandsFromSteps(steps(name, document))
}

function commandsFromSteps(stepList) {
  return stepList.flatMap((candidate) => (candidate.run ?? '').split('\n'))
    .map((line) => line.trim())
    .filter((line) => line !== '' && !line.startsWith('#'))
    .flatMap((line) => line.split(/\s*&&\s*/))
}

function argv(command) {
  return [...command.matchAll(/"([^"]*)"|'([^']*)'|([^\s]+)/g)]
    .map((match) => match[1] ?? match[2] ?? match[3])
}

function assertCommands(name, expected) {
  assert.deepEqual(commandLines(name).map(argv), expected, `unexpected commands in CI job: ${name}`)
}

function assertAction(name, action) {
  assert.ok(steps(name).some((candidate) => candidate.uses === action), `missing action ${action} in ${name}`)
}

test('workflow parser preserves structured steps and executable block commands', () => {
  const document = parseWorkflow(`
jobs:
  example:
    runs-on: ubuntu-latest
    steps:
      - name: Example
        run: |
          # node forbidden.mjs
          echo "node is only an argument"
          node --test example.test.mjs
`)
  assert.equal(document.jobs.example['runs-on'], 'ubuntu-latest')
  assert.deepEqual(document.jobs.example.steps[0].run.split('\n').map((line) => line.trim()).filter(Boolean), [
    'echo "node is only an argument"',
    'node --test example.test.mjs',
  ])
  assert.deepEqual(commandLines('example', document).map(argv), [
    ['echo', 'node is only an argument'],
    ['node', '--test', 'example.test.mjs'],
  ])
})

test('Android CI runs static, lint and unit checks with JDK 17 and the pinned wrapper', () => {
  const java = step('android', 'Set up JDK 17')
  assert.equal(java.uses, 'actions/setup-java@v4')
  assert.equal(java.with.distribution, 'temurin')
  assert.equal(String(java.with['java-version']), '17')
  const verification = step('android', 'Verify Android source, lint and unit tests')
  assert.equal(verification['working-directory'], 'apps/android-native')
  assertCommands('android', [
    ['python3', 'scripts/verify_static.py'],
    ['./gradlew', ':app:lintDebug', ':app:testDebugUnitTest', '--no-daemon'],
  ])
  assert.equal(job('android')['runs-on'], 'ubuntu-latest')
  assertAction('android', 'actions/checkout@v4')
  assertAction('android', 'android-actions/setup-android@v3')
})

test('Harmony CI runs both source and executable contract harnesses with Node 24', () => {
  const setup = step('harmony-static', 'Set up Node')
  assert.equal(setup.uses, 'actions/setup-node@v4')
  assert.equal(String(setup.with['node-version']), '24')
  const verification = step('harmony-static', 'Verify Harmony source and contracts')
  assert.equal(verification['working-directory'], 'apps/harmony-native')
  assertCommands('harmony-static', [
    ['node', 'scripts/check-source.mjs'],
    ['node', 'scripts/source-harness.mjs'],
  ])
  assert.equal(job('harmony-static')['runs-on'], 'ubuntu-latest')
})

test('iOS CI builds and runs the Swift package tests on macOS', () => {
  const verification = step('ios-contracts', 'Build and test Swift contracts')
  assert.equal(verification['working-directory'], 'apps/ios-native')
  assertCommands('ios-contracts', [
    ['swift', 'build'],
    ['swift', 'test'],
  ])
  assert.equal(job('ios-contracts')['runs-on'], 'macos-15')
})

test('shared contract CI installs frozen dependencies and runs typecheck, tests and CI contracts', () => {
  const install = step('shared-contracts', 'Install dependencies')
  assert.deepEqual(argv(install.run), ['pnpm', 'install', '--frozen-lockfile'])
  assert.ok(steps('shared-contracts').some((candidate) => candidate.uses === 'pnpm/action-setup@v4'))
  const setup = step('shared-contracts', 'Set up Node')
  assert.equal(setup.uses, 'actions/setup-node@v4')
  assert.equal(String(setup.with['node-version']), '24')
  assert.equal(step('shared-contracts', 'Verify full-end CI contracts').run, 'node --test scripts/fullend/ci-contracts.test.mjs')
  assertCommands('shared-contracts', [
    ['pnpm', 'install', '--frozen-lockfile'],
    ['pnpm', '--filter', '@bcgame/fullend-contracts', '-r', 'typecheck'],
    ['pnpm', '--filter', '@bcgame/fullend-contracts', '-r', 'test'],
    ['node', '--test', 'scripts/fullend/ci-contracts.test.mjs'],
  ])
})

test('frontend CI runs the root aggregate after a frozen-lockfile install', () => {
  assertCommands('frontend', [
    ['pnpm', 'install', '--frozen-lockfile'],
    ['pnpm', 'check'],
  ])
})

test('root package aggregate preserves typecheck lint test build and browser command semantics', () => {
  assert.deepEqual(argv(rootPackage.scripts.dev), ['pnpm', '--filter', 'web-h5', 'dev'])
  assert.deepEqual(argv(rootPackage.scripts.typecheck), [
    'pnpm', '--filter', '@bcgame/fullend-contracts', '--filter', 'web-*', '-r', 'typecheck',
  ])
  assert.deepEqual(argv(rootPackage.scripts.lint), ['pnpm', '--filter', 'web-*', '-r', 'lint'])
  assert.deepEqual(argv(rootPackage.scripts.test), [
    'pnpm', '--filter', '@bcgame/fullend-contracts', '--filter', 'web-*', '-r', 'test',
  ])
  assert.deepEqual(argv(rootPackage.scripts.build), ['pnpm', '--filter', 'web-*', '-r', 'build'])
  assert.deepEqual(argv(rootPackage.scripts['test:browser']), ['pnpm', '--filter', 'web-h5', 'test:browser'])
  assert.deepEqual(rootPackage.scripts.check.split('&&').map((command) => argv(command.trim())), [
    ['pnpm', 'typecheck'],
    ['pnpm', 'lint'],
    ['pnpm', 'test'],
    ['pnpm', 'build'],
    ['pnpm', 'test:browser'],
  ])
})
