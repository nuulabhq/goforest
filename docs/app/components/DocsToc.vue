<script setup lang="ts">
import { Check, ChevronDown, Copy, FileText, ListTree, Sparkles } from 'lucide-vue-next'

export interface TocHeading {
  id: string
  text: string
  level: number
}

const props = defineProps<{
  headings: TocHeading[]
  markdown?: string
  revision: string
}>()

const { version } = useRelease()
const route = useRoute()
const contextQuery = computed(() => '?' + new URLSearchParams({ version: version.value, revision: props.revision }))

const sections = computed(() => [{ id: 'guide-start', text: 'Overview', level: 2 }, ...props.headings])
const activeId = ref('guide-start')
const current = computed(() => sections.value.find(h => h.id === activeId.value)?.text)
const { root, button, open, dismiss } = useDocsMenu()
const mobile = ref(false)
const panel = ref<HTMLElement>()
const copiedMd = ref(false)

async function copyMarkdown() {
  if (!props.markdown) return
  try {
    const header = '<!-- Forest ' + version.value + ' · ' + props.revision + ' · ' + location.origin + route.path + ' -->'
    await navigator.clipboard.writeText(header + '\n\n' + props.markdown)
    copiedMd.value = true
    setTimeout(() => (copiedMd.value = false), 1500)
  } catch {
    // Clipboard access may be disabled.
  }
}

// Scroll the list itself, without moving the article or the browser viewport.
function showActiveLink() {
  const list = panel.value
  const link = list?.querySelector('[aria-current]')
  if (!list || !link || !list.clientHeight) return
  const bounds = list.getBoundingClientRect()
  const item = link.getBoundingClientRect()
  if (item.top < bounds.top || item.bottom > bounds.bottom) {
    list.scrollTop += item.top - bounds.top - (bounds.height - item.height) / 2
  }
}

// Await v-show on mobile before measuring the expanded panel.
watch([open, activeId, mobile], () => nextTick(showActiveLink))

onMounted(() => {
  const desktop = matchMedia('(min-width: 64rem)')
  function setMode() {
    mobile.value = !desktop.matches
    open.value = false
  }
  setMode()
  desktop.addEventListener('change', setMode)

  let targets: HTMLElement[] = []
  let frame = 0
  function track() {
    frame = 0
    const first = targets[0]
    if (!first) return
    // Match the fragment offsets, including the sticky toolbar on phones.
    const top = parseFloat(getComputedStyle(first).scrollMarginTop) + 2
    const atEnd = window.scrollY + window.innerHeight >= document.documentElement.scrollHeight - 2
    if (atEnd) {
      // Two short sections can share the last viewport. Respect an explicit
      // link even when the browser cannot scroll its heading any higher.
      const linked = targets.find(el => el.id === location.hash.slice(1))
      activeId.value = linked && linked.getBoundingClientRect().top >= top - 3
        ? linked.id
        : targets[targets.length - 1]!.id
    } else {
      activeId.value = (targets.findLast(el => el.getBoundingClientRect().top <= top) || first).id
    }
  }
  function schedule() {
    if (!frame) frame = requestAnimationFrame(track)
  }
  const observer = new ResizeObserver(schedule)
  watch(sections, (items) => {
    observer.disconnect()
    targets = items.map(h => document.getElementById(h.id)).filter((el): el is HTMLElement => !!el)
    if (targets[0]) observer.observe(targets[0])
    schedule()
  }, { immediate: true, flush: 'post' })
  window.addEventListener('scroll', schedule, { passive: true })
  window.addEventListener('resize', schedule)
  window.addEventListener('hashchange', schedule)
  onBeforeUnmount(() => {
    desktop.removeEventListener('change', setMode)
    window.removeEventListener('scroll', schedule)
    window.removeEventListener('resize', schedule)
    window.removeEventListener('hashchange', schedule)
    observer.disconnect()
    cancelAnimationFrame(frame)
  })
})
</script>

