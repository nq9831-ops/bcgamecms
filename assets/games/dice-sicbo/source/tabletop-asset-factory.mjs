import * as THREE from 'three'
import { RoundedBoxGeometry } from 'three/addons/geometries/RoundedBoxGeometry.js'
import { createCup, createDie, feltTexture, woodTexture, metalRoughness } from './dice-sicbo-three-scene.mjs'

const materials = {
  gold: new THREE.MeshPhysicalMaterial({ color: '#d9a93c', metalness: 1, roughness: 0.22, clearcoat: 0.45, envMapIntensity: 1.5 }),
  darkMetal: new THREE.MeshStandardMaterial({ color: '#1c2430', metalness: 0.82, roughness: 0.3 }),
  ivory: new THREE.MeshPhysicalMaterial({ color: '#f4efe2', roughness: 0.3, clearcoat: 0.25 }),
  resin: new THREE.MeshPhysicalMaterial({ color: '#0a84ff', roughness: 0.26, clearcoat: 0.65, clearcoatRoughness: 0.2 }),
  ceramic: new THREE.MeshPhysicalMaterial({ color: '#f5f7fa', roughness: 0.24, clearcoat: 0.5 }),
  card: new THREE.MeshStandardMaterial({ color: '#f4efe2', roughness: 0.62 }),
  leather: new THREE.MeshStandardMaterial({ color: '#123c32', roughness: 0.88 }),
  glass: new THREE.MeshPhysicalMaterial({ color: '#9fc7d8', roughness: 0.24, metalness: 0.05, transmission: 0.12, transparent: true, opacity: 0.82, thickness: 0.18 }),
}

function mesh(geometry, material, position = [0, 0, 0]) {
  const object = new THREE.Mesh(geometry, material)
  object.position.set(...position)
  object.castShadow = true
  object.receiveShadow = true
  return object
}

function rounded(width, height, depth, radius, material, position = [0, 0, 0]) {
  return mesh(new RoundedBoxGeometry(width, height, depth, 4, radius), material, position)
}

function cylinder(radius, height, material, position = [0, 0, 0], segments = 48) {
  return mesh(new THREE.CylinderGeometry(radius, radius, height, segments), material, position)
}

function suitShape(suit) {
  const shape = new THREE.Shape()
  if (suit === 'heart') {
    shape.moveTo(0, -0.42)
    shape.bezierCurveTo(-0.7, 0.05, -0.42, 0.62, 0, 0.28)
    shape.bezierCurveTo(0.42, 0.62, 0.7, 0.05, 0, -0.42)
  } else if (suit === 'diamond') {
    shape.moveTo(0, 0.55); shape.lineTo(0.38, 0); shape.lineTo(0, -0.55); shape.lineTo(-0.38, 0)
  } else if (suit === 'spade') {
    shape.moveTo(0, -0.5); shape.bezierCurveTo(-0.18, -0.18, -0.62, 0.12, -0.42, 0.42); shape.bezierCurveTo(-0.22, 0.68, 0, 0.48, 0, 0.3); shape.bezierCurveTo(0, 0.48, 0.22, 0.68, 0.42, 0.42); shape.bezierCurveTo(0.62, 0.12, 0.18, -0.18, 0, -0.5)
  } else {
    shape.absarc(0, 0.26, 0.22, 0, Math.PI * 2)
    shape.absarc(-0.24, 0.02, 0.24, 0, Math.PI * 2)
    shape.absarc(0.24, 0.02, 0.24, 0, Math.PI * 2)
    shape.moveTo(0, -0.08); shape.lineTo(-0.16, -0.48); shape.lineTo(0.16, -0.48)
  }
  shape.closePath()
  return shape
}

function createChip(color) {
  const group = new THREE.Group()
  const material = new THREE.MeshPhysicalMaterial({ color, roughness: 0.28, clearcoat: 0.55, metalness: 0.08 })
  group.add(cylinder(0.56, 0.16, material))
  group.add(cylinder(0.43, 0.172, materials.darkMetal))
  group.add(cylinder(0.34, 0.18, material))
  for (let index = 0; index < 8; index++) {
    const angle = (index / 8) * Math.PI * 2
    const inlay = rounded(0.12, 0.025, 0.22, 0.025, materials.ivory, [Math.sin(angle) * 0.49, 0.095, Math.cos(angle) * 0.49])
    inlay.rotation.y = angle
    group.add(inlay)
  }
  return group
}

