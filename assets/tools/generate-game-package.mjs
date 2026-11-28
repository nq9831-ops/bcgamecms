import { access, copyFile, mkdir, mkdtemp, readdir, readFile, rename, rm, stat, writeFile } from 'node:fs/promises'
import { createHash } from 'node:crypto'
import path from 'node:path'
import { execFile } from 'node:child_process'
import { promisify } from 'node:util'
import { tmpdir } from 'node:os'
import { fileURLToPath } from 'node:url'
import sharp from 'sharp'
import ffmpegPath from 'ffmpeg-static'

const execFileAsync = promisify(execFile)
const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..', 'assets')
const args = process.argv.slice(2)
const gameId = args[args.indexOf('--game') + 1]
if (!gameId || !args.includes('--game')) throw new Error('usage: node assets/tools/generate-game-package.mjs --game <game-id>')

const recipes = JSON.parse(await readFile(path.join(root, 'manifests/recipes.json'), 'utf8'))
const recipe = recipes.games.find((entry) => entry.gameId === gameId)
if (!recipe) throw new Error(`unknown game: ${gameId}`)
if (!ffmpegPath) throw new Error('ffmpeg-static unavailable')
async function ffmpeg(options) {
  await execFileAsync(ffmpegPath, ['-y', '-hide_banner', '-loglevel', 'error', ...options], { maxBuffer: 8 * 1024 * 1024 })
}
const batchFiles = await Promise.all((await readdir(path.join(root, 'manifests/batches'))).filter((file) => file.endsWith('.json')).map((file) => path.join(root, 'manifests/batches', file)))
const batches = await Promise.all(batchFiles.map(async (file) => JSON.parse(await readFile(file, 'utf8'))))
const batch = batches.find((entry) => entry.gameIds.includes(gameId))
if (!batch) throw new Error(`no batch contains ${gameId}`)

const gameRoot = path.join(root, 'games', gameId)
const dirs = Object.fromEntries(['source', 'exports', 'motion', 'audio', 'video'].map((name) => [name, path.join(gameRoot, name)]))
for (const dir of Object.values(dirs)) await mkdir(dir, { recursive: true })
const generated = []

async function register(relative, assetType, width, height, maxBytes, extra = {}) {
  const absolute = path.join(root, relative)
  const info = await stat(absolute)
  const buffer = await readFile(absolute)
  const base = path.basename(relative)
  generated.push({
    assetId: `${gameId}.${assetType}.${base}`,
    gameId,
    assetType,
    relativePath: relative,
    ...(width > 0 && height > 0 ? { width, height } : {}),
    ...(maxBytes > 0 ? { maxBytes } : {}),
    bytes: info.size,
    sha256: createHash('sha256').update(buffer).digest('hex'),
    sourceType: 'programmatic',
    sourceReference: 'assets/tools/generate-game-package.mjs',
    licenseReference: 'original-generated-assets',
    recipeId: `games.${gameId}.${assetType}.${base}`,
    validationStatus: 'pending',
    ...extra,
  })
}

async function image(input, relative, width, height, maxBytes, format, quality, extra = {}) {
  const absolute = path.join(root, relative)
  await mkdir(path.dirname(absolute), { recursive: true })
  let pipeline = sharp(input).resize(width, height, { fit: 'cover', position: 'attention' })
  if (format === 'png') pipeline = pipeline.png({ compressionLevel: 9, palette: true, colours: 16, quality: 70, effort: 10 })
  if (format === 'webp') pipeline = pipeline.webp({ quality, effort: 4 })
  if (format === 'avif') pipeline = pipeline.avif({ quality: Math.max(35, quality - 18), effort: 4 })
  await pipeline.toFile(absolute)
  await register(relative, `export-${format}`, width, height, maxBytes, { sourceType: 'ai-generated', sourceReference: `ImageGen derivative:${gameId}`, ...extra })
}

