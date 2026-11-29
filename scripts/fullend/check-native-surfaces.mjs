import { readdir, readFile } from 'node:fs/promises'
import { extname, join, relative, resolve, sep } from 'node:path'
import { fileURLToPath } from 'node:url'

const SCRIPT_PATH = fileURLToPath(import.meta.url)
export const DEFAULT_ROOT = resolve(fileURLToPath(new URL('../..', import.meta.url)))

const PLATFORMS = [
  {
    platform: 'android',
    root: 'apps/android-native',
    required: [
      'settings.gradle.kts',
      'build.gradle.kts',
      'gradle/libs.versions.toml',
      'gradle.properties',
      'app/build.gradle.kts',
      'app/src/main/AndroidManifest.xml',
      'app/src/main/res/xml/network_security_config.xml',
      'app/src/main/kotlin/dev/bcgame/MainActivity.kt',
      'app/src/main/kotlin/dev/bcgame/ui/AppRoot.kt',
      'app/src/main/kotlin/dev/bcgame/core/ApiClient.kt',
    ],
    safeArea: 'app/src/main/kotlin/dev/bcgame/ui/AppRoot.kt',
    client: 'app/src/main/kotlin/dev/bcgame/core/ApiClient.kt',
  },
  {
    platform: 'ios',
    root: 'apps/ios-native',
    required: [
      'Package.swift',
      'Sources/BcGame/App/BcGameApp.swift',
      'Sources/BcGame/UI/AppRoot.swift',
      'Sources/BcGame/Core/ApiClient.swift',
    ],
    safeArea: 'Sources/BcGame/UI/AppRoot.swift',
    client: 'Sources/BcGame/Core/ApiClient.swift',
  },
  {
    platform: 'harmonyos',
    root: 'apps/harmony-native',
    required: [
      'oh-package.json5',
      'build-profile.json5',
      'entry/oh-package.json5',
      'entry/src/main/module.json5',
      'entry/src/main/ets/entryability/EntryAbility.ets',
      'entry/src/main/ets/pages/Index.ets',
      'entry/src/main/ets/core/ApiClient.ets',
    ],
    safeArea: 'entry/src/main/ets/pages/Index.ets',
    client: 'entry/src/main/ets/core/ApiClient.ets',
  },
]

const RULES = ['project-file', 'webview', 'web-shell', 'cleartext-policy', 'cleartext-url', 'secret', 'safe-area', 'native-stack', 'https-only']
const SCANNABLE_EXTENSIONS = new Set(['.kt', '.kts', '.swift', '.ets', '.json', '.json5', '.xml', '.plist', '.properties', '.toml'])
const EXCLUDED_DIRECTORIES = new Set(['.git', '.gradle', '.hvigor', '.idea', '.build', 'build', 'node_modules', 'oh_modules', 'scripts'])

function stripComments(text) {
  let result = ''
  let index = 0
  let quote = null
  while (index < text.length) {
    const char = text[index]
    const next = text[index + 1]
    if (quote) {
      result += char
      if (char === '\\') {
        result += text[index + 1] ?? ''
        index += 2
        continue
      }
      if (char === quote) quote = null
      index += 1
      continue
    }
    if (char === '"' || char === "'" || char === '`') {
      quote = char
      result += char
      index += 1
      continue
    }
    if (char === '/' && next === '/') {
      while (index < text.length && text[index] !== '\n') index += 1
      continue
    }
    if (char === '/' && next === '*') {
      const end = text.indexOf('*/', index + 2)
      const commentEnd = end < 0 ? text.length : end + 2
      result += text.slice(index, commentEnd).replace(/[^\n]/g, ' ')
      index = commentEnd
      continue
    }
    if (text.startsWith('<!--', index)) {
      const end = text.indexOf('-->', index + 4)
      const commentEnd = end < 0 ? text.length : end + 3
      result += text.slice(index, commentEnd).replace(/[^\n]/g, ' ')
      index = commentEnd
      continue
    }
    result += char
    index += 1
  }
  return result
}

async function collectFiles(directory, scanRoot = directory) {
  const files = []
  let entries
  try {
    entries = await readdir(directory, { withFileTypes: true })
  } catch (error) {
    if (error.code === 'ENOENT') return files
    throw error
  }
  for (const entry of entries) {
    if (entry.isSymbolicLink()) continue
    const path = join(directory, entry.name)
    if (entry.isDirectory()) {
      if (!EXCLUDED_DIRECTORIES.has(entry.name)) files.push(...await collectFiles(path, scanRoot))
      continue
    }
    if (!entry.isFile() || !SCANNABLE_EXTENSIONS.has(extname(entry.name).toLowerCase())) continue
    const parts = relative(scanRoot, path).split(sep)
    if (parts.includes('test') || parts.includes('androidTest') || parts.includes('Tests')) continue
    if (parts[0] === 'app' && parts[1] === 'src' && parts[2] === 'main' && parts[3] === 'res' && parts[4] === 'values') continue
    if (parts[0] === 'entry' && parts[1] === 'src' && parts[2] === 'test') continue
    files.push(path)
  }
  return files.sort()
}

