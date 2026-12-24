import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it, vi } from 'vitest'

vi.mock('../api/client', () => ({
  useCapabilities: vi.fn(() => ({ data: undefined, error: null })),
  useNamespaceCapabilities: vi.fn(),
}))

import { useCapabilities, useNamespaceCapabilities } from '../api/client'
import { CapabilitiesProvider, useCapabilitiesContext, useNamespacedCapabilities, useSharedServiceAccount } from './CapabilitiesContext'
import { showsPortForward } from '../components/portforward/portForwardVisibility'

function LocalTerminalCapability() {
  return <span>{String(useCapabilitiesContext().localTerminal)}</span>
}

describe('CapabilitiesContext local terminal defaults', () => {
  it('fails closed when a standalone surface has no provider', () => {
    expect(renderToStaticMarkup(<LocalTerminalCapability />)).toBe('<span>false</span>')
  })

  it('preserves the local loading default inside CapabilitiesProvider', () => {
    const markup = renderToStaticMarkup(
      <CapabilitiesProvider>
        <LocalTerminalCapability />
      </CapabilitiesProvider>,
    )

    expect(markup).toBe('<span>true</span>')
  })
})

function NamespaceReasons() {
  const { reasons, needs } = useNamespacedCapabilities('shop')
  return <span>{JSON.stringify({ reasons, needs })}</span>
}

describe('useNamespacedCapabilities reasons', () => {
  const global = { reasons: { exec: 'radar_ceiling' }, needs: { exec: { capabilities: ['operate'] } } }

  function render(nsData: unknown) {
    vi.mocked(useCapabilities).mockReturnValue({ data: global, error: null } as never)
    vi.mocked(useNamespaceCapabilities).mockReturnValue({ data: nsData, error: null, isPending: false } as never)
    return renderToStaticMarkup(<CapabilitiesProvider><NamespaceReasons /></CapabilitiesProvider>)
  }

  it('does not fall back to global reasons when the namespace answer has none', () => {
    expect(render({ exec: true })).toBe('<span>{}</span>')
  })

  it('uses global reasons until the namespace answer arrives', () => {
    expect(render(undefined)).toContain('radar_ceiling')
  })
})

function SharedServiceAccount() {
  return <span>{String(useSharedServiceAccount())}</span>
}

describe('useSharedServiceAccount', () => {
  it.each([
    ['in-cluster without sign-in', { deployment: { mode: 'in-cluster' } }, true],
    ['in-cluster with sign-in', { deployment: { mode: 'in-cluster' }, authEnabled: true }, false],
    ['in-cluster for a named user', { deployment: { mode: 'in-cluster' }, username: 'dana' }, false],
    ['local', { deployment: { mode: 'local' } }, false],
  ])('%s', (_name, data, want) => {
    vi.mocked(useCapabilities).mockReturnValue({ data, error: null } as never)
    expect(renderToStaticMarkup(<CapabilitiesProvider><SharedServiceAccount /></CapabilitiesProvider>)).toBe(`<span>${want}</span>`)
  })
})

function NamespaceProtected() {
  return <span>{String(useNamespacedCapabilities('radar').namespaceProtected)}</span>
}

describe('a namespace blocked in Radar', () => {
  it('reaches the page from the namespace answer, and only from it', () => {
    const answer = vi.mocked(useNamespaceCapabilities)
    answer.mockReturnValue({ data: { namespaceProtected: true }, error: null, isPending: false } as unknown as ReturnType<typeof useNamespaceCapabilities>)
    expect(renderToStaticMarkup(<CapabilitiesProvider><NamespaceProtected /></CapabilitiesProvider>)).toBe('<span>true</span>')
    answer.mockReturnValue({ data: undefined, error: null, isPending: true } as unknown as ReturnType<typeof useNamespaceCapabilities>)
    expect(renderToStaticMarkup(<CapabilitiesProvider><NamespaceProtected /></CapabilitiesProvider>)).toBe('<span>false</span>')
  })

  it('hides Forward, both the live forward and the kubectl command', () => {
    expect(showsPortForward(true, true, true)).toBe(false)
    expect(showsPortForward(false, true, false)).toBe(false)
    // Otherwise as before: live forward locally with RBAC, the command elsewhere.
    expect(showsPortForward(true, false, true)).toBe(true)
    expect(showsPortForward(false, false, true)).toBe(false)
    expect(showsPortForward(false, false, false)).toBe(true)
  })
})
