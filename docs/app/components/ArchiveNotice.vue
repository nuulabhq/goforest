<script setup lang="ts">
defineProps<{ checkoutOnly?: boolean }>()
const { prefix, version, stable } = useRelease()
</script>
<template>
  <aside class="mb-5 rounded-xl border border-[var(--border-strong)] bg-[var(--accent-soft)] p-4 text-sm">
    <template v-if="!prefix && checkoutOnly">
      <strong>Source checkout required.</strong> These examples use features added after {{ stable }}.
      <NuxtLink to="/docs/learn/shop#build-the-checkout-tools" class="underline">Build the CLI and SDK</NuxtLink>
    </template>
    <template v-else-if="!prefix">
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
