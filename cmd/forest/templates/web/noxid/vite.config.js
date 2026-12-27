import { fileURLToPath } from 'node:url'
import { resolve } from 'node:path'
import { defineConfig } from 'vite'
import { compile } from './noxid.js'

const project = fileURLToPath(new URL('.', import.meta.url))
const root = resolve(project, '.noxid')
const src = resolve(project, 'src')
const api = 'http://127.0.0.1:' + (process.env.PORT || 'FOREST_PORT')

export default defineConfig(() => {
  compile()
  return {
    root,
    build: { outDir: resolve(project, 'assets/dist'), emptyOutDir: true },
    server: {
      fs: { allow: [project] },
      proxy: { '/api': api, '/docs': api, '/openapi.json': api, '/health': api, '/ready': api },
    },
    plugins: [
      {
        name: 'forest-noxid',
        transformIndexHtml(html) {
          return html.replace('<title>App</title>', '<title>PROJECT_TITLE · Forest</title>')
        },
        transform(code, id) {
          if (id.endsWith('/noxid-entry.js')) return "import '../assets/site.css';\n" + code
        },
        configureServer(server) {
          server.watcher.add(src)
        },
        handleHotUpdate({ file, server }) {
          if (!file.endsWith('.nox') && file !== resolve(src, 'forest.schema.json')) return
          compile()
          server.moduleGraph.invalidateAll()
          server.ws.send({ type: 'full-reload' })
          return []
        },
      },
    ],
  }
})
