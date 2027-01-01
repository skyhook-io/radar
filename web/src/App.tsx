import { Suspense, useState, useEffect, useLayoutEffect, useCallback, useMemo, useRef, type CSSProperties, type ReactNode } from 'react'
import { flushSync } from 'react-dom'
import { isRightsizingScanPath, useClearLinkedIssue } from './utils/page-links'
import { lazyNamed } from './utils/lazyNamed'
import { startViewTransitionSafe } from '@skyhook-io/k8s-ui/utils/view-transition'
import { englishPlural } from '@skyhook-io/k8s-ui/utils/pluralize'
import { useQueryClient } from '@tanstack/react-query'
import { useNavigate, useLocation, useSearchParams, useNavigationType, NavigationType } from 'react-router-dom'
import { issueSubjectParams } from './components/share/shareLink'
import { HomeView } from './components/home/HomeView'
import { GlobalDiagnoseButton } from './components/diagnose/LocalDiagnoseAction'
import { switchInProgress } from './api/contextSwitch'
import { connectionHeaderValue } from './api/connectionBinding'
import { ContextSwitchActions } from './components/ContextSwitchActions'
import { investigationWorkspaceSearch, isInvestigationWorkspacePath, useDiagnoseLayout } from './components/diagnose/DiagnoseContext'
import { type IssueTimelineEventTarget, gitOpsRouteForKind, gitOpsRouteForResource, ScopePill, PaneLoader, usePhoneLayout, PHONE_MEDIA_QUERY, passesKindFilter, isStandaloneReplicaSet } from '@skyhook-io/k8s-ui'
import { resetNavigationMap } from '@skyhook-io/k8s-ui/utils/navigation'
import { seedNodeIds, topologyNodeResourceKind } from '@skyhook-io/k8s-ui/utils/topology-neighborhood'
import { foldBatchRuns, RUN_GROUP_KIND } from '@skyhook-io/k8s-ui/utils/topology-run-folding'
import { useAPIResources, findAPIResourceForRoute } from './api/apiResources'
import { serializeColumnFilters } from '@skyhook-io/k8s-ui/components/resources/resource-primitives'
import { DrawerHostProvider } from './context/DrawerHost'
import { TimelineNavigationProvider, canOpenTimelineEvent, openTimelineEventIn } from './context/TimelineNavigation'
import {
  createGitOpsInsightsInvalidator,
  type GitOpsInsightsInvalidator,
  gitopsDetailNamespaceFromPath,
  gitopsTableChange,
  matchesGitOpsInsightEventNamespace,
} from './components/gitops/gitopsRowEvents'
import { PortForwardProvider, PortForwardIndicator, PortForwardPanel } from './components/portforward/PortForwardManager'
import { ServicesListScopeContext } from './context/servicesListScope'
import { DockProvider, useDock, useDockInsetTransition, useDockReservedHeight, useOpenLocalTerminal } from './components/dock/DockContext'
import { TerminalPreferences } from './components/dock/TerminalPreferences'
import { DURATION_NORMAL, SIDE_PANEL_INSET_DURATION_VAR, overlayExitMs, sidePanelInsetTransition } from '@skyhook-io/k8s-ui/utils/animation'
import { ContextSwitcher } from './components/ContextSwitcher'
import { useContextSwitchFlow, useContextSwitchOutcome } from './components/useContextSwitchFlow'
import { NamespaceSwitcher, type NamespaceSwitcherHandle } from './components/NamespaceSwitcher'
import { CloudFunnelButton } from './components/CloudFunnelButton'
import { resolveFleetTakeovers } from './utils/fleetTakeovers'
import { useNavCustomization } from './context/NavCustomization'
import { PrimaryNavRail } from './components/nav/PrimaryNavRail'
import { resourceExpandedPath, resourceKindListNamespaceFilterTooltip, resourceKindListTitle, useResourceHostFeatures } from './integrations/resourceHostMeta'
import { workspaceContextSwitchSearch, workspaceForPath, workspaceForView, workspaceLabels } from './integrations/workspaceRoutes'
import { WorkspaceScreen } from './integrations/workspaceScreens'
import { currentPageLabel, fromDrawerState } from './utils/page-links'
import { navigateFromPrimaryRail } from './components/nav/navigation'
import { useNavRailPinned } from './hooks/useNavRailPinned'
import { useMediaQuery } from './hooks/useMediaQuery'
import { useDesktopBlobDownload } from './hooks/useDesktopDownload'
import { ContextSwitchProvider, useContextSwitch } from './context/ContextSwitchContext'
import { ConnectionProvider, useConnection, refreshQueriesAfterReconnect } from './context/ConnectionContext'
import { DisconnectedView, FailedSwitchView } from './components/SwitchAwareConnectionError'
import { SyncProgressPanel } from './components/SyncProgressPanel'
import { NoClusterAccessBanner } from './components/NoClusterAccessBanner'
import { ImpersonationNoticeBanner } from './components/ImpersonationNoticeBanner'
import { IdentityRefusalView, identityRefusalMessage } from './components/IdentityRefusalView'
import { APIUnreachableBanner } from './components/APIUnreachableBanner'
import { CapabilitiesProvider, useCapabilitiesContext } from './contexts/CapabilitiesContext'
import { RegistryAccessModeProvider } from './contexts/RegistryAccessMode'
import { RadarUpgradeProvider } from './context/RadarUpgrade'
import { UserMenu } from './components/UserMenu'
import { COMMUNITY_SLACK_URL } from './components/community'
import { ErrorBoundary } from './components/ui/ErrorBoundary'
import { UpdateNotification } from './components/ui/UpdateNotification'
import { openWhatsNew, useWhatsNewStatus, WhatsNew } from './components/whats-new/WhatsNew'
import type { AboutInfo } from './desktop/AboutDialog'
import { useUsageData, useUsageRecording } from './api/usage-data'
import { UsageDataPrompt } from './components/usage-data/UsageDataPrompt'
import { ProductHuntNotice } from './components/product-hunt/ProductHuntNotice'
import { useProductHuntRailEntry } from './components/product-hunt/useProductHuntRailEntry'
import { OssPoll } from './components/poll/OssPoll'
import { useNudgeVisible } from './components/nudges/activeNudges'
import type { DiagnosticsFocus } from './components/ui/DiagnosticsOverlay'
import { useEventSource } from './hooks/useEventSource'
import { useResetViewsOnContextChange } from './hooks/useResetViewsOnContextChange'
import { debugNamespaceLog, refetchOnResourceEvents, resourceEventKey, useNamespaces, useNamespaceScope, useSetActiveNamespace, isAppliedNamespaceSwitch, useAuthMe, useAuditBadges, useClusterInfo, useCapabilities, useRadarFeature } from './api/client'
import { createVPAInvalidator, isVPAOwnerQueryInNamespace, type VPAEvent, type VPAInvalidator } from './api/podVPA'
import { useGPUSidebarDiscovery } from './api/gpus'
import { createWorkloadSourceInvalidator, type WorkloadSourceInvalidator } from './api/workloadSource'
import { buildAuditSeverityMap } from './utils/auditBadges'
import { isInNamespaceScope, scopeNodesToNamespaces } from './utils/topology-namespace'
import { routePath, apiUrl, getApiBase, getAuthHeaders, getCredentialsMode, stripBasename } from './api/config'
import { KeyboardShortcutProvider, useRegisterShortcut, useRegisterShortcuts, useSuppressBaseShortcuts } from './hooks/useKeyboardShortcuts'
import { useAnimatedUnmount } from './hooks/useAnimatedUnmount'
import { LazyEntrance } from './components/ui/LazyEntrance'
import { useDocumentTitle } from './hooks/useDocumentTitle'
import type { ClusterLoadState } from './types/clusterLoadState'
import { useClusterLoadState } from './hooks/useClusterLoadState'
import { Network, Sun, Moon, Star, Bug, SquareTerminal, HelpCircle, Loader2, RefreshCw } from 'lucide-react'
import { useTheme } from './context/ThemeContext'
import { Tooltip } from './components/ui/Tooltip'
import { LargeClusterNamespacePicker } from './components/shared/LargeClusterNamespacePicker'
import type { SettingsSectionId } from './components/settings/settings-state'

// Lazy-loaded non-Home views, drawers, overlays, and dock so the initial bundle
// stays small and avoids parsing @xyflow, @xterm, all 237 resource renderers,
// and integration workspaces on the Home screen.
const TopologyCanvas = lazyNamed(() => import('./components/topology/TopologyCanvas'), 'TopologyCanvas')
const ResourcesView = lazyNamed(() => import('./components/resources/ResourcesView'), 'ResourcesView')
const TimelineView = lazyNamed(() => import('./components/timeline/TimelineView'), 'TimelineView')
const HelmView = lazyNamed(() => import('./components/helm/HelmView'), 'HelmView')
const HelmCompareRoute = lazyNamed(() => import('./components/helm/HelmCompareRoute'), 'HelmCompareRoute')
const GitOpsView = lazyNamed(() => import('./components/gitops/GitOpsView'), 'GitOpsView')
const ApplicationsView = lazyNamed(() => import('./components/applications/ApplicationsView'), 'ApplicationsView')
const TrafficView = lazyNamed(() => import('./components/traffic/TrafficView'), 'TrafficView')
const CostView = lazyNamed(() => import('./components/cost/CostView'), 'CostView')
const AuditView = lazyNamed(() => import('./components/audit/AuditView'), 'AuditView')
const IssuesPane = lazyNamed(() => import('./components/issues/IssuesPane'), 'IssuesPane')
const WorkloadViewRoute = lazyNamed(() => import('./components/workload/WorkloadView'), 'WorkloadViewRoute')
const CompareViewRoute = lazyNamed(() => import('./components/compare/CompareViewRoute'), 'CompareViewRoute')
const ResourceDetailDrawer = lazyNamed(() => import('./components/resources/ResourceDetailDrawer'), 'ResourceDetailDrawer')
const HelmReleaseDrawer = lazyNamed(() => import('./components/helm/HelmReleaseDrawer'), 'HelmReleaseDrawer')
const DiagnoseSurface = lazyNamed(() => import('./components/diagnose/DiagnoseSurface'), 'DiagnoseSurface')
const BottomDock = lazyNamed(() => import('./components/dock/BottomDock'), 'BottomDock')
const ShortcutHelpOverlay = lazyNamed(() => import('./components/ui/ShortcutHelpOverlay'), 'ShortcutHelpOverlay')
const DiagnosticsOverlay = lazyNamed(() => import('./components/ui/DiagnosticsOverlay'), 'DiagnosticsOverlay')
const AboutDialog = lazyNamed(() => import('./desktop/AboutDialog'), 'AboutDialog')
const SettingsDialog = lazyNamed(() => import('./components/settings/SettingsDialog'), 'SettingsDialog')
const DebugOverlay = lazyNamed(() => import('./components/DebugOverlay'), 'DebugOverlay')

import type { APIResource, TopologyNode, GroupingMode, SelectedResource, SelectedHelmRelease, NodeKind, TopologyMode, Topology, K8sEvent } from './types'
import { VIEW_SHORTCUT_KEYS, viewShortcutViews, type AppMainView } from './utils/viewShortcuts'
import { createViewMemory } from './utils/viewMemory'
import { createKindFilterStore } from './utils/kindFilterStore'
import { kindToPluralWithGroup, pluralToKind, openExternal, apiVersionToGroup, relatedResourcePath, runGroupHistoryPath, searchHitToSelectedResource, withCrossViewParams, writeViewParams, CROSS_VIEW_PARAMS, namespacesFromSearch } from './utils/navigation'
import { findSelectedTopologyNode, isVirtualPodGroup, pickedPodGroupAfter } from './utils/topology-selection'
import {
  buildArchitectureReturnSearch,
  buildScopedResourcesSearch,
  readArchK8sHistoryState,
  scopeTopologyToArchK8sScope,
  stripArchK8sHistoryState,
  type ArchK8sScope,
} from './components/topology/architecture/archK8sScope'
import { PopoverSurface } from '@skyhook-io/k8s-ui/components/ui/PopoverSurface'
import { runArchZoomTransition } from './components/topology/architecture/archZoomTransition'
import { type OmnibarHandle } from './components/ui/Omnibar'
import { RadarOmnibar } from './components/ui/RadarOmnibar'
import type { ContextSwitcherHandle } from './components/ContextSwitcher'

// All possible node kinds (core + GitOps)
const ALL_NODE_KINDS: NodeKind[] = [
  'Internet', 'Ingress', 'Gateway', 'ListenerSet', 'HTTPRoute', 'GRPCRoute', 'TCPRoute', 'TLSRoute', 'UDPRoute',
  'Service', 'Deployment', 'Rollout', 'DaemonSet', 'StatefulSet',
  'ReplicaSet', 'Pod', 'PodGroup', 'ConfigMap', 'Secret', 'ServiceAccount', 'SealedSecret', 'ServiceMonitor', 'PodMonitor', 'HorizontalPodAutoscaler', 'Job', 'CronJob', 'JobSet', 'PersistentVolumeClaim', 'Namespace',
  'Application', 'Kustomization', 'HelmRelease', 'GitRepository',
  'KnativeService', 'KnativeConfiguration', 'KnativeRevision', 'KnativeRoute',
  'Broker', 'Trigger', 'PingSource', 'ApiServerSource', 'ContainerSource', 'SinkBinding', 'Channel',
  'IngressRoute', 'IngressRouteTCP', 'IngressRouteUDP', 'Middleware', 'MiddlewareTCP',
  'TraefikService', 'ServersTransport', 'ServersTransportTCP', 'TLSOption', 'TLSStore',
  'HTTPProxy', // Contour
  'CAPICluster', 'MachineDeployment', 'MachineSet', 'Machine', 'MachinePool', // Cluster API
  'KubeadmControlPlane', 'ClusterClass', 'MachineHealthCheck',
]

// Default visible kinds (ReplicaSet hidden by default - noisy intermediate object)
const DEFAULT_VISIBLE_KINDS = ALL_NODE_KINDS.filter(k => k !== 'ReplicaSet')

// CRD kinds hidden by default in the topology (infrastructure plumbing).
// Users can re-enable via the filter sidebar.
const CRD_HIDDEN_BY_DEFAULT = new Set(['GatewayClass', 'IngressClass', 'NodePool', 'NodeClaim', 'NodeClass'])

// Top-bar height in px. The body frame's right-side surfaces (AI panel, resource +
// Helm drawers) all inset their top by this so they sit BELOW the header. 0 in
// chromeless embeds (the host owns the chrome, no Radar header). Keep in sync with
// the <header> py/line-height; the drawers historically hardcoded the same 49.
const APP_HEADER_HEIGHT = 49

// CAPI kinds shown in Fleet topology mode (+ Node for Machine→Node edges)
// Includes core CAPI kinds and all infrastructure provider kinds
const FLEET_MODE_KINDS = new Set<NodeKind>([
  'CAPICluster', 'MachineDeployment', 'MachineSet', 'Machine', 'MachinePool',
  'KubeadmControlPlane', 'ClusterClass', 'MachineHealthCheck', 'Node',
  // AWS provider
  'AWSManagedControlPlane', 'AWSManagedMachinePool', 'AWSMachine',
  'AWSMachineTemplate', 'AWSManagedCluster', 'AWSClusterControllerIdentity',
  'EKSConfig', 'EKSConfigTemplate',
  // GCP provider
  'GCPManagedControlPlane', 'GCPManagedMachinePool', 'GCPMachine',
  'GCPMachineTemplate', 'GCPManagedCluster',
  // Azure provider
  'AzureManagedControlPlane', 'AzureManagedMachinePool', 'AzureMachine',
  'AzureMachineTemplate', 'AzureManagedCluster',
])

// Convert API resource name back to topology node ID prefix
// Extended MainView type that includes traffic and cost
type ExtendedMainView = AppMainView

// Views that have been laid out for phone width (640px and below). The rest
// keep their desktop width on a phone and scroll sideways; add a view here in
// the PR that gives it a phone layout.
const PHONE_READY_VIEWS: ReadonlySet<ExtendedMainView> = new Set<ExtendedMainView>(['issues', 'resources', 'helm', 'home', 'topology', 'capacity', 'gpus', 'investigations', 'workload'])

