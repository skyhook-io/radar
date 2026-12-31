import { isValidElement } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router-dom'
import { describe, expect, it, vi } from 'vitest'
import { ResourceRendererDispatch } from '@skyhook-io/k8s-ui'
import { encodeDrawerTrail } from '../utils/drawer-trail'
import { kindToPluralWithGroup } from '../utils/navigation'
import {
  decorateResourceDiagnose, ResourceDrawerNavigation,
  resourceDetailRedirect, resourceDetailSlots, resourceExpandedPath,
  resourceLogs, resourceRendererOverrides, resourceHosts,
} from './resourceHosts'
import {
  renderResourceKindList, resourceKindListMode, resourceKindListNamespaceFilterTooltip, resourceKindListTitle,
} from './resourceHostMeta'

vi.mock('../api/client', () => ({
  ApiError: class extends Error { status = 500 },
  useKueueAdmission: () => ({ data: { uid: 'job-id', installed: true, workloads: [], total: 0 }, isLoading: false, refetch: () => {} }),
}))

import type { HostFeatures } from './resourceHost'

const cluster = { kind: 'Cluster', group: 'postgresql.cnpg.io', namespace: 'db', name: 'pg' }

const cnpgKind = { name: 'clusters', group: cluster.group }
const supported: HostFeatures = { cnpgWorkspace: 'supported' }
const unsupported: HostFeatures = { cnpgWorkspace: 'unsupported' }
const unknown: HostFeatures = { cnpgWorkspace: 'unknown' }
const listProps = { namespaces: ['db'], inspected: null, onInspect: () => {}, onClearNamespaces: () => {}, onCreate: () => {} }

function renderResource(data: any) {
  const group = data.apiVersion.split('/')[0]
  return renderToStaticMarkup(<MemoryRouter><ResourceRendererDispatch
    resource={{ kind: kindToPluralWithGroup(data.kind, group), namespace: 'ml', name: 'run', group }}
    data={data} onCopy={() => {}} copied={null} showCommonSections={false}
    rendererOverrides={resourceRendererOverrides}
  /></MemoryRouter>)
}

