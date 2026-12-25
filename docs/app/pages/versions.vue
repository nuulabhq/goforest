<script setup lang="ts">
import { repository, releasePath, type Release } from '~~/shared/manual'
const { latest, stable } = useRelease()
const { data: versions } = await useFetch<Release[]>('/api/versions')
useHead({ title: 'Forest releases' })
</script>
<template>
  <div class="manual">
    <TrailBanner landmark="hourglass">
      <p class="eyebrow">Documentation archive</p>
      <h1>Forest releases</h1>
      <p>Choose the release in your go.mod. Earlier guides and declarations come from the corresponding Git tag.</p>
    </TrailBanner>
    <p class="my-6">Moving to {{ stable }}? See <NuxtLink to="/docs/upgrading">migration steps</NuxtLink> and the <NuxtLink to="/docs/compatibility">compatibility matrix</NuxtLink>.</p>
    <section v-for="r in versions" :key="r.version" class="panel mb-4">
      <h2>{{ r.version === latest ? 'Next · checkout' : r.version + (r.version === stable ? ' · stable' : ' · archived') }}</h2>
      <div class="mt-2 flex flex-wrap gap-x-6 gap-y-2">
        <NuxtLink :to="releasePath(r.version, latest) + '/docs'">{{ r.guides.length }} guides</NuxtLink>
        <NuxtLink :to="releasePath(r.version, latest) + '/reference'">{{ r.packages }} packages · {{ r.symbols }} declarations</NuxtLink>
        <a v-if="r.commit && r.commit === r.revision" :href="repository + '/tree/' + r.commit">Source · {{ r.commit.slice(0, 10) }} ↗</a>
        <span v-else :title="r.revision">Local snapshot · {{ r.revision.slice(7, 17) }}</span>
      </div>
    </section>
  </div>
</template>
