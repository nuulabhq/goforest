<script setup lang="ts">
import { ArrowRight, Map as MapIcon, Terminal, Copy, Check, Gauge, Cpu, BookOpen, ExternalLink } from 'lucide-vue-next'
import type { LandmarkId } from '~/lib/three/park-map-scene'

useHead({
  title: 'Full-stack Go with AI built in',
  meta: [
    {
      name: 'description',
      content: 'Build Go services with Forest. Learn typed HTTP routing, dependency injection, databases, background workflows and AI tools through runnable examples.',
    },
  ],
})

const selected = ref<LandmarkId | null>(null)
const hero = ref<HTMLElement>()
async function selectLocation(id: LandmarkId | null) {
  const before = hero.value?.getBoundingClientRect()
  selected.value = id
  await nextTick()
  if (id === null) hero.value?.focus({ preventScroll: true })
  // Keep the map under the pointer when a shorter panorama replaces the clearing.
  else if (before && before.top < 0 && hero.value) {
    window.scrollBy({ top: hero.value.getBoundingClientRect().bottom - before.bottom, behavior: 'instant' })
  }
}

const showWalk = ref(false)
const walkUnavailable = ref(false)
const copiedInstall = ref(false)
const { forestStable } = useRuntimeConfig().public
const installCmd = 'go get github.com/nuulabhq/goforest@' + forestStable

async function copyInstall() {
  try {
    await navigator.clipboard.writeText(installCmd)
    copiedInstall.value = true
    setTimeout(() => (copiedInstall.value = false), 1500)
  } catch {
    const code = document.querySelector('.install code')
    if (code) window.getSelection()?.selectAllChildren(code)
  }
}

const dataEcosystem = [
  'PostgreSQL', 'MySQL', 'MariaDB', 'SQLite', 'CockroachDB', 'SQL Server', 'Oracle',
  'Snowflake', 'BigQuery', 'Redshift', 'Databricks SQL',
  'Apache Iceberg', 'Delta Lake', 'Trino / Presto', 'AWS Athena', 'Spark SQL',
  'ClickHouse', 'DuckDB', 'StarRocks', 'MongoDB', 'DynamoDB', 'Redis', 'Elasticsearch', 'Firestore', 'S3 / R2',
]

const rangerZones = [
  {
    id: 'cabin',
    title: 'Trailhead Cabin · Core & DI',
    desc: 'See when to group routes and services into a module and how to share code across features.',
    to: '/docs/architecture-di',
  },
  {
    id: 'waterfall',
    title: 'Data Lake · ORM & Lakes',
    desc: 'Query databases, stream results, and explore lakehouse tables with Go.',
    to: '/docs/databases-datalakes-nosql',
  },
  {
    id: 'mountain',
    title: 'Mountain Gate · Security & Auth',
    desc: 'Authenticate visitors and define what each role can do.',
    to: '/docs/security-auth',
  },
  {
    id: 'bridge',
    title: 'Timber Bridge · Reliability & E2E',
    desc: 'Protect your services with timeouts, retries, and circuit breakers.',
    to: '/docs/reliability-standalone',
  },
  {
    id: 'zipline',
    title: 'Canopy Zipline · HTTP, GQL & RPC',
    desc: 'Build typed HTTP handlers and connect real-time clients.',
    to: '/docs/http-controllers',
  },
  {
    id: 'watchtower',
    title: 'Watchtower · Observe, AI & MCP',
    desc: 'Trace requests, monitor workflows, and manage AI agents.',
    to: '/docs/ai-workflows-mcp',
  },
]

const destination = computed(() => rangerZones.find(zone => zone.id === selected.value))

const benchmarks = [
  { name: 'TimberDeskHealthJSON', label: 'Health endpoint', app: 'timberdesk' },
  { name: 'TimberDeskSQLiteListTicketsPreload', label: 'SQLite with eager loading', app: 'timberdesk' },
  { name: 'TimberDeskGraphQLDataLoaderQuery', label: 'GraphQL with DataLoader', app: 'timberdesk' },
  { name: 'TimberOpsMicroserviceTCPRPC', label: 'Microservice RPC over TCP', app: 'timberops' },
]

