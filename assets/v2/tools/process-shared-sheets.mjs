import { createHash } from 'node:crypto'
import { mkdir, readFile, readdir, rm, stat, writeFile } from 'node:fs/promises'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import sharp from 'sharp'

const TOOLS_DIR = path.dirname(fileURLToPath(import.meta.url))
const ROOT = path.resolve(TOOLS_DIR, '../../..')
const INPUT_ROOT = path.join(ROOT, 'outputs/batch0-style/shared')
const OUTPUT_ROOT = path.join(ROOT, 'assets/v2/shared')
const REPORT_PATH = path.join(OUTPUT_ROOT, 'processing-report.json')
const SIZE = 512
const ALPHA_NOISE_FLOOR = 8
const CELL_INSET_RATIO = 0.06
const TRAILING_INSET_RATIO = 0.18
const SUBJECT_COMPONENT_THRESHOLD = 32
const WATERMARK_BAND_FEATHER_PIXELS = 8

const GROUPS = [
  {
    id: 'chips',
    outputDir: 'assets/v2/shared/chips',
    contactColumns: 3,
    sheets: [
      {
        input: 'chips.png',
        rows: 2,
        columns: 3,
        alphaMode: 'white',
        isolateSubject: true,
        names: ['ivory', 'red', 'blue', 'black', 'green', 'gold'],
        watermarkBand: { left: 1780, top: 1060, width: 268, height: 92 },
      },
    ],
  },
  {
    id: 'dice',
    outputDir: 'assets/v2/shared/dice',
    contactColumns: 2,
    sheets: [
      {
        input: 'dice-cup.png',
        rows: 2,
        columns: 2,
        alphaMode: 'white',
        isolateSubject: true,
        names: ['ivory-die', 'obsidian-die', 'jade-die', 'glass-cup'],
        watermarkBand: { left: 760, top: 960, width: 264, height: 64 },
      },
    ],
  },
  {
    id: 'results',
    outputDir: 'assets/v2/shared/results',
    contactColumns: 8,
    sheets: [
      {
        input: 'number-balls.png',
        rows: 4,
        columns: 7,
        alphaMode: 'white',
        isolateSubject: true,
        names: Array.from({ length: 28 }, (_, index) => `number-ball-${String(index).padStart(2, '0')}`),
        watermarkBand: { left: 1780, top: 1060, width: 268, height: 92 },
      },
      {
        input: 'digits.png',
        rows: 2,
        columns: 5,
        alphaMode: 'white',
        isolateSubject: true,
        names: Array.from({ length: 10 }, (_, index) => `digit-${index}`),
        watermarkBand: { left: 1780, top: 1060, width: 268, height: 92 },
      },
    ],
  },
  {
    id: 'ui',
    outputDir: 'assets/v2/shared/ui/icons',
    contactColumns: 5,
    sheets: [
      {
        input: 'ui-icons.png',
        rows: 5,
        columns: 6,
        gridArea: { left: 0, top: 0, width: 2048, height: 1536 },
        alphaMode: 'black',
        topInsetRatio: 0.04,
        names: [
          'back', 'search', 'wallet', 'deposit', 'withdraw',
          'records', 'gift', 'profile', 'support', 'kyc',
          'favorite', 'share', 'settings', 'language', 'notification',
          'security', 'limit', 'cooldown', 'self-exclusion', 'bank-card',
          'agent', 'report', 'qr', 'invite', 'error',
          'warning', 'success', 'info', 'lock', 'eye',
        ],
        watermarkBand: { left: 1720, top: 1420, width: 328, height: 116 },
      },
    ],
  },
  {
    id: 'ui-components',
    outputDir: 'assets/v2/shared/ui/components',
    contactColumns: 4,
    sheets: [
      {
        input: 'ui-components.png',
        rows: 4,
        columns: 4,
        gridArea: { left: 0, top: 0, width: 1024, height: 1024 },
        alphaMode: 'black',
        isolateSubject: true,
        names: [
          'button-primary', 'button-secondary', 'button-danger', 'button-disabled',
          'input-default', 'input-focus', 'input-error', 'input-disabled',
          'switch-on', 'switch-off', 'switch-disabled', 'countdown-warning',
          'badge-success', 'badge-warning', 'badge-danger', 'toast-success',
        ],
        watermarkBand: { left: 696, top: 960, width: 328, height: 64 },
      },
    ],
  },
]

