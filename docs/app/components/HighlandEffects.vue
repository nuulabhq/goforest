<script setup lang="ts">
const props = defineProps<{
  landmark: 'mountain' | 'watchtower' | 'zipline'
  trigger: number
  paused: boolean
  night: boolean
}>()

const uid = useId()
const glow = `url(#halo-${uid})`
const animate = ref(false)
// A tap while motion is off shows the destination immediately. Pausing mid-ride freezes it.
watch(() => props.trigger, () => { animate.value = !props.paused }, { immediate: true })
</script>

<template>
  <g
    class="highland"
    :class="{ paused, night, animate, activated: trigger > 0 }"
    aria-hidden="true"
    pointer-events="none"
  >
    <defs>
      <radialGradient :id="`halo-${uid}`">
        <stop stop-color="#fffde1" />
        <stop offset=".24" stop-color="#ffed92" stop-opacity=".88" />
        <stop offset="1" stop-color="#ffbd32" stop-opacity="0" />
      </radialGradient>
      <linearGradient :id="`beam-${uid}`" x1="1" x2="0">
        <stop stop-color="#ffffde"/>
        <stop offset=".47" stop-color="#fff283" stop-opacity=".6"/>
        <stop offset="1" stop-color="#ffcf77" stop-opacity="0"/>
      </linearGradient>
    </defs>

    <g v-if="landmark === 'mountain'" :key="'gate-' + trigger">
      <ellipse class="glimmer" cx="888" cy="271" rx="92" ry="37" :fill="glow" />
      <g v-if="trigger" class="gate">
        <ellipse cx="884" cy="226" rx="139" ry="171" :fill="glow" opacity=".72" />
        <path
          class="arch"
          d="M786 284 Q777 243 783 203 C798 72 966 59 955 207 L944 282"
          fill="none" stroke="#fff1a4" stroke-width="5" stroke-linecap="round" pathLength="1"
        />
        <path d="M840 281V217 C840 154 931 147 932 218V278Z" fill="#fffecd" opacity=".42" />
      </g>
      <g v-for="i in 15" :key="i" :transform="`translate(${775 + i * 71 % 203} ${174 + i * 59 % 131})`">
        <path
          class="spark" :style="{ animationDelay: `-${i * .37}s` }"
          d="M0 -8L2 -2L7 0L2 2L0 8L-2 2L-7 0L-2 -2Z" fill="#fffbbe"
        />
      </g>
    </g>

    <g v-else-if="landmark === 'watchtower'" :key="'beacon-' + trigger" transform="translate(902 94)">
      <g class="beacon">
        <path d="M0 -7L-620 -123V123L0 7Z" :fill="`url(#beam-${uid})`" />
        <path d="M0 -5L-586 -57V57L0 5Z" :fill="`url(#beam-${uid})`" opacity=".65" />
      </g>
      <ellipse class="glimmer" rx="134" ry="77" :fill="glow" />
      <circle v-if="trigger" class="signal" r="50" stroke="#fff6a5" stroke-width="3" fill="none"/>
    </g>

  </g>
</template>

<style scoped>
.paused * { animation-play-state: paused !important }
.glimmer { animation: glimmer 3.1s ease-in-out infinite alternate }
.night .glimmer { filter: brightness(1.25) }
@keyframes glimmer {
  from { opacity: .25 }
  to { opacity: .74 }
}

.spark { animation: lift 4s linear infinite }
.activated .spark { animation-duration: 1.9s }
@keyframes lift {
  0% { transform: translateY(20px) scale(.3); opacity: 0 }
  36% { transform: translate(8px, -32px); opacity: 1 }
  100% { transform: translate(-5px, -123px) scale(.55); opacity: 0 }
}
.arch { filter: drop-shadow(0 0 6px #ffbe38) }
.animate .arch { animation: trace 1.1s ease both; stroke-dasharray: 1 }
.animate .gate { animation: illuminate 3.4s ease both }
@keyframes trace { from { stroke-dashoffset: 1 } to { stroke-dashoffset: 0 } }
@keyframes illuminate {
  0% { opacity: 0 }
  28%, 52% { opacity: 1 }
  100% { opacity: .35 }
}

.beacon { opacity: .36; animation: patrol 7s ease-in-out infinite alternate }
.night .beacon { opacity: .6 }
.activated .beacon { opacity: .93; animation: none }
.activated.animate .beacon { animation: sweep 3s ease-in-out both }
.signal { opacity: .6 }
.animate .signal { animation: signal 1.5s ease-out both }
@keyframes patrol {
  from { transform: rotate(-14deg) }
  to { transform: rotate(13deg) }
}
@keyframes sweep {
  0% { transform: rotate(-22deg) }
  38% { transform: rotate(21deg) scaleX(.8) }
  68% { transform: rotate(6deg) scaleX(-1) }
  100% { transform: rotate(-10deg); opacity: .45 }
}
@keyframes signal {
  from { transform: scale(.2); opacity: 1 }
  to { transform: scale(3.6); opacity: 0 }
}
</style>
