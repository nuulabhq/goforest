<script setup lang="ts">
import CopyButton from './CopyButton.vue'

defineProps<{ title: string, code: string, label: string, wrap?: boolean }>()
</script>

<template>
  <div class="min-w-0 overflow-hidden rounded-2xl border border-[var(--border)] bg-[var(--bg-code)] text-emerald-100">
    <div class="flex flex-wrap items-center justify-between gap-2 border-b border-emerald-500/15 bg-emerald-500/5 px-4 py-2 text-xs text-emerald-300">
      <span class="font-semibold [overflow-wrap:anywhere]">{{ title }}</span>
      <CopyButton :label="label" :text="code" />
    </div>
    <pre
      :aria-label="title"
      role="region"
      tabindex="0"
      class="max-h-[32rem] overflow-auto p-4 font-mono text-xs leading-relaxed [tab-size:2]"
      :class="{ 'whitespace-pre-wrap [overflow-wrap:anywhere]': wrap }"
    ><code>{{ code }}</code></pre>
    <slot />
  </div>
</template>
