<script setup lang="ts">
import type { Release } from '~~/shared/manual'
import { releasePath } from '~~/shared/manual'

const emit = defineEmits<{ change: [] }>()
const route = useRoute()
const { latest, version, prefix, stable } = useRelease()
const { data: versions } = await useFetch<Release[]>('/api/versions')
async function choose(event: Event) {
  const select = event.target as HTMLSelectElement
  const next = versions.value?.find(r => r.version === select.value)
  select.value = version.value
  emit('change')
  if (!next) return navigateTo('/versions')
  const base = releasePath(next.version, latest)
  const path = route.path.slice(prefix.value.length)
  if (path.startsWith('/reference/')) {
    const packages = await $fetch('/api/reference', { query: { version: next.version } })
    if (packages.some(p => p.key === path.slice(11))) {
      if (!route.hash) return navigateTo(base + path)
      const pkg = await $fetch('/api' + path, { query: { version: next.version } }) as { symbols: { id: string }[] }
      const exists = pkg.symbols.some(s => s.id === route.hash.slice(1))
      return navigateTo(base + path + (exists ? route.hash : ''))
    }
    return navigateTo(base + '/reference')
  }
  if (path === '/reference') return navigateTo(base + path)
  if (!next.guides.includes(path.slice(6))) {
    const parent = path.split('/')[2]
    return navigateTo(base + (parent && next.guides.includes(parent) ? '/docs/' + parent : '/docs'))
  }
  if (!route.hash) return navigateTo(base + path)
  const guide = await $fetch('/api' + path, { query: { version: next.version } }) as { headings: { id: string }[] }
  return navigateTo(base + path + (guide.headings.some(h => h.id === route.hash.slice(1)) ? route.hash : ''))
}
</script>

<template>
  <select :value="version" aria-label="Documentation version" class="cursor-pointer rounded-full border border-emerald-200/20 bg-emerald-300/10 px-2 py-1 font-mono text-xs font-semibold text-emerald-200" @change="choose">
    <option v-for="r in versions" :key="r.version" :value="r.version">{{ r.version === latest ? 'Next' : r.version === stable ? r.version + ' · stable' : r.version }}</option>
    <option value="all">All releases</option>
  </select>
</template>
<style scoped>
option { background: #092c26; color: #fffbe9 }
</style>
