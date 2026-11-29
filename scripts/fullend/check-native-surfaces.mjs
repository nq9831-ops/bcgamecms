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

function languageForPath(path) {
  const extension = extname(path).toLowerCase()
  if (extension === '.kt' || extension === '.kts') return 'kotlin'
  if (extension === '.swift') return 'swift'
  if (extension === '.ets') return 'arkts'
  return 'generic'
}

function skipQuotedLiteral(text, start) {
  const quote = text[start]
  const delimiter = text.startsWith(quote.repeat(3), start) ? quote.repeat(3) : quote
  let index = start + delimiter.length
  while (index < text.length) {
    if (text.startsWith(delimiter, index)) return index + delimiter.length
    if (delimiter.length === 1 && text[index] === '\\') {
      index += 2
      continue
    }
    index += 1
  }
  return text.length
}

function findInterpolationClose(text, start, open, close) {
  let depth = 0
  let index = start
  while (index < text.length) {
    const char = text[index]
    if (char === '"' || char === "'" || char === '`') {
      index = skipQuotedLiteral(text, index)
      continue
    }
    if (char === '/' && text[index + 1] === '/') {
      const end = text.indexOf('\n', index + 2)
      index = end < 0 ? text.length : end + 1
      continue
    }
    if (char === '/' && text[index + 1] === '*') {
      const end = text.indexOf('*/', index + 2)
      index = end < 0 ? text.length : end + 2
      continue
    }
    if (char === open) depth += 1
    if (char === close) {
      depth -= 1
      if (depth === 0) return index
    }
    index += 1
  }
  return -1
}

function maskStringLiterals(text, language = 'generic') {
  let result = ''
  let index = 0
  const blank = (value) => value.replace(/[^\r\n]/g, ' ')
  const supportsDollarInterpolation = language === 'kotlin' || language === 'arkts'
  while (index < text.length) {
    const char = text[index]
    if (char !== '"' && char !== "'" && char !== '`') {
      result += char
      index += 1
      continue
    }
    const delimiter = text.startsWith(char.repeat(3), index) ? char.repeat(3) : char
    result += blank(delimiter)
    index += delimiter.length
    while (index < text.length) {
      if (text.startsWith(delimiter, index)) {
        result += blank(delimiter)
        index += delimiter.length
        break
      }
      if (language === 'swift' && text[index] === '\\' && text[index + 1] === '(') {
        const close = findInterpolationClose(text, index + 1, '(', ')')
        if (close < 0) {
          result += blank(text.slice(index))
          break
        }
        const expression = maskStringLiterals(stripComments(text.slice(index + 2, close)), language)
        result += `\\(${expression})`
        index = close + 1
        continue
      }
      if (text[index] === '\\' && delimiter.length === 1) {
        const escaped = text.slice(index, index + 2)
        result += blank(escaped)
        index += escaped.length
        continue
      }
      if (supportsDollarInterpolation && text[index] === '$' && text[index + 1] === '{') {
        const close = findInterpolationClose(text, index + 1, '{', '}')
        if (close < 0) {
          result += blank(text.slice(index))
          break
        }
        const expression = maskStringLiterals(stripComments(text.slice(index + 2, close)), language)
        result += `\${${expression}}`
        index = close + 1
        continue
      }
      if (supportsDollarInterpolation && text[index] === '$') {
        const identifier = text.slice(index + 1).match(/^[A-Za-z_]\w*/)
        if (identifier) {
          result += `$${identifier[0]}`
          index += identifier[0].length + 1
          continue
        }
      }
      result += blank(text[index])
      index += 1
    }
  }
  return result
}

function findMatchingDelimiter(text, start) {
  const pairs = { '(': ')', '{': '}', '[': ']' }
  const open = text[start]
  const close = pairs[open]
  if (!close) return -1
  let depth = 0
  for (let index = start; index < text.length; index += 1) {
    if (text[index] === open) depth += 1
    if (text[index] === close) {
      depth -= 1
      if (depth === 0) return index
    }
  }
  return -1
}

const COMPOSE_INSET_MODIFIER = /\bModifier\s*\.\s*(?:windowInsetsPadding|safeDrawing|safeGestures|systemBarsPadding|statusBarsPadding|navigationBarsPadding|imePadding)\b/
const COMPOSE_ROOT_WRAPPERS = new Set(['BcgameTheme'])
const COMPOSE_FIRST_MODIFIER_ROOTS = new Set(['Column', 'Row', 'Box', 'LazyColumn', 'LazyRow', 'Scaffold', 'Surface', 'Card'])

