<script setup lang="ts">
const { initTheme } = useForestTheme()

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
