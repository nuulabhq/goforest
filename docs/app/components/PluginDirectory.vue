<script setup lang="ts">
import { Search } from 'lucide-vue-next'
import catalog from '~~/.cache/plugin-registry/index.json'

const query = ref('')
const matches = computed(() => {
  const words = query.value.trim().toLowerCase().split(/\s+/)
  return catalog.entries.filter(entry => {
    const text = [entry.id, entry.description, ...entry.features].join(' ').toLowerCase()
    return words.every(term => text.includes(term))
  })
})
</script>

<template>
  <section aria-label="Forest plugin directory" class="mb-9 space-y-3">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <h2 class="text-lg font-extrabold tracking-tight">Official examples</h2>
      <a class="text-sm font-bold text-[var(--accent-bright)] hover:underline" href="/plugins/index.json">Registry JSON</a>
    </div>
    <label class="flex items-center gap-2 rounded-xl border border-[var(--border)] bg-[var(--bg-elevated)] px-3 focus-within:border-[var(--accent-bright)]">
      <Search class="size-4 shrink-0 text-[var(--text-muted)]" aria-hidden="true" />
      <input v-model="query" type="search" aria-label="Search plugins" placeholder="Search by name or feature, such as GraphQL" class="min-w-0 flex-1 bg-transparent py-3 text-sm outline-none">
    </label>
    <p class="text-xs text-[var(--text-muted)]" role="status">{{ matches.length }} of {{ catalog.entries.length }} plugins</p>
    <article v-for="entry in matches" :key="entry.sha256" class="space-y-3 rounded-2xl border border-[var(--border)] bg-[var(--bg-elevated)] p-4 sm:p-5">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <h3 class="font-mono font-bold text-[var(--accent-bright)]">{{ entry.id }}</h3>
        <span class="font-mono text-xs text-[var(--text-muted)]">{{ entry.version }}</span>
      </div>
      <p class="text-sm leading-relaxed">{{ entry.description }}</p>
      <ul class="flex flex-wrap gap-1.5">
        <li v-for="feature in entry.features" :key="feature" class="rounded-full border border-[var(--border)] px-2 py-0.5 text-xs">{{ feature }}</li>
      </ul>
      <details class="text-sm">
        <summary class="cursor-pointer font-bold">Review source and install</summary>
        <p class="mt-2 leading-relaxed">Use Forest v0.8.0 or later. Inspect the proposed changes before installing.</p>
        <pre class="my-3 overflow-auto rounded-lg border border-[var(--border)] p-3 text-xs leading-6" tabindex="0">forest plugin scan {{ entry.id }}@{{ entry.version }} --strict
forest plugin inspect {{ entry.id }}@{{ entry.version }} --source
forest plugin add {{ entry.id }}@{{ entry.version }} --dry-run</pre>
        <a :href="'/plugins/' + entry.sha256 + '.json'" class="font-bold text-[var(--accent-bright)] hover:underline">View source bundle</a>
        <p class="mt-1 break-all font-mono text-xs text-[var(--text-muted)]">SHA-256 {{ entry.sha256 }}</p>
      </details>
    </article>
    <button v-if="!matches.length" type="button" class="font-bold text-[var(--accent-bright)]" @click="query = ''">Clear search</button>
  </section>
</template>
