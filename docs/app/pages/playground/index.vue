<script setup lang="ts">
import { Flame } from 'lucide-vue-next'

useHead({
  title: 'Campfire Playgrounds — Forest',
  meta: [
    {
      name: 'description',
      content: 'Interactive Forest playgrounds: 21-Dialect ORM & Data Lake SQL Switcher, Resilience Circuit Breaker Simulator, AI Budget & MCP OAuth Tester, and CLI Scaffolder.',
    },
  ],
})

const route = useRoute()
const router = useRouter()

const tabs = [
  { id: 'orm', label: 'ORM & Data Lakes', landmark: 'lab-orm' },
  { id: 'resilience', label: 'Resilience & Idempotency', landmark: 'lab-resilience' },
  { id: 'ai', label: 'AI Budget & MCP OAuth', landmark: 'lab-ai' },
  { id: 'cli', label: 'CLI Scaffolder', landmark: 'lab-cli' },
] as const

type TabId = (typeof tabs)[number]['id']

const descriptions = {
  orm: 'Compare queries across 21 dialects, explore time travel, and scan files in a data lake.',
  resilience: 'Trigger failures and see how retries, circuit breakers, and idempotency protect your service.',
  ai: 'Estimate token costs, test approval decisions, and inspect MCP permissions.',
  cli: 'Choose your project settings and preview the files the Forest CLI will create.',
}

const guides = {
  orm: '/docs/orm-data#dialects-amp-engine-setup',
  resilience: '/docs/reliability-standalone#2-resilience-policies-resilience',
  ai: '/docs/ai-workflows-mcp#aimodulewithconfig-named-model-amp-embedder-registry-resilience-pricing-amp-budgets',
  cli: '/docs/cli-deployment#scaffolding-amp-live-reload',
}
const current = computed(() => tabs.find(tab => tab.id === route.query.tab) ?? tabs[0])
const activeTab = computed<TabId>(() => current.value.id)
function selectTab(id: TabId) {
  if (id !== activeTab.value) router.push({ query: { tab: id } })
}
</script>

<template>
  <div class="mx-auto max-w-7xl px-4 py-10 sm:px-6">
    <TrailBanner :landmark="current.landmark" class="mb-6">
      <div class="flex items-center gap-2 font-mono text-xs font-bold uppercase tracking-widest text-[var(--text-muted)]">
        <Flame class="h-4 w-4" aria-hidden="true" />
        Campfire playgrounds
      </div>
      <h1 class="mt-2 text-3xl font-extrabold tracking-tight text-[var(--text)] sm:text-4xl">
        {{ current.label }}
      </h1>
      <p class="mt-2 max-w-xl text-sm leading-relaxed text-[var(--text-muted)]">
        {{ descriptions[activeTab] }}
      </p>
    </TrailBanner>

    <!-- Tab Selector with Ranger Badges -->
    <div class="mb-6 grid grid-cols-2 gap-2.5 lg:grid-cols-4">
      <button
        v-for="tab in tabs"
        :key="tab.id"
        type="button"
        :aria-pressed="activeTab === tab.id"
        class="flex cursor-pointer items-center gap-3 rounded-2xl border p-3 text-left transition"
        :class="
          activeTab === tab.id
            ? 'border-[var(--accent-bright)] bg-[var(--accent-soft)] shadow-md'
            : 'border-[var(--border)] bg-[var(--bg-elevated)] hover:border-[var(--border-strong)]'
        "
        @click="selectTab(tab.id)"
      >
        <LandmarkBadge :landmark="tab.landmark" :size="40" />
        <span class="text-xs font-extrabold text-[var(--text)] sm:text-sm">{{ tab.label }}</span>
      </button>
    </div>

    <NuxtLink :to="guides[activeTab]" class="mb-4 inline-flex text-sm font-bold text-[var(--accent-bright)]">Read the matching guide →</NuxtLink>
    <div class="rounded-3xl border border-[var(--border)] bg-[var(--bg-elevated)] p-5 shadow-xl sm:p-7">
      <PlaygroundOrmLakes v-if="activeTab === 'orm'" />
      <PlaygroundResilience v-else-if="activeTab === 'resilience'" />
      <PlaygroundAiMcp v-else-if="activeTab === 'ai'" />
      <PlaygroundCli v-else />
    </div>
  </div>
</template>
