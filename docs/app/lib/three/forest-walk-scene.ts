import * as THREE from 'three'
import { createLumberjackGopher } from './lumberjack-gopher'
import { plantForest } from './park-flora'

export interface ForestWalkOptions {
  canvas: HTMLCanvasElement
  container: HTMLElement
  dark: boolean
  onHop?: () => void
}

export interface ForestWalkScene {
  hop(): void
  setSpeed(speed: number): void
  setDark(dark: boolean): void
  setFireflies(enabled: boolean): void
  dispose(): void
}

function woodland(world: THREE.Group) {
  const verge = new THREE.Group()
  world.add(verge)
  const trees: [number, number, number, number][] = []
  const meadows: [number, number, number, number][] = []
  const loop = 28
  for (let i = 0; i < loop; i++) {
    const side = i % 2 === 0 ? -1 : 1
    const x = 2.54 + Math.floor(i / 2) % 3 * 1.41 + 0.21 * Math.sin(i * 4.28)
    const z = i - loop / 2
    const height = 3.44 + 0.92 * Math.sin(i * 1.53)
    trees.push([side * x, 0, z, height])
    trees.push([-side * (8.38 + 1.47 * Math.cos(i)), 0, z, 4.76 + 0.94 * Math.sin(i * 2.32)])
    for (let j = 0; j < 7; j++) {
      const angle = i * 4.31 + j * 2.4
      const reach = 1.55 + 0.421 * j + 0.19 * Math.sin(angle)
      meadows.push([side * reach, 0, z + Math.cos(angle), 1.08 + j * 0.145 + 0.21 * Math.cos(angle)])
    }
  }
  const breeze = plantForest(verge, trees, meadows)
  const shade = new THREE.InstancedMesh(
    new THREE.CircleGeometry(1, 16).rotateX(-Math.PI / 2),
    new THREE.MeshBasicMaterial({ color: 0x0b371f, transparent: true, opacity: 0.3, depthWrite: false }),
    trees.length,
  )
  const matrix = new THREE.Matrix4()
  trees.forEach(([x, , z, height], i) => {
    shade.setMatrixAt(i, matrix.makeScale(height * 0.4, 1, height * 0.26).setPosition(x + 0.18, 0.008, z))
  })
  verge.add(shade)

  // Scroll all the batches along the trail, preserving the planted rotations
  // and scales. No new trees or meshes are allocated as the path loops.
  const batches = verge.children.filter(node => node instanceof THREE.InstancedMesh).map(mesh => {
    mesh.instanceMatrix.setUsage(THREE.DynamicDrawUsage)
    mesh.frustumCulled = false // Initial bounds move as instances wrap.
    return { mesh, original: mesh.instanceMatrix.array.slice() }
  })
  const forward = new THREE.Vector3()
  const up = new THREE.Vector3(0, 1, 0)
  const scale = new THREE.Vector3()
  let travel = 0
  return (time: number, distance: number, camera: THREE.Camera) => {
    breeze(time)
    travel = (travel + distance) % loop
    forward.copy(camera.position).setY(0).normalize().applyAxisAngle(up, -world.rotation.y)
    for (const { mesh, original } of batches) {
      for (let i = 0; i < mesh.count; i++) {
        matrix.fromArray(original, 16 * i)
        const x = matrix.elements[12]
        const z = THREE.MathUtils.euclideanModulo(matrix.elements[14] + travel + loop / 2, loop) - loop / 2
        matrix.elements[14] = z
        // Open a sightline to Timber as the visitor rotates the camera.
        const ahead = x * forward.x + z * forward.z
        if ((matrix.elements[5] > 2.35 || mesh === shade) && ahead > 1 && ahead < 9) {
          const clearance = Math.abs(x * forward.z - z * forward.x)
          const size = THREE.MathUtils.smoothstep(clearance, 0.68, 2.18)
          matrix.scale(scale.setScalar(Math.max(0.001, size)))
        }
        mesh.setMatrixAt(i, matrix)
      }
      mesh.instanceMatrix.needsUpdate = true
    }
  }
}

