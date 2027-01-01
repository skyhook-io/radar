// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it, vi } from 'vitest'

vi.mock('../../api/substrateWorkspace', async (orig) => ({
  ...(await orig<typeof import('../../api/substrateWorkspace')>()),
  useSubstrateActor: () => ({ data: undefined, error: null, isLoading: true, refetch: () => {} }),
}))
vi.mock('@skyhook-io/k8s-ui', async (orig) => ({
  ...(await orig<typeof import('@skyhook-io/k8s-ui')>()),
  ResourceDetailDrawer: ({ isOpen, children }: { isOpen: boolean; children: () => React.ReactNode }) => <div data-drawer data-open={isOpen}>{children()}</div>,
}))

import { SubstrateActorDrawer } from './SubstrateActorDrawer'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

it('still shows its actor while it slides out', async () => {
  const host = document.createElement('div')
  document.body.appendChild(host)
  const root = createRoot(host)
  const show = (name: string | null) => act(async () => root.render(
    <SubstrateActorDrawer actor={name ? { atespace: 'team', name } : null} onClose={() => {}} onOpenFull={() => {}} onOpenSubject={() => {}} />,
  ))
  const drawer = () => host.querySelector<HTMLElement>('[data-drawer]')
  await show('worker-1')
  expect(drawer()?.querySelector('[aria-label="Actor worker-1"]')).not.toBeNull()
  await show(null)
  expect(drawer()?.dataset.open).toBe('false')
  expect(drawer()?.querySelector('[aria-label="Actor worker-1"]')).not.toBeNull()
  await act(async () => root.unmount())
  host.remove()
})
