import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { JobSetRenderer, getJobSetConditionTone } from './JobSetRenderer'

function render(data: any): string {
  return renderToString(<JobSetRenderer data={data} />).replace(/<!-- -->/g, '')
}

function currentJobSet(): any {
  return {
    apiVersion: 'jobset.x-k8s.io/v1alpha2',
    kind: 'JobSet',
    metadata: { name: 'training', namespace: 'ml' },
    spec: {
      suspend: false,
      replicatedJobs: [
        {
          name: 'leader',
          groupName: 'control',
          replicas: 1,
          template: { spec: { parallelism: 1, completions: 1 } },
        },
        {
          name: 'workers',
          groupName: 'training',
          replicas: 3,
          dependsOn: [{ name: 'leader', status: 'Ready' }],
          template: {
            spec: {
              parallelism: 2,
              completions: 2,
              completionMode: 'Indexed',
              backoffLimit: 2147483647,
              backoffLimitPerIndex: 1,
            },
          },
        },
      ],
      successPolicy: { operator: 'Any', targetReplicatedJobs: ['workers'] },
      failurePolicy: {
        maxRestarts: 3,
        restartStrategy: 'Recreate',
        rules: [
          {
            name: 'restart-workers',
            action: 'RestartJob',
            targetReplicatedJobs: ['workers'],
            onJobFailureReasons: ['BackoffLimitExceeded'],
            onJobFailureMessagePatterns: ['temporary.*'],
          },
        ],
      },
      coordinator: { replicatedJob: 'leader', jobIndex: 0, podIndex: 0 },
      network: {
        subdomain: 'training-workers',
        enableDNSHostnames: true,
        publishNotReadyAddresses: false,
      },
    },
    status: {
      restarts: 1,
      restartsCountTowardsMax: 1,
      replicatedJobsStatus: [
        {
          name: 'leader',
          ready: 1,
          active: 1,
          succeeded: 0,
          failed: 0,
          suspended: 0,
          jobRestarts: [0],
          jobRestartsCountTowardsMax: [0],
        },
        {
          name: 'workers',
          ready: 2,
          active: 3,
          succeeded: 0,
          failed: 0,
          suspended: 0,
          jobRestarts: [0, 1, 0],
          jobRestartsCountTowardsMax: [0, 1, 0],
        },
      ],
      conditions: [{ type: 'Suspended', status: 'False', reason: 'Resumed' }],
    },
  }
}

