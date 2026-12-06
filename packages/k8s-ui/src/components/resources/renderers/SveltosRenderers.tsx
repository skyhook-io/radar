import type { ResourceRef } from '../../../types/core'
import {
  sveltosClusterKey,
  sveltosPauseLabel,
  type SveltosClusterDrawerFacts,
  type SveltosClusterRef,
  type SveltosFeatureDetail,
  type SveltosHelmReleaseDetail,
  type SveltosPauseState,
  type SveltosProfileDrawerFacts,
  type SveltosSpecSummary,
  type SveltosSummaryDrawerFacts,
} from '../../gitops/sveltos-display'
import { Badge, type BadgeSeverity } from '../../ui/Badge'
import { TimeValue } from '../../ui/ScheduleValue'
import { AlertBanner, LabelSelectorDisplay, Property, PropertyList, ResourceLink, Section } from '../../ui/drawer-components'

type Navigate = (ref: ResourceRef) => void

export interface SveltosProfileFactsData {
  kind: 'ClusterProfile' | 'Profile'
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

export interface SveltosSummaryFactsData {
  paused?: boolean
  suspensionReason?: string
  clusterPausedReason?: string
  modeNote?: string
  profileFailure?: string
  failureMessage?: string
  dependencies?: string
  dependencyBlockers?: string[]
  features: SveltosFeatureDetail[]
  helmReleases?: SveltosHelmReleaseDetail[]
  truncated?: boolean
}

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
  const deps = dependsOn ?? []
  const depsShortened = cut.has('dependsOn')
  const pauseLabel = sveltosPauseLabel(pauseState, reconciliationLabel)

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
              {setRefs.length > 0 && <span>{setRefs.join(', ')}</span>}
              {setsShortened && (
                <p className="text-xs text-theme-text-tertiary">{shortenedNote(setRefs.length, specSummary.setRefsTotal)}</p>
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
              {deps.length > 0 && <span>{deps.join(', ')}</span>}
              {depsShortened && <p className="text-xs text-theme-text-tertiary">List shortened</p>}
            </div>
          ) : undefined
        }
      />
      <Property label="Sync mode" value={modeNote || syncMode || undefined} />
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
  onNavigate,
}: {
  data?: { kind?: string }
  facts?: SveltosProfileDrawerFacts
  onNavigate?: Navigate
}) {
  if (!facts) {
    return (
      <Section title="Sveltos profile">
        <p className="text-xs text-theme-text-tertiary">Sveltos profile facts are not available for this read.</p>
      </Section>
    )
  }
  const kind = data?.kind === 'Profile' ? 'Profile' : 'ClusterProfile'
  return (
    <Section title="Sveltos profile">
      <div className="space-y-3">
        <Property
          label="Matching clusters"
          value={facts.targetsNotEvaluated ? 'Not evaluated (paused)' : facts.matchingCount}
        />
        <SveltosProfileFacts
          facts={{
            kind,
            specSummary: facts.specSummary,
            syncMode: facts.syncMode,
            modeNote: facts.modeNote,
            pauseState: facts.pauseState,
            reconciliationLabel: facts.reconciliationLabel,
            maxUpdate: facts.maxUpdate,
            tier: facts.tier,
            dependsOn: facts.dependsOn,
          }}
          onNavigate={onNavigate}
        />
      </div>
    </Section>
  )
}

function featureBadgeSeverity(feature: SveltosFeatureDetail): BadgeSeverity {
  if (feature.failing) return 'error'
  if (feature.status === 'Provisioned') return 'success'
  if (feature.status === 'Blocked') return 'warning'
  return 'neutral'
}