describe('application resource hosts', () => {
  it('preserves existing CNPG access and exact group collisions without a new feature flag', () => {
    expect(resourceExpandedPath(cluster, 'kind-demo', 'yaml')).toBe('/cnpg/clusters/db/pg?ctx=kind-demo&tab=yaml')
    expect(resourceDetailSlots(cluster).renderSummary).toBeDefined()
    for (const group of [undefined, '', 'cluster.x-k8s.io']) {
      expect(resourceExpandedPath({ ...cluster, group })).toBeNull()
      expect(resourceDetailSlots({ ...cluster, group })).toEqual({})
    }
    expect(resourceExpandedPath({ kind: 'NodePool', group: 'karpenter.sh', namespace: '', name: 'pool' })).toBeNull()
  })

  it('retains every existing renderer override at a stable module reference', () => {
    expect(Object.keys(resourceRendererOverrides).sort()).toEqual([
      'CustomResourceDefinitionRenderer', 'RayJobRenderer', 'JobRenderer', 'JobSetRenderer', 'RayServiceRenderer', 'RayClusterRenderer',
      'KueueWorkloadRenderer', 'LocalQueueRenderer', 'ClusterQueueRenderer', 'CAPIClusterRenderer', 'PodRenderer', 'KarpenterNodePoolRenderer', 'LonghornVolumeRenderer',
      'SveltosRenderer', 'NodeRenderer', 'ServiceRenderer', 'WorkloadRenderer', 'CompositeRenderer', 'ServiceAccountRenderer',
      'RoleRenderer', 'RoleBindingRenderer', 'NamespaceRenderer', 'HPARenderer', 'VPARenderer', 'PVCRenderer', 'GatewayRenderer', 'HTTPRouteRenderer',
      'RolloutRenderer', 'KyvernoPolicyCoverage', 'KyvernoPolicyQueued', 'CNPGObjectStoreRenderer',
      'VeleroBSLRenderer', 'VeleroBackupRenderer', 'VeleroRestoreRenderer', 'CNPGClusterRenderer',
      'CNPGDatabaseRenderer', 'CNPGPublicationRenderer', 'CNPGSubscriptionRenderer', 'CNPGImageCatalogRenderer',
      'FluxHelmReleaseRenderer', 'KagentAgentRenderer', 'OpenTelemetryCollectorRenderer', 'ValidatingAdmissionPolicyRenderer', 'ValidatingAdmissionPolicyBindingRenderer', 'MutatingAdmissionPolicyRenderer', 'MutatingAdmissionPolicyBindingRenderer', 'SecretProviderClassRenderer', 'UpgradePlanRenderer', 'SealedSecretRenderer', 'K3sHelmChartRenderer', 'TraefikIngressRouteRenderer', 'TraefikMiddlewareRenderer',
      'KargoStageRenderer', 'KargoFreightRenderer', 'KargoPromotionRenderer', 'KargoWarehouseRenderer',
    ].sort())
    const inherited = [{ id: 'local', label: 'Local', render: () => null }]
    expect(resourceDetailSlots({ kind: 'Pod', group: '', namespace: 'db', name: 'pg-1' }, inherited).extraTabs).toEqual(inherited)
    expect(resourceExpandedPath({ ...cluster, group: undefined })).toBeNull()
    expect(resourceDetailRedirect({ ...cluster, group: '' }, new URLSearchParams('tab=events'))).toBeNull()
  })

  it('keeps WorkerPool paths on generic detail when the Radar lacks Substrate workspace routes', () => {
    const pool = { kind: 'WorkerPool', group: 'ate.dev', namespace: 'agents', name: 'pool' }
    const search = new URLSearchParams('apiGroup=ate.dev')
    const older = { substrateWorkspace: 'unsupported' } as const
    const current = { substrateWorkspace: 'supported' } as const

    expect(resourceExpandedPath(pool, undefined, undefined, older)).toBeNull()
    expect(resourceDetailRedirect(pool, search, older)).toBeNull()
    expect(resourceDetailSlots(pool, undefined, older)).toEqual({})
    expect(resourceExpandedPath(pool, undefined, undefined, current)).toBe('/substrate/workerpools/agents/pool')
    expect(resourceDetailRedirect(pool, search, current)).toBe('/substrate/workerpools/agents/pool')
    expect(resourceDetailSlots(pool, undefined, current).renderSummary).toBeDefined()
  })

  it('owns the LocalQueue header badge and nothing for other Kueue kinds', () => {
    expect(resourceDetailSlots({ kind: 'LocalQueue', group: 'kueue.x-k8s.io', namespace: 'team', name: 'q' }).renderStatusBadge).toBeTypeOf('function')
    expect(resourceDetailSlots({ kind: 'ClusterQueue', group: 'kueue.x-k8s.io', namespace: '', name: 'q' }).renderStatusBadge).toBeUndefined()
    expect(resourceDetailSlots({ kind: 'LocalQueue', group: undefined, namespace: 'team', name: 'q' }).renderStatusBadge).toBeUndefined()
  })

  it('keeps query, tab, context and drawer state when redirecting a generic detail link', () => {
    const search = new URLSearchParams('apiGroup=postgresql.cnpg.io&ctx=kind-demo&tab=events&drawer=pods%3Apg-1&ai-run=run')
    const path = resourceDetailRedirect({ ...cluster, kind: 'clusters' }, search)!
    const url = new URL(path, 'http://radar.test')
    expect(url.pathname).toBe('/cnpg/clusters/db/pg')
    expect(Object.fromEntries(url.searchParams)).toEqual({ ctx: 'kind-demo', tab: 'events', drawer: 'pods:pg-1', 'ai-run': 'run' })
    expect(search.get('tab')).toBe('events')
    expect(search.get('apiGroup')).toBe('postgresql.cnpg.io')
  })

  it('keeps integration log selection confined to observed CNPG Clusters and falls back for other resources', () => {
    expect(isValidElement(resourceLogs(cluster, { apiVersion: 'postgresql.cnpg.io/v1' }))).toBe(true)
    expect(isValidElement(resourceLogs({ ...cluster, group: undefined }, { apiVersion: 'postgresql.cnpg.io/v1' }))).toBe(true)
    expect(resourceLogs(cluster, { apiVersion: 'cluster.x-k8s.io/v1beta1' })).toBeNull()
    expect(resourceLogs({ ...cluster, kind: 'Pooler' }, { apiVersion: 'postgresql.cnpg.io/v1' })).toBeNull()
    expect(resourceLogs({ kind: 'Pod', group: '', namespace: 'db', name: 'pg-1' }, { apiVersion: 'v1' })).toBeNull()
  })

  it('mounts drawer trail navigation for any inspected resource in its owning workspace, including embeds', () => {
    const previous = { kind: 'backups', group: 'postgresql.cnpg.io', namespace: 'db', name: 'base' }
    const pod = { kind: 'pods', group: '', namespace: 'db', name: 'pg-1' }
    const search = `?drawer=${encodeURIComponent(encodeDrawerTrail([previous, pod]))}`
    const html = renderToStaticMarkup(<MemoryRouter basename="/c/demo" initialEntries={[`/c/demo/cnpg/protection${search}`]}><ResourceDrawerNavigation resource={pod} /></MemoryRouter>)
    expect(html).toContain('Backup base')
    const ordinary = renderToStaticMarkup(<MemoryRouter initialEntries={[`/resources/pods${search}`]}><ResourceDrawerNavigation resource={pod} /></MemoryRouter>)
    expect(ordinary).toBe('')
  })

  it('preserves shared version dispatch and simultaneous batch/Kueue detail in the stable override map', () => {
    const data = { kind: 'Job', apiVersion: 'batch/v1', metadata: { name: 'run', namespace: 'ml', uid: 'job-id', labels: { 'kueue.x-k8s.io/queue-name': 'queue' } }, spec: { completions: 1 }, status: { active: 1 } }
    const job = renderResource(data)
    expect(job).toContain('Completions')
    expect(job).toContain('No controller-owned Kueue Workload observed')
    const jobSet = { ...data, kind: 'JobSet', apiVersion: 'jobset.x-k8s.io/v1alpha2', spec: { replicatedJobs: [] } }
    const current = renderResource(jobSet)
    expect(current).toContain('JobSet status')
    expect(current).toContain('No controller-owned Kueue Workload observed')
    for (const apiVersion of ['jobset.x-k8s.io/v1beta1', 'example.io/v1alpha2']) {
      const generic = renderResource({ ...jobSet, apiVersion })
      expect(generic).not.toContain('JobSet status')
      expect(generic).not.toContain('No controller-owned Kueue Workload observed')
    }
    const foreignJob = renderResource({ ...data, apiVersion: 'batch.volcano.sh/v1alpha1' })
    expect(foreignJob).toContain('Specification')
    expect(foreignJob).not.toContain('No controller-owned Kueue Workload observed')
  })

  it('makes the same kind-list decision for fetching and rendering across feature states', () => {
    for (const [features, pending, mode] of [
      [supported, true, 'view'], [supported, false, 'view'],
      [unknown, true, 'wait'], [unknown, false, 'table'],
      [unsupported, true, 'table'], [unsupported, false, 'table'],
    ] as const) {
      expect(resourceKindListMode(cnpgKind, features, pending)).toBe(mode)
      const view = renderResourceKindList(cnpgKind, features, pending, listProps)
      expect(view !== null).toBe(mode !== 'table')
      if (mode === 'wait') expect(renderToStaticMarkup(view)).toContain('Loading…')
    }
    for (const group of ['', 'cluster.x-k8s.io']) {
      expect(resourceKindListMode({ ...cnpgKind, group }, supported, true)).toBe('table')
      expect(renderResourceKindList({ ...cnpgKind, group }, supported, true, listProps)).toBeNull()
      expect(resourceKindListTitle({ ...cnpgKind, group })).toBeNull()
    }
    expect(resourceKindListTitle(cnpgKind)).toBe('CloudNativePG Clusters')
  })

  it('disables the namespace filter only while a list that ignores it is on screen', () => {
    for (const name of ['backups', 'restores', 'schedules', 'backupstoragelocations']) {
      const kind = { name, group: 'velero.io' }
      expect(resourceKindListNamespaceFilterTooltip(kind, { veleroWorkspace: 'supported' }, false)).toContain('namespace filter doesn’t apply')
      // The generic table that an older Radar shows does honour the filter.
      expect(resourceKindListNamespaceFilterTooltip(kind, { veleroWorkspace: 'unsupported' }, false)).toBeUndefined()
      expect(resourceKindListNamespaceFilterTooltip(kind, { veleroWorkspace: 'unknown' }, false)).toBeUndefined()
    }
    expect(resourceKindListNamespaceFilterTooltip({ name: 'deletebackuprequests', group: 'velero.io' }, { veleroWorkspace: 'supported' }, false)).toBeUndefined()
    expect(resourceKindListNamespaceFilterTooltip(cnpgKind, supported, false)).toBeUndefined()
  })

  it('decorates Diagnose only for the integration-owned resource context', () => {
    const render = vi.fn(() => <span>diagnose</span>)
    const decorated = decorateResourceDiagnose(render)!
    const context = { ...cluster, compact: false }
    expect(isValidElement(decorated(context))).toBe(true)
    expect(render).not.toHaveBeenCalled()
    decorated({ ...context, group: 'cluster.x-k8s.io' })
    expect(render).toHaveBeenCalledOnce()
    expect(decorateResourceDiagnose(undefined)).toBeUndefined()
  })
})


