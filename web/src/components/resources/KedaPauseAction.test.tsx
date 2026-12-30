// @vitest-environment jsdom
import { act } from 'react'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { RESOURCE_ACTION_IDS, ResourceActionsBar, type GitOpsWriteGuard, type ResourceActionPreviewResponse } from '@skyhook-io/k8s-ui'
import { getApiBase, setApiBase } from '../../api/config'
import { observeConnectionStatus, resetConnectionBindingForTest } from '../../api/connectionBinding'
import { useResourceActionAdapter } from '../../api/resourceActions'
import { showApiSuccess } from '../ui/Toast'
import { SveltosPauseAction } from './SveltosPauseAction'
import { SVELTOS_CONFIG_GROUP, SVELTOS_PAUSE_ANNOTATION } from '@skyhook-io/k8s-ui/components/resources/resource-utils-sveltos'
import { KedaPauseAction, type KedaScaler } from './KedaPauseAction'

vi.mock('../ui/Toast', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../ui/Toast')>()
  return { ...actual, showApiSuccess: vi.fn(), showApiError: vi.fn(), showApiNotice: vi.fn() }
})
const blocked = vi.hoisted(() => ({ reason: undefined as string | undefined, upgrade: undefined as { feature: string; currentVersion?: string } | undefined, sharedAccount: false }))
const cloud = vi.hoisted(() => ({ role: undefined as string | undefined, caps: {} as Record<string, unknown> }))
vi.mock('../../api/client', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../../api/client')>()
  return {
    ...actual,
    useCloudRole: () => ({ role: cloud.role }),
    useRadarFeature: (feature: string, ...rest: []) => feature === 'kedaPause'
      ? { support: blocked.upgrade ? 'unsupported' : blocked.reason ? 'unknown' : 'supported', blockedReason: blocked.reason, upgrade: blocked.upgrade }
      : (actual.useRadarFeature as (feature: string, ...rest: []) => unknown)(feature, ...rest),
  }
})
vi.mock('../../contexts/CapabilitiesContext', async (importOriginal) => ({
  ...await importOriginal<typeof import('../../contexts/CapabilitiesContext')>(),
  useSharedServiceAccount: () => blocked.sharedAccount,
  useCapabilitiesContext: () => cloud.caps,
}))
const guardState = vi.hoisted(() => ({ guard: undefined as GitOpsWriteGuard | undefined, targets: [] as unknown[] }))
vi.mock('../../hooks/useGitOpsWriteGuard', () => ({
  useGitOpsWriteGuard: (args: unknown) => { guardState.targets.push(args); return { guard: guardState.guard } },
}))

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

const PAUSED = 'autoscaling.keda.sh/paused'
const REPLICAS = 'autoscaling.keda.sh/paused-replicas'
const NO_OWNER: GitOpsWriteGuard = { owner: null, helmRelease: null, pending: false, level: 'none', perWrite: [], summary: '', syncPolicy: null, requiresAck: false, ownershipError: null }
const MAY_REVERT: GitOpsWriteGuard = { ...NO_OWNER, level: 'may-revert', requiresAck: true, ownershipError: 'Radar can’t tell who manages this.' }

const scaler = (annotations: Record<string, string> = {}, kind = 'ScaledObject', extra: Record<string, unknown> = {}): KedaScaler => ({
  apiVersion: 'keda.sh/v1alpha1',
  kind,
  metadata: { namespace: 'shop', name: 'web-scaler', uid: 'so-uid', annotations },
  spec: { minReplicaCount: 1, scaleTargetRef: { name: 'web' } },
  ...extra,
})

function preview(actionId: string, body: { parameters?: Record<string, unknown> }): ResourceActionPreviewResponse {
  return {
    actionId,
    actionVersion: 1,
    target: { namespace: 'shop', name: 'web-scaler', uid: 'so-uid', apiVersion: 'keda.sh/v1alpha1' },
    previewedAs: { user: 'alice@example.com' },
    summary: `server summary ${JSON.stringify(body.parameters ?? {})}`,
    changes: actionId.endsWith('/Profile/resume') || actionId.endsWith('/Profile/pause') ? [{ object: { apiVersion: 'config.projectsveltos.io/v1beta1', kind: 'Profile', name: 'web-scaler', uid: 'so-uid' }, changeType: 'update', deltas: [{ path: 'metadata.annotations', before: 'present' }] }] : [],
    facts: { gitops: { state: 'incomplete', reason: 'user_forbidden' } },
    warnings: [],
    fromPreview: { digest: `v1:sha256:${'a'.repeat(64)}`, actionVersion: 1, apiVersion: 'keda.sh/v1alpha1', preconditions: [{ strategy: 'resource_version', uid: 'so-uid', resourceVersion: '10' }] },
  }
}

