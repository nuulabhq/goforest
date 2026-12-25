import { getAllDocPages } from '../utils/docs'

export default defineEventHandler(async (event) => {
  const { version, revision } = await releaseFor(event)
  const archive = version !== useRuntimeConfig().public.forestVersion
  const prefix = archive ? '/versions/' + version : ''
  const pages = await getAllDocPages(version)
  setHeader(event, 'content-type', 'text/plain; charset=utf-8')
  const source = (archive ? version : 'Next (checkout)') + ' · revision ' + revision
  return '# Forest ' + source + '\n\n' + pages
    .map((p) => `<!-- ${p.trail} · ${p.section} · ${prefix}/docs/${p.slug} -->\n\n${p.markdown}`)
    .join('\n\n---\n\n')
})
