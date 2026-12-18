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
    expect(renderToStaticMarkup(<JobRenderer data={failedJob} />)).toContain('Job Issues')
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
    ).toContain('2 pod(s) failed — 4 retries remaining')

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
