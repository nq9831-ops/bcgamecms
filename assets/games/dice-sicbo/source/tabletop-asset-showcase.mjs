import * as THREE from 'three'
import { RoundedBoxGeometry } from 'three/addons/geometries/RoundedBoxGeometry.js'
import { RoomEnvironment } from 'three/addons/environments/RoomEnvironment.js'
import { GLTFExporter } from 'three/addons/exporters/GLTFExporter.js'
import { TABLE_TOP_ASSETS, getTabletopBoardLayout } from './tabletop-asset-registry.mjs'
import { createTabletopAsset } from './tabletop-asset-factory.mjs'

function fitObject(object, maxWidth = 1.65, maxHeight = 1.45, maxDepth = 1.65) {
  const box = new THREE.Box3().setFromObject(object)
  const size = box.getSize(new THREE.Vector3())
  const scale = Math.min(maxWidth / size.x, maxHeight / size.y, maxDepth / size.z)
  object.scale.setScalar(scale)
  const scaledBox = new THREE.Box3().setFromObject(object)
  object.position.y += -scaledBox.min.y
  return scale
}

export function createTabletopShowcase(canvas, width = 3840, height = 2160) {
  const renderer = new THREE.WebGLRenderer({ canvas, antialias: true, alpha: true, preserveDrawingBuffer: true, powerPreference: 'high-performance' })
  renderer.setPixelRatio(1)
  renderer.setSize(width, height, false)
  renderer.outputColorSpace = THREE.SRGBColorSpace
  renderer.toneMapping = THREE.ACESFilmicToneMapping
  renderer.toneMappingExposure = 1.02
  renderer.shadowMap.enabled = true
  renderer.shadowMap.type = THREE.PCFSoftShadowMap
  const scene = new THREE.Scene()
  scene.background = new THREE.Color('#0b1018')
  const pmrem = new THREE.PMREMGenerator(renderer)
  const environment = pmrem.fromScene(new RoomEnvironment(), 0.035)
  scene.environment = environment.texture
  pmrem.dispose()

  const boardCamera = new THREE.OrthographicCamera(-19.5, 19.5, 11, -11, 0.1, 100)
  boardCamera.position.set(14, 21, 25)
  boardCamera.lookAt(0, 0, 0)
  const assetCamera = new THREE.OrthographicCamera(-1, 1, 1, -1, 0.01, 100)
  const stage = new THREE.Group()
  const display = new THREE.Group()
  scene.add(stage, display)

  const ground = new THREE.Mesh(new THREE.PlaneGeometry(90, 90), new THREE.MeshStandardMaterial({ color: '#090d14', roughness: 0.96 }))
  ground.rotation.x = -Math.PI / 2
  ground.position.y = -0.55
  ground.receiveShadow = true
  stage.add(ground)
  const board = new THREE.Mesh(new RoundedBoxGeometry(29.2, 0.42, 15.7, 5, 0.28), new THREE.MeshPhysicalMaterial({ color: '#111925', metalness: 0.28, roughness: 0.48, clearcoat: 0.18 }))
  board.position.y = -0.3
  board.receiveShadow = true
  stage.add(board)
  const inset = new THREE.Mesh(new RoundedBoxGeometry(28.5, 0.08, 15, 4, 0.2), new THREE.MeshStandardMaterial({ color: '#0c131d', roughness: 0.82 }))
  inset.position.y = -0.055
  inset.receiveShadow = true
  stage.add(inset)

  const hemisphere = new THREE.HemisphereLight('#b7d2ff', '#24150b', 1.25)
  scene.add(hemisphere)
  const key = new THREE.SpotLight('#ffe7bd', 190, 55, 0.56, 0.86, 1.35)
  key.position.set(-10, 22, 14)
  key.target.position.set(0, 0, 0)
  key.castShadow = true
  key.shadow.mapSize.set(4096, 4096)
  key.shadow.bias = -0.0002
  key.shadow.normalBias = 0.025
  scene.add(key, key.target)
  const fill = new THREE.DirectionalLight('#8fb7ff', 1.4)
  fill.position.set(12, 10, -8)
  scene.add(fill)
  const rim = new THREE.PointLight('#ff6a47', 36, 35, 1.6)
  rim.position.set(-12, 7, -9)
  scene.add(rim)

  const pedestalMaterial = new THREE.MeshStandardMaterial({ color: '#172131', metalness: 0.35, roughness: 0.5 })
  const cellSize = 2.28
  const layout = getTabletopBoardLayout()
  const assets = new Map()
  for (const definition of TABLE_TOP_ASSETS) {
    const object = createTabletopAsset(definition, renderer)
    object.name = definition.id
    object.userData.definition = definition
    display.add(object)
    assets.set(definition.id, object)
  }

  const heroPositions = {
    'dice-cup': [0, 0.14, -0.45],
    'dice-ivory': [-1.55, 0.68, 1.15],
    'dice-onyx': [0, 0.68, 1.7],
    'dice-jade': [1.55, 0.68, 1.15],
  }
  const heroStage = new THREE.Mesh(new THREE.CylinderGeometry(3.55, 3.7, 0.24, 96), new THREE.MeshPhysicalMaterial({ color: '#123c32', roughness: 0.72, metalness: 0.08, clearcoat: 0.12 }))
  heroStage.position.set(0, 0.02, 0.35)
  heroStage.receiveShadow = true
  stage.add(heroStage)
  for (const id of layout.heroIds) {
    const object = assets.get(id)
    object.position.set(...heroPositions[id])
    if (id === 'dice-cup') object.scale.setScalar(0.92)
    else object.scale.setScalar(0.9)
  }

  const nonHero = TABLE_TOP_ASSETS.filter((definition) => !layout.heroIds.includes(definition.id))
  nonHero.forEach((definition, index) => {
    const cell = layout.cells[index]
    const x = (cell.col - 5.5) * cellSize
    const z = (cell.row - 2.5) * cellSize
    const pedestal = new THREE.Mesh(new THREE.CylinderGeometry(0.88, 0.94, 0.12, 48), pedestalMaterial)
    pedestal.position.set(x, 0.035, z)
    pedestal.receiveShadow = true
    stage.add(pedestal)
    const object = assets.get(definition.id)
    fitObject(object)
    object.position.x = x
    object.position.z = z
    object.position.y += 0.11
  })

  const shadowPlane = new THREE.Mesh(new THREE.PlaneGeometry(20, 20), new THREE.ShadowMaterial({ color: '#000000', opacity: 0.28, transparent: true }))
  shadowPlane.rotation.x = -Math.PI / 2
  shadowPlane.visible = false
  scene.add(shadowPlane)

  function renderBoard() {
    stage.visible = true
    shadowPlane.visible = false
    for (const object of assets.values()) object.visible = true
    scene.background = new THREE.Color('#0b1018')
    renderer.setClearColor('#0b1018', 1)
    renderer.render(scene, boardCamera)
  }

  function renderAsset(id) {
    const source = assets.get(id)
    if (!source) throw new Error(`unknown asset: ${id}`)
    stage.visible = false
    for (const object of assets.values()) object.visible = false
    const clone = source.clone(true)
    clone.visible = true
    clone.position.set(0, 0, 0)
    clone.rotation.set(0, 0, 0)
    clone.scale.setScalar(1)
    const box = new THREE.Box3().setFromObject(clone)
    const center = box.getCenter(new THREE.Vector3())
    const size = box.getSize(new THREE.Vector3())
    clone.position.sub(center)
    display.add(clone)
    const radius = Math.max(size.x, size.y, size.z) * 0.72
    assetCamera.left = -radius * 1.25
    assetCamera.right = radius * 1.25
    assetCamera.top = radius * 1.25
    assetCamera.bottom = -radius * 1.25
    assetCamera.near = 0.01
    assetCamera.far = radius * 30
    assetCamera.position.set(radius * 3.2, radius * 4.2, radius * 5)
    assetCamera.lookAt(0, 0, 0)
    assetCamera.updateProjectionMatrix()
    shadowPlane.position.set(0, box.min.y - center.y - 0.03, 0)
    shadowPlane.scale.setScalar(radius * 2.5)
    shadowPlane.visible = true
    scene.background = null
    renderer.setClearColor(0x000000, 0)
    renderer.render(scene, assetCamera)
    display.remove(clone)
  }

  async function exportAssetGlb(id) {
    const source = assets.get(id)
    if (!source) throw new Error(`unknown asset: ${id}`)
    const clone = source.clone(true)
    clone.visible = true
    clone.position.set(0, 0, 0)
    clone.rotation.set(0, 0, 0)
    clone.scale.setScalar(1)
    const exporter = new GLTFExporter()
    return exporter.parseAsync(clone, { binary: true, onlyVisible: true })
  }

  function resize(nextWidth, nextHeight) {
    renderer.setSize(nextWidth, nextHeight, false)
  }

  renderBoard()
  return { renderer, scene, assets, resize, renderBoard, renderAsset, exportAssetGlb, webglVersion: renderer.capabilities.isWebGL2 ? 'WebGL2' : 'WebGL1' }
}