function Harness({ data, menu }: { data: KedaScaler; menu?: boolean }) {
  const adapter = useResourceActionAdapter()
  if (data.kind === 'Profile' || data.kind === 'ClusterProfile') {
    const profile = { ...data, spec: { syncMode: 'Continuous' } }
    if (menu) return <SveltosPauseAction profile={profile} adapter={adapter} enabled menu />
    return <ResourceActionsBar
      resource={{ kind: data.kind.toLowerCase() + 's', group: SVELTOS_CONFIG_GROUP, namespace: data.metadata?.namespace ?? '', name: 'web-scaler' }}
      data={data}
      integrationActions={<SveltosPauseAction profile={profile} adapter={adapter} enabled />}
    />
  }
  return (
    <ResourceActionsBar
      resource={{ kind: data.kind === 'ScaledJob' ? 'scaledjobs' : 'scaledobjects', group: 'keda.sh', namespace: 'shop', name: 'web-scaler' }}
      data={data}
      integrationActions={<KedaPauseAction scaler={data} adapter={adapter} />}
    />
  )
}

describe('KedaPauseAction', () => {
  let host: HTMLDivElement
  let root: Root
  let client: QueryClient
  let calls: Array<{ url: string; body?: Record<string, any> }>
  let originalApiBase: string
  let access: Record<string, unknown>
  let profileRead: Promise<Response> | undefined
  let alreadyResumed: boolean
  let replicas: number | Promise<number> | undefined

  beforeEach(() => {
    originalApiBase = getApiBase()
    setApiBase('/api')
    calls = []
    access = { access: 'allowed' }
    profileRead = undefined
    alreadyResumed = false
    replicas = 2
    Object.assign(blocked, { reason: undefined, upgrade: undefined, sharedAccount: false })
    Object.assign(cloud, { role: undefined, caps: {} })
    Object.assign(guardState, { guard: NO_OWNER, targets: [] })
    resetConnectionBindingForTest()
    observeConnectionStatus({ connectionId: 'conn-1' })
    host = document.createElement('div')
    document.body.appendChild(host)
    root = createRoot(host)
    client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
    client.setQueryData(['connection-status'], { context: 'test' })
    client.setQueryData(['version-check', getApiBase()], {})
    client.setQueryData(['capabilities'], { features: { resourceActions: true, kedaPause: true }, reviewedActions: { contractVersion: 1, actions: Object.values(RESOURCE_ACTION_IDS) } })
    vi.stubGlobal('fetch', vi.fn<typeof fetch>(async (input, init) => {
      const url = String(input)
      const body = typeof init?.body === 'string' ? JSON.parse(init.body) : undefined
      calls.push({ url, body })
      if (profileRead && url.includes('/resources/profiles/')) return profileRead
      if (url.endsWith('/access')) return Response.json(access)
      if (url.endsWith('/preview')) {
        const reviewed = preview(url.slice('/api/resource-actions/'.length, -'/preview'.length), body)
        if (alreadyResumed) {
          reviewed.changes = []
          reviewed.summary = "This profile isn't paused."
        }
        return Response.json(reviewed)
      }
      if (url.endsWith('/execute')) return Response.json({ executionId: body.executionId, outcome: 'applied', executedAs: { user: 'alice@example.com' }, effects: [] })
      if (url.includes('/resources/deployments/shop/web')) {
        return replicas === undefined ? Response.json({ error: 'forbidden' }, { status: 403 }) : Response.json({ resource: { spec: { replicas: await replicas } } })
      }
      return Response.json({})
    }))
  })

  afterEach(async () => {
    await act(async () => root.unmount())
    host.remove()
    document.body.replaceChildren()
    client.clear()
    setApiBase(originalApiBase)
    resetConnectionBindingForTest()
    vi.unstubAllGlobals()
    vi.clearAllMocks()
  })

  const render = (data: KedaScaler, menu = false) =>
    act(async () => root.render(<QueryClientProvider client={client}><MemoryRouter><Harness data={data} menu={menu} /></MemoryRouter></QueryClientProvider>))
  const buttons = (label: string) => [...document.querySelectorAll('button')].filter((b) => b.textContent?.trim() === label)
  const labels = () => [...host.querySelectorAll('[data-action-group] button')].map((b) => b.textContent?.trim()).filter((t) => t?.endsWith('…'))
  const text = () => document.body.textContent ?? ''
  const press = (label: string) => act(async () => buttons(label).at(-1)!.click())
  const previews = () => calls.filter((c) => c.url.endsWith('/preview')).map((c) => c.body!.parameters ?? {})
  const open = async (data: KedaScaler, label: string) => {
    await render(data)
    await vi.waitFor(() => expect(buttons(label)[0]?.disabled).toBe(false))
    await press(label)
  }
  const radioInput = (label: string) => [...document.querySelectorAll('label')].find((l) => l.textContent?.startsWith(label))!.querySelector('input') as HTMLInputElement
  const radio = async (label: string) => {
    await vi.waitFor(() => expect(radioInput(label).disabled).toBe(false))
    await act(async () => radioInput(label).click())
  }
  const reason = async () => {
    const wrapper = buttons('Pause…')[0].parentElement!
    await act(async () => { wrapper.dispatchEvent(new MouseEvent('mouseover', { bubbles: true })); wrapper.focus() })
    await vi.waitFor(() => expect(document.querySelector('[role="tooltip"]')).not.toBeNull())
    return document.querySelector('[role="tooltip"]')!.textContent
  }

  const profile = (annotations: Record<string, string> = {}) => scaler(annotations, 'Profile', { apiVersion: SVELTOS_CONFIG_GROUP + '/v1beta1' })

  it.each([false, true])('checks permission on menu open and offers the right action (paused %s)', async paused => {
    const data = profile(paused ? { [SVELTOS_PAUSE_ANNOTATION]: '' } : {})
    await render(data, true)
    expect(calls.some(c => c.url.endsWith('/access'))).toBe(false)
    await act(async () => host.querySelector<HTMLButtonElement>('button[aria-haspopup]')!.click())
    const verb = paused ? 'resume' : 'pause'
    await vi.waitFor(async () => {
      await act(async () => { await new Promise(resolve => setTimeout(resolve, 0)) })
      const item = document.querySelector<HTMLButtonElement>('[role="menuitem"]')
      expect(item?.textContent).toContain(paused ? 'Resume…' : 'Pause…')
      expect(item?.getAttribute('aria-disabled')).not.toBe('true')
    })
    expect(calls.filter(c => c.url.endsWith('/Profile/' + verb + '/access'))).toHaveLength(1)
    await act(async () => document.querySelector<HTMLButtonElement>('[role="menuitem"]')!.click())
    await vi.waitFor(() => expect(text()).toContain('server summary'))
  })

  it('opens the older-version explanation on click', async () => {
    await open(profile(), 'Pause…')
    await vi.waitFor(() => expect(text()).toContain('On Sveltos before 1.19'))
    await press('On Sveltos before 1.19')
    expect(text()).toContain('apply source changes')
  })

  it('reads changes afresh on each review and keeps the server warning on failure', async () => {
    const data = profile({ [SVELTOS_PAUSE_ANNOTATION]: '' })
    let resolve!: (response: Response) => void
    profileRead = new Promise(done => { resolve = done })
    await open(data, 'Resume…')
    await vi.waitFor(() => expect(text()).toContain('Checking what will change'))
    expect(buttons('Resume')[0].disabled).toBe(true)
    const reviewed = { ...data, spec: { syncMode: 'ContinuousWithDriftDetection' }, metadata: { ...data.metadata, resourceVersion: '10' } }
    await act(async () => resolve(Response.json({ resource: reviewed, sveltos: { results: { resume: {
      leaving: ['west', 'south', 'east', 'north', 'central'].map(name => ({ kind: 'Cluster', namespace: 'lab', name, keepsResources: true })),
      changedFields: ['helmCharts'], removals: [{ kind: 'HelmChart', name: 'shop', clusters: 1, targets: [{ kind: 'SveltosCluster', namespace: 'fleet', name: 'east' }] }],
    } } } })))
    expect(text()).toContain('lab/west')
    expect(text()).not.toContain('server summary')
    expect(text()).toContain('1 more')
    expect(text()).not.toContain('lab/central')
    expect(text()).toContain('will keep deployed resources')
    expect(text()).toContain('may be uninstalled')
    expect(text()).toContain('can be overwritten')
    expect(text()).toContain('Helm charts')
    expect(buttons('Resume')[0].disabled).toBe(false)
    await press('Cancel')
    profileRead = Promise.resolve(Response.json({}, { status: 403 }))
    await open(data, 'Resume…')
    await vi.waitFor(() => expect(text()).toContain('Radar couldn’t check'))
    expect(buttons('Resume')[0].disabled).toBe(false)
    await press('Cancel')
    profileRead = Promise.resolve(Response.json({ resource: { ...data, metadata: { ...data.metadata, resourceVersion: '9' } }, sveltos: { results: { resume: { changedFields: ['helmCharts'] } } } }))
    await open(data, 'Resume…')
    await vi.waitFor(() => expect(text()).toContain('Radar couldn’t check'))
    expect(text()).not.toContain('Helm charts')
    expect(text()).not.toContain('lab/west')
    expect(text()).toContain('server summary')
  })

  it('skips the impact read when the live profile already resumed', async () => {
    alreadyResumed = true
    await open(profile({ [SVELTOS_PAUSE_ANNOTATION]: '' }), 'Resume…')
    await vi.waitFor(() => expect(text()).toContain("This profile isn't paused."))
    expect(calls.some(({ url }) => url.includes('/resources/profiles/'))).toBe(false)
    expect(text()).not.toContain('Radar couldn’t check')
  })

  it('reviews the Sveltos annotation even when its value is false', async () => {
    await open(profile({ [SVELTOS_PAUSE_ANNOTATION]: 'false' }), 'Resume…')
    await vi.waitFor(() => expect(text()).toContain('server summary'))
    expect(calls.some(c => c.url.endsWith('/config.projectsveltos.io/Profile/resume/preview'))).toBe(true)
    expect(guardState.targets.at(-1)).toMatchObject({
      target: { kind: 'Profile', group: SVELTOS_CONFIG_GROUP, namespace: 'shop' },
      writes: [{ scope: 'metadata', paths: [`metadata.annotations["${SVELTOS_PAUSE_ANNOTATION}"]`] }],
    })
  })

  it('offers a cluster-wide pause and explains missing patch access', async () => {
    access = { access: 'denied', reasonCode: 'user_denied' }
    await render({ ...profile(), kind: 'ClusterProfile', metadata: { name: 'web-scaler', uid: 'cp' } })
    await vi.waitFor(() => expect(buttons('Pause…')[0]?.getAttribute('aria-label')).toContain('get and patch'))
    expect(await reason()).toContain('get and patch on clusterprofiles.config.projectsveltos.io')
    expect(buttons('Pause…')[0].disabled).toBe(true)
    expect(calls.find(c => c.url.endsWith('/access'))?.body?.target).toEqual({ name: 'web-scaler' })
  })

  it('hides Sveltos writes on a colliding kind or when absent from the catalog', async () => {
    await render({ ...profile(), apiVersion: 'other.io/v1' })
    expect(labels()).toEqual([])
    client.setQueryData(['capabilities'], { features: { resourceActions: true }, reviewedActions: { contractVersion: 1, actions: ['batch/Job/resume'] } })
    await render(profile())
    expect(labels()).toEqual([])
    expect(calls.some(c => c.url.endsWith('/access'))).toBe(false)
  })

  it.each([
    ['running', scaler(), ['Pause…']],
    ['paused', scaler({ [PAUSED]: 'true' }), ['Resume…', 'Set replicas…']],
    ['held by the count alone', scaler({ [REPLICAS]: '3' }), ['Resume…', 'Set replicas…']],
    ['one-way pause', scaler({ 'autoscaling.keda.sh/paused-scale-in': 'true' }), ['Pause…']],
    ['leftover paused: "false"', scaler({ [PAUSED]: 'false' }, 'ScaledObject', { status: { conditions: [{ type: 'Paused', status: 'True' }] } }), ['Resume…']],
    ['running ScaledJob', scaler({}, 'ScaledJob'), ['Pause…']],
    ['paused ScaledJob', scaler({ [PAUSED]: 'true' }, 'ScaledJob'), ['Resume…']],
  ])('%s', async (_name, data, want) => {
    await render(data)
    expect(labels()).toEqual(want)
  })

  it.each<[string, () => void, KedaScaler, string]>([
    ['older Radar', () => { blocked.upgrade = { feature: 'KEDA pause and resume actions', currentVersion: 'v1.24.2' } }, scaler(), 'KEDA pause and resume actions need a newer Radar on this cluster. It runs v1.24.2.'],
    ['support unknown', () => { blocked.reason = "Couldn't check this cluster's Radar support. Refresh to try again." }, scaler(), "Couldn't check this cluster's Radar support. Refresh to try again."],
    ['denied', () => { access = { access: 'denied', reasonCode: 'user_denied' } }, scaler(), 'You don’t have permission to pause this ScaledObject. It needs get and patch on scaledobjects.keda.sh.'],
    ['denied for the shared account', () => { access = { access: 'denied' }; blocked.sharedAccount = true }, scaler({}, 'ScaledJob'), 'Radar’s ServiceAccount can’t change ScaledJobs. Ask a cluster admin to grant it get and patch on scaledjobs.keda.sh (Helm value rbac.additionalRules).'],
    ['Radar ceiling', () => { access = { access: 'denied', reasonCode: 'radar_ceiling' } }, scaler(), 'Not enabled for Radar on this cluster'],
    ['check failed', () => { access = { access: 'unknown' } }, scaler(), 'Couldn’t check your permission to pause this ScaledObject.'],
    ['being deleted', () => {}, { ...scaler(), metadata: { ...scaler().metadata, deletionTimestamp: '2026-12-01T00:00:00Z' } }, 'This ScaledObject is being deleted.'],
  ])('stays visible and says why it is off: %s', async (_name, arrange, data, want) => {
    arrange()
    await render(data)
    await vi.waitFor(async () => expect(await reason()).toBe(want))
    expect(buttons('Pause…')[0].getAttribute('aria-label')).toBe(`Can't pause: ${want}`)
    expect(buttons('Pause…')[0].disabled).toBe(true)
  })

  const standard = (ownerAccess: string[], blockedBy: Record<string, string> = {}, mode = 'standard') => ({ ownerAccess, ownerAccessSetup: { mode, blocked: blockedBy } })
  const generic = 'It needs get and patch on scaledobjects.keda.sh.'
  const tooOld = 'This cluster’s Radar install is too old to give Owners KEDA access. Upgrade it with its Helm chart: a one-click upgrade changes only the image.'
  it.each<[string, string, Record<string, unknown>, string]>([
    ['a Member', 'member', standard(['argocd', 'keda']), 'Ask an Owner, or a cluster admin who can grant get and patch on scaledobjects.keda.sh.'],
    ['an Owner on a chart from before KEDA', 'owner', standard(['argocd', 'cnpg', 'velero'], { 'velero-download': 'helm' }), tooOld],
    ['an Owner on a chart that reports no setup', 'owner', { impersonation: {} }, tooOld],
    ['a Member on a chart that reports no setup', 'member', { impersonation: {} }, 'Ask an Owner, or a cluster admin who can grant get and patch on scaledobjects.keda.sh.'],
    ['an Owner whose install leaves KEDA out', 'owner', standard(['argocd'], { keda: 'helm' }, 'custom-owner'), 'To give Owners KEDA access, set cloud.defaultRbac.integrationWrite.keda.owner to true in Radar’s Helm values.'],
    ['an Owner whose install does not collect KEDA', 'owner', standard(['argocd'], { keda: 'collection' }), 'Clusters → Manage access shows what Owners need for KEDA.'],
    ['an Owner with KEDA switched off', 'owner', standard(['argocd', 'keda']), 'Check the KEDA switch in Clusters → Manage access.'],
    ['an install that uses its own roles', 'owner', standard([], {}, 'kubernetes'), generic],
    ['people who use their own Kubernetes credentials', 'owner', {}, generic],
    ['a self-hosted user in a group named like the role', 'owner', { impersonation: {}, deployment: { mode: 'in-cluster' } }, generic],
  ])('tells a Radar Cloud user what to do next: %s', async (_name, role, caps, want) => {
    access = { access: 'denied' }
    cloud.role = role
    cloud.caps = { deployment: { mode: 'cloud' }, ...caps }
    await render(scaler())
    await vi.waitFor(async () => expect(await reason()).toBe(`You don’t have permission to pause this ScaledObject. ${want}`))
  })

  const wide = { ownerAccess: ['sveltos'], ownerAccessSetup: { mode: 'standard', namespaceScoped: false } }
  const scoped = { ownerAccess: ['sveltos'], ownerAccessSetup: { mode: 'standard', namespaceScoped: true } }
  const checkSwitch = 'Check the Sveltos switch in Clusters → Manage access.'
  const profilesOnly = 'With rbac.namespaces set, the Sveltos switch covers only Profiles. Ask a cluster admin to grant get and patch on clusterprofiles.config.projectsveltos.io cluster-wide.'
  const unknownScope = 'A Helm chart upgrade can give Owners Sveltos access to this resource only if rbac.namespaces is unset. Ask a cluster admin to grant get and patch on clusterprofiles.config.projectsveltos.io cluster-wide.'
  it.each([
    ['Profile', 'owner', wide, checkSwitch],
    ['Profile', 'owner', scoped, checkSwitch],
    ['ClusterProfile', 'owner', wide, checkSwitch],
    ['ClusterProfile', 'owner', scoped, profilesOnly],
    ['ClusterProfile', 'member', scoped, profilesOnly],
    ['ClusterProfile', 'owner', standard([]), unknownScope],
    ['ClusterProfile', 'member', standard([]), unknownScope],
    ['ClusterProfile', 'owner', { impersonation: {} }, unknownScope],
  ] as const)('explains %s access for %s with %j', async (kind, role, caps, want) => {
    access = { access: 'denied' }
    cloud.role = role
    cloud.caps = { deployment: { mode: 'cloud' }, ...caps }
    const data = profile()
    await render(kind === 'Profile' ? data : { ...data, kind, metadata: { name: 'web-scaler', uid: 'cp' } })
    await vi.waitFor(async () => expect(await reason()).toBe(`You don’t have permission to pause this ${kind}. ${want}`))
  })

  it('names the action each button is off for', async () => {
    access = { access: 'denied' }
    await render(scaler({ [PAUSED]: 'true' }))
    await vi.waitFor(() => expect(buttons('Set replicas…')[0].getAttribute('aria-label')).toBe(`Can't set replicas: You don’t have permission to set replicas on this ScaledObject. ${generic}`))
    expect(buttons('Resume…')[0].getAttribute('aria-label')).toBe(`Can't resume: You don’t have permission to resume this ScaledObject. ${generic}`)
  })

  it('keeps the current replicas unless the user sets a count', async () => {
    await open(scaler(), 'Pause…')
    await vi.waitFor(() => expect(text()).toContain('Keep current replicas (2 now)'))
    expect(previews()).toEqual([{}])
    expect(text()).not.toContain('has 0 replicas now')
    await radio('Hold at a set count')
    await vi.waitFor(() => expect(previews().at(-1)).toEqual({ replicas: 2 }))
    await radio('Keep current replicas')
    await vi.waitFor(() => expect(previews().at(-1)).toEqual({}))
    await vi.waitFor(() => expect(buttons('Pause')[0].disabled).toBe(false))
    await press('Pause')
    await vi.waitFor(() => expect(showApiSuccess).toHaveBeenCalledWith('Pause requested'))
    expect(calls.find((c) => c.url.endsWith('/execute'))?.url).toBe('/api/resource-actions/keda.sh/ScaledObject/pause/execute')
  })

  it('warns that keeping 0 replicas stops triggers from starting Pods', async () => {
    replicas = 0
    await open(scaler(), 'Pause…')
    await vi.waitFor(() => expect(text()).toContain('Deployment web has 0 replicas now. If it still has 0 when KEDA pauses it, triggers can’t start Pods until autoscaling is resumed.'))
  })

  it('offers the choice without a count when the workload is unreadable', async () => {
    replicas = undefined
    await open(scaler(), 'Pause…')
    await vi.waitFor(() => expect(calls.some((c) => c.url.includes('/resources/deployments/shop/web'))).toBe(true))
    expect(text()).toContain('Keep current replicas')
    expect(text()).not.toContain(' now)')
    await radio('Hold at a set count')
    await vi.waitFor(() => expect(previews().at(-1)).toEqual({ replicas: 1 }))
  })

  it('waits for the current count before offering to hold one', async () => {
    let answer!: (count: number) => void
    replicas = new Promise<number>((resolve) => { answer = resolve })
    await open(scaler(), 'Pause…')
    expect(radioInput('Hold at a set count').disabled).toBe(true)
    await act(async () => answer(5))
    await radio('Hold at a set count')
    await vi.waitFor(() => expect(previews().at(-1)).toEqual({ replicas: 5 }))
  })

  it('asks for a different count before setting replicas', async () => {
    let answer!: (count: number) => void
    replicas = new Promise<number>((resolve) => { answer = resolve })
    await open(scaler({ [REPLICAS]: '3' }), 'Set replicas…')
    expect(document.querySelector('[role="dialog"]')?.textContent).toMatch(/Set replicas for web(?!-scaler)/)
    expect(text()).toContain('Choose a different replica count')
    expect(document.querySelector<HTMLInputElement>('input[type="number"]')?.value).toBe('3')
    await act(async () => answer(2))
    await vi.waitFor(() => expect(text()).toContain('Current: 2 replicas'))
    expect(previews()).toEqual([])
    await act(async () => (document.querySelector('[aria-label="Increase replicas"]') as HTMLButtonElement).click())
    await vi.waitFor(() => expect(previews()).toEqual([{ replicas: 4 }]))
    await vi.waitFor(() => expect(buttons('Set replicas')[0].disabled).toBe(false))
    await press('Set replicas')
    await vi.waitFor(() => expect(showApiSuccess).toHaveBeenCalledWith('Replica count requested'))
  })

  it.each([
    ['a pause without a count', { [PAUSED]: 'true' }],
    ['an unreadable count', { [REPLICAS]: 'three' }],
  ])('can hold the count already running after %s', async (_name, annotations) => {
    let answer!: (count: number) => void
    replicas = new Promise<number>((resolve) => { answer = resolve })
    const data = scaler(annotations as Record<string, string>)
    await open(data, 'Set replicas…')
    expect(document.querySelector('input[type="number"], [aria-label="Increase replicas"]')).toBeNull()
    expect(text()).toContain('Reading the current replica count…')
    expect(text()).not.toContain('Choose a replica count')
    await act(async () => answer(2))
    await vi.waitFor(() => expect(buttons('Set replicas')[0].disabled).toBe(false))
    const input = document.querySelector<HTMLInputElement>('input[type="number"]')
    expect(input?.value).toBe('2')
    expect(text()).toContain('Current: 2 replicas')
    expect(previews()).toEqual([{ replicas: 2 }])
    replicas = new Promise<number>((resolve) => { answer = resolve })
    await act(async () => { void client.invalidateQueries({ queryKey: ['resource'] }) })
    await render(data)
    expect(document.querySelector('input[type="number"]')).toBe(input)
    await act(async () => answer(3))
    await vi.waitFor(() => expect(text()).toContain('Current: 3 replicas'))
    expect(document.querySelector<HTMLInputElement>('input[type="number"]')?.value).toBe('2')
    expect(previews()).toEqual([{ replicas: 2 }])
  })

  it('does not start from a count that is out of date', async () => {
    await open(scaler(), 'Pause…')
    await vi.waitFor(() => expect(text()).toContain('Keep current replicas (2 now)'))
    await press('Cancel')
    let answer!: (count: number) => void
    replicas = new Promise<number>((resolve) => { answer = resolve })
    await client.invalidateQueries({ refetchType: 'none' })
    await open(scaler({ [PAUSED]: 'true' }), 'Set replicas…')
    expect(document.querySelector('input[type="number"]')).toBeNull()
    await act(async () => answer(6))
    await vi.waitFor(() => expect(text()).toContain('Current: 6 replicas'))
    await vi.waitFor(() => expect(buttons('Set replicas')[0].disabled).toBe(false))
    expect(previews()).toEqual([{}, { replicas: 6 }])
  })

  it.each([undefined, 0])('asks for a count when the running one is unreadable (cached: %s)', async (cached) => {
    if (cached !== undefined) client.setQueryData(['resource', 'deployments', 'shop', 'web', 'apps'], { resource: { spec: { replicas: cached } } })
    replicas = undefined
    await open(scaler({ [PAUSED]: 'true' }), 'Set replicas…')
    await vi.waitFor(() => expect(document.querySelector('[aria-label="Increase replicas"]')).not.toBeNull())
    expect(client.isFetching({ queryKey: ['resource'] })).toBe(1)
    expect(text()).not.toContain('Current:')
    expect(text()).toContain('Choose a replica count')
    expect(buttons('Set replicas')[0].disabled).toBe(true)
    expect(previews()).toEqual([])
    await act(async () => (document.querySelector('[aria-label="Increase replicas"]') as HTMLButtonElement).click())
    await vi.waitFor(() => expect(previews()).toEqual([{ replicas: 2 }]))
  })

  it('resumes without a replica choice', async () => {
    await open(scaler({ [PAUSED]: 'true' }), 'Resume…')
    expect(text()).toContain('Resume autoscaling for web-scaler')
    expect(document.querySelector('input[type="radio"]')).toBeNull()
    await vi.waitFor(() => expect(buttons('Resume')[0].disabled).toBe(false))
    await press('Resume')
    await vi.waitFor(() => expect(showApiSuccess).toHaveBeenCalledWith('Resume requested'))
  })

  it('waits for the GitOps answer and does not repeat the coarser GitOps line', async () => {
    guardState.guard = undefined
    await open(scaler({}, 'ScaledJob'), 'Pause…')
    await vi.waitFor(() => expect(text()).toContain('server summary'))
    expect(buttons('Pause')[0].disabled).toBe(true)
    expect(text()).not.toMatch(/GitOps/)
    expect(guardState.targets.at(-1)).toMatchObject({
      target: { kind: 'ScaledJob', group: 'keda.sh', namespace: 'shop', name: 'web-scaler' },
      writes: [{ scope: 'metadata', paths: ['metadata.annotations["autoscaling.keda.sh/paused"]'] }],
    })
  })

  it.each<[string, Record<string, string>, string, string | undefined, string[]]>([
    ['keeping the current replicas', {}, 'Pause…', undefined, [PAUSED]],
    ['holding a count', {}, 'Pause…', 'Hold at a set count', [REPLICAS]],
    ['a count that replaces a plain pause', { [PAUSED]: 'true' }, 'Set replicas…', undefined, [PAUSED, REPLICAS]],
    ['resuming a held count', { [REPLICAS]: '3' }, 'Resume…', undefined, [REPLICAS]],
  ])('checks Git only for the annotations it changes: %s', async (_name, annotations, label, choice, want) => {
    await open(scaler(annotations), label)
    if (choice) await radio(choice)
    const path = (key: string) => `metadata.annotations["${key}"]`
    await vi.waitFor(() => expect(guardState.targets.at(-1)).toMatchObject({
      writes: [{ scope: 'metadata', paths: want.map(path) }],
      evidencePaths: [PAUSED, REPLICAS].map(path),
    }))
  })

  it('asks again when the reason for an acknowledgment changes', async () => {
    guardState.guard = MAY_REVERT
    await open(scaler({}), 'Pause…')
    await vi.waitFor(() => expect(text()).toContain('server summary'))
    await act(async () => (document.querySelector('input[type="checkbox"]') as HTMLInputElement).click())
    await vi.waitFor(() => expect(buttons('Pause')[0].disabled).toBe(false))
    guardState.guard = { ...MAY_REVERT, ownershipError: 'Another reason.' }
    await radio('Hold at a set count')
    await vi.waitFor(() => expect(previews().at(-1)).toEqual({ replicas: 2 }))
    expect((document.querySelector('input[type="checkbox"]') as HTMLInputElement).checked).toBe(false)
    expect(buttons('Pause')[0].disabled).toBe(true)
  })

  it('needs an acknowledgment when Git may revert the change', async () => {
    guardState.guard = MAY_REVERT
    await open(scaler({}, 'ScaledJob'), 'Pause…')
    await vi.waitFor(() => expect(text()).toContain('server summary'))
    expect(buttons('Pause')[0].disabled).toBe(true)
    await act(async () => (document.querySelector('input[type="checkbox"]') as HTMLInputElement).click())
    expect(buttons('Pause')[0].disabled).toBe(false)
  })
})
