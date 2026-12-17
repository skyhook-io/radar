import { createElement, Suspense, useMemo, type ReactElement } from 'react'
import { PaneLoader } from '@skyhook-io/k8s-ui/components/ui/PaneLoader'
import { useRadarFeature } from '../api/client'
import { lazyNamed } from '../utils/lazyNamed'
import { kindToPluralWithGroup } from '../utils/navigation'
import {
  hostSupport,
  resourceHostForSlot,
  type HostFeatures,
  type HostKind,
  type HostResource,
  type KindListContribution,
  type KindListMode,
  type KindListProps,
  type ResourceHost,
} from './resourceHost'
import {
  CNPG_CLUSTER_KIND,
  CNPG_DETAIL_KINDS,
  cnpgClusterKindListMode,
  cnpgDetailKindFor,
  cnpgDetailPath,
} from '../components/cnpg/routes'
import {
  VELERO_BACKUP_KIND,
  VELERO_DETAIL_KINDS,
  VELERO_GROUP,
  VELERO_LOCATION_KIND,
  VELERO_NAMESPACE_FILTER_TOOLTIP,
  VELERO_RESTORE_KIND,
  VELERO_SCHEDULE_KIND,
  veleroDetailKindFor,
  veleroDetailPath,
  veleroKindListMode,
} from '../components/velero/routes'
import {
  SUBSTRATE_GROUP,
  SUBSTRATE_NAMESPACE_FILTER_TOOLTIP,
  SUBSTRATE_WORKERPOOL_KIND,
  substrateKindListMode,
  substratePoolPath,
} from '../components/substrate/routes'
import {
  SANDBOX_CLAIM_KIND,
  SANDBOX_KIND,
  SANDBOX_WARM_POOL_KIND,
} from '../components/agentsandbox/routes'
import { KAGENT_GROUP, KAGENT_KINDS, kagentPath } from '../components/kagent/routes'

// Lightweight host metadata and lazy custom kind-list registry used by App.tsx
// and ResourcesView.tsx so the shell and standard resource tables stay off the
// heavy resource-renderer and custom kind-list graph.

interface ResourceHostMeta extends Pick<ResourceHost, 'id' | 'feature' | 'waitForFeature' | 'resources' | 'detailOwnership' | 'expandedPath'> {
  kindLists?: readonly KindListContribution[]
}

const loadCNPG = () => import('../components/cnpg/CNPGKindList')
const loadVelero = () => import('../components/velero/VeleroKindLists')
const loadSubstrate = () => import('../components/substrate/SubstratePoolsKindList')
const loadAgentSandbox = () => import('../components/agentsandbox/AgentSandboxKindLists')
const loadKagent = () => import('../components/kagent/KagentKindLists')

const LazyCNPGKindList = lazyNamed(loadCNPG, 'CNPGKindList')
const LazyVeleroSchedulesKindList = lazyNamed(loadVelero, 'VeleroSchedulesKindList')
const LazyVeleroLocationsKindList = lazyNamed(loadVelero, 'VeleroLocationsKindList')
const LazyVeleroBackupsKindList = lazyNamed(loadVelero, 'VeleroBackupsKindList')
const LazyVeleroRestoresKindList = lazyNamed(loadVelero, 'VeleroRestoresKindList')
const LazySubstratePoolsKindList = lazyNamed(loadSubstrate, 'SubstratePoolsKindList')
const LazySandboxesKindList = lazyNamed(loadAgentSandbox, 'SandboxesKindList')
const LazySandboxClaimsKindList = lazyNamed(loadAgentSandbox, 'SandboxClaimsKindList')
const LazySandboxWarmPoolsKindList = lazyNamed(loadAgentSandbox, 'SandboxWarmPoolsKindList')
const LazyKagentAgentsKindList = lazyNamed(loadKagent, 'KagentAgentsKindList')
const LazyKagentMCPServersKindList = lazyNamed(loadKagent, 'KagentMCPServersKindList')
const LazyKagentModelsKindList = lazyNamed(loadKagent, 'KagentModelsKindList')

// Read client-side from the generic list endpoint every Radar serves, so no capability gates them.
const alwaysView = () => 'view' as const

