<script setup lang="ts">
import { guideStop } from '~/lib/scenes'
import { ArrowRight, Clock, Compass } from 'lucide-vue-next'


definePageMeta({ layout: 'docs' })

useHead({
  title: 'Documentation Trails — Forest',
})

const { prefix } = useRelease()
const { data } = await useGuideCatalog()
const guides = computed(() => data.value?.sections.flatMap(section => section.items) ?? [])
const pages = computed(() => guides.value.filter(p => !p.parentSlug))
const shop = computed(() => guides.value.find(p => p.slug === 'learn/shop'))
const sdk = computed(() => pages.value.find(p => p.slug === 'sdks'))
const hasFrontendGuides = computed(() => guides.value.some(p => p.slug === 'http-controllers/frontends'))

// The pre-Nuxt viewer stored filenames in the URL fragment.
onNuxtReady(() => {
  const file = location.hash.slice(1)
  const match = pages.value.find(page => page.file === file || page.file === file + '.md')
  if (match) location.replace(prefix.value + '/docs/' + match.slug)
})

const activeLandmark = ref<string>('all')

const landmarkFilters = computed(() => [
  { id: 'all', label: 'All guides' },
  { id: 'cabin', label: 'Trailhead Cabin' },
  { id: 'waterfall', label: 'Data Waterfall' },
  { id: 'mountain', label: 'Mountain Gate' },
  { id: 'bridge', label: 'Timber Bridge' },
  { id: 'zipline', label: 'Canopy Zipline' },
  { id: 'watchtower', label: 'Watchtower' },
  ...pages.value.filter(page => page.slug === 'sdks').map(page => ({ id: page.landmarkId, label: page.landmark })),
])

const selection = computed(() => landmarkFilters.value.find(filter => filter.id === activeLandmark.value) ?? landmarkFilters.value[0]!)

const filteredPages = computed(() => {
  if (selection.value.id === 'all') return pages.value
  return pages.value.filter((p) => p.landmarkId === selection.value.id)
})
</script>

<template>
  <div class="contents">
    <TrailBanner :landmark="selection.id === 'all' ? 'directory' : selection.id" class="col-span-full row-start-1">
      <div class="flex items-center gap-2 font-mono text-xs font-bold uppercase tracking-widest text-[var(--text-muted)]">
        <Compass class="h-4 w-4" aria-hidden="true" />
        Forest trailhead
      </div>
      <h1 class="mt-2 text-3xl font-extrabold tracking-tight text-[var(--text)]">
        {{ selection.id === 'all' ? 'Documentation' : selection.label }}
      </h1>
      <p v-if="selection.id === 'all'" class="mt-2 text-sm leading-relaxed text-[var(--text-muted)]">
        Pick a badge to filter the guides, or build your first Go service with
        <NuxtLink :to="prefix + '/docs/getting-started'" class="font-semibold text-[var(--text)] underline underline-offset-4">Getting Started</NuxtLink>.
      </p>
      <p v-else class="mt-3 text-[var(--text-muted)]">{{ filteredPages.map(page => page.shortTitle).join(' · ') }}</p>
    </TrailBanner>

    <div class="min-w-0">
      <ArchiveNotice />
      <nav v-if="!prefix" class="mb-6 flex flex-wrap gap-x-5 gap-y-3 text-sm font-bold text-[var(--accent-bright)]" aria-label="Documentation paths">
        <NuxtLink to="/docs/learn">Build a service →</NuxtLink>
        <NuxtLink to="/#starters">Try the Go and CRUD starters</NuxtLink>
        <NuxtLink v-if="shop" to="/docs/learn/shop">Build a shop<span v-if="shop.checkoutOnly"> · Source checkout required</span></NuxtLink>
        <NuxtLink v-if="sdk" to="/docs/sdks">Client SDKs<span v-if="sdk.checkoutOnly"> · Source checkout required</span></NuxtLink>
        <a href="#frontends">Frontends</a>
        <NuxtLink to="/docs/cli-deployment/agent-cli">CLI for agents</NuxtLink>
        <NuxtLink to="/docs/cli-deployment/cloud-deployments">Cloud deployment</NuxtLink>
        <NuxtLink to="/reference">API reference</NuxtLink>
        <NuxtLink to="/examples">Example apps</NuxtLink>
        <NuxtLink to="/docs/troubleshooting">Troubleshooting</NuxtLink>
        <NuxtLink to="/docs/upgrading">Upgrading</NuxtLink>
        <NuxtLink to="/docs/compatibility">Compatibility</NuxtLink>
      </nav>
      <div class="mb-5 flex flex-wrap gap-2" role="group" aria-label="Filter guides by landmark">
        <button
          v-for="f in landmarkFilters"
          :key="f.id"
          type="button"
          :aria-pressed="selection.id === f.id"
          class="inline-flex cursor-pointer items-center gap-1.5 rounded-xl border px-3 py-1.5 text-xs font-semibold transition"
          :class="
            selection.id === f.id
              ? 'border-[var(--accent)] bg-[var(--accent-soft)] text-[var(--text)]'
              : 'border-[var(--border)] bg-[var(--bg-elevated)] text-[var(--text-muted)] hover:text-[var(--text)]'
          "
          @click="activeLandmark = f.id"
        >
          <LandmarkBadge v-if="f.id !== 'all'" :landmark="f.id" :stop="f.id === 'junction' ? guideStop({ slug: 'sdks' }) : undefined" :size="20" />
          {{ f.label }}
        </button>
      </div>

      <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <NuxtLink
          v-for="doc in filteredPages"
          :key="doc.slug"
          :to="`${prefix}/docs/${doc.slug}`"
          class="group flex min-w-0 flex-col justify-between rounded-2xl border border-[var(--border)] bg-[var(--bg-elevated)] p-5 transition hover:-translate-y-0.5 hover:border-[var(--accent-bright)] hover:shadow-lg"
        >
          <div>
            <div class="flex items-center gap-3">
              <LandmarkBadge :landmark="doc.landmarkId" :stop="guideStop(doc)" :size="44" />
              <div class="min-w-0 flex-1">
                <div class="flex items-center justify-between font-mono text-[10px] font-bold uppercase tracking-wider">
                  <span class="text-[var(--gold)]">{{ doc.trail }}</span>
                  <span class="inline-flex items-center gap-1 font-normal text-[var(--text-muted)]">
                    <span v-if="doc.chapterCount">{{ doc.chapterCount }} chapters</span>
                    <template v-else><Clock class="h-3 w-3" /> {{ doc.readingMinutes }}m</template>
                  </span>
                </div>
                <h2 class="mt-0.5 text-base font-extrabold text-[var(--text)] group-hover:text-[var(--accent-bright)]">
                  {{ doc.shortTitle }}
                  <span v-if="doc.checkoutOnly" class="block text-xs text-[var(--text-muted)]">Source checkout required</span>
                </h2>
              </div>
            </div>
            <p class="mt-3 text-xs leading-relaxed text-[var(--text-muted)]">
              {{ doc.description }}
            </p>
          </div>

          <div class="mt-4 flex items-center justify-between border-t border-[var(--border)] pt-3 text-[11px]">
            <span class="font-mono text-[var(--text-muted)]">{{ guideStop(doc)?.label ?? doc.landmark }}</span>
            <span class="inline-flex items-center gap-1 font-bold text-[var(--accent-bright)]">
              Read <ArrowRight class="h-3 w-3 transition-transform group-hover:translate-x-0.5" />
            </span>
          </div>
        </NuxtLink>
      </div>
      <FrontendDirectory v-if="hasFrontendGuides" class="mt-10" />
    </div>
  </div>
</template>
