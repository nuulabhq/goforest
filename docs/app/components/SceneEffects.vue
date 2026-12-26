<script setup lang="ts">
import type { SceneId } from '~/lib/scenes'

const props = defineProps<{ scene: SceneId, trigger: number, paused: boolean, night: boolean }>()
const uid = useId()
const glow = 'url(#light-' + uid + ')'
const stillFrame = ref(false)
watch(() => props.trigger, () => { stillFrame.value = props.paused })
const show = computed(() => props.trigger > 0 && (!stillFrame.value || props.trigger % 2 === 1))

// Coordinates use the panorama's viewBox. Each light sits on a painted lamp,
// window, crystal or reflection, so it stays attached through the mobile crop.
type Light = [x: number, y: number, radius: number]
const lights: Partial<Record<SceneId, Light[]>> = {
  directory: [[630, 161, 78]],
  library: [[659, 77, 81], [1101, 94, 84], [949, 218, 116]],
  hourglass: [[950, 168, 79]],
  'lab-ai': [[918, 212, 119]],
  camp: [[1137, 269, 61]],
  stars: [[1045, 210, 45], [1102, 203, 41], [1153, 200, 49], [1212, 213, 38]],
  junction: [[1009, 174, 42], [1123, 155, 55], [1010, 209, 25]],
  cinema: [[1080, 235, 64]],
  mine: [[691, 178, 55], [1018, 146, 71], [912, 223, 46]],
}
const fairyLights = [[405, 95], [453, 85], [500, 72], [546, 55], [608, 42], [641, 55], [681, 62], [716, 67], [753, 70], [793, 70], [840, 60], [1030, 63], [1080, 80], [1135, 94], [1185, 103]]
const colors = ['#fff0a6', '#f95a39', '#64e7cf', '#ffbc32', '#ffe8ec']
const blooms = ['#fff1de', '#ffbec8', '#ff7595', '#ffe4ed']
const joints = [[565, 167], [689, 117], [875, 25], [1046, 107], [1186, 161]]
const gems = [[588, 235], [647, 267], [779, 260], [845, 163], [960, 111], [1042, 211], [1152, 226]]
const signalRed = computed(() => (props.trigger & 1) === 1)
</script>

