import * as THREE from 'three'
import type { LandmarkId } from './park-map-scene'

type Point = [number, number, number]
const sides = [-1, 1]
const tau = 2 * Math.PI
const wood = [0x97502a, 0xb26231, 0xbd6f36, 0xaa5a2b] as const
const stones = [0x998e84, 0x897978, 0xb8a28c, 0xa29587, 0x807977] as const
const bark = 0x713618
const shadow = 0x502817
const honey = 0xf4ad47
const rim = 0xe28d37
const iron = 0x322630
const ember = 0xe24024
const sunlight = 0xffdc56

const up = new THREE.Vector3(0, 1, 0)
const rock = new THREE.DodecahedronGeometry(1)
const log = new THREE.CylinderGeometry(1, 1, 1, 9)
const post = new THREE.CylinderGeometry(0.78, 1, 1, 9)
const peg = new THREE.CylinderGeometry(0, 1, 1, 8)

// A clipped cross-section gives even the smallest rail a narrow sunlit edge.
const section = new THREE.Shape()
section.moveTo(-0.42, -0.5)
section.lineTo(0.42, -0.5)
section.lineTo(0.5, -0.42)
section.lineTo(0.5, 0.42)
section.lineTo(0.42, 0.5)
section.lineTo(-0.42, 0.5)
section.lineTo(-0.5, 0.42)
section.lineTo(-0.5, -0.42)
section.closePath()
const plank = new THREE.ExtrudeGeometry(section, { depth: 1, bevelEnabled: false }).translate(0, 0, -0.5)

// Bake the pieces into one flat-shaded, vertex-colored mesh per building. Window
// glass and moving parts get their own batches, independent of the static frame.
class Joinery {
  positions: number[] = []
  colors: number[] = []

  add(geometry: THREE.BufferGeometry, color: number, at: Point, scale: Point, rotation = new THREE.Quaternion()) {
    const { index } = geometry
    const position = geometry.getAttribute('position')
    const transform = new THREE.Matrix4().compose(new THREE.Vector3(...at), rotation, new THREE.Vector3(...scale))
    const point = new THREE.Vector3()
    const tint = new THREE.Color(color)
    for (let i = 0; i < (index?.count ?? position.count); i++) {
      point.fromBufferAttribute(position, index ? index.getX(i) : i).applyMatrix4(transform)
      this.positions.push(point.x, point.y, point.z)
      this.colors.push(tint.r, tint.g, tint.b)
    }
  }

  // The wide face of a horizontal beam follows the slope between its endpoints.
  beam(a: Point, b: Point, width: number, depth: number, color: number) {
    const start = new THREE.Vector3(...a)
    const axis = new THREE.Vector3(...b).sub(start)
    const length = axis.length()
    const center = start.addScaledVector(axis, 0.5)
    axis.normalize()
    const side = Math.abs(axis.y) > 0.999
      ? new THREE.Vector3(1, 0, 0)
      : new THREE.Vector3().crossVectors(up, axis).normalize()
    const normal = new THREE.Vector3().crossVectors(axis, side)
    const frame = new THREE.Matrix4().makeBasis(side, normal, axis)
    this.add(plank, color, center.toArray(), [width, depth, length], new THREE.Quaternion().setFromRotationMatrix(frame))
  }

  pole(a: Point, b: Point, radius: number, color: number, profile = log) {
    const start = new THREE.Vector3(...a)
    const axis = new THREE.Vector3(...b).sub(start)
    const center = start.addScaledVector(axis, 0.5)
    const size: Point = [radius, axis.length(), radius]
    this.add(profile, color, center.toArray(), size, new THREE.Quaternion().setFromUnitVectors(up, axis.normalize()))
  }

  stone(at: Point, size: Point, color: number) {
    const turn = new THREE.Euler(0.2, at[0] * 2 + at[2], 0.28)
    this.add(rock, color, at, size, new THREE.Quaternion().setFromEuler(turn))
  }

