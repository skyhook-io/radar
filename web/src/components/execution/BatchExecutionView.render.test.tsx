import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it, vi } from 'vitest'
import { BatchExecutionFullscreen } from './BatchExecutionView'

const runQueryState = vi.hoisted(() => {
  const state: { isLoading: boolean; error: Error | undefined; runs: object[]; resource: object | undefined } = { isLoading: false, error: undefined, runs: [], resource: undefined }
  return state
})

vi.mock('../../api/client', () => ({
  useResource: () => ({ data: runQueryState.resource }),
  useWorkloadPods: () => ({}),
  useJobSetResources: () => ({ data: undefined, isLoading: false }),
  useWorkloadRuns: () => ({ ...runQueryState, data: { collection: 'runs', runs: runQueryState.runs, total: runQueryState.runs.length, truncated: false } }),
}))

it('keeps CronJob configuration distinct from scheduling and completion', () => {
  const html = renderToStaticMarkup(<BatchExecutionFullscreen
    kind="CronJob" apiKind="cronjobs" namespace="default" name="nightly"
    resource={{ spec: { schedule: '0 * * * *', timeZone: 'UTC', startingDeadlineSeconds: 0 }, status: {} }}
  />)
  expect(html).toContain('Enabled')
  expect(html).toContain('>UTC<')
  expect(html).toContain('>0s<')
})

describe.each(['Job', 'CronJob', 'ScaledJob'])('%s cleanup retention display', (kind) => {
  function render(ttlSecondsAfterFinished?: number) {
    const jobSpec = { ttlSecondsAfterFinished, activeDeadlineSeconds: 60 }
    const spec = kind === 'CronJob'
      ? { jobTemplate: { spec: jobSpec } }
      : kind === 'ScaledJob'
        ? { jobTargetRef: jobSpec }
        : jobSpec
    return renderToStaticMarkup(
      <BatchExecutionFullscreen kind={kind} apiKind={`${kind.toLowerCase()}s`} namespace="default" name="example" resource={{ spec }} />,
    )
  }

  it.each([0, 300])('shows a configured TTL of %i seconds exactly once alongside the definition', (ttl) => {
    const html = render(ttl)
    expect(html.match(/TTL after finish/g)).toHaveLength(1)
    expect(html).toContain(`>${ttl}s<`)
    expect(html).toContain('>Deadline<')
    expect(html).toContain('>60s<')
  })

  it('omits TTL when cleanup retention is unconfigured', () => {
    expect(render()).not.toContain('TTL after finish')
  })
})

it.each(['loading', 'error'])('keeps scheduling evidence visible while run history is %s', (state) => {
  runQueryState.isLoading = state === 'loading'
  runQueryState.error = state === 'error' ? new Error('history unavailable') : undefined
  try {
    const html = renderToStaticMarkup(<BatchExecutionFullscreen kind="CronJob" apiKind="cronjobs" namespace="default" name="nightly" resource={{ spec: {} }} leadContent={<p>Scheduling error reported</p>} />)
    expect(html).toContain('Scheduling error reported')
    if (state === 'error') expect(html).toContain('Run history unavailable')
  } finally {
    runQueryState.isLoading = false
    runQueryState.error = undefined
  }
})

it('shows the settings a run was created with when they differ from the CronJob', () => {
  const jobSpec = (exitCode: number) => ({
    parallelism: 0,
    backoffLimitPerIndex: 1,
    podFailurePolicy: { rules: [{ action: 'FailJob', onExitCodes: { operator: 'In', values: [exitCode] } }] },
    template: { spec: { restartPolicy: 'Never', containers: [{ name: 'worker' }] } },
  })
  const render = (current: number) => renderToStaticMarkup(
    <BatchExecutionFullscreen kind="CronJob" apiKind="cronjobs" namespace="default" name="nightly" resource={{ spec: { jobTemplate: { spec: jobSpec(current) } } }} />,
  )
  runQueryState.runs = [{ kind: 'jobs', group: 'batch', namespace: 'default', name: 'nightly-1', phase: 'Failed', active: false }]
  runQueryState.resource = { kind: 'Job', spec: { ...jobSpec(42), backoffLimit: 2147483647 }, status: { failedIndexes: '0' } }
  try {
    const changed = render(7)
    expect(changed).toContain('Execution differs from current definition')
    expect(changed).toContain('Exit code 42 → fail the whole Job')
    expect(changed).toContain('Exit code 7 → fail the whole Job')

    const same = render(42)
    expect(same).toContain('Execution captured for this run')
    expect(same.match(/Exit code 42/g)).toHaveLength(1)
    expect(same).toContain('Failed indexes')
    expect(same).not.toContain('21474836')

    runQueryState.runs = runQueryState.runs.map((run) => ({ ...run, parallelism: 7, jobset: { replicatedJob: 'workers' } }))
    const member = render(42)
    expect(member).not.toContain('Failed indexes')
    expect(member).toMatch(/Parallelism<\/[^>]+><[^>]+>7</)
  } finally {
    runQueryState.runs = []
    runQueryState.resource = undefined
  }
})

it('compares a ScaledJob run with the retry policies in its definition', () => {
  const jobSpec = (exitCode: number, extra: object = {}) => ({
    backoffLimitPerIndex: 1,
    podFailurePolicy: { rules: [{ action: 'FailJob', onExitCodes: { operator: 'In', values: [exitCode] } }, { action: 'Ignore', onPodConditions: [{ type: 'DisruptionTarget', ...extra }] }] },
    template: { spec: { restartPolicy: 'Never', containers: [{ name: 'worker' }] } },
  })
  const render = (jobTargetRef: object) => renderToStaticMarkup(
    <BatchExecutionFullscreen kind="ScaledJob" apiKind="scaledjobs" namespace="default" name="queue" resource={{ spec: { jobTargetRef } }} />,
  )
  runQueryState.runs = [{ kind: 'jobs', group: 'batch', namespace: 'default', name: 'queue-1', phase: 'Failed', active: false }]
  runQueryState.resource = { kind: 'Job', spec: { ...jobSpec(42, { status: 'True' }), backoffLimit: 2147483647 } }
  try {
    const same = render(jobSpec(42))
    expect(same).toContain('Execution captured for this run')
    expect(same).toContain('Backoff limit 1 per index · restart Never')
    expect(same).toContain('Exit code 42 → fail the whole Job')
    const changed = render(jobSpec(7))
    expect(changed).toContain('Execution differs from current definition')
    expect(changed).toContain('Exit code 42 → fail the whole Job')
    expect(changed).toContain('Exit code 7 → fail the whole Job')
  } finally {
    runQueryState.runs = []
    runQueryState.resource = undefined
  }
})

it.each(['Job', 'CronJob'].flatMap(kind => ['loaded', 'loading', 'failed'].map(state => [kind, state])))('shows the %s\'s own external links once while run history is %s', (kind, state) => {
  runQueryState.isLoading = state === 'loading'
  runQueryState.error = state === 'failed' ? new Error('history unavailable') : undefined
  try {
    const html = renderToStaticMarkup(<BatchExecutionFullscreen kind={kind} apiKind={`${kind.toLowerCase()}s`} namespace="default" name="nightly" resource={{ metadata: { annotations: { 'link.argocd.argoproj.io/logs': 'Logs|https://logs.example.com/' } }, spec: {} }} />)
    expect(html.match(/href="https:\/\/logs\.example\.com\/"/g)).toHaveLength(1)
  } finally {
    runQueryState.isLoading = false
    runQueryState.error = undefined
  }
})