function skipSpace(code, index) {
  while (index < code.length && /\s/.test(code[index])) index += 1
  return index
}

function skipTypeArguments(code, index) {
  if (code[index] !== '<') return index
  let depth = 0
  for (; index < code.length; index += 1) {
    if (code[index] === '<') depth += 1
    if (code[index] === '>') {
      depth -= 1
      if (depth === 0) return index + 1
    }
  }
  return index
}

function readCall(code, index) {
  const nameMatch = code.slice(index).match(/^[A-Za-z_]\w*(?:\s*\.\s*[A-Za-z_]\w*)*/)
  if (!nameMatch) return null
  const name = nameMatch[0].replace(/\s/g, '').split('.').at(-1)
  let cursor = skipTypeArguments(code, skipSpace(code, index + nameMatch[0].length))
  let args = ''
  let lambda = null
  let end = cursor
  if (code[cursor] === '(') {
    const close = findMatchingDelimiter(code, cursor)
    if (close < 0) return null
    args = code.slice(cursor + 1, close)
    end = close + 1
    cursor = skipSpace(code, end)
  }
  if (code[cursor] === '{') {
    const close = findMatchingDelimiter(code, cursor)
    if (close < 0) return null
    lambda = { open: cursor, close, bodyStart: cursor + 1 }
    end = close + 1
  }
  while (true) {
    cursor = skipSpace(code, end)
    if (code[cursor] !== '.') break
    const member = code.slice(cursor + 1).match(/^[A-Za-z_]\w*/)
    if (!member) break
    cursor = skipTypeArguments(code, skipSpace(code, cursor + 1 + member[0].length))
    if (code[cursor] === '(') {
      const close = findMatchingDelimiter(code, cursor)
      if (close < 0) break
      end = close + 1
    } else if (code[cursor] === '{') {
      const close = findMatchingDelimiter(code, cursor)
      if (close < 0) break
      end = close + 1
    } else {
      end = cursor
    }
  }
  return { name, args, lambda, end }
}

function splitTopLevelArguments(args) {
  const values = []
  let start = 0
  let round = 0
  let curly = 0
  let square = 0
  for (let index = 0; index < args.length; index += 1) {
    const char = args[index]
    if (char === '(') round += 1
    if (char === ')') round -= 1
    if (char === '{') curly += 1
    if (char === '}') curly -= 1
    if (char === '[') square += 1
    if (char === ']') square -= 1
    if (char === ',' && round === 0 && curly === 0 && square === 0) {
      values.push(args.slice(start, index))
      start = index + 1
    }
  }
  values.push(args.slice(start))
  return values
}

function namedArgument(call, name) {
  for (const argument of splitTopLevelArguments(call.args)) {
    const match = argument.match(/^\s*([A-Za-z_]\w*)\s*=(?!=)/)
    if (match?.[1] === name) return argument.slice(match.index + match[0].length).trim()
  }
  return null
}

function modifierArgument(call) {
  const named = namedArgument(call, 'modifier')
  if (named) return named
  if (!COMPOSE_FIRST_MODIFIER_ROOTS.has(call.name)) return null
  return splitTopLevelArguments(call.args)[0]?.trim() || null
}

function statementEnd(code, start, limit = code.length) {
  let round = 0
  let curly = 0
  let square = 0
  for (let index = start; index < limit; index += 1) {
    const char = code[index]
    if (char === '(') round += 1
    if (char === ')') round -= 1
    if (char === '{') curly += 1
    if (char === '}') curly -= 1
    if (char === '[') square += 1
    if (char === ']') square -= 1
    if ((char === '\n' || char === ';') && round === 0 && curly === 0 && square === 0) {
      if (char === ';') return index + 1
      const previous = code.slice(start, index).trimEnd().at(-1)
      const next = code.slice(index + 1, limit).trimStart()[0]
      if (!/[.=+\-*/&|?:>,\\]/.test(previous ?? '') && next !== '.') return index + 1
    }
  }
  return limit
}

function collectLocalVariables(code) {
  const variables = new Map()
  for (const match of code.matchAll(/\b(?:val|var)\s+([A-Za-z_]\w*)\s*=\s*/g)) {
    const start = match.index + match[0].length
    variables.set(match[1], code.slice(start, statementEnd(code, start)).trim())
  }
  return variables
}

