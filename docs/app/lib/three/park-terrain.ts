import * as THREE from 'three'
import { plantCrown, plantForest } from './park-flora'
import type { LandmarkId } from './park-map-scene'

const { smoothstep: ramp, lerp } = THREE.MathUtils
const TAU = Math.PI * 2
const sq = (n: number) => n * n
const V = THREE.Vector3
const tint = (value: number) => new THREE.Color(value)

// The trail, banks and Timber sample the same height field. The river winds
// out of the lake, passes under the bridge and continues down the valley.
export function riverX(z: number) {
  return 6.2 + 1.4 * Math.sin((z - 6) * .6) - 2.3 * (1 - ramp(z, 0, 5))
}
export function bank(x: number, z: number) {
  const lake = Math.hypot(x * .89, z - .25) - 3.05 + .085 * Math.cos(4 * x + z)
  const river = Math.abs(x - riverX(z)) - 1.02 + .09 * Math.sin(z * 5 + x)
  return Math.min(lake, Math.max(river, .35 - z))
}
const bases = {
  cabin: [-7.4, 2, .81, 2.48], waterfall: [0, -2.35, 0, 0],
  mountain: [0, -10, 4.12, 2], bridge: [6.2, 6, .48, 0],
  zipline: [8, -5.3, 2.4, 2.66], watchtower: [-8.2, -6.3, 3.05, 1.42],
} as const
export const stops = Object.keys(bases) as LandmarkId[]
export function origin(id: LandmarkId) {
  const [x, z, y] = bases[id]
  return new V(x, y, z)
}
function hill(x: number, z: number) {
  return .52 + .14 * Math.cos(x * 1.4 + z * .48) + .12 * Math.sin(z * 1.82 - x * .57)
    + .15 * Math.sin(x * 3 + z * 2.4) * Math.cos(z * 1.1) * .42
    + 2.4 * ramp(-z, 1, 8) + 1.7 * ramp(-z, 6, 12)
    + 2.5 * ramp(Math.abs(x), 10, 17) + 1.4 * ramp(-z, 10, 16)
}
export function ground(x: number, z: number) {
  let h = hill(x, z)
  h = lerp(h, 3.25 + .09 * Math.cos(4 * x), (1 - ramp(Math.abs(x), 1.3, 4.35)) * ramp(-z, 2.2, 3.5) * (1 - ramp(-z, 4, 7)))
  for (const [cx, cz, y, r] of Object.values(bases)) {
    if (r > 0) h = lerp(y, h, ramp(Math.hypot(x - cx, z - cz), r, r + 1.55))
  }
  h = lerp(.55, h, ramp(Math.hypot(x - 6.2, z - 6), 2.35, 3.6))
  return lerp(-.47, h, ramp(bank(x, z), -.54, .72))
}
export function trailY(x: number, z: number) {
  const d = (x - 6.2) / 2.2
  if (Math.abs(d) <= 1 && Math.abs(z - 6) <= .72) return .6 + .68 * (1 - d * d)
  return ground(x, z) + .035
}

export const itinerary: LandmarkId[] = ['cabin', 'waterfall', 'bridge', 'zipline', 'mountain', 'watchtower']
const trail = new THREE.CatmullRomCurve3([
  [-6.45, 4.16], [-5.4, 4.64], [-3.4, 4.15], [-.58, 3.99],
  [2.1, 4.99], [3.58, 5.97], [6.2, 6], [8.88, 5.96], [10.4, 3.4],
  [8.38, .7], [8.75, -1.9], [7.56, -3.65], [5.1, -4.8], [4.27, -6.8],
  [1.9, -7.85], [-.1, -8.78], [-2.38, -7.83], [-4.3, -6.1], [-7.35, -4.85],
  [-9.47, -3.7], [-10, -.1], [-10.24, 3.77], [-8.35, 4.72],
].map(([x, z]) => new V(x!, 0, z!)), true)
const indices = [0, 3, 6, 11, 15, 18]
export const trailStops = itinerary.map((_, i) => indices[i]! / trail.points.length)
export function onTrail(u: number) {
  const p = trail.getPoint(THREE.MathUtils.euclideanModulo(u, 1))
  if (Math.abs(p.x - 6.2) < 2.6 && p.z > 5.7) p.z = 6
  return p.setY(trailY(p.x, p.z))
}

