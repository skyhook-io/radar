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

  const text = (data: any, hpaDiagnosis?: any) =>
    new DOMParser().parseFromString(renderToString(<HPARenderer data={data} hpaDiagnosis={hpaDiagnosis} />), 'text/html').body.textContent ?? ''
  const withBehavior = (behavior?: any) => text({ ...baseHPA, spec: { ...baseHPA.spec, behavior } })

  it('shows the scaling behavior an HPA sets', () => {
    const html = withBehavior({
      scaleUp: { stabilizationWindowSeconds: 0, selectPolicy: 'Max', policies: [{ type: 'Pods', value: 1, periodSeconds: 60 }] },
      scaleDown: { stabilizationWindowSeconds: 600, selectPolicy: 'Min', policies: [{ type: 'Percent', value: 10, periodSeconds: 60 }, { type: 'Pods', value: 2, periodSeconds: 90 }] },
    })
    expect(html).toContain('1 pod per 1m · stabilization window none (Kubernetes default)')
    expect(html).toContain('10% per 1m or 2 pods per 90s, whichever allows less · stabilization window 10m')
    expect(html.match(/default\)/g)).toHaveLength(1)
    expect(html).not.toContain('unless changed there')
    expect(html).toContain('Scaling down follows the highest recommendation within its window.')
    expect(html).not.toContain('Scaling up follows')
    const disabled = withBehavior({ scaleUp: { stabilizationWindowSeconds: 120, policies: [] }, scaleDown: { selectPolicy: 'Disabled' } })
    expect(disabled).toContain('Disabled')
    expect(disabled).toContain('Scaling up follows the lowest recommendation within its window.')
    expect(disabled).not.toContain('Scaling down follows')
  })

  it('describes the rule the controller applies without spec.behavior, not the policies it would default', () => {
    const html = withBehavior(undefined)
    expect(html).toContain('up to double the replicas, or up to 4 if that is more (Kubernetes default)')
    expect(html).toContain('No rate limit (Kubernetes default) · stabilization window 5m (controller default)')
    expect(html).toContain('5m unless changed there')
    expect(html).not.toContain('per 15s')
    expect(html).not.toContain('window none')
    expect(html).toContain('follows the highest recommendation from its window, up or down')
    expect(html).not.toContain('Scaling up follows')
  })

  it('labels every value that equals its default once behavior is set', () => {
    const html = withBehavior({
      scaleUp: { stabilizationWindowSeconds: 0, selectPolicy: 'Max', policies: [{ type: 'Pods', value: 4, periodSeconds: 15 }, { type: 'Percent', value: 100, periodSeconds: 15 }] },
      scaleDown: { selectPolicy: 'Max', policies: [{ type: 'Percent', value: 100, periodSeconds: 15 }], tolerance: '50m' },
    })
    expect(html).toContain('4 pods per 15s or 100% per 15s, whichever allows more (Kubernetes default) · stabilization window none (Kubernetes default)')
    expect(html).toContain('100% per 15s (Kubernetes default) · stabilization window 5m (controller default) · tolerance 5%')
  })

  it('labels no default on a scale-down window the HPA sets, which the API server never fills in', () => {
    expect(withBehavior({ scaleDown: { stabilizationWindowSeconds: 300 } })).toMatch(/stabilization window 5m(?! \()/)
  })

  it('sets a resource target beside the pod it was compared with', () => {
    const sized = (sizing: any) => text(baseHPA, {
      state: 'limited_min', summary: 'Held at the minimum', target: {}, bounds: { min: 2, max: 4, current: 2, desired: 2 },
      metrics: [{ type: 'Resource', name: 'cpu', current: '8m', target: '1200m', status: 'ok', sizing }],
    })
    const under = sized({ source: 'pod', request: '100m', limit: '2', targetAmount: '1200m', requestMultiple: 12 })
    expect(under).toContain('Newest pod: request 100m · limit 2')
    expect(under).toContain('Target 1200m per pod ≈ 12× the request')
    expect(under).not.toContain('at or above the limit')
    expect(sized({ source: 'pod', request: '100m', limit: '1', targetAmount: '1200m', requestMultiple: 12, targetAtOrAboveLimit: true })).toContain('target at or above the limit')
    const container = sized({ source: 'template', container: 'app', request: '100m', targetAmount: '103m', requestMultiple: 1.03 })
    expect(container).toContain('Container app in the pod template: request 100m · limit none')
    expect(container).toContain('Target 103m per container ≈ 1.03× the request')
    expect(sized({ source: 'template', requestPartial: true })).toContain('Pod template: request not set on every container · limit none')
  })
})