export const resourceHostMetaList: readonly ResourceHostMeta[] = [
  {
    id: 'cnpg',
    feature: 'cnpgWorkspace',
    resources: Object.entries(CNPG_DETAIL_KINDS).map(([name, kind]) => ({ name, group: kind.group })),
    detailOwnership: ['destination'],
    expandedPath: (resource, context, tab) => {
      const plural = cnpgDetailKindFor(kindToPluralWithGroup(resource.kind, resource.group ?? ''), resource.group)
      return plural ? cnpgDetailPath({ plural, namespace: resource.namespace, name: resource.name }, context, tab) : null
    },
    kindLists: [{
      kind: CNPG_CLUSTER_KIND,
      title: 'CloudNativePG Clusters',
      mode: (support, pending) => cnpgClusterKindListMode(CNPG_CLUSTER_KIND, support, pending),
      Component: LazyCNPGKindList,
    }],
  },
  {
    id: 'velero',
    feature: 'veleroWorkspace',
    resources: Object.keys(VELERO_DETAIL_KINDS).map((name) => ({ name, group: VELERO_GROUP })),
    detailOwnership: ['destination'],
    expandedPath: (resource, context, tab) => {
      const plural = veleroDetailKindFor(kindToPluralWithGroup(resource.kind, resource.group ?? ''), resource.group)
      return plural ? veleroDetailPath({ plural, namespace: resource.namespace, name: resource.name }, context, tab) : null
    },
    kindLists: [
      { kind: VELERO_SCHEDULE_KIND, title: 'Velero schedules', mode: veleroKindListMode, namespaceFilterTooltip: VELERO_NAMESPACE_FILTER_TOOLTIP, Component: LazyVeleroSchedulesKindList },
      { kind: VELERO_LOCATION_KIND, title: 'Velero storage locations', mode: veleroKindListMode, namespaceFilterTooltip: VELERO_NAMESPACE_FILTER_TOOLTIP, Component: LazyVeleroLocationsKindList },
      { kind: VELERO_BACKUP_KIND, title: 'Velero backups', mode: veleroKindListMode, namespaceFilterTooltip: VELERO_NAMESPACE_FILTER_TOOLTIP, Component: LazyVeleroBackupsKindList },
      { kind: VELERO_RESTORE_KIND, title: 'Velero restores', mode: veleroKindListMode, namespaceFilterTooltip: VELERO_NAMESPACE_FILTER_TOOLTIP, Component: LazyVeleroRestoresKindList },
    ],
  },
  {
    id: 'substrate',
    feature: 'substrateWorkspace',
    resources: [{ name: SUBSTRATE_WORKERPOOL_KIND.name, group: SUBSTRATE_GROUP }],
    detailOwnership: ['destination'],
    expandedPath: (resource, context, tab) =>
      resource.group === SUBSTRATE_GROUP && kindToPluralWithGroup(resource.kind, resource.group) === SUBSTRATE_WORKERPOOL_KIND.name
        ? substratePoolPath({ namespace: resource.namespace, name: resource.name }, context, tab)
        : null,
    kindLists: [
      { kind: SUBSTRATE_WORKERPOOL_KIND, title: 'Agent Substrate pools', mode: substrateKindListMode, namespaceFilterTooltip: SUBSTRATE_NAMESPACE_FILTER_TOOLTIP, Component: LazySubstratePoolsKindList },
    ],
  },
  {
    id: 'agent-sandbox',
    kindLists: [
      { kind: SANDBOX_KIND, title: 'Sandboxes', mode: alwaysView, Component: LazySandboxesKindList },
      { kind: SANDBOX_CLAIM_KIND, title: 'Sandbox claims', mode: alwaysView, Component: LazySandboxClaimsKindList },
      { kind: SANDBOX_WARM_POOL_KIND, title: 'Sandbox warm pools', mode: alwaysView, Component: LazySandboxWarmPoolsKindList },
    ],
  },
  {
    id: 'kagent',
    feature: 'kagentWorkspace',
    waitForFeature: true,
    resources: Object.keys(KAGENT_KINDS).map((name) => ({ name, group: KAGENT_GROUP })),
    detailOwnership: ['destination'],
    expandedPath: (resource, context, tab) => {
      const plural = Object.keys(KAGENT_KINDS).find(
        (p) => p === resource.kind || KAGENT_KINDS[p as keyof typeof KAGENT_KINDS].kind === resource.kind,
      )
      if (!plural) return null
      const path = kagentPath({ ...resource, kind: KAGENT_KINDS[plural as keyof typeof KAGENT_KINDS].kind, group: KAGENT_GROUP }, context)
      return path && tab ? `${path}${path.includes('?') ? '&' : '?'}tab=${tab}` : path
    },
    kindLists: [
      { kind: { name: 'agents', kind: 'Agent', group: KAGENT_GROUP }, title: 'Agents', mode: veleroKindListMode, Component: LazyKagentAgentsKindList },
      { kind: { name: 'remotemcpservers', kind: 'RemoteMCPServer', group: KAGENT_GROUP }, title: 'MCP servers', mode: veleroKindListMode, Component: LazyKagentMCPServersKindList },
      { kind: { name: 'modelconfigs', kind: 'ModelConfig', group: KAGENT_GROUP }, title: 'Models', mode: veleroKindListMode, Component: LazyKagentModelsKindList },
    ],
  },
]

