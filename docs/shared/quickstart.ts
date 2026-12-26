// Share literal commands between the homepage, the agent endpoint and the
// executable smoke test. Keep the dry run and the write in separate steps.
export const forestModule = 'github.com/nuulabhq/goforest'

export function publishedStarters(release: string) {
  if (!/^v\d+\.\d+\.\d+$/.test(release)) throw new Error('Expected a published Forest version')
  const cli = 'go run ' + forestModule + '/cmd/forest@' + release
  const generate = cli + ' generate resource Order --pagination --validation --tests'
  return [
    {
      id: 'minimal',
      title: 'Start with one Go handler',
      description: 'Create a net/http service and run its in-process test. Open cedar/main.go to edit the handler.',
      steps: [
        { label: 'Create and test', command: cli + ' new cedar --module example.org/cedar --starter minimal --verify' },
      ],
      run: 'cd cedar && go run .',
      check: 'curl -fsS http://127.0.0.1:8080/hello',
      expect: 'Hello, Forest!',
      guide: '/docs/getting-started/install',
    },
    {
      id: 'orders',
      title: 'Generate five CRUD routes',
      description: 'Use the API starter for automatic registration. Orders are public and kept in memory. Add authorization and storage before deployment.',
      steps: [
        { label: 'Create the app and preview changes', command: cli + ' new shop --module example.org/shop --starter api --verify &&\ncd shop &&\n' + generate + ' --dry-run' },
        { label: 'Check for WOULD REGISTER main.go, then generate and test from shop', command: generate + ' &&\ngo test ./...' },
      ],
      run: 'go run .',
      check: 'curl -fsS http://127.0.0.1:8080/api/orders',
      expect: 'An empty items array and a total of 0.',
      guide: '/docs/cli-deployment/resource-generation',
    },
  ]
}
