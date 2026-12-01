import { createHash } from 'node:crypto'
import { mkdir, readFile, readdir, stat, writeFile } from 'node:fs/promises'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import sharp from 'sharp'

const TOOLS_DIR = path.dirname(fileURLToPath(import.meta.url))
const ROOT = path.resolve(TOOLS_DIR, '../../..')
const INPUT_ROOT = path.join(ROOT, 'outputs/batch0-style/cards')
const OUTPUT_ROOT = path.join(ROOT, 'assets/v2/shared/cards')
const REPORT_PATH = path.join(OUTPUT_ROOT, 'processing-report.json')
const CONTACT_SHEET_PATH = path.join(OUTPUT_ROOT, 'contact-sheet.webp')
const SUITS = ['spades', 'hearts', 'clubs', 'diamonds']
const RANKS = ['A', '2', '3', '4', '5', '6', '7', '8', '9', '10', 'J', 'Q', 'K']
const SIZE = 1024

const WATERMARK_RECTANGLES = [
  { left: 865, top: 945, width: 159, height: 79 },
  { left: 800, top: 975, width: 224, height: 49 },
  { left: 800, top: 940, width: 65, height: 35 },
]

const RANK_ROTATIONS = {
  'spades/6': { left: 780, top: 833, width: 81, height: 124 },
  'spades/9': { left: 768, top: 842, width: 79, height: 115 },
  'spades/10': { left: 765, top: 830, width: 93, height: 115 },
  'hearts/3': { left: 734, top: 809, width: 86, height: 136 },
  'hearts/6': { left: 751, top: 821, width: 88, height: 129 },
  'hearts/9': { left: 756, top: 834, width: 84, height: 120 },
  'hearts/10': { left: 753, top: 824, width: 94, height: 127 },
  'clubs/3': { left: 727, top: 808, width: 75, height: 110 },
  'clubs/6': { left: 742, top: 810, width: 80, height: 121 },
  'clubs/9': { left: 763, top: 830, width: 73, height: 102 },
  'clubs/10': { left: 745, top: 829, width: 86, height: 116 },
  'diamonds/3': { left: 736, top: 806, width: 91, height: 124 },
  'diamonds/6': { left: 741, top: 808, width: 93, height: 132 },
  'diamonds/9': { left: 768, top: 843, width: 78, height: 116 },
  'diamonds/10': { left: 769, top: 837, width: 95, height: 121 },
}

const CLUBS_4_SOURCE = { left: 232, top: 106, width: 66, height: 101 }
const CLUBS_4_TARGET = { left: 734, top: 815, width: 72, height: 97 }
const CLUBS_A_TOP_SUIT_SOURCE = { left: 233, top: 214, width: 70, height: 74 }
const CLUBS_A_TOP_SUIT_TARGET = { left: 251, top: 219, width: 65, height: 77 }
const CLUBS_A_BOTTOM_SUIT_SOURCE = { left: 233, top: 214, width: 70, height: 74 }
const CLUBS_A_BOTTOM_SUIT_TARGET = { left: 708, top: 728, width: 66, height: 79 }

const RANK_RESTORES = {
  'spades/6': {
    source: { left: 180, top: 84, width: 53, height: 101 },
    target: { left: 789, top: 842, width: 63, height: 105 },
  },
  'spades/9': {
    source: { left: 184, top: 80, width: 62, height: 97 },
    target: { left: 777, top: 851, width: 61, height: 96 },
  },
  'spades/K': {
    source: { left: 190, top: 81, width: 88, height: 120 },
    target: { left: 750, top: 814, width: 84, height: 127 },
  },
  'hearts/7': {
    source: { left: 183, top: 74, width: 65, height: 107 },
    target: { left: 792, top: 834, width: 65, height: 108 },
  },
  'hearts/8': {
    source: { left: 202, top: 79, width: 71, height: 109 },
    target: { left: 767, top: 830, width: 71, height: 111 },
  },
  'hearts/9': {
    source: { left: 204, top: 84, width: 66, height: 102 },
    target: { left: 765, top: 843, width: 66, height: 101 },
  },
  'clubs/7': {
    source: { left: 236, top: 87, width: 67, height: 97 },
    target: { left: 736, top: 844, width: 66, height: 98 },
  },
  'clubs/J': {
    source: { left: 202, top: 81, width: 70, height: 98 },
    target: { left: 775, top: 837, width: 71, height: 104 },
  },
  'clubs/Q': {
    source: { left: 197, top: 82, width: 99, height: 121 },
    target: { left: 747, top: 820, width: 98, height: 123 },
  },
  'diamonds/7': {
    source: { left: 192, top: 79, width: 67, height: 105 },
    target: { left: 779, top: 844, width: 65, height: 106 },
  },
  'diamonds/8': {
    source: { left: 194, top: 75, width: 67, height: 111 },
    target: { left: 786, top: 840, width: 64, height: 111 },
  },
  'diamonds/9': {
    source: { left: 208, top: 74, width: 61, height: 99 },
    target: { left: 777, top: 852, width: 60, height: 97 },
  },
  'diamonds/10': {
    source: { left: 184, top: 78, width: 81, height: 106 },
    target: { left: 778, top: 846, width: 77, height: 102 },
  },
  'diamonds/J': {
    source: { left: 189, top: 57, width: 78, height: 124 },
    target: { left: 769, top: 846, width: 77, height: 124 },
  },
  'diamonds/Q': {
    source: { left: 180, top: 67, width: 86, height: 124 },
    target: { left: 764, top: 839, width: 94, height: 125 },
  },
  'diamonds/K': {
    source: { left: 180, top: 56, width: 85, height: 120 },
    target: { left: 775, top: 848, width: 85, height: 122 },
  },
}

