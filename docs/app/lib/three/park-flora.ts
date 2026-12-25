import * as THREE from 'three'

type Placement = [x: number, y: number, z: number, size: number]
const tau = 2 * Math.PI
const up = new THREE.Vector3(0, 1, 0)
const color = (hex: number) => new THREE.Color(hex)
function radial(angle: number, radius: number, y = 0) {
  return new THREE.Vector3(radius * Math.cos(angle), y, radius * Math.sin(angle))
}

// Keep the same branch shapes, glades and flowers when the map remounts.
function seeded(seed: number) {
  return () => {
    seed = (Math.imul(1664525, seed) + 1013904223) >>> 0
    return seed / 4294967296
  }
}

// Build a single indexed, painted mesh for each species. Foliage, bark and
// flowers all use the same material, including the highlights on needle tips.
class Plant {
  positions: number[] = []
  colors: number[] = []
  indices: number[] = []

  point(p: THREE.Vector3, shade: THREE.Color) {
    const i = this.positions.length / 3
    this.positions.push(p.x, p.y, p.z)
    this.colors.push(shade.r, shade.g, shade.b)
    return i
  }

  // A folded spray of needles, or one meadow leaf. The raised midrib and
  // rounded outer shoulders keep the silhouette readable from overhead.
  spray(base: THREE.Vector3, tip: THREE.Vector3, width: number, dark: THREE.Color, light: THREE.Color, sag = 0) {
    const side = tip.clone().sub(base).cross(up).normalize()
    const mid = base.clone().lerp(tip, 0.51).addScaledVector(up, -sag)
    const end = base.clone().lerp(tip, 0.84).addScaledVector(up, -sag * 0.7)
    const ridge = this.point(mid.clone().addScaledVector(up, width * 0.75), dark.clone().lerp(light, 0.83))
    const edge = dark.clone().lerp(light, 0.26)
    const outer = dark.clone().lerp(light, 0.64)
    const a = this.point(base, dark)
    const b = this.point(mid.clone().addScaledVector(side, width), edge)
    const c = this.point(end.clone().addScaledVector(side, width * 0.65), outer)
    const d = this.point(tip, light)
    const e = this.point(end.addScaledVector(side, -width * 0.65), outer)
    const f = this.point(mid.addScaledVector(side, -width), edge)
    this.indices.push(ridge, a, b, ridge, b, c, ridge, c, d, ridge, d, e, ridge, e, f, ridge, f, a)
  }

  // Join rings of varying radii and color around a growing stem or cap.
  stem(base: THREE.Vector3, rings: [y: number, radius: number, hex: number][], sides: number) {
    const start = this.positions.length / 3
    for (const [row, [y, radius, hex]] of rings.entries()) {
      for (let i = 0; i < sides; i++) {
        const p = radial(tau * i / sides, radius * (i % 2 ? 1 : 0.92), y).add(base)
        const a = this.point(p, color(hex).multiplyScalar(i % 2 ? 1 : 0.78))
        const b = start + row * sides + (i + 1) % sides
        if (row) this.indices.push(a - sides, a, b, a - sides, b, b - sides)
      }
    }
  }

  geometry() {
    const g = new THREE.BufferGeometry()
    g.setAttribute('position', new THREE.Float32BufferAttribute(this.positions, 3))
    g.setAttribute('color', new THREE.Float32BufferAttribute(this.colors, 3))
    g.setIndex(this.indices)
    g.computeVertexNormals()
    return g
  }
}

