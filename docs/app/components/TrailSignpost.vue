<script setup lang="ts">
import { Clock } from 'lucide-vue-next'

defineProps<{
  trail: string
  landmark: string
  landmarkId: string
  section: string
  title: string
  description: string
  readingMinutes: number
}>()
</script>

<template>
  <div
    class="mb-8 rounded-3xl border border-[var(--border-strong)] bg-gradient-to-br from-[var(--bg-elevated)] via-[var(--bg-elevated)] to-[var(--accent-soft)] p-6 shadow-sm"
  >
    <div class="flex flex-wrap items-start gap-4">
      <LandmarkBadge :landmark="landmarkId" :size="64" />
      <div class="min-w-0 flex-1">
        <div class="flex flex-wrap items-center gap-2 font-mono text-[11px] font-bold uppercase tracking-wider">
          <span class="rounded-md bg-[var(--gold-soft)] px-2 py-0.5 text-[var(--gold)]">{{ trail }}</span>
          <span class="text-[var(--accent-bright)]">{{ landmark }}</span>
          <span class="text-[var(--text-muted)]">· {{ section }}</span>
          <span class="ml-auto inline-flex items-center gap-1 font-normal text-[var(--text-muted)]">
            <Clock class="h-3.5 w-3.5" /> {{ readingMinutes }} min read
          </span>
        </div>
        <h1 class="mt-2 text-2xl font-extrabold tracking-tight text-[var(--text)] sm:text-3xl">
          {{ title }}
        </h1>
        <p class="mt-1.5 text-sm leading-relaxed text-[var(--text-muted)]">
          {{ description }}
        </p>
      </div>
    </div>
  </div>
</template>