const sourceFiles = {
  cover: path.join(dirs.source, `${gameId}_cover_source.png`),
  hero: path.join(dirs.source, `${gameId}_hero_source.png`),
  icon: path.join(dirs.source, `${gameId}_icon_source.png`),
}
async function exists(file) {
  try {
    await access(file)
    return true
  } catch {
    return false
  }
}
const originalDir = path.join(root, 'source-originals', gameId)
const textRegions = {
  'football-live': {
    cover: { left: 0.48, top: 0.24, width: 0.52, height: 0.46 },
    hero: { left: 0.46, top: 0.24, width: 0.54, height: 0.46 },
    icon: { left: 0, top: 0, width: 1, height: 0.60 },
  },
}
await mkdir(originalDir, { recursive: true })
for (const [kind, file] of Object.entries(sourceFiles)) {
  const original = path.join(originalDir, path.basename(file))
  if (!(await exists(original))) {
    if (!(await exists(file))) throw new Error(`missing source art: ${file}`)
    await copyFile(file, original)
  }
  const metadata = await sharp(original).metadata()
  const margin = Math.round(Math.min(metadata.width, metadata.height) * 0.12)
  const cropHeight = Math.ceil(metadata.height * 0.06)
  const extract = kind === 'icon'
    ? { left: margin, top: margin, width: metadata.width - margin * 2, height: metadata.height - margin * 2 }
    : { left: 0, top: 0, width: metadata.width, height: metadata.height - cropHeight }
  const temporary = `${file}.tmp.png`
  let pipeline = sharp(original)
  const textRegion = textRegions[gameId]?.[kind]
  if (textRegion) {
    const region = {
      left: Math.round(metadata.width * textRegion.left),
      top: Math.round(metadata.height * textRegion.top),
      width: Math.round(metadata.width * textRegion.width),
      height: Math.round(metadata.height * textRegion.height),
    }
    const stroke = Math.max(4, Math.round(region.width * 0.012))
    const overlay = Buffer.from(`<svg xmlns="http://www.w3.org/2000/svg" width="${region.width}" height="${region.height}" viewBox="0 0 ${region.width} ${region.height}"><rect x="4" y="4" width="${region.width - 8}" height="${region.height - 8}" rx="${Math.round(region.height * 0.08)}" fill="#06140F" stroke="#30D158" stroke-width="${stroke}"/><circle cx="${region.width * 0.22}" cy="${region.height * 0.42}" r="${region.height * 0.13}" fill="none" stroke="#30D158" stroke-width="${stroke}" opacity=".8"/><circle cx="${region.width * 0.78}" cy="${region.height * 0.42}" r="${region.height * 0.13}" fill="none" stroke="#30D158" stroke-width="${stroke}" opacity=".8"/><path d="M${region.width * 0.36} ${region.height * 0.31}h${region.width * 0.28}M${region.width * 0.36} ${region.height * 0.53}h${region.width * 0.28}M${region.width * 0.12} ${region.height * 0.76}h${region.width * 0.76}" stroke="#30D158" stroke-width="${stroke}" stroke-linecap="round" opacity=".65"/></svg>`)
    const composited = await sharp(original).composite([{ input: overlay, left: region.left, top: region.top }]).png().toBuffer()
    pipeline = sharp(composited)
  }
  await pipeline.extract(extract).png({ compressionLevel: 9 }).toFile(temporary)
  await rename(temporary, file)
}
for (const [kind, file] of Object.entries(sourceFiles)) {
  const metadata = await sharp(file).metadata()
  const relative = `games/${gameId}/source/${path.basename(file)}`
  await register(relative, 'source-art', metadata.width, metadata.height, 0, {
    sourceType: 'ai-generated',
    sourceReference: `ImageGen:${gameId}:${kind}`,
    recipeId: `games.${gameId}.${kind}Prompt`,
    variant: kind,
  })
}

