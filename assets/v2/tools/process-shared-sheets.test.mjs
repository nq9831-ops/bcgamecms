import test from 'node:test'
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import { fileURLToPath } from 'node:url'
import sharp from 'sharp'
import {
  alphaFromRgb,
  applyAlphaExtraction,
  calculateGrid,
  analyzeAlpha,
  trimAndCenter,
  inspectOutput,
} from './process-shared-sheets.mjs'

function rawBuffer(width, height, pixels) {
  const data = Buffer.alloc(width * height * 4)
  for (const { x, y, r = 0, g = 0, b = 0, a = 255 } of pixels) {
    const offset = (y * width + x) * 4
    data[offset] = r
    data[offset + 1] = g
    data[offset + 2] = b
    data[offset + 3] = a
  }
  return { data, info: { width, height, channels: 4 } }
}

async function assertTransparentRectangle(file, rect) {
  const { data, info } = await sharp(fileURLToPath(new URL(file, import.meta.url)))
    .ensureAlpha()
    .raw()
    .toBuffer({ resolveWithObject: true })
  for (let y = rect.top; y < rect.top + rect.height; y += 1) {
    for (let x = rect.left; x < rect.left + rect.width; x += 1) {
      assert.equal(data[(y * info.width + x) * 4 + 3], 0, `${file}: visible pixel at ${x},${y}`)
    }
  }
}

test('white extraction uses 255 minus the minimum RGB channel', () => {
  assert.equal(alphaFromRgb('white', 255, 255, 255), 0)
  assert.equal(alphaFromRgb('white', 0, 0, 0), 255)
  assert.equal(alphaFromRgb('white', 255, 0, 0), 255)
  assert.equal(alphaFromRgb('white', 128, 128, 128), 127)
})

test('black extraction uses the maximum RGB channel', () => {
  assert.equal(alphaFromRgb('black', 0, 0, 0), 0)
  assert.equal(alphaFromRgb('black', 255, 255, 255), 255)
  assert.equal(alphaFromRgb('black', 255, 0, 0), 255)
  assert.equal(alphaFromRgb('black', 128, 128, 128), 128)
})

test('alpha extraction removes near-background noise but keeps visible anti-aliasing', () => {
  const image = rawBuffer(4, 1, [
    { x: 0, y: 0, r: 255, g: 255, b: 255, a: 255 },
    { x: 1, y: 0, r: 250, g: 250, b: 250, a: 255 },
    { x: 2, y: 0, r: 240, g: 240, b: 240, a: 255 },
    { x: 3, y: 0, r: 0, g: 0, b: 0, a: 255 },
  ])
  applyAlphaExtraction(image.data, image.info, 'white')
  assert.deepEqual([...image.data.filter((_, index) => index % 4 === 3)], [0, 0, 15, 255])
})

test('grid normalization removes remainder pixels so every cell is equal', () => {
  assert.deepEqual(calculateGrid(2048, 1152, 4, 7), {
    cellWidth: 292,
    cellHeight: 288,
    normalizedWidth: 2044,
    normalizedHeight: 1152,
  })
})

test('alpha analysis counts visible pixels and finds transparent bounds', () => {
  const image = rawBuffer(4, 4, [
    { x: 1, y: 1, r: 255, g: 255, b: 255, a: 128 },
    { x: 2, y: 3, r: 255, g: 255, b: 255, a: 255 },
  ])
  assert.deepEqual(analyzeAlpha(image.data, image.info), {
    width: 4,
    height: 4,
    alphaNonEmptyPixels: 2,
    bounds: { left: 1, top: 1, width: 2, height: 3 },
  })
})

