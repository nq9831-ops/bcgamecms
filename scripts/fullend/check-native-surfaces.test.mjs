import assert from 'node:assert/strict'
import { spawnSync } from 'node:child_process'
import { rm } from 'node:fs/promises'
import { join } from 'node:path'
import { test } from 'node:test'
import { REPO_ROOT, createNativeFixture, replaceFixtureFile } from './test-fixtures.mjs'

const CHECKER = join(REPO_ROOT, 'scripts/fullend/check-native-surfaces.mjs')

async function check(root) {
  const { checkNativeSurfaces } = await import('./check-native-surfaces.mjs')
  return checkNativeSurfaces({ root })
}

function assertViolation(result, rule, platform) {
  assert.equal(result.ok, false)
  assert.ok(
    result.violations.some((item) => item.rule === rule && (!platform || item.platform === platform)),
    `expected ${rule} violation for ${platform ?? 'any platform'}`,
  )
  if (platform) assert.equal(result.platforms.find((item) => item.platform === platform)?.ok, false)
}

test('accepts a complete native-only fixture with secure transport and safe areas', async (t) => {
  const result = await check(await createNativeFixture(t))
  assert.equal(result.ok, true)
  assert.deepEqual(result.violations, [])
  assert.deepEqual(result.platforms.map((item) => item.platform), ['android', 'ios', 'harmonyos'])
  assert.ok(result.filesChecked >= 21)
})

const requiredFiles = [
  'apps/android-native/settings.gradle.kts',
  'apps/android-native/build.gradle.kts',
  'apps/android-native/gradle/libs.versions.toml',
  'apps/android-native/gradle.properties',
  'apps/android-native/app/build.gradle.kts',
  'apps/android-native/app/src/main/AndroidManifest.xml',
  'apps/android-native/app/src/main/res/xml/network_security_config.xml',
  'apps/android-native/app/src/main/kotlin/dev/bcgame/MainActivity.kt',
  'apps/android-native/app/src/main/kotlin/dev/bcgame/ui/AppRoot.kt',
  'apps/android-native/app/src/main/kotlin/dev/bcgame/core/ApiClient.kt',
  'apps/ios-native/Package.swift',
  'apps/ios-native/Sources/BcGame/App/BcGameApp.swift',
  'apps/ios-native/Sources/BcGame/UI/AppRoot.swift',
  'apps/ios-native/Sources/BcGame/Core/ApiClient.swift',
  'apps/harmony-native/oh-package.json5',
  'apps/harmony-native/build-profile.json5',
  'apps/harmony-native/entry/oh-package.json5',
  'apps/harmony-native/entry/src/main/module.json5',
  'apps/harmony-native/entry/src/main/ets/entryability/EntryAbility.ets',
  'apps/harmony-native/entry/src/main/ets/pages/Index.ets',
  'apps/harmony-native/entry/src/main/ets/core/ApiClient.ets',
]

for (const path of requiredFiles) {
  test(`rejects a missing platform project file: ${path}`, async (t) => {
    const root = await createNativeFixture(t)
    await rm(join(root, path))
    const result = await check(root)
    assertViolation(result, 'project-file')
    assert.ok(result.violations.some((item) => item.rule === 'project-file' && item.path === path))
  })
}

const webviewCases = [
  {
    platform: 'android',
    path: 'apps/android-native/app/src/main/kotlin/dev/bcgame/MainActivity.kt',
    content: '\nimport android.webkit.WebView\n',
  },
  {
    platform: 'ios',
    path: 'apps/ios-native/Sources/BcGame/UI/AppRoot.swift',
    content: '\nimport WebKit\nlet browser = WKWebView()\n',
  },
  {
    platform: 'harmonyos',
    path: 'apps/harmony-native/entry/src/main/ets/pages/Index.ets',
    content: "\nimport webview from '@ohos.web.webview'\n",
  },
]

for (const item of webviewCases) {
  test(`rejects a ${item.platform} WebView component`, async (t) => {
    const root = await createNativeFixture(t)
    const { appendFile } = await import('node:fs/promises')
    await appendFile(join(root, item.path), item.content)
    assertViolation(await check(root), 'webview', item.platform)
  })
}

test('rejects a Capacitor dependency even without a WebView import', async (t) => {
  const root = await createNativeFixture(t)
  const { appendFile } = await import('node:fs/promises')
  await appendFile(join(root, 'apps/android-native/app/build.gradle.kts'), '\ndependencies { implementation("com.getcapacitor:core:3.0.0") }\n')
  assertViolation(await check(root), 'web-shell', 'android')
})

