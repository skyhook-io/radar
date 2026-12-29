// @vitest-environment jsdom
import { act, useState } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it, vi } from 'vitest'

vi.mock('@skyhook-io/k8s-ui', () => ({ ClusterName: ({ name }: { name: string }) => <span>{name}</span> }))
vi.mock('./dock/DockContext', () => ({ useOpenLocalTerminal: () => vi.fn() }))
vi.mock('../api/client', () => ({ useAuthMe: () => ({ data: { authEnabled: false } }), useContexts: () => ({ data: undefined }) }))
vi.mock('../contexts/CapabilitiesContext', () => ({ useCapabilitiesContext: () => ({ localTerminal: false, clusterProxy: true }) }))
vi.mock('./ContextSwitcher', () => ({ ContextSwitcher: () => null }))
vi.mock('./settings/ClusterProxyForm', () => ({
  ClusterProxyForm: ({ context, onSaved }: { context: string; onSaved: () => void }) => {
    const [draftFor] = useState(context)
    saved[context] = onSaved
    return <div data-draft-for={draftFor} />
  },
}))

// What a save still running for a context calls when it ends, as the real form does even after it is gone.
const saved: Record<string, () => void> = {}

const { ConnectionErrorView } = await import('./ConnectionErrorView')
;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

// The failed-switch screen is reused when another switch fails: a proxy typed,
// or still being checked, for the first cluster must not carry over to the next.
it('starts a new proxy form for each failed context', () => {
  const host = document.createElement('div')
  const root = createRoot(host)
  const render = (context: string) => act(() => root.render(
    <ConnectionErrorView connection={{ state: 'disconnected', context, errorType: 'network', error: 'x' }} onRetry={() => {}} isRetrying={false} />,
  ))
  render('staging')
  render('prod')
  expect(host.querySelector('[data-draft-for]')?.getAttribute('data-draft-for')).toBe('prod')
  act(() => root.unmount())
})

// The save keeps running when the user leaves, and its result must not act on
// a screen they left: Back means stay, and another failed cluster is not this one.
it('retries after a save only while the screen for that cluster is still shown', () => {
  const host = document.createElement('div')
  const root = createRoot(host)
  const onRetry = vi.fn()
  const render = (context: string) => act(() => root.render(
    <ConnectionErrorView connection={{ state: 'disconnected', context, errorType: 'network', error: 'x' }} onRetry={onRetry} isRetrying={false} />,
  ))
  render('staging')
  const stagingSaved = saved.staging
  act(() => stagingSaved())
  expect(onRetry).toHaveBeenCalledTimes(1)

  render('prod')
  act(() => stagingSaved())
  expect(onRetry).toHaveBeenCalledTimes(1)

  const prodSaved = saved.prod
  act(() => root.unmount())
  prodSaved()
  expect(onRetry).toHaveBeenCalledTimes(1)
})
