import * as THREE from 'three'
import { RoundedBoxGeometry } from 'three/addons/geometries/RoundedBoxGeometry.js'
import { RoomEnvironment } from 'three/addons/environments/RoomEnvironment.js'
import { getSicboThreeSceneState } from './dice-sicbo-three-state.mjs'

function seededRandom(seed) {
  let value = seed >>> 0
  return () => {
    value = (Math.imul(value, 1664525) + 1013904223) >>> 0
    return value / 4294967296
  }
}

export function feltTexture(renderer) {
  const canvas = document.createElement('canvas')
  canvas.width = 512
  canvas.height = 512
  const context = canvas.getContext('2d')
  const random = seededRandom(4107)
  context.fillStyle = '#123c32'
  context.fillRect(0, 0, 512, 512)
  for (let index = 0; index < 42000; index++) {
    const shade = Math.floor(20 + random() * 35)
    context.fillStyle = `rgba(${shade},${shade + 35},${shade + 20},${0.08 + random() * 0.14})`
    context.fillRect(random() * 512, random() * 512, 1 + random() * 1.4, 1 + random() * 1.4)
  }
  for (let index = 0; index < 1400; index++) {
    const x = random() * 512
    const y = random() * 512
    context.strokeStyle = `rgba(190,220,200,${0.02 + random() * 0.035})`
    context.lineWidth = 0.5
    context.beginPath()
    context.moveTo(x, y)
    context.lineTo(x + random() * 7 - 3.5, y + random() * 3 - 1.5)
    context.stroke()
  }
  const texture = new THREE.CanvasTexture(canvas)
  texture.colorSpace = THREE.SRGBColorSpace
  texture.wrapS = texture.wrapT = THREE.RepeatWrapping
  texture.repeat.set(5, 3)
  texture.anisotropy = Math.min(8, renderer.capabilities.getMaxAnisotropy())
  return texture
}

export function woodTexture(renderer) {
  const canvas = document.createElement('canvas')
  canvas.width = 512
  canvas.height = 128
  const context = canvas.getContext('2d')
  const random = seededRandom(991)
  const gradient = context.createLinearGradient(0, 0, 0, 128)
  gradient.addColorStop(0, '#2a160d')
  gradient.addColorStop(0.5, '#5a321b')
  gradient.addColorStop(1, '#1c0f09')
  context.fillStyle = gradient
  context.fillRect(0, 0, 512, 128)
  for (let index = 0; index < 180; index++) {
    const y = random() * 128
    context.strokeStyle = `rgba(${80 + random() * 50},${40 + random() * 25},${15 + random() * 15},${0.08 + random() * 0.16})`
    context.lineWidth = 0.5 + random()
    context.beginPath()
    context.moveTo(0, y)
    context.bezierCurveTo(140, y + random() * 12 - 6, 360, y + random() * 12 - 6, 512, y + random() * 8 - 4)
    context.stroke()
  }
  const texture = new THREE.CanvasTexture(canvas)
  texture.colorSpace = THREE.SRGBColorSpace
  texture.wrapS = texture.wrapT = THREE.RepeatWrapping
  texture.repeat.set(3, 1)
  texture.anisotropy = Math.min(8, renderer.capabilities.getMaxAnisotropy())
  return texture
}

export function metalRoughness(renderer) {
  const canvas = document.createElement('canvas')
  canvas.width = 256
  canvas.height = 256
  const context = canvas.getContext('2d')
  const random = seededRandom(7331)
  context.fillStyle = '#9a9a9a'
  context.fillRect(0, 0, 256, 256)
  for (let index = 0; index < 900; index++) {
    const shade = Math.floor(90 + random() * 90)
    context.strokeStyle = `rgba(${shade},${shade},${shade},${0.05 + random() * 0.12})`
    context.lineWidth = 0.5
    const y = random() * 256
    context.beginPath()
    context.moveTo(random() * 80, y)
    context.lineTo(180 + random() * 76, y + random() * 2 - 1)
    context.stroke()
  }
  const texture = new THREE.CanvasTexture(canvas)
  texture.wrapS = texture.wrapT = THREE.RepeatWrapping
  texture.repeat.set(2, 2)
  texture.anisotropy = Math.min(8, renderer.capabilities.getMaxAnisotropy())
  return texture
}

