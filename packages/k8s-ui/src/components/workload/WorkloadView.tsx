import { dedupeResourceRefs } from '../../utils/resource-refs'
import { orderById } from '../shared/order-by-id'
import { pluralize } from '../../utils/pluralize'
import { formatJobBackoffLimit } from '../../utils/job-policy'
import { isKubeRayClusterIdentity } from '../resources/resource-utils-ray'
import { PodRow, PodListFrame, PodListToggle, workloadPodDetail } from './PodList'
export { workloadPodDetail, podStatusLabel, podStatusClass, podDotClass } from './PodList'
import { useState, useMemo, useEffect, useRef, useCallback, type ComponentType, type ReactElement, type ReactNode } from 'react'
import { flushSync } from 'react-dom'
import { useRefreshAnimation } from '../../hooks/useRefreshAnimation'
import { useProgressiveRefresh } from '../../hooks/useProgressiveRefresh'
import { startViewTransitionSafe } from '../../utils/view-transition'
import { FetchResult } from '../ui/FetchResult'
import { PaneLoader } from '../ui/PaneLoader'
import { EmptyState } from '../ui/EmptyState'
import { useRegisterShortcuts } from '../../hooks/useKeyboardShortcuts'
import { clsx } from 'clsx'
import {
  ArrowLeft,
  ArrowRight,
  RefreshCw,
  Activity,
  AlertTriangle,
  Terminal,
  Layers,
  FileText,
  Copy,
  Check,
  CheckCircle2,
  Clock3,
  Boxes,
  ExternalLink,
  GitBranch,
  Minimize2,
  Maximize2,
  Scale,
  Server,
  X,
  BarChart3,
  Network,
  Stethoscope,
  Coins,
  Pause,
  SlidersHorizontal,
} from 'lucide-react'
import { isPausedDeployment } from '../../utils/bulk-workload-actions'
import { WorkflowShutdownBadge } from '../shared/WorkflowStopDialog'
import type { TimelineEvent, ResourceRef, Relationships, SelectedResource, ResolvedEnvFrom, Topology, TopologyNode, HPADiagnosis, WorkloadPodInfo, CertificateSigningRequestDetails, SecretValuesWithheld } from '../../types'
import type { GitOpsStatus } from '../../types/gitops'
import type { ReadGap } from '../../types/read-coverage'
import { workloadHistoryBoundary, workloadHistoryNotes, type WorkloadHistoryCoverage } from '../../utils/workload-history-notes'
import { isFetchError } from '../../types/fetch-error'
import type { NavigateToResource } from '../../utils/navigation'
import { refToSelectedResource, pluralToKind, knownKindForPluralWithGroup, kindToPlural, kindToPluralWithGroup, apiVersionToGroup } from '../../utils/navigation'
import { jobSetMemberRunKey, neighborhoodFor, seedNodeIds, topologyNodeResourceKind } from '../../utils/topology-neighborhood'
import { TopologyGraph } from '../topology/TopologyGraph'
import { gitOpsOwnerFromRelationships, managerChipCoversGroup, managerChipPresentation, managerListing, type GitOpsOwnerRef } from '../../utils/gitops-owner'
import { normalizeGitOpsManager, type GitOpsManager } from '../../utils/app-code'
import { gitOpsRouteForResource, sveltosDrawerTargetForResource } from '../../utils/gitops-route'
import { buildResourceHierarchy, getAllEventsFromHierarchy, isProblematicEvent, type ResourceLane } from '../../utils/resource-hierarchy'
import { TimelineSwimlanes, type TimeWindow } from '../timeline/TimelineSwimlanes'
import { TimelineList } from '../timeline/TimelineList'
import { ResourceActionsBar } from '../shared/ResourceActionsBar'
import {
  EditableYamlView,
  SaveSuccessAnimation,
  type EditableYamlViewProps,
} from '../shared/EditableYamlView'
import { ResourceRendererDispatch, getResourceStatus, diagnoseHealthHint, type DiagnoseHealthHint, type RendererOverrides } from '../shared/ResourceRendererDispatch'
import { sveltosHeaderLink } from '../gitops/sveltos-display'
import type { SveltosDetailRouteTarget, SveltosResourceFacts } from '../../types/sveltos'
import type { ScalerDiagnosis } from '../resources/renderers/WorkloadRenderer'
import { DetailShell, type DetailShellTab } from '../shared/DetailShell'
import { gitOpsOwnerKindLabel, HelmManagedByChip, ManagedByChip, type HelmOwnerRef } from '../shared/ManagedByChip'
import { AlertBanner, getKindColorOutline, displayKindName, ExternalLinksSection, OperationalIssuesShownContext, ResourceRefBadge, SummaryOwnsDiagnosisContext } from '../ui/drawer-components'
import { SummaryDrawerContext } from '../ui/summary-drawer'
import { Badge, type BadgeSeverity } from '../ui/Badge'
import { Tooltip } from '../ui/Tooltip'
import { midTruncate } from '../../utils/format'
import { naturalSort } from '../../utils/natural-sort'
import { isManagedResource, isComposite, getCrossplanePauseState } from '../resources/resource-utils-crossplane'
import { CrossplanePauseChip } from '../resources/renderers/CrossplanePauseContext'
import { hpaStateLabel } from '../resources/resource-utils-hpa'
import {
  cronToHuman,
  formatAge,
  formatDuration,
  getGatewayAddresses,
  getGatewayListeners,
  getIngressAddress,
  getIngressHosts,
  getServiceExternalIP,
  getWorkloadDisplayStatus,
  isJobTerminatingOrTerminal,
  isKueueQueuedJob,
} from '../resources/resource-utils'
import { ServicePortCards, type ServicePortRenderProps } from '../resources/renderers/ServiceRenderer'
import { isRolloutActivityVisible, rolloutMayAdvanceAutomatically, type WorkloadRolloutActivity } from '../../utils/workload-rollout'
import { WorkloadRolloutNotice } from './WorkloadRolloutNotice'
import { WorkloadSourceSection } from './WorkloadSourceSection'
import type { WorkloadSourceState } from '../../types/workload-source'
import { canonicalResourceGroup, isCoreBatchJob } from '../../utils/api-resources'
import { formatRelativeAgeTime } from '../../utils/format'

const WORKLOAD_TABS = ['overview', 'spec', 'config', 'topology', 'timeline', 'logs', 'metrics', 'reachability', 'cost', 'yaml'] as const
/** Built-in workload tab IDs. Hosts with extra tabs use WorkloadDetailTab for selection. */
export type WorkloadTabType = typeof WORKLOAD_TABS[number]
/** A built-in tab or a host-supplied tab ID. */
export type WorkloadDetailTab = WorkloadTabType | (string & {})
type TabType = WorkloadDetailTab
// Hosts with extraTabs pass this callback. Consumers that compile this source
// without strictNullChecks can't narrow the props union to it, hence the cast.
type SelectDetailTab = (tab: WorkloadDetailTab, options?: { replace?: boolean }) => void

function isBuiltInTab(tab: TabType): tab is WorkloadTabType {
  return WORKLOAD_TABS.some((id) => id === tab)
}

// Hosts offering only built-in tabs can retain their narrower callback.
type BuiltInWorkloadTabSelection = {
  extraTabs?: undefined
  /** Next tab on user selection or link repair. Replace repairs the current history entry. */
  onTabChange?: (tab: WorkloadTabType, options?: { replace?: boolean }) => void
}

type HostWorkloadTabSelection = {
  /** Additional expanded-view tabs, including tabs from ApplicationDetail.
   * Built-in IDs are reserved. The first registration for each host ID wins. */
  extraTabs?: WorkloadExtraTab[]
  /** Next tab on user selection or link repair. Replace repairs the current history entry. */
  onTabChange?: (tab: WorkloadDetailTab, options?: { replace?: boolean }) => void
}

type WorkloadTabSelection = BuiltInWorkloadTabSelection | HostWorkloadTabSelection

/** A host-provided tab in the expanded workload view. */
export interface WorkloadExtraTab {
  /** Nonempty ID outside the built-in tab IDs. The first registration for an ID wins. */
  id: string
  label: string
  icon?: ReactNode
  /** Place after this built-in tab before applying tabOrder. Tabs after the same anchor
   * appear in reverse registration order. Append if the anchor is absent. */
  after?: WorkloadTabType
  /** Hide this built-in tab and take its place when after is omitted.
   * Links and Overview shortcuts to the built-in tab open this tab. */
  replaces?: WorkloadTabType
  /** Trailing adornment after the label, e.g. a status mark. */
  badge?: ReactNode
  /** Keep this tab available when the workload read returns 404 (deleted or never existed). */
  availableWhenDeleted?: boolean
  /** Render the content when this tab is selected. */
  render: () => ReactNode
}

export interface ResourceOwnershipContext {
  application?: {
    key: string
    name: string
  }
  workload: ResourceRef
}

export interface ServingResourceDetail {
  ref: ResourceRef
  resource?: any
  loading?: boolean
  error?: Error | null
}

// ============================================================================
// MAIN WORKLOAD VIEW — presentation only, data injected via props
// ============================================================================

export interface ExternalResourceLink {
  label: string
  href: string
  description: string
}

type WorkloadViewBaseProps = {
  kind: string
  namespace: string
  name: string
  onBack: () => void
  onNavigateToResource?: NavigateToResource
  onCollapseToDrawer?: () => void
  /** false = collapsed drawer mode, true (default) = full expanded mode */
  expanded?: boolean
  /** false on the outgoing layer during an expand/collapse crossfade: suspend
   *  keyboard shortcuts and let hosted renderers pause their reads (default true). */
  active?: boolean
  /** Close the drawer (collapsed mode) */
  onClose?: () => void
  /** Expand from drawer to full view. `opts.yaml` true when expanding from the
   *  drawer's YAML view so the full view opens on the YAML tab (edits carry over). */
  onExpand?: (opts?: { yaml?: boolean }) => void
  /** Hover/press the expand control = likely expand → pre-mount the full view. */
  onExpandIntent?: () => void
  onCancelExpandIntent?: () => void
  /** Initial view tab — 'yaml' opens YAML directly */
  initialTab?: 'detail' | 'yaml'
  /** Notifies the host when the drawer's active view changes (overview vs yaml vs spec). */
  onDrawerViewChange?: (view: 'overview' | 'yaml' | 'spec') => void
  /** API group for CRD resources */
  group?: string

  // ── Hosted chrome (expanded mode) ────────────────────────────────────────
  /**
   * A breadcrumb rendered above the identity header — e.g. when a larger
   * surface (Radar Cloud's app page) hosts this view inside its own navigation.
   * When set, the standalone back button is not rendered; `onBack` still backs
   * the Escape shortcut.
   */
  breadcrumb?: ReactNode
  /** Where the object lives, shown on the title line before its name (e.g. "Workspace / View /"). */
  titlePrefix?: ReactNode
  /**
   * A workspace page's header: the title line holds the location and name,
   * with the page controls (investigate, share, refresh, collapse) at its
   * right; kind, status and namespace go on the line below. The object's own
   * actions (`renderHeaderActions`) sit at the right of the tabs with the other
   * object actions, apart from the page controls, as in a regular full view.
   */
  workspaceHeader?: boolean
  /** A note right after the namespace, e.g. that it is outside the namespace filter. */
  namespaceNote?: ReactNode
  /** Replaces the derived status badge on the title line, e.g. with the controller's own reported phase. */
  renderStatusBadge?: (resource: any) => ReactNode
  /** A short status right after the controller status on the title line, e.g. a derived health verdict. */
  statusNote?: ReactNode
  /** Leave out the kind badge, for a host whose title prefix already names the kind. */
  hideKindBadge?: boolean
  /** With workspaceHeader: keep the location and name on one line, cutting a long name (whole on hover). */
  truncateName?: boolean
  /** Suppress the standalone back arrow — for embeddings where "back" has no
   *  meaningful target (a single-workload app has no app graph to return to). */
  hideBackButton?: boolean
  /**
   * Controls injected into the shell's tab-row scope slot — e.g. a cluster /
   * workload picker in Radar Cloud. Absent in standalone Radar.
   */
  scopeControls?: ReactNode
  /** Hide WorkloadView's own breadcrumb/identity header when a host page owns that chrome. */
  compactHeader?: boolean
  /** High-confidence containment context for resources whose controller ownership is reliable, currently Pods. */
  ownershipContext?: ResourceOwnershipContext
  /** Open the application wrapper for ownership breadcrumbs. */
  onOpenApplication?: (appKey: string) => void

  // ── Data (injected by wrapper) ──────────────────────────────────────────
  /** The resource data object */
  resource?: any
  /** Resource relationships (pods, owner, config, etc.) */
  relationships?: Relationships
  /** TLS certificate info for secrets */
  certificateInfo?: any
  /** Decoded request and certificate for CertificateSigningRequest detail responses */
  certificateSigningRequest?: CertificateSigningRequestDetails
  /** Single-object Sveltos drawer facts computed by the server */
  sveltos?: SveltosResourceFacts
  /** Why a Secret detail response came without its values */
  secretValuesWithheld?: SecretValuesWithheld
  /** HPA diagnosis for HorizontalPodAutoscaler detail responses */
  hpaDiagnosis?: HPADiagnosis
  /** Compact diagnosis for autoscalers controlling this workload */
  scalerDiagnostics?: ScalerDiagnosis[]
  /** Pod readiness data from the host's workload-pods endpoint. Optional so
   *  shared consumers can still render from relationships when they do not wire
   *  Radar-specific data hooks. */
  workloadPods?: WorkloadPodInfo[]
  workloadPodsLoading?: boolean
  workloadPodsError?: Error | null
  /** Running code and GitOps deployment source evidence. Omit when the host doesn't fetch it. */
  workloadSource?: WorkloadSourceState
  /** Wired by the host only while this workload has pods awaiting scheduling
   *  and Karpenter is available — absent otherwise, so no dead affordance. */
  onEvaluateCapacity?: () => void
  /** Full objects for service/route refs related to this workload. Optional;
   *  overview falls back to relationship refs when hosts do not fetch them. */
  servingResources?: ServingResourceDetail[]
  renderServicePortAction?: (props: ServicePortRenderProps) => ReactNode
  renderServicePortPanel?: (props: ServicePortRenderProps) => ReactNode
  /** Whether the resource is loading */
  isLoading?: boolean
  /** Whether the resource read is in flight, including a refresh of cached data. */
  isFetching?: boolean
  /** Fetch error for the resource (preserves status + message so the
   *  drawer body can distinguish 403/404/503 from "no data"). */
  resourceError?: unknown
  /** Function to refetch the resource data */
  refetch?: () => void

  // ── Timeline data ────────────────────────────────────────────────────────
  /** Timeline events the history lanes are built from: this workload's own
   *  history, or events for its namespace from a host that has no scoped query. */
  allEvents?: TimelineEvent[]
  /** Reveals one event, loading older pages if needed. Use a new object for each navigation request. */
  timelineFocusEvent?: { id: string }
  /** Older history exists beyond allEvents. */
  historyTruncated?: boolean
  /** Loads the next older page of history; omit when the host can't page. */
  onLoadOlderHistory?: () => void
  loadingOlderHistory?: boolean
  /** The last Load older attempt failed. */
  olderHistoryError?: Error | null
  /** allEvents holds only this workload's own history (what it runs and the
   *  resources attached to it), not its whole namespace. */
  historyScoped?: boolean
  /** Scope bounds or expired ownership records may leave related history out. */
  historyIncomplete?: boolean
  /** Radar may not hold every change since the workload existed. */
  historyCoverage?: WorkloadHistoryCoverage | null
  /** Related kinds the history can't include for this viewer. */
  historyGaps?: ReadGap[] | null
  historyError?: Error | null
  onRetryHistory?: () => void
  /** Persisted lifecycle events reconstructed for resources related to this workload. */
  relatedTimelineEvents?: TimelineEvent[]
  /** Whether timeline events are loading */
  eventsLoading?: boolean
  /** Topology data for hierarchy building + the Topology tab's neighborhood. */
  topology?: Topology
  resourceFocusedK8sEvents?: TimelineEvent[]
  resourceFocusedUpdates?: TimelineEvent[]
  resourceFocusedEventsLoading?: boolean
  resourceFocusedK8sError?: Error | null
  resourceFocusedUpdatesError?: Error | null

  // ── Capabilities ─────────────────────────────────────────────────────────
  /** Whether secrets can be updated */
  canUpdateSecrets?: boolean
  /** Whether YAML editing should be disabled for read-only host surfaces. */
  readOnlyYaml?: boolean

  // ── Mutations ────────────────────────────────────────────────────────────
  /** Update a resource from YAML */
  onUpdateResource?: EditableYamlViewProps['onSave']
  /** Whether the resource is being updated */
  isUpdatingResource?: boolean
  /** Error message from the last update attempt */
  updateResourceError?: string | null
  /** Preview a resource update against Kubernetes before saving. */
  onPreviewResource?: EditableYamlViewProps['onPreview']
  /** Whether the resource preview is being prepared. */
  isPreviewingResource?: boolean
  /** Error message from the last preview attempt. */
  previewResourceError?: string | null
  /** Load cluster schemas for YAML validation and completion. */
  yamlSchemaLoader?: EditableYamlViewProps['schemaLoader']

  /** Requested tab ID. Omit for internal selection. Pending host tabs keep this ID while their content is unavailable. */
  activeTab?: WorkloadDetailTab

  // ── GitOps navigation ─────────────────────────────────────────────────────
  /**
   * Open the GitOps detail page for a controller (Argo Application,
   * Flux Kustomization, Flux HelmRelease). The drawer's "Managed by" chip
   * invokes this when the user clicks through; if not provided, the chip
   * is rendered as a non-interactive label so the relationship is still
   * visible (useful for hosts that haven't routed the GitOps tab yet).
   */
  headerManagerLinks?: ReactNode
  /** The host's links already show a confirmed answer for the manager the chip would name, so the chip would repeat it with weaker evidence. */
  managerChipConfirmedByHost?: boolean
  onOpenGitOpsResource?: (ref: GitOpsOwnerRef) => void
  /** Owner ref resolved by the host when relationships lack enough detail, e.g. Argo labels without namespace. */
  resolvedGitOpsOwner?: GitOpsOwnerRef | null
  /** True when the owner exists locally and can be opened as a GitOps detail page. */
  gitOpsOwnerVerified?: boolean
  /** True while the host is still resolving whether the owner exists locally. */
  gitOpsOwnerPending?: boolean
  /** Metadata key/value that caused GitOps ownership inference, when known. */
  gitOpsOwnerSource?: string | null
  /** Sync/health status for the GitOps owner, when the host can resolve it. */
  gitOpsOwnerStatus?: GitOpsStatus | null
  /** Native Helm release that manages this resource, when detected. */
  helmOwner?: HelmOwnerRef | null
  /** Metadata key/value that caused native Helm ownership inference, when known. */
  helmOwnerSource?: string | null
  /** Open the native Helm release drawer. */
  onOpenHelmRelease?: (ref: HelmOwnerRef) => void
  /**
   * Open the GitOps detail page for the resource itself, when the resource
   * is a portal-classified GitOps CR (Argo Application/ApplicationSet/
   * AppProject, Flux Kustomization/HelmRelease). Wired in addition to
   * `onOpenGitOpsResource` because the URL is derived here from the live
   * resource rather than from owner labels on a managed object.
   */
  onNavigateGitOpsPath?: (path: string) => void
  onOpenSveltosDetail?: (target: SveltosDetailRouteTarget) => void
  /** Opens the live traffic view focused on this workload. */
  onOpenLiveTraffic?: () => void
  /** This resource in other tools, shown as chips that open a new tab. */
  externalLinks?: ExternalResourceLink[]
  /** The host's Logs tab can reach logs kept outside the cluster, so it stays when no Pods are left. */
  hasStoredLogs?: boolean
  /** `hasStoredLogs` isn't known yet, so a requested Logs tab isn't given up. */
  storedLogsLoading?: boolean

  // ── Render props for platform-specific content ───────────────────────────
  /** Render the logs tab content */
  renderLogsTab?: (props: {
    kind: string
    apiKind: string
    namespace: string
    name: string
    resource: any
    pods: ResourceRef[]
    selectedPod: string | null
    onSelectPod: (name: string | null) => void
    initialContainer: string | null
    onConsumeInitialContainer: () => void
  }) => ReactNode
  /**
   * A composed summary for kinds that have one. When it returns content, the
   * Overview tab shows the summary and the resource's own renderer moves to a
   * "Spec & status" tab, so the same facts never render twice. Return null to
   * keep the default Overview.
   */
  renderSummary?: (props: {
    kind: string
    apiKind: string
    namespace: string
    name: string
    group?: string
    resource: any
    context: 'drawer' | 'expanded'
    onNavigate?: NavigateToResource
    /** The resource's operational issues, for a summary that shows them itself. */
    leadContent?: ReactNode
  }) => ReactNode
  /** By default, repair hidden built-in tab links and preserve unknown host IDs.
   * Pass false while registering replacements to preserve hidden built-in IDs too.
   * Pass true when registration is complete to also repair unknown host IDs. */
  extraTabsComplete?: boolean
  /** Expanded view: a line under the title, above the tabs, shown on every tab. */
  subheader?: ReactNode
  /** Expanded view: tab ids in display order; tabs not listed follow in their usual order. */
  tabOrder?: string[]
  /** Expanded view: relabel, lead, or replace the whole "Spec & status" body. */
  specTab?: { label?: string; icon?: ReactNode; lead?: ReactNode; render?: () => ReactNode }
  /** Domain actions rendered in the header (drawer and expanded). */
  renderHeaderActions?: (props: { resource: any; context: 'drawer' | 'expanded'; onNavigate?: NavigateToResource }) => ReactNode
  /** A control that copies a link to this resource, beside Refresh (drawer and expanded). */
  renderShareAction?: (props: { context: 'drawer' | 'expanded' }) => ReactNode
  /** Render a full replacement for the expanded Overview tab. */
  renderExpandedOverview?: (props: {
    kind: string
    apiKind: string
    namespace: string
    name: string
    resource: any
    /** Place resource notices within the replacement layout's content area. */
    leadContent?: ReactNode
  }) => ReactNode
  /** Called instead of navigating when a Topology-tab click lands on a member
   *  Job of the JobSet this view shows, so the host can open the member in
   *  place. `memberKey` is the member list's run key, `jobs/<namespace>/<name>`
   *  (see `jobSetMemberRunKey`), not a node ID or UID. Omit to navigate as for
   *  any node. */
  onSelectTopologyMember?: (memberKey: string) => void
  /** Render the metrics tab content */
  renderMetricsTab?: (props: { kind: string; namespace: string; name: string }) => ReactNode
  /** Render the Diagnose tab content - a path-shaped trace for network
   *  entry kinds (Service / Ingress / HTTPRoute / GRPCRoute / Gateway). The
   *  tab is hidden when this callback is not provided OR when the focused
   *  kind is neither a network entry kind nor reachable through one. */
  renderDiagnoseTab?: (props: { kind: string; namespace: string; name: string }) => ReactNode
  /** Set when the focused resource is NOT itself a network entry kind but is
   *  served by one - a Deployment behind a Service. Reachability for a workload
   *  IS the reachability of the Services in front of it, so the tab opens here
   *  instead of sending the operator to another page to start over. Empty or
   *  omitted keeps the tab hidden for non-entry kinds. */
  reachableVia?: { kind: string; namespace?: string; name: string }[]
  /** Render the cost tab content */
  renderCostTab?: (props: { kind: string; namespace: string; name: string }) => ReactNode
  /** Optional override for the `cost` tab label (e.g. "Rightsizing" when cost is disabled). */
  costTabLabel?: string
  /** Optional override for the `cost` tab icon. */
  costTabIcon?: ReactNode
  /** Render a read-only YAML view for a related object from the workload's
   *  neighborhood. Providing this turns the YAML tab into an object explorer
   *  (rail of the workload + its Services/config/policies/pods); omitting it
   *  keeps the single-manifest YAML tab. Injected because resource fetching
   *  lives host-side. */
  renderRelatedYaml?: (ref: { kind: string; namespace: string; name: string; group?: string }) => ReactNode
  /** Whether metrics are available for this resource kind */
  isMetricsAvailable?: (kind: string, resource: any) => boolean
  /** Whether cost is available for this resource kind */
  isCostAvailable?: (kind: string, resource: any) => boolean
  /** Render extra content at the bottom of the overview tab (e.g. audit
   *  findings). `context` lets the host suppress sections that are already
   *  surfaced by a dedicated tab in expanded mode - e.g. the Diagnose card
   *  belongs inline when there are no tabs (drawer) but would duplicate the
   *  Diagnose tab when it is. */
  renderOverviewExtra?: (props: { kind: string; namespace: string; name: string; group?: string; context: 'drawer' | 'expanded' }) => ReactNode
  /** Contextual inspection actions for the expanded workload Timeline. */
  timelineActions?: ReactNode
  /** Render lightweight overview intro content before the default renderer. */
  renderOverviewIntro?: (props: { kind: string; namespace: string; name: string }) => ReactNode
  /** Render content at the TOP of the overview tab, above the renderer (e.g. live
   *  Operational Issues). Optional + additive — consumers that don't pass it are
   *  unaffected. Only rendered when `hasOperationalIssues` is true: the lead
   *  component returns null when empty, but its padded wrapper can't tell, so
   *  gating on the flag avoids an empty top gap on healthy resources. */
  renderOverviewLead?: (props: { kind: string; namespace: string; name: string }) => ReactNode
  /** When true, renderers suppress their own status-derived problem displays
   *  because a dedicated Operational Issues section is shown (the host fetched
   *  live issues for this resource). Avoids showing the same failure twice.
   *  Also gates the `renderOverviewLead` wrapper (see above). */
  hasOperationalIssues?: boolean
  /** Also show the lead for neutral context without suppressing renderer problems. */
  hasOverviewLead?: boolean
  /** True while the live-issues fetch is still pending. Renderers suppress their
   *  banners during this window too — a banner whose failure the pipeline covers
   *  would otherwise flash on first paint before the issues arrive and hide it. */
  operationalIssuesPending?: boolean

  // ── Duplicate ────────────────────────────────────────────────────────────
  /** Duplicate handler — opens create dialog with this resource's YAML */
  onDuplicate?: (params: { kind: string; namespace: string; name: string; yaml: string }) => void

  // ── Download ─────────────────────────────────────────────────────────────
  /** Forwarded to EditableYamlView; see there. */
  onDownload?: (content: string, mime: string, filename: string) => void

  // ── ResourceActionsBar props (passed through) ────────────────────────────
  /** All props for the actions bar (forwarded as-is) */
  actionsBarProps?: Record<string, any>
  /** Platform-specific renderer overrides (e.g. with hooks for metrics, exec, port-forward) */
  rendererOverrides?: RendererOverrides
  /** Resolved ConfigMap/Secret data for envFrom expansion in PodRenderer */
  resolvedEnvFrom?: ResolvedEnvFrom
}

