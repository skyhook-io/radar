import type { ReactNode } from 'react'
import { clsx } from 'clsx'
import { SEVERITY_BORDER } from '../../utils/badge-colors'
import { Badge, type BadgeSeverity } from '../ui/Badge'
import { TimeValue } from '../ui/ScheduleValue'
import { AlertBanner, Property } from '../ui/drawer-components'
import {
  type SveltosFeatureDetail,
  type SveltosHelmReleaseDetail,
  type SveltosModeNoteInfo,
  type SveltosTargetDetail,
} from './sveltos-display'

export interface SveltosTargetDiagnosticsData {
  paused?: boolean
  suspensionReason?: string
  clusterPausedReason?: string
  modeNote?: SveltosModeNoteInfo
  profileFailure?: string
  profileFailureIsOptimisticLockConflict?: boolean
  failureMessage?: string
  isOptimisticLockConflict?: boolean
  dependencies?: string
  dependencyBlockers?: string[]
  features: SveltosFeatureDetail[]
  helmReleases?: SveltosHelmReleaseDetail[]
  truncated?: boolean
}

export interface SveltosTargetDiagnosticsProps {
  facts: SveltosTargetDiagnosticsData
  paused?: boolean
  onOpenDependency?: (profile: string) => void
  /** Optional footer/header link such as "Open ClusterSummary". */
  summaryAction?: ReactNode
}

function sveltosTargetToDiagnosticsFacts(row: SveltosTargetDetail): SveltosTargetDiagnosticsData {
  return {
    paused: row.summaryPaused,
    suspensionReason: row.summarySuspension,
    clusterPausedReason: row.clusterPausedReason,
    modeNote:
      (row.state === 'dryRun' || row.state === 'wouldConflict') && row.modeNote?.code === 'dry_run'
        ? undefined
        : row.modeNote,
    profileFailure: row.profileFailure,
    profileFailureIsOptimisticLockConflict: row.profileFailureIsOptimisticLockConflict,
    failureMessage: row.summaryFailure,
    isOptimisticLockConflict: row.summaryFailureIsOptimisticLockConflict,
    dependencies: row.dependencies,
    dependencyBlockers: row.dependencyBlockers,
    features: row.features,
    helmReleases: row.helmReleases,
    truncated: row.truncated,
  }
}

