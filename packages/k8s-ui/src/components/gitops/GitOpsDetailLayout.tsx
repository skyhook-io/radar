import { useEffect, useId, useState, type ComponentType, type ReactNode } from 'react'
import { ArrowDownUp, Clock3, GitBranch, GitCommit, Loader2, Pause, Play, RefreshCw, Settings, Trash2, XCircle, Zap } from 'lucide-react'
import { Collapse, CollapseChevron, useDisclosure } from '../ui/Collapse'
import { gitOpsDenialMessage, uniqueGitOpsPermissions, type GitOpsPermission } from '../../utils/gitops-permissions'
import { PaneLoader } from '../ui/PaneLoader'
import { AlertBanner } from '../ui/drawer-components'

import { HealthStatusBadge, SyncStatusBadge } from './GitOpsStatusBadge'
import { GitOpsIssuesBand, GitOpsStatusStrip } from './insights'
import { gitOpsSummaryParts } from './insights/GitOpsInsightViews'
import { compactSource } from './insights/insights-helpers'
import { GitOpsHealthSourceNotice } from './GitOpsHealthSourceNotice'
import { Tooltip } from '../ui/Tooltip'
import { RadarUpgradeNote, radarUpgradeNoteText } from '../ui/RadarUpgradeNote'
import type { GitOpsHealthStatus, GitOpsInsight, GitOpsIssue, GitOpsRemediation, SyncStatus } from '../../types'
import type { RadarUpgradeRequirement } from '../../types/fetch-error'

function argoAutoSyncControllerNote(controller: ArgoActionHandlers['autoSyncController'], enabling = false): string {
  if (!controller) return ''
  if (controller.kind === 'ApplicationSet') {
    return enabling
      ? ` ApplicationSet ${controller.name} may overwrite this setting. Enabling may apply pending changes immediately and bypass ApplicationSet rollout ordering. Review its template and rollout policy first.`
      : ` ApplicationSet ${controller.name} may overwrite this setting or control when this Application syncs. Review its template and rollout policy before changing auto-sync.`
  }
  return ` Application ${controller.name} manages this one from Git and may overwrite this setting when it syncs. Review its source before changing auto-sync.`
}

function argoResumeDescription(suspended: boolean, settings: ArgoActionHandlers['resumeSettings']): string {
  if (suspended) return 'Turn auto-sync back on with its current or saved settings.'
  if (!settings) return 'Turn on automated sync, so Argo applies new commits from Git.'
  return `Argo applies new commits${settings.selfHeal ? ' and reverts live edits (self-heal)' : ''}. Resources removed from Git are ${settings.prune ? 'deleted (prune on)' : 'kept (prune off)'}.`
}

const ARGO_ACTION_LABELS: Record<string, string> = {
  sync: 'sync',
  refresh: 'refresh',
  terminate: 'terminate a sync',
  suspend: 'change auto-sync',
  resume: 'change auto-sync',
  rollback: 'roll back',
}

// ---------------------------------------------------------------------------
// Props
// ---------------------------------------------------------------------------

export interface GitOpsDetailIdentity {
  kind: string           // 'applications' | 'kustomizations' | ...
  group: string          // 'argoproj.io' | 'kustomize.toolkit.fluxcd.io' | ''
  namespace: string
  name: string
  // toolLabel: "ArgoCD" | "FluxCD" — passed through as a chip; kept as a
  // free string so future tools (Komodor, Argo Workflows, etc.) don't need
  // an enum bump here. Omitted for a root that is not a GitOps resource,
  // which hides the tool/kind chip.
  toolLabel?: string
  // kindLabel: human-facing kind (e.g. "Application"). Caller does the
  // lookup against its API resource catalog.
  kindLabel: string
}

export interface GitOpsDetailLineage {
  // Parent in a nested-GitOps chain (app-of-apps, Kustomization-applies-
  // Kustomization). Renders an extra clickable breadcrumb segment.
  kind: string
  namespace: string
  name: string
  group: string
}

export interface GitOpsDetailStatus {
  sync: SyncStatus
  health: GitOpsHealthStatus
  // suspended is the *effective* suspended state (status-derived OR
  // suspended-by-Radar via annotations). Caller resolves the OR.
  suspended: boolean
}

export interface GitOpsDetailMetadata {
  // The "spec/config" facts under the title. Caller pre-formats each
  // string — formatSourceRepo, formatDestination, etc.
  project?: string
  repository?: string
  sources?: Array<{ repository?: string; path?: string; chart?: string; ref?: string }>
  path?: string
  chart?: string
  destination?: string
  destinationNamespace?: string
  // autoSyncMode: free-string description from insights.summary
  // (e.g. "auto-sync (prune)"). Renders as a fact when present.
  autoSyncMode?: string
}