test('watermark band clears its interior before Alpha extraction and feathers the top 8px linearly', async () => {
  const { clearWatermarkBand } = await import('./process-shared-sheets.mjs')
  assert.equal(typeof clearWatermarkBand, 'function')
  const width = 12
  const height = 20
  const rectangle = { left: 2, top: 8, width: 6, height: 10 }
  const expected = {
    white: [127, 111, 95, 79, 64, 48, 32, 16, 0, 0],
    black: [128, 112, 96, 80, 64, 48, 32, 16, 0, 0],
  }
  for (const alphaMode of ['white', 'black']) {
    const pixels = [{ x: 0, y: 0, r: 128, g: 128, b: 128 }]
    for (let y = rectangle.top; y < rectangle.top + rectangle.height; y += 1) {
      for (let x = rectangle.left; x < rectangle.left + rectangle.width; x += 1) {
        pixels.push({ x, y, r: 128, g: 128, b: 128 })
      }
    }
    const image = rawBuffer(width, height, pixels)
    const changedPixels = clearWatermarkBand(image.data, image.info, rectangle)
    applyAlphaExtraction(image.data, image.info, alphaMode)
    assert.equal(changedPixels, 54, `${alphaMode}: changed pixel count`)
    assert.equal(image.data[3], alphaMode === 'white' ? 127 : 128, `${alphaMode}: outside band`)
    for (let row = 0; row < rectangle.height; row += 1) {
      const offset = ((rectangle.top + row) * width + rectangle.left) * 4
      assert.equal(image.data[offset + 3], expected[alphaMode][row], `${alphaMode}: feather row ${row}`)
      if (row >= 8) assert.deepEqual([...image.data.subarray(offset, offset + 4)], [0, 0, 0, 0])
    }
  }
})

test('trimAndCenter keeps native size when smaller than 512 and centers it', async () => {
  const width = 20
  const height = 10
  const image = rawBuffer(width, height, Array.from({ length: width * height }, (_, index) => ({
    x: index % width,
    y: Math.floor(index / width),
    r: 255,
    g: 255,
    b: 255,
    a: 255,
  })))
  const { buffer, info } = await trimAndCenter(image.data, image.info)
  const metadata = await sharp(buffer).metadata()
  const analyzed = analyzeAlpha((await sharp(buffer).ensureAlpha().raw().toBuffer({ resolveWithObject: true })).data, metadata)
  assert.equal(metadata.width, 512)
  assert.equal(metadata.height, 512)
  assert.equal(metadata.hasAlpha, true)
  assert.deepEqual(analyzed.bounds, { left: 246, top: 251, width: 20, height: 10 })
  assert.equal(info.scale, 1)
})

test('UI icon outputs use the full 2048x1536 source grid without shifting names', async () => {
  const report = JSON.parse(await readFile(new URL('../shared/processing-report.json', import.meta.url), 'utf8'))
  const ui = report.groups.find(group => group.id === 'ui')
  assert.deepEqual(ui.sheets[0].grid, {
    rows: 5,
    columns: 6,
    cellWidth: 341,
    cellHeight: 307,
    normalizedWidth: 2046,
    normalizedHeight: 1535,
    area: { left: 0, top: 0, width: 2048, height: 1536 },
  })
  const expected = [
    ['records', 5, 0, 5, 1705, 0],
    ['gift', 6, 1, 0, 0, 307],
    ['settings', 12, 2, 0, 0, 614],
    ['security', 15, 2, 3, 1023, 614],
    ['agent', 20, 3, 2, 682, 921],
    ['error', 24, 4, 0, 0, 1228],
  ]
  for (const [name, index, row, column, left, top] of expected) {
    const output = ui.sheets[0].outputs.find(output => output.name === name)
    assert.equal(output.index, index, `${name} index`)
    assert.equal(output.row, row, `${name} row`)
    assert.equal(output.column, column, `${name} column`)
    assert.deepEqual(output.sourceRect, { left, top, width: 341, height: 307 }, `${name} source rectangle`)
  }
})

