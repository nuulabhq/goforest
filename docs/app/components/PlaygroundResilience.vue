<script setup lang="ts">
import { ShieldAlert, ShieldCheck, RefreshCw, Zap, KeyRound, RotateCcw } from 'lucide-vue-next'

import { breakerProgram } from '../lib/playgrounds/simulations'
import CopyButton from '../lib/playgrounds/CopyButton.vue'
import PreviewCode from '../lib/playgrounds/PreviewCode.vue'

const route = useRoute()
const router = useRouter()
type CBState = 'CLOSED' | 'OPEN' | 'HALF_OPEN'

interface EventLog {
  id: number
  ts: string
  status: 'ok' | 'retry' | 'open' | 'fallback' | 'replay'
  message: string
}

const cbState = ref<CBState>('CLOSED')
const initial = Number(route.query.threshold)
const failureThreshold = ref(Number.isInteger(initial) && initial >= 1 && initial <= 8 ? initial : 3)
const consecutiveFailures = ref(0)
const retriesEnabled = ref(route.query.retry !== '0')
const fallbackEnabled = ref(route.query.fallback !== '0')
const query = computed(() => ({
  tab: 'resilience', threshold: failureThreshold.value, retry: Number(retriesEnabled.value), fallback: Number(fallbackEnabled.value),
}))
watch(query, q => router.replace({ query: q }))
const program = computed(() => breakerProgram(failureThreshold.value, retriesEnabled.value, fallbackEnabled.value))
const idempotencyKey = ref('idem_order_8942')
const idempotencyCache = ref<Record<string, string>>({})
const bulkheadActive = ref(0)
const bulkheadMax = ref(3)
const logs = ref<EventLog[]>([])
let seq = 1

function addLog(status: EventLog['status'], message: string) {
  const ts = new Date().toLocaleTimeString([], { hour12: false, hour: '2-digit', minute: '2-digit', second: '2-digit' })
  logs.value.unshift({ id: seq++, ts, status, message })
  if (logs.value.length > 12) logs.value.pop()
}

function sendCall(outcome: 'success' | 'fail' | 'duplicate') {
  if (outcome === 'duplicate') {
    if (idempotencyCache.value[idempotencyKey.value]) {
      addLog('replay', `Idempotency-Key "${idempotencyKey.value}" HIT → 201 Created cached replay (Idempotent-Replayed: true)`)
    } else {
      idempotencyCache.value[idempotencyKey.value] = '{"receipt":"rcpt_42","total":4900}'
      addLog('ok', `Idempotency-Key "${idempotencyKey.value}" committed → stored the receipt for replay`)
    }
    return
  }

  if (cbState.value === 'OPEN') {
    if (fallbackEnabled.value) {
      addLog('fallback', 'Circuit open. The fallback returned a cached receipt.')
    } else {
      addLog('open', 'Circuit OPEN → resilience.ErrCircuitOpen (503 Service Unavailable)')
    }
    return
  }

  if (bulkheadActive.value >= bulkheadMax.value) {
    addLog('open', 'All slots are busy. The bulkhead rejected this call.')
    return
  }
  bulkheadActive.value++
  setTimeout(() => {
    bulkheadActive.value = Math.max(0, bulkheadActive.value - 1)
  }, 550)

  if (outcome === 'success') {
    consecutiveFailures.value = 0
    if (cbState.value === 'HALF_OPEN') {
      cbState.value = 'CLOSED'
      addLog('ok', 'HALF_OPEN probe succeeded → Circuit transitioned back to CLOSED ✓')
    } else {
      addLog('ok', 'Upstream 200 OK (14ms) · Bulkhead slot released cleanly')
    }
    return
  }

  const attempts = retriesEnabled.value ? 2 : 1
  for (let attempt = 1; attempt <= attempts; attempt++) {
    consecutiveFailures.value++
    if (cbState.value === 'HALF_OPEN' || consecutiveFailures.value >= failureThreshold.value) {
      cbState.value = 'OPEN'
      addLog('open', 'Upstream failed. Circuit opened and further attempts will be rejected.')
      break
    }
    addLog('retry', 'Attempt ' + attempt + ' failed. ' + consecutiveFailures.value + ' consecutive failures.')
  }
  if (fallbackEnabled.value) addLog('fallback', 'Returned the cached receipt')
}

