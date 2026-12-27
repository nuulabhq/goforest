<script setup lang="ts">
import { guideStop } from '~/lib/scenes'
import { currentGuideSlug } from '~~/shared/manual'
import { ArrowLeft, ArrowRight } from 'lucide-vue-next'
import type { TocHeading } from '~/components/DocsToc.vue'
import type { SidebarDocMeta } from '~/components/DocsSidebar.vue'

interface DocResponse extends SidebarDocMeta {
  revision: string
  html: string
  markdown: string
  headings: TocHeading[]
  prev: SidebarDocMeta | null
  next: SidebarDocMeta | null
}

definePageMeta({
  layout: 'docs',
  middleware(to) {
    if (to.params.version) return
    const slug = to.path.slice('/docs/'.length)
    const current = currentGuideSlug(slug)
    if (slug !== current) return navigateTo(
      { path: '/docs/' + current, query: to.query, hash: to.hash },
      { redirectCode: 301, replace: true },
    )
  },
})

const route = useRoute()
const { prefix, version } = useRelease()
const { isNight } = useForestTheme()

const slug = computed(() => {
  const param = route.params.slug
  return Array.isArray(param) ? param.join('/') : String(param || 'getting-started')
})

// Let readers finish the two introductory tutorials before their extensions.
const tutorial = computed(() => ['getting-started', 'learn'].includes(slug.value))
const { data: doc, error } = await useFetch<DocResponse>(() => `/api/docs/${slug.value}`, { query: { version } })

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
  <div v-if="doc" class="contents">
    <TrailSignpost
      :trail="doc.trail"
      :landmark="doc.landmark"
      :landmark-id="doc.landmarkId"
      :stop="guideStop(doc)"
      :section="doc.section"
      :title="doc.title"
      :description="doc.description"
      :reading-minutes="doc.readingMinutes"
    />

    <div class="grid min-w-0 grid-cols-1 lg:grid-cols-[minmax(0,1fr)_clamp(12rem,17vw,14rem)] lg:gap-x-5 xl:gap-x-8">
      <!-- Main Article -->
      <article id="guide-start" tabindex="-1" class="min-w-0">
        <ArchiveNotice :checkout-only="doc.checkoutOnly" />
        <GuideChapters v-if="!tutorial" :key="doc.slug" :page="doc" />
        <LazyPluginDirectory v-if="doc.slug === 'batteries-ecosystem/plugin-registry' && version === 'checkout'" />
        <div ref="proseRef" class="forest-prose" @click="handleProseClick" v-html="doc.html" />
        <GuideChapters v-if="tutorial" :key="doc.slug" :page="doc" />

        <!-- Prev / Next Trail Cards -->
        <div class="mt-12 grid grid-cols-1 gap-4 border-t border-[var(--border)] pt-8 sm:grid-cols-2">
          <NuxtLink
            v-if="doc.prev"
            :to="`${prefix}/docs/${doc.prev.slug}`"
            class="group flex items-center gap-3 rounded-2xl border border-[var(--border)] bg-[var(--bg-elevated)] p-4 transition hover:border-[var(--accent-bright)]"
          >
            <ArrowLeft class="h-4 w-4 shrink-0 text-[var(--text-muted)] transition-transform group-hover:-translate-x-0.5 group-hover:text-[var(--accent-bright)]" />
            <div class="min-w-0">
              <div class="font-mono text-[10px] uppercase tracking-wider text-[var(--text-muted)]">
                Previous · {{ doc.prev.trail }}
              </div>
              <div class="text-sm font-bold text-[var(--text)]">{{ doc.prev.shortTitle }}</div>
            </div>
          </NuxtLink>
          <div v-else />

          <NuxtLink
            v-if="doc.next"
            :to="`${prefix}/docs/${doc.next.slug}`"
            class="group flex items-center justify-end gap-3 rounded-2xl border border-[var(--border)] bg-[var(--bg-elevated)] p-4 text-right transition hover:border-[var(--accent-bright)]"
          >
            <div class="min-w-0">
              <div class="font-mono text-[10px] uppercase tracking-wider text-[var(--text-muted)]">
                Next · {{ doc.next.trail }}
              </div>
              <div class="text-sm font-bold text-[var(--text)]">{{ doc.next.shortTitle }}</div>
            </div>
            <ArrowRight class="h-4 w-4 shrink-0 text-[var(--text-muted)] transition-transform group-hover:translate-x-0.5 group-hover:text-[var(--accent-bright)]" />
          </NuxtLink>
        </div>
      </article>

      <div class="sticky top-22 hidden min-w-0 self-start lg:block">
        <DocsToc :headings="doc.headings" :markdown="doc.markdown" :revision="doc.revision" />
      </div>
    </div>
  </div>
</template>