test('UI component outputs preserve the full 4x4 grid and semantic order', async () => {
  const report = JSON.parse(await readFile(new URL('../shared/processing-report.json', import.meta.url), 'utf8'))
  const components = report.groups.find(group => group.id === 'ui-components')
  assert.ok(components, 'missing ui-components group')
  assert.equal(components.outputDir, 'assets/v2/shared/ui/components')
  assert.equal(components.sheets.length, 1)
  const sheet = components.sheets[0]
  assert.equal(sheet.input.path, 'outputs/batch0-style/shared/ui-components.png')
  assert.deepEqual(sheet.grid, {
    rows: 4,
    columns: 4,
    cellWidth: 256,
    cellHeight: 256,
    normalizedWidth: 1024,
    normalizedHeight: 1024,
    area: { left: 0, top: 0, width: 1024, height: 1024 },
  })
  assert.equal(sheet.alphaMode, 'black')
  assert.ok(sheet.watermarkBand.removedPixels > 0)
  const expected = [
    'button-primary', 'button-secondary', 'button-danger', 'button-disabled',
    'input-default', 'input-focus', 'input-error', 'input-disabled',
    'switch-on', 'switch-off', 'switch-disabled', 'countdown-warning',
    'badge-success', 'badge-warning', 'badge-danger', 'toast-success',
  ]
  assert.deepEqual(sheet.outputs.map(output => output.name), expected)
  for (const [index, name] of expected.entries()) {
    const output = sheet.outputs[index]
    const row = Math.floor(index / 4)
    const column = index % 4
    assert.equal(output.index, index, `${name} index`)
    assert.equal(output.row, row, `${name} row`)
    assert.equal(output.column, column, `${name} column`)
    assert.deepEqual(output.sourceRect, { left: column * 256, top: row * 256, width: 256, height: 256 }, `${name} source rectangle`)
    assert.equal(output.output.path, `assets/v2/shared/ui/components/${name}.png`)
  }
})

test('all 16 UI component files are non-empty centered 512x512 Alpha PNGs', async () => {
  const names = [
    'button-primary', 'button-secondary', 'button-danger', 'button-disabled',
    'input-default', 'input-focus', 'input-error', 'input-disabled',
    'switch-on', 'switch-off', 'switch-disabled', 'countdown-warning',
    'badge-success', 'badge-warning', 'badge-danger', 'toast-success',
  ]
  for (const name of names) {
    const buffer = await readFile(new URL(`../shared/ui/components/${name}.png`, import.meta.url))
    const inspected = await inspectOutput(buffer)
    assert.deepEqual(inspected.errors, [], name)
    const bounds = inspected.analysis.bounds
    assert.ok(Math.abs(bounds.left + (bounds.width - 1) / 2 - 255.5) <= 0.5, `${name} horizontal centering`)
    assert.ok(Math.abs(bounds.top + (bounds.height - 1) / 2 - 255.5) <= 0.5, `${name} vertical centering`)
  }
})

test('toast-success excludes detached AI watermark pixels below the component', async () => {
  const buffer = await readFile(new URL('../shared/ui/components/toast-success.png', import.meta.url))
  const { data, info } = await sharp(buffer).ensureAlpha().raw().toBuffer({ resolveWithObject: true })
  assert.deepEqual(analyzeAlpha(data, info).bounds, { left: 153, top: 218, width: 205, height: 76 })
})

test('UI component pixels retain state-specific colors after processing', async () => {
  const expected = [
    ['button-primary', 'blue'],
    ['button-secondary', 'neutral'],
    ['button-danger', 'red'],
    ['button-disabled', 'neutral'],
    ['input-default', 'neutral'],
    ['input-focus', 'blue'],
    ['input-error', 'red'],
    ['input-disabled', 'neutral'],
    ['switch-on', 'green'],
    ['switch-off', 'neutral'],
    ['switch-disabled', 'neutral'],
    ['countdown-warning', 'yellow'],
    ['badge-success', 'green'],
    ['badge-warning', 'yellow'],
    ['badge-danger', 'red'],
    ['toast-success', 'green'],
  ]
  for (const [name, color] of expected) {
    const buffer = await readFile(new URL(`../shared/ui/components/${name}.png`, import.meta.url))
    const { data, info } = await sharp(buffer)
      .ensureAlpha()
      .raw()
      .toBuffer({ resolveWithObject: true })
    let colored = 0
    let matching = 0
    for (let offset = 0; offset < data.length; offset += 4) {
      if (data[offset + 3] === 0) continue
      const [r, g, b] = [data[offset], data[offset + 1], data[offset + 2]]
      const isColored = Math.max(r, g, b) - Math.min(r, g, b) > 16
      if (isColored) colored += 1
      const matches = color === 'blue' ? b > r + 30 && b > g + 10
        : color === 'red' ? r > g + 50 && r > b + 50
          : color === 'green' ? g > r + 20 && g > b + 20
            : color === 'yellow' ? r > b + 30 && g > b + 30
              : !isColored
      if (matches) matching += 1
    }
    if (color === 'neutral') assert.equal(colored, 0, `${name} should remain neutral`)
    else assert.ok(matching > 100, `${name} should retain its ${color} state color`)
  }
})