function footpath(parent: THREE.Group) {
  const points: THREE.Vector3[] = []
  const vertices: number[] = [], colors: number[] = [], index: number[] = []
  for (let i = 0; i <= 600; i++) {
    const center = onTrail(i / 600)
    const dir = trail.getTangent(i / 600)
    if (i % 2 === 0) points.push(center)
    const width = .48 + .052 * Math.sin(i * .21) + .025 * Math.cos(i * .87)
    const offsets = [-1, -.82, -.55, -.27, 0, .27, .55, .82, 1]
    for (const [j, scale] of offsets.entries()) {
      const x = center.x + dir.z * width * scale
      const z = center.z - dir.x * width * scale
      const y = ground(x, z) + .036
      vertices.push(x, y, z)
      const color = tint(!j || j === 8 ? 0xa48838 : Math.abs(j - 4) <= 1 ? 0xffdf8a : 0xe9b258)
      color.multiplyScalar(.94 + .07 * Math.sin(i * 3.7 + j)).toArray(colors, (i * offsets.length + j) * 3)
      const n = i * offsets.length + j
      if (j && i && !(Math.abs(center.x - 6.2) < 2.15 && center.z > 5.7)) {
        const prev = n - offsets.length
        index.push(prev - 1, n - 1, n, prev - 1, n, prev)
      }
    }
  }
  const geometry = new THREE.BufferGeometry()
  geometry.setAttribute('position', new THREE.Float32BufferAttribute(vertices, 3))
  geometry.setAttribute('color', new THREE.Float32BufferAttribute(colors, 3))
  geometry.setIndex(index)
  geometry.computeVertexNormals()
  const path = new THREE.Mesh(geometry, new THREE.MeshLambertMaterial({ vertexColors: true, side: THREE.DoubleSide }))
  path.receiveShadow = true
  parent.add(path)
  return (x: number, z: number) => Math.sqrt(points.reduce((d, p) => Math.min(d, sq(p.x - x) + sq(p.z - z)), 1e3))
}

