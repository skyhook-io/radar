import type { ResourceRef } from '../../../types/core'
import { apiVersionToGroup } from '../../../utils/navigation'
import {
  isSveltosPaused,
  sveltosFeatureDrift,
  sveltosFeatureFailed,
  sveltosFeatures,
  sveltosModeNote,
  sveltosSummaryTarget,
  sveltosTargetKey,
  type SveltosCluster,
  type SveltosClusterRef,
  type SveltosClusterSummary,
  type SveltosProfile,
} from '../../gitops/sveltos'
import { Badge } from '../../ui/Badge'
import { TimeValue } from '../../ui/ScheduleValue'
import { AlertBanner, LabelSelectorDisplay, Property, PropertyList, ResourceLink, Section } from '../../ui/drawer-components'

type Navigate = (ref: ResourceRef) => void

export function SveltosTargetLink({ target, onNavigate }: { target: SveltosClusterRef; onNavigate?: Navigate }) {
  return <ResourceLink name={target.name} namespace={target.namespace} kind={target.kind} group={apiVersionToGroup(target.apiVersion)}
    label={`${target.namespace}/${target.name}`} onNavigate={onNavigate} />
}

export function SveltosProfileFacts({ profile, onNavigate }: { profile: SveltosProfile; onNavigate?: Navigate }) {
  const { spec } = profile
  const hasSelector = !!(Object.keys(spec?.clusterSelector?.matchLabels ?? {}).length || spec?.clusterSelector?.matchExpressions?.length)
  return (
    <PropertyList>
      <Property label="Cluster selector" value={<LabelSelectorDisplay selector={hasSelector ? spec?.clusterSelector : undefined} emptyText="No label selector specified" />} />
      <Property label="Cluster references" value={spec?.clusterRefs?.length ? (
        <div className="flex flex-wrap gap-x-3 gap-y-1">
          {spec.clusterRefs.map(target => <SveltosTargetLink key={sveltosTargetKey(target)} target={target} onNavigate={onNavigate} />)}
        </div>
      ) : undefined} />
      <Property label={profile.kind === 'ClusterProfile' ? 'Cluster sets' : 'Sets'} value={spec?.setRefs?.join(', ')} />
      <Property label="Depends on" value={spec?.dependsOn?.join(', ')} />
      <Property label="Sync mode" value={sveltosModeNote(spec?.syncMode) ?? spec?.syncMode} />
      <Property label="Max update" value={spec?.maxUpdate} />
      <Property label="Tier" value={spec?.tier} />
      <Property label="Reconciliation" value={isSveltosPaused(profile) ? <Badge severity="warning">Paused</Badge> : undefined} />
      <Property label="Suspension reason" value={profile.status?.suspensionReason} />
    </PropertyList>
  )
}

export function SveltosProfileRenderer({ data, onNavigate }: { data: SveltosProfile; onNavigate?: Navigate }) {
  const count = data.status?.matchingClusters?.length ?? 0
  return (
    <Section title="Sveltos profile">
      <div className="space-y-3">
        <Property label="Matching clusters" value={count} />
        <SveltosProfileFacts profile={data} onNavigate={onNavigate} />
      </div>
    </Section>
  )
}

function trimTrailingPunctuation(word: string): string {
  let end = word.length
  while (end > 0 && (word[end - 1] === '.' || word[end - 1] === ':')) end--
  return word.slice(0, end)
}

