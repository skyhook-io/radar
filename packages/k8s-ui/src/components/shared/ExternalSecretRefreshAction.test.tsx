// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { ResourceActionsBar } from './ResourceActionsBar'
import { getExternalSecretRefreshState } from './ExternalSecretRefreshAction'

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)

function makeExternalSecret(overrides: Record<string, any> = {}) {
  return {
    apiVersion: overrides.apiVersion ?? 'external-secrets.io/v1',
    kind: 'ExternalSecret',
    metadata: {
      name: 'db-creds',
      namespace: 'payments',
      uid: 'es-uid-1',
      ...overrides.metadata,
    },
    spec: {
      refreshInterval: '1h',
      ...overrides.spec,
    },
    status: {
      conditions: [{ type: 'Ready', status: 'True', reason: 'SecretSynced' }],
      ...overrides.status,
    },
  }
}

describe('getExternalSecretRefreshState', () => {
  it('checks scope, API version, and policy hints while deferring refreshInterval duration validation to the server', () => {
    expect(getExternalSecretRefreshState(makeExternalSecret())).toEqual({ state: 'available' })
    expect(getExternalSecretRefreshState(makeExternalSecret({ apiVersion: 'external-secrets.io/v1beta1', spec: { refreshPolicy: 'OnChange' } }))).toEqual({ state: 'available' })
    // Server owns exact Go duration validation; Periodic refreshInterval values stay actionable on the client.
    expect(getExternalSecretRefreshState(makeExternalSecret({ spec: { refreshPolicy: 'Periodic', refreshInterval: '0s' } }))).toEqual({ state: 'available' })
    expect(getExternalSecretRefreshState(makeExternalSecret({ spec: { refreshInterval: '0' } }))).toEqual({ state: 'available' })
    expect(getExternalSecretRefreshState(makeExternalSecret({ apiVersion: 'external-secrets.io/v1alpha1' }))).toMatchObject({ state: 'disabled' })
    expect(getExternalSecretRefreshState(makeExternalSecret({ spec: { refreshPolicy: 'CreatedOnce' } }))).toMatchObject({ state: 'disabled' })
    expect(getExternalSecretRefreshState(makeExternalSecret({ spec: { refreshPolicy: 'UnknownPolicy' } }))).toMatchObject({ state: 'disabled' })
    expect(getExternalSecretRefreshState(makeExternalSecret({ metadata: { deletionTimestamp: '2026-11-28T10:00:00Z' } }))).toEqual({ state: 'none' })
  })
})

describe('ExternalSecretRefreshAction in ResourceActionsBar', () => {
  let host: HTMLDivElement | null = null
  let root: ReturnType<typeof createRoot> | null = null

  afterEach(() => {
    if (root) {
      act(() => root!.unmount())
      root = null
    }
    if (host) {
      host.remove()
      host = null
    }
    document.body.innerHTML = ''
  })

  function mount(element: React.ReactElement) {
    host = document.createElement('div')
    document.body.appendChild(host)
    root = createRoot(host)
    act(() => root!.render(element))
    return host
  }

  it('shows Request refresh, displays in-flight state, then states Refresh requested without exposing markers or secret data', async () => {
    let resolveRefresh!: () => void
    const onRefreshExternalSecret = vi.fn(() => new Promise<void>((resolve) => { resolveRefresh = resolve }))
    mount(
      <ResourceActionsBar
        resource={{ kind: 'externalsecrets', group: 'external-secrets.io', namespace: 'payments', name: 'db-creds' }}
        data={makeExternalSecret()}
        onRefreshExternalSecret={onRefreshExternalSecret}
      />,
    )

    const button = Array.from(document.querySelectorAll('button')).find((b) => b.textContent?.includes('Request refresh'))
    expect(button).toBeTruthy()
    expect(button!.disabled).toBe(false)

    act(() => { button!.click() })
    expect(onRefreshExternalSecret).toHaveBeenCalledWith({ namespace: 'payments', name: 'db-creds', uid: 'es-uid-1' })
    expect(button!.disabled).toBe(true)
    expect(button!.textContent).toContain('Requesting refresh')

    await act(async () => { resolveRefresh() })
    expect(button!.disabled).toBe(false)
    expect(document.body.textContent).toContain('Refresh requested')
    expect(document.body.textContent).not.toContain('force-sync')
    expect(document.body.textContent).not.toContain('forceSyncMarker')

    // Navigating to a different ExternalSecret clears the prior requested notice.
    act(() => root!.render(
      <ResourceActionsBar
        resource={{ kind: 'externalsecrets', group: 'external-secrets.io', namespace: 'payments', name: 'api-token' }}
        data={makeExternalSecret({ metadata: { name: 'api-token', uid: 'es-uid-2' } })}
        onRefreshExternalSecret={onRefreshExternalSecret}
      />,
    ))
    expect(document.body.textContent).not.toContain('Refresh requested')
  })

  it('does not claim Refresh requested when the server refuses refresh and recovers cleanly', async () => {
    const onRefreshExternalSecret = vi.fn().mockRejectedValue(
      new Error('This ExternalSecret has periodic refreshes disabled and does not support manual refresh.'),
    )
    mount(
      <ResourceActionsBar
        resource={{ kind: 'externalsecrets', group: 'external-secrets.io', namespace: 'payments', name: 'db-creds' }}
        data={makeExternalSecret({ spec: { refreshInterval: '0s' } })}
        onRefreshExternalSecret={onRefreshExternalSecret}
      />,
    )

    const button = Array.from(document.querySelectorAll('button')).find((b) => b.textContent?.includes('Request refresh'))
    expect(button).toBeTruthy()
    expect(button!.disabled).toBe(false)

    const unhandled = vi.fn()
    process.on('unhandledRejection', unhandled)
    await act(async () => { button!.click() })
    await new Promise((resolve) => setTimeout(resolve, 10))
    process.off('unhandledRejection', unhandled)

    expect(unhandled).not.toHaveBeenCalled()
    expect(button!.disabled).toBe(false)
    expect(document.body.textContent).not.toContain('Refresh requested')
  })

  it('disables Request refresh for CreatedOnce policy and omits control when callback is withheld', () => {
    mount(
      <ResourceActionsBar
        resource={{ kind: 'externalsecrets', group: 'external-secrets.io', namespace: 'payments', name: 'db-creds' }}
        data={makeExternalSecret({ spec: { refreshPolicy: 'CreatedOnce' } })}
        onRefreshExternalSecret={vi.fn()}
      />,
    )
    const button = Array.from(document.querySelectorAll('button')).find((b) => b.textContent?.includes('Request refresh'))
    expect(button).toBeTruthy()
    expect(button!.disabled).toBe(true)

    act(() => root!.render(
      <ResourceActionsBar
        resource={{ kind: 'externalsecrets', group: 'external-secrets.io', namespace: 'payments', name: 'db-creds' }}
        data={makeExternalSecret()}
      />,
    ))
    const hiddenBtn = Array.from(document.querySelectorAll('button')).find((b) => b.textContent?.includes('Request refresh'))
    expect(hiddenBtn).toBeUndefined()
  })
})
