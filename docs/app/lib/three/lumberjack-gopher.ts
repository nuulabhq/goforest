import * as THREE from 'three'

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

function box(w: number, h: number, d: number, color: number, emissive = 0x000000): THREE.Mesh {
  const geo = new THREE.BoxGeometry(w, h, d)
  const mat = new THREE.MeshStandardMaterial({
    color,
    roughness: 0.72,
    metalness: 0.06,
    emissive,
    emissiveIntensity: emissive ? 0.35 : 0,
  })
  const m = new THREE.Mesh(geo, mat)
  m.castShadow = true
  m.receiveShadow = true
  return m
}

/**
 * Builds our procedural 3D stylized Lumberjack Gopher:
 * - Iconic Go cyan body & round ears
 * - Green knit lumberjack beanie
 * - Red/crimson plaid flannel shirt + brown suspenders
 * - Wooden-handled steel axe that swings on jump/chop
 */
export function createLumberjackGopher(scale = 1): LumberjackGopherRig {
  const root = new THREE.Group()
  root.scale.setScalar(scale)

  const body = new THREE.Group()
  root.add(body)

  const CYAN = 0x67d5e8
  const CYAN_DARK = 0x4bb7cc
  const BEANIE = 0x2e7d4f
  const BEANIE_RIB = 0x215c3a
  const FLANNEL_RED = 0xc92a2a
  const FLANNEL_DARK = 0x7a1616
  const SUSPENDERS = 0x7c4a21
  const TAN = 0xf2c99d
  const DARK = 0x16222a
  const WHITE = 0xf8fafc
  const WOOD = 0x9c6631
  const STEEL = 0xcbd5e1

  // Lower cyan belly + plaid flannel torso
  const lowerBelly = box(1.12, 0.42, 0.92, CYAN)
  lowerBelly.position.set(0, 0.56, 0)
  body.add(lowerBelly)

  const torso = box(1.18, 0.76, 0.98, FLANNEL_RED)
  torso.position.set(0, 1.08, 0)
  body.add(torso)

  // Plaid check stripes (front & back & sides)
  for (const x of [-0.36, 0, 0.36]) {
    const stripe = box(0.14, 0.77, 1.01, FLANNEL_DARK)
    stripe.position.set(x, 1.08, 0)
    body.add(stripe)
  }
  for (const y of [0.88, 1.12, 1.32]) {
    const hStripe = box(1.21, 0.11, 1.01, FLANNEL_DARK)
    hStripe.position.set(0, y, 0)
    body.add(hStripe)
  }
  // Suspenders + brass buttons
  for (const x of [-0.28, 0.28]) {
    const strap = box(0.1, 0.78, 1.03, SUSPENDERS)
    strap.position.set(x, 1.09, 0)
    body.add(strap)
    const buckle = box(0.12, 0.08, 1.05, 0xfbbf24)
    buckle.position.set(x, 0.82, 0)
    body.add(buckle)
  }

  // Little gopher tail
  const tail = box(0.24, 0.18, 0.34, CYAN_DARK)
  tail.position.set(0, 0.58, -0.58)
  tail.rotation.x = -0.35
  body.add(tail)

  // Head group (tracks pointer!)
  const head = new THREE.Group()
  head.position.set(0, 1.54, 0)
  body.add(head)

  const cranium = box(1.1, 0.86, 0.94, CYAN)
  cranium.position.set(0, 0.36, 0)
  head.add(cranium)

  // Round ears
  for (const sx of [-1, 1]) {
    const ear = box(0.24, 0.24, 0.18, CYAN)
    ear.position.set(sx * 0.56, 0.66, 0.02)
    head.add(ear)
    const innerEar = box(0.12, 0.12, 0.2, CYAN_DARK)
    innerEar.position.set(sx * 0.56, 0.66, 0.04)
    head.add(innerEar)
  }

  // Big iconic Go Gopher eyes
  for (const sx of [-1, 1]) {
    const eyeWhite = box(0.36, 0.36, 0.12, WHITE)
    eyeWhite.position.set(sx * 0.25, 0.42, 0.46)
    head.add(eyeWhite)
    const pupil = box(0.15, 0.15, 0.15, DARK)
    pupil.position.set(sx * 0.23, 0.42, 0.49)
    head.add(pupil)
    const glint = box(0.05, 0.05, 0.16, WHITE)
    glint.position.set(sx * 0.27, 0.47, 0.50)
    head.add(glint)
  }

  // Snout, nose & buck teeth
  const snout = box(0.42, 0.2, 0.2, TAN)
  snout.position.set(0, 0.18, 0.48)
  head.add(snout)
  const nose = box(0.18, 0.11, 0.12, DARK)
  nose.position.set(0, 0.26, 0.58)
  head.add(nose)
  const toothL = box(0.1, 0.14, 0.07, WHITE)
  toothL.position.set(-0.06, 0.04, 0.52)
  head.add(toothL)
  const toothR = box(0.1, 0.14, 0.07, WHITE)
  toothR.position.set(0.06, 0.04, 0.52)
  head.add(toothR)

  // Ribbed Green Lumberjack Beanie
  const beanieCuff = box(1.2, 0.22, 1.04, BEANIE)
  beanieCuff.position.set(0, 0.78, -0.02)
  beanieCuff.rotation.z = 0.06
  head.add(beanieCuff)

  const beanieCrown = box(1.06, 0.32, 0.92, BEANIE)
  beanieCrown.position.set(0, 1.02, -0.04)
  beanieCrown.rotation.z = 0.08
  head.add(beanieCrown)

  const beanieTop = box(0.76, 0.18, 0.72, BEANIE_RIB)
  beanieTop.position.set(-0.02, 1.22, -0.06)
  beanieTop.rotation.z = 0.1
  head.add(beanieTop)

  for (const x of [-0.36, -0.12, 0.12, 0.36]) {
    const rib = box(0.06, 0.24, 1.06, BEANIE_RIB)
    rib.position.set(x, 0.78, -0.02)
    rib.rotation.z = 0.06
    head.add(rib)
  }

  // Arms
  const leftArm = new THREE.Group()
  leftArm.position.set(-0.68, 1.26, 0)
  body.add(leftArm)
  const leftSleeve = box(0.28, 0.48, 0.3, FLANNEL_RED)
  leftSleeve.position.set(0, -0.18, 0)
  leftArm.add(leftSleeve)
  const leftPaw = box(0.22, 0.16, 0.22, TAN)
  leftPaw.position.set(0, -0.44, 0.04)
  leftArm.add(leftPaw)

  const rightArm = new THREE.Group()
  rightArm.position.set(0.68, 1.26, 0)
  body.add(rightArm)
  const rightSleeve = box(0.28, 0.48, 0.3, FLANNEL_RED)
  rightSleeve.position.set(0, -0.18, 0)
  rightArm.add(rightSleeve)
  const rightPaw = box(0.22, 0.16, 0.22, TAN)
  rightPaw.position.set(0, -0.44, 0.04)
  rightArm.add(rightPaw)

  // Lumberjack Axe held in right paw!
  const axe = new THREE.Group()
  axe.position.set(0.08, -0.36, 0.14)
  axe.rotation.set(-0.35, 0, -0.25)
  rightArm.add(axe)

  const handle = box(0.11, 1.38, 0.11, WOOD)
  handle.position.set(0, 0.42, 0)
  axe.add(handle)

  const headMount = box(0.18, 0.24, 0.16, 0x475569)
  headMount.position.set(0, 1.04, 0)
  axe.add(headMount)

  const blade = box(0.46, 0.38, 0.08, STEEL)
  blade.position.set(0.22, 1.04, 0)
  axe.add(blade)

  const edge = box(0.09, 0.42, 0.06, 0xe2e8f0, 0x34d399)
  edge.position.set(0.46, 1.04, 0)
  axe.add(edge)

  // Legs
  const leftLeg = new THREE.Group()
  leftLeg.position.set(-0.32, 0.38, 0)
  body.add(leftLeg)
  const leftFoot = box(0.32, 0.22, 0.46, TAN)
  leftFoot.position.set(0, -0.22, 0.08)
  leftLeg.add(leftFoot)

  const rightLeg = new THREE.Group()
  rightLeg.position.set(0.32, 0.38, 0)
  body.add(rightLeg)
  const rightFoot = box(0.32, 0.22, 0.46, TAN)
  rightFoot.position.set(0, -0.22, 0.08)
  rightLeg.add(rightFoot)

  return {
    root,
    body,
    head,
    leftLeg,
    rightLeg,
    leftArm,
    rightArm,
    axe,
    update(time: number, speed: number, chopProgress: number, lookX: number, lookY: number) {
      const cycle = time * (5.2 + speed * 4.5)
      const stride = 0.55 + speed * 0.25

      leftLeg.rotation.x = Math.sin(cycle) * stride
      rightLeg.rotation.x = -Math.sin(cycle) * stride
      leftArm.rotation.x = -Math.sin(cycle) * stride * 0.75

      // Hop + playful axe swing when chopProgress > 0
      const hopArc = Math.sin(chopProgress * Math.PI)
      const bounce = Math.abs(Math.sin(cycle)) * 0.11 + hopArc * 0.95
      body.position.y = bounce
      body.rotation.z = Math.sin(cycle) * 0.045
      body.rotation.y = hopArc * Math.PI * 2 * (chopProgress > 0 ? 1 : 0)

      if (chopProgress > 0) {
        rightArm.rotation.x = -1.6 * Math.sin(chopProgress * Math.PI)
        axe.rotation.z = -0.25 - 0.9 * Math.sin(chopProgress * Math.PI)
      } else {
        rightArm.rotation.x = Math.sin(cycle) * stride * 0.45 - 0.35
        axe.rotation.z = -0.25 + Math.sin(cycle) * 0.08
      }

      head.rotation.y = THREE.MathUtils.lerp(head.rotation.y, lookX * 0.38, 0.12)
      head.rotation.x = THREE.MathUtils.lerp(head.rotation.x, lookY * 0.2, 0.12)
    },
  }
}
