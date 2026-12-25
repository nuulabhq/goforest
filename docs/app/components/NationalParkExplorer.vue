<script setup lang="ts">
import { ArrowRight, Box, Map as MapIcon, Moon, Play, Sun } from 'lucide-vue-next'
import timber from '~/assets/forest/timber.svg?raw'
import { landmarkCenters } from '~/lib/landmarks'
import type { LandmarkId, ParkMapScene } from '~/lib/three/park-map-scene'

const emit = defineEmits<{ select: [id: LandmarkId] }>()

interface LandmarkInfo {
  id: LandmarkId
  name: string
  topic: string
  trails: string
  description: string
  code: string
  docSlug: string
  playgroundTab?: string
}

const landmarks: LandmarkInfo[] = [
  {
    id: 'cabin',
    name: 'Trailhead Cabin',
    topic: 'Modules',
    trails: 'Trails 01–02, 11, 15–16',
    description: 'Bring a service and its controller together in a module. Forest wires their dependencies when the app starts.',
    code: `trails := forest.NewModule("trails").
    Providers(forest.Provider(NewStore)).
    Controllers(NewTrailController)

app := forest.New([]*forest.Module{trails})`,
    docSlug: 'architecture-di',
    playgroundTab: 'cli',
  },
  {
    id: 'waterfall',
    name: 'River & Data Waterfall',
    topic: 'Data',
    trails: 'Trails 04–05',
    description: 'Build a typed query for a trail guide. Use the playground to see how the SQL changes across databases and data lakes.',
    code: `trails, err := orm.Query[Trail](db).
    Where("distance_km < ?", 10).
    OrderBy("distance_km", orm.Asc).
    Limit(5).
    All(ctx)`,
    docSlug: 'databases-datalakes-nosql',
    playgroundTab: 'orm',
  },
  {
    id: 'mountain',
    name: 'Granite Mountain Gate',
    topic: 'Auth',
    trails: 'Trail 07',
    description: 'Give hikers permission to read trail reports and rangers permission to edit them. Check the current visitor before each action.',
    code: `rules := auth.NewAbility().
    Allow("hiker", "read", "report").
    Allow("ranger", "update", "report")

canEdit := rules.Can(user, "update", "report")`,
    docSlug: 'security-auth',
  },
  {
    id: 'bridge',
    name: 'Timber Dam & Bridge',
    topic: 'Reliability',
    trails: 'Trails 10, 13',
    description: 'Set a timeout for the trail conditions service and cap retries. Test how the circuit breaker responds when the service goes offline.',
    code: `cfg := resilience.PolicyConfig{
    Timeout: 2 * time.Second,
    Retry: &resilience.RetryConfig{MaxAttempts: 3},
}
policy := resilience.NewPolicy(cfg)
data, err := resilience.Execute(ctx, policy, fetch)`,
    docSlug: 'reliability-standalone',
    playgroundTab: 'resilience',
  },
  {
    id: 'zipline',
    name: 'Canopy Zipline',
    topic: 'HTTP',
    trails: 'Trails 03, 06, 08–09',
    description: 'Expose the trail directory through an HTTP route. Explore typed handlers, GraphQL, realtime updates and microservices.',
    code: `router.GET("/trails", forest.HandleNoBody(
    func(c *forest.Ctx) ([]Trail, error) {
        return store.All(c.Context())
    },
))`,
    docSlug: 'http-controllers',
  },
  {
    id: 'watchtower',
    name: 'Fire Lookout',
    topic: 'AI & ops',
    trails: 'Trails 12, 14',
    description: 'Ask a model to summarize trail reports. Set a token budget for each run and follow the request through Forest’s tracing tools.',
    code: `req := ai.GenerateTextRequest{
    Model: model,
    Prompt: "Summarize these reports: " + reports,
    Budget: &ai.Budget{MaxTotalTokens: 1500},
}
reply, err := ai.GenerateText(ctx, req)`,
    docSlug: 'ai-workflows-mcp',
    playgroundTab: 'ai',
  },
]