function collectRootCalls(code, start, end) {
  const calls = []
  let index = start
  while (index < end) {
    if (/\s/.test(code[index]) || code[index] === ',' || code[index] === ';') {
      index += 1
      continue
    }
    if ('({['.includes(code[index])) {
      const close = findMatchingDelimiter(code, index)
      index = close < 0 ? index + 1 : close + 1
      continue
    }
    const word = code.slice(index).match(/^[A-Za-z_]\w*/)?.[0]
    if (!word) {
      index += 1
      continue
    }
    if (word === 'val' || word === 'var' || word === 'const') {
      index = statementEnd(code, index, end)
      continue
    }
    if (word === 'if' || word === 'when' || word === 'for' || word === 'while') {
      let cursor = skipSpace(code, index + word.length)
      if (code[cursor] === '(') {
        const close = findMatchingDelimiter(code, cursor)
        cursor = skipSpace(code, close + 1)
      }
      if (code[cursor] === '{') {
        const close = findMatchingDelimiter(code, cursor)
        calls.push(...collectRootCalls(code, cursor + 1, close))
        index = close + 1
        continue
      }
    }
    const call = readCall(code, index)
    if (call) {
      if (/^[A-Z]/.test(call.name)) calls.push(call)
      index = call.end
      continue
    }
    index += word.length
  }
  return calls
}

