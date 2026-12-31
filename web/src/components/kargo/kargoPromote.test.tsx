// @vitest-environment jsdom
import { act, type ReactNode } from 'react'
import { createRoot } from 'react-dom/client'
import { afterEach, describe, expect, it, vi } from 'vitest'
import type { ActionConfirmDialogProps } from '@skyhook-io/k8s-ui'
import type { KargoCapabilitiesResponse, KargoLagView, KargoStageCapability } from '../../api/kargo'
import { radarFeatureSupport } from '../../api/radarFeatures'
import { stage } from './kargo.fixtures'
import { ApiError } from '../../api/client'
import { KARGO_PERMISSION_UNKNOWN, KargoPromote, promoteBlocked, promoteOffer } from './KargoPromote'

const state = vi.hoisted(() => ({ caps: undefined as KargoCapabilitiesResponse | undefined, dialog: null as ActionConfirmDialogProps | null, mutate: vi.fn(), refresh: vi.fn(), error: null as Error | null, tooltips: [] as string[], ownerHint: undefined as string | undefined }))
vi.mock('../../api/kargo', () => ({
  useKargoCapabilities: () => ({ data: state.caps }),
  useKargoPromote: () => ({ mutate: state.mutate, reset: () => { state.error = null }, isPending: false, error: state.error, outcomeError: null }),
  useKargoRefresh: () => state.refresh,
}))
vi.mock('../resources/pauseAction', () => ({ useOwnerGrantHint: () => state.ownerHint }))
vi.mock('../ui/Toast', () => ({ useToast: () => ({ showSuccess: vi.fn() }) }))
vi.mock('@skyhook-io/k8s-ui', async (original) => ({
  ...(await original<typeof import('@skyhook-io/k8s-ui')>()),
  Tooltip: (props: { content: ReactNode; children: ReactNode }) => { state.tooltips.push(String(props.content)); return props.children },
  ActionConfirmDialog: (props: ActionConfirmDialogProps) => { state.dialog = props; return <div data-dialog>{props.children}<button data-confirm onClick={props.onConfirm}>Confirm</button></div> },
}))
Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })

let host: HTMLDivElement | undefined
let root: ReturnType<typeof createRoot> | undefined
afterEach(() => {
  if (root) act(() => root!.unmount())
  host?.remove()
  host = undefined
  root = undefined
  state.caps = undefined
  state.dialog = null
  state.mutate.mockClear()
  state.refresh.mockClear()
  state.error = null
  state.tooltips = []
  state.ownerHint = undefined
})

const NEW = 'c9e2bddf7415b036e09b96946d8ecf3a9a2257e5'
const OLD = 'b56f6e30e82989f403c760e5d534403854ce59ef'

const lag = (overrides: Partial<KargoLagView> = {}): KargoLagView => ({
  origin: 'kargo-demo',
  state: 'behind',
  reason: 'autoPromotionOff',
  message: 'Ready to promote.',
  newest: { name: NEW, origin: 'kargo-demo', alias: 'fallacious-robin', versions: ['nginx:1.31.10'] },
  ...overrides,
})

const prod = stage({
  name: 'prod',
  autoPromotion: false,
  current: [{ name: OLD, origin: 'kargo-demo', alias: 'illocutionary-skunk', versions: ['nginx:1.31.9'] }],
  argoCDApps: [{ namespace: 'argocd', name: 'kargo-demo-prod' }],
})

function entry(overrides: Partial<KargoStageCapability> = {}, promotable = true): KargoStageCapability {
  return {
    name: 'prod',
    context: 'kind-kargo',
    uid: 'prod-uid',
    facts: { generation: 3, current: [OLD], currentPromotion: '', lastPromotion: 'prod.01', openPromotions: [], waiting: [{ origin: 'kargo-demo', freight: NEW, promotable }] },
    actions: { promote: { allowed: true, permission: 'allowed' } },
    ...overrides,
  }
}

const caps = (...stages: KargoStageCapability[]): KargoCapabilitiesResponse => ({ context: 'kind-kargo', stages })

