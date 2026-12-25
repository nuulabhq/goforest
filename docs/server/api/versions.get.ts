import { guideCatalog } from '../utils/docs'

export default defineEventHandler(async () => {
  const latest = useRuntimeConfig().public.forestVersion
  return Promise.all((await releases()).map(async release => ({
    ...release,
    guides: (await guideCatalog(release.version === latest ? undefined : release.guides)).map(g => g.slug),
  })))
})
