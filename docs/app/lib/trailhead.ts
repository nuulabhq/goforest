// The character moves in its original drawing coordinates. The clearing, effects
// and sign use the outer 1600 × 900 viewBox so contact stays fixed on every screen.
const { sin, cos, PI, exp } = Math
const walkDuration = 2.05

// Seconds, body lean, grip x/y, axe rotation, head tilt.
const poses = [
  [0,      0, 405, 593, -135,  0],
  [0.30,   2, 395, 568, -144, -4],
  [0.59,  -6, 335, 521, -141,  5],
  [0.72,  -8, 320, 503, -132,  8],
  [0.85,  -1, 440, 496,  -90,  0],
  [0.94,   5, 575, 495,  -60, -4],
  [1,      7, 641, 548,  -30, -6],
  [1.12,   6, 635, 550,  -30, -6],
  [1.32,   3, 561, 578,  -36, -8],
  [1.61,   0, 446, 594, -103, -7],
  [1.85,  -2, 387, 596, -141, -3],
  [2.20,   0, 405, 593, -135,  0],
] as const

const clamp = (x: number) => Math.min(1, Math.max(0, x))
function ease(a: number, b: number, t: number) {
  const x = clamp((t - a) / (b - a))
  return x * x * (3 - 2 * x)
}

function pose(t: number) {
  const i = poses.findIndex(row => t <= row[0])
  const a = i > 0 ? poses[i - 1]! : poses[0]
  const b = i > 0 ? poses[i]! : poses[0]
  // No easing between keyframes on the downstroke.
  const mix = t > .72 && t <= 1 ? (t - a[0]) / (b[0] - a[0]) : i > 0 ? ease(a[0], b[0], t) : 0
  const value = (key: 1 | 2 | 3 | 4 | 5) => a[key] + mix * (b[key] - a[key])
  return { lean: value(1), x: value(2), y: value(3), angle: value(4), nod: value(5) }
}

const move = (x: number, y: number) => `translate(${x} ${y})`
const turn = (degrees: number, x = 0, y = 0) => `rotate(${degrees} ${x} ${y})`