const coverDark = `games/${gameId}/exports/${gameId}_cover_16x9_dark.webp`
const coverPc = `games/${gameId}/exports/${gameId}_cover_16x9_pc.webp`
const hero = `games/${gameId}/exports/${gameId}_hero_16x9_dark.webp`
const icon = `games/${gameId}/exports/${gameId}_icon_1x1.png`
const posterPortrait = `games/${gameId}/exports/${gameId}_poster_9x16_textless.webp`
const posterWide = `games/${gameId}/exports/${gameId}_poster_16x9_textless.webp`
await image(sourceFiles.cover, coverDark, 640, 360, 180000, 'webp', 78, { recipeId: `games.${gameId}.coverPrompt`, variant: 'h5-dark' })
await image(sourceFiles.cover, coverPc, 960, 540, 300000, 'webp', 80, { recipeId: `games.${gameId}.coverPrompt`, variant: 'pc' })
await image(sourceFiles.hero, hero, 1920, 1080, 350000, 'webp', 80, { recipeId: `games.${gameId}.heroPrompt`, variant: 'hero' })
await image(sourceFiles.icon, icon, 512, 512, 80000, 'png', undefined, { recipeId: `games.${gameId}.iconPrompt`, variant: 'icon-safe-area' })
await image(sourceFiles.hero, posterPortrait, 1080, 1920, 500000, 'webp', 76, { recipeId: `games.${gameId}.heroPrompt`, variant: 'portrait-textless' })
await image(sourceFiles.hero, posterWide, 1920, 1080, 350000, 'webp', 80, { recipeId: `games.${gameId}.heroPrompt`, variant: 'widescreen-textless' })
await image(sourceFiles.cover, coverDark.replace('.webp', '.avif'), 640, 360, 180000, 'avif', 70, { recipeId: `games.${gameId}.coverPrompt`, variant: 'h5-dark' })
await image(sourceFiles.cover, coverPc.replace('.webp', '.avif'), 960, 540, 300000, 'avif', 72, { recipeId: `games.${gameId}.coverPrompt`, variant: 'pc' })
await image(sourceFiles.hero, hero.replace('.webp', '.avif'), 1920, 1080, 350000, 'avif', 74, { recipeId: `games.${gameId}.heroPrompt`, variant: 'hero' })
await image(sourceFiles.hero, posterPortrait.replace('.webp', '.avif'), 1080, 1920, 500000, 'avif', 68, { recipeId: `games.${gameId}.heroPrompt`, variant: 'portrait-textless' })
await image(sourceFiles.icon, icon.replace('.png', '.webp'), 512, 512, 80000, 'webp', 68, { recipeId: `games.${gameId}.iconPrompt`, variant: 'icon-safe-area' })

const [accent, secondary, dark] = recipe.palette
const frameCount = 84
const frameWidth = 640
const frameHeight = 360
const baseFrame = await sharp(path.join(root, hero)).resize(frameWidth, frameHeight, { fit: 'cover' }).webp({ quality: 84 }).toBuffer()
const frameDir = await mkdtemp(path.join(tmpdir(), `${gameId}-frames-`))
for (let frame = 0; frame < frameCount; frame++) {
  const phase = (frame / frameCount) * Math.PI * 2
  const x = 420 + Math.sin(phase) * 74
  const y = 168 + Math.cos(phase) * 22
  const rotate = Math.sin(phase) * 9
  const ring = 158 - (frame / frameCount) * 96
  const overlay = `<svg xmlns="http://www.w3.org/2000/svg" width="640" height="360" viewBox="0 0 640 360"><defs><linearGradient id="card" x1="0" y1="0" x2="1" y2="1"><stop stop-color="#F5F7FA"/><stop offset="1" stop-color="#D7DCE5"/></linearGradient></defs><g opacity=".82"><path d="M40 ${90 + Math.sin(phase) * 8}h190M70 ${112 + Math.cos(phase) * 8}h120" stroke="${accent}" stroke-width="3" stroke-linecap="round"/><circle cx="112" cy="286" r="42" fill="${dark}" fill-opacity=".72" stroke="${secondary}" stroke-width="7"/><circle cx="112" cy="286" r="25" fill="none" stroke="${secondary}" stroke-opacity=".55" stroke-width="3" stroke-dasharray="5 6"/><circle cx="518" cy="92" r="${ring}" fill="none" stroke="${secondary}" stroke-opacity=".38" stroke-width="3"/><g transform="translate(${x} ${y}) rotate(${rotate})"><rect x="-42" y="-60" width="84" height="120" rx="12" fill="url(#card)"/><rect x="-32" y="-50" width="64" height="100" rx="8" fill="${dark}"/><path d="M0-30 14 0 0 30-14 0Z" fill="${accent}"/></g></g></svg>`
  const composed = await sharp(baseFrame).composite([{ input: Buffer.from(overlay), top: 0, left: 0 }]).png({ compressionLevel: 3 }).toBuffer()
  await writeFile(path.join(frameDir, `frame_${String(frame).padStart(3, '0')}.png`), composed)
}
const motionPath = path.join(dirs.motion, `${gameId}_cover_16x9_dynamic.webp`)

