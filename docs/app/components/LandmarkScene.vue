<script setup lang="ts">
import { Hand, Pause, Play } from 'lucide-vue-next'
import { isScene, scenes, type BannerId } from '~/lib/scenes'

const props = defineProps<{ landmark: BannerId }>()
const { isNight } = useForestTheme()
const { landmark: soundscape } = useForestSound()
const uid = useId()

// The two park atlases have three panoramas each. Keep four pixels clear
// of each cut. Individual paintings use the same 1254 × 408 coordinates.
const panels = {
  waterfall: { y: 4, action: 'Skip a stone' },
  cabin: { y: 422, action: 'Open the door' },
  bridge: { y: 840, action: 'Cross the bridge' },
  mountain: { y: 4, action: 'Light the gate' },
  watchtower: { y: 422, action: 'Sweep the beacon' },
  zipline: { y: 840, action: 'Ride the zipline' },
}
// TrailBanner keys the entire stage by route and location.
const panel = isScene(props.landmark)
  ? { stop: props.landmark, y: 0, ...scenes[props.landmark] }
  : { stop: null, sound: props.landmark, ...panels[props.landmark] }
const { stop, sound } = panel
const atlas = ['waterfall', 'cabin', 'bridge'].includes(props.landmark) ? 'lakeside' : 'highlands'
const background = stop ? '/forest/scenes/' + stop + '.webp' : '/forest/' + atlas + '.webp'
const scene = ref<HTMLElement>()
const trigger = ref(0)
const paused = ref(false)
const offscreen = ref(true)
const still = computed(() => paused.value || offscreen.value)
const action = computed(() => {
  if (trigger.value % 2 && props.landmark === 'cabin') return 'Close the door'
  return panel.action
})
let observer: IntersectionObserver
let motion: MediaQueryList
function updateMotion() { paused.value = motion.matches }

onMounted(() => {
  soundscape.value = sound
  motion = matchMedia('(prefers-reduced-motion: reduce)')
  updateMotion()
  motion.addEventListener('change', updateMotion)
  observer = new IntersectionObserver(([entry]) => { offscreen.value = !entry?.isIntersecting })
  observer.observe(scene.value!)
})
onBeforeUnmount(() => {
  observer?.disconnect()
  motion?.removeEventListener('change', updateMotion)
  if (soundscape.value === sound) soundscape.value = null
})
</script>

