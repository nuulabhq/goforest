<script setup lang="ts">
import timber from '~/assets/forest/timber.svg?raw'
import type { LandmarkId } from '~/lib/three/park-map-scene'
import { isScene, scenes, type BannerId, type Mark } from '~/lib/scenes'

const props = defineProps<{
  landmark: BannerId
  trigger: number
  paused: boolean
  offscreen: boolean
}>()

const tricks = {
  cabin: 'Flip Timber’s beanie',
  waterfall: 'Help Timber spot a jumping trout',
  mountain: 'Make Timber call out an echo',
  bridge: 'Play peekaboo with Timber',
  watchtower: 'Look through Timber’s telescope',
  zipline: 'Give Timber a swing',
}

// Feet in the panorama, with distance expressed as the height of the character.
// The bends in each trail match the painting. Timber grows as he approaches.
const emit = defineEmits<{ interact: [] }>()
const entrances: Record<LandmarkId, Mark[]> = {
  cabin: [[454, 313, 83], [527, 326, 105], [599, 347, 142], [674, 382, 181]],
  waterfall: [[319, 364, 88], [379, 372, 105], [429, 371, 117], [483, 369, 138]],
  mountain: [[887, 274, 39], [828, 295, 67], [874, 313, 83], [792, 340, 114], [696, 382, 164]],
  bridge: [[432, 228, 85], [519, 213, 105], [583, 201, 118], [637, 183, 128]],
  watchtower: [[901, 312, 64], [972, 329, 90], [990, 348, 111], [900, 366, 136], [824, 391, 156]],
  zipline: [[477, 183, 77], [540, 175, 90], [601, 179, 104], [659, 205, 119], [676, 289, 140]],
}

const beginEntrance = useSceneEntrance()
const { path, trick, visiting } = isScene(props.landmark)
  ? { path: scenes[props.landmark].path, trick: scenes[props.landmark].action + ' with Timber', visiting: true }
  : { path: entrances[props.landmark], trick: tricks[props.landmark], visiting: false }
const end = path[path.length - 1]!
const travel = ref<'enter' | 'cross' | 'ride' | 'idle'>('enter')
const position = shallowRef<Mark>(path[0]!)
const left = ref(props.landmark === 'mountain')
const playing = ref(false)
const reaction = ref(0)
const frozen = computed(() => props.paused || props.offscreen)
const riding = computed(() => props.landmark === 'zipline' && travel.value !== 'enter')
const walking = computed(() => travel.value === 'cross' || travel.value === 'enter')
const pose = computed(() => {
  const [x, y, height] = position.value
  return `translate(${x} ${y}) scale(${height / 710})`
})

let frame = 0
let elapsed = 0
let previous = 0
let fromX = 0
let targetX = 0
let duration = path.length * 365
const lerp = (a: number, b: number, t: number) => a + (b - a) * t

function draw(progress: number) {
  if (travel.value === 'enter') {
    const step = progress * (path.length - 1)
    const i = Math.min(path.length - 2, Math.floor(step))
    const a = path[i]!, b = path[i + 1]!
    const t = step - i
    position.value = [lerp(a[0], b[0], t), lerp(a[1], b[1], t), lerp(a[2], b[2], t)]
    left.value = b[0] < a[0]
  } else {
    const x = lerp(fromX, targetX, progress * progress * (3 - 2 * progress))
    // Match the arch of the deck and the sag of the cable, in both directions.
    position.value = travel.value === 'cross'
      ? [x, 145 + .00088 * (x - 845) ** 2, 128]
      : [x, 313 - .00049 * (x - 898) ** 2, 140]
  }
  if (progress === 1) {
    if (travel.value === 'enter') position.value = end
    left.value = (props.landmark === 'bridge' || props.landmark === 'zipline') && position.value[0] > 840
    travel.value = 'idle'
  }
}
function tick(now: number) {
  if (travel.value === 'idle') return
  if (previous) elapsed += Math.min(60, now - previous)
  previous = now
  draw(Math.min(1, elapsed / duration))
  if (elapsed < duration) frame = requestAnimationFrame(tick)
}
function sync() {
  cancelAnimationFrame(frame)
  previous = 0
  if (!frozen.value && travel.value !== 'idle') frame = requestAnimationFrame(tick)
}
watch(frozen, sync)
watch(() => props.trigger, () => {
  if (travel.value === 'enter') draw(1)
  if (props.landmark !== 'bridge' && props.landmark !== 'zipline') return
  fromX = position.value[0]
  const bridge = props.landmark === 'bridge'
  targetX = props.trigger % 2 ? (bridge ? 1058 : 1026) : end[0]
  left.value = targetX < fromX
  travel.value = bridge ? 'cross' : 'ride'
  duration = Math.max(360, Math.abs(targetX - fromX) * (bridge ? 5.6 : 6))
  elapsed = 0
  if (props.paused) draw(1)
  sync()
})