type WorkloadViewProps = WorkloadViewBaseProps & WorkloadTabSelection

// Give inline callbacks a contextual type for each tab registration shape.
export function WorkloadView(props: WorkloadViewBaseProps & BuiltInWorkloadTabSelection): ReactElement
export function WorkloadView(props: WorkloadViewBaseProps & HostWorkloadTabSelection & { extraTabs: WorkloadExtraTab[] | undefined }): ReactElement
export function WorkloadView(props: WorkloadViewProps): ReactElement
export function WorkloadView({
  kind: kindProp,
  namespace,
  name,
  onBack,
  onNavigateToResource,
  onCollapseToDrawer,
  expanded = true,
  active = true,
  onClose,
  onExpand,
  onExpandIntent,
  onCancelExpandIntent,
  initialTab,
  onDrawerViewChange,
  group,
  breadcrumb,
  titlePrefix,
  workspaceHeader = false,
  namespaceNote,
  renderStatusBadge,
  statusNote,
  hideKindBadge = false,
  truncateName = false,
  hideBackButton,
  scopeControls,
  compactHeader,
  ownershipContext,
  onOpenApplication,
  // Data
  resource,
  relationships,
  certificateInfo,
  certificateSigningRequest,
  sveltos,
  secretValuesWithheld,
  hpaDiagnosis,
  scalerDiagnostics,
  workloadPods,
  workloadPodsLoading = false,
  workloadPodsError = null,
  workloadSource,
  onEvaluateCapacity,
  servingResources,
  renderServicePortAction,
  renderServicePortPanel,
  isLoading: resourceLoading = false,
  isFetching: resourceFetching = false,
  resourceError,
  refetch: refetchProp,
  // Timeline
  allEvents,
  timelineFocusEvent,
  historyTruncated = false,
  onLoadOlderHistory,
  loadingOlderHistory = false,
  olderHistoryError = null,
  historyScoped = false,
  historyIncomplete = false,
  historyCoverage,
  historyGaps,
  historyError = null,
  onRetryHistory,
  relatedTimelineEvents = [],
  eventsLoading = false,
  topology,
  resourceFocusedK8sEvents,
  resourceFocusedUpdates,
  resourceFocusedEventsLoading = false,
  resourceFocusedK8sError = null,
  resourceFocusedUpdatesError = null,
  // Capabilities
  canUpdateSecrets,
  readOnlyYaml,
  // Mutations
  onUpdateResource,
  isUpdatingResource,
  updateResourceError,
  onPreviewResource,
  isPreviewingResource,
  previewResourceError,
  yamlSchemaLoader,
  // Tab state
  activeTab: controlledTab,
  onTabChange,
  // Render props
  renderLogsTab,
  renderDiagnoseTab,
  reachableVia,
  renderExpandedOverview,
  onSelectTopologyMember,
  renderSummary,
  extraTabs,
  extraTabsComplete,
  tabOrder,
  specTab,
  subheader,
  renderHeaderActions,
  renderShareAction,
  renderRelatedYaml,
  renderMetricsTab,
  renderCostTab,
  costTabLabel,
  costTabIcon,
  isMetricsAvailable,
  isCostAvailable,
  // Duplicate
  onDuplicate,
  onDownload,
  renderOverviewExtra,
  timelineActions,
  renderOverviewIntro,
  renderOverviewLead,
  hasOperationalIssues,
  hasOverviewLead,
  operationalIssuesPending,
  // Actions bar
  actionsBarProps,
  // Renderer overrides
  rendererOverrides,
  // Pod env expansion
  resolvedEnvFrom,
  // GitOps
  headerManagerLinks,
  managerChipConfirmedByHost = false,
  onOpenGitOpsResource,
  resolvedGitOpsOwner,
  gitOpsOwnerVerified = true,
  gitOpsOwnerPending = false,
  gitOpsOwnerSource,
  gitOpsOwnerStatus,
  helmOwner: resolvedHelmOwner,
  helmOwnerSource,
  onOpenHelmRelease,
  onNavigateGitOpsPath,
  onOpenSveltosDetail,
  onOpenLiveTraffic,
  externalLinks,
  hasStoredLogs,
  storedLogsLoading,
}: WorkloadViewProps) {
  // The live object preserves exact CRD capitalization (RayJob, TFJob); the URL
  // plural remains the API resource name used by fetches and mutations.
  const kind = resource?.kind || pluralToKind(kindProp)
  const apiKind = kindProp

  // Tab state — controlled or uncontrolled
  const [internalTab, setInternalTab] = useState<TabType>('overview')
  const activeTab = controlledTab ?? internalTab
  const hasExtraTabs = extraTabs !== undefined
  const notifyTabChange = useCallback((tab: TabType, options?: { replace?: boolean }) => {
    if (hasExtraTabs) (onTabChange as SelectDetailTab | undefined)?.(tab, options)
    else if (isBuiltInTab(tab)) onTabChange?.(tab, options)
  }, [hasExtraTabs, onTabChange])
  const handleSetTab = useCallback((tab: TabType) => {
    setInternalTab(tab)
    notifyTabChange(tab)
  }, [notifyTabChange])

  // Collapsed mode state (YAML toggle for drawer mode)
  const [showYaml, setShowYaml] = useState(initialTab === 'yaml')
  const [drawerSpec, setDrawerSpec] = useState(false)
  useEffect(() => {
    setShowYaml(initialTab === 'yaml')
    setDrawerSpec(false)
  }, [kindProp, namespace, name, initialTab])

  const switchView = useCallback((yaml: boolean) => {
    // startViewTransitionSafe handles the API-missing fallback AND
    // swallows the InvalidStateError that the API rejects with when
    // a new transition supersedes an in-flight one (rapid clicks).
    startViewTransitionSafe(() => flushSync(() => setShowYaml(yaml)))
    onDrawerViewChange?.(yaml ? 'yaml' : drawerSpec ? 'spec' : 'overview')
  }, [drawerSpec, onDrawerViewChange])

  const [selectedEventId, setSelectedEventId] = useState<string | null>(null)
  const [selectedPod, setSelectedPod] = useState<string | null>(null)
  const [initialContainer, setInitialContainer] = useState<string | null>(null)
  // Hosts reuse this view across resources, and a resource can be recreated
  // under the same name: a Pod picked for one must not reach the next, not
  // even for one render. The first read can fill in a missing group or UID.
  const selectionGroup = canonicalResourceGroup(apiKind, group)
  const selectionIdentity = `${apiKind}\u0000${namespace}\u0000${name}`
  // A host can briefly pass the previous object after navigation.
  const resourceGroup = apiVersionToGroup(resource?.apiVersion)
  const resourceMatchesSelection = resource?.metadata?.name === name &&
    (resource.metadata.namespace ?? '') === (namespace ?? '') &&
    (selectionGroup === undefined || selectionGroup === resourceGroup) &&
    typeof resource.kind === 'string' &&
    kindToPluralWithGroup(resource.kind, resourceGroup) === kindToPluralWithGroup(apiKind, selectionGroup ?? resourceGroup)
  const selectionUID = resourceMatchesSelection ? resource.metadata.uid as string | undefined : undefined
  const resolvedGroup = selectionGroup ?? (resourceMatchesSelection && resource.apiVersion ? resourceGroup : undefined)
  const [selectionScope, setSelectionScope] = useState({ identity: selectionIdentity, group: resolvedGroup, uid: selectionUID, generation: 0 })
  const scopeChanged = selectionScope.identity !== selectionIdentity ||
    (resolvedGroup !== undefined && selectionScope.group !== undefined && resolvedGroup !== selectionScope.group) ||
    (selectionUID !== undefined && selectionScope.uid !== undefined && selectionUID !== selectionScope.uid)
  if (scopeChanged) {
    setSelectionScope({ identity: selectionIdentity, group: resolvedGroup, uid: selectionUID, generation: selectionScope.generation + 1 })
    setSelectedPod(null)
    setInitialContainer(null)
  } else if ((resolvedGroup !== undefined && selectionScope.group === undefined) ||
    (selectionUID !== undefined && selectionScope.uid === undefined)) {
    setSelectionScope({ ...selectionScope, group: resolvedGroup ?? selectionScope.group, uid: selectionUID ?? selectionScope.uid })
  }
  const [copied, setCopied] = useState<string | null>(null)
  const [saveSuccess, setSaveSuccess] = useState(false)
  const [recentImageSave, setRecentImageSave] = useState(false)
  const sawImageRollout = useRef(false)

  const effectiveActionsBarProps = useMemo(() => {
    const onSetImages = actionsBarProps?.onSetImages as ((params: unknown) => Promise<unknown>) | undefined
    if (!onSetImages) return actionsBarProps
    return {
      ...actionsBarProps,
      onSetImages: async (params: unknown) => {
        const result = await onSetImages(params)
        sawImageRollout.current = false
        setRecentImageSave(true)
        refetchProp?.()
        return result
      },
    }
  }, [actionsBarProps, refetchProp])

  // Refresh animation
  const [refetch, isRefreshAnimating, refreshPhase] = useRefreshAnimation(refetchProp ?? (() => {}))

  // Build resource hierarchy
  const resourceLanes = useMemo(() => {
    if (!allEvents) return []
    return buildResourceHierarchy({
      events: allEvents,
      topology,
      rootResource: { kind, group, namespace, name },
      eventsScopedToRoot: historyScoped,
      groupByApp: true,
    })
  }, [allEvents, topology, kind, group, namespace, name, historyScoped])

  // Topology tab — the seeded neighborhood around this one workload (its
  // ownership core + attached Services/config/policies), not the whole namespace.
  const neighborhoodSeed = useMemo(() => [{ kind, group, namespace, name }], [kind, group, namespace, name])
  const neighborhood = useMemo(
    () => (topology ? neighborhoodFor(topology, neighborhoodSeed) : null),
    [topology, neighborhoodSeed],
  )
  const neighborhoodFocusId = useMemo(
    () => (topology ? seedNodeIds(topology, neighborhoodSeed)[0] : undefined),
    [topology, neighborhoodSeed],
  )

  // The Topology tab stays visible while topology is loading (the pane shows a
  // loader) and hides only when topology arrived and nothing matched the seed.
  // A deep-linked ?tab=topology that turns out unavailable falls back to
  // overview instead of rendering an empty body under a hidden tab.
  const topologyTabHidden = !!topology && (!neighborhood || neighborhood.nodes.length === 0)

  // YAML tab object rail — the same neighborhood, as a manifest list: the
  // workload first, then routing → config → policy/scaling → ownership.
  const yamlObjects = useMemo(() => {
    if (!neighborhood) return []
    const order: Record<string, number> = {
      Service: 1, Ingress: 1, HTTPRoute: 1,
      ConfigMap: 2, Secret: 2,
      HorizontalPodAutoscaler: 3, PodDisruptionBudget: 3, NetworkPolicy: 3,
      CalicoNetworkPolicy: 3, CalicoGlobalNetworkPolicy: 3,
      CalicoStagedNetworkPolicy: 3, CalicoStagedGlobalNetworkPolicy: 3,
      CalicoStagedKubernetesNetworkPolicy: 3,
      ReplicaSet: 4, Pod: 5,
    }
    return neighborhood.nodes
      .filter((n) => n.kind !== 'Internet' && n.kind !== 'PodGroup')
      .map((n) => ({
        id: n.id,
        kind: topologyNodeResourceKind(n),
        namespace: (n.data?.namespace as string) || namespace,
        name: n.name,
        group: apiVersionToGroup(n.data?.apiVersion as string | undefined),
        primary: n.id === neighborhoodFocusId,
      }))
      .sort((a, b) =>
        a.primary !== b.primary
          ? (a.primary ? -1 : 1)
          : (order[a.kind] ?? 9) - (order[b.kind] ?? 9) || a.kind.localeCompare(b.kind) || a.name.localeCompare(b.name),
      )
  }, [neighborhood, neighborhoodFocusId, namespace])
  // null = the workload's own manifest (the editable one).
  const [yamlObjectId, setYamlObjectId] = useState<string | null>(null)
  useEffect(() => setYamlObjectId(null), [kind, namespace, name])
  const yamlObject = yamlObjectId ? yamlObjects.find((o) => o.id === yamlObjectId) : undefined
  const handleTopologyNodeClick = useCallback(
    (node: TopologyNode) => {
      const memberKey = onSelectTopologyMember && topology && neighborhoodFocusId
        ? jobSetMemberRunKey(topology, neighborhoodFocusId, node)
        : undefined
      if (memberKey) {
        onSelectTopologyMember?.(memberKey)
        return
      }
      const resourceKind = topologyNodeResourceKind(node)
      if (!onNavigateToResource || !resourceKind || !node.name) return
      const group = apiVersionToGroup(node.data?.apiVersion as string | undefined)
      onNavigateToResource({
        kind: kindToPluralWithGroup(resourceKind, group),
        namespace: (node.data?.namespace as string) || '',
        name: node.name,
        group,
      })
    },
    [onNavigateToResource, onSelectTopologyMember, topology, neighborhoodFocusId],
  )

  // Flatten events from hierarchy
  const resourceEvents = useMemo(() => {
    const events = [...getAllEventsFromHierarchy(resourceLanes), ...relatedTimelineEvents]
    const unique = new Map(events.map((event) => [event.id, event]))
    return Array.from(unique.values()).sort((a, b) => Date.parse(a.timestamp) - Date.parse(b.timestamp) || a.id.localeCompare(b.id))
  }, [resourceLanes, relatedTimelineEvents])
  const overviewEvents = resourceEvents.length > 0 ? resourceEvents : (resourceFocusedK8sEvents ?? [])
  const overviewEventsLoading = resourceEvents.length > 0 ? eventsLoading : resourceFocusedEventsLoading
  const overviewEventsError = resourceEvents.length > 0 ? undefined : resourceFocusedK8sError

  // Get pods from relationships and hierarchy
  const childPods = useMemo(() => {
    if (resourceLanes.length === 0) return []
    const rootLane = resourceLanes[0]
    const pods: { name: string; namespace: string; events: TimelineEvent[] }[] = []
    const collectPods = (lane: ResourceLane) => {
      if (lane.kind === 'Pod') {
        pods.push({ name: lane.name, namespace: lane.namespace, events: lane.events })
      }
      lane.children?.forEach(collectPods)
    }
    rootLane.children?.forEach(collectPods)
    if (rootLane.kind === 'Pod') {
      pods.push({ name: rootLane.name, namespace: rootLane.namespace, events: rootLane.events })
    }
    return pods
  }, [resourceLanes])

  const pods = relationships?.pods || []
  const allPods: ResourceRef[] = useMemo(() => {
    const combined = [
      ...pods,
      ...childPods.map(p => ({ kind: 'Pod' as const, namespace: p.namespace, name: p.name })),
      ...(workloadPods ?? []).map(p => ({ kind: 'Pod' as const, namespace, name: p.name })),
    ]
    const seen = new Set<string>()
    return combined.filter(p => {
      const key = `${p.namespace}/${p.name}`
      if (seen.has(key)) return false
      seen.add(key)
      return true
    })
  }, [pods, childPods, workloadPods, namespace])

  // Metadata
  const metadata = useMemo(() => extractMetadata(kind, resource), [kind, resource])
  const relationshipGitOpsOwner = useMemo(() => gitOpsOwnerFromRelationships(relationships), [relationships])
  const manager = relationships?.ownership?.manager
  const gitopsOwner = manager ? relationshipGitOpsOwner : resolvedGitOpsOwner ?? relationshipGitOpsOwner
  const helmOwner = manager
    ? manager.lead?.kind === 'HelmRelease' && !manager.lead.group ? { namespace: manager.lead.namespace, name: manager.lead.name } : null
    : resolvedHelmOwner
  const showGitOpsChip = manager ? !helmOwner && !managerChipConfirmedByHost && Boolean(managerChipPresentation(manager)) : Boolean(gitopsOwner)
  const listing = useMemo(
    () => managerListing(gitopsOwner, relationships?.managers, gitOpsOwnerVerified, !relationships?.ownership?.managers),
    [gitopsOwner, relationships?.managers, relationships?.ownership?.managers, gitOpsOwnerVerified],
  )
  // When the chip's manager is the only one whose status lists the resource,
  // the chip says it all: Related Resources would repeat it.
  const rendererRelationships = useMemo(
    () => (relationships && (manager ? managerChipCoversGroup(relationships) : listing?.state === 'confirmed') ? { ...relationships, managers: undefined } : relationships),
    [relationships, manager, listing],
  )
  // When they disagree, Related Resources says which manager the label names.
  const trackedBy = !manager && listing?.state === 'conflict' && gitopsOwner ? `${gitOpsOwnerKindLabel(gitopsOwner)} ${gitopsOwner.namespace ? `${gitopsOwner.namespace}/` : ''}${gitopsOwner.name}` : undefined
  // When the resource itself is a portal GitOps CR (Application, Kustomization,
  // HelmRelease, etc.), surface a link to its dedicated GitOps detail page —
  // the drawer's renderer is thorough but the tab has the tree + insights +
  // operations the drawer can't reproduce inline.
  const headerGitOpsLink = useMemo(() => {
    const sveltosLink = sveltosHeaderLink(sveltos)
    if (sveltosLink) return sveltosLink
    const path = gitOpsRouteForResource(resource)
    return path ? { path, label: 'Open in GitOps', target: sveltosDrawerTargetForResource(resource) ?? undefined } : null
  }, [resource, sveltos])
  const openHeaderGitOpsLink = useCallback(() => {
    if (headerGitOpsLink?.target && onOpenSveltosDetail) onOpenSveltosDetail(headerGitOpsLink.target)
    else if (headerGitOpsLink && 'path' in headerGitOpsLink) onNavigateGitOpsPath?.(headerGitOpsLink.path)
  }, [headerGitOpsLink, onOpenSveltosDetail, onNavigateGitOpsPath])
  const canOpenHeaderGitOps = Boolean(
    headerGitOpsLink && ((headerGitOpsLink.target && onOpenSveltosDetail) || ('path' in headerGitOpsLink && onNavigateGitOpsPath)),
  )

  // Copy to clipboard
  const copyToClipboard = useCallback((text: string, key: string) => {
    navigator.clipboard.writeText(text)
    setCopied(key)
    setTimeout(() => setCopied(null), 2000)
  }, [])

  // The edit is applied on top of the copy on screen, so the server is asked to
  // reject it if the Secret was deleted or changed since that copy loaded.
  // Otherwise the save would recreate a deleted Secret, or put back the old
  // value of a key someone else changed.
  const resourceVersion: string | undefined = resource?.metadata?.resourceVersion
  const handleSaveSecretValue = useCallback(async (yaml: string) => {
    if (!onUpdateResource) return
    try {
      await onUpdateResource({
        kind: apiKind,
        namespace,
        name,
        yaml,
        force: true,
        reviewedResourceVersion: resourceVersion,
      })
      setTimeout(() => refetch(), 1000)
    } catch (error) {
      refetch()
      throw error
    }
  }, [onUpdateResource, apiKind, namespace, name, resourceVersion, refetch])

  const handleSaved = useCallback(() => {
    setSaveSuccess(true)
    setTimeout(() => {
      refetch()
      setTimeout(() => setSaveSuccess(false), 2000)
    }, 1000)
  }, [refetch])

  // Handle "open logs" from container-level buttons (e.g., PodRenderer) — switch to Logs tab with right pod+container
  const handleOpenLogs = useCallback((podName: string, containerName: string) => {
    setSelectedPod(podName)
    setInitialContainer(containerName)
    handleSetTab('logs')
  }, [handleSetTab])

  // Selected resource object for shared components
  const selectedResource: SelectedResource = useMemo(() => ({
    kind: apiKind,
    namespace,
    name,
    group,
  }), [apiKind, namespace, name, group])

  // Keyboard shortcuts — different behavior for expanded vs collapsed mode
  useRegisterShortcuts(useMemo(() => [
    {
      id: 'workload-escape',
      keys: 'Escape',
      description: expanded ? 'Go back' : 'Close drawer',
      category: expanded ? 'Navigation' as const : 'Drawer' as const,
      // 'drawer' (top priority) in both modes so when this is the fullscreen
      // overlay its Escape unambiguously wins over any background view's Escape
      // (incl. another 'global'-scope WorkloadView mounted underneath).
      scope: 'drawer' as const,
      handler: expanded ? onBack : () => onClose?.(),
      enabled: active,
    },
    {
      id: 'drawer-yaml',
      keys: 'y',
      description: 'Switch to YAML view',
      category: 'Drawer' as const,
      scope: 'drawer' as const,
      handler: () => switchView(true),
      enabled: active && !expanded,
    },
    {
      id: 'drawer-detail',
      keys: 'e',
      description: 'Switch to detail view',
      category: 'Drawer' as const,
      scope: 'drawer' as const,
      handler: () => switchView(false),
      enabled: active && !expanded,
    },
  ], [active, expanded, onBack, onClose, switchView]))

  const rolloutDisplay = resource && isRolloutStatusKind(apiKind)
    ? getWorkloadDisplayStatus(resource, apiKind, workloadPods)
    : null
  const rolloutActivity = rolloutDisplay?.activity ?? null
  const crossplaneResource = isManagedResource(resource) || isComposite(resource) || getCrossplanePauseState(resource) === 'acknowledged'
  const resourceNotFound = isFetchError(resourceError) && resourceError.status === 404
  // A 404 with a cached copy: the object was deleted while this view was
  // open. Everything below that copy describes the past.
  const resourceGone = Boolean(resource) && resourceNotFound
  // A held rollout already reads "Rollout paused" in the status chip. With nothing
  // pending the chip shows plain health, so this badge is the only paused signal.
  const statusSaysRolloutPaused = rolloutActivity?.phase === 'paused' && isRolloutActivityVisible(rolloutActivity)
  const deploymentPausedBadge = !resourceGone && !statusSaysRolloutPaused && isPausedDeployment(resource) && (
    <Tooltip content="Pod template changes wait until the rollout is resumed">
      <Badge severity="warning" className="gap-1 whitespace-nowrap">
        <Pause className="w-3 h-3 shrink-0" aria-hidden />
        Paused
      </Badge>
    </Tooltip>
  )
  // spec.shutdown is intent; the phase stays Running until Argo acts, so say so.
  const workflowShutdownBadge = !resourceGone && <WorkflowShutdownBadge data={resource} />
  const status = resourceGone
    ? { text: 'Deleted', color: 'status-unknown' }
    : rolloutDisplay?.status ?? getResourceStatus(apiKind, resource, sveltos)
  // The host's actions, and the host's renderers with their per-container
  // terminal, logs, scale and env controls, would act on an object that no
  // longer exists. The plain renderers show the last copy without them.
  const actionsBarPropsForState = resourceGone ? undefined : effectiveActionsBarProps
  const rendererOverridesForState = resourceGone ? undefined : rendererOverrides
  // The host's overview panels and Reachability tab diagnose the live object,
  // and the reachability panel polls for it every few seconds.
  const renderOverviewLeadForState = resourceGone ? undefined : renderOverviewLead
  const renderOverviewExtraForState = resourceGone ? undefined : renderOverviewExtra
  const renderDiagnoseTabForState = resourceGone ? undefined : renderDiagnoseTab
  // Deleted workloads have no live Pods.
  const effectiveWorkloadSource = resourceGone ? undefined : workloadSource
  // A host's summary, tabs and subheader can hold actions on the live object.
  const renderSummaryForState = resourceGone ? undefined : renderSummary
  const offeredExtraTabs = useMemo(() => {
    if (!extraTabs) return undefined
    const seen = new Set<string>(WORKLOAD_TABS)
    return extraTabs.filter(({ id }) => {
      if (!id || seen.has(id)) return false
      seen.add(id)
      return true
    })
  }, [extraTabs])
  const availableExtraTabs = expanded ? offeredExtraTabs?.filter(tab => !resourceNotFound || tab.availableWhenDeleted) : undefined
  // A remount closes any dialog the bar had open: once its actions are gone,
  // a confirm button left on screen would do nothing.
  const actionsBarKey = resourceGone ? 'gone' : 'live'
  const deletedNotice = resourceGone ? (
    <DeletedResourceNotice
      kindLabel={displayKindName(apiKind, resource?.kind)}
      owner={relationships?.deployment ?? relationships?.owner}
      onNavigateToResource={onNavigateToResource}
    />
  ) : null
  const rolloutMayAutoAdvance = rolloutActivity ? rolloutMayAdvanceAutomatically(rolloutActivity) : false
  useEffect(() => {
    if (!recentImageSave) return
    if (rolloutActivity?.phase !== 'idle') sawImageRollout.current = true
    if (sawImageRollout.current && rolloutActivity?.phase === 'idle') {
      setRecentImageSave(false)
      sawImageRollout.current = false
      return
    }
    const timeout = window.setTimeout(() => setRecentImageSave(false), 15000)
    return () => window.clearTimeout(timeout)
  }, [recentImageSave, rolloutActivity?.phase])
  // The rollout state above is the last copy fetched before a 404; a workload
  // the server says is gone has nothing left to roll out.
  useProgressiveRefresh((rolloutMayAutoAdvance || recentImageSave) && !resourceGone, refetchProp)
  const showOwnershipHeading = kind === 'Pod' && Boolean(ownershipContext)
  const headerImage = metadata.find(m => m.label === 'Image')?.value

  // The AI/Diagnose action lives in the header chrome (next to expand/refresh/close),
  // set apart from the imperative ops in the action bar — it's an invitation to
  // understand the resource, not another verb to run on it. Adaptive by health:
  // prominent "Diagnose" on a problem, a quiet icon when fine. Rendered via the host
  // slot (DiagnoseCustomization); standalone Radar injects it, Hub overrides it.
  const renderDiagnose = actionsBarProps?.renderDiagnose as
    | ((ctx: { kind: string; group?: string; namespace: string; name: string; health?: DiagnoseHealthHint; createdAt?: string }) => ReactNode)
    | undefined
  const headerActions = resource && !resourceGone && renderHeaderActions?.({ resource, context: expanded ? 'expanded' : 'drawer', onNavigate: onNavigateToResource })
  const shareAction = resourceGone ? null : renderShareAction?.({ context: expanded ? 'expanded' : 'drawer' })
  const diagnoseAction = resourceGone ? null : renderDiagnose?.({
    kind: resource?.kind ?? knownKindForPluralWithGroup(apiKind, group ?? '') ?? apiKind,
    group,
    namespace,
    name,
    health: diagnoseHealthHint(apiKind, resource, sveltos),
    createdAt: resource?.metadata?.creationTimestamp,
  })

  const showMetricsTab = isMetricsAvailable ? isMetricsAvailable(kind, resource) : false
  const showCostTab = isCostAvailable ? isCostAvailable(kind, resource) : false
  const normalizedKind = kindToPlural(kind).toLowerCase()
  const logsWithoutPods = hasStoredLogs || actionsBarProps?.replicaSetLogTab || supportsLogsWithoutPods(normalizedKind, kind, group, resource?.apiVersion)
  const isCorePod = normalizedKind === 'pods' && resolvedGroup === ''
  const logsTabVisible = Boolean(renderLogsTab) && (isCorePod ? Boolean(resource) : allPods.length > 0 || logsWithoutPods)
  const metricsTabVisible = Boolean(showMetricsTab && renderMetricsTab)
  const costTabVisible = Boolean(showCostTab && renderCostTab)
  const podEvidenceLoading = resourceLoading || workloadPodsLoading || eventsLoading
  const logsFallbackReady = !renderLogsTab || (!logsTabVisible && !podEvidenceLoading && !storedLogsLoading)
  const requestedTab: TabType = activeTab
  const summaryContext = {
    kind, apiKind, namespace, name, group, resource, onNavigate: onNavigateToResource,
    leadContent: renderSummaryForState && (hasOverviewLead ?? hasOperationalIssues) && renderOverviewLeadForState ? renderOverviewLeadForState({ kind, namespace, name }) : undefined,
  }
  const expandedSummary = expanded && resource ? renderSummaryForState?.({ ...summaryContext, context: 'expanded' }) ?? null : null
  const drawerSummary = !expanded && resource ? renderSummaryForState?.({ ...summaryContext, context: 'drawer' }) ?? null : null
  const podConfigTabVisible = Boolean(isCorePod && expanded && !expandedSummary)
  const tabs: DetailShellTab<TabType>[] = [
    { id: 'overview', label: 'Overview', icon: <Layers className="w-4 h-4" /> },
    { id: 'spec', label: specTab?.label ?? 'Spec & status', icon: specTab?.icon ?? <FileText className="w-4 h-4" />, hidden: !expandedSummary },
    { id: 'config', label: 'Config', icon: <SlidersHorizontal className="w-4 h-4" />, hidden: !podConfigTabVisible },
    { id: 'topology', label: 'Topology', icon: <Network className="w-4 h-4" />, hidden: topologyTabHidden },
    {
      id: 'timeline',
      label: 'Timeline',
      icon: <Activity className="w-4 h-4" />,
      badge: resourceEvents.length > 0 ? <span className="ml-1 badge-sm bg-theme-elevated">{resourceEvents.length}</span> : undefined,
    },
    { id: 'logs', label: 'Logs', icon: <Terminal className="w-4 h-4" />, hidden: !logsTabVisible, phoneCompactHeader: true },
    { id: 'metrics', label: 'Metrics', icon: <BarChart3 className="w-4 h-4" />, hidden: !metricsTabVisible },
    {
      id: 'reachability',
      label: 'Reachability',
      icon: <Stethoscope className="w-4 h-4" />,
      hidden: !(renderDiagnoseTabForState && (isDiagnoseKind(apiKind, group) || (reachableVia?.length ?? 0) > 0)),
    },
    { id: 'cost', label: costTabLabel ?? 'Cost', icon: costTabIcon ?? <Coins className="w-4 h-4" />, hidden: !costTabVisible },
    { id: 'yaml', label: 'YAML', icon: <FileText className="w-4 h-4" /> },
  ]
  const effectiveTabOrder = expanded
    ? (tabOrder ?? (podConfigTabVisible ? ['overview', 'logs', 'metrics', 'timeline', 'config', 'topology', 'reachability', 'cost', 'yaml'] : undefined))
    : undefined
  const allTabs = orderById(mergeExtraTabs(tabs, availableExtraTabs), effectiveTabOrder)
  const tabIsVisible = (id: TabType) => allTabs.some((tab) => tab.id === id && !tab.hidden)
  const tabTarget = (id: WorkloadTabType) => tabIsVisible(id) ? id : availableExtraTabs?.find((tab) => tab.replaces === id)?.id
  const requestedTabAvailable = tabIsVisible(requestedTab)
  const requestedHostTabKnown = offeredExtraTabs?.some(({ id }) => id === requestedTab)
  const replacementTab = availableExtraTabs?.find((tab) => tab.replaces === requestedTab)?.id
  const fallbackTab = replacementTab ?? tabTarget('overview') ?? 'overview'
  const effectiveTab: TabType = requestedTabAvailable ? requestedTab : fallbackTab
  const activeExtraTab = availableExtraTabs?.find((tab) => tab.id === effectiveTab)
  const timelineTarget = tabTarget('timeline')
  const logsTarget = tabTarget('logs')
  const topologyTarget = tabTarget('topology')
  const metricsTarget = tabTarget('metrics')
  const configTarget = tabTarget('config')
  const hiddenBuiltInTab = (
    (requestedTab === 'spec' && !!resource && !resourceLoading && !expandedSummary) ||
    (requestedTab === 'config' && !podConfigTabVisible) ||
    (requestedTab === 'topology' && topologyTabHidden) ||
    (requestedTab === 'metrics' && (!renderMetricsTab || (!!resource && !resourceLoading && !showMetricsTab))) ||
    (requestedTab === 'cost' && (!renderCostTab || (!!resource && !resourceLoading && !showCostTab))) ||
    (requestedTab === 'logs' && logsFallbackReady)
  )
  const unavailableTabConfirmed = isBuiltInTab(requestedTab)
    ? extraTabsComplete !== false && hiddenBuiltInTab
    : extraTabsComplete === true && expanded && !resourceLoading && !requestedHostTabKnown
  const shouldCommitFallback =
    active &&
    requestedTab !== fallbackTab &&
    !requestedTabAvailable &&
    !((resourceLoading || resourceFetching) && activeExtraTab && !activeExtraTab.availableWhenDeleted) &&
    (replacementTab !== undefined || unavailableTabConfirmed)
  useEffect(() => {
    if (!shouldCommitFallback) return
    notifyTabChange(fallbackTab, { replace: true })
  }, [notifyTabChange, shouldCommitFallback, fallbackTab, requestedTab])
  const expandedOverview = expanded ? renderExpandedOverview?.({
    kind, apiKind, namespace, name, resource,
    leadContent: (hasOverviewLead ?? hasOperationalIssues) && renderOverviewLeadForState
      ? renderOverviewLeadForState({ kind, namespace, name })
      : undefined,
  }) : null
  const overviewIntro = renderOverviewIntro?.({ kind, namespace, name })

  // ── Collapsed (drawer) mode ──────────────────────────────────────────────
  if (!expanded) {
    // A kind with a summary keeps the regular drawer's action row (YAML on the
    // right) and switches between its summary and its renderer from the left
    // of that row, so the drawer gains no row of its own.
    const selectDrawerView = (id: 'overview' | 'spec') => {
      const nextSpec = id === 'spec'
      setDrawerSpec(nextSpec)
      if (showYaml) startViewTransitionSafe(() => flushSync(() => setShowYaml(false)))
      onDrawerViewChange?.(nextSpec ? 'spec' : 'overview')
    }
    const viewToggle = drawerSummary && resource ? (
      <div className="inline-flex rounded-lg border border-theme-border-light p-0.5 text-[11px]" role="tablist" aria-label="Detail view">
        {([['overview', 'Overview'], ['spec', 'Spec & status']] as const).map(([id, label]) => {
          const on = !showYaml && (id === 'spec' ? drawerSpec : !drawerSpec)
          return (
            <button key={id} type="button" role="tab" aria-selected={on} onClick={() => selectDrawerView(id)}
              className={clsx('rounded-md px-2 py-0.5 font-medium transition-colors', on ? 'bg-theme-elevated text-theme-text-primary' : 'text-theme-text-secondary hover:text-theme-text-primary')}>
              {label}
            </button>
          )
        })}
      </div>
    ) : null
    return (
      <div className="flex flex-col h-full w-full">
        {/* Drawer header */}
        <div className="border-b border-theme-border shrink-0">
          {/* Top row: badges and controls */}
          <div className="flex items-center justify-between px-4 pt-2 pb-1">
            <div className="flex items-center gap-2 flex-wrap">
              <span className={clsx('badge', getKindColorOutline(apiKind))}>
                {displayKindName(apiKind, resource?.kind)}
              </span>
              {renderStatusBadge && resource && !resourceGone ? renderStatusBadge(resource) : status && (
                <span className={clsx('badge', status.color)}>
                  {status.text}
                </span>
              )}
              {!resourceGone && crossplaneResource && <CrossplanePauseChip state={getCrossplanePauseState(resource)} />}
              {deploymentPausedBadge}
              {workflowShutdownBadge}
            </div>
            <div className="flex shrink-0 flex-nowrap items-center justify-end gap-1.5">
              {diagnoseAction}
              {shareAction}
              {onExpand && (
                <Tooltip content="Open full view" delay={150} position="bottom">
                  <button
                    onClick={() => onExpand({ yaml: showYaml })}
                    // Pre-mount the fullscreen view on hover/press so the click starts
                    // the morph instantly (its heavy mount is already paid for).
                    onPointerEnter={onExpandIntent}
                    onPointerDown={onExpandIntent}
                    onPointerLeave={onCancelExpandIntent}
                    className="p-1.5 text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-elevated rounded"
                    aria-label="Open full view"
                  >
                    <Maximize2 className="w-4 h-4" />
                  </button>
                </Tooltip>
              )}
              <Tooltip content="Refresh" delay={150} position="bottom">
                <button
                  onClick={() => refetch()}
                  disabled={isRefreshAnimating}
                  className={clsx(
                    'p-1.5 hover:bg-theme-elevated rounded disabled:opacity-50 transition-colors duration-500',
                    refreshPhase === 'success' ? 'text-emerald-400' : 'text-theme-text-secondary hover:text-theme-text-primary'
                  )}
                  aria-label="Refresh"
                >
                  {refreshPhase === 'success'
                    ? <Check className="w-4 h-4 stroke-[2.5]" />
                    : <RefreshCw className={clsx('w-4 h-4', refreshPhase === 'spinning' && 'animate-spin')} />
                  }
                </button>
              </Tooltip>
              {onClose && (
                <Tooltip content="Close (Esc)" delay={150} position="bottom">
                  <button onClick={onClose} className="p-1.5 text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-elevated rounded" aria-label="Close">
                    <X className="w-4 h-4" />
                  </button>
                </Tooltip>
              )}
            </div>
          </div>

          {/* Name and namespace */}
          <div className="px-4 pb-1.5">
            <div className="flex items-center gap-2">
              <h2 className="font-semibold text-theme-text-primary truncate text-base leading-tight">{name}</h2>
              <Tooltip content="Copy name" delay={150}>
                <button
                  onClick={() => copyToClipboard(name, 'name')}
                  className="p-1 text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-elevated rounded shrink-0"
                  aria-label="Copy name"
                >
                  {copied === 'name' ? <Check className="w-3.5 h-3.5 text-green-400" /> : <Copy className="w-3.5 h-3.5" />}
                </button>
              </Tooltip>
              {namespace && (
                <span className="text-xs text-theme-text-tertiary truncate">{namespace}</span>
              )}
            </div>
            {(showGitOpsChip || helmOwner || headerManagerLinks || onOpenLiveTraffic || !!externalLinks?.length) && (
              <div className="mt-1 flex flex-wrap items-center gap-1.5">
                {showGitOpsChip && <ManagedByChip manager={manager} owner={gitopsOwner} status={gitOpsOwnerStatus} verified={gitOpsOwnerVerified} pending={gitOpsOwnerPending} source={gitOpsOwnerSource} listing={listing} onOpen={onOpenGitOpsResource} onOpenSveltosDetail={onOpenSveltosDetail} />}
                {helmOwner && <HelmManagedByChip manager={manager} owner={helmOwner} source={helmOwnerSource} onOpen={onOpenHelmRelease} />}
                {headerManagerLinks}
                {onOpenLiveTraffic && <LiveTrafficChip onClick={onOpenLiveTraffic} />}
                {externalLinks?.map((link) => <ExternalLinkChip key={link.href} link={link} />)}
              </div>
            )}
          </div>

          {/* Actions bar */}
          <ResourceActionsBar
            key={actionsBarKey}
            resource={selectedResource}
            data={resource}
            compact
            onClose={onClose}
            showYaml={showYaml}
            onToggleYaml={() => switchView(!showYaml)}
            {...actionsBarPropsForState}
            viewSwitch={viewToggle}
            leadingActions={
              canOpenHeaderGitOps || headerActions ? (
                <>
                  {canOpenHeaderGitOps && headerGitOpsLink && (
                    <OpenInGitOpsChip label={headerGitOpsLink.label} onClick={openHeaderGitOpsLink} />
                  )}
                  {headerActions}
                </>
              ) : undefined
            }
          />
        </div>

        {/* Success animation overlay */}
        {saveSuccess && <SaveSuccessAnimation />}

        {/* Content — viewTransitionName scopes View Transitions API cross-fade to this element.
            `relative` is the backstop for absolutely-positioned descendants (Tailwind's
            `sr-only` is position:absolute). The drawer frame keeps overflow visible at idle so
            popovers aren't clipped, and the app's content column clips only horizontally, so one
            that resolves its containing block above this scroller escapes into the DOCUMENT's
            scrollable overflow — a second, page-level scrollbar. Anchoring here confines the
            damage to this scroll body; ui/Collapse.tsx keeps them from escaping in the first
            place. */}
        <div className="relative flex-1 overflow-y-auto" style={{ viewTransitionName: 'drawer-content' }}>
          {deletedNotice && <div className="px-4 pt-4">{deletedNotice}</div>}
          {!resource ? (
            // Fill the drawer body so the loading logo centers in it, not in a
            // 128px box pinned to the top (matches the splash/PaneLoader centering).
            <FetchResult loading={resourceLoading} error={resourceError} className="h-full" />
          ) : showYaml ? (
            <EditableYamlView
              resource={selectedResource}
              data={resource}
              onCopy={(text) => copyToClipboard(text, 'yaml')}
              copied={copied === 'yaml'}
              readOnly={readOnlyYaml}
              secretValuesWithheld={secretValuesWithheld}
              onSaved={handleSaved}
              onSave={onUpdateResource}
              isSaving={isUpdatingResource}
              saveError={updateResourceError}
              onPreview={onPreviewResource}
              isPreviewing={isPreviewingResource}
              previewError={previewResourceError}
              schemaLoader={yamlSchemaLoader}
              onDuplicate={onDuplicate}
              onDownload={onDownload}
            />
          ) : (
            <OperationalIssuesShownContext.Provider value={!!hasOperationalIssues || !!operationalIssuesPending}>
              {drawerSummary && !drawerSpec ? (
                <SummaryDrawerContext.Provider value>{drawerSummary}</SummaryDrawerContext.Provider>
              ) : (
              <SummaryOwnsDiagnosisContext.Provider value={Boolean(drawerSummary)}>
              {renderOverviewLeadForState && (hasOverviewLead ?? hasOperationalIssues) && (
                <div className="px-4 pt-4">
                  {renderOverviewLeadForState({ kind, namespace, name })}
                </div>
              )}
              {overviewIntro && <div className="px-4 pt-4">{overviewIntro}</div>}
              <ResourceRendererDispatch
                active={active}
                resource={selectedResource}
                data={resource}
                relationships={rendererRelationships}
                trackedBy={trackedBy}
                certificateInfo={certificateInfo}
                certificateSigningRequest={certificateSigningRequest}
                sveltos={sveltos}
                secretValuesWithheld={secretValuesWithheld}
                hpaDiagnosis={hpaDiagnosis}
                scalerDiagnostics={scalerDiagnostics}
                workloadPods={workloadPods}
                onCopy={copyToClipboard}
                copied={copied}
                onNavigate={onNavigateToResource ? (ref) => onNavigateToResource(refToSelectedResource(ref)) : undefined}
                onSaveSecretValue={canUpdateSecrets && !resourceGone ? handleSaveSecretValue : undefined}
                isSavingSecret={isUpdatingResource}
                rendererOverrides={rendererOverridesForState}
                resolvedEnvFrom={resolvedEnvFrom}
                renderMetrics={renderMetricsTab}
                events={resourceFocusedK8sEvents}
                eventsLoading={resourceFocusedEventsLoading}
                updates={resourceFocusedUpdates}
                eventsError={resourceFocusedK8sError}
                updatesError={resourceFocusedUpdatesError}
                sourceSection={effectiveWorkloadSource && !drawerSpec ? (
                  <WorkloadSourceSection
                    state={effectiveWorkloadSource}
                    variant="section"
                    templateImages={extractTemplateImages(resource, selectedResource.kind)}
                  />
                ) : undefined}
                mainFooter={renderOverviewExtraForState && renderOverviewExtraForState({ kind, namespace, name, group, context: 'drawer' })}
              />
              </SummaryOwnsDiagnosisContext.Provider>
              )}
            </OperationalIssuesShownContext.Provider>
          )}
        </div>
      </div>
    )
  }

  // ── Expanded (full) mode ─────────────────────────────────────────────────
    const nameAndCopy = (
      <>
        {truncateName ? (
          <Tooltip content={name} wrapperClassName="min-w-0">
            <h1 className="min-w-0 text-lg font-semibold text-theme-text-primary truncate">{name}</h1>
          </Tooltip>
        ) : (
          <h1 title={name} className="text-lg font-semibold text-theme-text-primary truncate">{name}</h1>
        )}
        <Tooltip content="Copy name" delay={150}>
          <button
            onClick={() => copyToClipboard(name, 'name')}
            className="p-1 text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-elevated rounded shrink-0"
            aria-label="Copy name"
          >
            {copied === 'name' ? <Check className="w-3.5 h-3.5 text-green-400" /> : <Copy className="w-3.5 h-3.5" />}
          </button>
        </Tooltip>
      </>
    )
  const utilityActions = (
    <>
      {diagnoseAction}
      {shareAction}
      <Tooltip content="Refresh" delay={150} position="bottom">
        <button
          onClick={() => refetch()}
          disabled={isRefreshAnimating}
          className={clsx(
            'p-1.5 hover:bg-theme-elevated rounded disabled:opacity-50 transition-colors duration-500',
            'mt-0.5',
            refreshPhase === 'success' ? 'text-emerald-400' : 'text-theme-text-secondary hover:text-theme-text-primary'
          )}
          aria-label="Refresh"
        >
          {refreshPhase === 'success'
            ? <Check className="w-5 h-5 stroke-[2.5]" />
            : <RefreshCw className={clsx('w-5 h-5', refreshPhase === 'spinning' && 'animate-spin')} />
          }
        </button>
      </Tooltip>
    </>
  )
  const kindAndStatus = (
    <>
      {!hideKindBadge && (
        <span className={clsx('badge whitespace-nowrap', getKindColorOutline(apiKind))}>
          {displayKindName(apiKind, resource?.kind)}
        </span>
      )}
      {renderStatusBadge && resource && !resourceGone ? renderStatusBadge(resource) : status && (
        <span className={clsx('badge whitespace-nowrap', status.color)}>
          {status.text}
        </span>
      )}
      {!resourceGone && crossplaneResource && <CrossplanePauseChip state={getCrossplanePauseState(resource)} />}
      {deploymentPausedBadge}
      {workflowShutdownBadge}
      {!resourceGone && statusNote}
    </>
  )
  const coreBadges = (
    <>
      {kindAndStatus}
      {namespace && namespace !== '_' && (
        <span className="whitespace-nowrap">Namespace: <span className="text-theme-text-primary">{namespace}</span></span>
      )}
      {namespace && namespace !== '_' && namespaceNote}
    </>
  )
  const extraChips = [
    headerImage && (
      <Tooltip key="image" content={headerImage} delay={300} wrapperClassName="min-w-0 max-w-md">
        <span className="truncate font-mono text-xs">
          {midTruncate(headerImage, 72)}
        </span>
      </Tooltip>
    ),
    showGitOpsChip && (
      <ManagedByChip key="gitops" manager={manager} owner={gitopsOwner} status={gitOpsOwnerStatus} verified={gitOpsOwnerVerified} pending={gitOpsOwnerPending} source={gitOpsOwnerSource} listing={listing} onOpen={onOpenGitOpsResource} onOpenSveltosDetail={onOpenSveltosDetail} variant="block" />
    ),
    helmOwner && (
      <HelmManagedByChip key="helm" manager={manager} owner={helmOwner} source={helmOwnerSource} onOpen={onOpenHelmRelease} variant="block" />
    ),
    canOpenHeaderGitOps && headerGitOpsLink && (
      <OpenInGitOpsChip key="open-gitops" label={headerGitOpsLink.label} onClick={openHeaderGitOpsLink} />
    ),
    headerManagerLinks && <span key="cross-cluster-managers" className="inline-flex flex-wrap gap-1.5">{headerManagerLinks}</span>,
    onOpenLiveTraffic && <LiveTrafficChip key="live-traffic" onClick={onOpenLiveTraffic} />,
    ...(externalLinks ?? []).map((link) => <ExternalLinkChip key={link.href} link={link} />),
    relationships?.owner && !showOwnershipHeading && (
      <span key="owner">Owner: <button onClick={() => onNavigateToResource?.(refToSelectedResource(relationships.owner!))} className="text-blue-500 hover:underline">{relationships.owner.name}</button></span>
    ),
  ].filter(Boolean)
  // A workspace page's status line spans the header under the title line, so on
  // a narrow pane the page controls wrap right below the name.
  const workspaceSubheader = workspaceHeader ? (
    <>
      <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm text-theme-text-secondary">
        {coreBadges}
        {extraChips}
      </div>
      {!resourceGone && subheader && <div className="mt-2.5">{subheader}</div>}
    </>
  ) : null
  return (
    <OperationalIssuesShownContext.Provider value={!!hasOperationalIssues || !!operationalIssuesPending}>
    <DetailShell
      breadcrumb={breadcrumb}
      compactIdentity={
        // The namespace stays: Restart and the other actions sit right below.
        <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
          {titlePrefix}
          <div className="flex min-w-0 max-w-full items-center gap-2">{nameAndCopy}</div>
          {namespace && namespace !== '_' && (
            <span className="whitespace-nowrap text-sm text-theme-text-secondary">Namespace: <span className="text-theme-text-primary">{namespace}</span></span>
          )}
          {namespace && namespace !== '_' && namespaceNote}
        </div>
      }
      subheader={workspaceSubheader ?? (resourceGone ? undefined : subheader)}
      nav={
        breadcrumb || hideBackButton ? undefined : (
          <Tooltip content="Go back (Esc)" delay={150} position="bottom">
            <button
              onClick={onBack}
              className="p-1.5 mt-0.5 text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-elevated rounded-lg transition-colors"
              aria-label="Go back"
            >
              <ArrowLeft className="w-5 h-5" />
            </button>
          </Tooltip>
        )
      }
      identity={(() => {
        if (workspaceHeader) {
          return (
            <div className={clsx('flex items-center gap-x-3 gap-y-1', !truncateName && 'flex-wrap')}>
              {titlePrefix}
              <div className="flex min-w-0 max-w-full items-center gap-2">{nameAndCopy}</div>
            </div>
          )
        }
        return (
          <>
            {showOwnershipHeading && ownershipContext ? (
              <OwnershipHeading
                podName={name}
                context={ownershipContext}
                copied={copied === 'name'}
                onCopy={() => copyToClipboard(name, 'name')}
                onNavigateToResource={onNavigateToResource}
                onOpenApplication={onOpenApplication}
              />
            ) : (
              <div className="flex items-center gap-3 mb-1">
                {titlePrefix}
                {nameAndCopy}
              </div>
            )}
            <div className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm text-theme-text-secondary">
              {coreBadges}
              {extraChips}
            </div>
          </>
        )
      })()}
      headerActions={
        <>
          {!workspaceHeader && headerActions}
          {utilityActions}
          {onCollapseToDrawer && (
            <Tooltip content="Collapse to drawer" delay={150} position="bottom">
              <button
                onClick={onCollapseToDrawer}
                className="p-1.5 mt-0.5 text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-elevated rounded-lg transition-colors"
                aria-label="Collapse to drawer"
              >
                <Minimize2 className="w-5 h-5" />
              </button>
            </Tooltip>
          )}
        </>
      }
      tabs={allTabs}
      activeTab={effectiveTab}
      onTabChange={handleSetTab}
      scopeControls={scopeControls}
      tabStripEnd={<ResourceActionsBar key={actionsBarKey} resource={selectedResource} data={resource} hideLogs {...actionsBarPropsForState} leadingActions={workspaceHeader ? headerActions : undefined} />}
      wrapTabStripEnd
      overlay={saveSuccess ? <SaveSuccessAnimation /> : null}
      compactHeader={compactHeader}
    >
      <div className="flex h-full min-h-0 flex-col">
        {deletedNotice && <div className="shrink-0 px-4 pt-4">{deletedNotice}</div>}
        {resourceMatchesSelection && !resourceGone && effectiveTab !== 'overview' && rolloutActivity && (rolloutActivity.phase !== 'idle' || recentImageSave) && (
          <div className="shrink-0 px-4 pt-4">
            <WorkloadRolloutNotice activity={rolloutActivity} recentImageSave={recentImageSave} />
          </div>
        )}
        <div className="min-h-0 flex-1">
        {/* Keyed by tab: another host tab opens at its top, not at the scroll offset the last one was left at. */}
        {activeExtraTab && (
          <div
            key={JSON.stringify([selectionScope.generation, activeExtraTab.id])}
            className="h-full min-h-0 overflow-y-auto"
          >
            {activeExtraTab.render()}
          </div>
        )}
        {effectiveTab === 'overview' && expandedSummary ? (
          <div className="h-full min-h-0 overflow-y-auto bg-theme-base">
            {expandedSummary}
          </div>
        ) : effectiveTab === 'overview' && expandedOverview ? (
          <div className="h-full min-h-0">
            {expandedOverview}
          </div>
        ) : effectiveTab === 'spec' && specTab?.render && !resourceGone ? (
          <div className="h-full min-h-0 overflow-y-auto">{specTab.render()}</div>
        ) : (effectiveTab === 'overview' || effectiveTab === 'spec' || effectiveTab === 'config') && (
            <SummaryOwnsDiagnosisContext.Provider value={effectiveTab === 'spec' && Boolean(expandedSummary)}>
            <InfoTab
              active={active}
              resource={resource}
              selectedResource={selectedResource}
              podView={effectiveTab === 'config' ? 'config' : 'overview'}
              relationships={rendererRelationships}
              trackedBy={trackedBy}
              certificateInfo={certificateInfo}
              certificateSigningRequest={certificateSigningRequest}
              sveltos={sveltos}
              secretValuesWithheld={secretValuesWithheld}
              hpaDiagnosis={hpaDiagnosis}
              scalerDiagnostics={scalerDiagnostics}
              workloadPods={workloadPods}
              workloadPodsLoading={workloadPodsLoading}
              workloadPodsError={workloadPodsError}
              workloadSource={effectiveTab === 'overview' ? effectiveWorkloadSource : undefined}
              servingResources={servingResources}
              renderServicePortAction={renderServicePortAction}
              renderServicePortPanel={renderServicePortPanel}
              isLoading={resourceLoading}
              error={resourceError}
              onNavigate={onNavigateToResource}
              onCopy={copyToClipboard}
              copied={copied}
              onSaveSecretValue={canUpdateSecrets && !resourceGone ? handleSaveSecretValue : undefined}
              isSavingSecret={isUpdatingResource}
              onOpenLogs={tabIsVisible('logs') ? handleOpenLogs : undefined}
              onSwitchToTimeline={timelineTarget ? () => handleSetTab(timelineTarget) : undefined}
              onSwitchToLogs={logsTarget ? () => handleSetTab(logsTarget) : undefined}
              onSwitchToTopology={topologyTarget ? () => handleSetTab(topologyTarget) : undefined}
              onSwitchToMetrics={metricsTarget ? () => handleSetTab(metricsTarget) : undefined}
              onSwitchToConfig={configTarget ? () => handleSetTab(configTarget) : undefined}
              rendererOverrides={rendererOverridesForState}
              resolvedEnvFrom={resolvedEnvFrom}
              events={isCorePod && resourceFocusedK8sEvents !== undefined ? resourceFocusedK8sEvents : overviewEvents}
              eventsLoading={isCorePod && resourceFocusedK8sEvents !== undefined ? resourceFocusedEventsLoading : overviewEventsLoading}
              updates={resourceFocusedUpdates}
              eventsError={isCorePod && resourceFocusedK8sEvents !== undefined ? resourceFocusedK8sError : overviewEventsError}
              updatesError={resourceFocusedUpdatesError}
              extraContent={renderOverviewExtraForState && renderOverviewExtraForState({ kind, namespace, name, group, context: 'expanded' })}
              introContent={overviewIntro}
              leadContent={
                // A host's spec lead replaces the operational issues there; when a composed Overview
                // already owns diagnosis, Spec & status omits the generic operational issues strip.
                effectiveTab === 'spec' && specTab?.lead
                  ? specTab.lead
                  : effectiveTab === 'spec' && expandedSummary
                    ? undefined
                    : (hasOverviewLead ?? hasOperationalIssues) && renderOverviewLeadForState
                      ? renderOverviewLeadForState({ kind, namespace, name })
                      : undefined
              }
              onEvaluateCapacity={onEvaluateCapacity}
              recentImageSave={recentImageSave}
            />
            </SummaryOwnsDiagnosisContext.Provider>
        )}
        {effectiveTab === 'topology' && (
          <div className="relative h-full min-h-0 w-full">
            {topology ? (
              <TopologyGraph
                topology={neighborhood}
                viewMode="resources"
                groupingMode="namespace"
                hideGroupHeader
                onNodeClick={handleTopologyNodeClick}
                showExportButton={false}
                focusNodeId={neighborhoodFocusId}
              />
            ) : (
              <PaneLoader label="Loading topology…" className="absolute inset-0" />
            )}
          </div>
        )}
        {effectiveTab === 'timeline' && (
          <div className="flex h-full min-h-0 flex-col">
            {!resourceGone && timelineActions}
            <div className="min-h-0 flex-1">
              <EventsTab
                focusEvent={timelineFocusEvent}
                events={resourceEvents}
                isLoading={eventsLoading}
                truncated={historyTruncated}
                onLoadOlder={onLoadOlderHistory}
                loadingOlder={loadingOlderHistory}
                olderError={olderHistoryError}
                scoped={historyScoped}
                scopeText={isRuntimeWorkloadOverviewKind(apiKind, group) && ['apps', 'batch'].includes(apiVersionToGroup(resource?.apiVersion))
                  ? `This ${displayKindName(apiKind, resource?.kind)}, its recorded children and attached resources.`
                  : `Changes to this ${displayKindName(apiKind, resource?.kind)}.`}
                incomplete={historyIncomplete}
                historyCoverage={historyCoverage}
                gitopsManager={!helmOwner && gitopsOwner ? normalizeGitOpsManager(gitopsOwner.tool) : undefined}
                historyGaps={historyGaps}
                error={historyError}
                onRetry={onRetryHistory}
                selectedEventId={selectedEventId}
                onSelectEvent={setSelectedEventId}
                topology={topology}
                onResourceClick={onNavigateToResource}
              />
            </div>
          </div>
        )}
        {effectiveTab === 'logs' && renderLogsTab && (
          renderLogsTab({
            kind,
            apiKind,
            namespace,
            name,
            resource,
            pods: allPods,
            selectedPod,
            onSelectPod: setSelectedPod,
            initialContainer,
            onConsumeInitialContainer: () => setInitialContainer(null),
          })
        )}
        {effectiveTab === 'metrics' && renderMetricsTab && (
          <div className="h-full overflow-auto p-4">
            {renderMetricsTab({ kind: resource?.kind || kind, namespace, name })}
          </div>
        )}
        {effectiveTab === 'reachability' && renderDiagnoseTabForState && (
          <div className="flex h-full min-h-0 flex-col p-3">
            {renderDiagnoseTabForState({ kind: resource?.kind || kind, namespace, name })}
          </div>
        )}
        {effectiveTab === 'cost' && renderCostTab && (
          <div className="h-full overflow-auto p-4">
            {renderCostTab({ kind: resource?.kind || kind, namespace, name })}
          </div>
        )}
        {effectiveTab === 'yaml' && (
          // Narrow panes put the objects in a scrolling row above the YAML, which
          // gets the full width.
          <div className="flex h-full min-h-0 flex-col @[720px]/detail-shell:flex-row">
            {renderRelatedYaml && yamlObjects.length > 1 && (
              <div className="flex w-full shrink-0 flex-row gap-1 overflow-x-auto overflow-y-hidden border-b border-theme-border bg-theme-base px-2 py-2 @[720px]/detail-shell:w-56 @[720px]/detail-shell:flex-col @[720px]/detail-shell:gap-0.5 @[720px]/detail-shell:overflow-x-hidden @[720px]/detail-shell:overflow-y-auto @[720px]/detail-shell:border-b-0 @[720px]/detail-shell:border-r">
                <div className="hidden px-1.5 pb-1 pt-0.5 text-[10px] font-medium uppercase tracking-wide text-theme-text-tertiary @[720px]/detail-shell:block">Objects</div>
                {yamlObjects.map((o) => {
                  const active = o.primary ? yamlObjectId === null : yamlObjectId === o.id
                  return (
                    <button
                      key={o.id}
                      type="button"
                      onClick={() => setYamlObjectId(o.primary ? null : o.id)}
                      className={clsx(
                        'flex w-auto max-w-[11rem] shrink-0 flex-col rounded-md px-1.5 py-1.5 text-left transition-colors @[720px]/detail-shell:w-full @[720px]/detail-shell:max-w-none',
                        active ? 'selection selection-ring' : 'hover:bg-theme-hover',
                      )}
                    >
                      <span className="truncate text-xs font-medium text-theme-text-primary">{midTruncate(o.name, 26)}</span>
                      <span className="text-[10px] uppercase tracking-wide text-theme-text-tertiary">{o.kind}</span>
                    </button>
                  )
                })}
              </div>
            )}
            <div className="h-full min-w-0 flex-1 overflow-auto">
              {yamlObject && !yamlObject.primary && renderRelatedYaml ? (
                renderRelatedYaml(yamlObject)
              ) : !resource ? (
                <FetchResult loading={resourceLoading} error={resourceError} className="h-full" />
              ) : (
                <EditableYamlView
                  resource={selectedResource}
                  data={resource}
                  onCopy={(text) => copyToClipboard(text, 'yaml')}
                  copied={copied === 'yaml'}
                  readOnly={readOnlyYaml}
                  secretValuesWithheld={secretValuesWithheld}
                  onSaved={handleSaved}
                  onSave={onUpdateResource}
                  isSaving={isUpdatingResource}
                  saveError={updateResourceError}
                  onPreview={onPreviewResource}
                  isPreviewing={isPreviewingResource}
                  previewError={previewResourceError}
                  schemaLoader={yamlSchemaLoader}
                  onDuplicate={onDuplicate}
                  onDownload={onDownload}
                />
              )}
            </div>
          </div>
        )}
        </div>
      </div>
    </DetailShell>
    </OperationalIssuesShownContext.Provider>
  )
}

