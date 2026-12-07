import type { ReactNode } from 'react'
import { ArrowRight, ExternalLink, FileDiff, Layers, Server, Settings2 } from 'lucide-react'
import type { ResourceRef } from '../../../types/core'
import { SEVERITY_TEXT } from '../../../utils/badge-colors'
import { pluralize } from '../../../utils/pluralize'
import {
  SVELTOS_CLUSTER_GROUP,
  SVELTOS_CONFIG_GROUP,
  SVELTOS_PROBLEM_STATES,
  SVELTOS_STATE_LABEL,
  SVELTOS_STATE_TONE,
  firstSveltosReasonLine,
  formatSveltosChartVersion,
  sveltosClusterConnectionStatus,
  sveltosClusterKey,
  sveltosDeliveryCertainty,
  sveltosPauseLabel,
  sveltosProfileGitOpsPath,
  sveltosSyncModeLabel,
  type SveltosClusterDrawerFacts,
  type SveltosClusterRef,
  type SveltosFeatureDetail,
  type SveltosPauseState,
  type SveltosProfileDeliverySummary,
  type SveltosProfileDrawerFacts,
  type SveltosSpecSummary,
  type SveltosSummaryDrawerFacts,
} from '../../gitops/sveltos-display'
import { SveltosTargetDiagnostics, type SveltosTargetDiagnosticsData } from '../../gitops/SveltosTargetDiagnostics'
import { Badge } from '../../ui/Badge'
import { TimeValue } from '../../ui/ScheduleValue'
import { AlertBanner, LabelSelectorDisplay, Property, PropertyList, ResourceLink } from '../../ui/drawer-components'
import { SveltosActionButton, SveltosCard, SveltosDetailLayout, SveltosTile, SveltosTileGrid } from './SveltosRendererLayout'

type Navigate = (ref: ResourceRef) => void

export interface SveltosProfileFactsData {
  kind: 'ClusterProfile' | 'Profile'
  namespace?: string
  specSummary: SveltosSpecSummary
  syncMode?: string
  modeNote?: string
  pauseState?: SveltosPauseState
  reconciliationLabel?: string
  maxUpdate?: string
  tier?: number
  dependsOn?: string[]
  envelopeTruncated?: string[]
}

export type SveltosSummaryFactsData = SveltosTargetDiagnosticsData

export function SveltosTargetLink({
  target,
  onNavigate,
}: {
  target: Pick<SveltosClusterRef, 'group' | 'kind' | 'namespace' | 'name'>
  onNavigate?: Navigate
}) {
  return (
    <ResourceLink
      name={target.name}
      namespace={target.namespace}
      kind={target.kind}
      group={target.group}
      label={`${target.namespace}/${target.name}`}
      onNavigate={onNavigate}
    />
  )
}

function shortenedNote(shown: number, total?: number): string {
  return total != null && total > shown
    ? `List shortened (showing ${shown} of ${total})`
    : 'List shortened'
}

function latestFeatureTimestamp(features: readonly SveltosFeatureDetail[] | undefined): string | undefined {
  let latest: string | undefined
  let latestMs = -Infinity
  for (const feature of features ?? []) {
    if (!feature.lastAppliedTime) continue
    const ms = Date.parse(feature.lastAppliedTime)
    if (!Number.isNaN(ms)) {
      if (ms > latestMs) {
        latestMs = ms
        latest = feature.lastAppliedTime
      }
    } else if (!latest) {
      latest = feature.lastAppliedTime
    }
  }
  return latest
}