it('registers one CRD renderer and one Schema tab for the exact group', () => {
  const resource = { kind: 'customresourcedefinitions', namespace: '', name: 'widgets.example.io', group: 'apiextensions.k8s.io' }
  const tabs = resourceDetailSlots(resource).extraTabs!
  expect(tabs.map(tab => [tab.id, tab.label, tab.after])).toEqual([['schema', 'Schema', 'overview']])
  expect(isValidElement(tabs[0].render())).toBe(true)
  expect(resourceDetailSlots({ ...resource, group: 'other.io' })).toEqual({})
  expect(resourceDetailSlots({ ...resource, kind: 'CustomResourceDefinition' }).extraTabs).toHaveLength(1)
  expect(resourceHosts.filter(host => host.renderers?.CustomResourceDefinitionRenderer).map(host => host.id)).toEqual(['crd'])
})


it('gates kagent destinations and composed summaries while keeping the generic renderer', () => {
  const agent = { kind: 'Agent', group: 'api.kagent.dev', namespace: 'agents', name: 'helper' }
  for (const kagentWorkspace of ['unknown', 'unsupported'] as const) {
    expect(resourceExpandedPath(agent, 'test', undefined, { kagentWorkspace })).toBeNull()
    expect(resourceDetailRedirect(agent, new URLSearchParams(), { kagentWorkspace })).toBeNull()
    expect(resourceDetailSlots(agent, [], { kagentWorkspace }).renderSummary).toBeUndefined()
  }
  expect(resourceExpandedPath(agent, 'test', undefined, { kagentWorkspace: 'supported' })).toBe('/kagent/agents/agents/helper?ctx=test')
  expect(resourceExpandedPath({ ...agent, group: 'agent.k8s.elastic.co' }, 'test', undefined, { kagentWorkspace: 'supported' })).toBeNull()
})