// ============================================================================
// HELPER FUNCTIONS
// ============================================================================

// Diagnose tab is only meaningful for the five network entry kinds. The
// canonical predicate is internal/trace.IsEntryKind in Go; we mirror the
// allowlist here so TypeScript callers don't need a fetch to decide whether
// to render the tab. The two MUST stay in sync - when a kind is added on
// either side, update both. Exported so the web wrapper can reuse the same
// predicate for the inline drawer section.
export function isDiagnoseKind(kind: string, group?: string): boolean {
  const k = kind.toLowerCase()
  const g = (group ?? '').toLowerCase()
  // When the API group is known, require it to match - a CRD sharing a core kind
  // name (Knative Service, Istio Gateway) must NOT enable the trace, which would
  // fire /trace/<kind> against the wrong (core) object. group===undefined keeps the
  // legacy kind-only behavior for callers that don't thread the group yet.
  const groupOk = (expected: string[]): boolean => group === undefined || expected.includes(g)
  if (k === 'service' || k === 'services') return groupOk([''])
  if (k === 'ingress' || k === 'ingresses') return groupOk(['', 'networking.k8s.io'])
  if (
    k === 'httproute' || k === 'httproutes' ||
    k === 'grpcroute' || k === 'grpcroutes' ||
    k === 'gateway' || k === 'gateways'
  ) return groupOk(['gateway.networking.k8s.io'])
  return false
}

