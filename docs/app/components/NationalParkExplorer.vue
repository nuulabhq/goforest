<script setup lang="ts">
import { ArrowRight, Play, Sun, Moon, MapPin } from 'lucide-vue-next'
import { createParkMapScene, type LandmarkId, type ParkMapScene } from '~/lib/three/park-map-scene'

interface LandmarkInfo {
  id: LandmarkId
  name: string
  subtitle: string
  trail: string
  tagline: string
  highlights: string[]
  code: string
  docSlug: string
  playgroundTab?: string
}

const LANDMARKS: LandmarkInfo[] = [
  {
    id: 'cabin',
    name: 'Trailhead Cabin',
    subtitle: 'Core, DI, Modules & CLI',
    trail: 'TRAILS 01–02',
    tagline: 'NestJS-style modular architecture with compile-time generic DI, Singleton/Request/Transient scopes, and Standalone App Contexts.',
    highlights: ['Provide[T] & Resolve[T]', 'OnModuleInit / OnAppShutdown', 'LazyModuleLoader & CLI Scaffolder'],
    code: `app := forest.New()
app.Module(users.Module)
usersSvc := di.MustResolve[*users.Service](app.Container())
app.Listen(":3000")`,
    docSlug: 'architecture-di',
    playgroundTab: 'cli',
  },
  {
    id: 'waterfall',
    name: 'River & Data Waterfall',
    subtitle: 'ORM, 21 Dialects, Data Lakes & NoSQL',
    trail: 'TRAILS 04–05',
    tagline: 'Drizzle + Prisma 8-class pure-Go ORM with iter.Seq2 streaming, Time Travel, 9 HTTP Data Lake executors, and 8 NoSQL stores.',
    highlights: ['21 SQL / Lakehouse Dialects', 'Snowflake · BigQuery · Iceberg · Delta', 'MongoDB · DynamoDB · Redis · S3/R2'],
    code: `q := orm.From[Event]("lake.events").
    AsOfVersion(42).
    Where(orm.Col[string]("env").Eq("prod")).
    SQL(orm.SnowflakeDialect())`,
    docSlug: 'databases-datalakes-nosql',
    playgroundTab: 'orm',
  },
  {
    id: 'mountain',
    name: 'Granite Mountain Gate',
    subtitle: 'Security, Auth & Passport',
    trail: 'TRAIL 07',
    tagline: 'Pure-Go Passport strategies, EdDSA/JWT rotation, OAuth2 PKCE + OIDC, CASL fine-grained RBAC abilities, CSRF, and Helmet.',
    highlights: ['Passport Local / JWT / OAuth2 / OIDC', 'CASL Subject & Field Abilities', 'Sliding-Window Rate Throttle'],
    code: `router.Use(auth.PassportGuard(auth.JWTStrategy(pubKey)))
router.Use(auth.Can("update", "Invoice"))
router.Use(security.Helmet(), security.Throttle(120, time.Minute))`,
    docSlug: 'security-auth',
  },
  {
    id: 'bridge',
    name: 'Timber Dam & Bridge',
    subtitle: 'Reliability, Resilience & Testing',
    trail: 'TRAILS 10 & 13',
    tagline: 'Production-hardened resilience policies, IETF Idempotency-Key replay, Transactional Outbox, Distributed Locks, and Live-TCP E2E.',
    highlights: ['Circuit Breaker + Hedge + Bulkhead', 'IETF Idempotency & Outbox Relay', 'Live-TCP HTTP/WS/GraphQL E2E'],
    code: `policy := resilience.Compose(
    resilience.Timeout[Receipt](2*time.Second),
    resilience.CircuitBreaker[Receipt](resilience.CBOptions{Threshold: 5}),
    resilience.Retry[Receipt](resilience.ExponentialBackoff(3)),
)`,
    docSlug: 'reliability-standalone',
    playgroundTab: 'resilience',
  },
  {
    id: 'zipline',
    name: 'Canopy Zipline',
    subtitle: 'HTTP, GraphQL, WS & Microservices',
    trail: 'TRAILS 03, 06, 08–09',
    tagline: '125k+ RPS typed Handle[Req, Res] router, OpenAPI 3.1, GraphQL Federation v2 + DataLoader, RFC 6455 WebSockets, and zero-codegen gRPC.',
    highlights: ['125,000+ RPS · Zero-CGo Router', 'GraphQL DataLoader + APQ + Subs', 'TCP / Redis / HTTP2 gRPC Transports'],
    code: `forest.Get(r, "/v1/orders/:id", func(c *forest.Ctx, req GetOrderReq) (OrderRes, error) {
    return svc.FindByID(c.Context(), req.ID)
})`,
    docSlug: 'http-controllers',
  },
  {
    id: 'watchtower',
    name: 'Fire-Lookout Watchtower',
    subtitle: 'Observe, AI SDK, Workflows & MCP',
    trail: 'TRAILS 12 & 14',
    tagline: 'Zero-framework 3-zoom APM, Observe MCP server, Named AI Registry with USD budgets, HITL Tool Approval Ledger, RAG, and OAuth 2.1 MCP.',
    highlights: ['W3C Traceparent + Prometheus + Observe MCP', 'AI Budgets · HITL Ledger · Structured Output', 'OAuth 2.1 + RFC 9728 MCP Server'],
    code: `agent := ai.NewToolLoopAgent(registry.Default(),
    ai.WithBudgetUSD(0.25),
    ai.WithHITLApproval(ledger),
    ai.WithTools(searchTool, refundTool),
)`,
    docSlug: 'ai-workflows-mcp',
    playgroundTab: 'ai',
  },
]

