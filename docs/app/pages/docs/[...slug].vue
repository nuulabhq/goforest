<script setup lang="ts">
import { ArrowLeft, ArrowRight } from 'lucide-vue-next'
import type { TocHeading } from '~/components/DocsToc.vue'
import type { SidebarDocMeta } from '~/components/DocsSidebar.vue'

interface DocResponse extends SidebarDocMeta {
  html: string
  markdown: string
  headings: TocHeading[]
  prev: SidebarDocMeta | null
  next: SidebarDocMeta | null
}

definePageMeta({ layout: 'docs' })

const route = useRoute()
const { isNight } = useForestTheme()

const slug = computed(() => {
  const param = route.params.slug
  return Array.isArray(param) ? param.join('/') : String(param || 'getting-started')
})

const { data: doc, error } = await useFetch<DocResponse>(() => `/api/docs/${slug.value}`)

if (error.value) {
  throw createError({ statusCode: 404, statusMessage: `Trail "${slug.value}" not found` })
}

useHead(() => ({
  title: doc.value ? `${doc.value.shortTitle} — Forest Docs` : 'Forest Docs',
  meta: doc.value ? [{ name: 'description', content: doc.value.description }] : [],
}))

const proseRef = ref<HTMLElement | null>(null)

function handleProseClick(e: MouseEvent) {
  const target = (e.target as HTMLElement | null)?.closest('.copy-code-btn') as HTMLButtonElement | null
  if (!target) return
  const encoded = target.dataset.code
  if (!encoded) return
  try {
    const decoded = new TextDecoder().decode(Uint8Array.from(atob(encoded), (c) => c.charCodeAt(0)))
    navigator.clipboard.writeText(decoded)
    const prev = target.textContent
    target.textContent = 'Copied!'
    setTimeout(() => {
      target.textContent = prev || 'Copy'
    }, 1400)
  } catch {
    // ignore
  }
}

async function renderMermaidBlocks() {
  if (!import.meta.client || !proseRef.value) return
  const blocks = proseRef.value.querySelectorAll<HTMLElement>('.mermaid-block[data-mermaid]')
  if (!blocks.length) return

  const mermaidMod = await import('mermaid')
  const mermaid = mermaidMod.default
  mermaid.initialize({
    startOnLoad: false,
    theme: isNight.value ? 'dark' : 'default',
    securityLevel: 'loose',
  })

  let idx = 0
  for (const el of blocks) {
    const b64 = el.dataset.mermaid
    if (!b64) continue
    try {
      const code = new TextDecoder().decode(Uint8Array.from(atob(b64), (c) => c.charCodeAt(0)))
      const { svg } = await mermaid.render(`forest-mermaid-${Date.now()}-${idx++}`, code)
      el.innerHTML = svg
    } catch {
      el.textContent = 'Diagram preview unavailable'
    }
  }
}

onMounted(renderMermaidBlocks)
watch([() => doc.value?.slug, isNight], () => nextTick(renderMermaidBlocks))
</script>

<template>
  <div v-if="doc" class="grid grid-cols-1 gap-10 xl:grid-cols-[minmax(0,1fr)_230px]">
    <!-- Main Article -->
    <article class="min-w-0">
      <TrailSignpost
        :trail="doc.trail"
        :landmark="doc.landmark"
        :landmark-id="doc.landmarkId"
        :section="doc.section"
        :title="doc.title"
        :description="doc.description"
        :reading-minutes="doc.readingMinutes"
      />

      <div ref="proseRef" class="forest-prose" @click="handleProseClick" v-html="doc.html" />

      <!-- Prev / Next Trail Cards -->
      <div class="mt-12 grid gap-4 border-t border-[var(--border)] pt-8 sm:grid-cols-2">
        <NuxtLink
          v-if="doc.prev"
          :to="`/docs/${doc.prev.slug}`"
          class="group flex items-center gap-3 rounded-2xl border border-[var(--border)] bg-[var(--bg-elevated)] p-4 transition hover:border-[var(--accent-bright)]"
        >
          <ArrowLeft class="h-4 w-4 shrink-0 text-[var(--text-muted)] transition-transform group-hover:-translate-x-0.5 group-hover:text-[var(--accent-bright)]" />
          <div class="min-w-0">
            <div class="font-mono text-[10px] uppercase tracking-wider text-[var(--text-muted)]">
              Previous · {{ doc.prev.trail }}
            </div>
            <div class="truncate text-sm font-bold text-[var(--text)]">{{ doc.prev.shortTitle }}</div>
          </div>
        </NuxtLink>
        <div v-else />

        <NuxtLink
          v-if="doc.next"
          :to="`/docs/${doc.next.slug}`"
          class="group flex items-center justify-end gap-3 rounded-2xl border border-[var(--border)] bg-[var(--bg-elevated)] p-4 text-right transition hover:border-[var(--accent-bright)]"
        >
          <div class="min-w-0">
            <div class="font-mono text-[10px] uppercase tracking-wider text-[var(--text-muted)]">
              Next · {{ doc.next.trail }}
            </div>
            <div class="truncate text-sm font-bold text-[var(--text)]">{{ doc.next.shortTitle }}</div>
          </div>
          <ArrowRight class="h-4 w-4 shrink-0 text-[var(--text-muted)] transition-transform group-hover:translate-x-0.5 group-hover:text-[var(--accent-bright)]" />
        </NuxtLink>
      </div>
    </article>

    <!-- Right-side Scroll-Spy TOC -->
    <div class="hidden xl:block">
      <div class="sticky top-24 max-h-[calc(100vh-7rem)] overflow-y-auto">
        <DocsToc :headings="doc.headings" :markdown="doc.markdown" />
      </div>
    </div>
  </div>
</template>