const KIND_LISTS = new Map<string, { host: ResourceHostMeta; list: KindListContribution }>()
for (const host of resourceHostMetaList) {
  for (const list of host.kindLists ?? []) {
    const key = `${list.kind.group}\u0000${list.kind.name}`
    const existing = KIND_LISTS.get(key)
    if (existing) {
      throw new Error(`Resource host ownership conflict on kind-list:${key}: ${existing.host.id} and ${host.id}`)
    }
    KIND_LISTS.set(key, { host, list })
  }
}

export function useResourceHostFeatures(): HostFeatures {
  const { support: cnpgWorkspace } = useRadarFeature('cnpgWorkspace')
  const { support: veleroWorkspace } = useRadarFeature('veleroWorkspace')
  const { support: substrateWorkspace } = useRadarFeature('substrateWorkspace')
  const { support: kagentWorkspace } = useRadarFeature('kagentWorkspace')
  return useMemo(() => ({ cnpgWorkspace, veleroWorkspace, substrateWorkspace, kagentWorkspace }), [cnpgWorkspace, veleroWorkspace, substrateWorkspace, kagentWorkspace])
}

export function resourceExpandedPath(resource: HostResource, context?: string, tab?: 'yaml', features?: HostFeatures): string | null {
  return resourceHostForSlot(resourceHostMetaList as readonly ResourceHost[], resource, 'destination', features)?.expandedPath?.(resource, context, tab) ?? null
}

function kindListHostMeta(kind: Pick<HostKind, 'name' | 'group'> | null) {
  return kind ? KIND_LISTS.get(`${kind.group}\u0000${kind.name}`) : undefined
}

export function resourceKindListMode(kind: Pick<HostKind, 'name' | 'group'> | null, features: HostFeatures, pending: boolean): KindListMode {
  const contribution = kindListHostMeta(kind)
  return contribution?.list.mode(hostSupport(contribution.host as ResourceHost, features), pending) ?? 'table'
}

/** The disabled picker's tooltip while a kind's own list, which ignores the namespace filter, is on screen. */
export function resourceKindListNamespaceFilterTooltip(kind: Pick<HostKind, 'name' | 'group'> | null, features: HostFeatures, pending: boolean): string | undefined {
  const contribution = kindListHostMeta(kind)
  if (!contribution?.list.namespaceFilterTooltip) return undefined
  return contribution.list.mode(hostSupport(contribution.host as ResourceHost, features), pending) === 'view'
    ? contribution.list.namespaceFilterTooltip
    : undefined
}

export function resourceKindListTitle(kind: Pick<HostKind, 'name' | 'group'>): string | null {
  return kindListHostMeta(kind)?.list.title ?? null
}

export function renderResourceKindList(
  kind: Pick<HostKind, 'name' | 'group'> | null,
  features: HostFeatures,
  pending: boolean,
  props: KindListProps,
): ReactElement | null {
  const contribution = kindListHostMeta(kind)
  if (!contribution) return null
  const mode = contribution.list.mode(hostSupport(contribution.host as ResourceHost, features), pending)
  if (mode === 'wait') return createElement(PaneLoader, { label: 'Loading…', className: 'flex-1' })
  if (mode === 'table') return null
  return createElement(
    Suspense,
    { fallback: createElement(PaneLoader, { label: 'Loading…', className: 'flex-1' }) },
    createElement(contribution.list.Component, props),
  )
}
