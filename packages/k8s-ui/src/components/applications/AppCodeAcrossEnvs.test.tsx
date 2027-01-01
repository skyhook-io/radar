// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { AppEnvironmentsPanel, AppCodeFact } from './AppCodeAcrossEnvs'
import { ApplicationDeploys } from './ApplicationDeploys'
import { RegistryAccessModeContext } from '../code/RegistryAccessContext'
import { summarizeEnv, type AppCodeChange } from '../../utils/app-code'
import type { WorkloadSourceResponse } from '../../types/workload-source'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

const SHA_A = 'a'.repeat(40)
const SHA_B = 'b'.repeat(40)
const REPO = 'https://github.com/acme/api'

function envInput(appKey: string, name: string, revision?: string) {
  const source: WorkloadSourceResponse = {
    workload: { group: 'apps', kind: 'Deployment', namespace: name, name: 'api' },
    observedAt: '2026-11-29T00:00:00Z',
    images: [{
      container: 'app', kind: 'container', image: 'ghcr.io/acme/api:1', digest: `sha256:${revision ?? 'x'}`, pods: 1, provenance: 'read',
      source: revision ? { revision: { value: revision, from: 'oci-label' }, repository: { value: REPO, from: 'oci-label' } } : {},
    }],
    deployment: { scope: 'manager', manager: { group: 'argoproj.io', kind: 'Application', namespace: 'argocd', name: `api-${name}` }, tool: 'argocd', sources: [{ revision: 'c'.repeat(40) }] },
  }
  return { appKey, env: name, workloads: [{ workload: { kind: 'Deployment', group: 'apps', namespace: name, name: 'api' }, status: 'ready' as const, source }] }
}

function env(appKey: string, name: string, revision?: string) {
  return summarizeEnv(envInput(appKey, name, revision))
}

let root: Root | null = null
let host: HTMLElement | null = null
afterEach(() => {
  act(() => root?.unmount())
  host?.remove()
  root = null
  host = null
})

function mount(node: React.ReactNode) {
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
  act(() => root!.render(node))
  return host
}