export function SveltosProfileFacts({
  facts,
  onNavigate,
}: {
  facts: SveltosProfileFactsData
  onNavigate?: Navigate
}) {
  const { specSummary, syncMode, modeNote, pauseState, reconciliationLabel, maxUpdate, tier, dependsOn, envelopeTruncated } = facts
  const cut = new Set(envelopeTruncated ?? [])
  const selector = specSummary.clusterSelector
  const matchLabelsCount = Object.keys(selector?.matchLabels ?? {}).length
  const matchExpressionsCount = selector?.matchExpressions?.length ?? 0
  const hasSelector = matchLabelsCount > 0 || matchExpressionsCount > 0
  const selectorShortened =
    cut.has('specSummary.clusterSelector.matchLabels') ||
    cut.has('specSummary.clusterSelector.matchExpressions') ||
    (selector?.matchLabelsTotal ?? 0) > matchLabelsCount ||
    (selector?.matchExpressionsTotal ?? 0) > matchExpressionsCount

  const clusterRefs = specSummary.clusterRefs ?? []
  const refsShortened = cut.has('specSummary.clusterRefs') || (specSummary.clusterRefsTotal ?? 0) > clusterRefs.length
  const setRefs = specSummary.setRefs ?? []
  const setsShortened = cut.has('specSummary.setRefs') || (specSummary.setRefsTotal ?? 0) > setRefs.length
  const helmCharts = specSummary.helmCharts ?? []
  const helmChartsShortened = cut.has('specSummary.helmCharts') || (specSummary.helmChartsTotal ?? 0) > helmCharts.length
  const policyRefs = specSummary.policyRefs ?? []
  const policyRefsShortened = cut.has('specSummary.policyRefs') || (specSummary.policyRefsTotal ?? 0) > policyRefs.length
  const kustomizationRefs = specSummary.kustomizationRefs ?? []
  const kustomizationRefsShortened =
    cut.has('specSummary.kustomizationRefs') || (specSummary.kustomizationRefsTotal ?? 0) > kustomizationRefs.length
  const deps = dependsOn ?? []
  const depsShortened = cut.has('dependsOn')
  const pauseLabel = sveltosPauseLabel(pauseState, reconciliationLabel)
  const syncModeDisplay = modeNote || sveltosSyncModeLabel(syncMode)
  const setKind = facts.kind === 'ClusterProfile' ? 'ClusterSet' : 'Set'
  const profileNs = facts.kind === 'Profile' ? facts.namespace : undefined

  return (
    <PropertyList>
      <Property
        label="Cluster selector"
        value={
          <div className="space-y-1">
            {hasSelector || !selectorShortened ? (
              <LabelSelectorDisplay selector={hasSelector ? selector : undefined} emptyText="No label selector specified" />
            ) : null}
            {selectorShortened && <p className="text-xs text-theme-text-tertiary">List shortened</p>}
          </div>
        }
      />
      <Property
        label="Cluster references"
        value={
          clusterRefs.length > 0 || refsShortened ? (
            <div className="space-y-1">
              {clusterRefs.length > 0 && (
                <div className="flex flex-wrap gap-x-3 gap-y-1">
                  {clusterRefs.map(target => (
                    <SveltosTargetLink key={sveltosClusterKey(target)} target={target} onNavigate={onNavigate} />
                  ))}
                </div>
              )}
              {refsShortened && (
                <p className="text-xs text-theme-text-tertiary">{shortenedNote(clusterRefs.length, specSummary.clusterRefsTotal)}</p>
              )}
            </div>
          ) : undefined
        }
      />
      <Property
        label={facts.kind === 'ClusterProfile' ? 'Cluster sets' : 'Sets'}
        value={
          setRefs.length > 0 || setsShortened ? (
            <div className="space-y-1">
              {setRefs.length > 0 && (
                <div className="flex flex-wrap gap-x-3 gap-y-1">
                  {setRefs.map(setName => (
                    <ResourceLink
                      key={setName}
                      name={setName}
                      namespace={profileNs}
                      kind={setKind}
                      group={SVELTOS_CLUSTER_GROUP}
                      onNavigate={onNavigate}
                    />
                  ))}
                </div>
              )}
              {setsShortened && (
                <p className="text-xs text-theme-text-tertiary">{shortenedNote(setRefs.length, specSummary.setRefsTotal)}</p>
              )}
            </div>
          ) : undefined
        }
      />
      <Property
        label="Helm charts"
        value={
          helmCharts.length > 0 || helmChartsShortened ? (
            <div className="space-y-1.5">
              {helmCharts.map((chart, index) => {
                const chartLabel = chart.chartName || chart.releaseName || 'Chart'
                const releaseTarget = [chart.releaseNamespace, chart.releaseName].filter(Boolean).join('/')
                return (
                  <div
                    key={`${chart.releaseNamespace ?? ''}/${chart.releaseName ?? ''}/${chart.chartName ?? index}`}
                    className="card-inner flex flex-wrap items-center gap-x-2 gap-y-1 text-xs"
                  >
                    <span className="font-medium text-theme-text-primary">{chartLabel}</span>
                    {chart.chartVersion && (
                      <Badge tone="structural" size="sm">
                        {formatSveltosChartVersion(chart.chartVersion)}
                      </Badge>
                    )}
                    {releaseTarget && <span className="font-mono text-theme-text-secondary">release {releaseTarget}</span>}
                    {chart.helmChartAction && chart.helmChartAction !== 'Install' && (
                      <Badge tone="note" size="sm">{chart.helmChartAction}</Badge>
                    )}
                    {chart.repositoryURL && (
                      <span className="truncate text-theme-text-tertiary">{chart.repositoryURL}</span>
                    )}
                  </div>
                )
              })}
              {helmChartsShortened && (
                <p className="text-xs text-theme-text-tertiary">{shortenedNote(helmCharts.length, specSummary.helmChartsTotal)}</p>
              )}
            </div>
          ) : undefined
        }
      />
      <Property
        label="Policy references"
        value={
          policyRefs.length > 0 || policyRefsShortened ? (
            <div className="space-y-1">
              {policyRefs.length > 0 && (
                <ul className="space-y-1">
                  {policyRefs.map((ref, index) => (
                    <li
                      key={`${ref.kind}/${ref.namespace ?? ''}/${ref.name}/${index}`}
                      className="flex flex-wrap items-center gap-1.5 text-xs"
                    >
                      <Badge kind={ref.kind} size="sm">{ref.kind}</Badge>
                      <ResourceLink
                        name={ref.name}
                        namespace={ref.namespace || profileNs}
                        kind={ref.kind}
                        label={[ref.namespace, ref.name].filter(Boolean).join('/')}
                        onNavigate={onNavigate}
                      />
                      {ref.deploymentType && <span className="text-theme-text-tertiary">· {ref.deploymentType}</span>}
                    </li>
                  ))}
                </ul>
              )}
              {policyRefsShortened && (
                <p className="text-xs text-theme-text-tertiary">{shortenedNote(policyRefs.length, specSummary.policyRefsTotal)}</p>
              )}
            </div>
          ) : undefined
        }
      />
      <Property
        label="Kustomizations"
        value={
          kustomizationRefs.length > 0 || kustomizationRefsShortened ? (
            <div className="space-y-1">
              {kustomizationRefs.length > 0 && (
                <ul className="space-y-1">
                  {kustomizationRefs.map((ref, index) => (
                    <li
                      key={`${ref.kind}/${ref.namespace ?? ''}/${ref.name}/${ref.path ?? ''}/${index}`}
                      className="flex flex-wrap items-center gap-1.5 text-xs"
                    >
                      <Badge kind={ref.kind} size="sm">{ref.kind}</Badge>
                      <ResourceLink
                        name={ref.name}
                        namespace={ref.namespace || profileNs}
                        kind={ref.kind}
                        label={[ref.namespace, ref.name].filter(Boolean).join('/')}
                        onNavigate={onNavigate}
                      />
                      {ref.path && <span className="font-mono text-theme-text-tertiary">{ref.path}</span>}
                    </li>
                  ))}
                </ul>
              )}
              {kustomizationRefsShortened && (
                <p className="text-xs text-theme-text-tertiary">
                  {shortenedNote(kustomizationRefs.length, specSummary.kustomizationRefsTotal)}
                </p>
              )}
            </div>
          ) : undefined
        }
      />
      <Property
        label="Depends on"
        value={
          deps.length > 0 || depsShortened ? (
            <div className="space-y-1">
              {deps.length > 0 && (
                <div className="flex flex-wrap gap-x-3 gap-y-1">
                  {deps.map(depName => (
                    <ResourceLink
                      key={depName}
                      name={depName}
                      namespace={profileNs}
                      kind={facts.kind}
                      group={SVELTOS_CONFIG_GROUP}
                      onNavigate={onNavigate}
                    />
                  ))}
                </div>
              )}
              {depsShortened && <p className="text-xs text-theme-text-tertiary">List shortened</p>}
            </div>
          ) : undefined
        }
      />
      <Property label="Sync mode" value={syncModeDisplay || undefined} />
      <Property label="Max update" value={maxUpdate || undefined} />
      <Property label="Tier" value={tier} />
      <Property label="Reconciliation" value={pauseLabel ? <Badge severity="neutral">{pauseLabel}</Badge> : undefined} />
      <Property label="Suspension reason" value={specSummary.suspensionReason || undefined} />
    </PropertyList>
  )
}

