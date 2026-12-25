import * as THREE from 'three'
import { RoundedBoxGeometry } from 'three/addons/geometries/RoundedBoxGeometry.js'

export interface LumberjackGopherRig {
  root: THREE.Group
  body: THREE.Group
  head: THREE.Group
  leftLeg: THREE.Group
  rightLeg: THREE.Group
  leftArm: THREE.Group
  rightArm: THREE.Group
  axe: THREE.Group
  update(time: number, speed: number, chopProgress: number, lookX: number, lookY: number): void
}

type Point = [x: number, y: number, z: number]
type Profile = [radius: number, height: number][]
type Paint = number | ((quad: number) => number)
const tau = Math.PI * 2
const ink = 0x24243c
const fur = 0x7cddeb
const shade = 0x4996ae
const wool = 0x509968
const rib = 0x276151
const paw = 0xffcc91
const leather = 0x7b402b
const brass = 0xffbd58

function joint(parent: THREE.Group, name: string, x: number, y: number, z: number) {
  const group = new THREE.Group()
  group.name = name
  group.position.set(x, y, z)
  parent.add(group)
  return group
}

function lathe(profile: Profile, depth = 1, sides = 32) {
  return new THREE.LatheGeometry(profile.map(([r, y]) => new THREE.Vector2(r, y)), sides).scale(1, 1, depth)
}

// Batch all rigid details on a bone. Curved surfaces retain their smooth vertex
// normals, while individual cells of the shirt can have sharp woven checks.
class Part {
  positions: number[] = []
  normals: number[] = []
  colors: number[] = []

  add(geo: THREE.BufferGeometry, paint: Paint, at: Point = [0, 0, 0], turn: Point = [0, 0, 0]) {
    geo.rotateX(turn[0]).rotateY(turn[1]).rotateZ(turn[2]).translate(...at)
    const pos = geo.getAttribute('position')
    const normal = geo.getAttribute('normal')
    const color = new THREE.Color(typeof paint === 'number' ? paint : 0)
    for (let i = 0; i < (geo.index?.count ?? pos.count); i++) {
      if (typeof paint === 'function' && i % 6 === 0) color.setHex(paint(i / 6))
      const j = geo.index ? geo.index.getX(i) : i
      this.positions.push(pos.getX(j), pos.getY(j), pos.getZ(j))
      this.normals.push(normal.getX(j), normal.getY(j), normal.getZ(j))
      this.colors.push(color.r, color.g, color.b)
    }
  }

  oval(at: Point, size: Point, hex: number, roll = 0, sides = 14) {
    const geo = new THREE.SphereGeometry(1, sides, Math.max(7, Math.floor(sides * 0.65)))
    this.add(geo.scale(...size), hex, at, [0, 0, roll])
  }

  curve(path: Point[], radius: number, hex: number) {
    const line = new THREE.CatmullRomCurve3(path.map(p => new THREE.Vector3(...p)))
    this.add(new THREE.TubeGeometry(line, path.length * 2, radius, 5), hex)
  }

  plaid(profile: Profile, depth: number, sides: number) {
    const rows = profile.length - 1
    this.add(lathe(profile, depth, sides), cell => {
      const vertical = Math.floor(cell / rows) % 2
      const horizontal = (cell % rows) % 2
      if (vertical) return horizontal ? 0x8d1928 : 0xc8322e
      return horizontal ? 0xa1272d : 0xfb5841
    })
  }

  attach(group: THREE.Group, material: THREE.Material) {
    const geometry = new THREE.BufferGeometry()
    geometry.setAttribute('position', new THREE.Float32BufferAttribute(this.positions, 3))
    geometry.setAttribute('normal', new THREE.Float32BufferAttribute(this.normals, 3))
    geometry.setAttribute('color', new THREE.Float32BufferAttribute(this.colors, 3))
    const mesh = new THREE.Mesh(geometry, material)
    mesh.name = group.name
    mesh.castShadow = mesh.receiveShadow = true
    group.add(mesh)
  }
}

