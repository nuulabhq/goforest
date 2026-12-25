<script setup lang="ts">
import { Pause, Play } from 'lucide-vue-next'
import timber from '~/assets/forest/timber.svg?raw'
import { createTrailhead } from '~/lib/trailhead'

const { isNight } = useForestTheme()
const beginEntrance = useSceneEntrance()
const world = ref<HTMLElement>()
const paused = ref(false)
const ready = ref(false)
const revealed = ref(false)
let scene: ReturnType<typeof createTrailhead> | undefined
let motion: MediaQueryList
const syncMotion = () => setPaused(motion.matches, motion.matches)

function setPaused(value: boolean, skipWalk = false) {
  paused.value = value
  scene?.pause(value, skipWalk)
}

onMounted(() => {
  motion = window.matchMedia('(prefers-reduced-motion: reduce)')
  scene = createTrailhead(world.value!, visible => { revealed.value = visible })
  setPaused(motion.matches, !beginEntrance('clearing') || motion.matches)
  ready.value = true
  motion.addEventListener('change', syncMotion)
})

onBeforeUnmount(() => {
  motion?.removeEventListener('change', syncMotion)
  scene?.dispose()
})
</script>

<template>
  <div
    class="stage"
    :class="{ night: isNight, ready }"
    @pointermove="scene?.look($event)"
    @pointerleave="scene?.look()"
  >
    <div ref="world" class="world">
      <img class="plate" :src="isNight ? '/forest/moonlight.webp' : '/forest/clearing.webp'" alt="" fetchpriority="high" width="1672" height="941" />
      <svg viewBox="0 0 1600 900" class="art" aria-hidden="true" xmlns="http://www.w3.org/2000/svg">
        <defs>
          <radialGradient id="sun">
            <stop stop-color="#fffac5"/><stop offset=".18" stop-color="#ffcf51" stop-opacity=".8"/><stop offset="1" stop-color="#ffb813" stop-opacity="0"/>
          </radialGradient>
        </defs>
        <g id="dust" v-show="ready">
          <g v-for="i in 32" :key="i">
            <circle r="19" fill="url(#sun)" opacity=".48" />
            <circle :r="2 + i % 3" fill="#fffdd3" />
          </g>
        </g>
        <g id="cut" opacity="0" stroke-linejoin="round">
          <path d="M982 522L1022 495L1061 485L1034 511L1046 507L1016 530Z" fill="#8b401e" stroke="#54261e" stroke-width="4"/>
          <path d="M982 522L1024 511L1018 517L1045 508L1016 530Z" fill="#ffc064"/>
          <path d="M985 522L1025 516L1006 524Z" fill="#ffe59c"/>
        </g>
        <g id="swish" opacity="0" stroke="none" fill="#fff8bf">
          <path d="M504 246Q817 65 1009 515Q836 132 504 246Z" opacity=".76"/>
          <path d="M614 172Q805 155 921 311Q800 174 614 172Z" opacity=".53"/>
        </g>
        <g id="sprite" transform="translate(269 609) scale(.21) translate(-345 -672)">
          <g v-html="timber" />
          <g id="twinkles" opacity="0" fill="#fff8b5" stroke="#ed931e" stroke-width="2.5">
            <path v-for="i in 9" :key="i" d="M0-25Q3-3 19 0Q3 3 0 25Q-3 3-19 0Q-3-3 0-25Z" />
          </g>
        </g>
        <g id="impact" opacity="0" fill="#fff5b8">
          <path d="M0-20L-27-101L6-28L59-85L25-16L106-26L34 5L65 36L18 21L17 92L-11 35L-72 59L-26 5L-71-20Z"/>
          <circle r="120" fill="url(#sun)"/>
        </g>
        <g id="chips" opacity="0">
          <path v-for="i in 15" :key="i" d="M-12-5L8-7L14 1L-8 7Z" :fill="['#ffe39d', '#ffbe55', '#bf6426'][i % 3]" stroke="#743416" stroke-width="2" />
        </g>
        <g id="needles" opacity="0">
          <g v-for="i in 19" :key="i">
            <path d="M-21 1Q-7-17 20-5Q4 14-21 1Z" :fill="['#b5c83f', '#8db02c', '#e8b636', '#629134'][i % 4]" />
            <path d="M-24 2L10-4" stroke="#476b31" stroke-width="2" />
          </g>
        </g>
        <g id="prompt" v-show="ready" transform="translate(1196 331)" text-anchor="middle">
          <circle id="halo" r="152" fill="url(#sun)" opacity=".42"/>
          <g fill="none" stroke="#ffe98a" stroke-width="8" stroke-linejoin="round" stroke-linecap="round" style="filter:drop-shadow(0 3px 1px #633110) drop-shadow(0 0 10px #ffb22b)">
            <path d="M0-57L32-16H8L42 24H4V55M0-57L-32-16H-8L-42 24H-6"/>
            <circle id="ring" r="86" stroke-width="3"/>
          </g>
          <g fill="#fffbe1" stroke="#4d250f" stroke-width="7" paint-order="stroke" stroke-linejoin="round">
            <text y="139" font-size="39" font-weight="700" letter-spacing="-.7">Tap the pine</text>
          </g>
        </g>
        <g id="sign" visibility="hidden" transform="translate(1161 62)">
          <g stroke-linecap="round" stroke-linejoin="round" fill="none">
            <path d="M-142 160L0 0L142 160" stroke="#42281c" stroke-width="17"/>
            <path d="M-142 160L0 0L142 160" stroke="#dca05b" stroke-width="9"/>
            <path d="M-142 160L0 0L142 160" stroke="#8e522f" stroke-width="9" stroke-dasharray="1 12"/>
            <circle r="17" cy="0" fill="#364051" stroke="#291c1d" stroke-width="6"/>
            <path d="M-8-6Q-4-12 6-8" stroke="#eab18b" stroke-width="4"/>
            <path d="M-215 126L-40 122L-24 128L-20 122L213 120L218 223L211 234L215 288L-216 294L-221 238L-209 227L-219 227Z" fill="#874423" stroke="#40241a" stroke-width="8"/>
            <path d="M-215 126L-40 122L-24 128L-20 122L213 120L216 217L196 228L211 230L209 275L-215 281L-221 238L-202 224L-219 227Z" fill="#f1b761" stroke="#592d1f" stroke-width="5"/>
            <path d="M-207 137Q-80 130-22 137L201 130M-205 266L-158 264M170 268L201 264" stroke="#ffe08b" stroke-width="5"/>
            <path d="M-211 156L-147 150M108 261L199 257M-208 248L-97 255M125 145L193 142" stroke="#b86a35" stroke-width="3"/>
            <circle cx="-187" cy="152" r="6" fill="#603a2b"/><circle cx="189" cy="148" r="6" fill="#603a2b"/>
            <path d="M140 225H181L165 210M181 225L165 240" stroke="#4d251d" stroke-width="8"/>
          </g>
          <g fill="#4d251d" text-anchor="middle">
            <text y="180" font-size="25" letter-spacing="6" font-weight="800">TRAIL 01</text>
            <text x="-25" y="238" font-size="40" letter-spacing="-1.3" font-weight="850">Getting Started</text>
          </g>
        </g>
      </svg>
      <button
        v-if="ready"
        type="button"
        class="chop"
        :aria-label="revealed ? 'Swing the axe again' : 'Tap the pine to reveal the Getting Started sign'"
        @click="scene?.strike()"
      />
      <button
        v-show="ready"
        type="button"
        class="greet"
        aria-label="Wave hello to Timber"
        title="Wave hello to Timber"
        @click="scene?.greet()"
      />
      <NuxtLink v-if="revealed" to="/docs/getting-started" class="guide" aria-label="Read Getting Started" />
      <span class="sr-only" role="status">{{ revealed ? 'Getting Started sign revealed' : '' }}</span>
    </div>
    <button
      v-if="ready"
      type="button"
      class="pause"
      :aria-label="paused ? 'Play animation' : 'Pause animation'"
      @click="setPaused(!paused)"
    >
      <Play v-if="paused" :size="17" fill="currentColor" />
      <Pause v-else :size="17" fill="currentColor" />
    </button>
  </div>
