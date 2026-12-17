// @vitest-environment jsdom
import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { HPARenderer } from './HPARenderer'

const baseHPA = {
  metadata: { name: 'api-hpa', namespace: 'prod' },
  spec: {
    maxReplicas: 10,
    scaleTargetRef: { apiVersion: 'apps/v1', kind: 'Deployment', name: 'api' },
  },
  status: {
    currentReplicas: 3,
    desiredReplicas: 3,
  },
}

describe('HPARenderer', () => {
  it('does not count ScalingLimited=False as a failing condition', () => {
    const html = renderToString(
      <HPARenderer
        data={{
          ...baseHPA,
          status: {
            ...baseHPA.status,
            conditions: [
              { type: 'ScalingActive', status: 'False', reason: 'FailedGetResourceMetric' },
              { type: 'AbleToScale', status: 'True', reason: 'SucceededGetScale' },
              { type: 'ScalingLimited', status: 'False', reason: 'DesiredWithinRange' },
            ],
          },
        }}
      />,
    )

    expect(html).toContain('Conditions (3) · 1 failing')
    expect(html).not.toContain('2 failing')
  })

  it('renders ScalingLimited=True at max as a warning instead of a healthy condition', () => {
    const html = renderToString(
      <HPARenderer
        data={{
          ...baseHPA,
          status: {
            ...baseHPA.status,
            conditions: [
              {
                type: 'ScalingLimited',
                status: 'True',
                reason: 'TooManyReplicas',
                message: 'the desired replica count is more than the maximum replica count',
              },
            ],
          },
        }}
      />,
    )

    expect(html).toContain('border-amber-400/60')
    expect(html).toContain('text-amber-600')
    expect(html).not.toContain('failing')
  })

  it('does not repeat max-limited controller text as a second diagnosis headline', () => {
    const html = renderToString(
      <HPARenderer
        data={baseHPA}
        hpaDiagnosis={{
          state: 'limited_max',
          summary: 'HPA wants more replicas but is capped at maxReplicas=10',
          target: { kind: 'Deployment', name: 'api' },
          bounds: { min: 1, max: 10, current: 10, desired: 10 },
          reasons: [
            {
              id: 'limited_max',
              message: 'the desired replica count is more than the maximum replica count',
              conditionType: 'ScalingLimited',
              conditionReason: 'TooManyReplicas',
            },
          ],
        }}
      />,
    )

    expect(html).toContain('HPA wants more replicas but is capped at maxReplicas=10')
    expect(html).toContain('Evidence')
    expect(html).toContain('ScalingLimited')
    expect(html).toContain('TooManyReplicas')
    expect(html).not.toContain('the desired replica count is more than the maximum replica count')
  })

  it('preserves minReplicas zero and renders ScaledToZero as neutral evidence', () => {
    const html = renderToString(
      <HPARenderer
        data={{
          ...baseHPA,
          spec: { ...baseHPA.spec, minReplicas: 0 },
          status: {
            currentReplicas: 0,
            desiredReplicas: 0,
            conditions: [
              {
                type: 'ScaledToZero',
                status: 'True',
                reason: 'SucceededRescale',
                message: 'the HPA controller scaled the target to zero',
              },
            ],
          },
        }}
      />,
    )

    expect(html).toMatch(/>Min<\/span><span[^>]*>0<\/span>/)
    expect(html).toContain('ScaledToZero')
    expect(html).toContain('bg-gray-400/20')
    expect(html).not.toContain('failing')
  })

  it('shows the scaling behavior, with Kubernetes defaults for an unset direction', () => {
    const text = (data: any) => new DOMParser().parseFromString(renderToString(<HPARenderer data={data} />), 'text/html').body.textContent ?? ''
    const html = text({ ...baseHPA, spec: { ...baseHPA.spec, behavior: {
      scaleUp: { stabilizationWindowSeconds: 0, selectPolicy: 'Max', policies: [{ type: 'Pods', value: 1, periodSeconds: 60 }] },
      scaleDown: { stabilizationWindowSeconds: 600, policies: [{ type: 'Percent', value: 100, periodSeconds: 15 }] },
    } } })
    expect(html).toContain('1 pod per 1m, stabilization none')
    expect(html).toContain('100% per 15s, stabilization 10m')
    expect(html).not.toContain('(Kubernetes default)')
    const defaults = text(baseHPA)
    expect(defaults).toContain('100% per 15s or (whichever is larger) 4 pods per 15s (Kubernetes default), stabilization none (Kubernetes default)')
    expect(defaults).toContain('stabilization 5m (Kubernetes default)')
    expect(defaults).toContain('(Kubernetes default)')
    expect(text({ ...baseHPA, spec: { ...baseHPA.spec, behavior: { scaleDown: { selectPolicy: 'Disabled' } } } })).toContain('Disabled')
    // A direction set only in part labels the fields it leaves to Kubernetes.
    const partial = text({ ...baseHPA, spec: { ...baseHPA.spec, behavior: { scaleDown: { selectPolicy: 'Max', tolerance: '0.05' } } } })
    expect(partial).toContain('100% per 15s (Kubernetes default), stabilization 5m (Kubernetes default), tolerance 0.05')
  })

  it('sets a resource target beside the pod request and limit', () => {
    const diagnosis: any = {
      state: 'limited_min', summary: 'Held at the minimum', target: {}, bounds: { min: 2, max: 4, current: 2, desired: 2 },
      metrics: [{ type: 'Resource', name: 'cpu', current: '8m', target: '1200m', status: 'ok', sizing: { request: '100m', limit: '2', targetPerPod: '1200m', requestMultiple: 12 } }],
    }
    const html = renderToString(<HPARenderer data={baseHPA} hpaDiagnosis={diagnosis} />).replace(/<!-- -->/g, '')
    expect(html).toContain('Per pod: target 1200m · request 100m · limit 2')
    expect(html).toContain('target ≈ 12× the request')
    expect(html).not.toContain('never reached')
    diagnosis.metrics[0].sizing = { request: '100m', limit: '1', targetPerPod: '1200m', requestMultiple: 12, aboveLimit: true }
    expect(renderToString(<HPARenderer data={baseHPA} hpaDiagnosis={diagnosis} />)).toContain('target at or above the limit: never reached')
    diagnosis.metrics[0].sizing = { container: 'app', request: '100m', limitPartial: true, targetPerPod: '103m', requestMultiple: 1.03 }
    const container = renderToString(<HPARenderer data={baseHPA} hpaDiagnosis={diagnosis} />).replace(/<!-- -->/g, '')
    expect(container).toContain('Per container app: target 103m · request 100m · limit not set on every container')
    expect(container).toContain('target ≈ 1.03× the request')
  })
})