export function landscape(parent: THREE.Group, groups: Record<LandmarkId, THREE.Group>) {
  let seed = 193
  const rand = () => ((seed = Math.imul(seed, 1664525) + 1013904223 >>> 0) / 4294967296)
  const toPath = footpath(parent)
  const terrain = new THREE.PlaneGeometry(48, 44, 300, 275).rotateX(-Math.PI / 2)
  const positions = terrain.getAttribute('position')
  const colors: number[] = []
  for (let i = 0; i < positions.count; i++) {
    const x = positions.getX(i), z = positions.getZ(i)
    const y = ground(x, z)
    positions.setY(i, y)
    const meadow = .51 + .21 * Math.sin(x * 2 + z) + .17 * Math.cos(z * 3 - x) + .17 * rand()
    const shade = tint(0x327438).lerp(tint(0xb6d348), meadow)
    if (y < .34) shade.lerp(tint(0xdeb976), 1 - ramp(y, .06, .34))
    shade.toArray(colors, i * 3)
  }
  terrain.setAttribute('color', new THREE.Float32BufferAttribute(colors, 3))
  terrain.computeVertexNormals()
  const surface = new THREE.Mesh(terrain, new THREE.MeshLambertMaterial({ vertexColors: true }))
  surface.receiveShadow = true
  parent.add(surface)

  // Three distinct eroded boulder profiles, with a sunlit moss cap.
  const boulders: THREE.Matrix4[][] = [[], [], []]
  function rock(x: number, y: number, z: number, width: number, height: number, depth: number) {
    const rotation = new THREE.Quaternion().setFromEuler(new THREE.Euler(rand() * .47 - .23, rand() * 6, rand() * .48 - .24))
    boulders[Math.floor(rand() * 3)]!.push(new THREE.Matrix4().compose(new V(x, y, z), rotation, new V(width, height, depth)))
  }
  for (let side = -1; side <= 1; side += 2) {
    for (let i = 0; i < 36; i++) {
      const layer = i / 36
      const x = side * (1.86 + layer * 2.35 + .5 * rand()), z = -2.85 + 2.3 * rand()
      const h = 2.93 - layer * 2.34 + .6 * rand()
      rock(x, h * .36 - .16, z, .44 + rand() * .68, h * .69, .65 + rand() * .53)
    }
    for (let i = 0; i < 20; i++) {
      const x = side * (1.75 + rand() * 3.75), z = -10 - rand() * 2.4
      rock(x, ground(x, z), z, .46 + rand(), .72 + rand() * 2.19, .8 + rand())
    }
  }
  for (let i = 0; i < 100; i++) {
    const a = rand() * TAU
    const x = Math.cos(a) * 3.53, z = .25 + Math.sin(a) * 3.08
    if (bank(x, z) < -.25 || (z > 2.54 && Math.abs(x) < 1.8)) continue
    const r = .1 + rand() * .27
    rock(x, .09, z, r * 1.27, r, r)
  }
  for (let i = 0; i < 126; i++) {
    const z = 1.15 + rand() * 13
    if (Math.abs(z - 6) < 1.08) continue
    const size = rand() * .39 + .11
    rock(riverX(z) + (i % 2 ? -1 : 1) * (.93 + rand() * .2), .04, z, size, size * .8, size * 1.35)
  }
  type Patch = [number, number, number, number]
  const trees: Patch[] = [], meadows: Patch[] = []
  for (let i = 0; i < 3400 && trees.length < 195; i++) {
    const x = rand() * 36 - 18, z = rand() * 27 - 17
    if (bank(x, z) < 1.15 || toPath(x, z) < 1.45) continue
    if (stops.some(id => {
      const center = origin(id)
      return Math.abs(center.x - x) < (id === 'zipline' ? 3.22 : 2.8) && z > center.z - 1.86 && z < center.z + 6.5
    })) continue
    if (z > 0 && Math.abs(x) < 10.8 && x > -9.5 && (x > -4.5 || z > 5.4)) continue
    if (trees.some(([tx, , tz]) => sq(tx - x) + sq(tz - z) < 1.27)) continue
    const height = 1.9 + rand() * (z < -10 || Math.abs(x) > 12 ? 4.55 : 2.8)
    trees.push([x, ground(x, z) - .16, z, height])
  }
  for (let i = 0; i < 1970; i++) {
    const x = rand() * 25 - 12.5, z = rand() * 21 - 11.5
    const d = toPath(x, z)
    if (d < .35) {
      if (z < 5.2 || Math.abs(x - 6.2) > 2.4) rock(x, ground(x, z) + .024, z, .07, .03, .053)
      continue
    }
    if (d < .55 || bank(x, z) < .23 || stops.some(id => origin(id).distanceTo(new V(x, ground(x, z), z)) < 1.43)) continue
    if (d < 1.67 || rand() < .32) meadows.push([x, ground(x, z) - .018, z, .48 + rand() * 1.05])
    else if (d > 1.44 && rand() < .15) rock(x, ground(x, z) - .035, z, .27 + rand() * .6, .14 + rand() * .36, .4)
  }
  boulders.forEach(batch => {
    const geo = new THREE.IcosahedronGeometry(1, 2)
    const pos = geo.getAttribute('position')
    const shades: number[] = []
    for (let i = 0; i < pos.count; i++) {
      const x = pos.getX(i), y = pos.getY(i), z = pos.getZ(i)
      const r = 1 + Math.sin(7 * x + z) * .115 + Math.cos(6 * y - x) * .048
      pos.setXYZ(i, x * r, y * r, z * r)
      const c = tint(0x283e5b).lerp(tint(0xb6b5b1), .48 + .35 * y + rand() * .12)
      if (y + Math.cos(8 * x + z) * .1 > .76) c.lerp(tint(0x9ecf29), .92)
      c.toArray(shades, i * 3)
    }
    geo.setAttribute('color', new THREE.Float32BufferAttribute(shades, 3))
    geo.computeVertexNormals()
    const stones = new THREE.InstancedMesh(geo, new THREE.MeshLambertMaterial({ vertexColors: true }), batch.length)
    batch.forEach((m, i) => stones.setMatrixAt(i, m))
    stones.castShadow = stones.receiveShadow = true
    parent.add(stones)
  })
  // Layer broken snow lines and fluted granite ridges behind the pass.
  for (let i = 0; i < 11; i++) {
    const h = i === 5 ? 16.6 : 7.7 + rand() * 5.25
    const peak = new THREE.PlaneGeometry(1, 1, 54, 23)
    const pos = peak.getAttribute('position')
    const shades: number[] = []
    for (let j = 0; j < pos.count; j++) {
      const a = (pos.getX(j) + .5) * TAU, rise = pos.getY(j) + .5
      const ridge = Math.sin(a * 8 + rise * 2) * .16 + Math.cos(a * 18 + rise * 4) * .11
      const r = (1 - rise) * (11.5 + 10 * ridge + .56 * Math.sin(50 * rise + a * 7))
      pos.setXYZ(j, r * Math.sin(a) + rise * 1.6, rise * h, r * Math.cos(a))
      const snow = ramp(rise + ridge * .41 + Math.sin(a * 16) * .028, .69, .75)
      const c = tint(0x1c5752).lerp(tint(0x768496), ramp(rise, .2, .56)).lerp(tint(0xfff8ea), snow)
      c.toArray(shades, 3 * j)
    }
    peak.setAttribute('color', new THREE.Float32BufferAttribute(shades, 3))
    peak.computeVertexNormals()
    const mesh = new THREE.Mesh(peak, new THREE.MeshLambertMaterial({ vertexColors: true, side: THREE.DoubleSide }))
    mesh.position.set((i - 5) * 5.8 - 1.6, 0, -23 - rand() * 3)
    parent.add(mesh)
  }
  plantCrown(groups.zipline, -1.6, 3.42, 0, 2.78)
  plantCrown(groups.zipline, 1.6, 3.14, 0, 2.36)
  return plantForest(parent, trees, meadows)
}
