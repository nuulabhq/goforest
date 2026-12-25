<script setup lang="ts">
import { sourceLink, type Release, type ExamplePage } from '~~/shared/manual'
import CopyButton from '~/lib/playgrounds/CopyButton.vue'
const route = useRoute()
const { label } = useRelease()
const name = computed(() => String(route.params.name))
const { data: app, error } = await useFetch<ExamplePage>(() => '/api/examples/' + name.value)
if (error.value || !app.value) throw createError({ statusCode: 404, statusMessage: 'Unknown example application' })
useHead(() => ({ title: app.value?.meta.title + ' example' }))
const selected = computed(() => app.value?.files.find(f => f.name === route.query.file)
  ?? app.value?.files.find(f => f.name === 'main.go') ?? app.value?.files[0])
const { data: versions } = await useFetch<Release[]>('/api/versions')
const source = (path: string) => sourceLink(versions.value?.[0], path)
const fileSource = computed(() => source('examples/' + name.value + '/' + selected.value?.name))
const commands = computed(() => 'cd examples\ngo test -v -count=1 ./' + name.value + '\ngo run ./' + name.value)
</script>
<template>
  <article v-if="app && selected" class="manual">
    <NuxtLink to="/examples" class="eyebrow">← Example apps · {{ label }}</NuxtLink>
    <h1>{{ app.meta.title }}</h1>
    <p>{{ app.meta.description }}</p>
    <nav class="my-5 flex flex-wrap gap-2" aria-label="Imported Forest packages">
      <NuxtLink v-for="p in app.meta.packages" :key="p" class="pill" :to="'/reference/' + p">{{ p }}</NuxtLink>
    </nav>
    <div class="panel">
      <div class="flex flex-wrap items-center justify-between gap-3">
        <h2>Run from the repository root</h2>
        <CopyButton label="Copy commands" :text="commands" />
      </div>
      <p>Use the Forest Next checkout with Go 1.26 or later. Stop the service with Ctrl+C.</p>
      <pre><code>{{ commands }}</code></pre>
      <details>
        <summary>Test sources ({{ app.tests.length }})</summary>
        <ul><li v-for="t in app.tests" :key="t.source"><a v-if="source(t.source)" :href="source(t.source)">{{ t.name }} ↗</a><span v-else>{{ t.name }} · {{ t.source }}</span></li></ul>
      </details>
    </div>
    <div class="mt-7 flex flex-wrap items-center gap-3">
      <select class="min-w-0 max-w-full" aria-label="Go source file" :value="selected.name" @change="navigateTo({ query: { file: ($event.target as HTMLSelectElement).value } })">
        <option v-for="f in app.files" :key="f.name" :value="f.name">{{ f.name }}</option>
      </select>
      <CopyButton label="Copy file" :text="selected.code" />
      <a v-if="fileSource" :href="fileSource">View source ↗</a>
      <span v-else>Local file · {{ selected.name }}</span>
    </div>
    <pre :key="selected.name" class="max-h-[72vh]" tabindex="0"><code>{{ selected.code }}</code></pre>
  </article>
</template>