function knitCap(head: THREE.Group, material: THREE.Material) {
  const cap = joint(head, 'Knit cap', -0.035, 0.422, -0.04)
  cap.rotation.set(-0.07, 0, 0.145)
  const hat = new Part()
  const crown: Profile = [[0.675, 0.065], [0.654, 0.17], [0.59, 0.27], [0.46, 0.372],
    [0.332, 0.432], [0.189, 0.463], [0.084, 0.474], [0, 0.475]]
  const top = lathe(crown, 0.95)
  const position = top.getAttribute('position')
  for (let i = 0; i < position.count; i++) {
    position.setX(i, position.getX(i) - 0.34 * position.getY(i))
  }
  top.computeVertexNormals()
  hat.add(top, wool)
  // Follow the slouch of the crown with yarn seams converging at its peak.
  for (let i = 0; i < 13; i++) {
    const a = tau * i / 13
    hat.curve(crown.slice(1, -1).map(([r, y]) => [
      r * Math.sin(a) - 0.34 * y, y, 0.95 * r * Math.cos(a),
    ]), 0.009, rib)
  }
  const fold: Profile = [[0.6, -0.038], [0.707, -0.037], [0.741, -0.003], [0.744, 0.063],
    [0.727, 0.151], [0.694, 0.187], [0.625, 0.18]]
  hat.add(lathe(fold, 0.966, 48), cell => {
    const row = cell % 6
    if (row < 2) return rib
    return row === 4 ? 0x8bc579 : 0x59a56c
  })
  for (let i = 0; i < 24; i++) {
    const angle = tau * i / 24
    hat.curve(fold.slice(1, -1).map(([r, y]) => [
      r * Math.sin(angle - y * 0.16), y, 0.966 * r * Math.cos(angle - y * 0.16),
    ]), 0.011, rib)
  }
  hat.attach(cap, material)
}

function face(head: THREE.Group, material: THREE.Material) {
  const skin = new Part()
  skin.add(lathe([[0, -0.561], [0.21, -0.547], [0.411, -0.504], [0.558, -0.452],
    [0.634, -0.398], [0.679, -0.32], [0.696, -0.222], [0.704, -0.12], [0.697, 0.138], [0.658, 0.314],
    [0.588, 0.43], [0.342, 0.512], [0, 0.537]], 0.89, 40), fur)
  const eyes: THREE.Group[] = []
  for (const sign of [-1, 1]) {
    const earY = 0.27 + sign * 0.047
    skin.oval([sign * 0.672, earY, 0.105], [0.17, 0.17, 0.115], shade)
    skin.oval([sign * 0.674, earY + 0.017, 0.129], [0.161, 0.154, 0.105], fur)
    skin.oval([sign * 0.704, earY + 0.01, 0.218], [0.082, 0.081, 0.026], shade)
    skin.curve([[sign * 0.64, earY - 0.01, 0.239], [sign * 0.71, earY + 0.068, 0.246],
      [sign * 0.767, earY + 0.033, 0.24]], 0.011, ink)

    const eye = joint(head, 'Eye', sign * 0.318, 0.049, 0.545)
    eye.rotation.y = sign * 0.34
    eyes.push(eye)
    const iris = new Part()
    // Revolve the outline, pale rim and sclera as a single surface. This
    // keeps the ink line crisp even when the camera is almost side-on.
    const lens: Profile = [[0, -0.095], [0.169, -0.065], [0.222, -0.028], [0.235, 0.016],
      [0.233, 0.043], [0.217, 0.062], [0.2, 0.076], [0.158, 0.103], [0.097, 0.121], [0, 0.132]]
    iris.add(lathe(lens, 1.025, 30), cell => {
      const band = cell % (lens.length - 1)
      return band < 5 ? ink : band === 5 ? 0xcce4eb : 0xfffefa
    }, [0, 0, 0], [Math.PI / 2, 0, 0])
    iris.oval([-sign * 0.045, 0.007, 0.123], [0.078, 0.082, 0.03], ink)
    iris.oval([-sign * 0.045 - 0.021, 0.036, 0.15], [0.023, 0.025, 0.012], 0xffffff, 0, 10)
    iris.attach(eye, material)

    // Rounded buck teeth, two muzzle lobes and a narrow shadow under the chin.
    skin.add(new RoundedBoxGeometry(0.091, 0.152, 0.071, 1, 0.027), 0xfffdfa,
      [sign * 0.049, -0.303, 0.646], [0, 0, -sign * 0.049])
    skin.oval([sign * 0.081, -0.18, 0.644], [0.115, 0.088, 0.093], 0xb97055, -sign * 0.28)
    skin.oval([sign * 0.081, -0.164, 0.657], [0.113, 0.086, 0.097], paw, -sign * 0.28)
  }
  skin.oval([0, -0.314, 0.601], [0.112, 0.08, 0.045], ink)
  skin.oval([0, -0.094, 0.751], [0.092, 0.059, 0.052], ink)
  skin.oval([-0.012, -0.074, 0.798], [0.04, 0.013, 0.009], 0xb0c1d9)
  skin.curve([[0, -0.128, 0.751], [0, -0.188, 0.739], [0, -0.236, 0.71]], 0.008, ink)
  skin.attach(head, material)
  knitCap(head, material)
  return eyes
}

