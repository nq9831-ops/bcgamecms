import { mkdir, mkdtemp, readFile, rm, writeFile } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { dirname, join } from 'node:path'
import { fileURLToPath } from 'node:url'

export const REPO_ROOT = fileURLToPath(new URL('../..', import.meta.url))

const NATIVE_FILES = {
  'apps/android-native/settings.gradle.kts': 'rootProject.name = "fixture"\n',
  'apps/android-native/build.gradle.kts': 'plugins {}\n',
  'apps/android-native/gradle/libs.versions.toml': '[plugins]\n',
  'apps/android-native/gradle.properties': 'org.gradle.java.installations.auto-download=false\n',
  'apps/android-native/app/build.gradle.kts': 'plugins { id("com.android.application") }\n',
  'apps/android-native/app/src/main/AndroidManifest.xml': `<?xml version="1.0" encoding="utf-8"?>
<manifest xmlns:android="http://schemas.android.com/apk/res/android">
  <application android:usesCleartextTraffic="false" android:networkSecurityConfig="@xml/network_security_config" />
</manifest>
`,
  'apps/android-native/app/src/main/res/xml/network_security_config.xml': `<network-security-config>
  <base-config cleartextTrafficPermitted="false" />
</network-security-config>
`,
  'apps/android-native/app/src/main/kotlin/dev/bcgame/MainActivity.kt': `package dev.bcgame
import androidx.activity.ComponentActivity
class MainActivity : ComponentActivity()
`,
  'apps/android-native/app/src/main/kotlin/dev/bcgame/ui/AppRoot.kt': `package dev.bcgame.ui
import androidx.compose.foundation.layout.padding
import androidx.compose.material3.Scaffold
import androidx.compose.material3.Text
import androidx.compose.ui.Modifier
fun AppRoot() {
  Scaffold { innerPadding ->
    Column(modifier = Modifier.padding(innerPadding)) { Text("fixture") }
  }
}
`,
  'apps/android-native/app/src/main/kotlin/dev/bcgame/core/ApiClient.kt': `package dev.bcgame.core
fun requireHttps(scheme: String) {
  require(scheme.equals("https", ignoreCase = true))
}
`,
  'apps/ios-native/Package.swift': `// swift-tools-version: 6.2
import PackageDescription
let package = Package(name: "Fixture")
`,
  'apps/ios-native/Sources/BcGame/App/BcGameApp.swift': `import SwiftUI
@main struct BcGameApp: App { var body: some Scene { WindowGroup { AppRoot() } } }
`,
  'apps/ios-native/Sources/BcGame/UI/AppRoot.swift': `import SwiftUI
struct AppRoot: View {
  var body: some View { NavigationStack { Text("fixture") } }
}
`,
  'apps/ios-native/Sources/BcGame/Core/ApiClient.swift': `import Foundation
func isSecureBaseURL(_ value: String) -> Bool { value.hasPrefix("https://") }
`,
  'apps/harmony-native/oh-package.json5': '{ "name": "fixture", "version": "1.0.0" }\n',
  'apps/harmony-native/build-profile.json5': '{ "products": [{ "name": "default", "signingConfigs": [] }] }\n',
  'apps/harmony-native/entry/oh-package.json5': '{ "name": "entry", "version": "1.0.0" }\n',
  'apps/harmony-native/entry/src/main/module.json5': `{
  "module": {
    "name": "entry",
    "type": "entry",
    "deviceTypes": ["phone", "tablet"],
    "usesCleartextTraffic": false,
  },
}
`,
  'apps/harmony-native/entry/src/main/ets/entryability/EntryAbility.ets': `import { UIAbility } from '@kit.AbilityKit'
export default class EntryAbility extends UIAbility {}
`,
  'apps/harmony-native/entry/src/main/ets/pages/Index.ets': `@Entry
struct Index {
  build() { SafeArea { Column() { Text('fixture') } } }
}
`,
  'apps/harmony-native/entry/src/main/ets/core/ApiClient.ets': `export function isSecureBaseURL(value: string): boolean {
  return value.startsWith('https://')
}
`,
}

export async function createNativeFixture(t) {
  const root = await mkdtemp(join(tmpdir(), 'bcgame-fullend-audit-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  for (const [relativePath, content] of Object.entries(NATIVE_FILES)) {
    const path = join(root, relativePath)
    await mkdir(dirname(path), { recursive: true })
    await writeFile(path, content)
  }
  return root
}

export async function readMatrix() {
  return JSON.parse(await readFile(join(REPO_ROOT, 'scripts/fullend/device-matrix.json'), 'utf8'))
}

export async function writeMatrix(root, matrix) {
  const path = join(root, 'scripts/fullend/device-matrix.json')
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, `${JSON.stringify(matrix, null, 2)}\n`)
}

export async function replaceFixtureFile(root, relativePath, before, after) {
  const path = join(root, relativePath)
  const content = await readFile(path, 'utf8')
  if (!content.includes(before)) throw new Error(`Fixture does not contain ${before}`)
  await writeFile(path, content.replace(before, after))
}
