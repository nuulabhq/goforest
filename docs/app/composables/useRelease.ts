import { releasePath } from '~~/shared/manual'

export function useRelease() {
  const route = useRoute()
  const { forestVersion: latest, forestStable: stable } = useRuntimeConfig().public
  const version = computed(() => String(route.params.version || latest))
  const prefix = computed(() => releasePath(version.value, latest))
  const label = computed(() => version.value === latest ? 'Next' : version.value)
  return { latest, stable, label, version, prefix }
}