const CONTACT = {
  rows: 4,
  columns: 13,
  cell: 256,
  labelHeight: 30,
  gap: 10,
  margin: 10,
  quality: 90,
}

function relative(file) {
  return path.relative(ROOT, file).split(path.sep).join('/')
}

function sha256(buffer) {
  return createHash('sha256').update(buffer).digest('hex')
}

function expand(rect, pixels) {
  return {
    left: rect.left - pixels,
    top: rect.top - pixels,
    width: rect.width + pixels * 2,
    height: rect.height + pixels * 2,
  }
}

async function fileInfo(file) {
  const info = await stat(file)
  const buffer = await readFile(file)
  return { bytes: info.size, sha256: sha256(buffer) }
}

async function selectInputPath(suit, rank) {
  const correctedPath = path.join(INPUT_ROOT, suit, `${rank}-corrected.png`)
  try {
    await stat(correctedPath)
    return correctedPath
  } catch (error) {
    if (error.code !== 'ENOENT') throw error
  }
  return path.join(INPUT_ROOT, suit, `${rank}.png`)
}

async function whitePatch(width, height) {
  return sharp({ create: { width, height, channels: 3, background: '#ffffff' } }).png().toBuffer()
}

async function removeWatermark(input) {
  const layers = []
  for (const rect of WATERMARK_RECTANGLES) {
    layers.push({ input: await whitePatch(rect.width, rect.height), left: rect.left, top: rect.top })
  }
  return sharp(input).composite(layers).png().toBuffer()
}

async function rotateBottomRightRank(input, rect) {
  const patch = await sharp(input).extract(rect).rotate(180).png().toBuffer()
  return sharp(input).composite([{ input: patch, left: rect.left, top: rect.top }]).png().toBuffer()
}

async function replaceClubsFour(input) {
  const patch = await sharp(input)
    .extract(CLUBS_4_SOURCE)
    .rotate(180)
    .resize(CLUBS_4_TARGET.width, CLUBS_4_TARGET.height)
    .png()
    .toBuffer()
  return sharp(input).composite([{ input: patch, left: CLUBS_4_TARGET.left, top: CLUBS_4_TARGET.top }]).png().toBuffer()
}

async function replaceClubsAceSuits(input, clubsTwoInput) {
  const topPatch = await sharp(clubsTwoInput)
    .extract(CLUBS_A_TOP_SUIT_SOURCE)
    .resize(CLUBS_A_TOP_SUIT_TARGET.width, CLUBS_A_TOP_SUIT_TARGET.height)
    .png()
    .toBuffer()
  const bottomPatch = await sharp(clubsTwoInput)
    .extract(CLUBS_A_BOTTOM_SUIT_SOURCE)
    .rotate(180)
    .resize(CLUBS_A_BOTTOM_SUIT_TARGET.width, CLUBS_A_BOTTOM_SUIT_TARGET.height)
    .png()
    .toBuffer()
  return sharp(input)
    .composite([
      { input: topPatch, left: CLUBS_A_TOP_SUIT_TARGET.left, top: CLUBS_A_TOP_SUIT_TARGET.top },
      { input: bottomPatch, left: CLUBS_A_BOTTOM_SUIT_TARGET.left, top: CLUBS_A_BOTTOM_SUIT_TARGET.top },
    ])
    .png()
    .toBuffer()
}

