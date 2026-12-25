<script setup lang="ts">
import { landmarkCenters } from '~/lib/landmarks'
import { isScene } from '~/lib/scenes'

const props = defineProps<{ landmark: string }>()
const location = computed(() => {
  if (isScene(props.landmark)) return props.landmark
  return Object.hasOwn(landmarkCenters, props.landmark)
    ? props.landmark as keyof typeof landmarkCenters
    : 'directory'
})
</script>

<template>
  <header class="trail-banner" :class="{ illustrated: isScene(location) }">
    <LandmarkScene :key="location + $route.path" :landmark="location" />
    <div class="heading">
      <slot />
    </div>
  </header>
</template>

<style scoped>
.trail-banner {
  container-type: inline-size;
  --shade: #092c26;
  position: relative;
  isolation: isolate;
  overflow: hidden;
  color: #fffbe9;
  background: var(--shade);
  border-radius: 1.45rem;
}
html.dark .trail-banner { --shade: #041b23 }
.trail-banner::after {
  content: '';
  position: absolute;
  inset: 0;
  background: linear-gradient(90deg, var(--shade), color-mix(in srgb, var(--shade) 86%, transparent) 22%, transparent 42%);
  pointer-events: none;
}
.illustrated::after {
  background: linear-gradient(90deg, var(--shade), color-mix(in srgb, var(--shade) 83%, transparent) 28%, color-mix(in srgb, var(--shade) 67%, transparent) 35%, transparent 46%);
}
.heading {
  position: absolute;
  z-index: 1;
  left: 3.5%;
  top: 50%;
  transform: translateY(-50%);
  width: 32%;
  --text: #fffbea;
  --text-muted: #dfede2;
  --gold: #ffdc94;
  --accent-bright: #91efc1;
  text-shadow: 0 2px 7px #05201c66;
}
.heading :deep(h1) {
  font-size: clamp(1.85rem, 3.15cqw, 3.5rem);
  line-height: 1.09;
  text-wrap: balance;
  letter-spacing: -.04em;
}
.heading :deep(p) { font-size: clamp(.91rem, 1.3cqw, 1.1rem); line-height: 1.5; text-wrap: pretty }
@container (width < 900px) {
  .trail-banner::after { display: none }
  .heading {
    position: relative;
    width: 100%;
    top: auto;
    left: auto;
    transform: none;
    padding: 1.25rem clamp(1.15rem, 4cqw, 2rem) 1.5rem;
  }
  .heading :deep(h1) { font-size: clamp(1.55rem, 5cqw, 2.1rem) }
}
</style>