function createCard(suit) {
  const group = new THREE.Group()
  group.add(rounded(1.22, 0.08, 1.78, 0.08, materials.card))
  const suitMaterial = new THREE.MeshStandardMaterial({ color: suit === 'heart' || suit === 'diamond' ? '#ff453a' : '#111827', roughness: 0.48 })
  const symbol = mesh(new THREE.ExtrudeGeometry(suitShape(suit), { depth: 0.018, bevelEnabled: true, bevelSize: 0.012, bevelThickness: 0.008, bevelSegments: 2 }), suitMaterial, [0, 0.055, 0])
  symbol.rotation.x = -Math.PI / 2
  group.add(symbol)
  return group
}

function createScoreboard() {
  const group = new THREE.Group()
  group.add(rounded(2.5, 0.32, 1.5, 0.16, materials.darkMetal))
  group.add(rounded(2.22, 0.05, 1.22, 0.1, new THREE.MeshStandardMaterial({ color: '#07130f', roughness: 0.18, metalness: 0.25 }), [0, 0.185, 0]))
  const glow = new THREE.MeshStandardMaterial({ color: '#30d158', emissive: '#30d158', emissiveIntensity: 1.4, roughness: 0.3 })
  for (let row = 0; row < 3; row++) {
    for (let col = 0; col < 5; col++) {
      if ((row + col) % 3 === 0) continue
      group.add(rounded(0.22 + (col % 2) * 0.12, 0.025, 0.08, 0.025, glow, [-0.72 + col * 0.36, 0.222, -0.32 + row * 0.32]))
    }
  }
  return group
}

function createTurnIndicator() {
  const group = new THREE.Group()
  group.add(cylinder(0.72, 0.18, materials.darkMetal))
  group.add(cylinder(0.58, 0.2, materials.gold))
  const ring = mesh(new THREE.TorusGeometry(0.43, 0.055, 12, 64), new THREE.MeshStandardMaterial({ color: '#30d158', emissive: '#30d158', emissiveIntensity: 0.7 }), [0, 0.14, 0])
  ring.rotation.x = Math.PI / 2
  group.add(ring)
  const arrow = mesh(new THREE.ConeGeometry(0.18, 0.42, 3), materials.ivory, [0, 0.22, -0.2])
  arrow.rotation.x = -Math.PI / 2
  group.add(arrow)
  return group
}

function createCardShoe() {
  const group = new THREE.Group()
  group.add(rounded(1.65, 0.52, 2.15, 0.16, materials.leather))
  group.add(rounded(1.4, 0.12, 1.8, 0.1, materials.darkMetal, [0, 0.31, -0.08]))
  for (let index = 0; index < 6; index++) {
    const card = rounded(1.18, 0.035, 1.58, 0.05, materials.card, [0, 0.39 + index * 0.025, -0.16 + index * 0.035])
    card.rotation.y = (index - 2.5) * 0.012
    group.add(card)
  }
  return group
}

function createChipTray() {
  const group = new THREE.Group()
  group.add(rounded(2.6, 0.28, 1.65, 0.2, materials.darkMetal))
  group.add(rounded(2.28, 0.08, 1.33, 0.14, materials.leather, [0, 0.17, 0]))
  for (let index = 0; index < 5; index++) group.add(createChip(['#ff453a', '#0a84ff', '#30d158', '#ffd60a', '#f5f7fa'][index]))
  group.children.slice(-5).forEach((chip, index) => { chip.scale.setScalar(0.58); chip.position.set(-0.86 + index * 0.43, 0.27, 0) })
  return group
}

function createPanel(variant, renderer) {
  const sizes = { compact: [2.4, 1.5], wide: [3.6, 1.7], tall: [2.1, 2.8], modal: [3.2, 2.3] }
  const [width, depth] = sizes[variant]
  const group = new THREE.Group()
  group.add(rounded(width, 0.22, depth, 0.18, materials.darkMetal))
  const glass = materials.glass.clone()
  glass.map = feltTexture(renderer)
  glass.map.repeat.set(2, 2)
  group.add(rounded(width - 0.18, 0.08, depth - 0.18, 0.13, glass, [0, 0.15, 0]))
  group.add(rounded(width * 0.52, 0.025, 0.09, 0.03, materials.gold, [0, 0.208, -depth * 0.28]))
  return group
}

function glyphBar(group, width, depth, position, material) {
  const bar = rounded(width, 0.05, depth, 0.025, material, position)
  group.add(bar)
  return bar
}