</template>

<style scoped>
.stage {
  position: relative;
  overflow: hidden;
  isolation: isolate;
  user-select: none;
  touch-action: manipulation;
  aspect-ratio: 16/9;
}

.world, .plate, .art {
  position: absolute;
  inset: 0;
  width: 100%;
  height: 100%;
  max-width: none;
}

.world { transform-origin: 65% 57% }
.night #sprite { filter: saturate(.95) brightness(.94) }
.night #dust { filter: drop-shadow(0 0 5px #ffdb48) }
@media (prefers-reduced-motion: reduce) {
  .stage:not(.ready) #sprite { transform: translate(613px, 735px) scale(.81) translate(-345px, -672px) }
}
.chop, .greet, .guide {
  position: absolute;
  cursor: pointer;
  border-radius: .75rem;
}
.chop { inset: 8% 5% 4% 14% }
.greet {
  width: 24%;
  height: 60%;
  transform-origin: 50% 100%;
  border-radius: 40%;
}
.world:has(.greet:is(:hover, :focus-visible)) #sprite { filter: drop-shadow(0 0 10px #ffd96796) }
.guide { left: 58.5%; top: 19%; width: 28%; height: 21% }
.world:has(.guide:hover) #sign { filter: brightness(1.13) }
.pause {
  position: absolute;
  top: clamp(12px, 2vw, 30px);
  right: clamp(14px, 2vw, 30px);
  display: grid;
  place-items: center;
  width: 42px;
  height: 42px;
  border-radius: 50%;
  border: 1px solid #f0fbd35c;
  color: #fff8de;
  background: #0b282cd6;
  cursor: pointer;
}
.pause:hover { background: #092821 }
.stage :focus-visible { outline: 3px solid #ffe98a; outline-offset: -3px }

@media (max-width: 600px) {
  .stage { aspect-ratio: 1.24 }
  .world { width: 143.37%; left: -28% }
  .chop { inset-inline: 20% 11% }
}
</style>
