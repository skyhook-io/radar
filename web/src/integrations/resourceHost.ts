import { createElement, Fragment, type ComponentProps, type ComponentType, type ReactNode } from 'react'
import type { RendererOverrides, WorkloadExtraTab, WorkloadView } from '@skyhook-io/k8s-ui'
import type { RadarFeature, RadarFeatureSupport } from '../api/radarFeatures'
import type { RenderDiagnoseAction } from '../context/DiagnoseCustomization'
import type { SelectedResource } from '../types'
import { kindToPluralWithGroup } from '../utils/navigation'

export type HostResource = Pick<SelectedResource, 'kind' | 'group' | 'namespace' | 'name'>
export type DetailSlots = Pick<ComponentProps<typeof WorkloadView>, 'renderSummary' | 'renderHeaderActions' | 'extraTabs' | 'renderStatusBadge' | 'breadcrumb' | 'showYamlTab'>
export type HostFeatures = Partial<Record<RadarFeature, RadarFeatureSupport>>
export type KindListMode = 'table' | 'wait' | 'view'
export interface HostKind { name: string; kind: string; group: string }
export interface KindListProps {
  namespaces: string[]
  inspected: SelectedResource | null
  onInspect: (resource: SelectedResource) => void
  onClearNamespaces: () => void
  onCreate: (kind: HostKind, initialYaml?: string) => void
}
type ExclusiveDetailSlot = 'summary' | 'destination' | 'logs'
export interface ResourceHost {
  id: string
  feature?: RadarFeature
  diagnoseAction?: (render: RenderDiagnoseAction | undefined) => RenderDiagnoseAction | undefined
  kindLists?: readonly {
    kind: HostKind
    title: string
    mode: (support: RadarFeatureSupport, pending: boolean) => KindListMode
    Component: ComponentType<KindListProps>
    /** Set when the list ignores the namespace filter: the header's picker is disabled with this tooltip while the list shows. */
    namespaceFilterTooltip?: string
  }[]
  renderers?: RendererOverrides
  resources?: readonly { name: string; group: string }[]
  expandedPath?: (resource: HostResource, context?: string, tab?: 'yaml') => string | null
  detailRedirect?: (resource: HostResource, search: URLSearchParams) => string | null
  detailSlots?: (resource: HostResource) => DetailSlots
  /** More for one of the resource's issues, inside that issue's "What's wrong" in the drawer. */
  issueDetail?: (props: { issue: { kind?: string; reason?: string }; resource: any }) => ReactNode
  detailOwnership?: readonly ExclusiveDetailSlot[]
  logs?: (resource: HostResource, data: { apiVersion?: string } | null | undefined) => ReactNode
  drawerNavigation?: {
    ownsPath: (pathname: string) => boolean
    Component: ComponentType<{ resource: SelectedResource }>
  }
}

export function hostSupport(host: ResourceHost, features: HostFeatures): RadarFeatureSupport {
  return host.feature ? features[host.feature] ?? 'unknown' : 'supported'
}

function resourceKey(name: string, group: string): string { return `${group}\u0000${name}` }

export function hostsForResource(hosts: readonly ResourceHost[], resource: HostResource, features: HostFeatures = {}): ResourceHost[] {
  // An unresolved group must not select a colliding CRD, or be treated as core.
  if (resource.group === undefined) return []
  const plural = kindToPluralWithGroup(resource.kind, resource.group)
  return hosts.filter(host => hostSupport(host, features) !== 'unsupported' && host.resources?.some(kind => kind.name === plural && kind.group === resource.group))
}

export function resourceHostForSlot(hosts: readonly ResourceHost[], resource: HostResource, slot: ExclusiveDetailSlot, features?: HostFeatures): ResourceHost | undefined {
  return hostsForResource(hosts, resource, features).find(host => host.detailOwnership?.includes(slot) && (host.feature !== 'kagentWorkspace' || !features || hostSupport(host, features) === 'supported'))
}

export function composeResourceHosts(hosts: readonly ResourceHost[]): RendererOverrides {
  const renderers: RendererOverrides = {}
  const owners = new Map<string, string>()
  const claim = (key: string, id: string) => {
    const previous = owners.get(key)
    if (previous) throw new Error(`Resource host ownership conflict: ${previous} and ${id} own ${key}`)
    owners.set(key, id)
  }
  for (const host of hosts) {
    claim(`host:${host.id}`, host.id)
    if ((host.expandedPath || host.detailRedirect) && !host.detailOwnership?.includes('destination')) throw new Error(`Resource host ${host.id} must declare destination ownership`)
    if (host.logs && !host.detailOwnership?.includes('logs')) throw new Error(`Resource host ${host.id} must declare logs ownership`)
    for (const name of Object.keys(host.renderers ?? {})) claim(`renderer:${name}`, host.id)
    Object.assign(renderers, host.renderers)
    for (const kind of host.resources ?? []) {
      for (const slot of host.detailOwnership ?? []) claim(`${slot}:${resourceKey(kind.name, kind.group)}`, host.id)
    }
    for (const list of host.kindLists ?? []) claim(`kind-list:${resourceKey(list.kind.name, list.kind.group)}`, host.id)
  }
  return renderers
}

export function composeDetailSlots(contributions: readonly { id: string; slots: DetailSlots | undefined }[], inheritedTabs: WorkloadExtraTab[] = []): DetailSlots {
  const summaries = contributions.filter(host => host.slots?.renderSummary)
  if (summaries.length > 1) throw new Error(`Resource host summary ownership conflict: ${summaries.map(host => host.id).join(', ')}`)
  const summary = summaries[0]?.slots?.renderSummary
  const breadcrumb = summaries[0]?.slots?.breadcrumb
  const badges = contributions.filter(host => host.slots?.renderStatusBadge)
  if (badges.length > 1) throw new Error(`Resource host status badge ownership conflict: ${badges.map(host => host.id).join(', ')}`)
  const badge = badges[0]?.slots?.renderStatusBadge
  const actions = contributions.filter(host => host.slots?.renderHeaderActions)
  const tabs = [...inheritedTabs, ...contributions.flatMap(host => host.slots?.extraTabs ?? [])]
  const tabIds = new Set(inheritedTabs.map(tab => tab.id))
  for (const tab of contributions.flatMap(host => host.slots?.extraTabs ?? [])) {
    if (tabIds.has(tab.id)) throw new Error(`Resource host tab ownership conflict: ${tab.id}`)
    tabIds.add(tab.id)
  }
  return {
    ...(summary ? { renderSummary: summary, ...(breadcrumb ? { breadcrumb } : {}) } : {}),
    ...(contributions.some(host => host.slots?.showYamlTab === false) ? { showYamlTab: false } : {}),
    ...(badge ? { renderStatusBadge: badge } : {}),
    ...(actions.length ? { renderHeaderActions: (props: Parameters<NonNullable<DetailSlots['renderHeaderActions']>>[0]) => actions.map(host => createElement(Fragment, { key: host.id }, host.slots!.renderHeaderActions!(props))) } : {}),
    ...(tabs.length ? { extraTabs: tabs } : {}),
  }
}
