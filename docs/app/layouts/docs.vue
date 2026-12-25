<script setup lang="ts">
import { PanelLeft, X } from 'lucide-vue-next'
const { data } = await useGuideCatalog()
const sections = computed(() => data.value?.sections ?? [])
const { root, button, open, dismiss } = useDocsMenu()

function closeOnLink(event: MouseEvent) {
  if (event.target instanceof Element && event.target.closest('a')) open.value = false
}
</script>

<template>
  <div class="min-h-screen bg-[var(--bg)] text-[var(--text)] transition-colors duration-300">
    <SiteHeader />

    <div class="sticky top-16 z-30 flex h-13 items-center gap-3 border-b border-[var(--border)] bg-[var(--bg)] px-3 min-[375px]:px-4 sm:px-6 lg:hidden">
      <div ref="root" class="shrink-0" @keydown.esc.stop="dismiss">
        <button
          ref="button"
          type="button"
          aria-controls="trail-menu"
          :aria-expanded="open"
          class="flex h-10 cursor-pointer items-center gap-2 rounded-xl border border-[var(--border)] bg-[var(--bg-elevated)] px-2.5 text-xs font-semibold text-[var(--text)]"
          @click="open = !open"
        >
          <X v-if="open" class="size-4 text-[var(--accent-bright)]" />
          <PanelLeft v-else class="size-4 text-[var(--accent-bright)]" />
          Browse trails
        </button>
        <div
          v-if="open"
          id="trail-menu"
          class="absolute inset-x-0 top-full max-h-[calc(100dvh-8rem)] overflow-y-auto overscroll-contain rounded-b-2xl border-b border-[var(--border)] bg-[var(--bg-elevated)] p-4 shadow-xl"
          @click="closeOnLink"
        >
          <DocsSidebar :sections="sections" />
        </div>
      </div>
      <!-- The current guide moves its outline into this bar on small screens. -->
      <div id="mobile-outline" class="min-w-0 flex-1" />
    </div>

    <div class="mx-auto grid max-w-[90rem] grid-cols-1 gap-8 px-4 py-8 sm:px-6 lg:grid-cols-[clamp(12rem,17vw,14rem)_minmax(0,1fr)] lg:gap-x-5 xl:gap-x-8">
      <div class="hidden lg:col-start-1 lg:row-start-2 lg:block">
        <div class="sticky top-22 max-h-[calc(100dvh-7rem)] overflow-y-auto pr-2">
          <DocsSidebar :sections="sections" />
        </div>
      </div>

      <main class="contents">
        <slot />
      </main>
    </div>
  </div>
</template>