test('rejects an HTML shell in native source', async (t) => {
  const root = await createNativeFixture(t)
  const { appendFile } = await import('node:fs/promises')
  await appendFile(join(root, 'apps/ios-native/Sources/BcGame/UI/AppRoot.swift'), '\nlet shell = "<html><body></body></html>"\n')
  assertViolation(await check(root), 'web-shell', 'ios')
})

const cleartextCases = [
  {
    platform: 'android',
    path: 'apps/android-native/app/src/main/AndroidManifest.xml',
    before: 'android:usesCleartextTraffic="false"',
    after: 'android:usesCleartextTraffic="true"',
  },
  {
    platform: 'android',
    path: 'apps/android-native/app/src/main/res/xml/network_security_config.xml',
    before: 'cleartextTrafficPermitted="false"',
    after: 'cleartextTrafficPermitted="true"',
  },
  {
    platform: 'harmonyos',
    path: 'apps/harmony-native/entry/src/main/module.json5',
    before: '"usesCleartextTraffic": false',
    after: '"usesCleartextTraffic": true',
  },
]

for (const item of cleartextCases) {
  test(`rejects enabled cleartext policy on ${item.platform}`, async (t) => {
    const root = await createNativeFixture(t)
    await replaceFixtureFile(root, item.path, item.before, item.after)
    assertViolation(await check(root), 'cleartext-policy', item.platform)
  })
}

for (const sourceSet of ['debug', 'demoDebug', 'androidTest']) {
  test(`rejects a cleartext override in the ${sourceSet} Android manifest`, async (t) => {
    const root = await createNativeFixture(t)
    const { mkdir, writeFile } = await import('node:fs/promises')
    const path = `apps/android-native/app/src/${sourceSet}/AndroidManifest.xml`
    await mkdir(join(root, 'apps/android-native/app/src', sourceSet), { recursive: true })
    await writeFile(join(root, path), `<manifest xmlns:android="http://schemas.android.com/apk/res/android">
  <application android:usesCleartextTraffic="true" />
</manifest>
`)
    const result = await check(root)
    assertViolation(result, 'cleartext-policy', 'android')
    assert.ok(result.violations.some((item) => item.rule === 'cleartext-policy' && item.path === path))
  })
}

test('accepts an Android source-set manifest that inherits the secure main policy', async (t) => {
  const root = await createNativeFixture(t)
  const { mkdir, writeFile } = await import('node:fs/promises')
  const directory = join(root, 'apps/android-native/app/src/debug')
  await mkdir(directory, { recursive: true })
  await writeFile(join(directory, 'AndroidManifest.xml'), '<manifest><application android:label="@string/app_name" /></manifest>\n')
  assert.equal((await check(root)).ok, true)
})

test('rejects an iOS App Transport Security cleartext exception', async (t) => {
  const root = await createNativeFixture(t)
  const { mkdir, writeFile } = await import('node:fs/promises')
  const path = join(root, 'apps/ios-native/Info.plist')
  await mkdir(join(root, 'apps/ios-native'), { recursive: true })
  await writeFile(path, `<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict><key>NSAppTransportSecurity</key><dict><key>NSAllowsArbitraryLoads</key><true/></dict></dict></plist>
`)
  assertViolation(await check(root), 'cleartext-policy', 'ios')
})

test('rejects a cleartext native API scheme', async (t) => {
  const root = await createNativeFixture(t)
  await replaceFixtureFile(
    root,
    'apps/android-native/app/src/main/kotlin/dev/bcgame/core/ApiClient.kt',
    'scheme.equals("https", ignoreCase = true)',
    'scheme.equals("http", ignoreCase = true) || scheme.equals("https", ignoreCase = true)',
  )
  const result = await check(root)
  assertViolation(result, 'cleartext-url', 'android')
  assertViolation(result, 'https-only', 'android')
})

const secretCases = [
  ['private key', '-----BEGIN RSA PRIVATE KEY-----\nfixture\n-----END RSA PRIVATE KEY-----'],
  ['AWS access key', 'AKIAABCDEFGHIJKLMNOP'],
  ['GitHub token', 'ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789'],
  ['assigned password', 'password = "correct-horse-battery-staple"'],
]

for (const [name, value] of secretCases) {
  test(`rejects an embedded ${name}`, async (t) => {
    const root = await createNativeFixture(t)
    const { appendFile } = await import('node:fs/promises')
    const { mkdir } = await import('node:fs/promises')
    await mkdir(join(root, 'apps/android-native/app/src/main/kotlin/dev/bcgame/config'), { recursive: true })
    await appendFile(join(root, 'apps/android-native/app/src/main/kotlin/dev/bcgame/config/Fixture.kt'), `package dev.bcgame.config\nval fixture = "${value}"\n`)
    const result = await check(root)
    assertViolation(result, 'secret', 'android')
    assert.ok(result.violations.every((item) => !JSON.stringify(item).includes(value)))
  })
}

