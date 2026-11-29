// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { afterEach, describe, expect, it } from 'vitest'
import { AppEnvironmentsPanel, AppCodeFact } from './AppCodeAcrossEnvs'
import { ApplicationDeploys } from './ApplicationDeploys'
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
    expect(text).toContain('Argo CD synced ccccccc')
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

  it('renders nothing for a single environment', () => {
    expect(renderToStaticMarkup(<AppEnvironmentsPanel envs={[env('s', 'staging', SHA_A)]} viewedKey="s" envTokens={new Set()} />)).toBe('')
  })

  it('shows the Code fact only for a known, single commit', () => {
    expect(renderToStaticMarkup(<AppCodeFact env={env('s', 'staging', SHA_A)} />)).toContain('aaaaaaa')
    expect(renderToStaticMarkup(<AppCodeFact env={env('s', 'staging')} />)).toBe('')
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

  it('still shows code changes when delivery records fail to load', () => {
    const html = renderToStaticMarkup(
      <ApplicationDeploys source={{ type: 'gitops', kind: 'Application', namespace: 'argocd', name: 'api-prod' }} records={[]} unavailable codeChanges={[change]} />,
    )
    expect(html).toContain('Delivery records could not be refreshed')
    expect(html).toContain('bbbbbbb')
  })
})
