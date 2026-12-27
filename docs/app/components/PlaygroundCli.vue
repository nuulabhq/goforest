<script setup lang="ts">
import { FileCode, FolderTree } from 'lucide-vue-next'
import {
  cliCommand, cliError, cliSetup, defaultProject, greeting, greetingPath, scaffoldFile, starterChoices, starterOptions,
} from '../lib/playgrounds/cli'
import templates from '../lib/playgrounds/cli-files.json'
import CopyButton from '../lib/playgrounds/CopyButton.vue'
import PreviewCode from '../lib/playgrounds/PreviewCode.vue'

const route = useRoute()
const router = useRouter()
const project = ref(typeof route.query.project === 'string' ? route.query.project : defaultProject)
const modulePath = ref(typeof route.query.module === 'string' ? route.query.module : '')
const files = Object.keys(templates) as (keyof typeof templates)[]
const selectedFile = ref(files.find(path => path === route.query.file) ?? 'main.go')
const fields = { database: 'Database', orm: 'Query layer', auth: 'Authentication', frontend: 'Frontend' } as const
const options = ref(starterOptions(route.query))
const hasDatabase = computed(() => options.value.database !== 'none')
const customized = computed(() => hasDatabase.value || options.value.auth !== 'none'
  || options.value.frontend !== 'none' || options.value.docker)
watch(hasDatabase, enabled => {
  if (!enabled) options.value.orm = 'forest'
})

const error = computed(() => cliError(project.value, modulePath.value))
const command = computed(() => cliCommand(project.value, modulePath.value, options.value))
const content = computed(() => scaffoldFile(templates[selectedFile.value], project.value, modulePath.value))
const release = templates['go.mod'].trim().split(' ').at(-1)
const query = computed(() => ({
  tab: 'cli',
  project: project.value,
  module: modulePath.value || undefined,
  file: customized.value ? undefined : selectedFile.value,
  database: hasDatabase.value ? options.value.database : undefined,
  orm: hasDatabase.value ? options.value.orm : undefined,
  auth: options.value.auth === 'none' ? undefined : options.value.auth,
  frontend: options.value.frontend === 'none' ? undefined : options.value.frontend,
  docker: options.value.docker ? '1' : undefined,
}))
const sharePath = computed(() => router.resolve({ query: query.value }).href)
watch(query, value => {
  if (!error.value) router.replace({ query: value })
})
</script>