function react() {
  playing.value = !props.paused
  reaction.value++
  if (visiting) emit('interact')
}

onMounted(() => {
  if (!beginEntrance(props.landmark) || matchMedia('(prefers-reduced-motion: reduce)').matches) draw(1)
  sync()
})
onBeforeUnmount(() => cancelAnimationFrame(frame))
</script>

<template>
  <g class="timber-actor" :class="[landmark, { frozen, walking, riding, playing, visiting }]" :transform="pose">
    <g :key="reaction" class="swing" :class="{ travelling: travel === 'ride' }">
      <g v-if="riding">
        <path d="M-167-198L0-862L167-198" stroke="#362c2d" stroke-width="34" stroke-linejoin="round" fill="none" />
        <path d="M-167-198L0-862L167-198" stroke="#ffc456" stroke-width="14" fill="none" />
        <rect x="-73" y="-918" width="146" height="113" fill="#e94c35" stroke="#20283b" stroke-width="18" rx="28" />
        <circle cy="-862" r="33" fill="#ffd267" stroke="#20283b" stroke-width="17" />
      </g>
      <g :transform="left ? 'scale(-1 1)' : undefined">
        <g :class="{ reacting: reaction }">
          <g class="model">
            <!-- Anchor the original SVG at Timber's feet, keeping each joint independently movable. -->
            <g transform="translate(-345 -680)" v-html="timber" />
            <g v-if="reaction && landmark === 'watchtower'" class="scope" transform="translate(146 -443) rotate(-12)" stroke="#35243b" stroke-width="13" stroke-linejoin="round">
              <path d="M0-29L251-49V49L0 29Z" fill="#65372b" />
              <path d="M63-34H96V34H63Z M170-49H221V49H170Z M243-65H285V65H243Z" fill="#ffc041" />
              <ellipse cx="285" rx="25" ry="64" fill="#76deef"/>
              <path d="M279-38Q291-32 289-4" stroke="#fffbe2" stroke-width="10" fill="none" />
            </g>
          </g>
          <g v-if="reaction" class="flourish">
            <g v-if="landmark === 'waterfall'" class="trout">
              <path d="M-121 7L-194-46L-182 41Z" fill="#ec7041" stroke="#542e29" stroke-width="10"/>
              <path d="M-108-8Q-45-128 28-74L84-16" fill="#f89848" stroke="#542e29" stroke-width="9"/>
              <path d="M-135 0Q-10-111 123-13Q78 92-135 0Z" fill="#ffa74a" stroke="#542e29" stroke-width="11"/>
              <path d="M-102 0Q24 16 102-4Q58 72-102 0Z" fill="#fff6d7" />
              <circle cx="67" cy="-16" r="12" fill="#20283b" />
              <circle v-for="i in 5" :key="i" :cx="-204-i*37" :cy="10+i%2*53" :r="21-i*2" fill="#bdffff" stroke="white" stroke-width="6"/>
            </g>
            <g v-else-if="landmark === 'mountain'" transform="translate(146 -366)" stroke="#fff9ab" stroke-linecap="round" stroke-width="22" fill="none">
              <path v-for="i in 3" :key="i" class="echo" :style="{animationDelay:i*.15+'s'}" :d="`M${76*i} -106q82 106 0 212`"/>
            </g>
            <g v-else-if="landmark === 'cabin'" transform="translate(106 -560)" fill="#ff625f" stroke="#ffeaba" stroke-width="8">
              <path v-for="i in 3" :key="i" :transform="`translate(${i*124} ${-76*(i%2)})`" d="M0 38C-132-43-28-96 0-44C28-96 132-43 0 38Z"/>
            </g>
            <g v-else fill="#ffce38" stroke="#fff4b0" stroke-width="9">
              <path v-for="i in 5" :key="i" :transform="`translate(${Math.cos(i*2.8)*352} ${-355+Math.sin(i*2.8)*253})`" d="M0-68L15-13L57 0L15 13L0 68L-15 13L-57 0L-15-13Z" />
            </g>
          </g>
        </g>
      </g>
      <g v-if="riding">
        <path d="M-167-212Q0-154 167-212" stroke="#342936" stroke-width="52" fill="none" />
        <path d="M-167-212Q0-154 167-212" stroke="#ae6531" stroke-width="32" fill="none" />
        <rect x="-34" y="-208" width="68" height="50" fill="#ffd66b" stroke="#462938" stroke-width="11" rx="8" />
      </g>
    </g>
    <rect class="timber-hit" x="-325" y="-704" width="613" height="716" rx="205"
      fill="transparent" role="button" tabindex="0" :aria-label="trick"
      @click.stop="react" @keydown.enter.prevent.stop="react" @keydown.space.prevent.stop="react">
      <title>{{ trick }}</title>
    </rect>
  </g>