export interface ArgoActionHandlers {
  onSyncRequested: () => void                    // opens caller's sync options dialog
  onRefresh: (kind: 'normal' | 'hard') => void
  onTerminate: () => void
  onSuspend: () => void
  onResume: () => void
  // Per-action busy state for spinner rendering. Caller maintains these
  // from React Query mutations or equivalent.
  syncing: boolean
  refreshing: boolean
  // refreshingKind: which refresh is in flight — 'normal' or 'hard'.
  // Drives which button shows the spinner so the caller doesn't have to
  // disambiguate from a single boolean.
  refreshingKind: 'normal' | 'hard'
  terminating: boolean
  suspending: boolean
  resuming: boolean
  // autoSyncEnabled: caller derives via isArgoAutoSyncEnabled.
  autoSyncEnabled: boolean
  // isRunning: caller derives from status.operationState.phase === 'Running'.
  isRunning: boolean
  operationInProgress?: boolean
  // Set when the connected Radar is too old to turn this app's auto-sync back
  // on (isArgoAutoSyncSwitchedOff): Enable auto-sync renders disabled, with
  // the upgrade note under the actions.
  resumeUpgrade?: RadarUpgradeRequirement | null
  // What Enable auto-sync turns on when Radar didn't suspend the app
  // (argoResumeSettings). Without it the tooltip makes no prune claim.
  resumeSettings?: { prune: boolean; selfHeal: boolean } | null
  resumeBlockedReason?: string
  // The Argo CD object that can turn auto-sync back on after Disable
  // (argoAutoSyncController); its tooltip names it.
  autoSyncController?: { kind: 'ApplicationSet' | 'Application'; name: string } | null
}

export interface FluxActionHandlers {
  onReconcile: () => void
  onSyncWithSource: () => void  // only invoked for Kustomization + HelmRelease
  onSuspend: () => void
  onResume: () => void
  reconciling: boolean
  syncingWithSource: boolean
  suspending: boolean
  resuming: boolean
}

export interface GitOpsHelmValuesData {
  yaml: string
  keyCount: number
  source: 'flux' | 'argo-object' | 'argo-string' | 'argo-parameters'
}

export type GitOpsDetailTab = 'topology' | 'changes' | 'activity'

export interface GitOpsDetailLayoutProps {
  // Identity
  identity: GitOpsDetailIdentity
  // Lineage breadcrumb (parent GitOps CR), null when none.
  parent?: GitOpsDetailLineage | null

  // Status
  status: GitOpsDetailStatus | null
  // Caller resolves terminating + tooltip text. `actionDisabledTooltip` is
  // what disabled action buttons show; `chipTooltip` is what the
  // [Terminating] chip shows.
  terminating: boolean
  terminatingChipTooltip: string
  terminatingActionTooltip: string

  // Spec/config row
  // Omitted for a root that is not a GitOps resource, which hides the
  // spec/config facts row.
  detail?: GitOpsDetailMetadata

  // Insights — drives StatusStrip + IssuesBand
  insight: GitOpsInsight | null
  insightLoading: boolean
  // Tree warnings are independent of the insights request's success.
  warnings?: string[]
  // Issue interactions — caller wires onSelectIssue to jump to Changes tab
  // and highlight the affected resource.
  onSelectIssue?: (issue: GitOpsIssue) => void
  // Remediation — caller handles each remediation kind (e.g. create-namespace
  // applies a manifest and triggers a follow-on sync).
  onRemediate?: (remediation: GitOpsRemediation) => void
  remediationPending?: boolean

  // Helm values disclosure — caller renders the values payload; this prop
  // controls whether the disclosure shows up + its open/closed state.
  helmValues?: GitOpsHelmValuesData | null
  helmValuesOpen?: boolean
  onToggleHelmValues?: () => void
  // helmValuesContent is the rendered YAML viewer (CodeViewer in OSS;
  // hub-web brings its own). Kept as a slot so the layout doesn't depend
  // on the OSS-specific CodeViewer component.
  helmValuesContent?: ReactNode

  // GitOpsHealthSourceNotice inputs: where its "Why?" link goes, and what
  // (if anything) to say after the remote-destination sentence. Both are
  // host decisions; the notice itself keys off `insight.summary`.
  healthDocsUrl?: string
  remoteDestinationHint?: ReactNode
  // Opens the host's Argo CD settings, when it has such a place.
  onOpenSettings?: () => void
  settingsNote?: string

  // Action buttons — Argo + Flux. Exactly one applies for any given CR.
  isArgoApp: boolean
  isFlux: boolean
  isFluxWorkload: boolean  // Kustomization | HelmRelease — gates the
                            // "Sync with source" button
  /**
   * Buttons gate on these capability action keys: selective sync → `sync`,
   * hard refresh → `refresh`, resource validation → `validate`, Flux source chain → `sync-with-source`.
   * A non-empty string disables with that reason; absent or empty means not restricted.
   */
  actionDisabledReasons?: Record<string, string | undefined>
  permissionCheckUnavailable?: boolean
  /**
   * Explanatory data for the restriction panel, keyed like actionDisabledReasons;
   * buttons gate on actionDisabledReasons. Denied lists operations checked and denied;
   * a denied read can hide later Flux source hops. Unsupported actions are not role restrictions.
   */
  actionPermissions?: Record<string, {
    allowed?: boolean
    unsupported?: boolean
    denied?: GitOpsPermission[]
  }>
  argo?: ArgoActionHandlers
  flux?: FluxActionHandlers

