<script setup lang="ts">
const props = defineProps<{
  landmark: 'waterfall' | 'bridge' | 'cabin'
  trigger: number
  paused: boolean
  night: boolean
}>()

// Each stream follows the rock face from the lip to the plunge pool.
const streams = Array.from({ length: 37 }, (_, i) => {
  const x = 817 + i * 6.4
  const dx = Math.max(0, 66 - i * 2.3)
  const top = i < 4 ? 113 : 67 + i % 4 * 4
  return {
    d: `M${x + dx} ${top} Q${x} ${top + 30} ${x + (i % 3) * 3} ${282 + i % 8}`,
    width: 1.8 + i % 6,
    dash: `${i % 5 * 6 + 30} ${90 - i % 5 * 6}`,
  }
})
const glints = computed(() => {
  const lake = props.landmark === 'waterfall'
  return Array.from({ length: 46 }, (_, i) => ({
    x: lake ? 600 + i * 193 % 460 : 785 + i * 71 % 156 - i * 3,
    y: lake ? 317 + i * 127 % 86 : 242 + i * 3.6,
    width: 4 + i * 3 % 19,
  }))
})
const splashes = [[686, 333, .42], [862, 354, .77], [976, 373, 1.04]] as const
const animate = ref(false)
watch(() => props.trigger, () => { animate.value = !props.paused })
const windows = [[741, 218], [845, 212], [1014, 116], [1054, 209]] as const
</script>

<template>
  <g class="lakeside" :class="{ paused, night, animate }">
    <defs>
      <radialGradient id="window-light">
        <stop stop-color="#fffbb5" />
        <stop offset=".36" stop-color="#ffc44d" stop-opacity=".8" />
        <stop offset="1" stop-color="#ff911a" stop-opacity="0" />
      </radialGradient>
    </defs>

    <g v-if="landmark === 'waterfall'">
      <g fill="none" stroke-linecap="round">
        <path v-for="(flow, i) in streams" :key="i" class="flow" :d="flow.d"
          :stroke="i % 4 ? '#f6ffff' : '#65eaff'" :stroke-width="flow.width"
          :stroke-dasharray="flow.dash" :style="{ animationDuration: (.44 + i % 5 * .059) + 's', animationDelay: -i * .169 + 's' }" />
      </g>
      <g v-for="i in 38" :key="i" :transform="`translate(${765 + i * 173 % 287} ${286 + i % 10})`">
        <circle class="spray" :r="2 + i % 4" fill="#f2ffff" :style="{ animationDelay: -i * .137 + 's', animationDuration: (.68 + i % 4 * .16) + 's' }" />
      </g>
    </g>

    <g v-if="landmark === 'bridge'">
      <g fill="none" stroke="#efffff" stroke-width="3" stroke-linecap="round" stroke-dasharray="15 76">
        <path class="current" d="M894 243Q846 251 810 275T722 303Q717 320 758 326T688 358Q630 367 652 372L529 399"/>
        <path class="current" d="M927 245Q867 268 885 279T806 300Q820 315 842 316T788 353Q752 371 804 375T754 406" style="animation-delay:-.4s"/>
        <path class="current" d="M967 265Q853 288 941 300Q943 313 892 320T795 361Q848 386 826 407" style="animation-delay:-.7s"/>
      </g>
    </g>

    <g v-if="landmark !== 'cabin'">
      <ellipse v-for="(light, i) in glints" :key="i" class="glint" fill="#efffff"
        :cx="light.x" :cy="light.y" :rx="light.width" :ry="1.6" :style="{ animationDelay: -i * .27 + 's' }" />
    </g>
    <g v-if="landmark === 'waterfall' && trigger" :key="trigger">
      <ellipse class="stone" fill="#5d5462" stroke="#fce9ae" stroke-width="2" rx="13" ry="6"/>
      <g v-for="([x,y,time], i) in splashes" :key="i" :transform="`translate(${x} ${y})`">
        <ellipse v-for="r in 2" :key="r" rx="50" ry="10" stroke="#fff" stroke-width="3" fill="none"
          class="ripple" :style="{ animationDelay: time + (r - 1) * .076 + 's' }" />
        <g v-for="j in 9" :key="j" :transform="`rotate(${j * 14 - 70})`">
          <circle class="drop" r="4.3" fill="#e3feff" :style="{ animationDelay: time + 's' }" />
        </g>
      </g>
    </g>

    <g v-if="landmark === 'cabin'">
      <g v-for="([x,y], i) in windows" :key="i" :transform="`translate(${x} ${y})`">
        <circle class="warmth" :class="{ lit: trigger % 2 }" r="86" fill="url(#window-light)" />
      </g>
      <g v-for="i in 7" :key="i" transform="translate(789 26)">
        <circle class="smoke" :r="8 + i % 3" fill="#fffceb" :style="{ animationDelay: -i * .48 + 's' }" />
      </g>
      <g v-if="trigger % 2" :key="trigger" transform="translate(985 252)">
        <path class="door" d="M0 0V-57L31-67V6Z" fill="#ffde7f" stroke="#733936" stroke-width="2" />
        <path d="M-1 0H32L109 31L31 26Z" fill="#ffdc69" opacity=".45" />
      </g>
    </g>
  </g>