const faqs = [
  {
    q: 'Do I need modules to use Forest?',
    a: 'No. Start with forest.New(nil) and register a route directly. When a feature grows, a module can group its routes, services and startup code. For example, an orders module can use prices from the catalog. Both run in the same Go process.',
  },
  {
    q: 'Why Pure Go with zero CGo?',
    a: 'The framework builds with CGO_ENABLED=0. You can ship one executable and cross-compile with the Go toolchain. Check whether your chosen database driver or other dependencies require CGo.',
  },
  {
    q: 'How does Forest compare to NestJS and Laravel?',
    a: 'If you know NestJS, you’ll recognize controllers, providers and guards. If you know Laravel, try the CLI generators, database migrations and queues. Forest also accepts ordinary Go HTTP handlers.',
  },
  {
    q: 'Do the built-in Go dashboards (/observe, /docs, /graphql) need Node?',
    a: 'No! All runtime UIs embedded in Go binaries are 100% zero-framework vanilla HTML/CSS/JS. Only this standalone documentation website in docs/ uses Nuxt 4 + Three.js and is excluded from Go builds and Docker images.',
  },
  {
    q: 'Can AI assistants read the entire Forest documentation?',
    a: 'Use /api/quickstart for runnable examples and /llms.txt for the guide index. Add ?version=' + forestStable + ' to select that release. Use /llms-full.txt when you need the complete Markdown bundle.',
  },
]
</script>

