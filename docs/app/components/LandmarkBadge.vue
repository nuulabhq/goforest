<script setup lang="ts">
import type { LandmarkId } from '~/lib/three/park-map-scene'

const props = withDefaults(
  defineProps<{
    landmark: LandmarkId | string
    size?: number
    showLabel?: boolean
  }>(),
  {
    size: 46,
    showLabel: false,
  },
)

const { isNight } = useForestTheme()

const metaMap: Record<string, { label: string; code: string; ring: string; glow: string }> = {
  cabin: { label: 'Trailhead Cabin', code: 'CORE', ring: '#34d399', glow: 'rgba(16, 185, 129, 0.35)' },
  waterfall: { label: 'Data Waterfall', code: 'DATA', ring: '#38bdf8', glow: 'rgba(56, 189, 248, 0.38)' },
  mountain: { label: 'Mountain Gate', code: 'AUTH', ring: '#a7f3d0', glow: 'rgba(16, 185, 129, 0.35)' },
  bridge: { label: 'Timber Bridge', code: 'SAFE', ring: '#fbbf24', glow: 'rgba(251, 191, 36, 0.35)' },
  zipline: { label: 'Canopy Zipline', code: 'FAST', ring: '#4ade80', glow: 'rgba(74, 222, 128, 0.38)' },
  watchtower: { label: 'Watchtower', code: 'AI·OPS', ring: '#f59e0b', glow: 'rgba(245, 158, 11, 0.38)' },
}

const defaultInfo = { label: 'Trailhead Cabin', code: 'CORE', ring: '#34d399', glow: 'rgba(16, 185, 129, 0.35)' }
const info = computed(() => metaMap[props.landmark] ?? defaultInfo)
const uid = useId()
</script>

