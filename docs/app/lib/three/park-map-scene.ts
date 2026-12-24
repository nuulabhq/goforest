import * as THREE from 'three'
import { createLumberjackGopher } from './lumberjack-gopher'

export type LandmarkId = 'cabin' | 'waterfall' | 'mountain' | 'bridge' | 'zipline' | 'watchtower'

export interface ParkMapOptions {
  canvas: HTMLCanvasElement
  container: HTMLElement
  dark: boolean
  initialLandmark?: LandmarkId
  onSelect: (id: LandmarkId) => void
}

export interface ParkMapScene {
  focus(id: LandmarkId): void
  setDark(dark: boolean): void
  dispose(): void
}

interface LandmarkAnchor {
  id: LandmarkId
  pos: THREE.Vector3
  camOffset: THREE.Vector3
  group: THREE.Group
  ring: THREE.Mesh
}

export function createParkMapScene(opts: ParkMapOptions): ParkMapScene {
  const { canvas, container } = opts
  const renderer = new THREE.WebGLRenderer({ canvas, antialias: true, alpha: true, powerPreference: 'high-performance' })
  renderer.setPixelRatio(Math.min(window.devicePixelRatio || 1, 2))
  renderer.setClearColor(0x000000, 0)

  const scene = new THREE.Scene()
  const camera = new THREE.PerspectiveCamera(38, 1, 0.1, 120)
  camera.position.set(0, 8.5, 13.5)

  const hemi = new THREE.HemisphereLight(opts.dark ? 0x6ee7b7 : 0xfffbeb, opts.dark ? 0x061a12 : 0x166534, opts.dark ? 1.3 : 1.75)
  scene.add(hemi)
  const dir = new THREE.DirectionalLight(opts.dark ? 0xd1fae5 : 0xffffff, 1.8)
  dir.position.set(8, 14, 9)
  scene.add(dir)

  // Celestial Day/Night Sky Props for the National Park
  const parkSun = new THREE.Mesh(
    new THREE.SphereGeometry(0.95, 20, 20),
    new THREE.MeshBasicMaterial({ color: 0xfde047 }),
  )
  parkSun.position.set(-7.5, 7.6, -9.5)
  parkSun.visible = !opts.dark
  scene.add(parkSun)

  const parkMoon = new THREE.Mesh(
    new THREE.SphereGeometry(0.78, 20, 20),
    new THREE.MeshBasicMaterial({ color: 0xfef3c7 }),
  )
  parkMoon.position.set(7.2, 7.4, -9.5)
  parkMoon.visible = opts.dark
  scene.add(parkMoon)

  const PARK_STARS = 80
  const pStarPos = new Float32Array(PARK_STARS * 3)
  for (let i = 0; i < PARK_STARS; i++) {
    pStarPos[i * 3] = (Math.random() - 0.5) * 30
    pStarPos[i * 3 + 1] = 3.5 + Math.random() * 9
    pStarPos[i * 3 + 2] = -8 - Math.random() * 14
  }
  const pStarGeo = new THREE.BufferGeometry()
  pStarGeo.setAttribute('position', new THREE.BufferAttribute(pStarPos, 3))
  const parkStars = new THREE.Points(
    pStarGeo,
    new THREE.PointsMaterial({ color: 0xe2e8f0, size: 0.14, transparent: true, opacity: 0.85 }),
  )
  parkStars.visible = opts.dark
  scene.add(parkStars)

  const island = new THREE.Group()
  scene.add(island)

  // Floating Forest National Park Base Island
  const baseMat = new THREE.MeshStandardMaterial({ color: opts.dark ? 0x0f2f21 : 0x7bc793, roughness: 0.92 })
  const base = new THREE.Mesh(new THREE.CylinderGeometry(8.2, 7.2, 1.2, 24), baseMat)
  base.position.y = -0.6
  island.add(base)

  const earth = new THREE.Mesh(
    new THREE.CylinderGeometry(7.2, 4.6, 1.1, 16),
    new THREE.MeshStandardMaterial({ color: 0x4b3621, roughness: 0.95 }),
  )
  earth.position.y = -1.7
  island.add(earth)

  // Turquoise Data Lake & River cutting across the island
  const lake = new THREE.Mesh(
    new THREE.CircleGeometry(2.1, 24),
    new THREE.MeshStandardMaterial({
      color: 0x0ea5e9,
      emissive: 0x0284c7,
      emissiveIntensity: 0.35,
      roughness: 0.25,
      metalness: 0.2,
    }),
  )
  lake.rotation.x = -Math.PI / 2
  lake.position.set(-2.3, 0.03, 1.6)
  island.add(lake)

  const river = new THREE.Mesh(
    new THREE.BoxGeometry(4.4, 0.05, 0.85),
    new THREE.MeshStandardMaterial({ color: 0x38bdf8, emissive: 0x0284c7, emissiveIntensity: 0.3, roughness: 0.2 }),
  )
  river.position.set(0.2, 0.03, 1.6)
  island.add(river)

  // Decorative mini pines around the park
  const pineCoords: [number, number, number][] = [
    [-5.8, -1.2, 0.85], [-5.2, 3.2, 0.7], [-0.4, -4.6, 0.9], [4.9, -3.5, 0.85],
    [5.8, 0.6, 0.75], [3.8, 4.6, 0.8], [-1.2, 5.1, 0.72], [-4.4, -4.1, 0.75],
  ]
  for (const [px, pz, sc] of pineCoords) {
    const p = new THREE.Group()
    p.position.set(px, 0, pz)
    p.scale.setScalar(sc)
    const tr = new THREE.Mesh(new THREE.CylinderGeometry(0.1, 0.14, 0.6, 6), new THREE.MeshStandardMaterial({ color: 0x6b4423 }))
    tr.position.y = 0.3
    const c1 = new THREE.Mesh(new THREE.ConeGeometry(0.68, 1.2, 6), new THREE.MeshStandardMaterial({ color: 0x166534 }))
    c1.position.y = 1.05
    const c2 = new THREE.Mesh(new THREE.ConeGeometry(0.48, 0.9, 6), new THREE.MeshStandardMaterial({ color: 0x15803d }))
    c2.position.y = 1.65
    p.add(tr, c1, c2)
    island.add(p)
  }

  const anchors: Record<LandmarkId, LandmarkAnchor> = {} as Record<LandmarkId, LandmarkAnchor>
  const pickables: THREE.Object3D[] = []

  function registerLandmark(id: LandmarkId, pos: THREE.Vector3, camOffset: THREE.Vector3, build: (g: THREE.Group) => void) {
    const group = new THREE.Group()
    group.position.copy(pos)
    group.userData.landmarkId = id
    build(group)
    group.traverse((obj) => {
      obj.userData.landmarkId = id
    })
    island.add(group)

    // Selection glow ring on ground
    const ring = new THREE.Mesh(
      new THREE.RingGeometry(1.15, 1.42, 32),
      new THREE.MeshBasicMaterial({ color: 0x34d399, side: THREE.DoubleSide, transparent: true, opacity: 0.35 }),
    )
    ring.rotation.x = -Math.PI / 2
    ring.position.set(pos.x, 0.05, pos.z)
    ring.userData.landmarkId = id
    island.add(ring)

    pickables.push(group, ring)
    anchors[id] = { id, pos, camOffset, group, ring }
  }

  // 1. Trailhead Cabin (Core, DI & Modules)
  registerLandmark('cabin', new THREE.Vector3(-4.0, 0, -2.4), new THREE.Vector3(-1.5, 4.6, 5.4), (g) => {
    const walls = new THREE.Mesh(new THREE.BoxGeometry(1.6, 1.1, 1.3), new THREE.MeshStandardMaterial({ color: 0x8d5524, roughness: 0.85 }))
    walls.position.y = 0.55
    const roof = new THREE.Mesh(new THREE.ConeGeometry(1.38, 0.95, 4), new THREE.MeshStandardMaterial({ color: 0x065f46, roughness: 0.75 }))
    roof.position.y = 1.55
    roof.rotation.y = Math.PI / 4
    const win = new THREE.Mesh(
      new THREE.BoxGeometry(0.45, 0.4, 0.08),
      new THREE.MeshStandardMaterial({ color: 0xfef08a, emissive: 0xfbbf24, emissiveIntensity: 1.2 }),
    )
    win.position.set(0, 0.58, 0.66)
    const chimney = new THREE.Mesh(new THREE.BoxGeometry(0.28, 0.7, 0.28), new THREE.MeshStandardMaterial({ color: 0x64748b }))
    chimney.position.set(0.45, 1.55, -0.25)
    g.add(walls, roof, win, chimney)
  })

  // 2. River & Data Waterfall (ORM, 21 Dialects, Data Lakes & NoSQL)
  const wfParticles: THREE.Mesh[] = []
  registerLandmark('waterfall', new THREE.Vector3(-2.6, 0, 1.2), new THREE.Vector3(-2.0, 4.4, 5.8), (g) => {
    const cliff = new THREE.Mesh(new THREE.BoxGeometry(1.9, 2.2, 1.3), new THREE.MeshStandardMaterial({ color: 0x475569, roughness: 0.9 }))
    cliff.position.set(-0.3, 1.1, -0.7)
    const cap = new THREE.Mesh(new THREE.BoxGeometry(2.0, 0.25, 1.4), new THREE.MeshStandardMaterial({ color: 0x15803d }))
    cap.position.set(-0.3, 2.22, -0.7)
    const stream = new THREE.Mesh(
      new THREE.BoxGeometry(0.75, 2.1, 0.16),
      new THREE.MeshStandardMaterial({ color: 0x38bdf8, emissive: 0x0ea5e9, emissiveIntensity: 0.65, transparent: true, opacity: 0.85 }),
    )
    stream.position.set(-0.2, 1.05, 0.02)
    g.add(cliff, cap, stream)

    const dropGeo = new THREE.BoxGeometry(0.14, 0.22, 0.14)
    const dropMat = new THREE.MeshStandardMaterial({ color: 0x7dd3fc, emissive: 0x38bdf8, emissiveIntensity: 0.7 })
    for (let i = 0; i < 18; i++) {
      const d = new THREE.Mesh(dropGeo, dropMat)
      d.position.set(-0.45 + (i % 5) * 0.14, (i / 18) * 2.1, 0.12 + (i % 2) * 0.06)
      g.add(d)
      wfParticles.push(d)
    }
  })

  // 3. Granite Mountain Fortress Gate (Auth, Passport, OAuth 2.1 & RBAC)
  registerLandmark('mountain', new THREE.Vector3(0.4, 0, -3.6), new THREE.Vector3(0.4, 5.2, 5.8), (g) => {
    const peak = new THREE.Mesh(new THREE.ConeGeometry(2.05, 3.6, 6), new THREE.MeshStandardMaterial({ color: 0x475569, roughness: 0.88 }))
    peak.position.y = 1.8
    const snow = new THREE.Mesh(new THREE.ConeGeometry(0.85, 1.3, 6), new THREE.MeshStandardMaterial({ color: 0xf1f5f9, roughness: 0.6 }))
    snow.position.y = 3.05
    const pillarL = new THREE.Mesh(new THREE.BoxGeometry(0.32, 1.25, 0.32), new THREE.MeshStandardMaterial({ color: 0x94a3b8 }))
    pillarL.position.set(-0.55, 0.62, 1.25)
    const pillarR = pillarL.clone()
    pillarR.position.x = 0.55
    const arch = new THREE.Mesh(new THREE.BoxGeometry(1.5, 0.28, 0.36), new THREE.MeshStandardMaterial({ color: 0x94a3b8 }))
    arch.position.set(0, 1.32, 1.25)
    const shield = new THREE.Mesh(
      new THREE.OctahedronGeometry(0.34, 0),
      new THREE.MeshStandardMaterial({ color: 0x10b981, emissive: 0x10b981, emissiveIntensity: 0.9 }),
    )
    shield.position.set(0, 0.72, 1.28)
    g.add(peak, snow, pillarL, pillarR, arch, shield)
  })

  // 4. Timber Dam & Stone Bridge (Reliability: Resilience, Idempotency, Outbox & Locks)
  registerLandmark('bridge', new THREE.Vector3(1.1, 0, 1.6), new THREE.Vector3(1.4, 4.1, 5.4), (g) => {
    const deck = new THREE.Mesh(new THREE.BoxGeometry(1.65, 0.18, 1.55), new THREE.MeshStandardMaterial({ color: 0x9c6631, roughness: 0.88 }))
    deck.position.y = 0.52
    g.add(deck)
    for (const sx of [-0.68, 0.68]) {
      for (const sz of [-0.65, 0.65]) {
        const post = new THREE.Mesh(new THREE.CylinderGeometry(0.08, 0.1, 0.95, 6), new THREE.MeshStandardMaterial({ color: 0x6b4423 }))
        post.position.set(sx, 0.48, sz)
        g.add(post)
      }
      const rail = new THREE.Mesh(new THREE.BoxGeometry(0.1, 0.12, 1.45), new THREE.MeshStandardMaterial({ color: 0xb07d4b }))
      rail.position.set(sx, 0.88, 0)
      g.add(rail)
    }
    const beacon = new THREE.Mesh(
      new THREE.BoxGeometry(0.28, 0.28, 0.28),
      new THREE.MeshStandardMaterial({ color: 0xfbbf24, emissive: 0xf59e0b, emissiveIntensity: 0.9 }),
    )
    beacon.position.set(0, 0.8, -0.68)
    g.add(beacon)
  })

  // 5. Canopy Zipline (HTTP, GraphQL DataLoader, WS & Microservices)
  let zipPacket: THREE.Mesh | null = null
  registerLandmark('zipline', new THREE.Vector3(4.2, 0, -1.0), new THREE.Vector3(4.0, 4.8, 5.8), (g) => {
    const towerA = new THREE.Mesh(new THREE.CylinderGeometry(0.22, 0.3, 2.5, 7), new THREE.MeshStandardMaterial({ color: 0x7c4a21 }))
    towerA.position.set(-1.1, 1.25, -0.5)
    const platA = new THREE.Mesh(new THREE.BoxGeometry(0.9, 0.16, 0.9), new THREE.MeshStandardMaterial({ color: 0x15803d }))
    platA.position.set(-1.1, 2.52, -0.5)

    const towerB = new THREE.Mesh(new THREE.CylinderGeometry(0.22, 0.3, 1.85, 7), new THREE.MeshStandardMaterial({ color: 0x7c4a21 }))
    towerB.position.set(1.1, 0.92, 0.6)
    const platB = new THREE.Mesh(new THREE.BoxGeometry(0.9, 0.16, 0.9), new THREE.MeshStandardMaterial({ color: 0x15803d }))
    platB.position.set(1.1, 1.88, 0.6)

    const lineGeo = new THREE.BufferGeometry().setFromPoints([
      new THREE.Vector3(-1.1, 2.58, -0.5),
      new THREE.Vector3(1.1, 1.94, 0.6),
    ])
    const cable = new THREE.Line(lineGeo, new THREE.LineBasicMaterial({ color: 0x34d399 }))

    zipPacket = new THREE.Mesh(
      new THREE.SphereGeometry(0.22, 12, 12),
      new THREE.MeshStandardMaterial({ color: 0x34d399, emissive: 0x10b981, emissiveIntensity: 1.4 }),
    )
    g.add(towerA, platA, towerB, platB, cable, zipPacket)
  })

  // 6. Fire-Lookout Watchtower (Observe, Tracing, AI & MCP)
  let lanternBeam: THREE.Group | null = null
  registerLandmark('watchtower', new THREE.Vector3(3.6, 0, 2.8), new THREE.Vector3(3.8, 5.2, 6.2), (g) => {
    for (const sx of [-0.45, 0.45]) {
      for (const sz of [-0.45, 0.45]) {
        const leg = new THREE.Mesh(new THREE.BoxGeometry(0.12, 2.4, 0.12), new THREE.MeshStandardMaterial({ color: 0x7c4a21 }))
        leg.position.set(sx, 1.2, sz)
        g.add(leg)
      }
    }
    const deck = new THREE.Mesh(new THREE.BoxGeometry(1.4, 0.16, 1.4), new THREE.MeshStandardMaterial({ color: 0x9c6631 }))
    deck.position.y = 2.4
    const room = new THREE.Mesh(
      new THREE.BoxGeometry(1.0, 0.78, 1.0),
      new THREE.MeshStandardMaterial({ color: 0xfef08a, emissive: 0xf59e0b, emissiveIntensity: 0.75 }),
    )
    room.position.y = 2.85
    const roof = new THREE.Mesh(new THREE.ConeGeometry(1.05, 0.65, 4), new THREE.MeshStandardMaterial({ color: 0x065f46 }))
    roof.position.y = 3.55
    roof.rotation.y = Math.PI / 4

    lanternBeam = new THREE.Group()
    lanternBeam.position.y = 2.95
    const cone = new THREE.Mesh(
      new THREE.ConeGeometry(0.75, 2.8, 12, 1, true),
      new THREE.MeshBasicMaterial({ color: 0xfbbf24, transparent: true, opacity: 0.22, side: THREE.DoubleSide, depthWrite: false }),
    )
    cone.rotation.z = Math.PI / 2
    cone.position.x = 1.6
    lanternBeam.add(cone)
    g.add(deck, room, roof, lanternBeam)
  })

  // Mini 3D Lumberjack Gopher who trots to whichever landmark you select!
  const gopher = createLumberjackGopher(0.46)
  gopher.root.position.set(-2.9, 0.02, -1.6)
  island.add(gopher.root)

  let activeId: LandmarkId = opts.initialLandmark || 'waterfall'
  const desiredCamPos = new THREE.Vector3()
  const desiredLookAt = new THREE.Vector3()
  const currentLookAt = new THREE.Vector3(0, 1, 0)
  const gopherTarget = new THREE.Vector3()
  let hopTimer = 0

  function focus(id: LandmarkId) {
    activeId = id
    const a = anchors[id]
    if (!a) return
    desiredCamPos.copy(a.pos).add(a.camOffset)
    desiredLookAt.copy(a.pos).add(new THREE.Vector3(0, 1.1, 0))
    gopherTarget.set(a.pos.x + 1.15, 0.02, a.pos.z + 0.95)
    hopTimer = 0.001

    for (const key of Object.keys(anchors) as LandmarkId[]) {
      const mat = anchors[key].ring.material as THREE.MeshBasicMaterial
      mat.opacity = key === id ? 0.92 : 0.24
      mat.color.setHex(key === id ? 0xfbbf24 : 0x34d399)
    }
  }
  focus(activeId)
  camera.position.copy(desiredCamPos)
  currentLookAt.copy(desiredLookAt)
  gopher.root.position.copy(gopherTarget)

  // Raycaster click & hover picking
  const raycaster = new THREE.Raycaster()
  const pointer = new THREE.Vector2()

  const pickAt = (e: PointerEvent): LandmarkId | null => {
    const rect = canvas.getBoundingClientRect()
    pointer.x = ((e.clientX - rect.left) / Math.max(rect.width, 1)) * 2 - 1
    pointer.y = -(((e.clientY - rect.top) / Math.max(rect.height, 1)) * 2 - 1)
    raycaster.setFromCamera(pointer, camera)
    const hits = raycaster.intersectObjects(pickables, true)
    for (const hit of hits) {
      const id = hit.object.userData.landmarkId as LandmarkId | undefined
      if (id) return id
    }
    return null
  }

  const onClick = (e: PointerEvent) => {
    const id = pickAt(e)
    if (id) {
      focus(id)
      opts.onSelect(id)
    }
  }
  const onMove = (e: PointerEvent) => {
    const id = pickAt(e)
    canvas.style.cursor = id ? 'pointer' : 'grab'
  }
  canvas.addEventListener('pointerup', onClick)
  canvas.addEventListener('pointermove', onMove)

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

  let visible = true
  const io = new IntersectionObserver((entries) => {
    visible = entries[0]?.isIntersecting ?? true
  })
  io.observe(container)

  let disposed = false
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
    elapsed += dt

    // Smooth camera flight
    camera.position.lerp(desiredCamPos, 0.06)
    currentLookAt.lerp(desiredLookAt, 0.08)
    camera.lookAt(currentLookAt)

    // Gopher trots to active landmark
    const dist = gopher.root.position.distanceTo(gopherTarget)
    if (dist > 0.06) {
      const dirVec = gopherTarget.clone().sub(gopher.root.position)
      gopher.root.rotation.y = Math.atan2(dirVec.x, dirVec.z)
      gopher.root.position.lerp(gopherTarget, Math.min(1, dt * 4.2))
    }
    if (hopTimer > 0) {
      hopTimer += dt * 1.4
      if (hopTimer >= 1) hopTimer = 0
    }
    gopher.update(elapsed, dist > 0.15 ? 1.4 : 0.25, hopTimer, 0, 0)

    // Animate waterfall droplets
    for (const d of wfParticles) {
      d.position.y -= dt * 2.4
      if (d.position.y < 0.08) d.position.y = 2.15
    }

    // Animate zipline light packet
    if (zipPacket) {
      const u = (Math.sin(elapsed * 2.2) + 1) * 0.5
      zipPacket.position.set(
        THREE.MathUtils.lerp(-1.1, 1.1, u),
        THREE.MathUtils.lerp(2.58, 1.94, u),
        THREE.MathUtils.lerp(-0.5, 0.6, u),
      )
    }

    // Rotate watchtower lantern beacon
    if (lanternBeam) {
      lanternBeam.rotation.y = elapsed * 0.85
    }

    // Subtle pulse on active ring
    const activeRing = anchors[activeId]?.ring
    if (activeRing) {
      const s = 1 + Math.sin(elapsed * 3.5) * 0.06
      activeRing.scale.set(s, s, 1)
    }

    renderer.render(scene, camera)
  }
  rafId = requestAnimationFrame(animate)

  return {
    focus,
    setDark(dark: boolean) {
      hemi.color.setHex(dark ? 0x6ee7b7 : 0xfffbeb)
      hemi.groundColor.setHex(dark ? 0x061a12 : 0x166534)
      hemi.intensity = dark ? 1.3 : 1.75
      dir.color.setHex(dark ? 0xd1fae5 : 0xfffbeb)
      baseMat.color.setHex(dark ? 0x0f2f21 : 0x7bc793)
      parkSun.visible = !dark
      parkMoon.visible = dark
      parkStars.visible = dark
    },
    dispose() {
      disposed = true
      cancelAnimationFrame(rafId)
      ro.disconnect()
      io.disconnect()
      canvas.removeEventListener('pointerup', onClick)
      canvas.removeEventListener('pointermove', onMove)
      renderer.dispose()
    },
  }
}
