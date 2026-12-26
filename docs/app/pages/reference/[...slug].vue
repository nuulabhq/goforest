<script setup lang="ts">
import { sourceLink, type Release, type PackagePage, type TestUse } from '~~/shared/manual'
import { usage } from '~~/shared/usage'
import CopyButton from '~/lib/playgrounds/CopyButton.vue'

const { version, label, prefix } = useRelease()
const route = useRoute()
const list = ref<HTMLElement>()
const outline = ref<HTMLElement>()
const active = ref('')
const key = computed(() => [route.params.slug].flat().join('/'))
const { data: pkg, error } = await useFetch<PackagePage>(() => '/api/reference/' + key.value, { query: { version } })
if (error.value || !pkg.value) throw createError({ statusCode: 404, statusMessage: 'Package unavailable in this release' })
useHead(() => ({ title: key.value + ' package · ' + version.value }))
const notes = computed(() => prefix.value ? undefined : usage[key.value])
const { data: versions } = await useFetch<Release[]>('/api/versions')
const release = computed(() => versions.value?.find(r => r.version === version.value))
const source = (path: string) => sourceLink(release.value, path)
const test = computed(() => 'go test -count=1 ' + (key.value === 'forest' ? '.' : './' + key.value))
function runExample(use: TestUse) {
  return 'go test -count=1 ' + use.pkg + " -run '^" + use.test + "$'"
}
const filter = ref('')
const matches = computed(() => {
  const term = filter.value.trim().toLowerCase()
  return pkg.value?.symbols.filter(s => (s.kind + ' ' + s.id).toLowerCase().includes(term))
})