function addFacePips(group, value, position, rotation) {
  const face = new THREE.Group()
  face.position.set(...position)
  face.rotation.set(...rotation)
  const patterns = {
    1: [[0, 0]],
    2: [[-0.23, 0.23], [0.23, -0.23]],
    3: [[-0.23, 0.23], [0, 0], [0.23, -0.23]],
    4: [[-0.23, 0.23], [0.23, 0.23], [-0.23, -0.23], [0.23, -0.23]],
    5: [[-0.23, 0.23], [0.23, 0.23], [0, 0], [-0.23, -0.23], [0.23, -0.23]],
    6: [[-0.23, 0.25], [0.23, 0.25], [-0.23, 0], [0.23, 0], [-0.23, -0.25], [0.23, -0.25]],
  }
  const pipMaterial = new THREE.MeshStandardMaterial({ color: '#171717', roughness: 0.38, metalness: 0.05 })
  const rimMaterial = new THREE.MeshStandardMaterial({ color: '#9c9588', roughness: 0.58 })
  for (const [x, y] of patterns[value]) {
    const rim = new THREE.Mesh(new THREE.CircleGeometry(0.086, 18), rimMaterial)
    rim.position.set(x, y, 0.528)
    const pip = new THREE.Mesh(new THREE.CircleGeometry(0.074, 18), pipMaterial)
    pip.position.set(x, y, 0.531)
    face.add(rim, pip)
  }
  group.add(face)
}

export function createDie() {
  const group = new THREE.Group()
  const body = new THREE.Mesh(
    new RoundedBoxGeometry(1.06, 1.06, 1.06, 5, 0.13),
    new THREE.MeshPhysicalMaterial({ color: '#f4efe2', roughness: 0.3, metalness: 0, clearcoat: 0.28, clearcoatRoughness: 0.32 }),
  )
  body.castShadow = true
  body.receiveShadow = true
  group.add(body)
  addFacePips(group, 1, [0, 0.532, 0], [-Math.PI / 2, 0, 0])
  addFacePips(group, 6, [0, -0.532, 0], [Math.PI / 2, 0, 0])
  addFacePips(group, 2, [0, 0, 0.532], [0, 0, 0])
  addFacePips(group, 5, [0, 0, -0.532], [0, Math.PI, 0])
  addFacePips(group, 3, [0.532, 0, 0], [0, Math.PI / 2, 0])
  addFacePips(group, 4, [-0.532, 0, 0], [0, -Math.PI / 2, 0])
  return group
}

export function createCup(roughness) {
  const group = new THREE.Group()
  const profile = [
    [1.43, 0.02], [1.46, 0.1], [1.43, 0.24], [1.34, 0.48], [1.2, 0.82], [1.02, 1.18],
    [0.82, 1.52], [0.64, 1.82], [0.5, 2.02], [0.38, 2.12], [0, 2.14],
  ].map(([radius, height]) => new THREE.Vector2(radius, height))
  const gold = new THREE.MeshPhysicalMaterial({
    color: '#d9a93c', metalness: 1, roughness: 0.23, roughnessMap: roughness, clearcoat: 0.5, clearcoatRoughness: 0.18, envMapIntensity: 1.55, side: THREE.DoubleSide,
  })
  const body = new THREE.Mesh(new THREE.LatheGeometry(profile, 96), gold)
  body.castShadow = true
  body.receiveShadow = true
  group.add(body)
  const inner = new THREE.Mesh(
    new THREE.LatheGeometry(profile.map((point) => new THREE.Vector2(point.x * 0.965, point.y + 0.015)), 96),
    new THREE.MeshStandardMaterial({ color: '#2b1907', metalness: 0.85, roughness: 0.38, side: THREE.BackSide }),
  )
  group.add(inner)
  const rim = new THREE.Mesh(new THREE.TorusGeometry(1.43, 0.065, 14, 96), gold)
  rim.rotation.x = Math.PI / 2
  rim.position.y = 0.055
  rim.castShadow = true
  group.add(rim)
  const knobBase = new THREE.Mesh(new THREE.CylinderGeometry(0.17, 0.23, 0.24, 32), gold)
  knobBase.position.y = 2.19
  knobBase.castShadow = true
  group.add(knobBase)
  const knob = new THREE.Mesh(new THREE.SphereGeometry(0.19, 28, 18), gold)
  knob.scale.y = 0.62
  knob.position.y = 2.34
  knob.castShadow = true
  group.add(knob)
  return group
}

function addZone(scene, points, color) {
  const shape = new THREE.Shape()
  shape.moveTo(points[0][0], points[0][1])
  for (const point of points.slice(1)) shape.lineTo(point[0], point[1])
  shape.closePath()
  const mesh = new THREE.Mesh(
    new THREE.ShapeGeometry(shape),
    new THREE.MeshStandardMaterial({ color, transparent: true, opacity: 0.075, roughness: 0.95, depthWrite: false, polygonOffset: true, polygonOffsetFactor: -1 }),
  )
  mesh.rotation.x = -Math.PI / 2
  mesh.position.y = 0.095
  mesh.receiveShadow = true
  scene.add(mesh)
}

