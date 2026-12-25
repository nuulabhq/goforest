<script setup lang="ts">
import type { GuideStop } from '~/lib/scenes'
import { Clock } from 'lucide-vue-next'

defineProps<{
  trail: string
  landmark: string
  landmarkId: string
  stop?: GuideStop
  section: string
  title: string
  description: string
  readingMinutes: number
}>()
</script>

<template>
  <TrailBanner :landmark="stop?.scene ?? landmarkId" class="col-span-full row-start-1">
    <div class="flex items-center gap-2.5">
      <LandmarkBadge :landmark="landmarkId" :stop="stop" :size="44" />
      <div class="min-w-0 text-xs">
        <div class="flex flex-wrap items-center gap-x-2 gap-y-1 font-semibold">
          <span class="font-mono text-[11px] tracking-wider text-[var(--text-muted)]">{{ trail }}</span>
          <span>{{ stop?.label ?? landmark }}</span>
        </div>
        <div class="mt-1 flex flex-wrap items-center gap-x-3 gap-y-1 text-[var(--text-muted)]">
          <span>{{ section }}</span>
          <span class="inline-flex items-center gap-1">
            <Clock class="h-3.5 w-3.5" aria-hidden="true" /> {{ readingMinutes }} min read
          </span>
        </div>
      </div>
    </div>
    <h1 class="mt-3 text-2xl font-extrabold tracking-tight text-balance text-[var(--text)] sm:text-3xl">
      {{ title }}
    </h1>
    <p class="mt-2 text-sm leading-relaxed text-[var(--text-muted)]">
      {{ description }}
    </p>
  </TrailBanner>
</template>