export function createTrailhead(world: HTMLElement, reveal: (visible: boolean) => void) {
  // Cache only this component's SVG nodes. The same illustration also works as a static image.
  const nodes = new Map(Array.from(world.querySelectorAll<SVGElement>('[id]'), node => [node.id.replace(/^timber-/, ''), node]))
  const node = (id: string) => nodes.get(id)!
  const transform = (id: string, value: string) => node(id).setAttribute('transform', value)
  const show = (id: string, opacity: number) => node(id).setAttribute('opacity', String(opacity))
  const motes = Array.from(node('dust').children)
  const chips = Array.from(node('chips').children)
  const leaves = Array.from(node('needles').children)
  const twinkles = Array.from(node('twinkles').children)
  const greet = world.querySelector<HTMLButtonElement>('.greet')!
  let time = 0
  let walkTime = 0
  let hello: number | null = null
  let start: number | null = null
  let frameId = 0
  let last = 0
  let visible = false
  let paused = false
  let revealed = false
  let lookX = 0, lookY = 0, aimX = 0, aimY = 0

  function drawGreeting(seconds: number) {
    const active = seconds > 0 && seconds < 1.55
    show('twinkles', active ? 1 : 0)
    if (!active) return
    twinkles.forEach((star, i) => {
      const f = clamp((seconds - .12 - i % 3 * .15) / .96)
      const angle = -PI + i * PI / 8
      const radius = 188 + (2 * f - f * f) * (88 + i % 4 * 23)
      star.setAttribute('transform', move(355 + cos(angle) * radius, 240 + sin(angle) * radius) +
        turn(80 * f) + ` scale(${sin(PI * f) * (1 + i % 3 * .24)})`)
    })
  }

  function drawTimber(t: number, hit: number, wave: number) {
    const idle = start === null || t >= 2.2 ? 1 : 0
    const { lean, x, y: wrist, angle, nod } = pose(t)
    const step = ease(.05, .40, t) - ease(1.65, 2.1, t)
    const stride = sin(step * 2 * PI)
    const shock = hit < 0 ? 0 : sin(hit * 51) * exp(-hit * 13)
    const glance = ease(1.23, 1.75, t) - ease(2.6, 3.3, t)
    // Approach from the bend by the cabin. Alternate foot plants and shift the
    // shoulders against the stride, settling both feet at the chopping mark.
    const u = walkTime / walkDuration
    const progress = ease(0, 1, u)
    const phase = u * 8 * PI
    const walking = ease(0, .08, u) - ease(.82, 1, u)
    const swing = walking * sin(phase)
    const lift = walking * cos(phase)
    const px = 269 + 344 * progress + 70 * step
    const py = 609 + 126 * progress
    const scale = .81 - .6 * (1 - progress)
    const seconds = hello === null ? 0 : time - hello
    if (seconds >= 1.55) hello = null
    const greeting = ease(0, .24, seconds) - ease(1.05, 1.44, seconds)
    const hop = 43 * sin(PI * clamp((seconds - .04) / .42))
    const breath = idle * wave * 3.6 - Math.abs(lift) * 19 - hop
    world.style.transform = `scale(${1.012 + .029 * step}) translate(${-lookX * .35 + shock * .56}%, ${-lookY * .25 + shock * .75}%)`
    transform('sprite', move(px, py) + ` scale(${scale}) translate(-345 -672)`)
    // Keep the keyboard and pointer target over the moving character.
    greet.style.left = `${px / 16}%`
    greet.style.top = `${py / 9}%`
    greet.style.transform = `translate(-50%, -100%) scale(${scale / .81})`
    transform('body', move(0, breath - Math.abs(stride) * 12 + shock * 8) + turn(lean + idle * wave * .42 + swing * 2, 488, 795))
    transform('leftFoot', move(-23 * stride + swing * 41, -Math.max(0, -stride, lift) * 35 - hop))
    transform('rightFoot', move(23 * stride - swing * 41, -Math.max(0, stride, -lift) * 35 - hop))
    const salute = greeting * (100 + 19 * sin(seconds * 19))
    transform('farArm', turn(-lean * 2 + step * 9 + idle * 2.3 * cos(time * 2.6) - swing * 15 - salute, 651, 535))
    transform('head', turn(nod + idle * (lookY * 2.4 - 4 * glance + wave * .6) - swing * 3 - greeting * 5, 491, 526))
    transform('cap', move(0, shock * 16 - hop * .84) + turn(-greeting * 10, 343, 333))
    drawGreeting(seconds)
    const blink = (time % 4.7 > 3.11 && time % 4.7 < 3.24) || (t > .94 && t < 1.18) || (seconds > .22 && seconds < .84)
    show('openEyes', blink ? 0 : 1)
    show('shutEyes', blink ? 1 : 0)
    transform('pupil', move(7 + idle * lookX * 16, -2 + idle * lookY * 12 - 9 * glance + step * 6))

    // Keep the sleeve attached to the wrist and turn the blade into the strike.
    const y = wrist + idle * 2 * wave
    const reach = clamp((x - 405) / 236)
    const shoulder = 350 + reach * 33
    const seam = `M${shoulder} 555 Q${shoulder - 34 + reach * 112} ${649 - 45 * reach} ${x - 44} ${y + 19}`
    node('sleeve').setAttribute('d', seam)
    node('sleeveLine').setAttribute('d', seam)
    transform('cuff', move(x - 405, y - 593))
    transform('grip', move(x, y))
    transform('axe', turn(angle + idle * wave * 1.4 + swing * 4))
    const roll = ease(.35, .68, t) - ease(1.46, 1.84, t)
    transform('bit', `scale(1 ${cos(PI * roll)})`)
    transform('paw', turn(16 * reach))
  }

  function drawPine(t: number, hit: number, wave: number) {
    show('prompt', 1 - ease(0, .27, t))
    show('halo', .44 + .12 * wave + (aimX > .4 ? .22 : 0))
    node('ring').setAttribute('r', String(79 + 6 * wave))
    show('ring', .65 - .24 * wave)
    show('cut', hit >= 0 ? 1 : 0)
    show('swish', ease(.90, .984, t) * (1 - ease(.984, 1.067, t)))
    show('impact', hit < 0 ? 0 : 1 - ease(0, .18, hit))
    transform('impact', move(1019, 510) + ` scale(${.36 + 1.1 * clamp(hit / .135)})`)

    const fall = hit - .06
    node('sign').setAttribute('visibility', fall < 0 ? 'hidden' : 'visible')
    if (fall < 0) return
    const dt = fall - .38
    const bounce = dt < 0 ? -410 * (1 - (fall / .38) ** 2) : 34 * sin(dt * 18) * exp(-6 * dt)
    const swing = dt < 0 ? -8 : -8 * cos(dt * 10) * exp(-2.7 * dt) + .75 * wave
    transform('sign', move(1161, 62 + bounce) + turn(swing))
    if (fall > .45 && !revealed) {
      revealed = true
      reveal(true)
    }
  }

  function drawParticles(hit: number) {
    motes.forEach((m, i) => {
      const u = time * .5 + i * 4
      m.setAttribute('transform', move(45 + (i * 413) % 1490 + cos(u) * 35, 90 + (i * 127) % 682 + sin(.73 * u) * 44))
      m.setAttribute('opacity', String(.48 + .44 * sin(u * 2.5)))
    })
    show('chips', hit >= 0 && hit < 1.2 ? 1 : 0)
    show('needles', hit >= 0 && hit < 3.1 ? 1 : 0)
    if (hit < 0 || hit >= 3.1) return
    chips.forEach((chip, i) => {
      const s = hit - i % 4 * .017
      const vx = -140 - (i * 151) % 465
      const vy = -570 + (i * 143) % 815
      const y = 518 + vy * s + 870 * s * s
      const airborne = s >= 0 && y < 731
      chip.setAttribute('visibility', airborne ? 'visible' : 'hidden')
      if (airborne) chip.setAttribute('transform', move(1022 + vx * s, y) + turn(i * 47 + 450 * s) + ` scale(${1 - s * .37})`)
    })
    leaves.forEach((leaf, i) => {
      const s = hit - i % 7 * .1
      leaf.setAttribute('opacity', String(s > 0 ? 1 - ease(1.74, 2.3, s) : 0))
      const position = move(990 + i * 467 % 630 - 146 * s + 44 * sin(s * 6 + i), -50 + 345 * s + 32 * cos(5 * s + i))
      leaf.setAttribute('transform', position + turn(i * 31 + 95 * sin(i + 4 * s)))
    })
  }

  function draw() {
    const t = start === null ? 0 : time - start
    const hit = t - 1
    const wave = sin(time * 2.6)
    lookX += (aimX - lookX) * .12
    lookY += (aimY - lookY) * .12
    drawTimber(t, hit, wave)
    drawPine(t, hit, wave)
    drawParticles(hit)
  }

  function tick(stamp: number) {
    const dt = Math.max(0, Math.min(.065, (stamp - last) / 1000))
    time += dt
    // A tap on the pine during the entrance brings Timber to it before impact.
    if (walkTime < walkDuration) walkTime = Math.min(walkDuration, walkTime + dt * (start === null ? 1 : 3))
    last = stamp
    draw()
    frameId = requestAnimationFrame(tick)
  }

  function schedule() {
    cancelAnimationFrame(frameId)
    if (visible && !paused && !document.hidden) {
      last = performance.now()
      frameId = requestAnimationFrame(tick)
    }
  }

  const observer = new IntersectionObserver(([entry]) => {
    visible = !!entry?.isIntersecting
    schedule()
  })
  observer.observe(world)
  document.addEventListener('visibilitychange', schedule)
  draw()

  return {
    look(event?: PointerEvent) {
      if (paused || event?.pointerType === 'touch') return
      const rect = world.getBoundingClientRect()
      aimX = event ? ((event.clientX - rect.left) / rect.width - .34) * 1.55 : 0
      aimY = event ? ((event.clientY - rect.top) / rect.height - .44) * 1.7 : 0
    },
    greet() {
      // Finish an axe swing before returning a wave. A paused scene can
      // still switch between a smiling greeting and the normal resting pose.
      if (paused) {
        walkTime = walkDuration
        hello = hello === null ? time - .61 : null
      } else {
        hello = start === null ? time : Math.max(time, start + 2.2)
      }
      draw()
    },
    strike() {
      if (!paused && start !== null && time - start < 2.2) return
      hello = null
      if (paused) walkTime = walkDuration
      revealed = false
      reveal(false)
      start = paused ? time - 5 : time
      draw()
    },
    pause(value: boolean, skipWalk = false) {
      paused = value
      if (skipWalk) {
        walkTime = walkDuration
        draw()
      }
      schedule()
    },
    dispose() {
      observer.disconnect()
      document.removeEventListener('visibilitychange', schedule)
      cancelAnimationFrame(frameId)
    },
  }
}