<template>
  <div class="space-y-5">
    <div class="flex flex-wrap items-center justify-between gap-4">
      <div class="min-w-0 flex-1 basis-64">
        <h2 class="font-extrabold text-[var(--text)]">Preview a Forest project</h2>
        <p class="mt-1 text-sm leading-relaxed text-[var(--text-muted)]">
          Install the Forest {{ release }} CLI to use these options.
          <template v-if="options.frontend === 'noxid'">Noxid also requires a compiler with Forest support.</template>
          Run the command below in a fresh directory,
          or try the <NuxtLink to="/docs/cli-deployment#start-with-the-project-wizard" class="font-semibold underline underline-offset-4">terminal wizard</NuxtLink>
          to choose a port or create an MCP server.
        </p>
      </div>
      <CopyButton v-if="!error" :text="sharePath" label="Copy link" link />
    </div>

    <div class="grid gap-4 sm:grid-cols-2">
      <label class="min-w-0 text-sm font-semibold text-[var(--text)]">
        Project name
        <input
          v-model="project"
          type="text"
          maxlength="80"
          autocomplete="off"
          spellcheck="false"
          autocapitalize="none"
          class="mt-1.5 w-full rounded-xl border border-[var(--border)] bg-[var(--bg-subtle)] px-3 py-2 font-mono text-base font-normal"
        />
      </label>
      <label class="min-w-0 text-sm font-semibold text-[var(--text)]">
        Go module path <span class="font-normal text-[var(--text-muted)]">(optional)</span>
        <input
          v-model="modulePath"
          type="text"
          maxlength="255"
          autocomplete="off"
          spellcheck="false"
          autocapitalize="none"
          :placeholder="project"
          class="mt-1.5 w-full rounded-xl border border-[var(--border)] bg-[var(--bg-subtle)] px-3 py-2 font-mono text-base font-normal"
        />
        <span class="mt-1.5 block text-xs font-normal text-[var(--text-muted)]">
          Try <code>example.com/team/timber-api</code> or leave blank to use the project name.
        </span>
      </label>
    </div>

    <div class="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
      <label v-for="(label, key) in fields" :key="key" class="min-w-0 text-sm font-semibold text-[var(--text)]">
        {{ label }}
        <select
          v-model="options[key]"
          :disabled="key === 'orm' && !hasDatabase"
          class="mt-1.5 w-full rounded-xl border border-[var(--border)] bg-[var(--bg-subtle)] px-3 py-2 text-base font-normal disabled:opacity-60"
        >
          <option v-for="(title, value) in starterChoices[key]" :key="value" :value="value">{{ title }}</option>
        </select>
      </label>
    </div>
    <div class="flex flex-wrap items-center justify-between gap-2 text-sm font-semibold">
      <label class="flex min-h-9 cursor-pointer items-center gap-2 text-[var(--text)]">
        <input v-model="options.docker" type="checkbox" class="size-4 accent-[var(--accent)]" />
        Include Dockerfile and Compose
      </label>
      <button
        v-if="customized"
        type="button"
        class="min-h-9 cursor-pointer text-[var(--accent-bright)] underline underline-offset-4"
        @click="options = starterOptions()"
      >
        Reset options and preview default files
      </button>
    </div>

    <p v-if="error" role="alert" class="text-sm font-medium text-[var(--text)]">{{ error }}</p>
    <template v-else>
      <PreviewCode title="Create the project" :code="command" label="Copy command" wrap />

      <div v-if="customized" class="space-y-2 rounded-2xl border border-[var(--border)] p-4 text-sm leading-relaxed text-[var(--text-muted)]">
        <h3 class="font-bold text-[var(--text)]">What the CLI adds</h3>
        <p v-if="hasDatabase">
          <code>/api/trails</code> serves paginated results using {{ starterChoices.orm[options.orm] }}.
          <template v-if="options.database === 'sqlite'">SQLite creates <code>forest.db</code> locally.</template>
          <template v-else>
            Export <code>DATABASE_URL</code> for a development database before running
            <NuxtLink to="/docs/cli-deployment/database-commands" class="font-semibold underline underline-offset-4">migrations</NuxtLink>.
            Use a {{ options.database === 'postgres' ? 'PostgreSQL URL' : 'MySQL DSN' }}{{ options.docker ? ' reachable from the container' : '' }}.
          </template>
        </p>
        <p v-if="options.auth !== 'none'">
          {{ starterChoices.auth[options.auth] }} protects <code>/api/me</code>. The CLI generates credentials locally in
          <code>.env</code>. Keep that file private.
        </p>
        <p v-if="options.frontend !== 'none'">
          Visit <code>http://localhost:8080/</code> for the {{ starterChoices.frontend[options.frontend] }} greeting form.
        </p>
        <p v-if="options.frontend === 'noxid'">
          <NuxtLink to="/docs/http-controllers/frontends#noxid" class="font-semibold underline">Set up the Noxid compiler</NuxtLink>
          and use <code>--verify</code> to build the frontend and test Go in one step.
          Edit the native <code>FOREST</code> resource in <code>web/src/App.nox</code>. Its SDK schema lives in <code>web/src/forest.schema.json</code>.
        </p>
        <p v-if="options.docker">The Dockerfile and <code>compose.yaml</code> let you run the app in a container.</p>
        <NuxtLink to="/docs/cli-deployment/starter-options" class="inline-block font-semibold text-[var(--accent-bright)]">
          Explore starter files and setup →
        </NuxtLink>
      </div>
      <div v-else class="grid gap-4 lg:grid-cols-[minmax(0,1fr)_minmax(0,2fr)]">
        <div class="min-w-0 space-y-1 rounded-2xl border border-[var(--border)] p-3">
          <div class="flex items-center gap-2 px-2 py-1 font-mono text-xs font-semibold text-[var(--text-muted)]">
            <FolderTree class="size-4 shrink-0" aria-hidden="true" />
            <span class="[overflow-wrap:anywhere]">{{ project }}/</span>
          </div>
          <button
            v-for="path in files"
            :key="path"
            type="button"
            :aria-pressed="selectedFile === path"
            class="flex min-h-10 w-full cursor-pointer items-center gap-2 rounded-xl px-2 py-2 text-left font-mono text-xs transition"
            :class="selectedFile === path
              ? 'bg-[var(--accent-soft)] font-bold text-[var(--accent-bright)]'
              : 'text-[var(--text-muted)] hover:bg-[var(--bg-subtle)] hover:text-[var(--text)]'"
            @click="selectedFile = path"
          >
            <FileCode class="size-4 shrink-0" aria-hidden="true" />
            <span class="[overflow-wrap:anywhere]">{{ path }}</span>
          </button>
        </div>
        <PreviewCode :title="selectedFile" :code="content" label="Copy file" />
      </div>

      <div class="space-y-2 text-sm leading-relaxed text-[var(--text-muted)]">
        <h3 class="font-bold text-[var(--text)]">Start the server with Go 1.26 or newer</h3>
        <p>
          Run <code>cd {{ project }}</code> first.
          <template v-if="options.docker">Choose either local Go or Docker Compose. Both use port 8080.</template>
        </p>
        <p v-if="!customized">
          The older v0.5.0 CLI wrote v0.1.0 into <code>go.mod</code>.
          If you see that older pin, run
          <code class="[overflow-wrap:anywhere]">go get github.com/nuulabhq/goforest@{{ release }}</code>
          before the commands below. The preview uses the corrected source template.
        </p>
      </div>
      <div class="grid gap-4" :class="options.docker ? 'lg:grid-cols-3' : 'lg:grid-cols-2'">
        <PreviewCode :title="options.docker ? 'With Go' : 'In the project directory'" :code="cliSetup(options)" label="Copy commands" wrap />
        <PreviewCode v-if="options.docker" title="With Docker Compose" :code="cliSetup(options, true)" label="Copy Compose" wrap />
        <PreviewCode title="In a second terminal" :code="'curl http://localhost:8080' + greetingPath" label="Copy curl" wrap>
          <p class="border-t border-emerald-500/15 px-4 py-3 font-mono text-xs text-emerald-200">
            {{ JSON.stringify({ message: greeting }) }}
          </p>
        </PreviewCode>
      </div>
      <p class="text-sm leading-relaxed text-[var(--text-muted)]">
        Open <code>http://localhost:8080/docs</code> to explore the API. Try changing the name in the request or editing
        <code>Service.Hello</code> in the greeting module and restarting the server.
      </p>
    </template>
  </div>
</template>