function createButton(variant) {
  const [family, state] = variant.split(':')
  const colors = { primary: '#0a84ff', secondary: '#30d158', ghost: '#5b5cff' }
  const material = new THREE.MeshPhysicalMaterial({ color: colors[family], roughness: 0.3, clearcoat: 0.45, metalness: 0.08 })
  if (state === 'hover') material.emissive = new THREE.Color(colors[family]); material.emissiveIntensity = 0.28
  if (state === 'pressed') { material.color.multiplyScalar(0.72); material.roughness = 0.42 }
  if (state === 'disabled') { material.color.set('#3a3f48'); material.emissiveIntensity = 0; material.roughness = 0.75 }
  const group = new THREE.Group()
  const base = rounded(1.9, state === 'pressed' ? 0.24 : 0.34, 0.92, 0.16, material, [0, state === 'pressed' ? 0.12 : 0.17, 0])
  group.add(base)
  const glyph = new THREE.MeshStandardMaterial({ color: state === 'disabled' ? '#6f7680' : '#f5f7fa', roughness: 0.35 })
  glyphBar(group, 0.58, 0.1, [-0.08, base.position.y + 0.19, 0], glyph)
  glyphBar(group, 0.34, 0.1, [0.04, base.position.y + 0.19, 0], glyph)
  return group
}

function createSlot(variant) {
  const sizes = { small: [1.15, 1.6], medium: [1.4, 1.95], large: [1.7, 2.35], stack: [1.55, 1.85] }
  const [width, depth] = sizes[variant]
  const group = new THREE.Group()
  group.add(rounded(width + 0.24, 0.16, depth + 0.24, 0.14, materials.darkMetal))
  group.add(rounded(width, 0.06, depth, 0.1, new THREE.MeshStandardMaterial({ color: '#07130f', roughness: 0.9 }), [0, 0.11, 0]))
  if (variant === 'stack') for (let index = 0; index < 3; index++) group.add(rounded(width - 0.15, 0.035, depth - 0.15, 0.08, materials.card, [0, 0.16 + index * 0.045, 0]))
  return group
}

function tokenBase(material, radius = 0.62) {
  const group = new THREE.Group()
  group.add(cylinder(radius, 0.18, materials.darkMetal))
  group.add(cylinder(radius * 0.82, 0.2, material, [0, 0.04, 0]))
  return group
}

function createStatus(variant) {
  const colors = { ready: '#30d158', locked: '#ffd60a', success: '#30d158', warning: '#ffd60a', error: '#ff453a', offline: '#6f7680' }
  const material = new THREE.MeshPhysicalMaterial({ color: colors[variant], roughness: 0.28, clearcoat: 0.5, emissive: colors[variant], emissiveIntensity: variant === 'offline' ? 0 : 0.22 })
  const group = tokenBase(material)
  const glyph = new THREE.MeshStandardMaterial({ color: '#f5f7fa', roughness: 0.3 })
  if (variant === 'ready' || variant === 'success') {
    const a = glyphBar(group, 0.34, 0.09, [-0.08, 0.2, 0], glyph); a.rotation.y = -0.7
    const b = glyphBar(group, 0.46, 0.09, [0.1, 0.2, 0], glyph); b.rotation.y = 0.75
  } else if (variant === 'locked') {
    const shackle = mesh(new THREE.TorusGeometry(0.19, 0.055, 10, 28, Math.PI), glyph, [0, 0.25, 0]); shackle.rotation.z = 0; group.add(shackle)
    group.add(rounded(0.42, 0.28, 0.16, 0.06, glyph, [0, 0.18, 0]))
  } else if (variant === 'warning') {
    const triangle = mesh(new THREE.ConeGeometry(0.3, 0.5, 3), glyph, [0, 0.27, 0]); group.add(triangle)
    group.add(cylinder(0.045, 0.16, materials.darkMetal, [0, 0.3, 0], 16))
  } else if (variant === 'error') {
    const a = glyphBar(group, 0.42, 0.09, [0, 0.22, 0], glyph); a.rotation.y = 0.75
    const b = glyphBar(group, 0.42, 0.09, [0, 0.22, 0], glyph); b.rotation.y = -0.75
  } else {
    const ring = mesh(new THREE.TorusGeometry(0.26, 0.05, 10, 36, Math.PI * 1.55), glyph, [0, 0.22, 0]); ring.rotation.x = -Math.PI / 2; group.add(ring)
  }
  return group
}

function starShape() {
  const shape = new THREE.Shape()
  for (let index = 0; index < 10; index++) {
    const angle = (index / 10) * Math.PI * 2 + Math.PI / 2
    const radius = index % 2 === 0 ? 0.4 : 0.18
    const x = Math.cos(angle) * radius
    const y = Math.sin(angle) * radius
    if (index === 0) shape.moveTo(x, y); else shape.lineTo(x, y)
  }
  shape.closePath()
  return shape
}

