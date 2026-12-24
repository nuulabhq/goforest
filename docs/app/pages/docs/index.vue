<script setup lang="ts">
import { ArrowRight, Clock, Compass } from 'lucide-vue-next'
import type { SidebarDocMeta } from '~/components/DocsSidebar.vue'

definePageMeta({ layout: 'docs' })

useHead({
  title: 'Documentation Trails — Forest',
})

const { data } = await useFetch<{ pages: SidebarDocMeta[] }>('/api/docs')
const pages = computed(() => data.value?.pages ?? [])

const activeLandmark = ref<string>('all')

const landmarkFilters = [
  { id: 'all', label: 'All 16 Trails' },
  { id: 'cabin', label: 'Trailhead Cabin' },
  { id: 'waterfall', label: 'Data Waterfall' },
  { id: 'mountain', label: 'Mountain Gate' },
  { id: 'bridge', label: 'Timber Bridge' },
  { id: 'zipline', label: 'Canopy Zipline' },
  { id: 'watchtower', label: 'Watchtower' },
]

const filteredPages = computed(() => {
  if (activeLandmark.value === 'all') return pages.value
  return pages.value.filter((p) => p.landmarkId === activeLandmark.value)
})
</script>

<template>
  <div>
    <div class="mb-8 rounded-3xl border border-[var(--border-strong)] bg-gradient-to-br from-[var(--bg-elevated)] to-[var(--accent-soft)] p-6">
      <div class="flex items-center gap-2 font-mono text-xs font-bold uppercase tracking-widest text-[var(--accent-bright)]">
        <Compass class="h-4 w-4" />
        Forest Trailhead Directory
      </div>
      <h1 class="mt-2 text-3xl font-extrabold tracking-tight text-[var(--text)]">
        16 Comprehensive Guides, Zero Magic Left Unexplained
      </h1>
      <p class="mt-2 max-w-2xl text-sm text-[var(--text-muted)]">
        Filter by National Park Ranger Badge or jump straight into Trail 01 to ship your first pure-Go Forest service.
      </p>

      <div class="mt-5 flex flex-wrap gap-2">
        <button
          v-for="f in landmarkFilters"
          :key="f.id"
          type="button"
          class="inline-flex cursor-pointer items-center gap-1.5 rounded-xl border px-3 py-1.5 text-xs font-semibold transition"
          :class="
            activeLandmark === f.id
              ? 'border-[var(--accent-bright)] bg-[var(--accent)] text-white'
              : 'border-[var(--border)] bg-[var(--bg-elevated)] text-[var(--text-muted)] hover:text-[var(--text)]'
          "
          @click="activeLandmark = f.id"
        >
          <LandmarkBadge v-if="f.id !== 'all'" :landmark="f.id" :size="20" />
          {{ f.label }}
        </button>
      </div>
    </div>

    <div class="grid gap-4 sm:grid-cols-2">
      <NuxtLink
        v-for="doc in filteredPages"
        :key="doc.slug"
        :to="`/docs/${doc.slug}`"
        class="group flex flex-col justify-between rounded-2xl border border-[var(--border)] bg-[var(--bg-elevated)] p-5 transition hover:-translate-y-0.5 hover:border-[var(--accent-bright)] hover:shadow-lg"
      >
        <div>
          <div class="flex items-center gap-3">
            <LandmarkBadge :landmark="doc.landmarkId" :size="44" />
            <div class="min-w-0 flex-1">
              <div class="flex items-center justify-between font-mono text-[10px] font-bold uppercase tracking-wider">
                <span class="text-[var(--gold)]">{{ doc.trail }}</span>
                <span class="inline-flex items-center gap-1 font-normal text-[var(--text-muted)]">
                  <Clock class="h-3 w-3" /> {{ doc.readingMinutes }}m
                </span>
              </div>
              <h2 class="mt-0.5 truncate text-base font-extrabold text-[var(--text)] group-hover:text-[var(--accent-bright)]">
                {{ doc.shortTitle }}
              </h2>
            </div>
          </div>
          <p class="mt-3 text-xs leading-relaxed text-[var(--text-muted)]">
            {{ doc.description }}
          </p>
        </div>

        <div class="mt-4 flex items-center justify-between border-t border-[var(--border)] pt-3 text-[11px]">
          <span class="font-mono text-[var(--text-muted)]">{{ doc.landmark }}</span>
          <span class="inline-flex items-center gap-1 font-bold text-[var(--accent-bright)]">
            Read <ArrowRight class="h-3 w-3 transition-transform group-hover:translate-x-0.5" />
          </span>
        </div>
      </NuxtLink>
    </div>
  </div>
</template>