  // Tab state
  activeTab: GitOpsDetailTab
  onTabChange: (tab: GitOpsDetailTab) => void
  // Fullscreen mode hides the page chrome (header + status strip + tabs
  // become a single slim title bar) and lets the body region expand to
  // fill the viewport. Caller toggles + tracks state.
  fullscreen: boolean
  onToggleFullscreen: () => void
  // Tab body — caller renders the body for the active tab. The shell
  // provides the tab bar + chrome; the body is fully caller-owned so
  // hub-web and OSS can wire their own data sources without the layout
  // knowing.
  renderTabBody: (ctx: { tab: GitOpsDetailTab; fullscreen: boolean }) => ReactNode
  // Optional host slot: inline Git commit metadata next to the status strip's
  // latest revision (author, signature). Wired by the host to a data loader.
  renderRevisionMeta?: (revision: string) => ReactNode
  // Optional: top-right tab-bar accessory (Clear filters + Fullscreen
  // buttons in OSS, can be anything else in hub-web).
  renderTabBarAccessory?: (ctx: { tab: GitOpsDetailTab; fullscreen: boolean }) => ReactNode
  // Optional: counts/summary string in the middle of the tab bar (e.g.
  // OSS's TopologyCounts). Caller decides when to render it.
  renderTabBarCounts?: (ctx: { tab: GitOpsDetailTab }) => ReactNode

  // Loading / error state for the underlying resource fetch — caller
  // surfaces these on the body region (shell renders a spinner / error
  // banner that replaces the body).
  resourceLoading?: boolean
  resourceError?: Error | null

  // Navigation
  onNavigateRoot: () => void                  // back to /gitops list
  onNavigateParent?: () => void               // breadcrumb parent click
  // (No keyboard-shortcut prop on the layout — registration is
  // router-aware so callers wire `useRegisterShortcut` or equivalent
  // themselves.)

  // Fleet context — when true, render a destination cluster chip in the
  // header next to the title. Hub-web sets this to surface cross-cluster
  // lineage; OSS leaves it false so single-cluster Radar's UX is unchanged.
  isFleetContext?: boolean
  destinationCluster?: { id: string; name: string }

  // Tab-title side effect — sets document.title to "<name> · Radar" while
  // mounted, restores on unmount. Opt-in so hub-web fleet detail can pick
  // its own title format ("<name> — Fleet GitOps").
  manageDocumentTitle?: boolean
  documentTitleSuffix?: string                // defaults to " · Radar"

  // Children slot — for dialogs (SyncOptionsDialog, RollbackDialog, …)
  // that should portal to body. Caller owns dialog state. Children render
  // outside the layout's main flex column.
  children?: ReactNode
}

// ---------------------------------------------------------------------------
// Layout
// ---------------------------------------------------------------------------