function relative(file) {
  return path.relative(ROOT, file).split(path.sep).join('/')
}

function sha256(buffer) {
  return createHash('sha256').update(buffer).digest('hex')
}

async function fileInfo(file) {
  const info = await stat(file)
  return { bytes: info.size, sha256: sha256(await readFile(file)) }
}

export function alphaFromRgb(mode, r, g, b) {
  if (mode === 'white') return Math.max(0, 255 - Math.min(r, g, b))
  if (mode === 'black') return Math.max(r, g, b)
  throw new Error(`unsupported alpha mode: ${mode}`)
}

export function applyAlphaExtraction(data, info, alphaMode, noiseFloor = ALPHA_NOISE_FLOOR) {
  const channels = info.channels ?? 4
  for (let offset = 0; offset < data.length; offset += channels) {
    const extractedAlpha = alphaFromRgb(alphaMode, data[offset], data[offset + 1], data[offset + 2])
    const sourceAlpha = data[offset + 3]
    const alpha = Math.round(extractedAlpha * sourceAlpha / 255)
    data[offset + 3] = alpha <= noiseFloor ? 0 : alpha
  }
}

export function calculateGrid(width, height, rows, columns) {
  if (!Number.isInteger(width) || !Number.isInteger(height) || width < columns || height < rows) {
    throw new Error(`invalid grid dimensions: ${width}x${height}, ${rows}x${columns}`)
  }
  const cellWidth = Math.floor(width / columns)
  const cellHeight = Math.floor(height / rows)
  return {
    cellWidth,
    cellHeight,
    normalizedWidth: cellWidth * columns,
    normalizedHeight: cellHeight * rows,
  }
}

export function analyzeAlpha(data, info) {
  const { width, height } = info
  const channels = info.channels ?? 4
  if (channels < 4) throw new Error(`alpha analysis requires 4 channels, got ${channels}`)
  let alphaNonEmptyPixels = 0
  let left = width
  let top = height
  let right = -1
  let bottom = -1
  for (let y = 0; y < height; y += 1) {
    for (let x = 0; x < width; x += 1) {
      if (data[(y * width + x) * channels + 3] === 0) continue
      alphaNonEmptyPixels += 1
      left = Math.min(left, x)
      top = Math.min(top, y)
      right = Math.max(right, x)
      bottom = Math.max(bottom, y)
    }
  }
  return {
    width,
    height,
    alphaNonEmptyPixels,
    bounds: right < 0 ? null : { left, top, width: right - left + 1, height: bottom - top + 1 },
  }
}

export function insetCellRectangle(column, row, cellWidth, cellHeight, columns, rows, topRatio = CELL_INSET_RATIO) {
  const leftRatio = column === columns - 1 ? TRAILING_INSET_RATIO : CELL_INSET_RATIO
  const bottomRatio = row === rows - 1 ? TRAILING_INSET_RATIO : CELL_INSET_RATIO
  const left = Math.round(cellWidth * CELL_INSET_RATIO)
  const top = Math.round(cellHeight * topRatio)
  const right = Math.round(cellWidth * leftRatio)
  const bottom = Math.round(cellHeight * bottomRatio)
  return {
    left,
    top,
    width: cellWidth - left - right,
    height: cellHeight - top - bottom,
  }
}