const resultSvg = `<svg xmlns="http://www.w3.org/2000/svg" width="512" height="512" viewBox="0 0 512 512"><circle cx="256" cy="256" r="176" fill="${dark}" fill-opacity=".28" stroke="${secondary}" stroke-width="18"/><circle cx="256" cy="256" r="132" fill="none" stroke="${accent}" stroke-width="8" stroke-dasharray="18 14"/><path d="M198 256h116M256 198v116" stroke="#F5F7FA" stroke-width="18" stroke-linecap="round"/></svg>`
const resultFallback = `games/${gameId}/motion/${gameId}_result_1x1_fallback.webp`
await sharp(Buffer.from(resultSvg)).resize(512, 512).webp({ quality: 88, alphaQuality: 100 }).toFile(path.join(root, resultFallback))
await register(resultFallback, 'result-fallback', 512, 512, 180000, { variant: 'transparent' })
const resultFallbackId = generated.find((asset) => asset.relativePath === resultFallback).assetId
const lottie = {
  v: '5.7.4', fr: 30, ip: 0, op: 36, w: 512, h: 512, nm: `${gameId}-result-reveal`, ddd: 0, assets: [],
  layers: [
    {
      ddd: 0, ind: 1, ty: 4, nm: 'result-ring', sr: 1,
      ks: {
        o: { a: 1, k: [{ t: 0, s: [0], e: [100], i: { x: [0.6], y: [0] }, o: { x: [0.4], y: [1] } }, { t: 24, s: [100], e: [100], i: { x: [0.6], y: [0] }, o: { x: [0.4], y: [1] } }, { t: 36, s: [0] }] },
        r: { a: 1, k: [{ t: 0, s: [-30], e: [330], i: { x: [0.6], y: [0] }, o: { x: [0.3], y: [0.7] } }, { t: 36, s: [330] }] },
        p: { a: 0, k: [256, 256, 0] },
        s: { a: 1, k: [{ t: 0, s: [55, 55, 100], e: [105, 105, 100], i: { x: [0.6], y: [0] }, o: { x: [0.3], y: [0.6] } }, { t: 18, s: [100, 100, 100], e: [96, 96, 100], i: { x: [0.6], y: [0] }, o: { x: [0.5], y: [0.5] } }, { t: 36, s: [96, 96, 100] }] },
      },
      ao: 0,
      shapes: [{ ty: 'gr', it: [
        { ty: 'el', p: { a: 0, k: [0, 0] }, s: { a: 0, k: [352, 352] }, nm: 'ring' },
        { ty: 'st', c: { a: 0, k: [0.0392, 0.5176, 1, 1] }, o: { a: 0, k: 100 }, w: { a: 0, k: 18 }, lc: 2, lj: 2, nm: 'stroke' },
        { ty: 'tr', p: { a: 0, k: [0, 0] }, a: { a: 0, k: [0, 0] }, s: { a: 0, k: [100, 100] }, r: { a: 0, k: 0 }, o: { a: 0, k: 100 }, sk: { a: 0, k: 0 }, sa: { a: 0, k: 0 } },
      ], nm: 'ring-group' }],
      ip: 0, op: 36, st: 0, bm: 0,
    },
  ],
}
const lottieRelative = `games/${gameId}/motion/${gameId}_result_1x1.json`
await writeFile(path.join(root, lottieRelative), JSON.stringify(lottie))
await register(lottieRelative, 'lottie-result', 512, 512, 150000, {
  durationSeconds: 1.2,
  fps: 30,
  codec: 'json',
  recipeId: `games.${gameId}.motionPrompt`,
  fallbackAssetId: resultFallbackId,
  variant: 'single-play',
})

