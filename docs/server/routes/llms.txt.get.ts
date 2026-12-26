import type { PackageMeta, Example } from '~~/shared/manual'
import { getAllDocPages } from '../utils/docs'

export default defineEventHandler(async (event) => {
  const { version, revision } = await releaseFor(event)
  const archive = version !== useRuntimeConfig().public.forestVersion
  const prefix = archive ? '/versions/' + version : ''
  const [pages, packages, examples, preview] = await Promise.all([
    getAllDocPages(version), manual<PackageMeta[]>(version + '/index'), manual<Example[]>('examples/index'), apiAvailability(version),
  ])
  setHeader(event, 'content-type', 'text/plain; charset=utf-8')
  const lines = [
    '# Forest — Pure-Go Modular Web, Data Lake & AI Framework',
    '',
    '> Module github.com/nuulabhq/goforest · ' + (archive ? version : 'Next (checkout)') + ' · revision ' + revision,
    '> [Compact quickstart](/api/quickstart?version=' + version + ') · module pin and focused reads' + (!archive || version === useRuntimeConfig().public.forestStable ? ' · tested net/http and CRUD starters' : ''),
    '> Find up to three results at /api/search?q=forest.New&compact=1&limit=3&version=' + version,
    '> Read one declaration at /api/reference/forest?symbol=New&version=' + version,
    '> Read a guide introduction at /api/docs/getting-started?section=guide-start&version=' + version,
    '> Set section to a heading ID. Read up to 8000 Unicode code points with limit and resume at next_offset using offset. Pass revision to detect a changed snapshot.',
    '> Full guide text at /llms-full.txt?version=' + version,
    '> Compare the project’s go.mod and replacements with the requested API before editing.',
    ...(archive && version !== useRuntimeConfig().public.forestStable ? [] : [
      '> For a new resource, preview forest generate resource Order --pagination --validation --tests --dry-run from an API starter. The published CLI supports this workflow.',
      '> For an existing handler, use Go and its tests directly. For project discovery, the CLI offers forest discover --json and the MCP resource forest://discover.',
      '> Choose either CLI or MCP for a lookup. Enable execution separately in an isolated workspace.',
      '> Use forest doctor --json for static diagnostics and forest api <symbol> --example=false --json for the declared dependency. Check provenance and replacement warnings.',
      '> Preview file changes with forest generate <kind> <name> --dry-run. Run go test ./... in a trusted project.',
    ]),
    '',
    '## Documentation Guides',
    ...pages.map((p) => `- [${p.shortTitle}](${prefix}/docs/${p.slug})${p.checkoutOnly ? ' · Source checkout required' : ''} · ${p.description}`),
    '',
  ]
  lines.push('## API reference', ...packages.map(p => '- [' + p.key + '](' + prefix + '/reference/' + p.key + ') ' + (preview(p.key) ? 'Source checkout required · ' : '') + p.summary))
  if (!archive) lines.push('', '## Tested applications', ...examples.map(e => '- [' + e.title + '](/examples/' + e.key + ') ' + e.description),
    '', '[Playgrounds](/playground)')
  lines.push('', '[Release archive](/versions)')
  return lines.join('\n')
})
