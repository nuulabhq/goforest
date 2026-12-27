import { execFileSync } from 'node:child_process'
import { readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import tailwindcss from '@tailwindcss/vite'

const docs = fileURLToPath(new URL('.', import.meta.url))
execFileSync('go', ['run', './scripts/catalog.go'], { cwd: docs, stdio: 'inherit' })
const [current, stable] = JSON.parse(readFileSync(docs + '.cache/manual/versions.json', 'utf8'))
const packageVersion = JSON.parse(readFileSync(docs + 'package.json', 'utf8')).version

export default defineNuxtConfig({
  runtimeConfig: {
    public: {
      forestVersion: current.version as string,
      forestStable: (stable?.version ?? 'v' + packageVersion) as string,
      sdkPreview: !stable?.guides.includes('21-sdks.md'),
    },
  },
  // A visible directory contains dozens of guides. Wait for intent before
  // fetching the next guide's full, syntax-highlighted payload.
  experimental: {
    defaults: { nuxtLink: { prefetchOn: { visibility: false, interaction: true } } },
  },
  hooks: {
    'pages:extend'(pages) {
      for (const page of [...pages]) {
        if (!/^\/(docs|reference)(\/|$)/.test(page.path)) continue
        pages.push({ ...page, path: '/versions/:version' + page.path, name: 'release-' + page.name })
      }
    },
  },
  routeRules: {
    // A crawled static response would ignore the release and revision query.
    '/api/quickstart': { prerender: false },
    '/llms.txt': { prerender: false },
    '/llms-full.txt': { prerender: false },
    '/learn': { redirect: '/docs/learn' },
    '/versions/**': { prerender: false },
    '/examples/**': { prerender: false },
    '/playground': { prerender: false },
  },
  compatibilityDate: '2025-07-15',
  telemetry: false,
  devtools: { enabled: false },
  css: ['~/assets/css/manual.css', '~/assets/css/main.css'],
  vite: {
    plugins: [tailwindcss()],
    resolve: { dedupe: ['vue', 'vue-router'] },
    optimizeDeps: {
      include: ['three', 'mermaid'],
    },
  },
  app: {
    head: {
      titleTemplate: '%s · Forest',
      htmlAttrs: { lang: 'en', 'data-time': 'day' },
      meta: [
        { charset: 'utf-8' },
        { name: 'viewport', content: 'width=device-width, initial-scale=1' },
        {
          name: 'description',
          content:
            'Build Go services with Forest. Learn typed HTTP routing, dependency injection, databases, background workflows and AI tools through runnable examples.',
        },
        { name: 'theme-color', content: '#071610' },
      ],
      link: [
        { rel: 'icon', type: 'image/svg+xml', href: '/favicon.svg' },
      ],
    },
  },
  nitro: {
    devServer: { watch: [docs + 'content'] },
    publicAssets: [{ baseURL: '/plugins', dir: docs + '.cache/plugin-registry', maxAge: 0 }],
    serverAssets: [
      { baseName: 'manual', dir: docs + '.cache/manual' },
      { baseName: 'guides', dir: docs + 'content' },
    ],
    prerender: {
      crawlLinks: true,
      routes: ['/', '/docs', '/examples', '/reference', '/versions'],
    },
  },
})