function labelAlphaComponents(data, info, threshold) {
  const total = info.width * info.height
  const labels = new Int32Array(total)
  const components = []
  let nextId = 0
  for (let start = 0; start < total; start += 1) {
    if (labels[start] || data[start * 4 + 3] <= threshold) continue
    const id = ++nextId
    const stack = [start]
    labels[start] = id
    let pixels = 0
    let left = info.width
    let top = info.height
    let right = -1
    let bottom = -1
    let sumX = 0
    let sumY = 0
    while (stack.length) {
      const current = stack.pop()
      const x = current % info.width
      const y = Math.floor(current / info.width)
      pixels += 1
      sumX += x
      sumY += y
      left = Math.min(left, x)
      right = Math.max(right, x)
      top = Math.min(top, y)
      bottom = Math.max(bottom, y)
      for (let dy = -1; dy <= 1; dy += 1) {
        for (let dx = -1; dx <= 1; dx += 1) {
          const xx = x + dx
          const yy = y + dy
          if (xx < 0 || yy < 0 || xx >= info.width || yy >= info.height) continue
          const next = yy * info.width + xx
          if (labels[next] || data[next * 4 + 3] <= threshold) continue
          labels[next] = id
          stack.push(next)
        }
      }
    }
    components.push({
      id,
      pixels,
      bounds: { left, top, width: right - left + 1, height: bottom - top + 1 },
      centroid: { x: sumX / pixels, y: sumY / pixels },
    })
  }
  return { labels, components }
}

export function isolateAlphaComponent(image, componentId, threshold = SUBJECT_COMPONENT_THRESHOLD, knownLabels) {
  const { labels, components } = knownLabels
    ? { labels: knownLabels, components: null }
    : labelAlphaComponents(image.data, image.info, threshold)
  const component = components
    ? components.find(candidate => candidate.id === componentId)
    : { id: componentId }
  if (!component) throw new Error(`alpha component not found: ${componentId}`)
  if (!components) {
    let pixels = 0
    let left = image.info.width
    let top = image.info.height
    let right = -1
    let bottom = -1
    for (let index = 0; index < labels.length; index += 1) {
      if (labels[index] !== componentId) continue
      const x = index % image.info.width
      const y = Math.floor(index / image.info.width)
      pixels += 1
      left = Math.min(left, x)
      right = Math.max(right, x)
      top = Math.min(top, y)
      bottom = Math.max(bottom, y)
    }
    Object.assign(component, { pixels, bounds: { left, top, width: right - left + 1, height: bottom - top + 1 } })
  }
  const bounds = component.bounds
  const padding = 2
  const rect = {
    left: Math.max(0, bounds.left - padding),
    top: Math.max(0, bounds.top - padding),
    width: Math.min(image.info.width, bounds.left + bounds.width + padding) - Math.max(0, bounds.left - padding),
    height: Math.min(image.info.height, bounds.top + bounds.height + padding) - Math.max(0, bounds.top - padding),
  }
  const output = Buffer.alloc(image.data.length)
  for (let y = rect.top; y < rect.top + rect.height; y += 1) {
    for (let x = rect.left; x < rect.left + rect.width; x += 1) {
      const sourceOffset = (y * image.info.width + x) * 4
      let keep = labels[y * image.info.width + x] === componentId
      if (!keep && image.data[sourceOffset + 3] > 0) {
        for (let dy = -1; dy <= 1 && !keep; dy += 1) {
          for (let dx = -1; dx <= 1; dx += 1) {
            const xx = x + dx
            const yy = y + dy
            if (xx < 0 || yy < 0 || xx >= image.info.width || yy >= image.info.height) continue
            if (labels[yy * image.info.width + xx] === componentId) {
              keep = true
              break
            }
          }
        }
      }
      if (!keep) continue
      output[sourceOffset] = image.data[sourceOffset]
      output[sourceOffset + 1] = image.data[sourceOffset + 1]
      output[sourceOffset + 2] = image.data[sourceOffset + 2]
      output[sourceOffset + 3] = image.data[sourceOffset + 3]
    }
  }
  return { data: output, info: image.info, rect, component }
}

function clampRectangle(rect, width, height) {
  const left = Math.max(0, Math.min(width, rect.left))
  const top = Math.max(0, Math.min(height, rect.top))
  const right = Math.max(0, Math.min(width, rect.left + rect.width))
  const bottom = Math.max(0, Math.min(height, rect.top + rect.height))
  return { left, top, width: Math.max(0, right - left), height: Math.max(0, bottom - top) }
}