function flannel(body: THREE.Group, material: THREE.Material) {
  const clothes = new Part()
  clothes.add(lathe([[0, 0.105], [0.32, 0.124], [0.518, 0.2], [0.667, 0.322],
    [0.726, 0.475], [0.74, 0.62], [0.691, 0.696], [0, 0.715]], 0.819), fur)
  clothes.oval([0, 0.315, -0.603], [0.096, 0.078, 0.191], shade)
  const shirt: Profile = [[0.693, 0.532], [0.765, 0.543], [0.777, 0.626], [0.78, 0.725],
    [0.778, 0.825], [0.774, 0.925], [0.768, 1.025], [0.759, 1.125], [0.746, 1.225],
    [0.73, 1.325], [0.693, 1.412], [0.58, 1.476], [0, 1.478]]
  clothes.plaid(shirt, 0.796, 48)
  for (const sign of [-1, 1]) {
    // The straps follow the flannel around the belly instead of cutting into it.
    for (const a of [sign * 0.657, Math.PI + sign * 0.657]) {
      for (const [width, extra, shade] of [[0.185, 0.007, 0x402537], [0.14, 0.014, leather]] as const) {
        const strip = shirt.slice(1, -1).map(([r, y]) => new THREE.Vector2(r + extra, y))
        clothes.add(new THREE.LatheGeometry(strip, 4, a - width / 2, width).scale(1, 1, 0.796), shade)
      }
    }
    clothes.oval([sign * 0.478, 0.56, 0.49], [0.051, 0.067, 0.043], brass)
    clothes.add(new RoundedBoxGeometry(0.155, 0.078, 0.042, 1, 0.019), brass,
      [sign * 0.485, 1.003, 0.509], [0, sign * 0.58, 0])

    // Tailor a folded collar to the actual curve of the shirt. Each leaf
    // has a bias-cut grid, a pointed edge and a contrasting stitched hem.
    const edge = [[0.005, 1.296], [0.126, 1.218], [0.241, 1.145], [0.402, 1.22],
      [0.519, 1.277], [0.625, 1.37]] as const
    const lapel = new THREE.PlaneGeometry(1, 1, edge.length - 1, 2)
    const points = lapel.getAttribute('position')
    const trim: Point[] = []
    for (let row = 0; row <= 2; row++) {
      for (let i = 0; i < edge.length; i++) {
        const [u, v] = edge[sign > 0 ? i : edge.length - i - 1]!
        const x = u * sign
        const y = THREE.MathUtils.lerp(1.468, v, row / 2)
        const z = (0.548 + row * 0.051) * Math.sqrt(1 - (u / 0.778) ** 2) + 0.025
        points.setXYZ(row * edge.length + i, x, y, z)
        if (row === 2) trim.push([x, y, z])
      }
    }
    lapel.computeVertexNormals()
    clothes.add(lapel, cell => cell % 2 ? 0xb7272b : 0xeb4736)
    clothes.curve(trim, 0.011, 0x561531)
  }
  clothes.curve([[0, 0.54, 0.614], [0, 0.712, 0.623], [0, 1.03, 0.614],
    [0, 1.29, 0.59], [0, 1.389, 0.556]], 0.008, 0x651d2a)
  for (const [y, z] of [[0.71, 0.625], [0.915, 0.619], [1.12, 0.608]] as const) {
    clothes.oval([0.053, y, z], [0.036, 0.036, 0.016], ink, 0, 10)
    clothes.oval([0.053, y, z + 0.012], [0.025, 0.025, 0.012], 0xb8744c, 0, 10)
  }
  clothes.attach(body, material)
}

