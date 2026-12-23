import { spawnSync } from 'node:child_process'
import { expect, it } from 'vitest'
import { skeletonTemplates } from './skeleton-templates'

// `make check-starters CONTEXT=<kubectl context>`. One kubectl call for all of
// them: it loads the cluster's schemas each time, which is slow with many CRDs.
const context = process.env.STARTER_CONTEXT

it.skipIf(!context)('every starter the cluster serves passes a server dry run', () => {
  // Exits non-zero when any aggregated API is down, and still lists the rest.
  const discovery = spawnSync('kubectl', ['--context', context!, 'api-resources', '--no-headers'], { encoding: 'utf8' })
  const served = new Set(
    discovery.stdout
      .split('\n')
      .map(line => line.trim().split(/\s+/).slice(-3))
      .map(([apiVersion, , kind]) => `${apiVersion}/${kind}`),
  )
  const isServed = ([key, template]: [string, string]) =>
    served.has(`${/^apiVersion: (.+)$/m.exec(template)![1]}/${key.split('/')[1]}`)
  const starters = Object.entries(skeletonTemplates)
  const checked = starters.filter(isServed)
  expect(checked.length, `no starter kinds found: ${discovery.stderr}`).toBeGreaterThan(0)
  console.log(`checked: ${checked.map(([key]) => key).join(', ')}\nnot listed by the cluster: ${starters.filter(s => !isServed(s)).map(([key]) => key).join(', ') || 'none'}\n${discovery.stderr}`)

  const run = Date.now().toString(36)
  const manifests = checked.map(([, template]) =>
    template.replace(/^ {2}name: .*$/m, `$&-${run}`).replace(/^( {2}namespace): .*$/m, '$1: default').replace('<backup-method>', 'barmanObjectStore').replace('<endpoint-ip>', '10.0.0.10').replace(/<[a-z-]+>/g, 'default'))
  const { status, stdout, stderr } = spawnSync(
    'kubectl',
    ['--context', context!, 'create', '--dry-run=server', '--validate=strict', '-f', '-'],
    { input: manifests.join('\n---\n'), encoding: 'utf8' },
  )
  expect(status, stderr).toBe(0)
  expect(stdout.match(/ created \(server dry run\)$/gm)).toHaveLength(checked.length)
}, 180_000)
