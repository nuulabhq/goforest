<script setup lang="ts">
import { Search, X, CornerDownLeft, Sparkles } from 'lucide-vue-next'

interface SearchHit {
  checkoutOnly?: boolean
  url: string
  slug: string
  title: string
  section: string
  trail: string
  landmark: string
  landmarkId: string
  heading?: string
  headingId?: string
  snippet: string
  score: number
}

const { isOpen, close } = useSearchModal()
const router = useRouter()
const { version, label } = useRelease()

const query = ref('')
const hits = ref<SearchHit[]>([])
const loading = ref(false)
const activeIndex = ref(0)
const inputEl = ref<HTMLInputElement | null>(null)

const quickPicks = ['prisma', 'iceberg', 'circuit breaker', 'passport', 'mcp', 'iter.Seq2', 'dataloader', 'outbox']

let lastRequest = 0
let timer: ReturnType<typeof setTimeout> | null = null

async function runSearch(q: string) {
  const request = ++lastRequest
  loading.value = true
  try {
    const res = await $fetch<{ hits: SearchHit[] }>('/api/search', { query: { q, version: version.value } })
    if (request !== lastRequest) return
    hits.value = res.hits
    activeIndex.value = 0
  } finally {
    if (request === lastRequest) loading.value = false
  }
}

watch(version, () => {
  if (timer) clearTimeout(timer)
  lastRequest++
  hits.value = []
  loading.value = false
  if (isOpen.value) runSearch(query.value)
})

watch(isOpen, (open) => {
  if (open) {
    nextTick(() => inputEl.value?.focus())
    runSearch(query.value)
  }
})

watch(query, (val) => {
  if (timer) clearTimeout(timer)
  timer = setTimeout(() => runSearch(val), 90)
})

function goTo(hit: SearchHit) {
  close()
  router.push(hit.url)
}

function onKeydown(e: KeyboardEvent) {
  if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
    e.preventDefault()
    isOpen.value = !isOpen.value
    return
  }
  if (!isOpen.value) return
  if (e.key === 'Escape') {
    close()
  } else if (e.key === 'ArrowDown') {
    e.preventDefault()
    activeIndex.value = Math.min(activeIndex.value + 1, Math.max(0, hits.value.length - 1))
  } else if (e.key === 'ArrowUp') {
    e.preventDefault()
    activeIndex.value = Math.max(activeIndex.value - 1, 0)
  } else if (e.key === 'Enter') {
    const picked = hits.value[activeIndex.value]
    if (picked) {
      e.preventDefault()
      goTo(picked)
    }
  }
}

onMounted(() => window.addEventListener('keydown', onKeydown))
onBeforeUnmount(() => window.removeEventListener('keydown', onKeydown))
</script>

<template>
  <Teleport to="body">
    <div
      v-if="isOpen"
      class="fixed inset-0 z-50 flex items-start justify-center bg-black/65 px-4 pt-[10vh] backdrop-blur-sm"
      @click.self="close"
    >
      <div
        class="w-full max-w-2xl overflow-hidden rounded-2xl border border-[var(--border-strong)] bg-[var(--bg-elevated)] shadow-2xl"
      >
        <!-- Search Input Bar -->
        <div class="flex items-center gap-3 border-b border-[var(--border)] px-4 py-3.5">
          <Search class="h-5 w-5 text-[var(--accent-bright)]" />
          <input
            ref="inputEl"
            v-model="query"
            type="text"
            placeholder="Find a guide, orm.Query or an example…"
            class="w-full bg-transparent text-sm text-[var(--text)] placeholder:text-[var(--text-muted)] focus:outline-none"
          />
          <button
            type="button"
            class="cursor-pointer rounded-lg p-1 text-[var(--text-muted)] hover:bg-[var(--bg-subtle)] hover:text-[var(--text)]"
            @click="close"
          >
            <X class="h-4 w-4" />
          </button>
        </div>

        <!-- Quick Synonym Chips -->
        <div class="flex flex-wrap items-center gap-1.5 border-b border-[var(--border)] bg-[var(--bg-subtle)]/50 px-4 py-2">
          <span class="inline-flex items-center gap-1 text-[11px] font-semibold text-[var(--text-muted)]">
            <Sparkles class="h-3 w-3 text-[var(--gold)]" /> Try:
          </span>
          <button
            v-for="chip in quickPicks"
            :key="chip"
            type="button"
            class="cursor-pointer rounded-md border border-[var(--border)] bg-[var(--bg-elevated)] px-2 py-0.5 font-mono text-[11px] text-[var(--text-muted)] transition hover:border-[var(--accent)] hover:text-[var(--accent-bright)]"
            @click="query = chip"
          >
            {{ chip }}
          </button>
        </div>

        <!-- Results -->
        <div class="max-h-[55vh] overflow-y-auto p-2">
          <div v-if="loading && !hits.length" class="p-8 text-center text-sm text-[var(--text-muted)]">
            Searching the Forest trails…
          </div>
          <div v-else-if="!hits.length" class="p-8 text-center text-sm text-[var(--text-muted)]">
            No matching trails for "{{ query }}". Try <span class="font-mono text-[var(--accent-bright)]">orm</span>,
            <span class="font-mono text-[var(--accent-bright)]">snowflake</span>, or
            <span class="font-mono text-[var(--accent-bright)]">passport</span>.
          </div>

          <button
            v-for="(hit, idx) in hits"
            :key="hit.url"
            type="button"
            class="flex w-full cursor-pointer items-start gap-3 rounded-xl px-3 py-2.5 text-left transition"
            :class="
              idx === activeIndex
                ? 'bg-[var(--accent-soft)] ring-1 ring-[var(--border-strong)]'
                : 'hover:bg-[var(--bg-subtle)]'
            "
            @mouseenter="activeIndex = idx"
            @click="goTo(hit)"
          >
            <LandmarkBadge :landmark="hit.landmarkId" :size="36" class="mt-0.5" />
            <div class="min-w-0 flex-1">
              <div class="flex flex-wrap items-center gap-2">
                <span class="font-mono text-[10px] font-bold uppercase tracking-wider text-[var(--gold)]">
                  {{ hit.trail }}
                </span>
                <span class="text-sm font-bold text-[var(--text)]">{{ hit.title }}</span>
                <span v-if="hit.checkoutOnly" class="text-xs font-bold text-[var(--text-muted)]">Source checkout required</span>
                <span v-if="hit.heading" class="text-xs text-[var(--accent-bright)]">› {{ hit.heading }}</span>
              </div>
              <p class="mt-0.5 line-clamp-2 text-xs text-[var(--text-muted)]" v-html="hit.snippet" />
            </div>
            <CornerDownLeft v-if="idx === activeIndex" class="mt-2 h-4 w-4 shrink-0 text-[var(--accent-bright)]" />
          </button>
        </div>

        <!-- Footer Hints -->
        <div
          class="flex items-center justify-between border-t border-[var(--border)] bg-[var(--bg-subtle)]/40 px-4 py-2 text-[11px] text-[var(--text-muted)]"
        >
          <span>Guides · Go API {{ version === 'checkout' ? '· Examples' : '' }} · {{ label }}</span>
          <div class="hidden items-center gap-3 sm:flex">
            <span>↑↓ Navigate</span>
            <span>↵ Open</span>
            <span>ESC Close</span>
          </div>
        </div>
      </div>
    </div>
  </Teleport>
</template>