function extractMetadata(kind: string, resource: any): { label: string; value: string }[] {
  if (!resource) return []
  const items: { label: string; value: string }[] = []
  const spec = resource.spec || {}
  const status = resource.status || {}

  switch (kind) {
    case 'Deployment':
    case 'StatefulSet':
    case 'Rollout': {
      const containers = spec.template?.spec?.containers || []
      if (containers[0]?.image) items.push({ label: 'Image', value: containers[0].image })
      break
    }
    case 'DaemonSet': {
      const dsContainers = spec.template?.spec?.containers || []
      if (dsContainers[0]?.image) items.push({ label: 'Image', value: dsContainers[0].image })
      break
    }
    case 'Pod':
      if (status.phase) items.push({ label: 'Phase', value: status.phase })
      if (status.podIP) items.push({ label: 'Pod IP', value: status.podIP })
      break
    case 'CronJob':
      if (spec.schedule) items.push({ label: 'Schedule', value: spec.schedule })
      break
    case 'Job':
      if (status.succeeded !== undefined) items.push({ label: 'Succeeded', value: String(status.succeeded) })
      break
  }
  return items
}

// ============================================================================
// SUB-COMPONENTS
// ============================================================================

function DeletedResourceNotice({
  kindLabel,
  owner,
  onNavigateToResource,
}: {
  kindLabel: string
  owner?: ResourceRef
  onNavigateToResource?: NavigateToResource
}) {
  return (
    <AlertBanner
      variant="warning"
      title={`This ${kindLabel} no longer exists in the cluster`}
      message="You're looking at the last version Radar loaded before it was deleted."
    >
      {owner && onNavigateToResource && (
        <button
          type="button"
          onClick={() => onNavigateToResource(refToSelectedResource(owner))}
          className="mt-2 text-xs text-accent-text hover:underline"
        >
          Go to its {displayKindName(owner.kind, owner.kind)} {owner.name}
        </button>
      )}
    </AlertBanner>
  )
}

function OpenInGitOpsChip({ label, onClick }: { label: string; onClick: () => void }) {
  return (
    <Tooltip content="Open in the GitOps view" delay={150}>
      <button
        type="button"
        onClick={onClick}
        className="inline-flex items-center gap-1 whitespace-nowrap rounded border border-skyhook-500/40 bg-skyhook-500/10 px-1.5 py-0.5 text-[11px] font-medium text-skyhook-500 hover:bg-skyhook-500/20 transition-colors"
      >
        {label}
        <ArrowRight className="h-3 w-3 shrink-0" />
      </button>
    </Tooltip>
  )
}

const HEADER_CHIP_CLASS = 'inline-flex items-center gap-1 rounded border border-theme-border bg-theme-elevated px-1.5 py-0.5 text-[11px] font-medium text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-hover transition-colors'

function ExternalLinkChip({ link }: { link: ExternalResourceLink }) {
  return (
    <Tooltip content={link.description} delay={150}>
      <a href={link.href} target="_blank" rel="noopener noreferrer" className={HEADER_CHIP_CLASS}>
        {link.label}
        <ExternalLink aria-hidden="true" className="h-3 w-3 shrink-0" />
      </a>
    </Tooltip>
  )
}

function LiveTrafficChip({ onClick }: { onClick: () => void }) {
  return (
    <Tooltip content="What this workload talks to, from the cluster's traffic source" delay={150}>
      <button
        type="button"
        onClick={onClick}
        className={HEADER_CHIP_CLASS}
      >
        Live traffic
        <ArrowRight className="h-3 w-3 shrink-0" />
      </button>
    </Tooltip>
  )
}

function OwnershipHeading({
  podName,
  context,
  copied,
  onCopy,
  onNavigateToResource,
  onOpenApplication,
}: {
  podName: string
  context: ResourceOwnershipContext
  copied: boolean
  onCopy: () => void
  onNavigateToResource?: NavigateToResource
  onOpenApplication?: (appKey: string) => void
}) {
  const app = context.application
  const workload = context.workload
  const workloadLabel = `${displayKindName(kindToPlural(workload.kind), workload.kind)}/${workload.name}`
  return (
    <div className="mb-1 flex min-w-0 items-center gap-2">
      <div className="flex min-w-0 items-center gap-1.5 text-lg font-semibold text-theme-text-primary">
        {app ? (
          onOpenApplication ? (
            <Tooltip content={`Open application ${app.name}`} delay={150} wrapperClassName="min-w-0">
              <button
                type="button"
                onClick={() => onOpenApplication(app.key)}
                className="min-w-0 truncate rounded px-0.5 text-left hover:text-accent-text focus:outline-none focus:ring-2 focus:ring-accent"
              >
                {midTruncate(app.name, 32)}
              </button>
            </Tooltip>
          ) : (
            <Tooltip content={app.name} delay={300} wrapperClassName="min-w-0">
              <span className="truncate">{midTruncate(app.name, 32)}</span>
            </Tooltip>
          )
        ) : null}
        {app && <span className="shrink-0 text-theme-text-tertiary">/</span>}
        {onNavigateToResource ? (
          <Tooltip content={`Open workload ${workloadLabel}`} delay={150} wrapperClassName="min-w-0">
            <button
              type="button"
              onClick={() => onNavigateToResource(refToSelectedResource(workload))}
              className="min-w-0 truncate rounded px-0.5 text-left hover:text-accent-text focus:outline-none focus:ring-2 focus:ring-accent"
            >
              {midTruncate(workload.name, 32)}
            </button>
          </Tooltip>
        ) : (
          <Tooltip content={workloadLabel} delay={300} wrapperClassName="min-w-0">
            <span className="truncate">{midTruncate(workload.name, 32)}</span>
          </Tooltip>
        )}
        <span className="shrink-0 text-theme-text-tertiary">/</span>
        <Tooltip content={podName} delay={300} wrapperClassName="min-w-0">
          <h1 className="truncate text-lg font-semibold text-theme-text-primary">
            {podName}
          </h1>
        </Tooltip>
      </div>
      <Tooltip content="Copy pod name" delay={150}>
        <button
          onClick={onCopy}
          className="shrink-0 rounded p-1 text-theme-text-secondary hover:bg-theme-elevated hover:text-theme-text-primary"
          aria-label="Copy pod name"
        >
          {copied ? <Check className="h-3.5 w-3.5 text-green-400" /> : <Copy className="h-3.5 w-3.5" />}
        </button>
      </Tooltip>
    </div>
  )
}

// ============================================================================
// EVENTS TAB (Swimlane timeline)
// ============================================================================

