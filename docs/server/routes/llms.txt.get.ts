import { getAllDocPages } from '../utils/docs'

export default defineEventHandler(async (event) => {
  const pages = await getAllDocPages()
  setHeader(event, 'content-type', 'text/plain; charset=utf-8')
  const lines = [
    '# Forest — Pure-Go Modular Web, Data Lake & AI Framework',
    '',
    '> Module: github.com/nuulabhq/goforest (v0.5.0)',
    '> Full documentation dump: /llms-full.txt',
    '',
    '## Documentation Guides',
    ...pages.map((p) => `- [${p.shortTitle}](/docs/${p.slug}): ${p.description}`),
    '',
  ]
  return lines.join('\n')
})