export function GitOpsDetailLayout(props: GitOpsDetailLayoutProps) {
  const {
    identity,
    parent,
    status,
    terminating,
    terminatingChipTooltip,
    terminatingActionTooltip,
    detail,
    insight,
    insightLoading,
    warnings,
    onSelectIssue,
    onRemediate,
    remediationPending,
    helmValues,
    helmValuesOpen,
    onToggleHelmValues,
    helmValuesContent,
    healthDocsUrl,
    remoteDestinationHint,
    onOpenSettings,
    settingsNote,
    isArgoApp,
    isFlux,
    isFluxWorkload,
    argo,
    flux,
    activeTab,
    onTabChange,
    fullscreen,
    onToggleFullscreen,
    renderTabBody,
    renderRevisionMeta,
    renderTabBarAccessory,
    renderTabBarCounts,
    resourceLoading,
    resourceError,
    onNavigateRoot,
    onNavigateParent,
    isFleetContext,
    destinationCluster,
    manageDocumentTitle,
    documentTitleSuffix,
    children,
  } = props
  // One predicate for header, caret and panel: without content there is
  // nothing to open, so the header must not announce expanded.
  const helmValuesShown = !!helmValuesOpen && !!helmValuesContent
  const helmValuesDisclosure = useDisclosure(helmValuesShown)
  const [permissionsOpen, setPermissionsOpen] = useState(false)
  const permissionsDisclosure = useDisclosure(permissionsOpen)
  const rolePermissions = Object.values(props.actionPermissions || {}).filter(permission => !permission.unsupported)
  const allActionsRestricted = rolePermissions.length > 0 && rolePermissions.every(permission => permission.allowed === false)
  const deniedPermissions = uniqueGitOpsPermissions(rolePermissions.filter(permission => permission.allowed === false).flatMap(permission => permission.denied ?? []))
  const deniedArgoActions = [...new Set(Object.entries(ARGO_ACTION_LABELS)
    .filter(([action]) => action !== 'terminate' || argo?.isRunning)
    .filter(([action]) => props.actionPermissions?.[action]?.allowed === false && !props.actionPermissions[action].unsupported)
    .map(([, label]) => label))]
  const argoDenialReason = deniedArgoActions.length > 0
    ? `Kubernetes denied permission to ${deniedArgoActions.length === 1 ? deniedArgoActions[0] : `${deniedArgoActions.slice(0, -1).join(', ')} or ${deniedArgoActions.at(-1)}`} for this Application.`
    : undefined
  // With permission details, one merged sentence covers every denied action;
  // a host passing only reasons gets them listed as-is.
  const denialReasons = deniedPermissions.length > 0
    ? [isArgoApp && argoDenialReason ? argoDenialReason : gitOpsDenialMessage(deniedPermissions)]
    : [...new Set(Object.entries(props.actionDisabledReasons || {})
      .filter(([action]) => !props.actionPermissions?.[action]?.unsupported)
      .map(([, reason]) => reason)
      .filter((reason): reason is string => !!reason))]
  const deniedGrants = [...new Set(deniedPermissions
    .map(denial => `${denial.verb} ${denial.resource}${denial.group ? `.${denial.group}` : ''}${denial.name ? ` named ${denial.name}` : ''} in ${denial.namespace}`))]

  // Document title side effect — opt-in so hub-web can take ownership of
  // its own title format.
  useEffect(() => {
    if (!manageDocumentTitle) return
    const previous = document.title
    const suffix = documentTitleSuffix ?? ' · Radar'
    document.title = `${identity.name}${suffix}`
    return () => { document.title = previous }
  }, [identity.name, manageDocumentTitle, documentTitleSuffix])

  const effectiveSuspended = status?.suspended ?? false
  const argoOperationInProgress = argo?.operationInProgress ?? argo?.isRunning ?? false
  const argoSyncDisabled = effectiveSuspended || terminating || argoOperationInProgress || !!props.actionDisabledReasons?.['sync']
  const resumeUpgrade = isArgoApp && argo && !argo.autoSyncEnabled ? argo.resumeUpgrade ?? null : null
  const resumeBlockedReason = isArgoApp && argo && !argo.autoSyncEnabled ? argo.resumeBlockedReason : undefined
  const parts = terminating ? null : gitOpsSummaryParts(insight, renderRevisionMeta)
  const coverageWarnings = [...new Set([...(warnings ?? []), ...(insight?.warnings ?? [])])]
  const coverageNotice = !resourceLoading && !resourceError && coverageWarnings.length > 0 ? (
    <AlertBanner
      variant="warning"
      title="Limited resource view"
      items={coverageWarnings}
      className="shrink-0 rounded-none border-x-0 border-t-0"
    />
  ) : null
  // graphFullscreen hides everything chrome-side; the body region expands.
  // Mirrors the OSS GitOpsDetailView shell behavior so the visual chrome
  // class set carries through.
  const bodyShellClass = fullscreen
    ? 'fixed inset-0 z-[80] flex min-h-0 min-w-0 flex-col bg-theme-base'
    : 'flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden'

  return (
    <div className="flex h-full min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-theme-base">
      {!fullscreen && (
        <div className="shrink-0 border-b border-theme-border bg-theme-base px-4 py-2.5">
          <div className="flex items-start justify-between gap-3">
            <div className="flex min-w-0 flex-wrap items-center gap-2">
              <button
                type="button"
                onClick={onNavigateRoot}
                className="shrink-0 text-xs font-medium text-sky-500 transition-colors hover:text-sky-400"
              >
                GitOps
              </button>
              <span className="shrink-0 text-xs text-theme-text-tertiary">/</span>
              {parent && onNavigateParent && (
                <>
                  <button
                    type="button"
                    onClick={onNavigateParent}
                    className="shrink-0 truncate max-w-[200px] text-xs font-medium text-sky-500 transition-colors hover:text-sky-400"
                    title={`Open parent: ${parent.namespace ? `${parent.namespace}/` : ''}${parent.name}`}
                  >
                    {parent.namespace ? `${parent.namespace}/` : ''}{parent.name}
                  </button>
                  <span className="shrink-0 text-xs text-theme-text-tertiary">/</span>
                </>
              )}
              <h1 className="min-w-0 truncate text-lg font-semibold text-theme-text-primary">
                {identity.namespace ? `${identity.namespace}/` : ''}{identity.name}
              </h1>
              {/* Status badges suppressed on Terminating — last-observed
                  sync/health values become stale the moment deletion is
                  initiated; the Terminating chip becomes the sole status
                  indicator. */}
              {status && !terminating && (
                <>
                  <SyncStatusBadge sync={status.sync} suspended={effectiveSuspended} />
                  {!effectiveSuspended && <HealthStatusBadge health={status.health} />}
                </>
              )}
              {terminating && (
                <Tooltip content={terminatingChipTooltip}>
                  <span className="badge border border-orange-500/40 bg-orange-500/10 text-orange-400">
                    <Trash2 className="h-3 w-3" />
                    Terminating
                  </span>
                </Tooltip>
              )}
              {identity.toolLabel && (
                <span className="inline-flex shrink-0 items-center rounded border border-theme-border bg-theme-hover/50 px-1.5 py-0.5 text-[11px] font-medium text-theme-text-secondary">
                  {identity.toolLabel} · {identity.kindLabel}
                </span>
              )}
              {isFleetContext && destinationCluster && (
                // Cross-cluster lineage chip — fleet-only. Renders the
                // destination cluster alongside the tool/kind chip so
                // operators see at a glance which cluster the workloads
                // actually live in. Clickable navigation lives one level
                // up (the chip in the fleet list page) so the detail
                // header stays compact.
                <span className="inline-flex shrink-0 items-center gap-1 rounded border border-sky-500/40 bg-sky-500/10 px-1.5 py-0.5 text-[11px] font-medium text-sky-400">
                  Deployed to: {destinationCluster.name}
                </span>
              )}
              {parts?.operation}
            </div>
            {parts?.timing && <div className="mt-1 shrink-0 text-[11px] text-theme-text-tertiary">{parts.timing}</div>}
          </div>
          <div className="mt-2 flex flex-wrap items-center justify-end gap-x-4 gap-y-1.5">
            {!terminating && (detail || parts?.revision) && (
              <AppMetadata key={JSON.stringify([identity.namespace, identity.name, identity.kind])} detail={detail} revision={parts?.revision} />
            )}
            {terminating && detail?.destination && (
              <div className="min-w-0 text-[11px]"><AppFact label="Destination" value={detail.destination} /></div>
            )}
            <div className="ml-auto flex max-w-full flex-col items-end gap-1">
              <div className="flex flex-wrap items-center justify-end gap-2">
                {isArgoApp && argo && (
                  <>
                    <ActionButton
                      label="Sync…"
                      description="Apply manifests from Git to the cluster. Opens an options dialog (prune, dry-run, revision)."
                      icon={ArrowDownUp}
                      loading={argo.syncing}
                      onClick={argo.onSyncRequested}
                      disabled={argoSyncDisabled}
                      disabledReason={terminating
                        ? terminatingActionTooltip
                        : argoOperationInProgress
                          ? 'Wait for the current Argo operation to finish.'
                          : props.actionDisabledReasons?.['sync']}
                      primary
                    />
                    <ActionButton
                      label="Refresh"
                      description="Re-check Git for new commits and recompute sync status. Doesn't apply anything."
                      icon={RefreshCw}
                      loading={argo.refreshing && argo.refreshingKind === 'normal'}
                      disabled={!!props.actionDisabledReasons?.['refresh']}
                      disabledReason={props.actionDisabledReasons?.['refresh']}
                      onClick={() => argo.onRefresh('normal')}
                    />
                    <ActionButton
                      label="Hard refresh"
                      description="Like Refresh, but also bypasses Argo's manifest cache (re-renders Helm/Kustomize)."
                      icon={Zap}
                      loading={argo.refreshing && argo.refreshingKind === 'hard'}
                      disabled={!!props.actionDisabledReasons?.['refresh']}
                      disabledReason={props.actionDisabledReasons?.['refresh']}
                      onClick={() => argo.onRefresh('hard')}
                    />
                    {argo.isRunning && (
                      <ActionButton
                        label="Terminate"
                        description="Cancel the in-progress sync operation."
                        icon={XCircle}
                        loading={argo.terminating}
                        disabled={!!props.actionDisabledReasons?.['terminate']}
                        disabledReason={props.actionDisabledReasons?.['terminate']}
                        onClick={argo.onTerminate}
                        danger
                      />
                    )}
                    {argo.autoSyncEnabled ? (
                      <ActionButton
                        label="Disable auto-sync"
                        description={`Stop Argo from automatically syncing Git changes.${argoSyncDisabled ? '' : ' Manual Sync still works.'}${argoAutoSyncControllerNote(argo.autoSyncController)}`}
                        icon={Pause}
                        loading={argo.suspending}
                        onClick={argo.onSuspend}
                        disabled={terminating || !!props.actionDisabledReasons?.['suspend']}
                        disabledReason={terminating ? terminatingActionTooltip : props.actionDisabledReasons?.['suspend']}
                      />
                    ) : (
                      <ActionButton
                        label="Enable auto-sync"
                        description={argoResumeDescription(effectiveSuspended, argo.resumeSettings) + argoAutoSyncControllerNote(argo.autoSyncController, true)}
                        icon={Play}
                        loading={argo.resuming}
                        onClick={() => !resumeBlockedReason && !resumeUpgrade && argo.onResume()}
                        disabled={terminating || !!resumeUpgrade || !!resumeBlockedReason || !!props.actionDisabledReasons?.['resume']}
                        // A newer Radar is needed before any role grant can help, so its reason comes first.
                        disabledReason={terminating
                          ? terminatingActionTooltip
                          : resumeBlockedReason || (resumeUpgrade
                            ? radarUpgradeNoteText(resumeUpgrade)
                            : props.actionDisabledReasons?.['resume'])}
                      />
                    )}
                  </>
                )}
                {isFlux && flux && (
                  <>
                    <ActionButton
                      label="Reconcile"
                      description="Tell Flux to reconcile this resource now: re-read its source, re-apply the manifests, update status. Skips waiting for the regular reconciliation interval."
                      icon={RefreshCw}
                      loading={flux.reconciling}
                      onClick={flux.onReconcile}
                      disabled={effectiveSuspended || terminating || !!props.actionDisabledReasons?.['reconcile']}
                      disabledReason={terminating ? terminatingActionTooltip : props.actionDisabledReasons?.['reconcile']}
                      primary
                    />
                    {isFluxWorkload && (
                      <ActionButton
                        label="Sync with source"
                        description="Reconcile the upstream source CR (GitRepository/HelmRepository) first — re-fetching from Git or Helm — then reconcile this resource against the refreshed source."
                        icon={GitCommit}
                        loading={flux.syncingWithSource}
                        onClick={flux.onSyncWithSource}
                        disabled={terminating || !!props.actionDisabledReasons?.['sync-with-source']}
                        disabledReason={terminating ? terminatingActionTooltip : props.actionDisabledReasons?.['sync-with-source']}
                      />
                    )}
                    {effectiveSuspended ? (
                      <ActionButton
                        label="Resume"
                        description="Resume Flux reconciliation. Flux will start applying changes from the source again on its normal interval."
                        icon={Play}
                        loading={flux.resuming}
                        onClick={flux.onResume}
                        disabled={terminating || !!props.actionDisabledReasons?.['resume']}
                        disabledReason={terminating ? terminatingActionTooltip : props.actionDisabledReasons?.['resume']}
                      />
                    ) : (
                      <ActionButton
                        label="Suspend"
                        description="Pause Flux reconciliation. The resource stays exactly as-is — new commits in the source won't be applied until you resume."
                        icon={Pause}
                        loading={flux.suspending}
                        onClick={flux.onSuspend}
                        disabled={terminating || !!props.actionDisabledReasons?.['suspend']}
                        disabledReason={terminating ? terminatingActionTooltip : props.actionDisabledReasons?.['suspend']}
                      />
                    )}
                  </>
                )}
              </div>
              {resumeBlockedReason && <p className="max-w-md text-[11px] text-theme-text-tertiary">{resumeBlockedReason}</p>}
              {resumeUpgrade && <RadarUpgradeNote requirement={resumeUpgrade} className="max-w-md" />}
              {denialReasons.length > 0 && (
                <div className="flex flex-col items-end text-[11px] text-theme-text-tertiary">
                  <button type="button" {...permissionsDisclosure.buttonProps} onClick={() => setPermissionsOpen(value => !value)} className="inline-flex items-center gap-1 rounded px-1 hover:text-theme-text-secondary">
                    {allActionsRestricted ? 'Read-only' : 'Some actions restricted'} · <span className="underline decoration-dotted underline-offset-2">Why?</span>
                    <CollapseChevron open={permissionsOpen} />
                  </button>
                  <Collapse open={permissionsOpen} id={permissionsDisclosure.panelId}>
                    <div className="mt-1 w-[min(36rem,calc(100vw-2rem))] space-y-2 rounded border border-theme-border bg-theme-surface p-3 text-left text-xs text-theme-text-secondary">
                      {denialReasons.map(reason => <p key={reason}>{reason}</p>)}
                      <p>An admin can grant the Kubernetes identity access with a RoleBinding{deniedGrants.length > 0 ? ' allowing:' : '.'}</p>
                      {deniedGrants.length > 0 && <ul className="list-disc space-y-1 pl-4">
                        {deniedGrants.slice(0, 4).map(grant => <li key={grant}>{grant.split(' ').map((word, index) => <span key={index}><span className="inline-block max-w-full [overflow-wrap:anywhere]">{word}</span>{' '}</span>)}</li>)}
                        {deniedGrants.length > 4 && <li>And {deniedGrants.length - 4} more denied permission{deniedGrants.length === 5 ? '' : 's'}.</li>}
                      </ul>}
                      {deniedPermissions.some(denial => denial.name) && <p>Use <code>resourceNames</code> to limit access to the listed objects.</p>}
                      <div className="flex flex-wrap gap-3">
                        <a className="text-accent-text hover:underline" href="https://github.com/skyhook-io/radar/blob/main/docs/gitops.md#action-permissions" target="_blank" rel="noopener noreferrer">Action permissions</a>
                      </div>
                    </div>
                  </Collapse>
                </div>
              )}
              {props.permissionCheckUnavailable && (
                <p className="text-[11px] text-theme-text-tertiary">Couldn't check your permissions. You can still try.</p>
              )}
            </div>
          </div>
          {props.actionPermissions?.['sync-with-source']?.unsupported && props.actionDisabledReasons?.['sync-with-source'] && (
            <p className="mt-2 text-xs text-theme-text-tertiary">
              {props.actionDisabledReasons?.['sync-with-source']}
            </p>
          )}
        </div>
      )}
      {!fullscreen && (
        <>
          {coverageNotice}
          {(terminating || insightLoading) && <GitOpsStatusStrip insight={insight ?? undefined} loading={insightLoading} renderRevisionMeta={renderRevisionMeta} />}
          {parts?.progress && <div className="shrink-0 border-b border-theme-border px-4 py-1.5">{parts.progress}</div>}
          <GitOpsHealthSourceNotice compact summary={insight?.summary} changes={insight?.changes} docsUrl={healthDocsUrl} remoteDestinationHint={remoteDestinationHint} onOpenSettings={onOpenSettings} settingsNote={settingsNote} />
          <GitOpsIssuesBand
            issues={insight?.issues}
            terminating={terminating}
            onSelectIssue={onSelectIssue}
            remediationPending={remediationPending}
            onRemediate={onRemediate}
          />
          {helmValues && onToggleHelmValues && (
            <div className="shrink-0 border-b border-theme-border bg-theme-base">
              <button
                {...helmValuesDisclosure.buttonProps}
                type="button"
                onClick={onToggleHelmValues}
                className="flex w-full items-center gap-2 px-4 py-2 text-left text-xs text-theme-text-secondary hover:bg-theme-hover"
              >
                <CollapseChevron open={helmValuesShown} className="h-3.5 w-3.5" />
                <Settings className="h-3.5 w-3.5 shrink-0 text-theme-text-tertiary" />
                <span className="font-medium text-theme-text-primary">Helm values</span>
                <span className="tabular-nums text-theme-text-tertiary">
                  {helmValues.keyCount} {helmValues.keyCount === 1 ? 'key' : 'keys'}
                </span>
                {helmValues.source === 'argo-parameters' && (
                  <span className="text-[10px] uppercase tracking-wider text-theme-text-tertiary">parameters</span>
                )}
              </button>
              {/* The values viewer is a full code pane; keep it out of the tree
                  while closed rather than paying for it on every detail open. */}
              <Collapse open={helmValuesShown} unmountOnExit id={helmValuesDisclosure.panelId}>
                <div className="border-t border-theme-border bg-theme-surface px-4 py-3">
                  {helmValuesContent}
                </div>
              </Collapse>
            </div>
          )}
        </>
      )}

      {resourceLoading ? (
        <PaneLoader label="Loading GitOps resource…" className="flex-1" />
      ) : resourceError ? (
        <div className="p-4 text-sm text-red-500">Failed to load GitOps view: {resourceError.message}</div>
      ) : (
        <div className={bodyShellClass}>
          {fullscreen && coverageNotice}
          <div className="flex shrink-0 items-center justify-between gap-3 border-b border-theme-border bg-theme-base px-4 py-2">
            <div className="flex items-center gap-1 rounded-md border border-theme-border bg-theme-surface p-1">
              <ViewButton active={activeTab === 'topology'} icon={GitBranch} label="Topology" onClick={() => onTabChange('topology')} />
              <ViewButton active={activeTab === 'changes'} icon={GitCommit} label="Resources" onClick={() => onTabChange('changes')} />
              <ViewButton active={activeTab === 'activity'} icon={Clock3} label="Activity" onClick={() => onTabChange('activity')} />
            </div>
            {fullscreen ? (
              <div className="min-w-0 flex-1 truncate text-sm font-medium text-theme-text-primary">
                {identity.namespace ? `${identity.namespace}/` : ''}{identity.name}
              </div>
            ) : (
              renderTabBarCounts?.({ tab: activeTab })
            )}
            <div className="flex min-w-0 flex-wrap items-center justify-end gap-2">
              {!fullscreen && activeTab !== 'changes' && parts?.attention && (
                <span className="text-right text-[11px] text-theme-text-secondary">Resources: {parts.attention}</span>
              )}
              {renderTabBarAccessory?.({ tab: activeTab, fullscreen })}
              {activeTab === 'topology' && (
                <button
                  type="button"
                  onClick={onToggleFullscreen}
                  className="rounded-md border border-theme-border bg-theme-surface px-2 py-1 text-xs text-theme-text-secondary hover:bg-theme-hover hover:text-theme-text-primary"
                >
                  {fullscreen ? 'Exit fullscreen' : 'Fullscreen'}
                </button>
              )}
            </div>
          </div>

          {renderTabBody({ tab: activeTab, fullscreen })}
        </div>
      )}
      {children}
    </div>
  )
}