export function clearWatermarkBand(data, info, rectangle) {
  const rect = clampRectangle(rectangle, info.width, info.height)
  if (rect.width === 0 || rect.height === 0) return 0
  const channels = info.channels ?? 4
  const feather = Math.min(WATERMARK_BAND_FEATHER_PIXELS, rect.height)
  let changedPixels = 0
  for (let y = rect.top; y < rect.top + rect.height; y += 1) {
    const keep = y - rect.top < feather ? (feather - (y - rect.top)) / feather : 0
    for (let x = rect.left; x < rect.left + rect.width; x += 1) {
      const offset = (y * info.width + x) * channels
      const previousAlpha = data[offset + 3]
      const alpha = Math.round(previousAlpha * keep)
      if (alpha === previousAlpha) continue
      data[offset + 3] = alpha
      if (alpha === 0) {
        data[offset] = 0
        data[offset + 1] = 0
        data[offset + 2] = 0
      }
      changedPixels += 1
    }
  }
  return changedPixels
}

async function buildAlphaBuffer(input, alphaMode, watermarkBand) {
  const { data, info } = await sharp(input).ensureAlpha().raw().toBuffer({ resolveWithObject: true })
  const rect = clampRectangle(watermarkBand, info.width, info.height)
  const channels = info.channels ?? 4
  let removedPixels = 0
  for (let y = rect.top; y < rect.top + rect.height; y += 1) {
    for (let x = rect.left; x < rect.left + rect.width; x += 1) {
      const offset = (y * info.width + x) * channels
      const alpha = Math.round(alphaFromRgb(alphaMode, data[offset], data[offset + 1], data[offset + 2]) * data[offset + 3] / 255)
      if (alpha > ALPHA_NOISE_FLOOR) removedPixels += 1
    }
  }
  clearWatermarkBand(data, info, watermarkBand)
  applyAlphaExtraction(data, info, alphaMode)
  for (let y = rect.top; y < rect.top + rect.height; y += 1) {
    for (let x = rect.left; x < rect.left + rect.width; x += 1) {
      if (data[(y * info.width + x) * channels + 3] > ALPHA_NOISE_FLOOR) removedPixels -= 1
    }
  }
  return { data, info, removedPixels: Math.max(0, removedPixels) }
}

export async function trimAndCenter(data, info) {
  const analysis = analyzeAlpha(data, info)
  if (!analysis.bounds) throw new Error('cannot trim an empty alpha image')
  const trimmed = await sharp(data, { raw: { width: info.width, height: info.height, channels: 4 } })
    .extract(analysis.bounds)
    .resize(SIZE, SIZE, { fit: 'inside', withoutEnlargement: true })
    .ensureAlpha()
    .raw()
    .toBuffer({ resolveWithObject: true })
  const left = Math.floor((SIZE - trimmed.info.width) / 2)
  const top = Math.floor((SIZE - trimmed.info.height) / 2)
  const resized = await sharp(trimmed.data, { raw: { width: trimmed.info.width, height: trimmed.info.height, channels: 4 } })
    .png()
    .toBuffer()
  let buffer = await sharp({ create: { width: SIZE, height: SIZE, channels: 4, background: { r: 0, g: 0, b: 0, alpha: 0 } } })
    .composite([{ input: resized, left, top }])
    .png({ compressionLevel: 9, adaptiveFiltering: true })
    .toBuffer()
  const cleaned = await sharp(buffer).ensureAlpha().raw().toBuffer({ resolveWithObject: true })
  for (let offset = 0; offset < cleaned.data.length; offset += 4) {
    if (cleaned.data[offset + 3] > ALPHA_NOISE_FLOOR) continue
    cleaned.data[offset] = 0
    cleaned.data[offset + 1] = 0
    cleaned.data[offset + 2] = 0
    cleaned.data[offset + 3] = 0
  }
  buffer = await sharp(cleaned.data, { raw: { width: cleaned.info.width, height: cleaned.info.height, channels: 4 } })
    .png({ compressionLevel: 9, adaptiveFiltering: true })
    .toBuffer()
  return {
    buffer,
    info: {
      trimBounds: analysis.bounds,
      cellBounds: analysis.bounds,
      cellSize: { width: info.width, height: info.height },
      contentWidth: trimmed.info.width,
      contentHeight: trimmed.info.height,
      left,
      top,
      scale: trimmed.info.width / analysis.bounds.width,
    },
  }
}

