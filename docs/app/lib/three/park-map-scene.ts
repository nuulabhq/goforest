import * as THREE from 'three'
import { createLumberjackGopher } from './lumberjack-gopher'
import { buildLandmarks } from './park-landmarks'
import { landscape, itinerary, stops, origin, onTrail, trailStops } from './park-terrain'
import { watercourse } from './park-water'

export type LandmarkId = 'cabin' | 'waterfall' | 'mountain' | 'bridge' | 'zipline' | 'watchtower'
export interface ParkMapOptions {
  canvas: HTMLCanvasElement
  container: HTMLElement
  dark: boolean
  initialLandmark?: LandmarkId
  scaleAt: (id: LandmarkId) => number
  onSelect: (id: LandmarkId) => void
}
export interface ParkMapScene {
  focus(id: LandmarkId): void
  overview(): void
  greet(): void
  setDark(dark: boolean): void
  dispose(): void
}

const V = THREE.Vector3
const { lerp, clamp, smoothstep } = THREE.MathUtils
// Camera offsets and framing targets relative to the foot of each structure.
const shots: Record<LandmarkId, [eye: THREE.Vector3, aim: THREE.Vector3]> = {
  cabin: [new V(3.38, 3.36, 8.38), new V(.12, 1.05, .67)],
  waterfall: [new V(-3.54, 4.2, 12.86), new V(0, 1.06, 2.46)],
  mountain: [new V(1.16, 1.83, 8.48), new V(0, 1.76, .44)],
  bridge: [new V(2.34, 3.16, 6.98), new V(0, .92, 0)],
  zipline: [new V(-2.4, 3.9, 11.54), new V(0, 2.23, .43)],
  watchtower: [new V(-2.56, 3.83, 9.44), new V(.36, 1.68, .48)],
}