function render(l = lag()): HTMLDivElement {
  const el = document.createElement('div')
  const r = createRoot(el)
  host = el
  root = r
  act(() => r.render(<KargoPromote project="kargo-demo" stage={prod} lag={l} />))
  return el
}

describe('Promote offer', () => {
  it('follows the server’s promotable answer, not the lag text', () => {
    expect(promoteOffer(caps(entry({}, false)), 'prod', lag())).toBeUndefined()
    expect(promoteOffer(caps(entry()), 'prod', lag({ state: 'unknown', reason: 'unknown', message: 'Why: unknown.' }))).toBeDefined()
  })

  it('never offers a version the drawer doesn’t show', () => {
    expect(promoteOffer(caps(entry()), 'prod', lag({ newest: { name: 'other', origin: 'kargo-demo', versions: [] } }))).toBeUndefined()
    expect(promoteOffer(caps(entry()), 'prod', lag({ origin: 'other-warehouse' }))).toBeUndefined()
    expect(promoteOffer(caps(entry()), 'uat', lag())).toBeUndefined()
  })

  it('is hidden on a Radar that doesn’t advertise kargoPromote', () => {
    expect(radarFeatureSupport('kargoPromote', { features: { kargoWorkspace: true } }, 'v1.22.0')).toBe('unsupported')
    expect(render().querySelector('button')).toBeNull()
  })
})

describe('Promote button', () => {
  it('stays, disabled with the reason, when a version called ready can’t be promoted now', () => {
    const reason = 'A promotion to prod is waiting to start.'
    const blocked = entry({ actions: { promote: { allowed: false, permission: 'allowed', reason } } }, false)
    state.caps = caps(blocked)
    const button = render().querySelector('button')!
    expect([button.textContent, button.disabled]).toEqual(['Promote fallacious-robin', true])
    expect(state.tooltips).toContain(reason)
    expect(promoteBlocked(undefined, new Error('boom'), 'prod', lag())).toContain('boom')
    // The drawer already says what an unready version waits for.
    expect(promoteBlocked(caps(blocked), null, 'prod', lag({ reason: 'verificationFailedUpstream' }))).toBeUndefined()
  })

  it('offers the version that can go now while the newest is held back, and sends that one', () => {
    const NEWEST = 'd00d2bddf7415b036e09b96946d8ecf3a9a2257e5'
    const held = lag({ reason: 'verifyingUpstream', message: 'Verifying in uat.', newest: { name: NEWEST, origin: 'kargo-demo', alias: 'newest-one', versions: ['nginx:1.32.0'] }, ready: lag().newest })
    state.caps = caps(entry({ facts: { ...entry().facts, waiting: [{ origin: 'kargo-demo', freight: NEWEST, promotable: false }, { origin: 'kargo-demo', freight: NEW, promotable: true }] } }))
    const el = render(held)
    expect(el.querySelector('button')!.textContent).toBe('Promote fallacious-robin')
    act(() => el.querySelector('button')!.click())
    expect(state.dialog?.title).toBe('Promote fallacious-robin to prod')
    act(() => (el.querySelector('[data-confirm]') as HTMLButtonElement).click())
    expect(state.mutate.mock.calls[0][0].request.params).toEqual({ freight: NEW })
  })

  it('names the version and is disabled with the reason when the account may not promote', () => {
    const reason = "You are not allowed to promote stages/prod (kargo.akuity.io) in namespace kargo-demo"
    state.caps = caps(entry({ actions: { promote: { allowed: false, permission: 'denied', reason } } }))
    const button = render().querySelector('button')!
    expect(button.textContent).toBe('Promote fallacious-robin')
    expect(button.disabled).toBe(true)
    expect(state.tooltips).toContain(reason)
  })

  it('adds what a Radar Cloud user can do about a missing permission', () => {
    const reason = "You are not allowed to promote"
    state.ownerHint = 'To give Owners Kargo access, set the Helm value.'
    state.caps = caps(entry({ actions: { promote: { allowed: false, permission: 'denied', reason } } }))
    render()
    expect(state.tooltips).toContain(`${reason} ${state.ownerHint}`)
  })

  it('stays usable when the permission check failed, and says so', () => {
    state.caps = caps(entry({ actions: { promote: { allowed: true, permission: 'unknown' } } }))
    expect(render().querySelector('button')!.disabled).toBe(false)
    expect(state.tooltips).toContain(KARGO_PERMISSION_UNKNOWN)
  })

  it('confirms with both versions and the auto-promotion line, then sends the facts frozen when it opened', () => {
    state.caps = caps(entry())
    const el = render()
    act(() => el.querySelector('button')!.click())
    expect(state.dialog?.title).toBe('Promote fallacious-robin to prod')
    expect(state.dialog?.notes).toEqual(["If auto-promotion is on for prod and this isn't the version it would pick, Kargo pauses auto-promotion for prod."])
    const dialog = el.querySelector('[data-dialog]')!.textContent!
    expect(dialog.indexOf('nginx:1.31.9')).toBeLessThan(dialog.indexOf('nginx:1.31.10'))
    expect(dialog).toContain('illocutionary-skunk')
    expect(dialog).toContain('argocd/kargo-demo-prod')

    // A refetch while the dialog is open must not change what is confirmed.
    state.caps = caps(entry({ uid: 'recreated', facts: { ...entry().facts, lastPromotion: 'prod.02' } }))
    act(() => root!.render(<KargoPromote project="kargo-demo" stage={prod} lag={lag()} />))
    act(() => (el.querySelector('[data-confirm]') as HTMLButtonElement).click())
    const sent = state.mutate.mock.calls[0][0]
    expect(sent).toEqual({
      stage: 'prod',
      request: { reviewedContext: 'kind-kargo', uid: 'prod-uid', facts: entry().facts, params: { freight: NEW } },
    })
  })
})

