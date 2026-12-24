import * as THREE from 'three'
import { createLumberjackGopher } from './lumberjack-gopher'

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

function makePineTree(scale = 1): THREE.Group {
  const g = new THREE.Group()
  g.scale.setScalar(scale)

  const trunk = new THREE.Mesh(
    new THREE.CylinderGeometry(0.14, 0.22, 0.9, 6),
    new THREE.MeshStandardMaterial({ color: 0x6b4423, roughness: 0.9 }),
  )
  trunk.position.y = 0.45
  g.add(trunk)

  const greens = [0x14532d, 0x166534, 0x15803d]
  const tiers = [
    { r: 1.05, h: 1.35, y: 1.35 },
    { r: 0.82, h: 1.2, y: 2.15 },
    { r: 0.56, h: 1.0, y: 2.85 },
  ]
  tiers.forEach((t, idx) => {
    const cone = new THREE.Mesh(
      new THREE.ConeGeometry(t.r, t.h, 7),
      new THREE.MeshStandardMaterial({ color: greens[idx], roughness: 0.82 }),
    )
    cone.position.y = t.y
    g.add(cone)
  })
  return g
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
  const hemi = new THREE.HemisphereLight(opts.dark ? 0x6ee7b7 : 0xfffbeb, opts.dark ? 0x071a12 : 0x14532d, opts.dark ? 1.25 : 1.7)
  scene.add(hemi)
  const sun = new THREE.DirectionalLight(opts.dark ? 0xa7f3d0 : 0xfff7ed, opts.dark ? 1.7 : 2.2)
  sun.position.set(5, 9, 6)
  scene.add(sun)
  const rim = new THREE.DirectionalLight(0xfbbf24, opts.dark ? 1.15 : 0.65)
  rim.position.set(-6, 4, -5)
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

  const STAR_COUNT = 90
  const starPos = new Float32Array(STAR_COUNT * 3)
  for (let i = 0; i < STAR_COUNT; i++) {
    starPos[i * 3] = (Math.random() - 0.5) * 28
    starPos[i * 3 + 1] = 2.6 + Math.random() * 7.5
    starPos[i * 3 + 2] = -10 - Math.random() * 14
  }
  const starGeo = new THREE.BufferGeometry()
  starGeo.setAttribute('position', new THREE.BufferAttribute(starPos, 3))
  const starMat = new THREE.PointsMaterial({ color: 0xe2e8f0, size: 0.12, transparent: true, opacity: 0.85 })
  const stars = new THREE.Points(starGeo, starMat)
  stars.visible = opts.dark
  scene.add(stars)

  // World root (orbitable by dragging)
  const world = new THREE.Group()
  scene.add(world)

  // Mossy Forest Ground + Winding Trail
  const groundMat = new THREE.MeshStandardMaterial({ color: opts.dark ? 0x0d2b1d : 0x86c99b, roughness: 0.95 })
  const ground = new THREE.Mesh(new THREE.CircleGeometry(18, 32), groundMat)
  ground.rotation.x = -Math.PI / 2
  world.add(ground)

  const trailMat = new THREE.MeshStandardMaterial({ color: opts.dark ? 0x2c2219 : 0xc4a484, roughness: 0.95 })
  const trail = new THREE.Mesh(new THREE.PlaneGeometry(2.1, 34), trailMat)
  trail.rotation.x = -Math.PI / 2
  trail.position.y = 0.015
  world.add(trail)

  // Soft contact shadow under Gopher
  const shadow = new THREE.Mesh(
    new THREE.CircleGeometry(0.95, 24),
    new THREE.MeshBasicMaterial({ color: 0x020b07, transparent: true, opacity: 0.35 }),
  )
  shadow.rotation.x = -Math.PI / 2
  shadow.position.y = 0.025
  world.add(shadow)

  // Lumberjack Gopher Hero
  const gopher = createLumberjackGopher(0.92)
  gopher.root.position.set(0, 0.02, 0.2)
  gopher.root.rotation.y = 0.22
  world.add(gopher.root)

  // Scrolling Pine Forest Flanking Both Sides of the Trail
  const trees: { mesh: THREE.Group; baseX: number; swayPhase: number }[] = []
  for (let i = 0; i < 24; i++) {
    const side = i % 2 === 0 ? -1 : 1
    const dist = 2.5 + (i % 4) * 1.15 + Math.random() * 0.7
    const z = -14 + (i / 24) * 28
    const scale = 0.72 + (i % 3) * 0.26
    const tree = makePineTree(scale)
    tree.position.set(side * dist, 0, z)
    world.add(tree)
    trees.push({ mesh: tree, baseX: side * dist, swayPhase: Math.random() * Math.PI * 2 })
  }

  // Cute glowing forest mushrooms & tree stump props
  const stump = new THREE.Mesh(
    new THREE.CylinderGeometry(0.38, 0.44, 0.32, 10),
    new THREE.MeshStandardMaterial({ color: 0x7c4a21, roughness: 0.9 }),
  )
  stump.position.set(-1.6, 0.16, 1.3)
  world.add(stump)

  for (let i = 0; i < 6; i++) {
    const mush = new THREE.Group()
    const stem = new THREE.Mesh(new THREE.CylinderGeometry(0.05, 0.07, 0.18, 6), new THREE.MeshStandardMaterial({ color: 0xfef3c7 }))
    stem.position.y = 0.09
    const cap = new THREE.Mesh(
      new THREE.ConeGeometry(0.15, 0.12, 8),
      new THREE.MeshStandardMaterial({ color: i % 2 === 0 ? 0x10b981 : 0xf59e0b, emissive: i % 2 === 0 ? 0x10b981 : 0xf59e0b, emissiveIntensity: 0.5 }),
    )
    cap.position.y = 0.2
    mush.add(stem, cap)
    mush.position.set((i % 2 === 0 ? -1 : 1) * (1.45 + (i % 3) * 0.4), 0, -4 + i * 1.8)
    world.add(mush)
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
    size: 0.14,
    vertexColors: true,
    transparent: true,
    opacity: 0.9,
    blending: THREE.AdditiveBlending,
    depthWrite: false,
  })
  const fireflies = new THREE.Points(ffGeo, ffMat)
  world.add(fireflies)

  // Woodchip & Emerald Leaf Burst Particles (triggered on click/hop!)
  const BURST_COUNT = 44
  const burstGroup = new THREE.Group()
  world.add(burstGroup)
  const chips: { mesh: THREE.Mesh; vel: THREE.Vector3; life: number }[] = []
  const chipGeo = new THREE.BoxGeometry(0.11, 0.08, 0.04)
  for (let i = 0; i < BURST_COUNT; i++) {
    const col = i % 2 === 0 ? 0x34d399 : i % 3 === 0 ? 0xfbbf24 : 0xd99b52
    const m = new THREE.Mesh(chipGeo, new THREE.MeshStandardMaterial({ color: col, emissive: col, emissiveIntensity: 0.25 }))
    m.visible = false
    burstGroup.add(m)
    chips.push({ mesh: m, vel: new THREE.Vector3(), life: 0 })
  }

  function spawnBurst() {
    for (const c of chips) {
      c.mesh.visible = true
      c.mesh.position.set((Math.random() - 0.5) * 0.6, 0.9 + Math.random() * 0.6, 0.2)
      const angle = Math.random() * Math.PI * 2
      const spd = 1.6 + Math.random() * 2.8
      c.vel.set(Math.cos(angle) * spd, 2.2 + Math.random() * 2.6, Math.sin(angle) * spd)
      c.life = 1.0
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
  let dragMoved = false
  let visible = true
  let disposed = false

  const onPointerDown = (e: PointerEvent) => {
    dragging = true
    dragMoved = false
    dragStartX = e.clientX
  }
  const onPointerMove = (e: PointerEvent) => {
    const rect = container.getBoundingClientRect()
    lookX = ((e.clientX - rect.left) / Math.max(rect.width, 1)) * 2 - 1
    lookY = -(((e.clientY - rect.top) / Math.max(rect.height, 1)) * 2 - 1)
    if (dragging) {
      const dx = e.clientX - dragStartX
      if (Math.abs(dx) > 4) dragMoved = true
      dragStartX = e.clientX
      targetYaw += dx * 0.009
    }
  }
  const onPointerUp = () => {
    if (dragging && !dragMoved) {
      triggerHop()
    }
    dragging = false
  }

  function triggerHop() {
    chopProgress = 0.001
    spawnBurst()
    opts.onHop?.()
  }

  canvas.addEventListener('pointerdown', onPointerDown)
  window.addEventListener('pointermove', onPointerMove)
  window.addEventListener('pointerup', onPointerUp)

  // Resize observer
  const resize = () => {
    const w = Math.max(container.clientWidth, 1)
    const h = Math.max(container.clientHeight, 1)
    camera.aspect = w / h
    camera.updateProjectionMatrix()
    renderer.setSize(w, h, false)
  }
  const ro = new ResizeObserver(resize)
  ro.observe(container)
  resize()

  const io = new IntersectionObserver((entries) => {
    visible = entries[0]?.isIntersecting ?? true
  })
  io.observe(container)

  const reducedMotion = window.matchMedia('(prefers-reduced-motion: reduce)').matches
  let last = performance.now()
  let elapsed = 0
  let rafId = 0

  const animate = (now: number) => {
    if (disposed) return
    rafId = requestAnimationFrame(animate)
    if (!visible) {
      last = now
      return
    }
    const dt = Math.min((now - last) / 1000, 0.05)
    last = now
    elapsed += reducedMotion ? dt * 0.15 : dt

    // Smooth orbit + gentle pointer sway
    currentYaw = THREE.MathUtils.lerp(currentYaw, targetYaw, 0.08)
    world.rotation.y = currentYaw + lookX * 0.12
    camera.position.y = THREE.MathUtils.lerp(camera.position.y, 2.35 + lookY * 0.25, 0.06)
    camera.lookAt(0, 1.05, 0)

    // Advance chop/hop animation
    if (chopProgress > 0) {
      chopProgress += dt * 1.45
      if (chopProgress >= 1) chopProgress = 0
    }
    gopher.update(elapsed, speed, chopProgress, lookX, lookY)

    // Scroll pine trees backward so it feels like trotting forward into the forest!
    const scrollRate = (1.4 + speed * 2.8) * dt
    for (const t of trees) {
      t.mesh.position.z += scrollRate
      if (t.mesh.position.z > 12) {
        t.mesh.position.z -= 28
      }
      t.mesh.rotation.z = Math.sin(elapsed * 1.8 + t.swayPhase) * 0.035
    }

    // Update fireflies
    if (fireflies.visible) {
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

    // Update woodchip / leaf burst
    for (const c of chips) {
      if (c.life <= 0) continue
      c.life -= dt * 1.2
      if (c.life <= 0) {
        c.mesh.visible = false
        continue
      }
      c.vel.y -= 7.5 * dt
      c.mesh.position.addScaledVector(c.vel, dt)
      c.mesh.rotation.x += 8 * dt
      c.mesh.rotation.y += 6 * dt
      c.mesh.scale.setScalar(Math.max(0.01, c.life))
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
      fog.color.setHex(dark ? 0x06130e : 0xeaf4ed)
      hemi.color.setHex(dark ? 0x6ee7b7 : 0xfffbeb)
      hemi.groundColor.setHex(dark ? 0x071a12 : 0x14532d)
      hemi.intensity = dark ? 1.25 : 1.7
      sun.color.setHex(dark ? 0xa7f3d0 : 0xfff7ed)
      sun.intensity = dark ? 1.7 : 2.2
      rim.intensity = dark ? 1.15 : 0.65
      groundMat.color.setHex(dark ? 0x0d2b1d : 0x86c99b)
      trailMat.color.setHex(dark ? 0x2c2219 : 0xc4a484)
      ffMat.opacity = dark ? 0.92 : 0.55
      sunOrb.visible = !dark
      moonGroup.visible = dark
      stars.visible = dark
    },
    setFireflies(enabled: boolean) {
      fireflies.visible = enabled
    },
    dispose() {
      disposed = true
      cancelAnimationFrame(rafId)
      ro.disconnect()
      io.disconnect()
      canvas.removeEventListener('pointerdown', onPointerDown)
      window.removeEventListener('pointermove', onPointerMove)
      window.removeEventListener('pointerup', onPointerUp)
      renderer.dispose()
    },
  }
}