export function createSicboScene(canvas, width = 1280, height = 720) {
  const renderer = new THREE.WebGLRenderer({ canvas, antialias: true, alpha: false, preserveDrawingBuffer: true, powerPreference: 'high-performance' })
  renderer.setPixelRatio(1)
  renderer.setSize(width, height, false)
  renderer.outputColorSpace = THREE.SRGBColorSpace
  renderer.toneMapping = THREE.ACESFilmicToneMapping
  renderer.toneMappingExposure = 1.08
  renderer.shadowMap.enabled = true
  renderer.shadowMap.type = THREE.PCFSoftShadowMap
  const scene = new THREE.Scene()
  scene.background = new THREE.Color('#05080e')
  scene.fog = new THREE.FogExp2('#05080e', 0.025)
  const camera = new THREE.PerspectiveCamera(34, width / height, 0.1, 80)
  const pmrem = new THREE.PMREMGenerator(renderer)
  const environment = pmrem.fromScene(new RoomEnvironment(), 0.04)
  scene.environment = environment.texture
  pmrem.dispose()

  const ground = new THREE.Mesh(new THREE.PlaneGeometry(80, 80), new THREE.MeshStandardMaterial({ color: '#070a10', roughness: 0.92 }))
  ground.rotation.x = -Math.PI / 2
  ground.position.y = -0.62
  ground.receiveShadow = true
  scene.add(ground)
  const table = new THREE.Mesh(
    new RoundedBoxGeometry(14, 0.58, 8, 5, 0.2),
    new THREE.MeshPhysicalMaterial({ map: woodTexture(renderer), color: '#6b3d21', roughness: 0.42, clearcoat: 0.32, clearcoatRoughness: 0.3 }),
  )
  table.position.y = -0.3
  table.castShadow = true
  table.receiveShadow = true
  scene.add(table)
  const felt = new THREE.Mesh(
    new RoundedBoxGeometry(13.55, 0.14, 7.55, 5, 0.16),
    new THREE.MeshStandardMaterial({ map: feltTexture(renderer), color: '#8aa89b', roughness: 0.98 }),
  )
  felt.position.y = 0.015
  felt.receiveShadow = true
  scene.add(felt)
  addZone(scene, [[-6.55, -3.65], [-0.2, -3.65], [-0.65, 3.65], [-6.55, 3.65]], '#ff453a')
  addZone(scene, [[0.2, -3.65], [6.55, -3.65], [6.55, 3.65], [0.65, 3.65]], '#0a84ff')
  addZone(scene, [[-0.2, -3.65], [0.2, -3.65], [0.65, 3.65], [-0.65, 3.65]], '#ffd60a')

  const hemisphere = new THREE.HemisphereLight('#8fb7ff', '#2b160b', 1.15)
  scene.add(hemisphere)
  const key = new THREE.SpotLight('#ffe3ad', 150, 35, 0.5, 0.82, 1.4)
  key.position.set(-4.5, 9, 6)
  key.target.position.set(0, 0, 0)
  key.castShadow = true
  key.shadow.mapSize.set(2048, 2048)
  key.shadow.bias = -0.00025
  key.shadow.normalBias = 0.025
  scene.add(key, key.target)
  const coolRim = new THREE.PointLight('#4b8dff', 42, 22, 1.6)
  coolRim.position.set(5, 4.5, -4)
  scene.add(coolRim)
  const warmRim = new THREE.PointLight('#ff5a3d', 28, 18, 1.7)
  warmRim.position.set(-5, 3, -4)
  scene.add(warmRim)

  const roughness = metalRoughness(renderer)
  const cup = createCup(roughness)
  scene.add(cup)
  const dice = [createDie(), createDie(), createDie()]
  for (const die of dice) scene.add(die)

  const random = seededRandom(20261129)
  const dustPositions = new Float32Array(90 * 3)
  for (let index = 0; index < 90; index++) {
    dustPositions[index * 3] = (random() - 0.5) * 15
    dustPositions[index * 3 + 1] = 0.5 + random() * 7
    dustPositions[index * 3 + 2] = (random() - 0.5) * 9
  }
  const dustGeometry = new THREE.BufferGeometry()
  dustGeometry.setAttribute('position', new THREE.BufferAttribute(dustPositions, 3))
  const dust = new THREE.Points(dustGeometry, new THREE.PointsMaterial({ color: '#ffe6ad', size: 0.018, transparent: true, opacity: 0.28, depthWrite: false }))
  scene.add(dust)

  function render(timeMs) {
    const state = getSicboThreeSceneState(timeMs)
    cup.position.fromArray(state.cup.position)
    cup.rotation.set(...state.cup.rotation)
    state.dice.forEach((dieState, index) => {
      const die = dice[index]
      die.visible = dieState.visibility > 0.01
      die.position.fromArray(dieState.position)
      die.rotation.set(...dieState.rotation)
    })
    camera.position.fromArray(state.camera.position)
    camera.lookAt(...state.camera.target)
    dust.rotation.y = state.time * 0.00002
    renderer.render(scene, camera)
  }
  const dieStats = dice.map((die) => {
    let torusCount = 0
    let circleCount = 0
    die.traverse((object) => {
      if (object.geometry?.type === 'TorusGeometry') torusCount++
      if (object.geometry?.type === 'CircleGeometry') circleCount++
    })
    return { torusCount, circleCount }
  })
  return { render, renderer, scene, camera, dice, dieStats, webglVersion: renderer.capabilities.isWebGL2 ? 'WebGL2' : 'WebGL1' }
}