test('shared processing report contains 94 outputs across five contact sheets', async () => {
  const report = JSON.parse(await readFile(new URL('../shared/processing-report.json', import.meta.url), 'utf8'))
  assert.deepEqual(report.counts, { inputs: 6, outputs: 94, contactSheets: 5 })
  assert.equal(report.groups.length, 5)
  assert.equal(report.selfCheck.outputs, 94)
  assert.equal(report.selfCheck.pngOutputs, 94)
  assert.equal(report.selfCheck.alphaOutputs, 94)
  assert.equal(report.selfCheck.emptyOutputs, 0)
  assert.equal(report.selfCheck.wrongDimensions, 0)
  assert.equal(report.selfCheck.contactSheets, 5)
  assert.equal(report.selfCheck.contactSheetTiles, 94)
  assert.ok(report.selfCheck.watermarkPixelsRemoved > 0)
  assert.deepEqual(report.selfCheck.errors, [])
  const components = report.groups.find(group => group.id === 'ui-components')
  assert.equal(components.contactSheet.path, 'assets/v2/shared/ui/components/contact-sheet.webp')
  assert.equal(components.contactSheet.format, 'webp')
  assert.equal(components.contactSheet.tiles, 16)
  assert.equal(components.contactSheet.rows, 4)
  assert.equal(components.contactSheet.columns, 4)
  const contactSheet = await readFile(new URL('../shared/ui/components/contact-sheet.webp', import.meta.url))
  const metadata = await sharp(contactSheet).metadata()
  assert.equal(metadata.format, 'webp')
  assert.equal(metadata.width, components.contactSheet.width)
  assert.equal(metadata.height, components.contactSheet.height)
})

test('processing report uses the verified bottom watermark band rectangles', async () => {
  const report = JSON.parse(await readFile(new URL('../shared/processing-report.json', import.meta.url), 'utf8'))
  const expected = new Map([
    ['chips.png', { left: 1780, top: 1060, width: 268, height: 92 }],
    ['dice-cup.png', { left: 760, top: 960, width: 264, height: 64 }],
    ['number-balls.png', { left: 1780, top: 1060, width: 268, height: 92 }],
    ['digits.png', { left: 1780, top: 1060, width: 268, height: 92 }],
    ['ui-icons.png', { left: 1720, top: 1420, width: 328, height: 116 }],
    ['ui-components.png', { left: 696, top: 960, width: 328, height: 64 }],
  ])
  const sheets = report.groups.flatMap(group => group.sheets)
  assert.equal(sheets.length, expected.size)
  for (const sheet of sheets) {
    const name = sheet.input.path.split('/').at(-1)
    assert.ok(sheet.watermarkBand, `${name}: missing watermark band`)
    assert.deepEqual(sheet.watermarkBand.rectangle, expected.get(name), `${name}: watermark band`)
    assert.equal(sheet.watermarkBand.topFeatherPixels, 8, `${name}: top feather`)
    assert.ok(sheet.watermarkBand.removedPixels > 0, `${name}: removed pixels`)
  }
  const components = sheets.find(sheet => sheet.input.path.endsWith('/ui-components.png'))
  assert.deepEqual({ width: components.input.width, height: components.input.height }, { width: 1024, height: 1024 })
})

