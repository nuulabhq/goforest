<script setup lang="ts">
import { ArrowRight } from 'lucide-vue-next'

const { sdkPreview } = useRuntimeConfig().public
const { prefix, version } = useRelease()
const hasNoxid = computed(() => !prefix.value || version.value.localeCompare('v0.8.0', 'en', { numeric: true }) >= 0)
const guide = computed(() => prefix.value + '/docs/http-controllers/')
const categories = ['All', 'CLI starters', 'Web', 'Mobile & desktop'] as const
const selected = ref<typeof categories[number]>('All')
const clients = computed(() => [
  ['React', 'react', 'frontends#react', 'CLI starters'],
  ['Vue', 'vuejs', 'frontends#vue', 'CLI starters'],
  ...(hasNoxid.value ? [['Noxid', 'noxid', 'frontends#noxid', 'CLI starters'] as const] : []),
  ['HTML', 'html5', 'frontends#html-and-javascript', 'CLI starters'],
  ['Next.js', 'nextjs', 'frontends#nextjs', 'Web'],
  ['Nuxt', 'nuxt', 'frontends#nuxt', 'Web'],
  ['Angular', 'angular', 'frontends#angular', 'Web'],
  ['SvelteKit', 'svelte', 'frontends#svelte-and-sveltekit', 'Web'],
  ['Astro', 'astro', 'web-clients#astro', 'Web'],
  ['Solid', 'solidjs', 'web-clients#solid', 'Web'],
  ['Preact', 'preact', 'web-clients#preact', 'Web'],
  ['Qwik', 'qwik', 'web-clients#qwik', 'Web'],
  ['Remix', 'remix', 'web-clients#remix-and-react-router', 'Web'],
  ['React Router', 'reactrouter', 'web-clients#remix-and-react-router', 'Web'],
  ['Gatsby', 'gatsby', 'web-clients#gatsby', 'Web'],
  ['Ember', 'ember', 'web-clients#ember', 'Web'],
  ['Lit', 'lit', 'web-clients#lit-and-web-components', 'Web'],
  ['Alpine.js', 'alpinejs', 'web-clients#alpine', 'Web'],
  ['htmx', 'htmx', 'web-clients#htmx', 'Web'],
  ['jQuery', 'jquery', 'web-clients#jquery', 'Web'],
  ['JavaScript', 'javascript', 'frontends#html-and-javascript', 'Web'],
  ['TypeScript', 'typescript', 'frontends#typescript', 'Web'],
  ['React Native', 'reactnative', 'mobile-desktop#react-native-and-expo', 'Mobile & desktop'],
  ['Expo', 'expo', 'mobile-desktop#react-native-and-expo', 'Mobile & desktop'],
  ['Flutter', 'flutter', 'mobile-desktop#flutter', 'Mobile & desktop'],
  ['Ionic', 'ionic', 'mobile-desktop#ionic-and-capacitor', 'Mobile & desktop'],
  ['Capacitor', 'capacitor', 'mobile-desktop#ionic-and-capacitor', 'Mobile & desktop'],
  ['SwiftUI', 'swift', 'mobile-desktop#swiftui', 'Mobile & desktop'],
  ['Kotlin', 'kotlin', 'mobile-desktop#kotlin', 'Mobile & desktop'],
  ['Electron', 'electron', 'mobile-desktop#electron', 'Mobile & desktop'],
  ['Blazor', 'blazor', 'mobile-desktop#blazor', 'Mobile & desktop'],
] as const)
const visible = computed(() => clients.value.filter(([, , , group]) =>
  selected.value === 'All' || selected.value === group || (selected.value === 'Web' && group === 'CLI starters')))
</script>

<template>
  <section id="frontends" aria-labelledby="frontend-title" class="frontends scroll-mt-32 lg:scroll-mt-20">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <h2 id="frontend-title" class="text-2xl font-extrabold tracking-tight">Connect your frontend</h2>
      <div class="flex flex-wrap gap-x-5 gap-y-2 text-sm font-bold text-[var(--accent-bright)]">
        <NuxtLink v-if="!prefix" to="/docs/sdks" class="inline-flex items-center gap-1.5 hover:underline">
          Explore the SDKs<span v-if="sdkPreview"> · Source checkout required</span> <ArrowRight :size="16" aria-hidden="true" />
        </NuxtLink>
        <NuxtLink :to="guide + 'frontends'" class="inline-flex items-center gap-1.5 hover:underline">
          Start with HTTP <ArrowRight :size="16" aria-hidden="true" />
        </NuxtLink>
      </div>
    </div>
    <p class="mt-2 max-w-3xl text-sm leading-relaxed text-[var(--text-muted)]">
      Any client that speaks HTTP can call Forest. Choose a logo for an example or select CLI starters to see which frontends Forest can generate.
    </p>
    <div role="group" aria-label="Filter frontends" class="my-4 flex flex-wrap gap-2">
      <button v-for="category in categories" :key="category" type="button"
        class="filter rounded-full border px-3 py-1.5 text-xs font-bold"
        :aria-pressed="selected === category" @click="selected = category">
        {{ category }}<span v-if="category === 'All'" class="ml-1 font-mono">{{ clients.length }}</span>
      </button>
    </div>
    <ul class="logos" aria-label="Frontend examples">
      <li v-for="[name, icon, path] in visible" :key="icon">
        <NuxtLink :to="guide + path" :prefetch="false" class="logo">
          <span class="mark">
            <img :src="'/frontends/' + icon + '.svg'" width="25" height="25" alt="" loading="lazy" />
          </span>
          <span>{{ name }}</span>
        </NuxtLink>
      </li>
    </ul>
  </section>
</template>

<style scoped>
.frontends { container-type: inline-size; color: var(--text); }
.filter { cursor: pointer; color: var(--text-muted); border-color: var(--border); background: var(--bg-elevated); }
.filter[aria-pressed="true"] { background: var(--accent-soft); color: var(--accent-bright); border-color: var(--accent); }
.logos { display: grid; gap: .55rem; grid-template-columns: repeat(3, minmax(0, 1fr)); }
.logo {
  display: flex; align-items: center; justify-content: center; flex-direction: column;
  gap: .35rem; height: 100%; padding: .65rem .15rem; border-radius: .9rem;
  background: var(--bg-elevated); border: 1px solid var(--border);
  font-size: .75rem; font-weight: 700; line-height: 1.2; text-align: center;
}
.mark {
  display: grid; place-items: center; width: 2.2rem; height: 2.2rem;
  flex-shrink: 0; border-radius: .65rem; background: #fff;
}
.mark img { width: 25px; height: 25px; object-fit: contain; }
.logo:hover, .filter:hover { border-color: var(--accent); color: var(--accent-bright); }
.logo:focus-visible, .filter:focus-visible { outline: 2px solid var(--accent-bright); outline-offset: 2px; }
@media (prefers-reduced-motion: no-preference) {
  .mark { transition: transform .18s ease; }
  .logo:hover .mark { transform: rotate(-6deg) scale(1.07); }
}
@container (min-width: 32rem) {
  .logo { flex-direction: row; justify-content: flex-start; gap: .6rem; padding: .55rem .7rem; font-size: .83rem; text-align: left; }
}
@container (min-width: 42rem) { .logos { grid-template-columns: repeat(4, minmax(0, 1fr)); } }
@container (min-width: 52rem) { .logos { grid-template-columns: repeat(5, minmax(0, 1fr)); } }
@container (min-width: 65rem) { .logos { grid-template-columns: repeat(6, minmax(0, 1fr)); } }
</style>
