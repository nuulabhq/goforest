<script setup lang="ts">
export interface SidebarDocMeta {
  slug: string
  title: string
  shortTitle: string
  section: string
  trail: string
  landmark: string
  landmarkId: string
  description: string
  readingMinutes: number
}

export interface SidebarSection {
  title: string
  items: SidebarDocMeta[]
}

const props = defineProps<{
  sections: SidebarSection[]
}>()

const route = useRoute()
const filter = ref('')

const filteredSections = computed(() => {
  const q = filter.value.trim().toLowerCase()
  if (!q) return props.sections
  return props.sections
    .map((sec) => ({
      ...sec,
      items: sec.items.filter(
        (i) =>
          i.shortTitle.toLowerCase().includes(q) ||
          i.trail.toLowerCase().includes(q) ||
          i.landmark.toLowerCase().includes(q),
      ),
    }))
    .filter((sec) => sec.items.length > 0)
})

function isActive(slug: string) {
  return route.path === `/docs/${slug}`
}
</script>

<template>
  <aside class="space-y-4">
    <div>
      <input
        v-model="filter"
        type="text"
        placeholder="Filter 16 trails…"
        class="w-full rounded-xl border border-[var(--border)] bg-[var(--bg-elevated)] px-3 py-2 text-xs text-[var(--text)] placeholder:text-[var(--text-muted)] focus:border-[var(--accent)] focus:outline-none"
      />
    </div>

    <nav class="space-y-5">
      <div v-for="sec in filteredSections" :key="sec.title">
        <div class="mb-1.5 px-2 font-mono text-[10px] font-bold uppercase tracking-widest text-[var(--text-muted)]">
          {{ sec.title }}
        </div>
        <ul class="space-y-0.5">
          <li v-for="item in sec.items" :key="item.slug">
            <NuxtLink
              :to="`/docs/${item.slug}`"
              class="group flex items-center gap-2 rounded-xl px-2.5 py-2 text-xs transition"
              :class="
                isActive(item.slug)
                  ? 'bg-[var(--accent-soft)] font-bold text-[var(--accent-bright)] ring-1 ring-[var(--border-strong)]'
                  : 'font-medium text-[var(--text-muted)] hover:bg-[var(--bg-subtle)] hover:text-[var(--text)]'
              "
            >
              <LandmarkBadge :landmark="item.landmarkId" :size="22" />
              <span class="flex-1 truncate">{{ item.shortTitle }}</span>
              <span class="font-mono text-[9px] opacity-60">{{ item.trail.replace('TRAIL ', '') }}</span>
            </NuxtLink>
          </li>
        </ul>
      </div>
    </nav>
  </aside>
</template>