  attach(group: THREE.Group, material: THREE.Material) {
    const geometry = new THREE.BufferGeometry()
    geometry.setAttribute('position', new THREE.Float32BufferAttribute(this.positions, 3))
    geometry.setAttribute('color', new THREE.Float32BufferAttribute(this.colors, 3))
    geometry.computeVertexNormals()
    const mesh = new THREE.Mesh(geometry, material)
    mesh.castShadow = mesh.receiveShadow = material instanceof THREE.MeshLambertMaterial
    group.add(mesh)
    return mesh
  }
}

// Coordinates in a window's own facade, so mullions and sills wrap all four walls.
function windowFrame(frame: Joinery, glass: Joinery, center: Point, angle: number, width: number, height: number) {
  const [x, y, z] = center
  const u = Math.cos(angle)
  const v = Math.sin(angle)
  const at = (dx: number, dy: number, offset = 0): Point =>
    [x + u * dx + v * offset, y + dy, z - v * dx + u * offset]
  const w = width / 2
  const h = height / 2
  frame.beam(at(-w - 0.055, 0), at(w + 0.055, 0), 0.095, height + 0.14, shadow)
  glass.beam(at(-w, 0, 0.05), at(w, 0, 0.05), 0.021, height, sunlight)
  for (const s of sides) {
    frame.beam(at(s * w, -h, 0.065), at(s * w, h, 0.065), 0.05, 0.05, bark)
    frame.beam(at(-w - 0.065, s * h, 0.065), at(w + 0.065, s * h, 0.065), 0.1, 0.058, s < 0 ? honey : wood[1])
  }
  frame.beam(at(0, -h, 0.07), at(0, h, 0.07), 0.032, 0.032, bark)
  frame.beam(at(-w, 0.04, 0.07), at(w, 0.04, 0.07), 0.028, 0.035, bark)
}