function makeArm(parent: THREE.Group, material: THREE.Material, sign: number) {
  const holding = sign > 0
  const arm = joint(parent, holding ? 'Axe arm' : 'Waving arm', sign * 0.701, 1.25, 0.013)
  const sleeve = new Part()
  sleeve.plaid([[0, -0.408], [0.177, -0.401], [0.201, -0.31], [0.201, -0.213],
    [0.203, -0.117], [0.19, -0.021], [0.134, 0.064], [0, 0.104]], 1, 12)
  sleeve.add(lathe([[0, -0.463], [0.174, -0.456], [0.206, -0.434],
    [0.207, -0.371], [0.19, -0.352], [0.155, -0.353]], 1, 18), 0xfc5844)
  sleeve.oval([0, -0.48, 0], [0.132, 0.096, 0.125], fur)
  sleeve.oval([0, -0.554, 0.024], [0.124, 0.136, 0.121], paw)
  sleeve.oval([sign * 0.107, -0.528, 0.02], [0.059, 0.081, 0.068], paw, -sign * 0.47)
  for (let i = -1; i <= 1; i++) {
    sleeve.oval([i * 0.063, -0.637 + Math.abs(i) * 0.023, 0.059],
      [0.049, 0.069, 0.061], paw, i * 0.15, 10)
  }
  sleeve.attach(arm, material)
  return arm
}

function makeAxe(arm: THREE.Group, material: THREE.Material) {
  const axe = joint(arm, 'Timber’s axe', 0, -0.564, 0.023)
  const tool = new Part()
  tool.add(lathe([[0, -0.373], [0.063, -0.37], [0.078, -0.354], [0.066, -0.266],
    [0.056, 0.063], [0.061, 0.46], [0.074, 0.654], [0.072, 1.033],
    [0.059, 1.049], [0, 1.052]], 0.88, 12), 0xc47b45)
  tool.curve([[-0.021, 0.162, 0.05], [-0.025, 0.383, 0.049], [-0.032, 0.59, 0.053]], 0.006, 0xffce75)
  tool.add(new THREE.TorusGeometry(0.075, 0.009, 5, 12).scale(1, 0.9, 1), leather,
    [0, -0.332, 0], [Math.PI / 2, 0, 0])
  const bit = new THREE.Shape()
  bit.moveTo(-0.101, 0.675)
  bit.quadraticCurveTo(0.214, 0.72, 0.359, 0.597)
  bit.quadraticCurveTo(0.453, 0.786, 0.368, 1.043)
  bit.quadraticCurveTo(0.166, 0.966, -0.1, 0.996)
  bit.closePath()
  tool.add(new THREE.ExtrudeGeometry(bit, {
    depth: 0.127, bevelThickness: 0.014, bevelSize: 0.014, bevelSegments: 2, curveSegments: 8,
  }), 0x8391ab, [0, 0, -0.0635])
  const edge = new THREE.Shape()
  edge.moveTo(0.344, 0.589)
  edge.quadraticCurveTo(0.45, 0.792, 0.363, 1.052)
  edge.lineTo(0.427, 1.08)
  edge.quadraticCurveTo(0.53, 0.809, 0.407, 0.553)
  edge.closePath()
  tool.add(new THREE.ExtrudeGeometry(edge, { depth: 0.158, bevelEnabled: false, curveSegments: 10 }),
    0xe9f7ff, [0, 0, -0.079])
  const glint = new THREE.Shape()
  glint.moveTo(0.17, 0.694)
  glint.lineTo(0.277, 1.014)
  glint.lineTo(0.324, 1.028)
  glint.lineTo(0.205, 0.677)
  glint.closePath()
  tool.add(new THREE.ShapeGeometry(glint), 0xb0c8df, [0, 0, 0.079])
  tool.add(new RoundedBoxGeometry(0.174, 0.352, 0.166, 1, 0.022), 0x52637b, [-0.024, 0.836, 0])
  for (const sign of [-1, 1]) tool.oval([-0.025, 0.83, 0.087 * sign], [0.033, 0.033, 0.015], brass)
  tool.attach(axe, material)
  return axe
}

