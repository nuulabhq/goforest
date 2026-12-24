<script setup lang="ts">
import { Sparkles } from 'lucide-vue-next'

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
  { id: 'orm', label: 'ORM & 21 Data Lakes', landmark: 'waterfall' },
  { id: 'resilience', label: 'Resilience & Idempotency', landmark: 'bridge' },
  { id: 'ai', label: 'AI Budget & MCP OAuth', landmark: 'watchtower' },
  { id: 'cli', label: 'CLI Scaffolder', landmark: 'cabin' },
] as const

type TabId = (typeof tabs)[number]['id']

const activeTab = ref<TabId>('orm')

watchEffect(() => {
  const q = route.query.tab
  if (typeof q === 'string' && tabs.some((t) => t.id === q)) {
    activeTab.value = q as TabId
  }
})

function selectTab(id: TabId) {
  activeTab.value = id
  router.replace({ query: { ...route.query, tab: id } })
}
</script>

<template>
  <div class="mx-auto max-w-7xl px-4 py-10 sm:px-6">
    <div class="mb-8 flex flex-col justify-between gap-4 sm:flex-row sm:items-end">
      <div>
        <span
          class="inline-flex items-center gap-1.5 rounded-full border border-[var(--border-strong)] bg-[var(--accent-soft)] px-3 py-1 font-mono text-[11px] font-bold uppercase tracking-wider text-[var(--accent-bright)]"
        >
          <Sparkles class="h-3.5 w-3.5" />
          Campfire Playgrounds
        </span>
        <h1 class="mt-3 text-3xl font-extrabold tracking-tight text-[var(--text)] sm:text-4xl">
          Test-Drive Forest in Your Browser
        </h1>
        <p class="mt-2 max-w-2xl text-sm text-[var(--text-muted)]">
          Compile real SQL/DDL across 21 databases &amp; lakehouses, trip live circuit breakers, calculate AI token budgets with HITL &amp; MCP OAuth scopes, and scaffold Go modules.
        </p>
      </div>
    </div>

    <!-- Tab Selector with Ranger Badges -->
    <div class="mb-6 grid grid-cols-2 gap-2.5 lg:grid-cols-4">
      <button
        v-for="tab in tabs"
        :key="tab.id"
        type="button"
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

    <!-- Active Playground Panel -->
    <div class="rounded-3xl border border-[var(--border)] bg-[var(--bg-elevated)] p-5 shadow-xl sm:p-7">
      <PlaygroundOrmLakes v-if="activeTab === 'orm'" />
      <PlaygroundResilience v-else-if="activeTab === 'resilience'" />
      <PlaygroundAiMcp v-else-if="activeTab === 'ai'" />
      <PlaygroundCli v-else />
    </div>
  </div>
</template>