export async function inspectOutput(buffer) {
  const errors = []
  let metadata
  try {
    metadata = await sharp(buffer).metadata()
  } catch (error) {
    return { errors: [`unreadable output: ${error.message}`] }
  }
  if (metadata.format !== 'png') errors.push(`output format is ${metadata.format}, expected png`)
  if (metadata.width !== SIZE || metadata.height !== SIZE) {
    errors.push(`output dimensions are ${metadata.width}x${metadata.height}, expected ${SIZE}x${SIZE}`)
  }
  if (!metadata.hasAlpha) errors.push('output has no alpha channel')
  if (metadata.width !== SIZE || metadata.height !== SIZE || !metadata.hasAlpha) return { errors }
  const { data, info } = await sharp(buffer).ensureAlpha().raw().toBuffer({ resolveWithObject: true })
  const analysis = analyzeAlpha(data, info)
  if (analysis.alphaNonEmptyPixels === 0) errors.push('output alphaNonEmptyPixels is 0')
  return { errors, analysis }
}

async function processSheet(group, sheet) {
  const inputPath = path.join(INPUT_ROOT, sheet.input)
  const inputBuffer = await readFile(inputPath)
  const inputMetadata = await sharp(inputBuffer).metadata()
  const gridArea = sheet.gridArea ?? { left: 0, top: 0, width: inputMetadata.width, height: inputMetadata.height }
  const grid = calculateGrid(gridArea.width, gridArea.height, sheet.rows, sheet.columns)
  if (sheet.names.length !== sheet.rows * sheet.columns) {
    throw new Error(`${sheet.input}: expected ${sheet.rows * sheet.columns} names, got ${sheet.names.length}`)
  }
  const alpha = await buildAlphaBuffer(inputBuffer, sheet.alphaMode, sheet.watermarkBand)
  const gridSource = sheet.gridArea
    ? sharp(alpha.data, { raw: { width: alpha.info.width, height: alpha.info.height, channels: 4 } }).extract(gridArea)
    : sharp(alpha.data, { raw: { width: alpha.info.width, height: alpha.info.height, channels: 4 } })
  const normalized = await gridSource
    .resize(grid.normalizedWidth, grid.normalizedHeight, { fit: 'fill' })
    .ensureAlpha()
    .raw()
    .toBuffer({ resolveWithObject: true })
  const labeled = sheet.isolateSubject
    ? labelAlphaComponents(normalized.data, normalized.info, SUBJECT_COMPONENT_THRESHOLD)
    : null
  const outputs = []
  for (let index = 0; index < sheet.names.length; index += 1) {
    const row = Math.floor(index / sheet.columns)
    const column = index % sheet.columns
    const sourceRect = {
      left: column * grid.cellWidth,
      top: row * grid.cellHeight,
      width: grid.cellWidth,
      height: grid.cellHeight,
    }
    const inset = insetCellRectangle(column, row, grid.cellWidth, grid.cellHeight, sheet.columns, sheet.rows, sheet.topInsetRatio)
    const insetRect = { ...inset, left: sourceRect.left + inset.left, top: sourceRect.top + inset.top }
    let cropRect = insetRect
    let isolated
    let componentPixels
    if (labeled) {
      const component = labeled.components
        .filter(candidate => candidate.pixels > 1000)
        .filter(candidate => {
          const x = candidate.centroid.x - sourceRect.left
          const y = candidate.centroid.y - sourceRect.top
          return x >= inset.left && x < inset.left + inset.width && y >= inset.top && y < inset.top + inset.height
        })
        .sort((a, b) => b.pixels - a.pixels)[0]
      if (!component) throw new Error(`${sheet.input} ${sheet.names[index]}: no subject component inside inset cell`)
      isolated = isolateAlphaComponent(normalized, component.id, SUBJECT_COMPONENT_THRESHOLD, labeled.labels)
      cropRect = isolated.rect
      componentPixels = component.pixels
    }
    const cropSource = isolated ?? normalized
    const cell = await sharp(cropSource.data, { raw: { width: cropSource.info.width, height: cropSource.info.height, channels: 4 } })
      .extract(cropRect)
      .ensureAlpha()
      .raw()
      .toBuffer({ resolveWithObject: true })
    const processed = await trimAndCenter(cell.data, cell.info)
    const inspected = await inspectOutput(processed.buffer)
    if (inspected.errors.length) throw new Error(`${sheet.input} ${sheet.names[index]}: ${inspected.errors.join('; ')}`)
    const outputPath = path.join(ROOT, group.outputDir, `${sheet.names[index]}.png`)
    await writeFile(outputPath, processed.buffer)
    outputs.push({
      name: sheet.names[index],
      sheet: sheet.input,
      index,
      row,
      column,
      sourceRect,
      insetRect,
      cropRect,
      ...(isolated ? { subjectRect: cropRect, componentPixels } : {}),
      trim: processed.info,
      output: {
        path: relative(outputPath),
        width: SIZE,
        height: SIZE,
        format: 'png',
        hasAlpha: true,
        alphaNonEmptyPixels: inspected.analysis.alphaNonEmptyPixels,
        visibleBounds: inspected.analysis.bounds,
        ...(await fileInfo(outputPath)),
      },
    })
  }
  return {
    input: {
      path: relative(inputPath),
      width: inputMetadata.width,
      height: inputMetadata.height,
      ...(await fileInfo(inputPath)),
    },
    grid: { rows: sheet.rows, columns: sheet.columns, ...grid, area: gridArea },
    alphaMode: sheet.alphaMode,
    alphaFormula: sheet.alphaMode === 'white' ? 'max(0, 255 - min(r, g, b))' : 'max(r, g, b)',
    alphaNoiseFloor: ALPHA_NOISE_FLOOR,
    watermarkBand: {
      rectangle: sheet.watermarkBand,
      method: 'bottom-band-clear-before-alpha-extraction-with-linear-top-feather',
      topFeatherPixels: WATERMARK_BAND_FEATHER_PIXELS,
      removedPixels: alpha.removedPixels,
    },
    outputs,
  }
}

