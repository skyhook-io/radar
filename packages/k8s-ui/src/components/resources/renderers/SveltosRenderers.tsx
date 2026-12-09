import type { ReactNode } from 'react'
import { ExternalLink, FileDiff, Layers, Server, Settings2 } from 'lucide-react'
import type { ResourceRef } from '../../../types/core'
import { SEVERITY_TEXT } from '../../../utils/badge-colors'
import {
  SVELTOS_CLUSTER_GROUP,
  SVELTOS_CONFIG_GROUP,
  formatSveltosChartVersion,
  resolveSveltosDetailPath,
  sveltosActiveCleanupBehaviorLabel,
  sveltosClusterConnectionStatus,
  sveltosClusterKey,
  sveltosPauseLabel,
  sveltosStopMatchingBehaviorLabel,
  sveltosSyncModeLabel,
  type SveltosClusterDrawerFacts,
  type SveltosClusterRef,
  type SveltosDrawerDetailTarget,
  type SveltosProfileDrawerFacts,
  type SveltosSummaryDrawerFacts,
} from '../../gitops/sveltos-display'
import { SveltosTargetDiagnostics } from '../../gitops/SveltosTargetDiagnostics'
import { Badge } from '../../ui/Badge'
import { TimeValue } from '../../ui/ScheduleValue'
import { AlertBanner, LabelSelectorDisplay, Property, PropertyList, ResourceLink } from '../../ui/drawer-components'
import { SveltosActionButton, SveltosCard, SveltosDetailLayout, SveltosTile, SveltosTileGrid } from './SveltosRendererLayout'

type Navigate = (ref: ResourceRef) => void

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

