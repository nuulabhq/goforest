<script setup lang="ts">
import { PanelLeft } from 'lucide-vue-next'
import type { SidebarSection } from '~/components/DocsSidebar.vue'

const { data } = await useFetch<{ sections: SidebarSection[] }>('/api/docs')
const sections = computed(() => data.value?.sections ?? [])
const drawerOpen = ref(false)

const route = useRoute()
watch(
  () => route.path,
  () => {
    drawerOpen.value = false
  },
)
</script>

<template>
  <div class="min-h-screen bg-[var(--bg)] text-[var(--text)] transition-colors duration-300">
    <SiteHeader />

    <!-- Mobile Sidebar Toggle Bar -->
    <div class="sticky top-16 z-30 flex items-center justify-between border-b border-[var(--border)] bg-[var(--bg)]/95 px-4 py-2 backdrop-blur lg:hidden">
      <button
        type="button"
        class="inline-flex cursor-pointer items-center gap-2 rounded-lg border border-[var(--border)] bg-[var(--bg-elevated)] px-3 py-1.5 text-xs font-semibold text-[var(--text)]"
        @click="drawerOpen = !drawerOpen"
      >
        <PanelLeft class="h-4 w-4 text-[var(--accent-bright)]" />
        {{ drawerOpen ? 'Hide Trail Map' : 'Browse 16 Trails' }}
      </button>
    </div>

    <!-- Mobile Drawer -->
    <div v-if="drawerOpen" class="border-b border-[var(--border)] bg-[var(--bg-elevated)] p-4 lg:hidden">
      <DocsSidebar :sections="sections" />
    </div>

    <div class="mx-auto grid max-w-7xl grid-cols-1 gap-8 px-4 py-8 sm:px-6 lg:grid-cols-[260px_minmax(0,1fr)]">
      <div class="hidden lg:block">
        <div class="sticky top-24 max-h-[calc(100vh-7rem)] overflow-y-auto pr-2">
          <DocsSidebar :sections="sections" />
        </div>
      </div>

      <main class="min-w-0">
        <slot />
      </main>
    </div>
  </div>
</template>