// ---------------------------------------------------------------------------
// Small subcomponents kept private to keep the public surface narrow.
// AppFact, ActionButton, ViewButton are tightly coupled to the layout's
// visual language; if a caller needs them standalone we can export later.
// ---------------------------------------------------------------------------

function AppMetadata({ detail, revision }: { detail?: GitOpsDetailMetadata; revision?: ReactNode }) {
  const [open, setOpen] = useState(false)
  const { panelId, buttonProps } = useDisclosure(open)
  const sourcePath = detail?.path || detail?.chart
  const source = detail?.repository
    ? [compactSource(detail.repository), sourcePath].filter(Boolean).join(' · ')
    : sourcePath
  const sources = detail?.sources ?? []
  const hasDetails = detail?.repository || sourcePath || detail?.project || sources.length > 0
  return (
    <div className="min-w-0 flex-[1_1_28rem] text-[11px] text-theme-text-tertiary">
      <div className="flex flex-wrap items-center gap-x-2.5 gap-y-1">
        <div className="flex min-w-0 max-w-full items-center gap-2.5 [&>*]:min-w-0">
          {sources.length > 1
            ? <span className="shrink-0 font-medium text-theme-text-primary">{sources.length} sources</span>
            : source && <AppFact label="Source" value={source} />}
          {hasDetails && (
            <button type="button" {...buttonProps} onClick={() => setOpen(!open)} className="inline-flex shrink-0 items-center gap-0.5 text-accent-text hover:underline">
              App details <CollapseChevron open={open} />
            </button>
          )}
        </div>
        {detail?.destination && <AppFact label="Destination" value={detail.destination} />}
        {detail?.autoSyncMode && <AppFact label="Sync mode" value={detail.autoSyncMode === 'Manual' ? 'Auto-sync off' : detail.autoSyncMode} />}
        {detail?.project && detail.project !== 'default' && <AppFact label="Project" value={detail.project} />}
        {revision}
      </div>
      <Collapse open={open} id={panelId}>
        <dl className="mt-2 grid max-h-48 grid-cols-[max-content_minmax(0,1fr)] gap-x-3 gap-y-1 overflow-auto [overflow-wrap:anywhere]">
          {detail?.project && <AppDetailFact label="Project" value={detail.project} />}
          {sources.length > 1 ? sources.map(({ repository, path, chart, ref }, index) => (
            <AppDetailFact key={index} label={`Source ${index + 1}`} value={[repository, path, chart, ref && `$${ref}`].filter(Boolean).join(' · ') || 'Source details unavailable'} />
          )) : (
            <>
              {detail?.repository && <AppDetailFact label="Repository" value={detail.repository} />}
              {detail?.path && <AppDetailFact label="Path" value={detail.path} />}
              {detail?.chart && <AppDetailFact label="Chart" value={detail.chart} />}
            </>
          )}
        </dl>
      </Collapse>
    </div>
  )
}

