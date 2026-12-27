<script setup lang="ts">
import { ArrowUpLeft, ChevronDown } from 'lucide-vue-next'
import type { SidebarDocMeta } from './DocsSidebar.vue'

const props = defineProps<{ page: SidebarDocMeta }>()
const { prefix } = useRelease()
const { data } = await useGuideCatalog()
const pages = computed(() => data.value?.sections.flatMap(section => section.items) ?? [])
const parent = computed(() => pages.value.find(p => p.slug === props.page.parentSlug))
const groups = computed(() => groupChapters(pages.value.filter(p => p.parentSlug === props.page.slug)))

// Use the existing shortcuts for long directories. Filter by the selected
// release so an archived guide can never link to an unavailable chapter.
const tasks: Record<string, Record<string, string>> = {
  sdks: { 'universal-sdk': 'Connect a web app', 'native-sdks': 'Connect a mobile app', 'identity-providers': 'Sign in a user', 'shared-sessions': 'Share sessions' },
  'ai-workflows-mcp': { 'generate-text': 'Generate text', agents: 'Build an agent', workflows: 'Run a workflow', 'mcp-server': 'Build an MCP server' },
  'orm-data': { crud: 'Read and write rows', joins: 'Join two tables', migrations: 'Change a schema' },
  'batteries-ecosystem': { configuration: 'Load settings', cache: 'Refresh a cached view', 'mail-notifications': 'Send a notice', plugins: 'Build a plugin', 'plugin-registry': 'Browse plugins' },
  'http-controllers': { routing: 'Add a route', validation: 'Validate a request', openapi: 'Document an endpoint' },
  'reliability-standalone': { 'standalone-jobs': 'Run a job', retries: 'Limit retries', 'outbox-inbox': 'Deliver an event' },
}
const shortcuts = computed(() => Object.entries(tasks[props.page.slug] ?? {})
  .filter(([slug]) => pages.value.some(p => p.slug === props.page.slug + '/' + slug)))
const collapsible = computed(() => groups.value.length > 1 || (props.page.chapterCount ?? 0) > 5)
</script>

<template>
  <nav v-if="parent" aria-label="Chapter location" class="mb-6 flex flex-wrap items-center gap-x-3 gap-y-2 border-b border-[var(--border)] pb-4 text-xs">
    <NuxtLink :to="prefix + '/docs/' + parent.slug" class="inline-flex items-center gap-1 font-bold text-[var(--accent-bright)] hover:underline">
      <ArrowUpLeft class="size-4" /> {{ parent.shortTitle }}
    </NuxtLink>
    <span v-if="page.chapterGroup !== parent.shortTitle">{{ page.chapterGroup }}</span>
    <span class="ml-auto text-[var(--text-muted)]">Chapter {{ page.chapterNumber }} of {{ parent.chapterCount }}</span>
  </nav>
  <nav v-else-if="groups.length" aria-label="Guide chapters" class="mb-8 rounded-2xl border border-[var(--border)] bg-[var(--bg-elevated)] p-4 sm:p-5">
    <div class="mb-3 flex items-center justify-between gap-2">
      <h2 class="text-lg font-extrabold tracking-tight">In this guide</h2>
      <span class="text-xs font-semibold text-[var(--text-muted)]">{{ page.chapterCount }} chapters</span>
    </div>
    <div v-if="shortcuts.length" class="mb-4 flex flex-wrap gap-2 text-xs font-semibold">
      <NuxtLink v-for="[slug, title] in shortcuts"
        :key="slug" :to="prefix + '/docs/' + page.slug + '/' + slug"
        class="rounded-full bg-[var(--accent-soft)] px-3 py-2 text-[var(--accent-bright)] hover:underline">{{ title }} →</NuxtLink>
    </div>
    <component :is="collapsible ? 'details' : 'div'" v-for="(group, i) in groups" :key="group.name" :open="groups.length > 1 && i === 0"
      class="group border-t border-[var(--border)]">
      <summary v-if="collapsible" class="flex cursor-pointer list-none items-center gap-2 py-3 text-sm font-bold">
        {{ groups.length === 1 ? "Browse all chapters" : group.name }}
        <span class="ml-auto font-mono text-xs font-normal text-[var(--text-muted)]">{{ group.pages.length }}</span>
        <ChevronDown class="size-4 text-[var(--accent-bright)] transition-transform group-open:rotate-180" />
      </summary>
      <ol class="divide-y divide-[var(--border)]">
        <li v-for="chapter in group.pages" :key="chapter.slug">
          <NuxtLink :to="prefix + '/docs/' + chapter.slug" no-prefetch class="flex items-baseline gap-3 rounded-lg py-3 hover:bg-[var(--bg-subtle)]">
            <span class="font-mono text-[11px] text-[var(--text-muted)]">{{ String(chapter.chapterNumber).padStart(2, '0') }}</span>
            <span class="flex-1">
              <span class="text-sm font-bold text-[var(--accent-bright)]">{{ chapter.shortTitle }} →</span>
              <span v-if="chapter.checkoutOnly && !page.checkoutOnly" class="ml-2 text-xs font-bold">Source checkout required</span>
              <span class="mt-1 block text-xs leading-5 text-[var(--text-muted)]">{{ chapter.description }}</span>
            </span>
            <span class="hidden font-mono text-[11px] text-[var(--text-muted)] sm:block">{{ chapter.readingMinutes }} min</span>
          </NuxtLink>
        </li>
      </ol>
    </component>
  </nav>
</template>