// Extract view from URL path
function getViewFromPath(pathname: string): ExtendedMainView {
  if (pathname.replace(/\/+$/, '') === '/helm/compare') return 'helmCompare'
  const path = pathname.replace(/^\//, '').split('/')[0]
  if (path === '' || path === 'home') return 'home'
  if (path === 'topology') return 'topology'
  if (path === 'resources') return 'resources'
  if (path === 'timeline') return 'timeline'
  if (path === 'helm') return 'helm'
  if (path === 'traffic') return 'traffic'
  if (path === 'cost') return 'cost'
  const workspace = workspaceForPath(pathname)
  if (workspace) return workspace.id
  if (path === 'workload') return 'workload'
  if (path === 'checks' || path === 'audit') return 'checks'  // /audit = legacy → checks
  if (path === 'gitops') return 'gitops'
  if (path === 'applications') return 'applications'
  if (path === 'compare') return 'compare'
  if (path === 'issues') return 'issues'
  if (path === 'investigations') return 'investigations'
  return 'home'
}

// The usage-data name for the current screen: a resource list names its
// kind's plural ("resources:deployments"); the server keeps built-in kinds
// only, so a custom resource's name never leaves.
function usageView(pathname: string, view: ExtendedMainView, upgrade: boolean): string {
  if (upgrade) return 'upgrade'
  if (view === 'resources') {
    const plural = pathname.match(/^\/resources\/([^/]+)/)?.[1]
    if (plural) return `resources:${plural.toLowerCase()}`
  }
  return view
}

// The screen a crash is counted under. Fixed names, because release builds
// shorten component names and the component stack can't say which screen.
const CRASH_LABELS = {
  home: 'Home', topology: 'Topology', resources: 'Resources', timeline: 'Timeline',
  issues: 'Issues', helm: 'Helm', helmCompare: 'HelmCompare', traffic: 'Traffic',
  cost: 'Cost', checks: 'Checks', gitops: 'GitOps',
  applications: 'Applications', workload: 'Workload', compare: 'Compare',
  investigations: 'Investigations',
  ...workspaceLabels,
} satisfies Record<ExtendedMainView, string>

// The namespace scope filter is meaningful only on namespaced surfaces. On
// cluster-scoped views it does nothing, so we disable it with an explanation
// rather than leaving a dead control that silently ignores the pick:
//   - Cost is reported per-namespace across the whole cluster (the view IS the
//     breakdown; a filter would only hide rows).
//   - A GitOps detail tree spans namespaces — its controller lives in one
//     namespace but manages workloads across many.
//   - Upgrade impact evaluates the full readable cluster scope rather than a
//     browsing filter.
//   - A cluster-scoped resource kind (Nodes, PVs, ClusterRoles…) has no
//     namespace at all.
//   - A kind whose own list ignores the filter (Velero's lists read every
//     installation, since Velero keeps its objects in its own namespace).
// The pick itself is preserved so it re-applies when the user returns to a
// namespaced view.
function namespaceFilterDisabled(
  view: ExtendedMainView,
  pathname: string,
  search = '',
  apiResources?: APIResource[],
  kindListTooltip?: (kind: { name: string; group: string }) => string | undefined,
): { disabled: boolean; tooltip?: string } {
  if (
    view === 'cost' &&
    !isRightsizingScanPath(pathname)
  ) {
    return {
      disabled: true,
      tooltip: 'Cost is reported per namespace across the whole cluster — the namespace filter doesn’t apply here.',
    }
  }
  const workspace = workspaceForView(view)
  if (workspace?.namespaceScope === 'cluster') return { disabled: true, tooltip: workspace.namespaceFilterTooltip }
  if (view === 'checks' && pathname.startsWith('/checks/upgrade')) {
    return {
      disabled: true,
      tooltip: 'Upgrade impact scans every namespace you can access — the namespace filter doesn’t apply.',
    }
  }
  const segments = pathname.replace(/^\//, '').split('/')
  if (view === 'gitops' && segments[1] === 'detail') {
    return {
      disabled: true,
      tooltip: 'This resource manages workloads across namespaces — the namespace filter doesn’t apply to its tree.',
    }
  }
  if (view === 'resources') {
    const kindSlug = segments[1]
    const group = new URLSearchParams(search).get('apiGroup') || ''
    const match = kindSlug ? findAPIResourceForRoute(apiResources, kindSlug, group) : undefined
    const listTooltip = match ? kindListTooltip?.({ name: match.name, group: match.group }) : undefined
    if (listTooltip) return { disabled: true, tooltip: listTooltip }
    if (match && !match.namespaced) {
      return {
        disabled: true,
        tooltip: `${match.kind} is a cluster-scoped resource — namespaces don’t apply.`,
      }
    }
  }
  return { disabled: false }
}

// Browser tab label for every Radar view, derived from the route URL so it's
// correct regardless of which component renders it. A detail drawer that opens
// over a list (?resource=…) is deliberately NOT titled — it's the same page, so
// it keeps the list's title.
function radarPageTitle(pathname: string, search = '', apiResources?: APIResource[]): string | null {
  const decode = (s: string) => {
    try {
      return decodeURIComponent(s)
    } catch {
      return s
    }
  }
  const capitalize = (text: string) =>
    text ? text.charAt(0).toUpperCase() + text.slice(1) : text
  const pluralKindTitle = (kind: string, resourceName: string) =>
    kind.toLowerCase() === resourceName.toLowerCase() || /Metrics$/.test(kind) ? kind : englishPlural(kind)
  const pathSegments = pathname.replace(/^\//, '').split('/').filter(Boolean)
  const view = getViewFromPath(pathname)

  // Full-page resource detail: /workload/<kind>/<ns>/<name> (name may contain '/').
  if (view === 'workload') return pathSegments.slice(3).map(decode).join('/') || null
  // Resources is browsed per-kind: /resources/<kind> → "<Kind>" (e.g. ConfigMap);
  // bare /resources (before it redirects to a default kind) → "Resources".
  if (view === 'resources') {
    const resourceName = decode(pathSegments[1] ?? '')
    if (!resourceName) return 'Resources'
    const group = new URLSearchParams(search).get('apiGroup') || ''
    const hostTitle = resourceKindListTitle({ name: resourceName, group })
    if (hostTitle) return hostTitle
    const match = findAPIResourceForRoute(apiResources, resourceName, group)
    return pluralKindTitle(match?.kind ?? pluralToKind(resourceName), resourceName)
  }
  // GitOps detail is /gitops/detail/<kind>/<ns>/<name> → the resource name;
  // anything else (the list) → "GitOps".
  if (view === 'gitops')
    return pathSegments[1] === 'detail' ? decode(pathSegments[4] ?? '') || 'GitOps' : 'GitOps'
  if (view === 'applications') {
    const appKey = new URLSearchParams(search).get('app')
    if (!appKey) return 'Applications'
    const decoded = decode(appKey)
    const slash = decoded.lastIndexOf('/')
    return slash >= 0 && slash < decoded.length - 1 ? decoded.slice(slash + 1) : decoded
  }

  if (view === 'checks' && pathSegments[1] === 'upgrade') return 'Upgrade impact'
  if (view === 'checks' && pathSegments[1] === 'vulnerabilities') return 'Vulnerabilities'

  // The landing view reads "Overview" rather than "Home" in the tab.
  const workspace = workspaceForView(view)
  if (workspace) return workspace.pageTitle(pathname)
  if (view === 'home') return 'Overview'
  // Every other view's label is its id capitalized — getViewFromPath has already
  // normalized aliases (e.g. /audit → 'checks'), so no lookup table is needed.
  return capitalize(view)
}

function AuthBarrier({ authMode }: { authMode: string }) {
  useEffect(() => {
    if (authMode === 'oidc') {
      window.location.href = routePath('/auth/login')
    }
  }, [authMode])

  if (authMode === 'oidc') {
    return (
      <PaneLoader
        label="Redirecting to login…"
        className="flex-1 min-h-0 bg-theme-base"
      />
    )
  }

  return (
    <div className="flex-1 flex items-center justify-center bg-theme-base">
      <div className="flex flex-col items-center gap-4 max-w-md text-center">
        <div className="w-12 h-12 rounded-full bg-amber-500/10 flex items-center justify-center">
          <svg className="w-6 h-6 text-amber-500" fill="none" viewBox="0 0 24 24" stroke="currentColor" strokeWidth={2}>
            <path strokeLinecap="round" strokeLinejoin="round" d="M12 15v2m0 0v2m0-2h2m-2 0H10m4-6V7a4 4 0 00-8 0v4h8z" />
            <rect x="5" y="11" width="14" height="11" rx="2" strokeLinecap="round" strokeLinejoin="round" />
          </svg>
        </div>
        <div>
          <p className="text-lg font-medium text-theme-text-primary">Authentication Required</p>
          <p className="text-sm text-theme-text-secondary mt-2">
            Radar is configured with proxy authentication. Access it through your organization's auth proxy to authenticate.
          </p>
        </div>
      </div>
    </div>
  )
}

// Identity of the "page" a non-URL-backed peek drawer belongs to. Pathname alone
// is not enough: Applications keeps the list and an app's detail on the same
// `/applications` pathname and distinguishes them with `?app=`, so a Back from
// detail to list would otherwise leave the peek orphaned. Only `app` is included
// (not the whole query) so filter/tab/namespace churn doesn't close the peek.
function peekOwnerKey(pathname: string, search: string): string {
  return `${pathname}\n${new URLSearchParams(search).get('app') ?? ''}`
}

interface AppProps {
  manageDocumentTitle?: boolean
  documentTitleSuffix?: string
  onClusterLoadStateChange?: (state: ClusterLoadState) => void
}

function AppInner({ manageDocumentTitle = false, documentTitleSuffix, onClusterLoadStateChange }: AppProps) {
  useLayoutEffect(() => () => resetNavigationMap(), [])
  const navigate = useNavigate()
  const clearLinkedIssue = useClearLinkedIssue()
  const location = useLocation()
  const clearLocalGPUWorkloadsScope = useCallback((nextNamespaces?: string[]) => {
    const params = new URLSearchParams(location.search)
    if (!params.has('ns') && !params.has('scope')) return
    params.delete('ns')
    params.delete('scope')
    if (nextNamespaces !== undefined) {
      if (nextNamespaces.length > 0) params.set('namespaces', nextNamespaces.join(','))
      else params.delete('namespaces')
    }
    navigate({ pathname: location.pathname, search: params.toString(), hash: location.hash }, { replace: true, state: location.state })
  }, [location.pathname, location.search, location.hash, location.state, navigate])
  const navigationType = useNavigationType()
  const [searchParams, setSearchParams] = useSearchParams()
  const capabilities = useCapabilitiesContext()
  const openLocalTerminal = useOpenLocalTerminal()
  const navCustomization = useNavCustomization()
  const checksDisabled = navCustomization.disabledFeatures?.includes('checks') ?? false
  const trafficDisabled = navCustomization.disabledFeatures?.includes('traffic') ?? false
  // The AI panel is an absolute slot in the body frame (the column under the header):
  // it reserves a right gutter on the CONTENT only, so the navbar + nav rail stay
  // static. contentGutter is the docked panel width (0 when closed/overlay/maximized);
  // the page makes room only once the lazily loaded panel is there to fill it.
  const {
    open: diagnoseOpen,
    close: closeDiagnose,
    dismissForNavigation: dismissDiagnoseForNavigation,
    contentGutter: dockedPanelWidth,
    panelResizing: diagnoseResizing,
    maximized: diagnoseMaximized,
    fullWidthForced: diagnoseFillsViewport,
  } = useDiagnoseLayout()
  const [diagnoseMounted, setDiagnoseMounted] = useState(false)
  const contentGutter = diagnoseMounted ? dockedPanelWidth : 0
  // Only the docked panel slides out. Maximized, it is a page, and closing it
  // navigates to another one.
  const dockedDiagnose = useAnimatedUnmount(diagnoseOpen && !diagnoseMaximized, DURATION_NORMAL)
  const diagnoseWasDocked = useRef(false)
  if (diagnoseOpen) diagnoseWasDocked.current = !diagnoseMaximized
  // Hand off to a host-owned URL. The host's `onHostNavigate` (Radar Cloud's
  // cross-tree swap) navigates same-document so the chrome morphs instead of
  // cold-booting; without it we fall back to a hard `window.location` nav.
  const goHost = useCallback(
    (url: string) => {
      if (navCustomization.onHostNavigate) navCustomization.onHostNavigate(url)
      else window.location.assign(url)
    },
    [navCustomization],
  )
  // Resolve every host-takeover URL ONCE (memoized on navCustomization) so the
  // setMainView intercept, redirect effect, inline-view gating, and the cert
  // click handler all consume the SAME value — host
  // callbacks aren't guaranteed idempotent (scope / flags / signed URLs can
  // shift between calls). undefined = not taken over → Radar renders the view
  // itself.
  const takeover = useMemo(() => resolveFleetTakeovers(navCustomization), [navCustomization])
  const rightsizingTakeover = useMemo(
    () => isRightsizingScanPath(location.pathname)
      ? navCustomization.fleetTakeoverHref?.('rightsizing', location.search)
      : undefined,
    [navCustomization, location.pathname, location.search],
  )
  const { pinned: navRailPinned, togglePinned: toggleNavRailPinned } = useNavRailPinned()
  const embedded = navCustomization.embedded === true
  const showNavRail = !embedded
  // Drawers a screen opens itself (an Agent Substrate actor's) render in the same column as the
  // resource drawer, with its header height and docked-panel inset.
  const [drawerColumn, setDrawerColumn] = useState<HTMLDivElement | null>(null)
  const drawerHost = useMemo(() => ({ element: drawerColumn, headerHeight: embedded ? 0 : undefined, rightInset: contentGutter }), [drawerColumn, embedded, contentGutter])
  // Force the slim rail on narrow windows: a pinned 176px rail needs viewport
  // ≥976 to keep content above its ~800px floor (collapsed needs only ≥856).
  // Below 976 we render collapsed regardless of the pin preference — a
  // temporary responsive override that does NOT touch the persisted value, so
  // the user's pinned state returns when they widen again. Fly-out labels cover
  // the collapsed state, so the manual toggle is hidden here rather than left
  // inert (expanding would just re-breach the floor).
  const railForcedSlim = useMediaQuery('(max-width: 975px)')
  const navRailEffectivePinned = navRailPinned && !railForcedSlim

  // Auth check — detect if auth is enabled but user is not authenticated
  const { data: authMe, isPending: authMePending, error: authMeError } = useAuthMe()
  const identityRefusal = identityRefusalMessage(authMeError)

  // Restore navigation path after session-expiry re-auth redirect.
  // The stored value is basename-relative, but strip defensively anyway:
  // sessionStorage outlives app upgrades, so a value written by an older
  // version may still carry the basename — and navigate() re-applies the
  // basename, which would double it (/c/abc/c/abc/...). Trade-off: if a host
  // mounts the app at a basename that exactly equals an internal route (e.g.
  // /topology), this second strip eats the route and re-auth lands on home —
  // accepted, since a wrong-but-valid landing beats a doubled URL.
  useEffect(() => {
    const returnPath = sessionStorage.getItem('radar_return_path')
    if (returnPath) {
      sessionStorage.removeItem('radar_return_path')
      navigate(stripBasename(returnPath), { replace: true })
    }
  }, [navigate])

  // Initialize state from URL (unknown or legacy ?mode=traffic falls back to 'resources').
  const getInitialState = () => {
    const namespaces = namespacesFromSearch(searchParams)
    const rawMode = searchParams.get('mode')
    const topologyMode: TopologyMode =
      rawMode === 'architecture' || rawMode === 'resources' || rawMode === 'fleet'
        ? rawMode
        : 'resources'
    return {
      namespaces,
      topologyMode,
      // Default to namespace grouping when viewing all namespaces
      grouping: (searchParams.get('group') as GroupingMode) || (namespaces.length === 0 ? 'namespace' : 'none'),
    }
  }

  // Get mainView from URL path
  const mainView = getViewFromPath(location.pathname)
  const activeWorkspace = workspaceForView(mainView)
  const upgradeReadinessRoute = location.pathname.startsWith('/checks/upgrade')
  // Checks sub-routes a Cloud host's fleet Checks pages don't have, so they
  // render here even when the host takes over /checks.
  const localChecksRoute = upgradeReadinessRoute || location.pathname.startsWith('/checks/vulnerabilities')

  // Opt-in usage data. Embedded hosts own their own consent, so Radar never asks there.
  const usageData = useUsageData(!navCustomization.embedded)
  // A status cached by another screen must not start recording inside a host.
  useUsageRecording(usageView(location.pathname, mainView, upgradeReadinessRoute), navCustomization.embedded ? undefined : usageData.data)

  // The omnibar needs discovered plurals even before ResourcesView mounts.
  const { data: navApiResources } = useAPIResources()

  // View-aware namespace scope: disabled on cluster-scoped surfaces so the
  // chip isn't a dead control next to the cluster switcher.
  // A kind whose own list ignores the filter (Velero's) disables it too, once that list is what shows.
  const hostFeatures = useResourceHostFeatures()
  const { isPending: capabilitiesPending } = useCapabilities()
  const namespaceFilter = namespaceFilterDisabled(mainView, location.pathname, location.search, navApiResources,
    (kind) => resourceKindListNamespaceFilterTooltip(kind, hostFeatures, capabilitiesPending))

  // One URL-derived tab title for every view (see radarPageTitle). Driving it
  // from the URL — not the mounted component. Off unless the host opts in
  // (standalone passes manageDocumentTitle), so embedders keep title ownership.
  useDocumentTitle(manageDocumentTitle ? radarPageTitle(location.pathname, location.search, navApiResources) : null, documentTitleSuffix)

  // Workload slug after `/resources/` (defaults to `pods`). Bare `/resources` redirects to `/resources/pods`.
  const normalizedResourcesKindSlug = useMemo(() => {
    const m = location.pathname.match(/^\/resources(?:\/([^/]+))?/)
    const slug = m?.[1] ?? ''
    return slug || 'pods'
  }, [location.pathname])

  // Section memory and Resources filters are kept per cluster; inert until the context is known.
  const { data: clusterInfoData, isLoading: clusterInfoLoading } = useClusterInfo()
  const clusterContext = clusterInfoData?.context
  const viewMemory = useMemo(
    () => (clusterContext ? createViewMemory(`${getApiBase()}|${clusterContext}`) : undefined),
    [clusterContext],
  )
  const kindFilterStore = useMemo(
    () => (clusterContext ? createKindFilterStore(`${getApiBase()}|${clusterContext}`) : undefined),
    [clusterContext],
  )
  useEffect(() => {
    viewMemory?.record(mainView, location.pathname, location.search)
    if (mainView === 'resources') kindFilterStore?.recordLastKind(location.pathname, location.search)
  }, [viewMemory, kindFilterStore, mainView, location.pathname, location.search])
  const rememberedKindSearch = useMemo(
    () => kindFilterStore && ((kind: { name: string; group: string }) => kindFilterStore.get(kind.name, kind.group)),
    [kindFilterStore],
  )
  const saveKindFilters = useMemo(
    () => kindFilterStore && ((kind: { name: string; group: string }, search: string) => kindFilterStore.set(kind.name, kind.group, search)),
    [kindFilterStore],
  )

  // Canonical URL — `/resources` is not stable for bookmarks/sharing; normalize to
  // the last kind (hosts such as Radar Hub link to bare `/resources`), else Pods.
  useEffect(() => {
    const path = location.pathname.replace(/\/+$/, '') || '/'
    // Wait for the cluster so its last kind can be read; landing on Pods first would overwrite it.
    if (path !== '/resources' || clusterInfoLoading) return
    const current = new URLSearchParams(location.search)
    const onlyCrossView = [...current.keys()].every(key => (CROSS_VIEW_PARAMS as readonly string[]).includes(key))
    const destination = new URL((onlyCrossView && kindFilterStore?.lastKind()) || '/resources/pods', 'http://radar.invalid')
    current.forEach((value, key) => destination.searchParams.set(key, value))
    navigate(
      { pathname: destination.pathname, search: destination.search, hash: location.hash },
      { replace: true },
    )
  }, [location.pathname, location.search, location.hash, navigate, kindFilterStore, clusterInfoLoading])

  // Set mainView by navigating to the path
  const setMainView = useCallback((view: ExtendedMainView, params?: Record<string, string>) => {
    // Host takeover: fleet-shaped views (issues/gitops/checks) are owned by the
    // host's fleet pages. Hand straight to the host instead of navigating to
    // our own /<view> first — that intermediate hop mounts the view machinery
    // and flashes the "Opening…" splash before the redirect effect bounces out.
    // Skipping it makes the hand-off a single smooth cross-tree swap. (Direct
    // /<view> URL entry still funnels through the redirect effect below.)
    if (view === 'issues' || view === 'gitops' || view === 'checks') {
      const href = takeover[view]
      if (href) {
        goHost(href)
        return
      }
    }

    // Explicit params are a link with its own state; otherwise go back to where the user left this section.
    const remembered = params
      ? undefined
      : viewMemory?.sectionPath(view) ?? (view === 'resources' ? kindFilterStore?.lastKind() : undefined)
    if (remembered) {
      navigate(withCrossViewParams(remembered, location.search))
      return
    }

    const path = view === 'home' ? '/' : `/${view}`

    // Start fresh — keep only cross-view params, discard view-specific ones.
    // React Router owns navigation state. In embedded MemoryRouter mode the
    // browser URL intentionally does not change, so window.location is stale.
    const newParams = new URLSearchParams()
    const currentParams = new URLSearchParams(location.search)
    const globalNamespaces = currentParams.get('namespaces')
    if (globalNamespaces) {
      newParams.set('namespaces', globalNamespaces)
    }
    const diagnoseRun = currentParams.get('ai-run')
    if (diagnoseRun) {
      newParams.set('ai-run', diagnoseRun)
    }

    // Add any new params
    if (params) {
      for (const [key, value] of Object.entries(params)) {
        newParams.set(key, value)
      }
    }

    navigate({ pathname: path, search: newParams.toString() })
  }, [location.search, navigate, takeover, goHost, viewMemory, kindFilterStore])

  const whatsNewStatus = useWhatsNewStatus()
  const productHuntRailEntry = useProductHuntRailEntry()
  const gpusDisabled = navCustomization.disabledFeatures?.includes('gpus') ?? false
  const gpuWorkspaceFeature = useRadarFeature('gpuWorkspace')
  const archFeature = useRadarFeature('architecture')
  const { data: gpuDiscovery } = useGPUSidebarDiscovery({
    enabled: showNavRail && !gpusDisabled && gpuWorkspaceFeature.support !== 'unsupported',
  })
  const showGPUsInNav = !gpusDisabled && gpuWorkspaceFeature.support !== 'unsupported' && Boolean(gpuDiscovery?.discovered)

  const navigateToPath = useCallback((path: string) => {
    navigate(withCrossViewParams(path, location.search))
  }, [location.search, navigate])

  // The standalone rail expresses intent to leave the full-width investigations
  // page. Close it before routing so the destination is immediately visible;
  // docked investigations stay open across views as a persistent side panel.
  const handlePrimaryNavigate = useCallback((view: ExtendedMainView) => {
    navigateFromPrimaryRail(
      diagnoseOpen && diagnoseMaximized,
      dismissDiagnoseForNavigation,
      () => setMainView(view),
    )
  }, [diagnoseOpen, diagnoseMaximized, dismissDiagnoseForNavigation, setMainView])

  // Cloud (embedded) takes over the "fleet-shaped" per-cluster views with its
  // own fleet pages scoped to this cluster. In-app navigation hands off in
  // setMainView (above); direct /<view> URL entry funnels through the redirect
  // effect below. Both consume the memoized `takeover` resolved above. Standalone
  // OSS (no fleetTakeoverHref) is unaffected and renders the in-app view.
  //
  // Has the host claimed this view? View-shaped targets only ('certs' has no
  // Radar view — only its Home card consults `takeover`). Used to gate the
  // inline view render in favor of the "Opening…" splash.
  const isViewTakenOver = (view: ExtendedMainView): boolean =>
    (view === 'issues' || view === 'gitops' || view === 'checks') && !!takeover[view]
  // The host's URL for the CURRENT view, if taken over. Drives the redirect
  // effect and the "Opening…" splash.
  const viewTakeoverHref =
    (mainView === 'issues' || mainView === 'gitops' || mainView === 'checks') && !localChecksRoute
      ? takeover[mainView]
      : rightsizingTakeover
  useEffect(() => {
    if (viewTakeoverHref) {
      window.location.replace(viewTakeoverHref)
    }
  }, [viewTakeoverHref])

  const [namespaces, setNamespaces] = useState<string[]>(getInitialState().namespaces)
  // For large clusters: force SSE to reconnect with namespace filter
  const [forceNamespaceFilter, setForceNamespaceFilter] = useState<string[] | undefined>(undefined)
  const [selectedResource, setSelectedResource] = useState<SelectedResource | null>(null)
  const [drawerInitialTab, setDrawerInitialTab] = useState<'detail' | 'yaml'>('detail')
  const [selectedHelmRelease, setSelectedHelmRelease] = useState<SelectedHelmRelease | null>(null)
  const [topologyMode, setTopologyMode] = useState<TopologyMode>(getInitialState().topologyMode)
  // Sync topologyMode ONLY when the URL's ?mode= changes or when entering the topology
  // route (deep link, remembered viewMemory URL, or browser Back/Forward). Never overwrite
  // a manual button click before the URL writer effect commits the new query string.
  const urlTopologyMode = searchParams.get('mode')
  const prevUrlTopologyRef = useRef<{ mainView: typeof mainView; mode: string | null }>({
    mainView,
    mode: urlTopologyMode,
  })
  const pendingTopologyModeFromUrlRef = useRef<TopologyMode | null>(null)
  useEffect(() => {
    const prev = prevUrlTopologyRef.current
    prevUrlTopologyRef.current = { mainView, mode: urlTopologyMode }

    if (mainView !== 'topology') {
      pendingTopologyModeFromUrlRef.current = null
      return
    }
    if (pendingTopologyModeFromUrlRef.current === topologyMode) {
      pendingTopologyModeFromUrlRef.current = null
    }

    const enteredTopology = prev.mainView !== 'topology'
    const urlModeChanged = prev.mode !== urlTopologyMode
    if (enteredTopology || urlModeChanged) {
      const resolved: TopologyMode =
        urlTopologyMode === 'resources' || urlTopologyMode === 'architecture' || urlTopologyMode === 'fleet'
          ? urlTopologyMode
          : 'resources'
      if (resolved !== topologyMode) {
        pendingTopologyModeFromUrlRef.current = resolved
        setTopologyMode(resolved)
      }
    }
  }, [mainView, urlTopologyMode, topologyMode])
  const [groupingMode, setGroupingMode] = useState<GroupingMode>(getInitialState().grouping)
  const [showPolicyEffect, setShowPolicyEffect] = useState(false)
  // Topology filter state
  const [visibleKinds, setVisibleKinds] = useState<Set<NodeKind>>(() => new Set(DEFAULT_VISIBLE_KINDS))
  // Whether the user has chosen for ReplicaSets (their toggle, Show all, Hide
  // all). Until then the kind stays off, hiding the ReplicaSets that collapse
  // into a Deployment or Rollout, but standalone ones show.
  const [replicaSetsChosen, setReplicaSetsChosen] = useState(false)
  // Phones start with the filters collapsed to their icon rail: expanded, the
  // panel took two thirds of the width from the graph.
  const [filterSidebarCollapsed, setFilterSidebarCollapsed] = useState(
    () => typeof window !== 'undefined' && window.matchMedia(PHONE_MEDIA_QUERY).matches,
  )
  // Topology node-search → canvas focus request (nonce lets the same node re-focus)
  const [topologyFocus, setTopologyFocus] = useState<{ id: string; nonce: number } | null>(null)
  const [pickedPodGroupId, setPickedPodGroupId] = useState<string>()
  // Architecture → Resources neighborhood scope lives in React Router `location.state`
  // so Browser Back/Forward navigates seamlessly between Architecture and scoped K8s objects.
  // Scoped to the active cluster so Browser Back/Forward can never resurrect Cluster A's
  // neighborhood on Cluster B.
  const activeClusterKey = clusterContext ? `${getApiBase()}|${clusterContext}` : undefined
  const archK8sHistoryState = useMemo(
    () => readArchK8sHistoryState(location.state),
    [location.state],
  )
  const rawArchK8sScope: ArchK8sScope | null =
    mainView === 'topology' && topologyMode === 'resources'
      ? (archK8sHistoryState.archK8sScope ?? null)
      : null
  const archK8sScope: ArchK8sScope | null =
    rawArchK8sScope &&
    (!rawArchK8sScope.clusterKey ||
      (activeClusterKey !== undefined && rawArchK8sScope.clusterKey === activeClusterKey))
      ? rawArchK8sScope
      : null
  const archRestoreNonceRef = useRef(0)
  const archReturnSelectionByKeyRef = useRef<Map<string, string | null>>(new Map())
  const [restoreArchSelection, setRestoreArchSelection] = useState<{ nodeId: string | null; nonce: number } | null>(null)
  // Track CRD kinds that have been auto-added to visibleKinds so we don't override user toggles
  const seededCRDKindsRef = useRef<Set<string>>(new Set())

  // Topology live-update pause state
  const [topologyPaused, setTopologyPaused] = useState(false)
  const topologyPausedRef = useRef(false)
  topologyPausedRef.current = topologyPaused
  const desktopBlobDownload = useDesktopBlobDownload()
  const [displayedTopology, setDisplayedTopology] = useState<typeof topology>(null)
  const pendingTopologyRef = useRef<typeof topology>(null)

  // Help overlay state
  const [showHelp, setShowHelp] = useState(false)

  // Settings dialog state (deferred mount until first open so the chunk stays off startup)
  const [showSettings, setShowSettings] = useState(false)
  const [settingsLoaded, setSettingsLoaded] = useState(false)
  const [settingsSection, setSettingsSection] = useState<SettingsSectionId>('overview')
  const openSettings = useCallback((section: SettingsSectionId = 'overview') => {
    setSettingsSection(section)
    setSettingsLoaded(true)
    setShowSettings(true)
  }, [])

  // Listen for "open-settings" DOM event (used by MCPSetupDialog etc.)
  useEffect(() => {
    const handler = (event: Event) => {
      const section =
        (event as CustomEvent<{ section?: SettingsSectionId }>).detail?.section ??
        'overview'
      openSettings(section)
    }
    window.addEventListener('radar:open-settings', handler)
    return () => window.removeEventListener('radar:open-settings', handler)
  }, [openSettings])

  // Help → About Radar in the Windows desktop app (cmd/desktop/menu.go).
  const [aboutInfo, setAboutInfo] = useState<AboutInfo | null>(null)
  const [aboutLoaded, setAboutLoaded] = useState(false)
  useEffect(() => {
    const handler = (e: Event) => {
      setAboutLoaded(true)
      setAboutInfo((e as CustomEvent<AboutInfo>).detail)
    }
    window.addEventListener('radar:open-about', handler)
    return () => window.removeEventListener('radar:open-about', handler)
  }, [])

  // Listen for "open-local-terminal" DOM event — the AI surface is portaled above
  // the DockProvider, so it can't call useOpenLocalTerminal directly; it dispatches
  // this instead (mirrors the open-settings pattern).
  useEffect(() => {
    const handler = (e: Event) => {
      const { command, title } = (e as CustomEvent).detail ?? {}
      openLocalTerminal({ initialCommand: command, title })
    }
    window.addEventListener('radar:open-local-terminal', handler)
    return () => window.removeEventListener('radar:open-local-terminal', handler)
  }, [openLocalTerminal])

  // Diagnostics overlay state
  const [showDiagnostics, setShowDiagnostics] = useState(false)
  const [diagnosticsFocus, setDiagnosticsFocus] = useState<DiagnosticsFocus>()

  // The peek drawer "expanded" into a fullscreen overlay = ?full=1 with a selected
  // resource, on ANY view (resources list, topology graph, GitOps, Applications…) —
  // the underlying view stays mounted. URL-derived so Back/Forward/refresh behave
  // (non-list peeks aren't URL-backed, so refresh drops the overlay gracefully).
  // Used by the routing effects below; the render uses `expandedView` (gated on what
  // actually renders) — see further down.
  const drawerExpanded = !!selectedResource && searchParams.get('full') === '1'

  // On a phone there's no room for the side drawer: a resource detail is always full-screen.
  const isMobile = usePhoneLayout()
  // Views with a deliberate phone layout. On a phone every other view keeps
  // its desktop width and scrolls sideways rather than squeezing.
  const phoneScroll = isMobile && !PHONE_READY_VIEWS.has(mainView)
  // Investigations own their responsive panes. A narrow embedded window can
  // have a fine pointer (or a tablet keyboard); the host width is the boundary.
  const investigationFillsHost = embedded && (
    mainView === 'investigations' || (diagnoseOpen && (diagnoseMaximized || diagnoseFillsViewport))
  )

  // On a history Pop (back/forward) the URL is authoritative. The URL-write
  // effect, running with not-yet-synced state, would otherwise write the stale
  // state back and revert the Pop — and oscillate with the URL→state read
  // effect (infinite re-render, React #185, blank page). Suppress the writer
  // for the synchronous reconciliation burst after a Pop, then auto-clear (see
  // the arming effect) so later user-driven writes are never affected.
  const skipUrlWriteAfterPopRef = useRef(false)

  // Close resource drawer when the /resources route no longer matches the
  // selected drawer resource. This covers both in-view kind switches and
  // cross-kind navigations from expanded drawers (for example Node -> View Pods).
  const prevResourcesKindKeyRef = useRef<string | null>(null)
  // Owner-key (pathname + ?app) a non-URL-backed peek was opened on; see
  // navigateToResource and peekOwnerKey.
  const peekOwnerKeyRef = useRef<string | null>(null)
  // The router's location, readable from memoized callbacks. Never use
  // window.location for route comparisons: under a host basename (Radar Hub's
  // /c/<id>) it carries the prefix the router strips, and under the memory
  // router it is the host page's URL.
  const locationRef = useRef(location)
  locationRef.current = location
  const currentResourceKindSlug = normalizedResourcesKindSlug.toLowerCase()
  const currentResourceGroup = searchParams.get('apiGroup') ?? ''
  const selectedResourceKindSlug = selectedResource ? kindToPluralWithGroup(selectedResource.kind, selectedResource.group ?? '').toLowerCase() : ''
  const selectedResourceGroup = selectedResource?.group ?? ''
  const selectedResourceRouteMismatch = mainView === 'resources' && !!selectedResource && (
    selectedResourceKindSlug !== currentResourceKindSlug ||
    selectedResourceGroup !== currentResourceGroup
  )
  const resourcesKindRouteChanged = mainView === 'resources' &&
    prevResourcesKindKeyRef.current !== null &&
    prevResourcesKindKeyRef.current !== `${currentResourceGroup}/${currentResourceKindSlug}`

  // A peek opened outside /resources (topology, GitOps, Applications) carries no
  // URL backing, so the only signal that the page beneath it has navigated is
  // that its owner-key (pathname + ?app) no longer matches where it was opened.
  // Hiding it here, at render time, closes the orphan on Back without adding
  // another clearing effect. The /resources case is URL-backed and handled above;
  // an expanded drawer (drawerExpanded) only exists on /resources (?full=1), so it
  // is excluded here and never treated as an orphan.
  const peekRouteOrphaned = !!selectedResource && !drawerExpanded && mainView !== 'resources' &&
    peekOwnerKeyRef.current !== null &&
    peekOwnerKeyRef.current !== peekOwnerKey(location.pathname, location.search)

  // In Applications the inline WorkloadView (?workload) and the peek drawer are
  // mutually exclusive — never two detail surfaces at once. ?workload is the
  // single source of truth: while it's set the peek yields to the inline view.
  // (Opening a child peek from Applications clears ?workload, see onOpenResource.)
  const appsInlineWorkloadActive = mainView === 'applications' && searchParams.has('workload')

  const routeSelectedResource =
    (resourcesKindRouteChanged && selectedResourceRouteMismatch) || peekRouteOrphaned || appsInlineWorkloadActive
      ? null
      : selectedResource

  // Clear orphaned peek state after hiding it at render time, so browser
  // Forward back to the old owner URL doesn't revive a dismissed peek drawer.
  useEffect(() => {
    if (!peekRouteOrphaned) return
    peekOwnerKeyRef.current = null
    setSelectedResource(null)
  }, [peekRouteOrphaned])

  useEffect(() => {
    if (mainView !== 'resources') {
      prevResourcesKindKeyRef.current = null
      return
    }
    const key = `${currentResourceGroup}/${currentResourceKindSlug}`
    const prev = prevResourcesKindKeyRef.current
    prevResourcesKindKeyRef.current = key

    if (prev !== null && prev !== key && selectedResourceRouteMismatch) {
      setSelectedResource(null)
    }
  }, [mainView, currentResourceKindSlug, currentResourceGroup, selectedResourceRouteMismatch])

  // Animation hooks for smooth mount/unmount transitions
  const resourceDrawer = useAnimatedUnmount(!!routeSelectedResource, 300)
  const helmDrawer = useAnimatedUnmount(!!(mainView === 'helm' && selectedHelmRelease), 300)
  // Dialog-kind overlays wait their exit duration (shorter than the entrance);
  // drawers keep the symmetric slide.
  const helpOverlay = useAnimatedUnmount(showHelp, overlayExitMs('dialog'))
  const diagnosticsOverlay = useAnimatedUnmount(showDiagnostics, overlayExitMs('dialog'))

  // Hold last valid values so drawers can animate out before data disappears
  const lastResourceRef = useRef(routeSelectedResource)
  if (routeSelectedResource) lastResourceRef.current = routeSelectedResource
  const drawerResource = routeSelectedResource || lastResourceRef.current

  // Effective fullscreen state — keyed off the resource that's ACTUALLY rendering
  // (routeSelectedResource), not the raw selection, so an orphaned/mismatched peek
  // can't inert the shell with no visible drawer. ?full=1 on any view, or forced on
  // mobile (no room for a side drawer). Drives the inert backdrop + shortcut suppression.
  const expandedView = !!routeSelectedResource && (searchParams.get('full') === '1' || isMobile)
  useSuppressBaseShortcuts(expandedView)
  // Held value for the drawer's `expanded` prop so closing an expanded drawer slides
  // it out at full size instead of running a collapse morph mid-dismiss. Tracks the
  // live state while a resource is selected; frozen during the slide-out.
  const lastExpandedRef = useRef(expandedView)
  if (routeSelectedResource) lastExpandedRef.current = expandedView
  const drawerExpandedProp = routeSelectedResource ? expandedView : lastExpandedRef.current

  const lastHelmReleaseRef = useRef(selectedHelmRelease)
  if (selectedHelmRelease) lastHelmReleaseRef.current = selectedHelmRelease
  const drawerHelmRelease = selectedHelmRelease || lastHelmReleaseRef.current

  // Navigate to a resource — uses View Transitions cross-fade when drawer is already open
  const navigateToResource = useCallback((res: SelectedResource, tab: 'detail' | 'yaml' = 'detail') => {
    // Record the page this peek was opened on. Outside /resources the drawer is
    // not URL-backed, so this ref is what lets the render-time gate below close
    // the peek when the page under it changes (e.g. browser Back off a GitOps
    // detail page, or Applications detail → list via ?app). Read through the
    // ref so the value is current regardless of this callback's memoization.
    peekOwnerKeyRef.current = peekOwnerKey(locationRef.current.pathname, locationRef.current.search)
    const update = () => { setDrawerInitialTab(tab); setSelectedResource(res) }
    // Skip the cross-fade animation entirely on first open (no
    // `selectedResource`); otherwise route through
    // startViewTransitionSafe to swallow the InvalidStateError that
    // the API rejects with on rapid back-to-back navigations.
    // (SKY-833 bug 49)
    if (selectedResource) {
      startViewTransitionSafe(() => flushSync(update))
    } else {
      update()
    }
  }, [selectedResource])

  // Navigate from a detector finding (Audit / Issues) to the resources list for
  // its kind, opening the resource. Shared by both queues — the body was
  // duplicated verbatim at each render site. Encodes the opened resource in the
  // URL (?resource=ns/name) — the same deep-link shape the resources view
  // round-trips — so refresh/share keeps the drawer open instead of dropping it.
  const navigateToResourceList = useCallback((resource: SelectedResource, investigationRunID?: string | null) => {
    const pluralKind = kindToPluralWithGroup(resource.kind, resource.group ?? '')
    setSelectedResource({ ...resource, kind: pluralKind })
    const newParams = new URLSearchParams(searchParams)
    newParams.delete('kind')
    newParams.delete('mode')
    newParams.delete('group')
    newParams.delete('target')
    // Open as a normal drawer — never inherit a stale ?full=1/tab from an
    // expanded view we're navigating away from (only expand/drill set those).
    newParams.delete('full')
    newParams.delete('tab')
    newParams.set('resource', resource.namespace ? `${resource.namespace}/${resource.name}` : resource.name)
    if (resource.group) {
      newParams.set('apiGroup', resource.group)
    } else {
      newParams.delete('apiGroup')
    }
    if (investigationRunID === null) newParams.delete('ai-run')
    else if (investigationRunID) newParams.set('ai-run', investigationRunID)
    navigate({ pathname: `/resources/${pluralKind}`, search: newParams.toString() })
  }, [searchParams, navigate])

  const navigateToHelmRelease = useCallback((namespace: string, name: string, storageNamespace?: string, investigationRunID?: string | null, observed?: boolean, storageNotCollected?: boolean) => {
    const newParams = new URLSearchParams()
    const globalNamespaces = searchParams.get('namespaces')
    if (globalNamespaces) {
      newParams.set('namespaces', globalNamespaces)
    }
    newParams.set('release', `${namespace}/${name}`)
    if (storageNamespace) {
      newParams.set('releaseStorage', storageNamespace)
    }
    if (investigationRunID) newParams.set('ai-run', investigationRunID)
    setSelectedHelmRelease({ namespace, name, storageNamespace, observed, storageNotCollected })
    if (mainView === 'helm') {
      setSearchParams(newParams, { replace: true })
      return
    }
    navigate({ pathname: '/helm', search: newParams.toString() })
  }, [mainView, searchParams, navigate, setSearchParams])

  // From the Issues queue: special controller/manager subjects route to their
  // rich detail pages, not the generic resource drawer that's a dead-end for
  // them. Member resources (Pods, Services, …) fall through to resources.
  const navigateFromIssue = useCallback((resource: SelectedResource, investigationRunID?: string | null) => {
    if (resource.kind === 'HelmRelease' && resource.group === 'helm.sh' && resource.namespace) {
      navigateToHelmRelease(resource.namespace, resource.name, undefined, investigationRunID)
      return
    }
    const gitOpsPath = gitOpsRouteForResource({
      apiVersion: resource.group ? `${resource.group}/v1` : 'v1',
      kind: resource.kind,
      metadata: { namespace: resource.namespace ?? '', name: resource.name },
    })
    if (gitOpsPath) {
      const destination = new URL(withCrossViewParams(gitOpsPath, searchParams.toString()), window.location.origin)
      if (investigationRunID === null) destination.searchParams.delete('ai-run')
      else if (investigationRunID) destination.searchParams.set('ai-run', investigationRunID)
      navigate(`${destination.pathname}${destination.search}${destination.hash}`)
      return
    }
    navigateToResourceList(resource, investigationRunID)
  }, [navigate, navigateToHelmRelease, navigateToResourceList, searchParams])

  // Preserve active Architecture → K8s scope state when updating query params
  // (e.g. expanding/collapsing/closing the resource detail drawer over scoped Resources).
  const preservedTopologyState = useCallback(
    (opts?: { clearFromArchitecture?: boolean }) => {
      if (mainView !== 'topology' || topologyMode !== 'resources') return undefined
      const cur = locationRef.current.state
      if (!opts?.clearFromArchitecture || !cur || typeof cur !== 'object') return cur
      const obj = cur as Record<string, unknown>
      return obj.fromArchitecture ? { ...obj, fromArchitecture: false } : cur
    },
    [mainView, topologyMode],
  )

  // Collapse the over-list fullscreen back to the drawer = drop ?full=1 (and the
  // resource-scoped ?tab) in place. The button means "collapse THIS to a drawer"
  // regardless of how we got here (expand, deep link, or a drill trail), so it
  // scrubs rather than walking history — `navigate(-1)` would leave the app on a
  // deep link, or step back to the previous resource after a drill. Browser Back
  // keeps its own natural history walk (it pops the ?full=1 entry → collapse).
  const handleCollapseFromExpanded = useCallback(() => {
    const p = new URLSearchParams(searchParams)
    p.delete('full')
    p.delete('tab')
    setSearchParams(p, { replace: true, state: preservedTopologyState() })
  }, [searchParams, setSearchParams, preservedTopologyState])

  // Close the peek and drop any expand flags. Outside /resources the drawer isn't
  // URL-backed, so a lingering ?full=1/tab would make the next peek reopen
  // fullscreen instead of as a side drawer. (On /resources, ResourcesView's own
  // updateURL also scrubs these — deleting them here too is idempotent.)
  const closeDrawer = useCallback(() => {
    setSelectedResource(null)
    setDrawerInitialTab('detail')
    if (searchParams.has('full') || searchParams.has('tab')) {
      const p = new URLSearchParams(searchParams)
      p.delete('full')
      p.delete('tab')
      setSearchParams(p, { replace: true, state: preservedTopologyState() })
    }
  }, [searchParams, setSearchParams, preservedTopologyState])

  // Theme toggle for keyboard shortcut
  const { toggleTheme } = useTheme()

  const commandSwitch = useContextSwitchFlow()

  // Refs for dropdown components to trigger them via shortcuts
  const namespaceSwitcherRef = useRef<NamespaceSwitcherHandle>(null)
  const omnibarRef = useRef<OmnibarHandle>(null)

  const contextSwitcherRef = useRef<ContextSwitcherHandle>(null)

  // View switching keyboard shortcuts (see VIEW_SHORTCUT_KEYS in utils/viewShortcuts.ts)
  const views = viewShortcutViews(VIEW_SHORTCUT_KEYS, navCustomization.disabledFeatures)
  useRegisterShortcuts([
    ...views.map((view) => ({
      id: `view-${view}`,
      keys: VIEW_SHORTCUT_KEYS[view],
      description: `Go to ${view.charAt(0).toUpperCase() + view.slice(1)}`,
      category: 'Navigation' as const,
      scope: 'global' as const,
      handler: () => setMainView(view),
    })),
    {
      id: 'switch-namespace',
      keys: 'n',
      description: 'Switch namespace',
      category: 'Navigation' as const,
      scope: 'global' as const,
      handler: () => namespaceSwitcherRef.current?.open(),
    },
    {
      id: 'switch-context',
      keys: 'c',
      description: 'Switch context',
      category: 'Navigation' as const,
      scope: 'global' as const,
      handler: () => contextSwitcherRef.current?.open(),
    },
    {
      id: 'theme-toggle',
      keys: 't',
      description: 'Toggle dark/light theme',
      category: 'General' as const,
      scope: 'global' as const,
      handler: () => toggleTheme(),
    },
    {
      id: 'help-toggle',
      keys: '?',
      description: 'Show keyboard shortcuts',
      category: 'General' as const,
      scope: 'global' as const,
      // Radar owns the shortcut registry even in a chromeless embed, so its `?`
      // overlay is the one that actually lists the working shortcuts. The host
      // (Radar Hub) drives it from its own chrome by dispatching a `?` keydown —
      // it has no registry of its own to populate a competing overlay with.
      handler: () => setShowHelp(prev => !prev),
    },
    {
      id: 'command-palette',
      keys: 'Cmd+k',
      description: 'Search resources & commands',
      category: 'General' as const,
      scope: 'global' as const,
      allowInInputs: true,
      // Radar Hub owns its own omnibar.
      handler: () => { if (!embedded) omnibarRef.current?.focus() },
    },
    {
      id: 'diagnostics',
      keys: 'Ctrl+Shift+d',
      description: 'Open diagnostics',
      category: 'General' as const,
      scope: 'global' as const,
      allowInInputs: true,
      handler: () => { setDiagnosticsFocus(undefined); setShowDiagnostics(prev => !prev) },
    },
    // Settings exposes local-binary controls that don't apply to embedded hosts.
    // Register the shortcut only when standalone (matching the gear button) —
    // `enabled: false` would still list it in the `?` help overlay, which shows
    // all registered shortcuts regardless of enabled state.
    ...(showNavRail
      ? [{
          id: 'open-settings',
          keys: 'g s',
          description: 'Open settings',
          category: 'General' as const,
          scope: 'global' as const,
          handler: () => openSettings(),
        }]
      : []),
  ])

  // Separate registration for help-close — its `enabled` changes with showHelp,
  // and keeping it in the batch above would cause all stable shortcuts to churn.
  useRegisterShortcut({
    id: 'help-close',
    keys: 'Escape',
    description: 'Close overlay',
    category: 'General',
    scope: 'global',
    handler: () => setShowHelp(false),
    enabled: showHelp,
  })

  // Compute effective grouping mode:
  // - All namespaces: must use 'namespace' or 'app' (no 'none')
  // - Single/specific namespaces with 'none': use 'namespace' internally but hide header
  const hasNamespaceFilter = namespaces.length > 0
  const effectiveGroupingMode: GroupingMode = useMemo(() => {
    if (!hasNamespaceFilter && groupingMode === 'none') {
      // All namespaces view - force namespace grouping
      return 'namespace'
    }
    if (hasNamespaceFilter && groupingMode === 'none') {
      // Filtered namespaces with "no grouping" - use namespace grouping for layout
      return 'namespace'
    }
    return groupingMode
  }, [hasNamespaceFilter, groupingMode])

  // Hide group header when viewing a single namespace with namespace grouping —
  // the namespace name is already shown in the breadcrumb/picker. Preserve headers
  // for app/label grouping so those group boundaries remain visible.
  const hideGroupHeader =
    (namespaces.length === 1 ||
      (topologyMode === 'resources' && archK8sScope !== null && archK8sScope.namespaces.length <= 1)) &&
    effectiveGroupingMode === 'namespace'

  // Fetch available namespaces
  const { data: availableNamespaces, error: availableNamespacesError } = useNamespaces()

  // This tab's namespace pick plus the picker's source list (see
  // utils/namespacePick). Loaded eagerly so the picker can render its current
  // state without showing the multi-select fallback during the initial fetch.
  const { data: namespaceScope } = useNamespaceScope()

  // Context switch state
  const { isSwitching, dismissed, setDismissed, failedSwitch, setFailedSwitch, targetContext, progressMessage, updateProgress, endSwitch, takeOpenAfterSwitch } = useContextSwitch()

  // Connection state (for graceful startup)
  const { connection, contextSwitch, retry: retryConnection, isRetrying, updateFromSSE: updateConnectionFromSSE } = useConnection()

  // The app's content surface is ready to show: auth resolved, not mid context-
  // switch, and the cluster connection is live. The main content area gates on
  // exactly this, and so do the overlay drawers — otherwise a deep-link/refresh
  // with `?resource=`/`?release=` renders the drawer on top of the connecting/
  // switching splash, pushing the centered loading logo off-center and showing an
  // empty drawer over a not-yet-loaded view. Gating both on the SAME readiness so
  // a drawer only ever sits over a real content surface.
  const contentReady = !isSwitching && !authMePending && !identityRefusal &&
    !(authMe?.authEnabled && !authMe?.username) && connection.state === 'connected' && !failedSwitch

  // Fetched once the page has settled, so the first open starts at the click
  // instead of waiting for the chunk.
  useEffect(() => {
    if (!contentReady) return
    const preload = () => {
      for (const overlay of [ResourceDetailDrawer, HelmReleaseDrawer, ShortcutHelpOverlay, DiagnosticsOverlay]) overlay.preload()
    }
    // Safari has no requestIdleCallback.
    if (!('requestIdleCallback' in window)) {
      const timer = setTimeout(preload, 500)
      return () => clearTimeout(timer)
    }
    const idle = requestIdleCallback(preload, { timeout: 2000 })
    return () => cancelIdleCallback(idle)
  }, [contentReady])

  // The last context that was connected, so a screen about a cluster that
  // won't connect can offer a way back to it.
  const [lastConnectedContext, setLastConnectedContext] = useState<string | null>(null)
  useEffect(() => {
    if (connection.state === 'connected' && connection.context) setLastConnectedContext(connection.context)
  }, [connection.state, connection.context])
  // A refused switch belongs to the source connection at the time of refusal.
  // A reconnect or a switch in another tab supersedes that screen.
  const failedSwitchFrom = useRef<{ context: string; state: typeof connection.state } | undefined>(undefined)
  useEffect(() => {
    if (!failedSwitch) {
      failedSwitchFrom.current = undefined
      return
    }
    failedSwitchFrom.current ??= { context: connection.context, state: connection.state }
    if (connection.state !== failedSwitchFrom.current.state || connection.context !== failedSwitchFrom.current.context) setFailedSwitch(null)
  }, [failedSwitch, connection.state, connection.context, setFailedSwitch])

  // Progressive shell during the initial informer sync: once the server
  // publishes per-kind sync progress, render the app instead of the splash.
  // Resource views serve kinds as they become ready; everything else shows
  // the sync progress panel until 'connected'.
  const shellDuringSync = !isSwitching && !authMePending && !identityRefusal &&
    !(authMe?.authEnabled && !authMe?.username) &&
    connection.state === 'connecting' && !!connection.syncStatus?.kinds?.length
  const viewsSyncGated = shellDuringSync && mainView !== 'resources'

  const { clusterLoadState, showHomeClusterLoadFallback, clusterLoadInitial } = useClusterLoadState({
    namespaces,
    mainView,
    chromeless: embedded,
    contentReady,
    onClusterLoadStateChange,
  })
  // Suppress the topbar warmup label during the initial dashboard fetch only on
  // Home, where the center "Loading dashboard…" splash already covers it. Off
  // Home there's no splash, so keep the label as the only text cue.
  const showClusterWarmupLabel = clusterLoadState.loading && !(clusterLoadInitial && mainView === 'home')

  // Query client for cache invalidation
  const queryClient = useQueryClient()

  // SSE-driven cache invalidation, split into two cadences so constant status
  // churn on large clusters doesn't force the *expensive* queries (big resource
  // lists + dashboard) to refetch every 3s. The core distinction: add/delete
  // changes what rows/counts exist (membership — keep fast); update is mostly
  // status/restart/health noise that can fire constantly on a 10k-pod cluster
  // and shouldn't drag a giant list onto a 3s cadence.
  //
  //   FAST (3s): detail drawer for any change (one cheap mounted object), and
  //     on add/delete: the list, counts, and dashboard. GitOps + cert keep
  //     their existing every-batch behavior — Phase 2 makes GitOps relevance-aware.
  //   SLOW (15s): list + dashboard for kinds with update churn. A kind that also
  //     had an add/delete in the window gets refreshed by both tiers (an extra
  //     refetch per 15s at most) — that's fine and avoids a stale-list bug:
  //     deduping by "was structural this window" would wrongly suppress an
  //     update that arrived *after* the fast structural flush already ran.
  const fastInvalidationRef = useRef<{
    changedKinds: Set<string>   // every changed kind (any op) → detail drawer
    changedObjects: Set<string> // resourceEventKey of every event → detail views that got a 404
    structuralKinds: Set<string> // add/delete kinds → list membership + counts + dashboard
    environmentNamespaces: Set<string>
    environmentPods: Map<string, Set<string>>
    vpaEvents: VPAEvent[]
    secretsChanged: boolean
    apiBase: string
    timer: number | null
  }>({ changedKinds: new Set(), changedObjects: new Set(), structuralKinds: new Set(), environmentNamespaces: new Set(), environmentPods: new Map(), vpaEvents: [], secretsChanged: false, apiBase: getApiBase(), timer: null })
  const cnpgInvalidationPendingRef = useRef(false)
  const veleroInvalidationPendingRef = useRef(false)
  const longhornInvalidationPendingRef = useRef(false)
  const kagentInvalidationPendingRef = useRef(false)
  const gpusInvalidationPendingRef = useRef(false)
  const gpusDiscoveryInvalidationPendingRef = useRef(false)
  const mainViewRef = useRef(mainView)
  mainViewRef.current = mainView
  // Traefik route facts scan every visible IngressRoute per request, so an open
  // drawer refreshes at most once per batch of this length.
  const traefikInvalidationRef = useRef<{ timer: number | null }>({ timer: null })
  const slowInvalidationRef = useRef<{
    updatedKinds: Set<string>    // update-only churn → throttled list + dashboard
    vpaUpdates: Map<string, Set<string>> // VPA status updates by group → scoped list refresh
    gitopsRowsChanged: boolean   // Argo/Flux row and source kinds → GitOps table rows
    gitopsCountsChanged: boolean // add/delete in a GitOps group → GitOps table totals
    apiBase: string
    timer: number | null
  }>({ updatedKinds: new Set(), vpaUpdates: new Map(), gitopsRowsChanged: false, gitopsCountsChanged: false, apiBase: getApiBase(), timer: null })
  const timelineInvalidationRef = useRef<{ timer: number | null }>({ timer: null })
  const gitopsEventsInvalidationRef = useRef<{ namespaces: Set<string>; timer: number | null }>({
    namespaces: new Set(),
    timer: null,
  })
  const gitopsInsightsInvalidatorRef = useRef<GitOpsInsightsInvalidator | null>(null)
  if (!gitopsInsightsInvalidatorRef.current) {
    gitopsInsightsInvalidatorRef.current = createGitOpsInsightsInvalidator()
  }
  const workloadSourceInvalidatorRef = useRef<WorkloadSourceInvalidator | null>(null)
  if (!workloadSourceInvalidatorRef.current) {
    workloadSourceInvalidatorRef.current = createWorkloadSourceInvalidator()
  }
  const vpaInvalidatorRef = useRef<VPAInvalidator | null>(null)
  if (!vpaInvalidatorRef.current) {
    vpaInvalidatorRef.current = createVPAInvalidator()
  }

  const handleK8sEvent = useCallback((event: K8sEvent) => {
    // The timeline consumes every frame — including the K8s Event kind the
    // resource tiers skip below (warnings like BackOff are timeline content).
    // Its own trailing throttle keeps the live view fresh within seconds
    // while batching bursts into one refetch; the 60s poll on useChanges
    // remains the no-SSE fallback.
    const tl = timelineInvalidationRef.current
    if (tl.timer === null) {
      tl.timer = window.setTimeout(() => {
        queryClient.invalidateQueries({ queryKey: ['changes'] })
        // The ring-and-delta timeline path: an invalidation costs one ~KB
        // cursor delta, so SSE keeps the timeline fresh within seconds and
        // the hook's 10s poll remains the no-SSE fallback.
        queryClient.invalidateQueries({ queryKey: ['timeline-ring'] })
        timelineInvalidationRef.current = { timer: null }
      }, 5000)
    }

    // Skip K8s Event kind for generic resource tiers — informational, not
    // resource mutations. Mark any inactive cached gitops-insights queries in
    // this namespace stale immediately (zero network cost until remount), and
    // when a GitOps detail view is mounted schedule a 5s trailing non-cancelling
    // refresh for matching active queries so Argo/Flux Activity events stay live.
    if (event.kind === 'Event') {
      if (event.namespace) {
        gitopsInsightsInvalidatorRef.current?.markInactiveStale(
          queryClient,
          (q) => matchesGitOpsInsightEventNamespace(q.queryKey, event.namespace!),
        )
        if (mainViewRef.current === 'gitops') {
          const hasMatchingActiveInsight = queryClient
            .getQueryCache()
            .findAll({ queryKey: ['gitops-insights'], type: 'active' })
            .some((q) => matchesGitOpsInsightEventNamespace(q.queryKey, event.namespace!))
          if (hasMatchingActiveInsight) {
            const pending = gitopsEventsInvalidationRef.current
            pending.namespaces.add(event.namespace)
            if (pending.timer === null) {
              pending.timer = window.setTimeout(() => {
                const nsSet = new Set(gitopsEventsInvalidationRef.current.namespaces)
                gitopsEventsInvalidationRef.current = { namespaces: new Set(), timer: null }
                gitopsInsightsInvalidatorRef.current?.invalidate(
                  queryClient,
                  (q) => matchesGitOpsInsightEventNamespace(q.queryKey, nsSet),
                )
              }, 5000)
            }
          }
        }
      }
      return
    }

    workloadSourceInvalidatorRef.current?.handleEvent(queryClient, event)

    const kind = kindToPluralWithGroup(event.kind, event.group ?? '')
    const structural = event.operation === 'add' || event.operation === 'delete'
    const applicationWorkload = ['deployments', 'statefulsets', 'daemonsets', 'rollouts'].includes(kind)

    if (event.group?.endsWith('.cnpg.io')) cnpgInvalidationPendingRef.current = true
    if (event.group === 'velero.io') veleroInvalidationPendingRef.current = true
    if (event.group === 'longhorn.io') longhornInvalidationPendingRef.current = true
    if (event.group === 'api.kagent.dev' || event.kind === 'Namespace') kagentInvalidationPendingRef.current = true
    if (
      mainViewRef.current === 'gpus' &&
      (event.kind === 'Node' ||
        (structural && (event.kind === 'Pod' || applicationWorkload || event.kind === 'Job' || event.kind === 'JobSet' || event.kind === 'RayCluster')) ||
        event.group === 'kueue.x-k8s.io' ||
        event.group === 'resource.k8s.io')
    ) {
      gpusInvalidationPendingRef.current = true
    }
    if (structural && (event.kind === 'Node' || event.group === 'resource.k8s.io')) {
      gpusDiscoveryInvalidationPendingRef.current = true
    }

    const currentApiBase = getApiBase()
    const fast = fastInvalidationRef.current
    const slow = slowInvalidationRef.current
    if (fast.timer === null) fast.apiBase = currentApiBase
    if (slow.timer === null) slow.apiBase = currentApiBase
    if (kind === 'verticalpodautoscalers') {
      const vpaGroup = event.group || 'autoscaling.k8s.io'
      fast.vpaEvents.push({ group: vpaGroup, namespace: event.namespace ?? '', name: event.name, structural })
      if (!structural) {
        let nsSet = slow.vpaUpdates.get(vpaGroup)
        if (!nsSet) {
          nsSet = new Set()
          slow.vpaUpdates.set(vpaGroup, nsSet)
        }
        nsSet.add(event.namespace ?? '')
      }
    } else {
      fast.changedKinds.add(kind)
      fast.changedObjects.add(resourceEventKey(kind, event.namespace ?? '', event.name))
      if (structural) fast.structuralKinds.add(kind)
      if (!structural || applicationWorkload) slow.updatedKinds.add(kind)
    }
    if (kind === 'secrets') fast.secretsChanged = true
    if ((kind === 'configmaps' || kind === 'secrets') && event.namespace) fast.environmentNamespaces.add(event.namespace)
    if (kind === 'pods' && event.namespace && event.name) {
      const names = fast.environmentPods.get(event.namespace) ?? new Set<string>()
      names.add(event.name)
      fast.environmentPods.set(event.namespace, names)
    }

    const gitops = gitopsTableChange(event.kind, event.group, event.operation)
    if (gitops.rows) slow.gitopsRowsChanged = true
    if (gitops.counts) slow.gitopsCountsChanged = true

    // FAST tier — membership-sensitive + cheap, bounded 3s latency.
    if (fast.timer === null) {
      fast.timer = window.setTimeout(() => {
        const f = fastInvalidationRef.current
        const apiBase = f.apiBase
        const vpaOwnerNamespaces = new Set(
          f.vpaEvents
            .filter((e) => (!e.group || e.group === 'autoscaling.k8s.io') && e.namespace)
            .map((e) => e.namespace),
        )
        for (const k of f.changedKinds) {
          // Open detail drawers stay live; a deleted one is left alone unless
          // an event names it. Live VPA owners handled by vpaInvalidatorRef in
          // the same batch skip generic cancellation and refresh once below.
          queryClient.invalidateQueries({
            queryKey: ['resource', k],
            predicate: (q) => {
              if (!refetchOnResourceEvents(q, k, f.changedObjects, apiBase)) return false
              for (const ns of vpaOwnerNamespaces) {
                if (isVPAOwnerQueryInNamespace(q, ns, apiBase)) return false
              }
              return true
            },
          })
        }
        for (const k of f.structuralKinds) {
          queryClient.invalidateQueries({ queryKey: ['resources', k] }) // list membership changed
        }
        if (f.structuralKinds.has('services')) {
          queryClient.invalidateQueries({ queryKey: ['service-pod-counts'] })
        }
        const hasStructural = f.structuralKinds.size > 0 || f.vpaEvents.some((e) => e.structural)
        if (hasStructural) {
          queryClient.invalidateQueries({ queryKey: ['resource-counts'] })
          queryClient.invalidateQueries({ queryKey: ['dashboard'] })
        }
        if (f.secretsChanged) {
          queryClient.invalidateQueries({ queryKey: ['secret-cert-expiry'] })
        }
        for (const namespace of f.environmentNamespaces) {
          queryClient.invalidateQueries({ queryKey: ['pod-environment', namespace] })
        }
        for (const [namespace, names] of f.environmentPods) {
          for (const name of names) {
            queryClient.invalidateQueries({ queryKey: ['pod-environment', namespace, name] })
          }
        }
        if (f.vpaEvents.length > 0) {
          vpaInvalidatorRef.current?.invalidate(queryClient, f.vpaEvents, apiBase)
        }
        // GitOps behavior unchanged from before — refreshes every batch when a
        // GitOps view is mounted (Phase 2 will make this relevance-aware).
        queryClient.invalidateQueries({ queryKey: ['gitops-tree'] })
        gitopsInsightsInvalidatorRef.current?.invalidate(queryClient)
        if (cnpgInvalidationPendingRef.current) {
          cnpgInvalidationPendingRef.current = false
          queryClient.invalidateQueries({ queryKey: ['cnpg', 'workspace'] })
        }
        if (veleroInvalidationPendingRef.current) {
          veleroInvalidationPendingRef.current = false
          queryClient.invalidateQueries({ queryKey: ['velero', 'workspace'] })
          queryClient.invalidateQueries({ queryKey: ['velero', 'schedule-activity'] })
        }
        if (longhornInvalidationPendingRef.current) {
          longhornInvalidationPendingRef.current = false
          queryClient.invalidateQueries({ queryKey: ['longhorn', 'workspace'] })
        }
        if (kagentInvalidationPendingRef.current) {
          kagentInvalidationPendingRef.current = false
          queryClient.invalidateQueries({ queryKey: ['kagent', 'workspace'] })
          queryClient.invalidateQueries({ queryKey: ['substrate', getApiBase()], predicate: q => q.queryKey[3] === 'kagent-summary' })
        }
        if (gpusInvalidationPendingRef.current) {
          gpusInvalidationPendingRef.current = false
          queryClient.invalidateQueries({ queryKey: ['gpus', 'workspace'] })
          queryClient.invalidateQueries({ queryKey: ['gpus', 'devices'] })
          queryClient.invalidateQueries({ queryKey: ['gpus', 'workloads'] })
        }
        if (gpusDiscoveryInvalidationPendingRef.current) {
          gpusDiscoveryInvalidationPendingRef.current = false
          queryClient.invalidateQueries({ queryKey: ['gpus', 'sidebar'] })
        }
        if (hasStructural && !topologyPausedRef.current) {
          queryClient.invalidateQueries({ queryKey: ['architecture', apiBase] }, { cancelRefetch: false })
        }
        fastInvalidationRef.current = { changedKinds: new Set(), changedObjects: new Set(), structuralKinds: new Set(), environmentNamespaces: new Set(), environmentPods: new Map(), vpaEvents: [], secretsChanged: false, apiBase: getApiBase(), timer: null }
      }, 3000)
    }

    // Traefik route facts join routes, Middlewares, Services, Pods and Secrets;
    // only an open drawer's query refetches.
    if (traefikInvalidationRef.current.timer === null) {
      traefikInvalidationRef.current.timer = window.setTimeout(() => {
        traefikInvalidationRef.current = { timer: null }
        queryClient.invalidateQueries({ queryKey: ['traefik'] })
      }, 15000)
    }

    // SLOW tier — throttle expensive status churn. Workload membership changes
    // also pass through here so the Applications refetch lands after its cache TTL.
    if ((!structural || applicationWorkload || gitops.rows || gitops.counts) && slow.timer === null) {
      slow.timer = window.setTimeout(() => {
        const s = slowInvalidationRef.current
        for (const k of s.updatedKinds) {
          queryClient.invalidateQueries({ queryKey: ['resources', k] })
        }
        // A changed selector picks other pods.
        if (s.updatedKinds.has('services')) {
          queryClient.invalidateQueries({ queryKey: ['service-pod-counts'] })
        }
        if (s.vpaUpdates.size > 0) {
          vpaInvalidatorRef.current?.invalidateLists(queryClient, s.vpaUpdates, s.apiBase)
        }
        if ([...s.updatedKinds].some((k) => ['deployments', 'statefulsets', 'daemonsets', 'rollouts'].includes(k))) {
          queryClient.invalidateQueries({ queryKey: ['applications'] })
        }
        if (s.gitopsRowsChanged) queryClient.invalidateQueries({ queryKey: ['gitops-rows-main'] })
        if (s.gitopsCountsChanged) queryClient.invalidateQueries({ queryKey: ['gitops-resource-counts'] })
        queryClient.invalidateQueries({ queryKey: ['dashboard'] }) // health reflects status updates
        slowInvalidationRef.current = { updatedKinds: new Set(), vpaUpdates: new Map(), gitopsRowsChanged: false, gitopsCountsChanged: false, apiBase: getApiBase(), timer: null }
      }, 15000)
    }
  }, [queryClient])

  // Clear pending invalidation timers on unmount. Reset the refs (not just
  // clearTimeout) so a same-instance remount doesn't inherit a non-null timer
  // id — handleK8sEvent only schedules when timer === null, so a stale id would
  // silently wedge all further SSE-driven invalidation.
  useEffect(() => () => {
    if (fastInvalidationRef.current.timer !== null) clearTimeout(fastInvalidationRef.current.timer)
    if (slowInvalidationRef.current.timer !== null) clearTimeout(slowInvalidationRef.current.timer)
    if (timelineInvalidationRef.current.timer !== null) clearTimeout(timelineInvalidationRef.current.timer)
    if (gitopsEventsInvalidationRef.current.timer !== null) clearTimeout(gitopsEventsInvalidationRef.current.timer)
    if (traefikInvalidationRef.current.timer !== null) clearTimeout(traefikInvalidationRef.current.timer)
    traefikInvalidationRef.current = { timer: null }
    fastInvalidationRef.current = { changedKinds: new Set(), changedObjects: new Set(), structuralKinds: new Set(), environmentNamespaces: new Set(), environmentPods: new Map(), vpaEvents: [], secretsChanged: false, apiBase: getApiBase(), timer: null }
    slowInvalidationRef.current = { updatedKinds: new Set(), vpaUpdates: new Map(), gitopsRowsChanged: false, gitopsCountsChanged: false, apiBase: getApiBase(), timer: null }
    timelineInvalidationRef.current = { timer: null }
    gitopsEventsInvalidationRef.current = { namespaces: new Set(), timer: null }
    gitopsInsightsInvalidatorRef.current?.reset()
    workloadSourceInvalidatorRef.current?.reset()
    vpaInvalidatorRef.current?.reset()
  }, [])

  // SSE connection for real-time updates — no namespace filter for small/medium clusters (frontend filters).
  // forceNamespaceFilter is only set for large clusters that require server-side filtering.
  // The context this tab's views were last reset for.
  const shownContextRef = useRef<string | null>(null)
  const { topology, topologyStatus, connected: eventStreamConnected, connecting: eventStreamConnecting, reconnect: reconnectEventStream, applyContextChange } = useEventSource('resources', {
    onContextSwitchComplete: endSwitch,
    onContextSwitchProgress: updateProgress,
    onContextChanged: (context) => {
      shownContextRef.current = context
      resetNavigationMap()

      // Reconnects also emit context_changed. Preserve only this context's drain record.
      refreshQueriesAfterReconnect(queryClient, connection.context, context)

      // Cancel any pending SSE-driven invalidation — old cluster's events are irrelevant
      if (fastInvalidationRef.current.timer !== null) clearTimeout(fastInvalidationRef.current.timer)
      if (slowInvalidationRef.current.timer !== null) clearTimeout(slowInvalidationRef.current.timer)
      if (timelineInvalidationRef.current.timer !== null) clearTimeout(timelineInvalidationRef.current.timer)
      if (gitopsEventsInvalidationRef.current.timer !== null) clearTimeout(gitopsEventsInvalidationRef.current.timer)
      fastInvalidationRef.current = { changedKinds: new Set(), changedObjects: new Set(), structuralKinds: new Set(), environmentNamespaces: new Set(), environmentPods: new Map(), vpaEvents: [], secretsChanged: false, apiBase: getApiBase(), timer: null }
      slowInvalidationRef.current = { updatedKinds: new Set(), vpaUpdates: new Map(), gitopsRowsChanged: false, gitopsCountsChanged: false, apiBase: getApiBase(), timer: null }
      timelineInvalidationRef.current = { timer: null }
      gitopsEventsInvalidationRef.current = { namespaces: new Set(), timer: null }
      gitopsInsightsInvalidatorRef.current?.reset()
      workloadSourceInvalidatorRef.current?.reset()
      vpaInvalidatorRef.current?.reset()

      // Close any open drawers/overlays — old cluster's resources don't exist on the new one
      // (?full=1 is cleared by the URL reset below).
      setSelectedResource(null)
      setSelectedHelmRelease(null)

      // Reset resource-specific params while retaining the durable investigation
      // focus. Diagnose resolves runs by id and owns whether the focused run is
      // still readable after the context switch.
      const openAfter = takeOpenAfterSwitch(context)
      if (openAfter) {
        // The switch was made to open this resource on the new cluster; the
        // page it was requested from belongs to the old one.
        setSelectedResource(openAfter)
        const params = new URLSearchParams()
        params.set('resource', openAfter.namespace ? `${openAfter.namespace}/${openAfter.name}` : openAfter.name)
        if (openAfter.group) params.set('apiGroup', openAfter.group)
        navigate({ pathname: `/resources/${openAfter.kind}`, search: params.toString() }, { replace: true })
      } else if (isInvestigationWorkspacePath(location.pathname)) {
        navigate(
          {
            pathname: location.pathname,
            search: investigationWorkspaceSearch(location.search),
          },
          { replace: true, state: stripArchK8sHistoryState(location.state) },
        )
      } else {
        const nextParams = new URLSearchParams()
        const diagnoseRun = new URLSearchParams(location.search).get('ai-run')
        if (diagnoseRun) nextParams.set('ai-run', diagnoseRun)
        for (const [key, value] of workspaceContextSwitchSearch(location.pathname, new URLSearchParams(location.search))) nextParams.set(key, value)
        navigate(
          { pathname: location.pathname, search: nextParams.toString() },
          { replace: true, state: stripArchK8sHistoryState(location.state) },
        )
      }

      // Auto-unpause so the new cluster's topology loads immediately
      setDisplayedTopology(null)
      setTopologyPaused(false)
      pendingTopologyRef.current = null
      archReturnSelectionByKeyRef.current.clear()
      setRestoreArchSelection(null)
    },
    onConnectionStateChange: updateConnectionFromSSE,
    onDeferredReady: () => {
      // Deferred informers (secrets, events, configmaps, etc.) have finished syncing.
      // Refetch dashboard so counts, warning events, and cert health fill in, and
      // fetched graphs, which only the Topology screen gets streamed.
      queryClient.invalidateQueries({ queryKey: ['dashboard'] })
      queryClient.invalidateQueries({ queryKey: ['topology'] })
      queryClient.invalidateQueries({ queryKey: ['architecture', getApiBase()] }, { cancelRefetch: false })
      queryClient.invalidateQueries({ queryKey: ['gitops-insights'] })
    },
    onK8sEvent: handleK8sEvent,
  }, forceNamespaceFilter, showPolicyEffect, mainView === 'topology' && topologyMode !== 'architecture')

  useContextSwitchOutcome(applyContextChange)
  useResetViewsOnContextChange(connection.state, connection.context, shownContextRef, applyContextChange)

  const gitopsDetailNamespace = mainView === 'gitops' ? gitopsDetailNamespaceFromPath(location.pathname) : null

  // On large clusters (where the server requires namespace filtering), keep
  // SSE's server-side filter in lockstep with the user's namespace pick.
  // Without this, header switches and deep-link loads can leave SSE filtered
  // to a stale namespace while sidebar/topology show a different one. Small
  // clusters never set forceNamespaceFilter and skip this path entirely.
  useEffect(() => {
    const isLarge = forceNamespaceFilter !== undefined || topologyStatus?.requiresNamespaceFilter === true
    if (!isLarge) return
    const scopedNamespaces =
      topologyMode === 'resources' && archK8sScope ? archK8sScope.namespaces : []
    const baseTargetNamespaces =
      scopedNamespaces.length > 0
        ? Array.from(new Set([...namespaces, ...scopedNamespaces]))
        : namespaces
    // GitOps detail views deliberately ignore the UI namespace filter; include
    // the viewed root's namespace while SSE is narrowed so root events stay live.
    const targetNamespaces =
      baseTargetNamespaces.length > 0 && gitopsDetailNamespace
        ? Array.from(new Set([...baseTargetNamespaces, gitopsDetailNamespace]))
        : baseTargetNamespaces
    if (targetNamespaces.length === 0) {
      setForceNamespaceFilter(prev => (prev === undefined ? prev : undefined))
      return
    }
    setForceNamespaceFilter(prev => {
      const cur = prev ? [...prev].sort() : []
      const next = [...targetNamespaces].sort()
      if (cur.length === next.length && cur.every((ns, i) => ns === next[i])) return prev
      return [...targetNamespaces]
    })
  }, [namespaces, forceNamespaceFilter, topologyStatus?.requiresNamespaceFilter, topologyMode, archK8sScope, gitopsDetailNamespace])

  // Apply live topology updates only when not paused. While paused, buffer the
  // latest snapshot so we can apply it instantly when the user resumes. Leaving
  // the Topology screen clears the stream's graph; a paused one keeps its buffer.
  useEffect(() => {
    if (!topologyPaused) {
      setDisplayedTopology(topology)
    } else if (topology) {
      setDisplayedTopology((prev) => {
        if (prev === null) return topology
        pendingTopologyRef.current = topology
        return prev
      })
    }
  }, [topology, topologyPaused])

  const handleTogglePause = useCallback(() => {
    setTopologyPaused(prev => {
      if (prev && pendingTopologyRef.current !== null) {
        // Resuming — apply the buffered snapshot immediately
        setDisplayedTopology(pendingTopologyRef.current)
        pendingTopologyRef.current = null
      }
      return !prev
    })
  }, [])

  // CRD discovery status arrives with every topology cycle, as topology_status
  // on screens that don't draw the graph.
  const crdDiscoveryStatus = topologyStatus?.crdDiscoveryStatus
  // Finished discovery adds custom resources to fetched graphs (Timeline,
  // Applications, a workload's page); only the Topology screen gets its graph
  // pushed.
  const previousDiscoveryRef = useRef(crdDiscoveryStatus)
  useEffect(() => {
    // Starting discovery isn't broadcast, so a tab may see idle go straight to ready.
    if ((previousDiscoveryRef.current === 'idle' || previousDiscoveryRef.current === 'discovering') && crdDiscoveryStatus === 'ready') {
      queryClient.invalidateQueries({ queryKey: ['topology'] })
      queryClient.invalidateQueries({ queryKey: ['architecture', getApiBase()] }, { cancelRefetch: false })
    }
    previousDiscoveryRef.current = crdDiscoveryStatus
  }, [crdDiscoveryStatus, queryClient])
  const clusterConnectionState = connection.state
  const clusterConnected = clusterConnectionState === 'connected'
  const liveUpdatesDisconnected = clusterConnected && !eventStreamConnected && !eventStreamConnecting
  // During the progressive shell, the header label carries the global sync
  // progress — the one place that explains why some views are open and
  // others still loading.
  const syncProgressLabel = connection.syncStatus
    ? `Loading cluster data — ${connection.syncStatus.criticalSynced + connection.syncStatus.deferredSynced} of ${connection.syncStatus.criticalTotal + connection.syncStatus.deferredTotal} ready`
    : 'Connecting'
  const apiUnreachable = clusterConnected && Boolean(connection.apiUnreachableSince)
  const headerConnectionLabel =
    clusterConnectionState === 'disconnected' ? 'Disconnected' :
    clusterConnectionState === 'connecting' ? syncProgressLabel :
    apiUnreachable ? "Can't reach the API server" :
    liveUpdatesDisconnected ? 'Live updates disconnected' :
    clusterLoadState.loading ? `Connected — ${clusterLoadState.message}` :
    crdDiscoveryStatus === 'discovering' ? 'Connected — discovering Custom Resources...' :
    'Connected'
  const headerConnectionDisplayLabel =
    clusterConnectionState === 'disconnected' ? 'Disconnected' :
    clusterConnectionState === 'connecting' ? syncProgressLabel :
    apiUnreachable ? 'API server unreachable' :
    liveUpdatesDisconnected ? 'Live updates disconnected' :
    showClusterWarmupLabel ? clusterLoadState.message :
    crdDiscoveryStatus === 'discovering' ? 'Discovering Custom Resources…' :
    ''
  // A settings error (ConnectionErrorView) clears only on restart.
  const showHeaderReconnect =
    (clusterConnectionState === 'disconnected' && connection.errorType !== 'settings') ||
    liveUpdatesDisconnected
  const headerReconnect = clusterConnectionState === 'disconnected' ? retryConnection : reconnectEventStream
  const headerReconnectPending = clusterConnectionState === 'disconnected' ? isRetrying : false

  // Debug: log discovery status changes
  useEffect(() => {
    if (crdDiscoveryStatus) {
      console.log('[CRD Discovery] Status:', crdDiscoveryStatus)
    }
  }, [crdDiscoveryStatus])

  // Auto-add CRD kinds (not in ALL_NODE_KINDS) to visibleKinds the first time they appear.
  // Uses a ref to track which kinds have been seeded so user toggle-off choices are preserved.
  const allNodeKindsSet = useMemo(() => new Set<string>(ALL_NODE_KINDS), [])
  useEffect(() => {
    if (!topology?.nodes) return
    const newKinds: NodeKind[] = []
    for (const node of topology.nodes) {
      const k = node.kind as string
      if (!allNodeKindsSet.has(k) && !seededCRDKindsRef.current.has(k)) {
        seededCRDKindsRef.current.add(k)
        if (!CRD_HIDDEN_BY_DEFAULT.has(k)) {
          newKinds.push(node.kind)
        }
      }
    }
    if (newKinds.length > 0) {
      setVisibleKinds(prev => {
        const next = new Set(prev)
        for (const k of newKinds) next.add(k)
        return next
      })
    }
  }, [topology, allNodeKindsSet])

  // Handle node selection - convert TopologyNode to SelectedResource for the drawer
  const handleNodeClick = useCallback((node: TopologyNode) => {
    // Skip Internet node - it's not a real resource
    if (node.kind === 'Internet') return

    // A run group box stands for folded runs, not for a resource: it opens the
    // page of their definition, which lists every run.
    if (node.kind === RUN_GROUP_KIND) {
      const historyPath = runGroupHistoryPath(node.data)
      if (historyPath) navigateToPath(historyPath)
      return
    }

    setPickedPodGroupId(current => pickedPodGroupAfter(current, node, displayedTopology))
    if (isVirtualPodGroup(node)) return

    const nodeGroup = apiVersionToGroup(node.data.apiVersion as string | undefined)
    const resourceKind = topologyNodeResourceKind(node)

    const namespace = (node.data.namespace as string) || ''
    // GitOps CRs (Application/Kustomization/HelmRelease/etc.) have a dedicated
    // detail page with tree + insights + ops that the drawer can't reproduce.
    // Route there from the main topology when the node is one of those kinds;
    // everything else falls back to the drawer.
    const gitOpsPath = gitOpsRouteForKind(resourceKind, namespace, node.name, nodeGroup, true)
    if (gitOpsPath) {
      navigateToPath(gitOpsPath)
      return
    }

    navigateToResource({
      kind: kindToPluralWithGroup(resourceKind, nodeGroup),
      namespace,
      name: node.name,
      group: nodeGroup,
    })
  }, [navigateToPath, navigateToResource, displayedTopology])

  // Serialize namespaces for stable dependency tracking
  const namespacesKey = namespaces.join(',')

  // The scope query holds this tab's namespace pick. Mirror its
  // `actives` into App.tsx state so consumer hooks (SSE, dashboard, resource
  // lists) stay in lockstep with the picker. The dedicated URL-write effect
  // below propagates the mirrored state to `?namespaces=`.
  const setActiveNamespace = useSetActiveNamespace()
  // Defer the state flip to onSuccess. Setting namespaces to [] before the
  // server-side pref has actually been cleared makes React Query refetch
  // under the new empty key while a Radar that applies the stored pick to
  // reads naming no namespace (Hub embeds this UI against such Radars) returns
  // the previous pick's scope, caching stale data under the new key with no
  // later invalidation.
  // onSettled would do the same on errors, leaving the UI showing "All
  // namespaces" while data is still namespace-scoped — onSuccess keeps state
  // aligned with the server.
  //
  // Don't touch the URL here either: setSearchParams on a still-set state
  // trips the URL→state sync into firing setNamespaces([]) and a duplicate
  // mutation immediately, which re-introduces the same race. The state→URL
  // effect propagates state=[] → URL on its own after onSuccess flips state.
  const clearAllNamespaces = useCallback(() => {
    if (namespaceScope?.cacheScoped) return
    if (namespaces.length === 0) return
    setActiveNamespace.mutate(
      { namespaces: [] },
      // A clear answered after a newer switch landed must not override it.
      { onSuccess: (_scope, _vars, start) => { if (isAppliedNamespaceSwitch(start)) setNamespaces([]) } },
    )
  }, [namespaceScope?.cacheScoped, namespaces.length, setActiveNamespace])
  // A change's timeline event, in its namespace (all namespaces for a
  // cluster-scoped event). See openTimelineEventIn.
  const openTimelineEvent = useCallback((target: IssueTimelineEventTarget) => {
    openTimelineEventIn(target, {
      currentNamespaces: namespaces,
      cacheScoped: Boolean(namespaceScope?.cacheScoped),
      setNamespaces,
      requestNamespaces: (picked) => setActiveNamespace.mutate({ namespaces: picked }),
      navigate: (search) => navigate({ pathname: '/timeline', search: search.toString() }),
    })
  }, [namespaceScope?.cacheScoped, namespaces, navigate, setActiveNamespace])
  const timelineEventLinks = useMemo(() => ({
    onTimelineEventClick: openTimelineEvent,
    canOpenTimelineEvent: (target: IssueTimelineEventTarget) => canOpenTimelineEvent(target, Boolean(namespaceScope?.cacheScoped)),
  }), [openTimelineEvent, namespaceScope?.cacheScoped])
  // Same write as the header picker, which then mirrors it into `namespaces`.
  // The flash shows where that scope lives from now on. The picker owns the
  // namespace scope from then on, so no kind keeps a Namespace column filter.
  const [namespacePickerFlash, setNamespacePickerFlash] = useState(0)
  const applyNamespacesToAllSections = useCallback(
    (picked: string[]) => setActiveNamespace.mutateAsync({ namespaces: picked }).then(() => {
      kindFilterStore?.clearColumn('namespace')
      setNamespacePickerFlash(n => n + 1)
    }),
    [setActiveNamespace, kindFilterStore],
  )
  const issuesShowNamespace = useMemo(() => {
    if (namespaceScope?.cacheScoped) {
      if (!namespaceScope.namespaceRescope) return undefined
      return {
        mode: 'switch' as const,
        show: (ns: string) => { setNamespaces([ns]); setActiveNamespace.mutate({ namespaces: [ns] }) },
      }
    }
    return {
      mode: 'add' as const,
      show: (ns: string) => {
        const next = namespaces.includes(ns) ? namespaces : [...namespaces, ns]
        setNamespaces(next)
        setActiveNamespace.mutate({ namespaces: next })
      },
    }
  }, [namespaceScope?.cacheScoped, namespaceScope?.namespaceRescope, namespaces, setActiveNamespace])
  const initialBookmarkReconciledRef = useRef(false)
  const scopeActives = useMemo(() => namespaceScope?.actives ?? [], [namespaceScope?.actives])
  const namespaceScopeKey = useMemo(() => namespaceScope ? [...scopeActives].sort().join(',') : null, [namespaceScope, scopeActives])
  useEffect(() => {
    if (!namespaceScope) return
    const sortedScope = [...scopeActives].sort()
    const sortedState = [...namespaces].sort()
    const sameAsState = sortedScope.length === sortedState.length && sortedScope.every((ns, i) => ns === sortedState[i])
    debugNamespaceLog('app:scope-mirror', {
      scopeActives,
      stateNamespaces: namespaces,
      sameAsState,
      initialBookmarkReconciled: initialBookmarkReconciledRef.current,
    })

    // First-load bookmark reconciliation: if the URL had namespaces that
    // differ from the server pick when the scope first arrives, push the
    // URL choice to the server so shared/bookmarked deep links keep
    // working. The ref flips on the first scope load regardless of whether
    // the URL had namespaces — subsequent runs mirror server → state.
    if (!initialBookmarkReconciledRef.current) {
      initialBookmarkReconciledRef.current = true
      if (!sameAsState && sortedState.length > 0) {
        if (namespaceScope.cacheScoped && (!namespaceScope.namespaceRescope || sortedState.length !== 1)) {
          debugNamespaceLog('app:scope-mirror-cache-scope-preserve', {
            stateNamespaces: sortedState,
            scopeActives: sortedScope,
          })
          setNamespaces(scopeActives)
          return
        }
        debugNamespaceLog('app:scope-mirror-bookmark-to-server', {
          stateNamespaces: sortedState,
          scopeActives: sortedScope,
        })
        setActiveNamespace.mutate({ namespaces: sortedState })
        return
      }
    }

    if (!sameAsState) {
      debugNamespaceLog('app:scope-mirror-set-namespaces', { nextNamespaces: scopeActives })
      setNamespaces(scopeActives)
    }
  // eslint-disable-next-line react-hooks/exhaustive-deps -- namespaces and setActiveNamespace are intentionally excluded; we only react to server-side changes.
  }, [namespaceScope, namespaceScopeKey])

  // Arm the skip on every history Pop (location.key changes per nav), then
  // clear it on the next macrotask. The revert/oscillation is a synchronous
  // re-render burst, so a macrotask-deferred clear covers it; clearing
  // afterward means a stale arm can't survive into an unrelated later write
  // (e.g. a Pop that changes none of the write effect's deps would otherwise
  // leave the flag set and silently drop the next user-driven URL write).
  useEffect(() => {
    if (navigationType !== NavigationType.Pop) {
      // Any non-Pop navigation clears the guard. Without this, a Push/Replace
      // that lands before the macrotask fires would run this cleanup (cancelling
      // the timeout) and re-run as a no-op, leaving the flag stuck true and
      // silently suppressing all later URL writes.
      skipUrlWriteAfterPopRef.current = false
      return
    }
    skipUrlWriteAfterPopRef.current = true
    const id = setTimeout(() => { skipUrlWriteAfterPopRef.current = false }, 0)
    return () => clearTimeout(id)
  }, [location.key, navigationType])

  const prevUrlSyncSearchRef = useRef(location.search)

  // Update URL query params when state changes (path is handled by setMainView).
  // Under BrowserRouter, read window.location.search to preserve params set via
  // window.history.replaceState (e.g., kind from ResourcesView). Under embedded
  // hosts, MemoryRouter, or /gpus (which uses router search exclusively), read
  // React Router's location.search so host URLs never wipe local params.
  useEffect(() => {
    // Don't write (and revert) the URL while state is still catching up to a
    // Pop — the read effect below owns syncing state from the popped URL. The
    // flag auto-clears on the next macrotask, so this never blocks a later
    // user-driven write.
    if (skipUrlWriteAfterPopRef.current) return
    if (
      mainView === 'topology' &&
      pendingTopologyModeFromUrlRef.current !== null &&
      pendingTopologyModeFromUrlRef.current !== topologyMode
    ) {
      return
    }
    // When a navigation (e.g. "Open all Issues" or a cross-namespace issue link)
    // changed both pathname and ?namespaces= in the same commit, let the URL→state
    // effect below adopt the destination's namespaces instead of overwriting the
    // new URL with the previous view's stale namespaces state.
    if (location.search !== prevUrlSyncSearchRef.current) {
      const incomingNs = namespacesFromSearch(new URLSearchParams(location.search)).join(',')
      if (incomingNs !== namespacesKey) return
    }
    const useRouterSearch =
      navCustomization.embedded ||
      mainView === 'gpus' ||
      stripBasename(window.location.pathname) !== location.pathname
    const currentSearch = useRouterSearch ? location.search : window.location.search
    const params = new URLSearchParams(currentSearch)
    writeViewParams(params, namespaces, mainView === 'topology' ? { mode: topologyMode, grouping: groupingMode } : null)

    // Only update if params actually changed vs current URL.
    // Preserve location.state while staying in Resources mode so URL param sync
    // never clobbers an active Architecture → K8s drill-down history state.
    if (params.toString() !== new URLSearchParams(currentSearch).toString()) {
      debugNamespaceLog('app:url-write', {
        namespaces,
        currentSearch,
        nextSearch: params.toString(),
        mainView,
      })
      const preserveState =
        mainView === 'topology' && topologyMode === 'resources'
          ? locationRef.current.state
          : undefined
      setSearchParams(params, { replace: true, state: preserveState })
    }
  // eslint-disable-next-line react-hooks/exhaustive-deps -- reads window.location.search, not searchParams
  }, [namespacesKey, topologyMode, groupingMode, mainView, setSearchParams])

  // Sync namespace + helm picks from the query string only when the query
  // string changes. If this also ran on pathname / mainView changes, a view
  // whose URL omits ?namespaces= would clear App state and POST [] to the
  // server while the per-user pick was still narrowed — the picker would
  // show the server scope but lists/dashboard would stay on "all namespaces".
  useEffect(() => {
    prevUrlSyncSearchRef.current = location.search
    const urlNamespaces = namespacesFromSearch(searchParams)
    debugNamespaceLog('app:url-sync', {
      search: searchParams.toString(),
      urlNamespaces,
      stateNamespaces: namespaces,
      namespacesKey,
    })

    if (urlNamespaces.join(',') !== namespacesKey) {
      if (namespaceScope?.cacheScoped && (!namespaceScope.namespaceRescope || urlNamespaces.length !== 1)) {
        const scopedNamespaces = namespaceScope.actives ?? []
        debugNamespaceLog('app:url-sync-cache-scope-preserve', { scopedNamespaces })
        setNamespaces(scopedNamespaces)
        return
      }
      debugNamespaceLog('app:url-sync-set-namespaces', { nextNamespaces: urlNamespaces })
      setNamespaces(urlNamespaces)
      if (namespaceScope) {
        const sortedURL = [...urlNamespaces].sort()
        const sortedScope = [...(namespaceScope.actives ?? [])].sort()
        const same = sortedURL.length === sortedScope.length && sortedURL.every((ns, i) => ns === sortedScope[i])
        if (!same) {
          debugNamespaceLog('app:url-sync-mutate-server', {
            urlNamespaces,
            scopeActives: namespaceScope.actives ?? [],
          })
          setActiveNamespace.mutate({ namespaces: urlNamespaces })
        }
      }
    }

    const releaseParam = searchParams.get('release')
    if (releaseParam) {
      const slashIdx = releaseParam.indexOf('/')
      if (slashIdx > 0) {
        const ns = releaseParam.slice(0, slashIdx)
        const name = releaseParam.slice(slashIdx + 1)
        const storageNamespace = searchParams.get('releaseStorage') || undefined
        // Keep what a row click knows about the release; the URL doesn't carry it.
        setSelectedHelmRelease(prev => (prev?.namespace === ns && prev.name === name && prev.storageNamespace === storageNamespace ? prev : { namespace: ns, name, storageNamespace }))
      }
    }
  // eslint-disable-next-line react-hooks/exhaustive-deps -- run only when searchParams change; namespacesKey/namespaceScope are read for that transition
  }, [searchParams])

  useEffect(() => {
    if (navigationType !== NavigationType.Pop || mainView !== 'resources') return
    const kindFromPath = location.pathname.match(/^\/resources\/([^/]+)/)?.[1] ?? ''
    const resourceParam = searchParams.get('resource')
    if (kindFromPath && resourceParam) {
      const slashIdx = resourceParam.indexOf('/')
      const ns = slashIdx > 0 ? resourceParam.slice(0, slashIdx) : ''
      const name = slashIdx > 0 ? resourceParam.slice(slashIdx + 1) : resourceParam
      const apiGroup = searchParams.get('apiGroup') ?? ''
      const next: SelectedResource = { kind: kindFromPath, namespace: ns, name, group: apiGroup }
      setSelectedResource(prev => {
        if (
          prev &&
          prev.kind === next.kind &&
          prev.namespace === next.namespace &&
          prev.name === next.name &&
          (prev.group ?? '') === (next.group ?? '')
        ) return prev
        return next
      })
    } else if (kindFromPath && !resourceParam) {
      setSelectedResource(prev => (prev === null ? prev : null))
    }
  }, [navigationType, mainView, location.pathname, searchParams])

  // Auto-adjust grouping when namespaces change
  useEffect(() => {
    if (namespaces.length === 0 && groupingMode === 'none') {
      // Switching to all namespaces - enable namespace grouping by default
      setGroupingMode('namespace')
    } else if (namespaces.length > 0 && groupingMode === 'namespace') {
      // Switching to specific namespaces - disable namespace grouping
      setGroupingMode('none')
    }
    // Intentionally runs ONLY when the namespace selection changes. It reads the
    // current groupingMode but must not re-run when grouping changes, or it would
    // immediately revert a manual/fleet grouping choice. namespacesKey is the
    // manual dependency standing in for the namespaces array.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [namespacesKey])

  // Clear resource selection when changing views or namespaces
  // But preserve selectedResource when navigating TO resources view (e.g., from Helm deep link)
  const prevMainView = useRef(mainView)
  useEffect(() => {
    const navigatingToResources = mainView === 'resources' && prevMainView.current !== 'resources'
    prevMainView.current = mainView

    // The URL is the source of truth for what's selected. A deep link
    // (?resource=, ?release=) seeds the selection on mount; the effects that
    // run during that same mount must not wipe a selection the URL still
    // asserts. (On a real view switch the URL no longer carries the param, so
    // the clear proceeds.) Without this, deep-linking straight to a Helm
    // release lands on the release list with no drawer.
    // (drawerExpanded is URL-derived from ?full=1, so leaving /resources drops it
    // automatically — no explicit reset needed.)
    const params = new URLSearchParams(window.location.search)
    if (!navigatingToResources && !params.has('resource')) {
      setSelectedResource(null)
    }
    if (!params.has('release')) {
      setSelectedHelmRelease(null)
    }
  }, [mainView])

  // Clear resource selection when namespaces change — but keep a selection the
  // URL still asserts (deep link, or a release/resource the user is viewing
  // while they adjust the namespace scope filter).
  useEffect(() => {
    const params = new URLSearchParams(window.location.search)
    if (!params.has('resource')) setSelectedResource(null)
    if (!params.has('release')) setSelectedHelmRelease(null)
  }, [namespacesKey])

  // Clear Architecture K8s neighborhood scope in history state if the user
  // explicitly changes the global namespace filter while viewing scoped K8s objects.
  const prevNamespacesKeyForArchScopeRef = useRef(namespacesKey)
  useEffect(() => {
    if (prevNamespacesKeyForArchScopeRef.current !== namespacesKey) {
      prevNamespacesKeyForArchScopeRef.current = namespacesKey
      if (archK8sHistoryState.archK8sScope) {
        navigate(
          { pathname: location.pathname, search: location.search, hash: location.hash },
          { replace: true, state: null },
        )
      }
    }
  }, [namespacesKey, archK8sHistoryState.archK8sScope, navigate, location.pathname, location.search, location.hash])

  // Restore the previously selected Architecture component when Browser Back (or
  // ← Back to Architecture) pops back to an Architecture history entry we came from.
  const lastPoppedArchKeyRef = useRef<string | null>(null)
  useEffect(() => {
    if (mainView !== 'topology' || topologyMode !== 'architecture') {
      lastPoppedArchKeyRef.current = null
      return
    }
    if (lastPoppedArchKeyRef.current === location.key) return
    const savedNodeId = archReturnSelectionByKeyRef.current.get(location.key)
    if (savedNodeId) {
      lastPoppedArchKeyRef.current = location.key
      archRestoreNonceRef.current += 1
      setRestoreArchSelection({ nodeId: savedNodeId, nonce: archRestoreNonceRef.current })
    }
  }, [mainView, topologyMode, location.key])

  // Waiter for the destination graph's first laid-out frame inside View Transitions
  // (bounded strictly to 220ms so empty/slow scopes never stall the animation).
  const topologyModeRef = useRef(topologyMode)
  topologyModeRef.current = topologyMode
  const graphVisualReadyWaiterRef = useRef<{
    expectedMode: 'resources' | 'architecture'
    resolve: () => void
  } | null>(null)

  const handleGraphVisualReady = useCallback(() => {
    const waiter = graphVisualReadyWaiterRef.current
    if (!waiter || topologyModeRef.current !== waiter.expectedMode) return
    waiter.resolve()
  }, [])

  const waitForGraphVisualReady = useCallback(
    (expectedMode: 'resources' | 'architecture', maxWaitMs = 220): Promise<void> => {
      // Supersede any previous in-flight waiter cleanly so rapid clicks never leak.
      graphVisualReadyWaiterRef.current?.resolve()
      return new Promise<void>((resolve) => {
        let settled = false
        const done = () => {
          if (settled) return
          settled = true
          if (graphVisualReadyWaiterRef.current?.resolve === done) {
            graphVisualReadyWaiterRef.current = null
          }
          clearTimeout(timer)
          resolve()
        }
        const timer = setTimeout(done, maxWaitMs)
        graphVisualReadyWaiterRef.current = { expectedMode, resolve: done }
      })
    },
    [],
  )

  useEffect(() => () => {
    graphVisualReadyWaiterRef.current?.resolve()
  }, [])

  const handleInspectArchK8sScope = useCallback(
    (scope: ArchK8sScope) => {
      const selMap = archReturnSelectionByKeyRef.current
      if (!selMap.has(location.key) && selMap.size >= 20) {
        const oldestKey = selMap.keys().next().value
        if (oldestKey !== undefined) selMap.delete(oldestKey)
      }
      selMap.set(location.key, scope.returnContext.selectedNodeId)

      const scopedWithCluster: ArchK8sScope =
        scope.clusterKey || !activeClusterKey
          ? scope
          : { ...scope, clusterKey: activeClusterKey }

      const params = new URLSearchParams(buildScopedResourcesSearch(location.search))
      writeViewParams(params, namespaces, { mode: 'resources', grouping: groupingMode })
      const nextSearch = params.toString()
      const nextUrl = {
        pathname: location.pathname,
        search: nextSearch ? `?${nextSearch}` : '',
        hash: location.hash,
      }
      runArchZoomTransition('zoom-in', scopedWithCluster.returnContext.zoomOrigin, async () => {
        const readyPromise = waitForGraphVisualReady('resources', 180)
        flushSync(() => {
          setSelectedResource(null)
          setTopologyFocus(null)
          setTopologyMode('resources')
          navigate(nextUrl, {
            replace: false,
            state: { archK8sScope: scopedWithCluster, fromArchitecture: true },
          })
        })
        await readyPromise
      })
    },
    [location.key, location.pathname, location.search, location.hash, activeClusterKey, namespaces, groupingMode, navigate, waitForGraphVisualReady],
  )

  const handleBackToArchitecture = useCallback(() => {
    const zoomOrigin = archK8sScope?.returnContext.zoomOrigin
    if (archK8sHistoryState.fromArchitecture) {
      runArchZoomTransition('zoom-out', zoomOrigin, async () => {
        const readyPromise = waitForGraphVisualReady('architecture', 90)
        navigate(-1)
        await readyPromise
      })
      return
    }
    const rc = archK8sScope?.returnContext
    const nextSearch = buildArchitectureReturnSearch(location.search, rc)
    runArchZoomTransition('zoom-out', zoomOrigin, async () => {
      const readyPromise = waitForGraphVisualReady('architecture', 90)
      flushSync(() => {
        if (rc?.selectedNodeId) {
          archRestoreNonceRef.current += 1
          setRestoreArchSelection({ nodeId: rc.selectedNodeId, nonce: archRestoreNonceRef.current })
        }
        setTopologyMode('architecture')
        navigate(
          {
            pathname: location.pathname,
            search: nextSearch ? `?${nextSearch}` : '',
            hash: location.hash,
          },
          { replace: false, state: null },
        )
      })
      await readyPromise
    })
  }, [archK8sHistoryState.fromArchitecture, archK8sScope, location.pathname, location.search, location.hash, navigate, waitForGraphVisualReady])

  const handleClearArchK8sScope = useCallback(() => {
    startViewTransitionSafe(() => {
      flushSync(() => {
        navigate(
          { pathname: location.pathname, search: location.search, hash: location.hash },
          { replace: false, state: null },
        )
      })
    })
  }, [location.pathname, location.search, location.hash, navigate])

  const handleRestoreArchSelectionConsumed = useCallback((nonce: number) => {
    setRestoreArchSelection((prev) => (prev && prev.nonce === nonce ? null : prev))
  }, [])

  // Scope topology to an Architecture component/domain K8s neighborhood when active.
  // During initial SSE handover, prefer React Query's cached `/api/topology` (populated
  // by ArchK8sAnatomy) only while waiting for the first live snapshot matching this
  // scope entry. As soon as either a live snapshot contains a matching seed OR a fresh
  // live snapshot arrives after entering the scope, switch permanently to the live
  // stream so a workload deleted before or during drill-down is never resurrected.
  const scopeHandoverRef = useRef<{
    key: string
    initialDisplayed: Topology | null
    complete: boolean
  } | null>(null)
  const scopedTopology = useMemo((): Topology | null => {
    if (!archK8sScope) {
      scopeHandoverRef.current = null
      return displayedTopology
    }
    const scopeInstanceKey = `${location.key}|${archK8sScope.kind}:${archK8sScope.label}`
    const liveHasSeed =
      displayedTopology !== null &&
      seedNodeIds(displayedTopology, archK8sScope.seeds).length > 0
    if (!scopeHandoverRef.current || scopeHandoverRef.current.key !== scopeInstanceKey) {
      scopeHandoverRef.current = {
        key: scopeInstanceKey,
        initialDisplayed: displayedTopology,
        complete: liveHasSeed,
      }
    } else if (
      !scopeHandoverRef.current.complete &&
      (liveHasSeed ||
        (displayedTopology !== null && displayedTopology !== scopeHandoverRef.current.initialDisplayed))
    ) {
      scopeHandoverRef.current.complete = true
    }
    const handoverComplete = scopeHandoverRef.current.complete
    const cachedTopology = handoverComplete
      ? null
      : (queryClient.getQueryData<Topology>([
          'topology',
          getApiBase(),
          archK8sScope.namespaces,
          'resources',
          false,
        ]) ?? null)
    const sourceTopology =
      liveHasSeed || handoverComplete
        ? displayedTopology
        : (cachedTopology ?? displayedTopology)
    if (!sourceTopology) return null
    return scopeTopologyToArchK8sScope(sourceTopology, archK8sScope)
  }, [displayedTopology, archK8sScope, location.key, queryClient])

  // The graph node id of the currently open resource, used to highlight it on
  // the canvas. Looked up from the topology (not reconstructed) because node
  // ids are `<lowercaseKind>/<ns>/<name>` with special prefixes for CRD
  // collisions - rebuilding the string can't match those reliably.
  const selectedNodeId = useMemo(() => {
    if (!selectedResource) return undefined
    const match = findSelectedTopologyNode(displayedTopology, selectedResource)
    return match?.id
  }, [selectedResource, displayedTopology])

  // What the user opened, or jumped to from search, is never folded into a
  // run group box.
  const focusedNodeId = topologyFocus?.id
  const unfoldedNodeIds = useMemo(() => {
    const keep = new Set<string>()
    if (selectedNodeId) keep.add(selectedNodeId)
    if (focusedNodeId) keep.add(focusedNodeId)
    if (pickedPodGroupId) keep.add(pickedPodGroupId)
    return keep
  }, [selectedNodeId, focusedNodeId, pickedPodGroupId])

  // Fleet mode overrides visible kinds to show only CAPI resources + Node
  const effectiveKinds = topologyMode === 'fleet' ? FLEET_MODE_KINDS : visibleKinds

  // Long run series fold before the kind filter and the layout, which never
  // finishes on thousands of runs. An Architecture neighborhood already shows
  // representative runs only.
  const foldedTopology = useMemo((): Topology | null => {
    if (!scopedTopology || archK8sScope) return scopedTopology
    return foldBatchRuns(scopedTopology, { keep: unfoldedNodeIds, shownKinds: effectiveKinds })
  }, [scopedTopology, archK8sScope, unfoldedNodeIds, effectiveKinds])

  // Filter by namespace (client-side, skipped when already tightly scoped by an Architecture
  // K8s neighborhood) and by visible kinds
  const isNodeInTopologyView = useMemo(() => {
    const nsSet = !archK8sScope && namespaces.length > 0 ? new Set(namespaces) : null
    return (node: TopologyNode): boolean =>
      (topologyMode === 'fleet' ? effectiveKinds.has(node.kind) : passesKindFilter(node, effectiveKinds, !replicaSetsChosen)) && isInNamespaceScope(node, nsSet)
  }, [archK8sScope, namespaces, topologyMode, effectiveKinds, replicaSetsChosen])

  // Filter topology based on visible kinds (uses displayedTopology which respects pause)
  const filteredTopology = useMemo((): Topology | null => {
    if (!foldedTopology) return null

    const filteredNodes = foldedTopology.nodes.filter(isNodeInTopologyView)
    const filteredNodeIds = new Set(filteredNodes.map(n => n.id))

    // Keep edges where both source and target are visible
    // Also respect skipIfKindVisible - hide shortcut edges when intermediate kind is shown
    const filteredEdges = foldedTopology.edges.filter(edge => {
      // Both endpoints must be visible
      if (!filteredNodeIds.has(edge.source) || !filteredNodeIds.has(edge.target)) {
        return false
      }
      // If this is a shortcut edge, hide it when the intermediate kind is visible
      if (edge.skipIfKindVisible && effectiveKinds.has(edge.skipIfKindVisible as NodeKind)) {
        return false
      }
      return true
    })

    return {
      ...foldedTopology,
      nodes: filteredNodes,
      edges: filteredEdges,
    }
  }, [foldedTopology, isNodeInTopologyView, effectiveKinds])

  // Search also lists the runs folded into a box. Picking one opens it, which
  // draws it.
  const topologySearchNodes = useMemo(() => {
    if (!scopedTopology || foldedTopology === scopedTopology) return filteredTopology?.nodes ?? []
    return scopedTopology.nodes.filter(isNodeInTopologyView)
  }, [scopedTopology, foldedTopology, filteredTopology, isNodeInTopologyView])

  // Namespace-scoped (or Architecture-neighborhood-scoped) but NOT kind-filtered:
  // the sidebar derives its kind list and visible/hidden footer counts from this prop,
  // so handing it the kind-filtered graph nodes would drop every hidden kind from the
  // list and "hidden" would always read zero. Reads displayedTopology so the counts
  // freeze with the graph while paused.
  const filterSidebarNodes = useMemo(() => {
    if (!scopedTopology) return []
    if (archK8sScope) return scopedTopology.nodes
    return scopeNodesToNamespaces(scopedTopology.nodes, namespaces)
  }, [scopedTopology, archK8sScope, namespaces])

  // ReplicaSets are on screen when the kind is on, or by default when some
  // are standalone. The sidebar's toggle shows that: it reads "on" when every
  // ReplicaSet in view is standalone and so shown, keeping Show all available
  // while any other ReplicaSet (a Rollout's during a transition) is hidden.
  const replicaSetsShown = useMemo(() => {
    if (visibleKinds.has('ReplicaSet')) return true
    if (replicaSetsChosen || topologyMode === 'fleet') return false
    const inView = filterSidebarNodes.filter(n => n.kind === 'ReplicaSet')
    return inView.length > 0 && inView.every(isStandaloneReplicaSet)
  }, [visibleKinds, replicaSetsChosen, topologyMode, filterSidebarNodes])
  const sidebarKinds = useMemo(
    () => (replicaSetsShown && !visibleKinds.has('ReplicaSet') ? new Set<NodeKind>([...visibleKinds, 'ReplicaSet']) : visibleKinds),
    [replicaSetsShown, visibleKinds],
  )

  // Cluster Audit findings, joined onto topology nodes by the audit key the
  // backend stamps on each node (data.auditKey). Only badge-worthy findings
  // reach the graph; the raw auditDanger/auditWarning property names remain at
  // this compatibility boundary while the node presents them as High/Medium.
  // Only badge-worthy findings, small next to the full scan (they grow with
  // broken references, not with the cluster), so they stay loaded app-wide: a
  // view that badges resources has them on arrival.
  const audit = useAuditBadges(namespaces, { enabled: !checksDisabled })
  const auditSeverityMap = useMemo(
    () => (checksDisabled ? new Map() : buildAuditSeverityMap(audit.data?.findings, audit.data?.checks)),
    [checksDisabled, audit.data?.findings, audit.data?.checks],
  )
  const topologyWithAudit = useMemo((): Topology | null => {
    if (!filteredTopology) return null
    if (auditSeverityMap.size === 0) return filteredTopology
    return {
      ...filteredTopology,
      nodes: filteredTopology.nodes.map(node => {
        const counts = auditSeverityMap.get(node.data.auditKey as string)
        if (!counts) return node
        return { ...node, data: { ...node.data, auditDanger: counts.danger, auditWarning: counts.warning, auditMessages: counts.messages } }
      }),
    }
  }, [filteredTopology, auditSeverityMap])

  // Filter handlers
  const handleToggleKind = useCallback((kind: NodeKind) => {
    if (kind === 'ReplicaSet') {
      // The toggle shows what's on screen: on while standalone ReplicaSets
      // show by default, so the first click hides them.
      setReplicaSetsChosen(true)
      setVisibleKinds(prev => {
        const next = new Set(prev)
        if (replicaSetsShown) next.delete(kind)
        else next.add(kind)
        return next
      })
      return
    }
    setVisibleKinds(prev => {
      const next = new Set(prev)
      if (next.has(kind)) {
        next.delete(kind)
      } else {
        next.add(kind)
      }
      return next
    })
  }, [replicaSetsShown])

  const handleShowAllKinds = useCallback(() => {
    // Include all static kinds plus any dynamic CRD kinds from the topology
    const allKinds = new Set<NodeKind>(ALL_NODE_KINDS)
    if (displayedTopology?.nodes) {
      for (const node of displayedTopology.nodes) {
        allKinds.add(node.kind)
      }
    }
    setReplicaSetsChosen(true)
    setVisibleKinds(allKinds)
  }, [displayedTopology])

  const handleHideAllKinds = useCallback(() => {
    setReplicaSetsChosen(true)
    setVisibleKinds(new Set())
  }, [])

  const navActiveView = mainView === 'helmCompare' ? 'helm' : activeWorkspace?.navView ?? mainView

  return (
    <TimelineNavigationProvider value={timelineEventLinks}>
    <PortForwardProvider>
    <DrawerHostProvider value={drawerHost}>
    {/* Keep the desktop content floor for views that depend on it. Full-screen
        resource details and embedded investigations use the available width.
        On phones, views without a phone layout can scroll inside the shell. */}
    <div
      className={`app-canvas relative flex bg-theme-base ${navCustomization.embedded ? 'h-full min-h-0' : 'h-screen'}`}
      style={{ minWidth: investigationFillsHost || mainView === 'workload' || expandedView || (navCustomization.embedded && mainView === 'gpus') || (isMobile && (mainView === 'issues' || mainView === 'gpus'))
        ? 0 // Full-screen details, embedded investigations/GPUs, and mobile issue/GPU views fill available width.
        : (isMobile ? 360 : 800) + (showNavRail ? (navRailEffectivePinned ? 176 : 56) : 0) }}
    >
      {showNavRail && (
        <PrimaryNavRail
          activeView={navActiveView}
          onNavigate={handlePrimaryNavigate}
          pinned={navRailEffectivePinned}
          onTogglePinned={toggleNavRailPinned}
          showGPUs={showGPUsInNav}
          showPinToggle={!railForcedSlim}
          onOpenSettings={() => openSettings()}
          accountSlot={<UserMenu variant="rail" pinned={navRailEffectivePinned} />}
          whatsNew={whatsNewStatus.available ? { unread: whatsNewStatus.unread, onOpen: openWhatsNew } : undefined}
          productHunt={productHuntRailEntry}
          communityUrl={COMMUNITY_SLACK_URL}
        />
      )}
      {/* `relative` makes this column the containing block for the absolute
          overlays it hosts (BottomDock, expanded ResourceDetailDrawer) so they
          span the content area AFTER the rail rather than the full viewport
          under it. Horizontal clipping keeps translated-offscreen drawers from
          contributing document overflow. `fixed` splashes are unaffected. */}
      <div
        ref={setDrawerColumn}
        className="relative flex flex-col flex-1 min-w-0 h-full overflow-x-clip"
        style={{ [SIDE_PANEL_INSET_DURATION_VAR]: diagnoseResizing ? '0ms' : `${DURATION_NORMAL}ms` } as CSSProperties}
      >
      {/* Header — suppressed in chromeless embed; the host owns the chrome.
          @container: the header's responsive layout keys off its OWN width (≈ viewport
          − nav rail), not the viewport, so it collapses gracefully on narrow windows.
          The AI panel docks BELOW the navbar and pushes only the content region, so the
          navbar is never squeezed by it — these thresholds react to real window width. */}
      {!embedded && (
      <header className="@container relative z-50 flex items-center justify-between px-4 py-2 bg-theme-base border-b border-theme-border/50">
        {/* The reserved width keeps search steady as cluster and namespace names change. */}
        <div className="flex w-[492px] min-w-0 items-center gap-4">
          <div className="flex items-center gap-2 min-w-0 flex-1">
            <ScopePill className="min-w-0 shrink! [&>*]:min-w-0">
              <ContextSwitcher ref={contextSwitcherRef} variant="segment" />
              <NamespaceSwitcher
                key={namespacePickerFlash}
                ref={namespaceSwitcherRef}
                className={namespacePickerFlash ? 'reach-flash' : undefined}
                variant="segment"
                disabled={namespaceFilter.disabled}
                disabledTooltip={namespaceFilter.tooltip}
                onApply={
                  mainView === 'issues'
                    ? clearLinkedIssue
                    : mainView === 'gpus'
                      ? () => clearLocalGPUWorkloadsScope()
                      : undefined
                }
              />
            </ScopePill>
            {/* Connection status: a fixed-size dot (state in the tooltip), an
                optional reconnect button, and at xl+ a label. The label is
                zero-width and nowrap, so it overflows into the empty gap before
                the centered search box without shifting or squeezing anything;
                where the gap is smaller, its tail tucks under the search box,
                which comes later in the DOM. Below xl it's the dot alone unless
                reconnect is available. */}
            <div className="ml-1 flex items-center gap-1.5 shrink-0">
              <Tooltip
                content={headerConnectionLabel}
                delay={100}
                position="bottom"
              >
                <span
                  className={`block w-2.5 h-2.5 shrink-0 rounded-full ${
                    clusterConnectionState === 'disconnected' || liveUpdatesDisconnected
                      ? 'bg-red-500'
                      : apiUnreachable
                        ? 'bg-amber-400'
                        : clusterConnectionState === 'connecting' || crdDiscoveryStatus === 'discovering' || clusterLoadState.loading
                        ? 'bg-amber-400 animate-pulse'
                        : 'bg-green-500'
                  }`}
                />
              </Tooltip>
              {showHeaderReconnect && connection.errorType !== 'switch-stopped' && (
                <Tooltip content="Reconnect" delay={100} position="bottom">
                  <button
                    type="button"
                    onClick={headerReconnect}
                    disabled={headerReconnectPending}
                    aria-label={clusterConnectionState === 'disconnected' ? 'Reconnect cluster' : 'Reconnect live updates'}
                    className="p-1 text-theme-text-secondary hover:text-theme-text-primary disabled:opacity-50 disabled:pointer-events-none"
                  >
                    <RefreshCw className={`w-3 h-3 ${headerReconnectPending ? 'animate-spin' : ''}`} />
                  </button>
                </Tooltip>
              )}
              {/* Zero width: the label runs into the gap instead of taking room from the scope pill. */}
              {headerConnectionDisplayLabel && (
                <span className="hidden xl:flex w-0 items-center gap-1.5 whitespace-nowrap text-[11px] text-theme-text-tertiary">
                  {showClusterWarmupLabel && <Loader2 className="w-3 h-3 shrink-0 animate-spin" />}
                  {headerConnectionDisplayLabel}
                </span>
              )}
            </div>
            {/* Port forwards indicator — shown only when sessions exist */}
            <PortForwardIndicator />
          </div>
        </div>

        <div className="hidden @min-[720px]:flex min-w-56 flex-1 justify-center px-3">
          <RadarOmnibar
            ref={omnibarRef}
            onNavigateView={(view) => setMainView(view)}
            onNavigateKind={(kind, group) => {
              const params = new URLSearchParams(searchParams)
              params.delete('kind')
              if (group) params.set('apiGroup', group); else params.delete('apiGroup')
              params.delete('resource')
              params.delete('full')
              params.delete('tab')
              navigate({ pathname: `/resources/${kind}`, search: params.toString() })
            }}
            onSwitchContext={commandSwitch.requestSwitch}
            onSetNamespaces={(ns) => {
              if (mainView === 'issues') clearLinkedIssue()
              if (mainView === 'gpus') clearLocalGPUWorkloadsScope(ns)
              setNamespaces(ns)
              setActiveNamespace.mutate({ namespaces: ns })
            }}
            onToggleTheme={toggleTheme}
            onShowDiagnostics={() => setShowDiagnostics(true)}
            onShowWhatsNew={whatsNewStatus.available ? openWhatsNew : undefined}
            showGPUs={showGPUsInNav}
            onOpenCommunity={() => openExternal(COMMUNITY_SLACK_URL)}
            onOpenResource={(hit) => navigateToResourceList(searchHitToSelectedResource(hit))}
          />
        </div>

        {/* Right: Controls */}
        <div className="flex items-center gap-3 shrink-0">
          <div className="hidden @min-[1100px]:block">
            <GitHubStarButton />
          </div>

          {/* AI investigations (self-hides when no agent CLI is present) */}
          <GlobalDiagnoseButton />

          <CloudFunnelButton />

          {/* Local terminal */}
          {capabilities.localTerminal && (
            <Tooltip content={connection.context || connection.state === 'disconnected' ? 'Open local terminal' : 'Waiting for a context to open a terminal'}>
            <button
              onClick={() => openLocalTerminal()}
              disabled={!connection.context && connection.state !== 'disconnected'}
              aria-label="Open local terminal"
              className="p-1.5 rounded-md bg-theme-elevated enabled:hover:bg-theme-hover text-theme-text-secondary enabled:hover:text-theme-text-primary disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
            >
              <SquareTerminal className="w-4 h-4" />
            </button>
            </Tooltip>
          )}

          <div className="hidden @min-[920px]:flex items-center">
            <ThemeToggle />
          </div>

          <Tooltip content="Keyboard shortcuts (?)">
            <button
              onClick={() => setShowHelp(true)}
              aria-label="Show keyboard shortcuts"
              className="p-1.5 rounded-md bg-theme-elevated hover:bg-theme-hover text-theme-text-secondary hover:text-theme-text-primary transition-colors"
            >
              <HelpCircle className="w-4 h-4" />
            </button>
          </Tooltip>
          <Tooltip content="Report a bug / Diagnostics">
            <button
              onClick={() => setShowDiagnostics(true)}
              aria-label="Open diagnostics"
              className="p-1.5 rounded-md bg-theme-elevated hover:bg-theme-hover text-theme-text-secondary hover:text-theme-text-primary transition-colors"
            >
              <Bug className="w-4 h-4" />
            </button>
          </Tooltip>
        </div>
      </header>
      )}

      {/* Body frame — every content state lives here and reflows left of the docked
          AI panel (an absolute slot in this column). The header + nav rail are OUTSIDE
          this wrapper, so they never move when the panel opens. */}
      <div className="relative flex flex-1 flex-col min-h-0" style={{ paddingRight: contentGutter, transition: sidePanelInsetTransition('padding-right') }}>

      {/* Auth barrier - show when auth is enabled but user is not authenticated */}
      {authMe?.authEnabled && !authMe?.username && authMe.authMode === 'proxy' && (
        <AuthBarrier authMode="proxy" />
      )}
      {authMe?.authEnabled && !authMe?.username && authMe.authMode === 'oidc' && (
        <AuthBarrier authMode="oidc" />
      )}

      {identityRefusal && <IdentityRefusalView message={identityRefusal} />}

      {/* Connection error view - show when disconnected */}
      {!isSwitching && !identityRefusal && !(authMe?.authEnabled && !authMe?.username) && connection.state === 'disconnected' && !failedSwitch && (
        <DisconnectedView
          connection={connection}
          onRetry={retryConnection}
          isRetrying={isRetrying}
          lastConnectedContext={lastConnectedContext}
        />
      )}

      {/* A refused switch preserves whatever connection state the source was in. */}
      {!isSwitching && !identityRefusal && !(authMe?.authEnabled && !authMe?.username) && connection.state !== 'connecting' && failedSwitch && (
        <FailedSwitchView currentContext={connection.context} />
      )}

      {/* Connecting view — shown during initial connection or retry.
          Icon is pane-anchored so its screen position matches the
          host hub splash across cross-document transitions. */}
      {!isSwitching && !identityRefusal && !(authMe?.authEnabled && !authMe?.username) && connection.state === 'connecting' && !shellDuringSync && (
        <PaneLoader
          label="Connecting to cluster"
          className="flex-1 min-h-0 bg-theme-base"
        >
          {connection.context && (
            <span className="mt-1 block text-sm font-normal tracking-normal text-theme-text-secondary">
              {connection.context}
            </span>
          )}
          {connection.progressMessage && (
            <span className="mt-3 block text-xs font-normal tracking-normal text-theme-text-tertiary animate-pulse">
              {connection.progressMessage}
            </span>
          )}
        </PaneLoader>
      )}

      {/* Context switching overlay */}
      {isSwitching && !dismissed && (
        <PaneLoader
          label={contextSwitch?.phase === 'stopping' ? 'Stopping switch' : 'Switching context'}
          className="flex-1 min-h-0 bg-theme-base"
        >
          {targetContext && (
            <span className="mt-2 block text-xs font-normal tracking-normal text-theme-text-tertiary">
              {targetContext.provider ? (
                <span className="flex items-center justify-center gap-1.5">
                  <span className="text-blue-400 font-medium">{targetContext.provider}</span>
                  {targetContext.account && (
                    <>
                      <span className="text-theme-text-tertiary/50">•</span>
                      <span>{targetContext.account}</span>
                    </>
                  )}
                  {targetContext.region && (
                    <>
                      <span className="text-theme-text-tertiary/50">•</span>
                      <span>{targetContext.region}</span>
                    </>
                  )}
                  <span className="text-theme-text-tertiary/50">•</span>
                  <span className="text-theme-text-secondary font-medium">{targetContext.clusterName}</span>
                </span>
              ) : (
                <span>{targetContext.raw}</span>
              )}
            </span>
          )}
          {progressMessage && <span className="mt-3 block text-sm font-normal text-theme-text-secondary">{progressMessage}</span>}
          {contextSwitch && switchInProgress(contextSwitch) && (
            <ContextSwitchActions
              key={contextSwitch.id}
              operation={contextSwitch}
              syncing={connection.context === contextSwitch.target && connection.syncStatus?.phase === 'syncing_critical'}
              onDismiss={() => setDismissed(true)}
            />
          )}
        </PaneLoader>
      )}

      {dismissed && <p className="m-auto text-sm text-theme-text-secondary">{contextSwitch?.phase === 'stopping' ? 'Stopping the switch…' : 'The switch is still running. Resources will appear when the cluster is ready.'}</p>}
      {contentReady && <NoClusterAccessBanner />}
      {contentReady && <ImpersonationNoticeBanner />}
      {contentReady && connection.apiUnreachableSince && <APIUnreachableBanner since={connection.apiUnreachableSince} />}
      {/* Main content - only show when connected and authenticated */}
      {/* inert while a fullscreen detail overlay covers the views — keeps the
          retained background list out of the focus order + a11y tree (the visual
          cover already blocks pointer events). */}
      {(contentReady || shellDuringSync) && <div
        className={phoneScroll ? 'flex-1 flex overflow-x-auto overflow-y-hidden' : 'flex-1 flex overflow-hidden'}
        inert={expandedView}
      >
        {/* A view without a phone layout keeps its desktop width on a phone and
            scrolls sideways; `contents` leaves every other layout untouched. */}
        <div className={phoneScroll ? 'flex flex-1 min-h-0 min-w-[800px]' : 'contents'}>
        {/* Search included, not just the path: selection inside a view rides in
            the query (?resource=, ?release=), so a path-only key would still
            strand a crash on the view that produced it. */}
        <ErrorBoundary
          resetKey={location.pathname + location.search}
          usageLabel={upgradeReadinessRoute ? 'Upgrade' : CRASH_LABELS[mainView]}
        >
        <Suspense fallback={<PaneLoader className="flex-1 min-h-0 bg-theme-base" />}>
        {/* Initial sync in progress: views that need the full cluster dataset
            show per-kind progress instead; resource views work as kinds sync. */}
        {viewsSyncGated && connection.syncStatus && (
          <SyncProgressPanel
            syncStatus={connection.syncStatus}
            onNavigateToKind={(key) => navigate({ pathname: `/resources/${key}` })}
          />
        )}
        {/* Home dashboard */}
        {!viewsSyncGated && mainView === 'home' && (
          <HomeView
            namespaces={namespaces}
            fallbackClusterLoadState={showHomeClusterLoadFallback ? clusterLoadState : undefined}
            onNavigateToView={setMainView}
            onNavigateToIssue={takeover.issues ? undefined : (issue) => setMainView('issues', { issue: issue.id, ...issueSubjectParams(issue) })}
            onNavigateToHelmRelease={navCustomization.embedded ? undefined : navigateToHelmRelease}
            onNavigateToManagerPath={navCustomization.embedded || takeover.gitops ? undefined : navigateToPath}
            // Upgrade impact lives under /checks, which a Cloud host takes
            // over wholesale — its fleet pages have no upgrade sub-route, so
            // the version line stays plain text there.
            onNavigateToUpgradeImpact={takeover.checks || checksDisabled ? undefined : () => {
              const newParams = new URLSearchParams()
              const globalNamespaces = searchParams.get('namespaces')
              if (globalNamespaces) newParams.set('namespaces', globalNamespaces)
              navigate({ pathname: '/checks/upgrade', search: newParams.toString() })
            }}
            onNavigateToResourceKind={(kind, apiGroup, filters) => {
              // Navigate to resources view with kind in URL path
              console.debug('[filters] App.onNavigateToResourceKind:', { kind, apiGroup, filters })
              const newParams = new URLSearchParams(searchParams)
              newParams.delete('kind') // kind is now in the path
              newParams.delete('mode')
              newParams.delete('resource')
              newParams.delete('full') // don't carry an expanded-overlay flag onto a fresh kind list
              newParams.delete('tab')
              newParams.delete('group') // Clear topology grouping param to avoid leaking into resources view
              if (apiGroup) {
                newParams.set('apiGroup', apiGroup)
              } else {
                newParams.delete('apiGroup')
              }
              // Apply column filters if provided
              if (filters && Object.keys(filters).length > 0) {
                const filtersStr = serializeColumnFilters(filters)
                if (filtersStr) {
                  newParams.set('filters', filtersStr)
                }
              } else {
                newParams.delete('filters')
              }
              const targetURL = `/resources/${kind}?${newParams.toString()}`
              console.debug('[filters] App.onNavigateToResourceKind: navigating to', targetURL)
              navigate({ pathname: `/resources/${kind}`, search: newParams.toString() })
            }}
            onNavigateToResource={navigateFromIssue}
            // Certs has no Radar view, so it can't ride the view-redirect effect
            // above — wire the Certificate Health card straight to the host's
            // fleet Certs page (scoped to this cluster) when claimed. `assign`
            // (not replace): the user is navigating forward from a card, so this
            // belongs in history. Omitted → the card falls back to Radar's own
            // TLS-secrets resource list.
            onNavigateToCerts={
              takeover.certs ? () => goHost(takeover.certs!) : undefined
            }
          />
        )}

        {/* Topology view */}
        {!viewsSyncGated && mainView === 'topology' && (
          <>
            {topologyStatus?.requiresNamespaceFilter &&
            namespaces.length === 0 &&
            topologyMode !== 'architecture' &&
            !(topologyMode === 'resources' && archK8sScope && archK8sScope.namespaces.length > 0) ? (
              /* Large cluster: prompt user to select a namespace or open Architecture */
              <div className="flex-1 flex items-center justify-center">
                <div className="max-w-md w-full mx-4 text-center">
                  <div className="bg-theme-surface border border-theme-border rounded-xl shadow-lg p-6">
                    <div className="w-12 h-12 mx-auto mb-4 rounded-full bg-blue-500/10 flex items-center justify-center">
                      <Network className="w-6 h-6 text-blue-400" />
                    </div>
                    <h2 className="text-lg font-semibold text-theme-text-primary mb-2">
                      Large Cluster Detected
                    </h2>
                    <p className="text-sm text-theme-text-secondary mb-5">
                      {archFeature.support !== 'unsupported'
                        ? 'This cluster has too many resources to render the full raw topology. Open Architecture for an auto-grouped overview, or pick a namespace.'
                        : 'This cluster has too many resources to render the full topology. Select a namespace to explore.'}
                    </p>
                    {archFeature.support !== 'unsupported' && (
                      <button
                        type="button"
                        onClick={() => setTopologyMode('architecture')}
                        className="btn-brand w-full py-2 px-4 text-sm font-medium mb-4"
                      >
                        Open Architecture →
                      </button>
                    )}
                    <div className="relative">
                      <LargeClusterNamespacePicker
                        namespaces={availableNamespaces}
                        error={availableNamespacesError?.message}
                        onSelect={(ns) => {
                          setNamespaces([ns])
                          setActiveNamespace.mutate({ namespaces: [ns] })
                          // Large clusters need server-side filtering — reconnect SSE with namespace
                          setForceNamespaceFilter([ns])
                        }}
                      />
                    </div>
                  </div>
                </div>
              </div>
            ) : (
              <TopologyCanvas
                isMobile={isMobile}
                filterSidebarCollapsed={filterSidebarCollapsed}
                onToggleFilterSidebar={() => setFilterSidebarCollapsed(prev => !prev)}
                filterSidebarNodes={filterSidebarNodes}
                sidebarKinds={sidebarKinds}
                onToggleKind={handleToggleKind}
                onShowAllKinds={handleShowAllKinds}
                onHideAllKinds={handleHideAllKinds}
                hiddenKinds={displayedTopology?.hiddenKinds}
                onEnableHiddenKind={(kind) => {
                  setVisibleKinds(prev => new Set(prev).add(kind as NodeKind))
                  console.log(`[topology] User requested to show hidden kind: ${kind}`)
                }}
                topologyWithAudit={topologyWithAudit}
                filteredTopology={filteredTopology}
                searchNodes={topologySearchNodes}
                displayedTopology={displayedTopology}
                scopedTopology={scopedTopology}
                archK8sScope={archK8sScope}
                onInspectK8sScope={handleInspectArchK8sScope}
                onBackToArchitecture={handleBackToArchitecture}
                onClearArchK8sScope={handleClearArchK8sScope}
                onGraphVisualReady={handleGraphVisualReady}
                restoreArchSelection={restoreArchSelection}
                onRestoreArchSelectionConsumed={handleRestoreArchSelectionConsumed}
                topologyMode={topologyMode}
                onTopologyModeChange={(mode) => {
                  const update = () => {
                    setTopologyMode(mode)
                    // Fleet mode: namespace grouping for structure, but expanded (not collapsed chips)
                    if (mode === 'fleet') setGroupingMode('namespace')
                  }
                  if (mode === 'architecture' || topologyMode === 'architecture') {
                    startViewTransitionSafe(() => flushSync(update))
                  } else {
                    update()
                  }
                }}
                groupingMode={groupingMode}
                effectiveGroupingMode={effectiveGroupingMode}
                onGroupingModeChange={setGroupingMode}
                hideGroupHeader={hideGroupHeader}
                hasNamespaceFilter={hasNamespaceFilter}
                showPolicyEffect={showPolicyEffect}
                onShowPolicyEffectChange={setShowPolicyEffect}
                showFleetMode={displayedTopology?.nodes?.some(n => FLEET_MODE_KINDS.has(n.kind as NodeKind)) ?? false}
                onNavigateToTraffic={trafficDisabled ? undefined : () => setMainView('traffic')}
                onNodeClick={handleNodeClick}
                selectedNodeId={selectedNodeId}
                onDownloadBlob={desktopBlobDownload}
                topologyPaused={topologyPaused}
                onTogglePause={handleTogglePause}
                namespaces={namespaces}
                onSelectNamespace={(ns) => setActiveNamespace.mutate({ namespaces: [ns] })}
                onClearNamespace={() => setActiveNamespace.mutate({ namespaces: [] })}
                topologyFocus={topologyFocus}
                setTopologyFocus={setTopologyFocus}
                connectionState={connection.state}
                clusterKey={activeClusterKey}
                showArchitectureMode={archFeature.support !== 'unsupported'}
              />
            )}
          </>
        )}

        {/* Resources view */}
        {/* Bare /resources waits for App's redirect to the last kind; mounted, the view would redirect to Pods first. */}
        {mainView === 'resources' && (location.pathname.replace(/\/+$/, '') || '/') !== '/resources' && (
          <ResourcesView
            namespaces={namespaces}
            selectedResource={routeSelectedResource}
            onResourceClick={(res) => res ? navigateToResource(res) : setSelectedResource(null)}
            onResourceClickYaml={(res) => navigateToResource(res, 'yaml')}
            onKindChange={() => setSelectedResource(null)}
            onClearNamespaces={clearAllNamespaces}
            rememberedKindSearch={rememberedKindSearch}
            onKindFiltersChange={saveKindFilters}
            // Embedded hosts own their namespace picker, and a cache-scoped
            // Radar can't take an arbitrary set.
            onApplyNamespacesToAllSections={namespaceScope?.cacheScoped || !kindFilterStore ? undefined : applyNamespacesToAllSections}
          />
        )}

        {/* Timeline view */}
        {!viewsSyncGated && mainView === 'timeline' && (
          <TimelineView
            namespaces={namespaces}
            onResourceClick={(resource) => {
              navigateToPath(relatedResourcePath(resource))
            }}
            initialViewMode={(searchParams.get('view') as 'list' | 'swimlane') || undefined}
            initialFilter={(searchParams.get('filter') as 'all' | 'changes' | 'k8s_events' | 'warnings' | 'unhealthy') || undefined}
            initialTimeRange={(searchParams.get('time') as '5m' | '30m' | '1h' | '6h' | '24h' | 'all') || undefined}
            requiresNamespaceFilter={topologyStatus?.requiresNamespaceFilter && namespaces.length === 0}
            availableNamespaces={availableNamespaces}
            availableNamespacesError={availableNamespacesError?.message}
            onNamespaceSelect={(ns) => {
              setNamespaces([ns])
              setActiveNamespace.mutate({ namespaces: [ns] })
            }}
            onOpenDiagnostics={() => { setDiagnosticsFocus('timeline'); setShowDiagnostics(true) }}
          />
        )}

        {!viewsSyncGated && mainView === 'helm' && (
          <HelmView
            namespaces={namespaces}
            selectedRelease={selectedHelmRelease}
            onReleaseClick={(namespace, name, storageNamespace, observed, storageNotCollected) => navigateToHelmRelease(namespace, name, storageNamespace, undefined, observed, storageNotCollected)}
          />
        )}

        {!viewsSyncGated && mainView === 'helmCompare' && (
          <HelmCompareRoute />
        )}

        {/* GitOps view (inline only when the host hasn't taken it over — see
            the takeover splash below). */}
        {!viewsSyncGated && mainView === 'gitops' && !isViewTakenOver('gitops') && (
          <GitOpsView
            namespaces={namespaces}
            onOpenResource={(resource) => {
              // Route through navigateToResource so the peek records the page it
              // opened on — that's what lets Back off the GitOps detail page close
              // the drawer instead of orphaning it on the list.
              navigateToResource(resource)
            }}
            onClearNamespaces={clearAllNamespaces}
            // Every GitOps "open Settings" ask is about the Argo CD connection
            // (diff CTA, per-resource health notice), so land on that section.
            onOpenSettings={() => openSettings('argocd')}
          />
        )}

        {/* Applications view — deployable software grouped by app/release evidence */}
        {!viewsSyncGated && mainView === 'applications' && (
          <ApplicationsView
            namespaces={namespaces}
            onOpenResource={(resource) => {
              // The peek and the inline WorkloadView are mutually exclusive: drop
              // the inline workload selection so the app graph (not a second
              // detail panel) sits behind the peek. Search-only change keeps the
              // pathname — and thus the peek's owner-path — intact.
              const params = new URLSearchParams(locationRef.current.search)
              if (params.has('workload') || params.has('tab') || params.has('run')) {
                params.delete('workload')
                params.delete('tab')
                params.delete('run')
                navigate({ pathname: locationRef.current.pathname, search: params.toString() }, { replace: true })
              }
              navigateToResource(resource)
            }}
          />
        )}

        {/* Traffic view */}
        {!viewsSyncGated && mainView === 'traffic' && (
          <TrafficView namespaces={namespaces} onSetNamespaces={(ns) => { setNamespaces(ns); setActiveNamespace.mutate({ namespaces: ns }) }} />
        )}

        {/* Cost detail view */}
        {!viewsSyncGated && mainView === 'cost' && !viewTakeoverHref && (
          <CostView namespaces={namespaces} onBack={() => setMainView('home')} onOpenResource={navigateToResource} />
        )}

        {!viewsSyncGated && activeWorkspace && (
          <WorkspaceScreen
            workspace={activeWorkspace}
            namespaces={namespaces}
            selectedResource={routeSelectedResource}
            onOpenResource={navigateToResource}
            onCloseResource={() => setSelectedResource(null)}
            onClearNamespaces={clearAllNamespaces}
          />
        )}

        {/* Takeover splash. When the host claims the current view via
            fleetTakeoverHref, the redirect effect above is mid-flight — render a
            brief splash instead of the inline view (which would flash + fire its
            own fetches) while the cross-document nav lands. Covers checks /
            issues / gitops with one block since only one view is active. */}
        {viewTakeoverHref && (
          <PaneLoader
            label="Opening…"
            className="flex-1 min-h-0 bg-theme-base"
          />
        )}

        {/* Checks detail view. Cloud can take over fleet best practices while
            the target-specific upgrade route continues to render locally. */}
        {!viewsSyncGated && mainView === 'checks' && (!isViewTakenOver('checks') || localChecksRoute) && (
          <AuditView
            namespaces={namespaces}
            onNavigateToResource={navigateToResourceList}
          />
        )}

        {/* Issues — per-cluster live triage queue (hidden route: not yet in the
            nav `views` list; reachable at /issues). Same shared <IssuesView> the
            Hub fleet uses; a GitOps reconciler subject routes to its detail page,
            other resources open the standard resource view. Inline only when the
            host hasn't taken it over. */}
        {!viewsSyncGated && mainView === 'issues' && !isViewTakenOver('issues') && (
          <IssuesPane
            namespaces={namespaces}
            onNavigateToResource={navigateFromIssue}
            showNamespace={issuesShowNamespace}
          />
        )}

        {/* Workload full view — the standalone fullscreen route for non-list
            surfaces and deep links. Expand-from-drawer is the ?full=1 overlay on
            /resources instead, so it never routes here. */}
        {!viewsSyncGated && mainView === 'workload' && (
          <WorkloadViewRoute
            onNavigateToResource={(resource) => {
              navigateToPath(relatedResourcePath(resource))
            }}
          />
        )}

        {/* Compare two resources of the same kind side-by-side */}
        {!viewsSyncGated && mainView === 'compare' && <CompareViewRoute />}

        </Suspense>
        </ErrorBoundary>
        </div>
      </div>}
      </div>{/* /body frame */}

      {/* Resource detail drawer — stays mounted, expands to full-screen WorkloadView.
          Gated on contentReady so it never renders over the connecting/switching
          splash (which would push the centered logo off-center). */}
      {(contentReady || shellDuringSync) && resourceDrawer.shouldRender && drawerResource && (
        <LazyOverlay
          resetKey={`${drawerResource.kind}/${drawerResource.namespace}/${drawerResource.name}`}
          usageLabel="ResourceDrawer"
          active={!!routeSelectedResource}
          onDismiss={closeDrawer}
          fallback={drawerExpandedProp ? <PaneLoader label="Loading…" className="absolute inset-0 z-40 bg-theme-base" /> : null}
        >
        <ServicesListScopeContext.Provider value={/^\/resources\/services\/?$/.test(location.pathname) && !searchParams.get('apiGroup') ? namespaces : undefined}>
        {/* Full screen takes over from the loader; sliding in would show the page behind it. */}
        <LazyEntrance isOpen={resourceDrawer.isOpen} skip={drawerExpandedProp}>
        {(isOpen) => <ResourceDetailDrawer
          resource={drawerResource}
          initialTab={drawerInitialTab}
          // No Radar header in chromeless embeds (Radar Hub) — anchor the drawer
          // to the top of the content area instead of leaving a 49px gap.
          headerHeight={embedded ? 0 : undefined}
          rightInset={contentGutter}
          isOpen={isOpen}
          isLeaving={resourceDrawer.isLeaving}
          expanded={drawerExpandedProp}
          onClose={closeDrawer}
          onNavigate={(res) => navigateToResource(res)}
          canCollapseToDrawer={!isMobile}
          onExpand={(res, opts) => {
            const detailPath = resourceExpandedPath(res, connection.context || undefined, opts?.yaml ? 'yaml' : undefined, { substrateWorkspace: hostFeatures.substrateWorkspace, kagentWorkspace: hostFeatures.kagentWorkspace })
            if (detailPath) {
              navigate(
                detailPath,
                // Collapse returns only to a drawer the URL can reopen: a list's
                // ?resource or a workspace's ?drawer, not a Topology or GitOps peek.
                { state: mainView === 'resources' || searchParams.has('drawer')
                  ? fromDrawerState(location.pathname + location.search, connection.context || undefined, location.state)
                  : { returnLabel: currentPageLabel(), returnCtx: connection.context } },
              )
              return
            }
            // Grow the peek into a fullscreen overlay (?full=1, pushed so Back
            // collapses) over whatever view is underneath — list, topology graph,
            // GitOps, Applications — which stays mounted. Carry the YAML tab when
            // expanding from the drawer's YAML view so the editor (and its
            // session-persisted draft) is right there, not behind the Overview tab.
            const p = new URLSearchParams(searchParams)
            p.set('full', '1')
            if (opts?.yaml) p.set('tab', 'yaml')
            setSearchParams(p, { state: preservedTopologyState({ clearFromArchitecture: true }) })
          }}
          // On mobile there's no drawer to collapse back to, so the collapse/back
          // control closes the resource (returns to the list) instead.
          onCollapse={isMobile ? closeDrawer : handleCollapseFromExpanded}
          onNavigateToResource={(resource) => {
            // Drill into a related resource while expanded: stay in the over-list
            // overlay for the new resource (pushed, so Back walks resource→resource
            // still expanded). The backdrop list follows to the new kind.
            const pluralKind = kindToPluralWithGroup(resource.kind, resource.group ?? '')
            setSelectedResource({ ...resource, kind: pluralKind })
            const p = new URLSearchParams()
            const ns = searchParams.get('namespaces')
            if (ns) p.set('namespaces', ns)
            p.set('resource', resource.namespace ? `${resource.namespace}/${resource.name}` : resource.name)
            if (resource.group) p.set('apiGroup', resource.group)
            p.set('full', '1')
            navigate({ pathname: `/resources/${pluralKind}`, search: p.toString() })
          }}
        />}
        </LazyEntrance>
        </ServicesListScopeContext.Provider>
        </LazyOverlay>
      )}

      {/* Helm release drawer — same contentReady gate as the resource drawer. */}
      {contentReady && helmDrawer.shouldRender && drawerHelmRelease && (() => {
        const closeHelmDrawer = () => {
          setSelectedHelmRelease(null)
          const params = new URLSearchParams(searchParams)
          params.delete('release')
          params.delete('releaseStorage')
          setSearchParams(params, { replace: true })
        }
        return (
        <LazyOverlay resetKey={`${drawerHelmRelease.namespace}/${drawerHelmRelease.name}`} usageLabel="HelmDrawer" active={!!(mainView === 'helm' && selectedHelmRelease)} onDismiss={closeHelmDrawer}>
        <LazyEntrance isOpen={helmDrawer.isOpen}>
        {(isOpen) => <HelmReleaseDrawer
          release={drawerHelmRelease}
          isOpen={isOpen}
          isLeaving={helmDrawer.isLeaving}
          headerHeight={embedded ? 0 : undefined}
          rightInset={contentGutter}
          onClose={closeHelmDrawer}
          onNavigateToResource={(resource) => {
            setSelectedHelmRelease(null)
            const newParams = new URLSearchParams()
            const globalNamespaces = searchParams.get('namespaces')
            if (globalNamespaces) newParams.set('namespaces', globalNamespaces)
            if (resource.group) newParams.set('apiGroup', resource.group)
            navigate({ pathname: `/resources/${resource.kind}`, search: newParams.toString() })
            setSelectedResource(resource)
          }}
        />}
        </LazyEntrance>
        </LazyOverlay>
        )
      })()}

      {/* AI investigation panel — an absolute slot in this column (the body frame),
          below the header and right of the nav rail, sharing the frame with the
          drawers above. Docked = right slot (pushes content via contentGutter);
          maximized = fills the frame. */}
      {(diagnoseOpen || (diagnoseWasDocked.current && dockedDiagnose.shouldRender)) && (
        <LazyOverlay resetKey="diagnose" usageLabel="Diagnose" active={diagnoseOpen} onDismiss={closeDiagnose}>
        <MountSignal onChange={setDiagnoseMounted} />
        <DiagnoseSurface
          isOpen={diagnoseOpen}
          topInset={embedded ? 0 : APP_HEADER_HEIGHT}
          onBrowseIssues={() => setMainView('issues')}
          onOpenResource={(ref, investigationRunID) => {
            const resource: SelectedResource = {
              kind: ref.kind,
              namespace: ref.namespace ?? '',
              name: ref.name,
              group: ref.group,
            }
            const path = relatedResourcePath(resource)
            if (path.startsWith('/workload/')) {
              const destination = new URL(path, window.location.origin)
              if (investigationRunID) destination.searchParams.set('ai-run', investigationRunID)
              navigate(`${destination.pathname}${destination.search}${destination.hash}`)
              return
            }
            navigateFromIssue(resource, investigationRunID)
          }}
          onOpenTimeline={({ namespace, name }) => {
            // Scope state and URL move together, as the Timeline's own
            // namespace prompt does: the URL-write effect would otherwise
            // restore the previous scope over the destination's `namespaces`
            // while the URL-read effect applies it, and the two would alternate.
            const params = new URLSearchParams({ q: name })
            if (namespace) {
              params.set('namespaces', namespace)
              setNamespaces([namespace])
              setActiveNamespace.mutate({ namespaces: [namespace] })
            } else {
              // A cluster-scoped subject changes nothing about scope, so the
              // destination keeps the current one. That means a namespace
              // filter can hide the very change that was clicked, because the
              // Timeline drops events whose namespace is outside it. Widening
              // instead has to move scope, URL and the server pick together —
              // three coupled effects with their own ordering rules — so it is
              // a change to make against that machinery, not here.
              const globalNamespaces = searchParams.get('namespaces')
              if (globalNamespaces) params.set('namespaces', globalNamespaces)
            }
            navigate({ pathname: '/timeline', search: params.toString() })
          }}
        />
        </LazyOverlay>
      )}

      {/* Port Forward floating panel (indicator lives in header) */}
      <PortForwardPanel />
      {commandSwitch.confirmDialog}

      {/* Update notification — hidden in embedded mode (OSS download nudge). */}
      {!navCustomization.embedded && <UpdateNotification />}
      {!navCustomization.embedded && <WhatsNew onNavigate={navigateToPath} usageData={usageData.data} />}
      {!navCustomization.embedded && <UsageDataPrompt status={usageData.data} />}
      {!navCustomization.embedded && <ProductHuntNotice usageData={usageData.data} usageDataPending={usageData.isPending} />}
      {/* The OSS poll is a nudge to standalone users only; never inside a host app. */}
      {!navCustomization.embedded && <OssPoll />}

      {/* Bottom Dock for Terminal/Logs — chunk only loads once a dock tab is opened */}
      <DockHost viewNamespaces={namespaces} />

      {/* Spacer for dock */}
      <DockSpacer />

      {/* Keyboard shortcut help overlay */}
      {helpOverlay.shouldRender && (
        <LazyOverlay resetKey={`help:${location.pathname}`} usageLabel="ShortcutHelp" active={showHelp} onDismiss={() => setShowHelp(false)}>
          <LazyEntrance isOpen={helpOverlay.isOpen}>
            {(isOpen) => <ShortcutHelpOverlay open={showHelp} isOpen={isOpen} onClose={() => setShowHelp(false)} currentView={mainView} />}
          </LazyEntrance>
        </LazyOverlay>
      )}

      {/* Diagnostics overlay */}
      {diagnosticsOverlay.shouldRender && (
        <LazyOverlay resetKey={`diagnostics:${location.pathname}`} usageLabel="Diagnostics" active={showDiagnostics} onDismiss={() => { setShowDiagnostics(false); setDiagnosticsFocus(undefined) }}>
          <LazyEntrance isOpen={diagnosticsOverlay.isOpen}>
            {(isOpen) => <DiagnosticsOverlay open={showDiagnostics} isOpen={isOpen} focus={diagnosticsFocus} communityUrl={embedded ? undefined : COMMUNITY_SLACK_URL} onClose={() => { setShowDiagnostics(false); setDiagnosticsFocus(undefined) }} />}
          </LazyEntrance>
        </LazyOverlay>
      )}

      {aboutLoaded && (
        <LazyOverlay
          resetKey={`about:${aboutInfo?.version ?? 'closed'}`}
          usageLabel="About"
          onDismiss={() => { setAboutInfo(null); setAboutLoaded(false) }}
        >
          <AboutDialog
            info={aboutInfo}
            onClose={() => setAboutInfo(null)}
            onShowWhatsNew={whatsNewStatus.available ? openWhatsNew : undefined}
            onReportIssue={() => { setDiagnosticsFocus(undefined); setShowDiagnostics(true) }}
          />
        </LazyOverlay>
      )}

      {/* Settings dialog — My permissions is rendered inline in its own section */}
      {settingsLoaded && (
        <LazyOverlay
          resetKey={showSettings ? `settings:${settingsSection}` : `settings:closed:${location.pathname}`}
          usageLabel="Settings"
          onDismiss={() => { setShowSettings(false); setSettingsLoaded(false) }}
        >
          <SettingsDialog
            open={showSettings}
            initialSection={settingsSection}
            onClose={() => setShowSettings(false)}
            onNavigateToResource={navigateToResourceList}
          />
        </LazyOverlay>
      )}

      {/* Debug overlay — dev mode, standalone only. Embedded hosts (Radar Hub)
          own their own dev tooling; ours would collide with theirs bottom-right. */}
      {import.meta.env.DEV && showNavRail && (
        <LazyOverlay resetKey="debug">
          <DebugOverlay />
        </LazyOverlay>
      )}
      </div>
    </div>
    </DrawerHostProvider>
    </PortForwardProvider>
    </TimelineNavigationProvider>
  )
}

// Isolates each lazy overlay/drawer/dialog so loading one surface never
// suspends unrelated open UI (e.g. an active terminal) and a failed chunk
// import stays contained in a floating dismissible card instead of displacing
// or unmounting the app shell.
function LazyOverlay({
  resetKey,
  usageLabel,
  active,
  onDismiss,
  fallback = null,
  children,
}: {
  resetKey: string
  usageLabel?: string
  active?: boolean
  onDismiss?: () => void
  fallback?: ReactNode
  children: ReactNode
}) {
  return (
    <ErrorBoundary resetKey={resetKey} usageLabel={usageLabel} overlay active={active} onDismiss={onDismiss}>
      <Suspense fallback={fallback}>{children}</Suspense>
    </ErrorBoundary>
  )
}

// Reports whether its siblings are on screen. Inside a LazyOverlay that is once
// the chunk has loaded, in the same frame the overlay first paints.
function MountSignal({ onChange }: { onChange: (mounted: boolean) => void }) {
  useLayoutEffect(() => {
    onChange(true)
    return () => onChange(false)
  }, [onChange])
  return null
}

// Mounts BottomDock (and fetches @xterm/xterm) on first tab open and keeps it
// mounted thereafter so closing the last tab never interrupts resize cleanup
// or removes dock keyboard shortcuts.
function DockHost({ viewNamespaces }: { viewNamespaces: string[] }) {
  const { tabs, closeAll } = useDock()
  const [loaded, setLoaded] = useState(false)
  useEffect(() => {
    if (tabs.length > 0 && !loaded) setLoaded(true)
  }, [tabs.length, loaded])
  if (!loaded && tabs.length === 0) return null
  return (
    <LazyOverlay
      resetKey="dock"
      usageLabel="BottomDock"
      onDismiss={() => { closeAll(); setLoaded(false) }}
    >
      <BottomDock viewNamespaces={viewNamespaces} />
    </LazyOverlay>
  )
}

// Spacer component that adds padding when dock is open
function DockSpacer() {
  const { isShown } = useDock()
  const dockInset = useDockReservedHeight()
  const dockInsetTransition = useDockInsetTransition('height')
  const location = useLocation()
  // Traffic view manages its own layout — spacer would break its flex sizing
  if (!isShown || location.pathname === '/traffic') return null
  return (
    <div
      className="shrink-0"
      style={{ height: dockInset, transition: dockInsetTransition }}
    />
  )
}

// Main App component wrapped with providers
function App({ manageDocumentTitle = false, documentTitleSuffix, onClusterLoadStateChange }: AppProps) {
  return (
    <TerminalPreferences>
    <ConnectionProvider>
      <CapabilitiesProvider>
        <RegistryAccessModeProvider>
        <RadarUpgradeProvider>
          <ContextSwitchProvider>
            <DockProvider connectionId={connectionHeaderValue}>
              <KeyboardShortcutProvider>
                <AppInner
                  manageDocumentTitle={manageDocumentTitle}
                  documentTitleSuffix={documentTitleSuffix}
                  onClusterLoadStateChange={onClusterLoadStateChange}
                />
              </KeyboardShortcutProvider>
            </DockProvider>
          </ContextSwitchProvider>
        </RadarUpgradeProvider>
        </RegistryAccessModeProvider>
      </CapabilitiesProvider>
    </ConnectionProvider>
    </TerminalPreferences>
  )
}

// GitHub star button with live star count + programmatic starring via gh CLI
// Shows a callout popover when the backend says shouldPrompt is true (synced with CLI state)
function GitHubStarButton() {
  const [starCount, setStarCount] = useState<number | null>(null)
  const [starred, setStarred] = useState(false)
  const [ghAvailable, setGhAvailable] = useState(false)
  const [showCallout, setShowCallout] = useState(false)
  const calloutRef = useRef<HTMLDivElement>(null)
  const buttonRef = useRef<HTMLAnchorElement>(null)
  // The button is hidden in narrow windows; a callout nobody can see is not a
  // nudge, and must not hold the others back.
  const [calloutOnScreen, setCalloutOnScreen] = useState(false)
  useEffect(() => {
    setCalloutOnScreen(showCallout && (buttonRef.current?.getClientRects().length ?? 0) > 0)
  }, [showCallout])
  useNudgeVisible('github-star', calloutOnScreen)

  useEffect(() => {
    // Fetch star count from GitHub public API
    fetch('https://api.github.com/repos/skyhook-io/radar')
      .then(res => res.ok ? res.json() : null)
      .then(data => { if (data && typeof data.stargazers_count === 'number') setStarCount(data.stargazers_count) })
      .catch(() => {})

    // Check if user already starred (via backend/gh CLI) and whether to show prompt
    fetch(apiUrl('/github/starred'), { credentials: getCredentialsMode(), headers: getAuthHeaders() })
      .then(res => res.ok ? res.json() : null)
      .then(data => {
        if (data) {
          setStarred(data.starred)
          setGhAvailable(data.ghAvailable)
          if (data.shouldPrompt && !data.starred) {
            // Delay the callout, then re-check in case CLI prompted during the wait
            setTimeout(() => {
              fetch(apiUrl('/github/starred'), { credentials: getCredentialsMode(), headers: getAuthHeaders() })
                .then(res => res.ok ? res.json() : null)
                .then(fresh => {
                  if (fresh?.shouldPrompt && !fresh.starred) {
                    setShowCallout(true)
                  }
                })
                .catch(() => {})
            }, 3000)
          }
        }
      })
      .catch(() => {})
  }, [])

  const handleDismiss = useCallback(() => {
    setShowCallout(false)
    fetch(apiUrl('/github/dismiss'), { method: 'POST', credentials: getCredentialsMode(), headers: getAuthHeaders() }).catch(() => {})
  }, [])

  // Close callout when clicking outside
  useEffect(() => {
    if (!showCallout) return
    const handleClickOutside = (e: MouseEvent) => {
      if (
        calloutRef.current && !calloutRef.current.contains(e.target as Node) &&
        buttonRef.current && !buttonRef.current.contains(e.target as Node)
      ) {
        handleDismiss()
      }
    }
    document.addEventListener('mousedown', handleClickOutside)
    return () => document.removeEventListener('mousedown', handleClickOutside)
  }, [showCallout, handleDismiss])

  const handleClick = (e: React.MouseEvent) => {
    if (starred) return // Already starred, just let the link open GitHub

    if (ghAvailable) {
      // Star via backend gh CLI
      e.preventDefault()
      fetch(apiUrl('/github/star'), { method: 'POST', credentials: getCredentialsMode(), headers: getAuthHeaders() })
        .then(res => res.ok ? res.json() : null)
        .then(data => {
          if (data?.starred) {
            setStarred(true)
            setShowCallout(false)
            setStarCount(prev => prev !== null ? prev + 1 : prev)
          }
        })
        .catch(() => {
          // Fallback: open GitHub in browser
          openExternal('https://github.com/skyhook-io/radar')
        })
    } else {
      // No gh CLI — link opens GitHub; dismiss the callout
      setShowCallout(false)
      fetch(apiUrl('/github/dismiss'), { method: 'POST', credentials: getCredentialsMode(), headers: getAuthHeaders() }).catch(() => {})
    }
  }

  return (
    <div className="relative">
      <a
        ref={buttonRef}
        href="https://github.com/skyhook-io/radar"
        target="_blank"
        rel="noopener noreferrer"
        onClick={handleClick}
        aria-label={starred ? 'Open Radar on GitHub' : 'Star Radar on GitHub'}
        className="flex items-center gap-1.5 h-7 px-2 rounded-md transition-colors bg-theme-elevated hover:bg-theme-hover text-theme-text-secondary hover:text-theme-text-primary"
      >
        <svg className="w-4 h-4" viewBox="0 0 16 16" fill="currentColor"><path d="M8 0C3.58 0 0 3.58 0 8c0 3.54 2.29 6.53 5.47 7.59.4.07.55-.17.55-.38 0-.19-.01-.82-.01-1.49-2.01.37-2.53-.49-2.69-.94-.09-.23-.48-.94-.82-1.13-.28-.15-.68-.52-.01-.53.63-.01 1.08.58 1.23.82.72 1.21 1.87.87 2.33.66.07-.52.28-.87.51-1.07-1.78-.2-3.64-.89-3.64-3.95 0-.87.31-1.59.82-2.15-.08-.2-.36-1.02.08-2.12 0 0 .67-.21 2.2.82.64-.18 1.32-.27 2-.27s1.36.09 2 .27c1.53-1.04 2.2-.82 2.2-.82.44 1.1.16 1.92.08 2.12.51.56.82 1.27.82 2.15 0 3.07-1.87 3.75-3.65 3.95.29.25.54.73.54 1.48 0 1.07-.01 1.93-.01 2.2 0 .21.15.46.55.38A8.01 8.01 0 0016 8c0-4.42-3.58-8-8-8z"/></svg>
        <Star className={`w-3 h-3 hidden xl:block ${starred ? 'text-yellow-500 fill-current' : ''}`} />
        {starCount !== null && (
          <>
            <span className="w-px h-3 bg-theme-border hidden xl:block" />
            <span className="text-xs tabular-nums hidden xl:inline">{starCount.toLocaleString()}</span>
          </>
        )}
      </a>

      {/* Callout popover — synced with CLI star.json state */}
      <PopoverSurface
        open={showCallout}
        origin="top-right"
        ref={calloutRef}
        className="absolute top-full right-0 mt-2 w-64 p-3 bg-theme-raised border border-theme-border rounded-lg shadow-lg z-50"
      >
        {/* Arrow */}
        <div className="absolute -top-1.5 right-4 w-3 h-3 bg-theme-raised border-l border-t border-theme-border rotate-45" />
        <p className="text-sm text-theme-text-primary mb-2">
          Enjoying Radar? Show your support with a star!
        </p>
        <div className="flex items-center gap-2">
          <a
            href="https://github.com/skyhook-io/radar"
            target="_blank"
            rel="noopener noreferrer"
            onClick={handleClick}
            className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium bg-yellow-500/15 text-yellow-500 hover:bg-yellow-500/25 rounded-md transition-colors"
          >
            <Star className="w-3.5 h-3.5" />
            Star on GitHub
          </a>
          <button
            onClick={handleDismiss}
            className="px-2 py-1.5 text-xs text-theme-text-tertiary hover:text-theme-text-secondary transition-colors"
          >
            Maybe later
          </button>
        </div>
      </PopoverSurface>
    </div>
  )
}

// Theme toggle button component
function ThemeToggle() {
  const { theme, toggleTheme } = useTheme()

  return (
    <Tooltip content={`Switch to ${theme === 'dark' ? 'light' : 'dark'} mode`}>
    <button
      onClick={toggleTheme}
      aria-label={`Switch to ${theme === 'dark' ? 'light' : 'dark'} mode`}
      className="p-1.5 rounded-md bg-theme-elevated hover:bg-theme-hover text-theme-text-secondary hover:text-theme-text-primary transition-colors"
    >
      {theme === 'dark' ? (
        <Sun className="w-4 h-4" />
      ) : (
        <Moon className="w-4 h-4" />
      )}
    </button>
    </Tooltip>
  )
}

export default App
