import type { BannerId } from '~/lib/scenes'

// A component can mount more than once during a single visit. Keep the
// entrance on the page so replacing a renderer cannot replay the walk.
export function useSceneEntrance() {
  const route = useRoute()
  const visit = useState('forest-entrance', () => ({ page: '', hero: '', map: false }))
  return (scene: BannerId | 'clearing' | 'map') => {
    if (visit.value.page !== route.path) {
      visit.value = { page: route.path, hero: '', map: false }
    }
    if (scene === 'map') {
      if (visit.value.map) return false
      visit.value.map = true
    } else {
      if (visit.value.hero === scene) return false
      visit.value.hero = scene
    }
    return true
  }
}