function makeLeg(body: THREE.Group, material: THREE.Material, sign: number) {
  const leg = joint(body, sign < 0 ? 'Left leg' : 'Right leg', sign * 0.405, 0.32, 0)
  const furPart = new Part()
  furPart.oval([0, -0.084, 0], [0.135, 0.146, 0.138], fur)
  furPart.attach(leg, material)
  const boot = joint(leg, 'Boot', 0, -0.32, 0)
  const shoe = new Part()
  shoe.oval([0, 0.046, 0.067], [0.179, 0.046, 0.247], 0x60362d, 0, 18)
  shoe.oval([0, 0.103, 0.07], [0.175, 0.093, 0.238], 0xe89d52, 0, 18)
  shoe.oval([0, 0.177, -0.008], [0.144, 0.092, 0.154], leather)
  for (const i of [-1, 1]) {
    shoe.curve([[i * 0.043, 0.073, 0.289], [i * 0.04, 0.108, 0.301],
      [i * 0.034, 0.15, 0.26]], 0.005, 0x9c592e)
  }
  shoe.attach(boot, material)
  return { leg, boot }
}

// Local +Z faces the viewer. Keep zero at the soles so the same rig travels
// on the trail, the bridge deck and the launch platforms without a Y offset.
export function createLumberjackGopher(scale = 1): LumberjackGopherRig {
  const root = new THREE.Group()
  root.name = 'Timber'
  root.scale.setScalar(scale)
  // A soft cool fill keeps the cyan fur and white sclera legible against the
  // valley’s golden key light. All bones share a single untextured material.
  const material = new THREE.MeshLambertMaterial({ vertexColors: true })
  material.color.setRGB(1.09, 1.18, 1.52)
  const body = joint(root, 'Body', 0, 0, 0)
  const chest = joint(body, 'Flannel', 0, 0, 0)
  const head = joint(chest, 'Head', 0, 1.937, 0.012)
  const eyes = face(head, material)
  flannel(chest, material)
  const leftArm = makeArm(chest, material, -1)
  const rightArm = makeArm(chest, material, 1)
  const axe = makeAxe(rightArm, material)
  const left = makeLeg(body, material, -1)
  const right = makeLeg(body, material, 1)
  rightArm.rotation.order = 'ZXY'

  function step({ leg, boot }: typeof left, stride: number, lift: number, bob: number, sign: number) {
    // Let the foot roll only on the forward swing. The stance foot stays
    // level while the shoulders rise and fall over it.
    leg.rotation.x = -stride * 0.64
    leg.position.y = 0.32 * Math.cos(leg.rotation.x) - bob + lift * 0.135
    boot.rotation.set(-leg.rotation.x + lift * 0.21, sign * 0.17, 0)
  }

  function update(time: number, speed: number, chopProgress: number, lookX: number, lookY: number) {
    const walking = THREE.MathUtils.clamp(speed, 0, 1.25)
    const cycle = time * 8.5
    const stride = Math.sin(cycle) * walking
    const swing = Math.cos(cycle) * walking
    const breath = Math.sin(time * 2.4)
    const progress = THREE.MathUtils.clamp(chopProgress, 0, 1)
    const hop = Math.sin(Math.PI * progress)
    const chop = Math.sin(tau * progress)
    const bob = swing * swing * 0.049 + breath * 0.008

    body.position.y = bob + hop * 0.61
    chest.rotation.z = stride * 0.032 - chop * 0.057
    chest.rotation.y = stride * -0.073 + chop * 0.148
    step(left, stride, Math.max(0, swing), bob, -1)
    step(right, -stride, Math.max(0, -swing), bob, 1)
    leftArm.rotation.set(stride * 0.52 - 0.11, 0, -0.26 - hop * 0.38)
    rightArm.rotation.set(-1.04 - stride * 0.158 - chop * 0.6, 0, 0.236)
    axe.rotation.x = -rightArm.rotation.x
    axe.rotation.z = -1.03 + chop * 0.58 + stride * 0.049
    head.rotation.set(lookY * 0.2 + breath * 0.014 + chop * 0.071,
      lookX * 0.4 + stride * 0.05, -0.026 - stride * 0.044)
    const blink = Math.max(0, Math.cos(time * 1.62 - 3.4)) ** 190
    for (const eye of eyes) eye.scale.y = 1 - 0.94 * blink
  }
  update(0, 0, 0, 0, 0)
  return { root, body, head, leftLeg: left.leg, rightLeg: right.leg, leftArm, rightArm, axe, update }
}
