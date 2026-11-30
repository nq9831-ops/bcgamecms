import { readFile } from 'node:fs/promises'
import { join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'
import { checkNativeSurfaces, DEFAULT_ROOT } from './check-native-surfaces.mjs'

const SCRIPT_PATH = fileURLToPath(import.meta.url)
export const MATRIX_PATH = 'scripts/fullend/device-matrix.json'
const PLATFORMS = new Set(['android', 'ios', 'harmonyos', 'web', 'h5'])
const ORIENTATIONS = new Set(['portrait', 'landscape'])
const REQUIRED_COVERAGE = [
  'android',
  'domestic-flagship',
  'domestic-midrange',
  'domestic-entry-level',
  'domestic-foldable',
  'foldable-folded',
  'foldable-unfolded',
  'iphone-small-screen',
  'iphone-pro-max',
  'harmonyos-phone',
  'harmonyos-tablet',
  'desktop-web',
  'desktop-h5',
]
const ALLOWED_COVERAGE = new Set(REQUIRED_COVERAGE)
const COVERAGE_PLATFORMS = new Map([
  ['android', 'android'],
  ['domestic-flagship', 'android'],
  ['domestic-midrange', 'android'],
  ['domestic-entry-level', 'android'],
  ['domestic-foldable', 'android'],
  ['foldable-folded', 'android'],
  ['foldable-unfolded', 'android'],
  ['iphone-small-screen', 'ios'],
  ['iphone-pro-max', 'ios'],
  ['harmonyos-phone', 'harmonyos'],
  ['harmonyos-tablet', 'harmonyos'],
  ['desktop-web', 'web'],
  ['desktop-h5', 'h5'],
])

function isRecord(value) {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
}

export function validateDeviceMatrix(matrix) {
  const errors = []
  const add = (code, message, path) => errors.push({ code, message, ...(path ? { path } : {}) })
  if (!isRecord(matrix) || matrix.schemaVersion !== 1) {
    add('device-matrix.schema', 'Device matrix must use schemaVersion 1')
    return errors
  }
  const policy = matrix.policy
  if (!isRecord(policy) || policy.market !== 'domestic-first' || policy.nativeOnly !== true || policy.desktopWeb !== true || policy.h5 !== true) {
    add('device-matrix.policy', 'Device matrix must be domestic-first, native-only, and include desktop Web plus H5', 'policy')
  }
  if (!Array.isArray(matrix.profiles) || matrix.profiles.length === 0) {
    add('device-matrix.profiles', 'Device matrix must contain viewport profiles', 'profiles')
    return errors
  }

  const identifiers = new Set()
  const coverage = new Set()
  for (const [index, profile] of matrix.profiles.entries()) {
    const path = `profiles.${index}`
    if (!isRecord(profile)) {
      add('device-matrix.profile', 'Each profile must be an object', path)
      continue
    }
    if (typeof profile.id !== 'string' || !/^[a-z0-9]+(?:-[a-z0-9]+)*$/.test(profile.id)) {
      add('device-matrix.identifier', 'Profile id must be a lowercase kebab-case identifier', `${path}.id`)
    } else if (identifiers.has(profile.id)) {
      add('device-matrix.duplicate-id', `Duplicate profile id: ${profile.id}`, `${path}.id`)
    } else {
      identifiers.add(profile.id)
    }
    if (!PLATFORMS.has(profile.platform)) {
      add('device-matrix.platform', 'Unsupported profile platform', `${path}.platform`)
    }
    if (typeof profile.class !== 'string' || profile.class.trim() === '') {
      add('device-matrix.class', 'Profile class is required', `${path}.class`)
    }
    if (!Array.isArray(profile.coverage) || profile.coverage.length === 0 || profile.coverage.some((item) => typeof item !== 'string' || !ALLOWED_COVERAGE.has(item))) {
      add('device-matrix.coverage', 'Profile coverage must use known coverage classes', `${path}.coverage`)
    } else {
      if (new Set(profile.coverage).size !== profile.coverage.length) add('device-matrix.coverage', 'Profile coverage must not contain duplicates', `${path}.coverage`)
      if (profile.coverage.includes('foldable-folded') && profile.coverage.includes('foldable-unfolded')) {
        add('device-matrix.foldable-state', 'Folded and unfolded foldable states require separate profiles', `${path}.coverage`)
      }
      for (const item of profile.coverage) {
        const expectedPlatform = COVERAGE_PLATFORMS.get(item)
        if (expectedPlatform && profile.platform !== expectedPlatform) {
          add('device-matrix.coverage-platform', `Coverage ${item} is only valid on ${expectedPlatform}`, `${path}.coverage`)
        } else {
          coverage.add(item)
        }
      }
    }
    const viewport = profile.viewport
    const expectedUnit = profile.platform === 'web' || profile.platform === 'h5' ? 'css-px' : 'logical-px'
    if (!isRecord(viewport) || !Number.isInteger(viewport.width) || viewport.width <= 0 || !Number.isInteger(viewport.height) || viewport.height <= 0 || viewport.unit !== expectedUnit) {
      add('device-matrix.invalid-viewport', `Viewport must have positive integer dimensions in ${expectedUnit}`, `${path}.viewport`)
    }
    if (typeof profile.deviceScaleFactor !== 'number' || !Number.isFinite(profile.deviceScaleFactor) || profile.deviceScaleFactor <= 0) {
      add('device-matrix.invalid-scale', 'Device scale factor must be a positive finite number', `${path}.deviceScaleFactor`)
    }
    const expectedOrientation = isRecord(viewport) && viewport.width > viewport.height ? 'landscape' : 'portrait'
    if (!ORIENTATIONS.has(profile.orientation) || profile.orientation !== expectedOrientation) {
      add('device-matrix.orientation', 'Profile orientation must match its viewport dimensions', `${path}.orientation`)
    }
    if ((profile.platform === 'web' || profile.platform === 'h5') && (typeof profile.browser !== 'string' || profile.browser.trim() === '')) {
      add('device-matrix.browser', 'Web and H5 profiles must declare a browser engine', `${path}.browser`)
    }
    if (!Array.isArray(profile.representativeDevices) || profile.representativeDevices.length === 0 || profile.representativeDevices.some((item) => typeof item !== 'string' || item.trim() === '')) {
      add('device-matrix.devices', 'Profile must identify representative devices or browsers', `${path}.representativeDevices`)
    }
    if (typeof profile.realDeviceRequired !== 'boolean') {
      add('device-matrix.device-requirement', 'Profile must declare whether real-device validation is required', `${path}.realDeviceRequired`)
    }
  }
  for (const item of REQUIRED_COVERAGE) {
    if (!coverage.has(item)) errors.push(errorWithCoverage('device-matrix.missing-coverage', `Required coverage is missing: ${item}`, item))
  }
  return errors
}

function errorWithCoverage(code, message, coverage) {
  return { code, message, ...(coverage ? { coverage } : {}) }
}

export async function loadDeviceMatrix(root = DEFAULT_ROOT) {
  const path = join(root, MATRIX_PATH)
  let text
  try {
    text = await readFile(path, 'utf8')
  } catch (error) {
    if (error.code === 'ENOENT') return { matrix: null, errors: [errorWithCoverage('device-matrix.missing', `Missing ${MATRIX_PATH}`)] }
    return { matrix: null, errors: [errorWithCoverage('device-matrix.read', `Unable to read ${MATRIX_PATH}: ${error.code}`)] }
  }
  try {
    const matrix = JSON.parse(text)
    return { matrix, errors: validateDeviceMatrix(matrix) }
  } catch (error) {
    return { matrix: null, errors: [errorWithCoverage('device-matrix.parse', `${MATRIX_PATH} is not valid JSON: ${error.message}`)] }
  }
}

export async function auditFullend({ root = DEFAULT_ROOT } = {}) {
  const resolvedRoot = resolve(root)
  const loaded = await loadDeviceMatrix(resolvedRoot)
  const errors = [...loaded.errors]
  const nativeSurfaces = await checkNativeSurfaces({ root: resolvedRoot })
  const coverage = loaded.matrix && Array.isArray(loaded.matrix.profiles)
    ? [...new Set(loaded.matrix.profiles.flatMap((profile) => Array.isArray(profile?.coverage) ? profile.coverage : []))].sort()
    : []
  return {
    schemaVersion: 1,
    ok: errors.length === 0 && nativeSurfaces.ok,
    errors,
    deviceMatrix: {
      path: MATRIX_PATH,
      ok: errors.length === 0,
      profileCount: Array.isArray(loaded.matrix?.profiles) ? loaded.matrix.profiles.length : 0,
      coverage,
    },
    nativeSurfaces,
  }
}

function rootFromArguments(argv) {
  const inline = argv.find((argument) => argument.startsWith('--root='))
  if (inline) return resolve(inline.slice('--root='.length))
  const index = argv.indexOf('--root')
  if (index < 0) return DEFAULT_ROOT
  const value = argv[index + 1]
  if (!value || value.startsWith('--')) throw new Error('--root requires a repository path')
  return resolve(value)
}

if (process.argv[1] && resolve(process.argv[1]) === SCRIPT_PATH) {
  try {
    const result = await auditFullend({ root: rootFromArguments(process.argv.slice(2)) })
    process.stdout.write(`${JSON.stringify(result, null, 2)}\n`)
    process.exitCode = result.ok ? 0 : 1
  } catch (error) {
    process.stderr.write(`${error.message}\n`)
    process.exitCode = 2
  }
}