const { isNight, toggleDayNight } = useForestTheme()
const activeId = ref<LandmarkId>('cabin')
const visited = ref(false)
const active = computed(() => landmarks.find(lm => lm.id === activeId.value)!)
// Keep the animated joints separate from Timber in the hero above this map.
const parkTimber = timber.replaceAll('timber-', 'park-timber-')
const beginEntrance = useSceneEntrance()
const arrival = ref<'waiting' | 'arriving' | 'settled'>('waiting')
const greeting = ref(0)
// Feet at each landmark (%), plus perspective relative to the middle distance.
const timberSpots: Record<LandmarkId, [x: number, y: number, scale: number]> = {
  cabin: [20.3, 79.7, 1.2],
  waterfall: [37.6, 83, 1.52],
  mountain: [49.7, 32.6, .58],
  bridge: [80.1, 68.4, .98],
  zipline: [92.6, 29.1, .72],
  watchtower: [23.1, 35.9, .78],
}
const timberStyle = computed(() => {
  const [x, y, scale] = timberSpots[activeId.value]
  return { ...point([x, y]), '--scale': scale }
})

const route = useRoute()
const island = ref(false)
const ready = ref(false)
const overview = ref(false)
const islandError = ref(false)
const canvasRef = ref<HTMLCanvasElement | null>(null)
const stageRef = ref<HTMLElement | null>(null)
let scene: ParkMapScene | undefined

let entrance: IntersectionObserver
onMounted(() => {
  if (route.query.map === '3d') island.value = true
  entrance = new IntersectionObserver(([entry]) => {
    if (!entry?.isIntersecting || entry.intersectionRatio < .25) return
    const first = beginEntrance('map')
    if (arrival.value === 'waiting') {
      arrival.value = first && !matchMedia('(prefers-reduced-motion: reduce)').matches ? 'arriving' : 'settled'
    }
    entrance.disconnect()
  }, { threshold: .25 })
  entrance.observe(stageRef.value!)
})
onBeforeUnmount(() => entrance.disconnect())
watch(island, () => { arrival.value = 'settled' })

function select(id: LandmarkId) {
  arrival.value = 'settled'
  visited.value = true
  greeting.value = 0
  activeId.value = id
  overview.value = false
  scene?.focus(id)
  emit('select', id)
}

function fallback() {
  island.value = false
  islandError.value = true
}

// Import Three.js only when requested. Returning to the painting disposes the
// WebGL context's scene and cancels any pending initialization.
watch(canvasRef, async (canvas, _, onCleanup) => {
  if (!canvas) return
  onCleanup(() => {
    scene?.dispose()
    scene = undefined
    ready.value = false
    overview.value = false
  })

  try {
    const { createParkMapScene } = await import('~/lib/three/park-map-scene')
    if (canvasRef.value !== canvas || !stageRef.value || !island.value) return
    if (!canvas.getContext('webgl2', { alpha: true, antialias: true })) return fallback()
    scene = createParkMapScene({
      canvas,
      container: stageRef.value,
      dark: isNight.value,
      initialLandmark: activeId.value,
      scaleAt: id => timberSpots[id][2],
      onSelect: select,
    })
    ready.value = true
  } catch {
    if (canvasRef.value === canvas) fallback()
  }
}, { flush: 'post' })

watch(isNight, night => scene?.setDark(night))

function point([x, y]: readonly [number, number]) {
  return { '--x': `${x}%`, '--y': `${y}%` }
}
</script>

