import type { MouseEvent as ReactMouseEvent, ReactNode } from 'react'
import type { SelectedResource } from '../../types/core'
import type { GitOpsOwnerRef } from '../../utils/gitops-owner'
import type { GitOpsPermission } from '../../utils/gitops-permissions'
import type {
  SveltosAppliedChart,
  SveltosAppliedResource,
  SveltosClusterDetail,
  SveltosClusterRef,
  SveltosNonTargetingProfile,
  SveltosPlanGroup,
  SveltosProfileDetail,
  SveltosTargetDetail,
  SveltosTargetExplanation,
} from './sveltos-display'

export interface SveltosDetailRouteTarget {
  kind: string
  group?: string
  namespace?: string
  name: string
  target?: string
  tab?: string
  hash?: string
}

export interface SveltosHostLink {
  href?: string
  onClick?: (event: ReactMouseEvent<HTMLAnchorElement | HTMLButtonElement>) => void
}

export interface SveltosHostTargetMeta {
  /** Extra search text for local filtering (e.g. Hub-matched spoke display name). */
  searchText?: string
  /** Custom target name node (e.g. Hub target link + workload health chip). */
  renderName?: (ref: SveltosClusterRef, target?: SveltosTargetDetail) => ReactNode
  /** Extra per-target context shown inside an expanded row (e.g. Hub match proof). */
  renderDetails?: (target: SveltosTargetDetail) => ReactNode
  /** Optional workload health detail block rendered above target evidence when expanded. */
  renderWorkloadHealth?: (target: SveltosTargetDetail) => ReactNode
}

export interface SveltosHostYamlState {
  data?: Record<string, unknown>
  loading?: boolean
  error?: string
}

export interface SveltosHostTargetingCandidatesState {
  candidates: readonly SveltosClusterRef[]
  total: number
  truncated?: boolean
  coverageNotice?: string
  loading?: boolean
  filtering?: boolean
  error?: string
  support?: 'unknown' | 'supported' | 'unsupported'
  unsupportedNote?: string
}

export interface SveltosHostTargetingExplainState {
  explanation?: SveltosTargetExplanation
  loading?: boolean
  error?: string
  support?: 'unknown' | 'supported' | 'unsupported'
  unsupportedNote?: string
}

export interface SveltosHostNonTargetingState {
  items: readonly SveltosNonTargetingProfile[]
  total: number
  loaded?: boolean
  limit?: number
  nextOffset?: number
  hasMore?: boolean
  loading?: boolean
  loadingMore?: boolean
  onLoadMore?: () => void
  error?: string
  support?: 'unknown' | 'supported' | 'unsupported'
  unsupportedNote?: string
  setGaps?: readonly string[]
}

export interface SveltosHostTargetEvidenceState {
  target?: SveltosTargetDetail
  loading?: boolean
  error?: string
  unsupportedNote?: string
}

export interface SveltosHostPlanOverviewState {
  groups?: SveltosPlanGroup[]
  omittedGroups?: number
  unavailableCount?: number
  truncated?: boolean
  loading?: boolean
  error?: string
  support?: 'unknown' | 'supported' | 'unsupported'
  unsupportedNote?: string
}

export interface SveltosHostClusterAppliedState {
  data?: SveltosClusterDetail
  loading?: boolean
  error?: string
  support?: 'unknown' | 'supported' | 'unsupported'
  unsupportedNote?: string
}

export interface SveltosHostTargetingAdapter {
  useProfileCandidates?: (query: string, enabled: boolean) => SveltosHostTargetingCandidatesState
  useExplainTarget?: (
    profile: { kind: string; namespace: string; name: string },
    targetApiKey: string,
    enabled: boolean,
  ) => SveltosHostTargetingExplainState
  useClusterNonTargeting?: (query: string, enabled: boolean) => SveltosHostNonTargetingState
}

export interface SveltosHostPauseAction {
  renderControl: (profile: SveltosProfileDetail) => ReactNode
  disabledReason?: string
  deniedPermissions?: readonly GitOpsPermission[]
  permissionCheckUnavailable?: boolean
}

