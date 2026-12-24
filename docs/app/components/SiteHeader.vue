<script setup lang="ts">
import { Search, Sun, Moon, Github, Menu, X, Sparkles, Compass, BookOpen } from 'lucide-vue-next'

const route = useRoute()
const { isNight, toggleDayNight } = useForestTheme()
const { open: openSearch } = useSearchModal()
const mobileOpen = ref(false)

const navLinks = [
  { label: 'Docs', to: '/docs', icon: BookOpen },
  { label: 'Playgrounds', to: '/playground', icon: Sparkles },
  { label: 'Park Map', to: '/#park-explorer', icon: Compass },
]

function isActive(path: string) {
  if (path === '/docs') return route.path.startsWith('/docs')
  if (path === '/playground') return route.path.startsWith('/playground')
  return false
}
</script>

<template>
  <header
    class="sticky top-0 z-40 border-b border-[var(--border)] backdrop-blur-xl transition-colors"
    :style="{ backgroundColor: 'color-mix(in srgb, var(--bg) 82%, transparent)' }"
  >
    <div class="mx-auto flex h-16 max-w-7xl items-center justify-between gap-3 px-4 sm:px-6">
      <!-- Brand -->
      <div class="flex items-center gap-3">
        <NuxtLink to="/" class="group flex items-center gap-2.5 focus:outline-none">
          <ForestLogo :size="34" class="transition-transform duration-300 group-hover:scale-105" />
          <div class="flex flex-col leading-none">
            <span class="text-base font-extrabold tracking-tight text-[var(--text)]">Forest</span>
            <span class="text-[10px] font-mono font-semibold uppercase tracking-widest text-[var(--accent-bright)]">
              Pure-Go Framework
            </span>
          </div>
        </NuxtLink>
        <span
          class="hidden rounded-full border border-[var(--border-strong)] bg-[var(--accent-soft)] px-2 py-0.5 font-mono text-[11px] font-semibold text-[var(--accent-bright)] sm:inline-flex"
        >
          v0.5.0
        </span>
      </div>

      <!-- Desktop Nav -->
      <nav class="hidden items-center gap-1 md:flex">
        <NuxtLink
          v-for="item in navLinks"
          :key="item.to"
          :to="item.to"
          class="inline-flex items-center gap-1.5 rounded-lg px-3 py-1.5 text-sm font-medium transition-colors"
          :class="
            isActive(item.to)
              ? 'bg-[var(--accent-soft)] text-[var(--accent-bright)]'
              : 'text-[var(--text-muted)] hover:bg-[var(--bg-subtle)] hover:text-[var(--text)]'
          "
        >
          <component :is="item.icon" class="h-4 w-4" />
          {{ item.label }}
        </NuxtLink>
      </nav>

      <!-- Actions: Search + Day/Night Switch + GitHub -->
      <div class="flex items-center gap-2">
        <button
          type="button"
          class="inline-flex cursor-pointer items-center gap-2 rounded-xl border border-[var(--border)] bg-[var(--bg-elevated)] px-3 py-1.5 text-xs font-medium text-[var(--text-muted)] shadow-xs transition hover:border-[var(--border-strong)] hover:text-[var(--text)]"
          @click="openSearch"
        >
          <Search class="h-3.5 w-3.5 text-[var(--accent-bright)]" />
          <span class="hidden sm:inline">Search trails…</span>
          <kbd
            class="hidden rounded border border-[var(--border)] bg-[var(--bg-subtle)] px-1.5 py-0.5 font-mono text-[10px] font-semibold sm:inline"
          >
            ⌘K
          </kbd>
        </button>

        <!-- Tactile Day / Night Forest Switch -->
        <button
          type="button"
          class="group inline-flex cursor-pointer items-center gap-1.5 rounded-xl border border-[var(--border)] bg-[var(--bg-elevated)] px-2.5 py-1.5 text-xs font-semibold text-[var(--text)] transition hover:border-[var(--border-strong)]"
          :title="isNight ? 'Switch Forest to Sunlit Day' : 'Switch Forest to Firefly Night'"
          @click="toggleDayNight"
        >
          <span
            class="flex h-5 w-5 items-center justify-center rounded-lg transition-colors"
            :class="isNight ? 'bg-amber-400/15 text-amber-300' : 'bg-amber-500/20 text-amber-600'"
          >
            <Moon v-if="isNight" class="h-3.5 w-3.5" />
            <Sun v-else class="h-3.5 w-3.5" />
          </span>
          <span class="hidden font-mono text-[11px] sm:inline">
            {{ isNight ? 'Night' : 'Day' }}
          </span>
        </button>

        <a
          href="https://github.com/nuulabhq/goforest"
          target="_blank"
          rel="noopener noreferrer"
          class="inline-flex h-8 w-8 items-center justify-center rounded-xl border border-[var(--border)] bg-[var(--bg-elevated)] text-[var(--text-muted)] transition hover:border-[var(--border-strong)] hover:text-[var(--text)]"
          aria-label="Forest on GitHub"
        >
          <Github class="h-4 w-4" />
        </a>

        <button
          type="button"
          class="inline-flex h-8 w-8 cursor-pointer items-center justify-center rounded-xl border border-[var(--border)] bg-[var(--bg-elevated)] text-[var(--text)] md:hidden"
          aria-label="Toggle Menu"
          @click="mobileOpen = !mobileOpen"
        >
          <X v-if="mobileOpen" class="h-4 w-4" />
          <Menu v-else class="h-4 w-4" />
        </button>
      </div>
    </div>

    <!-- Mobile Nav Drawer -->
    <div v-if="mobileOpen" class="border-t border-[var(--border)] bg-[var(--bg-elevated)] px-4 py-3 md:hidden">
      <div class="flex flex-col gap-1">
        <NuxtLink
          v-for="item in navLinks"
          :key="item.to"
          :to="item.to"
          class="flex items-center gap-2 rounded-lg px-3 py-2 text-sm font-medium text-[var(--text)] hover:bg-[var(--bg-subtle)]"
          @click="mobileOpen = false"
        >
          <component :is="item.icon" class="h-4 w-4 text-[var(--accent-bright)]" />
          {{ item.label }}
        </NuxtLink>
      </div>
    </div>
  </header>
</template>
