<script setup lang="ts">
import type { PackageMeta } from '~~/shared/manual'
const { version, label, prefix } = useRelease()
const { data: packages, error } = await useFetch<PackageMeta[]>('/api/reference', { query: { version } })
if (error.value) throw createError({ statusCode: 404 })
useHead(() => ({ title: 'Go API reference · ' + version.value }))
const filter = ref('')
const results = computed(() => {
  const q = filter.value.toLowerCase().trim()
  return packages.value?.filter(p => (p.key + ' ' + p.summary).toLowerCase().includes(q))
})
const { open } = useSearchModal()
</script>
<template>
  <div class="manual">
    <TrailBanner landmark="library">
      <p class="eyebrow">Forest {{ label }} · {{ packages?.length }} packages</p>
      <h1>Go API reference</h1>
      <p>Look up a signature, follow a method to its source or run the package tests.</p>
    </TrailBanner>
    <ArchiveNotice />
    <div class="my-6 flex flex-wrap gap-3">
      <input v-model="filter" type="search" class="min-w-0 grow" aria-label="Filter packages" placeholder="Filter packages by name or description">
      <button class="pill" type="button" @click="open()">Find a symbol · ⌘K</button>
    </div>
    <div class="tiles">
      <NuxtLink v-for="p in results" :key="p.key" :to="prefix + '/reference/' + p.key" class="tile" no-prefetch>
        <h2 class="font-mono">{{ p.key }}</h2>
        <strong v-if="p.checkoutOnly" class="text-xs">Source checkout required</strong>
        <p>{{ p.summary || p.path }}</p>
        <span>{{ p.count }} declarations →</span>
      </NuxtLink>
    </div>
    <p v-if="!results?.length">No matching packages. Try a shorter name or search for a symbol.</p>
  </div>
</template>