function countAlphaComponents(data, info) {
  const seen = new Uint8Array(info.width * info.height)
  let count = 0
  for (let start = 0; start < seen.length; start += 1) {
    if (seen[start] || data[start * 4 + 3] <= 8) continue
    count += 1
    const stack = [start]
    seen[start] = 1
    while (stack.length) {
      const current = stack.pop()
      const x = current % info.width
      const y = Math.floor(current / info.width)
      for (let dy = -1; dy <= 1; dy += 1) {
        for (let dx = -1; dx <= 1; dx += 1) {
          const xx = x + dx
          const yy = y + dy
          if (xx < 0 || yy < 0 || xx >= info.width || yy >= info.height) continue
          const next = yy * info.width + xx
          if (seen[next] || data[next * 4 + 3] <= 8) continue
          seen[next] = 1
          stack.push(next)
        }
      }
    }
  }
  return count
}

test('grid cells use inset crops with larger trailing-edge exclusions', async () => {
  const { insetCellRectangle } = await import('./process-shared-sheets.mjs')
  assert.equal(typeof insetCellRectangle, 'function')
  assert.deepEqual(insetCellRectangle(0, 0, 100, 100, 4, 7), {
    left: 6, top: 6, width: 88, height: 88,
  })
  assert.deepEqual(insetCellRectangle(3, 6, 100, 100, 4, 7), {
    left: 6, top: 6, width: 76, height: 76,
  })
})

test('component isolation keeps the subject and drops detached fragments', async () => {
  const { isolateAlphaComponent } = await import('./process-shared-sheets.mjs')
  assert.equal(typeof isolateAlphaComponent, 'function')
  const image = rawBuffer(20, 20, [
    ...Array.from({ length: 36 }, (_, index) => ({ x: 2 + index % 6, y: 2 + Math.floor(index / 6) })),
    { x: 1, y: 2, a: 16 },
    { x: 2, y: 1, a: 16 },
    { x: 8, y: 7, a: 16 },
    { x: 7, y: 8, a: 16 },
    { x: 15, y: 15 },
  ])
  const result = isolateAlphaComponent(image, 1, 32)
  assert.equal(result.component.pixels, 36)
  assert.deepEqual(result.component.bounds, { left: 2, top: 2, width: 6, height: 6 })
  assert.deepEqual(analyzeAlpha(result.data, result.info).bounds, { left: 1, top: 1, width: 8, height: 8 })
})

test('all number-ball outputs contain one connected subject without neighbor fragments', async () => {
  for (let index = 0; index < 28; index += 1) {
    const name = `number-ball-${String(index).padStart(2, '0')}.png`
    const { data, info } = await sharp(fileURLToPath(new URL(`../shared/results/${name}`, import.meta.url)))
      .ensureAlpha()
      .raw()
      .toBuffer({ resolveWithObject: true })
    assert.equal(countAlphaComponents(data, info), 1, name)
  }
})

test('key outputs contain no low-alpha watermark ghosts after resampling', async () => {
  const files = [
    '../shared/results/number-ball-07.png',
    '../shared/results/number-ball-08.png',
    '../shared/results/number-ball-13.png',
    '../shared/results/number-ball-20.png',
    '../shared/results/number-ball-21.png',
    '../shared/results/number-ball-22.png',
    '../shared/results/number-ball-27.png',
    '../shared/dice/glass-cup.png',
  ]
  for (const file of files) {
    const { data } = await sharp(fileURLToPath(new URL(file, import.meta.url)))
      .ensureAlpha()
      .raw()
      .toBuffer({ resolveWithObject: true })
    let lowAlpha = 0
    for (let offset = 3; offset < data.length; offset += 4) {
      if (data[offset] > 0 && data[offset] <= 8) lowAlpha += 1
    }
    assert.equal(lowAlpha, 0, file)
  }
})