function createReward(variant) {
  const group = new THREE.Group()
  const material = new THREE.MeshPhysicalMaterial({ color: '#ffd60a', metalness: 0.72, roughness: 0.24, clearcoat: 0.4 })
  if (variant === 'coin') {
    group.add(cylinder(0.46, 0.18, material))
    const ring = mesh(new THREE.TorusGeometry(0.3, 0.04, 10, 40), materials.ivory, [0, 0.12, 0]); ring.rotation.x = Math.PI / 2; group.add(ring)
  } else if (variant === 'gem') {
    group.add(mesh(new THREE.OctahedronGeometry(0.48), new THREE.MeshPhysicalMaterial({ color: '#00c2ff', roughness: 0.12, transmission: 0.18, thickness: 0.4 }), [0, 0.35, 0]))
  } else if (variant === 'star') {
    const star = mesh(new THREE.ExtrudeGeometry(starShape(), { depth: 0.12, bevelEnabled: true, bevelSize: 0.035, bevelThickness: 0.025, bevelSegments: 2 }), material, [0, 0.22, 0]); star.rotation.x = -Math.PI / 2; group.add(star)
  } else if (variant === 'crown') {
    group.add(rounded(0.78, 0.22, 0.56, 0.08, material, [0, 0.2, 0]))
    for (let index = 0; index < 3; index++) group.add(mesh(new THREE.ConeGeometry(0.14, 0.42, 4), material, [-0.28 + index * 0.28, 0.48, 0]))
  } else if (variant === 'gift') {
    group.add(rounded(0.72, 0.5, 0.62, 0.06, materials.resin, [0, 0.3, 0]))
    group.add(rounded(0.82, 0.12, 0.72, 0.04, material, [0, 0.58, 0]))
    group.add(rounded(0.12, 0.62, 0.7, 0.025, material, [0, 0.34, 0]))
  } else {
    group.add(cylinder(0.4, 0.14, material))
    const ring = mesh(new THREE.TorusGeometry(0.27, 0.045, 10, 36), materials.ivory, [0, 0.11, 0]); ring.rotation.x = Math.PI / 2; group.add(ring)
    group.add(rounded(0.18, 0.5, 0.08, 0.03, materials.resin, [-0.16, 0.28, -0.22]))
    group.add(rounded(0.18, 0.5, 0.08, 0.03, materials.resin, [0.16, 0.28, -0.22]))
  }
  return group
}

function createFunction(variant) {
  const group = tokenBase(new THREE.MeshPhysicalMaterial({ color: '#172235', metalness: 0.35, roughness: 0.32 }), 0.58)
  const glyph = new THREE.MeshStandardMaterial({ color: '#f5f7fa', roughness: 0.28 })
  if (variant === 'home') {
    group.add(rounded(0.5, 0.3, 0.42, 0.05, glyph, [0, 0.2, 0]))
    const roof = mesh(new THREE.ConeGeometry(0.42, 0.3, 4), glyph, [0, 0.48, 0]); roof.rotation.y = Math.PI / 4; group.add(roof)
  } else if (variant === 'records') {
    for (let index = 0; index < 3; index++) group.add(rounded(0.48, 0.06, 0.62, 0.04, glyph, [0, 0.2 + index * 0.07, 0]))
  } else if (variant === 'settings') {
    const ring = mesh(new THREE.TorusGeometry(0.26, 0.08, 10, 32), glyph, [0, 0.24, 0]); ring.rotation.x = -Math.PI / 2; group.add(ring)
    group.add(cylinder(0.1, 0.14, glyph, [0, 0.24, 0], 20))
  } else if (variant === 'help') {
    const ring = mesh(new THREE.TorusGeometry(0.28, 0.07, 10, 36), glyph, [0, 0.24, 0]); ring.rotation.x = -Math.PI / 2; group.add(ring)
    for (let index = 0; index < 4; index++) { const bar = glyphBar(group, 0.08, 0.2, [0, 0.24, 0], materials.darkMetal); bar.rotation.y = index * Math.PI / 2 }
  } else if (variant === 'share') {
    for (const [x, z] of [[-0.22, 0.18], [0.22, 0.18], [0, -0.22]]) group.add(mesh(new THREE.SphereGeometry(0.09, 14, 10), glyph, [x, 0.24, z]))
    glyphBar(group, 0.36, 0.05, [-0.1, 0.24, 0.18], glyph).rotation.y = -0.45
    glyphBar(group, 0.36, 0.05, [0.1, 0.24, 0.18], glyph).rotation.y = 0.45
  } else if (variant === 'refresh') {
    const arc = mesh(new THREE.TorusGeometry(0.27, 0.06, 10, 36, Math.PI * 1.55), glyph, [0, 0.24, 0]); arc.rotation.x = -Math.PI / 2; group.add(arc)
    group.add(mesh(new THREE.ConeGeometry(0.1, 0.22, 3), glyph, [0.23, 0.24, -0.12]))
  } else if (variant === 'sound') {
    group.add(mesh(new THREE.ConeGeometry(0.2, 0.34, 4), glyph, [0, 0.24, 0]))
    for (let index = 0; index < 2; index++) { const arc = mesh(new THREE.TorusGeometry(0.18 + index * 0.1, 0.025, 8, 24, Math.PI), glyph, [0.08, 0.24, 0]); arc.rotation.y = Math.PI / 2; group.add(arc) }
  } else {
    for (const [x, z, ry] of [[-0.28, -0.24, 0], [0.28, -0.24, Math.PI / 2], [-0.28, 0.24, -Math.PI / 2], [0.28, 0.24, Math.PI]]) { const a = glyphBar(group, 0.24, 0.06, [x, 0.24, z], glyph); a.rotation.y = ry; const b = glyphBar(group, 0.06, 0.24, [x, 0.24, z], glyph); b.rotation.y = ry }
  }
  return group
}