<template>
  <div>
    <section id="forest-scene" ref="hero" tabindex="-1" class="trailhead scroll-mt-16" aria-labelledby="forest-title">
      <TrailBanner v-if="destination" :landmark="destination.id" class="destination">
        <button type="button" class="back" @click="selectLocation(null)">← Back to the trailhead</button>
        <h1 id="forest-title" class="mt-3 font-extrabold">{{ destination.title.split(' · ')[0] }}</h1>
        <p class="mt-3 text-[var(--text-muted)]">{{ destination.desc }}</p>
        <div class="routes">
          <NuxtLink :to="destination.to" class="start">Read guide <ArrowRight :size="16" /></NuxtLink>
          <a href="#park-explorer" class="explore"><MapIcon :size="17" /> Park map</a>
        </div>
      </TrailBanner>
      <div v-else class="clearing">
        <TrailheadScene class="landscape" />
        <div class="intro">
          <h1 id="forest-title" class="wordmark">
            <ForestWordmark />
          </h1>
          <p class="tagline">Full-stack Go with AI built in.</p>
          <p class="summary">Start with one Go handler or <a href="#starters" class="underline underline-offset-4">generate a tested CRUD API</a>. Add databases and AI agents as you grow.</p>
          <div class="routes">
            <NuxtLink to="/docs/getting-started" class="start">
              Create an app <ArrowRight :size="18" />
            </NuxtLink>
            <a href="#park-explorer" class="explore">
              <MapIcon :size="18" /> Park map
            </a>
          </div>
          <nav class="mt-4 flex flex-wrap items-center gap-x-5 gap-y-2 text-sm font-bold text-emerald-200 max-[900px]:justify-center" aria-label="More ways to start">
            <NuxtLink to="/docs/getting-started/install" class="hover:underline">Add to a Go module →</NuxtLink>
            <NuxtLink to="/docs/cli-deployment/agent-cli#connect-a-client" class="hover:underline">Connect an agent →</NuxtLink>
          </nav>
          <div class="install">
            <Terminal :size="16" class="shrink-0 text-emerald-300" />
            <code>{{ installCmd }}</code>
            <button
              type="button"
              :aria-label="copiedInstall ? 'Copied' : 'Copy install command'"
              :title="copiedInstall ? 'Copied' : 'Copy install command'"
              @click="copyInstall"
            >
              <Check v-if="copiedInstall" :size="16" class="text-emerald-300" />
              <Copy v-else :size="16" />
            </button>
          </div>
        </div>
      </div>
    </section>

    <StarterCommands />

    <div class="mx-auto max-w-7xl px-4 py-10 sm:px-6 lg:py-14">
      <NationalParkExplorer @select="selectLocation" />
    </div>

    <div class="mx-auto max-w-7xl px-4 pb-10 sm:px-6 lg:pb-14">
      <FrontendDirectory />
    </div>

    <section class="border-b border-[var(--border)] bg-[var(--bg-elevated)]/70 py-6">
      <div class="mx-auto max-w-7xl px-4 sm:px-6">
        <div class="mb-3 flex flex-wrap items-center justify-between gap-2 text-xs">
          <span class="font-mono font-bold uppercase tracking-widest text-[var(--accent-bright)]">
            Databases and data lakes
          </span>
          <NuxtLink to="/docs/compatibility" class="font-semibold text-[var(--text-muted)] hover:text-[var(--accent-bright)]">Check drivers and limitations →</NuxtLink>
          <NuxtLink to="/playground?tab=orm" class="font-semibold text-[var(--text-muted)] hover:text-[var(--accent-bright)]">
            Try the SQL playground →
          </NuxtLink>
        </div>
        <div class="flex flex-wrap gap-1.5">
          <span
            v-for="db in dataEcosystem"
            :key="db"
            class="rounded-lg border border-[var(--border)] bg-[var(--bg)] px-2.5 py-1 font-mono text-[11px] font-medium text-[var(--text-muted)]"
          >
            {{ db }}
          </span>
        </div>
      </div>
    </section>

    <!-- 6 RANGER BADGE ARCHITECTURE ZONES BENTO -->
    <section class="border-y border-[var(--border)] bg-[var(--bg-subtle)]/35 py-16">
      <div class="mx-auto max-w-7xl px-4 sm:px-6">
        <div class="mb-10 max-w-2xl">
          <span class="font-mono text-xs font-bold uppercase tracking-widest text-[var(--gold)]">
            Trail guides
          </span>
          <h2 class="mt-2 text-3xl font-extrabold tracking-tight text-[var(--text)] sm:text-4xl">
            Find a guide by topic
          </h2>
          <p class="mt-2 text-sm text-[var(--text-muted)] sm:text-base">
            Follow a trail from your first module to a production service.
          </p>
        </div>

        <div class="grid grid-cols-1 gap-4 md:grid-cols-2 lg:grid-cols-3">
          <NuxtLink
            v-for="zone in rangerZones"
            :key="zone.id"
            :to="zone.to"
            class="group flex flex-col justify-between rounded-3xl border border-[var(--border)] bg-[var(--bg-elevated)] p-6 transition hover:-translate-y-1 hover:border-[var(--accent-bright)] hover:shadow-xl"
          >
            <div>
              <div class="flex items-center gap-3.5">
                <LandmarkBadge :landmark="zone.id" :size="54" class="group-hover:scale-105" />
                <h3 class="text-base font-extrabold text-[var(--text)] group-hover:text-[var(--accent-bright)]">
                  {{ zone.title }}
                </h3>
              </div>
              <p class="mt-3.5 text-sm leading-relaxed text-[var(--text-muted)]">
                {{ zone.desc }}
              </p>
            </div>
            <div class="mt-5 inline-flex items-center gap-1.5 text-xs font-bold text-[var(--accent-bright)]">
              Read guide <ArrowRight class="h-3.5 w-3.5 transition-transform group-hover:translate-x-1" />
            </div>
          </NuxtLink>
        </div>
      </div>
    </section>

    <!-- BENCHMARKS & MASCOT SHOWCASE -->
    <section class="mx-auto max-w-7xl px-4 py-16 sm:px-6">
      <div class="grid grid-cols-1 items-center gap-8 lg:grid-cols-12">
        <div class="lg:col-span-7">
          <span class="inline-flex items-center gap-1.5 font-mono text-xs font-bold uppercase tracking-widest text-[var(--accent-bright)]">
            <Gauge class="h-4 w-4" /> From the example test suites
          </span>
          <h2 class="mt-2 text-3xl font-extrabold tracking-tight text-[var(--text)]">
            Benchmark your own machine
          </h2>
          <p class="mt-2 text-sm text-[var(--text-muted)]">
            Run a command from the repository root. Go reports time and memory per operation, including allocations. Repeat on the same machine to compare changes.
          </p>

          <div class="mt-6 space-y-4">
            <div v-for="b in benchmarks" :key="b.label" class="rounded-2xl border border-[var(--border)] bg-[var(--bg-elevated)] p-4">
              <div class="flex flex-wrap items-baseline justify-between gap-2">
                <span class="text-sm font-bold">{{ b.label }}</span>
                <NuxtLink :to="'/examples/' + b.app + '?file=app_e2e_test.go'" class="text-xs font-bold text-[var(--accent-bright)]">Source →</NuxtLink>
              </div>
              <code class="mt-2 block text-xs [overflow-wrap:anywhere]">(cd examples &amp;&amp; go test -run=^$ -bench='^Benchmark{{ b.name }}$' -benchmem ./{{ b.app }})</code>
            </div>
            <NuxtLink to="/docs/observability-benchmarks#reproducing-benchmarks-locally" class="text-sm font-bold text-[var(--accent-bright)]">Run runtime benchmarks →</NuxtLink>
            <NuxtLink to="/docs/observability-benchmarks#agent-benchmarks" class="text-sm font-bold text-[var(--accent-bright)]">Compare coding agents →</NuxtLink>
          </div>
        </div>

        <!-- Lumberjack Gopher Mascot Card -->
        <div class="lg:col-span-5">
          <div class="overflow-hidden rounded-3xl border border-[var(--border-strong)] bg-gradient-to-br from-[var(--bg-elevated)] to-[var(--accent-soft)] p-6 text-center shadow-xl">
            <LazyHeroForestWalk v-if="showWalk" @unavailable="showWalk = false; walkUnavailable = true" />
            <img
              v-else
              src="~/assets/forest/timber.svg"
              alt="Timber, the Forest lumberjack Gopher"
              loading="lazy"
              class="mx-auto h-52 w-auto"
            />
            <h3 class="mt-4 text-xl font-extrabold text-[var(--text)]">Meet Timber, the Lumberjack Gopher</h3>
            <p class="mt-2 text-sm text-[var(--text-muted)]">
              {{ walkUnavailable ? 'This browser cannot display the 3D walk. You can still explore the illustrated map.' : 'Explore the guides or take Timber for a walk in 3D.' }}
            </p>
            <div class="mt-5 flex flex-wrap justify-center gap-2.5">
              <button
                type="button"
                class="cursor-pointer rounded-xl border border-[var(--border-strong)] px-4 py-2.5 text-xs font-bold hover:border-[var(--gold)]"
                v-if="!walkUnavailable"
                @click="showWalk = !showWalk"
              >
                {{ showWalk ? 'Close 3D walk' : 'Take a 3D walk' }}
              </button>
              <NuxtLink
                to="/docs"
                class="inline-flex items-center gap-1.5 rounded-xl bg-[var(--accent)] px-4 py-2.5 text-xs font-bold text-white hover:bg-[var(--accent-bright)]"
              >
                <BookOpen class="h-3.5 w-3.5" /> Browse all guides
              </NuxtLink>
              <a
                href="/llms.txt?version=checkout"
                target="_blank"
                class="inline-flex items-center gap-1.5 rounded-xl border border-[var(--border-strong)] bg-[var(--bg-elevated)] px-4 py-2.5 text-xs font-bold text-[var(--text)] hover:border-[var(--gold)]"
              >
                <Cpu class="h-3.5 w-3.5 text-[var(--gold)]" /> /llms.txt
              </a>
            </div>
          </div>
        </div>
      </div>
    </section>

    <!-- FAQ -->
    <section class="border-t border-[var(--border)] bg-[var(--bg-subtle)]/30 py-16">
      <div class="mx-auto max-w-4xl px-4 sm:px-6">
        <h2 class="text-center text-3xl font-extrabold tracking-tight text-[var(--text)]">Frequently Asked Questions</h2>
        <div class="mt-8 grid gap-4 md:grid-cols-2">
          <div
            v-for="item in faqs"
            :key="item.q"
            class="rounded-2xl border border-[var(--border)] bg-[var(--bg-elevated)] p-5"
          >
            <h3 class="text-sm font-extrabold text-[var(--text)]">{{ item.q }}</h3>
            <p class="mt-2 text-xs leading-relaxed text-[var(--text-muted)]">{{ item.a }}</p>
          </div>
        </div>
      </div>
    </section>

    <!-- FOOTER -->
    <footer class="border-t border-[var(--border)] bg-[var(--bg)] py-10">
      <div class="mx-auto flex max-w-7xl flex-col items-center justify-between gap-4 px-4 text-xs text-[var(--text-muted)] sm:flex-row sm:px-6">
        <div class="flex items-center gap-2.5">
          <ForestLogo :size="28" />
          <span class="font-bold text-[var(--text)]">Forest</span>
          <span>· Pure-Go Full-Stack Framework · MIT License</span>
        </div>
        <div class="flex flex-wrap items-center gap-4">
          <NuxtLink to="/docs" class="hover:text-[var(--accent-bright)]">Documentation</NuxtLink>
          <NuxtLink to="/playground" class="hover:text-[var(--accent-bright)]">Playgrounds</NuxtLink>
          <a href="/llms.txt?version=checkout" target="_blank" class="hover:text-[var(--accent-bright)]">llms.txt</a>
          <a
            href="https://github.com/nuulabhq/goforest"
            target="_blank"
            rel="noopener noreferrer"
            class="inline-flex items-center gap-1 hover:text-[var(--accent-bright)]"
          >
            GitHub <ExternalLink class="h-3 w-3" />
          </a>
        </div>
      </div>
    </footer>
  </div>