function AppDetailFact({ label, value }: { label: string; value: string }) {
  return <><dt>{label}</dt><dd className="text-theme-text-primary">{value}</dd></>
}

function AppFact({ label, value }: { label: string; value: string }) {
  // inline-flex sizes each fact to its content; flex-wrap on the parent
  // handles row breaks. max-w-full + truncate guard against single facts
  // wider than the screen (very long destination URLs).
  return (
    <span className="inline-flex min-w-0 max-w-full items-baseline gap-1">
      <span className="shrink-0 text-theme-text-tertiary">{label}:</span>
      <Tooltip content={value} delay={400} wrapperClassName="min-w-0">
        <span className="block truncate text-theme-text-primary">{value}</span>
      </Tooltip>
    </span>
  )
}

function ViewButton({
  active,
  icon: Icon,
  label,
  onClick,
}: {
  active: boolean
  icon: ComponentType<{ className?: string }>
  label: string
  onClick: () => void
}) {
  return (
    <button
      type="button"
      onClick={onClick}
      className={`inline-flex items-center gap-1.5 rounded px-2.5 py-1 text-xs font-medium transition-colors ${
        active
          ? 'bg-skyhook-500 text-on-brand'
          : 'text-theme-text-secondary hover:bg-theme-hover hover:text-theme-text-primary'
      }`}
    >
      <Icon className="h-3.5 w-3.5" />
      {label}
    </button>
  )
}

