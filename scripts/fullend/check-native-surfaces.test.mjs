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

const interpolationCases = [
  {
    platform: 'android',
    path: 'apps/android-native/app/src/main/kotlin/dev/bcgame/ui/AppRoot.kt',
    content: '\nval label = """Native ${if (true) "${WebView(this)}" else "safe"}"""\n',
  },
  {
    platform: 'ios',
    path: 'apps/ios-native/Sources/BcGame/UI/AppRoot.swift',
    content: '\nlet label = """Native \\(if true { "\\(WKWebView())" } else { "safe" })"""\n',
  },
  {
    platform: 'harmonyos',
    path: 'apps/harmony-native/entry/src/main/ets/pages/Index.ets',
    content: '\nconst label = `Native ${true ? `${Web({ src: "https://example.invalid" })}` : "safe"}`\n',
  },
]

for (const item of interpolationCases) {
  test(`rejects ${item.platform} WebView construction nested in string interpolation`, async (t) => {
    const root = await createNativeFixture(t)
    const { appendFile } = await import('node:fs/promises')
    await appendFile(join(root, item.path), item.content)
    assertViolation(await check(root), 'webview', item.platform)
  })
}

const interpolationCopyCases = [
  {
    platform: 'android',
    path: 'apps/android-native/app/src/main/kotlin/dev/bcgame/ui/AppRoot.kt',
    content: '\nText("WKWebView $name")\n',
  },
  {
    platform: 'ios',
    path: 'apps/ios-native/Sources/BcGame/UI/AppRoot.swift',
    content: '\nText("WKWebView \\(name)")\n',
  },
  {
    platform: 'harmonyos',
    path: 'apps/harmony-native/entry/src/main/ets/pages/Index.ets',
    content: '\nText(`WKWebView ${name}`)\n',
  },
]