function buildCabin(frame: Joinery, glass: Joinery) {
  // Stagger the cut ends where the courses interlock.
  frame.beam([0, 0.14, -1.16], [0, 0.14, 1.16], 2.85, 0.28, stones[1])
  for (let i = 0; i < 8; i++) {
    const y = 0.34 + i * 0.19
    const reach = i % 2 ? 1.51 : 1.58
    for (const s of sides) {
      frame.pole([-reach, y, s * 1.09], [reach, y, s * 1.09], 0.114, wood[i % 4]!)
      frame.pole([1.38 * s, y, -1.24], [1.38 * s, y, 1.24], 0.114, wood[(i + 2) % 4]!)
      for (const j of sides) {
        frame.pole([s * reach, y, j * 1.09], [s * (reach + 0.01), y, j * 1.09], 0.08, rim)
        frame.pole([1.38 * s, y, 1.24 * j], [1.38 * s, y, 1.25 * j], 0.082, honey)
      }
    }
  }

  // Gables and a standing seam roof with shaded eaves.
  for (const s of sides) {
    for (let i = 0; i < 6; i++) {
      const w = 1.36 - i * 0.23
      const h = 1.81 + i * 0.152
      frame.beam([-w, h, s * 1.09], [w, h, s * 1.09], 0.14, 0.16, wood[(i + 1) % 4]!)
    }
    frame.beam([0, 2.69, 0], [s * 1.72, 1.56, 0], 2.81, 0.16, shadow)
    for (let i = 0; i < 10; i++) {
      const z = -1.26 + i * 0.28
      frame.beam([0, 2.79, z], [s * 1.76, 1.63, z], 0.28, 0.084, i % 3 ? ember : 0xf3562e)
      frame.pole([0, 2.855, z - 0.14], [s * 1.76, 1.695, z - 0.14], 0.023, 0xff8c4a)
    }
    for (const j of sides) {
      frame.beam([0, 2.768, j * 1.416], [s * 1.767, 1.602, j * 1.416], 0.08, 0.182, 0xa9321c)
      frame.pole([0, 2.86, j * 1.436], [s * 1.765, 1.69, j * 1.436], 0.025, 0xff9853)
    }
    windowFrame(frame, glass, [0.865 * s, 0.968, 1.2], 0, 0.47, 0.56)
    for (const z of [-0.54, 0.54]) windowFrame(frame, glass, [1.49 * s, 0.94, z], s * Math.PI / 2, 0.5, 0.54)
    windowFrame(frame, glass, [0, 2.074, 1.163 * s], s > 0 ? 0 : Math.PI, 0.415, 0.41)
  }
  frame.pole([0, 2.82, -1.46], [0, 2.82, 1.46], 0.066, 0xff7440)

  // Split stone chimney and opening.
  for (let i = 0; i < 5; i++) {
    const y = 2.041 + i * 0.169
    for (const s of sides) {
      const x = -1.04 + s * 0.112
      frame.beam([x, y, -0.82], [x, y, -0.44], 0.219, 0.165, stones[(i + s + 2) % 5]!)
    }
  }
  frame.beam([-1.04, 2.83, -0.89], [-1.04, 2.83, -0.37], 0.56, 0.101, 0xc6b091)
  frame.beam([-1.04, 2.884, -0.79], [-1.04, 2.884, -0.47], 0.35, 0.016, iron)

  // Framed door, metal hinges, brass knob, shaded porch and steps.
  frame.beam([0, 0.864, 1.19], [0, 0.864, 1.255], 0.825, 1.248, shadow)
  for (let i = -2; i <= 2; i++) {
    frame.beam([i * 0.133, 0.295, 1.266], [i * 0.133, 1.394, 1.266], 0.13, 0.045, wood[(i + 3) % 4]!)
  }
  for (const y of [0.52, 1.17]) frame.beam([-0.343, y, 1.299], [-0.1, y, 1.299], 0.025, 0.05, iron)
  frame.stone([0.206, 0.845, 1.325], [0.056, 0.056, 0.056], sunlight)
  for (let i = 0; i < 5; i++) {
    const z = 1.26 + i * 0.14
    frame.beam([-1.4, 0.208, z], [1.4, 0.208, z], 0.139, 0.132, wood[i % 4]!)
  }
  for (let i = -5; i <= 5; i++) {
    const x = i * 0.269
    frame.beam([x, 1.69, 1.12], [x, 1.492, 1.998], 0.269, 0.085, i % 2 ? ember : 0xef532d)
    frame.pole([x, 1.735, 1.12], [x, 1.535, 1.998], 0.015, 0xff9a49)
  }
  frame.beam([-1.49, 1.439, 1.962], [1.49, 1.439, 1.962], 0.12, 0.092, bark)
  for (const s of sides) {
    frame.beam([s * 1.28, 0.035, 1.818], [s * 1.28, 1.475, 1.818], 0.137, 0.137, rim)
    frame.beam([s * 1.28, 1.13, 1.818], [s * 0.959, 1.41, 1.818], 0.081, 0.08, wood[2])
    for (let i = 0; i < 5; i++) {
      const x = (0.523 + 0.16 * i) * s
      frame.beam([x, 0.26, 1.818], [x, 0.635, 1.818], 0.05, 0.05, rim)
    }
    frame.beam([s * 0.485, 0.645, 1.818], [s * 1.28, 0.645, 1.818], 0.105, 0.072, honey)
  }
  frame.beam([-0.536, 0.143, 1.99], [0.536, 0.143, 1.99], 0.21, 0.119, wood[1])
  frame.beam([-0.59, 0.055, 2.194], [0.59, 0.055, 2.194], 0.23, 0.11, wood[2])
}