<template>
  <section id="park-explorer" class="scroll-mt-20" aria-labelledby="park-title">
    <div class="mb-5 flex flex-wrap items-center justify-between gap-4">
      <div>
        <h2 id="park-title" class="text-3xl font-extrabold tracking-tight sm:text-4xl">Explore the park</h2>
        <p class="mt-2 text-sm text-[var(--text-muted)] sm:text-base">
          Pick a landmark to see a Go example and find the matching guide.
        </p>
      </div>
      <div class="flex flex-wrap gap-2">
        <button
          v-if="!islandError"
          type="button"
          class="park-control"
          @click="island = !island"
        >
          <MapIcon v-if="island" :size="16" />
          <Box v-else :size="16" />
          {{ island ? 'Illustrated map' : '3D map' }}
        </button>
        <button
          type="button"
          class="park-control"
          :aria-label="isNight ? 'Switch to day' : 'Switch to night'"
          @click="toggleDayNight"
        >
          <Moon v-if="isNight" :size="16" />
          <Sun v-else :size="16" />
          {{ isNight ? 'Night' : 'Day' }}
        </button>
      </div>
    </div>
    <p v-if="islandError" class="mb-3 text-sm text-[var(--text-muted)]" role="status">
      The 3D view is unavailable. All six landmarks are on the illustrated map.
    </p>

    <div class="park">
      <div class="map" :class="{ island, night: isNight }">
        <div ref="stageRef" class="stage">
          <img
            class="valley"
            src="/forest/valley.webp"
            width="1536"
            height="1024"
            alt=""
            loading="lazy"
            draggable="false"
          />
          <span v-if="island && !ready" role="status" class="absolute inset-0 grid place-items-center text-sm font-medium">
            Loading 3D map…
          </span>
          <canvas
            v-if="island"
            ref="canvasRef"
            class="absolute inset-0 size-full"
            role="button"
            tabindex="0"
            aria-label="Say hello to Timber on the 3D map"
            @keydown.enter.prevent="scene?.greet()"
            @keydown.space.prevent="scene?.greet()"
            @webglcontextlost="fallback"
          />
          <button
            v-if="island && ready"
            type="button"
            class="absolute top-3 left-3 cursor-pointer rounded-full border border-white/40 bg-[#062c25e8] px-3 py-2 text-xs font-bold text-white shadow-sm"
            :aria-pressed="overview"
            @click="scene?.overview(); overview = !overview"
          >
            {{ overview ? 'Return to Timber' : 'Whole valley' }}
          </button>
          <button
            v-if="!island"
            type="button"
            class="timber"
            :class="arrival"
            :style="timberStyle"
            :aria-label="`Say hello to Timber at ${active.name}`"
            title="Say hello to Timber"
            @animationend.self="arrival = 'settled'"
            @click="arrival = 'settled'; greeting++"
          >
            <span :key="`${activeId}-${greeting}`" class="avatar" :class="{ greeting, travelling: visited && !greeting }" aria-hidden="true">
              <span class="sprite" v-html="parkTimber" />
              <svg v-if="greeting" class="burst" :class="{ even: greeting % 2 === 0 }" viewBox="-100 -100 200 200">
                <g v-for="i in 8" :key="i" :transform="`rotate(${i * 45 + 24})`">
                  <path v-if="activeId === 'waterfall' || activeId === 'bridge'" d="M0 -13 Q17 8 0 9 Q-17 8 0 -13" fill="#5edcff" />
                  <path v-else-if="activeId === 'cabin' || activeId === 'zipline'" d="M-7 9 Q-11 -9 8 -11 Q12 7 -7 9" fill="#abec56" />
                  <path v-else d="M0 -15 L4 -4 L12 0 L4 4 L0 15 L-4 4 L-12 0 L-4 -4 Z" fill="#ffe061" />
                </g>
              </svg>
            </span>
          </button>
          <!-- Trace the near side of each structure and the tree line in the
               original painting. The same pixels cover Timber as he passes. -->
          <svg v-if="!island" class="foreground" viewBox="0 0 1536 1024" aria-hidden="true">
            <clipPath id="park-foreground">
              <!-- The front rail has openings between the planks and posts. -->
              <path d="M1117 714Q1231 636 1336 716L1336 724Q1231 649 1117 722Z
                       M1119 733Q1223 660 1335 733L1335 742Q1224 678 1119 741Z
                       M1114 690L1126 689L1127 734L1114 735Z M1201 677L1212 675L1212 712L1202 713Z
                       M1253 675L1264 676L1264 714L1253 713Z M1327 700L1338 701L1338 742L1327 742Z"/>
              <!-- Balcony, watchtower struts and gate arch. -->
              <path d="M1368 306Q1426 290 1481 305V315Q1425 302 1368 316Z
                       M1369 286Q1429 269 1478 285V289Q1429 274 1369 290Z
                       M1369 297Q1428 281 1478 296V300Q1429 285 1369 301Z
                       M1369 285H1374V307H1369Z M1395 279H1400V303H1395Z M1424 274H1430V303H1424Z
                       M1456 278H1461V305H1456Z M1474 281H1479V306H1474Z"/>
              <path d="M263 215H278L277 350H263Z M308 224L319 222L337 334H327Z
                       M275 276H323L324 283H275Z M278 316L321 278V286L278 325Z"/>
              <path d="M696 327Q684 216 763 215Q828 212 835 298L808 314Q814 242 764 241Q714 243 717 335Z"/>
              <!-- Near pines on the cabin trail, lake shore, and river bend. -->
              <path d="M0 679Q28 660 38 624L50 667L45 664L65 692L51 685L77 723L61 718L93 760L76 754L107 805L0 844Z
                       M153 732L167 760L160 758L179 780L164 775L189 806L171 799L199 836L104 851L135 797L122 803L143 777L134 780Z
                       M255 778L266 803L260 801L274 821L266 819L280 840L264 834L285 859L222 854L243 831L232 834L249 806L243 808Z
                       M514 825L528 850L521 849L529 861L517 858L536 882L483 884L504 853L497 855Z
                       M548 814L558 839L552 836L569 860L557 855L581 880L563 876L581 901L503 901L529 871L519 875L538 849L532 853Z
                       M883 763L895 787L890 785L909 805L896 802L918 825L902 819L932 852L843 853L865 822L857 825L872 804L865 808Z"/>
            </clipPath>
            <image width="1536" height="1024" href="/forest/valley.webp" clip-path="url(#park-foreground)" />
          </svg>
        </div>
        <p v-if="island && ready" class="px-3 pt-3 text-center text-xs text-[var(--text-muted)]">
          Drag to look around · Tap Timber to wave
        </p>

        <div class="landmarks" role="group" aria-label="Park landmarks">
          <button
            v-for="lm in landmarks"
            :key="lm.id"
            type="button"
            class="marker"
            :data-spot="lm.id"
            :style="point(landmarkCenters[lm.id])"
            :aria-label="`${lm.name} · ${lm.topic}`"
            :aria-pressed="activeId === lm.id"
            aria-controls="park-guide"
            @click="select(lm.id)"
          >
            <span class="label">
              <LandmarkBadge :landmark="lm.id" :size="34" aria-hidden="true" />
              {{ lm.topic }}
            </span>
          </button>
        </div>
      </div>

      <div id="park-guide" class="flex min-w-0 flex-col justify-center p-5 sm:p-7">
        <div aria-live="polite" aria-atomic="true">
          <div class="flex items-center gap-3">
            <LandmarkBadge :landmark="active.id" :size="50" aria-hidden="true" />
            <div>
              <p class="font-mono text-xs font-semibold uppercase tracking-wider text-[var(--gold)]">
                {{ active.trails }}
              </p>
              <h3 class="text-xl leading-tight font-extrabold tracking-tight sm:text-2xl">{{ active.name }}</h3>
            </div>
          </div>
          <p class="mt-3 text-sm leading-relaxed text-[var(--text-muted)]">{{ active.description }}</p>
        </div>

        <pre class="my-5 overflow-x-auto rounded-xl bg-[var(--bg-code)] p-4 font-mono text-xs leading-relaxed text-emerald-100" tabindex="0"><code>{{ active.code }}</code></pre>

        <div class="flex flex-wrap items-center gap-2.5">
          <a v-if="visited" href="#forest-scene" class="park-control">View scene ↑</a>
          <NuxtLink :to="`/docs/${active.docSlug}`" class="park-control primary">
            Read guide <ArrowRight :size="15" />
          </NuxtLink>
          <NuxtLink v-if="active.playgroundTab" :to="`/playground?tab=${active.playgroundTab}`" class="park-control">
            <Play :size="14" /> Try playground
          </NuxtLink>
        </div>
      </div>
    </div>
  </section>