test('rejects an assigned API key in native JSON configuration', async (t) => {
  const root = await createNativeFixture(t)
  const { mkdir, writeFile } = await import('node:fs/promises')
  const directory = join(root, 'apps/harmony-native/entry/src/main/resources/base/profile')
  await mkdir(directory, { recursive: true })
  await writeFile(join(directory, 'secrets.json'), '{"apiKey":"abcdefghijklmnopqrstuvwxyz123456"}\n')
  const result = await check(root)
  assertViolation(result, 'secret', 'harmonyos')
})

const safeAreaCases = [
  {
    platform: 'android',
    path: 'apps/android-native/app/src/main/kotlin/dev/bcgame/ui/AppRoot.kt',
    before: 'Scaffold { innerPadding ->\n    Column(modifier = Modifier.padding(innerPadding)) { Text("fixture") }\n  }',
    after: 'Text("no inset handling")',
  },
  {
    platform: 'ios',
    path: 'apps/ios-native/Sources/BcGame/UI/AppRoot.swift',
    before: 'NavigationStack { Text("fixture") }',
    after: 'ZStack { Text("fixture") }',
  },
  {
    platform: 'harmonyos',
    path: 'apps/harmony-native/entry/src/main/ets/pages/Index.ets',
    before: 'SafeArea { Column() { Text(\'fixture\') } }',
    after: 'Column() { Text(\'fixture\') }',
  },
]

for (const item of safeAreaCases) {
  test(`rejects missing safe-area handling on ${item.platform}`, async (t) => {
    const root = await createNativeFixture(t)
    await replaceFixtureFile(root, item.path, item.before, item.after)
    assertViolation(await check(root), 'safe-area', item.platform)
  })
}

const stringOnlySafeAreaCases = [
  {
    platform: 'android',
    path: 'apps/android-native/app/src/main/kotlin/dev/bcgame/ui/AppRoot.kt',
    before: 'Scaffold { innerPadding ->\n    Column(modifier = Modifier.padding(innerPadding)) { Text("fixture") }\n  }',
    after: 'Text("Scaffold { innerPadding -> Modifier.padding(innerPadding) } WindowInsets")',
  },
  {
    platform: 'ios',
    path: 'apps/ios-native/Sources/BcGame/UI/AppRoot.swift',
    before: 'NavigationStack { Text("fixture") }',
    after: 'ZStack { Text("NavigationStack .safeAreaInset(edge: .top)") }',
  },
  {
    platform: 'harmonyos',
    path: 'apps/harmony-native/entry/src/main/ets/pages/Index.ets',
    before: "SafeArea { Column() { Text('fixture') } }",
    after: "Column() { Text('SafeArea { .expandSafeArea([SafeAreaType.SYSTEM]) }') }",
  },
]

for (const item of stringOnlySafeAreaCases) {
  test(`does not accept ${item.platform} UI strings as safe-area code`, async (t) => {
    const root = await createNativeFixture(t)
    await replaceFixtureFile(root, item.path, item.before, item.after)
    assertViolation(await check(root), 'safe-area', item.platform)
  })
}

test('rejects a Compose Scaffold whose content padding is never applied', async (t) => {
  const root = await createNativeFixture(t)
  await replaceFixtureFile(
    root,
    'apps/android-native/app/src/main/kotlin/dev/bcgame/ui/AppRoot.kt',
    'Column(modifier = Modifier.padding(innerPadding)) { Text("fixture") }',
    'Text("fixture")',
  )
  assertViolation(await check(root), 'safe-area', 'android')
})

test('rejects ordinary Compose padding as a substitute for window insets', async (t) => {
  const root = await createNativeFixture(t)
  await replaceFixtureFile(
    root,
    'apps/android-native/app/src/main/kotlin/dev/bcgame/ui/AppRoot.kt',
    'Scaffold { innerPadding ->\n    Column(modifier = Modifier.padding(innerPadding)) { Text("fixture") }\n  }',
    'Column(modifier = Modifier.padding(16.dp)) { Text("fixture") }',
  )
  assertViolation(await check(root), 'safe-area', 'android')
})

test('does not let UI strings disguise content that ignores SwiftUI safe areas', async (t) => {
  const root = await createNativeFixture(t)
  await replaceFixtureFile(
    root,
    'apps/ios-native/Sources/BcGame/UI/AppRoot.swift',
    'NavigationStack { Text("fixture") }',
    'ZStack { Text("Theme.background").ignoresSafeArea(); NavigationStack { Text("fixture") } }',
  )
  assertViolation(await check(root), 'safe-area', 'ios')
})

