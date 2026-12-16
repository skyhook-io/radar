import { useMemo } from 'react'
import { useRadarFeature } from '../api/client'
import { kindToPluralWithGroup } from '../utils/navigation'
import {
  hostSupport,
  resourceHostForSlot,
  type HostFeatures,
  type HostKind,
  type HostResource,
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

// Pure-metadata slice of resourceHosts used by App.tsx so the shell stays off
// the heavy resource-renderer and workspace-view graph at startup. Verified
// against resourceHosts in resourceHostMeta.test.ts.

type KindListMeta = Omit<NonNullable<ResourceHost['kindLists']>[number], 'Component'>

interface ResourceHostMeta extends Pick<ResourceHost, 'id' | 'feature' | 'waitForFeature' | 'resources' | 'detailOwnership' | 'expandedPath'> {
  kindLists?: readonly KindListMeta[]
}

const alwaysView = () => 'view' as const

const resourceHostMetaList: readonly ResourceHostMeta[] = [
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
      { kind: VELERO_SCHEDULE_KIND, title: 'Velero schedules', mode: veleroKindListMode, namespaceFilterTooltip: VELERO_NAMESPACE_FILTER_TOOLTIP },
      { kind: VELERO_LOCATION_KIND, title: 'Velero storage locations', mode: veleroKindListMode, namespaceFilterTooltip: VELERO_NAMESPACE_FILTER_TOOLTIP },
      { kind: VELERO_BACKUP_KIND, title: 'Velero backups', mode: veleroKindListMode, namespaceFilterTooltip: VELERO_NAMESPACE_FILTER_TOOLTIP },
      { kind: VELERO_RESTORE_KIND, title: 'Velero restores', mode: veleroKindListMode, namespaceFilterTooltip: VELERO_NAMESPACE_FILTER_TOOLTIP },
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
      { kind: SUBSTRATE_WORKERPOOL_KIND, title: 'Agent Substrate pools', mode: substrateKindListMode, namespaceFilterTooltip: SUBSTRATE_NAMESPACE_FILTER_TOOLTIP },
    ],
  },
  {
    id: 'agent-sandbox',
    kindLists: [
      { kind: SANDBOX_KIND, title: 'Sandboxes', mode: alwaysView },
      { kind: SANDBOX_CLAIM_KIND, title: 'Sandbox claims', mode: alwaysView },
      { kind: SANDBOX_WARM_POOL_KIND, title: 'Sandbox warm pools', mode: alwaysView },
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
      { kind: { name: 'agents', kind: 'Agent', group: KAGENT_GROUP }, title: 'Agents', mode: veleroKindListMode },
      { kind: { name: 'remotemcpservers', kind: 'RemoteMCPServer', group: KAGENT_GROUP }, title: 'MCP servers', mode: veleroKindListMode },
      { kind: { name: 'modelconfigs', kind: 'ModelConfig', group: KAGENT_GROUP }, title: 'Models', mode: veleroKindListMode },
    ],
  },
]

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
  return kind
    ? resourceHostMetaList.flatMap((host) => (host.kindLists ?? []).map((list) => ({ host, list })))
      .find(({ list }) => list.kind.name === kind.name && list.kind.group === kind.group)
    : undefined
}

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