describe('AppEnvironmentsPanel', () => {
  it('lists each environment with its code and state, and says which differs from the viewed one', () => {
    const staging = summarizeEnv({ ...envInput('s', 'fixture-staging', SHA_A), health: 'healthy', ready: 1, desired: 1 })
    const prod = summarizeEnv({ ...envInput('p', 'fixture-prod', SHA_B), health: 'degraded', ready: 1, desired: 2, rolloutNote: 'Rollout stalled' })
    const el = mount(<AppEnvironmentsPanel envs={[staging, prod]} viewedKey="p" envTokens={new Set()} onSwitch={() => {}} />)
    const text = el.textContent ?? ''
    expect(text).toContain('Environments')
    expect(text).toContain('fixture-staging runs different code from fixture-prod')
    expect(text).toContain('1/2 ready')
    expect(text).toContain('Argo CD synced config ccccccc')
    expect(text).toContain('Rollout stalled')
    const compare = [...el.querySelectorAll('a')].find((a) => a.textContent?.startsWith('differs'))
    expect(compare?.getAttribute('href')).toBe(`${REPO}/compare/${SHA_A}..${SHA_B}`)
  })

  it('says the code is the same only on verified commits', () => {
    const html = renderToStaticMarkup(<AppEnvironmentsPanel envs={[env('s', 'staging', SHA_A), env('p', 'prod', SHA_A)]} viewedKey="s" envTokens={new Set()} />)
    expect(html).toContain('Same code in every environment')
    const unknown = renderToStaticMarkup(<AppEnvironmentsPanel envs={[env('s', 'staging'), env('p', 'prod')]} viewedKey="s" envTokens={new Set()} />)
    expect(unknown).toContain('commit not known')
    expect(unknown).not.toContain('Same code')
  })

  it('gives the reason a commit is not known, and why environments cannot be compared', () => {
    const auth = (appKey: string, name: string) => {
      const input = envInput(appKey, name)
      input.workloads[0].source.images[0].unknown = { reason: 'registry_auth_required' }
      return summarizeEnv(input)
    }
    const html = renderToStaticMarkup(<AppEnvironmentsPanel envs={[env('s', 'staging', SHA_A), auth('p', 'prod')]} viewedKey="s" envTokens={new Set()} />)
    expect(html).toContain('commit not known · needs registry access')
    const tag = envInput('p', 'prod')
    tag.workloads[0].source.images[0].source = { revisionCandidate: { value: '3bddd44', from: 'image-tag' } }
    expect(renderToStaticMarkup(<AppEnvironmentsPanel envs={[env('s', 'staging', SHA_A), summarizeEnv(tag)]} viewedKey="s" envTokens={new Set()} />))
      .toContain('only a tag, unverified')
  })

  it('does not summarise a partly known environment as one commit for every workload', () => {
    const two = (appKey: string, name: string, workerKnown: boolean) => {
      const a = envInput(appKey, name, SHA_A)
      const w = envInput(appKey, name, workerKnown ? SHA_A : undefined)
      w.workloads[0].workload = { ...w.workloads[0].workload, name: 'worker' }
      w.workloads[0].source = { ...w.workloads[0].source, workload: { ...w.workloads[0].source.workload, name: 'worker' } }
      if (!workerKnown) w.workloads[0].source.images[0].unknown = { reason: 'no_source_metadata' }
      return summarizeEnv({ ...a, workloads: [...a.workloads, ...w.workloads] })
    }
    const el = mount(<AppEnvironmentsPanel envs={[two('s', 'staging', true), two('p', 'prod', false)]} viewedKey="s" envTokens={new Set()} />)
    const text = el.textContent ?? ''
    expect(text).toContain('2 workloads · aaaaaaa · worker › app commit not known')
    expect(text).toContain("commit not known · image doesn't record its commit")
    expect(text).toContain("can't compare")
    const names = [...el.querySelectorAll('tbody tr td:first-child')].map((td) => td.textContent).filter((t) => t === 'api' || t === 'worker')
    expect(names).toEqual(['api', 'worker'])
  })

  it('opens a workload of the viewed environment from the grid, and offers only a switch for another environment', () => {
    const two = (appKey: string, name: string, workerKnown: boolean) => {
      const a = envInput(appKey, name, SHA_A)
      const w = envInput(appKey, name, workerKnown ? SHA_A : undefined)
      w.workloads[0].workload = { ...w.workloads[0].workload, name: 'worker' }
      w.workloads[0].source = { ...w.workloads[0].source, workload: { ...w.workloads[0].source.workload, name: 'worker' } }
      if (!workerKnown) w.workloads[0].source.images[0].unknown = { reason: 'registry_auth_required' }
      return summarizeEnv({ ...a, workloads: [...a.workloads, ...w.workloads] })
    }
    const opened: string[] = []
    const switched: string[] = []
    const envs = [two('s', 'staging', true), two('p', 'prod', false)]
    const el = mount(
      <AppEnvironmentsPanel
        envs={envs}
        viewedKey="s"
        envTokens={new Set()}
        onSwitch={(key) => switched.push(key)}
        onOpenWorkload={(env, ref) => opened.push(`${env.env}/${ref.name}`)}
      />,
    )
    const name = [...el.querySelectorAll('tbody button')].find((b) => b.textContent === 'worker') as HTMLButtonElement
    act(() => name.click())
    const muted = [...el.querySelectorAll('tbody button')].find((b) => b.textContent?.startsWith('commit not known')) as HTMLButtonElement
    expect(muted.getAttribute('aria-label')).toContain('needs registry access')
    expect(muted.getAttribute('aria-label')).toContain('Switch to prod')
    expect(muted.getAttribute('aria-label')).not.toContain('Open worker')
    act(() => muted.click())
    expect(opened).toEqual(['staging/worker'])
    expect(switched).toEqual(['p'])
    act(() => root?.unmount()); host?.remove()

    // Without a switch, another environment's cell is plain muted text.
    const plain = mount(<AppEnvironmentsPanel envs={envs} viewedKey="s" envTokens={new Set()} onOpenWorkload={() => {}} />)
    expect([...plain.querySelectorAll('tbody button')].some((b) => b.textContent?.startsWith('commit not known'))).toBe(false)
    expect(plain.textContent).toContain('commit not known')
  })

  it('names the workload and environment of an unreadable cell for a screen reader', () => {
    const unreadable = summarizeEnv({ appKey: 'p', env: 'prod', workloads: [
      { workload: { kind: 'Deployment', group: 'apps', namespace: 'prod', name: 'api' }, status: 'unreadable' },
      { workload: { kind: 'Deployment', group: 'apps', namespace: 'prod', name: 'worker' }, status: 'ready', source: envInput('p', 'prod', SHA_A).workloads[0].source },
    ] })
    const viewedTwo = summarizeEnv({ ...envInput('s', 'staging', SHA_A), workloads: [
      ...envInput('s', 'staging', SHA_A).workloads,
      { ...envInput('s', 'staging', SHA_A).workloads[0], workload: { kind: 'Deployment', group: 'apps', namespace: 'staging', name: 'worker' } },
    ] })
    const el = mount(<AppEnvironmentsPanel envs={[viewedTwo, unreadable]} viewedKey="s" envTokens={new Set()} onSwitch={() => {}} />)
    const cant = [...el.querySelectorAll('tbody button')].find((b) => b.textContent === "can't read")
    expect(cant?.getAttribute('aria-label')).toBe("can't read: api in prod. Switch to prod")
  })

  it('links each differing environment in the grid, and says why a row with an unknown side can\'t be compared', () => {
    const SHA_C = 'c'.repeat(40)
    const pair = (appKey: string, name: string, apiSha: string, worker: string | undefined) => {
      const a = envInput(appKey, name, apiSha)
      const w = envInput(appKey, name, worker)
      w.workloads[0].workload = { ...w.workloads[0].workload, name: 'worker' }
      w.workloads[0].source = { ...w.workloads[0].source, workload: { ...w.workloads[0].source.workload, name: 'worker' } }
      if (!worker) w.workloads[0].source.images[0].unknown = { reason: 'registry_auth_required' }
      return summarizeEnv({ ...a, workloads: [...a.workloads, ...w.workloads] })
    }
    const el = mount(
      <AppEnvironmentsPanel
        envs={[pair('s', 'staging', SHA_A, SHA_A), pair('p', 'prod', SHA_B, SHA_A), pair('q', 'qa', SHA_C, undefined)]}
        viewedKey="s"
        envTokens={new Set()}
      />,
    )
    const rows = [...el.querySelectorAll('tbody tr')].filter((tr) => tr.querySelector('td')?.textContent === 'api' || tr.querySelector('td')?.textContent === 'worker')
    const api = rows.find((tr) => tr.querySelector('td')?.textContent === 'api')!
    expect(api.textContent).toContain('prod, qa differ')
    const links = [...api.querySelectorAll('a[aria-label^="Compare"]')]
    expect(links.map((a) => [a.textContent, a.getAttribute('href')])).toEqual([
      ['prod', `${REPO}/compare/${SHA_B}..${SHA_A}`],
      ['qa', `${REPO}/compare/${SHA_C}..${SHA_A}`],
    ])
    const worker = rows.find((tr) => tr.querySelector('td')?.textContent === 'worker')!
    const verdict = worker.querySelector('td:last-child')!
    expect(verdict.textContent).toBe("can't compare")
    expect(verdict.querySelector('[aria-label]')?.getAttribute('aria-label')).toContain('qa › worker › app: needs registry access')
  })

  it('keeps each environment\'s state and says why code is not compared past the read limit', () => {
    const big = (appKey: string, name: string) => summarizeEnv({ appKey, env: name, health: 'healthy', ready: 31, desired: 31, complete: false, workloads: [], workloadCount: 31 })
    const html = renderToStaticMarkup(
      <AppEnvironmentsPanel envs={[big('s', 'staging'), big('p', 'prod')]} viewedKey="s" envTokens={new Set()} onSwitch={() => {}} notComparedOver={24} />,
    )
    expect(html).toContain('31 workloads')
    expect(html).toContain('31/31 ready')
    expect(html).toContain('>Open<')
    expect(html).toContain('Code isn&#x27;t compared for apps with more than 24 workloads across environments. Open a workload to see its commit.')
    expect(html).not.toContain('commit not known')
    expect(html).not.toContain('can&#x27;t compare')
  })

  it('adds the private-registry fix to a "needs registry access" reason when the host knows it', () => {
    const auth = envInput('p', 'prod')
    auth.workloads[0].source.images[0].unknown = { reason: 'registry_auth_required' }
    vi.useFakeTimers()
    try {
      const tip = (mode: 'local' | 'eks' | null) => {
        const el = mount(
          <RegistryAccessModeContext.Provider value={mode}>
            <AppEnvironmentsPanel envs={[env('s', 'staging', SHA_A), summarizeEnv(auth)]} viewedKey="s" envTokens={new Set()} />
          </RegistryAccessModeContext.Provider>,
        )
        const cell = [...el.querySelectorAll<HTMLElement>('[tabindex="0"]')].find((n) => n.textContent?.startsWith('commit not known'))!
        act(() => cell.focus())
        act(() => { vi.advanceTimersByTime(350) })
        const text = document.body.querySelector('[role="tooltip"]')?.textContent ?? ''
        act(() => root?.unmount()); host?.remove(); root = null; host = null
        return text
      }
      expect(tip('local')).toContain('Log in to the registry (docker login / cloud CLI) on the machine running Radar.')
      expect(tip(null)).not.toContain('Log in to the registry')
      // The fixture's image is on GHCR: EKS advice doesn't fit it.
      expect(tip('eks')).not.toContain('ECR read')
      const ecrImage = '123456789012.dkr.ecr.us-east-1.amazonaws.com/acme/api:1'
      auth.workloads[0].source.images[0].image = ecrImage
      expect(tip('eks')).toContain("Give Radar's ServiceAccount ECR read (IRSA) and set RADAR_ECR_REGISTRIES.")
    } finally {
      vi.useRealTimers()
    }
  })

  it('names a registry failure over a commit-shaped tag, and says when an environment cannot be read', () => {
    const tag = envInput('p', 'prod')
    tag.workloads[0].source.images[0].source = { revisionCandidate: { value: '3bddd44', from: 'image-tag' } }
    tag.workloads[0].source.images[0].unknown = { reason: 'rate_limited' }
    expect(renderToStaticMarkup(<AppEnvironmentsPanel envs={[env('s', 'staging', SHA_A), summarizeEnv(tag)]} viewedKey="s" envTokens={new Set()} />))
      .toContain('registry rate-limited')

    const two = (appKey: string, name: string) => {
      const a = envInput(appKey, name, SHA_A)
      const w = envInput(appKey, name, SHA_A)
      w.workloads[0].workload = { ...w.workloads[0].workload, name: 'worker' }
      return { ...a, workloads: [...a.workloads, ...w.workloads] }
    }
    const denied = two('p', 'prod')
    const unreadable = summarizeEnv({ ...denied, workloads: denied.workloads.map((w) => ({ workload: w.workload, status: 'unreadable' as const, denied: true })) })
    const html = renderToStaticMarkup(<AppEnvironmentsPanel envs={[summarizeEnv(two('s', 'staging')), unreadable]} viewedKey="s" envTokens={new Set()} />)
    expect(html.match(/>can&#x27;t read</g)?.length).toBe(2)
  })

  it('still builds grid rows and shows readable environments when the viewed environment is unreadable', () => {
    const two = (appKey: string, name: string, apiSha: string, workerSha: string) => {
      const a = envInput(appKey, name, apiSha)
      const w = envInput(appKey, name, workerSha)
      w.workloads[0].workload = { ...w.workloads[0].workload, name: 'worker' }
      w.workloads[0].source = { ...w.workloads[0].source, workload: { ...w.workloads[0].source.workload, name: 'worker' } }
      return { ...a, workloads: [...a.workloads, ...w.workloads] }
    }
    const viewedUnreadable = summarizeEnv({
      ...two('s', 'staging', SHA_A, SHA_B),
      workloads: two('s', 'staging', SHA_A, SHA_B).workloads.map((w) => ({ workload: w.workload, status: 'unreadable' as const, denied: true })),
    })
    const prod = summarizeEnv(two('p', 'prod', SHA_A, SHA_B))
    const el = mount(<AppEnvironmentsPanel envs={[viewedUnreadable, prod]} viewedKey="s" envTokens={new Set()} />)
    const gridRows = [...el.querySelectorAll('tbody tr')].filter((tr) => tr.querySelector('td')?.textContent === 'api' || tr.querySelector('td')?.textContent === 'worker')
    expect(gridRows).toHaveLength(2)
    const apiRow = gridRows.find((tr) => tr.querySelector('td')?.textContent === 'api')!
    const workerRow = gridRows.find((tr) => tr.querySelector('td')?.textContent === 'worker')!
    expect(apiRow.textContent).toContain("can't read")
    expect(apiRow.textContent).toContain('aaaaaaa')
    expect(workerRow.textContent).toContain("can't read")
    expect(workerRow.textContent).toContain('bbbbbbb')
    act(() => root?.unmount()); host?.remove()

    // Also when the viewed environment has fewer workloads (e.g., an extra workload only in prod).
    const emptyViewed = summarizeEnv({
      appKey: 's', env: 'staging',
      workloads: [{ workload: { kind: 'Deployment', group: 'apps', namespace: 'staging', name: 'api' }, status: 'unreadable', denied: true }],
    })
    const el2 = mount(<AppEnvironmentsPanel envs={[emptyViewed, prod]} viewedKey="s" envTokens={new Set()} />)
    const gridRows2 = [...el2.querySelectorAll('tbody tr')].filter((tr) => tr.querySelector('td')?.textContent === 'api' || tr.querySelector('td')?.textContent === 'worker')
    expect(gridRows2).toHaveLength(2)
    expect(gridRows2.find((tr) => tr.querySelector('td')?.textContent === 'worker')?.textContent).toContain('bbbbbbb')
  })

  it('names a workload with no counterpart when environments cannot be compared', () => {
    const staging = envInput('s', 'staging', SHA_A)
    const w = envInput('s', 'staging', SHA_A)
    w.workloads[0].workload = { ...w.workloads[0].workload, name: 'worker' }
    const el = mount(<AppEnvironmentsPanel envs={[summarizeEnv({ ...staging, workloads: [...staging.workloads, ...w.workloads] }), env('p', 'prod', SHA_A)]} viewedKey="s" envTokens={new Set()} />)
    const cant = [...el.querySelectorAll('[aria-label]')].find((n) => n.getAttribute('aria-label')?.startsWith("can't compare"))
    expect(cant?.getAttribute('aria-label')).toContain('worker (staging): no single match in prod')
  })

  it('prefers a registry failure over missing labels during a rollout, and skips a matching sidecar as the blocker', () => {
    const rollout = envInput('p', 'prod')
    const img = rollout.workloads[0].source.images[0]
    rollout.workloads[0].source.images = [
      { ...img, digest: 'sha256:old', platform: 'linux/amd64', unknown: { reason: 'no_source_metadata' } },
      { ...img, digest: 'sha256:new', platform: 'linux/amd64', unknown: { reason: 'registry_auth_required' } },
    ]
    expect(renderToStaticMarkup(<AppEnvironmentsPanel envs={[env('s', 'staging', SHA_A), summarizeEnv(rollout)]} viewedKey="s" envTokens={new Set()} />))
      .toContain('needs registry access')

    const withProxy = (appKey: string, name: string) => {
      const e = envInput(appKey, name, 'abc1234')
      e.workloads[0].source.images[0].source.repository = undefined
      e.workloads[0].source.images.push({ container: 'proxy', kind: 'container', image: 'vendor/proxy:1', digest: 'sha256:proxy', platform: 'linux/amd64', pods: 1, provenance: 'read', source: {}, unknown: { reason: 'no_source_metadata' } })
      return summarizeEnv(e)
    }
    const el = mount(<AppEnvironmentsPanel envs={[withProxy('s', 'staging'), withProxy('p', 'prod')]} viewedKey="s" envTokens={new Set()} />)
    const cant = [...el.querySelectorAll('[aria-label]')].find((n) => n.getAttribute('aria-label')?.startsWith("can't compare"))
    expect(cant?.getAttribute('aria-label')).toContain("commits can't be matched")
    expect(cant?.getAttribute('aria-label')).not.toContain('proxy')
  })

  it("says sidecar image can't be compared (not differs) when platform is assumed and digests are missing", () => {
    const withAssumedProxy = (appKey: string, name: string) => {
      const e = envInput(appKey, name, SHA_A)
      e.workloads[0].source.images.push({
        container: 'proxy',
        kind: 'sidecar',
        image: 'vendor/proxy:1',
        digest: 'sha256:proxy',
        platform: 'linux/amd64',
        platformAssumed: true,
        pods: 1,
        provenance: 'none',
        source: {},
        unknown: { reason: 'no_source_metadata' },
      })
      return summarizeEnv(e)
    }
    const el = mount(<AppEnvironmentsPanel envs={[withAssumedProxy('s', 'staging'), withAssumedProxy('p', 'prod')]} viewedKey="s" envTokens={new Set()} />)
    const cant = [...el.querySelectorAll('[aria-label]')].find((n) => n.getAttribute('aria-label')?.startsWith("can't compare"))
    expect(cant?.getAttribute('aria-label')).toContain("sidecar image can't be compared")
    expect(cant?.getAttribute('aria-label')).not.toContain('sidecar image differs')
  })

  it('names the real cause when a workload has no Pods, a container is only in one env, or a container is mid-rollout', () => {
    // 1. Workload with no Pods in one environment.
    const two = (appKey: string, name: string, workerHasPods: boolean) => {
      const a = envInput(appKey, name, SHA_A)
      const w = envInput(appKey, name, SHA_A)
      w.workloads[0].workload = { ...w.workloads[0].workload, name: 'worker' }
      w.workloads[0].source = { ...w.workloads[0].source, workload: { ...w.workloads[0].source.workload, name: 'worker' }, images: workerHasPods ? w.workloads[0].source.images : [] }
      return summarizeEnv({ ...a, workloads: [...a.workloads, ...w.workloads] })
    }
    let el = mount(<AppEnvironmentsPanel envs={[two('s', 'staging', true), two('p', 'prod', false)]} viewedKey="s" envTokens={new Set()} />)
    let cant = [...el.querySelectorAll('[aria-label]')].find((n) => n.getAttribute('aria-label')?.startsWith("can't compare"))
    expect(cant?.getAttribute('aria-label')).toContain('no running Pods')
    expect(cant?.getAttribute('aria-label')).not.toContain('short SHAs')
    act(() => root?.unmount()); host?.remove()

    // 2. Container present in only one environment.
    const sExtra = envInput('s', 'staging', SHA_A)
    sExtra.workloads[0].source.images.push({
      container: 'helper', kind: 'container', image: 'ghcr.io/acme/helper:1', digest: `sha256:${SHA_B}`, pods: 1, provenance: 'read',
      source: { revision: { value: SHA_B, from: 'oci-label' }, repository: { value: REPO, from: 'oci-label' } },
    })
    el = mount(<AppEnvironmentsPanel envs={[summarizeEnv(sExtra), env('p', 'prod', SHA_A)]} viewedKey="s" envTokens={new Set()} />)
    cant = [...el.querySelectorAll('[aria-label]')].find((n) => n.getAttribute('aria-label')?.startsWith("can't compare"))
    expect(cant?.getAttribute('aria-label')).toContain('helper: only in staging')
    expect(cant?.getAttribute('aria-label')).not.toContain('short SHAs')
    act(() => root?.unmount()); host?.remove()

    // 3. Container mid-rollout (multiple commits in one container).
    const sRollout = envInput('s', 'staging', SHA_A)
    sRollout.workloads[0].source.images.push({
      container: 'app', kind: 'container', image: 'ghcr.io/acme/api:2', digest: 'sha256:short', pods: 1, provenance: 'read',
      source: { revision: { value: 'abc1234', from: 'oci-label' } },
    })
    const pShort = envInput('p', 'prod', 'abc1234')
    pShort.workloads[0].source.images[0].source.repository = undefined
    el = mount(<AppEnvironmentsPanel envs={[summarizeEnv(sRollout), summarizeEnv(pShort)]} viewedKey="s" envTokens={new Set()} />)
    cant = [...el.querySelectorAll('[aria-label]')].find((n) => n.getAttribute('aria-label')?.startsWith("can't compare"))
    expect(cant?.getAttribute('aria-label')).toContain('rollout in progress')
    expect(cant?.getAttribute('aria-label')).not.toContain('short SHAs')
  })

  it('says a workload pair cannot be compared because a source snapshot is stale rather than blaming short SHAs', () => {
    const two = (appKey: string, name: string, staleApi: boolean) => {
      const a = envInput(appKey, name, SHA_A)
      const w = envInput(appKey, name, SHA_A)
      w.workloads[0].workload = { ...w.workloads[0].workload, name: 'worker' }
      w.workloads[0].source = { ...w.workloads[0].source, workload: { ...w.workloads[0].source.workload, name: 'worker' } }
      return summarizeEnv({
        ...a,
        workloads: [
          { ...a.workloads[0], ...(staleApi ? { stale: true } : {}) },
          ...w.workloads,
        ],
      })
    }
    const el = mount(<AppEnvironmentsPanel envs={[two('s', 'staging', false), two('p', 'prod', true)]} viewedKey="s" envTokens={new Set()} />)
    const rows = [...el.querySelectorAll('tbody tr')]
    const apiVerdict = rows.find((tr) => tr.querySelector('td')?.textContent === 'api')?.querySelector('td:last-child [aria-label]')
    const workerVerdict = rows.find((tr) => tr.querySelector('td')?.textContent === 'worker')?.querySelector('td:last-child [aria-label]')
    expect(apiVerdict?.getAttribute('aria-label')).toContain('prod › api: source refresh failed; cached code may be out of date')
    expect(apiVerdict?.getAttribute('aria-label')).not.toContain('short SHAs')
    expect(workerVerdict?.getAttribute('aria-label')).toContain('prod: source refresh failed; cached code may be out of date')
    expect(workerVerdict?.getAttribute('aria-label')).not.toContain('short SHAs')
  })

  it('says when the header commit covers only part of the environment', () => {
    const a = envInput('p', 'prod', SHA_A)
    const w = envInput('p', 'prod')
    w.workloads[0].workload = { ...w.workloads[0].workload, name: 'worker' }
    w.workloads[0].source.images[0].unknown = { reason: 'registry_auth_required' }
    const html = renderToStaticMarkup(<AppCodeFact env={summarizeEnv({ ...a, workloads: [...a.workloads, ...w.workloads] })} />)
    expect(html).toContain('aaaaaaa')
    expect(html).toContain('worker › app not known')
    const loading = summarizeEnv({ ...a, workloads: [...a.workloads, { workload: w.workloads[0].workload, status: 'loading' as const }] })
    expect(renderToStaticMarkup(<AppCodeFact env={loading} />)).toBe('')
  })

  it('names every environment that differs in the workload grid', () => {
    const two = (appKey: string, name: string, sha: string) => {
      const a = envInput(appKey, name, sha)
      const w = envInput(appKey, name, SHA_A)
      w.workloads[0].workload = { ...w.workloads[0].workload, name: 'worker' }
      return summarizeEnv({ ...a, workloads: [...a.workloads, ...w.workloads] })
    }
    const html = renderToStaticMarkup(<AppEnvironmentsPanel envs={[two('s', 'staging', SHA_A), two('q', 'qa', SHA_B), two('p', 'prod', SHA_B)]} viewedKey="s" envTokens={new Set()} />)
    expect(html).toContain('qa, prod differ')
  })

  it('dedupes identical repo@revision commit pills in workload grid cells without duplicate React keys', () => {
    const two = (appKey: string, name: string) => {
      const a = envInput(appKey, name, SHA_A)
      // Two containers in the same workload running the same repo@revision.
      a.workloads[0].source.images.push({ ...a.workloads[0].source.images[0], container: 'sidecar' })
      const w = envInput(appKey, name, SHA_B)
      w.workloads[0].workload = { ...w.workloads[0].workload, name: 'worker' }
      w.workloads[0].source = { ...w.workloads[0].source, workload: { ...w.workloads[0].source.workload, name: 'worker' } }
      return summarizeEnv({ ...a, workloads: [...a.workloads, ...w.workloads] })
    }
    const errSpy = vi.spyOn(console, 'error').mockImplementation(() => {})
    try {
      const el = mount(<AppEnvironmentsPanel envs={[two('s', 'staging'), two('p', 'prod')]} viewedKey="s" envTokens={new Set()} />)
      const apiRow = [...el.querySelectorAll('tbody tr')].find((tr) => tr.querySelector('td')?.textContent === 'api')!
      const cells = [...apiRow.querySelectorAll('td')]
      // staging cell (index 1) and prod cell (index 2) each render one pill, not two.
      expect(cells[1].querySelectorAll('a')).toHaveLength(1)
      expect(cells[2].querySelectorAll('a')).toHaveLength(1)
      expect(errSpy.mock.calls.flat().join(' ')).not.toContain('same key')
    } finally {
      errSpy.mockRestore()
    }
  })

  it('opens an unreadable cell using only that environment\'s own workload ref, or offers no action when unknown', () => {
    const prodApi = envInput('p', 'prod', SHA_A)
    const prodWorker = envInput('p', 'prod', SHA_B)
    prodWorker.workloads[0].workload = { kind: 'Deployment', group: 'apps', namespace: 'prod', name: 'worker' }
    prodWorker.workloads[0].source = { ...prodWorker.workloads[0].source, workload: { group: 'apps', kind: 'Deployment', namespace: 'prod', name: 'worker' } }
    const prod = summarizeEnv({ ...prodApi, workloads: [...prodApi.workloads, ...prodWorker.workloads] })
    const viewedUnreadable = summarizeEnv({
      appKey: 's',
      env: 'staging',
      workloads: [{ workload: { kind: 'Deployment', group: 'apps', namespace: 'staging', name: 'api' }, status: 'unreadable', denied: true }],
    })

    const opened: string[] = []
    const el = mount(
      <AppEnvironmentsPanel
        envs={[viewedUnreadable, prod]}
        viewedKey="s"
        envTokens={new Set()}
        onOpenWorkload={(_env, ref) => opened.push(`${ref.namespace}/${ref.name}`)}
      />,
    )
    const rows = [...el.querySelectorAll('tbody tr')]
    const apiRow = rows.find((tr) => tr.querySelector('td')?.textContent === 'api')!
    const workerRow = rows.find((tr) => tr.querySelector('td')?.textContent === 'worker')!
    const apiStagingBtn = apiRow.querySelectorAll('td')[1].querySelector('button')
    expect(apiStagingBtn).not.toBeNull()
    act(() => apiStagingBtn!.click())
    expect(opened).toEqual(['staging/api'])

    // worker is only in prod: staging's unreadable cell must NOT offer an action pointing at prod/worker.
    const workerStagingCell = workerRow.querySelectorAll('td')[1]
    expect(workerStagingCell.textContent).toBe("can't read")
    expect(workerStagingCell.querySelector('button')).toBeNull()
    act(() => root?.unmount()); host?.remove()

    // Conversely, when another env is unreadable and has an env-affixed workload ref (api-prod) and no worker:
    const stgApi = envInput('s', 'staging', SHA_A)
    stgApi.workloads[0].workload = { kind: 'Deployment', group: 'apps', namespace: 'staging', name: 'api-staging' }
    stgApi.workloads[0].source = { ...stgApi.workloads[0].source, workload: { group: 'apps', kind: 'Deployment', namespace: 'staging', name: 'api-staging' } }
    const stgWorker = envInput('s', 'staging', SHA_B)
    stgWorker.workloads[0].workload = { kind: 'Deployment', group: 'apps', namespace: 'staging', name: 'worker-staging' }
    stgWorker.workloads[0].source = { ...stgWorker.workloads[0].source, workload: { group: 'apps', kind: 'Deployment', namespace: 'staging', name: 'worker-staging' } }
    const stg = summarizeEnv({ ...stgApi, workloads: [...stgApi.workloads, ...stgWorker.workloads] })
    const prodUnreadable = summarizeEnv({
      appKey: 'p',
      env: 'prod',
      workloads: [{ workload: { kind: 'Deployment', group: 'apps', namespace: 'prod', name: 'api-prod' }, status: 'unreadable', denied: true }],
    })
    const el2 = mount(
      <AppEnvironmentsPanel
        envs={[stg, prodUnreadable]}
        viewedKey="s"
        envTokens={new Set(['staging', 'prod'])}
        onSwitch={() => {}}
      />,
    )
    const rows2 = [...el2.querySelectorAll('tbody tr')]
    const apiRow2 = rows2.find((tr) => tr.querySelector('td')?.textContent === 'api-staging')!
    const workerRow2 = rows2.find((tr) => tr.querySelector('td')?.textContent === 'worker-staging')!
    const prodApiBtn = apiRow2.querySelectorAll('td')[2].querySelector('button')
    expect(prodApiBtn?.getAttribute('aria-label')).toBe("can't read: api-prod in prod. Switch to prod")
    const prodWorkerCell = workerRow2.querySelectorAll('td')[2]
    expect(prodWorkerCell.querySelector('button')).toBeNull()
  })

  it('names the compared environment on a lone compare link in a multi-env grid row', () => {
    const pair = (appKey: string, name: string, apiSha: string) => {
      const a = envInput(appKey, name, apiSha)
      const w = envInput(appKey, name, SHA_A)
      w.workloads[0].workload = { ...w.workloads[0].workload, name: 'worker' }
      w.workloads[0].source = { ...w.workloads[0].source, workload: { ...w.workloads[0].source.workload, name: 'worker' } }
      return summarizeEnv({ ...a, workloads: [...a.workloads, ...w.workloads] })
    }
    // prod has full SHA (gets compareUrl), qa has short SHA (no compareUrl): both differ, only one link.
    const el = mount(
      <AppEnvironmentsPanel
        envs={[pair('s', 'staging', SHA_A), pair('p', 'prod', SHA_B), pair('q', 'qa', 'ccccccc')]}
        viewedKey="s"
        envTokens={new Set()}
      />,
    )
    const apiRow = [...el.querySelectorAll('tbody tr')].find((tr) => tr.querySelector('td')?.textContent === 'api')!
    expect(apiRow.textContent).toContain('prod, qa differ')
    const link = apiRow.querySelector('a[aria-label^="Compare"]')!
    expect(link.textContent).toBe('compare prod')
  })

  it('dedupes duplicate reason lines in ReasonList and commit lines in AppCodeFact without duplicate React keys', () => {
    const pair = (appKey: string, name: string, workerSha: string | undefined) => {
      const a = envInput(appKey, name, SHA_A)
      const w = envInput(appKey, name, workerSha)
      w.workloads[0].workload = { ...w.workloads[0].workload, name: 'worker' }
      w.workloads[0].source = { ...w.workloads[0].source, workload: { ...w.workloads[0].source.workload, name: 'worker' } }
      if (!workerSha) w.workloads[0].source.images[0].unknown = { reason: 'registry_auth_required' }
      return summarizeEnv({ ...a, workloads: [...a.workloads, ...w.workloads] })
    }
    vi.useFakeTimers()
    const errSpy = vi.spyOn(console, 'error').mockImplementation(() => {})
    try {
      // staging (viewed) has unknown worker; both prod and qa comparisons emit staging › worker › app.
      const el = mount(
        <AppEnvironmentsPanel
          envs={[pair('s', 'staging', undefined), pair('p', 'prod', SHA_A), pair('q', 'qa', SHA_A)]}
          viewedKey="s"
          envTokens={new Set()}
        />,
      )
      const workerRow = [...el.querySelectorAll('tbody tr')].find((tr) => tr.querySelector('td')?.textContent === 'worker')!
      const trigger = workerRow.querySelector<HTMLElement>('[aria-label^="can\'t compare"]')!
      act(() => trigger.focus())
      act(() => { vi.advanceTimersByTime(350) })
      const tip = document.body.querySelector('[role="tooltip"]')!
      expect(tip.textContent?.match(/staging › worker › app/g)).toHaveLength(1)
      expect(errSpy.mock.calls.flat().join(' ')).not.toContain('same key')
      act(() => root?.unmount()); el.remove(); root = null; host = null

      // AppCodeFact with duplicate workload name + container + short SHA lines across 2 and 3 commits.
      const dupBase = envInput('s', 'staging', SHA_A)
      const dupSameName = envInput('s', 'staging', SHA_A)
      dupSameName.workloads[0].workload = { kind: 'CronJob', group: 'batch', namespace: 'staging', name: 'api' }
      const other = envInput('s', 'staging', SHA_B)
      other.workloads[0].workload = { kind: 'Deployment', group: 'apps', namespace: 'staging', name: 'worker' }
      const el2 = mount(
        <AppCodeFact env={summarizeEnv({ ...dupBase, workloads: [...dupBase.workloads, ...dupSameName.workloads, ...other.workloads] })} />,
      )
      const span2 = el2.querySelector<HTMLElement>('span > span')!
      act(() => { span2.dispatchEvent(new MouseEvent('mouseover', { bubbles: true })) })
      act(() => { vi.advanceTimersByTime(350) })
      const tip2 = document.body.querySelector('[role="tooltip"]')
      if (tip2) expect(tip2.textContent?.match(/api › app aaaaaaa/g)).toHaveLength(1)
      expect(errSpy.mock.calls.flat().join(' ')).not.toContain('same key')
      act(() => root?.unmount()); el2.remove(); root = null; host = null

      const third = envInput('s', 'staging', 'c'.repeat(40))
      third.workloads[0].workload = { kind: 'Deployment', group: 'apps', namespace: 'staging', name: 'cron' }
      const el3 = mount(
        <AppCodeFact env={summarizeEnv({ ...dupBase, workloads: [...dupBase.workloads, ...dupSameName.workloads, ...other.workloads, ...third.workloads] })} />,
      )
      const trigger3 = el3.querySelector<HTMLElement>('[tabindex="0"]')!
      act(() => trigger3.focus())
      act(() => { vi.advanceTimersByTime(350) })
      const tip3 = document.body.querySelector('[role="tooltip"]')!
      expect(tip3.textContent?.match(/api › app aaaaaaa/g)).toHaveLength(1)
      expect(errSpy.mock.calls.flat().join(' ')).not.toContain('same key')
    } finally {
      errSpy.mockRestore()
      vi.useRealTimers()
    }
  })

  it('renders nothing for a single environment', () => {
    expect(renderToStaticMarkup(<AppEnvironmentsPanel envs={[env('s', 'staging', SHA_A)]} viewedKey="s" envTokens={new Set()} />)).toBe('')
  })

  it('shows the Code fact only for a known, single commit', () => {
    expect(renderToStaticMarkup(<AppCodeFact env={env('s', 'staging', SHA_A)} />)).toContain('aaaaaaa')
    expect(renderToStaticMarkup(<AppCodeFact env={env('s', 'staging')} />)).toBe('')
    const two = envInput('s', 'staging', SHA_A)
    const w = envInput('s', 'staging', SHA_B)
    w.workloads[0].workload = { ...w.workloads[0].workload, name: 'worker' }
    const html = renderToStaticMarkup(<AppCodeFact env={summarizeEnv({ ...two, workloads: [...two.workloads, ...w.workloads] })} />)
    expect(html).toContain('aaaaaaa')
    expect(html).toContain('bbbbbbb')
    expect(html).not.toContain('2 commits')
    const w3 = envInput('s', 'staging', 'c'.repeat(40))
    w3.workloads[0].workload = { ...w3.workloads[0].workload, name: 'cron' }
    const three = renderToStaticMarkup(<AppCodeFact env={summarizeEnv({ ...two, workloads: [...two.workloads, ...w.workloads, ...w3.workloads] })} />)
    expect(three).toContain('3 commits')
    expect(three).toContain('worker › app bbbbbbb')
  })
})

describe('running since', () => {
  it('says since when an environment runs its single commit, and nothing without the field', () => {
    const since = new Date(Date.now() - 2 * 3600_000).toISOString()
    const dated = (appKey: string, name: string, revision: string) => {
      const input = envInput(appKey, name, revision)
      input.workloads[0].source.images[0] = { ...input.workloads[0].source.images[0], runningSince: since }
      return summarizeEnv(input)
    }
    const el = mount(<AppEnvironmentsPanel envs={[dated('s', 'staging', SHA_A), env('p', 'prod', SHA_B)]} viewedKey="s" envTokens={new Set()} />)
    const rows = [...el.querySelectorAll('tbody tr')]
    expect(rows[0].textContent).toContain('since 2h ago')
    expect(rows[1].textContent).not.toContain('since')
    act(() => root?.unmount()); host?.remove()

    const fact = renderToStaticMarkup(<AppCodeFact env={dated('s', 'staging', SHA_A)} />)
    expect(fact).toContain('running since 2h ago')
    expect(renderToStaticMarkup(<AppCodeFact env={env('s', 'staging', SHA_A)} />)).not.toContain('since')
  })
})

describe('ApplicationDeploys code rows', () => {
  const change: AppCodeChange = {
    id: 'c1',
    timestamp: '2026-11-22T23:13:00Z',
    workload: { kind: 'Deployment', group: 'apps', namespace: 'prod', name: 'api' },
    container: 'app',
    from: [{ revision: SHA_A, repository: REPO, digest: 'r@sha256:1' }],
    omittedFrom: 0,
    to: { revision: SHA_B, repository: REPO, digest: 'r@sha256:2' },
    rolledBack: false,
  }

  it('places code changes between deliveries by time and links the compare', () => {
    const html = renderToStaticMarkup(
      <ApplicationDeploys
        source={{ type: 'gitops', kind: 'Application', namespace: 'argocd', name: 'api-prod', tool: 'argocd' }}
        records={[
          { type: 'gitops', title: 'Argo CD sync', revision: 'd'.repeat(40), timestamp: '2026-11-23T22:37:00Z' },
          { type: 'gitops', title: 'Argo CD sync', revision: 'e'.repeat(40), timestamp: '2026-11-22T23:12:00Z' },
        ]}
        codeChanges={[change]}
        codeChangesNote="Code rows are recorded while Radar runs."
      />,
    )
    const order = ['ddddddd', 'aaaaaaa', 'eeeeeee'].map((s) => html.indexOf(s))
    expect(order.every((i) => i >= 0)).toBe(true)
    expect(order[0] < order[1] && order[1] < order[2]).toBe(true)
    expect(html).toContain(`${REPO}/compare/${SHA_A}..${SHA_B}`)
    expect(html).toContain('Code rows are recorded while Radar runs.')
  })

  it('nests a change Argo CD set under the sync before it, and marks a kubectl change as outside Argo CD', () => {
    const argo: AppCodeChange = { ...change, id: 'c-argo', timestamp: '2026-11-23T22:38:00Z', setBy: { manager: 'argocd-controller', by: 'argocd' } }
    const manual: AppCodeChange = { ...change, id: 'c-kubectl', timestamp: '2026-11-23T22:50:00Z', setBy: { manager: 'kubectl-set', by: 'kubectl' } }
    const rebuilt: AppCodeChange = { ...change, id: 'c-rs', timestamp: '2026-11-20T10:00:00Z', reconstructed: true, from: [{ image: 'ghcr.io/acme/api:v41' }], to: { image: 'ghcr.io/acme/api:v42' } }
    const el = mount(
      <ApplicationDeploys
        source={{ type: 'gitops', kind: 'Application', namespace: 'argocd', name: 'api-prod', tool: 'argocd' }}
        records={[{ type: 'gitops', title: 'Argo CD sync', revision: 'd'.repeat(40), timestamp: '2026-11-23T22:37:00Z' }]}
        codeChanges={[manual, argo, rebuilt]}
      />,
    )
    const text = el.textContent ?? ''
    expect(text).toContain('image set outside Argo CD (kubectl)')
    expect(text).toContain('image set by Argo CD')
    expect(text).toContain('From ReplicaSet history')
    // A rebuilt row names its images by tag in the change badge.
    expect(text).toMatch(/v41→v42/)
    const sync = [...el.querySelectorAll('div')].find((d) => d.children.length > 1 && d.textContent?.includes('ddddddd') && d.textContent?.includes('image set by Argo CD'))
    expect(sync?.textContent).not.toContain('kubectl')
    expect(text.indexOf('kubectl')).toBeLessThan(text.indexOf('ddddddd'))
  })

  it('does not nest a GitOps-set change across another change, after a long gap, or under a failed delivery', () => {
    const at = (id: string, iso: string, by: 'argocd' | 'kubectl'): AppCodeChange => ({ ...change, id, timestamp: iso, setBy: { manager: by === 'argocd' ? 'argocd-controller' : 'kubectl-set', by } })
    const sync = (iso: string, status = 'Succeeded') => ({ type: 'gitops' as const, title: 'Argo CD sync', revision: 'd'.repeat(40), timestamp: iso, status })
    const nestedUnder = (el: HTMLElement) => [...el.querySelectorAll('div.ml-8')].map((d) => d.textContent ?? '')
    const src = { type: 'gitops' as const, kind: 'Application', namespace: 'argocd', name: 'api-prod', tool: 'argocd' }
    // A delivery stamped when it finished, after its Pods started, still owns its change when no earlier delivery qualifies.
    let early = mount(<ApplicationDeploys source={src} records={[sync('2026-11-23T10:10:00Z'), sync('2026-11-23T09:00:00Z')]} codeChanges={[at('c2', '2026-11-23T10:09:45Z', 'argocd')]} />)
    const groups = [...early.querySelectorAll('section > div')].map((d) => d.textContent ?? '')
    expect(groups.findIndex((t) => t.includes('image set by Argo CD'))).toBe(0)
    act(() => root?.unmount()); host?.remove()
    // Overlapping windows without start times (A at 10:00, B at 10:10): c-bad at 10:09:45 falls in both windows and stays standalone, while c-rollback at 10:10:15 nests under B.
    const syncRev = (iso: string, rev: string, status = 'Succeeded') => ({ type: 'gitops' as const, title: 'Argo CD sync', revision: rev.repeat(40), timestamp: iso, status })
    const slowBadDeploy = mount(
      <ApplicationDeploys
        source={src}
        records={[syncRev('2026-11-23T10:10:00Z', 'b'), syncRev('2026-11-23T10:00:00Z', 'a')]}
        codeChanges={[
          { ...at('c-rollback', '2026-11-23T10:10:15Z', 'argocd'), from: [{ revision: SHA_B, repository: REPO, digest: 'r@sha256:2' }], to: { revision: SHA_A, repository: REPO, digest: 'r@sha256:3' }, rolledBack: true },
          { ...at('c-bad', '2026-11-23T10:09:45Z', 'argocd'), to: { revision: SHA_B, repository: REPO, digest: 'r@sha256:2' } },
        ]}
      />,
    )
    const deployGroups = [...slowBadDeploy.querySelectorAll('section > div')]
    expect(deployGroups).toHaveLength(3)
    expect(deployGroups[0].textContent).toContain('bbbbbbb')
    expect(deployGroups[0].querySelectorAll('div.ml-8')).toHaveLength(1)
    const rollbackRow = deployGroups[0].querySelector('div.ml-8')!
    expect(rollbackRow.textContent?.match(/rolled back/gi)).toHaveLength(1)
    expect(rollbackRow.innerHTML).toMatch(/line-through[^>]*>bbbbbbb</)
    expect(rollbackRow.textContent).toContain('Compare')
    // Ambiguous c-bad stays standalone between B and A.
    expect(deployGroups[1].className).not.toContain('ml-8')
    expect(deployGroups[1].textContent).not.toContain('Rolled back')
    expect(deployGroups[2].textContent).toContain('aaaaaaa')
    expect(deployGroups[2].querySelectorAll('div.ml-8')).toHaveLength(0)
    act(() => root?.unmount()); host?.remove()
    // An in-progress or non-terminal row (Running, Terminating, Reconciling, Suspended) is not a qualifying delivery.
    for (const status of ['Running', 'Terminating', 'Reconciling', 'Suspended']) {
      const inProgress = mount(<ApplicationDeploys source={src} records={[sync('2026-11-23T10:00:00Z', status)]} codeChanges={[at('c-prog', '2026-11-23T10:01:00Z', 'argocd')]} />)
      expect(nestedUnder(inProgress)).toHaveLength(0)
      act(() => root?.unmount()); host?.remove()
    }
    // A failed delivery in between blocks a match with an earlier one.
    early = mount(<ApplicationDeploys source={src} records={[sync('2026-11-23T10:05:00Z', 'Failed'), sync('2026-11-23T10:00:00Z')]} codeChanges={[at('c2', '2026-11-23T10:05:05Z', 'argocd')]} />)
    expect(nestedUnder(early)).toHaveLength(0)
    act(() => root?.unmount()); host?.remove()
    // One sync that changed two workloads nests both.
    early = mount(<ApplicationDeploys source={src} records={[sync('2026-11-23T10:00:00Z')]} codeChanges={[{ ...at('w', '2026-11-23T10:00:15Z', 'argocd'), workload: { ...change.workload, name: 'worker' } }, at('a', '2026-11-23T10:00:10Z', 'argocd')]} multiWorkload />)
    expect(nestedUnder(early)).toHaveLength(2)
    act(() => root?.unmount()); host?.remove()
    // 10:00 sync, 10:01 rollout, 10:10 kubectl, 10:12 self-heal: only the 10:01 change nests.
    let el = mount(<ApplicationDeploys source={src} records={[sync('2026-11-23T10:00:00Z')]} codeChanges={[at('heal', '2026-11-23T10:12:00Z', 'argocd'), at('manual', '2026-11-23T10:10:00Z', 'kubectl'), at('roll', '2026-11-23T10:01:00Z', 'argocd')]} />)
    expect(nestedUnder(el)).toHaveLength(1)
    act(() => root?.unmount()); host?.remove()
    // Two hours later: stands alone.
    el = mount(<ApplicationDeploys source={src} records={[sync('2026-11-23T10:00:00Z')]} codeChanges={[at('late', '2026-11-23T12:00:00Z', 'argocd')]} />)
    expect(nestedUnder(el)).toHaveLength(0)
    act(() => root?.unmount()); host?.remove()
    el = mount(<ApplicationDeploys source={src} records={[sync('2026-11-23T10:00:00Z', 'Failed')]} codeChanges={[at('roll', '2026-11-23T10:01:00Z', 'argocd')]} />)
    expect(nestedUnder(el)).toHaveLength(0)
    act(() => root?.unmount()); host?.remove()

    // An approximate-time rebuilt row between a delivery and a later manager-set code row is NOT a barrier.
    const approxBetween: AppCodeChange = { ...change, id: 'approx-mid', timestamp: '2026-11-23T10:01:00Z', reconstructed: true, approximateTime: true }
    const acrossApprox = mount(
      <ApplicationDeploys
        source={src}
        records={[sync('2026-11-23T10:00:00Z')]}
        codeChanges={[at('after-approx', '2026-11-23T10:02:00Z', 'argocd'), approxBetween]}
      />,
    )
    expect(nestedUnder(acrossApprox)).toHaveLength(1)
    expect(nestedUnder(acrossApprox)[0]).toContain('image set by Argo CD')
    act(() => root?.unmount()); host?.remove()

    // Under Argo CD, kubectl-client-side-apply is ambiguous: neutral wording,
    // not nested under the delivery, and not a barrier against nesting a later
    // argocd-controller change.
    const csaBetween: AppCodeChange = { ...change, id: 'csa-mid', timestamp: '2026-11-23T10:01:00Z', setBy: { manager: 'kubectl-client-side-apply', by: 'kubectl', client: 'kubectl' } }
    const acrossCsaArgo = mount(
      <ApplicationDeploys
        source={src}
        records={[sync('2026-11-23T10:00:00Z')]}
        codeChanges={[at('after-csa', '2026-11-23T10:02:00Z', 'argocd'), csaBetween]}
      />,
    )
    expect(acrossCsaArgo.textContent).toContain('image set by kubectl apply')
    expect(acrossCsaArgo.textContent).not.toContain('outside Argo CD')
    expect(nestedUnder(acrossCsaArgo)).toHaveLength(1)
    expect(nestedUnder(acrossCsaArgo)[0]).toContain('image set by Argo CD')
    expect(nestedUnder(acrossCsaArgo)[0]).not.toContain('kubectl')
    act(() => root?.unmount()); host?.remove()

    // Under Flux, kubectl-client-side-apply stays an outside edit and a barrier.
    const fluxSrc = { type: 'gitops' as const, kind: 'Kustomization', namespace: 'flux-system', name: 'api-prod', tool: 'fluxcd' as const }
    const fluxChange: AppCodeChange = { ...change, id: 'after-csa-flux', timestamp: '2026-11-23T10:02:00Z', setBy: { manager: 'kustomize-controller', by: 'flux', client: 'Flux' } }
    const acrossCsaFlux = mount(
      <ApplicationDeploys
        source={fluxSrc}
        records={[{ type: 'gitops', title: 'Flux reconcile', revision: 'd'.repeat(40), timestamp: '2026-11-23T10:00:00Z', status: 'Succeeded' }]}
        codeChanges={[fluxChange, csaBetween]}
      />,
    )
    expect(acrossCsaFlux.textContent).toContain('image set outside Flux (kubectl)')
    expect(nestedUnder(acrossCsaFlux)).toHaveLength(0)
    act(() => root?.unmount()); host?.remove()

    // Earlier qualifying delivery in the window (blocked by a manual edit) prevents forward attachment to a later delivery.
    const blockedEarlier = mount(
      <ApplicationDeploys
        source={src}
        records={[syncRev('2026-11-23T10:15:00Z', 'b'), syncRev('2026-11-23T10:00:00Z', 'a')]}
        codeChanges={[at('self-heal', '2026-11-23T10:06:00Z', 'argocd'), at('manual', '2026-11-23T10:05:00Z', 'kubectl')]}
      />,
    )
    expect(nestedUnder(blockedEarlier)).toHaveLength(0)
    act(() => root?.unmount()); host?.remove()

    // Earlier qualifying delivery in the window (blocked by a failed sync) also prevents forward attachment to a later delivery.
    const blockedByFailed = mount(
      <ApplicationDeploys
        source={src}
        records={[
          syncRev('2026-11-23T10:10:00Z', 'b'),
          syncRev('2026-11-23T10:05:00Z', 'x', 'Failed'),
          syncRev('2026-11-23T10:00:00Z', 'a'),
        ]}
        codeChanges={[at('after-fail', '2026-11-23T10:06:00Z', 'argocd')]}
      />,
    )
    expect(nestedUnder(blockedByFailed)).toHaveLength(0)
    act(() => root?.unmount()); host?.remove()

    // Without matching setter evidence, a code row before a later qualifying delivery stays standalone.
    const noSetter = mount(
      <ApplicationDeploys
        source={src}
        records={[sync('2026-11-23T10:10:00Z')]}
        codeChanges={[{ ...change, id: 'unset', timestamp: '2026-11-23T10:09:45Z' }]}
      />,
    )
    expect(nestedUnder(noSetter)).toHaveLength(0)
    act(() => root?.unmount()); host?.remove()

    // A finished 10:00; B started 10:10, Pods 10:10, finished 10:12 -> row nests under B, never A.
    const syncWithStart = (startedAt: string | undefined, finishedAt: string, rev: string, status = 'Succeeded') => ({
      type: 'gitops' as const,
      title: 'Argo CD sync',
      revision: rev.repeat(40),
      ...(startedAt ? { startedAt } : {}),
      timestamp: finishedAt,
      status,
    })
    const laterSyncPods = mount(
      <ApplicationDeploys
        source={src}
        records={[
          syncWithStart('2026-11-23T10:10:00Z', '2026-11-23T10:12:00Z', 'b'),
          syncWithStart('2026-11-23T09:59:00Z', '2026-11-23T10:00:00Z', 'a'),
        ]}
        codeChanges={[at('c-b', '2026-11-23T10:10:00Z', 'argocd')]}
      />,
    )
    const laterGroups = [...laterSyncPods.querySelectorAll('section > div')]
    expect(laterGroups).toHaveLength(2)
    expect(laterGroups[0].textContent).toContain('bbbbbbb')
    expect(laterGroups[0].querySelectorAll('div.ml-8')).toHaveLength(1)
    expect(laterGroups[1].textContent).toContain('aaaaaaa')
    expect(laterGroups[1].querySelectorAll('div.ml-8')).toHaveLength(0)
    act(() => root?.unmount()); host?.remove()

    // Ambiguous window overlap (row falls in both A's settle window and B's window) stays standalone.
    const ambiguous = mount(
      <ApplicationDeploys
        source={src}
        records={[
          syncWithStart('2026-11-23T10:05:00Z', '2026-11-23T10:07:00Z', 'b'),
          syncWithStart('2026-11-23T09:59:00Z', '2026-11-23T10:00:00Z', 'a'),
        ]}
        codeChanges={[at('c-ambig', '2026-11-23T10:06:00Z', 'argocd')]}
      />,
    )
    expect(nestedUnder(ambiguous)).toHaveLength(0)
  })

  it('names the container when one workload changes several', () => {
    const html = renderToStaticMarkup(
      <ApplicationDeploys source={{ type: 'gitops', kind: 'Application', namespace: 'argocd', name: 'api-prod' }} records={[]}
        codeChanges={[change, { ...change, id: 'c2', container: 'sidecar' }]} />,
    )
    expect(html).toContain('· sidecar')
    expect(renderToStaticMarkup(<ApplicationDeploys source={{ type: 'gitops', kind: 'Application', namespace: 'argocd', name: 'api-prod' }} records={[]} codeChanges={[change]} />)).not.toContain('· app')
  })

  it('marks where recorded history starts only when older rows are listed', () => {
    const src = { type: 'gitops' as const, kind: 'Application', namespace: 'argocd', name: 'api-prod', tool: 'argocd' }
    const boundary = { atMs: Date.parse('2026-11-23T12:00:00Z'), label: 'Radar started recording code changes at 12:00', tooltip: 'kept in memory' }
    const older = { type: 'gitops' as const, title: 'Argo CD sync', revision: 'd'.repeat(40), timestamp: '2026-11-23T10:00:00Z' }
    const html = renderToStaticMarkup(<ApplicationDeploys source={src} records={[older]} codeChanges={[{ ...change, timestamp: '2026-11-23T13:00:00Z' }]} historyBoundary={boundary} />)
    expect(html).toContain('Radar started recording code changes at 12:00')
    expect(html.indexOf('Radar started recording')).toBeLessThan(html.indexOf('ddddddd'))
    // A full-width, focusable separator (its tooltip holds the storage hint).
    expect(html).toMatch(/<span class="[^"]*\bblock\b[^"]*"[^>]*><div role="separator" tabindex="0"/)
    expect(html).toContain('focus-visible:ring-accent')
    const recentOnly = renderToStaticMarkup(<ApplicationDeploys source={src} records={[]} codeChanges={[{ ...change, timestamp: '2026-11-23T13:00:00Z' }]} historyBoundary={boundary} />)
    expect(recentOnly).not.toContain('Radar started recording')
  })

  it('says what each delivery did to the running code', () => {
    const src = { type: 'gitops' as const, kind: 'Application', namespace: 'argocd', name: 'api-prod', tool: 'argocd' }
    const sync = (iso: string, rev = 'd') => ({ type: 'gitops' as const, title: 'Argo CD sync', revision: rev.repeat(40), timestamp: iso, status: 'Succeeded' })
    const boundary = { atMs: Date.parse('2026-11-23T12:00:00Z'), label: 'Radar started recording code changes at 12:00', tooltip: 'kept in memory' }
    const notes = (el: HTMLElement) => [...el.querySelectorAll('[data-code-note]')].map((n) => n.getAttribute('data-code-note'))
    const el = mount(
      <ApplicationDeploys
        source={src}
        historyBoundary={boundary}
        records={[
          sync('2026-11-23T17:58:00Z', 'a'), // no nested change -> no label
          sync('2026-11-23T16:00:00Z', 'b'), // shipped the nested change
          sync('2026-11-23T14:00:00Z', 'c'), // no nested change -> no label (never "running code unchanged")
          sync('2026-11-23T10:00:00Z', 'e'), // before recording began
        ]}
        codeChanges={[{ ...change, timestamp: '2026-11-23T16:01:00Z', setBy: { manager: 'argocd-controller', by: 'argocd' } }]}
      />,
    )
    expect(notes(el)).toEqual(['shipped', 'not_recorded'])
    const text = el.textContent ?? ''
    expect(text).toContain('shipped code')
    expect(text).toContain('code not recorded')
    expect(text).not.toContain('running code unchanged')
    expect(text).not.toContain('no image change')
    expect(el.querySelector('[data-history-boundary]')).not.toBeNull()
    act(() => root?.unmount()); host?.remove()

    // Without a dated boundary, neither divider nor "code not recorded" appears.
    const unknown = mount(<ApplicationDeploys source={src} records={[sync('2026-11-23T14:00:00Z', 'c')]} codeChanges={[]} />)
    expect(notes(unknown)).toEqual([])
    expect(unknown.querySelector('[data-history-boundary]')).toBeNull()
    act(() => root?.unmount()); host?.remove()

    // Non-finite boundary is ignored for both divider and "code not recorded".
    const invalidBoundary = mount(
      <ApplicationDeploys
        source={src}
        historyBoundary={{ atMs: Number.NaN, label: 'invalid', tooltip: '' }}
        records={[sync('2026-11-23T10:00:00Z', 'e')]}
        codeChanges={[]}
      />,
    )
    expect(notes(invalidBoundary)).toEqual([])
    expect(invalidBoundary.querySelector('[data-history-boundary]')).toBeNull()
  })

  it('collapses consecutive deliveries of one revision that shipped no code into one expandable row', () => {
    const src = { type: 'gitops' as const, kind: 'Application', namespace: 'argocd', name: 'api-prod', tool: 'argocd' }
    const sync = (iso: string, rev: string) => ({ type: 'gitops' as const, title: 'Argo CD sync', revision: rev, timestamp: iso, status: 'Succeeded', git: { repoURL: 'https://github.com/acme/deploy' } })
    const rev = 'c6d5600' + '0'.repeat(33)
    const el = mount(
      <ApplicationDeploys
        source={src}
        records={[
          sync('2026-11-23T17:00:00Z', rev), sync('2026-11-23T16:00:00Z', rev), sync('2026-11-23T15:00:00Z', rev), sync('2026-11-23T14:00:00Z', rev),
          sync('2026-11-23T13:00:00Z', 'f'.repeat(40)),
        ]}
        codeChanges={[]}
      />,
    )
    const run = el.querySelector('[data-delivery-run]')!
    expect(run.getAttribute('data-delivery-run')).toBe('4')
    const summary = run.querySelector('button')!
    expect(summary.textContent).toContain('c6d5600 ×4')
    expect(summary.textContent).not.toContain('running code unchanged')
    expect(summary.querySelectorAll('time')).toHaveLength(2)
    expect(run.querySelectorAll('[inert] button[aria-expanded]')).toHaveLength(4)
    // The other revision stays its own row.
    expect(el.textContent).toContain('fffffff')
    expect(el.querySelectorAll('[data-delivery-run]')).toHaveLength(1)
  })

  it('marks an approximate rebuilt row: after its time, and "time approximate"', () => {
    const html = renderToStaticMarkup(
      <ApplicationDeploys source={{ type: 'gitops', kind: 'Application', namespace: 'argocd', name: 'api-prod' }} records={[]}
        codeChanges={[{ ...change, reconstructed: true, approximateTime: true }, { ...change, id: 'c2', timestamp: '2026-11-21T10:00:00Z' }]} />,
    )
    expect(html.match(/time approximate/g)).toHaveLength(1)
    expect(html).toContain(`after ${new Date(change.timestamp).toLocaleString()}`)
    expect(html).not.toContain(`after ${new Date('2026-11-21T10:00:00Z').toLocaleString()}`)
  })

  it('still shows code changes when delivery records fail to load', () => {
    const html = renderToStaticMarkup(
      <ApplicationDeploys source={{ type: 'gitops', kind: 'Application', namespace: 'argocd', name: 'api-prod' }} records={[]} unavailable codeChanges={[change]} />,
    )
    expect(html).toContain('Delivery records could not be refreshed')
    expect(html).toContain('bbbbbbb')
  })

  it('omits divider and shipped/not-recorded labels when codeHistoryRecorded is false while still rendering code rows', () => {
    const src = { type: 'gitops' as const, kind: 'Application', namespace: 'argocd', name: 'api-prod', tool: 'argocd' }
    const sync = (iso: string, rev: string) => ({ type: 'gitops' as const, title: 'Argo CD sync', revision: rev.repeat(40), timestamp: iso, status: 'Succeeded', git: { repoURL: 'https://github.com/acme/deploy' } })
    const boundary = { atMs: Date.parse('2026-11-23T12:00:00Z'), label: 'Radar started recording code changes at 12:00', tooltip: 'in memory' }
    const el = mount(
      <ApplicationDeploys
        source={src}
        historyBoundary={boundary}
        codeHistoryRecorded={false}
        records={[sync('2026-11-23T15:00:00Z', 'a'), sync('2026-11-23T10:00:00Z', 'b')]}
        codeChanges={[{ ...change, timestamp: '2026-11-23T15:01:00Z', setBy: { by: 'argocd', manager: 'argocd-controller' } }]}
      />,
    )
    expect(el.querySelector('[data-history-boundary]')).toBeNull()
    expect(el.querySelectorAll('[data-code-note]')).toHaveLength(0)
    expect(el.textContent).not.toContain('shipped code')
    expect(el.textContent).not.toContain('code not recorded')
    expect(el.textContent).toContain('bbbbbbb')
  })
})
