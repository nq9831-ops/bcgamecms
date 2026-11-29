export const SICBO_DURATION_MS = 5000

const clamp = (value, min = 0, max = 1) => Math.min(max, Math.max(min, value))
const lerp = (from, to, amount) => from + (to - from) * amount
const easeInOut = (value) => value < 0.5 ? 4 * value ** 3 : 1 - ((-2 * value + 2) ** 3) / 2
const easeOut = (value) => 1 - (1 - value) ** 3

export function getSicboSceneState(timeMs) {
  const time = ((timeMs % SICBO_DURATION_MS) + SICBO_DURATION_MS) % SICBO_DURATION_MS
  const cupLift = time < 1800 ? 0 : time < 2500 ? easeOut((time - 1800) / 700) : time < 3500 ? 1 : time < 4600 ? 1 - easeInOut((time - 3500) / 1100) : 0
  const diceVisibility = time < 2000 ? 0 : time < 2400 ? easeOut((time - 2000) / 400) : time < 4400 ? 1 : 1 - easeInOut((time - 4400) / 600)
  const shakeEnvelope = time < 300 || time > 1800 ? 0 : Math.sin(((time - 300) / 1500) * Math.PI)
  const cupX = Math.sin(time * 0.045) * 34 * shakeEnvelope
  const cupRotation = Math.sin(time * 0.032) * 0.055 * shakeEnvelope
  const reveal = easeOut(clamp((time - 2050) / 750))
  const reset = easeInOut(clamp((time - 4400) / 600))
  const starts = [[600, 430], [642, 438], [684, 430]]
  const finals = [[510, 500], [640, 462], [770, 500]]
  const rotations = [-0.22, 0.14, -0.1]
  const dice = starts.map((start, index) => {
    const revealed = [lerp(start[0], finals[index][0], reveal), lerp(start[1], finals[index][1], reveal)]
    return {
      x: lerp(revealed[0], start[0], reset),
      y: lerp(revealed[1], start[1], reset),
      rotation: lerp(rotations[index] * reveal, 0, reset),
      scale: 1,
    }
  })
  return {
    time,
    phase: time < 1800 ? 'shake' : time < 2500 ? 'lift' : time < 3500 ? 'reveal' : time < 4600 ? 'return' : 'settle',
    cupX,
    cupY: -cupLift * 210,
    cupRotation,
    cupLift,
    diceVisibility,
    dice,
    cameraZoom: 1 + Math.sin((time / SICBO_DURATION_MS) * Math.PI * 2) * 0.012,
  }
}

function roundedRect(context, x, y, width, height, radius) {
  const r = Math.min(radius, width / 2, height / 2)
  context.beginPath()
  context.moveTo(x + r, y)
  context.arcTo(x + width, y, x + width, y + height, r)
  context.arcTo(x + width, y + height, x, y + height, r)
  context.arcTo(x, y + height, x, y, r)
  context.arcTo(x, y, x + width, y, r)
  context.closePath()
}

function drawBackground(context, state) {
  const background = context.createLinearGradient(0, 0, 1280, 720)
  background.addColorStop(0, '#050912')
  background.addColorStop(0.55, '#091323')
  background.addColorStop(1, '#04070D')
  context.fillStyle = background
  context.fillRect(0, 0, 1280, 720)

  const blueGlow = context.createRadialGradient(1040, 170, 20, 1040, 170, 520)
  blueGlow.addColorStop(0, 'rgba(10,132,255,.24)')
  blueGlow.addColorStop(1, 'rgba(10,132,255,0)')
  context.fillStyle = blueGlow
  context.fillRect(0, 0, 1280, 720)
  const redGlow = context.createRadialGradient(180, 580, 20, 180, 580, 480)
  redGlow.addColorStop(0, 'rgba(255,69,58,.17)')
  redGlow.addColorStop(1, 'rgba(255,69,58,0)')
  context.fillStyle = redGlow
  context.fillRect(0, 0, 1280, 720)

  context.save()
  context.globalAlpha = 0.32
  for (let index = 0; index < 26; index++) {
    const x = (index * 173 + 91) % 1280
    const y = (index * 97 + 47) % 720
    const radius = 1.5 + (index % 3)
    context.beginPath()
    context.arc(x, y + Math.sin(state.time * 0.0015 + index) * 8, radius, 0, Math.PI * 2)
    context.fillStyle = index % 2 ? '#FFD60A' : '#0A84FF'
    context.fill()
  }
  context.restore()
}