</template>

<style scoped>
.flow { animation: stream .55s linear infinite; opacity: .58 }
@keyframes stream { to { stroke-dashoffset: -120 } }
.spray { animation: spray .8s ease-in-out infinite }
@keyframes spray {
  from { opacity: 0; transform: translate(0, 7px) scale(.4) }
  37% { opacity: .95; transform: translate(9px, -31px) scale(1.15) }
  to { opacity: 0; transform: translate(22px, 14px) scale(.4) }
}
.glint { animation: shimmer 2.6s ease-in-out infinite; transform-box: fill-box; transform-origin: center }
@keyframes shimmer {
  0%, 100% { transform: scaleX(.15); opacity: .05 }
  55% { transform: translateX(13px) scaleX(1.1); opacity: .86 }
}
.stone { animation: skip 1.08s linear forwards }
@keyframes skip {
  0% { transform: translate(480px, 308px) }
  19% { transform: translate(583px, 246px) }
  39% { transform: translate(686px, 333px) }
  55% { transform: translate(769px, 294px) }
  71% { transform: translate(862px, 354px) }
  84% { transform: translate(916px, 330px) }
  96% { transform: translate(976px, 373px); opacity: 1 }
  100% { transform: translate(979px, 378px); opacity: 0 }
}
.ripple { animation: ripple 1.38s ease-out both }
@keyframes ripple { from { transform: scale(.13); opacity: 1 } to { transform: scale(1.75); opacity: 0 } }
.drop { animation: drop .49s ease-in-out both }
@keyframes drop {
  from { opacity: 0 }
  46% { transform: translateY(-35px); opacity: 1 }
  to { transform: translateY(-6px); opacity: 0 }
}
.current { animation: downstream .79s linear infinite; opacity: .77 }
@keyframes downstream { to { stroke-dashoffset: -91 } }
.warmth { opacity: .1; transition: opacity .55s }
.night .warmth { opacity: .52 }
.warmth.lit, .night .warmth.lit { opacity: .93 }
.smoke { animation: chimney 3.36s ease-out infinite }
@keyframes chimney {
  from { opacity: .15; transform: translate(0,0) scale(.7) }
  37% { opacity: .7 }
  to { opacity: 0; transform: translate(63px,-49px) scale(2.35) }
}
.door { animation: light .35s ease-out }
@keyframes light { from { transform: scaleX(0) } }
.night .glint, .night .flow, .night .current, .night .spray { filter: opacity(.55) }
.paused * { animation-play-state: paused; transition: none }
.lakeside:not(.animate) .stone, .lakeside:not(.animate) .door { animation: none }
.lakeside:not(.animate) .stone, .lakeside:not(.animate) .drop { visibility: hidden }
.lakeside:not(.animate) .ripple { animation: none; opacity: .8 }
</style>