function EventsTab({
  focusEvent,
  events,
  isLoading,
  truncated,
  onLoadOlder,
  loadingOlder,
  olderError,
  scoped,
  scopeText,
  incomplete,
  historyCoverage,
  historyGaps,
  gitopsManager,
  error,
  onRetry,
  selectedEventId,
  onSelectEvent,
  topology,
  onResourceClick,
}: {
  focusEvent?: { id: string }
  events: TimelineEvent[]
  isLoading: boolean
  truncated?: boolean
  onLoadOlder?: () => void
  loadingOlder?: boolean
  olderError?: Error | null
  scoped?: boolean
  scopeText: string
  incomplete?: boolean
  historyCoverage?: WorkloadHistoryCoverage | null
  historyGaps?: ReadGap[] | null
  gitopsManager?: GitOpsManager
  error?: Error | null
  onRetry?: () => void
  selectedEventId: string | null
  onSelectEvent: (id: string | null) => void
  topology?: Topology
  onResourceClick?: NavigateToResource
}) {
  // A ticking clock so the fitted window's right edge and the swimlane's Now line
  // track the present, not the mount time — the tab's events refresh (SSE + poll),
  // so a frozen "now" drifts left of the advancing edge and newer events land "in
  // the future" to its right.
  const [now, setNow] = useState(() => Date.now())
  useEffect(() => {
    const id = setInterval(() => setNow(Date.now()), 30_000)
    return () => clearInterval(id)
  }, [])

  // Drop untimeable events once, at the source, so the swimlane, the list's date
  // grouping, and selection all agree. The Go/K8s zero time (0001-01-01) parses to
  // a valid-but-meaningless Date the swimlane can't place, but the list would
  // otherwise bucket it under a bogus "1/1/1" header (and selecting it strands the
  // pan). NaN / future timestamps are stripped for the same reason.
  const cleanEvents = useMemo(() => {
    const ceiling = Date.now() + 60_000
    return events.filter((e) => {
      const t = new Date(e.timestamp).getTime()
      return Number.isFinite(t) && t > 0 && t <= ceiling
    })
  }, [events])

  // Fit the swimlane's window to this resource's events. Uncontrolled, the
  // swimlane anchors to now and shows the last hour — but a resource's events can
  // be days old (a Deployment created last week), so that window is empty. Default
  // to the events' span; a user pan/zoom (userWindow) then takes over. Deriving the
  // default (not latching it in state) means it always tracks the current events —
  // latching once locked onto the pre-scoping event set and left the window wrong.
  const eventSpan = useMemo<TimeWindow | null>(() => {
    if (cleanEvents.length === 0) return null
    let lo = Infinity, hi = -Infinity
    for (const e of cleanEvents) {
      const t = new Date(e.timestamp).getTime()
      if (t < lo) lo = t
      if (t > hi) hi = t
    }
    const pad = Math.max((hi - lo) * 0.05, 60_000)
    // Never extend into the future: the right edge is the newest event or now,
    // whichever is earlier, so health bars stop at the Now line.
    return { fromMs: lo - pad, toMs: Math.min(hi + pad, now) }
  }, [cleanEvents, now])
  const [userWindow, setUserWindow] = useState<TimeWindow | null>(null)
  const viewWindow = userWindow ?? eventSpan

  // Hard bounds for pan/zoom: the window can never leave [oldest event, now], so
  // scrolling back can't run off into empty/invalid-date territory and zoom-out
  // can't exceed the resource's actual lifespan.
  const bounds = useMemo<TimeWindow | null>(
    () => (eventSpan ? { fromMs: eventSpan.fromMs, toMs: now } : null),
    [eventSpan, now],
  )

  // Selecting an event — from the list OR the swimlane — pans the swimlane window
  // to include it in the SAME update, THEN sets the shared selection. Panning
  // atomically is what prevents the flicker: the swimlane resolves selectedEventId
  // against the window on the same render, so an off-window event never briefly
  // resolves to null and oscillate against a separate pan effect. Refs read the
  // current window/events without making this callback churn.
  const selRefs = useRef({ viewWindow, events: cleanEvents, bounds })
  selRefs.current = { viewWindow, events: cleanEvents, bounds }
  const handleSelect = useCallback((id: string | null) => {
    if (id) {
      const { viewWindow: vw, events: evs, bounds: bd } = selRefs.current
      const evt = evs.find((e) => e.id === id)
      const t = evt ? new Date(evt.timestamp).getTime() : NaN
      if (vw && Number.isFinite(t) && (t < vw.fromMs || t > vw.toMs)) {
        const width = vw.toMs - vw.fromMs
        const now = Date.now()
        let fromMs = t - width / 2
        let toMs = t + width / 2
        if (toMs > now) { toMs = now; fromMs = now - width }
        const lo = bd?.fromMs
        if (lo != null && fromMs < lo) { fromMs = lo; toMs = lo + width }
        setUserWindow({ fromMs, toMs })
      }
    }
    onSelectEvent(id)
  }, [onSelectEvent])

  const focusedRequest = useRef<typeof focusEvent>(undefined)
  const requestedPage = useRef<{ focus: typeof focusEvent; events: TimelineEvent[] } | undefined>(undefined)
  const focusFound = Boolean(focusEvent && cleanEvents.some((event) => event.id === focusEvent.id))
  useEffect(() => {
    if (!focusEvent || focusedRequest.current === focusEvent || isLoading) return
    if (focusFound) {
      handleSelect(focusEvent.id)
      focusedRequest.current = focusEvent
    } else if (truncated && onLoadOlder && !loadingOlder && !olderError && !error) {
      // Strict Mode can replay this effect before the loading prop updates.
      if (requestedPage.current?.focus === focusEvent && requestedPage.current.events === events) return
      requestedPage.current = { focus: focusEvent, events }
      onLoadOlder()
    }
  }, [focusEvent, focusFound, events, isLoading, truncated, onLoadOlder, loadingOlder, olderError, error, handleSelect])

  if (isLoading) {
    return (
      <div className="flex items-center justify-center h-full text-theme-text-tertiary">
        <RefreshCw className="w-5 h-5 animate-spin mr-2" />
        Loading events…
      </div>
    )
  }

  if (error && events.length === 0) {
    return (
      <div className="p-4">
        <AlertBanner variant="error" title="Couldn't load this workload's history" message={error.message}>
          {onRetry && (
            <button
              type="button"
              onClick={onRetry}
              className="mt-2 rounded border border-theme-border bg-theme-surface px-2 py-1 text-xs text-theme-text-primary transition-colors hover:bg-theme-hover"
            >
              Try again
            </button>
          )}
        </AlertBanner>
      </div>
    )
  }

  // With events listed, the dated start of the held history is a divider in
  // the list (shown only when something older is listed), not a note on top.
  const listing = cleanEvents.length > 0
  const historyBoundary = listing ? workloadHistoryBoundary(historyCoverage) : null
  const notes = workloadHistoryNotes(historyCoverage, historyGaps, { boundaryInList: listing })
  const historySince = historyBoundary ? undefined : historyCoverage?.complete_since
  const historyDetails = (
    <ul className="space-y-1">
      {incomplete && <li>Some past runs or related resources may be missing.</li>}
      {notes.map((note, index) => <li key={note} title={index === 0 && historySince ? new Date(historySince).toLocaleString() : undefined}>{note}</li>)}
      {truncated && (
        <li>
          Older history exists.{' '}
          {olderError && <span className="text-[var(--color-error)]" title={olderError.message}>Couldn't load older events. </span>}
          {onLoadOlder && (
            <button
              type="button"
              onClick={onLoadOlder}
              disabled={loadingOlder}
              className="underline decoration-theme-border underline-offset-2 hover:text-theme-text-primary disabled:opacity-60"
            >
              {loadingOlder ? 'Loading…' : olderError ? 'Try again' : 'Load older'}
            </button>
          )}
        </li>
      )}
    </ul>
  )

  return (
    <div className="h-full flex flex-col overflow-hidden">
      {focusEvent && !focusFound && (
        <div className="shrink-0 border-b border-theme-border px-4 py-2 text-xs text-theme-text-secondary" role="status">
          {olderError || error
            ? "Couldn't find the reported error because some history couldn't be loaded."
            : truncated && onLoadOlder
              ? 'Finding the reported error in older history…'
              : 'The reported error is not available in the retained timeline history.'}
        </div>
      )}
      {error && (
        <div className="shrink-0 flex flex-wrap items-center gap-x-2 border-b border-theme-border bg-theme-base px-4 py-1.5 text-xs" role="alert">
          <span className="text-[var(--color-error)]" title={error.message}>
            Couldn't load this workload's history. Showing only what loaded.
          </span>
          {onRetry && (
            <button
              type="button"
              onClick={onRetry}
              className="underline decoration-theme-border underline-offset-2 text-theme-text-secondary hover:text-theme-text-primary"
            >
              Try again
            </button>
          )}
        </div>
      )}
      {scoped && (
        <div className="shrink-0 border-b border-theme-border bg-theme-surface px-4 py-3 text-sm leading-relaxed text-theme-text-secondary" role="note">
          {scopeText}
        </div>
      )}
      {cleanEvents.length === 0 ? (
        <div className="min-h-0 flex-1 overflow-auto p-4">
          <EmptyState
            icon={Activity}
            className="max-w-2xl"
            headline="No recorded activity"
            body={
              <div className="space-y-4 text-sm leading-relaxed">
                <p>{events.length > 0
                  ? 'The recorded events have no usable timestamps to display.'
                  : 'No changes were found in the history Radar holds for this resource.'}</p>
                {(truncated || incomplete || notes.length > 0) && (
                  <div className="space-y-1 border-t border-theme-border pt-3 text-left text-xs leading-relaxed text-theme-text-tertiary" role="note">
                    {historyDetails}
                  </div>
                )}
              </div>
            }
          />
        </div>
      ) : (
        <>
          {(truncated || incomplete || notes.length > 0) && (
            <div className="shrink-0 space-y-2 border-b border-theme-border bg-theme-base px-4 py-3 text-sm leading-relaxed text-theme-text-secondary" role="note">
              {historyDetails}
            </div>
          )}
          {/* Swimlane — the shared TimelineSwimlanes widget (kind chips, top axis with
              ticks + Now line, event clustering), flat + compact for a single subject.
              Its drawer is suppressed (compact); the list below is the detail surface. */}
          <div className="shrink-0 border-b border-theme-border">
            <TimelineSwimlanes
              events={cleanEvents}
              grouping="flat"
              compact
              topology={topology}
              onResourceClick={onResourceClick}
              viewWindow={viewWindow ?? undefined}
              bounds={bounds ?? undefined}
              nowMs={now}
              isLive={userWindow == null}
              onViewWindowChange={(w) => {
                const now = Date.now()
                const MIN = 15 * 60_000
                let { fromMs, toMs } = w
                // Floor zoom-in at ~15 min: a tiny empty sub-window strands the user
                // (the "move the strip above" hint has no strip here).
                if (toMs - fromMs < MIN) {
                  const c = (fromMs + toMs) / 2
                  fromMs = c - MIN / 2
                  toMs = c + MIN / 2
                }
                // Never pan/zoom past now: shift the window back so its right edge is
                // at most the present (there's nothing in the future to show).
                if (toMs > now) {
                  const width = toMs - fromMs
                  toMs = now
                  fromMs = now - width
                }
                setUserWindow({ fromMs, toMs })
              }}
              selectedEventId={selectedEventId}
              onSelectedEventChange={handleSelect}
            />
          </div>

          {/* Event list — the shared TimelineList: same event icons/colors as the
              swimlane, kind badge + resource link, namespace, message, and inline diff,
              all shown directly. compact drops its toolbar (the swimlane above owns the
              window). */}
          <div className="min-h-0 flex-1">
            <TimelineList
              compact
              events={cleanEvents}
              historyBoundary={historyBoundary ?? undefined}
              gitopsManager={gitopsManager}
              isLoading={false}
              onResourceClick={onResourceClick}
              selectedEventId={selectedEventId}
              onSelectEvent={handleSelect}
            />
          </div>
        </>
      )}
    </div>
  )
}

// ============================================================================
// INFO TAB — full-page workload triage overview
// ============================================================================

function InfoTab({
  active,
  resource,
  selectedResource,
  relationships,
  trackedBy,
  certificateInfo,
  certificateSigningRequest,
  sveltos,
  secretValuesWithheld,
  hpaDiagnosis,
  scalerDiagnostics,
  workloadPods,
  workloadPodsLoading,
  workloadPodsError,
  workloadSource,
  servingResources,
  renderServicePortAction,
  renderServicePortPanel,
  isLoading,
  error,
  onNavigate,
  onCopy,
  copied,
  onSaveSecretValue,
  isSavingSecret,
  onOpenLogs,
  onSwitchToTimeline,
  onSwitchToLogs,
  onSwitchToTopology,
  onSwitchToMetrics,
  onSwitchToConfig,
  podView,
  rendererOverrides,
  resolvedEnvFrom,
  events,
  eventsLoading,
  updates,
  eventsError,
  updatesError,
  extraContent,
  introContent,
  leadContent,
  onEvaluateCapacity,
  recentImageSave,
}: {
  active: boolean
  resource: any
  selectedResource: SelectedResource
  relationships?: Relationships
  trackedBy?: string
  certificateInfo?: any
  certificateSigningRequest?: CertificateSigningRequestDetails
  sveltos?: SveltosResourceFacts
  secretValuesWithheld?: SecretValuesWithheld
  hpaDiagnosis?: HPADiagnosis
  scalerDiagnostics?: ScalerDiagnosis[]
  workloadPods?: WorkloadPodInfo[]
  workloadPodsLoading?: boolean
  workloadPodsError?: Error | null
  /** Running code and GitOps deployment source evidence. Omit when the host doesn't fetch it. */
  workloadSource?: WorkloadSourceState
  onEvaluateCapacity?: () => void
  servingResources?: ServingResourceDetail[]
  renderServicePortAction?: (props: ServicePortRenderProps) => ReactNode
  renderServicePortPanel?: (props: ServicePortRenderProps) => ReactNode
  isLoading: boolean
  error?: unknown
  onNavigate?: NavigateToResource
  onCopy: (text: string, key: string) => void
  copied: string | null
  onSaveSecretValue?: (yaml: string) => Promise<void>
  isSavingSecret?: boolean
  onOpenLogs?: (podName: string, containerName: string) => void
  onSwitchToTimeline?: () => void
  onSwitchToLogs?: () => void
  onSwitchToTopology?: () => void
  onSwitchToMetrics?: () => void
  onSwitchToConfig?: () => void
  podView?: 'overview' | 'config'
  rendererOverrides?: RendererOverrides
  resolvedEnvFrom?: ResolvedEnvFrom
  events?: TimelineEvent[]
  eventsLoading?: boolean
  updates?: TimelineEvent[]
  eventsError?: Error | null
  updatesError?: Error | null
  extraContent?: ReactNode
  introContent?: ReactNode
  leadContent?: ReactNode
  recentImageSave?: boolean
}) {
  if (!resource) {
    return <FetchResult loading={isLoading} error={error} className="h-full" />
  }

  const isPodCockpit = selectedResource.kind.toLowerCase() === 'pods' && !selectedResource.group

  if (!isRuntimeWorkloadOverviewKind(selectedResource.kind, selectedResource.group)) {
    return (
      <div className={clsx('h-full overflow-auto', !isPodCockpit && '@container/fs-overview bg-theme-base')}>
        {!isPodCockpit && leadContent && (
          <div className="px-4 pt-4">
            {leadContent}
          </div>
        )}
        {!isPodCockpit && introContent && (
          <div className="px-4 pt-4">
            {introContent}
          </div>
        )}
        <ResourceRendererDispatch
          active={active}
          expanded
          podView={podView}
          podLeadContent={leadContent}
          podIntroContent={introContent}
          onSwitchToConfig={onSwitchToConfig}
          onSwitchToMetrics={onSwitchToMetrics}
          onSwitchToTimeline={onSwitchToTimeline}
          onSwitchToLogs={onSwitchToLogs}
          resource={selectedResource}
          data={resource}
          relationships={relationships}
          trackedBy={trackedBy}
          certificateInfo={certificateInfo}
          certificateSigningRequest={certificateSigningRequest}
          sveltos={sveltos}
          secretValuesWithheld={secretValuesWithheld}
          hpaDiagnosis={hpaDiagnosis}
          scalerDiagnostics={scalerDiagnostics}
          onCopy={onCopy}
          copied={copied}
          onNavigate={onNavigate ? (ref) => onNavigate(refToSelectedResource(ref)) : undefined}
          onSaveSecretValue={onSaveSecretValue}
          isSavingSecret={isSavingSecret}
          showCommonSections={true}
          showMetrics={false}
          onOpenLogs={onOpenLogs}
          rendererOverrides={rendererOverrides}
          resolvedEnvFrom={resolvedEnvFrom}
          events={events}
          eventsLoading={eventsLoading}
          updates={updates}
          eventsError={eventsError}
          updatesError={updatesError}
          sourceSection={workloadSource ? (
            <WorkloadSourceSection
              state={workloadSource}
              variant="section"
              templateImages={extractTemplateImages(resource, selectedResource.kind)}
            />
          ) : undefined}
          eventsHint={onSwitchToTimeline && (
            <button
              onClick={onSwitchToTimeline}
              className="text-xs text-theme-text-tertiary transition-colors hover:text-theme-text-secondary"
            >
              Showing recent events for this resource. Switch to the <span className="underline">Timeline</span> tab for full history and relationships.
            </button>
          )}
          renderSidebar={(sidebarSections) => (
            <div className="mt-4 min-w-0 space-y-4 @[960px]/fs-overview:mt-0 @[960px]/fs-overview:w-[360px] @[1280px]/fs-overview:w-[400px] @[1800px]/fs-overview:w-[440px] @[960px]/fs-overview:shrink-0">
              {sidebarSections}
            </div>
          )}
          mainFooter={extraContent}
        />
      </div>
    )
  }

  return (
    <WorkloadOverviewTab
      resource={resource}
      selectedResource={selectedResource}
      relationships={relationships}
      hpaDiagnosis={hpaDiagnosis}
      scalerDiagnostics={scalerDiagnostics}
      workloadPods={workloadPods}
      workloadPodsLoading={workloadPodsLoading}
      workloadPodsError={workloadPodsError}
      workloadSource={workloadSource}
      servingResources={servingResources}
      renderServicePortAction={renderServicePortAction}
      renderServicePortPanel={renderServicePortPanel}
      onNavigate={onNavigate}
      onSwitchToTimeline={onSwitchToTimeline}
      onSwitchToLogs={onSwitchToLogs}
      onSwitchToTopology={onSwitchToTopology}
      events={events}
      eventsLoading={eventsLoading}
      updates={updates}
      eventsError={eventsError}
      updatesError={updatesError}
      extraContent={extraContent}
      introContent={introContent}
      leadContent={leadContent}
      onEvaluateCapacity={onEvaluateCapacity}
      recentImageSave={recentImageSave}
    />
  )
}

const POD_VISIBLE_LIMIT = 5
const EVENT_VISIBLE_LIMIT = 5
const RELATIONSHIP_GROUP_LIMIT = 5
const RELATIONSHIP_REF_LIMIT = 5
const LOGS_TAB_WITHOUT_PODS_KINDS = new Set([
  'jobs',
  'cronjobs',
  'workflows',
  'cronworkflows',
  'workflowtemplates',
  'clusterworkflowtemplates',
  'scaledjobs',
  'jobsets',
  'rayclusters',
  'clusters',
])
const RUNTIME_WORKLOAD_OVERVIEW_KINDS = new Set(['deployments', 'statefulsets', 'daemonsets', 'jobs', 'cronjobs'])
const ROLLOUT_STATUS_KINDS = new Set(['deployments', 'statefulsets', 'daemonsets', 'rollouts'])
type RuntimeOverviewShape = 'replicated' | 'job' | 'cronjob'

export function supportsLogsWithoutPods(
  normalizedKind: string,
  kind: string,
  group?: string,
  apiVersion?: string,
): boolean {
  if (!LOGS_TAB_WITHOUT_PODS_KINDS.has(normalizedKind)) return false
  if (normalizedKind === 'jobs') return isCoreBatchJob(kind, group)
  if (normalizedKind === 'jobsets') {
    return group === 'jobset.x-k8s.io' && apiVersion === 'jobset.x-k8s.io/v1alpha2'
  }
  // A KubeRay RayCluster's tab reads the Pods it owns now, not recorded ones.
  if (normalizedKind === 'rayclusters') return isKubeRayClusterIdentity(group, apiVersion)
  // A CloudNativePG Cluster's instance Pods are its children, not related
  // Pods, and its logs are resolved server-side from the Cluster itself.
  if (normalizedKind === 'clusters') {
    return group === 'postgresql.cnpg.io' || !!apiVersion?.startsWith('postgresql.cnpg.io/')
  }
  return true
}

function isRuntimeWorkloadOverviewKind(kind: string, group?: string) {
  const normalizedKind = kindToPlural(kind).toLowerCase()
  return RUNTIME_WORKLOAD_OVERVIEW_KINDS.has(normalizedKind) &&
    (normalizedKind !== 'jobs' || isCoreBatchJob(kind, group))
}

function isRolloutStatusKind(kind: string) {
  return ROLLOUT_STATUS_KINDS.has(kindToPlural(kind).toLowerCase())
}

function runtimeOverviewShape(kind: string): RuntimeOverviewShape {
  const k = kindToPlural(kind).toLowerCase()
  if (k === 'jobs') return 'job'
  if (k === 'cronjobs') return 'cronjob'
  return 'replicated'
}

function WorkloadOverviewTab({
  resource,
  selectedResource,
  relationships,
  hpaDiagnosis,
  scalerDiagnostics,
  workloadPods,
  workloadPodsLoading,
  workloadPodsError,
  workloadSource,
  servingResources,
  renderServicePortAction,
  renderServicePortPanel,
  onNavigate,
  onSwitchToTimeline,
  onSwitchToLogs,
  onSwitchToTopology,
  events = [],
  updates = [],
  eventsLoading,
  eventsError,
  updatesError,
  extraContent,
  introContent,
  leadContent,
  onEvaluateCapacity,
  recentImageSave,
}: {
  resource: any
  selectedResource: SelectedResource
  relationships?: Relationships
  hpaDiagnosis?: HPADiagnosis
  scalerDiagnostics?: ScalerDiagnosis[]
  workloadPods?: WorkloadPodInfo[]
  workloadPodsLoading?: boolean
  workloadPodsError?: Error | null
  /** Running code and GitOps deployment source evidence. Omit when the host doesn't fetch it. */
  workloadSource?: WorkloadSourceState
  onEvaluateCapacity?: () => void
  servingResources?: ServingResourceDetail[]
  renderServicePortAction?: (props: ServicePortRenderProps) => ReactNode
  renderServicePortPanel?: (props: ServicePortRenderProps) => ReactNode
  onNavigate?: NavigateToResource
  onSwitchToTimeline?: () => void
  onSwitchToLogs?: () => void
  onSwitchToTopology?: () => void
  events?: TimelineEvent[]
  updates?: TimelineEvent[]
  eventsLoading?: boolean
  eventsError?: Error | null
  updatesError?: Error | null
  extraContent?: ReactNode
  introContent?: ReactNode
  leadContent?: ReactNode
  recentImageSave?: boolean
}) {
  const apiKind = kindToPluralWithGroup(selectedResource.kind, selectedResource.group ?? '')
  const resourceKind = resource?.kind || displayKindName(apiKind, resource?.kind)
  const readiness = getReadinessSummary(resource, apiKind)
  const podSummary = getPodSummary(workloadPods, relationships, apiKind)
  const scaling = getScalingSummary(resource, apiKind, relationships, scalerDiagnostics, hpaDiagnosis)
  const controlSurface = runtimeControlSurface(apiKind)
  const overviewShape = runtimeOverviewShape(apiKind)
  const summaryMetrics = buildSummaryMetrics(resource, apiKind, resourceKind, readiness, podSummary, scaling)
  const relationshipGroups = buildRelationshipGroups(relationships)
  const servingRelationshipGroups = buildServingRelationshipGroups(relationships)
  const dependencyRelationshipGroups = buildDependencyRelationshipGroups(relationships)
  const observationGroups = dependencyRelationshipGroups.filter((group) => group.label === 'Monitored By' || group.label === 'Staged Policies')
  const showServingPath = servingRelationshipGroups.length > 0 && overviewShape !== 'job' && overviewShape !== 'cronjob'
  const secondaryRelationshipGroups = showServingPath ? dependencyRelationshipGroups : relationshipGroups
  const relationshipCardTitle =
    overviewShape === 'job' || overviewShape === 'cronjob'
      ? 'Related resources'
      : showServingPath
        ? 'Dependencies'
        : 'Related resources'

  if (overviewShape === 'replicated') {
    const state = getReplicatedWorkloadState(resource, apiKind, workloadPods)
    const serviceAccountName = getPodTemplateSpec(resource, apiKind)?.serviceAccountName || 'default'
    const servingCard = showServingPath ? (
      <ServingConfigurationCard
        groups={servingRelationshipGroups}
        details={servingResources}
        renderPortAction={renderServicePortAction}
        renderPortPanel={renderServicePortPanel}
        onNavigate={onNavigate}
        onSwitchToTopology={onSwitchToTopology}
      />
    ) : null
    const runtimeCard = (
      <RuntimeCard
        resource={resource}
        apiKind={apiKind}
        state={state}
        readiness={readiness}
        scaling={scaling}
        namespace={selectedResource.namespace}
        workloadPods={workloadPods}
        workloadPodsLoading={workloadPodsLoading}
        workloadPodsError={workloadPodsError}
        workloadSource={workloadSource}
        relationshipPods={relationships?.pods}
        scalerDiagnostics={scalerDiagnostics}
        hpaDiagnosis={hpaDiagnosis}
        relationships={relationships}
        onNavigate={onNavigate}
        onSwitchToLogs={onSwitchToLogs}
      />
    )
    return (
      <div className="@container/workload-ov h-full overflow-auto bg-theme-sheet-expanded">
        <div className="space-y-4 p-4">
          {leadContent}
          {introContent}

          <WorkloadStatusStrip
            state={state}
            readiness={readiness}
            podSummary={podSummary}
            servingSummary={showServingPath ? buildServingStripSummary(servingRelationshipGroups, servingResources) : undefined}
            recentImageSave={recentImageSave}
          />

          {onEvaluateCapacity && (
            <div>
              <button
                type="button"
                onClick={onEvaluateCapacity}
                className="text-xs font-medium text-accent-text hover:underline"
              >
                Evaluate pending pods against Karpenter NodePools →
              </button>
            </div>
          )}

          {/* Outer grid keys off the resource pane width; the inner grid keys off
              the left column's own width so a docked side panel can never crush
              RuntimeCard while a wide viewport stays active. */}
          <div className="grid grid-cols-1 items-start gap-4 @[900px]/workload-ov:grid-cols-[minmax(0,1fr)_340px] @[1200px]/workload-ov:grid-cols-[minmax(0,1fr)_360px] @[1440px]/workload-ov:grid-cols-[minmax(0,1fr)_400px]">
            <div className="@container/workload-main min-w-0 space-y-4">
              <div className="grid grid-cols-1 items-start gap-4 @[760px]/workload-main:grid-cols-[minmax(0,1fr)_minmax(280px,340px)] @[960px]/workload-main:grid-cols-[minmax(0,1fr)_minmax(320px,420px)]">
                <div className="min-w-0 space-y-4">
                  {runtimeCard}
                  {servingCard}
                </div>
                <div className="min-w-0 space-y-4">
                  <ConfigurationInputsCard
                    serviceAccountName={serviceAccountName}
                    namespace={selectedResource.namespace}
                    relationships={relationships}
                    onNavigate={onNavigate}
                    onSwitchToTopology={onSwitchToTopology}
                  />
                  {observationGroups.length > 0 && (
                    <ServingDependenciesCard
                      title="Related resources"
                      groups={observationGroups}
                      onNavigate={onNavigate}
                      onSwitchToTopology={onSwitchToTopology}
                    />
                  )}
                  {extraContent}
                </div>
              </div>
            </div>

            <div className="min-w-0 space-y-4">
              <ExternalLinksSection data={resource} variant="card" />
              <ActivityCard
                events={events}
                updates={updates}
                loading={eventsLoading}
                eventsError={eventsError}
                updatesError={updatesError}
                onSwitchToTimeline={onSwitchToTimeline}
              />
            </div>
          </div>
        </div>
      </div>
    )
  }

  return (
    <div className="@container/workload-ov h-full overflow-auto bg-theme-sheet-expanded">
      <div className="space-y-4 p-4">
        {leadContent}
        {introContent}

        <div className="grid grid-cols-1 gap-3 @[520px]/workload-ov:grid-cols-2 @[1040px]/workload-ov:grid-cols-4">
          {summaryMetrics.map((metric) => (
            <SummaryMetric key={metric.label} {...metric} />
          ))}
        </div>

        {showServingPath && (
          <ServingConfigurationCard
            groups={servingRelationshipGroups}
            details={servingResources}
            renderPortAction={renderServicePortAction}
            renderPortPanel={renderServicePortPanel}
            onNavigate={onNavigate}
            onSwitchToTopology={onSwitchToTopology}
          />
        )}

        <div className="grid grid-cols-1 items-start gap-4 @[900px]/workload-ov:grid-cols-[minmax(0,1fr)_340px] @[1200px]/workload-ov:grid-cols-[minmax(0,1fr)_360px] @[1440px]/workload-ov:grid-cols-[minmax(0,1fr)_400px]">
          <div className="@container/workload-main min-w-0 space-y-4">
            <CurrentStateCard resource={resource} apiKind={apiKind} readiness={readiness} workloadSource={workloadSource} />
            <div className="grid grid-cols-1 items-start gap-4 @[680px]/workload-main:grid-cols-2">
              {overviewShape === 'cronjob' ? (
                <CronJobRunsCard
                  resource={resource}
                  namespace={selectedResource.namespace}
                  onNavigate={onNavigate}
                  onSwitchToTopology={onSwitchToTopology}
                />
              ) : (
                <PodsAttentionCard
                  namespace={selectedResource.namespace}
                  emptyText={overviewShape === 'job' ? 'No Pods are currently retained for this Job.' : undefined}
                  workloadPods={workloadPods}
                  workloadPodsLoading={workloadPodsLoading}
                  workloadPodsError={workloadPodsError}
                  relationshipPods={relationships?.pods}
                  onNavigate={onNavigate}
                  onSwitchToLogs={onSwitchToLogs}
                />
              )}
              <ScalingCard
                title={controlSurface.cardTitle}
                icon={controlSurface.icon}
                scaling={scaling}
                scalerDiagnostics={scalerDiagnostics}
                hpaDiagnosis={hpaDiagnosis}
                relationships={relationships}
                onNavigate={onNavigate}
              />
            </div>
            {secondaryRelationshipGroups.length > 0 ? (
              <ServingDependenciesCard
                title={relationshipCardTitle}
                relationships={relationships}
                groups={secondaryRelationshipGroups}
                onNavigate={onNavigate}
                onSwitchToTopology={onSwitchToTopology}
              />
            ) : null}
            {extraContent && (
              <div className="grid grid-cols-1 items-start gap-4 @[680px]/workload-main:grid-cols-2">
                {extraContent}
              </div>
            )}
          </div>

          <div className="min-w-0 space-y-4">
            <ExternalLinksSection data={resource} variant="card" />
            <ActivityCard
              events={events}
              updates={updates}
              loading={eventsLoading}
              eventsError={eventsError}
              updatesError={updatesError}
              onSwitchToTimeline={onSwitchToTimeline}
            />
          </div>
        </div>

      </div>
    </div>
  )
}

function OverviewCard({
  title,
  icon: Icon,
  action,
  children,
}: {
  title: string
  icon: ComponentType<{ className?: string }>
  action?: ReactNode
  children: ReactNode
}) {
  return (
    <section className="@container/overview-card min-w-0 rounded-lg border border-theme-border bg-theme-surface p-4 shadow-theme-sm">
      <div className="mb-3 flex min-w-0 items-center justify-between gap-3">
        <div className="flex min-w-0 items-center gap-2">
          <Icon className="h-4 w-4 shrink-0 text-theme-text-secondary" />
          <h2 className="truncate text-[11px] font-semibold uppercase tracking-wide text-theme-text-secondary">{title}</h2>
        </div>
        {action}
      </div>
      {children}
    </section>
  )
}

function SummaryMetric({
  label,
  value,
  detail,
  icon: Icon,
  mono,
}: {
  label: string
  value: ReactNode
  detail?: ReactNode
  icon: ComponentType<{ className?: string }>
  mono?: boolean
}) {
  return (
    <section className="min-w-0 rounded-lg border border-theme-border bg-theme-surface p-4 shadow-theme-sm">
      <div className="mb-3 flex items-center gap-2 text-[11px] font-semibold uppercase tracking-wide text-theme-text-secondary">
        <Icon className="h-4 w-4 shrink-0" />
        <span>{label}</span>
      </div>
      <div className={clsx('truncate text-lg font-semibold text-theme-text-primary', mono && 'font-mono')}>{value}</div>
      {detail && <div className="mt-1 truncate text-xs text-theme-text-tertiary">{detail}</div>}
    </section>
  )
}

interface ReplicatedWorkloadState {
  label: string
  detail: string
  badgeClass: string
  level: 'healthy' | 'neutral' | 'degraded' | 'alert' | 'unhealthy' | 'unknown'
  healthy: boolean
  needsAttention: boolean
  rollout: WorkloadRolloutActivity
}

function WorkloadStatusStrip({
  state,
  readiness,
  podSummary,
  servingSummary,
  recentImageSave,
}: {
  state: ReplicatedWorkloadState
  readiness: ReadinessSummary
  podSummary: ReturnType<typeof getPodSummary>
  servingSummary?: string
  recentImageSave?: boolean
}) {
  const servingMode = Boolean(servingSummary)
  const baseStateDetail = servingMode && state.healthy ? 'runtime health' : state.detail
  const stateDetail = recentImageSave
    ? state.rollout.phase === 'idle'
      ? 'Image saved · waiting for controller status'
      : `Image saved · ${baseStateDetail}`
    : baseStateDetail
  const podItem = servingMode && typeof podSummary.total === 'number'
    ? {
        label: 'Pods',
        value: `${podSummary.total}`,
        detail: podSummary.total === 0
          ? 'none running'
          : (podSummary.notReady ?? 0) > 0
            ? `${podSummary.notReady} need attention`
            : 'runtime instances',
      }
    : { label: 'Pods', value: podSummary.label, detail: podSummary.detail }
  const items = [
    { label: 'State', value: <span className={clsx('badge-sm', state.badgeClass)}>{state.label}</span>, detail: stateDetail },
    { label: 'Ready', value: readiness.readyLabel, detail: readiness.detail },
    podItem,
    servingSummary ? { label: 'Exposure', value: servingSummary, detail: 'configured, not probed' } : null,
  ].filter(Boolean) as Array<{ label: string; value: ReactNode; detail?: ReactNode }>

  return (
    <section className="rounded-lg border border-theme-border bg-theme-surface px-4 py-3 shadow-theme-sm">
      <div className="grid grid-cols-1 gap-3 @[480px]/workload-ov:grid-cols-2 @[860px]/workload-ov:grid-cols-4">
        {items.map((item) => (
          <div key={item.label} className="min-w-0">
            <div className="text-[10px] font-semibold uppercase tracking-wide text-theme-text-tertiary">{item.label}</div>
            <div className="mt-1 truncate text-sm font-semibold text-theme-text-primary">{item.value}</div>
            {item.detail ? <div className="mt-0.5 truncate text-xs text-theme-text-tertiary">{item.detail}</div> : null}
          </div>
        ))}
      </div>
    </section>
  )
}

function getReplicatedWorkloadState(resource: any, apiKind: string, workloadPods?: WorkloadPodInfo[]): ReplicatedWorkloadState {
  const { activity: rollout, status } = getWorkloadDisplayStatus(resource, apiKind, workloadPods)
  if (rollout.phase !== 'idle' || rollout.label !== 'Stable') {
    return stateSummary(rollout.label, rollout.detail || '', status.color, status.level, rollout)
  }
  const label = status.level === 'healthy'
    ? 'Healthy'
    : status.level === 'degraded'
      ? 'Degraded'
      : status.level === 'unhealthy'
        ? 'Unhealthy'
        : 'Stable'
  return stateSummary(label, rollout.detail || status.text, status.color, status.level, rollout)
}

function stateSummary(
  label: string,
  detail: string,
  badgeClass: string,
  level: ReplicatedWorkloadState['level'],
  rollout: WorkloadRolloutActivity,
): ReplicatedWorkloadState {
  return {
    label,
    detail,
    badgeClass,
    level,
    healthy: level === 'healthy',
    needsAttention: level === 'degraded' || level === 'alert' || level === 'unhealthy',
    rollout,
  }
}

function buildServingStripSummary(groups: RelationshipGroup[], details?: ServingResourceDetail[]): string {
  const services = groups.find((group) => group.label === 'Services')?.refs ?? []
  const entrypoints = groups.find((group) => group.label === 'Entry points')?.refs ?? []
  const serviceResources = (details ?? [])
    .filter((detail) => services.some((ref) => resourceRefId(ref) === resourceRefId(detail.ref)))
    .map((detail) => detail.resource)
    .filter(Boolean)
  const serviceTypes = new Set(serviceResources.map((service) => service?.spec?.type || 'ClusterIP'))
  if (entrypoints.length > 0) return 'External entrypoint'
  if ([...serviceTypes].some((type) => ['LoadBalancer', 'NodePort', 'ExternalName'].includes(String(type)))) return 'External service'
  if (services.length > 0) return 'Internal service'
  return 'None'
}

interface SummaryMetricConfig {
  label: string
  value: ReactNode
  detail?: ReactNode
  icon: ComponentType<{ className?: string }>
  mono?: boolean
}

function buildSummaryMetrics(
  resource: any,
  apiKind: string,
  resourceKind: string,
  readiness: ReadinessSummary,
  podSummary: ReturnType<typeof getPodSummary>,
  scaling: ScalingSummary,
): SummaryMetricConfig[] {
  const spec = resource?.spec || {}
  const status = resource?.status || {}
  const k = apiKind.toLowerCase()

  if (k === 'jobs') {
    const duration = formatJobDuration(resource)
    return [
      {
        label: 'State',
        value: <span className={clsx('badge', readiness.healthBadge)}>{readiness.healthLabel}</span>,
        detail: resourceKind,
        icon: readiness.hasIssue ? AlertTriangle : Activity,
      },
      {
        label: 'Progress',
        value: readiness.readyLabel,
        detail: readiness.detail,
        icon: CheckCircle2,
      },
      {
        label: 'Duration',
        value: duration || '-',
        detail: status.startTime ? (status.completionTime ? 'finished run' : 'current run') : 'not started',
        icon: Clock3,
      },
      {
        label: 'Pods',
        value: podSummary.label,
        detail: podSummary.detail,
        icon: Boxes,
      },
    ]
  }

  if (k === 'cronjobs') {
    const active = Array.isArray(status.active) ? status.active.length : 0
    return [
      {
        label: 'State',
        value: <span className={clsx('badge', readiness.healthBadge)}>{readiness.healthLabel}</span>,
        detail: spec.suspend ? 'schedule suspended' : active > 0 ? 'run in progress' : 'waiting for next run',
        icon: readiness.hasIssue ? AlertTriangle : Clock3,
      },
      {
        label: 'Schedule',
        value: spec.schedule || '-',
        detail: spec.schedule ? cronToHuman(spec.schedule) : 'cron unavailable',
        icon: Clock3,
        mono: Boolean(spec.schedule),
      },
      {
        label: 'Latest run',
        value: status.lastScheduleTime ? formatRelativeAgeTime(status.lastScheduleTime) : 'Never',
        detail: status.lastSuccessfulTime ? `last success ${formatRelativeAgeTime(status.lastSuccessfulTime)}` : 'no successful run recorded',
        icon: Activity,
      },
      {
        label: 'Active jobs',
        value: active,
        detail: active > 0 ? 'currently running' : 'none running',
        icon: Boxes,
      },
    ]
  }

  const control = runtimeControlSurface(apiKind)
  return [
    {
      label: 'State',
      value: <span className={clsx('badge', readiness.healthBadge)}>{readiness.healthLabel}</span>,
      detail: resourceKind,
      icon: readiness.hasIssue ? AlertTriangle : CheckCircle2,
    },
    {
      label: 'Readiness',
      value: readiness.readyLabel,
      detail: readiness.detail,
      icon: Server,
    },
    {
      label: 'Pods',
      value: podSummary.label,
      detail: podSummary.detail,
      icon: Boxes,
    },
    {
      label: control.metricLabel,
      value: scaling.label,
      detail: scaling.detail,
      icon: control.icon,
    },
  ]
}

interface ReadinessSummary {
  readyLabel: string
  detail: string
  healthLabel: string
  healthBadge: string
  hasIssue: boolean
  stats: Array<{ label: string; value: ReactNode; tone?: 'default' | 'good' | 'warn' }>
}

function getReadinessSummary(resource: any, apiKind: string): ReadinessSummary {
  const status = resource?.status || {}
  const spec = resource?.spec || {}
  const k = apiKind.toLowerCase()

  if (k === 'daemonsets') {
    const desired = status.desiredNumberScheduled ?? 0
    const ready = status.numberReady ?? 0
    const updated = status.updatedNumberScheduled ?? 0
    const available = status.numberAvailable ?? ready
    const unavailable = status.numberUnavailable ?? Math.max(0, desired - available)
    const noTargets = desired === 0
    const healthy = !noTargets && ready >= desired && unavailable === 0
    return {
      readyLabel: `${Math.min(ready, desired)}/${desired}`,
      detail: `${updated}/${desired} up-to-date`,
      healthLabel: noTargets ? 'No targets' : healthy ? 'Healthy' : 'Degraded',
      healthBadge: noTargets ? 'bg-theme-elevated text-theme-text-secondary' : healthy ? 'status-healthy' : 'status-degraded',
      hasIssue: !healthy && !noTargets,
      stats: [
        { label: 'Desired', value: desired },
        { label: 'Ready', value: Math.min(ready, desired), tone: ready >= desired ? 'good' : 'warn' },
        { label: 'Available', value: available },
        { label: 'Unavailable', value: unavailable, tone: unavailable > 0 ? 'warn' : 'default' },
      ],
    }
  }

  if (k === 'jobs') {
    const desired = spec.completions ?? 1
    const succeeded = status.succeeded ?? 0
    const active = status.active ?? 0
    const failed = status.failed ?? 0
    const phase = jobPhase(resource)
    const complete = phase === 'Complete'
    return {
      readyLabel: `${succeeded}/${desired}`,
      detail: complete
        ? 'completed successfully'
        : phase === 'Failed'
          ? jobConditionMessage(resource) || `${failed} failed`
          : phase === 'Scheduling blocked'
            ? jobConditionMessage(resource) || 'scheduling blocked'
            : active > 0
              ? `${active} active`
              : 'waiting for pods',
      healthLabel: phase,
      healthBadge: phase === 'Failed'
        ? 'status-unhealthy'
        : phase === 'Pending' || phase === 'Scheduling blocked'
          ? 'status-degraded'
          : complete
            ? 'status-healthy'
            : 'status-neutral',
      hasIssue: phase === 'Failed' || phase === 'Scheduling blocked',
      stats: [
        { label: 'Completions', value: `${succeeded}/${desired}`, tone: complete ? 'good' : 'default' },
        { label: 'Active', value: active },
        { label: 'Failed attempts', value: failed, tone: phase === 'Failed' ? 'warn' : 'default' },
        { label: 'Parallelism', value: spec.parallelism ?? '-' },
      ],
    }
  }

  if (k === 'cronjobs') {
    const active = Array.isArray(status.active) ? status.active.length : 0
    const suspended = !!spec.suspend
    const lastSchedule = status.lastScheduleTime ? Date.parse(status.lastScheduleTime) : 0
    const lastSuccess = status.lastSuccessfulTime ? Date.parse(status.lastSuccessfulTime) : 0
    const missingRecentSuccess = !suspended && active === 0 && lastSchedule > 0 && lastSchedule > lastSuccess
    return {
      readyLabel: active > 0 ? `${active} active` : 'Idle',
      detail: spec.schedule ? `schedule ${spec.schedule}` : 'scheduled job',
      healthLabel: missingRecentSuccess ? 'No recent success' : suspended ? 'Suspended' : active > 0 ? 'Active' : 'Scheduled',
      healthBadge: missingRecentSuccess ? 'status-degraded' : suspended ? 'status-neutral' : active > 0 ? 'status-neutral' : 'status-healthy',
      hasIssue: missingRecentSuccess,
      stats: [
        { label: 'Schedule', value: spec.schedule || '-' },
        { label: 'Active jobs', value: active, tone: active > 0 ? 'warn' : 'default' },
        { label: 'Suspend', value: suspended ? 'Yes' : 'No', tone: suspended ? 'warn' : 'default' },
        { label: 'Last schedule', value: status.lastScheduleTime ? formatRelativeAgeTime(status.lastScheduleTime) : '-' },
        { label: 'Last success', value: status.lastSuccessfulTime ? formatRelativeAgeTime(status.lastSuccessfulTime) : '-' },
      ],
    }
  }

  const desired = spec.replicas ?? 1
  const current = status.replicas ?? desired
  const ready = status.readyReplicas ?? 0
  const targetReady = Math.min(ready, desired)
  const updated = status.updatedReplicas ?? 0
  const available = status.availableReplicas ?? ready
  const unavailable = status.unavailableReplicas ?? Math.max(0, desired - available)
  const scaledToZero = desired === 0
  const healthy = !scaledToZero && ready >= desired && unavailable === 0
  return {
    readyLabel: `${targetReady}/${desired}`,
    detail: `${updated}/${desired} updated · ${available} available`,
    healthLabel: scaledToZero ? 'Scaled to zero' : healthy ? 'Healthy' : 'Degraded',
    healthBadge: scaledToZero ? 'bg-theme-elevated text-theme-text-secondary' : healthy ? 'status-healthy' : 'status-degraded',
    hasIssue: !healthy && !scaledToZero,
    stats: [
      { label: 'Desired', value: desired },
      { label: 'Current', value: current },
      { label: 'Ready', value: targetReady, tone: ready >= desired ? 'good' : 'warn' },
      { label: 'Updated', value: updated },
      { label: 'Available', value: available },
      { label: 'Unavailable', value: unavailable, tone: unavailable > 0 ? 'warn' : 'default' },
    ],
  }
}

function getPodSummary(workloadPods: WorkloadPodInfo[] | undefined, relationships: Relationships | undefined, apiKind?: string) {
  const k = apiKind?.toLowerCase()
  if (workloadPods) {
    const ready = workloadPods.filter((pod) => pod.ready).length
    const total = workloadPods.length
    const notReady = total - ready
    return {
      label: `${ready}/${total}`,
      detail: total === 0 ? (k === 'jobs' ? 'no pods retained' : 'no pods found') : notReady === 0 ? 'all ready' : `${notReady} need attention`,
      ready,
      total,
      notReady,
    }
  }
  const count = relationships?.pods?.length ?? 0
  return {
    label: count ? String(count) : '-',
    detail: count ? 'status unavailable' : k === 'jobs' ? 'no pods retained' : 'no pod refs',
    ready: undefined,
    total: count || undefined,
    notReady: undefined,
  }
}

interface ScalingSummary {
  label: string
  detail: string
  stats: Array<{ label: string; value: ReactNode; tone?: 'default' | 'good' | 'warn' }>
}

function runtimeControlSurface(apiKind: string): { metricLabel: string; cardTitle: string; icon: ComponentType<{ className?: string }> } {
  const k = apiKind.toLowerCase()
  if (k === 'cronjobs') return { metricLabel: 'Schedule', cardTitle: 'Schedule', icon: Clock3 }
  if (k === 'jobs') return { metricLabel: 'Execution', cardTitle: 'Execution', icon: Activity }
  return { metricLabel: 'Scaling', cardTitle: 'Scaling', icon: Scale }
}

function getScalingSummary(
  resource: any,
  apiKind: string,
  relationships: Relationships | undefined,
  scalerDiagnostics: ScalerDiagnosis[] | undefined,
  hpaDiagnosis: HPADiagnosis | undefined,
): ScalingSummary {
  const spec = resource?.spec || {}
  const status = resource?.status || {}
  const k = apiKind.toLowerCase()
  const scalers = relationships?.scalers ?? []
  const primaryDiagnosis = scalerDiagnostics?.find((entry) => entry.diagnosis)?.diagnosis ?? hpaDiagnosis

  if (k === 'daemonsets') {
    return {
      label: 'Node scheduled',
      detail: `${status.desiredNumberScheduled ?? 0} desired nodes`,
      stats: [
        { label: 'Controller', value: 'DaemonSet' },
        { label: 'Desired nodes', value: status.desiredNumberScheduled ?? '-' },
        { label: 'Misscheduled', value: status.numberMisscheduled ?? 0, tone: (status.numberMisscheduled ?? 0) > 0 ? 'warn' : 'default' },
      ],
    }
  }

  if (k === 'jobs') {
    const phase = jobPhase(resource)
    return {
      label: phase,
      detail: '',
      stats: [
        { label: 'Started', value: status.startTime ? formatRelativeAgeTime(status.startTime) : '-' },
        { label: 'Finished', value: status.completionTime ? formatRelativeAgeTime(status.completionTime) : phase === 'Running' ? 'Running' : '-' },
        { label: 'Parallelism', value: spec.parallelism ?? 1 },
        { label: 'Completions', value: spec.completions ?? 1 },
        { label: 'Completion mode', value: spec.completionMode ?? 'NonIndexed' },
        { label: 'Backoff limit', value: formatJobBackoffLimit(spec) },
        { label: 'TTL after finish', value: spec.ttlSecondsAfterFinished != null ? `${spec.ttlSecondsAfterFinished}s` : 'None' },
      ],
    }
  }

  if (k === 'cronjobs') {
    return {
      label: spec.suspend ? 'Suspended' : 'Scheduled',
      detail: '',
      stats: [
        { label: 'Schedule', value: spec.schedule ?? '-' },
        { label: 'Human', value: spec.schedule ? cronToHuman(spec.schedule) : '-' },
        { label: 'Concurrency', value: spec.concurrencyPolicy ?? 'Allow' },
        { label: 'Starting deadline', value: spec.startingDeadlineSeconds ? `${spec.startingDeadlineSeconds}s` : 'None' },
        { label: 'Success history', value: spec.successfulJobsHistoryLimit ?? 3 },
        { label: 'Failed history', value: spec.failedJobsHistoryLimit ?? 1 },
        { label: 'Suspend', value: spec.suspend ? 'Yes' : 'No', tone: spec.suspend ? 'warn' : 'default' },
      ],
    }
  }

  if (scalers.length > 0 || primaryDiagnosis) {
    return {
      label: scalers.length > 0 ? `${scalers.length} controller${scalers.length === 1 ? '' : 's'}` : hpaStateLabel(primaryDiagnosis!.state),
      detail: primaryDiagnosis ? hpaStateLabel(primaryDiagnosis.state) : 'replicas controlled externally',
      stats: [
        { label: 'Desired', value: primaryDiagnosis?.bounds?.desired ?? spec.replicas ?? '-' },
        { label: 'Current', value: primaryDiagnosis?.bounds?.current ?? status.replicas ?? '-' },
        { label: 'Min', value: primaryDiagnosis?.bounds?.min ?? '-' },
        { label: 'Max', value: primaryDiagnosis?.bounds?.max ?? '-' },
      ],
    }
  }

  return {
    label: spec.replicas !== undefined ? pluralize(spec.replicas, 'replica') : 'Manual',
    detail: 'replicas from workload spec',
    stats: [
      { label: 'Desired', value: spec.replicas ?? '-' },
      { label: 'Current', value: status.replicas ?? '-' },
      { label: 'Strategy', value: spec.strategy?.type || spec.updateStrategy?.type || '-' },
    ],
  }
}

function CurrentStateCard({ resource, apiKind, readiness, workloadSource }: { resource: any; apiKind: string; readiness: ReadinessSummary; workloadSource?: WorkloadSourceState }) {
  const metadata = resource?.metadata || {}
  const templateSpec = getPodTemplateSpec(resource, apiKind)
  const containers = templateSpec?.containers ?? []
  const images = containers.filter((container: any) => container?.name && container?.image)
  const k = apiKind.toLowerCase()
  const title = k === 'jobs' ? 'Execution state' : k === 'cronjobs' ? 'Schedule state' : 'Current state'
  const generation = metadata.generation
  const observedGeneration = resource?.status?.observedGeneration
  const controllerBehind =
    typeof generation === 'number' &&
    typeof observedGeneration === 'number' &&
    observedGeneration < generation

  return (
    <OverviewCard title={title} icon={k === 'jobs' ? Activity : k === 'cronjobs' ? Clock3 : Server}>
      <div className="grid grid-cols-1 gap-x-8 gap-y-3 @[420px]/overview-card:grid-cols-2 @[640px]/overview-card:grid-cols-3">
        {readiness.stats.map((stat) => (
          <OverviewStat key={String(stat.label)} label={stat.label} value={stat.value} tone={stat.tone} />
        ))}
        {controllerBehind && (
          <>
            <OverviewStat label="Spec generation" value={generation} tone="warn" />
            <OverviewStat label="Controller seen" value={observedGeneration} tone="warn" />
          </>
        )}
        <OverviewStat label="Age" value={metadata.creationTimestamp ? formatAge(metadata.creationTimestamp) : '-'} />
      </div>
      <div className="mt-4 grid grid-cols-1 gap-2 border-t border-theme-border pt-3 text-sm @[480px]/overview-card:grid-cols-2">
        <InlineFact label="Kind" value={displayKindName(apiKind, resource?.kind)} />
        {templateSpec && <InlineFact label="Service account" value={templateSpec.serviceAccountName || 'default'} />}
        {images.length === 1 && <InlineFact label="Image" value={<span className="break-all font-mono text-xs">{images[0].image}</span>} />}
        {images.length > 1 && (
          <InlineFact
            label="Images"
            value={(
              <span className="flex min-w-0 flex-col gap-1">
                {images.map((container: any) => (
                  <span key={container.name} className="min-w-0 break-all font-mono text-xs">
                    <span className="text-theme-text-tertiary">{container.name}:</span> {container.image}
                  </span>
                ))}
              </span>
            )}
          />
        )}
      </div>
      {workloadSource && (
        <div className="mt-3 border-t border-theme-border-subtle pt-3">
          <WorkloadSourceSection
            state={workloadSource}
            variant="inline"
            templateImages={extractTemplateImages(resource, apiKind)}
          />
        </div>
      )}
    </OverviewCard>
  )
}

function getPodTemplateSpec(resource: any, apiKind: string) {
  const spec = resource?.spec || {}
  const k = apiKind.toLowerCase()
  return k === 'cronjobs' || k === 'cronjob'
    ? spec.jobTemplate?.spec?.template?.spec
    : spec.template?.spec
}

function extractTemplateImages(resource: any, apiKind: string): Record<string, string> | undefined {
  const templateSpec = getPodTemplateSpec(resource, apiKind)
  if (!templateSpec) return undefined
  const out: Record<string, string> = {}
  for (const list of [templateSpec.containers, templateSpec.initContainers]) {
    if (!Array.isArray(list)) continue
    for (const c of list) {
      if (typeof c?.name === 'string' && c.name && typeof c?.image === 'string' && c.image.trim()) {
        out[c.name] = c.image.trim()
      }
    }
  }
  return Object.keys(out).length > 0 ? out : undefined
}

export function jobPhase(job: any): 'Complete' | 'Failed' | 'Held by Kueue' | 'Suspended' | 'Scheduling blocked' | 'Running' | 'Pending' {
  const status = job?.status || {}
  const spec = job?.spec || {}
  const conditions = Array.isArray(status.conditions) ? status.conditions : []
  if (conditions.some((condition: any) => condition.type === 'Failed' && condition.status === 'True')) return 'Failed'
  if (conditions.some((condition: any) => condition.type === 'Complete' && condition.status === 'True')) return 'Complete'
  if (spec.suspend) return isKueueQueuedJob(job) ? 'Held by Kueue' : 'Suspended'
  if (!isJobTerminatingOrTerminal(job) && conditions.some((condition: any) => condition.type === 'SchedulingBlocked' && condition.status === 'True')) return 'Scheduling blocked'
  if ((status.active ?? 0) > 0) return 'Running'
  return 'Pending'
}

export function jobConditionMessage(job: any, phase: ReturnType<typeof jobPhase> = jobPhase(job)): string {
  const conditions = Array.isArray(job?.status?.conditions) ? job.status.conditions : []
  const targetType = phase === 'Failed'
    ? 'Failed'
    : phase === 'Complete'
      ? 'Complete'
      : phase === 'Scheduling blocked'
        ? 'SchedulingBlocked'
        : null
  const condition = targetType
    ? conditions.find((entry: any) => entry.type === targetType && entry.status === 'True')
    : conditions.find((entry: any) => (entry.type === 'Failed' || entry.type === 'Complete') && entry.status === 'True')
  return condition?.message || condition?.reason || ''
}

function formatJobDuration(job: any): string {
  const startTime = job?.status?.startTime
  if (!startTime) return ''
  const start = Date.parse(startTime)
  const endRaw = job?.status?.completionTime
  const end = endRaw ? Date.parse(endRaw) : Date.now()
  if (Number.isNaN(start) || Number.isNaN(end) || end < start) return ''
  return formatDuration(end - start, true)
}

function OverviewStat({ label, value, tone = 'default' }: { label: string; value: ReactNode; tone?: 'default' | 'good' | 'warn' }) {
  return (
    <div className="min-w-0">
      <div className="text-[10px] font-semibold uppercase tracking-wide text-theme-text-tertiary">{label}</div>
      <div className={clsx(
        'mt-1 truncate text-sm font-semibold',
        tone === 'good' ? 'text-emerald-500' : tone === 'warn' ? 'text-amber-500' : 'text-theme-text-primary',
      )}>
        {value}
      </div>
    </div>
  )
}

function InlineFact({ label, value }: { label: string; value: ReactNode }) {
  return (
    <div className="min-w-0">
      <span className="text-theme-text-tertiary">{label}</span>
      <span className="mx-1 text-theme-text-tertiary">·</span>
      <span className="break-all text-theme-text-primary">{value}</span>
    </div>
  )
}

function RuntimeCard({
  resource,
  apiKind,
  state,
  readiness,
  scaling,
  namespace,
  workloadPods,
  workloadPodsLoading,
  workloadPodsError,
  workloadSource,
  relationshipPods,
  scalerDiagnostics,
  hpaDiagnosis,
  relationships,
  onNavigate,
  onSwitchToLogs,
}: {
  resource: any
  apiKind: string
  state: ReplicatedWorkloadState
  readiness: ReadinessSummary
  scaling: ScalingSummary
  namespace: string
  workloadPods?: WorkloadPodInfo[]
  workloadPodsLoading?: boolean
  workloadPodsError?: Error | null
  /** Running code and GitOps deployment source evidence. Omit when the host doesn't fetch it. */
  workloadSource?: WorkloadSourceState
  relationshipPods?: ResourceRef[]
  scalerDiagnostics?: ScalerDiagnosis[]
  hpaDiagnosis?: HPADiagnosis
  relationships?: Relationships
  onNavigate?: NavigateToResource
  onSwitchToLogs?: () => void
}) {
  const progress = rolloutProgress(resource, apiKind, state)
  const headline = state.rollout.phase !== 'idle'
    ? `${state.label}${state.detail ? ` · ${state.detail}` : ''}`
    : rolloutHeadline(resource, apiKind, readiness, scaling)
  const facts = rolloutFacts(resource, apiKind, scaling, Boolean(progress))
  const scalerRefs = relationships?.scalers ?? []
  const navigateRef = onNavigate ? (ref: ResourceRef) => onNavigate(refToSelectedResource(ref)) : undefined

  return (
    <OverviewCard
      title="Runtime"
      icon={Boxes}
      action={onSwitchToLogs && (
        <button type="button" onClick={onSwitchToLogs} className="inline-flex items-center gap-1 text-xs text-accent-text hover:underline">
          <Terminal className="h-3.5 w-3.5" />
          Logs
        </button>
      )}
    >
      <div className="space-y-4">
        <div className="space-y-3">
          <div className="flex min-w-0 items-center gap-2">
            <span className={clsx('h-2 w-2 shrink-0 rounded-full', rolloutStateDotClass(state.level))} />
            <div className="min-w-0 truncate text-sm font-medium text-theme-text-primary">{headline}</div>
          </div>

          <div className="flex flex-wrap gap-1.5">
            {facts.map((fact) => (
              <RolloutFactChip key={String(fact.label)} label={fact.label} value={fact.value} tone={fact.tone} />
            ))}
          </div>

          {progress && <RolloutProgressBar progress={progress} state={state} />}

          {scalerRefs.length > 0 ? (
            <div className="rounded-md border border-theme-border bg-theme-well px-3 py-2">
              <div className="mb-1 text-xs font-medium text-theme-text-tertiary">Controlled by</div>
              <div className="flex flex-wrap gap-1.5">
                {scalerRefs.slice(0, RELATIONSHIP_REF_LIMIT).map((ref) => (
                  <ResourceRefBadge key={`${ref.kind}/${ref.namespace}/${ref.name}`} resourceRef={ref} onClick={navigateRef} wrapAtSeparator />
                ))}
              </div>
              {scalerDiagnostics?.map((entry) => (
                <div key={`${entry.ref.kind}/${entry.ref.namespace}/${entry.ref.name}`} className="mt-2 text-xs text-theme-text-secondary">
                  {entry.loading ? 'Loading autoscaler diagnosis...' : entry.error ? 'Autoscaler diagnosis unavailable' : entry.diagnosis ? hpaStateLabel(entry.diagnosis.state) : 'Autoscaler status unavailable'}
                  {entry.diagnosis?.summary && <span className="ml-1 text-theme-text-tertiary">{entry.diagnosis.summary}</span>}
                </div>
              ))}
            </div>
          ) : hpaDiagnosis ? (
            <div className="rounded-md border border-theme-border bg-theme-well px-3 py-2 text-xs text-theme-text-secondary">
              {hpaStateLabel(hpaDiagnosis.state)} <span className="text-theme-text-tertiary">{hpaDiagnosis.summary}</span>
            </div>
          ) : null}
        </div>

        {workloadSource && (
          <div className="border-t border-theme-border pt-3">
            <WorkloadSourceSection
              state={workloadSource}
              variant="inline"
              templateImages={extractTemplateImages(resource, apiKind)}
            />
          </div>
        )}

        <div className="border-t border-theme-border pt-3">
          <div className="mb-2 text-xs font-medium text-theme-text-tertiary">Pods</div>
          <PodsListContent
            namespace={namespace}
            workloadPods={workloadPods}
            workloadPodsLoading={workloadPodsLoading}
            workloadPodsError={workloadPodsError}
            relationshipPods={relationshipPods}
            onNavigate={onNavigate}
          />
        </div>
      </div>
    </OverviewCard>
  )
}

function PodsAttentionCard({
  namespace,
  emptyText,
  workloadPods,
  workloadPodsLoading,
  workloadPodsError,
  relationshipPods,
  onNavigate,
  onSwitchToLogs,
}: {
  namespace: string
  emptyText?: string
  workloadPods?: WorkloadPodInfo[]
  workloadPodsLoading?: boolean
  workloadPodsError?: Error | null
  relationshipPods?: ResourceRef[]
  onNavigate?: NavigateToResource
  onSwitchToLogs?: () => void
}) {
  return (
    <OverviewCard
      title="Pods"
      icon={Boxes}
      action={onSwitchToLogs && (
        <button type="button" onClick={onSwitchToLogs} className="inline-flex items-center gap-1 text-xs text-accent-text hover:underline">
          <Terminal className="h-3.5 w-3.5" />
          Logs
        </button>
      )}
    >
      <PodsListContent
        namespace={namespace}
        emptyText={emptyText}
        workloadPods={workloadPods}
        workloadPodsLoading={workloadPodsLoading}
        workloadPodsError={workloadPodsError}
        relationshipPods={relationshipPods}
        onNavigate={onNavigate}
      />
    </OverviewCard>
  )
}

function PodsListContent({
  namespace,
  emptyText,
  workloadPods,
  workloadPodsLoading,
  workloadPodsError,
  relationshipPods,
  onNavigate,
}: {
  namespace: string
  emptyText?: string
  workloadPods?: WorkloadPodInfo[]
  workloadPodsLoading?: boolean
  workloadPodsError?: Error | null
  relationshipPods?: ResourceRef[]
  onNavigate?: NavigateToResource
}) {
  const sortedPods = useMemo(() => naturalSort(workloadPods ?? [], (pod) => pod.name).sort(compareWorkloadPods), [workloadPods])
  const [expandedPods, setExpandedPods] = useState(false)
  const hasPodOverflow = sortedPods.length > POD_VISIBLE_LIMIT
  const visiblePods = sortedPods.slice(0, POD_VISIBLE_LIMIT)
  const overflowPods = sortedPods.slice(POD_VISIBLE_LIMIT)
  const hiddenPodCount = Math.max(0, sortedPods.length - POD_VISIBLE_LIMIT)
  const fallbackPodRefs = relationshipPods ?? []
  const hasFallbackOverflow = fallbackPodRefs.length > POD_VISIBLE_LIMIT
  const fallbackPods = fallbackPodRefs.slice(0, POD_VISIBLE_LIMIT)
  const overflowFallbackPods = fallbackPodRefs.slice(POD_VISIBLE_LIMIT)
  const hiddenFallbackCount = Math.max(0, fallbackPodRefs.length - POD_VISIBLE_LIMIT)

  return (
    <>
      {workloadPodsLoading ? (
        <div className="text-sm text-theme-text-tertiary">Loading pod readiness…</div>
      ) : workloadPodsError ? (
        <div className="rounded-md border border-amber-500/30 bg-amber-500/10 p-3 text-sm text-amber-600 dark:text-amber-300">
          Pod readiness unavailable. Use Logs or Timeline for deeper inspection.
        </div>
      ) : workloadPods ? (
        visiblePods.length > 0 ? (
          <PodListFrame
            expanded={expandedPods}
            hasOverflow={hasPodOverflow}
            overflow={overflowPods.map((pod) => (
              <PodRow
                key={pod.name}
                name={pod.name}
                namespace={namespace}
                ready={pod.ready}
                healthLevel={pod.healthLevel}
                detail={workloadPodDetail(pod)}
                onNavigate={onNavigate}
              />
            ))}
            toggle={(
              <PodListToggle
                expanded={expandedPods}
                hiddenCount={hiddenPodCount}
                label="pods"
                onToggle={() => setExpandedPods((value) => !value)}
              />
            )}
          >
            {visiblePods.map((pod) => (
              <PodRow
                key={pod.name}
                name={pod.name}
                namespace={namespace}
                ready={pod.ready}
                healthLevel={pod.healthLevel}
                detail={workloadPodDetail(pod)}
                onNavigate={onNavigate}
              />
            ))}
          </PodListFrame>
        ) : (
          <div className="text-sm text-theme-text-tertiary">{emptyText || 'No pods currently match this workload.'}</div>
        )
      ) : fallbackPods.length > 0 ? (
        <PodListFrame
          expanded={expandedPods}
          hasOverflow={hasFallbackOverflow}
          overflow={overflowFallbackPods.map((pod) => (
            <PodRow
              key={`${pod.namespace}/${pod.name}`}
              name={pod.name}
              namespace={pod.namespace || namespace}
              ready={null}
              detail="status unavailable"
              onNavigate={onNavigate}
            />
          ))}
          toggle={(
            <PodListToggle
              expanded={expandedPods}
              hiddenCount={hiddenFallbackCount}
              label="pods"
              onToggle={() => setExpandedPods((value) => !value)}
            />
          )}
        >
          {fallbackPods.map((pod) => (
            <PodRow
              key={`${pod.namespace}/${pod.name}`}
              name={pod.name}
              namespace={pod.namespace || namespace}
              ready={null}
              detail="status unavailable"
              onNavigate={onNavigate}
            />
          ))}
        </PodListFrame>
      ) : (
        <div className="text-sm text-theme-text-tertiary">{emptyText || 'No pod relationships found.'}</div>
      )}
    </>
  )
}

function compareWorkloadPods(a: WorkloadPodInfo, b: WorkloadPodInfo): number {
  const severity = podSeverityRank(b) - podSeverityRank(a)
  if (severity !== 0) return severity
  return (b.restartCount ?? 0) - (a.restartCount ?? 0)
}

function podSeverityRank(pod: WorkloadPodInfo): number {
  switch (pod.healthLevel) {
    case 'unhealthy': return 4
    case 'degraded': return 3
    case 'unknown': return 2
    case 'neutral': return pod.ready ? 0 : 1
    case 'healthy': return pod.ready ? 0 : 1
    default: return pod.ready ? 0 : 2
  }
}

function MoreRows({ count, label }: { count: number; label: string }) {
  return <div className="text-xs text-theme-text-tertiary">+{count} more {label} hidden from this overview.</div>
}

type RelationshipGroup = { label: string; refs: ResourceRef[] }

function ServingConfigurationCard({
  groups,
  details = [],
  renderPortAction,
  renderPortPanel,
  onNavigate,
  onSwitchToTopology,
}: {
  groups: RelationshipGroup[]
  details?: ServingResourceDetail[]
  renderPortAction?: (props: ServicePortRenderProps) => ReactNode
  renderPortPanel?: (props: ServicePortRenderProps) => ReactNode
  onNavigate?: NavigateToResource
  onSwitchToTopology?: () => void
}) {
  const services = groups.find((group) => group.label === 'Services')?.refs ?? []
  const entrypoints = groups.find((group) => group.label === 'Entry points')?.refs ?? []
  const detailByRef = new Map(details.map((detail) => [resourceRefId(detail.ref), detail]))
  const serviceDetails = services.map((ref) => detailByRef.get(resourceRefId(ref))).filter(Boolean) as ServingResourceDetail[]
  const entrypointDetails = entrypoints.map((ref) => detailByRef.get(resourceRefId(ref))).filter(Boolean) as ServingResourceDetail[]
  const serviceResources = serviceDetails.map((detail) => detail.resource).filter(Boolean)
  const entrypointResources = entrypointDetails.map((detail) => detail.resource).filter(Boolean)
  const serviceDetailsLoading = serviceDetails.some((detail) => detail.loading)
  const serviceCount = services.length
  const entrypointCount = entrypoints.length
  const serviceTypes = summarizeServiceTypes(serviceResources, serviceCount, serviceDetailsLoading)
  const externalLabels = summarizeExternalLabels(serviceResources, entrypointResources)
  const exposure = summarizeServingExposure(serviceResources, serviceCount, entrypointCount, externalLabels, serviceDetailsLoading)
  const pathDetail =
    entrypointCount > 0 && serviceCount > 0
      ? `${entrypointCount} entry point${entrypointCount === 1 ? '' : 's'} route to ${serviceCount} service${serviceCount === 1 ? '' : 's'}.`
      : entrypointCount > 0
        ? `${entrypointCount} entry point${entrypointCount === 1 ? '' : 's'} detected. Use Topology to inspect the serving graph.`
      : `${serviceCount} service${serviceCount === 1 ? ' targets' : 's target'} this workload without an ingress or route.`
  const navigateRef = onNavigate ? (ref: ResourceRef) => onNavigate(refToSelectedResource(ref)) : undefined

  return (
    <OverviewCard
      title="Serving configuration"
      icon={Network}
      action={onSwitchToTopology && (
        <button type="button" onClick={onSwitchToTopology} className="inline-flex items-center gap-1 text-xs text-accent-text hover:underline">
          <GitBranch className="h-3.5 w-3.5" />
          Topology
        </button>
      )}
    >
      <div className="space-y-3">
        <div className="flex min-w-0 flex-wrap items-center gap-2">
          <span className="text-base font-semibold text-theme-text-primary">{exposure.label}</span>
          <Badge severity={exposure.severity} size="sm">{exposure.badge}</Badge>
          <span className="min-w-0 flex-1 basis-[12rem] text-sm text-theme-text-secondary">{pathDetail}</span>
        </div>
        <div className="grid grid-cols-1 gap-4 @[620px]/overview-card:grid-cols-[minmax(0,1.2fr)_minmax(14rem,0.8fr)]">
          <div className="min-w-0 space-y-3">
            <div className="flex flex-wrap gap-x-6 gap-y-2">
              <OverviewStat label="Service type" value={serviceTypes} />
              <OverviewStat label="Services" value={serviceCount} />
            </div>
            <ServingPortRows
              services={serviceResources}
              loading={serviceDetailsLoading}
              renderPortAction={renderPortAction}
              renderPortPanel={renderPortPanel}
            />
            <ServingRefChips label="Services" refs={services} onNavigate={navigateRef} />
          </div>
          <div className="min-w-0 space-y-3 border-t border-theme-border pt-3 @[620px]/overview-card:border-l @[620px]/overview-card:border-t-0 @[620px]/overview-card:pl-4 @[620px]/overview-card:pt-0">
            <OverviewStat label="Entry points" value={entrypointCount || '-'} />
            <ServingFactChips label="Addresses & hosts" values={externalLabels} empty={entrypointCount > 0 ? 'Route details unavailable.' : 'Internal cluster traffic only.'} />
            {entrypoints.length > 0 && <ServingRefChips label="Entry point resources" refs={entrypoints} onNavigate={navigateRef} />}
          </div>
        </div>
      </div>
    </OverviewCard>
  )
}

function ServingPortRows({
  services,
  loading,
  renderPortAction,
  renderPortPanel,
}: {
  services: any[]
  loading?: boolean
  renderPortAction?: (props: ServicePortRenderProps) => ReactNode
  renderPortPanel?: (props: ServicePortRenderProps) => ReactNode
}) {
  const servicesWithPorts = services.filter((service) => (service?.spec?.ports ?? []).length > 0)
  const visible = servicesWithPorts.slice(0, 2)
  const hidden = Math.max(0, servicesWithPorts.length - visible.length)
  return (
    <div className="min-w-0">
      <div className="mb-1 text-xs font-medium text-theme-text-tertiary">Ports</div>
      {visible.length > 0 ? (
        <div className="space-y-2">
          {visible.map((service) => {
            const serviceName = service?.metadata?.name || 'service'
            return (
              <div key={service?.metadata?.uid || `${service?.metadata?.namespace}/${serviceName}`} className="min-w-0">
                {servicesWithPorts.length > 1 && (
                  <div className="mb-1 font-mono text-[11px] text-theme-text-tertiary">{serviceName}</div>
                )}
                <div className="max-w-2xl">
                  <ServicePortCards service={service} renderPortAction={renderPortAction} renderPortPanel={renderPortPanel} />
                </div>
              </div>
            )
          })}
          {hidden > 0 && <Badge tone="structural" size="sm">+{hidden} services</Badge>}
        </div>
      ) : (
        <div className="text-xs text-theme-text-tertiary">{loading ? 'Loading service ports...' : 'No service ports loaded.'}</div>
      )}
    </div>
  )
}

function ServingRefChips({ label, refs, onNavigate }: { label: string; refs: ResourceRef[]; onNavigate?: (ref: ResourceRef) => void }) {
  const visible = refs.slice(0, RELATIONSHIP_REF_LIMIT)
  const hidden = Math.max(0, refs.length - visible.length)
  return (
    <div className="min-w-0">
      <div className="mb-1 text-xs font-medium text-theme-text-tertiary">{label}</div>
      <div className="flex flex-wrap gap-1.5">
        {visible.map((ref) => (
          <ResourceRefBadge key={`${ref.kind}/${ref.namespace}/${ref.name}`} resourceRef={ref} onClick={onNavigate} wrapAtSeparator />
        ))}
        {hidden > 0 && <Badge tone="structural" size="sm">+{hidden}</Badge>}
      </div>
    </div>
  )
}

function ServingFactChips({ label, values, empty }: { label: string; values: string[]; empty: string }) {
  const visible = values.slice(0, RELATIONSHIP_REF_LIMIT)
  const hidden = Math.max(0, values.length - visible.length)
  return (
    <div>
      <div className="mb-1 text-xs font-medium text-theme-text-tertiary">{label}</div>
      {visible.length > 0 ? (
        <div className="flex flex-wrap gap-1.5">
          {visible.map((value) => (
            <Badge key={value} tone="structural" size="sm" className="max-w-full whitespace-normal break-all text-left">
              {value}
            </Badge>
          ))}
          {hidden > 0 && <Badge tone="structural" size="sm">+{hidden}</Badge>}
        </div>
      ) : (
        <div className="text-xs text-theme-text-tertiary">{empty}</div>
      )}
    </div>
  )
}

function CronJobRunsCard({
  resource,
  namespace,
  onNavigate,
  onSwitchToTopology,
}: {
  resource: any
  namespace: string
  onNavigate?: NavigateToResource
  onSwitchToTopology?: () => void
}) {
  const status = resource?.status || {}
  const spec = resource?.spec || {}
  const activeJobs = Array.isArray(status.active) ? status.active : []
  const visibleJobs = activeJobs.slice(0, POD_VISIBLE_LIMIT)
  const hiddenJobCount = Math.max(0, activeJobs.length - visibleJobs.length)
  const emptyMessage = spec.suspend
    ? 'No active Jobs. This CronJob is suspended, so new runs will not be scheduled until it is resumed.'
    : 'No active Jobs. The CronJob is waiting for the next scheduled run.'

  return (
    <OverviewCard
      title="Runs"
      icon={Activity}
      action={onSwitchToTopology && (
        <button type="button" onClick={onSwitchToTopology} className="inline-flex items-center gap-1 text-xs text-skyhook-500 hover:underline">
          <GitBranch className="h-3.5 w-3.5" />
          Topology
        </button>
      )}
    >
      <div className="mb-3 grid grid-cols-1 gap-x-8 gap-y-3 @[360px]/overview-card:grid-cols-2">
        <OverviewStat label="Active jobs" value={activeJobs.length} tone={activeJobs.length > 0 ? 'warn' : 'default'} />
        <OverviewStat label="Last schedule" value={status.lastScheduleTime ? formatRelativeAgeTime(status.lastScheduleTime) : 'Never'} />
        <OverviewStat label="Last success" value={status.lastSuccessfulTime ? formatRelativeAgeTime(status.lastSuccessfulTime) : 'Never'} />
        <OverviewStat label="Retained history" value={`${spec.successfulJobsHistoryLimit ?? 3} ok / ${spec.failedJobsHistoryLimit ?? 1} failed`} />
      </div>

      {visibleJobs.length > 0 ? (
        <div className="space-y-2">
          {visibleJobs.map((job: any) => {
            const ref: ResourceRef = {
              kind: job.kind || 'Job',
              namespace: job.namespace || namespace,
              name: job.name,
            }
            return (
              <button
                key={`${ref.namespace}/${ref.name}`}
                type="button"
                onClick={() => onNavigate?.(refToSelectedResource(ref))}
                className={clsx(
                  'flex w-full min-w-0 items-center gap-3 rounded-md border border-theme-border bg-theme-well px-3 py-2 text-left',
                  onNavigate && 'transition-colors hover:bg-theme-hover',
                )}
              >
                <span className="h-2 w-2 shrink-0 rounded-full bg-skyhook-500" />
                <span className="min-w-0 flex-1">
                  <span className="block truncate text-sm font-medium text-theme-text-primary">{ref.name}</span>
                  <span className="block truncate text-xs text-theme-text-tertiary">{ref.namespace || 'default namespace'}</span>
                </span>
                <span className="badge-sm status-neutral">Active</span>
              </button>
            )
          })}
          {hiddenJobCount > 0 && <MoreRows count={hiddenJobCount} label="jobs" />}
        </div>
      ) : (
        <div className="rounded-md border border-theme-border bg-theme-well px-3 py-2 text-sm text-theme-text-tertiary">
          {emptyMessage}
        </div>
      )}
    </OverviewCard>
  )
}

function ScalingCard({
  title,
  icon,
  scaling,
  scalerDiagnostics,
  hpaDiagnosis,
  relationships,
  onNavigate,
}: {
  title: string
  icon: ComponentType<{ className?: string }>
  scaling: ScalingSummary
  scalerDiagnostics?: ScalerDiagnosis[]
  hpaDiagnosis?: HPADiagnosis
  relationships?: Relationships
  onNavigate?: NavigateToResource
}) {
  const scalerRefs = relationships?.scalers ?? []
  const navigateRef = onNavigate ? (ref: ResourceRef) => onNavigate(refToSelectedResource(ref)) : undefined

  return (
    <OverviewCard title={title} icon={icon}>
      <div className="mb-3 grid grid-cols-1 gap-x-8 gap-y-3 @[360px]/overview-card:grid-cols-2">
        {scaling.stats.map((stat) => (
          <OverviewStat key={String(stat.label)} label={stat.label} value={stat.value} tone={stat.tone} />
        ))}
      </div>
      {scalerRefs.length > 0 ? (
        <div className="space-y-2">
          <div className="text-xs font-medium text-theme-text-tertiary">Controlled by</div>
          <div className="flex flex-wrap gap-1.5">
            {scalerRefs.slice(0, RELATIONSHIP_REF_LIMIT).map((ref) => (
              <ResourceRefBadge key={`${ref.kind}/${ref.namespace}/${ref.name}`} resourceRef={ref} onClick={navigateRef} wrapAtSeparator />
            ))}
          </div>
          {scalerDiagnostics?.map((entry) => (
            <div key={`${entry.ref.kind}/${entry.ref.namespace}/${entry.ref.name}`} className="rounded-md border border-theme-border bg-theme-well px-3 py-2 text-xs text-theme-text-secondary">
              {entry.loading ? 'Loading autoscaler diagnosis…' : entry.error ? 'Autoscaler diagnosis unavailable' : entry.diagnosis ? hpaStateLabel(entry.diagnosis.state) : 'Autoscaler status unavailable'}
              {entry.diagnosis?.summary && <span className="ml-1 text-theme-text-tertiary">{entry.diagnosis.summary}</span>}
            </div>
          ))}
        </div>
      ) : hpaDiagnosis ? (
        <div className="rounded-md border border-theme-border bg-theme-well px-3 py-2 text-xs text-theme-text-secondary">
          {hpaStateLabel(hpaDiagnosis.state)} <span className="text-theme-text-tertiary">{hpaDiagnosis.summary}</span>
        </div>
      ) : scaling.detail ? (
        <div className="text-sm text-theme-text-secondary">{scaling.detail}</div>
      ) : null}
    </OverviewCard>
  )
}

interface RolloutProgressSummary {
  updated: number
  desired: number
  ready: number
  unavailable: number
  updatedLabel: string
  readyLabel: string
}

function RolloutProgressBar({ progress, state }: { progress: RolloutProgressSummary; state: ReplicatedWorkloadState }) {
  const converged = Math.min(progress.updated, progress.ready)
  const percent = progress.desired > 0 ? Math.max(0, Math.min(100, (converged / progress.desired) * 100)) : 0
  return (
    <div className="rounded-md border border-theme-border bg-theme-well px-3 py-2">
      <div className="mb-1.5 flex min-w-0 items-center justify-between gap-3 text-xs">
        <span className="font-medium text-theme-text-secondary">Rollout progress</span>
        <span className="min-w-0 truncate text-theme-text-tertiary">
          {progress.updatedLabel} · {progress.readyLabel}
        </span>
      </div>
      <div className="h-1.5 overflow-hidden rounded-full bg-theme-elevated">
        <div
          className={clsx('h-full rounded-full transition-[width]', rolloutProgressFillClass(state.level))}
          style={{ width: `${percent}%` }}
          aria-label={`${progress.updatedLabel}; ${progress.readyLabel}`}
        />
      </div>
      {progress.unavailable > 0 && (
        <div className="mt-1.5 text-xs text-amber-600 dark:text-amber-300">
          {progress.unavailable} unavailable while rollout converges.
        </div>
      )}
    </div>
  )
}

function rolloutProgressFillClass(level: ReplicatedWorkloadState['level']): string {
  if (level === 'unhealthy') return 'bg-red-500'
  if (level === 'degraded' || level === 'alert') return 'bg-amber-500'
  return 'bg-accent'
}

function RolloutFactChip({ label, value, tone = 'default' }: { label: string; value: ReactNode; tone?: 'default' | 'good' | 'warn' }) {
  return (
    <span className={clsx(
      'inline-flex min-w-0 max-w-full items-center gap-1 rounded-md border px-2 py-1 text-xs',
      tone === 'warn'
        ? 'border-amber-500/30 bg-amber-500/10 text-amber-600 dark:text-amber-300'
        : tone === 'good'
          ? 'border-emerald-500/30 bg-emerald-500/10 text-emerald-600 dark:text-emerald-300'
          : 'border-theme-border bg-theme-base text-theme-text-secondary',
    )}>
      <span className="shrink-0 text-theme-text-tertiary">{label}</span>
      <span className="min-w-0 truncate font-medium text-theme-text-primary">{value}</span>
    </span>
  )
}

function rolloutStateDotClass(level: ReplicatedWorkloadState['level']): string {
  if (level === 'unhealthy') return 'bg-red-500'
  if (level === 'degraded' || level === 'alert') return 'bg-amber-500'
  if (level === 'neutral') return 'bg-skyhook-500'
  if (level === 'unknown') return 'bg-theme-text-tertiary'
  return 'bg-emerald-500'
}

function rolloutFacts(
  resource: any,
  apiKind: string,
  scaling: ScalingSummary,
  progressVisible = false,
): Array<{ label: string; value: ReactNode; tone?: 'default' | 'good' | 'warn' }> {
  const spec = resource?.spec || {}
  const status = resource?.status || {}
  const metadata = resource?.metadata || {}
  const k = apiKind.toLowerCase()
  const generation = metadata.generation
  const observedGeneration = status.observedGeneration
  const controllerBehind =
    typeof generation === 'number' &&
    typeof observedGeneration === 'number' &&
    observedGeneration < generation
  const facts: Array<{ label: string; value: ReactNode; tone?: 'default' | 'good' | 'warn' }> = []

  if (k === 'daemonsets') {
    const desired = status.desiredNumberScheduled ?? 0
    const current = status.currentNumberScheduled ?? 0
    const updated = status.updatedNumberScheduled ?? 0
    const unavailable = status.numberUnavailable ?? 0
    const misscheduled = status.numberMisscheduled ?? 0
    facts.push({ label: 'Target nodes', value: desired })
    if (current !== desired) facts.push({ label: 'Scheduled', value: current, tone: 'warn' })
    if (!progressVisible && updated !== desired) facts.push({ label: 'Updated', value: `${updated}/${desired}`, tone: 'warn' })
    if (unavailable > 0) facts.push({ label: 'Unavailable', value: unavailable, tone: 'warn' })
    if (misscheduled > 0) facts.push({ label: 'Misscheduled', value: misscheduled, tone: 'warn' })
    facts.push({ label: 'Strategy', value: spec.updateStrategy?.type || 'RollingUpdate' })
    if (controllerBehind) facts.push({ label: 'Controller seen', value: observedGeneration, tone: 'warn' })
    return facts
  }

  const desired = spec.replicas ?? 1
  const current = status.replicas ?? desired
  const updated = status.updatedReplicas ?? 0
  const unavailable = status.unavailableReplicas ?? Math.max(0, desired - (status.availableReplicas ?? status.readyReplicas ?? 0))
  facts.push({ label: 'Target replicas', value: desired })
  if (current !== desired) facts.push({ label: 'Current', value: current, tone: 'warn' })
  if (!progressVisible && updated !== desired) facts.push({ label: 'Updated', value: `${updated}/${desired}`, tone: 'warn' })
  if (unavailable > 0) facts.push({ label: 'Unavailable', value: unavailable, tone: 'warn' })
  facts.push({ label: 'Strategy', value: spec.strategy?.type || spec.updateStrategy?.type || '-' })

  if (k === 'statefulsets') {
    if (status.updateRevision && status.currentRevision && status.updateRevision !== status.currentRevision) {
      facts.push({ label: 'Revision', value: `${midTruncate(status.currentRevision, 18)} -> ${midTruncate(status.updateRevision, 18)}`, tone: 'warn' })
    } else if (spec.updateStrategy?.type !== 'Recreate' && spec.updateStrategy?.rollingUpdate?.partition != null) {
      facts.push({ label: 'Partition', value: spec.updateStrategy.rollingUpdate.partition })
    }
  }

  if (controllerBehind) facts.push({ label: 'Controller seen', value: observedGeneration, tone: 'warn' })

  const externallyScaled = scaling.stats.some((stat) => !['Desired', 'Current', 'Strategy'].includes(String(stat.label)))
  if (externallyScaled) {
    for (const stat of scaling.stats) {
      const label = String(stat.label)
      if (!facts.some((existing) => existing.label === label)) facts.push(stat)
    }
  }
  return facts
}

function rolloutProgress(resource: any, apiKind: string, state: ReplicatedWorkloadState): RolloutProgressSummary | null {
  const spec = resource?.spec || {}
  const status = resource?.status || {}
  const k = apiKind.toLowerCase()
  if (state.rollout.phase === 'idle' || state.rollout.phase === 'partition-reached' || state.rollout.phase === 'applying') return null

  if (k === 'daemonsets') {
    const desired = status.desiredNumberScheduled ?? 0
    const updated = status.updatedNumberScheduled ?? 0
    const ready = status.numberReady ?? 0
    const unavailable = status.numberUnavailable ?? Math.max(0, desired - ready)
    if (!shouldShowRolloutProgress(desired, state)) return null
    return {
      updated,
      desired,
      ready,
      unavailable,
      updatedLabel: `${updated}/${desired} nodes updated`,
      readyLabel: `${ready}/${desired} nodes ready`,
    }
  }

  const configuredDesired = spec.replicas ?? 1
  const desired = k === 'statefulsets' && spec.updateStrategy?.type !== 'Recreate'
    ? Math.max(0, configuredDesired - (spec.updateStrategy?.rollingUpdate?.partition ?? 0))
    : configuredDesired
  const updated = status.updatedReplicas ?? 0
  const ready = status.readyReplicas ?? 0
  const unavailable = status.unavailableReplicas ?? Math.max(0, configuredDesired - (status.availableReplicas ?? ready))
  if (!shouldShowRolloutProgress(desired, state)) return null
  return {
    updated,
    desired,
    ready,
    unavailable,
    updatedLabel: `${updated}/${desired} updated`,
    readyLabel: `${Math.min(ready, configuredDesired)}/${configuredDesired} ready`,
  }
}

function shouldShowRolloutProgress(
  desired: number,
  state: ReplicatedWorkloadState,
): boolean {
  if (desired <= 0) return false
  return state.rollout.active || state.rollout.phase === 'stalled'
}

function rolloutHeadline(resource: any, apiKind: string, readiness: ReadinessSummary, scaling: ScalingSummary): string {
  const status = resource?.status || {}
  const k = apiKind.toLowerCase()
  if (k === 'daemonsets') {
    return `${readiness.readyLabel} ready on nodes`
  }
  if (k === 'statefulsets') {
    const revision = status.updateRevision && status.currentRevision && status.updateRevision !== status.currentRevision
      ? `${status.currentRevision} -> ${status.updateRevision}`
      : status.currentRevision || status.updateRevision
    return `${readiness.readyLabel} ready · ${scaling.label}${revision && status.updateRevision !== status.currentRevision ? ' · updating revision' : ''}`
  }
  return `${readiness.readyLabel} ready · ${scaling.label}`
}

function ServingDependenciesCard({
  title = 'Serving and dependencies',
  relationships,
  groups,
  onNavigate,
  onSwitchToTopology,
}: {
  title?: string
  relationships?: Relationships
  groups?: RelationshipGroup[]
  onNavigate?: NavigateToResource
  onSwitchToTopology?: () => void
}) {
  const relationshipGroups = groups ?? buildRelationshipGroups(relationships)
  const visibleGroups = relationshipGroups.slice(0, RELATIONSHIP_GROUP_LIMIT)
  const hiddenRefs =
    visibleGroups.reduce((sum, group) => sum + Math.max(0, group.refs.length - RELATIONSHIP_REF_LIMIT), 0) +
    relationshipGroups.slice(RELATIONSHIP_GROUP_LIMIT).reduce((sum, group) => sum + group.refs.length, 0)
  const navigateRef = onNavigate ? (ref: ResourceRef) => onNavigate(refToSelectedResource(ref)) : undefined

  return (
    <OverviewCard
      title={title}
      icon={Network}
      action={onSwitchToTopology && (
        <button type="button" onClick={onSwitchToTopology} className="inline-flex items-center gap-1 text-xs text-skyhook-500 hover:underline">
          <GitBranch className="h-3.5 w-3.5" />
          Topology
        </button>
      )}
    >
      {visibleGroups.length > 0 ? (
        <div className="space-y-3">
          {visibleGroups.map((group) => (
            <div key={group.label}>
              <div className="mb-1 text-xs font-medium text-theme-text-tertiary">{group.label}</div>
              <div className="flex flex-wrap gap-1.5">
                {group.refs.slice(0, RELATIONSHIP_REF_LIMIT).map((ref) => (
                  <ResourceRefBadge key={`${ref.kind}/${ref.namespace}/${ref.name}`} resourceRef={ref} onClick={navigateRef} wrapAtSeparator />
                ))}
                {group.refs.length > RELATIONSHIP_REF_LIMIT && (
                  <span className="badge bg-theme-elevated text-theme-text-secondary">+{group.refs.length - RELATIONSHIP_REF_LIMIT}</span>
                )}
              </div>
            </div>
          ))}
          {hiddenRefs > 0 && <div className="text-xs text-theme-text-tertiary">+{hiddenRefs} more relationships; use Topology for the full graph.</div>}
        </div>
      ) : (
        <div className="text-sm text-theme-text-tertiary">No serving or dependency relationships found.</div>
      )}
    </OverviewCard>
  )
}

function ConfigurationInputsCard({
  serviceAccountName,
  namespace,
  relationships,
  onNavigate,
  onSwitchToTopology,
}: {
  serviceAccountName: string
  namespace: string
  relationships?: Relationships
  onNavigate?: NavigateToResource
  onSwitchToTopology?: () => void
}) {
  const configRefs = dedupeResourceRefs(relationships?.configRefs ?? []).filter((ref) =>
    ['ConfigMap', 'Secret', 'SealedSecret'].includes(ref.kind),
  )
  const policyRefs = dedupeResourceRefs([
    ...(relationships?.pdbs ?? []),
    ...(relationships?.networkPolicies ?? []),
    ...(relationships?.resourceClaims ?? []),
  ])
  if (!serviceAccountName && configRefs.length === 0 && policyRefs.length === 0) return null
  const navigateRef = onNavigate ? (ref: ResourceRef) => onNavigate(refToSelectedResource(ref)) : undefined
  // The relationships' own ref carries whether the viewer may open it.
  const serviceAccountRef: ResourceRef = relationships?.serviceAccount?.name === (serviceAccountName || 'default')
    ? relationships.serviceAccount
    : { kind: 'ServiceAccount', namespace, name: serviceAccountName || 'default' }

  return (
    <OverviewCard
      title="Configuration inputs"
      icon={Layers}
      action={onSwitchToTopology && (
        <button type="button" onClick={onSwitchToTopology} className="inline-flex items-center gap-1 text-xs text-skyhook-500 hover:underline">
          <GitBranch className="h-3.5 w-3.5" />
          Topology
        </button>
      )}
    >
      <div className="space-y-4">
        <div className="min-w-0">
          <div className="mb-1 text-xs font-medium text-theme-text-tertiary">Identity</div>
          <ResourceRefBadge resourceRef={serviceAccountRef} onClick={navigateRef} wrapAtSeparator />
        </div>
        <div className="min-w-0">
          <div className="mb-1 text-xs font-medium text-theme-text-tertiary">Config</div>
          {configRefs.length > 0 ? (
            <div className="flex flex-wrap gap-1.5">
              {configRefs.slice(0, RELATIONSHIP_REF_LIMIT).map((ref) => (
                <ResourceRefBadge key={`${ref.kind}/${ref.namespace}/${ref.name}`} resourceRef={ref} onClick={navigateRef} wrapAtSeparator />
              ))}
              {configRefs.length > RELATIONSHIP_REF_LIMIT && <Badge tone="structural" size="sm">+{configRefs.length - RELATIONSHIP_REF_LIMIT}</Badge>}
            </div>
          ) : (
            <div className="text-xs text-theme-text-tertiary">No ConfigMap or Secret refs found.</div>
          )}
        </div>
        <div className="min-w-0">
          <div className="mb-1 text-xs font-medium text-theme-text-tertiary">Policy & storage</div>
          {policyRefs.length > 0 && onSwitchToTopology ? (
            <button type="button" onClick={onSwitchToTopology} className="text-left text-xs text-theme-text-secondary hover:text-accent-text">
              {policyRefs.length} related resource{policyRefs.length === 1 ? '' : 's'} in Topology
            </button>
          ) : policyRefs.length > 0 ? (
            <div className="text-xs text-theme-text-secondary">{policyRefs.length} related resource{policyRefs.length === 1 ? '' : 's'} found.</div>
          ) : (
            <div className="text-xs text-theme-text-tertiary">No PDB, NetworkPolicy, or storage refs found.</div>
          )}
        </div>
      </div>
    </OverviewCard>
  )
}

function ActivityCard({
  events,
  updates,
  loading,
  eventsError,
  updatesError,
  onSwitchToTimeline,
}: {
  events: TimelineEvent[]
  updates: TimelineEvent[]
  loading?: boolean
  eventsError?: Error | null
  updatesError?: Error | null
  onSwitchToTimeline?: () => void
}) {
  const visibleEvents = mergeAndRankEvents(events, updates).slice(0, EVENT_VISIBLE_LIMIT)

  return (
    <OverviewCard
      title="Recent activity"
      icon={Clock3}
      action={onSwitchToTimeline && (
        <button type="button" onClick={onSwitchToTimeline} className="inline-flex items-center gap-1 text-xs text-skyhook-500 hover:underline">
          <ExternalLink className="h-3.5 w-3.5" />
          Timeline
        </button>
      )}
    >
      {loading ? (
        <div className="text-sm text-theme-text-tertiary">Loading activity…</div>
      ) : visibleEvents.length > 0 ? (
        <div className="space-y-2">
          {visibleEvents.map((event, i) => (
            <div key={`${event.id}-${i}`} className="rounded-md border border-theme-border bg-theme-well px-3 py-2">
              <div className="flex min-w-0 items-start gap-2">
                <span className={clsx('mt-1 h-2 w-2 shrink-0 rounded-full', isProblematicEvent(event) ? 'bg-amber-500' : 'bg-skyhook-500')} />
                <div className="min-w-0 flex-1">
                  <div className="flex items-center justify-between gap-2">
                    <span className="truncate text-sm font-medium text-theme-text-primary">{event.reason || event.eventType || 'update'}</span>
                    <span className="shrink-0 text-xs text-theme-text-tertiary">{formatRelativeAgeTime(event.timestamp)}</span>
                  </div>
                  <div className="mt-0.5 line-clamp-2 text-xs text-theme-text-secondary">
                    {event.message || event.diff?.summary || `${event.kind} ${event.name}`}
                  </div>
                </div>
              </div>
            </div>
          ))}
          {(events.length + updates.length) > EVENT_VISIBLE_LIMIT && (
            <div className="text-xs text-theme-text-tertiary">Showing highest-signal recent events. Timeline has the full history.</div>
          )}
        </div>
      ) : (
        <div className="text-sm text-theme-text-tertiary">No recent activity captured.</div>
      )}
      {eventsError && <div className="mt-2 text-xs text-red-500">Failed to load events: {eventsError.message}</div>}
      {updatesError && <div className="mt-2 text-xs text-red-500">Failed to load changes: {updatesError.message}</div>}
    </OverviewCard>
  )
}

function buildRelationshipGroups(relationships: Relationships | undefined): RelationshipGroup[] {
  return [
    ...buildServingRelationshipGroups(relationships),
    ...buildDependencyRelationshipGroups(relationships),
  ]
}

function buildServingRelationshipGroups(relationships: Relationships | undefined): RelationshipGroup[] {
  if (!relationships) return []
  const routeRefs = dedupeResourceRefs([
    ...(relationships.ingresses ?? []),
    ...(relationships.gateways ?? []),
    ...(relationships.routes ?? []),
    ...(relationships.routedFrom ?? []),
  ])
  return [
    { label: 'Services', refs: dedupeResourceRefs(relationships.services ?? []) },
    { label: 'Entry points', refs: routeRefs },
  ].filter((group) => group.refs.length > 0)
}

function buildDependencyRelationshipGroups(relationships: Relationships | undefined): RelationshipGroup[] {
  if (!relationships) return []
  return [
    { label: 'Configuration', refs: dedupeResourceRefs(relationships.configRefs ?? []) },
    { label: 'Autoscalers', refs: dedupeResourceRefs(relationships.scalers ?? []) },
    { label: 'Disruption budgets', refs: dedupeResourceRefs(relationships.pdbs ?? []) },
    { label: 'Network policies', refs: dedupeResourceRefs(relationships.networkPolicies ?? []) },
    { label: 'Staged Policies', refs: dedupeResourceRefs(relationships.stagedPolicies ?? []) },
    { label: 'Monitored By', refs: dedupeResourceRefs(relationships.monitors ?? []) },
    { label: 'Storage claims', refs: dedupeResourceRefs(relationships.resourceClaims ?? []) },
  ].filter((group) => group.refs.length > 0)
}

function summarizeServiceTypes(serviceResources: any[], serviceCount: number, loading: boolean): string {
  if (loading && serviceResources.length === 0) return 'Loading'
  const types = Array.from(new Set(
    serviceResources
      .map((service) => service?.spec?.type || 'ClusterIP')
      .filter(Boolean),
  ))
  if (types.length === 0) return serviceCount > 0 ? 'Unknown' : '-'
  if (types.length <= 2) return types.join(' / ')
  return `${types[0]} +${types.length - 1}`
}

function summarizeExternalLabels(serviceResources: any[], entrypointResources: any[]): string[] {
  const labels: string[] = []
  for (const service of serviceResources) {
    const external = getServiceExternalIP(service)
    if (external) labels.push(`${service?.metadata?.name || 'service'}: ${external}`)
  }
  for (const entrypoint of entrypointResources) {
    const label = summarizeEntrypointResource(entrypoint)
    if (label) labels.push(label)
  }
  return dedupeStrings(labels)
}

function summarizeEntrypointResource(resource: any): string {
  const kind = resource?.kind
  const name = resource?.metadata?.name || kind || 'entrypoint'
  if (kind === 'Ingress') {
    const hosts = getIngressHosts(resource)
    const address = getIngressAddress(resource)
    return `${name}: ${hosts}${address ? ` @ ${address}` : ' (address pending)'}`
  }
  if (kind === 'Gateway') {
    const listeners = getGatewayListeners(resource)
    const addresses = getGatewayAddresses(resource)
    return `${name}: ${listeners}${addresses && addresses !== '-' ? ` @ ${addresses}` : ''}`
  }
  const hostnames = resource?.spec?.hostnames
  if (Array.isArray(hostnames) && hostnames.length > 0) {
    return `${name}: ${hostnames.slice(0, 2).join(', ')}${hostnames.length > 2 ? ` +${hostnames.length - 2}` : ''}`
  }
  const parentRefs = resource?.spec?.parentRefs
  if (Array.isArray(parentRefs) && parentRefs.length > 0) {
    return `${name}: ${parentRefs.length} parent${parentRefs.length === 1 ? '' : 's'}`
  }
  return name
}

function summarizeServingExposure(
  serviceResources: any[],
  serviceCount: number,
  entrypointCount: number,
  externalLabels: string[],
  loading: boolean,
): { label: string; badge: string; severity: BadgeSeverity } {
  if (loading && serviceResources.length === 0) return { label: 'Checking serving exposure', badge: 'Loading', severity: 'neutral' }
  const pendingLoadBalancer = serviceResources.some((service) =>
    service?.spec?.type === 'LoadBalancer' && getServiceExternalIP(service) === 'Pending',
  )
  const hasExternalService = serviceResources.some((service) =>
    ['LoadBalancer', 'NodePort', 'ExternalName'].includes(service?.spec?.type) || Boolean(getServiceExternalIP(service)),
  )
  if (entrypointCount > 0) return { label: 'External entrypoint configured', badge: 'External', severity: 'info' }
  if (pendingLoadBalancer) return { label: 'External service pending', badge: 'Pending', severity: 'warning' }
  if (hasExternalService || externalLabels.length > 0) return { label: 'External service configured', badge: 'External', severity: 'info' }
  if (serviceCount > 0) return { label: 'Internal service only', badge: 'Internal', severity: 'neutral' }
  return { label: 'No serving path detected', badge: 'None', severity: 'neutral' }
}

function resourceRefId(ref: ResourceRef): string {
  return `${ref.kind}/${ref.namespace}/${ref.name}/${ref.group ?? ''}`
}

function dedupeStrings(values: string[]): string[] {
  return Array.from(new Set(values.filter(Boolean)))
}

function mergeAndRankEvents(events: TimelineEvent[], updates: TimelineEvent[]): TimelineEvent[] {
  const seen = new Set<string>()
  return [...events, ...updates]
    .filter((event) => {
      const key = event.id || `${event.timestamp}/${event.kind}/${event.name}/${event.reason}/${event.message}/${event.diff?.summary}`
      if (seen.has(key)) return false
      seen.add(key)
      return true
    })
    .sort((a, b) => {
      const aProblem = isProblematicEvent(a) ? 1 : 0
      const bProblem = isProblematicEvent(b) ? 1 : 0
      if (aProblem !== bProblem) return bProblem - aProblem
      return new Date(b.timestamp).getTime() - new Date(a.timestamp).getTime()
    })
}


function mergeExtraTabs(tabs: DetailShellTab<TabType>[], extra: WorkloadExtraTab[] | undefined): DetailShellTab<TabType>[] {
  if (!extra || extra.length === 0) return tabs
  const replaced = new Set<TabType | undefined>(extra.map((x) => x.replaces))
  const out = tabs.map((t) => (replaced.has(t.id) ? { ...t, hidden: true } : t))
  for (const x of extra) {
    const tab: DetailShellTab<TabType> = { id: x.id, label: x.label, icon: x.icon, badge: x.badge }
    const anchor = x.after ?? x.replaces
    const idx = anchor ? out.findIndex((t) => t.id === anchor) : -1
    if (idx >= 0) out.splice(idx + 1, 0, tab)
    else out.push(tab)
  }
  return out
}
