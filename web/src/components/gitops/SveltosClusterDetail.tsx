import { useMemo, useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import { AlertTriangle, Server } from 'lucide-react'
import yaml from 'yaml'
import {
  Badge,
  PageHeader,
  PaneLoader,
  SVELTOS_CONFIG_GROUP,
  SveltosAppliedList,
  SveltosClusterConnectionBadges,
  SveltosClusterMode,
  SveltosTargetBadge,
  firstSveltosReasonLine,
  gitOpsRouteForKind,
  kindToPluralWithGroup,
  RadarUpgradeNote,
  sveltosClusterType,
  sveltosTargetParam,
  type ResourceCoverage,
  type SelectedResource,
  type SveltosAppliedResource,
  type SveltosClusterRef,
} from '@skyhook-io/k8s-ui'
import { AlertBanner, KeyValueBadgeList, Property, PropertyList } from '@skyhook-io/k8s-ui/components/ui/drawer-components'
import { isListTooLargeError, useResource } from '../../api/client'
import { isRadarFeatureUnsupported, RadarFeatureUnsupportedError } from '../../api/radarFeatures'
import { useSveltosClusterApplied, useSveltosClusterDetail } from '../../api/sveltos'
import { CodeViewer } from '../ui/CodeViewer'
import { sveltosClustersLocation } from './gitops-navigation'

const tabs = ['Profiles', 'Applied', 'YAML'] as const
const linkClass = 'text-accent-text hover:underline'

function profilePath(kind: string, namespace: string, name: string, target: SveltosClusterRef) {
  const path = gitOpsRouteForKind(kind, namespace, name, SVELTOS_CONFIG_GROUP)
  return path ? `${path}&target=${encodeURIComponent(sveltosTargetParam(target))}` : undefined
}

function formatUnevaluatedProfiles(count: number): string {
  return count === 1
    ? "1 paused profile's targets not evaluated"
    : `${count} paused profiles' targets not evaluated`
}

function hasCoverageGap(cov: ResourceCoverage | undefined): boolean {
  if (!cov) return false
  if (cov.status !== 'complete') return true
  if ('gaps' in cov && cov.gaps.length > 0) return true
  if ('narrowedBy' in cov && (cov.narrowedBy?.length ?? 0) > 0) return true
  return false
}

export function SveltosClusterDetail({
  target,
  onOpenResource,
}: {
  target: SveltosClusterRef
  onOpenResource?: (resource: SelectedResource) => void
}) {
  const navigate = useNavigate()
  const [searchParams] = useSearchParams()
  const { namespace, name } = target
  const capi = target.kind === 'Cluster'
  const clusterType = sveltosClusterType(target)
  const [tab, setTab] = useState<(typeof tabs)[number]>('Profiles')

  const detailQuery = useSveltosClusterDetail(clusterType, namespace, name)
  const detail = detailQuery.data

  // Applied objects are loaded lazily only when the user opens the Applied tab.
  const appliedQuery = useSveltosClusterApplied(clusterType, namespace, name, {
    enabled: tab === 'Applied' && Boolean(detail),
  })

  // Raw object YAML is loaded lazily only when the user opens the YAML tab.
  const rawResource = useResource<Record<string, unknown>>(
    capi ? 'clusters' : 'sveltosclusters',
    namespace,
    name,
    target.group,
    { enabled: tab === 'YAML' && Boolean(detail) },
  )

  const incompleteSources = useMemo(() => {
    if (!detail) return []
    const cov = detail.coverage ?? {}
    return [
      hasCoverageGap(cov.clusterprofiles) && 'ClusterProfiles',
      hasCoverageGap(cov.profiles) && `Profiles in ${namespace}`,
      hasCoverageGap(cov.clustersummaries) && `ClusterSummaries in ${namespace}`,
    ].filter(Boolean) as string[]
  }, [detail, namespace])

  const unsupportedFeature = detailQuery.support === 'unsupported' || isRadarFeatureUnsupported(detailQuery.error)
  const upgradeRequirement = detailQuery.error instanceof RadarFeatureUnsupportedError
    ? detailQuery.error.radarUpgrade
    : detailQuery.upgrade
  const tooLargeError = isListTooLargeError(detailQuery.error)
  const reg = detail?.registration
  const unevaluatedProfiles = reg?.unevaluatedProfiles ?? 0

  return (
    <div className="flex min-h-0 min-w-0 flex-1 flex-col overflow-auto">
      <header className="space-y-4 border-b border-theme-border px-5 py-4">
        <PageHeader
          icon={Server}
          title={name}
          description={`Sveltos · ${capi ? 'Cluster API' : 'SveltosCluster'} · ${namespace}`}
          onBack={() => navigate(sveltosClustersLocation(searchParams))}
        />
        {reg && (
          <>
            {reg.reason && (
              <AlertBanner
                variant={reg.disconnected ? 'error' : 'warning'}
                title={reg.disconnected ? 'Sveltos reported a cluster connection problem' : 'Sveltos connection message'}
                message={reg.reason}
              />
            )}
            <PropertyList>
              {reg.registrationState === 'unreadable' && (
                <Property label="Registration" value="Not readable" />
              )}
              {reg.registrationState === 'not-registered' && (
                <Property label="Registration" value="Not registered" />
              )}
              {reg.registrationState === 'unknown' && (
                <Property label="Registration" value="Unknown" />
              )}
              <Property label="Connection" value={<SveltosClusterConnectionBadges registration={reg} />} />
              <Property label="Kubernetes version" value={reg.kubernetesVersion || 'Unknown'} />
              <Property label="Mode" value={<SveltosClusterMode registration={reg} />} />
            </PropertyList>
            {reg.registrationState === 'unreadable' && (
              <p role="status" className="text-xs text-theme-text-secondary">
                Cluster registration could not be read; showing targeting profiles from readable sources.
              </p>
            )}
            {reg.registrationState === 'not-registered' && (
              <p role="status" className="text-xs text-theme-text-secondary">
                No cluster registration object exists; showing targeting profiles from readable sources.
              </p>
            )}
            {reg.registrationState === 'unknown' && (
              <p role="status" className="text-xs text-theme-text-secondary">
                Cluster registration could not be verified because API discovery was incomplete; showing targeting profiles from readable sources.
              </p>
            )}
            <KeyValueBadgeList items={reg.labels} />
            {Boolean(detail.envelopeTruncated?.length) && (
              <p className="text-xs text-theme-text-tertiary">
                Some cluster metadata lists were shortened to fit the response size limit.
              </p>
            )}
          </>
        )}
      </header>
      {unsupportedFeature ? (
        <div className="p-5">
          {upgradeRequirement ? (
            <RadarUpgradeNote requirement={upgradeRequirement} />
          ) : (
            <AlertBanner
              variant="info"
              title="Sveltos cluster details need a newer Radar"
              message="Upgrade Radar on this cluster to view Sveltos managed cluster details."
            />
          )}
        </div>
      ) : detailQuery.isLoading && !detail ? (
        <PaneLoader label="Loading cluster registration…" className="flex-1" />
      ) : tooLargeError ? (
        <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center">
          <AlertTriangle className="h-6 w-6 text-warning-text" aria-hidden />
          <div className="max-w-md space-y-1">
            <h2 className="text-sm font-semibold text-theme-text-primary">Cluster detail too large to show</h2>
            <p className="text-xs text-theme-text-secondary">
              {detailQuery.error?.message || 'This cluster detail exceeds Radar’s response size limit.'}
            </p>
          </div>
        </div>
      ) : !detail ? (
        <div className="p-5">
          <AlertBanner
            variant="warning"
            title="Could not read the cluster registration"
            message={detailQuery.error?.message}
          />
        </div>
      ) : (
        <>
          <nav aria-label="Cluster view" className="flex shrink-0 gap-4 border-b border-theme-border px-5">
            {tabs.map(tabName => (
              <button
                key={tabName}
                type="button"
                aria-pressed={tab === tabName}
                onClick={() => setTab(tabName)}
                className={`border-b-2 px-2 py-2.5 text-sm font-medium ${tab === tabName ? 'border-current text-theme-text-primary' : 'border-transparent text-theme-text-secondary hover:text-theme-text-primary'}`}
              >
                {tabName}
              </button>
            ))}
          </nav>
          <div className="min-w-0 space-y-4 p-5">
            {tab === 'Profiles' && (
              <>
                {incompleteSources.length > 0 && (
                  <p role="status" className="text-sm text-theme-text-secondary">
                    Some profiles or delivery states may be missing. Radar couldn't read all {incompleteSources.join(', ')}.
                  </p>
                )}
                {detail.profilesTruncated && (
                  <p role="status" className="text-xs text-theme-text-tertiary">
                    Showing {detail.profiles.length} of {detail.profilesTotal} targeting profiles because the response size limit was reached.
                  </p>
                )}
                {detail.profiles.length === 0 ? (
                  <p className="text-sm text-theme-text-secondary">
                    {unevaluatedProfiles > 0
                      ? `${formatUnevaluatedProfiles(unevaluatedProfiles)}.`
                      : detail.registration.profilesPartial
                        ? 'No readable profiles are known to target this cluster.'
                        : 'No profiles target this cluster.'}
                  </p>
                ) : (
                  <>
                    {unevaluatedProfiles > 0 && (
                      <p role="status" className="text-xs text-theme-text-tertiary">
                        {formatUnevaluatedProfiles(unevaluatedProfiles)}.
                      </p>
                    )}
                    <ul className="divide-y divide-theme-border rounded-lg border border-theme-border bg-theme-surface">
                      {detail.profiles.map(profile => {
                        const path = profilePath(profile.kind, profile.namespace, profile.name, target)
                        return (
                          <li
                            key={`${profile.kind}/${profile.namespace}/${profile.name}`}
                            className="flex flex-wrap items-center gap-x-3 gap-y-1 px-3 py-2 text-sm"
                          >
                            <div className="min-w-0">
                              {path ? <Link to={path} className={linkClass}>{profile.name}</Link> : profile.name}
                              <div className="text-xs text-theme-text-tertiary">
                                {profile.kind}{profile.namespace && ` · ${profile.namespace}`}
                              </div>
                            </div>
                            <SveltosTargetBadge state={profile.state} />
                            {profile.hasDrift && !profile.driftReconciled && (
                              <Badge severity="warning" size="sm">Drift</Badge>
                            )}
                            {profile.reason && (
                              <p title={profile.reason} className="min-w-0 flex-1 basis-44 truncate text-xs text-theme-text-secondary">
                                {firstSveltosReasonLine(profile.reason)}
                              </p>
                            )}
                          </li>
                        )
                      })}
                    </ul>
                  </>
                )}
              </>
            )}
            {tab === 'Applied' && (() => {
              const appliedUnsupported =
                appliedQuery.support === 'unsupported' || isRadarFeatureUnsupported(appliedQuery.error)
              const appliedUpgrade = appliedQuery.error instanceof RadarFeatureUnsupportedError
                ? appliedQuery.error.radarUpgrade
                : appliedQuery.upgrade
              if (appliedUnsupported) {
                return appliedUpgrade ? (
                  <RadarUpgradeNote requirement={appliedUpgrade} />
                ) : (
                  <AlertBanner
                    variant="info"
                    title="Applied objects need a newer Radar"
                    message="Upgrade Radar on this cluster to view applied Sveltos objects."
                  />
                )
              }
              if (appliedQuery.support === 'unknown') {
                return null
              }
              if (appliedQuery.isLoading && !appliedQuery.data) {
                return <PaneLoader label="Loading applied objects…" />
              }
              if (appliedQuery.error) {
                return (
                  <AlertBanner
                    variant="warning"
                    title="Could not read applied objects"
                    message={appliedQuery.error.message}
                  />
                )
              }
              const appliedData = appliedQuery.data
              const configCoverage = appliedData?.coverage?.clusterconfigurations
              const configGap = hasCoverageGap(configCoverage)
              const groups = appliedData?.applied ?? []
              const renderAppliedResource = onOpenResource
                ? (resource: SveltosAppliedResource) => {
                    if (resource.deploymentType !== 'Local') return undefined
                    const label = [resource.namespace, resource.name].filter(Boolean).join('/')
                    return (
                      <button
                        type="button"
                        onClick={() => onOpenResource({
                          kind: kindToPluralWithGroup(resource.kind, resource.group ?? ''),
                          namespace: resource.namespace ?? '',
                          name: resource.name,
                          group: resource.group,
                        })}
                        className={linkClass}
                      >
                        {label}
                      </button>
                    )
                  }
                : undefined
              return (
                <>
                  {configGap && (
                    <p role="status" className="text-sm text-theme-text-secondary">
                      Applied objects may be incomplete. Radar couldn't read the ClusterConfiguration in {namespace}.
                    </p>
                  )}
                  {(appliedData?.appliedOmittedGroups ?? 0) > 0 && (
                    <p role="status" className="text-xs text-theme-text-tertiary">
                      {appliedData?.appliedOmittedGroups} more {appliedData?.appliedOmittedGroups === 1 ? 'profile' : 'profiles'} applied objects here but didn't fit the response size limit.
                    </p>
                  )}
                  {appliedData?.appliedTruncated && (
                    <p role="status" className="text-xs text-theme-text-tertiary">
                      Some applied object lists were shortened to fit the response size limit.
                    </p>
                  )}
                  {groups.length === 0 ? (
                    <p className="text-sm text-theme-text-secondary">
                      {configGap
                        ? 'Applied objects could not be verified.'
                        : 'No applied objects recorded for this cluster.'}
                    </p>
                  ) : (
                    <ul className="space-y-3">
                      {groups.map(group => {
                        const path = profilePath(group.kind, group.namespace ?? '', group.name, target)
                        return (
                          <li
                            key={`${group.kind}/${group.namespace ?? ''}/${group.name}`}
                            className="space-y-2 rounded-lg border border-theme-border bg-theme-surface p-3"
                          >
                            <div className="flex flex-wrap items-center gap-2 text-sm font-medium text-theme-text-primary">
                              {path ? <Link to={path} className={linkClass}>{group.name}</Link> : group.name}
                              <span className="text-xs font-normal text-theme-text-tertiary">
                                {group.kind}{group.namespace && ` · ${group.namespace}`}
                              </span>
                            </div>
                            {group.state && group.state !== 'recorded' ? (
                              <p className="text-xs text-theme-text-secondary">
                                {group.unavailable || "Radar couldn't read what this profile applied here."}
                              </p>
                            ) : (group.resources?.length ?? 0) + (group.charts?.length ?? 0) === 0 ? (
                              <p className="text-xs text-theme-text-tertiary">Nothing applied.</p>
                            ) : (
                              <SveltosAppliedList
                                resources={group.resources}
                                charts={group.charts}
                                target={target}
                                renderAppliedResource={renderAppliedResource}
                              />
                            )}
                            {group.truncated && (
                              <p className="text-xs text-theme-text-tertiary">
                                Applied list for this profile was shortened to fit the response size limit.
                              </p>
                            )}
                          </li>
                        )
                      })}
                    </ul>
                  )}
                </>
              )
            })()}
            {tab === 'YAML' && (
              rawResource.isLoading ? (
                <PaneLoader label="Loading cluster YAML…" />
              ) : rawResource.data ? (
                <CodeViewer code={yaml.stringify(rawResource.data, { lineWidth: 0 })} language="yaml" showLineNumbers />
              ) : (
                <AlertBanner variant="warning" title="Could not read the cluster YAML" message={rawResource.error?.message} />
              )
            )}
          </div>
        </>
      )}
    </div>
  )
}
