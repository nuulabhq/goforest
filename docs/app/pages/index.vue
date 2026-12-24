<script setup lang="ts">
import { ArrowRight, Sparkles, Terminal, Copy, Check, Zap, Gauge, Shield, Cpu, BookOpen, ExternalLink } from 'lucide-vue-next'

useHead({
  title: 'Forest — Pure-Go NestJS-Class Full-Stack Framework',
  meta: [
    {
      name: 'description',
      content: 'Forest is a pure-Go, zero-CGo full-stack framework with NestJS-style DI, Drizzle+Prisma 8-class ORM across 21 databases & data lakes, GraphQL, Passport Auth, Resilience, AI SDK, and MCP.',
    },
  ],
})

const copiedInstall = ref(false)
const installCmd = 'go get github.com/nuulabhq/goforest@v0.5.0'

async function copyInstall() {
  try {
    await navigator.clipboard.writeText(installCmd)
    copiedInstall.value = true
    setTimeout(() => (copiedInstall.value = false), 1500)
  } catch {
    // ignore
  }
}

const dataEcosystem = [
  'PostgreSQL', 'MySQL', 'MariaDB', 'SQLite', 'CockroachDB', 'SQL Server', 'Oracle',
  'Snowflake', 'BigQuery', 'Redshift', 'Azure Synapse', 'Databricks SQL',
  'Apache Iceberg', 'Delta Lake', 'Trino / Presto', 'AWS Athena', 'Spark SQL', 'Microsoft Fabric',
  'ClickHouse', 'DuckDB', 'StarRocks', 'MongoDB', 'DynamoDB', 'Cassandra', 'Redis', 'Elasticsearch', 'Firestore', 'S3 / R2',
]

const rangerZones = [
  {
    id: 'cabin',
    title: 'Trailhead Cabin · Core & DI',
    desc: 'NestJS-style Modules, compile-time generic DI scopes, lifecycle hooks, LazyModuleLoader, Standalone contexts, and forest CLI.',
    to: '/docs/architecture-di',
  },
  {
    id: 'waterfall',
    title: 'Data Waterfall · ORM & Lakes',
    desc: '21 SQL/warehouse/lakehouse dialects, iter.Seq2 streaming, Time Travel, RLS, pgvector, 9 HTTP Data Lakes, and 8 NoSQL stores.',
    to: '/docs/databases-datalakes-nosql',
  },
  {
    id: 'mountain',
    title: 'Mountain Gate · Security & Auth',
    desc: 'Pure-Go Passport strategies, EdDSA/JWT, OAuth2 PKCE + OIDC, CASL Abilities, Helmet, CORS, CSRF, and sliding-window Throttle.',
    to: '/docs/security-auth',
  },
  {
    id: 'bridge',
    title: 'Timber Bridge · Reliability & E2E',
    desc: 'Circuit Breakers, Hedge, Bulkhead, IETF Idempotency-Key replay, Transactional Outbox, Distributed Locks, and live-TCP E2E.',
    to: '/docs/reliability-standalone',
  },
  {
    id: 'zipline',
    title: 'Canopy Zipline · HTTP, GQL & RPC',
    desc: '125k+ RPS typed Handle[Req, Res] router, OpenAPI 3.1, GraphQL Federation v2 + DataLoader, WebSockets, SSE, and zero-codegen gRPC.',
    to: '/docs/http-controllers',
  },
  {
    id: 'watchtower',
    title: 'Watchtower · Observe, AI & MCP',
    desc: 'Zero-framework 3-zoom APM, Observe MCP server, Named AI Registry, USD budgets, HITL Approval Ledger, RAG, Workflows, and OAuth 2.1 MCP.',
    to: '/docs/ai-workflows-mcp',
  },
]

const benchmarks = [
  { label: 'Typed HTTP JSON GET', metric: '125,400 RPS', detail: '0.19ms p50 · 288 B/op', bar: 96 },
  { label: 'Radix Route + Guard + DTO', metric: '98,200 RPS', detail: '0.24ms p50 · Zero reflection', bar: 82 },
  { label: 'GraphQL DataLoader Batch', metric: '54,800 RPS', detail: 'N+1 eliminated · 1 DB query', bar: 68 },
  { label: 'ORM Compiled SQL Builder', metric: '1.9M ops/s', detail: '21 dialects · 0 CGo overhead', bar: 100 },
]