test('accepts SwiftUI automatic safe areas when only the background ignores them', async (t) => {
  const root = await createNativeFixture(t)
  await replaceFixtureFile(
    root,
    'apps/ios-native/Sources/BcGame/UI/AppRoot.swift',
    'NavigationStack { Text("fixture") }',
    'ZStack { Theme.background.ignoresSafeArea(); NavigationStack { Text("fixture") } }',
  )
  assert.equal((await check(root)).ok, true)
})

test('rejects content that ignores safe areas even when a navigation container is present', async (t) => {
  const root = await createNativeFixture(t)
  const { appendFile } = await import('node:fs/promises')
  await appendFile(join(root, 'apps/ios-native/Sources/BcGame/UI/AppRoot.swift'), '\nTheme.foreground.ignoresSafeArea()\n')
  assertViolation(await check(root), 'safe-area', 'ios')
})

test('does not treat comments, XML namespaces, or UI copy as executable violations', async (t) => {
  const root = await createNativeFixture(t)
  const { appendFile, mkdir } = await import('node:fs/promises')
  await appendFile(join(root, 'apps/android-native/app/src/main/kotlin/dev/bcgame/MainActivity.kt'), '\n// WebView and http://example.invalid are forbidden\n')
  const values = join(root, 'apps/android-native/app/src/main/res/values')
  await mkdir(values, { recursive: true })
  await appendFile(join(values, 'strings.xml'), '<resources><string name="copy">WebView 未使用</string></resources>\n')
  assert.equal((await check(root)).ok, true)
})

test('accepts ordinary UI copy mentioning WebView and window inset APIs', async (t) => {
  const root = await createNativeFixture(t)
  const { appendFile } = await import('node:fs/promises')
  await appendFile(join(root, 'apps/android-native/app/src/main/kotlin/dev/bcgame/ui/AppRoot.kt'), '\nText("WKWebView 与 WindowInsets 仅用于文案说明")\n')
  await appendFile(join(root, 'apps/ios-native/Sources/BcGame/UI/AppRoot.swift'), '\nText("WKWebView 与 WindowInsets 仅用于文案说明")\n')
  await appendFile(join(root, 'apps/harmony-native/entry/src/main/ets/pages/Index.ets'), '\nText("WKWebView 与 WindowInsets 仅用于文案说明")\n')
  assert.equal((await check(root)).ok, true)
})

test('accepts a real Compose window-inset modifier application', async (t) => {
  const root = await createNativeFixture(t)
  await replaceFixtureFile(
    root,
    'apps/android-native/app/src/main/kotlin/dev/bcgame/ui/AppRoot.kt',
    'Scaffold { innerPadding ->\n    Column(modifier = Modifier.padding(innerPadding)) { Text("fixture") }\n  }',
    'Column(modifier = Modifier.windowInsetsPadding(WindowInsets.systemBars)) { Text("fixture") }',
  )
  assert.equal((await check(root)).ok, true)
})

test('does not accept string literals as evidence of a native UI stack', async (t) => {
  const root = await createNativeFixture(t)
  const { writeFile } = await import('node:fs/promises')
  await writeFile(
    join(root, 'apps/ios-native/Sources/BcGame/App/BcGameApp.swift'),
    'let description = "import SwiftUI; @main struct Fixture: App"\n',
  )
  await writeFile(
    join(root, 'apps/ios-native/Sources/BcGame/UI/AppRoot.swift'),
    'let description = "import SwiftUI; struct AppRoot: View"\n',
  )
  assertViolation(await check(root), 'native-stack', 'ios')
})

test('ignores generated SwiftPM build artifacts during source audit', async (t) => {
  const root = await createNativeFixture(t)
  const { mkdir, writeFile } = await import('node:fs/promises')
  const directory = join(root, 'apps/ios-native/.build/generated')
  await mkdir(directory, { recursive: true })
  await writeFile(join(directory, 'Generated.swift'), 'let generatedURL = "http://generated.invalid"\n')
  const result = await check(root)
  assert.equal(result.ok, true)
  assert.ok(!result.violations.some((item) => item.path.includes('/.build/')))
})

test('CLI emits machine-readable JSON and exits nonzero for a violation', async (t) => {
  const root = await createNativeFixture(t)
  const valid = spawnSync(process.execPath, [CHECKER, '--root', root], { encoding: 'utf8' })
  assert.equal(valid.status, 0, valid.stderr)
  assert.equal(JSON.parse(valid.stdout).ok, true)

  const { appendFile } = await import('node:fs/promises')
  await appendFile(join(root, 'apps/ios-native/Sources/BcGame/UI/AppRoot.swift'), '\nlet browser = WKWebView()\n')
  const invalid = spawnSync(process.execPath, [CHECKER, '--root', root], { encoding: 'utf8' })
  assert.equal(invalid.status, 1, invalid.stderr)
  assertViolation(JSON.parse(invalid.stdout), 'webview', 'ios')
})