</template>

<style scoped>
.park-control {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  gap: 0.5rem;
  min-height: 2.6rem;
  padding-inline: 0.95rem;
  border: 1px solid var(--border-strong);
  border-radius: 0.8rem;
  background: var(--bg-elevated);
  color: var(--text);
  font-size: 0.85rem;
  font-weight: 650;
  cursor: pointer;
}
.park-control.primary {
  background: #154533;
  color: #fff8da;
}
.park-control:hover { border-color: var(--gold); }

.park {
  display: grid;
  align-items: center;
  border: 1px solid var(--border-strong);
  border-radius: 1.5rem;
  overflow: hidden;
  background: var(--bg-elevated);
}
.map {
  position: relative;
  isolation: isolate;
  container-type: inline-size;
  user-select: none;
}
.stage {
  position: relative;
  aspect-ratio: 3 / 2;
  overflow: hidden;
}
.valley {
  display: block;
  width: 100%;
  height: auto;
}
.foreground {
  position: absolute;
  inset: 0;
  width: 100%;
  z-index: 3;
  pointer-events: none;
}
.night .valley, .night .foreground {
  filter: brightness(0.62) saturate(0.8) hue-rotate(22deg);
}
.night:not(.island) .stage::after {
  content: "";
  position: absolute;
  inset: 0;
  z-index: 4;
  background:
    radial-gradient(ellipse 9% 6% at 17.6% 18.5%, #ffce58bf, transparent),
    radial-gradient(ellipse 11% 7% at 14% 66%, #ffae3e91, transparent),
    linear-gradient(#0c2369a8, #04274866 56%, #07124840);
  pointer-events: none;
}
.timber {
  position: absolute;
  left: var(--x);
  top: var(--y);
  z-index: 2;
  /* The feet sit slightly right of center because the axe extends to the left. */
  transform-origin: 58% 96%;
  transform: translate(-58%, -96%) scale(var(--scale));
  width: 10%;
  aspect-ratio: 600 / 710;
  cursor: pointer;
  border-radius: 45%;
}
.timber:focus-visible { outline: 3px solid #fff7c9 }
/* Keep distant Timber easy to tap on narrow screens. */
.timber::before {
  content: "";
  position: absolute;
  inset: min(0px, 50% - 16px / var(--scale));
}
.avatar, .sprite, .sprite :deep(svg) {
  display: block;
  width: 100%;
  height: auto;
  pointer-events: none;
}
.avatar {
  transform-origin: 58% 96%;
}
.burst {
  position: absolute;
  width: 112%;
  left: 3%;
  top: -3%;
  stroke: #fff7c9;
  stroke-width: 2.5;
  overflow: visible;
}
.burst path { transform: translateY(-110px) }
.landmarks {
  position: absolute;
  inset: 0;
  pointer-events: none;
}
.marker {
  position: absolute;
  width: 30%;
  height: 16%;
  left: calc(var(--x) - 15%);
  top: calc(var(--y) - 20%);
  cursor: pointer;
  border-radius: 30%;
  outline-offset: 1px;
  pointer-events: auto;
}
/* Center each button on its visible badge. The extended target covers the
   painted landmark underneath, with Timber still free to receive taps. */
.map:not(.island) .marker::before {
  content: "";
  position: absolute;
  inset: 25% 0 auto;
  height: 200%;
  border-radius: 30%;
}
.map:not(.island) .marker[data-spot=bridge] { top: calc(var(--y) + 7%) }
.map:not(.island) .marker[data-spot=bridge]::before { top: -144% }
.marker:focus-visible { outline: none }
.marker:focus-visible .label { outline: 3px solid #fff7c9; outline-offset: 2px }
.label {
  display: inline-flex;
  align-items: center;
  gap: 0.25em;
  white-space: nowrap;
  border-radius: 2em;
  padding: 0.2em 0.85em 0.2em 0.28em;
  color: #fff9de;
  background: #102e29ee;
  border: 1px solid #fff4c1a6;
  box-shadow: 0 2px 0 #28261d91, 0 4px 10px #031f3245;
  font-weight: 750;
  font-size: clamp(11px, 1.9cqw, 15px);
}
.label :deep(svg) {
  width: clamp(22px, 5cqw, 34px);
  height: auto;
}
.map:not(.island) .label {
  position: absolute;
  z-index: 5;
  left: 50%;
  top: 50%;
  translate: -50% -50%;
}
.map:not(.island) .marker[data-spot=zipline] .label { left: 34% }
.marker:hover .label, .marker:focus-visible .label { border-color: #fff7cf; }
.marker[aria-pressed="true"] .label {
  background: #ffd570;
  color: #2e230d;
  border-color: #fff4bb;
}
.island canvas { touch-action: pan-y; cursor: grab }
.island .stage { background: linear-gradient(#bae6fd, #e9f5ec); }
.island.night .stage { background: linear-gradient(#04141d, #06130e); }
.island .valley { display: none; }
.island .landmarks {
  position: relative;
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  padding: 0.6rem 0.15rem;
}
.island .marker {
  position: static;
  width: 100%;
  min-height: 44px;
  height: auto;
}
@container (max-width: 20rem) {
  .label { padding-inline: 0.1em 0.5em; gap: 0.1em; font-size: 10px; }
}
@container (max-width: 23rem) {
  .map:not(.island) .marker:not([data-spot=bridge]) { top: calc(var(--y) - 22%); }
}
@media (min-width: 64rem) {
  .park { grid-template-columns: minmax(0, 1.6fr) minmax(23rem, 1fr); }
}
@media (prefers-reduced-motion: reduce) {
  .burst.even { display: none }
}
@media (prefers-reduced-motion: no-preference) {
  .valley, .foreground { transition: filter 450ms; }
  .label { transition: transform 180ms, background-color 180ms; }
  .marker:hover .label, .marker:focus-visible .label { transform: translateY(-3px); }
  .timber {
    transition: left 580ms ease-in-out, top 580ms ease-in-out, transform 580ms ease-in-out;
  }
  .waiting { visibility: hidden }
  .arriving { animation: enter 1.25s linear }
  .arriving :deep(#park-timber-leftFoot) { animation: stride .32s 4 }
  .arriving :deep(#park-timber-rightFoot) { animation: stride .32s -.16s 4 }
  .arriving :deep(#park-timber-body) { animation: bob .16s ease-in-out 8 }
  .travelling { animation: hop 290ms 2 }
  .greeting :deep(#park-timber-cap) { animation: tip .8s both; transform-origin: 500px 315px }
  .greeting :deep(#park-timber-farArm) { animation: wave .84s; transform-origin: 645px 534px }
  .greeting :deep(#park-timber-openEyes) { animation: wink .8s }
  .greeting :deep(#park-timber-shutEyes) { animation: smile .8s }
  .burst path { animation: burst .95s ease-out both }
  @keyframes enter {
    from { left: -7%; top: 77% }
    65% { left: 12%; top: 75% }
  }
  @keyframes stride {
    from { transform: translateX(42px) }
    50% { transform: translateX(-42px) }
    75% { transform: translateY(-45px) }
    to { transform: translateX(42px) }
  }
  @keyframes bob { 50% { transform: translateY(-20px) } }
  @keyframes hop {
    0% { transform: translateY(0) rotate(-3deg); animation-timing-function: ease-out; }
    50% { transform: translateY(-34%) rotate(3deg); animation-timing-function: ease-in; }
    100% { transform: translateY(0); }
  }
  @keyframes tip { 45% { transform: translateY(-96px) rotate(-16deg) } }
  @keyframes wave {
    24%, 62% { transform: rotate(-113deg) }
    42%, 80% { transform: rotate(-69deg) }
  }
  @keyframes wink { 20%, 67% { opacity: 1 } 21%, 66% { opacity: 0 } }
  @keyframes smile { 20%, 67% { opacity: 0 } 21%, 66% { opacity: 1 } }
  @keyframes burst {
    from { transform: translateY(-40px) scale(.1); opacity: 0 }
    30% { opacity: 1 }
    to { transform: translateY(-152px) scale(1.2); opacity: 0 }
  }
}
</style>