export interface SveltosHostAdapter {
  /** Optional context chip rendered in the header (e.g. Hub's management cluster badge). */
  contextChip?: ReactNode
  /** Root GitOps board URL used for the GitOps breadcrumb. */
  backHref: string
  /** Optional SPA navigator for backHref. */
  onNavigateBack?: () => void
  /** Optional Clusters board URL for SveltosClusterDetailView breadcrumbs. */
  clustersBackHref?: string
  /** Optional SPA navigator for clustersBackHref. */
  onNavigateClustersBack?: () => void
  /** Theme for CodeViewer ('dark' | 'light'). Defaults to 'dark'. */
  codeTheme?: 'dark' | 'light'
  /** Optional wrapper class around raw YAML / diff sections (e.g. 'ph-no-capture'). */
  sensitiveClassName?: string
  /** Optional header strip above the target list (e.g. Hub's workload health legend). */
  targetListHeaderExtra?: ReactNode
  /** Pause/resume action + optional RBAC preflight disclosure for Profile detail. */
  pauseAction?: SveltosHostPauseAction
  /** Resolves host-specific per-target metadata (Hub match, workload health, spoke search text). */
  resolveTargetMeta?: (ref: SveltosClusterRef, target?: SveltosTargetDetail) => SveltosHostTargetMeta | undefined
  /** Resolves an applied K8s resource into a clickable link (undefined = plain text). */
  resolveResourceLink: (resource: SveltosAppliedResource, target: SveltosClusterRef) => SveltosHostLink | undefined
  /** Resolves an applied Helm chart into a clickable link (undefined = plain text). */
  resolveChartLink?: (chart: SveltosAppliedChart, target: SveltosClusterRef) => SveltosHostLink | undefined
  /** Opens a management-cluster K8s resource (drawer in Radar, /c/<mgmt>/resources/... in Hub). */
  onOpenResource?: (resource: SelectedResource) => void
  /** Opens an owning GitOps object from ManagedByChip. */
  onOpenOwner?: (owner: GitOpsOwnerRef) => void
  /** Resolves a GitOps detail navigation target (profile <-> cluster, dependencies). */
  resolveDetailLink?: (target: SveltosDetailRouteTarget) => SveltosHostLink | undefined
  /** Targeting explanation hooks for Explain targeting, Why targeted?, and Not targeting panels. */
  targetingAdapter: SveltosHostTargetingAdapter
  /** Hook loading raw object YAML lazily when YAML tab or Config spec disclosure is opened. */
  loadRawYaml: (enabled: boolean) => SveltosHostYamlState
  /** Hook loading per-target evidence lazily when a target or profile row is expanded. */
  useTargetEvidence?: (
    profile: { kind: string; namespace: string; name: string },
    target: SveltosClusterRef,
    options: { enabled: boolean; isOpen: boolean; dryRun: boolean; targetDetail?: SveltosTargetDetail },
  ) => SveltosHostTargetEvidenceState
  /** Hook loading grouped DryRun plan overview when the Plan tab is active. */
  usePlanOverview?: (enabled: boolean) => SveltosHostPlanOverviewState
  /** Hook loading ClusterConfiguration applied inventory when the Applied tab is active. */
  useClusterApplied?: (enabled: boolean) => SveltosHostClusterAppliedState
}

export function isPlainLeftClick(event: ReactMouseEvent<HTMLAnchorElement | HTMLButtonElement>): boolean {
  return !event.defaultPrevented && event.button === 0 && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey
}

export function activateHostLink(link: SveltosHostLink | undefined): void {
  if (!link) return
  if (link.onClick) {
    link.onClick({
      defaultPrevented: false,
      button: 0,
      metaKey: false,
      ctrlKey: false,
      shiftKey: false,
      altKey: false,
      preventDefault() {},
      stopPropagation() {},
    } as ReactMouseEvent<HTMLButtonElement>)
    return
  }
  if (link.href) {
    window.location.assign(link.href)
  }
}

export function SveltosHostLinkElement({
  link,
  className = 'text-accent-text hover:underline',
  title,
  children,
}: {
  link: SveltosHostLink | undefined
  className?: string
  title?: string
  children: ReactNode
}) {
  if (!link || (!link.href && !link.onClick)) {
    return <span title={title}>{children}</span>
  }
  if (link.href) {
    return (
      <a
        href={link.href}
        title={title}
        className={className}
        onClick={event => {
          if (link.onClick && isPlainLeftClick(event)) {
            link.onClick(event)
          }
        }}
      >
        {children}
      </a>
    )
  }
  return (
    <button type="button" title={title} className={className} onClick={link.onClick}>
      {children}
    </button>
  )
}

export function createHostAppliedResourceRenderer(
  adapter: Pick<SveltosHostAdapter, 'resolveResourceLink'>,
  target: SveltosClusterRef,
  className = 'text-accent-text hover:underline',
) {
  return (resource: SveltosAppliedResource): ReactNode | undefined => {
    const link = adapter.resolveResourceLink(resource, target)
    if (!link) return undefined
    const label = [resource.namespace, resource.name].filter(Boolean).join('/')
    return (
      <SveltosHostLinkElement link={link} className={className}>
        {label}
      </SveltosHostLinkElement>
    )
  }
}

export function createHostAppliedChartRenderer(
  adapter: Pick<SveltosHostAdapter, 'resolveChartLink'>,
  target: SveltosClusterRef,
  className = 'text-accent-text hover:underline',
) {
  if (!adapter.resolveChartLink) return undefined
  const resolveChartLink = adapter.resolveChartLink
  return (chart: SveltosAppliedChart): ReactNode | undefined => {
    const link = resolveChartLink(chart, target)
    if (!link) return undefined
    const label = chart.releaseNamespace ? `${chart.releaseNamespace}/${chart.releaseName}` : chart.releaseName
    return (
      <SveltosHostLinkElement link={link} className={className}>
        {label}
      </SveltosHostLinkElement>
    )
  }
}

export const useNoopTargetEvidence: NonNullable<SveltosHostAdapter['useTargetEvidence']> = () => ({})
export const useNoopPlanOverview: NonNullable<SveltosHostAdapter['usePlanOverview']> = () => ({})
export const useNoopClusterApplied: NonNullable<SveltosHostAdapter['useClusterApplied']> = () => ({})
export const useNoopProfileCandidates: NonNullable<SveltosHostTargetingAdapter['useProfileCandidates']> = () => ({
  candidates: [],
  total: 0,
})
export const useNoopExplainTarget: NonNullable<SveltosHostTargetingAdapter['useExplainTarget']> = () => ({})
export const useNoopClusterNonTargeting: NonNullable<SveltosHostTargetingAdapter['useClusterNonTargeting']> = () => ({
  items: [],
  total: 0,
})
