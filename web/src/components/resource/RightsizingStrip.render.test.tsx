// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import type { PrometheusRightsizing } from '../../api/client'
import { ClusterNotConfirmed, RightsizingBody } from './RightsizingStrip'

const withheld: PrometheusRightsizing = {
  kind: 'Deployment',
  namespace: 'payments',
  name: 'api',
  window: '7d',
  source: 'radar',
  ownerCoverage: 'ksm_history',
  replicas: 2,
  scaledToZero: false,
  sampleAvailable: false,
  rows: [],
  reason: 'Radar withheld recommendations.',
  clusterScope: { state: 'several_clusters', note: 'This metrics store holds several clusters.' },
}

function render(data: PrometheusRightsizing, compact = true) {
  return renderToStaticMarkup(
    <RightsizingBody state={{ statusLoading: false, connected: true, isLoading: false, error: null, data }} compact={compact} />,
  )
}

describe('RightsizingBody cluster scope', () => {
  it('shows the cluster scope note instead of recommendations when withheld', () => {
    for (const compact of [true, false]) {
      const html = render(withheld, compact)
      expect(html).toContain('This metrics store holds several clusters.')
      expect(html).toContain('Recommendations withheld')
      expect(html).not.toContain('Radar withheld recommendations.')
    }
  })

  it('keeps the plain reason when the scope is not withheld or absent', () => {
    for (const clusterScope of [undefined, { state: 'unlabeled' as const, note: 'unverified' }]) {
      const html = render({ ...withheld, reason: 'No workload usage samples are available in the last 7d.', clusterScope })
      expect(html).toContain('No workload usage samples')
      expect(html).not.toContain('role="note"')
    }
  })
})

describe('ClusterNotConfirmed', () => {
  it('shows only when the numbers rest on finding this cluster\'s own Pods', () => {
    const scope = { state: 'unlabeled' as const, note: 'unverified' }
    expect(renderToStaticMarkup(<ClusterNotConfirmed scope={{ ...scope, ownPodsOnly: true }} />)).toContain('Cluster not fully confirmed')
    for (const other of [undefined, scope, withheld.clusterScope]) {
      expect(renderToStaticMarkup(<ClusterNotConfirmed scope={other} />)).toBe('')
    }
  })
})

describe('RightsizingBody with a VPA', () => {
  it('links to the VPA and shows its target beside the matching row', () => {
    const data: PrometheusRightsizing = {
      ...withheld,
      sampleAvailable: true,
      reason: undefined,
      clusterScope: undefined,
      rows: [{
        container: 'api', resource: 'cpu', fit: 'balanced', confidence: 'high', sampleCount: 2016, expectedSamples: 2016, coverage: 1,
        hpaManaged: false, hpaEvidenceAvailable: true, oomEvidenceAvailable: true, decision: { status: 'none' },
      }],
    }
    const vpa = {
      vpa: { kind: 'VerticalPodAutoscaler', group: 'autoscaling.k8s.io', namespace: 'payments', name: 'api-vpa' },
      targets: { api: { cpu: '23m' } },
      updateMode: 'Off',
    }
    const html = renderToStaticMarkup(
      <MemoryRouter initialEntries={['/workloads/deployments/payments/api?namespaces=payments&ai-run=r1']}>
        <RightsizingBody state={{ statusLoading: false, connected: true, isLoading: false, error: null, data, vpa }} compact />
      </MemoryRouter>,
    )
    expect(html).toContain('href="/resources/verticalpodautoscalers?resource=payments%2Fapi-vpa&amp;apiGroup=autoscaling.k8s.io&amp;namespaces=payments&amp;ai-run=r1"')
    expect(html).toContain('VPA target 23m')
  })

  it('opens the VPA drawer via onNavigateToResource on plain click while keeping href for modified clicks', async () => {
    Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
    const data: PrometheusRightsizing = {
      ...withheld,
      sampleAvailable: true,
      reason: undefined,
      clusterScope: undefined,
      rows: [{
        container: 'api', resource: 'cpu', fit: 'balanced', confidence: 'high', sampleCount: 2016, expectedSamples: 2016, coverage: 1,
        hpaManaged: false, hpaEvidenceAvailable: true, oomEvidenceAvailable: true, decision: { status: 'none' },
      }],
    }
    const vpa = {
      vpa: { kind: 'VerticalPodAutoscaler', group: 'autoscaling.k8s.io', namespace: 'payments', name: 'api-vpa' },
      targets: { api: { cpu: '23m' } },
      updateMode: 'Off',
    }
    const onNavigateToResource = vi.fn()
    const host = document.createElement('div')
    document.body.appendChild(host)
    const root = createRoot(host)
    try {
      await act(async () => {
        root.render(
          <MemoryRouter initialEntries={['/resources/deployments?resource=payments%2Fapi&namespaces=payments']}>
            <RightsizingBody
              state={{ statusLoading: false, connected: true, isLoading: false, error: null, data, vpa }}
              compact
              onNavigateToResource={onNavigateToResource}
            />
          </MemoryRouter>,
        )
      })
      const link = host.querySelector('a') as HTMLAnchorElement
      expect(link.getAttribute('href')).toBe('/resources/verticalpodautoscalers?resource=payments%2Fapi-vpa&apiGroup=autoscaling.k8s.io&namespaces=payments')

      let plainEvent!: MouseEvent
      await act(async () => {
        plainEvent = new MouseEvent('click', { bubbles: true, cancelable: true, button: 0 })
        link.dispatchEvent(plainEvent)
      })
      expect(plainEvent.defaultPrevented).toBe(true)
      expect(onNavigateToResource).toHaveBeenCalledTimes(1)
      expect(onNavigateToResource).toHaveBeenCalledWith({
        kind: 'verticalpodautoscalers',
        namespace: 'payments',
        name: 'api-vpa',
        group: 'autoscaling.k8s.io',
      })

      onNavigateToResource.mockClear()
      let cmdClick!: MouseEvent
      await act(async () => {
        cmdClick = new MouseEvent('click', { bubbles: true, cancelable: true, button: 0, metaKey: true })
        link.dispatchEvent(cmdClick)
      })
      expect(cmdClick.defaultPrevented).toBe(false)
      expect(onNavigateToResource).not.toHaveBeenCalled()
    } finally {
      await act(async () => root.unmount())
      host.remove()
      Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: false })
    }
  })
})
