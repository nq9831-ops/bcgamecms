import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'
import { test } from 'node:test'
import { REPO_ROOT } from './test-fixtures.mjs'

const WORKFLOW_PATH = join(REPO_ROOT, '.github/workflows/ci.yml')
const PLATFORM_BUILDS = [
  { job: 'android-build', marker: 'apps/android-native/settings.gradle.kts', detect: 'Detect Android project files', build: 'Build and test Android debug variant' },
  { job: 'harmony-build', marker: 'apps/harmony-native/build-profile.json5', detect: 'Detect HarmonyOS project files', build: 'Build HarmonyOS HAP' },
  { job: 'ios-build', marker: 'apps/ios-native/Package.swift', detect: 'Detect Apple project files', build: 'Run Swift package tests' },
]

function loadWorkflow() {
  const parsed = spawnSync('ruby', ['-ryaml', '-rjson', '-e', 'puts JSON.generate(YAML.load_file(ARGV.fetch(0)))', WORKFLOW_PATH], { encoding: 'utf8' })
  assert.equal(parsed.status, 0, parsed.stderr)
  return JSON.parse(parsed.stdout)
}

function evaluateStepIf(expression, outputs) {
  const normalized = expression.trim().replace(/^\$\{\{\s*/, '').replace(/\s*\}\}$/, '')
  return normalized.split(/\s*&&\s*/).every((term) => {
    const match = term.match(/^steps\.([a-z_]+)\.outputs\.([a-z_]+)\s*==\s*'([^']*)'$/)
    assert.ok(match, `unsupported platform build condition: ${term}`)
    return outputs[match[1]]?.[match[2]] === match[3]
  })
}

test('platform build jobs do not use unsupported job-level hashFiles conditions', () => {
  const workflow = loadWorkflow()
  for (const { job } of PLATFORM_BUILDS) {
    assert.equal(workflow.jobs[job]?.if, undefined, `${job} must decide at step level after checkout`)
  }
})

test('checkout precedes shell-based project detection for every platform build', () => {
  const workflow = loadWorkflow()
  for (const { job, detect } of PLATFORM_BUILDS) {
    const steps = workflow.jobs[job]?.steps ?? []
    const checkout = steps.findIndex((step) => step.uses?.startsWith('actions/checkout@'))
    const project = steps.findIndex((step) => step.name === detect)
    assert.ok(checkout >= 0, `${job} must check out project files`)
    assert.ok(project > checkout, `${job} must detect project files after checkout`)
    assert.equal(steps[project].id, 'project')
    assert.equal(steps[project].shell, 'bash')
    const toolchain = steps.findIndex((step) => step.id === 'toolchain')
    assert.ok(steps[toolchain]?.if, `${job} must skip toolchain detection when project files are absent`)
    assert.equal(evaluateStepIf(steps[toolchain].if, { project: { present: 'true' } }), true)
    assert.equal(evaluateStepIf(steps[toolchain].if, { project: { present: 'false' } }), false)
  }
})

test('project detection reports marker presence from the checked-out filesystem', async (t) => {
  const workflow = loadWorkflow()
  for (const { job, marker, detect } of PLATFORM_BUILDS) {
    const root = await mkdtemp(join(tmpdir(), 'bcgame-ci-project-'))
    t.after(() => rm(root, { recursive: true, force: true }))
    const step = workflow.jobs[job].steps.find((item) => item.name === detect)
    assert.ok(step, `${job} must have a project detection step`)
    const output = join(root, 'github-output')

    const absent = spawnSync('bash', ['-e', '-o', 'pipefail', '-c', step.run], {
      cwd: root,
      env: { ...process.env, GITHUB_OUTPUT: output },
      encoding: 'utf8',
    })
    assert.equal(absent.status, 0, absent.stderr)
    assert.equal(await readFile(output, 'utf8'), 'present=false\n')

    await mkdir(dirname(join(root, marker)), { recursive: true })
    await writeFile(join(root, marker), 'fixture\n')
    const present = spawnSync('bash', ['-e', '-o', 'pipefail', '-c', step.run], {
      cwd: root,
      env: { ...process.env, GITHUB_OUTPUT: output },
      encoding: 'utf8',
    })
    assert.equal(present.status, 0, present.stderr)
    assert.equal(await readFile(output, 'utf8'), 'present=false\npresent=true\n')
  }
})

test('platform build steps require both project presence and toolchain availability', () => {
  const workflow = loadWorkflow()
  for (const { job, build } of PLATFORM_BUILDS) {
    const step = workflow.jobs[job]?.steps.find((item) => item.name === build)
    assert.ok(step?.if, `${build} must have a step-level condition`)
    assert.equal(evaluateStepIf(step.if, { project: { present: 'true' }, toolchain: { available: 'true' } }), true)
    assert.equal(evaluateStepIf(step.if, { project: { present: 'false' }, toolchain: { available: 'true' } }), false)
    assert.equal(evaluateStepIf(step.if, { project: { present: 'true' }, toolchain: { available: 'false' } }), false)
  }
})

test('native static CI validates GitHub Actions expressions with actionlint', () => {
  const workflow = loadWorkflow()
  const step = workflow.jobs['native-static']?.steps.find((item) =>
    item.uses?.startsWith('rhysd/actionlint@') ||
    (typeof item.run === 'string' && item.run.includes('rhysd/actionlint')),
  )
  assert.ok(step, 'native-static must run actionlint')
})

test('every CI shell block passes bash syntax validation', () => {
  const workflow = loadWorkflow()
  for (const [job, definition] of Object.entries(workflow.jobs)) {
    for (const step of definition.steps ?? []) {
      if (!step.run) continue
      const checked = spawnSync('bash', ['-n'], { input: step.run, encoding: 'utf8' })
      assert.equal(checked.status, 0, `${job}/${step.name}: ${checked.stderr}`)
    }
  }
})