function buildTower(frame: Joinery, glass: Joinery) {
  // Each face narrows towards the lookout. Offset the diagonal ties so that
  // they actually pass on opposite sides of the frame where they cross.
  for (let i = 0; i < 4; i++) {
    const yaw = Math.PI / 4 + i * Math.PI / 2
    const corner = (index: number, height: number, inset = 0): Point => {
      const r = (0.815 - height * 0.127 + inset) * Math.SQRT2
      const angle = yaw + index * Math.PI / 2
      return [Math.sin(angle) * r, height, Math.cos(angle) * r]
    }
    frame.beam(corner(0, 0), corner(0, 2.22), 0.18, 0.178, wood[1])
    const [x, , z] = corner(0, 0)
    frame.stone([x, 0.08, z], [0.253, 0.206, 0.233], stones[i]!)
    for (let j = 0; j < 2; j++) {
      const y = 0.28 + 0.896 * j
      frame.beam(corner(0, y), corner(1, y), 0.102, 0.121, bark)
      frame.beam(corner(0, y, 0.045), corner(1, y + 0.886, 0.045), 0.072, 0.12, rim)
      frame.beam(corner(1, y, -0.046), corner(0, y + 0.886, -0.046), 0.071, 0.116, wood[1])
      frame.stone(corner(0, y, 0.082), [0.044, 0.044, 0.044], iron)
    }
    frame.beam(corner(0, 1.777), corner(0, 2.19, 0.354), 0.11, 0.135, bark)

    const theta = i * Math.PI / 2
    windowFrame(frame, glass, [0.61 * Math.sin(theta), 2.92, 0.61 * Math.cos(theta)], theta, 1.076, 0.546)
    const edge = (u: number, y: number, d: number): Point =>
      [d * Math.sin(theta) + u * Math.cos(theta), y, d * Math.cos(theta) - u * Math.sin(theta)]
    for (const u of [-0.982, -0.327, 0.327]) {
      frame.beam(edge(u, 2.273, 0.982), edge(u, 2.681, 0.982), 0.075, 0.075, bark)
      frame.pole(edge(u, 2.662, 0.982), edge(u, 2.695, 0.982), 0.057, honey)
    }
    for (const h of [2.466, 2.636]) {
      frame.beam(edge(-0.994, h, 0.982), edge(0.994, h, 0.982), 0.079, 0.056, h < 2.5 ? rim : honey)
    }
    frame.beam(edge(-1.058, 2.255, 1.025), edge(1.058, 2.255, 1.025), 0.076, 0.134, rim)
    frame.beam(edge(0.588, 2.334, 0.588), edge(0.588, 3.286, 0.588), 0.116, 0.116, bark)
    frame.pole(edge(0.847, 3.278, 0.847), [0, 3.805, 0], 0.033, 0xff9050)
    for (const u of [-0.456, 0, 0.456]) frame.pole(edge(u, 3.278, 0.847), [0, 3.805, 0], 0.016, 0xff7c49)
  }
  frame.beam([0, 2.235, -1.026], [0, 2.235, 1.026], 2.057, 0.156, wood[0])
  frame.beam([0, 2.445, -0.611], [0, 2.445, 0.611], 1.224, 0.262, wood[2])
  frame.beam([0, 3.23, -0.833], [0, 3.23, 0.833], 1.664, 0.112, shadow)
  const hip = new THREE.ConeGeometry(1.205, 0.534, 4, 1, false, Math.PI / 4)
  frame.add(hip, ember, [0, 3.536, 0], [1, 1, 1])
  frame.pole([0, 3.74, 0], [0, 4.146, 0], 0.031, shadow)
  frame.stone([0, 3.92, 0], [0.069, 0.069, 0.069], honey)
}