function escapeXml(value) {
  return value.replaceAll('&', '&amp;').replaceAll('<', '&lt;').replaceAll('>', '&gt;').replaceAll('"', '&quot;')
}

async function buildContactSheet(group, outputs) {
  const cell = 192
  const labelHeight = 26
  const gap = 8
  const margin = 8
  const columns = Math.min(group.contactColumns, outputs.length)
  const rows = Math.ceil(outputs.length / columns)
  const width = margin * 2 + columns * cell + (columns - 1) * gap
  const height = margin * 2 + rows * (cell + labelHeight) + (rows - 1) * gap
  const layers = []
  for (let index = 0; index < outputs.length; index += 1) {
    const output = outputs[index]
    const row = Math.floor(index / columns)
    const column = index % columns
    const x = margin + column * (cell + gap)
    const y = margin + row * (cell + labelHeight + gap)
    const image = await sharp(path.join(ROOT, output.output.path))
      .resize(cell, cell, { fit: 'contain', background: { r: 0, g: 0, b: 0, alpha: 0 } })
      .png()
      .toBuffer()
    const label = Buffer.from(
      `<svg width="${cell}" height="${labelHeight}"><rect width="100%" height="100%" fill="#171717"/><text x="8" y="19" font-family="monospace" font-size="14" fill="#ffffff">${escapeXml(output.name)}</text></svg>`,
    )
    layers.push({ input: image, left: x, top: y + labelHeight })
    layers.push({ input: label, left: x, top: y })
  }
  const contactPath = path.join(ROOT, group.outputDir, 'contact-sheet.webp')
  await sharp({ create: { width, height, channels: 3, background: '#0b0b0b' } })
    .composite(layers)
    .webp({ quality: 90 })
    .toFile(contactPath)
  return {
    path: relative(contactPath),
    format: 'webp',
    width,
    height,
    rows,
    columns,
    tiles: outputs.length,
    ...(await fileInfo(contactPath)),
  }
}