export function SveltosProfileRenderer({
  data,
  facts,
  expanded,
  sidebar,
  extraFooter,
  onNavigate,
  onNavigateGitOpsPath,
  onOpenSveltosDetail,
  headerHasGitOpsLink,
}: {
  data?: { kind?: string; metadata?: { name?: string; namespace?: string } }
  facts?: SveltosProfileDrawerFacts
  expanded?: boolean
  sidebar?: ReactNode
  extraFooter?: ReactNode
  onNavigate?: Navigate
  onNavigateGitOpsPath?: (path: string) => void
  onOpenSveltosDetail?: (target: SveltosDrawerDetailTarget) => void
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
  const profileNs = kind === 'Profile' ? (data?.metadata?.namespace ?? '') : undefined
  const setKind = kind === 'ClusterProfile' ? 'ClusterSet' : 'Set'
  const isDryRun = facts.syncMode === 'DryRun'
  const pauseLabel = sveltosPauseLabel(facts.pauseState, facts.reconciliationLabel)
  const syncModeLabel = sveltosSyncModeLabel(facts.syncMode) || 'Not reported'
  const strippedDryRunNote = facts.modeNote?.replace(/^dry run\s*·\s*/i, '').trim()
  const syncModeSubtitle = isDryRun
    ? (strippedDryRunNote
        ? strippedDryRunNote.charAt(0).toUpperCase() + strippedDryRunNote.slice(1)
        : 'Nothing applied')
    : (facts.modeNote && facts.modeNote !== syncModeLabel ? facts.modeNote : undefined)

  const { specSummary } = facts
  const selector = specSummary.clusterSelector
  const matchLabelsCount = Object.keys(selector?.matchLabels ?? {}).length
  const matchExpressionsCount = selector?.matchExpressions?.length ?? 0
  const hasSelector = matchLabelsCount > 0 || matchExpressionsCount > 0
  const selectorShortened =
    (selector?.matchLabelsTotal ?? 0) > matchLabelsCount ||
    (selector?.matchExpressionsTotal ?? 0) > matchExpressionsCount
  const clusterRefs = specSummary.clusterRefs ?? []
  const refsShortened = (specSummary.clusterRefsTotal ?? 0) > clusterRefs.length
  const setRefs = specSummary.setRefs ?? []
  const setsShortened = (specSummary.setRefsTotal ?? 0) > setRefs.length
  const helmCharts = specSummary.helmCharts ?? []
  const helmChartsShortened = (specSummary.helmChartsTotal ?? 0) > helmCharts.length
  const policyRefs = specSummary.policyRefs ?? []
  const policyRefsShortened = (specSummary.policyRefsTotal ?? 0) > policyRefs.length
  const kustomizationRefs = specSummary.kustomizationRefs ?? []
  const kustomizationRefsShortened = (specSummary.kustomizationRefsTotal ?? 0) > kustomizationRefs.length
  const deps = facts.dependsOn ?? []

  const openDetail = facts.detailTarget && !headerHasGitOpsLink
    ? onOpenSveltosDetail
      ? () => onOpenSveltosDetail(facts.detailTarget!)
      : onNavigateGitOpsPath
        ? () => onNavigateGitOpsPath(resolveSveltosDetailPath(facts.detailTarget!))
        : undefined
    : undefined

  const actions = openDetail ? (
    <div className="flex flex-wrap items-center gap-2">
      <SveltosActionButton variant="primary" onClick={openDetail}>
        {isDryRun ? <FileDiff className="h-3.5 w-3.5" /> : <ExternalLink className="h-3.5 w-3.5" />}
        {facts.detailLabel || 'Open in GitOps'}
      </SveltosActionButton>
    </div>
  ) : undefined

  const glance = (
    <SveltosTileGrid fullscreen={expanded} columns={2}>
      <SveltosTile
        fullscreen={expanded}
        label="Matching clusters"
        value={facts.targetsNotEvaluated ? 'Not evaluated (paused)' : String(facts.matchingCount)}
        subtitle={facts.targetsNotEvaluated ? 'Targets are not evaluated while paused' : 'Recorded by Sveltos'}
      />
      <SveltosTile
        fullscreen={expanded}
        label="Sync mode"
        badge={pauseLabel ? <Badge severity="neutral" size="sm">{pauseLabel}</Badge> : undefined}
        value={syncModeLabel}
        subtitle={syncModeSubtitle}
      />
    </SveltosTileGrid>
  )

  return (
    <SveltosDetailLayout
      fullscreen={expanded}
      sidebar={sidebar}
      extraFooter={extraFooter}
      actions={actions}
      glance={glance}
    >
      <SveltosCard
        title="Targeting and sources"
        icon={Layers}
        fullscreen={expanded}
        headerRight={
          facts.sourceSummary && facts.sourceSummary.count > 0 ? (
            <span className="text-xs text-theme-text-tertiary">
              {facts.sourceSummary.count} {facts.sourceSummary.count === 1 ? 'source' : 'sources'}
              {facts.sourceSummary.kinds?.length ? ` (${facts.sourceSummary.kinds.join(', ')})` : ''}
            </span>
          ) : undefined
        }
      >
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
            label={kind === 'ClusterProfile' ? 'Cluster sets' : 'Sets'}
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
              deps.length > 0 ? (
                <div className="flex flex-wrap gap-x-3 gap-y-1">
                  {deps.map(depName => (
                    <ResourceLink
                      key={depName}
                      name={depName}
                      namespace={profileNs}
                      kind={kind}
                      group={SVELTOS_CONFIG_GROUP}
                      onNavigate={onNavigate}
                    />
                  ))}
                </div>
              ) : undefined
            }
          />
          <Property
            label="When a cluster stops matching"
            value={sveltosStopMatchingBehaviorLabel(specSummary.stopMatchingBehavior)}
          />
          <Property label="Max update" value={facts.maxUpdate || undefined} />
          <Property label="Tier" value={facts.tier} />
          <Property label="Reconciliation" value={pauseLabel ? <Badge severity="neutral">{pauseLabel}</Badge> : undefined} />
          <Property label="Suspension reason" value={specSummary.suspensionReason || undefined} />
        </PropertyList>
      </SveltosCard>
    </SveltosDetailLayout>
  )
}

