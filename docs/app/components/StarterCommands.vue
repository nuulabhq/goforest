<script setup lang="ts">
import { Check, ChevronDown, Copy, Terminal } from 'lucide-vue-next'
import { publishedStarters } from '~~/shared/quickstart'

const { forestStable } = useRuntimeConfig().public
const starters = publishedStarters(forestStable)
const copied = ref('')
async function copy(command: string, event: MouseEvent) {
  const code = (event.currentTarget as HTMLElement).parentElement?.querySelector('code')
  try {
    await navigator.clipboard.writeText(command)
    copied.value = command
    setTimeout(() => { if (copied.value === command) copied.value = '' }, 1500)
  } catch {
    if (code) window.getSelection()?.selectAllChildren(code)
  }
}
</script>

<template>
  <section id="starters" class="scroll-mt-20 border-y border-[var(--border)] bg-[var(--bg-elevated)]/70" aria-label="Tested starters">
    <div class="mx-auto grid max-w-7xl items-start gap-x-7 px-4 sm:px-6 lg:grid-cols-[auto_1fr_1fr]">
      <h2 class="flex items-center gap-2 pt-4 font-mono text-xs font-bold uppercase tracking-widest text-[var(--accent-bright)] lg:py-5">
        <Terminal :size="16" aria-hidden="true" /> Stable {{ forestStable }}
      </h2>
      <details v-for="starter in starters" :key="starter.id" name="forest-starters" :id="'starter-' + starter.id" class="group min-w-0">
        <summary class="flex cursor-pointer list-none items-center justify-between gap-2 py-4 text-sm font-bold text-[var(--text)] hover:text-[var(--accent-bright)]">
          {{ starter.title }} <ChevronDown class="transition-transform group-open:rotate-180" :size="16" aria-hidden="true" />
        </summary>
        <div class="pb-5 text-sm leading-relaxed text-[var(--text-muted)]">
          <p>Start in an empty directory with Go 1.26 or later. {{ starter.description }}</p>
          <div v-for="step in [...starter.steps, { label: 'Start the server', command: starter.run }, { label: 'Check from a second terminal', command: starter.check }]" :key="step.command" class="mt-3">
            <p class="mb-1 text-xs font-semibold">{{ step.label }}</p>
            <div class="flex items-start gap-1 rounded-lg border border-[var(--border)] bg-[var(--bg)] p-2 text-[var(--text)]">
              <code class="min-w-0 flex-1 whitespace-pre-wrap pt-1 font-mono text-xs leading-relaxed [overflow-wrap:anywhere]">{{ step.command }}</code>
              <button type="button" class="shrink-0 cursor-pointer rounded p-2 hover:bg-[var(--accent-soft)]" :aria-label="copied === step.command ? 'Copied' : 'Copy ' + step.label" @click="copy(step.command, $event)">
                <Check v-if="copied === step.command" :size="16" /><Copy v-else :size="16" />
              </button>
            </div>
          </div>
          <p class="mt-2">Expected response · {{ starter.expect }}</p>
          <NuxtLink :to="starter.guide" class="mt-3 inline-block font-semibold text-[var(--accent-bright)] hover:underline">
            {{ starter.id === 'minimal' ? 'Use an existing handler' : 'Add tenant isolation' }} →
          </NuxtLink>
        </div>
      </details>
    </div>
  </section>
</template>
