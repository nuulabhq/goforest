<script setup lang="ts">
import type { Example } from '~~/shared/manual'
const { data: apps } = await useFetch<Example[]>('/api/examples')
useHead({ title: 'Runnable Go examples' })
const filter = ref('')
const matches = computed(() => apps.value?.filter(e =>
  [e.title, e.key, e.description, ...e.packages].join(' ').toLowerCase().includes(filter.value.trim().toLowerCase())
))
</script>
<template>
  <div class="manual">
    <TrailBanner landmark="market">
      <p class="eyebrow">{{ apps?.length }} tested applications</p>
      <h1>Example apps</h1>
      <p>Start with a working service. Read the implementation, inspect a test and run both locally.</p>
    </TrailBanner>
    <div class="my-6 flex flex-wrap items-center gap-4">
      <input v-model="filter" type="search" class="min-w-0 grow" placeholder="Search by app, task or package" aria-label="Search example apps">
      <NuxtLink to="/docs/examples">Setup and benchmarks →</NuxtLink>
    </div>
    <div class="tiles">
      <NuxtLink v-for="e in matches" :key="e.key" :to="'/examples/' + e.key" class="tile" no-prefetch>
        <h2>{{ e.title }}</h2>
        <p>{{ e.description }}</p>
        <span>{{ e.count }} {{ e.count === 1 ? 'test' : 'tests' }} · {{ e.key }} →</span>
      </NuxtLink>
    </div>
    <p v-if="!matches?.length">No matches. Try “ORM”, “chat” or “starter”.</p>
  </div>
</template>