function ActionButton({
  label,
  description,
  icon: Icon,
  loading,
  disabled,
  disabledReason,
  danger,
  primary,
  onClick,
}: {
  label: string
  description?: string
  icon: ComponentType<{ className?: string }>
  loading?: boolean
  disabled?: boolean
  disabledReason?: string
  danger?: boolean
  primary?: boolean
  onClick: () => void
}) {
  // primary → brand fill (one per page); danger → red (destructive);
  // default → bordered ghost on theme surface (secondary actions).
  const variantClass = primary
    ? 'btn-brand'
    : danger
      ? 'border border-red-500/40 bg-red-500/10 text-red-500 hover:bg-red-500/20'
      : 'border border-theme-border bg-theme-surface text-theme-text-secondary hover:bg-theme-hover hover:text-theme-text-primary'
  const reasonId = useId()
  const hasDisabledReason = !!(disabled && disabledReason)
  const tooltip = hasDisabledReason ? disabledReason : description
  return (
    <>
      {hasDisabledReason && <span id={reasonId} className="sr-only">{disabledReason}</span>}
      <Tooltip content={tooltip} disabled={!tooltip} preserveWords={hasDisabledReason}>
        <button
          type="button"
          onClick={() => { if (!disabled && !loading) onClick() }}
          disabled={loading || (disabled && !hasDisabledReason)}
          aria-disabled={disabled || undefined}
          aria-describedby={hasDisabledReason ? reasonId : undefined}
          className={`inline-flex items-center gap-1.5 rounded-md px-2.5 py-1.5 text-xs font-medium transition-colors disabled:cursor-not-allowed disabled:opacity-50 aria-disabled:cursor-not-allowed aria-disabled:opacity-50 ${variantClass}`}
        >
          {loading ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Icon className="h-3.5 w-3.5" />}
          {label}
        </button>
      </Tooltip>
    </>
  )
}