<template>
  <g class="effects" :class="{ paused, night }" pointer-events="none" aria-hidden="true">
    <defs>
      <radialGradient :id="'light-' + uid">
        <stop stop-color="#fffabb" />
        <stop offset=".32" stop-color="#ffda58" stop-opacity=".68" />
        <stop offset="1" stop-color="#ff9d13" stop-opacity="0" />
      </radialGradient>
      <linearGradient v-if="scene === 'junction'" :id="'beam-' + uid">
        <stop stop-color="#fff5a8" stop-opacity=".8" />
        <stop offset="1" stop-color="#ffe78a" stop-opacity="0" />
      </linearGradient>
      <path :id="'shine-' + uid" d="M0-17Q2-2 12 0Q2 2 0 17Q-2 2-12 0Q-2-2 0-17" fill="#fffde1" />
    </defs>
    <circle v-for="([x,y,r],i) in lights[scene]" :key="i" class="light" :cx="x" :cy="y" :r="r"
      :fill="glow" :style="{ animationDelay: -i * .67 + 's' }" />

    <g v-if="scene === 'lab-resilience'">
      <circle cx="870" cy="68" r="17" :fill="signalRed ? '#ef3126' : '#30ff84'" />
      <circle cx="866" cy="63" r="6" fill="#ffffd8" />
      <circle cx="870" cy="68" r="35" :fill="signalRed ? '#ff2513' : '#30ff84'" opacity=".44" style="filter: blur(8px)" />
    </g>
    <g v-if="scene === 'cinema'" fill="#fffbbd">
      <circle v-for="([x,y],i) in fairyLights" :key="i" class="bulb" :cx="x" :cy="y" r="6" :style="{ animationDelay: -i * .21 + 's' }" />
    </g>
    <g v-if="scene === 'lab-orm'" fill="none" stroke="#eeffff" stroke-width="4" stroke-linecap="round">
      <path v-for="i in 6" :key="i" class="flow" :d="'M' + (1024+i*5) + ' 51 Q' + (1078+i*7) + ' 166 ' + (1096+i*6) + ' 318'" :style="{ animationDelay: -i * .17 + 's' }" />
    </g>
    <g v-if="scene === 'harbor' || scene === 'canoe'" :transform="scene === 'canoe' ? 'translate(411 193)' : 'translate(500 206)'">
      <ellipse v-for="i in 17" :key="i" class="bulb" :cx="i*77 % 275" :cy="(i*39) % (scene === 'canoe' ? 115 : 54)"
        :rx="4 + i%5*2" ry="1.5" fill="#fffad2" :style="{ animationDelay: -i*.39 + 's' }" />
    </g>
    <path v-if="scene === 'hourglass'" class="sand" d="M953 179V238" stroke="#fff599" stroke-width="4" />

    <g v-if="scene === 'junction'" aria-hidden="true">
      <g transform="translate(982 135)" fill="#fffef3">
        <ellipse v-for="i in 6" :key="i" class="steam" rx="19" ry="12" :style="{ animationDelay: -i * .85 + 's' }" />
      </g>
      <g transform="translate(1061 61)" :fill="signalRed ? '#67ff9f' : '#ff5436'">
        <circle r="4" />
        <circle r="10" opacity=".67" style="filter: blur(5px)" />
      </g>
    </g>

    <!-- A paused visitor can toggle a still illustration of the action.
         Pausing a running effect instead freezes its current frame. -->
    <g v-if="show" :key="trigger" class="event" :class="{ static: stillFrame }">
      <g v-if="scene === 'directory'">
        <path class="route" d="M882 254Q931 219 974 221T1017 193Q1010 177 990 192T993 206Q1018 179 995 172T964 183Q980 159 1013 144"
          fill="none" stroke="#e43f26" stroke-width="6" stroke-linecap="round" pathLength="1" />
        <g transform="translate(1013 144)">
          <path class="appear" d="M0 3V-44L40-35L0-23" stroke-linejoin="round" stroke="#663830" stroke-width="4" fill="#ff6242" />
        </g>
      </g>

      <g v-else-if="scene === 'market'">
        <g v-for="i in 45" :key="i" :transform="'translate(' + (474 + i * 137 % 736) + ' ' + (56 + i * 31 % 202) + ')'">
          <path class="confetti" :fill="colors[i%5]" stroke="#fff3ae" stroke-width="1" d="M-6-10L6-7L5 10L-6 8Z"
            :style="{ animationDelay: i%10 * .043 + 's', '--drift': (i%2 ? 1 : -1) * (i%7*17 + 30) + 'px' }" />
        </g>
      </g>

      <g v-else-if="scene === 'junction'">
        <path d="M1009 166L1072 151V219L1009 182Z" :fill="'url(#beam-' + uid + ')'" />
        <circle cx="1009" cy="174" r="62" :fill="glow" />
        <g v-for="i in 6" :key="i" :transform="'translate(' + (989 - i * 19) + ' ' + (135 - i * 10 + (i % 2) * 12) + ')'">
          <use :href="'#shine-'+uid" class="rise" :style="{ animationDelay: i * .11 + 's' }" />
        </g>
        <g transform="translate(982 135)" fill="#fff8e8">
          <ellipse v-for="i in 4" :key="i" class="vent" rx="16" ry="10" :style="{ animationDelay: i * .12 + 's' }" />
        </g>
      </g>

      <g v-else-if="scene === 'library'">
        <path class="page" d="M949 239Q967 154 1058 169L1034 223Q974 211 949 239Z" fill="#fff9c8" stroke="#cf9341" stroke-width="2" />
        <path class="page back" d="M949 239Q970 150 1057 169L1034 223Q974 211 949 239Z" fill="#ffe29b" stroke="#bd812a" stroke-width="2" />
        <g v-for="i in 12" :key="i" :transform="'translate('+(867+i*67%184)+' '+(117+i*63%107)+')'">
          <use :href="'#shine-'+uid" class="rise" :style="{animationDelay:i*.07+'s'}" />
        </g>
      </g>

      <g v-else-if="scene === 'hourglass' || scene === 'garden'">
        <g v-for="i in 27" :key="i" :transform="'translate('+(495+i*111%730)+' '+(56+i*67%260)+')'">
          <g class="fall" :style="{ animationDelay: i%9 * .14 + 's', '--drift': 65 + (i%7)*17 + 'px' }">
            <path v-if="scene === 'hourglass'" d="M0-15L5-6L12-10L10 0L16-1L6 9L0 8L-1 15L-3 8L-10 9L-16-1L-9 0L-11-10L-5-6Z"
              :fill="i%3 ? '#ee5b20' : '#ffc046'" stroke="#9c3413" stroke-width="1.4" />
            <path v-else d="M0 7Q-16-7-3-10L0-6L4-11Q15-6 0 7" :fill="blooms[i%4]" stroke="#f19091" />
          </g>
        </g>
      </g>

      <g v-else-if="scene === 'lab-orm' || scene === 'lab-ai' || scene === 'lab-cli'"
        :transform="scene === 'lab-orm' ? 'translate(1095 320)' : scene === 'lab-ai' ? 'translate(920 215)' : 'translate(905 201)'">
        <g v-for="i in 32" :key="i" :transform="'translate(' + (i*73%129-62) + ' ' + (-i*37%55) + ')'">
          <path v-if="scene === 'lab-cli'" class="chip" d="M-13 0Q-4 13 3-1T11 4" stroke="#754017" stroke-width="8" fill="none"
            :style="{ '--drift': (i*67%346 - 170) + 'px', animationDelay:i%8*.05+'s'}" />
          <path v-if="scene === 'lab-cli'" class="chip" d="M-13 0Q-4 13 3-1T11 4" stroke="#ffc76c" stroke-width="5" fill="none"
            :style="{ '--drift': (i*67%346 - 170) + 'px', animationDelay:i%8*.05+'s'}" />
          <ellipse v-else-if="scene === 'lab-orm'" class="spray" :rx="3+i%5" :ry="6+i%6" fill="#c1f7ff" stroke="white" stroke-width="1.5"
            :style="{ '--drift': (i*67%221 - 110) + 'px', animationDelay:i%7*.087+'s'}" />
          <circle v-else class="ember" :r="2+i%4" :fill="i%3 ? '#ffc229' : '#fff3a5'" :style="{ animationDelay:i%12*.086+'s'}" />
        </g>
        <ellipse v-if="scene === 'lab-ai'" class="flare" rx="149" ry="167" :fill="glow" />
      </g>

      <g v-else-if="scene === 'lab-resilience' || scene === 'bell'" :transform="scene === 'bell' ? 'translate(930 167)' : 'translate(870 68)'">
        <circle v-for="i in 4" :key="i" class="ring" :r="40+i*16" fill="none" :stroke="signalRed && scene !== 'bell' ? '#ff8764' : '#fff7a6'"
          stroke-width="5" :style="{ animationDelay:i*.18+'s' }" />
      </g>

      <g v-else-if="scene === 'camp' || scene === 'balloon'" :transform="scene === 'camp' ? 'translate(1137 269)' : 'translate(918 235)'">
        <circle class="flare" :fill="glow" :r="scene === 'camp' ? 221 : 114" />
        <path v-if="scene === 'balloon'" class="flame" d="M-15 28Q-15 9 0-27Q25 8 15 28Z" fill="#ffb82c" stroke="#fff3a0" stroke-width="5"/>
        <g v-for="i in 17" :key="i" :transform="'translate('+(i*37%125-63)+' '+(-i*39%87)+')'">
          <circle class="rise" :r="2+i%5" fill="#fff4ad" :style="{ animationDelay:i*.11+'s' }" />
        </g>
      </g>

      <g v-else-if="scene === 'frame' || scene === 'mine'">
        <g v-for="([x,y],i) in scene === 'frame' ? joints : gems" :key="i" :transform="'translate('+x+' '+y+')'">
          <circle class="flare" :fill="glow" :r="scene === 'frame' ? 66 : 97" :style="{ animationDelay:i*.18+'s' }" />
          <use :href="'#shine-'+uid" class="spark" :style="{animationDelay:i*.18+'s'}"/>
        </g>
      </g>

      <g v-else-if="scene === 'orchard'" transform="translate(823 123)">
        <g class="apple">
          <path d="M0-16C-45-39-33 30-5 24Q0 22 5 24C34 29 42-36 0-16" fill="#ef3521" stroke="#852812" stroke-width="3"/>
          <path d="M0-14L-5-34" stroke="#68301a" stroke-width="5"/>
          <path d="M0-20Q5-42 26-34Q18-17 0-20" fill="#85b92f" stroke="#305522" stroke-width="2"/>
          <ellipse cx="-14" cy="-8" rx="5" ry="7" fill="#ffdda8"/>
        </g>
      </g>

      <g v-else-if="scene === 'post'" transform="translate(920 181)">
        <g class="envelope" stroke="#95512c" stroke-width="3" stroke-linejoin="round">
          <rect x="-45" y="-27" width="90" height="54" rx="4" fill="#fff2bc"/>
          <path d="M-44 25L0-4L44 25M-44-25L0 7L44-25" fill="#ffe6ab"/>
          <circle r="8" fill="#d84027"/>
        </g>
      </g>

      <g v-else-if="scene === 'canoe'">
        <g v-for="([x,y],j) in [[555,254],[748,216],[654,284]]" :key="j" :transform="'translate('+x+' '+y+')'">
          <ellipse v-for="i in 3" :key="i" class="ring" :rx="i*17" :ry="i*4" stroke="#bcffff" stroke-width="2.5" fill="none"
            :style="{animationDelay:(i*.18+j*.48)+'s'}" />
        </g>
      </g>

      <g v-else-if="scene === 'nursery'" transform="translate(861 363)">
        <g class="grow" stroke="#154824" stroke-width="4" stroke-linecap="round">
          <path d="M0 0Q-5-42 2-78" stroke="#325f23" stroke-width="10" fill="none"/>
          <path d="M0-41Q-51-38-60-86Q-14-85 0-41Z" fill="#74c534" />
          <path d="M0-61Q15-110 66-104Q53-56 0-61Z" fill="#a2d53d" />
          <path d="M-1-44L-36-70M0-62L38-89" fill="none" stroke="#488c2b"/>
        </g>
      </g>

      <g v-else-if="scene === 'range'" transform="translate(962 137)">
        <g class="arrow">
          <path d="M-145 52L0 0" stroke="#48231b" stroke-width="9" />
          <path d="M-145 52L0 0" stroke="#ffd87b" stroke-width="4" />
          <path d="M-147 52L-160 40L-125 29L-110 40L-115 56L-149 68Z" fill="#e64923" stroke="#752e1a" stroke-width="3"/>
        </g>
        <use :href="'#shine-'+uid" class="spark" style="animation-delay:.5s" />
      </g>

      <g v-else-if="scene === 'stars'" fill="#fff8d4">
        <path class="route" d="M478 75L528 98L559 72L604 85L656 73L632 36L588 44L604 85" stroke="#fbf3ff" stroke-width="2.8" pathLength="1" fill="none" />
        <g v-for="([x,y],i) in [[478,75],[528,98],[559,72],[604,85],[656,73],[632,36],[588,44]]" :key="i" :transform="'translate('+x+' '+y+')'">
          <use :href="'#shine-'+uid" class="spark" :style="{ animationDelay: i*.15+'s' }" />
        </g>
      </g>

      <g v-else-if="scene === 'cinema'">
        <path d="M1082 238L620 63V253H1082Z" fill="#ffdf88" opacity=".36" />
        <svg x="607" y="92" width="341" height="136" overflow="hidden">
          <g class="film">
            <path d="M0 0Q-10-27-36-19Q-15-15 0 6Q18-14 37-16Q13-26 0 0" fill="#302943" />
            <path d="M56 24Q45 4 27 12Q41 13 56 28Q68 14 81 12Q64 6 56 24" fill="#302943"/>
          </g>
        </svg>
      </g>

      <g v-else-if="scene === 'harbor'" class="wind" fill="none" stroke="#e7ffff" stroke-width="4" stroke-linecap="round">
        <path d="M435 115Q590 152 730 98C817 64 801 138 759 112" />
        <path d="M567 170Q690 137 823 153C911 163 863 220 840 186" />
        <path d="M611 65Q701 82 780 41" />
      </g>
    </g>
  </g>