export function SveltosProfileRenderer({
  data,
  facts,
  delivery,
  deliveryError,
  expanded,
  sidebar,
  extraFooter,
  onNavigate,
  onNavigateGitOpsPath,
  headerHasGitOpsLink,
}: {
  data?: { kind?: string; metadata?: { name?: string; namespace?: string } }
  facts?: SveltosProfileDrawerFacts
  delivery?: SveltosProfileDeliverySummary
  deliveryError?: string
  expanded?: boolean
  sidebar?: ReactNode
  extraFooter?: ReactNode
  onNavigate?: Navigate
  onNavigateGitOpsPath?: (path: string) => void
  headerHasGitOpsLink?: boolean
}) {
  if (!facts) {
    return (
      <SveltosDetailLayout fullscreen={expanded} sidebar={sidebar} extraFooter={extraFooter}>
        <SveltosCard title="Sveltos profile" icon={Layers} fullscreen={expanded}>
          <p className="text-xs text-theme-text-tertiary">Sveltos profile facts are not available for this read.</p>
        </SveltosCard>
      </SveltosDetailLayout>
    )
  }

  const kind = data?.kind === 'Profile' ? 'Profile' : 'ClusterProfile'
  const profileName = data?.metadata?.name ?? ''
  const profileNs = kind === 'Profile' ? (data?.metadata?.namespace ?? '') : ''
  const gitOpsPath = profileName ? sveltosProfileGitOpsPath(kind, profileNs, profileName) : undefined
  const isDryRun = facts.syncMode === 'DryRun'
  const pauseLabel = sveltosPauseLabel(facts.pauseState, facts.reconciliationLabel)
  const syncModeLabel = sveltosSyncModeLabel(facts.syncMode) || 'Not reported'

  const totalTargets = delivery?.counts.total ?? 0
  const deliveredCount = delivery?.counts.delivered ?? 0
  const unknownCount = delivery?.counts.unknown ?? 0
  const { hasUnreadTargets, deliveryUnknown, boundCount } = delivery
    ? sveltosDeliveryCertainty({
        counts: delivery.counts,
        deliveryLabel: delivery.deliveryLabel,
        targetsNotEvaluated: facts.targetsNotEvaluated,
        dryRun: isDryRun,
      })
    : { hasUnreadTargets: false, deliveryUnknown: false, boundCount: (n: number) => String(n) }

  const failedCount = delivery?.counts.failed ?? 0
  const conflictCount = (delivery?.counts.conflict ?? 0) + (delivery?.counts.wouldConflict ?? 0)
  const blockedCount = delivery?.counts.blocked ?? 0
  const waitingCount = delivery?.counts.waiting ?? 0
  const attentionTotal = failedCount + conflictCount + blockedCount + waitingCount
  const attentionParts = [
    failedCount > 0 && `${boundCount(failedCount)} failed`,
    (delivery?.counts.conflict ?? 0) > 0 && `${boundCount(delivery!.counts.conflict!)} in conflict`,
    (delivery?.counts.wouldConflict ?? 0) > 0 && `${boundCount(delivery!.counts.wouldConflict!)} would conflict`,
    blockedCount > 0 && `${boundCount(blockedCount)} blocked`,
    waitingCount > 0 && `${boundCount(waitingCount)} waiting`,
  ].filter(Boolean) as string[]

  const deliveryState = delivery?.boardState || delivery?.worst
  const deliveredBound = delivery ? `${boundCount(deliveredCount)}/${totalTargets}` : undefined
  const showRolloutTile = Boolean(delivery)
  const visibleTargets = delivery ? delivery.targets.slice(0, expanded ? 20 : 5) : []
  const strippedDryRunNote = facts.modeNote?.replace(/^dry run\s*·\s*/i, '').trim()
  const syncModeSubtitle = isDryRun
    ? (strippedDryRunNote
        ? strippedDryRunNote.charAt(0).toUpperCase() + strippedDryRunNote.slice(1)
        : 'Nothing applied')
    : (facts.modeNote && facts.modeNote !== syncModeLabel ? facts.modeNote : undefined)

  const alerts = delivery?.rolloutHalted ? (
    <AlertBanner
      variant="alert"
      className="mb-0"
      title="Rollout halted"
      message={
        delivery.rolloutHaltedBy && delivery.rolloutHaltedBy.length > 0
          ? `Updates are failing on ${delivery.rolloutHaltedBy.map(ref => `${ref.namespace}/${ref.name}`).join(', ')}. Remaining clusters are waiting for a rollout slot.`
          : 'Updates are failing and no rollout slots are free.'
      }
    />
  ) : undefined

  const actions = gitOpsPath && onNavigateGitOpsPath && !headerHasGitOpsLink ? (
    <div className="flex flex-wrap items-center gap-2">
      <SveltosActionButton variant="primary" onClick={() => onNavigateGitOpsPath(gitOpsPath)}>
        {isDryRun ? <FileDiff className="h-3.5 w-3.5" /> : <ExternalLink className="h-3.5 w-3.5" />}
        {isDryRun ? 'Open dry-run plan' : 'Open in GitOps'}
      </SveltosActionButton>
    </div>
  ) : undefined

  const glance = (
    <div className="space-y-2">
    <SveltosTileGrid fullscreen={expanded} columns={delivery ? 4 : 2}>
      {delivery ? (
        <>
          <SveltosTile
            fullscreen={expanded}
            label={isDryRun ? 'Targets' : 'Delivery'}
            badge={
              deliveryState && !(isDryRun && deliveryState === 'dry-run') ? (
                <Badge severity={SVELTOS_STATE_TONE[deliveryState].badge} size="sm">
                  {SVELTOS_STATE_LABEL[deliveryState]}
                </Badge>
              ) : undefined
            }
            value={
              facts.targetsNotEvaluated
                ? 'Not evaluated'
                : isDryRun
                  ? pluralize(totalTargets, 'cluster')
                  : totalTargets === 0
                    ? '0 clusters'
                    : deliveryUnknown
                      ? 'Delivery unknown'
                      : `${deliveredBound} delivered`
            }
            subtitle={
              (() => {
                const baseSubtitle = facts.targetsNotEvaluated
                  ? 'Paused'
                  : deliveryUnknown || hasUnreadTargets
                    ? (unknownCount > 0 ? `${pluralize(unknownCount, 'cluster')} unreadable` : 'Partial cluster coverage')
                    : totalTargets === 0
                      ? 'No matching clusters'
                      : undefined
                if (delivery.refreshError) {
                  return (
                    <span className="space-y-0.5">
                      {baseSubtitle && <span className="block">{baseSubtitle}</span>}
                      <span className="block text-theme-text-tertiary" title={delivery.refreshError}>
                        Couldn't refresh delivery
                      </span>
                    </span>
                  )
                }
                return baseSubtitle
              })()
            }
          />
          <SveltosTile
            fullscreen={expanded}
            label="Needs attention"
            value={
              <span
                className={
                  facts.targetsNotEvaluated
                    ? SEVERITY_TEXT.neutral
                    : failedCount > 0 || (delivery.counts.conflict ?? 0) > 0
                      ? SEVERITY_TEXT.error
                      : blockedCount > 0 || (delivery.counts.wouldConflict ?? 0) > 0
                        ? SEVERITY_TEXT.warning
                        : attentionTotal > 0
                          ? 'text-theme-text-primary'
                          : SEVERITY_TEXT.neutral
                }
              >
                {facts.targetsNotEvaluated
                  ? 'Not evaluated'
                  : attentionTotal > 0
                    ? `${hasUnreadTargets && attentionTotal < totalTargets ? '≥' : ''}${pluralize(attentionTotal, 'cluster')}`
                    : unknownCount > 0 && unknownCount === totalTargets
                      ? 'Unknown'
                      : hasUnreadTargets
                        ? 'None in readable scope'
                        : 'None'}
              </span>
            }
            subtitle={
              facts.targetsNotEvaluated
                ? 'Paused'
                : attentionParts.length > 0
                  ? attentionParts.join(' · ')
                  : unknownCount > 0
                    ? `${pluralize(unknownCount, 'cluster')} unreadable`
                    : undefined
            }
          />
        </>
      ) : (
        <SveltosTile
          fullscreen={expanded}
          label="Matching clusters"
          value={facts.targetsNotEvaluated ? 'Not evaluated (paused)' : String(facts.matchingCount)}
          subtitle={facts.targetsNotEvaluated ? 'Targets are not evaluated while paused' : 'Recorded by Sveltos'}
        />
      )}
      <SveltosTile
        fullscreen={expanded}
        label="Sync mode"
        badge={pauseLabel ? <Badge severity="neutral" size="sm">{pauseLabel}</Badge> : undefined}
        value={syncModeLabel}
        subtitle={syncModeSubtitle}
      />
      {showRolloutTile && (
        <SveltosTile
          fullscreen={expanded}
          label="Rollout"
          value={
            facts.maxUpdate
              ? `Max update ${facts.maxUpdate}`
              : facts.tier != null
                ? `Tier ${facts.tier}`
                : pauseLabel || 'Default'
          }
          subtitle={
            [
              facts.maxUpdate && facts.tier != null ? `Tier ${facts.tier}` : undefined,
              facts.specSummary.suspensionReason,
            ].filter(Boolean).join(' · ') || undefined
          }
        />
      )}
    </SveltosTileGrid>
    {!delivery && deliveryError && (
      <p className="text-xs text-theme-text-tertiary" title={deliveryError}>
        Couldn't load delivery for this profile
      </p>
    )}
    </div>
  )

  return (
    <SveltosDetailLayout
      fullscreen={expanded}
      sidebar={sidebar}
      extraFooter={extraFooter}
      alerts={alerts}
      actions={actions}
      glance={glance}
    >
      {delivery && visibleTargets.length > 0 && (
        <SveltosCard
          title="Clusters"
          icon={Server}
          fullscreen={expanded}
          headerRight={
            gitOpsPath && onNavigateGitOpsPath ? (
              <button
                type="button"
                onClick={() => onNavigateGitOpsPath(gitOpsPath)}
                className="inline-flex items-center gap-1 text-xs font-medium text-accent-text hover:underline"
              >
                All {pluralize(delivery.targetsTotal, 'cluster')} in GitOps
                <ArrowRight className="h-3.5 w-3.5" />
              </button>
            ) : undefined
          }
        >
          <ul className="divide-y divide-theme-border-subtle">
            {visibleTargets.map(target => {
              const reasonLine = firstSveltosReasonLine(target.reason)
              const tone = SVELTOS_STATE_TONE[target.state]
              const isProblem = SVELTOS_PROBLEM_STATES.has(target.state)
              return (
                <li key={sveltosClusterKey(target.ref)} className="py-2 first:pt-0 last:pb-0 space-y-1">
                  <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                    <span className="min-w-0 font-medium text-theme-text-primary">
                      <SveltosTargetLink target={target.ref} onNavigate={onNavigate} />
                    </span>
                    <Badge severity={tone.badge} size="sm">
                      {SVELTOS_STATE_LABEL[target.state]}
                    </Badge>
                  </div>
                  {reasonLine && (
                    <p
                      className={isProblem ? 'break-words text-xs text-theme-text-secondary' : 'line-clamp-2 break-words text-xs text-theme-text-secondary'}
                      title={isProblem ? undefined : target.reason}
                    >
                      {reasonLine}
                    </p>
                  )}
                </li>
              )
            })}
          </ul>
          {!expanded && delivery.targetsTotal > visibleTargets.length && gitOpsPath && onNavigateGitOpsPath && (
            <div className="mt-2.5 border-t border-theme-border-subtle pt-2">
              <button
                type="button"
                onClick={() => onNavigateGitOpsPath(gitOpsPath)}
                className="inline-flex items-center gap-1 text-xs font-medium text-accent-text hover:underline"
              >
                All {pluralize(delivery.targetsTotal, 'cluster')} in GitOps
                <ArrowRight className="h-3.5 w-3.5" />
              </button>
            </div>
          )}
        </SveltosCard>
      )}

      <SveltosCard title="Targeting and sources" icon={Layers} fullscreen={expanded}>
        <SveltosProfileFacts
          facts={{
            kind,
            namespace: profileNs,
            specSummary: facts.specSummary,
            pauseState: facts.pauseState,
            reconciliationLabel: facts.reconciliationLabel,
            maxUpdate: showRolloutTile ? undefined : facts.maxUpdate,
            tier: showRolloutTile ? undefined : facts.tier,
            dependsOn: facts.dependsOn,
          }}
          onNavigate={onNavigate}
        />
      </SveltosCard>
    </SveltosDetailLayout>
  )
}

