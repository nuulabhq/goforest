<script setup lang="ts">
import { guideStop } from '~/lib/scenes'
import { ChevronRight } from 'lucide-vue-next'

export interface SidebarDocMeta {
  checkoutOnly?: boolean
  file: string
  slug: string
  title: string
  shortTitle: string
  section: string
  trail: string
  landmark: string
  landmarkId: string
  description: string
  readingMinutes: number
  chapterNumber?: number
  chapterGroup?: string
  chapterCount?: number
  parentSlug?: string
}

export interface SidebarSection {
  title: string
  items: SidebarDocMeta[]
}

const props = defineProps<{ sections: SidebarSection[] }>()
const route = useRoute()
const { prefix } = useRelease()
const filter = ref('')
const current = computed(() => route.path.slice(prefix.value.length + '/docs/'.length).replace(/\/$/, ''))
const expanded = ref<Record<string, boolean>>({})
const sidebar = ref<HTMLElement>()
const id = useId()

const filteredSections = computed(() => {
  const terms = filter.value.toLowerCase().split(/\s+/).filter(Boolean)
  return props.sections.map(section => {
    const items = section.items.filter(page => !page.parentSlug).flatMap(parent => {
      const label = [parent.title, parent.shortTitle, parent.trail, parent.landmark, guideStop(parent)?.label, parent.section, parent.description].join(' ').toLowerCase()
      const chapters = section.items.filter(page => page.parentSlug === parent.slug)
      const matches = chapters.filter(page => {
        const title = [page.title, page.chapterGroup, page.slug.split('/').at(-1), page.description].join(' ').toLowerCase()
        return terms.some(term => title.includes(term)) && terms.every(term => label.includes(term) || title.includes(term))
      })
      if (!matches.length && !terms.every(term => label.includes(term))) return []
      return [{ ...parent, groups: groupChapters(matches.length ? matches : chapters) }]
    })
    return { title: section.title, items }
  }).filter(section => section.items.length)
})

function revealCurrent() {
  const container = sidebar.value?.parentElement
  const active = sidebar.value?.querySelector('[aria-current="page"]')
  if (!container || !active) return
  const box = container.getBoundingClientRect()
  const target = active.getBoundingClientRect()
  if (target.top < box.top + 58 || target.bottom > box.bottom) {
    container.scrollTop += target.top - box.top - box.height / 3
  }
}
watch(current, slug => {
  filter.value = ''
  expanded.value = { [slug.split('/')[0]!]: true }
  nextTick(revealCurrent)
}, { immediate: true })
onMounted(revealCurrent)
watch(filter, value => {
  if (!value) nextTick(revealCurrent)
  else if (sidebar.value?.parentElement) sidebar.value.parentElement.scrollTop = 0
})
</script>

<template>
  <aside ref="sidebar" class="space-y-4">
    <div class="sticky -top-4 z-10 bg-[var(--bg-elevated)] pb-2 pt-4 lg:top-0 lg:bg-[var(--bg)] lg:pt-0">
      <input v-model="filter" type="search" aria-label="Filter guides and chapters" placeholder="Filter guides…"
        class="w-full rounded-xl border border-[var(--border)] bg-[var(--bg-elevated)] px-3 py-2 text-xs text-[var(--text)] placeholder:text-[var(--text-muted)] focus:border-[var(--accent)] focus:outline-none" />
    </div>
    <div class="flex flex-wrap gap-x-3 gap-y-2 px-2 text-xs font-bold text-[var(--accent-bright)]">
      <NuxtLink :to="prefix + '/reference'">API reference</NuxtLink>
      <NuxtLink v-if="!prefix" to="/examples">Examples</NuxtLink>
      <NuxtLink to="/versions">Versions</NuxtLink>
    </div>
    <nav aria-label="Documentation trails" class="space-y-5">
      <p v-if="!filteredSections.length" role="status" class="px-2 text-xs">No matching chapters.</p>
      <div v-for="sec in filteredSections" :key="sec.title">
        <div class="mb-1.5 px-2 font-mono text-[10px] font-bold uppercase tracking-widest text-[var(--text-muted)]">
          {{ sec.title }}
        </div>
        <ul class="space-y-0.5">
          <li v-for="item in sec.items" :key="item.slug">
            <div class="flex items-center rounded-xl hover:bg-[var(--bg-subtle)]" :class="current === item.slug && 'bg-[var(--accent-soft)]'">
              <NuxtLink :to="prefix + '/docs/' + item.slug" :aria-current="current === item.slug ? 'page' : undefined"
                class="flex min-w-0 flex-1 items-center gap-2 px-2 py-2 text-xs font-semibold hover:text-[var(--accent-bright)]"
                :class="current === item.slug || current.startsWith(item.slug + '/') ? 'text-[var(--accent-bright)]' : 'text-[var(--text)]'">
                <LandmarkBadge :landmark="item.landmarkId" :stop="guideStop(item)" :size="22" />
                <span class="min-w-0">{{ item.shortTitle }}
                  <span v-if="item.checkoutOnly" class="block text-[10px] text-[var(--text-muted)]">Source checkout required</span>
                </span>
              </NuxtLink>
              <button v-if="item.groups.length && !filter.trim()" type="button" class="flex h-10 min-w-10 shrink-0 cursor-pointer items-center justify-center rounded-lg text-[var(--text-muted)] hover:text-[var(--accent-bright)]"
                :aria-label="item.shortTitle + ' chapters'" :aria-expanded="!!expanded[item.slug]" :aria-controls="id + item.slug"
                @click="expanded[item.slug] = !expanded[item.slug]">
                <span class="font-mono text-[10px]">{{ item.chapterCount }}</span>
                <ChevronRight class="size-4 transition-transform" :class="expanded[item.slug] && 'rotate-90'" />
              </button>
            </div>
            <div v-if="item.groups.length" :id="id + item.slug">
              <div v-if="expanded[item.slug] || filter.trim()" class="my-1 ml-4 border-l border-[var(--border-strong)] pl-2">
                <div v-for="group in item.groups" :key="group.name">
                  <div v-if="group.name !== item.shortTitle" class="px-2 pt-3 pb-1 text-[11px] font-bold">{{ group.name }}</div>
                  <NuxtLink v-for="page in group.pages" :key="page.slug" :to="prefix + '/docs/' + page.slug" no-prefetch
                    :aria-current="current === page.slug ? 'page' : undefined"
                    class="block rounded-lg px-2 py-2 text-xs leading-5 hover:text-[var(--accent-bright)] lg:py-1.5"
                    :class="current === page.slug ? 'bg-[var(--accent-soft)] font-bold text-[var(--accent-bright)]' : 'text-[var(--text-muted)]'">
                    {{ page.shortTitle }}
                    <span v-if="page.checkoutOnly && !item.checkoutOnly" class="block text-[10px]">Source checkout required</span>
                  </NuxtLink>
                </div>
              </div>
            </div>
          </li>
        </ul>
      </div>
    </nav>
  </aside>
</template>