function releaseBadgeSeverity(release: SveltosHelmReleaseDetail): BadgeSeverity {
  if (release.failureMessage) return 'error'
  if (release.status === 'Would conflict') return 'warning'
  if (release.rawStatus === 'Conflict' || release.status === 'Conflict') return 'error'
  return 'neutral'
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
  const isPaused = Boolean(paused || facts.paused)
  const blockers = facts.dependencyBlockers
  const features = facts.features ?? []
  const releases = facts.helmReleases ?? []

  return (
    <div className="space-y-2.5">
      {isPaused && (
        <p className="text-xs text-theme-text-secondary">
          Paused · showing recorded results{facts.suspensionReason ? ` · ${facts.suspensionReason}` : ''}
        </p>
      )}
      {facts.clusterPausedReason && (
        <p className="text-xs text-theme-text-secondary">{facts.clusterPausedReason}</p>
      )}
      {facts.modeNote && <p className="text-xs text-theme-text-secondary">{facts.modeNote}</p>}
      {facts.profileFailure && (
        <AlertBanner variant="error" title="Profile reconciliation failed for this cluster" message={facts.profileFailure} />
      )}
      {facts.failureMessage && (
        <AlertBanner variant="error" title="Reconciliation failed" message={facts.failureMessage} />
      )}
      {facts.dependencies && (
        <Property
          label="Dependencies"
          value={
            <span className="inline-flex flex-wrap items-center gap-x-2 gap-y-1">
              <span>{facts.dependencies}</span>
              {onOpenDependency && blockers?.length === 1 && (
                <button
                  type="button"
                  onClick={() => onOpenDependency(blockers[0])}
                  className="text-accent-text hover:underline"
                >
                  Open {blockers[0]} on this cluster
                </button>
              )}
              {onOpenDependency && blockers && blockers.length > 1 && (
                <span className="inline-flex flex-wrap items-center gap-x-2">
                  Open on this cluster:
                  {blockers.map(name => (
                    <button
                      key={name}
                      type="button"
                      onClick={() => onOpenDependency(name)}
                      className="text-accent-text hover:underline"
                    >
                      {name}
                    </button>
                  ))}
                </span>
              )}
            </span>
          }
        />
      )}
      {features.length > 0 ? (
        <ul className="space-y-2">
          {features.map(feature => (
            <li key={feature.featureID} className="space-y-1.5">
              <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs">
                <span className="font-medium text-theme-text-primary">{feature.featureID}</span>
                <Badge severity={featureBadgeSeverity(feature)}>
                  {feature.status || 'Not reported'}
                </Badge>
                {(feature.consecutiveFailures ?? 0) > 1 && (
                  <span className="text-theme-text-tertiary">{feature.consecutiveFailures} attempts failed in a row</span>
                )}
                {feature.lastAppliedTime && (
                  <span className="text-theme-text-tertiary">
                    Last reconciled <TimeValue timestamp={feature.lastAppliedTime} />
                  </span>
                )}
              </div>
              {(feature.failureMessage || feature.failureReason) && (
                <p className="whitespace-pre-wrap break-words text-xs text-theme-text-secondary">
                  {feature.failureMessage || feature.failureReason}
                </p>
              )}
              {feature.drift && (
                <Section title="Drift history" defaultExpanded={false}>
                  <PropertyList>
                    <Property label="Last detected" value={<TimeValue timestamp={feature.drift.lastDetected} />} />
                    <Property label="Status" value={feature.drift.reconciled ? 'Reconciled' : 'Unreconciled'} />
                    {feature.drift.latest && feature.drift.latest.length > 0 && (
                      <Property
                        label="Latest drifted resources"
                        value={feature.drift.latest
                          .map(ref => [ref.kind, [ref.namespace, ref.name].filter(Boolean).join('/')].join(' '))
                          .join(', ')}
                      />
                    )}
                    {feature.drift.other && feature.drift.other.length > 0 && (
                      <Property
                        label={feature.drift.otherLabel || 'Earlier drifted resources'}
                        value={feature.drift.other
                          .map(ref => [ref.kind, [ref.namespace, ref.name].filter(Boolean).join('/')].join(' '))
                          .join(', ')}
                      />
                    )}
                    {feature.drift.truncated && (
                      <p className="text-xs text-theme-text-secondary">Sveltos reports additional drifted resources.</p>
                    )}
                  </PropertyList>
                </Section>
              )}
            </li>
          ))}
        </ul>
      ) : (
        <p className="text-xs text-theme-text-tertiary">
          {facts.truncated ? 'Feature list shortened to fit the response size limit.' : 'No feature status reported.'}
        </p>
      )}
      {releases.length > 0 && (
        <div className="space-y-1.5">
          <h3 className="text-xs font-medium text-theme-text-primary">Helm releases</h3>
          <ul className="space-y-1.5">
            {releases.map(release => (
              <li key={`${release.releaseNamespace}/${release.releaseName}`} className="space-y-1 text-xs text-theme-text-secondary">
                <div className="flex flex-wrap items-center gap-1.5">
                  <span className="font-mono">{release.releaseNamespace}/{release.releaseName}</span>
                  <Badge severity={releaseBadgeSeverity(release)}>{release.status}</Badge>
                  {release.chartVersion && <span>Reported chart version {release.chartVersion}</span>}
                  {release.latestVersion && <span>Latest available {release.latestVersion}</span>}
                </div>
                {release.conflictMessage && <p className="whitespace-pre-wrap break-words">{release.conflictMessage}</p>}
                {release.failureMessage && !release.repeatsFeatureFailure && (
                  <p className="whitespace-pre-wrap break-words">{release.failureMessage}</p>
                )}
              </li>
            ))}
          </ul>
        </div>
      )}
      {facts.truncated && (
        <p className="text-xs text-theme-text-tertiary">Some target details were shortened to fit the response size limit.</p>
      )}
    </div>
  )
}