for (const item of interpolationCopyCases) {
  test(`allows ${item.platform} UI copy around a harmless interpolation expression`, async (t) => {
    const root = await createNativeFixture(t)
    const { appendFile } = await import('node:fs/promises')
    await appendFile(join(root, item.path), item.content)
    assert.equal((await check(root)).ok, true)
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

test('rejects a cleartext override in an Android scripts source-set manifest', async (t) => {
  const root = await createNativeFixture(t)
  const { mkdir, writeFile } = await import('node:fs/promises')
  const path = 'apps/android-native/app/src/scripts/debug/AndroidManifest.xml'
  await mkdir(join(root, 'apps/android-native/app/src/scripts/debug'), { recursive: true })
  await writeFile(join(root, path), `<manifest xmlns:android="http://schemas.android.com/apk/res/android">
  <application android:usesCleartextTraffic="true" />
</manifest>
`)
  const result = await check(root)
  assertViolation(result, 'cleartext-policy', 'android')
  assert.ok(result.violations.some((item) => item.rule === 'cleartext-policy' && item.path === path))
})

test('enumerates a secure scripts source-set manifest without scanning excluded sibling sources', async (t) => {
  const root = await createNativeFixture(t)
  const { mkdir, writeFile } = await import('node:fs/promises')
  const directory = join(root, 'apps/android-native/app/src/scripts/debug')
  await mkdir(directory, { recursive: true })
  await writeFile(join(directory, 'AndroidManifest.xml'), '<manifest><application android:label="@string/app_name" /></manifest>\n')
  await writeFile(join(directory, 'Ignored.kt'), 'import android.webkit.WebView\n')
  const result = await check(root)
  assert.equal(result.ok, true)
  assert.ok(!result.violations.some((item) => item.path.includes('/app/src/scripts/debug/Ignored.kt')))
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

const unboundSafeAreaCases = [
  {
    platform: 'android',
    name: 'an unused Compose window-inset modifier',
    path: 'apps/android-native/app/src/main/kotlin/dev/bcgame/ui/AppRoot.kt',
    before: 'Scaffold { innerPadding ->\n    Column(modifier = Modifier.padding(innerPadding)) { Text("fixture") }\n  }',
    after: 'val rootInsets = Modifier.windowInsetsPadding(WindowInsets.systemBars)\n  Column { Text("fixture") }',
  },
  {
    platform: 'android',
    name: 'a Compose inset modifier bound only to nested content',
    path: 'apps/android-native/app/src/main/kotlin/dev/bcgame/ui/AppRoot.kt',
    before: 'Scaffold { innerPadding ->\n    Column(modifier = Modifier.padding(innerPadding)) { Text("fixture") }\n  }',
    after: 'Column { Text("fixture", modifier = Modifier.windowInsetsPadding(WindowInsets.systemBars)) }',
  },
  {
    platform: 'android',
    name: 'Scaffold content padding bound only to nested content',
    path: 'apps/android-native/app/src/main/kotlin/dev/bcgame/ui/AppRoot.kt',
    before: 'Scaffold { innerPadding ->\n    Column(modifier = Modifier.padding(innerPadding)) { Text("fixture") }\n  }',
    after: 'Scaffold { innerPadding ->\n    Column { Text("fixture", modifier = Modifier.padding(innerPadding)) }\n  }',
  },
  {
    platform: 'harmonyos',
    name: 'an empty ArkUI SafeArea',
    path: 'apps/harmony-native/entry/src/main/ets/pages/Index.ets',
    before: "SafeArea { Column() { Text('fixture') } }",
    after: 'SafeArea {}',
  },
  {
    platform: 'harmonyos',
    name: 'ArkUI content beside SafeArea',
    path: 'apps/harmony-native/entry/src/main/ets/pages/Index.ets',
    before: "SafeArea { Column() { Text('fixture') } }",
    after: "Text('outside')\n    SafeArea { Column() { Text('fixture') } }",
  },
  {
    platform: 'harmonyos',
    name: 'ArkUI content after SafeArea',
    path: 'apps/harmony-native/entry/src/main/ets/pages/Index.ets',
    before: "SafeArea { Column() { Text('fixture') } }",
    after: "SafeArea { Column() { Text('fixture') } }\n    Text('outside')",
  },
  {
    platform: 'harmonyos',
    name: 'expandSafeArea attached to an empty ArkUI SafeArea',
    path: 'apps/harmony-native/entry/src/main/ets/pages/Index.ets',
    before: "SafeArea { Column() { Text('fixture') } }",
    after: 'SafeArea {}.expandSafeArea([SafeAreaType.SYSTEM])',
  },
]

for (const item of unboundSafeAreaCases) {
  test(`rejects ${item.name}`, async (t) => {
    const root = await createNativeFixture(t)
    await replaceFixtureFile(root, item.path, item.before, item.after)
    assertViolation(await check(root), 'safe-area', item.platform)
  })
}

test('accepts a Compose root modifier resolved from a used inset variable', async (t) => {
  const root = await createNativeFixture(t)
  await replaceFixtureFile(
    root,
    'apps/android-native/app/src/main/kotlin/dev/bcgame/ui/AppRoot.kt',
    'Scaffold { innerPadding ->\n    Column(modifier = Modifier.padding(innerPadding)) { Text("fixture") }\n  }',
    'val rootInsets = Modifier.windowInsetsPadding(WindowInsets.systemBars)\n  Column(modifier = rootInsets) { Text("fixture") }',
  )
  assert.equal((await check(root)).ok, true)
})

const positionalComposeCases = [
  {
    name: 'a positional window-inset modifier on the root',
    after: 'Column(Modifier.windowInsetsPadding(WindowInsets.systemBars)) { Text("fixture") }',
  },
  {
    name: 'a positional Scaffold content padding modifier on the root',
    after: 'Scaffold { innerPadding ->\n    Column(Modifier.padding(innerPadding)) { Text("fixture") }\n  }',
  },
  {
    name: 'an expression-body Composable with a bound root inset modifier',
    after: 'fun AppRoot() = Column(modifier = Modifier.windowInsetsPadding(WindowInsets.systemBars)) { Text("fixture") }',
    before: 'fun AppRoot() {\n  Scaffold { innerPadding ->\n    Column(modifier = Modifier.padding(innerPadding)) { Text("fixture") }\n  }\n}',
  },
]

for (const item of positionalComposeCases) {
  test(`accepts ${item.name}`, async (t) => {
    const root = await createNativeFixture(t)
    await replaceFixtureFile(
      root,
      'apps/android-native/app/src/main/kotlin/dev/bcgame/ui/AppRoot.kt',
      item.before ?? 'Scaffold { innerPadding ->\n    Column(modifier = Modifier.padding(innerPadding)) { Text("fixture") }\n  }',
      item.after,
    )
    assert.equal((await check(root)).ok, true)
  })
}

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

test('accepts a multiline SwiftUI background receiver modifier chain before ignoresSafeArea', async (t) => {
  const root = await createNativeFixture(t)
  await replaceFixtureFile(
    root,
    'apps/ios-native/Sources/BcGame/UI/AppRoot.swift',
    'NavigationStack { Text("fixture") }',
    `ZStack {
      Theme.background
        .opacity(0.8)
        .ignoresSafeArea()
      NavigationStack { Text("fixture") }
    }`,
  )
  assert.equal((await check(root)).ok, true)
})

test('rejects a multiline SwiftUI foreground modifier chain before ignoresSafeArea', async (t) => {
  const root = await createNativeFixture(t)
  await replaceFixtureFile(
    root,
    'apps/ios-native/Sources/BcGame/UI/AppRoot.swift',
    'NavigationStack { Text("fixture") }',
    `ZStack {
      Theme.foreground
        .opacity(0.8)
        .ignoresSafeArea()
      NavigationStack { Text("fixture") }
    }`,
  )
  assertViolation(await check(root), 'safe-area', 'ios')
})

test('does not exempt SwiftUI content merely because its modifier chain applies a background', async (t) => {
  const root = await createNativeFixture(t)
  await replaceFixtureFile(
    root,
    'apps/ios-native/Sources/BcGame/UI/AppRoot.swift',
    'NavigationStack { Text("fixture") }',
    `ZStack {
      Text("foreground")
        .background(Theme.background)
        .ignoresSafeArea()
      NavigationStack { Text("fixture") }
    }`,
  )
  assertViolation(await check(root), 'safe-area', 'ios')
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

const tripleQuotedInterpolationCases = [
  {
    platform: 'android',
    path: 'apps/android-native/app/src/main/kotlin/dev/bcgame/ui/AppRoot.kt',
    content: '\nval label = """copy "quoted // still raw ${WebView(this)}"""\n',
  },
  {
    platform: 'android',
    path: 'apps/android-native/app/src/main/kotlin/dev/bcgame/ui/AppRoot.kt',
    content: '\nval label = """copy "quoted // still raw ${if (true) "${WebView(this)}" else "safe"}"""\n',
  },
  {
    platform: 'ios',
    path: 'apps/ios-native/Sources/BcGame/UI/AppRoot.swift',
    content: '\nlet label = """copy "quoted // still raw \\(WKWebView())"""\n',
  },
  {
    platform: 'ios',
    path: 'apps/ios-native/Sources/BcGame/UI/AppRoot.swift',
    content: '\nlet label = """copy "quoted // still raw \\(if true { "\\(WKWebView())" } else { "safe" })"""\n',
  },
  {
    platform: 'android',
    path: 'apps/android-native/app/src/main/kotlin/dev/bcgame/ui/AppRoot.kt',
    content: '\nval label = """raw " // ${if (true) { """${WebView(this)}""" } else { "safe" }}"""\n',
  },
  {
    platform: 'ios',
    path: 'apps/ios-native/Sources/BcGame/UI/AppRoot.swift',
    content: '\nlet label = """raw " // \\(if true { """\\(WKWebView())""" } else { "safe" })"""\n',
  },
]

for (const item of tripleQuotedInterpolationCases) {
  test(`scans ${item.platform} interpolation after quotes and comment markers in a raw string`, async (t) => {
    const root = await createNativeFixture(t)
    const { appendFile } = await import('node:fs/promises')
    await appendFile(join(root, item.path), item.content)
    assertViolation(await check(root), 'webview', item.platform)
  })
}

const escapedInterpolationCases = [
  {
    platform: 'android',
    path: 'apps/android-native/app/src/main/kotlin/dev/bcgame/ui/AppRoot.kt',
    content: '\nval label = "copy \\"quoted\\" // still string ${WebView(this)}"\n',
  },
  {
    platform: 'ios',
    path: 'apps/ios-native/Sources/BcGame/UI/AppRoot.swift',
    content: '\nlet label = "copy \\"quoted\\" // still string \\(WKWebView())"\n',
  },
]

for (const item of escapedInterpolationCases) {
  test(`keeps scanning ${item.platform} interpolation after escaped quotes`, async (t) => {
    const root = await createNativeFixture(t)
    const { appendFile } = await import('node:fs/promises')
    await appendFile(join(root, item.path), item.content)
    assertViolation(await check(root), 'webview', item.platform)
  })
}

test('allows raw Kotlin and Swift copy containing quotes and comment markers', async (t) => {
  const root = await createNativeFixture(t)
  const { appendFile } = await import('node:fs/promises')
  await appendFile(join(root, 'apps/android-native/app/src/main/kotlin/dev/bcgame/ui/AppRoot.kt'), '\nText("""copy "quoted" // WebView is documentation""")\n')
  await appendFile(join(root, 'apps/ios-native/Sources/BcGame/UI/AppRoot.swift'), '\nText("""copy "quoted" // WKWebView is documentation""")\n')
  assert.equal((await check(root)).ok, true)
})

const composeRootCases = [
  {
    name: 'an inset modifier in an unreachable helper Composable',
    after: `fun AppRoot() { Column { Text("fixture") } }
@Composable
private fun SafeHelper() {
  Column(modifier = Modifier.windowInsetsPadding(WindowInsets.systemBars)) { Text("fixture") }
}`,
    safe: false,
  },
  {
    name: 'an unsafe AppRoot beside a safe unrelated Composable',
    after: `fun AppRoot() { Column { Text("fixture") } }
@Composable
private fun AppNavigation() {
  Scaffold { innerPadding -> Column(modifier = Modifier.padding(innerPadding)) { Text("fixture") } }
}`,
    safe: false,
  },
  {
    name: 'every Compose if root branch',
    after: `fun AppRoot() {
  if (ready) {
    Column(modifier = Modifier.windowInsetsPadding(WindowInsets.systemBars)) { Text("fixture") }
  } else {
    Column { Text("unsafe") }
  }
}`,
    safe: false,
  },
  {
    name: 'an unsafe Compose when branch beside a safe branch',
    after: `fun AppRoot() {
  when (page) {
    1 -> Column(modifier = Modifier.windowInsetsPadding(WindowInsets.systemBars)) { Text("safe") }
    else -> Column { Text("unsafe") }
  }
}`,
    safe: false,
  },
  {
    name: 'an unsafe Compose root sibling beside a safe root',
    after: `fun AppRoot() {
  Column(modifier = Modifier.windowInsetsPadding(WindowInsets.systemBars)) { Text("safe") }
  Column { Text("unsafe") }
}`,
    safe: false,
  },
  {
    name: 'an unsafe lowercase helper call in a Compose else branch',
    after: `fun AppRoot() {
  if (ready) {
    Column(modifier = Modifier.windowInsetsPadding(WindowInsets.systemBars)) { Text("safe") }
  } else {
    unsafeContent()
  }
}
@Composable
private fun unsafeContent() { Column { Text("unsafe") } }`,
    safe: false,
  },
]

for (const item of composeRootCases) {
  test(`rejects ${item.name}`, async (t) => {
    const root = await createNativeFixture(t)
    await replaceFixtureFile(
      root,
      'apps/android-native/app/src/main/kotlin/dev/bcgame/ui/AppRoot.kt',
      'fun AppRoot() {\n  Scaffold { innerPadding ->\n    Column(modifier = Modifier.padding(innerPadding)) { Text("fixture") }\n  }\n}',
      item.after,
    )
    assertViolation(await check(root), 'safe-area', 'android')
  })
}

test('accepts the actual AppRoot theme and AppNavigation call chain', async (t) => {
  const root = await createNativeFixture(t)
  await replaceFixtureFile(
    root,
    'apps/android-native/app/src/main/kotlin/dev/bcgame/ui/AppRoot.kt',
    'fun AppRoot() {\n  Scaffold { innerPadding ->\n    Column(modifier = Modifier.padding(innerPadding)) { Text("fixture") }\n  }\n}',
    `@Composable
fun AppRoot() {
  BcgameTheme { AppNavigation() }
}

@Composable
private fun AppNavigation() {
  Scaffold { innerPadding ->
    Column(modifier = Modifier.padding(innerPadding)) { Text("fixture") }
  }
}`,
  )
  assert.equal((await check(root)).ok, true)
})

test('accepts Compose when every possible root branch handles insets', async (t) => {
  const root = await createNativeFixture(t)
  await replaceFixtureFile(
    root,
    'apps/android-native/app/src/main/kotlin/dev/bcgame/ui/AppRoot.kt',
    'fun AppRoot() {\n  Scaffold { innerPadding ->\n    Column(modifier = Modifier.padding(innerPadding)) { Text("fixture") }\n  }\n}',
    `fun AppRoot() {
  when (page) {
    1 -> Column(modifier = Modifier.windowInsetsPadding(WindowInsets.systemBars)) { Text("one") }
    else -> Column(modifier = Modifier.windowInsetsPadding(WindowInsets.systemBars)) { Text("other") }
  }
}`,
  )
  assert.equal((await check(root)).ok, true)
})

const arkUiRootCases = [
  {
    name: 'a SafeArea in an unrelated Component build',
    after: `@Entry
struct Index {
  build() { Column() { Text('unsafe') } }
}
@Component
struct Helper {
  build() { SafeArea { Column() { Text('safe') } } }
}`,
  },
  {
    name: 'an unsafe else branch in the Entry build',
    after: `@Entry
struct Index {
  build() {
    if (ready) {
      SafeArea { Column() { Text('safe') } }
    } else {
      Column() { Text('unsafe') }
    }
  }
}`,
  },
]

for (const item of arkUiRootCases) {
  test(`rejects ${item.name}`, async (t) => {
    const root = await createNativeFixture(t)
    await replaceFixtureFile(
      root,
      'apps/harmony-native/entry/src/main/ets/pages/Index.ets',
      '@Entry\nstruct Index {\n  build() { SafeArea { Column() { Text(\'fixture\') } } }\n}',
      item.after,
    )
    assertViolation(await check(root), 'safe-area', 'harmonyos')
  })
}

test('accepts ArkUI when every Entry build root branch is wrapped in SafeArea', async (t) => {
  const root = await createNativeFixture(t)
  await replaceFixtureFile(
    root,
    'apps/harmony-native/entry/src/main/ets/pages/Index.ets',
    '@Entry\nstruct Index {\n  build() { SafeArea { Column() { Text(\'fixture\') } } }\n}',
    `@Entry
struct Index {
  build() {
    if (ready) {
      SafeArea { Column() { Text('ready') } }
    } else {
      SafeArea { Column() { Text('other') } }
    }
  }
}`,
  )
  assert.equal((await check(root)).ok, true)
})

test('accepts a multiline SwiftUI background chain with atomic background and overlay closures', async (t) => {
  const root = await createNativeFixture(t)
  await replaceFixtureFile(
    root,
    'apps/ios-native/Sources/BcGame/UI/AppRoot.swift',
    'NavigationStack { Text("fixture") }',
    `ZStack {
      Theme.background
        .opacity(0.8)
        .background {
          Color.clear
        }
        .overlay {
          Text("decoration")
        }
        .ignoresSafeArea()
      NavigationStack { Text("fixture") }
    }`,
  )
  assert.equal((await check(root)).ok, true)
})

test('accepts a same-line SwiftUI background chain with modifier closures', async (t) => {
  const root = await createNativeFixture(t)
  await replaceFixtureFile(
    root,
    'apps/ios-native/Sources/BcGame/UI/AppRoot.swift',
    'NavigationStack { Text("fixture") }',
    'ZStack { Theme.background.background { Color.clear }.overlay { Text("decoration") }.ignoresSafeArea(); NavigationStack { Text("fixture") } }',
  )
  assert.equal((await check(root)).ok, true)
})

test('does not exempt SwiftUI content because background and overlay closures precede ignoresSafeArea', async (t) => {
  const root = await createNativeFixture(t)
  await replaceFixtureFile(
    root,
    'apps/ios-native/Sources/BcGame/UI/AppRoot.swift',
    'NavigationStack { Text("fixture") }',
    `ZStack {
      Text("foreground")
        .background {
          Theme.background
        }
        .overlay {
          Text("decoration")
        }
        .ignoresSafeArea()
      NavigationStack { Text("fixture") }
    }`,
  )
  assertViolation(await check(root), 'safe-area', 'ios')
})

test('still rejects unsafe SwiftUI content nested inside a decorative background closure', async (t) => {
  const root = await createNativeFixture(t)
  await replaceFixtureFile(
    root,
    'apps/ios-native/Sources/BcGame/UI/AppRoot.swift',
    'NavigationStack { Text("fixture") }',
    `ZStack {
      Theme.background
        .background {
          Text("foreground").ignoresSafeArea()
        }
        .ignoresSafeArea()
      NavigationStack { Text("fixture") }
    }`,
  )
  assertViolation(await check(root), 'safe-area', 'ios')
})
