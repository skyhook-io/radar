import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { RayServiceRenderer, rayServiceConditionTone, serveStateSeverity } from './RayServiceRenderer'

const condition = (type: string, status = 'True', extra = {}) => ({ type, status, observedGeneration: 3, ...extra })
const root = (status = {}, spec = {}) => ({ apiVersion: 'ray.io/v1', kind: 'RayService', metadata: { namespace: 'ml', name: 'serve', uid: 'root', generation: 3 }, spec, status: { observedGeneration: 3, ...status } })
const render = (data: any) => renderToStaticMarkup(<RayServiceRenderer data={data} />)

describe('RayService detail', () => {
  it('keeps proxy readiness, upgrade and rollback independent', () => {
    const html = render(root({ conditions: [condition('Ready'), condition('UpgradeInProgress'), condition('RollbackInProgress')], numServeEndpoints: 2 }))
    for (const text of [
      'Proxy Readiness',
      'Ready',
      'UpgradeInProgress',
      'RollbackInProgress',
      'Reported Serve Endpoints',
      'role="img"',
      'aria-label="Ready means Serve proxy endpoints are reported. Individual applications may still be deploying or failing."',
      'aria-label="Counts span active and pending revisions."',
      'aria-label="Suspension is complete only when the controller reports Suspended."',
    ]) expect(html).toContain(text)
    expect(html).not.toContain('not that every application')
    expect(html).not.toContain('Status freshness unknown')
  })
  it('shows suspension intent separately from acknowledgement and retains observed teardown after intent changes', () => {
    expect(render(root({}, { suspend: true }))).toContain('Suspension Requested')
    expect(render(root({ conditions: [condition('Suspending')] }, { suspend: false }))).toContain('Suspending')
    expect(render(root({ conditions: [condition('Suspended')] }))).toContain('Suspended')
  })
  it('does not turn absent maps or absent percentages into zeros or an outage', () => {
    const html = render(root({ activeServiceStatus: { rayClusterName: 'old' }, pendingServiceStatus: { rayClusterName: 'new', targetCapacity: 0, trafficRoutedPercent: 0 } }))
    for (const text of ['Active Revision', 'Pending Revision', 'Application status is not reported', 'endpoint still serves requests', '0%']) expect(html).toContain(text)
    expect(html).not.toContain('not a live Serve dashboard query')
    expect(html).not.toContain('configured route weight')
    expect(html).not.toContain('Applications (0)')
    expect(html.match(/Serve Target Capacity/g)).toHaveLength(1)
    expect(html.match(/Configured Traffic Share/g)).toHaveLength(1)
    expect(html).toContain('aria-label="Scales Serve replica targets."')
    expect(html).toContain('aria-label="Configured route weight across revisions, not measured requests."')
  })
  it('supports traffic-only incremental observations and strategy None without inventing pending slots', () => {
    const html = render(root({ activeServiceStatus: { rayClusterName: 'old', trafficRoutedPercent: 100 } }, { upgradeStrategy: { type: 'None' } }))
    expect(html).toContain('100%')
    expect(html).not.toContain('Serve Target Capacity')
    expect(html).not.toContain('Pending Revision')
    expect(html).toContain('None')
  })
  it('preserves app/deployment failures even when Ready and a runtime is healthy', () => {
    const data = root({ conditions: [condition('Ready')], pendingServiceStatus: { rayClusterName: 'new', applicationStatuses: { model: { status: 'DEPLOY_FAILED', message: 'Model import failed', serveDeploymentStatuses: { decoder: { status: 'UNHEALTHY', message: 'Replica constructor failed' } } } } } })
    const html = renderToStaticMarkup(<RayServiceRenderer data={data} runtimeEvidence={{ pending: <p>HeadPodReady</p> }} />)
    for (const text of ['Ready', 'HeadPodReady', 'DEPLOY_FAILED', 'Model import failed', 'UNHEALTHY', 'Replica constructor failed']) expect(html).toContain(text)
  })
  it('never trusts embedded cluster conditions and bounds large application maps with nested failures first', () => {
    const apps = Object.fromEntries(Array.from({ length: 21 }, (_, i) => [`app-${i}`, { status: 'RUNNING' }])) as Record<string, any>
    apps['zz-failed-deployment'] = { status: 'RUNNING', serveDeploymentStatuses: { replica: { status: 'UNHEALTHY', message: 'Visible failure' } } }
    const html = render(root({ activeServiceStatus: { rayClusterName: 'old', rayClusterStatus: { conditions: [condition('HeadPodReady', 'False', { message: 'OBSOLETE EMBEDDED FAILURE' })] }, applicationStatuses: apps } }))
    expect(html).toContain('Visible failure')
    expect(html).toContain('Showing 20 of 22 applications')
    expect(html).not.toContain('OBSOLETE EMBEDDED FAILURE')
  })
  it('labels missing and stale observations without inventing conditions', () => {
    expect(render(root({ observedGeneration: 2 }))).toContain('Observed generation differs')
    const missingObs = render(root({ observedGeneration: undefined }))
    expect(missingObs).not.toContain('Observed generation differs')
    expect(missingObs).not.toContain('(stale)')
    expect(missingObs).not.toContain('not reported an observed generation')
    expect(missingObs).not.toContain('Status freshness unknown')
    const missingObsReady = render(root({ observedGeneration: undefined, conditions: [condition('Ready')] }))
    expect(missingObsReady).toContain('Status freshness unknown')
    const missingObsNotReady = render(root({ observedGeneration: undefined, conditions: [condition('Ready', 'False')] }))
    expect(missingObsNotReady).toContain('Status freshness unknown')
    const missingObsServiceStatus = render(root({ observedGeneration: undefined, serviceStatus: 'Running' }))
    expect(missingObsServiceStatus).toContain('Status freshness unknown')
    expect(render(root({ conditions: [condition('Ready', 'True', { observedGeneration: 2 })] }))).not.toContain('(stale)')
    expect(rayServiceConditionTone(condition('Ready', 'True', { observedGeneration: 2 }))).toBe('ok')
    for (const entry of [condition('Suspending'), condition('Ready', 'False', { reason: 'ValidationFailed' }), condition('Ready', 'False', { reason: 'InitializingTimeout' })]) {
      const html = render(root({ observedGeneration: 2, conditions: [entry] }, { suspend: false }))
      expect(html).not.toContain('(stale)')
      expect(html).toContain('Observed generation differs')
    }
    const suspended = render(root({ observedGeneration: 2, conditions: [condition('Suspended')] }, { suspend: true }))
    expect(suspended).toContain('Reconciliation is paused')
    expect(suspended).not.toContain('Observed generation differs')
    expect(serveStateSeverity('FUTURE_STATE')).toBe('neutral')
    expect(serveStateSeverity('DELETING')).toBe('warning')
  })
})
