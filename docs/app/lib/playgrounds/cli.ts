export const defaultProject = 'acme-api'
export const greetingPath = '/api/greetings/Gopher'
export const greeting = 'Timber, Gopher! Welcome to Forest.'

export const starterChoices = {
  database: { none: 'None', sqlite: 'SQLite', postgres: 'PostgreSQL', mysql: 'MySQL' },
  orm: { forest: 'Forest ORM', sql: 'database/sql' },
  auth: { none: 'None', jwt: 'JWT', 'api-key': 'API key' },
  frontend: { none: 'API only', html: 'HTML', vue: 'Vue', react: 'React', noxid: 'Noxid' },
} as const

// Accept only individual, known values from a shared link. Never interpolate a
// raw query parameter into a shell command or copy unknown keys into a link.
function choice<T extends Record<string, string>>(labels: T, raw: unknown, fallback: keyof T): keyof T {
  return typeof raw === 'string' && Object.hasOwn(labels, raw) ? raw as keyof T : fallback
}

export function starterOptions(input: Record<string, unknown> = {}) {
  const database = choice(starterChoices.database, input.database, 'none')
  return {
    database,
    orm: choice(starterChoices.orm, database === 'none' ? undefined : input.orm, 'forest'),
    auth: choice(starterChoices.auth, input.auth, 'none'),
    frontend: choice(starterChoices.frontend, input.frontend, 'none'),
    docker: input.docker === true || input.docker === '1' || input.docker === 'true',
  }
}

type Options = Partial<ReturnType<typeof starterOptions>>

// The command is pasted directly into a terminal. Offer portable directory
// names and plain Go import paths, with no shell quoting or local path syntax.
const projectName = /^[A-Za-z0-9][A-Za-z0-9_-]*$/
const pathElement = /^[A-Za-z0-9_-]+(?:\.[A-Za-z0-9_-]+)*$/

export function cliError(project: string, modulePath: string) {
  if (!projectName.test(project) || project.length > 80) {
    return 'Use up to 80 letters, numbers, underscores or hyphens. Start with a letter or number.'
  }
  if (!modulePath) return ''
  if (modulePath.length > 255 || !/^[A-Za-z0-9]/.test(modulePath)
    || !modulePath.split('/').every(part => pathElement.test(part))
    || modulePath === 'github.com/nuulabhq/goforest') {
    return 'Use a Go module path such as example.com/team/timber-api. Leave it blank to use the project name.'
  }
  return ''
}

export function cliCommand(project: string, modulePath: string, options?: Options) {
  if (cliError(project, modulePath)) return ''
  const { database, orm, auth, frontend, docker } = starterOptions(options)
  const args = ['forest', 'new', project]
  if (modulePath) args.push('--module', modulePath)
  if (database !== 'none') args.push('--database', database, '--orm', orm)
  if (auth !== 'none') args.push('--auth', auth)
  if (frontend !== 'none') args.push('--frontend', frontend)
  if (docker) args.push('--docker')
  return args.join(' ')
}

export function cliSetup(options: Options, compose = false) {
  const { database, frontend } = starterOptions(options)
  const steps = ['go mod tidy']
  if (database === 'postgres' || database === 'mysql') {
    steps.push('# Export DATABASE_URL for a development database first')
  }
  if (frontend === 'noxid') {
    steps.push('# Requires Node 24+, pnpm and noxid on PATH or NOXID_BIN / NOXID_DIR')
    steps.push('(cd web && pnpm install && pnpm check && pnpm build)')
  }
  if (compose) {
    steps.push('docker compose build')
    if (database !== 'none') steps.push('docker compose run --rm app migrate')
    steps.push('docker compose up')
  } else {
    if (frontend === 'vue' || frontend === 'react') steps.push('(cd web && pnpm install && pnpm build)')
    steps.push('go test ./...')
    if (database !== 'none') steps.push('go run . migrate')
    steps.push('go run .')
  }
  return steps.join('\n')
}

export function scaffoldFile(template: string, project: string, modulePath: string) {
  const title = project.split(/[-_]+/).map(word => word.charAt(0).toUpperCase() + word.slice(1)).join('')
  return template.replaceAll('{{MODULE}}', modulePath || project)
    .replaceAll('{{PROJECT}}', project)
    .replaceAll('{{TITLE}}', title)
}