const videoFilter = '[0:v]setpts=1.428571*PTS,fps=24,scale=1280:720,setsar=1[overlay];[1:v]scale=1344:756,crop=1280:720:x=\'32+16*sin(t*1.2566)\':y=\'18+9*cos(t*1.2566)\',fps=24,setsar=1[base];[base][overlay]overlay=shortest=1:format=auto,format=yuv420p[video]'
const mp4 = path.join(dirs.video, `${gameId}_demo_16x9_muted.mp4`)
const webm = path.join(dirs.video, `${gameId}_demo_16x9_muted.webm`)
await ffmpeg(['-stream_loop', '-1', '-framerate', '24', '-i', path.join(frameDir, 'frame_%03d.png'), '-stream_loop', '-1', '-i', path.join(root, hero), '-filter_complex', videoFilter, '-map', '[video]', '-t', '5', '-an', '-c:v', 'libx264', '-preset', 'fast', '-crf', '22', '-pix_fmt', 'yuv420p', '-movflags', '+faststart', mp4])
await ffmpeg(['-stream_loop', '-1', '-framerate', '24', '-i', path.join(frameDir, 'frame_%03d.png'), '-stream_loop', '-1', '-i', path.join(root, hero), '-filter_complex', videoFilter, '-map', '[video]', '-t', '5', '-an', '-c:v', 'libvpx-vp9', '-b:v', '0', '-crf', '34', '-deadline', 'good', '-cpu-used', '4', '-row-mt', '1', '-pix_fmt', 'yuv420p', webm])
await rm(frameDir, { recursive: true, force: true })
let motionBytes = 0
for (const quality of [25, 20, 15, 10, 5]) {
  await ffmpeg(['-i', mp4, '-t', '3.5', '-vf', 'scale=640:360', '-c:v', 'libwebp', '-lossless', '0', '-preset', 'picture', '-quality', String(quality), '-cr_threshold', '50', '-cr_size', '8', '-loop', '0', '-an', motionPath])
  motionBytes = (await stat(motionPath)).size
  if (motionBytes <= 600000) break
}
const motionRelative = `games/${gameId}/motion/${gameId}_cover_16x9_dynamic.webp`
const motionFallback = `games/${gameId}/motion/${gameId}_cover_16x9_fallback.webp`
await image(path.join(root, hero), motionFallback, 640, 360, 180000, 'webp', 78, { variant: 'motion-fallback' })
const motionFallbackId = generated.find((asset) => asset.relativePath === motionFallback).assetId
await register(motionRelative, 'animated-cover', 640, 360, 600000, {
  durationSeconds: 3.5,
  fps: 24,
  codec: 'webp',
  recipeId: `games.${gameId}.motionPrompt`,
  fallbackAssetId: motionFallbackId,
  variant: 'seamless-loop',
})
const videoPoster = `games/${gameId}/video/${gameId}_poster_16x9.webp`
const muteFrame = `games/${gameId}/video/${gameId}_mute_16x9.png`
const thumbnail = `games/${gameId}/video/${gameId}_thumbnail_16x9.webp`
await image(path.join(root, hero), videoPoster, 1280, 720, 350000, 'webp', 80, { variant: 'video-poster' })
const muteRaw = path.join(dirs.video, `${gameId}_mute_16x9_raw.png`)
await ffmpeg(['-ss', '0.1', '-i', mp4, '-frames:v', '1', muteRaw])
await sharp(muteRaw).png({ palette: true, colours: 128, quality: 75, compressionLevel: 9, effort: 10 }).toFile(path.join(root, muteFrame))
await rm(muteRaw)
await image(path.join(root, hero), thumbnail, 640, 360, 180000, 'webp', 78, { variant: 'video-thumbnail' })
const videoPosterId = generated.find((asset) => asset.relativePath === videoPoster).assetId
await register(`games/${gameId}/video/${gameId}_demo_16x9_muted.mp4`, 'demo-video', 1280, 720, 3000000, {
  durationSeconds: 5,
  fps: 24,
  codec: 'h264',
  recipeId: `games.${gameId}.videoPrompt`,
  fallbackAssetId: videoPosterId,
  variant: 'muted-loop',
  generationNote: 'Video generation service unavailable; deterministic original programmatic fallback',
})
await register(`games/${gameId}/video/${gameId}_demo_16x9_muted.webm`, 'demo-video', 1280, 720, 2500000, {
  durationSeconds: 5,
  fps: 24,
  codec: 'vp9',
  recipeId: `games.${gameId}.videoPrompt`,
  fallbackAssetId: videoPosterId,
  variant: 'muted-loop',
  generationNote: 'Video generation service unavailable; deterministic original programmatic fallback',
})
await register(muteFrame, 'video-mute-frame', 1280, 720, 1000000, { variant: 'muted-frame' })