export function SveltosTargetDetailDiagnostics({
  target,
  ...props
}: Omit<SveltosTargetDiagnosticsProps, 'facts'> & { target: SveltosTargetDetail }) {
  if (target.summaryRef) {
    return <SveltosTargetDiagnostics facts={sveltosTargetToDiagnosticsFacts(target)} {...props} />
  }
  return (
    <>
      {target.profileFailure && (
        <AlertBanner variant="error" title="Profile reconciliation failed for this cluster" message={target.profileFailure} className="mb-0" />
      )}
      {target.reason && target.reason !== target.profileFailure && (
        <p className="text-xs text-theme-text-secondary">{target.reason}</p>
      )}
      {target.truncated && (
        <p className="text-xs text-theme-text-tertiary">Some target details were shortened to fit the response size limit.</p>
      )}
    </>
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

function isReleaseProblem(release: SveltosHelmReleaseDetail): boolean {
  return Boolean(
    release.conflictMessage ||
    (release.failureMessage && !release.repeatsFeatureFailure) ||
    release.rawStatus === 'Conflict' ||
    release.status === 'Conflict' ||
    release.status === 'Would conflict',
  )
}

function FeatureDriftNote({ feature }: { feature: SveltosFeatureDetail }) {
  const drift = feature.drift
  if (!drift) return null
  const latest = drift.latest ?? []
  const other = drift.other ?? []
  const otherLabel = drift.otherLabel || 'Earlier'
  const refLabel = (ref: { kind: string; namespace?: string; name: string }) =>
    `${ref.kind} ${[ref.namespace, ref.name].filter(Boolean).join('/')}`

  return (
    <div
      className={clsx(
        'rounded-md border px-2.5 py-1.5 text-xs',
        drift.reconciled
          ? 'border-theme-border bg-theme-base text-theme-text-secondary'
          : clsx(SEVERITY_BORDER.warning, 'bg-theme-surface text-theme-text-primary'),
      )}
    >
      <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5">
        <Badge severity={drift.reconciled ? 'neutral' : 'warning'} size="sm">
          {drift.reconciled ? 'Reapplied since detection' : 'Drift awaiting reapply'}
        </Badge>
        <span className="text-theme-text-secondary">
          Drift last detected <TimeValue timestamp={drift.lastDetected} />
          {latest.length > 0 && ` on ${latest.map(refLabel).join(', ')}`}
          {drift.truncated && (latest.length > 0 ? ' and more' : ' · object list truncated')}
          {other.length > 0 && (
            <>
              {' · '}{otherLabel}:{' '}
              {other.map((ref, index) => (
                <span key={`${ref.group ?? ''}/${ref.kind}/${ref.namespace ?? ''}/${ref.name}`}>
                  {index > 0 && ' · '}{refLabel(ref)}{ref.detectedTime && <>, <TimeValue timestamp={ref.detectedTime} /></>}
                </span>
              ))}
            </>
          )}
          {' · '}{drift.reconciled ? 'Sveltos has reapplied the profile since' : 'not reapplied yet'}
        </span>
      </div>
    </div>
  )
}

export function SveltosTargetDiagnostics({
  facts,
  paused,
  onOpenDependency,
  summaryAction,
}: SveltosTargetDiagnosticsProps) {
  const isPaused = Boolean(paused || facts.paused)
  const blockers = facts.dependencyBlockers
  const features = facts.features ?? []
  const releases = facts.helmReleases ?? []

  const failingFeatures = features.filter(f => f.failing || Boolean(f.failureMessage))
  const otherFeatures = features.filter(f => !(f.failing || Boolean(f.failureMessage)))
  // A release whose failure is the Helm feature's own failure belongs in that
  // feature's error block, not again as a separate release row.
  const helmFeatureFailing = failingFeatures.some(f => f.featureID === 'Helm')
  const foldsIntoHelmFailure = (r: SveltosHelmReleaseDetail) =>
    helmFeatureFailing && Boolean(r.failureMessage && r.repeatsFeatureFailure)
  const foldedReleases = releases.filter(foldsIntoHelmFailure)
  const problemReleases = releases.filter(r => !foldsIntoHelmFailure(r) && isReleaseProblem(r))
  const otherReleases = releases.filter(r => !foldsIntoHelmFailure(r) && !isReleaseProblem(r))

  const hasFeatureOrHelmFailure =
    failingFeatures.length > 0 ||
    releases.some(r => Boolean(r.failureMessage || r.conflictMessage || r.rawStatus === 'Conflict' || r.status === 'Conflict'))

  const profileIsConflict = Boolean(facts.profileFailureIsOptimisticLockConflict)
  const summaryIsConflict = Boolean(facts.isOptimisticLockConflict)
  const hasRealSummaryFailure = Boolean(facts.failureMessage && !summaryIsConflict)
  const hasRealProfileFailure = Boolean(facts.profileFailure && !profileIsConflict)

  // Sveltos retries its optimistic-lock conflicts. Beside a real failure the
  // conflict adds nothing, so it is dropped; alone, it is what failed.
  const suppressProfileConflict = profileIsConflict && (hasFeatureOrHelmFailure || hasRealSummaryFailure)
  const suppressSummaryConflict = summaryIsConflict && (hasFeatureOrHelmFailure || hasRealProfileFailure)

  return (
    <div className="flex flex-col gap-2.5">
      {failingFeatures.map(feature => (
        <AlertBanner
          key={`fail-${feature.featureID}`}
          variant="error"
          className="mb-0"
          title={
            feature.featureID === 'Helm' && foldedReleases.length > 0 ? (
              <span className="inline-flex flex-wrap items-center gap-2 text-xs font-semibold">
                <span>{foldedReleases.length === 1 ? 'Helm release' : 'Helm releases'}</span>
                {foldedReleases.map(release => (
                  <span key={`${release.releaseNamespace}/${release.releaseName}`} className="inline-flex items-center gap-1.5">
                    <span className="font-mono">{release.releaseNamespace}/{release.releaseName}</span>
                    <Badge severity={releaseBadgeSeverity(release)} size="sm">{release.status}</Badge>
                  </span>
                ))}
              </span>
            ) : (
              <span className="inline-flex flex-wrap items-center gap-2 text-xs font-semibold">
                <span>{feature.featureID}</span>
                <Badge severity={featureBadgeSeverity(feature)} size="sm">
                  {feature.status || 'Failed'}
                </Badge>
              </span>
            )
          }
        >
          {(feature.failureMessage || feature.failureReason) && (
            <p className="mt-1 whitespace-pre-wrap break-words font-mono text-[11px] text-theme-text-primary">
              {feature.failureMessage || feature.failureReason}
            </p>
          )}
          {((feature.consecutiveFailures ?? 0) > 1 || feature.lastAppliedTime) && (
            <div className="mt-1.5 flex flex-wrap items-center gap-x-3 gap-y-0.5 text-[11px] text-theme-text-tertiary">
              {(feature.consecutiveFailures ?? 0) > 1 && (
                <span>{feature.consecutiveFailures} attempts failed in a row</span>
              )}
              {feature.lastAppliedTime && (
                <span>
                  Last attempt <TimeValue timestamp={feature.lastAppliedTime} />
                </span>
              )}
            </div>
          )}
          {feature.drift && (
            <div className="mt-2">
              <FeatureDriftNote feature={feature} />
            </div>
          )}
        </AlertBanner>
      ))}

      {problemReleases.map(release => {
        const isWarnOnly = release.status === 'Would conflict' && !release.failureMessage
        const message = release.conflictMessage || (!release.repeatsFeatureFailure ? release.failureMessage : undefined)
        return (
          <AlertBanner
            key={`rel-prob-${release.releaseNamespace}/${release.releaseName}`}
            variant={isWarnOnly ? 'warning' : 'error'}
            className="mb-0"
            title={
              <span className="inline-flex flex-wrap items-center gap-2 text-xs font-semibold">
                <span className="font-mono">{release.releaseNamespace}/{release.releaseName}</span>
                <Badge severity={releaseBadgeSeverity(release)} size="sm">{release.status}</Badge>
              </span>
            }
          >
            {message && (
              <p className="mt-1 whitespace-pre-wrap break-words font-mono text-[11px] text-theme-text-primary">
                {message}
              </p>
            )}
            {(release.chartVersion || release.latestVersion) && (
              <div className="mt-1.5 flex flex-wrap items-center gap-x-3 gap-y-0.5 text-[11px] text-theme-text-tertiary">
                {release.chartVersion && <span>Reported chart version {release.chartVersion}</span>}
                {release.latestVersion && <span>Latest available {release.latestVersion}</span>}
              </div>
            )}
          </AlertBanner>
        )
      })}

      {facts.profileFailure && !suppressProfileConflict && (
        <AlertBanner
          variant="error"
          title="Profile reconciliation failed for this cluster"
          message={facts.profileFailure}
          className="mb-0"
        />
      )}
      {facts.failureMessage && !suppressSummaryConflict && (
        <AlertBanner
          variant="error"
          title="Reconciliation failed"
          message={facts.failureMessage}
          className="mb-0"
        />
      )}

      {isPaused && (
        <p className="text-xs text-theme-text-secondary">
          Paused · showing recorded results{facts.suspensionReason ? ` · ${facts.suspensionReason}` : ''}
        </p>
      )}
      {facts.clusterPausedReason && (
        <p className="text-xs text-theme-text-secondary">{facts.clusterPausedReason}</p>
      )}
      {facts.modeNote && !(facts.modeNote.code === 'dry_run' && otherFeatures.some(f => f.status === 'Dry run')) && (
        <p className="text-xs text-theme-text-secondary">{facts.modeNote.text}</p>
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

      {otherFeatures.length > 0 ? (
        <ul className="space-y-1.5">
          {otherFeatures.map(feature => (
            <li key={feature.featureID} className="space-y-1.5">
              <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs">
                <span className="font-medium text-theme-text-primary">{feature.featureID}</span>
                <Badge severity={featureBadgeSeverity(feature)} size="sm">
                  {feature.status || 'Not reported'}
                </Badge>
                {(feature.consecutiveFailures ?? 0) > 1 && (
                  <span className="text-theme-text-tertiary">{feature.consecutiveFailures} attempts failed in a row</span>
                )}
                {feature.lastAppliedTime && (
                  <span className="text-theme-text-tertiary">
                    Last applied <TimeValue timestamp={feature.lastAppliedTime} />
                  </span>
                )}
              </div>
              {feature.failureReason && !feature.failureMessage && (
                <p className="whitespace-pre-wrap break-words text-xs text-theme-text-secondary">
                  {feature.failureReason}
                </p>
              )}
              <FeatureDriftNote feature={feature} />
            </li>
          ))}
        </ul>
      ) : failingFeatures.length === 0 && (
        <p className="text-xs text-theme-text-tertiary">
          {facts.truncated ? 'Feature list shortened to fit the response size limit.' : 'No feature status reported.'}
        </p>
      )}

      {otherReleases.length > 0 && (
        <div className="space-y-1">
          <h3 className="text-xs font-medium text-theme-text-primary">Helm releases</h3>
          <ul className="space-y-1">
            {otherReleases.map(release => (
              <li key={`${release.releaseNamespace}/${release.releaseName}`} className="flex flex-wrap items-center gap-1.5 text-xs text-theme-text-secondary">
                <span className="font-mono text-theme-text-primary">{release.releaseNamespace}/{release.releaseName}</span>
                <Badge severity={releaseBadgeSeverity(release)} size="sm">{release.status}</Badge>
                {release.chartVersion && <span>Reported chart version {release.chartVersion}</span>}
                {release.latestVersion && <span>Latest available {release.latestVersion}</span>}
              </li>
            ))}
          </ul>
        </div>
      )}


      {summaryAction && (
        <div className="flex flex-wrap items-center gap-2 pt-0.5 text-xs">
          {summaryAction}
        </div>
      )}

      {facts.truncated && (
        <p className="text-xs text-theme-text-tertiary">Some target details were shortened to fit the response size limit.</p>
      )}
    </div>
  )
}
