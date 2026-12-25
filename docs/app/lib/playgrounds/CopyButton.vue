<script setup lang="ts">
import { Check, Copy, Link2 } from 'lucide-vue-next'

const props = defineProps<{ text: string, label: string, link?: boolean }>()
const status = ref('')
let reset: ReturnType<typeof setTimeout>
onBeforeUnmount(() => clearTimeout(reset))
watch(() => props.text, () => { status.value = '' })

async function copy() {
  try {
    const text = props.link ? new URL(props.text, window.location.href).href : props.text
    await navigator.clipboard.writeText(text)
    status.value = 'Copied'
  } catch {
    status.value = 'Clipboard unavailable'
  }
  clearTimeout(reset)
  reset = setTimeout(() => { status.value = '' }, 2400)
}
</script>

<template>
  <button
    type="button"
    class="inline-flex min-h-9 shrink-0 cursor-pointer items-center gap-1.5 rounded-lg border border-current/30 px-2.5 py-1.5 text-xs font-semibold transition hover:bg-current/10"
    aria-live="polite"
    @click="copy"
  >
    <Check v-if="status === 'Copied'" class="size-3.5" aria-hidden="true" />
    <Link2 v-else-if="link" class="size-3.5" aria-hidden="true" />
    <Copy v-else class="size-3.5" aria-hidden="true" />
    {{ status || label }}
  </button>
</template>