function probeHalfOpen() {
  cbState.value = 'HALF_OPEN'
  addLog('retry', 'Cooldown elapsed → Circuit moved to HALF_OPEN (next request is canary probe)')
}

function resetAll() {
  cbState.value = 'CLOSED'
  consecutiveFailures.value = 0
  bulkheadActive.value = 0
  idempotencyCache.value = {}
  logs.value = []
}
</script>

<template>
  <div class="space-y-5">
    <div class="flex flex-wrap items-center justify-between gap-4 rounded-2xl border border-[var(--border)] bg-[var(--bg-subtle)]/50 p-4">
      <div class="flex items-center gap-3">
        <LandmarkBadge landmark="bridge" :size="48" />
        <div>
          <h3 class="text-base font-extrabold text-[var(--text)]">Resilience Circuit Breaker &amp; Idempotency Simulator</h3>
          <p class="text-xs text-[var(--text-muted)]">
            Local simulation. The breaker counts each failed attempt, including a retry. Timings and responses are illustrative. Links share settings only.
          </p>
        </div>
      </div>

      <CopyButton :text="router.resolve({ query }).href" label="Copy settings link" link />
      <button
        type="button"
        class="inline-flex cursor-pointer items-center gap-1.5 rounded-xl border border-[var(--border)] bg-[var(--bg-elevated)] px-3 py-1.5 text-xs font-semibold text-[var(--text-muted)] hover:text-[var(--text)]"
        @click="resetAll"
      >
        <RotateCcw class="h-3.5 w-3.5" /> Reset
      </button>
    </div>

    <!-- Live Circuit State Telemetry Cards -->
    <div class="grid gap-3 sm:grid-cols-3">
      <div class="rounded-2xl border border-[var(--border)] bg-[var(--bg-elevated)] p-4">
        <div class="text-[11px] font-mono uppercase tracking-wider text-[var(--text-muted)]">Circuit Breaker</div>
        <div class="mt-1.5 flex items-center gap-2">
          <ShieldCheck v-if="cbState === 'CLOSED'" class="h-5 w-5 text-emerald-400" />
          <ShieldAlert v-else class="h-5 w-5" :class="cbState === 'OPEN' ? 'text-rose-400' : 'text-amber-400'" />
          <span
            class="font-mono text-lg font-extrabold"
            :class="
              cbState === 'CLOSED' ? 'text-emerald-400' : cbState === 'OPEN' ? 'text-rose-400' : 'text-amber-400'
            "
          >
            {{ cbState }}
          </span>
        </div>
        <p class="mt-1 text-xs text-[var(--text-muted)]">
          Consecutive failures: <strong class="text-[var(--text)]">{{ consecutiveFailures }} / {{ failureThreshold }}</strong>
        </p>
      </div>

      <div class="rounded-2xl border border-[var(--border)] bg-[var(--bg-elevated)] p-4">
        <div class="text-[11px] font-mono uppercase tracking-wider text-[var(--text-muted)]">Bulkhead Concurrency</div>
        <div class="mt-1.5 font-mono text-lg font-extrabold text-[var(--text)]">
          {{ bulkheadActive }} / {{ bulkheadMax }} <span class="text-xs font-normal text-[var(--text-muted)]">in-flight</span>
        </div>
        <div class="mt-2 h-2 w-full overflow-hidden rounded-full bg-[var(--bg-subtle)]">
          <div
            class="h-full rounded-full bg-emerald-400 transition-all duration-300"
            :style="{ width: `${(bulkheadActive / bulkheadMax) * 100}%` }"
          />
        </div>
      </div>

      <div class="rounded-2xl border border-[var(--border)] bg-[var(--bg-elevated)] p-4">
        <div class="text-[11px] font-mono uppercase tracking-wider text-[var(--text-muted)]">Idempotency Store</div>
        <div class="mt-1.5 flex items-center gap-1.5 font-mono text-sm font-bold text-[var(--gold)]">
          <KeyRound class="h-4 w-4" />
          {{ idempotencyKey }}
        </div>
        <p class="mt-1 text-xs text-[var(--text-muted)]">
          Status:
          <strong class="text-[var(--text)]">
            {{ idempotencyCache[idempotencyKey] ? 'Cached (Will Replay)' : 'Fresh Key' }}
          </strong>
        </p>
      </div>
    </div>

    <!-- Action Controls -->
    <div class="flex flex-wrap items-center gap-2.5 rounded-2xl border border-[var(--border)] bg-[var(--bg-elevated)] p-4">
      <button
        type="button"
        class="inline-flex cursor-pointer items-center gap-1.5 rounded-xl bg-emerald-500 px-3.5 py-2 text-xs font-bold text-emerald-950 transition hover:bg-emerald-400 active:scale-95"
        @click="sendCall('success')"
      >
        <Zap class="h-3.5 w-3.5" /> Send Healthy Request (200)
      </button>

      <button
        type="button"
        class="inline-flex cursor-pointer items-center gap-1.5 rounded-xl bg-rose-500/90 px-3.5 py-2 text-xs font-bold text-white transition hover:bg-rose-400 active:scale-95"
        @click="sendCall('fail')"
      >
        <ShieldAlert class="h-3.5 w-3.5" /> Inject Upstream Failure (502)
      </button>

      <button
        v-if="cbState === 'OPEN'"
        type="button"
        class="inline-flex cursor-pointer items-center gap-1.5 rounded-xl bg-amber-400 px-3.5 py-2 text-xs font-bold text-amber-950 transition hover:bg-amber-300"
        @click="probeHalfOpen"
      >
        <RefreshCw class="h-3.5 w-3.5" /> Advance to HALF_OPEN
      </button>

      <button
        type="button"
        class="inline-flex cursor-pointer items-center gap-1.5 rounded-xl border border-[var(--border-strong)] bg-[var(--bg-subtle)] px-3.5 py-2 text-xs font-bold text-[var(--text)] transition hover:border-[var(--gold)]"
        @click="sendCall('duplicate')"
      >
        <KeyRound class="h-3.5 w-3.5 text-[var(--gold)]" /> Send Idempotent POST
      </button>

      <div class="ml-auto flex flex-wrap items-center gap-4 text-xs">
        <label>Failure threshold
          <select v-model.number="failureThreshold" class="rounded border border-[var(--border)] bg-[var(--bg)] px-2 py-1" @change="resetAll">
            <option v-for="n in 8" :key="n" :value="n">{{ n }}</option>
          </select>
        </label>
        <label class="inline-flex cursor-pointer items-center gap-1.5 text-[var(--text-muted)]">
          <input v-model="retriesEnabled" type="checkbox" class="accent-emerald-500" />
          Exponential Retry
        </label>
        <label class="inline-flex cursor-pointer items-center gap-1.5 text-[var(--text-muted)]">
          <input v-model="fallbackEnabled" type="checkbox" class="accent-emerald-500" />
          Stale Fallback
        </label>
      </div>
    </div>

    <!-- Live Event Timeline -->
    <div class="overflow-hidden rounded-2xl border border-[var(--border)] bg-[var(--bg-code)]">
      <div class="border-b border-emerald-500/15 bg-emerald-500/5 px-4 py-2 font-mono text-[11px] text-emerald-300">
        Simulated policy events
      </div>
      <div class="max-h-60 divide-y divide-white/5 overflow-y-auto p-3 font-mono text-xs">
        <div v-if="!logs.length" class="py-8 text-center text-emerald-200/50">
          Click a button above to fire requests through Forest's resilience pipeline.
        </div>
        <div v-for="entry in logs" :key="entry.id" class="flex items-start gap-3 py-2">
          <span class="shrink-0 text-emerald-300/50">{{ entry.ts }}</span>
          <span
            class="shrink-0 rounded px-1.5 py-0.5 text-[10px] font-bold uppercase"
            :class="{
              'bg-emerald-500/20 text-emerald-300': entry.status === 'ok',
              'bg-amber-500/20 text-amber-300': entry.status === 'retry' || entry.status === 'fallback',
              'bg-rose-500/20 text-rose-300': entry.status === 'open',
              'bg-sky-500/20 text-sky-300': entry.status === 'replay',
            }"
          >
            {{ entry.status }}
          </span>
          <span class="text-emerald-100">{{ entry.message }}</span>
        </div>
      </div>
    </div>
    <p class="text-sm">Save as <code>main.go</code> in a module with Forest installed, then run <code>go run main.go</code>. Repeated failures open the circuit. <NuxtLink class="underline" to="/reference/resilience#NewPolicy">NewPolicy</NuxtLink></p>
    <PreviewCode title="Reproduce a failure sequence in Go" :code="program" label="Copy Go" />
  </div>
</template>