function drawTable(context, state) {
  context.save()
  context.shadowColor = 'rgba(0,0,0,.65)'
  context.shadowBlur = 48
  context.shadowOffsetY = 28
  const table = context.createLinearGradient(150, 120, 1100, 640)
  table.addColorStop(0, '#123B35')
  table.addColorStop(0.5, '#0C2A2A')
  table.addColorStop(1, '#071722')
  context.fillStyle = table
  roundedRect(context, 104, 116, 1072, 514, 118)
  context.fill()
  context.restore()

  context.save()
  roundedRect(context, 104, 116, 1072, 514, 118)
  context.clip()
  const zones = [
    { points: [[104, 116], [520, 116], [450, 630], [104, 630]], color: '#FF453A' },
    { points: [[760, 116], [1176, 116], [1176, 630], [830, 630]], color: '#0A84FF' },
    { points: [[520, 116], [760, 116], [830, 630], [450, 630]], color: '#FFD60A' },
  ]
  for (const zone of zones) {
    context.beginPath()
    context.moveTo(...zone.points[0])
    for (const point of zone.points.slice(1)) context.lineTo(...point)
    context.closePath()
    context.fillStyle = zone.color
    context.globalAlpha = 0.09 + Math.sin(state.time * 0.002) * 0.006
    context.fill()
    context.globalAlpha = 0.28
    context.strokeStyle = zone.color
    context.lineWidth = 2
    context.stroke()
  }
  context.globalAlpha = 1
  const felt = context.createRadialGradient(640, 390, 40, 640, 390, 330)
  felt.addColorStop(0, 'rgba(48,209,88,.13)')
  felt.addColorStop(0.65, 'rgba(8,13,24,.12)')
  felt.addColorStop(1, 'rgba(8,13,24,0)')
  context.fillStyle = felt
  context.fillRect(104, 116, 1072, 514)
  context.restore()

  context.save()
  roundedRect(context, 104, 116, 1072, 514, 118)
  context.strokeStyle = 'rgba(245,247,250,.16)'
  context.lineWidth = 3
  context.stroke()
  roundedRect(context, 126, 138, 1028, 470, 96)
  context.strokeStyle = 'rgba(245,247,250,.05)'
  context.lineWidth = 1
  context.stroke()
  context.restore()
}

function drawDie(context, die, index, visibility) {
  if (visibility <= 0) return
  const values = [2, 3, 4]
  const pipMap = {
    2: [[-24, -24], [24, 24]],
    3: [[-24, -24], [0, 0], [24, 24]],
    4: [[-24, -24], [24, -24], [-24, 24], [24, 24]],
  }
  context.save()
  context.globalAlpha = visibility
  context.translate(die.x, die.y)
  context.rotate(die.rotation)
  context.scale(die.scale, die.scale)
  context.shadowColor = 'rgba(0,0,0,.48)'
  context.shadowBlur = 22
  context.shadowOffsetY = 12
  const face = context.createLinearGradient(-42, -42, 42, 42)
  face.addColorStop(0, '#FFFDF4')
  face.addColorStop(0.55, '#E9E5D8')
  face.addColorStop(1, '#B9B4A6')
  context.fillStyle = face
  roundedRect(context, -43, -43, 86, 86, 17)
  context.fill()
  context.shadowColor = 'transparent'
  context.strokeStyle = 'rgba(255,255,255,.72)'
  context.lineWidth = 2
  roundedRect(context, -39, -39, 78, 78, 14)
  context.stroke()
  context.fillStyle = index === 1 ? '#0A84FF' : '#1C1C1E'
  for (const [x, y] of pipMap[values[index]]) {
    context.beginPath()
    context.arc(x, y, 7.2, 0, Math.PI * 2)
    context.fill()
  }
  context.restore()
}