<template>
  <div ref="scene" class="panorama" :class="{ night: isNight, still }" :data-landmark="landmark">
    <svg class="painting" viewBox="0 0 1254 408" xmlns="http://www.w3.org/2000/svg" @click="trigger++">
      <defs>
        <g :id="'view-' + uid">
          <image width="1254" :height="stop ? 408 : 1254" :y="-panel.y" :href="background" />
          <rect v-if="isNight" width="1254" height="408" fill="#072357" opacity=".44" />
        </g>
        <!-- Only the painted wood is in front of Timber. The openings between rails stay transparent. -->
        <clipPath :id="'near-' + uid">
          <template v-if="landmark === 'bridge'">
            <path d="M595 149Q848 31 1098 148V160Q848 45 595 161Z"/>
            <path d="M595 171Q848 52 1098 170V183Q848 66 595 184Z"/>
            <path d="M595 194Q848 84 1098 194V280H595Z"/>
            <path d="M520 239Q537 214 569 224L572 209Q579 198 606 196V280H520Z M1090 196L1120 197L1132 214V275H1090Z"/>
            <path d="M588 199V127H615V201Z M668 195V111H688V190Z M766 165V85H789V165Z M909 166V85H931V166Z M1022 198V108H1043V198Z M1082 198V123H1111V198Z"/>
          </template>
          <path v-else-if="landmark === 'zipline'"
            d="M451 148Q545 119 642 149V154Q545 125 451 154Z M451 162Q545 142 642 162V166Q545 147 451 166Z M450 179Q549 158 646 179V200H450Z M454 150H461V182H454Z M496 139H503V175H496Z M531 132H537V172H531Z M590 136H597V175H590Z M635 147H642V187H635Z" />
          <path v-else-if="landmark === 'waterfall'" d="M265 408V330L312 354Q380 302 402 386Q428 380 451 408Z" />
        </clipPath>
      </defs>
      <use :href="'#view-' + uid" />
      <g class="motes">
        <circle v-for="i in 24" :key="i" :cx="406 + (i * 167) % 830" :cy="42 + (i * 61) % 333"
          :r="1 + i % 3" fill="#fff6ac" :style="{ animationDelay: -i * .63 + 's' }" />
      </g>
      <LakesideEffects
        v-if="landmark === 'waterfall' || landmark === 'bridge' || landmark === 'cabin'"
        :landmark="landmark" :trigger="trigger" :paused="still" :night="isNight" />
      <HighlandEffects v-else-if="landmark === 'mountain' || landmark === 'watchtower' || landmark === 'zipline'" :landmark="landmark" :trigger="trigger" :paused="still" :night="isNight" />
      <SceneEffects v-else-if="stop" :scene="stop" :trigger="trigger" :paused="still" :night="isNight" />
      <LandmarkTimber :landmark="landmark" :trigger="trigger" :paused="paused" :offscreen="offscreen" @interact="trigger++" />
      <use v-if="landmark === 'bridge' || landmark === 'zipline' || landmark === 'waterfall'"
        :href="'#view-' + uid" :clip-path="'url(#near-' + uid + ')'" pointer-events="none" />
    </svg>
    <button type="button" class="interact" :aria-label="action" @click="trigger++">
      <span><Hand :size="15" aria-hidden="true" />{{ action }}</span>
    </button>
    <button type="button" class="pause" :aria-label="paused ? 'Play animation' : 'Pause animation'" @click="paused = !paused">
      <Play v-if="paused" :size="15" fill="currentColor" />
      <Pause v-else :size="15" fill="currentColor" />
    </button>
  </div>
</template>

<style scoped>
.panorama {
  position: relative;
  isolation: isolate;
  overflow: hidden;
  user-select: none;
}
.painting { width: 100%; display: block; overflow: hidden; aspect-ratio: 1254/408; cursor: pointer; touch-action: manipulation }
.night .painting image { filter: brightness(.72) saturate(.84) hue-rotate(15deg) }
.motes circle { animation: drift 4.8s ease-in-out infinite alternate }
.night .motes { filter: drop-shadow(0 0 5px #ffe243) }
.still .motes circle { animation-play-state: paused }
@keyframes drift {
  from { transform: translateY(5px); opacity: .05 }
  50% { opacity: .88 }
  to { transform: translate(21px, -35px); opacity: .16 }
}
button { cursor: pointer; touch-action: manipulation }
.interact, .pause {
  position: absolute;
  display: flex;
  align-items: center;
  justify-content: center;
  right: clamp(.75rem, 2cqw, 1.65rem);
  min-height: 40px;
  border: 1px solid #fffbca8c;
  border-radius: 30px;
  color: #fffbdf;
  background: #072824dd;
  box-shadow: 0 3px 6px #07262440;
}
.interact { bottom: 6%; padding-inline: 1rem; font-size: .86rem; font-weight: 680 }
.interact span { display: flex; align-items: center; gap: .55rem }
.interact span svg { color: #ffda82 }
.pause { width: 40px; top: 6% }
button:focus-visible { outline: 3px solid #ffe98a; outline-offset: -4px }
.interact:hover, .pause:hover { background: #072824; border-color: #ffe98a }
@container (width < 900px) {
  .painting { width: 151%; margin-left: -43% }
}
@container (width < 640px) {
  /* Leave the foreground trail and Timber's tap target clear. */
  .panorama:not([data-landmark="bridge"], [data-landmark="waterfall"]) .interact { inset: 6% auto auto .75rem }
}
@container (width < 500px) {
  /* Keep the station signal clear of the pause control on narrow phones. */
  .panorama[data-landmark="junction"] .painting { margin-left: -47% }
  .interact { padding-inline: .78rem; font-size: .75rem; min-height: 34px }
  .pause { width: 34px; min-height: 34px }
}
</style>