export function SveltosClusterSummaryRenderer({
  facts,
  expanded,
  sidebar,
  extraFooter,
  onNavigate,
  onNavigateGitOpsPath,
  onOpenSveltosDetail,
  headerHasGitOpsLink,
}: {
  data?: any
  facts?: SveltosSummaryDrawerFacts
  expanded?: boolean
  sidebar?: ReactNode
  extraFooter?: ReactNode
  onNavigate?: Navigate
  onNavigateGitOpsPath?: (path: string) => void
  onOpenSveltosDetail?: (target: SveltosDrawerDetailTarget) => void
  headerHasGitOpsLink?: boolean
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

  const owner = facts.ownerProfile
  const stateNote = facts.paused ? 'Paused · showing recorded results' : facts.modeNote || undefined
  const profileSubtitle = [owner?.kind, stateNote].filter(Boolean).join(' · ') || undefined

  const openDetail = facts.detailTarget && !headerHasGitOpsLink
    ? onOpenSveltosDetail
      ? () => onOpenSveltosDetail(facts.detailTarget!)
      : onNavigateGitOpsPath
        ? () => onNavigateGitOpsPath(resolveSveltosDetailPath(facts.detailTarget!))
        : undefined
    : undefined

  const actions = openDetail ? (
    <div className="flex flex-wrap items-center gap-2">
      <SveltosActionButton variant="primary" onClick={openDetail}>
        <ExternalLink className="h-3.5 w-3.5" />
        {facts.detailLabel || 'Open in GitOps'}
      </SveltosActionButton>
    </div>
  ) : undefined

  const glance = (
    <SveltosTileGrid fullscreen={expanded} columns={2}>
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
      <SveltosTile
        fullscreen={expanded}
        label="Profile"
        value={
          owner ? (
            <ResourceLink
              name={owner.name}
              namespace={owner.namespace || undefined}
              kind={owner.kind || 'ClusterProfile'}
              group={SVELTOS_CONFIG_GROUP}
              label={[owner.namespace, owner.name].filter(Boolean).join('/')}
              onNavigate={onNavigate}
            />
          ) : (
            <span className="text-theme-text-secondary">Not reported</span>
          )
        }
        subtitle={profileSubtitle}
      />
    </SveltosTileGrid>
  )

  return (
    <SveltosDetailLayout
      fullscreen={expanded}
      sidebar={sidebar}
      extraFooter={extraFooter}
      actions={actions}
      glance={glance}
    >
      <SveltosCard title="Sveltos delivery" icon={Layers} fullscreen={expanded}>
        {(() => {
          const cleanupNote = sveltosActiveCleanupBehaviorLabel(facts)
          return cleanupNote ? <p className="mb-2.5 text-xs text-theme-text-secondary">{cleanupNote}</p> : null
        })()}
        <SveltosTargetDiagnostics facts={facts} />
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
  onNavigateGitOpsPath,
  onOpenSveltosDetail,
  headerHasGitOpsLink,
}: {
  data?: any
  facts?: SveltosClusterDrawerFacts
  expanded?: boolean
  sidebar?: ReactNode
  extraFooter?: ReactNode
  onNavigate?: Navigate
  onNavigateGitOpsPath?: (path: string) => void
  onOpenSveltosDetail?: (target: SveltosDrawerDetailTarget) => void
  headerHasGitOpsLink?: boolean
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

  const openDetail = facts.detailTarget && !headerHasGitOpsLink
    ? onOpenSveltosDetail
      ? () => onOpenSveltosDetail(facts.detailTarget!)
      : onNavigateGitOpsPath
        ? () => onNavigateGitOpsPath(resolveSveltosDetailPath(facts.detailTarget!))
        : undefined
    : undefined

  const actions = openDetail ? (
    <div className="flex flex-wrap items-center gap-2">
      <SveltosActionButton variant="primary" onClick={openDetail}>
        <ExternalLink className="h-3.5 w-3.5" />
        {facts.detailLabel || 'Open in GitOps'}
      </SveltosActionButton>
    </div>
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
          badge={facts.paused ? <Badge severity="info" size="sm">Paused</Badge> : undefined}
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
      actions={actions}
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
          {facts.hasWorkloadIdentity && (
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
