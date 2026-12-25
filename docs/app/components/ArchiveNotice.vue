<script setup lang="ts">
const { prefix, version, stable } = useRelease()
</script>
<template>
  <aside class="mb-5 rounded-xl border border-[var(--border-strong)] bg-[var(--accent-soft)] p-4 text-sm">
    <template v-if="!prefix">
      <strong>Next</strong> follows the current checkout. Some features are newer than {{ stable }}.
    </template>
    <template v-else-if="version === stable">
      <strong>{{ version }}</strong> is the stable release. These guides and APIs match the published tag.
    </template>
    <template v-else>
      Archived for <strong>{{ version }}</strong>. Commands and driver support may have changed.
    </template>
    · <NuxtLink to="/versions" class="underline">All releases</NuxtLink>
  </aside>
</template>
