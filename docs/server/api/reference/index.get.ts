import type { PackageMeta } from '~~/shared/manual'

export default defineEventHandler(async event => {
  const { version } = await releaseFor(event)
  return manual<PackageMeta[]>(version + '/index')
})