// Several packages have hundreds of declarations. Keep the index near the
// declaration that is being read without moving the article itself.
onMounted(() => {
  let frame = 0
  function track() {
    frame = 0
    const children = list.value?.children
    const panel = outline.value
    if (!children?.length || !panel) return
    let lo = 0, hi = children.length
    const line = (parseFloat(getComputedStyle(children[0]!).scrollMarginTop) || 80) + 8
    while (lo < hi) {
      const mid = (lo + hi) >>> 1
      if (children[mid]!.getBoundingClientRect().top <= line) lo = mid + 1
      else hi = mid
    }
    const index = Math.max(0, lo - 1)
    const section = children[index]!
    if (active.value === section.id) return
    active.value = section.id
    const item = panel.children[index]
    if (!item || !panel.clientHeight) return
    const box = panel.getBoundingClientRect()
    const link = item.getBoundingClientRect()
    if (link.top < box.top || link.bottom > box.bottom) panel.scrollTop += link.top - box.top - box.height / 2
  }
  function schedule() {
    if (!frame) frame = requestAnimationFrame(track)
  }
  const resize = new ResizeObserver(schedule)
  if (list.value) resize.observe(list.value)
  window.addEventListener('scroll', schedule, { passive: true })
  onBeforeUnmount(() => {
    resize.disconnect()
    cancelAnimationFrame(frame)
    window.removeEventListener('scroll', schedule)
  })
})
</script>
<template>
  <article v-if="pkg" class="manual">
    <ArchiveNotice :checkout-only="pkg.meta.checkoutOnly" />
    <NuxtLink class="eyebrow" :to="prefix + '/reference'">← Go API reference · {{ label }}</NuxtLink>
    <h1>{{ key }}</h1>
    <div class="my-3 flex flex-wrap items-center gap-3">
      <code>import "{{ pkg.meta.path }}"</code>
      <CopyButton :text="'import &quot;' + pkg.meta.path + '&quot;'" label="Copy import" />
    </div>
    <p v-if="pkg.doc" class="max-w-prose whitespace-pre-line">{{ pkg.doc }}</p>
    <div v-if="notes" class="panel my-6 grid gap-3">
      <p><strong>Defaults and setup</strong> · {{ notes.defaults }}</p>
      <p><strong>Failure modes</strong> · {{ notes.errors }}</p>
      <div class="flex flex-wrap gap-4">
        <NuxtLink :to="'/docs/' + notes.guide">Read the guide →</NuxtLink>
        <NuxtLink v-if="notes.example" :to="'/examples/' + notes.example">Run {{ notes.example }} →</NuxtLink>
      </div>
    </div>
    <details v-if="pkg.tests.length" class="my-6">
      <summary>Run package tests ({{ pkg.tests.length }})</summary>
      <p>From the repository root at {{ label }}</p>
      <div class="flex flex-wrap items-center gap-3 py-3">
        <code>{{ test }}</code>
        <CopyButton :text="test" label="Copy command" />
      </div>
      <ul class="max-h-60 overflow-y-auto">
        <li v-for="t in pkg.tests" :key="t.source"><a v-if="source(t.source)" :href="source(t.source)">{{ t.name }} ↗</a><span v-else>{{ t.name }} · {{ t.source }}</span></li>
      </ul>
    </details>
    <div class="reference-grid">
      <nav aria-label="Declarations" class="declarations">
        <input v-model="filter" type="search" aria-label="Filter symbols" :placeholder="'Find in ' + pkg.meta.count + ' declarations'">
        <select aria-label="Jump to declaration" class="w-full lg:hidden" :value="active ? '#' + active : ''" @change="navigateTo({ hash: ($event.target as HTMLSelectElement).value })">
          <option value="">Jump to declaration</option>
          <option v-for="s in matches" :key="s.id" :value="'#' + s.id">{{ s.id }}</option>
        </select>
        <ul ref="outline" class="hidden overflow-y-auto text-xs lg:block">
          <li v-for="s in matches" :key="s.id">
            <a :href="'#' + s.id" class="block py-1 font-mono" :aria-current="active === s.id ? 'location' : undefined">{{ s.id }}</a>
          </li>
        </ul>
      </nav>
      <div ref="list" class="min-w-0">
        <p v-if="!matches?.length">No declarations match that filter.</p>
        <section v-for="s in matches" :id="s.id" :key="s.id" class="symbol">
          <div class="flex flex-wrap items-baseline justify-between gap-x-3">
            <h2><a :href="'#' + s.id"><small>{{ s.kind }}</small> {{ s.id }}</a></h2>
            <a v-if="source(s.source)" :href="source(s.source)" class="text-xs">View source ↗</a>
            <span v-else class="text-xs">Local · {{ s.source }}</span>
          </div>
          <strong v-if="s.checkoutOnly && !pkg.meta.checkoutOnly" class="text-xs">Source checkout required</strong>
          <pre tabindex="0"><code>{{ s.code }}</code></pre>
          <p v-if="s.doc" class="whitespace-pre-line">{{ s.doc }}</p>
          <details v-if="s.use" class="mt-3">
            <summary class="text-sm">See a tested call</summary>
            <pre tabindex="0"><code>{{ s.use.code }}</code></pre>
            <p>From <a v-if="source(s.use.source)" :href="source(s.use.source)">{{ s.use.test }} ↗</a><span v-else>{{ s.use.test }} · {{ s.use.source }}</span>. Run from the repository root at {{ label }}.</p>
            <div class="mt-2 flex flex-wrap items-center gap-3 text-sm">
              <code>{{ runExample(s.use) }}</code>
              <CopyButton :text="runExample(s.use)" label="Copy test" />
            </div>
          </details>
        </section>
      </div>
    </div>
  </article>
</template>
<style scoped>
.reference-grid { display:grid; gap:1rem; margin-top:1.5rem }
.declarations { position:sticky; top:4rem; background:var(--bg); padding:.65rem 0; display:flex; gap:.6rem; flex-direction:column; align-self:start; min-width:0 }
.declarations a { padding-inline:.4rem; border-radius:.4rem }
.declarations a[aria-current] { background:var(--accent-soft); color:var(--text); text-decoration:underline }
.symbol > pre { white-space:pre-wrap; overflow-wrap:anywhere }
.symbol { border-top:1px solid var(--border); padding:1.25rem 0; scroll-margin-top:12rem }
.symbol:target { border-color:var(--accent-bright) }
.symbol small { color:var(--text-muted); font:500 .85rem monospace }
@media(min-width:1024px) {
 .reference-grid { grid-template-columns:16rem minmax(0,1fr); gap:2rem }
 .declarations { max-height:calc(100dvh - 5rem) }
 .symbol { scroll-margin-top:5rem }
}
</style>