<template>
  <span class="inline-flex items-center gap-2.5 select-none">
    <svg
      :width="size"
      :height="size"
      viewBox="0 0 64 68"
      fill="none"
      xmlns="http://www.w3.org/2000/svg"
      class="shrink-0 transition-transform duration-300"
      :style="{ filter: `drop-shadow(0 4px 10px ${info.glow})` }"
      :aria-label="info.label"
    >
      <defs>
        <!-- National Park Arrowhead / Ranger Shield Path -->
        <clipPath :id="`clip-${uid}`">
          <path d="M32 4 L56 12 L53 42 C51.5 52 42 59.5 32 64 C22 59.5 12.5 52 11 42 L8 12 Z" />
        </clipPath>
        <linearGradient :id="`sky-${uid}`" x1="32" y1="4" x2="32" y2="56" gradientUnits="userSpaceOnUse">
          <stop v-if="isNight" offset="0%" stop-color="#071923" />
          <stop v-if="isNight" offset="55%" stop-color="#0c2b22" />
          <stop v-if="isNight" offset="100%" stop-color="#061611" />
          <stop v-if="!isNight" offset="0%" stop-color="#bae6fd" />
          <stop v-if="!isNight" offset="55%" stop-color="#fef3c7" />
          <stop v-if="!isNight" offset="100%" stop-color="#d1fae5" />
        </linearGradient>
      </defs>

      <!-- Outer Brass/Emerald Park Patch Shield -->
      <path
        d="M32 2.5 L58 11 L54.8 42.5 C53.2 53.3 43 61.3 32 66 C21 61.3 10.8 53.3 9.2 42.5 L6 11 Z"
        :fill="isNight ? '#071b14' : '#133728'"
        :stroke="info.ring"
        stroke-width="2.2"
        stroke-linejoin="round"
      />

      <!-- Clipped Interior Park Diorama Scene -->
      <g :clip-path="`url(#clip-${uid})`">
        <rect x="6" y="4" width="52" height="60" :fill="`url(#sky-${uid})`" />

        <!-- Day Sun or Night Moon & Stars inside every badge! -->
        <template v-if="isNight">
          <circle cx="46" cy="16" r="4.2" fill="#fef08a" />
          <circle cx="48" cy="15" r="3.6" fill="#071923" />
          <circle cx="19" cy="14" r="1" fill="#e2e8f0" />
          <circle cx="28" cy="11" r="0.9" fill="#fde68a" />
          <circle cx="37" cy="13" r="0.8" fill="#a7f3d0" />
        </template>
        <template v-else>
          <circle cx="46" cy="16" r="5" fill="#fbbf24" />
          <circle cx="46" cy="16" r="7.5" fill="#fde047" opacity="0.28" />
        </template>

        <!-- 1. TRAILHEAD CABIN (Core, DI, Modules) -->
        <template v-if="landmark === 'cabin'">
          <path d="M8 46 Q32 37 56 46 L56 64 L8 64 Z" fill="#14532d" />
          <!-- Pine silhouettes -->
          <path d="M16 44 L21 26 L26 44 Z" fill="#0f766e" />
          <path d="M44 44 L49 28 L54 44 Z" fill="#15803d" />
          <!-- Cabin -->
          <rect x="23" y="33" width="18" height="13" rx="1" fill="#92400e" />
          <path d="M20 34 L32 23 L44 34 Z" fill="#059669" />
          <rect x="36" y="24" width="3.5" height="6" fill="#64748b" />
          <!-- Warm glowing cabin window & door -->
          <rect x="26" y="37" width="4.5" height="4.5" rx="0.6" fill="#fde047" />
          <rect x="33.5" y="38" width="4.5" height="8" rx="0.8" fill="#451a03" />
        </template>

        <!-- 2. RIVER & DATA WATERFALL (ORM, 21 Dialects, Data Lakes & NoSQL) -->
        <template v-else-if="landmark === 'waterfall'">
          <!-- Granite Cliff -->
          <path d="M8 24 L28 24 L31 46 L8 46 Z" fill="#475569" />
          <path d="M8 24 L28 24 L27 27 L8 27 Z" fill="#15803d" />
          <!-- Cascading Turquoise Waterfall -->
          <path d="M23 24 C29 24 31 28 31 35 L31 48 L22 48 L22 24 Z" fill="#38bdf8" />
          <path d="M25 25 L25 46 M28.5 27 L28.5 46" stroke="#e0f2fe" stroke-width="1.3" stroke-linecap="round" stroke-dasharray="3 2.5" />
          <!-- Crystal Data Lake Basin -->
          <path d="M8 45 Q32 42 56 45 L56 64 L8 64 Z" fill="#0284c7" />
          <ellipse cx="32" cy="48.5" rx="14" ry="2.6" fill="#7dd3fc" opacity="0.65" />
          <path d="M38 45 L44 31 L50 45 Z" fill="#166534" />
        </template>

        <!-- 3. GRANITE MOUNTAIN GATE (Security, Auth & Passport) -->
        <template v-else-if="landmark === 'mountain'">
          <!-- Back & Front Snow-Capped Alpine Peaks -->
          <path d="M10 47 L26 19 L42 47 Z" fill="#334155" />
          <path d="M24 47 L41 21 L56 47 Z" fill="#475569" />
          <path d="M21 27 L26 19 L31 27 L28 25 L26 28 L24 25 Z" fill="#f8fafc" />
          <path d="M36 29 L41 21 L46 29 L43 27 L41 30 L39 27 Z" fill="#e2e8f0" />
          <!-- Fortress Arch & Emerald Keyhole Shield -->
          <path d="M8 46 L56 46 L56 64 L8 64 Z" fill="#064e3b" />
          <path d="M24 46 V36 C24 31.5 27.6 28 32 28 C36.4 28 40 31.5 40 36 V46 Z" fill="#0f172a" stroke="#94a3b8" stroke-width="2" />
          <circle cx="32" cy="36.5" r="2.8" fill="#34d399" />
          <path d="M30.8 38.5 L33.2 38.5 L34 43.5 L30 43.5 Z" fill="#34d399" />
        </template>

        <!-- 4. TIMBER DAM & BRIDGE (Reliability, Resilience & Testing) -->
        <template v-else-if="landmark === 'bridge'">
          <path d="M8 42 Q32 39 56 42 L56 64 L8 64 Z" fill="#0369a1" />
          <!-- Arched Timber Bridge -->
          <path d="M10 39 Q32 27 54 39" stroke="#d97706" stroke-width="4" stroke-linecap="round" fill="none" />
          <path d="M10 34 Q32 22 54 34" stroke="#fbbf24" stroke-width="1.8" stroke-linecap="round" fill="none" />
          <path d="M18 33 V46 M32 28 V46 M46 33 V46" stroke="#b45309" stroke-width="2.6" />
          <!-- Golden Resilience Shield Node -->
          <circle cx="32" cy="33" r="4.2" fill="#064e3b" stroke="#fbbf24" stroke-width="1.8" />
          <path d="M30 33 L31.5 34.6 L34.5 31.4" stroke="#fde047" stroke-width="1.6" stroke-linecap="round" stroke-linejoin="round" />
        </template>

        <!-- 5. CANOPY ZIPLINE (HTTP, GraphQL, WS & Microservices) -->
        <template v-else-if="landmark === 'zipline'">
          <path d="M8 46 Q32 42 56 46 L56 64 L8 64 Z" fill="#14532d" />
          <!-- Twin Pine Towers -->
          <path d="M12 47 L18 22 L24 47 Z" fill="#166534" />
          <path d="M40 47 L46 27 L52 47 Z" fill="#15803d" />
          <!-- Neon Emerald Zipline Cable -->
          <path d="M17 26 L47 33" stroke="#34d399" stroke-width="2" stroke-linecap="round" />
          <!-- Glowing Fast Packet & Lightning Bolt -->
          <circle cx="33" cy="29.7" r="4.8" fill="#10b981" stroke="#ecfdf5" stroke-width="1.4" />
          <path d="M33.5 26.8 L31.2 30 H33.2 L32.2 32.8 L35 29.3 H33 Z" fill="#fef08a" />
        </template>

        <!-- 6. FIRE-LOOKOUT WATCHTOWER (Observability, AI & MCP) -->
        <template v-else>
          <path d="M8 46 Q32 40 56 46 L56 64 L8 64 Z" fill="#14532d" />
          <!-- Rotating Amber Spotlight Beam -->
          <path d="M32 26 L56 17 L56 35 Z" fill="#fbbf24" opacity="0.34" />
          <!-- Tower Stilts -->
          <path d="M25 47 L28 31 M39 47 L36 31 M26.5 40 L37.5 40" stroke="#b45309" stroke-width="2.2" stroke-linecap="round" />
          <!-- Lantern Cabin -->
          <rect x="25" y="22" width="14" height="9" rx="1" fill="#f59e0b" />
          <rect x="27.5" y="24" width="9" height="4.5" rx="0.6" fill="#fef9c3" />
          <path d="M22.5 22.5 L32 15 L41.5 22.5 Z" fill="#059669" />
        </template>

        <!-- Bottom Engraved Ranger Ribbon Banner -->
        <rect x="6" y="48" width="52" height="16" :fill="isNight ? '#05150f' : '#0b2d1f'" />
        <line x1="8" y1="48.5" x2="56" y2="48.5" :stroke="info.ring" stroke-opacity="0.7" stroke-width="1.2" />
        <text
          x="32"
          y="58.2"
          text-anchor="middle"
          font-family="JetBrains Mono, ui-monospace, monospace"
          font-size="8.2"
          font-weight="800"
          letter-spacing="0.9"
          :fill="info.ring"
        >
          {{ info.code }}
        </text>
      </g>

      <!-- Stitched Embroidered Inner Ring -->
      <path
        d="M32 5.2 L54.6 12.6 L51.8 41.8 C50.4 51 41.4 58.2 32 62.4 C22.6 58.2 13.6 51 12.2 41.8 L9.4 12.6 Z"
        stroke="white"
        stroke-opacity="0.22"
        stroke-width="1"
        stroke-dasharray="2.5 2.5"
        fill="none"
      />
    </svg>

    <span v-if="showLabel" class="font-semibold text-sm tracking-tight text-[var(--text)]">
      {{ info.label }}
    </span>
  </span>
</template>
