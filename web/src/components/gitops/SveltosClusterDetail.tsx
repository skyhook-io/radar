import { useMemo, useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router-dom'
import { AlertTriangle, Server } from 'lucide-react'
import yaml from 'yaml'
import {
  PageHeader,
  PaneLoader,
  SVELTOS_CONFIG_GROUP,
  SveltosClusterConnectionBadges,
  SveltosClusterMode,
  SveltosTargetBadge,
  firstSveltosReasonLine,
  gitOpsRouteForKind,
  radarUpgradeNoteText,
  sveltosClusterType,
  sveltosTargetParam,
  type ResourceCoverage,
  type SveltosClusterRef,
} from '@skyhook-io/k8s-ui'
import { AlertBanner, KeyValueBadgeList, Property, PropertyList } from '@skyhook-io/k8s-ui/components/ui/drawer-components'
import { isListTooLargeError, useResource } from '../../api/client'
import { isRadarFeatureUnsupported, RadarFeatureUnsupportedError } from '../../api/radarFeatures'
import { useSveltosClusterDetail } from '../../api/sveltos'
import { CodeViewer } from '../ui/CodeViewer'
import { sveltosClustersLocation } from './gitops-navigation'

const tabs = ['Profiles', 'YAML'] as const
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

export function SveltosClusterDetail({ target }: {
  target: SveltosClusterRef
}) {
  const navigate = useNavigate()
  const [searchParams] = useSearchParams()
  const { namespace, name } = target
  const capi = target.kind === 'Cluster'
  const clusterType = sveltosClusterType(target)
  const [tab, setTab] = useState<(typeof tabs)[number]>('Profiles')

  const detailQuery = useSveltosClusterDetail(clusterType, namespace, name)
  const detail = detailQuery.data

  // Raw object YAML is loaded lazily only when the user opens the YAML tab.
  const rawResource = useResource<Record<string, unknown>>(
    capi ? 'clusters' : 'sveltosclusters',
    namespace,
    name,
    target.group,
    { enabled: tab === 'YAML' && Boolean(detail) },
  )

  const unread = useMemo(() => {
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
          <AlertBanner
            variant="info"
            title="Sveltos cluster details need a newer Radar"
            message={upgradeRequirement ? radarUpgradeNoteText(upgradeRequirement) : 'Upgrade Radar on this cluster to view Sveltos managed cluster details.'}
          />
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
                {unread.length > 0 && (
                  <p role="status" className="text-sm text-theme-text-secondary">
                    Some profiles or delivery states may be missing. Radar couldn't read all {unread.join(', ')}.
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