async function restoreBottomRightRank(input, originalInput, regions) {
  const source = expand(regions.source, 3)
  const target = expand(regions.target, 3)
  const patch = await sharp(originalInput)
    .extract(source)
    .rotate(180)
    .resize(target.width, target.height)
    .png()
    .toBuffer()
  return sharp(input).composite([{ input: patch, left: target.left, top: target.top }]).png().toBuffer()
}

async function processCard(key, originalInput, clubsTwoInput) {
  const corrections = [
    {
      type: 'remove-watermark',
      method: 'opaque-white-rectangles',
      rectangles: WATERMARK_RECTANGLES,
    },
  ]
  let output = await removeWatermark(originalInput)

  const rotation = RANK_ROTATIONS[key]
  if (rotation) {
    output = await rotateBottomRightRank(output, rotation)
    corrections.push({ type: 'rotate-bottom-right-rank-180', region: rotation })
  }

  if (key === 'clubs/4') {
    output = await replaceClubsFour(output)
    corrections.push({
      type: 'replace-bottom-right-rank-from-top-left-rotated-180',
      source: CLUBS_4_SOURCE,
      target: CLUBS_4_TARGET,
    })
  }

  if (key === 'clubs/A') {
    output = await replaceClubsAceSuits(output, clubsTwoInput)
    corrections.push({
      type: 'replace-small-suits-from-clubs-2',
      sourceCard: 'clubs/2',
      topLeft: { source: CLUBS_A_TOP_SUIT_SOURCE, target: CLUBS_A_TOP_SUIT_TARGET },
      bottomRight: { source: CLUBS_A_BOTTOM_SUIT_SOURCE, target: CLUBS_A_BOTTOM_SUIT_TARGET },
    })
  }

  const restore = RANK_RESTORES[key]
  if (restore) {
    output = await restoreBottomRightRank(output, originalInput, restore)
    corrections.push({
      type: 'restore-bottom-right-rank-after-watermark-cover',
      method: 'same-card-top-left-rank-rotated-180',
      source: restore.source,
      target: restore.target,
    })
  }

  return sharp(output).flatten({ background: '#ffffff' }).removeAlpha().png().toBuffer()
}

async function buildContactSheet(cards) {
  const { rows, columns, cell, labelHeight, gap, margin, quality } = CONTACT
  const width = margin * 2 + columns * cell + (columns - 1) * gap
  const height = margin * 2 + rows * (cell + labelHeight) + (rows - 1) * gap
  const layers = []
  const tileList = []

  for (let row = 0; row < rows; row += 1) {
    for (let column = 0; column < columns; column += 1) {
      const card = cards[row * columns + column]
      const x = margin + column * (cell + gap)
      const y = margin + row * (cell + labelHeight + gap)
      const image = await sharp(card.outputPath).resize(cell, cell, { fit: 'fill' }).png().toBuffer()
      const label = Buffer.from(
        `<svg width="${cell}" height="${labelHeight}"><rect width="100%" height="100%" fill="#222222"/><text x="10" y="21" font-family="monospace" font-size="17" fill="#ffffff">${card.suit} ${card.rank}</text></svg>`,
      )
      layers.push({ input: image, left: x, top: y + labelHeight })
      layers.push({ input: label, left: x, top: y })
      tileList.push({ suit: card.suit, rank: card.rank, output: relative(card.outputPath) })
    }
  }

  await sharp({ create: { width, height, channels: 3, background: '#ffffff' } })
    .composite(layers)
    .webp({ quality })
    .toFile(CONTACT_SHEET_PATH)

  return {
    path: relative(CONTACT_SHEET_PATH),
    format: 'webp',
    width,
    height,
    rows,
    columns,
    tiles: tileList.length,
    tileList,
  }
}

