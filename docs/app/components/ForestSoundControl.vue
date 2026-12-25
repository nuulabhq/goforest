<script setup lang="ts">
import { Volume1, Volume2, VolumeX } from 'lucide-vue-next'

const { volume, muted, unavailable } = useForestSound()
const silent = computed(() => muted.value || volume.value === 0)
const open = ref(false)
const box = ref<HTMLElement>()
const button = ref<HTMLButtonElement>()

function closeOutside(event: Event) {
  if (!box.value?.contains(event.target as Node)) open.value = false
}
function toggle() {
  if (!volume.value) volume.value = 32
  muted.value = !silent.value
}
function setVolume(event: Event) {
  volume.value = (event.target as HTMLInputElement).valueAsNumber
  muted.value = volume.value === 0
}
onMounted(() => {
  document.addEventListener('pointerdown', closeOutside)
  document.addEventListener('focusin', closeOutside)
})
onBeforeUnmount(() => {
  document.removeEventListener('pointerdown', closeOutside)
  document.removeEventListener('focusin', closeOutside)
})
</script>

<template>
  <div ref="box" class="relative" @keydown.esc.stop="open = false; button?.focus()">
    <button ref="button" type="button" class="speaker" :aria-expanded="open" aria-controls="sound-panel"
      aria-label="Forest sound settings" :title="silent ? 'Forest sounds muted' : 'Forest sounds · ' + volume + '%'" @click="open = !open">
      <VolumeX v-if="silent || unavailable" :size="18" />
      <Volume1 v-else-if="volume < 50" :size="19" />
      <Volume2 v-else :size="18" />
    </button>
    <div v-show="open" id="sound-panel" class="absolute -right-10 top-12 w-60 rounded-2xl border border-[var(--border-strong)] bg-[var(--bg-elevated)] p-4 text-sm text-[var(--text)] shadow-xl sm:right-0">
      <div class="flex items-center justify-between gap-2">
        <strong>Forest sounds</strong>
        <button type="button" class="cursor-pointer rounded-lg bg-[var(--accent-soft)] px-3 py-2 text-xs font-bold" @click="toggle">
          {{ silent ? 'Unmute' : 'Mute' }}
        </button>
      </div>
      <label class="mt-3 block">
        <span class="flex justify-between text-xs">Volume <span>{{ silent ? 0 : volume }}%</span></span>
        <input type="range" aria-label="Forest volume" min="0" max="100" :value="silent ? 0 : volume"
          class="mt-1 block h-7 w-full cursor-pointer accent-[var(--accent)]" @input="setVolume" />
      </label>
      <p v-if="unavailable" role="status" class="text-xs">Sound unavailable. Change the volume to retry.</p>
    </div>
  </div>
</template>

<style scoped>
.speaker {
  display: grid;
  place-items: center;
  width: 36px;
  height: 36px;
  border-radius: .7rem;
  border: 1px solid #d4fff22e;
  background: #ffffff0a;
  cursor: pointer;
}
.speaker:hover, .speaker[aria-expanded=true] { background: #ffffff15; border-color: #d4fff261 }
</style>
