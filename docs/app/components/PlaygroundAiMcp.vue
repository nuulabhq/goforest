<script setup lang="ts">
import { Bot, ShieldCheck, CheckCircle2, XCircle, Coins } from 'lucide-vue-next'

const inputTokens = ref(12000)
const cachedTokens = ref(8000)
const outputTokens = ref(2400)
const budgetLimit = ref(0.05)

const selectedScope = ref<'mcp:read' | 'mcp:write' | 'mcp:admin'>('mcp:write')
const hitlStatus = ref<'pending' | 'approved' | 'rejected'>('pending')

// Example per-1M pricing matching Forest ai.ModelPricing
const inputPricePerM = 1.25
const cachedPricePerM = 0.31
const outputPricePerM = 5.0

const computedCost = computed(() => {
  const billableInput = Math.max(0, inputTokens.value - cachedTokens.value)
  const cost =
    (billableInput / 1_000_000) * inputPricePerM +
    (cachedTokens.value / 1_000_000) * cachedPricePerM +
    (outputTokens.value / 1_000_000) * outputPricePerM
  return Number(cost.toFixed(5))
})

const withinBudget = computed(() => computedCost.value <= budgetLimit.value)

const rfc9728Metadata = computed(() =>
  JSON.stringify(
    {
      resource: 'https://api.forest.example/mcp',
      authorization_servers: ['https://auth.forest.example'],
      scopes_supported: ['mcp:read', 'mcp:write', 'mcp:admin'],
      active_token_scope: selectedScope.value,
      tool_access: {
        'observe.trace_inspect': true,
        'billing.issue_refund': selectedScope.value !== 'mcp:read',
        'infra.rotate_keys': selectedScope.value === 'mcp:admin',
      },
    },
    null,
    2,
  ),
)
</script>

