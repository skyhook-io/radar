import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { ApplicationEnvironmentsView, type AppEnvironmentChange } from './ApplicationEnvironmentsView'
import type { AppIdentityInstance } from './ApplicationDetail'
import { baselineEnv, summarizeEnv, type AppCodeEnv } from '../../utils/app-code'
import { envRank } from '../../utils/applications'
import type { Issue } from '../issues/types'
import type { WorkloadSourceResponse } from '../../types/workload-source'

const REPO = 'https://github.com/acme/api'
const A = 'a'.repeat(40)
const B = 'b'.repeat(40)

function env(appKey: string, name: string, revision?: string, extra: Partial<Parameters<typeof summarizeEnv>[0]> = {}): AppCodeEnv {
  const source: WorkloadSourceResponse = {
    workload: { group: 'apps', kind: 'Deployment', namespace: name, name: `api-${name}` },
    observedAt: '2026-11-29T00:00:00Z',
    images: [{ container: 'app', kind: 'container', image: 'x', digest: `sha256:${revision ?? 'none'}`, pods: 1, provenance: 'read',
      source: revision ? { revision: { value: revision, from: 'oci-label' }, repository: { value: REPO, from: 'oci-label' } } : {} }],
  }
  return summarizeEnv({ appKey, env: name, health: 'healthy', ready: 1, desired: 1,
    workloads: [{ workload: { kind: 'Deployment', group: 'apps', namespace: name, name: `api-${name}` }, status: 'ready', source }], ...extra })
}

const instances = (envs: AppCodeEnv[], healths: string[]): AppIdentityInstance[] => [
  { appKey: 'all', name: 'All environments', env: 'All environments', aggregate: true, health: 'healthy' },
  ...envs.map((e, i) => ({ appKey: e.appKey, name: `api-${e.env}`, env: e.env, health: healths[i] as AppIdentityInstance['health'] })),
]

function issue(over: Partial<Issue>): Issue {
  return { id: Math.random().toString(), severity: 'critical', source: 'problem', category: 'image_pull_failed', category_group: 'startup',
    grouping_scope: 'workload', kind: 'Pod', name: 'x', reason: 'ImagePullBackOff', ...over } as Issue
}

function render(envs: AppCodeEnv[], healths: string[], extra: Partial<Parameters<typeof ApplicationEnvironmentsView>[0]> = {}) {
  return renderToStaticMarkup(
    <ApplicationEnvironmentsView name="api" instances={instances(envs, healths)} aggregateKey="all" envs={envs} onSwitch={() => {}} onBack={() => {}} {...extra} />,
  )
}

describe('ApplicationEnvironmentsView', () => {
  it('counts environments that need attention instead of naming the worst state for all of them', () => {
    const envs = [env('s', 'staging', A), env('p', 'prod', A)]
    expect(render(envs, ['degraded', 'unhealthy'])).toContain('2 of 2 need attention')
    expect(render(envs, ['healthy', 'healthy'])).toContain('All healthy')
  })

  it('compares with prod when its code is known, and groups matching environments', () => {
    const envs = [env('d', 'dev', B), env('s', 'staging', A), env('p', 'prod', A)]
    expect(baselineEnv(envs, envRank)?.env).toBe('prod')
    const html = render(envs, ['healthy', 'healthy', 'healthy'])
    expect(html).toContain('prod and staging match; dev differs from prod')
  })

  it('keeps every environment row when code cannot be read, with the reason', () => {
    const envs = [
      summarizeEnv({ appKey: 's', env: 'staging', health: 'healthy', workloads: [], codeNote: 'Needs a newer Radar to read code' }),
      summarizeEnv({ appKey: 'p', env: 'prod', health: 'degraded', workloads: [], codeNote: 'Needs a newer Radar to read code' }),
    ]
    const html = render(envs, ['healthy', 'degraded'])
    expect(html).toContain('staging')
    expect(html).toContain('Needs a newer Radar to read code')
  })

  it('shows one problem found in several environments as one row with each environment', () => {
    const envs = [env('s', 'staging', A), env('p', 'prod', A)]
    const issueLists = new Map([
      ['s', [issue({ name: 'api-staging-1', owner: { kind: 'Deployment', name: 'api-staging' } })]],
      ['p', [issue({ name: 'api-prod-1', owner: { kind: 'Deployment', name: 'api-prod' } }), issue({ name: 'api-prod-2', owner: { kind: 'Deployment', name: 'api-prod' } })]],
    ])
    const issues = new Map([['s', { count: 1, critical: 1 }], ['p', { count: 2, critical: 2 }]])
    const html = render(envs, ['degraded', 'degraded'], { issueLists, issues })
    expect(html.match(/Critical<\/span>/g)?.length).toBe(1)
    expect(html).toContain('×2')
  })

  it('never claims no issues when visibility is limited', () => {
    const envs = [env('s', 'staging', A), env('p', 'prod', A)]
    const issues = new Map([['s', { count: 0, critical: 0, incomplete: 'Limited.' }], ['p', { count: 0, critical: 0, incomplete: 'Limited.' }]])
    const html = render(envs, ['healthy', 'healthy'], { issueLists: new Map(), issues })
    expect(html).toContain('None visible')
    expect(html).toContain('that Radar can see')
  })

  it('groups a change by what changed and lists where it went in order', () => {
    const envs = [env('s', 'staging', A), env('p', 'prod', A)]
    const change = (appKey: string, envName: string, at: string): AppEnvironmentChange => ({
      kind: 'code', env: envName, appKey,
      change: { id: `${appKey}${at}`, timestamp: at, workload: { kind: 'Deployment', namespace: envName, name: 'api' }, container: 'app',
        from: [{ revision: B, repository: REPO }], omittedFrom: 0, to: { revision: A, repository: REPO }, rolledBack: false },
    })
    const html = render(envs, ['healthy', 'healthy'], {
      changes: [change('p', 'prod', '2026-11-29T10:00:00Z'), change('s', 'staging', '2026-11-28T10:00:00Z')],
    })
    expect(html.match(/aaaaaaa/g)?.length).toBeGreaterThanOrEqual(1)
    expect(html.indexOf('>staging<')).toBeLessThan(html.lastIndexOf('>prod<'))
  })
})