function buildBridge(frame: Joinery) {
  // Match the walker's parabola by placing the *top* of each plank on it.
  const deck = (x: number) => 0.12 + 0.68 * (1 - (x / 2.2) ** 2)
  const point = (x: number, rise: number, z: number): Point => [x, deck(x) + rise, z]
  const count = 24
  const step = 4.4 / count
  for (let i = 0; i < count; i++) {
    const a = i * step - 2.2
    const b = a + step
    // Offset along the plank normal so the end boards meet edge to edge.
    const slope = (deck(b) - deck(a)) / step
    const offset = 0.0465 / Math.hypot(1, slope)
    const center = (x: number): Point => [x + slope * offset, deck(x) - offset, 0]
    frame.beam(center(a - 0.0005), center(b + 0.0005),
      1.45, 0.093, [0xe69742, 0xf5ae57, 0xec9942, 0xd88538][i % 4]!)
    frame.beam(point(a, -0.004, -0.724), point(a, -0.004, 0.724), 0.011, 0.012, 0xa95a2c)
    for (const s of sides) {
      const z = 0.66 * s
      // Recess the central span of the stringer to form the underside arch.
      const underside = (x: number) => point(x, -0.149 - 0.153 * (x / 2.2) ** 2, z)
      frame.beam(underside(a - 0.012), underside(b + 0.012), 0.173, 0.218 + 0.31 * (a / 2.2) ** 2, bark)
      frame.beam(point(a - 0.005, -0.092, z), point(b + 0.005, -0.092, z), 0.208, 0.105, wood[2])
      for (const rise of [0.342, 0.665]) {
        frame.beam(point(a - 0.007, rise, z), point(b + 0.007, rise, z),
          0.094, 0.096, rise > 0.5 ? rim : wood[2])
      }
      frame.pole(point(a - 0.006, 0.71, z), point(b + 0.006, 0.71, z), 0.027, honey)
    }
  }
  for (const s of sides) {
    for (let i = 0; i <= 6; i++) {
      const x = 4.318 * (i / 6 - 0.5)
      const z = 0.66 * s
      frame.beam(point(x, -0.117, z), point(x, 0.809, z), 0.134, 0.126, wood[1])
      frame.beam(point(x, 0.77, z), point(x, 0.839, z), 0.149, 0.141, honey)
      for (const rise of [0.342, 0.665]) {
        frame.pole(point(x, rise, z + 0.056 * s), point(x, rise, z + 0.081 * s), 0.027, iron)
      }
    }
    for (const j of sides) {
      frame.stone([s * 2.06, -0.131, 0.583 * j], [0.321, 0.283, 0.276], stones[0])
      frame.stone([s * 1.822, -0.146, 0.665 * j], [0.244, 0.241, 0.201], stones[4])
    }
  }
}