export function SveltosClusterSummaryRenderer({
  facts,
  onNavigate,
}: {
  facts?: SveltosSummaryDrawerFacts
  onNavigate?: Navigate
}) {
  if (!facts) {
    return (
      <Section title="Sveltos delivery">
        <p className="text-xs text-theme-text-tertiary">Sveltos delivery facts are not available for this read.</p>
      </Section>
    )
  }
  return (
    <Section title="Sveltos delivery">
      <div className="space-y-3">
        {facts.target && (
          <Property label="Cluster" value={<SveltosTargetLink target={facts.target} onNavigate={onNavigate} />} />
        )}
        <SveltosSummaryFacts facts={facts} />
      </div>
    </Section>
  )
}

export function SveltosClusterRenderer({ facts }: { facts?: SveltosClusterDrawerFacts }) {
  if (!facts) {
    return (
      <Section title="Cluster registration">
        <p className="text-xs text-theme-text-tertiary">Sveltos cluster facts are not available for this read.</p>
      </Section>
    )
  }
  return (
    <Section title="Cluster registration">
      <div className="space-y-3">
        {facts.failureMessage && (
          <AlertBanner variant="error" title="Sveltos reported a cluster failure" message={facts.failureMessage} />
        )}
        <PropertyList>
          <Property label="Ready" value={facts.ready == null ? 'Not reported' : facts.ready ? 'Yes' : 'No'} />
          <Property label="Connection" value={facts.connectionStatus || 'Not reported'} />
          <Property label="Kubernetes version" value={facts.kubernetesVersion || undefined} />
          <Property label="Paused" value={facts.paused ? 'Yes' : 'No'} />
          <Property label="Mode" value={facts.pullMode ? 'Pull' : 'Push'} />
          {facts.pullMode && (
            <Property
              label="Last agent report"
              value={<TimeValue timestamp={facts.agentLastReportTime} fallback="Not reported" />}
            />
          )}
          <Property label="Kubeconfig Secret" value={facts.kubeconfigSecret || undefined} />
        </PropertyList>
      </div>
    </Section>
  )
}
