// @vitest-environment jsdom
import { renderToStaticMarkup } from 'react-dom/server'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { RadarFeatureUnsupportedError } from '../../api/radarFeatures'

const apps = vi.hoisted(() => ({ result: {} as { data?: unknown; isError?: boolean; error?: unknown } }))
vi.mock('../../api/client', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../api/client')>()),
  useApplications: () => ({ isError: false, error: null, ...apps.result }),
}))
vi.mock('../workspace/useWorkspaceNavigate', () => ({ useWorkspaceNavigate: () => () => {} }))
const resourceCounts = vi.hoisted(() => ({ data: undefined as unknown }))
vi.mock('../../hooks/useResourceCounts', () => ({ useResourceCounts: () => ({ data: resourceCounts.data }) }))

const { AllResourcesCard, ApplicationsCard, TopologyCard } = await import('./HomeSections')

afterEach(() => {
  apps.result = {}
})

const render = () => renderToStaticMarkup(<ApplicationsCard namespaces={[]} onNavigate={() => {}} />).replace(/&#x27;|&#39;/g, "'")
const app = (name: string, health: string, latestRevisionAt?: string) => ({ key: name, name, health, category: 'service', workloads: [{ latestRevisionAt }] })

describe('Home Applications card', () => {
  it('counts the apps that need attention the way the line under it splits them', () => {
    apps.result = { data: { applications: [app('a', 'Degraded'), app('b', 'Unhealthy'), app('c', 'Healthy')] } }
    const out = render()
    expect(out).toContain('3 apps · 2 need attention')
    expect(out).toContain('1 degraded · 1 unhealthy')
    expect(out).not.toContain('2 unhealthy')
  })

  it('keeps the last figures after a failed poll but no longer calls them healthy', () => {
    apps.result = { data: { applications: [app('a', 'Healthy')] }, isError: true, error: new Error('boom') }
    const out = render()
    expect(out).toContain('1 app<')
    expect(out).toContain('the applications didn’t refresh')
    expect(out).not.toContain('are healthy')
  })

  it('says it couldn’t load rather than showing a bare card', () => {
    apps.result = { isError: true, error: new Error('boom') }
    expect(render()).toContain('Couldn’t load')
  })

  it('says an older Radar needs upgrading', () => {
    apps.result = { isError: true, error: new RadarFeatureUnsupportedError('applications', {}) }
    const out = render()
    expect(out).toContain('Needs a newer Radar')
    expect(out).not.toContain('Couldn’t load')
  })

  it('says when the latest rollouts happened, as moments', () => {
    const at = new Date(Date.now() - 5 * 60_000).toISOString()
    apps.result = { data: { applications: [app('a', 'Healthy', at)] } }
    expect(render()).toContain('5m ago')
  })
})

describe('Home All resources card', () => {
  it('shows a group whose only kind was refused as unknown, not ≥0', () => {
    resourceCounts.data = { counts: { Secret: 0 }, coverage: { Secret: { status: 'partial' } } }
    try {
      const out = renderToStaticMarkup(<AllResourcesCard namespaces={[]} apiResources={[{ group: '', kind: 'Secret', name: 'secrets', verbs: ['list'], namespaced: true, isCrd: false }] as never} onNavigate={() => {}} />)
      expect(out).not.toContain('≥0')
    } finally {
      resourceCounts.data = undefined
    }
  })

  const gap = (code: string) => ({ status: 'partial', gaps: [{ code }] })
  const incomplete = 'aren’t fully counted'
  for (const [name, data, total, footnote] of [
    ['Secrets uncounted only in Radar’s own namespace', { counts: { Secret: 7, ConfigMap: 5 }, coverage: { Secret: gap('radar_namespace_protected') }, onlyProtectedSecretsUnread: true }, '>12<', false],
    ['only Radar’s own namespace picked', { counts: { ConfigMap: 5 }, forbidden: ['Secret'], onlyProtectedSecretsUnread: true }, '>5<', false],
    ['another kind partly counted too', { counts: { Secret: 7, ConfigMap: 5 }, coverage: { Secret: gap('radar_namespace_protected'), ConfigMap: gap('user_forbidden') }, onlyProtectedSecretsUnread: true }, '≥12', true],
    ['another kind refused too', { counts: { ConfigMap: 5 }, forbidden: ['Secret', 'LimitRange'], unavailable: [], onlyProtectedSecretsUnread: true }, '≥5', true],
    ['another kind not counted at all', { counts: { Secret: 7, ConfigMap: 5 }, coverage: { Secret: gap('radar_namespace_protected') }, unavailable: ['LimitRange'], onlyProtectedSecretsUnread: true }, '≥12', true],
    ['an older Radar that doesn’t say', { counts: { Secret: 7, ConfigMap: 5 }, coverage: { Secret: gap('radar_namespace_protected') } }, '≥12', true],
    ['Secrets refused', { counts: { ConfigMap: 5 }, forbidden: ['Secret'] }, '≥5', true],
  ] as const) {
    it(`shows ${total.replace(/[<>]/g, '')} on Configuration: ${name}`, () => {
      resourceCounts.data = data
      try {
        const kinds = ['Secret', 'ConfigMap', ...('unavailable' in data ? ['LimitRange'] : [])].map((kind) => ({ group: '', kind, name: `${kind.toLowerCase()}s`, verbs: ['list'], namespaced: true, isCrd: false }))
        const out = renderToStaticMarkup(<AllResourcesCard namespaces={[]} apiResources={kinds as never} onNavigate={() => {}} />)
        expect(out).toContain(total)
        expect(out.includes(incomplete)).toBe(footnote)
      } finally {
        resourceCounts.data = undefined
      }
    })
  }
})

describe('Home All resources note', () => {
  const kind = (group: string, kind: string, isCrd = false, verbs = ['list', 'watch']) => ({ group, kind, name: `${kind.toLowerCase()}s`, verbs, namespaced: true, isCrd })
  const builtIn = [kind('', 'ConfigMap'), kind('coordination.k8s.io', 'Lease'), kind('', 'Endpoints')]
  const widget = kind('example.com', 'Widget', true)
  const metrics = kind('metrics.k8s.io', 'PodMetrics', true, ['get', 'list'])
  for (const [name, kinds, data, noted] of [
    ['only built-in kinds Radar never counts have no count', [...builtIn, widget], { counts: { ConfigMap: 5, 'example.com/Widget': 0 } }, false],
    ['only a custom kind that can’t be watched has no count', [...builtIn, metrics], { counts: { ConfigMap: 5 } }, false],
    ['only a custom kind that can’t be listed has no count', [...builtIn, kind('example.com', 'Hook', true, ['create', 'watch'])], { counts: { ConfigMap: 5 } }, false],
    ['a custom kind whose verbs are empty has no count', [...builtIn, kind('example.com', 'Widget', true, [])], { counts: { ConfigMap: 5 } }, true],
    ['a custom kind whose verbs are missing has no count', [...builtIn, { ...widget, verbs: null }], { counts: { ConfigMap: 5 } }, true],
    ['a custom resource is unavailable', [...builtIn, widget], { counts: { ConfigMap: 5 }, unavailable: ['example.com/Widget'] }, true],
    ['a custom resource is partly counted', [...builtIn, widget], { counts: { ConfigMap: 5, 'example.com/Widget': 2 }, coverage: { 'example.com/Widget': { status: 'partial', gaps: [] } } }, true],
    ['a custom kind that can’t be watched is refused', [...builtIn, metrics], { counts: { ConfigMap: 5 }, forbidden: ['metrics.k8s.io/PodMetrics'] }, true],
    ['a custom resource has no count yet', [...builtIn, widget], { counts: { ConfigMap: 5 } }, true],
    ['a kind discovery missed is unavailable', builtIn, { counts: { ConfigMap: 5 }, unavailable: ['LimitRange'] }, true],
    ['a kind is refused', builtIn, { counts: { ConfigMap: 5 }, forbidden: ['Secret'] }, true],
    ['a kind discovery missed is partly counted', [kind('', 'Lease')], { counts: { ConfigMap: 5 }, coverage: { ConfigMap: { status: 'partial', gaps: [] } } }, true],
  ] as const) {
    it(`${noted ? 'shows' : 'leaves out'} the line when ${name}`, () => {
      resourceCounts.data = data
      try {
        const out = renderToStaticMarkup(<AllResourcesCard namespaces={[]} apiResources={kinds as never} onNavigate={() => {}} />)
        expect(out.includes('aren’t fully counted')).toBe(noted)
      } finally {
        resourceCounts.data = undefined
      }
    })
  }
})

describe('Home Topology card', () => {
  const data = (namespaces: number, restricted: string[] = []) => ({
    resourceCounts: { pods: {}, deployments: { total: 1 }, statefulSets: {}, daemonSets: {}, jobs: {}, cronJobs: {}, nodes: {}, pvcs: {}, services: 2, ingresses: 0, namespaces, restricted },
  }) as never

  it('counts namespaces it can list exactly', () => {
    expect(renderToStaticMarkup(<TopologyCard data={data(4)} namespaces={[]} onNavigate={() => {}} />)).toContain('Across 4 namespaces.')
  })

  it('marks the count a floor when namespaces are restricted', () => {
    expect(renderToStaticMarkup(<TopologyCard data={data(4, ['namespaces'])} namespaces={[]} onNavigate={() => {}} />)).toContain('Across ≥4 namespaces.')
  })
})