function drawCup(context, state) {
  context.save()
  context.translate(640 + state.cupX, 360 + state.cupY)
  context.rotate(state.cupRotation)
  context.shadowColor = 'rgba(0,0,0,.55)'
  context.shadowBlur = 34
  context.shadowOffsetY = 20
  const gold = context.createLinearGradient(-130, -130, 130, 110)
  gold.addColorStop(0, '#FFF0A6')
  gold.addColorStop(0.2, '#D6A93B')
  gold.addColorStop(0.52, '#8A5B12')
  gold.addColorStop(0.78, '#E7BD52')
  gold.addColorStop(1, '#5E3A0B')
  context.beginPath()
  context.moveTo(-52, -116)
  context.bezierCurveTo(-94, -104, -122, -54, -128, 48)
  context.lineTo(-128, 88)
  context.bezierCurveTo(-72, 108, 72, 108, 128, 88)
  context.lineTo(128, 48)
  context.bezierCurveTo(122, -54, 94, -104, 52, -116)
  context.closePath()
  context.fillStyle = gold
  context.fill()
  context.shadowColor = 'transparent'

  context.fillStyle = gold
  roundedRect(context, -24, -154, 48, 42, 14)
  context.fill()
  context.beginPath()
  context.ellipse(0, -151, 24, 8, 0, 0, Math.PI * 2)
  context.fillStyle = '#FFF0A6'
  context.fill()

  context.beginPath()
  context.ellipse(0, 88, 128, 30, 0, 0, Math.PI * 2)
  context.fillStyle = '#160D04'
  context.fill()
  context.strokeStyle = '#FFE28A'
  context.lineWidth = 8
  context.stroke()
  context.beginPath()
  context.ellipse(0, 90, 105, 19, 0, 0, Math.PI * 2)
  context.strokeStyle = 'rgba(70,40,4,.8)'
  context.lineWidth = 4
  context.stroke()

  context.beginPath()
  context.moveTo(-119, 38)
  context.bezierCurveTo(-62, 56, 62, 56, 119, 38)
  context.strokeStyle = 'rgba(255,235,150,.5)'
  context.lineWidth = 5
  context.stroke()
  context.beginPath()
  context.moveTo(-124, 66)
  context.bezierCurveTo(-64, 82, 64, 82, 124, 66)
  context.strokeStyle = 'rgba(70,40,4,.45)'
  context.lineWidth = 4
  context.stroke()
  context.restore()
}

function drawVignette(context) {
  const vignette = context.createRadialGradient(640, 360, 250, 640, 360, 760)
  vignette.addColorStop(0, 'rgba(0,0,0,0)')
  vignette.addColorStop(1, 'rgba(0,0,0,.68)')
  context.fillStyle = vignette
  context.fillRect(0, 0, 1280, 720)
}

export function drawSicboFrame(context, timeMs, width = 1280, height = 720) {
  const state = getSicboSceneState(timeMs)
  context.save()
  context.clearRect(0, 0, width, height)
  context.scale(width / 1280, height / 720)
  drawBackground(context, state)
  context.save()
  context.translate(640, 360)
  context.scale(state.cameraZoom, state.cameraZoom)
  context.translate(-640, -360)
  drawTable(context, state)
  if (state.diceVisibility > 0) {
    context.save()
    context.globalAlpha = state.diceVisibility * 0.32
    context.strokeStyle = '#30D158'
    context.lineWidth = 3
    context.beginPath()
    context.ellipse(640, 520, 250 - state.cupLift * 30, 58, 0, 0, Math.PI * 2)
    context.stroke()
    context.restore()
  }
  state.dice.forEach((die, index) => drawDie(context, die, index, state.diceVisibility))
  drawCup(context, state)
  context.restore()
  drawVignette(context)
  context.restore()
}