async function verifyAssets(report) {
  const errors = []
  const outputs = report.groups.flatMap(group => group.sheets.flatMap(sheet => sheet.outputs))
  if (report.groups.length !== GROUPS.length) errors.push(`expected ${GROUPS.length} report groups, got ${report.groups.length}`)
  const expectedInputs = GROUPS.reduce((total, group) => total + group.sheets.length, 0)
  const reportInputs = report.groups.reduce((total, group) => total + group.sheets.length, 0)
  if (reportInputs !== expectedInputs) errors.push(`expected ${expectedInputs} report inputs, got ${reportInputs}`)
  const expectedOutputs = GROUPS.reduce((total, group) => total + group.sheets.reduce((sum, sheet) => sum + sheet.names.length, 0), 0)
  const expectedPaths = GROUPS.flatMap(group => group.sheets.flatMap(sheet => sheet.names.map(name => `${group.outputDir}/${name}.png`))).sort()
  if (outputs.length !== expectedOutputs) errors.push(`expected ${expectedOutputs} report outputs, got ${outputs.length}`)
  if (new Set(outputs.map(output => output.output.path)).size !== outputs.length) errors.push('duplicate output paths in report')
  if (JSON.stringify(outputs.map(output => output.output.path).sort()) !== JSON.stringify(expectedPaths)) {
    errors.push('report output paths differ from the 94 expected shared assets')
  }
  let emptyOutputs = 0
  let wrongDimensions = 0
  let edgeCropViolations = 0
  let watermarkPixelsRemoved = 0
  for (const output of outputs) {
    const outputPath = path.join(ROOT, output.output.path)
    let buffer
    try {
      buffer = await readFile(outputPath)
    } catch (error) {
      errors.push(`missing output ${output.output.path}: ${error.message}`)
      continue
    }
    const inspected = await inspectOutput(buffer)
    if (inspected.errors.length) errors.push(`${output.output.path}: ${inspected.errors.join('; ')}`)
    if (inspected.analysis?.alphaNonEmptyPixels === 0) emptyOutputs += 1
    const metadata = await sharp(buffer).metadata()
    if (metadata.width !== SIZE || metadata.height !== SIZE) wrongDimensions += 1
    if (inspected.analysis && inspected.analysis.alphaNonEmptyPixels !== output.output.alphaNonEmptyPixels) {
      errors.push(`${output.output.path}: alpha count differs from report`)
    }
    const info = await fileInfo(outputPath)
    if (info.sha256 !== output.output.sha256) errors.push(`${output.output.path}: SHA-256 differs from report`)
    if (info.bytes !== output.output.bytes) errors.push(`${output.output.path}: byte count differs from report`)
    const bounds = output.trim?.cellBounds
    const crop = output.cropRect
    if (!bounds || !crop || bounds.left <= 0 || bounds.top <= 0
      || bounds.left + bounds.width >= crop.width || bounds.top + bounds.height >= crop.height) {
      edgeCropViolations += 1
      errors.push(`${output.output.path}: content touches the crop boundary: ${JSON.stringify({ bounds, crop })}`)
    }
  }
  for (const group of report.groups) {
    watermarkPixelsRemoved += group.sheets.reduce((total, sheet) => total + (sheet.watermarkBand?.removedPixels ?? 0), 0)
    const expectedGroup = GROUPS.find(candidate => candidate.id === group.id)
    if (!expectedGroup) {
      errors.push(`unexpected report group: ${group.id}`)
      continue
    }
    const directory = path.join(ROOT, group.outputDir)
    let files = []
    try {
      files = (await readdir(directory)).filter(file => file.endsWith('.png')).sort()
    } catch (error) {
      errors.push(`missing output directory ${group.outputDir}: ${error.message}`)
      continue
    }
    const expected = expectedGroup.sheets.flatMap(sheet => sheet.names.map(name => `${name}.png`)).sort()
    if (JSON.stringify(files) !== JSON.stringify(expected)) errors.push(`${group.outputDir}: PNG filenames mismatch`)
    const metadata = await sharp(path.join(ROOT, group.contactSheet.path)).metadata()
    if (metadata.format !== 'webp') errors.push(`${group.contactSheet.path}: contact sheet is not WebP`)
    if (metadata.width !== group.contactSheet.width || metadata.height !== group.contactSheet.height) {
      errors.push(`${group.contactSheet.path}: contact sheet dimensions differ from report`)
    }
    const info = await fileInfo(path.join(ROOT, group.contactSheet.path))
    if (info.sha256 !== group.contactSheet.sha256) errors.push(`${group.contactSheet.path}: SHA-256 differs from report`)
  }
  for (const group of report.groups) {
    for (const sheet of group.sheets) {
      const info = await fileInfo(path.join(ROOT, sheet.input.path))
      if (info.sha256 !== sheet.input.sha256) errors.push(`${sheet.input.path}: input SHA-256 differs from report`)
    }
  }
  if (watermarkPixelsRemoved <= 0) errors.push('no watermark pixels were removed')
  return {
    passed: errors.length === 0,
    inputs: report.groups.reduce((total, group) => total + group.sheets.length, 0),
    outputs: outputs.length,
    dimensions: `${SIZE}x${SIZE}`,
    pngOutputs: outputs.length - wrongDimensions,
    alphaOutputs: outputs.length - emptyOutputs,
    emptyOutputs,
    wrongDimensions,
    edgeCropViolations,
    isolatedSubjectOutputs: outputs.filter(output => output.subjectRect).length,
    watermarkPixelsRemoved,
    contactSheets: report.groups.length,
    contactSheetTiles: report.groups.reduce((total, group) => total + group.contactSheet.tiles, 0),
    reportRecords: outputs.length,
    errors,
  }
}