describe('Promote confirmation stays honest about what it sends', () => {
  it('won’t open while the card and the capability facts disagree, and reads both again', () => {
    state.caps = caps(entry({ facts: { ...entry().facts, current: ['someone-else-promoted'] } }))
    const el = render()
    const button = el.querySelector('button')!
    expect(button.disabled).toBe(true)
    expect(state.tooltips).toContain('prod changed while Radar was reading it. Radar is reading it again.')
    expect(state.refresh).toHaveBeenCalledTimes(1)
    act(() => button.click())
    expect(state.dialog).toBeNull()
  })

  it('names the Warehouse whose auto-promotion pauses when the stage has several', () => {
    state.caps = caps(entry())
    const multi = { ...prod, whyNotHere: [lag(), lag({ origin: 'charts', state: 'current', reason: 'upToDate', newest: undefined })] }
    const el = document.createElement('div')
    const r = createRoot(el)
    host = el
    root = r
    act(() => r.render(<KargoPromote project="kargo-demo" stage={multi} lag={lag()} />))
    act(() => el.querySelector('button')!.click())
    expect(state.dialog?.notes).toEqual(["If auto-promotion is on for prod and this isn't the version it would pick, Kargo pauses auto-promotion of versions from kargo-demo for prod."])
  })

  it('after a changed refusal keeps Promote off until the user reviews the stage as it is now', () => {
    state.caps = caps(entry())
    const el = render()
    act(() => el.querySelector('button')!.click())
    state.error = new ApiError('prod got a different version since you opened this. Review it again.', 409, { code: 'changed' })
    const rerender = () => act(() => root!.render(<KargoPromote project="kargo-demo" stage={prod} lag={lag()} />))
    rerender()
    // Not read again yet: nothing new to review, and Promote stays off.
    expect(state.dialog?.disabledReason).toBe('Radar is reading prod again. Its current state shows here when it\'s ready.')
    expect(state.dialog?.onBack).toBeUndefined()

    const now = { ...entry().facts, lastPromotion: 'prod.02' }
    state.caps = caps(entry({ facts: now }))
    rerender()
    expect(state.dialog?.disabledReason).toBe('Review prod as it is now, then promote again.')
    act(() => state.dialog!.onBack!())
    expect(state.dialog?.disabledReason).toBeUndefined()
    act(() => (el.querySelector('[data-confirm]') as HTMLButtonElement).click())
    expect(state.mutate.mock.calls[0][0].request.facts).toEqual(now)
  })
})