</template>

<style scoped>
.steam { animation: steam 5.1s ease-out infinite both; opacity: 0 }
.vent { animation: vent 2.3s ease-out both }
.steam, .vent { filter: blur(2px) }
.night .steam, .night .vent { fill: #bcd4f7 }
@keyframes steam {
  0% { transform: translate(0,0) scale(.26); opacity: .24 }
  23% { transform: translate(-17px,-23px) scale(.62); opacity: .75 }
  55% { transform: translate(-75px,-43px) scale(1.1); opacity: .42 }
  100% { transform: translate(-156px,-67px) scale(1.85); opacity: 0 }
}
@keyframes vent {
  0% { transform: scale(.1); opacity: 0 }
  24% { transform: translate(-10px,-30px) scale(1.1); opacity: .94 }
  100% { transform: translate(-113px,-79px) scale(2.25); opacity: 0 }
}
.effects.paused * { animation-play-state: paused !important }
.event.static * { animation: none !important }
.event { animation: fade 3.6s ease-in both }
.event.static { animation: none }
@keyframes fade { 0%, 82% { opacity: 1 } 100% { opacity: 0 } }
.light { animation: glow 2.8s ease-in-out infinite alternate }
.night .light { filter: brightness(1.25) }
.bulb { animation: glint 2.4s ease-in-out infinite alternate }
.flow, .sand { stroke-dasharray: 14 49; animation: flow .79s linear infinite; opacity: .7 }
.sand { stroke-dasharray: 4 11 }
@keyframes glow { from { opacity: .24 } to { opacity: .69 } }
@keyframes glint { from { opacity: .05 } to { opacity: 1 } }
@keyframes flow { to { stroke-dashoffset: -126 } }
.confetti, .fall { animation: fall 2.13s ease-in both }
.fall { animation-duration: 2.84s }
@keyframes fall {
  0% { opacity: 0; transform: translate(-44px,-185px) rotate(-70deg) }
  18% { opacity: 1 }
  55% { transform: translate(var(--drift),-10px) rotate(145deg) }
  100% { opacity: 0; transform: translate(18px,335px) rotate(380deg) }
}
.page { transform-origin: 948px 238px; animation: turn 1.3s ease-in-out both }
.page.back { animation-delay: .32s }
@keyframes turn {
  0%,100% { opacity: 0 }
  12%,78% { opacity: 1 }
  46% { transform: skewX(20deg) scaleX(.2) scaleY(1.6) }
  92%,100% { transform: skewX(27deg) scaleX(-1) }
}
.appear { animation: grow .4s 1.2s ease-out both }
.grow { animation: grow 1s ease-out both }
@keyframes grow { 0% { transform: scale(0) } 67% { transform: scale(1.16) } 100% { transform: scale(1) } }
.flare { animation: glow .48s ease-in-out 5 alternate }
.rise, .ember { animation: rise 1.8s ease-out both; filter: drop-shadow(0 0 4px #ffcf56) }
.ember { animation-duration: 1.47s; animation-iteration-count: 2 }
@keyframes rise {
  from { opacity: 0; transform: translate(-5px,49px) }
  29% { opacity: 1 }
  to { opacity: 0; transform: translate(19px,-116px) }
}
.ring { animation: ripple 1.6s ease-out both }
@keyframes ripple {
  0% { opacity: 0; transform: scale(.1) }
  27% { opacity: 1 }
  100% { opacity: 0; transform: scale(1.78) }
}
.chip, .spray { animation: arc 1.4s both }
.spray { animation-iteration-count: 2 }
@keyframes arc {
  0% { opacity: 0; transform: scale(.27) }
  12% { opacity: 1 }
  45% { transform: translate(calc(var(--drift)*.5),-97px) rotate(94deg); animation-timing-function: ease-in }
  100% { opacity: 0; transform: translate(var(--drift),67px) rotate(185deg) }
}
.apple { animation: drop 1.45s both }
@keyframes drop {
  0% { opacity: 0; transform: scale(.35) }
  10% { opacity: 1 }
  60% { transform: translate(51px,170px) rotate(35deg) }
  81% { transform: translate(92px,121px) rotate(86deg) }
  100% { transform: translate(118px,153px) rotate(120deg) }
}
.envelope { animation: post 2.3s ease-in-out both }
@keyframes post {
  0% { opacity: 0; transform: scale(.5) }
  16% { opacity: 1; transform: translate(0,58px) scale(1.3) rotate(-6deg) }
  53% { transform: translate(152px,-38px) rotate(16deg) }
  100% { transform: translate(-546px,-226px) rotate(-26deg) }
}
.arrow { animation: aim .48s ease-in both }
@keyframes aim { from { transform: translate(-664px,233px) } to { transform: translate(0,0) } }
.route { stroke-dasharray: 1; animation: trace 1.4s linear both }
@keyframes trace { from { stroke-dashoffset: 1 } to { stroke-dashoffset: 0 } }
.spark { animation: flash 1.8s ease-in-out both; filter: drop-shadow(0 0 5px #ffc15f) }
@keyframes flash { 0%,100% { transform: scale(0) } 40% { transform: scale(1.9) rotate(140deg) } }
.film { transform: translate(132px,68px); animation: fly 3s linear both }
@keyframes fly { 0% { transform: translate(-95px,96px) } 100% { transform: translate(391px,35px) } }
.wind { stroke-dasharray: 135 470; animation: blow 1.3s linear both 2 }
@keyframes blow { from { stroke-dashoffset: 190 } to { stroke-dashoffset: -415 } }
</style>
