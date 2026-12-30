import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { CronJobRenderer } from './CronJobRenderer'
import { CronWorkflowRenderer } from './CronWorkflowRenderer'
import { WorkloadView } from '../../workload/WorkloadView'
import { getCronJobStatus } from '../resource-utils'

describe('CronJob scheduling and execution evidence', () => {
  it('does not turn a missing recorded completion into an execution failure', () => {
    const html = renderToStaticMarkup(<CronJobRenderer data={{
      spec: { schedule: '0 * * * *', timeZone: 'UTC', startingDeadlineSeconds: 0 },
      status: { lastScheduleTime: '2026-01-02T12:00:00Z', lastSuccessfulTime: '2026-01-02T11:00:00Z' },
    }} />)
    expect(html).toContain('Latest completion not verified')
    expect(html).not.toContain('Recent Jobs Failing')
    expect(html).toContain('>UTC<')
    expect(html).toContain('>0s<')
  })

  it('shows suspension without claiming an old Job recovered', () => {
    const html = renderToStaticMarkup(<CronJobRenderer data={{
      spec: { schedule: '* * * * *', suspend: true },
      status: { lastScheduleTime: '2026-01-02T12:00:00Z' },
    }} />)
    expect(html).toContain('CronJob Suspended')
    expect(html).not.toContain('Latest completion not verified')
    expect(html).toContain('Controller local time (zone not reported)')
  })

  it.each([[3600, '3600s'], [0, '0s']])('shows how long finished Jobs are kept: %s', (ttlSecondsAfterFinished, shown) => {
    const html = renderToStaticMarkup(<CronJobRenderer data={{
      spec: { schedule: '* * * * *', jobTemplate: { spec: { ttlSecondsAfterFinished } } },
    }} />)
    expect(html).toContain('TTL After Finish')
    expect(html).toContain(`>${shown}<`)
  })

  it('shows no cleanup TTL when none is set', () => {
    const html = renderToStaticMarkup(<CronJobRenderer data={{ spec: { schedule: '* * * * *', jobTemplate: { spec: {} } } }} />)
    expect(html).not.toContain('TTL After Finish')
  })

  it('does not grade enabled configuration as successful scheduling', () => {
    expect(getCronJobStatus({ spec: { schedule: '* * * * *' }, status: {} })).toMatchObject({ text: 'Enabled', level: 'neutral' })
  })
})

describe('a schedule Radar has no plain-English reading for', () => {
  const surfaces: Array<[string, (schedule: string) => string]> = [
    ['CronJob', (schedule) => renderToStaticMarkup(<CronJobRenderer data={{ spec: { schedule } }} />)],
    ['CronWorkflow', (schedule) => renderToStaticMarkup(<CronWorkflowRenderer data={{ spec: { schedules: [schedule] } }} />)],
    ['workload view', (schedule) => renderToStaticMarkup(
      <WorkloadView kind="cronjobs" group="batch" namespace="shop" name="nightly" onBack={() => {}}
        resource={{ apiVersion: 'batch/v1', kind: 'CronJob', metadata: { name: 'nightly', namespace: 'shop' }, spec: { schedule } }} />,
    )],
  ]
  it.each(surfaces)('is not repeated as its own reading: %s', (_, render) => {
    const count = (html: string, text: string) => html.split(`>${text}<`).length - 1
    const described = render('0 9 * * *')
    const raw = render('0 9-17 * * *')
    expect(count(described, 'Daily at 9:00')).toBeGreaterThan(0)
    expect(count(raw, '0 9-17 * * *')).toBe(count(described, '0 9 * * *'))
    expect(raw).not.toContain('>Human<')
  })
})