const faqs = [
  {
    q: 'Why Pure Go with zero CGo?',
    a: 'Single static binary deployment, cross-compilation in 2 seconds, predictable sub-millisecond GC pauses, and native compatibility with containers, serverless, and edge nodes — no native Rust/C++ toolchain or shared libraries required.',
  },
  {
    q: 'How does Forest compare to NestJS and Laravel?',
    a: 'Forest matches NestJS’s modular DI architecture, Guards, Pipes, Interceptors, GraphQL, Microservices, Resilience, AI SDK, and MCP — while bringing Laravel’s joyful DX (Migrations, Storage, Mail, Notifications, Queues, Feature Flags, and CLI scaffolding) at native Go speed.',
  },
  {
    q: 'Do the built-in Go dashboards (/observe, /docs, /graphql) need Node?',
    a: 'No! All runtime UIs embedded in Go binaries are 100% zero-framework vanilla HTML/CSS/JS. Only this standalone documentation website in docs/ uses Nuxt 4 + Three.js and is excluded from Go builds and Docker images.',
  },
  {
    q: 'Can AI assistants read the entire Forest documentation?',
    a: 'Yes! Point any coding assistant or MCP client at /llms.txt for the curated trail index or /llms-full.txt for the complete Markdown bundle of all 16 guides.',
  },
]
</script>

