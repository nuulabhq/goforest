import { forestModule, publishedStarters } from '~~/shared/quickstart'

// The documentation snapshot and the binary a reader can install may differ.
// Older archives retain their own module pin without inheriting newer recipes.
export default defineEventHandler(async (event) => {
  const { version, revision } = await releaseFor(event)
  const { forestVersion, forestStable } = useRuntimeConfig().public
  const checkout = version === forestVersion
  const release = checkout ? forestStable : version
  const prefix = checkout ? '' : '/versions/' + version
  const params = '?version=' + version
  return {
    module: forestModule, version, revision, release,
    install: 'go get ' + forestModule + '@' + release,
    ...(release === forestStable && {
      discovery: { cli: 'forest discover --json', mcp_resource: 'forest://discover' },
      requires: 'Go 1.26.0 or later. Start in an empty directory with port 8080 available. Run the check in a second terminal.',
      starters: publishedStarters(release).map(s => ({ ...s, guide: prefix + s.guide })),
    }),
    links: {
      guides: '/llms.txt' + params,
      search: '/api/search' + params + '&compact=1&limit=3&q=forest.New',
      declaration: '/api/reference/forest' + params + '&symbol=New',
    },
  }
})
