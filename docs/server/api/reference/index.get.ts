import type { PackageMeta } from '~~/shared/manual'

export default defineEventHandler(async event => {
  const { version } = await releaseFor(event)
  const [packages, preview] = await Promise.all([manual<PackageMeta[]>(version + '/index'), apiAvailability(version)])
  return packages.map(meta => ({ ...meta, checkoutOnly: preview(meta.key) }))
})
