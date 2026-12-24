<script setup lang="ts">
withDefaults(defineProps<{ size?: number }>(), {
  size: 32,
})
</script>

<template>
  <svg
    :width="size"
    :height="size"
    viewBox="0 0 64 64"
    fill="none"
    xmlns="http://www.w3.org/2000/svg"
    aria-label="Forest Logo"
    class="shrink-0"
  >
    <defs>
      <linearGradient id="forest-logo-bg" x1="8" y1="6" x2="56" y2="58" gradientUnits="userSpaceOnUse">
        <stop offset="0%" stop-color="#0b2e21" />
        <stop offset="100%" stop-color="#051710" />
      </linearGradient>
      <linearGradient id="forest-logo-line" x1="16" y1="10" x2="48" y2="56" gradientUnits="userSpaceOnUse">
        <stop offset="0%" stop-color="#34d399" />
        <stop offset="55%" stop-color="#10b981" />
        <stop offset="100%" stop-color="#fbbf24" />
      </linearGradient>
    </defs>
    <rect x="2" y="2" width="60" height="60" rx="16" fill="url(#forest-logo-bg)" stroke="#34d399" stroke-opacity="0.35" stroke-width="2" />
    <!-- Signature geometric Pine-Bolt line from the Forest hero mark -->
    <path
      d="M32 11L44 26H35L47 41H34V53M32 11L20 26H29L17 41H30"
      stroke="url(#forest-logo-line)"
      stroke-width="3.6"
      stroke-linecap="round"
      stroke-linejoin="round"
    />
    <circle cx="32" cy="11" r="2.2" fill="#fbbf24" />
  </svg>
</template>