function pine(seed: number, crown = false) {
  const shape = new Plant()
  const random = seeded(seed)
  const origin = new THREE.Vector3()
  const radius = crown ? 0.083 : 0.035
  shape.stem(origin, [
    [-0.035, radius * 1.85, 0x34212a], [0.07, radius, 0x7a4025],
    [0.42, radius * 0.7, 0x583020], [0.86, radius * 0.32, 0x442128], [0.975, 0, 0x25402a],
  ], 9)

  const spread = crown ? 0.53 : 0.245 + random() * 0.052
  const tiers = crown ? [9, 8, 7, 6, 5, 4] : [8, 8, 7, 6, 5, 5, 4]
  for (const [tier, count] of tiers.entries()) {
    const t = tier / (tiers.length - 1)
    const offset = random() * tau
    const h = 0.362 + 0.601 * t
    for (let b = 0; b < count; b++) {
      const angle = offset + (b + random() * 0.22) * tau / count
      const reach = spread * (1 - 0.76 * t) * (0.88 + random() * 0.23)
      const fall = (0.18 - 0.074 * t) * (0.91 + random() * 0.23)
      const root = h + (random() - 0.5) * 0.036
      const side = radial(angle + Math.PI / 2, reach)
      const bend = (random() - 0.5) * 0.36
      const branch = (distance: number, lateral: number) => {
        const y = root - fall * (1.85 * distance - 0.91 * distance ** 2 + Math.abs(lateral) * 0.46)
        return radial(angle, reach * distance, y).addScaledVector(side, lateral + bend * distance ** 2)
      }

      // A cool forest interior with warmer paint catching the upper-left sun.
      const sun = Math.max(0, -Math.cos(angle + 0.24))
      const variation = random() * 0.16
      const shadow = color(0x011922).lerp(color(0x165736), t * 0.52 + sun * 0.25)
      const needles = color(0x03504d).lerp(color(0x54a831), variation + t * 0.17 + sun * 0.42)
      const tips = needles.clone().lerp(color(0xffef30), sun ** 3 * (0.57 + t * 0.39))
      for (const sign of [-1, 1]) {
        // Sweep paired fingers out from a descending branch, folding the
        // outer needles downward beneath the next row of new growth.
        for (let i = 0; i < 3; i++) {
          const base = branch(0.015 + i * 0.185, 0)
          const end = branch(0.415 + i * 0.193 + random() * 0.085, sign * (0.4 - i * 0.076))
          const light = needles.clone().lerp(tips, 0.1 + i * 0.27 + random() * 0.38)
          shape.spray(base, end, reach * (0.135 - i * 0.014), shadow, light, fall * 0.082)
        }
      }
      shape.spray(branch(0, 0), branch(1.06, 0), reach * 0.157, shadow, tips, fall * 0.22)
    }
  }
  for (let i = 0; i < 5; i++) {
    shape.spray(radial(0, 0, 0.908), radial(i * tau / 5, 0.013, 1 - random() * 0.015), 0.014,
      color(0x235b33), color(0xa3c537))
  }
  return shape.geometry()
}

function mushroom(shape: Plant, base: THREE.Vector3, size: number) {
  shape.stem(base, [
    [0, 0.17 * size, 0x87502d], [0.51 * size, 0.125 * size, 0xffdda1],
    [0.58 * size, 0.55 * size, 0xf6c085], [0.66 * size, 0.535 * size, 0xe13218],
    [0.92 * size, 0.27 * size, 0xff4b18], [size, 0, 0xff8a43],
  ], 9)
  for (let i = 0; i < 6; i++) {
    const a = i * tau / 6
    const r = (i % 2 ? 0.42 : 0.33) * size
    const center = radial(a, r, 1.21 * size - r).add(base)
    const white = color(0xfff3c1)
    const b = shape.point(center.clone().add(radial(a, 0.065 * size, -0.065 * size)), white)
    const c = shape.point(center.clone().add(radial(a + Math.PI / 2, 0.074 * size)), white)
    const d = shape.point(center.clone().add(radial(a, -0.065 * size, 0.065 * size)), white)
    const e = shape.point(center.clone().add(radial(a - Math.PI / 2, 0.074 * size)), white)
    shape.indices.push(b, c, d, d, e, b)
  }
}

