<script setup lang="ts">
const { initTheme } = useForestTheme()
useForestAmbience()

onMounted(() => {
  initTheme()
})
</script>

<template>
  <NuxtLayout>
    <NuxtPage />
  </NuxtLayout>
  <SearchDialog />
</template>