<template>
  <Teleport to="#mobile-outline" :disabled="!mobile">
    <nav ref="root" aria-label="On this page" class="min-w-0 text-xs" @keydown.esc.stop="dismiss">
      <button
        v-if="mobile"
        ref="button"
        type="button"
        aria-controls="guide-outline"
        :aria-expanded="open"
        class="flex h-11 w-full cursor-pointer items-center justify-between gap-2 rounded-lg px-1 text-left"
        @click="open = !open"
      >
        <span class="min-w-0">
          <span class="block text-[10px] font-bold tracking-wider text-[var(--text-muted)] uppercase">On this page</span>
          <span class="block truncate text-[13px] font-semibold text-[var(--accent-bright)]">{{ current }}</span>
        </span>
        <ChevronDown class="size-4 shrink-0 text-[var(--accent-bright)]" :class="{ 'rotate-180': open }" />
      </button>
      <div v-else class="mb-3 flex items-center gap-2 text-sm font-bold">
        <ListTree class="size-4 text-[var(--accent-bright)]" />
        On this page
      </div>

      <div
        v-show="!mobile || open"
        id="guide-outline"
        ref="panel"
        class="overflow-y-auto max-lg:absolute max-lg:inset-x-0 max-lg:top-full max-lg:max-h-[min(72dvh,calc(100dvh-8rem))] max-lg:overscroll-contain max-lg:rounded-b-2xl max-lg:border-b max-lg:border-[var(--border)] max-lg:bg-[var(--bg-elevated)] max-lg:p-3 max-lg:shadow-xl lg:max-h-[calc(100dvh-9rem)] lg:pr-1"
      >
        <ul class="border-l border-[var(--border-strong)]">
          <li v-for="h in sections" :key="h.id">
            <a
              :href="'#' + h.id"
              tabindex="0"
              :aria-current="activeId === h.id ? 'location' : undefined"
              class="-ml-px flex min-h-11 items-center rounded-r-lg border-l-2 py-2 pr-2 text-sm leading-snug wrap-anywhere transition-colors hover:bg-[var(--bg-subtle)] hover:text-[var(--text)] focus-visible:outline-offset-[-2px] lg:min-h-0 lg:py-1.5 lg:text-[13px]"
              :class="[
                h.level === 3 ? 'pl-6' : 'pl-3',
                activeId === h.id
                  ? 'border-[var(--accent-bright)] bg-[var(--accent-soft)] font-semibold text-[var(--accent-bright)]'
                  : 'border-transparent text-[var(--text-muted)]',
              ]"
              @click="open = false"
            >
              {{ h.text }}
            </a>
          </li>
        </ul>

        <div class="mt-5 space-y-1.5 border-t border-[var(--border)] pt-4">
          <button
            v-if="markdown"
            type="button"
            class="flex w-full cursor-pointer items-center gap-2 rounded-xl border border-[var(--border)] bg-[var(--bg-elevated)] px-3 py-2 font-medium text-[var(--text-muted)] transition hover:border-[var(--accent)] hover:text-[var(--text)]"
            @click="copyMarkdown"
          >
            <Check v-if="copiedMd" class="size-3.5 text-emerald-400" />
            <Copy v-else class="size-3.5 text-[var(--accent-bright)]" />
            {{ copiedMd ? 'Copied Markdown!' : 'Copy Page Markdown' }}
          </button>
          <a
            :href="'/llms.txt' + contextQuery"
            target="_blank"
            class="flex w-full items-center gap-2 rounded-xl border border-[var(--border)] bg-[var(--bg-elevated)] px-3 py-2 font-medium text-[var(--text-muted)] transition hover:border-[var(--gold)] hover:text-[var(--text)]"
          >
            <Sparkles class="size-3.5 text-[var(--gold)]" />
            AI Context (/llms.txt)
          </a>
          <a
            :href="'/llms-full.txt' + contextQuery"
            target="_blank"
            class="flex w-full items-center gap-2 rounded-xl border border-[var(--border)] bg-[var(--bg-elevated)] px-3 py-2 font-medium text-[var(--text-muted)] transition hover:border-[var(--accent)] hover:text-[var(--text)]"
          >
            <FileText class="size-3.5 text-[var(--accent-bright)]" />
            Full Docs (/llms-full.txt)
          </a>
        </div>
      </div>
    </nav>
  </Teleport>
</template>