</template>

<style scoped>
.trailhead {
  --pine: #092c26;
  color: #fffbe9;
  background: var(--pine);
  overflow: hidden;
}
html.dark .trailhead { --pine: #041b23 }
.clearing {
  margin-inline: auto;
  max-width: 1880px;
  position: relative;
  isolation: isolate;
}
.landscape {
  width: 78%;
  margin-left: auto;
  mask-image: linear-gradient(to right, transparent, #0005 11%, black 24%);
}
.clearing::before {
  position: absolute;
  content: "";
  inset: 0;
  z-index: 1;
  pointer-events: none;
  background: linear-gradient(90deg, var(--pine) 19%, color-mix(in srgb, var(--pine) 88%, transparent) 28%, transparent 43%);
}
.intro {
  position: absolute;
  top: 50%;
  transform: translateY(-50%);
  left: clamp(5%, (100% - 1360px) / 2, 8%);
  z-index: 2;
  max-width: min(33%, 480px);
}
.wordmark { font-size: clamp(78px, 8vw, 138px) }
.trailhead:focus { outline: none }
.destination { max-width: 1880px; margin: auto; border-radius: 0 }
.back { color: #ffdc94; font-size: .9rem; font-weight: 700; cursor: pointer }
.back:hover { text-decoration: underline }
.tagline {
  margin-top: 1.25rem;
  font-weight: 660;
  font-size: clamp(19px, 1.82vw, 31px);
  line-height: 1.2;
  letter-spacing: -.035em;
}
.summary {
  margin-top: .85rem;
  max-width: 35ch;
  font-size: clamp(15px, 1.22vw, 21px);
  color: #d7e9dc;
  text-wrap: pretty;
}
.routes, .routes > *, .install {
  display: flex;
  align-items: center;
  gap: .6rem;
}
.routes { margin-top: clamp(1.2rem, 2.2vw, 2.5rem); flex-wrap: wrap; gap: .75rem }
.routes > * {
  min-height: 46px;
  font-size: .95rem;
  padding: .75rem 1.2rem;
  font-weight: 740;
  border-radius: .8rem;
}
.start {
  background: #ffcf72;
  color: #2e230d;
  box-shadow: inset 0 1px 0 #fff9be, 0 3px 0 #b27632;
}
.start:hover { background: #ffdd92 }
.explore { background: #08282099; border: 1px solid #ffffed69 }
.explore:hover { border-color: #fff2c8 }
.install {
  margin-top: .75rem;
  font-size: clamp(11px, .92vw, 15px);
  color: #e1f0df;
  white-space: nowrap;
}
.install button {
  cursor: pointer;
  color: #c8e6d8;
  padding: .6rem;
  border-radius: .5rem;
}
.install button:hover { background: #ffffff18 }
@media (min-width: 1881px) {
  .landscape { mask-image: linear-gradient(to right, transparent, #0005 11%, black 24%, black 92%, transparent) }
}
@media (min-width: 901px) and (max-width: 1100px) {
  .intro { left: 3.8%; max-width: 35% }
  .summary { max-width: 30ch }
  .routes > * { padding-inline: .9rem; font-size: .875rem }
  .install { gap: .35rem }
}
@media (max-width: 900px) {
  .landscape {
    width: 100%;
    mask-image: linear-gradient(black 80%, transparent 100%);
  }
  .clearing::before { display: none }
  .intro {
    position: relative;
    inset: auto;
    transform: none;
    max-width: none;
    padding: 0 1rem 1.75rem;
    margin-top: -2.5%;
    display: flex;
    flex-direction: column;
    align-items: center;
    text-align: center;
  }
  .wordmark { font-size: clamp(54px, 12vw, 78px) }
  .tagline { margin-top: .75rem; font-size: 1.25rem }
  .summary { margin-top: .5rem; max-width: 44ch; text-wrap: balance; font-size: 15px }
  .routes { justify-content: center }
  .routes > * { padding-inline: .95rem; font-size: .9rem }
  .install { margin-top: .85rem; gap: .35rem; font-size: clamp(10px, 2.95vw, 13px) }
}
@media (max-width: 374px) {
  .install > svg { display: none }
  .routes { gap: .5rem }
  .routes > * { padding-inline: .7rem }
}
</style>