<template>
  <div class="space-y-5">
    <div class="flex flex-wrap items-center justify-between gap-4 rounded-2xl border border-[var(--border)] bg-[var(--bg-subtle)]/50 p-4">
      <div class="flex items-center gap-3">
        <LandmarkBadge landmark="watchtower" :size="48" />
        <div>
          <h3 class="text-base font-extrabold text-[var(--text)]">AI Token Budget, HITL Ledger &amp; MCP OAuth 2.1 Tester</h3>
          <p class="text-xs text-[var(--text-muted)]">
            Simulate Forest's <code>ai.BudgetTracker</code>, Human-in-the-Loop tool approvals, and RFC 9728 MCP OAuth scopes.
          </p>
        </div>
      </div>
    </div>

    <div class="grid gap-5 lg:grid-cols-2">
      <!-- AI Budget & Pricing Calculator -->
      <div class="space-y-4 rounded-2xl border border-[var(--border)] bg-[var(--bg-elevated)] p-5">
        <div class="flex items-center justify-between">
          <h4 class="inline-flex items-center gap-2 text-sm font-bold text-[var(--text)]">
            <Coins class="h-4 w-4 text-[var(--gold)]" />
            AI Pricing &amp; Budget Guard
          </h4>
          <span
            class="rounded-full px-2.5 py-0.5 font-mono text-[11px] font-bold"
            :class="withinBudget ? 'bg-emerald-500/15 text-emerald-400' : 'bg-rose-500/20 text-rose-400'"
          >
            {{ withinBudget ? 'ALLOWED' : 'ai.ErrBudgetExceeded' }}
          </span>
        </div>

        <div class="space-y-3 text-xs">
          <div>
            <div class="flex justify-between font-mono">
              <span class="text-[var(--text-muted)]">Input Tokens</span>
              <span class="font-bold text-[var(--text)]">{{ inputTokens.toLocaleString() }}</span>
            </div>
            <input v-model.number="inputTokens" type="range" min="1000" max="100000" step="1000" class="mt-1 w-full accent-emerald-500" />
          </div>

          <div>
            <div class="flex justify-between font-mono">
              <span class="text-[var(--text-muted)]">Prompt-Cached Tokens (75% off)</span>
              <span class="font-bold text-emerald-400">{{ Math.min(cachedTokens, inputTokens).toLocaleString() }}</span>
            </div>
            <input v-model.number="cachedTokens" type="range" min="0" :max="inputTokens" step="1000" class="mt-1 w-full accent-emerald-500" />
          </div>

          <div>
            <div class="flex justify-between font-mono">
              <span class="text-[var(--text-muted)]">Output Tokens</span>
              <span class="font-bold text-[var(--text)]">{{ outputTokens.toLocaleString() }}</span>
            </div>
            <input v-model.number="outputTokens" type="range" min="200" max="20000" step="200" class="mt-1 w-full accent-emerald-500" />
          </div>

          <div>
            <div class="flex justify-between font-mono">
              <span class="text-[var(--text-muted)]">Tenant Budget Cap (USD)</span>
              <span class="font-bold text-[var(--gold)]">${{ budgetLimit.toFixed(3) }}</span>
            </div>
            <input v-model.number="budgetLimit" type="range" min="0.005" max="0.2" step="0.005" class="mt-1 w-full accent-amber-400" />
          </div>
        </div>

        <div class="rounded-xl border border-[var(--border)] bg-[var(--bg-subtle)] p-3.5 font-mono text-xs">
          <div class="flex items-center justify-between">
            <span class="text-[var(--text-muted)]">Computed Run Cost:</span>
            <span class="text-base font-extrabold text-[var(--text)]">${{ computedCost.toFixed(5) }}</span>
          </div>
        </div>

        <!-- HITL Approval Card -->
        <div class="rounded-xl border border-[var(--border-strong)] bg-[var(--bg-subtle)]/60 p-4">
          <div class="flex items-center justify-between">
            <span class="inline-flex items-center gap-1.5 text-xs font-bold text-[var(--text)]">
              <Bot class="h-4 w-4 text-[var(--accent-bright)]" />
              ToolLoopAgent HITL Gate
            </span>
            <span class="font-mono text-[10px] uppercase text-[var(--gold)]">billing.issue_refund($149)</span>
          </div>
          <p class="mt-1 text-xs text-[var(--text-muted)]">
            High-risk tool paused in <code>ai.ApprovalLedger</code> awaiting human reviewer decision:
          </p>
          <div class="mt-3 flex items-center gap-2">
            <button
              type="button"
              class="inline-flex cursor-pointer items-center gap-1 rounded-lg bg-emerald-500 px-3 py-1.5 text-xs font-bold text-emerald-950 hover:bg-emerald-400"
              @click="hitlStatus = 'approved'"
            >
              <CheckCircle2 class="h-3.5 w-3.5" /> Approve Tool
            </button>
            <button
              type="button"
              class="inline-flex cursor-pointer items-center gap-1 rounded-lg bg-rose-500/85 px-3 py-1.5 text-xs font-bold text-white hover:bg-rose-400"
              @click="hitlStatus = 'rejected'"
            >
              <XCircle class="h-3.5 w-3.5" /> Reject
            </button>
            <span class="ml-auto font-mono text-xs font-bold capitalize" :class="hitlStatus === 'approved' ? 'text-emerald-400' : hitlStatus === 'rejected' ? 'text-rose-400' : 'text-amber-400'">
              {{ hitlStatus }}
            </span>
          </div>
        </div>
      </div>

      <!-- MCP OAuth 2.1 + RFC 9728 Inspector -->
      <div class="space-y-4 rounded-2xl border border-[var(--border)] bg-[var(--bg-elevated)] p-5">
        <div class="flex items-center justify-between">
          <h4 class="inline-flex items-center gap-2 text-sm font-bold text-[var(--text)]">
            <ShieldCheck class="h-4 w-4 text-[var(--accent-bright)]" />
            MCP OAuth 2.1 &amp; RFC 9728 Metadata
          </h4>
        </div>

        <div class="flex flex-wrap gap-2">
          <button
            v-for="sc in (['mcp:read', 'mcp:write', 'mcp:admin'] as const)"
            :key="sc"
            type="button"
            class="cursor-pointer rounded-xl border px-3 py-1.5 font-mono text-xs font-bold transition"
            :class="
              selectedScope === sc
                ? 'border-[var(--accent-bright)] bg-[var(--accent)] text-white'
                : 'border-[var(--border)] bg-[var(--bg-subtle)] text-[var(--text-muted)]'
            "
            @click="selectedScope = sc"
          >
            {{ sc }}
          </button>
        </div>

        <div class="overflow-hidden rounded-2xl border border-[var(--border)] bg-[var(--bg-code)]">
          <div class="border-b border-emerald-500/15 bg-emerald-500/5 px-4 py-2 font-mono text-[11px] text-emerald-300">
            GET /.well-known/oauth-protected-resource
          </div>
          <pre class="overflow-x-auto p-4 font-mono text-xs leading-relaxed text-emerald-100"><code>{{ rfc9728Metadata }}</code></pre>
        </div>
      </div>
    </div>
  </div>
</template>