export function createParkMapScene(opts: ParkMapOptions): ParkMapScene {
  const { canvas, container } = opts
  const reduced = matchMedia('(prefers-reduced-motion: reduce)')
  const renderer = new THREE.WebGLRenderer({ canvas, antialias: true, alpha: true })
  renderer.setPixelRatio(Math.min(devicePixelRatio, 1.75))
  renderer.shadowMap.enabled = true
  renderer.shadowMap.type = THREE.PCFShadowMap
  // Cache the forest's shadow map. Timber has a moving contact shadow.
  renderer.shadowMap.autoUpdate = false
  renderer.shadowMap.needsUpdate = true
  const scene = new THREE.Scene()
  const camera = new THREE.PerspectiveCamera(39, 1.5, .09, 100)
  const valley = new THREE.Group()
  const sky = new THREE.HemisphereLight(0xfffbd7, 0xcee8bf, 1.67)
  const sun = new THREE.DirectionalLight(0xffe2a4, 2.16)
  sun.position.set(-12, 18, 6)
  sun.castShadow = true
  sun.shadow.mapSize.set(2048, 2048)
  sun.shadow.normalBias = .028
  sun.shadow.bias = -.00036
  Object.assign(sun.shadow.camera, { left: -17, right: 17, top: 17, bottom: -17, near: .1, far: 56 })
  sun.shadow.camera.updateProjectionMatrix()
  const haze = new THREE.FogExp2(0x9cded3, .016)
  scene.fog = haze
  scene.add(valley, sky, sun)

  const groups = {} as Record<LandmarkId, THREE.Group>
  for (const id of stops) {
    const group = new THREE.Group()
    group.position.copy(origin(id))
    groups[id] = group
    valley.add(group)
  }
  const animateLandmarks = buildLandmarks(groups)
  const breeze = landscape(valley, groups)
  const water = watercourse(valley, groups.waterfall)
  for (const id of stops) groups[id].traverse(item => { item.userData.landmarkId = id })

  const timber = createLumberjackGopher()
  const shadow = new THREE.Mesh(new THREE.CircleGeometry(1, 32),
    new THREE.MeshBasicMaterial({ transparent: true, opacity: .32, color: 0x1e2016, depthWrite: false }))
  shadow.rotation.x = -Math.PI / 2
  timber.root.traverse(item => {
    item.userData.timber = true
    item.castShadow = false
  })
  scene.add(timber.root, shadow)

  // Fireflies after sunset, warm pollen in the daylight.
  const dust = new THREE.BufferGeometry()
  const motes = new Float32Array(240 * 3)
  for (let i = 0; i < motes.length; i += 3) {
    motes[i] = Math.sin(i * 2.1) * 12
    motes[i + 1] = 1.1 + 4.7 * Math.abs(Math.sin(i * 27.21))
    motes[i + 2] = 8 * Math.sin(i * 1.02)
  }
  dust.setAttribute('position', new THREE.BufferAttribute(motes, 3))
  const pollen = new THREE.Points(dust, new THREE.PointsMaterial({
    color: 0xffef9a, transparent: true, blending: THREE.AdditiveBlending, depthWrite: false,
  }))
  scene.add(pollen)

  let dark = opts.dark
  let active = opts.initialLandmark ?? 'cabin'
  let wide = false
  let yaw = 0, tilt = 0
  let current = trailStops[itinerary.indexOf(active)]!
  let start = current, destination = current
  let duration = 0, departure = 0
  let waveStart = -10, time = 0, dirty = true
  const focusPoint = new V(), goal = new V(), aim = new V(), eye = new V(), flight = new V()
  const Y = new V(0, 1, 0)
  const sizeAt = (id: LandmarkId) => .47 * Math.sqrt(opts.scaleAt(id))
  let size = sizeAt(active)
  function frame() {
    if (wide) {
      goal.set(0, 2.78, -.5)
      eye.set(0, 16.3, 22.2)
    } else {
      const [relative, target] = shots[active]
      goal.copy(groups[active].position).add(target)
      eye.copy(relative).sub(target)
    }
    eye.applyAxisAngle(Y, yaw)
    eye.y += tilt
    eye.add(goal)
    dirty = true
  }
  function focus(id: LandmarkId) {
    const next = trailStops[itinerary.indexOf(id)]!
    start = current
    // Take the shorter arc around the loop, including across its seam.
    destination = next + Math.round(current - next)
    duration = Math.abs(destination - start) < .001 ? 0 : .55 + Math.abs(destination - start) * 3.25
    departure = time
    active = id
    wide = false
    yaw = tilt = 0
    waveStart = -10
    frame()
  }
  function overview() {
    wide = !wide
    yaw = tilt = 0
    frame()
  }
  function greet() {
    waveStart = reduced.matches && waveStart >= 0 ? -10 : time
    dirty = true
  }
  function setDark(night: boolean) {
    dark = night
    haze.color.setHex(night ? 0x123046 : 0x9cded3)
    renderer.setClearColor(night ? 0x122842 : 0x98dfef, 1)
    sky.color.setHex(night ? 0x97bdf7 : 0xe4faff)
    sky.groundColor.setHex(night ? 0x436a93 : 0xb7cfec)
    sky.intensity = night ? .88 : 1.53
    sun.color.setHex(night ? 0x8ecbff : 0xffebc2)
    sun.intensity = night ? 1.05 : 2.26
    pollen.material.size = night ? .051 : .026
    pollen.material.opacity = night ? .94 : .48
    dirty = true
  }
  setDark(dark)
  frame()
  camera.position.copy(eye)
  focusPoint.copy(goal)
  const ray = new THREE.Raycaster()
  const pointer = new THREE.Vector2()
  const hitTargets = [timber.root, ...Object.values(groups)]
  function pick(e: PointerEvent) {
    const rect = canvas.getBoundingClientRect()
    pointer.set((e.clientX - rect.left) / rect.width * 2 - 1, 1 - (e.clientY - rect.top) / rect.height * 2)
    ray.setFromCamera(pointer, camera)
    return ray.intersectObjects(hitTargets, true)[0]?.object.userData
  }
  let drag: { x: number, y: number, yaw: number, tilt: number, moved: boolean } | undefined
  function begin(e: PointerEvent) {
    if (e.button || !e.isPrimary) return
    drag = { x: e.clientX, y: e.clientY, yaw, tilt, moved: false }
    canvas.setPointerCapture(e.pointerId)
  }
  function move(e: PointerEvent) {
    if (!drag) {
      canvas.style.cursor = pick(e) ? 'pointer' : 'grab'
      return
    }
    const dx = e.clientX - drag.x, dy = e.clientY - drag.y
    if (!drag.moved && Math.hypot(dx, dy) < 6) return
    drag.moved = true
    canvas.style.cursor = 'grabbing'
    yaw = clamp(drag.yaw - dx * .004, -.57, .57)
    tilt = clamp(drag.tilt + dy * .012, -.71, 2.5)
    frame()
  }
  function release(e: PointerEvent) {
    if (drag && !drag.moved && e.type === 'pointerup') {
      const target = pick(e)
      if (target?.timber) greet()
      else if (target?.landmarkId) opts.onSelect(target.landmarkId)
    }
    drag = undefined
    canvas.style.cursor = 'grab'
  }
  canvas.addEventListener('pointerdown', begin)
  canvas.addEventListener('pointermove', move)
  canvas.addEventListener('pointerup', release)
  canvas.addEventListener('pointercancel', release)
  const resize = () => {
    const w = Math.max(container.clientWidth, 1), h = Math.max(container.clientHeight, 1)
    camera.aspect = w / h
    camera.updateProjectionMatrix()
    renderer.setSize(w, h, false)
    dirty = true
  }
  const ro = new ResizeObserver(resize)
  ro.observe(container)
  resize()

  let visible = true, raf = 0, last = performance.now()
  const io = new IntersectionObserver(([entry]) => {
    visible = entry?.isIntersecting ?? true
    last = performance.now()
  })
  io.observe(container)
  function motionChange() { dirty = true }
  reduced.addEventListener('change', motionChange)
  function animate(now: number) {
    raf = requestAnimationFrame(animate)
    const still = reduced.matches
    const dt = still ? 0 : clamp((now - last) / 1000, 0, .28)
    last = now
    if (!visible || (still && !dirty)) return
    dirty = false
    time += dt
    const progress = still || !duration ? 1 : smoothstep((time - departure) / duration, 0, 1)
    current = lerp(start, destination, progress)
    const p = onTrail(current)
    const moving = progress < 1
    const ease = still ? 1 : 1 - Math.exp(-dt * 5.8)
    const lift = Math.sin(progress * Math.PI)
    // Rise above the canopy for long crossings, then descend beside Timber.
    aim.copy(goal)
    if (moving) aim.lerp(p, lift * .86)
    focusPoint.lerp(aim, ease)
    flight.copy(eye)
    if (moving) flight.lerp(p.clone().add(new V(0, 8.1, 8.9)), lift)
    camera.position.lerp(flight, ease)
    camera.lookAt(focusPoint)
    size = lerp(size, sizeAt(active), ease)
    timber.root.position.copy(p)
    timber.root.scale.setScalar(size)
    const direction = moving ? onTrail(current + .001 * Math.sign(destination - start)) : camera.position
    const face = Math.atan2(direction.x - p.x, direction.z - p.z)
    const turn = face - timber.root.rotation.y
    timber.root.rotation.y += Math.atan2(Math.sin(turn), Math.cos(turn)) * (still ? 1 : 1 - Math.exp(-dt * 12))
    const wave = still ? Number(waveStart >= 0) : Math.sin(Math.PI * clamp((time - waveStart) / 1.34, 0, 1))
    timber.update(time, moving ? 1 : 0, 0, Math.sin(time * .79) * .18, 0)
    timber.leftArm.rotation.z = -.16 - wave * (2.25 + .35 * Math.sin(15 * time))
    timber.body.position.y += still ? 0 : wave * .26
    shadow.position.copy(p)
    shadow.position.y += .027
    shadow.scale.set(size * .93, size * .57, 1)
    animateLandmarks(time, dark)
    water(time, dark)
    breeze(time)
    pollen.position.set(Math.sin(time * .5) * .67, Math.cos(time) * .2, time % 240 * .005)
    renderer.render(scene, camera)
  }
  animate(performance.now())
  return {
    focus, overview, greet, setDark,
    dispose() {
      cancelAnimationFrame(raf)
      io.disconnect()
      ro.disconnect()
      reduced.removeEventListener('change', motionChange)
      canvas.removeEventListener('pointerdown', begin)
      canvas.removeEventListener('pointermove', move)
      canvas.removeEventListener('pointerup', release)
      canvas.removeEventListener('pointercancel', release)
      const geometries = new Set<THREE.BufferGeometry>()
      const materials = new Set<THREE.Material>()
      scene.traverse(node => {
        if (node instanceof THREE.InstancedMesh) node.dispose()
        if (!(node instanceof THREE.Mesh || node instanceof THREE.Points)) return
        geometries.add(node.geometry)
        for (const mat of [node.material].flat()) materials.add(mat)
      })
      geometries.forEach(geo => geo.dispose())
      materials.forEach(mat => {
        if ('map' in mat && mat.map instanceof THREE.Texture) mat.map.dispose()
        mat.dispose()
      })
      sun.shadow.dispose()
      renderer.dispose()
    },
  }
}
