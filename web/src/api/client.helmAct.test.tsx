// @vitest-environment jsdom
//
// Helm buttons say why they're off: an operator switch or Radar's ceiling
// before the person's own RBAC.
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, expect, it, vi } from 'vitest'

const capabilities = vi.hoisted(() => ({ value: {} as Record<string, unknown> }))
vi.mock('../contexts/CapabilitiesContext', () => ({
  useIsAuthEnabled: () => true,
  useNamespacedCapabilities: () => capabilities.value,
}))

const { useCanHelmAct } = await import('./client')

vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
afterEach(() => {
  vi.unstubAllGlobals()
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true)
})

async function helmAct(caps: Record<string, unknown>) {
  capabilities.value = { canHelmWrite: false, helmWriteUnknown: false, ...caps }
  let answer: ReturnType<typeof useCanHelmAct> | undefined
  function Probe() {
    answer = useCanHelmAct('shop')
    return null
  }
  const root = createRoot(document.createElement('div'))
  await act(async () => root.render(<Probe />))
  root.unmount()
  return answer
}

it('names the operator switch, not a grant, when Helm writes are turned off', async () => {
  expect(await helmAct({ reasons: { helmWrite: 'radar_disabled' } })).toEqual({ allowed: false, reason: 'Turned off on this Radar by its operator' })
})

it("names the ceiling's grant when the ceiling refuses", async () => {
  expect(await helmAct({ reasons: { helmWrite: 'radar_ceiling' }, needs: { helmWrite: { capabilities: ['edit', 'secrets'], namespace: 'shop' } } }))
    .toEqual({ allowed: false, reason: 'Not enabled for Radar on this cluster: needs edit and secrets in shop.' })
})

it('explains Radar namespace protection even when the role allows Helm', async () => {
  expect(await helmAct({ namespaceProtected: true, canHelmWrite: true }))
    .toEqual({ allowed: false, reason: 'Radar protects its own namespace. Use Helm outside Radar to manage this release.' })
})

it("keeps the person's own denial", async () => {
  expect((await helmAct({ reasons: { helmWrite: 'user_denied' } }))?.reason).toBe("Your Kubernetes permissions don't allow managing Helm releases in shop (creating Secrets there).")
})