export function SveltosSummaryFacts({
  facts,
  paused,
  onOpenDependency,
}: {
  facts: SveltosSummaryFactsData
  paused?: boolean
  onOpenDependency?: (profile: string) => void
}) {
  return <SveltosTargetDiagnostics facts={facts} paused={paused} onOpenDependency={onOpenDependency} />
}

export function SveltosClusterSummaryRenderer({
  facts,
  expanded,
  sidebar,
  extraFooter,
  onNavigate,
}: {
  data?: any
  facts?: SveltosSummaryDrawerFacts
  expanded?: boolean
  sidebar?: ReactNode
  extraFooter?: ReactNode
  onNavigate?: Navigate
  onNavigateGitOpsPath?: (path: string) => void
}) {
  if (!facts) {
    return (
      <SveltosDetailLayout fullscreen={expanded} sidebar={sidebar} extraFooter={extraFooter}>
        <SveltosCard title="Sveltos delivery" icon={Layers} fullscreen={expanded}>
          <p className="text-xs text-theme-text-tertiary">Sveltos delivery facts are not available for this read.</p>
        </SveltosCard>
      </SveltosDetailLayout>
    )
  }

  const lastActivity = latestFeatureTimestamp(facts.features)
  const failureBannerShowsReconciled = (facts.features ?? []).some(
    f => (f.failing || Boolean(f.failureMessage)) && Boolean(f.lastAppliedTime),
  )
  const tileLastActivity = failureBannerShowsReconciled ? undefined : lastActivity
  const stateTone = facts.state ? SVELTOS_STATE_TONE[facts.state] : undefined
  const stateLabel = facts.state
    ? (facts.stateLabel || SVELTOS_STATE_LABEL[facts.state])
    : 'Not reported'

  const stateNote = facts.paused ? 'Paused · showing recorded results' : facts.modeNote || undefined
  const deliverySubtitle = tileLastActivity ? (
    stateNote ? (
      <>
        {stateNote} · Last reconciled <TimeValue timestamp={tileLastActivity} />
      </>
    ) : (
      <>
        Last reconciled <TimeValue timestamp={tileLastActivity} />
      </>
    )
  ) : (
    stateNote
  )

  const glance = (
    <SveltosTileGrid fullscreen={expanded} columns={2}>
      <SveltosTile
        fullscreen={expanded}
        label="Delivery state"
        value={
          <span className={stateTone ? SEVERITY_TEXT[stateTone.badge] : SEVERITY_TEXT.neutral}>
            {stateLabel}
          </span>
        }
        subtitle={deliverySubtitle}
      />
      <SveltosTile
        fullscreen={expanded}
        label="Cluster"
        value={
          facts.target ? (
            <SveltosTargetLink target={facts.target} onNavigate={onNavigate} />
          ) : (
            <span className="text-theme-text-secondary">Not reported</span>
          )
        }
        subtitle={facts.target?.kind}
      />
    </SveltosTileGrid>
  )

  return (
    <SveltosDetailLayout
      fullscreen={expanded}
      sidebar={sidebar}
      extraFooter={extraFooter}
      glance={glance}
    >
      <SveltosCard title="Sveltos delivery" icon={Layers} fullscreen={expanded}>
        <SveltosSummaryFacts facts={facts} />
      </SveltosCard>
    </SveltosDetailLayout>
  )
}