function meadow(kind: number) {
  const shape = new Plant()
  const random = seeded(1182 + kind)
  const origin = new THREE.Vector3()
  const bush = kind === 0 || kind === 1
  const dark = color(bush ? 0x074634 : 0x20582e)
  const bright = color(kind === 0 ? 0x87ce32 : 0xe4ec36)
  for (let i = 0; i < (bush ? 32 : 17); i++) {
    const a = i * 2.4
    const t = random()
    const height = (bush ? 0.13 + 0.23 * t : 0.06 + 0.12 * t) * (0.76 + random() * 0.38)
    const reach = (0.33 - t * 0.17) * (0.78 + random() * 0.41)
    const base = radial(a, 0.03, -0.04)
    const tip = radial(a, reach, height)
    const light = dark.clone().lerp(bright, 0.18 + t * 0.39 + random() * 0.42)
    shape.spray(base, tip, bush ? 0.091 : 0.027 + random() * 0.022, dark, light, -0.04)
  }
  if (kind === 2 || kind === 3) {
    const petal = color(kind === 2 ? 0xfffcd3 : 0xffe745)
    for (let f = 0; f < 4; f++) {
      const p = radial(f * 2.4, 0.06 + random() * 0.166)
      const h = 0.16 + random() * 0.15
      shape.stem(p, [[0, 0.009, 0x4c7737], [h, 0.006, 0xa6b72c]], 3)
      const center = p.clone().addScaledVector(up, h)
      for (let j = 0; j < 5; j++) {
        const a = j * tau / 5
        const tip = center.clone().add(radial(a, 0.054, Math.sin(a) * -0.025))
        shape.spray(center, tip, 0.019, color(0xffb72c), petal)
      }
      shape.stem(center, [[-0.004, 0.016, 0xff9717], [0.022, 0, 0xffd936]], 5)
    }
  } else if (kind === 4) {
    mushroom(shape, new THREE.Vector3(-0.097, 0, -0.022), 0.297)
    mushroom(shape, new THREE.Vector3(0.126, 0, 0.062), 0.208)
  } else if (kind === 5) {
    for (let i = 0; i < 3; i++) {
      const p = radial(i * 2.4, 0.115)
      const h = 0.34 + random() * 0.18
      shape.stem(p, [[0, 0.009, 0x355c2b], [h, 0.005, 0x9aba40]], 3)
      for (let j = 0; j < 10; j++) {
        const base = p.clone().addScaledVector(up, h * (0.4 + 0.059 * j))
        const tip = base.clone().add(radial(j * 2.4, 0.084 - j * 0.005, 0.052))
        shape.spray(base, tip, 0.03 - j * 0.0013, color(0xa61b5d), color(0xff8bad))
      }
    }
  }
  return shape.geometry()
}

function foliageMaterial() {
  return new THREE.MeshLambertMaterial({ vertexColors: true, side: THREE.DoubleSide })
}

export function plantForest(parent: THREE.Group, trees: Placement[], meadows: Placement[]) {
  const material = foliageMaterial()
  const clock = { value: 0 }
  // Anchor each stem at ground level. Only the tips flex in the breeze,
  // with a phase derived from world placement instead of per-frame CPU edits.
  material.onBeforeCompile = shader => {
    shader.uniforms.breezeTime = clock
    shader.vertexShader = 'uniform float breezeTime;\n' + shader.vertexShader.replace(
      '#include <begin_vertex>',
      `#include <begin_vertex>
       float phase = dot(instanceMatrix[3].xz, vec2(0.57, 0.34));
       transformed.x += position.y * position.y * (0.009 * sin(phase + breezeTime * 1.34)
                        + 0.003 * sin(phase * 1.74 + breezeTime * 2.67));`,
    )
  }
  const random = seeded(48612)
  const matrix = new THREE.Matrix4()
  function cluster(geometry: THREE.BufferGeometry, placements: Placement[], tree: boolean) {
    const mesh = new THREE.InstancedMesh(geometry, material, placements.length)
    mesh.name = tree ? 'Mountain firs' : 'Woodland understory'
    mesh.receiveShadow = true
    mesh.castShadow = tree
    placements.forEach(([x, y, z, size], i) => {
      const width = size * (0.84 + random() * 0.28)
      const angle = (random() - 0.5) * (tree ? 0.55 : tau)
      matrix.makeRotationY(angle).scale(new THREE.Vector3(width, size, width)).setPosition(x, y, z)
      mesh.setMatrixAt(i, matrix)
      mesh.setColorAt(i, new THREE.Color(0.79 + random() * 0.3, 0.83 + random() * 0.25, 0.84 + random() * 0.36))
    })
    parent.add(mesh)
  }
  const firs: Placement[][] = [[], [], [], []]
  for (const tree of trees) firs[Math.floor(random() * firs.length)]!.push(tree)
  firs.forEach((group, i) => { if (group.length) cluster(pine(567 + i), group, true) })

  const glades: Placement[][] = [[], [], [], [], [], [], []]
  for (const patch of meadows) {
    // More grass, leafy shrubs and buttercups than mushrooms or foxgloves.
    const roll = random()
    const kind = roll < 0.33 ? 0 : roll < 0.5 ? 1 : roll < 0.6 ? 2 : roll < 0.75 ? 3
      : roll < 0.8 ? 4 : roll < 0.85 ? 5 : 6
    glades[kind]!.push(patch)
  }
  glades.forEach((group, i) => { if (group.length) cluster(meadow(i), group, false) })
  return (seconds: number) => { clock.value = seconds }
}

export function plantCrown(group: THREE.Group, x: number, y: number, z: number, height: number) {
  const top = new THREE.Mesh(pine(812 + Math.round(x * 31 + z * 7), true), foliageMaterial())
  top.position.set(x, y, z)
  top.scale.setScalar(height)
  top.castShadow = top.receiveShadow = true
  group.add(top)
}