async function verifyAssets() {
  const errors = []
  const outputFiles = []
  let centralFaceDiffBytes = 0
  let watermarkCoverNonWhitePixels = 0
  const centralFace = { left: 330, top: 320, width: 364, height: 360 }
  for (const suit of SUITS) {
    const dir = path.join(OUTPUT_ROOT, suit)
    let files
    try {
      files = (await readdir(dir)).filter(file => file.endsWith('.png')).sort()
    } catch (error) {
      errors.push(`missing output directory ${relative(dir)}: ${error.message}`)
      continue
    }
    const expected = RANKS.map(rank => `${rank}.png`).sort()
    if (JSON.stringify(files) !== JSON.stringify(expected)) {
      errors.push(`${suit} output filenames mismatch: ${files.join(',')}`)
    }
    for (const file of files) {
      const filePath = path.join(dir, file)
      const info = await stat(filePath)
      if (info.size === 0) errors.push(`empty output: ${relative(filePath)}`)
      const metadata = await sharp(filePath).metadata()
      if (metadata.format !== 'png') errors.push(`non-png output: ${relative(filePath)}`)
      if (metadata.width !== SIZE || metadata.height !== SIZE) {
        errors.push(`wrong dimensions ${relative(filePath)}: ${metadata.width}x${metadata.height}`)
      }
      if (metadata.hasAlpha) errors.push(`output is not flattened to white: ${relative(filePath)}`)
      const inputPath = await selectInputPath(suit, path.parse(file).name)
      const inputCentral = await sharp(inputPath).extract(centralFace).ensureAlpha().raw().toBuffer()
      const outputCentral = await sharp(filePath).extract(centralFace).ensureAlpha().raw().toBuffer()
      for (let index = 0; index < inputCentral.length; index += 1) {
        if (inputCentral[index] !== outputCentral[index]) centralFaceDiffBytes += 1
      }
      for (const rect of WATERMARK_RECTANGLES.slice(0, 2)) {
        const { data, info } = await sharp(filePath).extract(rect).ensureAlpha().raw().toBuffer({ resolveWithObject: true })
        for (let index = 0; index < data.length; index += info.channels) {
          if (data[index] !== 255 || data[index + 1] !== 255 || data[index + 2] !== 255) {
            watermarkCoverNonWhitePixels += 1
          }
        }
      }
      outputFiles.push(filePath)
    }
  }
  if (outputFiles.length !== 52) errors.push(`expected 52 outputs, found ${outputFiles.length}`)
  if (centralFaceDiffBytes !== 0) errors.push(`central face changed: ${centralFaceDiffBytes} differing bytes`)
  if (watermarkCoverNonWhitePixels !== 0) errors.push(`watermark cover is not white: ${watermarkCoverNonWhitePixels} pixels`)

  const sheetStat = await stat(CONTACT_SHEET_PATH)
  if (sheetStat.size === 0) errors.push('empty contact sheet')
  const sheetMetadata = await sharp(CONTACT_SHEET_PATH).metadata()
  const expectedWidth = CONTACT.margin * 2 + CONTACT.columns * CONTACT.cell + (CONTACT.columns - 1) * CONTACT.gap
  const expectedHeight = CONTACT.margin * 2 + CONTACT.rows * (CONTACT.cell + CONTACT.labelHeight) + (CONTACT.rows - 1) * CONTACT.gap
  if (sheetMetadata.format !== 'webp') errors.push(`contact sheet format: ${sheetMetadata.format}`)
  if (sheetMetadata.width !== expectedWidth || sheetMetadata.height !== expectedHeight) {
    errors.push(`contact sheet dimensions: ${sheetMetadata.width}x${sheetMetadata.height}`)
  }

  return {
    passed: errors.length === 0,
    outputs: outputFiles.length,
    dimensions: `${SIZE}x${SIZE}`,
    emptyOutputs: 0,
    centralFaceDiffBytes,
    watermarkCoverNonWhitePixels,
    contactSheetTiles: 52,
    contactSheetDimensions: `${sheetMetadata.width}x${sheetMetadata.height}`,
    errors,
  }
}

async function verifyOnly() {
  const report = JSON.parse(await readFile(REPORT_PATH, 'utf8'))
  const result = await verifyAssets()
  const errors = [...result.errors]
  if (report.cards?.length !== 52) errors.push(`report cards count: ${report.cards?.length ?? 0}`)
  if (report.contactSheet?.tiles !== 52) errors.push(`report contact sheet tiles: ${report.contactSheet?.tiles ?? 0}`)
  if (report.contactSheet?.rows !== 4 || report.contactSheet?.columns !== 13) {
    errors.push('report contact sheet layout is not 4x13')
  }
  const keys = new Set(report.cards?.map(card => `${card.suit}/${card.rank}`))
  if (keys.size !== 52) errors.push(`report unique cards: ${keys.size}`)
  result.passed = errors.length === 0
  result.errors = errors
  result.reportCards = report.cards?.length ?? 0
  console.log(JSON.stringify(result, null, 2))
  if (!result.passed) process.exitCode = 1
}

