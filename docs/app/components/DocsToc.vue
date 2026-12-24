<script setup lang="ts">
import { Copy, Check, FileText, Sparkles } from 'lucide-vue-next'

export interface TocHeading {
  id: string
  text: string
  level: number
}

const props = defineProps<{
  headings: TocHeading[]
  markdown?: string
}>()

const activeId = ref('')
const copiedMd = ref(false)

async function copyMarkdown() {
  if (!props.markdown) return
  try {
    await navigator.clipboard.writeText(props.markdown)
    copiedMd.value = true
    setTimeout(() => (copiedMd.value = false), 1500)
  } catch {
    // ignore
  }
}

let observer: IntersectionObserver | null = null

function setupSpy() {
  if (!import.meta.client) return
  observer?.disconnect()
  const targets = props.headings
    .map((h) => document.getElementById(h.id))
    .filter((el): el is HTMLElement => Boolean(el))

  if (!targets[0]) return
  activeId.value = targets[0].id

  observer = new IntersectionObserver(
    (entries) => {
      for (const entry of entries) {
        if (entry.isIntersecting) {
          activeId.value = entry.target.id
        }
      }
    },
    { rootMargin: '-88px 0px -70% 0px', threshold: 0.1 },
  )
  for (const el of targets) observer.observe(el)
}

onMounted(setupSpy)
watch(
  () => props.headings,
  () => nextTick(setupSpy),
  { deep: true },
)
onBeforeUnmount(() => observer?.disconnect())
</script>

<template>
  <aside class="space-y-5 text-xs">
    <div>
      <div class="mb-2.5 font-mono text-[10px] font-bold uppercase tracking-widest text-[var(--text-muted)]">
        On This Trail
      </div>
      <ul class="space-y-1 border-l border-[var(--border)] pl-3">
        <li v-for="h in headings" :key="h.id" :class="h.level === 3 ? 'pl-3' : ''">
          <a
            :href="`#${h.id}`"
            class="block py-1 leading-snug transition-colors"
            :class="
              activeId === h.id
                ? 'font-bold text-[var(--accent-bright)]'
                : 'text-[var(--text-muted)] hover:text-[var(--text)]'
            "
          >
            {{ h.text }}
          </a>
        </li>
      </ul>
    </div>

    <!-- AI / Markdown Quick Utilities -->
    <div class="space-y-1.5 border-t border-[var(--border)] pt-4">
      <button
        v-if="markdown"
        type="button"
        class="flex w-full cursor-pointer items-center gap-2 rounded-xl border border-[var(--border)] bg-[var(--bg-elevated)] px-3 py-2 font-medium text-[var(--text-muted)] transition hover:border-[var(--accent)] hover:text-[var(--text)]"
        @click="copyMarkdown"
      >
        <Check v-if="copiedMd" class="h-3.5 w-3.5 text-emerald-400" />
        <Copy v-else class="h-3.5 w-3.5 text-[var(--accent-bright)]" />
        {{ copiedMd ? 'Copied Markdown!' : 'Copy Page Markdown' }}
      </button>

      <a
        href="/llms.txt"
        target="_blank"
        class="flex w-full items-center gap-2 rounded-xl border border-[var(--border)] bg-[var(--bg-elevated)] px-3 py-2 font-medium text-[var(--text-muted)] transition hover:border-[var(--gold)] hover:text-[var(--text)]"
      >
        <Sparkles class="h-3.5 w-3.5 text-[var(--gold)]" />
        AI Context (/llms.txt)
      </a>

      <a
        href="/llms-full.txt"
        target="_blank"
        class="flex w-full items-center gap-2 rounded-xl border border-[var(--border)] bg-[var(--bg-elevated)] px-3 py-2 font-medium text-[var(--text-muted)] transition hover:border-[var(--accent)] hover:text-[var(--text)]"
      >
        <FileText class="h-3.5 w-3.5 text-[var(--accent-bright)]" />
        Full Docs (/llms-full.txt)
      </a>
    </div>
  </aside>
</template>