function collectFunctionBodies(code) {
  const bodies = []
  for (const match of code.matchAll(/\bfun\s+(?:<[^>]+>\s+)?[A-Za-z_]\w*\s*\(/g)) {
    const open = match.index + match[0].lastIndexOf('(')
    const close = findMatchingDelimiter(code, open)
    if (close < 0) continue
    let cursor = close + 1
    while (cursor < code.length && code[cursor] !== '{' && code[cursor] !== '=' && code[cursor] !== ';') cursor += 1
    if (code[cursor] === '=') {
      const start = cursor + 1
      bodies.push({ start, end: statementEnd(code, start) })
      continue
    }
    if (code[cursor] !== '{') continue
    const bodyClose = findMatchingDelimiter(code, cursor)
    if (bodyClose >= 0) bodies.push({ start: cursor + 1, end: bodyClose })
  }
  return bodies
}

function lambdaParameter(code, lambda) {
  const match = code.slice(lambda.bodyStart, lambda.close).match(/^\s*(?:\(\s*)?([A-Za-z_]\w*)(?:\s*:\s*PaddingValues)?\s*(?:\))?\s*->/)
  return match?.[1] ?? null
}

function resolveModifier(expression, variables, seen = new Set()) {
  const value = expression.trim()
  if (variables.has(value) && !seen.has(value)) {
    seen.add(value)
    return resolveModifier(variables.get(value), variables, seen)
  }
  return value
}

function hasComposeInset(expression, variables) {
  return COMPOSE_INSET_MODIFIER.test(resolveModifier(expression, variables))
}

function hasScaffoldPadding(expression, parameter, variables) {
  const escaped = parameter.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
  return new RegExp(`\\bModifier\\s*\\.\\s*padding\\s*\\(\\s*(?:paddingValues\\s*=\\s*)?${escaped}\\s*\\)`).test(resolveModifier(expression, variables))
}

function composeRootHandled(code, calls, variables, depth = 0) {
  for (const call of calls) {
    const modifier = modifierArgument(call)
    if (modifier && hasComposeInset(modifier, variables)) return true
  }
  if (depth > 4) return false
  for (const call of calls) {
    if (!call.lambda) continue
    const contentVariables = new Map([...variables, ...collectLocalVariables(code.slice(call.lambda.bodyStart, call.lambda.close))])
    if (call.name === 'Scaffold') {
      const parameter = lambdaParameter(code, call.lambda)
      if (!parameter) continue
      const contentCalls = collectRootCalls(code, call.lambda.bodyStart, call.lambda.close)
      if (contentCalls.some((content) => {
        const modifier = modifierArgument(content)
        return modifier && hasScaffoldPadding(modifier, parameter, contentVariables)
      })) return true
      if (composeRootHandled(code, contentCalls, contentVariables, depth + 1)) return true
    } else if (COMPOSE_ROOT_WRAPPERS.has(call.name)) {
      if (composeRootHandled(code, collectRootCalls(code, call.lambda.bodyStart, call.lambda.close), contentVariables, depth + 1)) return true
    }
  }
  return false
}

function hasComposeInsetHandling(code) {
  return collectFunctionBodies(code).some(({ start, end }) => composeRootHandled(
    code,
    collectRootCalls(code, start, end),
    collectLocalVariables(code.slice(start, end)),
  ))
}

function hasArkUiSafeArea(code) {
  for (const match of code.matchAll(/\bbuild\s*\(\s*\)\s*(?::\s*[A-Za-z_][\w<>., ]*)?\s*\{/g)) {
    const open = match.index + match[0].lastIndexOf('{')
    const close = findMatchingDelimiter(code, open)
    if (close < 0) continue
    const calls = collectRootCalls(code, open + 1, close)
    if (calls.length === 1 && calls[0].name === 'SafeArea' && calls[0].lambda) {
      const content = code.slice(calls[0].lambda.bodyStart, calls[0].lambda.close)
      if (content.replace(/[\s;]/g, '').length > 0) return true
    }
  }
  return false
}

function isModifierChainSuffix(code) {
  let index = skipSpace(code, 0)
  while (index < code.length) {
    if (code[index] !== '.') return false
    const member = code.slice(index + 1).match(/^[A-Za-z_]\w*/)
    if (!member) return false
    index = skipSpace(code, index + 1 + member[0].length)
    if (code[index] === '(' || code[index] === '{') {
      const close = findMatchingDelimiter(code, index)
      if (close < 0) return false
      index = skipSpace(code, close + 1)
    }
  }
  return true
}

function isDecorativeBackgroundReceiver(receiver) {
  const value = receiver.trim()
  const background = value.match(/^\s*(?:[A-Za-z_]\w*\s*\.\s*)*background\b/)
  if (background && isModifierChainSuffix(value.slice(background[0].length))) return true
  const colorProperty = value.match(/^\s*Color\s*\.\s*[A-Za-z_]\w*\b/)
  if (colorProperty && isModifierChainSuffix(value.slice(colorProperty[0].length))) return true
  const color = value.match(/^\s*Color\s*\(/)
  if (color) {
    const open = color[0].lastIndexOf('(')
    const close = findMatchingDelimiter(value, open)
    if (close >= 0 && isModifierChainSuffix(value.slice(close + 1))) return true
  }
  return false
}

function hasUnsafeSafeAreaIgnore(code) {
  for (const match of code.matchAll(/\.ignoresSafeArea\s*\(/g)) {
    const prefix = code.slice(0, match.index)
    const statementStart = Math.max(prefix.lastIndexOf(';'), prefix.lastIndexOf('{'), prefix.lastIndexOf('}')) + 1
    const receiver = prefix.slice(statementStart).trim()
    if (!isDecorativeBackgroundReceiver(receiver)) return true
  }
  return false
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
    const isAndroidManifest = entry.name === 'AndroidManifest.xml' && parts[0] === 'app' && parts[1] === 'src'
    if (!isAndroidManifest && (parts.includes('test') || parts.includes('androidTest') || parts.includes('Tests'))) continue
    if (parts[0] === 'app' && parts[1] === 'src' && parts[2] === 'main' && parts[3] === 'res' && parts[4] === 'values') continue
    if (parts[0] === 'entry' && parts[1] === 'src' && parts[2] === 'test') continue
    files.push(path)
  }
  return files.sort()
}

async function collectAndroidManifests(directory, scanRoot = directory) {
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
      files.push(...await collectAndroidManifests(path, scanRoot))
      continue
    }
    if (!entry.isFile() || entry.name !== 'AndroidManifest.xml') continue
    const parts = relative(scanRoot, path).split(sep)
    if (parts[0] === 'app' && parts[1] === 'src') files.push(path)
  }
  return files.sort()
}

function violation(violations, platform, rule, path, message, line) {
  violations.push({ rule, platform, path, message, ...(line ? { line } : {}) })
}

function scanLineRules(files, texts, platform, resolvedRoot, violations) {
  const lineRules = [
    ['webview', /\bWKWebView\b|\bWebView\b|android\.webkit\.Web|@ohos\.web\.webview|<Web(?:\s|>|\{)|(?:^|[\s({])Web\s*\(/, 'WebView components are forbidden in native clients', true],
    ['webview', /\b(?:import|from)\b[^\r\n]*["']@ohos\.web\.webview["']/, 'WebView components are forbidden in native clients', false],
    ['web-shell', /\bCapacitor\b|com\.getcapacitor|@capacitor\/|org\.apache\.cordova|loadDataWithBaseURL|loadHTMLString/i, 'Capacitor, Cordova, and HTML shells are forbidden', true],
    ['web-shell', /\b(?:implementation|api|compileOnly|runtimeOnly|classpath|testImplementation|androidTestImplementation)\s*\(\s*["'][^"']*(?:com\.getcapacitor|org\.apache\.cordova)[^"']*["']/i, 'Capacitor, Cordova, and HTML shells are forbidden', false],
    ['web-shell', /["']@capacitor\/[^"']+["']\s*:/, 'Capacitor, Cordova, and HTML shells are forbidden', false],
    ['web-shell', /<html(?:\s|>)/i, 'Capacitor, Cordova, and HTML shells are forbidden', false],
    ['cleartext-url', /\bhttp:\/\/|\b(?:equals|startsWith)\s*\(\s*["']http["']/, 'Cleartext HTTP URLs and schemes are forbidden', false],
    ['secret', /AKIA[0-9A-Z]{16}|ASIA[0-9A-Z]{16}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|xox[baprs]-[A-Za-z0-9-]+|sk_live_[A-Za-z0-9]+|AIza[0-9A-Za-z_-]{30,}|-----BEGIN (?:RSA |EC |OPENSSH )?PRIVATE KEY-----/, 'Possible embedded credential', false],
    ['secret', /\b(?:api[_-]?key|client[_-]?secret|secret|password|passwd|access[_-]?token|refresh[_-]?token|private[_-]?key)\b["']?\s*[:=]\s*["'][^"'\r\n]{12,}["']/i, 'Possible assigned embedded secret', false],
  ]
  for (const path of files) {
    const text = texts.get(path)
    if (!text) continue
    const scannable = text.replace(/(?:https?:\/\/)?(?:schemas\.android\.com\/apk\/res\/android|www\.w3\.org\/[^\s"'<>]+)/g, '')
    const lines = scannable.split('\n')
    const structuralLines = maskStringLiterals(scannable, languageForPath(path)).split('\n')
    for (let index = 0; index < lines.length; index += 1) {
      for (const [rule, pattern, message, structural] of lineRules) {
        if (pattern.test(structural ? structuralLines[index] : lines[index])) {
          violation(violations, platform, rule, relative(resolvedRoot, path), message, index + 1)
          break
        }
      }
    }
  }
}

function checkCleartextPolicy(spec, manifests, texts, resolvedRoot, violations) {
  const read = (path) => texts.get(join(resolvedRoot, spec.root, path))
  if (spec.platform === 'android') {
    for (const path of manifests) {
      const manifest = texts.get(path)
      if (!manifest) continue
      const displayPath = relative(resolvedRoot, path)
      const values = [...manifest.matchAll(/\busesCleartextTraffic\s*=\s*(["'])(.*?)\1/g)].map((match) => match[2])
      const isMain = displayPath === `${spec.root}/app/src/main/AndroidManifest.xml`
      if ((isMain && values.length === 0) || values.some((value) => value !== 'false')) {
        violation(violations, spec.platform, 'cleartext-policy', displayPath, 'Android cleartext traffic must be explicitly disabled in every manifest')
      }
    }
    const network = read('app/src/main/res/xml/network_security_config.xml')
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
  const language = spec.platform === 'android' ? 'kotlin' : spec.platform === 'ios' ? 'swift' : 'arkts'
  const code = maskStringLiterals(text, language)
  let handled = false
  if (spec.platform === 'android') {
    handled = hasComposeInsetHandling(code)
  } else if (spec.platform === 'harmonyos') {
    handled = hasArkUiSafeArea(code)
  } else {
    const automaticContainer = /\b(?:NavigationStack|NavigationSplitView|TabView|ScrollView|List|Form)\s*(?:\{|\()/.test(code)
    handled = !hasUnsafeSafeAreaIgnore(code) && (/\.safeAreaInset\s*\(/.test(code) || automaticContainer)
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
    const manifests = spec.platform === 'android' ? await collectAndroidManifests(platformRoot) : []
    const auditFiles = [...new Set([...files, ...manifests])].sort()
    const texts = new Map()
    for (const path of auditFiles) {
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
    scanLineRules(auditFiles, texts, spec.platform, resolvedRoot, violations)
    checkCleartextPolicy(spec, manifests, texts, resolvedRoot, violations)
    checkSafeArea(spec, texts, resolvedRoot, violations)
    checkNativeStack(spec, [...texts.entries()].filter(([path]) => /\.(?:kt|swift|ets)$/.test(path)).map(([path, text]) => maskStringLiterals(text, languageForPath(path))).join('\n'), violations)
    checkHttpsClient(spec, texts, resolvedRoot, violations)
    const platformOk = !violations.slice(platformViolationStart).some((item) => item.platform === spec.platform)
    platforms.push({ platform: spec.platform, ok: platformOk, filesChecked: auditFiles.length, requiredFiles: spec.required.length })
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