const { isNight, toggleDayNight } = useForestTheme()
const activeId = ref<LandmarkId>('waterfall')
const containerRef = ref<HTMLElement | null>(null)
const canvasRef = ref<HTMLCanvasElement | null>(null)

const activeLandmark = computed<LandmarkInfo>(() => LANDMARKS.find((l) => l.id === activeId.value) ?? LANDMARKS[0]!)

let mapCtrl: ParkMapScene | null = null

onMounted(() => {
  if (!canvasRef.value || !containerRef.value) return
  mapCtrl = createParkMapScene({
    canvas: canvasRef.value,
    container: containerRef.value,
    dark: isNight.value,
    initialLandmark: activeId.value,
    onSelect: (id) => {
      activeId.value = id
    },
  })
})

watch(isNight, (night) => {
  mapCtrl?.setDark(night)
})

onBeforeUnmount(() => {
  mapCtrl?.dispose()
  mapCtrl = null
})

function selectLandmark(id: LandmarkId) {
  activeId.value = id
  mapCtrl?.focus(id)
}
</script>

<template>
  <section id="park-explorer" class="scroll-mt-20">
    <!-- Section Heading -->
    <div class="mb-6 flex flex-col justify-between gap-4 sm:flex-row sm:items-end">
      <div>
        <span
          class="inline-flex items-center gap-1.5 rounded-full border border-[var(--border-strong)] bg-[var(--accent-soft)] px-3 py-1 font-mono text-[11px] font-bold uppercase tracking-wider text-[var(--accent-bright)]"
        >
          <MapPin class="h-3.5 w-3.5" />
          Interactive 3D National Park Map
        </span>
        <h2 class="mt-3 text-3xl font-extrabold tracking-tight text-[var(--text)] sm:text-4xl">
          Every Landmark Maps to Your Architecture
        </h2>
        <p class="mt-2 max-w-2xl text-sm text-[var(--text-muted)] sm:text-base">
          Click any 3D landmark on the island or tap a Ranger Trail Badge below — watch the Lumberjack Gopher trot over and inspect the real Go API.
        </p>
      </div>

      <!-- Day/Night Sky Switch right on the Park Map -->
      <button
        type="button"
        class="inline-flex cursor-pointer items-center gap-2 self-start rounded-xl border border-[var(--border-strong)] bg-[var(--bg-elevated)] px-3.5 py-2 text-xs font-semibold text-[var(--text)] shadow-sm transition hover:border-[var(--accent)] sm:self-auto"
        @click="toggleDayNight"
      >
        <Moon v-if="isNight" class="h-4 w-4 text-amber-300" />
        <Sun v-else class="h-4 w-4 text-amber-500" />
        <span>{{ isNight ? 'Night · Firefly Sky' : 'Day · Sunlit Park' }}</span>
      </button>
    </div>

    <!-- 6 Collectible National Park Ranger Badge Selector Strip -->
    <div class="mb-5 grid grid-cols-2 gap-2.5 sm:grid-cols-3 lg:grid-cols-6">
      <button
        v-for="lm in LANDMARKS"
        :key="lm.id"
        type="button"
        class="group flex cursor-pointer flex-col items-center gap-2 rounded-2xl border p-3 text-center transition-all duration-200"
        :class="
          activeId === lm.id
            ? 'border-[var(--accent-bright)] bg-[var(--accent-soft)] shadow-lg -translate-y-0.5'
            : 'border-[var(--border)] bg-[var(--bg-elevated)] hover:border-[var(--border-strong)] hover:-translate-y-0.5'
        "
        @click="selectLandmark(lm.id)"
      >
        <LandmarkBadge :landmark="lm.id" :size="52" class="group-hover:scale-105" />
        <div>
          <div class="text-xs font-bold leading-tight text-[var(--text)]">{{ lm.name }}</div>
          <div class="mt-0.5 font-mono text-[10px] text-[var(--text-muted)]">{{ lm.trail }}</div>
        </div>
      </button>
    </div>

    <!-- Split 3D Island Canvas + Landmark Inspector Card -->
    <div class="grid gap-5 lg:grid-cols-12">
      <!-- 3D Park Canvas -->
      <div
        class="relative overflow-hidden rounded-3xl border border-[var(--border-strong)] lg:col-span-7 transition-colors duration-500"
        :class="
          isNight
            ? 'bg-gradient-to-b from-[#04141d] via-[#072118] to-[#06130e]'
            : 'bg-gradient-to-b from-[#bae6fd] via-[#dcfce7] to-[#e9f5ec]'
        "
      >
        <div ref="containerRef" class="relative h-[360px] w-full sm:h-[430px]">
          <canvas ref="canvasRef" class="block h-full w-full" />
          <div
            class="pointer-events-none absolute bottom-3 left-3 rounded-xl border border-white/15 bg-black/50 px-3 py-1.5 font-mono text-[11px] text-emerald-100 backdrop-blur-md"
          >
            Click any 3D structure to send the Gopher · Active:
            <span class="font-bold text-amber-300">{{ activeLandmark.name }}</span>
          </div>
        </div>
      </div>

      <!-- Landmark Trail Inspector Card -->
      <div
        class="flex flex-col justify-between rounded-3xl border border-[var(--border)] bg-[var(--bg-elevated)] p-6 shadow-xl lg:col-span-5"
      >
        <div>
          <div class="flex items-center gap-3.5">
            <LandmarkBadge :landmark="activeLandmark.id" :size="60" />
            <div>
              <span class="font-mono text-[11px] font-bold uppercase tracking-wider text-[var(--gold)]">
                {{ activeLandmark.trail }}
              </span>
              <h3 class="text-xl font-extrabold tracking-tight text-[var(--text)]">
                {{ activeLandmark.name }}
              </h3>
              <p class="text-xs font-medium text-[var(--accent-bright)]">{{ activeLandmark.subtitle }}</p>
            </div>
          </div>

          <p class="mt-4 text-sm leading-relaxed text-[var(--text-muted)]">
            {{ activeLandmark.tagline }}
          </p>

          <!-- Highlights -->
          <div class="mt-4 flex flex-wrap gap-1.5">
            <span
              v-for="hl in activeLandmark.highlights"
              :key="hl"
              class="rounded-lg border border-[var(--border)] bg-[var(--bg-subtle)] px-2.5 py-1 font-mono text-[11px] font-medium text-[var(--text)]"
            >
              {{ hl }}
            </span>
          </div>

          <!-- Real Go Code Preview -->
          <div class="mt-4 overflow-hidden rounded-2xl border border-[var(--border)] bg-[var(--bg-code)]">
            <div
              class="flex items-center justify-between border-b border-emerald-500/15 bg-emerald-500/5 px-3 py-1.5 font-mono text-[10px] text-emerald-300/80"
            >
              <span>go · {{ activeLandmark.id }}.go</span>
              <span>pure go · 0 cgo</span>
            </div>
            <pre class="overflow-x-auto p-3.5 font-mono text-xs leading-relaxed text-emerald-100"><code>{{ activeLandmark.code }}</code></pre>
          </div>
        </div>

        <!-- CTAs -->
        <div class="mt-5 flex flex-wrap items-center gap-2.5">
          <NuxtLink
            :to="`/docs/${activeLandmark.docSlug}`"
            class="inline-flex flex-1 items-center justify-center gap-1.5 rounded-xl bg-[var(--accent)] px-4 py-2.5 text-xs font-bold text-white shadow-sm transition hover:bg-[var(--accent-bright)]"
          >
            Read Trail Guide
            <ArrowRight class="h-3.5 w-3.5" />
          </NuxtLink>
          <NuxtLink
            v-if="activeLandmark.playgroundTab"
            :to="`/playground?tab=${activeLandmark.playgroundTab}`"
            class="inline-flex items-center justify-center gap-1.5 rounded-xl border border-[var(--border-strong)] bg-[var(--bg-subtle)] px-4 py-2.5 text-xs font-bold text-[var(--text)] transition hover:border-[var(--accent)]"
          >
            <Play class="h-3.5 w-3.5 text-[var(--gold)]" />
            Try Playground
          </NuxtLink>
        </div>
      </div>
    </div>
  </section>
</template>
