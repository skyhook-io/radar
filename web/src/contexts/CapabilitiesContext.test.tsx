import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it, vi } from 'vitest'

vi.mock('../api/client', () => ({
  useCapabilities: vi.fn(() => ({ data: undefined, error: null })),
  useNamespaceCapabilities: vi.fn(),
}))

import { useCapabilities, useNamespaceCapabilities } from '../api/client'
import { CapabilitiesProvider, useCapabilitiesContext, useNamespacedCapabilities } from './CapabilitiesContext'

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
