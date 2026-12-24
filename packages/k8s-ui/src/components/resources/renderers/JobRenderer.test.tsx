import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { OperationalIssuesShownContext } from '../../ui/drawer-components'
import { JobRenderer } from './JobRenderer'

const job = { apiVersion: 'batch/v1', kind: 'Job', metadata: {}, spec: { suspend: true } }

describe('Job suspension banner', () => {
  it('keeps the ordinary suspension advice without Kueue evidence', () => {
    expect(renderToStaticMarkup(<JobRenderer data={job} />)).toContain('Pods will not be created until this Job is resumed.')
  })

  it('recognizes the queue label without a host lookup', () => {
    const html = renderToStaticMarkup(<JobRenderer data={{ ...job, metadata: { labels: { 'kueue.x-k8s.io/queue-name': 'quota' } } }} />)
    expect(html).toContain('Held by Kueue until admitted')
    expect(html).not.toContain('until this Job is resumed')
  })

  it('accepts controller-owned admission evidence from the host', () => {
    expect(renderToStaticMarkup(<JobRenderer data={job} kueueManaged />)).toContain('Held by Kueue until admitted')
  })

  it('does not treat a label on a colliding Job kind as Kueue evidence', () => {
    const html = renderToStaticMarkup(<JobRenderer data={{ ...job, apiVersion: 'batch.volcano.sh/v1alpha1', metadata: { labels: { 'kueue.x-k8s.io/queue-name': 'quota' } } }} />)
    expect(html).toContain('Job Suspended')
    expect(html).not.toContain('Held by Kueue')
  })

  it('preserves failures above admission and omits a hold banner when unsuspended', () => {
    const html = renderToStaticMarkup(<JobRenderer data={{ ...job, status: { conditions: [{ type: 'Failed', status: 'True', reason: 'DeadlineExceeded' }] } }} kueueManaged admissionContent={<p>admission evidence</p>} />)
    expect(html).toContain('Job Issues')
    expect(html.indexOf('Job Issues')).toBeLessThan(html.indexOf('admission evidence'))
    expect(html).not.toContain('Held by Kueue')
    expect(renderToStaticMarkup(<JobRenderer data={{ ...job, spec: { suspend: false } }} kueueManaged />)).not.toContain('Held by Kueue')
  })

  it('suppresses terminal Job Issues when Operational Issues owns presentation, while keeping retry-budget and completion banners', () => {
    const failedJob = { apiVersion: 'batch/v1', kind: 'Job', metadata: {}, spec: { backoffLimit: 0 }, status: { conditions: [{ type: 'Failed', status: 'True', reason: 'BackoffLimitExceeded' }] } }
    expect(renderToStaticMarkup(<JobRenderer data={failedJob} />)).toContain('Job failed: reached backoff limit (0)')
    const perIndex = { ...failedJob, spec: { backoffLimit: 2, backoffLimitPerIndex: 1 } }
    expect(renderToStaticMarkup(<JobRenderer data={perIndex} />)).toContain('Job failed: reached overall backoff limit (2)')
    const failedIndexes = { conditions: [{ type: 'Failed', status: 'True', reason: 'FailedIndexes', message: 'Job has failed indexes' }] }
    expect(renderToStaticMarkup(<JobRenderer data={{ ...perIndex, status: failedIndexes }} />)).toContain('Job failed: FailedIndexes - Job has failed indexes')
    expect(
      renderToStaticMarkup(
        <OperationalIssuesShownContext.Provider value={true}>
          <JobRenderer data={failedJob} />
        </OperationalIssuesShownContext.Provider>,
      ),
    ).not.toContain('Job Issues')

    // In-progress retry warnings stay visible even when an owned Pod has an Operational Issue.
    const retryingJob = { apiVersion: 'batch/v1', kind: 'Job', metadata: {}, spec: { backoffLimit: 6 }, status: { failed: 2, conditions: [] } }
    expect(
      renderToStaticMarkup(
        <OperationalIssuesShownContext.Provider value={true}>
          <JobRenderer data={retryingJob} />
        </OperationalIssuesShownContext.Provider>,
      ),
    ).toContain('2 pods failed — backoff limit 6')

    // Completion banner stays independent of OperationalIssuesShownContext so it
    // does not flicker/shift while the issues feed is pending.
    const completeJob = { apiVersion: 'batch/v1', kind: 'Job', metadata: {}, spec: {}, status: { succeeded: 1, conditions: [{ type: 'Complete', status: 'True' }] } }
    expect(renderToStaticMarkup(<JobRenderer data={completeJob} />)).toContain('Job Completed Successfully')
    expect(
      renderToStaticMarkup(
        <OperationalIssuesShownContext.Provider value={true}>
          <JobRenderer data={completeJob} />
        </OperationalIssuesShownContext.Provider>,
      ),
    ).toContain('Job Completed Successfully')
  })

  it('surfaces SchedulingBlocked and podFailurePolicy matched rule names', () => {
    const blockedJob = {
      apiVersion: 'batch/v1',
      kind: 'Job',
      metadata: {},
      spec: {},
      status: {
        conditions: [{
          type: 'SchedulingBlocked',
          status: 'True',
          reason: 'SchedulingDependencyNotFound',
          message: 'PodGroup "train-pg" not found',
        }],
      },
    }
    const blockedHtml = renderToStaticMarkup(<JobRenderer data={blockedJob} />)
    expect(blockedHtml).toContain('Job Issues')
    expect(blockedHtml).toContain('Job scheduling blocked (SchedulingDependencyNotFound): PodGroup &quot;train-pg&quot; not found')
    expect(
      renderToStaticMarkup(
        <OperationalIssuesShownContext.Provider value={true}>
          <JobRenderer data={blockedJob} />
        </OperationalIssuesShownContext.Provider>,
      ),
    ).not.toContain('Job Issues')

    const policyFailedJob = {
      apiVersion: 'batch/v1',
      kind: 'Job',
      metadata: {},
      spec: {},
      status: {
        conditions: [{
          type: 'Failed',
          status: 'True',
          reason: 'PodFailurePolicy',
          message: 'Container worker for pod ml/train-0 failed with exit code 42 matching FailJob rule at index 0 (non-retriable)',
        }],
      },
    }
    const policyHtml = renderToStaticMarkup(<JobRenderer data={policyFailedJob} />)
    expect(policyHtml).toContain(
      'Job failed (podFailurePolicy rule &quot;non-retriable&quot;): Container worker for pod ml/train-0 failed with exit code 42 matching FailJob rule at index 0',
    )
    expect(policyHtml).not.toContain('matching FailJob rule at index 0 (non-retriable)</li>')
  })
})