describe('JobSetRenderer', () => {
  it('shows each replicated role without flattening away Job indexes or controller counts', () => {
    const html = render(currentJobSet())

    expect(html).toContain('Replicated jobs (2)')
    expect(html).toContain('leader')
    expect(html).toContain('workers')
    expect(html).toContain('Group training')
    expect(html).toContain('0–2')
    expect(html).toContain('Parallelism / Job')
    expect(html).toContain('Indexed')
    expect(html).toContain('Ready</span> <span')
    expect(html).toContain('>2/3</span>')
    expect(html).toContain('Starts after')
    expect(html).toContain('leader · Ready')
  })

  it('preserves current success and ordered failure-policy semantics', () => {
    const html = render(currentJobSet())

    expect(html).toContain('Completion and restart policies')
    expect(html).toContain('Any')
    expect(html).toContain('across workers')
    expect(html).toContain('Restart limit')
    expect(html).toContain('>1 per index<')
    expect(html).toContain('RestartJobSet')
    expect(html).toContain('1. restart-workers')
    expect(html).toContain('RestartJob')
    expect(html).toContain('BackoffLimitExceeded')
    expect(html).toContain('temporary.*')
  })

  it('reports native restart counters separately without assuming the RestartJob feature gate', () => {
    const html = render(currentJobSet())

    expect(html).toContain('Global restarts counted toward limit')
    expect(html).toContain('Individual restarts counted toward limit')
    expect(html).toContain('1 (2 of 2 roles reported)')
    expect(html).not.toContain('Restart budget used')
  })

  it('distinguishes absent restart observations from a reported zero and partial role coverage', () => {
    const data = currentJobSet()
    data.status = {}
    expect(render(data)).toContain('Not reported')
    expect(render(data)).not.toContain('0 (2 of 2 roles reported)')
    data.status = { restarts: 0, replicatedJobsStatus: [{ name: 'leader' }] }
    expect(render(data)).toContain('0 (1 of 2 roles reported)')
  })

  it('keeps controller counts separate from the bounded member list and preserves missing status', () => {
    const data = currentJobSet()
    data.status.replicatedJobsStatus = [data.status.replicatedJobsStatus[0]]
    const html = renderToString(<JobSetRenderer data={data} mode="overview" shownMemberCounts={new Map([['workers', 1]])} onSelectRole={() => {}} />).replace(/<!-- -->/g, '')
    expect(html).toContain('Role progress')
    expect(html).toContain('leader failed: 0')
    expect(html).toContain('workers ready: not reported')
    expect(html).toContain('Status not reported')
    expect(html).toContain('Inspect members (1 shown)')
    expect(html).toContain('leader Ready')
    expect(html).not.toContain('Parallelism / Job')
  })

  it('explains external ownership without claiming that remote execution succeeded', () => {
    const data = currentJobSet()
    data.spec.managedBy = 'kueue.x-k8s.io/multikueue'
    expect(render(data)).toContain('Execution may occur on another cluster')
    data.spec.managedBy = 'jobset.sigs.k8s.io/jobset-controller'
    expect(render(data)).not.toContain('does not create Jobs')
  })

  it('keeps zero-valued coordinator indexes and explicit network choices visible', () => {
    const html = render(currentJobSet())

    expect(html).toContain('Coordination and network')
    expect(html).toContain('Coordinator Job index')
    expect(html).toContain('Coordinator Pod index')
    expect(html).toContain('training-workers')
    expect(html).toContain('Enabled')
    expect(html).toContain('No')
  })

  it('does not turn missing role status into zero progress', () => {
    const data = currentJobSet()
    data.status.replicatedJobsStatus = []
    const html = render(data)

    expect(html).toContain('Controller status has not been reported for this role.')
    expect(html).not.toContain('Ready</span> <span')
  })

  it('uses the API default of one Job when replicas is omitted and preserves explicit zero', () => {
    const defaulted = currentJobSet()
    defaulted.spec.replicatedJobs = [{ name: 'defaulted', template: { spec: {} } }]
    defaulted.status.replicatedJobsStatus = [{ name: 'defaulted', ready: 1 }]
    const defaultedHtml = render(defaulted)

    expect(defaultedHtml).toMatch(/Jobs<\/span><span[^>]*>1<\/span>/)
    expect(defaultedHtml).toMatch(/Job indexes<\/span><span[^>]*>0<\/span>/)
    expect(defaultedHtml).toContain('>1/1</span>')

    const disabled = currentJobSet()
    disabled.spec.replicatedJobs = [{ name: 'disabled', replicas: 0, template: { spec: {} } }]
    disabled.status.replicatedJobsStatus = [{ name: 'disabled', ready: 0 }]
    const disabledHtml = render(disabled)

    expect(disabledHtml).toMatch(/Jobs<\/span><span[^>]*>0<\/span>/)
    expect(disabledHtml).toMatch(/Job indexes<\/span><span[^>]*>None<\/span>/)
    expect(disabledHtml).toContain('>0/0</span>')
  })

  it("raises only the JobSet controller's own terminal failure", () => {
    const data = currentJobSet()
    data.status.terminalState = 'Failed'
    data.status.conditions = [
      {
        type: 'Failed',
        status: 'True',
        reason: 'RetriesExhausted',
        message: 'Global restart limit reached',
      },
    ]
    const html = render(data)

    expect(html).toContain('Issue Detected')
    expect(html).toContain('Global restart limit reached')
  })

  it('does not raise a stale failure condition after terminal completion', () => {
    const data = currentJobSet()
    data.status.terminalState = 'Completed'
    data.status.conditions = [{ type: 'Failed', status: 'True', message: 'Stale failure' }]
    const html = render(data)

    expect(html).toContain('Completed')
    expect(html).not.toContain('Issue Detected')
    expect(html).toContain('Stale failure')
  })

  it('renders safely when the controller has not populated optional fields', () => {
    const html = render({
      apiVersion: 'jobset.x-k8s.io/v1alpha2',
      kind: 'JobSet',
      metadata: { name: 'new' },
      spec: {},
    })

    expect(html).toContain('JobSet status')
    expect(html).toContain('Unknown')
    expect(html).not.toContain('Replicated jobs (')
    expect(html).not.toContain('Coordination and network')
  })
})

describe('JobSet condition polarity', () => {
  it('treats normal incomplete work as unknown rather than failing', () => {
    expect(getJobSetConditionTone({ type: 'Completed', status: 'False' })).toBe('unknown')
  })

  it('distinguishes intentional suspension from failure', () => {
    expect(getJobSetConditionTone({ type: 'Suspended', status: 'True' })).toBe('warning')
    expect(getJobSetConditionTone({ type: 'Failed', status: 'True' })).toBe('fail')
  })

  it('does not mark normal restart and startup transitions as failures', () => {
    expect(getJobSetConditionTone({ type: 'RestartingJobSet', status: 'True' })).toBe('warning')
    expect(getJobSetConditionTone({ type: 'RestartingJobSet', status: 'False' })).toBe('ok')
    expect(
      getJobSetConditionTone({
        type: 'StartupPolicyInProgress',
        status: 'True',
      }),
    ).toBe('unknown')
    expect(
      getJobSetConditionTone({
        type: 'StartupPolicyInProgress',
        status: 'False',
      }),
    ).toBe('ok')
    expect(
      getJobSetConditionTone({
        type: 'StartupPolicyCompleted',
        status: 'True',
      }),
    ).toBe('ok')
    expect(
      getJobSetConditionTone({
        type: 'StartupPolicyCompleted',
        status: 'False',
      }),
    ).toBe('unknown')
  })
})
