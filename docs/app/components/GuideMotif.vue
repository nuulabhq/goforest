<script setup lang="ts">
defineProps<{ scene: string }>()
const { isNight } = useForestTheme()
</script>

<template>
  <!-- LandmarkBadge paints the sky above these silhouettes and the ribbon at y=48. -->
  <g aria-hidden="true" stroke-linecap="round" stroke-linejoin="round">
    <template v-if="scene === 'canoe' || scene === 'harbor'">
      <path d="M8 36L17 25L22 30L31 23L40 32L48 26L56 31V40H8Z" :fill="isNight ? '#1c4354' : '#5ba6ad'" />
      <path d="M8 37Q21 35 37 37T56 36V50H8Z" :fill="isNight ? '#075985' : '#089ebc'" />
      <path d="M14 45H23M28 47H36M40 44H48" stroke="#99f6ff" stroke-width="1.6" />
    </template>
    <path v-else d="M8 42Q26 35 56 41V50H8Z" :fill="isNight ? '#105048' : '#269154'" />

    <template v-if="scene === 'frame'">
      <path d="M15 46L20 26L25 46M40 46L48 28L54 46" fill="#146844" />
      <path d="M19 47V28L31 16L44 28V47M19 41L30 30L44 42M31 17V46M16 29H47" stroke="#65351e" stroke-width="5" />
      <path d="M19 46V28L31 16L44 28V46M19 41L30 30L44 42M31 17V46M16 29H47" stroke="#f5ae51" stroke-width="2.5" />
      <path d="M16 27L31 13L47 27" stroke="#8a401e" stroke-width="3" />
      <path d="M16 26L31 12L47 26" stroke="#ffd687" stroke-width="1.7" />
    </template>

    <template v-else-if="scene === 'orchard'">
      <path d="M28 47L30 33H34L36 47" fill="#804323" />
      <path d="M22 37C13 35 14 24 21 22C22 13 33 11 38 18C45 18 48 24 46 28C51 37 39 43 31 38Q26 41 22 37Z" fill="#168443" stroke="#075237" stroke-width="2" />
      <path d="M19 30Q17 25 23 23C24 16 31 15 35 19L30 21L27 26Z" fill="#84cc3e" />
      <g fill="#ff4544" stroke="#ae2131" stroke-width="1.2">
        <circle cx="24" cy="29" r="3.4" />
        <circle cx="34" cy="22.5" r="3.4" />
        <circle cx="38.5" cy="32" r="3.4" />
      </g>
      <path d="M23 28H23.5M33 21.5H33.5M37.5 31H38" stroke="#ffe1bd" stroke-width="1.6" />
    </template>

    <template v-else-if="scene === 'post'">
      <path d="M20 36V47M42 34V47" stroke="#713619" stroke-width="4" />
      <path d="M13 37V30A6 6 0 0 1 19 24H28Q33 24 33 31V37Z" fill="#0d99b1" stroke="#164566" stroke-width="2" />
      <path d="M13 37V30A6 6 0 0 1 25 30V37Z" fill="#e0f7ff" stroke="#164566" stroke-width="1.6" />
      <path d="M16 30H22" stroke="#134968" stroke-width="2" />
      <path d="M26 39V28A8 8 0 0 1 34 20H43Q51 20 51 28V39Z" fill="#ef4743" stroke="#7a2625" stroke-width="2" />
      <path d="M26 39V28A8 8 0 0 1 42 28V39Z" fill="#832a2a" />
      <path d="M46 30V14H36V19H46" fill="#ffb22b" stroke="#863b18" stroke-width="1.8" />
      <rect x="27" y="30" width="14" height="10" rx="1" fill="#fff4cf" />
      <path d="M27 31L34 36L41 31" stroke="#d38a44" stroke-width="1.6" />
    </template>

    <template v-else-if="scene === 'bell'">
      <path d="M17 47V18M47 47V22M14 21H50" stroke="#753914" stroke-width="4.5" />
      <path d="M15 20H50M18 26V41M48 25V41" stroke="#df9b49" stroke-width="1.8" />
      <circle cx="32" cy="41.5" r="3.5" fill="#feae21" stroke="#8a4514" stroke-width="1.8" />
      <path d="M30 21H34L35 25C44 28 37 33 44 39V41H20V39C27 33 20 28 29 25Z" fill="#f5a717" stroke="#8a4514" stroke-width="2" />
      <path d="M26 36Q28 28 31 28L30 36ZM22 38H42V40H22Z" fill="#fff291" />
    </template>

    <template v-else-if="scene === 'canoe'">
      <path d="M14 37L18 20L23 37M41 37L47 23L52 37" fill="#07634a" />
      <path d="M13 31Q32 38 51 31L46 39Q43 43 36 43H26Q17 43 13 31Z" fill="#ef3c33" stroke="#772933" stroke-width="2" />
      <path d="M15 32Q32 38 49 32" stroke="#ffbe70" stroke-width="2" />
      <path d="M41 21L24 42" stroke="#6f3219" stroke-width="4" />
      <path d="M41 21L24 42" stroke="#f8ca70" stroke-width="2" />
      <path d="M26 34L31 38L25 46L19 41Z" fill="#ffac3a" stroke="#783917" stroke-width="1.5" />
    </template>

    <template v-else-if="scene === 'nursery'">
      <path d="M15 46V28L32 15L49 28V46Z" fill="#96e6db" stroke="#11544e" stroke-width="2.5" />
      <path d="M17 28L31 17V28ZM18 31H24L17 38Z" fill="#e7fcf4" />
      <path d="M15 29H49M32 16V29M23 29V45M41 29V45" stroke="#15746b" stroke-width="2" />
      <path d="M32 45V36M32 39Q20 39 20 31Q32 31 32 39ZM32 36Q32 25 43 25Q43 36 32 36Z" fill="#a3df42" stroke="#165231" stroke-width="2" />
      <path d="M25 42H39L37 49H27Z" fill="#e47335" stroke="#813917" stroke-width="1.5" />
    </template>

    <template v-else-if="scene === 'range'">
      <path d="M18 47L29 27L41 47" stroke="#743a1c" stroke-width="4" />
      <circle cx="29" cy="30" r="14" fill="#fff3da" stroke="#71381b" stroke-width="2" />
      <circle cx="29" cy="30" r="9" fill="#fff3da" stroke="#e33936" stroke-width="4" />
      <circle cx="29" cy="30" r="4" fill="#e33936" />
      <path d="M29 30L49 22" stroke="#132f3a" stroke-width="2.6" />
      <path d="M42 25L44 20L51 18L49 22L53 24L45 27Z" fill="#ffd445" stroke="#92400e" stroke-width="1.3" />
    </template>

    <template v-else-if="scene === 'stars'">
      <path d="M10 43L18 32L27 42L38 35L46 28L54 42V48H10Z" fill="#345478" />
      <path d="M20 47L32 30L44 47M32 30V47" stroke="#72351a" stroke-width="4" />
      <path d="M20 47L32 30L44 47M32 30V47" stroke="#ffb34d" stroke-width="1.8" />
      <g transform="rotate(28 31 27)" stroke="#462f2a" stroke-width="1.8">
        <path d="M16 20L39 23V31L16 34Z" fill="#efa52a" />
        <path d="M39 24H49V30H39Z" fill="#174557" />
        <rect x="13" y="19" width="5" height="16" rx="1.5" fill="#83e4ed" />
        <path d="M31 23V31" stroke-width="3" />
        <path d="M21 23L28 24" stroke="#fff6b3" stroke-width="2.5" />
      </g>
    </template>

    <template v-else-if="scene === 'junction'">
      <path d="M9 37L18 22L26 31L38 17L54 37V47H9Z" :fill="isNight ? '#28506b' : '#5ba6ad'" />
      <path d="M12 46H52" stroke="#4b331e" stroke-width="2" />
      <g transform="translate(64 0) scale(-1 1)">
        <path d="M23 19Q17 16 21 12Q23 10 26 12Q30 7 35 11Q41 9 40 14Q39 18 31 16L27 16Q25 16 23 19" fill="#fffce7" />
        <path d="M20 21H27L26 30H22Z" fill="#233947" stroke="#112637" stroke-width="1.5" />
        <path d="M17 39V32Q18 28 23 28H34V22H47V40Z" fill="#df4331" stroke="#6b2218" stroke-width="2" />
        <path d="M32 22H48M15 39H48" stroke="#152937" stroke-width="3" />
        <path d="M37 25H44V31H37Z" fill="#ffe892" />
        <circle cx="18" cy="31" r="3" fill="#fff689" stroke="#c67b22" stroke-width="1.5" />
        <circle v-for="x in [22, 32, 42]" :key="x" :cx="x" cy="40" r="4.2" fill="#ffca55" stroke="#203044" stroke-width="2.7" />
      </g>
    </template>

    <template v-else-if="scene === 'balloon'">
      <path d="M7 40L18 32L29 38L43 29L56 36V49H7Z" fill="#137462" />
      <path d="M26 34L29 43H35L38 34" stroke="#612f13" stroke-width="2" />
      <path d="M27 37C24 34 18 29 18 22C18 6 45 6 45 22C45 29 39 34 36 37Z" fill="#fa4838" stroke="#932e21" stroke-width="2" />
      <path d="M30 36C25 28 23 17 31.5 11C40 17 38 28 33 36Z" fill="#ffdc55" />
      <path d="M27 41H37L36 47H28Z" fill="#f1a74d" stroke="#783711" stroke-width="1.6" />
    </template>

    <template v-else-if="scene === 'cinema'">
      <path d="M13 44L16 23L23 44M43 44L49 22L56 44" fill="#146245" />
      <path d="M19 24V47M45 24V47" stroke="#703c23" stroke-width="3.5" />
      <rect x="15" y="20" width="34" height="22" rx="2" fill="#fff1bd" stroke="#1e3544" stroke-width="2.5" />
      <path d="M28 24L40 31L28 38Z" fill="#d74331" />
      <path d="M11 11Q24 21 42 17" stroke="#503423" stroke-width="1.6" />
      <path d="M15 14Q26 20 41 17" stroke="#ffbf17" stroke-width="3.5" stroke-dasharray=".5 6" />
    </template>

    <template v-else-if="scene === 'camp'">
      <path d="M8 42L17 17L25 42M39 42L47 25L56 42" fill="#186147" />
      <path d="M13 45L27 19L39 23L51 43L41 46Z" fill="#e56320" stroke="#803516" stroke-width="2" />
      <path d="M13 45L27 19L41 46Z" fill="#ffb033" stroke="#813e16" stroke-width="2" />
      <path d="M19 45L27 28L35 45Z" fill="#403042" />
      <path d="M27 28L30 41L35 45Z" fill="#ffdb7c" />
      <path d="M24 16L28 21L30 16" stroke="#723a1e" stroke-width="2.4" />
    </template>

    <template v-else-if="scene === 'mine'">
      <path d="M7 25L18 21L23 15L34 19L41 25L51 23L57 34V49H7Z" fill="#425468" />
      <path d="M11 26L18 22L23 16L32 19L24 20L20 25Z" fill="#91b898" />
      <path d="M14 47L19 30L27 24L35 27L44 47Z" fill="#142133" />
      <g stroke="#472070" stroke-width="1.5">
        <path d="M22 46L16 35L18 29L25 32L32 45Z" fill="#66e5e3" />
        <path d="M25 46L27 24L34 15L41 26L35 46Z" fill="#aa78ff" />
        <path d="M34 15L33 27L27 24Z" fill="#f1e6ff" />
        <path d="M33 27L41 26L35 46H30Z" fill="#7746d4" />
        <path d="M34 46L40 33L49 29L48 38L42 47Z" fill="#ed9dff" />
      </g>
    </template>

    <template v-else-if="scene === 'garden'">
      <path d="M7 27Q20 36 29 27Q40 23 57 29V49H7Z" fill="#127344" />
      <path d="M22 31V23C22 11 42 11 42 23V31" stroke="#8a4d29" stroke-width="4.5" />
      <path d="M20 28Q18 10 35 15Q47 13 44 26" stroke="#4e9f37" stroke-width="4" />
      <path d="M16 49V43H20V38H24V33H27V28H37V33H40V38H44V43H48V49Z" fill="#dfbb85" stroke="#845235" stroke-width="1.5" />
      <path d="M27 33H37M24 38H40M20 43H44" stroke="#ffedbb" stroke-width="2.5" />
      <path d="M15 36Q21 32 21 22T36 15Q44 18 45 31L50 38" stroke="#ff8da9" stroke-width="5" stroke-dasharray="1 8" />
    </template>

    <template v-else-if="scene === 'harbor'">
      <path d="M40 41V22M25 40V16" stroke="#674029" stroke-width="2" />
      <path d="M38 24L31 37H38Z" fill="#ffe66c" />
      <path d="M42 24V37H51Z" fill="#fa7047" stroke="#a83f22" stroke-width="1.3" />
      <path d="M31 39H51L48 43H35Z" fill="#702e1b" />
      <path d="M23 19V38H12Z" fill="#fff7db" stroke="#2c6480" stroke-width="1.3" />
      <path d="M27 18L38 38H27Z" fill="#42e4e8" stroke="#18556b" stroke-width="1.5" />
      <path d="M25 14H35L25 19ZM13 40H38L33 45H18Z" fill="#ec4b31" stroke="#912d1d" stroke-width="1.4" />
    </template>
  </g>
</template>