function createBorder(variant) {
  const group = new THREE.Group()
  if (variant === 'frame') {
    group.add(rounded(2.7, 0.12, 0.12, 0.04, materials.gold, [0, 0.12, -1.1]))
    group.add(rounded(2.7, 0.12, 0.12, 0.04, materials.gold, [0, 0.12, 1.1]))
    group.add(rounded(0.12, 0.12, 2.2, 0.04, materials.gold, [-1.3, 0.12, 0]))
    group.add(rounded(0.12, 0.12, 2.2, 0.04, materials.gold, [1.3, 0.12, 0]))
  } else {
    group.add(rounded(1.25, 0.16, 0.16, 0.05, materials.gold, [0.55, 0.14, 0]))
    group.add(rounded(0.16, 0.16, 1.25, 0.05, materials.gold, [0, 0.14, -0.55]))
    group.add(mesh(new THREE.OctahedronGeometry(0.2), materials.gold, [0, 0.22, 0]))
  }
  return group
}

export function createTabletopAsset(asset, renderer) {
  if (asset.kind === 'cup') return createCup(metalRoughness(renderer))
  if (asset.kind === 'dice') {
    const die = createDie()
    if (asset.variant !== 'ivory') die.traverse((object) => { if (object.isMesh && object.material.isMeshPhysicalMaterial) object.material.color.set(asset.variant === 'onyx' ? '#202632' : '#1f6f5c') })
    return die
  }
  if (asset.kind === 'chip') return createChip(asset.variant)
  if (asset.kind === 'card') return createCard(asset.variant)
  if (asset.kind === 'scoreboard') return createScoreboard()
  if (asset.kind === 'turn-indicator') return createTurnIndicator()
  if (asset.kind === 'card-shoe') return createCardShoe()
  if (asset.kind === 'chip-tray') return createChipTray()
  if (asset.kind === 'panel') return createPanel(asset.variant, renderer)
  if (asset.kind === 'button') return createButton(asset.variant)
  if (asset.kind === 'slot') return createSlot(asset.variant)
  if (asset.kind === 'status') return createStatus(asset.variant)
  if (asset.kind === 'reward') return createReward(asset.variant)
  if (asset.kind === 'function') return createFunction(asset.variant)
  if (asset.kind === 'border') return createBorder(asset.variant)
  if (asset.kind === 'background') {
    const material = asset.variant === 'felt' ? new THREE.MeshStandardMaterial({ map: feltTexture(renderer), roughness: 0.98 }) : new THREE.MeshPhysicalMaterial({ map: woodTexture(renderer), roughness: 0.42, clearcoat: 0.3 })
    const group = new THREE.Group(); group.add(rounded(2.8, 0.18, 2.1, 0.12, material)); return group
  }
  if (asset.kind === 'scene') {
    const group = new THREE.Group()
    if (asset.variant === 'table-base') group.add(rounded(3.4, 0.5, 2.2, 0.18, new THREE.MeshPhysicalMaterial({ map: woodTexture(renderer), roughness: 0.42, clearcoat: 0.32 })))
    else group.add(rounded(3.2, 0.14, 2, 0.14, new THREE.MeshStandardMaterial({ map: feltTexture(renderer), roughness: 0.98 })))
    return group
  }
  throw new Error(`unknown tabletop asset kind: ${asset.kind}`)
}
