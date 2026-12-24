import type { MouseEvent as ReactMouseEvent, ReactNode } from 'react'
import type { SelectedResource } from '../../types/core'
import type { GitOpsWorkloadHealth } from './workload-health'
import type { GitOpsOwnerRef } from '../../utils/gitops-owner'
import type { GitOpsPermission } from '../../utils/gitops-permissions'
import type {
  SveltosAppliedChart,
  SveltosAppliedResource,
  SveltosClusterDetail,
  SveltosDetailRouteTarget,
  SveltosProfileCandidates,
  SveltosProfileDetail,
  SveltosProfilePlan,
  SveltosRef,
  SveltosTargetDetail,
  SveltosTargetExplanation,
} from '../../types/sveltos'

export interface SveltosHostLink {
  href?: string
  onClick?: (event: ReactMouseEvent<HTMLAnchorElement | HTMLButtonElement>) => void
}

export interface SveltosHostTargetMeta {
  displayName?: string
  workloadHealth?: GitOpsWorkloadHealth
  /** Custom target name node (e.g. Hub target link + workload health chip). */
  renderName?: () => ReactNode
  /** Extra per-target context shown inside an expanded row (e.g. Hub match proof). */
  renderDetails?: (target: SveltosTargetDetail) => ReactNode
  /** Optional workload health detail block rendered above target evidence when expanded. */
  renderWorkloadHealth?: (target: SveltosTargetDetail) => ReactNode
}

export interface SveltosHostYamlState {
  data?: Record<string, unknown>
  loading?: boolean
  error?: string
  onRetry?: () => void
}

export interface SveltosHostTargetingCandidatesState {
  data?: SveltosProfileCandidates
  loading?: boolean
  filtering?: boolean
  error?: string
  onRetry?: () => void
}

export interface SveltosHostTargetingExplainState {
  explanation?: SveltosTargetExplanation
  loading?: boolean
  error?: string
  onRetry?: () => void
}

export interface SveltosHostTargetEvidenceState {
  target?: SveltosTargetDetail
  loading?: boolean
  error?: string
  onRetry?: () => void
}

export interface SveltosHostPlanOverviewState {
  data?: SveltosProfilePlan
  loading?: boolean
  error?: string
  onRetry?: () => void
}

export interface SveltosHostClusterAppliedState {
  data?: SveltosClusterDetail
  loading?: boolean
  error?: string
  onRetry?: () => void
}

export interface SveltosHostPauseAction {
  renderControl: (profile: SveltosProfileDetail) => ReactNode
  disabledReason?: string
  deniedPermissions?: readonly GitOpsPermission[]
  permissionCheckUnavailable?: boolean
}

export interface SveltosDetailHost {
  /** Optional context badge rendered in the header (e.g. Hub's management cluster badge). */
  contextChip?: ReactNode
  /** Returns to the GitOps list, keeping the caller's scope. */
  onNavigateBack: () => void
  /** Theme for CodeViewer ('dark' | 'light'). Defaults to 'dark'. */
  codeTheme?: 'dark' | 'light'
  /** Optional wrapper class around sensitive raw YAML / diff sections (e.g. 'ph-no-capture'). */
  sensitiveClassName?: string
  /** Resolves host-specific per-target metadata (Hub match, workload health, custom target link). */
  resolveTargetMeta?: (ref: SveltosRef, target?: SveltosTargetDetail) => SveltosHostTargetMeta | undefined
  /** Resolves an applied K8s resource into a clickable link (undefined = plain text). */
  resolveResourceLink: (resource: SveltosAppliedResource, target: SveltosRef) => SveltosHostLink | undefined
  /** Resolves an applied Helm chart into a clickable link (undefined = plain text). */
  resolveChartLink?: (chart: SveltosAppliedChart, target: SveltosRef) => SveltosHostLink | undefined
  /** Opens a management-cluster K8s resource (drawer in Radar, /c/<mgmt>/resources/... in Hub). */
  onOpenResource?: (resource: SelectedResource) => void
  /** Resolves a GitOps detail navigation target into an anchor/button link (profile <-> cluster, dependencies). */
  resolveDetailLink: (target: SveltosDetailRouteTarget) => SveltosHostLink | undefined
  /** Hook loading raw object YAML lazily when YAML tab or Config spec disclosure is opened. */
  useRawYaml: (enabled: boolean) => SveltosHostYamlState
  /** Hook loading per-target evidence lazily when a target or profile row is expanded. */
  useTargetEvidence: (
    profile: { kind: string; namespace: string; name: string },
    target: SveltosRef,
    options: { enabled: boolean; isOpen: boolean; dryRun: boolean; targetDetail?: SveltosTargetDetail },
  ) => SveltosHostTargetEvidenceState
  /** Hook loading a targeting explanation for one profile/cluster pair. */
  useExplainTarget: (
    profile: { kind: string; namespace: string; name: string },
    targetApiKey: string,
    enabled: boolean,
  ) => SveltosHostTargetingExplainState
}

export interface SveltosProfileDetailHost extends SveltosDetailHost {
  /** Pause/resume action + optional RBAC preflight disclosure. */
  pauseAction?: SveltosHostPauseAction
  /** Opens an owning GitOps object from ManagedByChip. */
  onOpenOwner?: (owner: GitOpsOwnerRef) => void
  /** Hook loading grouped DryRun plan overview when the Plan tab is active. */
  usePlanOverview: (enabled: boolean) => SveltosHostPlanOverviewState
  /** Hook loading authorized candidate cluster registrations for Explain targeting. */
  useProfileCandidates: (query: string, enabled: boolean) => SveltosHostTargetingCandidatesState
}

export interface SveltosClusterDetailHost extends SveltosDetailHost {
  registrationDetails?: ReactNode
  /** Returns to the Clusters list, keeping the caller's scope. */
  onNavigateClustersBack: () => void
  /** Hook loading ClusterConfiguration applied inventory when the Applied tab is active. */
  useClusterApplied: (enabled: boolean) => SveltosHostClusterAppliedState
}

export function isPlainLeftClick(event: ReactMouseEvent<HTMLAnchorElement | HTMLButtonElement>): boolean {
  return !event.defaultPrevented && event.button === 0 && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey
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
  host: Pick<SveltosDetailHost, 'resolveResourceLink'>,
  target: SveltosRef,
) {
  return (resource: SveltosAppliedResource): ReactNode | undefined => {
    const link = host.resolveResourceLink(resource, target)
    if (!link) return undefined
    const label = [resource.ref.namespace, resource.ref.name].filter(Boolean).join('/')
    return (
      <SveltosHostLinkElement link={link}>
        {label}
      </SveltosHostLinkElement>
    )
  }
}

export function createHostAppliedChartRenderer(
  host: Pick<SveltosDetailHost, 'resolveChartLink'>,
  target: SveltosRef,
) {
  if (!host.resolveChartLink) return undefined
  const resolveChartLink = host.resolveChartLink
  return (chart: SveltosAppliedChart): ReactNode | undefined => {
    const link = resolveChartLink(chart, target)
    if (!link) return undefined
    const label = chart.releaseNamespace ? `${chart.releaseNamespace}/${chart.releaseName}` : chart.releaseName
    return (
      <SveltosHostLinkElement link={link}>
        {label}
      </SveltosHostLinkElement>
    )
  }
}