test('key outputs have zero visible pixels inside their bottom watermark bands', async () => {
  const cases = [
    ['../shared/results/number-ball-27.png', { left: 179, top: 360, width: 333, height: 152 }],
    ['../shared/dice/glass-cup.png', { left: 232, top: 451, width: 280, height: 61 }],
    ['../shared/ui/icons/eye.png', { left: 137, top: 342, width: 375, height: 170 }],
    ['../shared/ui/components/toast-success.png', { left: 0, top: 294, width: 512, height: 218 }],
  ]
  for (const [file, rectangle] of cases) await assertTransparentRectangle(file, rectangle)
})

test('number-ball-27 has no dark watermark pixels below its shadow', async () => {
  const { data, info } = await sharp(fileURLToPath(new URL('../shared/results/number-ball-27.png', import.meta.url)))
    .ensureAlpha()
    .raw()
    .toBuffer({ resolveWithObject: true })
  for (let y = 380; y < info.height; y += 1) {
    for (let x = 0; x < info.width; x += 1) {
      const offset = (y * info.width + x) * 4
      assert.deepEqual([...data.subarray(offset, offset + 4)], [0, 0, 0, 0], `watermark residue at ${x},${y}`)
    }
  }
})

test('glass-cup retains soft shadow below the former hard mask cut', async () => {
  const { data, info } = await sharp(fileURLToPath(new URL('../shared/dice/glass-cup.png', import.meta.url)))
    .ensureAlpha()
    .raw()
    .toBuffer({ resolveWithObject: true })
  let visible = 0
  for (let y = 422; y < 476; y += 1) {
    for (let x = 120; x < 232; x += 1) {
      if (data[(y * info.width + x) * 4 + 3] > 8) visible += 1
    }
  }
  assert.ok(visible > 100, `shadow outside the watermark band has only ${visible} visible pixels`)
  let finalShadowAlpha = 0
  for (let y = 458; y < 466; y += 1) {
    for (let x = 120; x < 232; x += 1) {
      finalShadowAlpha = Math.max(finalShadowAlpha, data[(y * info.width + x) * 4 + 3])
    }
  }
  assert.ok(finalShadowAlpha <= 64, `shadow edge should fade softly, got Alpha ${finalShadowAlpha}`)
})

test('shared report records bottom watermark bands and isolated subject crops', async () => {
  const report = JSON.parse(await readFile(new URL('../shared/processing-report.json', import.meta.url), 'utf8'))
  for (const group of report.groups) {
    for (const sheet of group.sheets) {
      assert.ok(sheet.watermarkBand, `${sheet.input.path}: missing watermark band`)
      assert.match(sheet.watermarkBand.method, /before-alpha-extraction/, sheet.input.path)
      assert.equal(sheet.watermarkBand.topFeatherPixels, 8, `${sheet.input.path}: feather width`)
      for (const output of sheet.outputs) {
        assert.ok(output.insetRect, `${output.name}: missing inset rectangle`)
        assert.ok(output.trim.cellBounds.left > 0 && output.trim.cellBounds.top > 0, `${output.name}: content touches crop top/left`)
        assert.ok(output.trim.cellBounds.left + output.trim.cellBounds.width < output.cropRect.width, `${output.name}: content touches crop right`)
        assert.ok(output.trim.cellBounds.top + output.trim.cellBounds.height < output.cropRect.height, `${output.name}: content touches crop bottom`)
      }
    }
  }
  const balls = report.groups.flatMap(group => group.sheets).find(sheet => sheet.input.path.endsWith('/number-balls.png'))
  assert.equal(balls.outputs.length, 28)
  assert.ok(balls.outputs.every(output => output.subjectRect && output.componentPixels > 1000))
})

test('inspectOutput rejects wrong dimensions and empty alpha', async () => {
  const wrongSize = await sharp({ create: { width: 511, height: 512, channels: 4, background: { r: 255, g: 255, b: 255, alpha: 255 } } }).png().toBuffer()
  const empty = await sharp({ create: { width: 512, height: 512, channels: 4, background: { r: 0, g: 0, b: 0, alpha: 0 } } }).png().toBuffer()
  assert.ok((await inspectOutput(wrongSize)).errors.some(error => error.includes('512x512')))
  assert.ok((await inspectOutput(empty)).errors.some(error => error.includes('alphaNonEmptyPixels')))
})
