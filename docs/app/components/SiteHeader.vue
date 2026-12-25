<script setup lang="ts">
import { Search, Sun, Moon, Github, Menu, X, Sparkles, Compass, BookOpen, GraduationCap, CodeXml, Library } from 'lucide-vue-next'

const route = useRoute()
const { isNight, toggleDayNight } = useForestTheme()
const { open: openSearch } = useSearchModal()
const mobileOpen = ref(false)
const menuButton = ref<HTMLButtonElement>()
const menu = ref<HTMLElement>()
const themeAction = computed(() => isNight.value ? 'Switch Forest to Sunlit Day' : 'Switch Forest to Firefly Night')

const { prefix } = useRelease()
const navLinks = computed(() => [
  ...(!prefix.value ? [{ label: 'Learn', to: '/docs/learn', icon: GraduationCap }] : []),
  { label: 'Docs', to: prefix.value + '/docs', icon: BookOpen },
  { label: 'Reference', to: prefix.value + '/reference', icon: CodeXml },
  ...(!prefix.value ? [
    { label: 'Examples', to: '/examples', icon: Library },
    { label: 'Playgrounds', to: '/playground', icon: Sparkles },
  ] : []),
  { label: 'Park Map', to: '/#park-explorer', icon: Compass },
])

function isActive(path: string) {
  if (route.path === '/docs/learn') return path === route.path
  return route.path === path || route.path.startsWith(path + '/')
}

function dismissMenu() {
  if (!mobileOpen.value) return
  mobileOpen.value = false
  menuButton.value?.focus()
}

function toggleMenu(event: MouseEvent) {
  mobileOpen.value = !mobileOpen.value
  if (mobileOpen.value && event.detail === 0) {
    nextTick(() => menu.value?.querySelector('a')?.focus())
  }
}
</script>

<template>
  <header class="site-header sticky top-0 z-40" @keydown.esc="dismissMenu">
    <div class="mx-auto flex h-16 max-w-7xl items-center justify-between gap-2 px-3 min-[375px]:px-4 sm:px-6">
      <div class="flex items-center gap-3">
        <NuxtLink
          to="/"
          aria-label="Forest home"
          class="inline-flex min-h-11 items-center rounded-lg text-[30px] min-[375px]:text-[34px] sm:text-[37px]"
          @click="mobileOpen = false"
        >
          <ForestWordmark />
        </NuxtLink>
        <ReleasePicker class="hidden sm:inline-flex" />
      </div>

      <nav
        id="forest-navigation"
        ref="menu"
        aria-label="Main"
        :class="mobileOpen ? 'flex' : 'hidden'"
        class="absolute inset-x-0 top-full max-h-[calc(100dvh-4rem)] flex-col overflow-y-auto xl:overflow-visible gap-1 bg-[var(--menu-bg)] px-3 py-3 shadow-lg xl:static xl:flex xl:flex-row xl:p-0 xl:shadow-none"
      >
        <NuxtLink
          v-for="item in navLinks"
          :key="item.to"
          :to="item.to"
          class="inline-flex items-center gap-2 rounded-lg px-3 py-2.5 text-sm font-medium transition-colors xl:py-2"
          :class="isActive(item.to) ? 'bg-emerald-300/10 text-emerald-200' : 'text-[#d7e9dc] hover:bg-white/10 hover:text-white'"
          @click="mobileOpen = false"
        >
          <component :is="item.icon" :size="16" aria-hidden="true" />
          {{ item.label }}
        </NuxtLink>
        <ReleasePicker class="mx-3 my-1 self-start sm:hidden" @change="mobileOpen = false" />
        <a
          href="https://github.com/nuulabhq/goforest"
          target="_blank"
          rel="noopener noreferrer"
          class="flex items-center gap-2 rounded-lg px-3 py-2.5 text-sm font-medium text-[#d7e9dc] hover:bg-white/10 min-[400px]:hidden"
          @click="mobileOpen = false"
        >
          <Github :size="16" aria-hidden="true" /> GitHub
        </a>
      </nav>

      <div class="flex shrink-0 items-center gap-1 sm:gap-2">
        <button
          type="button"
          class="nav-action inline-flex gap-2 sm:px-3"
          aria-label="Search trails"
          @click="mobileOpen = false; openSearch()"
        >
          <Search :size="16" class="text-emerald-200" />
          <span class="hidden sm:inline">Search…</span>
          <kbd class="hidden rounded border border-white/15 bg-black/15 px-1.5 py-0.5 font-mono text-[10px] text-emerald-100 sm:inline">
            ⌘K
          </kbd>
        </button>

        <button
          type="button"
          class="nav-action inline-flex gap-1.5 sm:px-3"
          :aria-label="themeAction"
          :title="themeAction"
          @click="toggleDayNight"
        >
          <Moon v-if="isNight" :size="17" class="text-amber-200" />
          <Sun v-else :size="17" class="text-amber-300" />
          <span class="hidden sm:inline">{{ isNight ? 'Night' : 'Day' }}</span>
        </button>

        <ForestSoundControl />

        <a
          href="https://github.com/nuulabhq/goforest"
          target="_blank"
          rel="noopener noreferrer"
          class="nav-action hidden min-[400px]:inline-flex"
          aria-label="Forest on GitHub"
        >
          <Github :size="17" />
        </a>
        <button
          ref="menuButton"
          type="button"
          class="nav-action inline-flex xl:hidden"
          aria-label="Toggle Menu"
          aria-controls="forest-navigation"
          :aria-expanded="mobileOpen"
          @click="toggleMenu"
        >
          <X v-if="mobileOpen" :size="18" />
          <Menu v-else :size="18" />
        </button>
      </div>
    </div>
  </header>
</template>

<style scoped>
.site-header {
  --menu-bg: #092c26;
  background: var(--menu-bg);
  color: #fffbe9;
  box-shadow: inset 0 -1px #bdfdd622;
}
html.dark .site-header { --menu-bg: #041b23 }
.nav-action {
  align-items: center;
  justify-content: center;
  min-width: 2.25rem;
  height: 2.25rem;
  border-radius: .7rem;
  border: 1px solid #d4fff22e;
  background-color: #ffffff0a;
  cursor: pointer;
  font-size: .8rem;
  font-weight: 550;
}
.nav-action:hover { background-color: #ffffff15; border-color: #d4fff261 }
.site-header :focus-visible { outline: 2px solid #ffcf72; outline-offset: 2px }
</style>