export function SveltosClusterRenderer({
  data,
  facts,
  expanded,
  sidebar,
  extraFooter,
  onNavigate,
}: {
  data?: any
  facts?: SveltosClusterDrawerFacts
  expanded?: boolean
  sidebar?: ReactNode
  extraFooter?: ReactNode
  onNavigate?: Navigate
  onNavigateGitOpsPath?: (path: string) => void
}) {
  if (!facts) {
    return (
      <SveltosDetailLayout fullscreen={expanded} sidebar={sidebar} extraFooter={extraFooter}>
        <SveltosCard title="Cluster registration" icon={Server} fullscreen={expanded}>
          <p className="text-xs text-theme-text-tertiary">Sveltos cluster facts are not available for this read.</p>
        </SveltosCard>
      </SveltosDetailLayout>
    )
  }

  const conn = sveltosClusterConnectionStatus(facts)
  const isUnhealthyConnection = facts.connectionStatus === 'Down' || facts.ready === false || facts.disconnected
  const namespace = data?.metadata?.namespace ?? ''
  const readyDisagrees =
    (facts.ready === true && facts.connectionStatus === 'Down') ||
    (facts.ready === false && facts.connectionStatus === 'Healthy')

  const alerts = facts.failureMessage && isUnhealthyConnection ? (
    <AlertBanner variant="error" className="mb-0" title="Sveltos reported a cluster failure" message={facts.failureMessage} />
  ) : undefined


  const modeLabel = facts.pullMode ? 'Pull mode' : 'Push mode'
  const connectionSubtitle = readyDisagrees
    ? `${modeLabel} · Sveltos reports Ready: ${facts.ready ? 'Yes' : 'No'}`
    : modeLabel

  const glance = (
    <div className="space-y-2">
      <SveltosTileGrid fullscreen={expanded} columns={2}>
        <SveltosTile
          fullscreen={expanded}
          label="Connection"
          badge={facts.paused ? <Badge severity="warning" size="sm">Paused</Badge> : undefined}
          value={<span className={SEVERITY_TEXT[conn.severity]}>{conn.label}</span>}
          subtitle={connectionSubtitle}
        />
        <SveltosTile
          fullscreen={expanded}
          label="Kubernetes version"
          value={
            facts.kubernetesVersion ? (
              <span className="font-mono">{facts.kubernetesVersion}</span>
            ) : (
              'Not reported'
            )
          }
        />
      </SveltosTileGrid>
      {facts.failureMessage && !isUnhealthyConnection && (
        <p className="text-xs text-theme-text-tertiary whitespace-pre-wrap break-words">
          Last reported failure: {facts.failureMessage}
        </p>
      )}
    </div>
  )

  return (
    <SveltosDetailLayout
      fullscreen={expanded}
      sidebar={sidebar}
      extraFooter={extraFooter}
      alerts={alerts}
      glance={glance}
      glanceInMain
    >
      <SveltosCard title="Configuration" icon={Settings2} fullscreen={expanded}>
        <PropertyList>
          <Property
            label="Kubeconfig Secret"
            value={
              facts.kubeconfigSecret ? (
                <ResourceLink
                  name={facts.kubeconfigSecret}
                  namespace={namespace}
                  kind="Secret"
                  onNavigate={onNavigate}
                />
              ) : undefined
            }
          />
          {Boolean(data?.spec?.workloadIdentity) && (
            <Property label="Authentication" value="Workload identity" />
          )}
          <Property label="Paused" value={facts.paused ? 'Yes' : 'No'} />
          {facts.pullMode && (
            <Property
              label="Last agent report"
              value={<TimeValue timestamp={facts.agentLastReportTime} fallback="Not reported" />}
            />
          )}
        </PropertyList>
      </SveltosCard>
    </SveltosDetailLayout>
  )
}