describe('Job retries and indexes', () => {
  const text = (data: object) => renderToStaticMarkup(<JobRenderer data={data} />).replace(/(<[^>]+>)+/g, ' | ')

  it('keeps Pod counts together and shows only non-default configuration', () => {
    const html = text({ ...job, spec: { completionMode: 'Indexed', managedBy: 'example.com/jobs', podReplacementPolicy: 'Failed' },
      status: { active: 2, ready: 0, terminating: 1, failed: 3 } })
    expect(html).toContain('| Pods | 2 active · 0 ready · 1 terminating · 3 failed |')
    expect(html).toContain('| Completion Mode | Indexed |')
    expect(html).toContain('| Pod Replacement Policy | Failed |')
    expect(html).toContain('| Managed By | example.com/jobs |')
  })

  it.each([{}, { podReplacementPolicy: 'TerminatingOrFailed', completionMode: 'NonIndexed', managedBy: 'kubernetes.io/job-controller' },
    { podFailurePolicy: { rules: [] }, podReplacementPolicy: 'Failed' }])('omits defaults for %j', spec => {
    const html = text({ ...job, spec, status: { active: 2, ready: 1, terminating: 0 } })
    expect(html).toContain('| Pods | 2 active · 1 ready |')
    expect(html).not.toMatch(/Completion Mode|Pod Replacement Policy|Managed By/)
    expect(text({ ...job, status: { ready: 0, terminating: 0 } })).not.toContain('| Pods |')
  })

  it('reports a per-index Job without the stored overall-limit placeholder or a computed remainder', () => {
    const html = text({
      ...job,
      spec: {
        completions: 5, parallelism: 5, completionMode: 'Indexed', backoffLimit: 2147483647, backoffLimitPerIndex: 1, maxFailedIndexes: 3,
        podFailurePolicy: { rules: [{ action: 'FailIndex', onExitCodes: { operator: 'In', values: [42] } }] },
        successPolicy: { rules: [{ succeededIndexes: '0' }] },
      },
      status: { active: 1, succeeded: 2, failed: 3, completedIndexes: '0,2', failedIndexes: '1,3' },
    })
    expect(html).toContain('3 pods failed — backoff limit 1 per index')
    expect(html).toContain('| Completions | 2 of 5 · indexes 0, 2 |')
    expect(html).toContain('| Failed Indexes | 1, 3 |')
    expect(html).toContain('| Pods | 1 active · 3 failed |')
    expect(html).toContain('| Backoff Limit | 1 per index, stops early above 3 failed indexes |')
    expect(html).toContain('Exit code 42 → fail this index, no retry')
    expect(html).toContain('Index 0 succeeds')
    expect(html).not.toContain('21474836')
    expect(html).not.toContain('remaining')
  })

  it('shows zero parallelism and leaves index and policy rows off an ordinary Job', () => {
    const html = text({ ...job, spec: { parallelism: 0, completions: 3, backoffLimit: 6 } })
    expect(html).toContain('| Completions | 0 of 3 |')
    expect(html).toContain('| Pods | 0 active |')
    expect(html).toContain('| Parallelism | 0 |')
    expect(html).toContain('| Backoff Limit | 6 |')
    expect(html).not.toContain('Indexes')
    expect(html).not.toContain('Rules')
  })

  it.each([
    ['needs one success for a work queue', { parallelism: 3 }, { active: 2, succeeded: 1 }, '1 succeeded, needs at least 1 (work queue)', '2 active'],
    ['needs one success for a work queue scaled down to 1', { parallelism: 1 }, { active: 1, succeeded: 2 }, '2 succeeded, needs at least 1 (work queue)', '1 active'],
    ['needs one success for a paused work queue', { parallelism: 0 }, { succeeded: 2 }, '2 succeeded, needs at least 1 (work queue)', '0 active'],
    ['shows the target Kubernetes stores when neither field was set', { parallelism: 1, completions: 1 }, { active: 1 }, '0 of 1', '1 active'],
    ['shows no pods for a suspended Job', { suspend: true, completions: 3 }, {}, '0 of 3', undefined],
    ['keeps failed pods of a suspended Job', { suspend: true, completions: 3 }, { failed: 1 }, '0 of 3', '1 failed'],
    ['does not list the indexes when all are complete', { completions: 2 }, { succeeded: 2, completedIndexes: '0,1', failedIndexes: '', conditions: [{ type: 'Complete', status: 'True' }] }, '2 of 2', undefined],
    ['shows pods still running after a suspend', { suspend: true, completions: 3 }, { active: 1 }, '0 of 3', '1 active'],
    ['keeps the indexes of a Job its success rules completed early', { completions: 5 }, { succeeded: 2, completedIndexes: '0,1', conditions: [{ type: 'Complete', status: 'True' }] }, '2 of 5 · indexes 0, 1', undefined],
    ['names one completed index', { completions: 2 }, { succeeded: 1, failed: 2, completedIndexes: '1', conditions: [{ type: 'Failed', status: 'True' }] }, '1 of 2 · index 1', '2 failed'],
  ])('%s', (_, spec, status, completions, pods) => {
    const html = text({ ...job, spec, status })
    expect(html).toContain(`| Completions | ${completions} |`)
    if (pods) expect(html).toContain(`| Pods | ${pods} |`)
    else expect(html).not.toContain('| Pods |')
    expect(html).not.toContain('Failed Indexes')
  })
})