export function SveltosSummaryFacts({
  summary, features = sveltosFeatures(summary.spec?.clusterProfileSpec, summary), paused, dependsOn, onOpenDependency,
}: {
  summary: SveltosClusterSummary
  features?: ReturnType<typeof sveltosFeatures>
  paused?: boolean
  /** The profile's dependencies, offered as links when delivery waits on them. */
  dependsOn?: string[]
  onOpenDependency?: (profile: string) => void
}) {
  const { status } = summary
  const isPaused = paused || isSveltosPaused(summary)
  const mode = sveltosModeNote(summary.spec?.clusterProfileSpec?.syncMode)
  const dependencies = status?.dependencies?.trim()
  // Offer the prerequisites Sveltos says it waits on; when its message names
  // none of them, every one is a candidate.
  const words = new Set(dependencies?.split(/[\s,;]+/).map(trimTrailingPunctuation))
  const named = dependsOn?.filter(name => words.has(name))
  const blockers = named?.length ? named : dependsOn
  const helmFailure = features.find(feature => feature.featureID === 'Helm')?.failureMessage?.trimEnd()
  return (
    <div className="space-y-2.5">
      {isPaused && <p className="text-xs text-theme-text-secondary">Paused · showing recorded results{status?.suspensionReason ? ` · ${status.suspensionReason}` : ''}</p>}
      {mode && <p className="text-xs text-theme-text-secondary">{mode}</p>}
      {status?.failureMessage && <AlertBanner variant="error" title="Reconciliation failed" message={status.failureMessage} />}
      {dependencies && dependencies !== 'no dependencies' && dependencies !== 'All dependencies deployed' && (
        <Property label="Dependencies" value={
          <span className="inline-flex flex-wrap items-center gap-x-2 gap-y-1">
            <span>{dependencies}</span>
            {onOpenDependency && blockers?.length === 1 && (
              <button type="button" onClick={() => onOpenDependency(blockers[0])} className="text-accent-text hover:underline">
                Open {blockers[0]} on this cluster
              </button>
            )}
            {onOpenDependency && blockers && blockers.length > 1 && (
              <span className="inline-flex flex-wrap items-center gap-x-2">
                Open on this cluster:
                {blockers.map(name => (
                  <button key={name} type="button" onClick={() => onOpenDependency(name)} className="text-accent-text hover:underline">{name}</button>
                ))}
              </span>
            )}
          </span>
        } />
      )}
      {features.length > 0 ? (
        <ul className="space-y-2">
          {features.map(feature => (
            <li key={feature.featureID} className="space-y-1.5">
              <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs">
                <span className="font-medium text-theme-text-primary">{feature.featureID}</span>
                <Badge severity={sveltosFeatureFailed(feature) ? 'error' : feature.status === 'Provisioned' ? 'success' : feature.status === 'Blocked' ? 'warning' : 'neutral'}>
                  {feature.status === 'Provisioning' && sveltosFeatureFailed(feature) ? 'Failed · retrying' : feature.status || 'Not reported'}
                </Badge>
                {(feature.consecutiveFailures ?? 0) > 1 && <span className="text-theme-text-tertiary">{feature.consecutiveFailures} attempts failed in a row</span>}
                {feature.lastAppliedTime && <span className="text-theme-text-tertiary">Last reconciled <TimeValue timestamp={feature.lastAppliedTime} /></span>}
              </div>
              {(feature.failureMessage || feature.failureReason) && <p className="whitespace-pre-wrap break-words text-xs text-theme-text-secondary">{feature.failureMessage || feature.failureReason}</p>}
              {(() => {
                const drift = sveltosFeatureDrift(feature)
                if (!drift) return null
                const lastDetected = Date.parse(drift.lastDetected)
                const latest = drift.resources.filter(ref => Date.parse(ref.detectedTime) === lastDetected)
                const other = drift.resources.filter(ref => Date.parse(ref.detectedTime) !== lastDetected)
                const otherLabel = other.every(ref => Date.parse(ref.detectedTime) < lastDetected) ? 'Earlier' : 'Other detections'
                const name = (ref: typeof latest[number]) => `${ref.kind} ${[ref.namespace, ref.name].filter(Boolean).join('/')}`
                return (
                  <p className="text-xs text-theme-text-secondary">
                    Drift last detected <TimeValue timestamp={drift.lastDetected} />
                    {latest.length > 0 && ` on ${latest.map(name).join(', ')}`}
                    {drift.more && (latest.length > 0 ? ' and more' : ' · object list truncated')}
                    {other.length > 0 && <> · {otherLabel}: {other.map((ref, index) => (
                      <span key={`${ref.group ?? ''}/${ref.kind}/${ref.namespace ?? ''}/${ref.name}`}>
                        {index > 0 && ' · '}{name(ref)}, <TimeValue timestamp={ref.detectedTime} />
                      </span>
                    ))}</>}
                    {' · '}{drift.reconciled ? 'Sveltos has reapplied the profile since' : 'not reapplied yet'}
                  </p>
                )
              })()}
            </li>
          ))}
        </ul>
      ) : <p className="text-xs text-theme-text-tertiary">No feature status reported.</p>}
      {!!status?.helmReleaseSummaries?.length && (
        <div className="space-y-1.5">
          <h3 className="text-xs font-medium text-theme-text-primary">Helm releases</h3>
          <ul className="space-y-1.5">
            {status.helmReleaseSummaries.map(release => {
              const failure = release.failureMessage?.trim()
              const repeatsFeatureFailure = !!failure && helmFailure?.endsWith(failure)
              const installFailed = !!failure && release.status === 'Managing' && !release.chartVersion &&
                summary.spec?.clusterProfileSpec?.helmCharts?.some(chart => chart.helmChartAction === 'Install' &&
                  chart.releaseName === release.releaseName && chart.releaseNamespace === release.releaseNamespace)
              const statusLabel = failure ? (installFailed ? 'Install failed' : 'Reconciliation failed')
                : release.status === 'Managing' ? 'Managing'
                : release.status === 'Conflict' && summary.spec?.clusterProfileSpec?.syncMode === 'DryRun' ? 'Would conflict' : release.status
              return (
                <li key={`${release.releaseNamespace}/${release.releaseName}`} className="space-y-1 text-xs text-theme-text-secondary">
                  <div className="flex flex-wrap items-center gap-1.5">
                    <span className="font-mono">{release.releaseNamespace}/{release.releaseName}</span>
                    <Badge severity={failure ? 'error' : release.status === 'Conflict' ? (statusLabel === 'Would conflict' ? 'warning' : 'error') : 'neutral'}>{statusLabel}</Badge>
                    {release.chartVersion && <span>Reported chart version {release.chartVersion}</span>}
                    {release.latestVersion && <span>Latest available {release.latestVersion}</span>}
                  </div>
                  {release.conflictMessage && <p className="whitespace-pre-wrap break-words">{release.conflictMessage}</p>}
                  {failure && !repeatsFeatureFailure && <p className="whitespace-pre-wrap break-words">{failure}</p>}
                </li>
              )
            })}
          </ul>
        </div>
      )}
    </div>
  )
}

