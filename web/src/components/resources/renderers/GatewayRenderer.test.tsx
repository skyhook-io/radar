// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { GatewayRoutesSummary } from '@skyhook-io/k8s-ui'
import { ApiError } from '../../../api/client'
import { RadarFeatureUnsupportedError } from '../../../api/radarFeatures'

const mockState: {
  data?: GatewayRoutesSummary
  isError: boolean
  error?: unknown
  support: 'supported' | 'unsupported' | 'unknown'
} = {
  isError: false,
  support: 'supported',
}

vi.mock('../../../api/gateway', () => ({
  useGatewayRoutes: () => mockState,
}))

import { GatewayRenderer } from './GatewayRenderer'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

const gateway = {
  metadata: { namespace: 'infra', name: 'edge', generation: 1 },
  spec: {
    gatewayClassName: 'traefik',
    listeners: [{ name: 'https', protocol: 'HTTPS', port: 8443 }],
  },
  status: {
    listeners: [{ name: 'https', attachedRoutes: 2, conditions: [{ type: 'Accepted', status: 'True', observedGeneration: 1 }] }],
  },
}

let container: HTMLDivElement
let root: Root
beforeEach(() => {
  mockState.data = undefined
  mockState.isError = false
  mockState.error = undefined
  mockState.support = 'supported'
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
})
afterEach(() => {
  act(() => root.unmount())
  container.remove()
})

describe('web GatewayRenderer host', () => {
  it('passes direct route verdicts from useGatewayRoutes to the shared renderer', () => {
    mockState.data = {
      routes: [
        {
          route: { kind: 'HTTPRoute', group: 'gateway.networking.k8s.io', namespace: 'shop', name: 'web' },
          listener: 'https',
          state: 'accepted',
        },
      ],
      total: 1,
    }
    act(() => root.render(<GatewayRenderer data={gateway} />))
    expect(container.textContent).toContain('HTTPRoute shop/web')
    expect(container.textContent).toContain('Attached Routes (controller): 2')
  })

  it('degrades silently to controller counts on an older Radar without gatewayRoutes', () => {
    mockState.support = 'unsupported'
    mockState.isError = true
    mockState.error = new RadarFeatureUnsupportedError('gatewayRoutes', { currentVersion: 'v1.25.0' })
    act(() => root.render(<GatewayRenderer data={gateway} />))
    expect(container.textContent).toContain('Attached Routes: 2')
    expect(container.textContent).not.toContain('Could not load route statuses')
  })

  it('shows a warning banner when the route summary request errors on a supported Radar', () => {
    mockState.isError = true
    mockState.error = new Error('boom')
    act(() => root.render(<GatewayRenderer data={gateway} />))
    expect(container.textContent).toContain('Could not load route statuses')
  })

  it('drops cached route statuses when a refresh returns 403 or 404', () => {
    const cached: GatewayRoutesSummary = {
      routes: [
        {
          route: { kind: 'HTTPRoute', group: 'gateway.networking.k8s.io', namespace: 'shop', name: 'secret-web' },
          listener: 'https',
          state: 'accepted',
        },
      ],
      total: 1,
    }
    for (const status of [403, 404]) {
      mockState.data = cached
      mockState.isError = true
      mockState.error = new ApiError('denied', status)
      act(() => root.render(<GatewayRenderer data={gateway} />))
      expect(container.textContent).not.toContain('HTTPRoute shop/secret-web')
      expect(container.textContent).toContain('Could not load route statuses')
    }
  })

  it('marks cached route statuses stale on transient refresh errors', () => {
    mockState.data = {
      routes: [
        {
          route: { kind: 'HTTPRoute', group: 'gateway.networking.k8s.io', namespace: 'shop', name: 'web' },
          listener: 'https',
          state: 'accepted',
        },
      ],
      total: 1,
    }
    mockState.isError = true
    mockState.error = new ApiError('upstream timeout', 500)
    act(() => root.render(<GatewayRenderer data={gateway} />))
    expect(container.textContent).toContain('Route statuses may be stale')
    expect(container.textContent).toContain('HTTPRoute shop/web')
  })
})
