<script setup lang="ts">
import { Sparkles, Axe, Gauge, Sun, Moon, Rotate3d } from 'lucide-vue-next'
import { createForestWalkScene, type ForestWalkScene } from '~/lib/three/forest-walk-scene'

const emit = defineEmits<{ unavailable: [] }>()
const { isNight, toggleDayNight } = useForestTheme()

const containerRef = ref<HTMLElement | null>(null)
const canvasRef = ref<HTMLCanvasElement | null>(null)
const speedMode = ref<'stroll' | 'trot' | 'turbo'>('trot')
const firefliesOn = ref(true)
const hopCount = ref(0)

const speedValues = {
  stroll: 0.35,
  trot: 0.85,
  turbo: 1.85,
}

let sceneCtrl: ForestWalkScene | null = null

onMounted(() => {
  if (!canvasRef.value || !containerRef.value) return
  if (!canvasRef.value.getContext('webgl2', { antialias: true, alpha: true })) return emit('unavailable')
  sceneCtrl = createForestWalkScene({
    canvas: canvasRef.value,
    container: containerRef.value,
    dark: isNight.value,
    onHop: () => {
      hopCount.value += 1
    },
  })
  sceneCtrl.setSpeed(speedValues[speedMode.value])
  sceneCtrl.setFireflies(firefliesOn.value)
})

watch(isNight, (night) => {
  sceneCtrl?.setDark(night)
})

watch(speedMode, (mode) => {
  sceneCtrl?.setSpeed(speedValues[mode])
})

watch(firefliesOn, (on) => {
  sceneCtrl?.setFireflies(on)
})

onBeforeUnmount(() => {
  sceneCtrl?.dispose()
  sceneCtrl = null
})

function triggerChop() {
  sceneCtrl?.hop()
}
</script>

<template>
  <div
    class="relative overflow-hidden rounded-3xl border border-[var(--border-strong)] shadow-2xl transition-colors duration-500"
    :class="
      isNight
        ? 'bg-gradient-to-b from-[#041219] via-[#071f17] to-[#06130e]'
        : 'bg-gradient-to-b from-[#bae6fd] via-[#dcfce7] to-[#e9f5ec]'
    "
  >
    <!-- Interactive 3D Forest Walk Stage -->
    <div ref="containerRef" class="relative h-[390px] w-full select-none sm:h-[450px]">
      <canvas ref="canvasRef" class="block h-full w-full cursor-grab active:cursor-grabbing" @webglcontextlost="emit('unavailable')" />

      <!-- Top-Left Live Trail HUD -->
      <div class="pointer-events-none absolute left-4 top-4 flex flex-wrap items-center gap-2">
        <span
          class="inline-flex items-center gap-1.5 rounded-full border border-emerald-400/35 bg-black/45 px-3 py-1 font-mono text-[11px] font-semibold text-emerald-200 backdrop-blur-md"
        >
          <span class="h-2 w-2 animate-pulse rounded-full bg-emerald-400" />
          {{ isNight ? 'FIREFLY NIGHT TRAIL' : 'SUNLIT FOREST WALK' }}
        </span>
        <span
          v-if="hopCount > 0"
          class="inline-flex items-center gap-1 rounded-full border border-amber-400/40 bg-black/50 px-2.5 py-1 font-mono text-[11px] font-semibold text-amber-300 backdrop-blur-md"
        >
          🪓 Chops: {{ hopCount }}
        </span>
      </div>

      <!-- Top-Right Drag Hint -->
      <div
        class="pointer-events-none absolute right-4 top-4 hidden items-center gap-1.5 rounded-full border border-white/15 bg-black/40 px-2.5 py-1 text-[11px] font-medium text-emerald-100/90 backdrop-blur-md sm:inline-flex"
      >
        <Rotate3d class="h-3.5 w-3.5 text-emerald-300" />
        Drag to orbit · Click Gopher to chop
      </div>

      <!-- Bottom Interactive Control Dock -->
      <div
        class="absolute inset-x-3 bottom-3 flex flex-wrap items-center justify-between gap-2 rounded-2xl border border-white/15 bg-black/55 px-3 py-2 text-xs text-white backdrop-blur-lg"
      >
        <div class="flex items-center gap-1.5">
          <button
            type="button"
            class="inline-flex cursor-pointer items-center gap-1.5 rounded-xl bg-emerald-500 px-3 py-1.5 font-semibold text-emerald-950 shadow-sm transition hover:bg-emerald-400 active:scale-95"
            @click="triggerChop"
          >
            <Axe class="h-3.5 w-3.5" />
            Chop &amp; Hop
          </button>

          <button
            type="button"
            class="inline-flex cursor-pointer items-center gap-1.5 rounded-xl border border-white/15 px-2.5 py-1.5 font-medium transition hover:bg-white/10"
            :class="firefliesOn ? 'text-amber-300' : 'text-white/60'"
            aria-label="Fireflies"
            :aria-pressed="firefliesOn"
            @click="firefliesOn = !firefliesOn"
          >
            <Sparkles class="h-3.5 w-3.5" />
            <span class="hidden sm:inline">{{ firefliesOn ? 'Fireflies On' : 'Fireflies Off' }}</span>
          </button>

          <button
            type="button"
            class="inline-flex cursor-pointer items-center gap-1.5 rounded-xl border border-white/15 px-2.5 py-1.5 font-medium text-amber-200 transition hover:bg-white/10"
            @click="toggleDayNight"
          >
            <Moon v-if="isNight" class="h-3.5 w-3.5" />
            <Sun v-else class="h-3.5 w-3.5" />
            <span>{{ isNight ? 'Night' : 'Day' }}</span>
          </button>
        </div>

        <!-- Speed Selector -->
        <div class="flex items-center gap-1 rounded-xl bg-white/10 p-0.5 font-mono text-[11px]">
          <Gauge class="mx-1.5 h-3.5 w-3.5 text-emerald-300" />
          <button
            v-for="mode in (['stroll', 'trot', 'turbo'] as const)"
            :key="mode"
            type="button"
            class="cursor-pointer rounded-lg px-2 py-1 capitalize transition"
            :class="speedMode === mode ? 'bg-emerald-400 font-bold text-emerald-950' : 'text-white/75 hover:text-white'"
            @click="speedMode = mode"
          >
            {{ mode }}
          </button>
        </div>
      </div>
    </div>
  </div>
</template>