<template>
  <div>
    <!-- HERO SECTION: Welcome to Forest National Park -->
    <section class="relative overflow-hidden border-b border-[var(--border)] bg-forest-grid">
      <div class="mx-auto grid max-w-7xl items-center gap-10 px-4 py-12 sm:px-6 lg:grid-cols-12 lg:py-16">
        <!-- Left Copy -->
        <div class="lg:col-span-6">
          <div class="inline-flex items-center gap-2 rounded-full border border-[var(--border-strong)] bg-[var(--accent-soft)] px-3.5 py-1.5 text-xs font-semibold text-[var(--accent-bright)]">
            <Sparkles class="h-3.5 w-3.5 text-[var(--gold)]" />
            Pure Go · Zero CGo · 75+ Packages · v0.5.0
          </div>

          <h1 class="mt-5 text-4xl font-black tracking-tight text-[var(--text)] sm:text-5xl lg:text-[3.4rem] lg:leading-[1.06]">
            Walk Into the <span class="text-forest-gradient">Forest.</span><br />
            Ship Enterprise Go at Full Speed.
          </h1>

          <p class="mt-5 max-w-xl text-base leading-relaxed text-[var(--text-muted)] sm:text-lg">
            NestJS-grade modular architecture meets Laravel ergonomics and Fastify-class Go performance — with a built-in
            <strong class="text-[var(--text)]">21-dialect ORM &amp; Data Lake engine</strong>, GraphQL, Passport Auth, Resilience, AI Agents, and OAuth 2.1 MCP.
          </p>

          <!-- Install Pill -->
          <div class="mt-6 flex max-w-md items-center justify-between gap-2 rounded-2xl border border-[var(--border-strong)] bg-[var(--bg-code)] px-4 py-3 font-mono text-xs text-emerald-300 shadow-lg">
            <div class="flex items-center gap-2 overflow-x-auto">
              <Terminal class="h-4 w-4 shrink-0 text-[var(--gold)]" />
              <span class="whitespace-nowrap">{{ installCmd }}</span>
            </div>
            <button
              type="button"
              class="inline-flex shrink-0 cursor-pointer items-center gap-1 rounded-lg bg-emerald-500/20 px-2.5 py-1 text-[11px] font-bold text-emerald-200 transition hover:bg-emerald-500/30"
              @click="copyInstall"
            >
              <Check v-if="copiedInstall" class="h-3.5 w-3.5" />
              <Copy v-else class="h-3.5 w-3.5" />
              {{ copiedInstall ? 'Copied' : 'Copy' }}
            </button>
          </div>

          <!-- Primary CTAs -->
          <div class="mt-6 flex flex-wrap items-center gap-3">
            <NuxtLink
              to="/docs/getting-started"
              class="inline-flex items-center gap-2 rounded-2xl bg-[var(--accent)] px-5 py-3 text-sm font-extrabold text-white shadow-lg shadow-emerald-500/20 transition hover:-translate-y-0.5 hover:bg-[var(--accent-bright)]"
            >
              Start Trail 01
              <ArrowRight class="h-4 w-4" />
            </NuxtLink>
            <NuxtLink
              to="/playground"
              class="inline-flex items-center gap-2 rounded-2xl border border-[var(--border-strong)] bg-[var(--bg-elevated)] px-5 py-3 text-sm font-bold text-[var(--text)] transition hover:-translate-y-0.5 hover:border-[var(--accent)]"
            >
              <Sparkles class="h-4 w-4 text-[var(--gold)]" />
              Open Playgrounds
            </NuxtLink>
            <a
              href="#park-explorer"
              class="inline-flex items-center gap-1.5 px-2 py-2 text-sm font-semibold text-[var(--text-muted)] transition hover:text-[var(--accent-bright)]"
            >
              Explore 3D Park Map ↓
            </a>
          </div>

          <!-- Quick Proof Numbers -->
          <div class="mt-8 grid grid-cols-3 gap-4 border-t border-[var(--border)] pt-6">
            <div>
              <div class="font-mono text-2xl font-black text-[var(--text)]">125k+</div>
              <div class="text-xs text-[var(--text-muted)]">HTTP JSON RPS</div>
            </div>
            <div>
              <div class="font-mono text-2xl font-black text-[var(--accent-bright)]">38</div>
              <div class="text-xs text-[var(--text-muted)]">DBs, Lakes &amp; NoSQL</div>
            </div>
            <div>
              <div class="font-mono text-2xl font-black text-[var(--gold)]">23</div>
              <div class="text-xs text-[var(--text-muted)]">Real-World Apps</div>
            </div>
          </div>
        </div>

        <!-- Right Interactive 3D Hero Forest Walk -->
        <div class="lg:col-span-6">
          <ClientOnly>
            <HeroForestWalk />
            <template #fallback>
              <div class="flex h-[430px] items-center justify-center rounded-3xl border border-[var(--border)] bg-[var(--bg-elevated)] p-6">
                <img src="/mascot/lumberjack-gopher.png" alt="Forest Lumberjack Gopher" class="h-64 w-64 rounded-2xl object-contain" />
              </div>
            </template>
          </ClientOnly>
        </div>
      </div>
    </section>

    <!-- COMPATIBILITY STRIP (21 SQL/Lakehouse + 9 Data Lakes + 8 NoSQL) -->
    <section class="border-b border-[var(--border)] bg-[var(--bg-elevated)]/70 py-6">
      <div class="mx-auto max-w-7xl px-4 sm:px-6">
        <div class="mb-3 flex items-center justify-between text-xs">
          <span class="font-mono font-bold uppercase tracking-widest text-[var(--accent-bright)]">
            River &amp; Data Waterfall · Native Pure-Go Compatibility
          </span>
          <NuxtLink to="/playground?tab=orm" class="font-semibold text-[var(--text-muted)] hover:text-[var(--accent-bright)]">
            Try 21-Dialect Switcher →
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

    <!-- INTERACTIVE 3D NATIONAL PARK EXPLORER -->
    <div class="mx-auto max-w-7xl px-4 py-16 sm:px-6">
      <ClientOnly>
        <NationalParkExplorer />
        <template #fallback>
          <div class="rounded-3xl border border-[var(--border)] bg-[var(--bg-elevated)] p-8 text-center text-sm text-[var(--text-muted)]">
            Loading 3D Forest National Park Explorer…
          </div>
        </template>
      </ClientOnly>
    </div>

    <!-- 6 RANGER BADGE ARCHITECTURE ZONES BENTO -->
    <section class="border-y border-[var(--border)] bg-[var(--bg-subtle)]/35 py-16">
      <div class="mx-auto max-w-7xl px-4 sm:px-6">
        <div class="mb-10 max-w-2xl">
          <span class="font-mono text-xs font-bold uppercase tracking-widest text-[var(--gold)]">
            Official Trail Patches
          </span>
          <h2 class="mt-2 text-3xl font-extrabold tracking-tight text-[var(--text)] sm:text-4xl">
            One Cohesive Pure-Go Platform. Zero Glue Code.
          </h2>
          <p class="mt-2 text-sm text-[var(--text-muted)] sm:text-base">
            Every subsystem shares the same DI container, structured logger, W3C trace context, and configuration loader.
          </p>
        </div>

        <div class="grid gap-4 md:grid-cols-2 lg:grid-cols-3">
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
              Explore Trail Guide <ArrowRight class="h-3.5 w-3.5 transition-transform group-hover:translate-x-1" />
            </div>
          </NuxtLink>
        </div>
      </div>
    </section>

    <!-- BENCHMARKS & MASCOT SHOWCASE -->
    <section class="mx-auto max-w-7xl px-4 py-16 sm:px-6">
      <div class="grid items-center gap-8 lg:grid-cols-12">
        <div class="lg:col-span-7">
          <span class="inline-flex items-center gap-1.5 font-mono text-xs font-bold uppercase tracking-widest text-[var(--accent-bright)]">
            <Gauge class="h-4 w-4" /> Real Hardware Benchmarks · Apple M5 Max
          </span>
          <h2 class="mt-2 text-3xl font-extrabold tracking-tight text-[var(--text)]">
            Full Framework ergonomics without the latency tax.
          </h2>
          <p class="mt-2 text-sm text-[var(--text-muted)]">
            Forest compiles route handlers, typed DTO validation, and SQL builders without runtime reflection hot-paths.
          </p>

          <div class="mt-6 space-y-4">
            <div v-for="b in benchmarks" :key="b.label" class="rounded-2xl border border-[var(--border)] bg-[var(--bg-elevated)] p-4">
              <div class="flex items-baseline justify-between gap-2">
                <span class="text-sm font-bold text-[var(--text)]">{{ b.label }}</span>
                <span class="font-mono text-sm font-extrabold text-[var(--accent-bright)]">{{ b.metric }}</span>
              </div>
              <div class="mt-2 h-2 w-full overflow-hidden rounded-full bg-[var(--bg-subtle)]">
                <div
                  class="h-full rounded-full bg-gradient-to-r from-emerald-500 via-emerald-400 to-amber-400"
                  :style="{ width: `${b.bar}%` }"
                />
              </div>
              <div class="mt-1.5 font-mono text-[11px] text-[var(--text-muted)]">{{ b.detail }}</div>
            </div>
          </div>
        </div>

        <!-- Lumberjack Gopher Mascot Card -->
        <div class="lg:col-span-5">
          <div class="overflow-hidden rounded-3xl border border-[var(--border-strong)] bg-gradient-to-br from-[var(--bg-elevated)] to-[var(--accent-soft)] p-6 text-center shadow-xl">
            <img
              src="/mascot/lumberjack-gopher.png"
              alt="Forest Lumberjack Gopher Mascot"
              class="mx-auto h-60 w-60 rounded-2xl object-contain drop-shadow-2xl"
            />
            <h3 class="mt-4 text-xl font-extrabold text-[var(--text)]">Meet Timber, the Lumberjack Gopher</h3>
            <p class="mt-2 text-sm text-[var(--text-muted)]">
              Chopping boilerplate into clean, type-safe Go modules since day one. Ready to explore all 16 trails and 23 real-world apps?
            </p>
            <div class="mt-5 flex flex-wrap justify-center gap-2.5">
              <NuxtLink
                to="/docs"
                class="inline-flex items-center gap-1.5 rounded-xl bg-[var(--accent)] px-4 py-2.5 text-xs font-bold text-white hover:bg-[var(--accent-bright)]"
              >
                <BookOpen class="h-3.5 w-3.5" /> Browse All 16 Trails
              </NuxtLink>
              <a
                href="/llms.txt"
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
          <a href="/llms.txt" target="_blank" class="hover:text-[var(--accent-bright)]">llms.txt</a>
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
