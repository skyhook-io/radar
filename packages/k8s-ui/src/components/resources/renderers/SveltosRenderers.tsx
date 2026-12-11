import type { ReactNode } from 'react'
import { Layers, Server, Settings2 } from 'lucide-react'
import type { ResourceRef } from '../../../types/core'
import { SEVERITY_TEXT } from '../../../utils/badge-colors'
import { pluralize } from '../../../utils/pluralize'
import {
  SVELTOS_CONFIG_GROUP,
  sveltosActiveCleanupBehaviorLabel,
  sveltosClusterConnectionStatus,
  sveltosPauseLabel,
  sveltosSyncModeLabel,
  type SveltosClusterDrawerFacts,
  type SveltosClusterRef,
  type SveltosProfileDrawerFacts,
  type SveltosSummaryDrawerFacts,
} from '../../gitops/sveltos-display'
import { SveltosTargetDiagnostics } from '../../gitops/SveltosTargetDiagnostics'
import { Badge } from '../../ui/Badge'
import { TimeValue } from '../../ui/ScheduleValue'
import { AlertBanner, Property, PropertyList, ResourceLink } from '../../ui/drawer-components'
import { SveltosCard, SveltosDetailLayout, SveltosTile, SveltosTileGrid } from './SveltosRendererLayout'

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

export function SveltosProfileRenderer({
  facts,
  expanded,
  sidebar,
  extraFooter,
}: {
  data?: { kind?: string; metadata?: { name?: string; namespace?: string } }
  facts?: SveltosProfileDrawerFacts
  expanded?: boolean
  sidebar?: ReactNode
  extraFooter?: ReactNode
  onNavigate?: Navigate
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

  const isDryRun = facts.syncMode === 'DryRun'
  const pauseLabel = sveltosPauseLabel(facts.pauseState, facts.reconciliationLabel)
  const syncModeLabel = sveltosSyncModeLabel(facts.syncMode) || 'Not reported'
  const strippedDryRunNote = facts.modeNote?.text.replace(/^dry run\s*·\s*/i, '').trim()
  const syncModeSubtitle = isDryRun
    ? (strippedDryRunNote
        ? strippedDryRunNote.charAt(0).toUpperCase() + strippedDryRunNote.slice(1)
        : 'Nothing applied')
    : (facts.modeNote && facts.modeNote.text !== syncModeLabel ? facts.modeNote.text : undefined)

  const sourceSummaryLabel = facts.sourceSummary?.label
    || (facts.sourceSummary && facts.sourceSummary.count > 0
      ? `${pluralize(facts.sourceSummary.count, 'source')}${facts.sourceSummary.kinds?.length ? ` (${facts.sourceSummary.kinds.join(', ')})` : ''}`
      : undefined)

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
      glance={glance}
    >
      <SveltosCard title="Profile summary" icon={Layers} fullscreen={expanded}>
        <PropertyList>
          <Property label="Sources" value={sourceSummaryLabel ?? 'No sources configured'} />
          <Property label="Reconciliation" value={pauseLabel ? <Badge severity="neutral">{pauseLabel}</Badge> : 'Active'} />
          <Property label="Suspension reason" value={facts.specSummary?.suspensionReason || undefined} />
        </PropertyList>
        <p className="mt-2.5 text-xs text-theme-text-tertiary">
          Open in GitOps to inspect selectors, payloads, rollout settings, and per-cluster delivery.
        </p>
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
}: {
  data?: any
  facts?: SveltosSummaryDrawerFacts
  expanded?: boolean
  sidebar?: ReactNode
  extraFooter?: ReactNode
  onNavigate?: Navigate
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
  const stateNote = facts.paused ? 'Paused · showing recorded results' : facts.modeNote?.text
  const profileSubtitle = [owner?.kind, stateNote].filter(Boolean).join(' · ') || undefined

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
}: {
  data?: any
  facts?: SveltosClusterDrawerFacts
  expanded?: boolean
  sidebar?: ReactNode
  extraFooter?: ReactNode
  onNavigate?: Navigate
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