export function createForestWalkScene(opts: ForestWalkOptions): ForestWalkScene {
  const { canvas, container } = opts
  const renderer = new THREE.WebGLRenderer({ canvas, antialias: true, alpha: true, powerPreference: 'high-performance' })
  renderer.setPixelRatio(Math.min(window.devicePixelRatio || 1, 2))
  renderer.setClearColor(0x000000, 0)

  const scene = new THREE.Scene()
  const fog = new THREE.FogExp2(opts.dark ? 0x06130e : 0xeaf4ed, 0.042)
  scene.fog = fog

  const camera = new THREE.PerspectiveCamera(36, 1, 0.1, 80)
  camera.position.set(3.2, 2.45, 7.2)

  // Lights
  const hemi = new THREE.HemisphereLight(opts.dark ? 0xacc8ff : 0xfffbeb, opts.dark ? 0x518297 : 0x14532d, opts.dark ? 1.25 : 1.7)
  scene.add(hemi)
  const sun = new THREE.DirectionalLight(opts.dark ? 0xbddeff : 0xfff7ed, opts.dark ? 1.7 : 2.2)
  sun.position.set(-5, 9, 6)
  scene.add(sun)
  const rim = new THREE.DirectionalLight(0xfbbf24, opts.dark ? 1.15 : 0.65)
  rim.position.set(6, 4, -5)
  scene.add(rim)

  // Celestial Day/Night Sky Props (Sun in Day, Glowing Moon + Starfield at Night)
  const sunOrb = new THREE.Mesh(
    new THREE.SphereGeometry(0.95, 20, 20),
    new THREE.MeshBasicMaterial({ color: 0xfde047 }),
  )
  sunOrb.position.set(-4.5, 5.2, -13)
  sunOrb.visible = !opts.dark
  scene.add(sunOrb)

  const moonGroup = new THREE.Group()
  const moonOrb = new THREE.Mesh(
    new THREE.SphereGeometry(0.82, 20, 20),
    new THREE.MeshBasicMaterial({ color: 0xfef3c7 }),
  )
  const moonHalo = new THREE.Mesh(
    new THREE.SphereGeometry(1.18, 16, 16),
    new THREE.MeshBasicMaterial({ color: 0xfbbf24, transparent: true, opacity: 0.16 }),
  )
  moonGroup.add(moonOrb, moonHalo)
  moonGroup.position.set(4.6, 5.1, -13.5)
  moonGroup.visible = opts.dark
  scene.add(moonGroup)

  // A shared round falloff keeps nearby fireflies soft at high pixel ratios.
  const glowPixels = new Uint8Array(32 * 32 * 4).fill(255)
  for (let i = 0; i < 32 * 32; i++) {
    const d = Math.hypot(i % 32 - 15.5, Math.floor(i / 32) - 15.5) / 16
    glowPixels[4 * i + 3] = 255 * (1 - THREE.MathUtils.smoothstep(d, 0.07, 1)) ** 2
  }
  const glow = new THREE.DataTexture(glowPixels, 32, 32)
  glow.minFilter = glow.magFilter = THREE.LinearFilter
  glow.needsUpdate = true
  const STAR_COUNT = 90
  const starPos = new Float32Array(STAR_COUNT * 3)
  for (let i = 0; i < STAR_COUNT; i++) {
    starPos[i * 3] = (Math.random() - 0.5) * 28
    starPos[i * 3 + 1] = 2.6 + Math.random() * 7.5
    starPos[i * 3 + 2] = -10 - Math.random() * 14
  }
  const starGeo = new THREE.BufferGeometry()
  starGeo.setAttribute('position', new THREE.BufferAttribute(starPos, 3))
  const starMat = new THREE.PointsMaterial({ map: glow, color: 0xe2e8f0, size: 0.24, transparent: true, opacity: 0.85 })
  const stars = new THREE.Points(starGeo, starMat)
  stars.visible = opts.dark
  scene.add(stars)

  // World root (orbitable by dragging)
  const world = new THREE.Group()
  scene.add(world)

  // Mossy Forest Ground + Winding Trail
  const groundMat = new THREE.MeshStandardMaterial({ color: opts.dark ? 0x16412f : 0x92bd42, roughness: 0.95 })
  const ground = new THREE.Mesh(new THREE.CircleGeometry(18, 32), groundMat)
  ground.rotation.x = -Math.PI / 2
  world.add(ground)

  const trailMat = new THREE.MeshLambertMaterial({ color: opts.dark ? 0x4e3a2c : 0xf5c681, vertexColors: true })
  const trailGeometry = new THREE.PlaneGeometry(2.12, 34, 8, 68)
  const path = trailGeometry.getAttribute('position')
  const tint = []
  for (let i = 0; i < path.count; i++) {
    const x = path.getX(i), z = path.getY(i)
    const edge = Math.abs(x) ** 5
    const bend = 0.23 * Math.sin(z * 0.85) + 0.058 * edge * Math.cos(4.1 * z)
    path.setX(i, x + bend)
    const light = 0.92 - 0.26 * edge + 0.075 * Math.cos(i * 2.37)
    tint.push(light, light, light)
  }
  trailGeometry.setAttribute('color', new THREE.Float32BufferAttribute(tint, 3))
  const trail = new THREE.Mesh(trailGeometry, trailMat)
  trail.rotation.x = -Math.PI / 2
  trail.position.y = 0.015
  world.add(trail)

  // Soft contact shadow under Gopher
  const shadow = new THREE.Mesh(
    new THREE.PlaneGeometry(3.05, 2.24),
    new THREE.MeshBasicMaterial({ map: glow, color: 0x020b07, transparent: true, opacity: 0.55, depthWrite: false }),
  )
  shadow.rotation.x = -Math.PI / 2
  shadow.position.y = 0.025
  world.add(shadow)

  // Lumberjack Gopher Hero
  const gopher = createLumberjackGopher(0.92)
  gopher.root.position.set(0, 0.02, 0.2)
  gopher.root.rotation.y = 0.22
  world.add(gopher.root)

  const scrollWoodland = woodland(world)

  // A sawn stump with growth rings and a few luminous mushrooms at the verge.
  const stump = new THREE.Mesh(
    new THREE.CylinderGeometry(0.38, 0.44, 0.32, 13),
    new THREE.MeshLambertMaterial({ color: 0x784128, flatShading: true }),
  )
  stump.position.set(-1.6, 0.16, 1.3)
  world.add(stump)
  const cut = new THREE.Mesh(new THREE.CircleGeometry(0.343, 16), new THREE.MeshLambertMaterial({ color: 0xe8a860 }))
  cut.rotation.x = -Math.PI / 2
  cut.position.y = 0.161
  stump.add(cut)
  const wood = new THREE.MeshLambertMaterial({ color: 0xaf6634 })
  for (const r of [0.068, 0.151, 0.248]) {
    const ring = new THREE.Mesh(new THREE.RingGeometry(r, r + 0.012, 15), wood)
    ring.position.set(-0.024, 0.009, 0.002)
    cut.add(ring)
  }
  const stem = new THREE.CylinderGeometry(0.041, 0.067, 0.193, 8)
  const cap = new THREE.SphereGeometry(0.152, 14, 8, 0, Math.PI * 2, 0, Math.PI * 0.56).scale(1, 0.73, 1)
  const cream = new THREE.MeshLambertMaterial({ color: 0xffe5bb })
  const caps = [0x23c995, 0xf7a733].map(color => new THREE.MeshLambertMaterial({ color, emissive: color, emissiveIntensity: 0.39 }))
  for (let i = 0; i < 6; i++) {
    const mushroom = new THREE.Mesh(stem, cream)
    const hat = new THREE.Mesh(cap, caps[i % 2])
    hat.position.y = 0.083
    mushroom.add(hat)
    mushroom.position.set((i % 2 === 0 ? -1 : 1) * (1.45 + (i % 3) * 0.4), 0.096, -4 + i * 1.8)
    world.add(mushroom)
  }

  // Drifting Fireflies / Sunlit Forest Motes
  const FIREFLY_COUNT = 160
  const ffPos = new Float32Array(FIREFLY_COUNT * 3)
  const ffVel = new Float32Array(FIREFLY_COUNT * 3)
  const ffCol = new Float32Array(FIREFLY_COUNT * 3)
  const cGold = new THREE.Color(0xfbbf24)
  const cEmerald = new THREE.Color(0x34d399)
  for (let i = 0; i < FIREFLY_COUNT; i++) {
    ffPos[i * 3] = (Math.random() - 0.5) * 14
    ffPos[i * 3 + 1] = 0.3 + Math.random() * 4.5
    ffPos[i * 3 + 2] = (Math.random() - 0.5) * 18
    ffVel[i * 3] = (Math.random() - 0.5) * 0.4
    ffVel[i * 3 + 1] = 0.2 + Math.random() * 0.5
    ffVel[i * 3 + 2] = 0.8 + Math.random() * 1.2
    const c = i % 3 === 0 ? cGold : cEmerald
    ffCol[i * 3] = c.r
    ffCol[i * 3 + 1] = c.g
    ffCol[i * 3 + 2] = c.b
  }
  const ffGeo = new THREE.BufferGeometry()
  ffGeo.setAttribute('position', new THREE.BufferAttribute(ffPos, 3))
  ffGeo.setAttribute('color', new THREE.BufferAttribute(ffCol, 3))
  const ffMat = new THREE.PointsMaterial({
    map: glow,
    size: 0.22,
    vertexColors: true,
    transparent: true,
    opacity: opts.dark ? 0.92 : 0.55,
    blending: THREE.AdditiveBlending,
    depthWrite: false,
  })
  const fireflies = new THREE.Points(ffGeo, ffMat)
  world.add(fireflies)

  // One draw call for the woodchips and leaves released by a chop.
  const chips = new THREE.InstancedMesh(
    new THREE.OctahedronGeometry(0.08).scale(1, 0.48, 0.21),
    new THREE.MeshLambertMaterial(),
    44,
  )
  chips.instanceMatrix.setUsage(THREE.DynamicDrawUsage)
  chips.frustumCulled = false
  chips.visible = false
  world.add(chips)
  const chipPose = new THREE.Object3D()
  const particles = Array.from({ length: chips.count }, (_, i) => {
    chips.setColorAt(i, new THREE.Color(i % 2 === 0 ? 0x34d399 : i % 3 === 0 ? 0xfbbf24 : 0xd99b52))
    return { position: new THREE.Vector3(), velocity: new THREE.Vector3() }
  })
  let burstLife = 0
  function spawnBurst() {
    burstLife = 1
    chips.visible = true
    for (const chip of particles) {
      chip.position.set((Math.random() - 0.5) * 0.6, 0.9 + Math.random() * 0.6, 0.2)
      const angle = Math.random() * Math.PI * 2
      const spd = 1.6 + Math.random() * 2.8
      chip.velocity.set(Math.cos(angle) * spd, 2.2 + Math.random() * 2.6, Math.sin(angle) * spd)
    }
  }

  // Interaction state
  let speed = 0.7
  let chopProgress = 0
  let lookX = 0
  let lookY = 0
  let targetYaw = 0
  let currentYaw = 0
  let dragging = false
  let dragStartX = 0
  let dragStartYaw = 0
  let dragMoved = false
  let visible = true
  let disposed = false
  let dirty = true

  const onPointerDown = (e: PointerEvent) => {
    dragging = true
    dragMoved = false
    dragStartX = e.clientX
    dragStartYaw = targetYaw
  }
  const onPointerMove = (e: PointerEvent) => {
    if (!dragging && e.target !== canvas) return
    const rect = container.getBoundingClientRect()
    lookX = THREE.MathUtils.clamp((e.clientX - rect.left) / Math.max(rect.width, 1) * 2 - 1, -1, 1)
    lookY = THREE.MathUtils.clamp(1 - (e.clientY - rect.top) / Math.max(rect.height, 1) * 2, -1, 1)
    if (dragging) {
      const dx = e.clientX - dragStartX
      if (Math.abs(dx) > 4) dragMoved = true
      targetYaw = dragStartYaw + dx * 0.009
      dirty = true
    }
  }
  const onPointerUp = () => {
    if (dragging && !dragMoved) {
      triggerHop()
    }
    dragging = false
  }

  const onCancel = () => { dragging = false }
  const reduced = window.matchMedia('(prefers-reduced-motion: reduce)')
  const invalidate = () => { dirty = true }
  reduced.addEventListener('change', invalidate)
  function triggerHop() {
    if (disposed) return
    if (!reduced.matches) {
      chopProgress = 0.001
      spawnBurst()
    }
    opts.onHop?.()
  }

  canvas.addEventListener('pointerdown', onPointerDown)
  window.addEventListener('pointermove', onPointerMove)
  window.addEventListener('pointerup', onPointerUp)
  window.addEventListener('pointercancel', onCancel)

  // Resize observer
  const resize = () => {
    const w = Math.max(container.clientWidth, 1)
    const h = Math.max(container.clientHeight, 1)
    camera.aspect = w / h
    // Leave room for the axe on very narrow cards without shrinking the
    // character across the rest of the layout.
    camera.fov = 36 * Math.max(1, 0.7 / camera.aspect)
    camera.updateProjectionMatrix()
    renderer.setSize(w, h, false)
    dirty = true
  }
  const ro = new ResizeObserver(resize)
  ro.observe(container)
  resize()

  const io = new IntersectionObserver((entries) => {
    visible = entries[0]?.isIntersecting ?? true
  })
  io.observe(container)

  let last = performance.now()
  let elapsed = 0
  let gait = 0
  let rafId = 0

  const animate = (now: number) => {
    if (disposed) return
    rafId = requestAnimationFrame(animate)
    if (!visible || (reduced.matches && !dirty)) {
      last = now
      return
    }
    dirty = false
    const still = reduced.matches
    const dt = still ? 0 : THREE.MathUtils.clamp((now - last) / 1000, 0, 0.05)
    last = now
    elapsed += dt
    gait += dt * (0.55 + speed * 0.53)
    if (still) {
      chopProgress = 0
      chips.visible = false
      burstLife = 0
    }

    // Smooth orbit + gentle pointer sway
    currentYaw = THREE.MathUtils.lerp(currentYaw, targetYaw, still ? 1 : 0.08)
    world.rotation.y = currentYaw + (still ? 0 : lookX * 0.12)
    camera.position.y = still ? 2.35 : THREE.MathUtils.lerp(camera.position.y, 2.35 + lookY * 0.25, 0.06)
    camera.lookAt(0, 1.05, 0)

    // Advance chop/hop animation
    if (chopProgress > 0) {
      chopProgress += dt * 1.45
      if (chopProgress >= 1) chopProgress = 0
    }
    const stride = speed > 0 ? 0.49 + speed * 0.42 : 0
    gopher.update(still ? 0 : gait, still ? 0 : stride, chopProgress, still ? 0 : lookX, still ? 0 : lookY)
    shadow.scale.setScalar(1 - 0.36 * Math.sin(chopProgress * Math.PI))
    scrollWoodland(elapsed, speed > 0 ? (1.4 + speed * 2.8) * dt : 0, camera)

    // Update fireflies
    if (fireflies.visible && !still) {
      const posAttr = ffGeo.getAttribute('position') as THREE.BufferAttribute
      for (let i = 0; i < FIREFLY_COUNT; i++) {
        let x = posAttr.getX(i) + Math.sin(elapsed + i) * 0.2 * dt
        let y = posAttr.getY(i) + Math.cos(elapsed * 1.3 + i) * 0.25 * dt
        let z = posAttr.getZ(i) + (ffVel[i * 3 + 2] ?? 1) * (0.5 + speed) * dt
        if (z > 9) z = -9
        if (y < 0.25) y = 4.2
        if (y > 4.8) y = 0.4
        posAttr.setXYZ(i, x, y, z)
      }
      posAttr.needsUpdate = true
    }

    if (burstLife > 0) {
      burstLife = Math.max(0, burstLife - dt * 1.2)
      chips.visible = burstLife > 0
      chipPose.scale.setScalar(burstLife)
      for (const [i, chip] of particles.entries()) {
        chip.velocity.y -= 7.5 * dt
        chip.position.addScaledVector(chip.velocity, dt)
        chipPose.position.copy(chip.position)
        chipPose.rotation.set(elapsed * 8 + i, elapsed * 6, i * 2.4)
        chipPose.updateMatrix()
        chips.setMatrixAt(i, chipPose.matrix)
      }
      chips.instanceMatrix.needsUpdate = true
    }

    renderer.render(scene, camera)
  }
  rafId = requestAnimationFrame(animate)

  return {
    hop: triggerHop,
    setSpeed(s: number) {
      speed = Math.max(0, Math.min(2.2, s))
    },
    setDark(dark: boolean) {
      dirty = true
      fog.color.setHex(dark ? 0x06130e : 0xeaf4ed)
      hemi.color.setHex(dark ? 0xacc8ff : 0xfffbeb)
      hemi.groundColor.setHex(dark ? 0x518297 : 0x14532d)
      hemi.intensity = dark ? 1.25 : 1.7
      sun.color.setHex(dark ? 0xbddeff : 0xfff7ed)
      sun.intensity = dark ? 1.7 : 2.2
      rim.intensity = dark ? 1.15 : 0.65
      groundMat.color.setHex(dark ? 0x16412f : 0x92bd42)
      trailMat.color.setHex(dark ? 0x4e3a2c : 0xf5c681)
      ffMat.opacity = dark ? 0.92 : 0.55
      sunOrb.visible = !dark
      moonGroup.visible = dark
      stars.visible = dark
    },
    setFireflies(enabled: boolean) {
      fireflies.visible = enabled
      dirty = true
    },
    dispose() {
      if (disposed) return
      disposed = true
      cancelAnimationFrame(rafId)
      ro.disconnect()
      io.disconnect()
      reduced.removeEventListener('change', invalidate)
      canvas.removeEventListener('pointerdown', onPointerDown)
      window.removeEventListener('pointermove', onPointerMove)
      window.removeEventListener('pointerup', onPointerUp)
      window.removeEventListener('pointercancel', onCancel)
      const geometries = new Set<THREE.BufferGeometry>()
      const materials = new Set<THREE.Material>()
      scene.traverse(node => {
        if (node instanceof THREE.InstancedMesh) node.dispose()
        if (!(node instanceof THREE.Mesh || node instanceof THREE.Points)) return
        geometries.add(node.geometry)
        for (const material of [node.material].flat()) materials.add(material)
      })
      geometries.forEach(geometry => geometry.dispose())
      materials.forEach(material => material.dispose())
      glow.dispose()
      renderer.dispose()
    },
  }
}