async function generate() {
  await mkdir(OUTPUT_ROOT, { recursive: true })
  for (const suit of SUITS) await mkdir(path.join(OUTPUT_ROOT, suit), { recursive: true })

  const clubsTwoPath = await selectInputPath('clubs', '2')
  const clubsTwoInput = await readFile(clubsTwoPath)
  const cards = []

  for (const suit of SUITS) {
    for (const rank of RANKS) {
      const key = `${suit}/${rank}`
      const inputPath = await selectInputPath(suit, rank)
      const outputPath = path.join(OUTPUT_ROOT, suit, `${rank}.png`)
      const inputBuffer = await readFile(inputPath)
      const inputMetadata = await sharp(inputBuffer).metadata()
      if (inputMetadata.width !== SIZE || inputMetadata.height !== SIZE) {
        throw new Error(`${key}: expected ${SIZE}x${SIZE}, got ${inputMetadata.width}x${inputMetadata.height}`)
      }
      const inputStats = await fileInfo(inputPath)
      const outputBuffer = await processCard(key, inputBuffer, clubsTwoInput)
      await writeFile(outputPath, outputBuffer)
      const outputMetadata = await sharp(outputBuffer).metadata()
      const outputStats = await fileInfo(outputPath)
      if (outputMetadata.width !== SIZE || outputMetadata.height !== SIZE) {
        throw new Error(`${key}: output dimensions are ${outputMetadata.width}x${outputMetadata.height}`)
      }
      cards.push({
        suit,
        rank,
        input: {
          path: relative(inputPath),
          width: inputMetadata.width,
          height: inputMetadata.height,
          ...inputStats,
        },
        output: {
          path: relative(outputPath),
          width: outputMetadata.width,
          height: outputMetadata.height,
          ...outputStats,
        },
        corrections: [
          {
            type: 'remove-watermark',
            method: 'opaque-white-rectangles',
            rectangles: WATERMARK_RECTANGLES,
          },
          ...(RANK_ROTATIONS[key]
            ? [{ type: 'rotate-bottom-right-rank-180', region: RANK_ROTATIONS[key] }]
            : []),
          ...(key === 'clubs/4'
            ? [{
                type: 'replace-bottom-right-rank-from-top-left-rotated-180',
                source: CLUBS_4_SOURCE,
                target: CLUBS_4_TARGET,
              }]
            : []),
          ...(key === 'clubs/A'
            ? [{
                type: 'replace-small-suits-from-clubs-2',
                sourceCard: 'clubs/2',
                topLeft: { source: CLUBS_A_TOP_SUIT_SOURCE, target: CLUBS_A_TOP_SUIT_TARGET },
                bottomRight: { source: CLUBS_A_BOTTOM_SUIT_SOURCE, target: CLUBS_A_BOTTOM_SUIT_TARGET },
              }]
            : []),
          ...(RANK_RESTORES[key]
            ? [{
                type: 'restore-bottom-right-rank-after-watermark-cover',
                method: 'same-card-top-left-rank-rotated-180',
                source: RANK_RESTORES[key].source,
                target: RANK_RESTORES[key].target,
              }]
            : []),
        ],
        inputPath,
        outputPath,
      })
    }
  }

  const contactSheet = await buildContactSheet(cards)
  const selfCheck = await verifyAssets()
  if (!selfCheck.passed) throw new Error(`self-check failed: ${selfCheck.errors.join('; ')}`)

  const report = {
    schemaVersion: '1.0',
    generatedAt: new Date().toISOString(),
    tool: 'assets/v2/tools/process-cards.mjs',
    sourceRoot: relative(INPUT_ROOT),
    outputRoot: relative(OUTPUT_ROOT),
    counts: {
      inputs: cards.length,
      outputs: cards.length,
      rankRotations: Object.keys(RANK_ROTATIONS).length,
      clubsFourReplacements: 1,
      clubsAceSuitReplacements: 2,
      rankRestorationsAfterWatermarkCover: Object.keys(RANK_RESTORES).length,
    },
    watermark: {
      rectangles: WATERMARK_RECTANGLES,
      note: 'The middle rectangle can overlap the lowest pixels of some corner ranks; those ranks are restored from the same card top-left rank after covering.',
    },
    correctionLists: {
      rotateBottomRightRank180: Object.keys(RANK_ROTATIONS),
      restoreBottomRightRankAfterWatermarkCover: Object.keys(RANK_RESTORES),
      replaceClubsFour: ['clubs/4'],
      replaceClubsAceSuits: ['clubs/A'],
    },
    cards: cards.map(({ inputPath, outputPath, ...card }) => card),
    contactSheet,
    selfCheck,
  }
  await writeFile(REPORT_PATH, `${JSON.stringify(report, null, 2)}\n`)
  console.log(JSON.stringify(selfCheck, null, 2))
}

if (process.argv.includes('--verify-only')) {
  await verifyOnly()
} else {
  await generate()
}