function violation(violations, platform, rule, path, message, line) {
  violations.push({ rule, platform, path, message, ...(line ? { line } : {}) })
}

function scanLineRules(files, texts, platform, resolvedRoot, violations) {
  const lineRules = [
    ['webview', /\bWKWebView\b|\bWebView\b|android\.webkit\.Web|@ohos\.web\.webview|<Web(?:\s|>|\{)|(?:^|\s)Web\s*\(/, 'WebView components are forbidden in native clients'],
    ['web-shell', /\bCapacitor\b|com\.getcapacitor|@capacitor\/|org\.apache\.cordova|<html(?:\s|>)|loadDataWithBaseURL|loadHTMLString/i, 'Capacitor, Cordova, and HTML shells are forbidden'],
    ['cleartext-url', /\bhttp:\/\/|\b(?:equals|startsWith)\s*\(\s*["']http["']/, 'Cleartext HTTP URLs and schemes are forbidden'],
    ['secret', /AKIA[0-9A-Z]{16}|ASIA[0-9A-Z]{16}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|xox[baprs]-[A-Za-z0-9-]+|sk_live_[A-Za-z0-9]+|AIza[0-9A-Za-z_-]{30,}|-----BEGIN (?:RSA |EC |OPENSSH )?PRIVATE KEY-----/, 'Possible embedded credential'],
    ['secret', /\b(?:api[_-]?key|client[_-]?secret|secret|password|passwd|access[_-]?token|refresh[_-]?token|private[_-]?key)\b["']?\s*[:=]\s*["'][^"'\r\n]{12,}["']/i, 'Possible assigned embedded secret'],
  ]
  for (const path of files) {
    const text = texts.get(path)
    const scannable = text.replace(/(?:https?:\/\/)?(?:schemas\.android\.com\/apk\/res\/android|www\.w3\.org\/[^\s"'<>]+)/g, '')
    const lines = scannable.split('\n')
    for (let index = 0; index < lines.length; index += 1) {
      for (const [rule, pattern, message] of lineRules) {
        if (pattern.test(lines[index])) {
          violation(violations, platform, rule, relative(resolvedRoot, path), message, index + 1)
          break
        }
      }
    }
  }
}

function checkCleartextPolicy(spec, texts, resolvedRoot, violations) {
  const read = (path) => texts.get(join(resolvedRoot, spec.root, path))
  if (spec.platform === 'android') {
    const manifest = read('app/src/main/AndroidManifest.xml')
    const network = read('app/src/main/res/xml/network_security_config.xml')
    if (manifest && (/\busesCleartextTraffic\s*=\s*["']true["']/.test(manifest) || !/\busesCleartextTraffic\s*=\s*["']false["']/.test(manifest))) {
      violation(violations, spec.platform, 'cleartext-policy', `${spec.root}/app/src/main/AndroidManifest.xml`, 'Android cleartext traffic must be explicitly disabled')
    }
    if (network && (/\bcleartextTrafficPermitted\s*=\s*["']true["']/.test(network) || !/\bcleartextTrafficPermitted\s*=\s*["']false["']/.test(network))) {
      violation(violations, spec.platform, 'cleartext-policy', `${spec.root}/app/src/main/res/xml/network_security_config.xml`, 'Android network security must explicitly forbid cleartext')
    }
    return
  }
  if (spec.platform === 'harmonyos') {
    const module = read('entry/src/main/module.json5')
    if (module && (/\busesCleartextTraffic["']?\s*:\s*true\b/.test(module) || !/\busesCleartextTraffic["']?\s*:\s*false\b/.test(module))) {
      violation(violations, spec.platform, 'cleartext-policy', `${spec.root}/entry/src/main/module.json5`, 'HarmonyOS cleartext traffic must be explicitly disabled')
    }
    return
  }
  for (const path of filesWithPlist(texts, join(resolvedRoot, spec.root))) {
    const plist = texts.get(path)
    if (/<key>\s*(?:NSAllowsArbitraryLoads|NSExceptionAllowsInsecureHTTPLoads)\s*<\/key>\s*<true\s*\/>/.test(plist)) {
      violation(violations, spec.platform, 'cleartext-policy', relative(resolvedRoot, path), 'iOS App Transport Security must not allow insecure HTTP loads')
    }
  }
}

function filesWithPlist(texts, root) {
  return [...texts.keys()].filter((path) => path.startsWith(`${root}${sep}`) && extname(path) === '.plist')
}

function checkSafeArea(spec, texts, resolvedRoot, violations) {
  const path = join(resolvedRoot, spec.root, spec.safeArea)
  const displayPath = `${spec.root}/${spec.safeArea}`
  const text = texts.get(path)
  if (!text) return
  let handled = false
  if (spec.platform === 'android') {
    handled = /\binnerPadding\b|\bWindowInsets\b|\bsafeDrawing\w*|\bsafeGestures\w*|\b(?:systemBars|statusBars|navigationBars|ime)Padding\b/.test(text)
  } else if (spec.platform === 'harmonyos') {
    handled = /\bSafeArea\s*\{|\bexpandSafeArea\s*\(/.test(text)
  } else {
    const unsafeIgnores = text.split('\n').some((line) => /\.ignoresSafeArea\s*\(/.test(line) && !/\bTheme\.background\b|\bColor\s*\(/.test(line))
    const automaticContainer = /\b(?:NavigationStack|TabView|ScrollView|List|Form)\b/.test(text)
    handled = !unsafeIgnores && (/\.safeAreaInset\s*\(/.test(text) || automaticContainer)
  }
  if (!handled) {
    violation(violations, spec.platform, 'safe-area', displayPath, 'Native root must handle safe-area insets')
  }
}

function checkNativeStack(spec, sourceText, violations) {
  let native = false
  if (spec.platform === 'android') {
    native = /\bandroidx\.compose\.(?:ui|material3|foundation)\b/.test(sourceText) && /\bComponentActivity\b/.test(sourceText)
  } else if (spec.platform === 'ios') {
    native = /\bimport\s+SwiftUI\b/.test(sourceText) && /:\s*(?:View|App)\b/.test(sourceText)
  } else {
    native = /@(?:Entry|Component)\b/.test(sourceText) && /\b(?:Column|Row|Text|Navigation)\s*[({]/.test(sourceText)
  }
  if (!native) {
    violation(violations, spec.platform, 'native-stack', spec.root, 'Expected Kotlin/Compose, SwiftUI, or ArkTS/ArkUI native UI')
  }
}

function checkHttpsClient(spec, texts, resolvedRoot, violations) {
  const path = join(resolvedRoot, spec.root, spec.client)
  const displayPath = `${spec.root}/${spec.client}`
  const text = texts.get(path)
  const permitsHttp = /\bhttp:\/\/|\b(?:equals|startsWith)\s*\(\s*["']http["']/i.test(text ?? '')
  if (text && (!/https/i.test(text) || permitsHttp)) {
    violation(violations, spec.platform, 'https-only', displayPath, 'Native API client must enforce HTTPS')
  }
}

export async function checkNativeSurfaces({ root = DEFAULT_ROOT } = {}) {
  const resolvedRoot = resolve(root)
  const violations = []
  const platforms = []
  for (const spec of PLATFORMS) {
    const platformViolationStart = violations.length
    const platformRoot = join(resolvedRoot, spec.root)
    const files = await collectFiles(platformRoot)
    const texts = new Map()
    for (const path of files) {
      try {
        texts.set(path, stripComments(await readFile(path, 'utf8')))
      } catch (error) {
        violation(violations, spec.platform, 'project-file', relative(resolvedRoot, path), `Unable to read source: ${error.code}`)
      }
    }
    for (const required of spec.required) {
      const path = join(platformRoot, required)
      if (!texts.has(path)) {
        violation(violations, spec.platform, 'project-file', `${spec.root}/${required}`, 'Required platform project file is missing or unreadable')
      }
    }
    scanLineRules(files, texts, spec.platform, resolvedRoot, violations)
    checkCleartextPolicy(spec, texts, resolvedRoot, violations)
    checkSafeArea(spec, texts, resolvedRoot, violations)
    checkNativeStack(spec, [...texts.entries()].filter(([path]) => /\.(?:kt|swift|ets)$/.test(path)).map(([, text]) => text).join('\n'), violations)
    checkHttpsClient(spec, texts, resolvedRoot, violations)
    const platformOk = !violations.slice(platformViolationStart).some((item) => item.platform === spec.platform)
    platforms.push({ platform: spec.platform, ok: platformOk, filesChecked: files.length, requiredFiles: spec.required.length })
  }
  const checks = PLATFORMS.flatMap(({ platform }) => RULES.map((rule) => ({
    id: `${platform}.${rule}`,
    ok: !violations.some((item) => item.platform === platform && item.rule === rule),
  })))
  return {
    ok: violations.length === 0,
    filesChecked: platforms.reduce((total, item) => total + item.filesChecked, 0),
    platforms,
    checks,
    violations,
  }
}

function rootFromArguments(argv) {
  const index = argv.indexOf('--root')
  if (index < 0) return DEFAULT_ROOT
  const value = argv[index + 1]
  if (!value || value.startsWith('--')) throw new Error('--root requires a repository path')
  return resolve(value)
}

if (process.argv[1] && resolve(process.argv[1]) === SCRIPT_PATH) {
  try {
    const result = await checkNativeSurfaces({ root: rootFromArguments(process.argv.slice(2)) })
    process.stdout.write(`${JSON.stringify(result, null, 2)}\n`)
    process.exitCode = result.ok ? 0 : 1
  } catch (error) {
    process.stderr.write(`${error.message}\n`)
    process.exitCode = 2
  }
}