export function SveltosClusterSummaryRenderer({ data, onNavigate }: { data: SveltosClusterSummary; onNavigate?: Navigate }) {
  const target = sveltosSummaryTarget(data)
  return (
    <Section title="Sveltos delivery">
      <div className="space-y-3">
        {target && <Property label="Cluster" value={<SveltosTargetLink target={target} onNavigate={onNavigate} />} />}
        <SveltosSummaryFacts summary={data} />
      </div>
    </Section>
  )
}

export function SveltosClusterRenderer({ data }: { data: SveltosCluster }) {
  const { spec, status } = data
  return (
    <Section title="Cluster registration">
      <div className="space-y-3">
        {status?.failureMessage && <AlertBanner variant="error" title="Sveltos reported a cluster failure" message={status.failureMessage} />}
        <PropertyList>
          <Property label="Ready" value={status?.ready == null ? 'Not reported' : status.ready ? 'Yes' : 'No'} />
          <Property label="Connection" value={status?.connectionStatus || 'Not reported'} />
          <Property label="Kubernetes version" value={status?.version} />
          <Property label="Paused" value={spec?.paused ? 'Yes' : 'No'} />
          <Property label="Mode" value={spec?.pullMode ? 'Pull' : 'Push'} />
          {spec?.pullMode && <Property label="Last agent report" value={<TimeValue timestamp={status?.agentLastReportTime} fallback="Not reported" />} />}
          <Property label="Kubeconfig Secret" value={spec?.kubeconfigName || (!spec?.pullMode && !spec?.workloadIdentity ? `${data.metadata.name}-sveltos-kubeconfig` : undefined)} />
        </PropertyList>
      </div>
    </Section>
  )
}