const sampleRate = 48000
function wav(samples) {
  const buffer = Buffer.alloc(44 + samples.length * 2)
  buffer.write('RIFF', 0)
  buffer.writeUInt32LE(36 + samples.length * 2, 4)
  buffer.write('WAVE', 8)
  buffer.write('fmt ', 12)
  buffer.writeUInt32LE(16, 16)
  buffer.writeUInt16LE(1, 20)
  buffer.writeUInt16LE(1, 22)
  buffer.writeUInt32LE(sampleRate, 24)
  buffer.writeUInt32LE(sampleRate * 2, 28)
  buffer.writeUInt16LE(2, 32)
  buffer.writeUInt16LE(16, 34)
  buffer.write('data', 36)
  buffer.writeUInt32LE(samples.length * 2, 40)
  for (let i = 0; i < samples.length; i++) buffer.writeInt16LE(Math.max(-32767, Math.min(32767, Math.round(samples[i] * 32767))), 44 + i * 2)
  return buffer
}
function sound(name) {
  const ambient = name === 'ambient'
  const seconds = ambient ? 12 : ({ shuffle: 0.48, engine: 0.8, takeoff: 0.65, rise: 0.55, flyaway: 0.7, reel: 0.5, crowd: 0.6 }[name] ?? 0.28)
  const length = Math.floor(seconds * sampleRate)
  const samples = new Float32Array(length)
  let seed = [...name].reduce((value, char) => (value * 31 + char.charCodeAt(0)) >>> 0, 2166136261)
  let peak = 0
  for (let i = 0; i < length; i++) {
    const t = i / sampleRate
    const progress = i / length
    const envelope = ambient ? 1 : Math.min(1, t / 0.004) * Math.min(1, (seconds - t) / 0.06)
    seed = (Math.imul(seed, 1664525) + 1013904223) >>> 0
    const noise = (seed / 4294967296) * 2 - 1
    let value = 0
    if (ambient) {
      value = Math.sin(2 * Math.PI * 55 * t) * 0.12 + Math.sin(2 * Math.PI * 82.5 * t) * 0.055 + Math.sin(2 * Math.PI * 110 * t + Math.sin(2 * Math.PI * t / 12)) * 0.025
    } else if (['card', 'shuffle', 'fold', 'slide', 'reel'].includes(name)) {
      value = noise * Math.exp(-5 * progress) * 0.34 + Math.sin(2 * Math.PI * 180 * t) * Math.exp(-9 * progress) * 0.12
    } else if (['chip', 'coin', 'lucky', 'ball', 'bubble', 'mark'].includes(name)) {
      value = (Math.sin(2 * Math.PI * 1320 * t) * 0.26 + Math.sin(2 * Math.PI * 1980 * t) * 0.13) * Math.exp(-8 * progress)
    } else if (['drum', 'dice', 'shake', 'cannon', 'hit', 'sink', 'bomb'].includes(name)) {
      value = (Math.sin(2 * Math.PI * 82 * t) * 0.32 + noise * 0.12) * Math.exp(-7 * progress)
    } else if (['engine', 'takeoff', 'rise', 'flyaway', 'wheel'].includes(name)) {
      value = Math.sin(2 * Math.PI * (70 + progress * 90) * t) * 0.2 + Math.sin(2 * Math.PI * (140 + progress * 180) * t) * 0.07
    } else if (['win', 'lucky', 'result', 'reveal', 'goal', 'finish', 'bingo', 'triple'].includes(name)) {
      const chord = name === 'lose' ? [220, 174] : [523.25, 659.25, 783.99]
      value = chord.reduce((sum, frequency) => sum + Math.sin(2 * Math.PI * frequency * t), 0) * Math.exp(-4 * progress) * 0.12
    } else {
      const frequency = { countdown: 880, flip: 420, tie: 392, button: 1040, stop: 620, whistle: 1800, pitch: 260, reel: 240, select: 720, draw: 460, discard: 380, call: 540, bid: 600, drop: 500 }[name] ?? 440
      value = Math.sin(2 * Math.PI * frequency * t) * Math.exp(-7 * progress) * 0.25
    }
    samples[i] = value * envelope
    peak = Math.max(peak, Math.abs(samples[i]))
  }
  if (peak > 0) for (let i = 0; i < samples.length; i++) samples[i] = (samples[i] / peak) * 0.72
  return { buffer: wav(samples), seconds }
}
const soundNames = [...new Set([...recipe.audioPalette, 'card', 'chip', 'countdown', 'flip', 'result', 'win', 'lose', 'button'])].slice(0, 10)
for (const name of [...soundNames, 'ambient']) {
  const suffix = name === 'ambient' ? 'ambient_12s' : `${name}_sfx`
  const wavPath = path.join(dirs.audio, `${gameId}_${suffix}.wav`)
  const mp3Path = path.join(dirs.audio, `${gameId}_${suffix}.mp3`)
  const oggPath = path.join(dirs.audio, `${gameId}_${suffix}.ogg`)
  const { buffer, seconds } = sound(name)
  await writeFile(wavPath, buffer)
  await ffmpeg(['-i', wavPath, '-codec:a', 'libmp3lame', '-b:a', '192k', mp3Path])
  await ffmpeg(['-i', wavPath, '-codec:a', 'libvorbis', '-b:a', '128k', oggPath])
  const common = { durationSeconds: seconds, recipeId: `games.${gameId}.audioPalette`, variant: name }
  await register(`games/${gameId}/audio/${gameId}_${suffix}.wav`, 'audio-master', 0, 0, 3000000, { ...common, codec: 'pcm_s16le', sourceType: 'synthesized' })
  await register(`games/${gameId}/audio/${gameId}_${suffix}.mp3`, 'audio-export', 0, 0, 500000, { ...common, codec: 'mp3', sourceType: 'synthesized' })
  await register(`games/${gameId}/audio/${gameId}_${suffix}.ogg`, 'audio-export', 0, 0, 350000, { ...common, codec: 'vorbis', sourceType: 'synthesized' })
}

const fragmentDir = path.join(root, 'manifests/fragments')
await mkdir(fragmentDir, { recursive: true })
const fragmentPath = path.join(fragmentDir, `${gameId}.json`)
await writeFile(fragmentPath, JSON.stringify({ schemaVersion: '1.0.0', generatedAt: new Date().toISOString(), batchId: batch.batchId, assets: generated }, null, 2))
console.log(`game=${gameId} assets=${generated.length} motionBytes=${motionBytes} fragment=${fragmentPath}`)
