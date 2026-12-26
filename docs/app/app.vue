<script setup lang="ts">
const { initTheme } = useForestTheme()
useForestAmbience()

const { version } = useRelease()
useHead(() => ({
  link: [
    { rel: 'help', type: 'text/plain', title: 'Forest guide index', href: '/llms.txt?version=' + encodeURIComponent(version.value) },
    { rel: 'alternate', type: 'application/json', title: 'Forest quickstart', href: '/api/quickstart?version=' + encodeURIComponent(version.value) },
  ],
}))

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
