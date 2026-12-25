import * as THREE from 'three'
import { bank } from './park-terrain'

// The waterfall follows a parabolic spillway. Its foam runs along UVs while
// the lake samples world coordinates, so waves stay anchored as the camera turns.
export function watercourse(parent: THREE.Group, waterfall: THREE.Group) {
  const time = { value: 0 }
  const night = { value: 0 }
  const vertexShader = `
    varying vec2 coord;
    varying vec3 p;
    void main() {
      coord = uv;
      p = position;
      gl_Position = projectionMatrix * modelViewMatrix * vec4(position, 1.);
    }`
  function paintedWater(fragment: string) {
    return new THREE.ShaderMaterial({
      side: THREE.DoubleSide,
      uniforms: { time, night }, vertexShader,
      fragmentShader: `
        varying vec2 coord;
        varying vec3 p;
        uniform float time;
        uniform float night;
        void main() {
          vec3 color;
          ${fragment}
          color *= mix(vec3(1.), vec3(.10,.28,.48), night);
          gl_FragColor = vec4(color, 1.);
          #include <colorspace_fragment>
        }`,
    })
  }
  const lake = new THREE.PlaneGeometry(16, 20, 128, 160).rotateX(-Math.PI / 2).translate(3, 0, 6)
  const uv = lake.getAttribute('uv'), pos = lake.getAttribute('position')
  for (let i = 0; i < pos.count; i++) uv.setX(i, -bank(pos.getX(i), pos.getZ(i)))
  const water = new THREE.Mesh(lake, paintedWater(`
    float eddy = length(vec2(p.x*.68, p.z+1.48));
    float shimmer = sin(32.*p.z - time*3. + sin(7.*p.x+time) + sin(p.x*4.-time*2.));
    float crest = sin(eddy*18.-time*4.+.8*sin(10.*p.x));
    float fleck = sin(4.*p.x+p.z*13.+sin(p.z*5.+time));
    float flash = smoothstep(.75,1.,shimmer) * smoothstep(.5,.83,fleck);
    float shallows = 1. - smoothstep(.0, 1.37, coord.x);
    color = mix(vec3(.006,.26,.35), vec3(.035,.68,.61), shallows);
    color += vec3(.006,.06,.06)*sin(p.x*4.+p.z*2.+time*.8);
    color = mix(color,vec3(.74,1.,.97), clamp(flash*.74 + smoothstep(.84,1.,crest)*(1.-smoothstep(.35,2.8,eddy)) + .8*(1.-smoothstep(.03,.1,coord.x)),0.,1.));
  `))
  parent.add(water)
  const curtain = new THREE.PlaneGeometry(1, 1, 60, 44)
  const pts = curtain.getAttribute('position')
  for (let i = 0; i < pts.count; i++) {
    const a = pts.getX(i), t = .5 - pts.getY(i)
    pts.setXYZ(i, a * (2.28 + .54 * t), 3.34 - 3.42 * t * t + .044 * Math.sin(37 * a),
      -1.48 + 2.45 * t + .09 * Math.sin(42 * a + t) + .05 * Math.sin(93 * a))
  }
  const falls = new THREE.Mesh(curtain, paintedWater(`
    float x = coord.x + .006*sin(8.*coord.y + time);
    float streak = sin(x*97.+.5*sin(13.*coord.y+time*6.))+sin(x*223.)*.43;
    float rush = sin(coord.y*25.+time*14.+x*42.) + sin(x*46.);
    float foam = smoothstep(.5,1.4,streak+.28*rush);
    color = mix(vec3(.029,.42,.65),vec3(.35,.84,.92),streak*.37+.52);
    color = mix(color,vec3(.92,1.,1.),clamp(foam + smoothstep(.63,.85,coord.y)*.65 + (1.-smoothstep(.01,.15,coord.y)),0.,1.));
  `))
  waterfall.add(falls)
  const spray = new THREE.InstancedMesh(new THREE.SphereGeometry(1, 7, 5), new THREE.MeshBasicMaterial({ color: 0xe3fffe }), 135)
  const dummy = new THREE.Object3D()
  spray.frustumCulled = false
  waterfall.add(spray)
  return (seconds: number, dark: boolean) => {
    night.value = Number(dark)
    time.value = seconds
    spray.material.color.setHex(dark ? 0x8ad9ee : 0xe3fffe)
    for (let i = 0; i < spray.count; i++) {
      const t = (seconds * (1.11 + i % 4 * .19) + i * .618) % 1
      const x = Math.sin(i * 38) * 1.31
      const bubble = i < 68
      dummy.position.set(x * (1 + .13 * t), bubble ? .082 + .1 * Math.sin(i + 6.28 * t)
        : (.6 + (i % 7) * .29) * t * (1 - t), .94 + Math.sin(i) * .24 + (bubble ? .24 : .83) * t)
      dummy.scale.setScalar(bubble ? .105 + i % 6 * .023 : .013 + .033 * (1 - t))
      dummy.updateMatrix()
      spray.setMatrixAt(i, dummy.matrix)
    }
    spray.instanceMatrix.needsUpdate = true
  }
}