function buildPortal(frame: Joinery) {
  // Each stone spans the full tunnel depth. The opening is empty geometry,
  // so it stays transparent from either approach.
  const spring = 1.335
  const inner = 0.864
  const angle = Math.PI / 13
  for (let i = 0; i < 13; i++) {
    const a = i * angle + 0.002
    const b = (i + 1) * angle - 0.002
    const r = i === 6 ? 1.47 : 1.347 + 0.021 * Math.cos(i * 3)
    const depth = i === 6 ? 1.198 : 1.084 + 0.033 * Math.sin(i * 1.75)
    const shape = new THREE.Shape()
    const at = (t: number, radius: number) => new THREE.Vector2(Math.cos(t) * radius, Math.sin(t) * radius)
    shape.setFromPoints([at(a, inner), at(a, r), at(b, r), at(b, inner)])
    const archStone = new THREE.ExtrudeGeometry(shape, {
      depth, bevelEnabled: true, bevelSegments: 1, bevelSize: 0.027, bevelOffset: -0.027, bevelThickness: 0.034,
    })
    frame.add(archStone, i === 6 ? 0xe1c599 : [0xc8b6a1, 0xbdad9d, 0xafa197, 0xdcc3a0][i % 4]!,
      [0, spring, -depth / 2], [1, 1, 1])
    // A recessed second course casts a cool band of shade inside the arch.
    const lining = new THREE.Shape([at(a, inner - 0.022), at(a, inner + 0.054), at(b, inner + 0.054), at(b, inner - 0.022)])
    frame.add(new THREE.ExtrudeGeometry(lining, { depth: 0.85, bevelEnabled: false }),
      i % 2 ? 0x544e54 : 0x5d5b61, [0, spring, -0.425], [1, 1, 1])
  }
  for (const s of sides) {
    for (let i = 0; i < 4; i++) {
      const x = s * (1.115 + (i % 2) * 0.023)
      const y = (i + 0.5) * spring / 4
      const z = 0.557 + 0.023 * (i % 2)
      frame.beam([x, y, -0.55], [x, y, z], 0.55, spring / 4 - 0.008, stones[(i + 2) % 5]!)
      frame.beam([x - 0.223, y + 0.145, z], [x + 0.223, y + 0.145, z], 0.012, 0.025, 0xd2b997)
      frame.beam([s * 0.864, y, -0.425], [s * 0.864, y, 0.425], 0.052, spring / 4 - 0.006, 0x5d5b61)
    }
    frame.stone([s * 1.228, 0.103, 0.497], [0.227, 0.285, 0.237], stones[4])
    frame.stone([s * 1.226, 0.306, 0.489], [0.21, 0.089, 0.197], 0x90af31)
  }
  // A small gilded pine relief on the keystone.
  for (let i = 0; i < 3; i++) {
    const h = 2.399 + 0.079 * i
    frame.pole([0, h, 0.639], [0, h + 0.141, 0.639], 0.102 - 0.022 * i, 0x946233, peg)
  }
}

