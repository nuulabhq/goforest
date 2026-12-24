export type ForestTimeOfDay = 'night' | 'day'

export function useForestTheme() {
  const timeOfDay = useState<ForestTimeOfDay>('forest-time-of-day', () => 'night')

  const isNight = computed(() => timeOfDay.value === 'night')
  const isDay = computed(() => timeOfDay.value === 'day')

  function applyDom(mode: ForestTimeOfDay) {
    if (import.meta.client) {
      const root = document.documentElement
      if (mode === 'night') {
        root.classList.add('dark')
        root.dataset.time = 'night'
      } else {
        root.classList.remove('dark')
        root.dataset.time = 'day'
      }
      try {
        localStorage.setItem('forest-time-of-day', mode)
      } catch {
        // ignore storage errors
      }
    }
  }

  function initTheme() {
    if (!import.meta.client) return
    try {
      const saved = localStorage.getItem('forest-time-of-day')
      if (saved === 'day' || saved === 'night') {
        timeOfDay.value = saved
      }
    } catch {
      // ignore
    }
    applyDom(timeOfDay.value)
  }

  function setTimeOfDay(mode: ForestTimeOfDay) {
    timeOfDay.value = mode
    applyDom(mode)
  }

  function toggleDayNight() {
    setTimeOfDay(timeOfDay.value === 'night' ? 'day' : 'night')
  }

  return {
    timeOfDay,
    isNight,
    isDay,
    initTheme,
    setTimeOfDay,
    toggleDayNight,
  }
}
