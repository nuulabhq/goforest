// Both mobile menus dismiss on outside interaction, Escape, or navigation.
export function useDocsMenu() {
  const root = ref<HTMLElement>()
  const button = ref<HTMLButtonElement>()
  const open = ref(false)
  const route = useRoute()

  function dismiss() {
    if (!open.value) return
    open.value = false
    button.value?.focus({ preventScroll: true })
  }

  watch(() => route.fullPath, () => { open.value = false })
  watch(open, (show, _, onCleanup) => {
    if (!show) return
    // WebKit doesn't always focus a button on tap. Keep Escape and Tab
    // working from the open menu even if focus was still in the article.
    button.value?.focus({ preventScroll: true })
    function closeOutside(event: Event) {
      if (!root.value?.contains(event.target as Node)) open.value = false
    }
    document.addEventListener('pointerdown', closeOutside)
    document.addEventListener('focusin', closeOutside)
    onCleanup(() => {
      document.removeEventListener('pointerdown', closeOutside)
      document.removeEventListener('focusin', closeOutside)
    })
  })

  return { root, button, open, dismiss }
}