function buildZipline(frame: Joinery, carriage: Joinery) {
  const radius = 0.814
  for (const side of sides) {
    const x = side * 1.6
    const deck = side < 0 ? 2.078 : 1.648
    const height = side < 0 ? 4.692 : 4.165
    const radial = (a: number, y: number, r = radius): Point =>
      [x + r * Math.sin(a), y, r * Math.cos(a)]
    frame.pole([x, 0, 0], [x, height, 0], 0.433, 0x87401e, post)
    // Flared roots and long, irregular ridges catch the side light.
    for (let i = 0; i < 11; i++) {
      const a = i * tau / 11
      const tint = [0x9f5526, 0x6a321f, 0xb75c28, 0x76351b][i % 4]!
      frame.pole(radial(a, 0.072, 0.657), radial(a, 0.96 + 0.143 * (i % 3), 0.315), 0.169, tint, peg)
      frame.pole(radial(a, 0.04, 0.423), radial(a + 0.156, height - 0.042, 0.33),
        0.052 + (i % 3) * 0.017, tint, post)
    }
    for (let i = 0; i < 10; i++) {
      const a = i * tau / 10
      const b = (i + 1) * tau / 10
      frame.beam(radial(a, deck - 0.482, 0.405), radial(a, deck - 0.069), 0.119, 0.112, wood[1])
      frame.beam(radial(a, deck - 0.06), radial(b, deck - 0.06), 0.117, 0.153, rim)
      frame.beam(radial(a, deck), radial(a, deck + 0.454), 0.069, 0.07, wood[2])
      // Leave room to climb onto each platform.
      if (i === 0 || i === 9) continue
      for (const h of [0.194, 0.393]) {
        frame.beam(radial(a, deck + h), radial(b, deck + h), 0.077, 0.06, h < 0.3 ? rim : honey)
      }
    }
    frame.pole([x, deck - 0.135, 0], [x, deck, 0], 0.812, 0xbf6a2a)
    frame.pole([x, deck + 1, 0], [x - side * 0.597, deck + 1, 0], 0.079, iron)
    frame.pole([x, deck + 0.915, 0], [x, deck + 1.082, 0], 0.471, bark)
    for (const h of [0.932, 1.058]) frame.pole([x, deck + h, 0], [x, deck + h + 0.043, 0], 0.476, rim)
    if (side < 0) {
      const ladder = (u: number, t: number): Point => [x + u, t * deck, 1.429 - t * 0.608]
      for (const s of sides) frame.beam(ladder(0.235 * s, 0), ladder(0.235 * s, 1.055), 0.076, 0.085, rim)
      for (let i = 1; i < 9; i++) {
        frame.pole(ladder(-0.254, i / 9), ladder(0.254, i / 9), 0.038, honey)
      }
    } else {
      // Wind the staircase around the front, ending at the gap in the railing.
      const stepAngle = (i: number) => (i - 10) * 0.153
      for (let i = 0; i < 12; i++) {
        const a = stepAngle(i)
        const y = (i + 1) * deck / 13
        frame.beam(radial(a, y, 0.358), radial(a, y, 0.934), 0.165, 0.081, i % 2 ? rim : honey)
        if (i % 2 === 0) {
          frame.beam(radial(a, y - 0.223, 0.391), radial(a, y, 0.811), 0.073, 0.077, wood[0])
          frame.beam(radial(a, y, 0.91), radial(a, y + 0.313, 0.91), 0.042, 0.042, wood[1])
          frame.beam(radial(a, y + 0.31, 0.91), radial(stepAngle(i + 2), y + 0.31 + 2 * deck / 13, 0.91),
            0.043, 0.049, rim)
        }
      }
    }
  }

  // Both the rendered cable and trolley use the same sag and anchor heights.
  const cable = (t: number): Point => [-1.073 + 2.146 * t, 3.078 - 0.43 * t - 0.183 * 4 * t * (1 - t), 0]
  for (let i = 0; i < 24; i++) frame.pole(cable(i / 24), cable((i + 1) / 24), 0.026, iron)
  carriage.beam([-0.138, 0, 0], [0.138, 0, 0], 0.197, 0.181, ember)
  carriage.pole([0, 0, -0.119], [0, 0, 0.119], 0.068, iron)
  carriage.pole([0, 0, -0.127], [0, 0, 0.127], 0.032, honey)
  carriage.pole([0, -0.055, 0], [0, -0.205, 0], 0.035, iron)
  for (const s of sides) carriage.pole([0, -0.161, 0], [s * 0.168, -0.409, 0], 0.023, iron)
  carriage.pole([-0.204, -0.409, 0], [0.204, -0.409, 0], 0.039, rim)
  return cable
}

export function buildLandmarks(groups: Record<LandmarkId, THREE.Group>) {
  const timber = new THREE.MeshLambertMaterial({ vertexColors: true })
  const light = new THREE.MeshBasicMaterial({ vertexColors: true, toneMapped: false })
  function build(id: LandmarkId, make: (frame: Joinery, glass: Joinery) => void) {
    const frame = new Joinery()
    const glass = new Joinery()
    make(frame, glass)
    frame.attach(groups[id], timber)
    if (glass.positions.length) glass.attach(groups[id], light)
  }

  build('cabin', buildCabin)
  build('watchtower', buildTower)
  build('bridge', buildBridge)
  build('mountain', buildPortal)
  const zipline = new Joinery()
  const carriage = new Joinery()
  const cable = buildZipline(zipline, carriage)
  zipline.attach(groups.zipline, timber)
  const trolley = carriage.attach(groups.zipline, timber)
  // The landscape shadow map is cached at startup for the static trees.
  trolley.castShadow = false

  function animate(elapsed: number, dark: boolean) {
    // Ease the pulley into each stop and let its handle swing on reversal.
    const phase = elapsed * 0.86
    trolley.position.set(...cable(0.5 + 0.395 * Math.sin(phase)))
    trolley.rotation.z = -0.092 * Math.sin(phase - 0.35)
    light.color.setRGB(1, dark ? 0.78 + 0.05 * Math.sin(elapsed * 2.84) : 1, dark ? 0.45 : 0.92)
  }
  animate(0, false)
  return animate
}
