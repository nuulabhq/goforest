import tailwindcss from '@tailwindcss/vite'

export default defineNuxtConfig({
  compatibilityDate: '2025-07-15',
  telemetry: false,
  devtools: { enabled: false },
  css: ['~/assets/css/main.css'],
  vite: {
    plugins: [tailwindcss()],
    optimizeDeps: {
      include: ['three', 'mermaid'],
    },
  },
  app: {
    head: {
      titleTemplate: '%s · Forest',
      htmlAttrs: { lang: 'en', class: 'dark' },
      meta: [
        { charset: 'utf-8' },
        { name: 'viewport', content: 'width=device-width, initial-scale=1' },
        {
          name: 'description',
          content:
            'Forest is a 100% pure-Go modular web, data lake, reliability, and AI application framework combining NestJS architecture, Fastify speed, and Laravel DX.',
        },
        { name: 'theme-color', content: '#071610' },
      ],
      link: [
        { rel: 'icon', type: 'image/svg+xml', href: '/favicon.svg' },
      ],
    },
  },
  nitro: {
    prerender: {
      crawlLinks: true,
      routes: ['/', '/docs', '/playground', '/llms.txt', '/llms-full.txt'],
    },
  },
})