</template>

<style scoped>
.timber-actor { pointer-events: none }
.timber-hit { pointer-events: all; cursor: pointer; outline: none }
.timber-hit:focus-visible { stroke: #ffed91; stroke-width: 14; stroke-dasharray: 26 14 }
.timber-actor:has(.timber-hit:hover) .model { filter: drop-shadow(0 0 14px #ffdf77) }
.frozen :deep(*) { animation-play-state: paused !important }
.model :deep(#timber-openEyes) { animation: blink 4.3s linear infinite }
.model :deep(#timber-shutEyes) { animation: eyes 4.3s linear infinite }
@keyframes blink { 0%, 69%, 73%, 100% { opacity: 1 } 70%,72% { opacity: 0 } }
@keyframes eyes { 0%, 69%, 73%, 100% { opacity: 0 } 70%,72% { opacity: 1 } }

.walking :deep(#timber-body) { animation: step .215s ease-in-out infinite }
.walking :deep(#timber-leftFoot), .walking :deep(#timber-rightFoot) { animation: stride .43s linear infinite }
.walking :deep(#timber-rightFoot) { animation-delay: -.215s }
.walking :deep(#timber-farArm) { transform-origin: 651px 534px; animation: arm .43s ease-in-out infinite alternate }
@keyframes step { 50% { transform: translateY(-20px) } }
@keyframes stride { 0%,100% { transform: translateX(-48px) } 25% { transform: translateY(-54px) } 50% { transform: translateX(48px) } }
@keyframes arm { from { transform: rotate(-28deg) } to { transform: rotate(35deg) } }

.riding :deep(#timber-character > ellipse) { display: none }
.riding .swing { transform-origin: 0 -862px; animation: sway 1.6s ease-in-out infinite alternate }
.riding .travelling { animation: sail 2s ease-in-out }
.riding.playing .swing:has(.reacting) { animation: sail 1.5s ease-in-out }
@keyframes sway { from { transform: rotate(-3deg) } to { transform: rotate(3deg) } }
@keyframes sail { 20% { transform: rotate(23deg) } 58% { transform: rotate(-16deg) } 83% { transform: rotate(8deg) } }

.playing .reacting .flourish, .playing .scope { animation: reveal 1.85s ease both }
.playing .reacting :deep(#timber-farArm) { transform-origin: 651px 534px; animation: cheer 1.54s ease }
.playing .reacting :deep(#timber-head) { transform-origin: 491px 526px; animation: nod 1.5s ease }
.visiting.playing .reacting .model { transform-origin: 0 0; animation: hop .78s ease-in-out }
@keyframes hop {
  19% { transform: scale(1.05, .91) }
  46% { transform: translateY(-102px) rotate(-7deg) }
  72% { transform: scale(1.03, .96) }
}
.cabin.playing .reacting :deep(#timber-cap) { transform-origin: 458px 284px; animation: toss 1.4s ease }
.bridge.playing .reacting .model { animation: peek 1.7s ease }
.bridge.playing .reacting .flourish { animation-delay: .69s }
.zipline.playing .reacting :deep(#timber-leftFoot) { animation: kick .41s ease 4 }
.mountain.playing .echo { animation: call .83s ease-out both 2 }
.trout { transform: translate(711px,-248px) }
.waterfall.playing .trout { animation: leap 1.75s linear both }
@keyframes reveal { 0%, 100% { opacity: 0 } 20%, 80% { opacity: 1 } }
@keyframes cheer { 20%, 51% { transform: rotate(-107deg) } 37%, 69% { transform: rotate(-67deg) } }
@keyframes nod { 24% { transform: rotate(-16deg) } 62% { transform: rotate(7deg) } }
@keyframes toss { 46% { transform: translateY(-280px) rotate(182deg) } 81%,100% { transform: rotate(360deg) } 91% { transform: translateY(-28px) rotate(360deg) } }
@keyframes peek { 22%, 41% { transform: translateY(295px) } 56% { transform: translateY(-110px) } 72% { transform: translateY(26px) } }
@keyframes kick { 48% { transform: translate(45px,-82px) } }
@keyframes call { from { transform: scale(.56); opacity: 1 } to { transform: scale(2); opacity: 0 } }
@keyframes leap {
  0% { transform: translate(369px,36px) rotate(-61deg); opacity: 0 }
  16% { transform: translate(583px,-261px) rotate(-37deg); opacity: 1 }
  39% { transform: translate(872px,-435px) rotate(-5deg) }
  59% { transform: translate(1124px,-359px) rotate(27deg) }
  87% { transform: translate(1436px,-37px) rotate(56deg); opacity: 1 }
  100% { transform: translate(1509px,62px) rotate(70deg); opacity: 0 }
}
</style>