async function generate() {
  for (const group of GROUPS) {
    await rm(path.join(ROOT, group.outputDir), { recursive: true, force: true })
    await mkdir(path.join(ROOT, group.outputDir), { recursive: true })
  }
  const groups = []
  for (const group of GROUPS) {
    const sheets = []
    for (const sheet of group.sheets) sheets.push(await processSheet(group, sheet))
    const outputs = sheets.flatMap(sheet => sheet.outputs)
    groups.push({
      id: group.id,
      outputDir: group.outputDir,
      sheets,
      contactSheet: await buildContactSheet(group, outputs),
    })
  }
  const report = {
    schemaVersion: '1.0',
    generatedAt: new Date().toISOString(),
    tool: 'assets/v2/tools/process-shared-sheets.mjs',
    sourceRoot: relative(INPUT_ROOT),
    outputRoot: relative(OUTPUT_ROOT),
    canvas: { width: SIZE, height: SIZE, background: 'transparent' },
    counts: {
      inputs: groups.reduce((total, group) => total + group.sheets.length, 0),
      outputs: groups.reduce((total, group) => total + group.sheets.reduce((sum, sheet) => sum + sheet.outputs.length, 0), 0),
      contactSheets: groups.length,
    },
    groups,
  }
  report.selfCheck = await verifyAssets(report)
  if (!report.selfCheck.passed) throw new Error(`self-check failed: ${report.selfCheck.errors.join('; ')}`)
  await writeFile(REPORT_PATH, `${JSON.stringify(report, null, 2)}\n`)
  console.log(JSON.stringify(report.selfCheck, null, 2))
}

async function verifyOnly() {
  const report = JSON.parse(await readFile(REPORT_PATH, 'utf8'))
  const result = await verifyAssets(report)
  if (report.counts?.inputs !== 6) result.errors.push(`report input count: ${report.counts?.inputs ?? 0}`)
  if (report.counts?.outputs !== 94) result.errors.push(`report output count: ${report.counts?.outputs ?? 0}`)
  if (report.counts?.contactSheets !== 5) result.errors.push(`report contact sheet count: ${report.counts?.contactSheets ?? 0}`)
  result.passed = result.errors.length === 0
  console.log(JSON.stringify(result, null, 2))
  if (!result.passed) process.exitCode = 1
}

const isMain = process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)
if (isMain) {
  if (process.argv.includes('--verify-only')) {
    await verifyOnly()
  } else {
    await generate()
  }
}
