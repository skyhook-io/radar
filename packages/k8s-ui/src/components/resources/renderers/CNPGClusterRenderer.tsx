import type React from 'react'
import { AlertTriangle, Database, HardDrive, Activity, Clock, Shield, KeyRound } from 'lucide-react'
import { Section, PropertyList, Property, ConditionsSection, AlertBanner, ResourceLink } from '../../ui/drawer-components'
import { Disclosure } from '../../ui/Disclosure'
import { toneTextClass } from '../../ui/status-tone'
import { pluralize, pluralNoun } from '../../../utils/pluralize'
import {
  getCNPGClusterInstances,
  getCNPGClusterPhase,
  getCNPGClusterImage,
  getCNPGClusterStorage,
  getCNPGClusterStorageClass,
  getCNPGVolumeHealth,
  getCNPGClusterWALStorage,
  getCNPGClusterBootstrapMethod,
  getCNPGClusterUpdateStrategy,
  getCNPGClusterBackupConfig,
  getCNPGClusterMonitoring,
  getCNPGClusterIsReplica,
  getCNPGClusterReplicaSource,
  getCNPGClusterInstanceNames,
  getCNPGClusterPostgresParams,
  getCNPGClusterInstancesReportedState,
  getCNPGClusterCertificateExpirations,
  getCNPGWALArchivingFailure,
  getCNPGLastBackupFailure,
  classifyCNPGClusterPhase,
  cnpgBlockedPhaseExplanation,
  getCNPGClusterAvailability,
  CNPG_BARMAN_OBJECTSTORE_GROUP,
} from '../resource-utils-cnpg'
import { formatAge } from '../resource-utils'
import { RecoveryTime } from './CNPGShared'
import { formatRelativeAgeTime } from '../../../utils/format'

interface CNPGClusterRendererProps {
  /** Filled by the host with the Databases, Publications and Subscriptions
   *  declared against this cluster — a reverse lookup the package cannot do. */
  declared?: React.ReactNode
  data: any
  onNavigate?: (ref: { kind: string; namespace: string; name: string }) => void
}

export function CNPGClusterRenderer({ data, onNavigate, declared}: CNPGClusterRendererProps) {
  const conditions = data.status?.conditions || []
  const instances = data.spec?.instances ?? 0
  // Presence matters — see getCNPGClusterStatus. A cluster whose status has no
  // readyInstances yet is unknown, not zero; defaulting to 0 raised a "Cluster
  // Down" banner on a cluster that had simply not reported yet.
  const readyKnown = typeof data.status?.readyInstances === 'number'
  const readyInstances: number = readyKnown ? data.status.readyInstances : 0
  const countsKnown = instances > 0 && readyKnown
  const phase = getCNPGClusterPhase(data)
  const backupConfig = getCNPGClusterBackupConfig(data)
  const monitoring = getCNPGClusterMonitoring(data)
  const isReplica = getCNPGClusterIsReplica(data)
  const walStorage = getCNPGClusterWALStorage(data)
  const volumeHealth = getCNPGVolumeHealth(data)
  const postgresParams = getCNPGClusterPostgresParams(data)
  const instanceNames = getCNPGClusterInstanceNames(data)
  const bootstrapMethod = getCNPGClusterBootstrapMethod(data)
  const reportedState = getCNPGClusterInstancesReportedState(data)
  const certExpirations = getCNPGClusterCertificateExpirations(data)

  // Primary mismatch detection. Suppressed during an active switchover or
  // failover because those banners already report the transition.
  const targetPrimary = data.status?.targetPrimary
  const currentPrimary = data.status?.currentPrimary
  const targetPrimaryPending = targetPrimary === 'pending'
  const primaryMismatch = Boolean(targetPrimary && currentPrimary && targetPrimary !== currentPrimary)

  // Split-brain detection: multiple instances report isPrimary
  const primariesReported = reportedState.filter(i => i.isPrimary)
  const hasSplitBrain = primariesReported.length > 1

  // Certificate expiry warnings
  const expiredCerts = certExpirations.filter(c => c.daysUntilExpiry < 0)
  const criticalCerts = certExpirations.filter(c => c.daysUntilExpiry >= 0 && c.daysUntilExpiry <= 7)
  const warningCerts = certExpirations.filter(c => c.daysUntilExpiry > 7 && c.daysUntilExpiry <= 30)

  // Last failed backup
  const lastFailedBackup = data.status?.lastFailedBackup

  // WAL archiving / backup health, straight from the operator's own conditions.
  const walArchivingFailure = getCNPGWALArchivingFailure(data)
  const lastBackupFailure = getCNPGLastBackupFailure(data)
  const phaseBucket = classifyCNPGClusterPhase(phase)

  // Problem detection. isDown reuses the badge's availability verdict so the
  // three surfaces agree: a fully-down cluster CNPG reports by omitting
  // readyInstances (countsKnown false) is unreachable through the raw counts,
  // and hibernation / all-fenced are deliberate not-serving states, not outages.
  const isDown = getCNPGClusterAvailability(data) === 'down'
  // A shortfall the PHASE already explains is not a separate problem. Mirrors
  // source_cnpg.go's phaseExplained gate and the badge's ordering, both of
  // which check the phase before the instance counts: mid-switchover or waiting
  // on a supervised update, running below the desired count is the operation,
  // not a fault. Without this the drawer raised "Degraded Cluster" while the
  // badge deliberately said "Switchover" — the same two-surfaces-one-cluster
  // disagreement this integration exists to remove, inverted.
  const phaseExplainsShortfall =
    phaseBucket === 'terminal' || phaseBucket === 'failing'
    || phaseBucket === 'attention' || phaseBucket === 'transient'
  const isDegraded = countsKnown && readyInstances < instances && readyInstances > 0 && !phaseExplainsShortfall
  const isFailover = phaseBucket === 'failing'
  const isSwitchover = phase === 'Switchover in progress'
  const isTerminal = phaseBucket === 'terminal'
  const blocked = cnpgBlockedPhaseExplanation(phase, data.status?.phaseReason)

  // Consolidate expiring/expired certs into one alert at the worst severity.
  const expiringCerts = [...expiredCerts, ...criticalCerts, ...warningCerts]
    .sort((a, b) => a.daysUntilExpiry - b.daysUntilExpiry)
  const certAlert = expiringCerts.length > 0
    ? {
        key: 'certificates',
        variant: (expiredCerts.length > 0 || criticalCerts.length > 0 ? 'error' : 'warning') as 'error' | 'warning',
        title:
          expiredCerts.length > 0 && (criticalCerts.length > 0 || warningCerts.length > 0)
            ? 'Certificates Expired or Expiring Soon'
            : expiredCerts.length > 0
              ? expiredCerts.length === 1 ? 'Certificate Expired' : 'Certificates Expired'
              : criticalCerts.length > 0
                ? expiringCerts.length === 1 ? 'Certificate Expiring Soon' : 'Certificates Expiring Soon'
                : 'Certificate Expiry Warning',
        items: expiringCerts.map(c =>
          c.daysUntilExpiry < 0
            ? `${c.secretName} expired ${pluralize(Math.abs(c.daysUntilExpiry), 'day')} ago (${c.expiryDate})`
            : `${c.secretName} expires in ${pluralize(c.daysUntilExpiry, 'day')} (${c.expiryDate})`
        ),
      }
    : null

  type ClusterAlert = {
    key: string
    variant: 'error' | 'warning'
    title: string
    overflowTitle?: string
    message?: string
    items?: string[]
  }

  // Rank active availability incidents ahead of chronic alerts so outages,
  // failovers, switchovers, and degradation are never hidden behind older
  // archiving/cert/backup notices when capping directly visible banners at 2.
  const availabilityAlerts: ClusterAlert[] = []
  if (hasSplitBrain) {
    availabilityAlerts.push({
      key: 'split-brain',
      variant: 'error',
      title: 'Potential Split-Brain Detected',
      message: `Multiple instances report as primary: ${primariesReported.map(i => i.podName).join(', ')}. Immediate investigation required.`,
    })
  }
  if (isTerminal) {
    availabilityAlerts.push({
      key: 'terminal',
      variant: 'error',
      title: blocked.title,
      message: blocked.message,
    })
  }
  if (isDown) {
    availabilityAlerts.push({
      key: 'down',
      variant: 'error',
      title: 'Cluster Down',
      message: `All ${instances} instances are not ready.`,
    })
  }
  if (isFailover) {
    // Warning, not error: the badge renders failover at the alert tier and
    // the issue detector reports it as a warning. A failover that has also
    // taken every instance down still gets the red "Cluster Down" banner
    // above, so severity is not lost.
    availabilityAlerts.push({
      key: 'failover',
      variant: 'warning',
      title: 'Failover in Progress',
      message: targetPrimaryPending
        ? `${currentPrimary ? `Failing over from ${currentPrimary}` : 'Cluster is failing over'}; waiting for a new primary. Current phase: ${phase}`
        : primaryMismatch
          ? `Failing over from ${currentPrimary} to ${targetPrimary}. Current phase: ${phase}`
          : `Cluster is performing a failover. Current phase: ${phase}`,
    })
  }
  if (isSwitchover) {
    availabilityAlerts.push({
      key: 'switchover',
      variant: 'warning',
      title: 'Switchover in Progress',
      message: targetPrimaryPending
        ? `${currentPrimary ? `Switching primary from ${currentPrimary}` : 'Cluster is performing a switchover'}; waiting for a new primary.`
        : primaryMismatch
          ? `Switching primary from ${currentPrimary} to ${targetPrimary}.`
          : `Cluster is performing a switchover. Current phase: ${phase}`,
    })
  }
  if (isDegraded) {
    availabilityAlerts.push({
      key: 'degraded',
      variant: 'warning',
      title: 'Degraded Cluster',
      message: `Only ${readyInstances} of ${instances} instances are ready.`,
    })
  }

  const primaryMismatchAlert: ClusterAlert | null =
    primaryMismatch && !isSwitchover && !isFailover
      ? {
          key: 'primary-mismatch',
          variant: 'warning',
          title: 'Switchover Pending',
          message: targetPrimaryPending
            ? `Waiting for a new target primary (current primary is ${currentPrimary}).`
            : `Target primary is ${targetPrimary} but current primary is ${currentPrimary}.`,
        }
      : null

  const unusableVolumeAlert: ClusterAlert | null =
    volumeHealth && volumeHealth.unusable.length > 0
      ? {
          key: 'unusable-volumes',
          variant: 'error',
          title: 'Unusable storage volume',
          message: `${volumeHealth.unusable.join(', ')} cannot be used because a paired volume is missing. An instance backed by it will not start, and the cluster cannot return to full size until the volume is restored or removed.`,
        }
      : null

  const lastBackupAlert: ClusterAlert | null = lastBackupFailure
    ? {
        // Warning, not error: matches the badge's degraded tier and Go SeverityWarning.
        key: 'last-backup',
        variant: 'warning',
        title: 'Last backup failed',
        message:
          `The most recent backup attempt failed${lastBackupFailure.lastTransitionTime ? ` ${formatRelativeAgeTime(lastBackupFailure.lastTransitionTime)}` : ''}.` +
          (lastBackupFailure.message ? ` Operator reported: ${lastBackupFailure.message}` : ''),
      }
    : null

  // Only note that all reported instances are ready when WAL archiving failure
  // is the sole alert and the cluster is actually healthy and ready.
  const hasOtherProblemBanner =
    availabilityAlerts.length > 0 || Boolean(primaryMismatchAlert || unusableVolumeAlert || certAlert || lastBackupAlert)
  const allReportedInstancesReady =
    !hasOtherProblemBanner && phaseBucket === 'healthy' && countsKnown && readyInstances >= instances

  const walAlert: ClusterAlert | null = walArchivingFailure
    ? {
        // Precision matters here. The condition proves the last archival attempt
        // failed and has stayed False since its transition — not an exact RPO.
        key: 'wal-archiving',
        variant: 'error',
        title: 'WAL archiving is failing',
        overflowTitle: 'WAL archiving failing — latest recovery point uncertain',
        message:
          `Last WAL archival failed${walArchivingFailure.lastTransitionTime ? ` (failing for ${formatAge(walArchivingFailure.lastTransitionTime)})` : ''}. ` +
          'Check the backup destination before relying on point-in-time recovery.' +
          (allReportedInstancesReady ? ' All reported instances are ready.' : '') +
          (walArchivingFailure.message ? ` Operator: ${walArchivingFailure.message}` : ''),
      }
    : null

  const alerts: ClusterAlert[] = [
    ...availabilityAlerts,
    ...(unusableVolumeAlert ? [unusableVolumeAlert] : []),
    ...(walAlert ? [walAlert] : []),
    ...(certAlert?.variant === 'error' ? [certAlert] : []),
    ...(primaryMismatchAlert ? [primaryMismatchAlert] : []),
    ...(lastBackupAlert ? [lastBackupAlert] : []),
    ...(certAlert?.variant === 'warning' ? [certAlert] : []),
  ]

  const primaryAlerts = alerts.slice(0, 2)
  const overflowAlerts = alerts.slice(2)
  const overflowHasError = overflowAlerts.some((a) => a.variant === 'error')
  const overflowToneClass = overflowHasError ? toneTextClass('unhealthy') : toneTextClass('degraded')
  const overflowTitles = overflowAlerts.map((a) => a.overflowTitle ?? a.title).join(', ')

  return (
    <>
      {/* Problem alerts */}
      {primaryAlerts.map((alert, i) => (
        <AlertBanner
          key={alert.key}
          variant={alert.variant}
          title={alert.title}
          message={alert.message}
          items={alert.items}
          className={overflowAlerts.length > 0 && i === primaryAlerts.length - 1 ? 'mb-2' : undefined}
        />
      ))}
      {overflowAlerts.length > 0 && (
        <Disclosure
          className="mb-4"
          summaryClassName={`items-start text-xs font-medium ${overflowToneClass} hover:underline`}
          chevronClassName="mt-0.5 h-3.5 w-3.5"
          summary={
            <span className="inline-flex min-w-0 items-start gap-1.5">
              <AlertTriangle className="mt-0.5 h-3.5 w-3.5 shrink-0" aria-hidden="true" />
              <span className="min-w-0 break-words">
                {`${overflowAlerts.length} more ${pluralNoun(overflowAlerts.length, 'alert')}: ${overflowTitles}`}
              </span>
            </span>
          }
        >
          <div className="mt-2 space-y-2">
            {overflowAlerts.map((alert) => (
              <AlertBanner
                key={alert.key}
                variant={alert.variant}
                title={alert.title}
                message={alert.message}
                items={alert.items}
                className="mb-0"
              />
            ))}
          </div>
        </Disclosure>
      )}

      {/* Cluster Overview */}
      <Section title="Cluster Overview" icon={Database} defaultExpanded>
        <PropertyList>
          <Property label="Phase" value={phase} />
          <Property label="Instances" value={getCNPGClusterInstances(data)} />
          <Property label="Current Primary" value={currentPrimary || '-'} />
          {targetPrimary && targetPrimary !== currentPrimary && (
            <Property label="Target Primary" value={targetPrimaryPending ? 'Pending election' : targetPrimary} />
          )}
          <Property label="Image" value={getCNPGClusterImage(data)} />
          {/* When the image comes from a catalog rather than a literal tag, the
              catalog is where an "incomplete or invalid image catalog" phase is
              diagnosed — so it is named and reachable rather than implied. */}
          {data?.spec?.imageCatalogRef?.name && (
            <Property
              label="Image Catalog"
              value={
                <span className="inline-flex items-baseline gap-1.5 min-w-0">
                  <ResourceLink
                    name={data.spec.imageCatalogRef.name}
                    kind={
                      data.spec.imageCatalogRef.kind === 'ClusterImageCatalog'
                        ? 'clusterimagecatalogs'
                        : 'imagecatalogs'
                    }
                    namespace={
                      data.spec.imageCatalogRef.kind === 'ClusterImageCatalog'
                        ? ''
                        : (data.metadata?.namespace ?? '')
                    }
                    group="postgresql.cnpg.io"
                    onNavigate={onNavigate}
                  />
                  {/* A catalog holds one image per major, so the name alone does
                      not say which entry this cluster resolves to. */}
                  {data.spec.imageCatalogRef.major != null && (
                    <span className="text-xs text-theme-text-tertiary">
                      {`PostgreSQL ${data.spec.imageCatalogRef.major}`}
                    </span>
                  )}
                </span>
              }
            />
          )}
          <Property label="Update Strategy" value={getCNPGClusterUpdateStrategy(data)} />
          {data.status?.writeService && (
            <Property label="Write Service" value={
              <ResourceLink name={data.status.writeService} kind="Service" namespace={data.metadata?.namespace || ''} onNavigate={onNavigate} />
            } />
          )}
          {data.status?.readService && (
            <Property label="Read Service" value={
              <ResourceLink name={data.status.readService} kind="Service" namespace={data.metadata?.namespace || ''} onNavigate={onNavigate} />
            } />
          )}
          {data.spec?.enableSuperuserAccess !== undefined && (
            <Property label="Superuser Access" value={
              <span className={`badge-sm ${data.spec.enableSuperuserAccess ? 'status-green' : 'bg-theme-hover text-theme-text-secondary'}`}>
                {data.spec.enableSuperuserAccess ? 'Enabled' : 'Disabled'}
              </span>
            } />
          )}
          {(data.spec?.minSyncReplicas !== undefined || data.spec?.maxSyncReplicas !== undefined) && (
            <Property
              label="Sync Replicas"
              value={`Min: ${data.spec?.minSyncReplicas ?? '-'} / Max: ${data.spec?.maxSyncReplicas ?? '-'}`}
            />
          )}
        </PropertyList>
        {instanceNames.length > 0 && (
          <div className="mt-2 pt-2 border-t border-theme-border">
            <div className="text-xs font-medium text-theme-text-secondary uppercase tracking-wider mb-1">Instance Nodes</div>
            <div className="flex flex-wrap gap-1">
              {instanceNames.map((name: string) => (
                <span
                  key={name}
                  className="badge-sm bg-theme-hover text-theme-text-secondary font-mono"
                >
                  {name}
                </span>
              ))}
            </div>
          </div>
        )}
      </Section>

      {/* Replication State */}
      {reportedState.length > 0 && (
        <Section title="Replication" icon={Activity} defaultExpanded>
          <div className="space-y-1.5">
            {reportedState.map((instance) => (
              <div key={instance.podName} className="flex items-center gap-2 text-sm">
                <span className="text-theme-text-primary font-mono flex-1 break-all">{instance.podName}</span>
                <span className={
                  instance.isPrimary
                    ? 'badge-sm bg-blue-100 text-blue-700 dark:bg-blue-900/40 dark:text-blue-300'
                    : 'badge-sm bg-theme-elevated text-theme-text-secondary'
                }>
                  {instance.isPrimary ? 'Primary' : 'Replica'}
                </span>
                {instance.timelineID != null && (
                  <span className="text-xs text-theme-text-tertiary">TL {instance.timelineID}</span>
                )}
              </div>
            ))}
          </div>
        </Section>
      )}

      {/* Storage */}
      <Section title="Storage" icon={HardDrive} defaultExpanded>
        <PropertyList>
          <Property label="Requested size" value={getCNPGClusterStorage(data)} />
          <Property label="Storage Class" value={getCNPGClusterStorageClass(data)} />
          {/* Requested size and class are spec-side intentions. These are what the
              operator reports about the volumes that actually exist. */}
          {volumeHealth?.total !== undefined && (
            <Property label="Volumes" value={`${volumeHealth.healthy.length}/${volumeHealth.total} healthy`} />
          )}
          {volumeHealth && volumeHealth.unusable.length > 0 && (
            <Property label="Unusable" value={volumeHealth.unusable.join(', ')} />
          )}
          {volumeHealth && volumeHealth.resizing.length > 0 && (
            <Property label="Resizing" value={volumeHealth.resizing.join(', ')} />
          )}
          {volumeHealth && volumeHealth.dangling.length > 0 && (
            <Property label="Detached" value={volumeHealth.dangling.join(', ')} />
          )}
        </PropertyList>
        {walStorage && (
          <div className="mt-2 pt-2 border-t border-theme-border">
            <div className="text-xs font-medium text-theme-text-secondary uppercase tracking-wider mb-1">WAL Storage</div>
            <PropertyList>
              {walStorage.size && <Property label="Requested size" value={walStorage.size} />}
              {walStorage.storageClass && <Property label="Storage Class" value={walStorage.storageClass} />}
            </PropertyList>
          </div>
        )}
      </Section>

      {/* Bootstrap - only show if method is interesting */}
      {bootstrapMethod !== '-' && bootstrapMethod !== 'initdb' && (
        <Section title="Bootstrap" icon={Activity} defaultExpanded>
          <PropertyList>
            <Property label="Method" value={bootstrapMethod} />
          </PropertyList>
        </Section>
      )}

      {/* Backup */}
      {backupConfig.configured && (
        <Section title="Backup" icon={Clock} defaultExpanded>
          <PropertyList>
            {backupConfig.plugin && (
              <Property label="Managed By" value="barman-cloud plugin" />
            )}
            {backupConfig.plugin?.barmanObjectName && (
              <Property label="Object Store" value={
                <ResourceLink
                  name={backupConfig.plugin.barmanObjectName}
                  kind="objectstores"
                  group={CNPG_BARMAN_OBJECTSTORE_GROUP}
                  namespace={data.metadata?.namespace || ''}
                  onNavigate={onNavigate}
                />
              } />
            )}
            {backupConfig.plugin?.isWALArchiver && (
              <Property label="WAL Archiver" value="This plugin" />
            )}
            {backupConfig.destinationPath && (
              <Property label="Destination" value={backupConfig.destinationPath} />
            )}
            {backupConfig.retentionPolicy && (
              <Property label="Retention" value={backupConfig.retentionPolicy} />
            )}
            {backupConfig.lastSuccessfulBackup && (
              <Property label="Last Successful" value={<RecoveryTime at={backupConfig.lastSuccessfulBackup} />} />
            )}
            {lastFailedBackup && (
              <Property label="Last Failed" value={<RecoveryTime at={lastFailedBackup} />} />
            )}
            {backupConfig.firstRecoverabilityPoint && (
              <Property label="First Recoverability" value={<RecoveryTime at={backupConfig.firstRecoverabilityPoint} />} />
            )}
          </PropertyList>
          {/* Without this note the section renders empty on plugin-migrated
              clusters, which is indistinguishable from "no backups configured" —
              the worst possible ambiguity for a recovery-point display. */}
          {backupConfig.rpoTrackedOnObjectStore && (
            <div className="mt-2 pt-2 border-t border-theme-border text-xs text-theme-text-secondary">
              Recovery-point fields are not published on the Cluster when backups run through the
              barman-cloud plugin. The recovery window is tracked on the ObjectStore
              {backupConfig.plugin?.barmanObjectName ? ` "${backupConfig.plugin.barmanObjectName}"` : ''}
              {backupConfig.plugin?.serverName ? `, under server "${backupConfig.plugin.serverName}"` : ''}.
            </div>
          )}
        </Section>
      )}

      {declared}

      {/* Certificates */}
      {certExpirations.length > 0 && (
        <Section title="Certificates" icon={KeyRound} defaultExpanded>
          <div className="space-y-1.5">
            {certExpirations.map((cert) => (
              <div key={cert.secretName} className="flex items-center gap-2 text-sm">
                <span className="text-theme-text-primary font-mono flex-1 break-all">{cert.secretName}</span>
                <span className="text-xs text-theme-text-tertiary">{cert.expiryDate}</span>
                {cert.daysUntilExpiry <= 7 && (
                  <span className="badge-sm bg-red-100 text-red-700 dark:bg-red-900/40 dark:text-red-300">
                    {cert.daysUntilExpiry}d
                  </span>
                )}
                {cert.daysUntilExpiry > 7 && cert.daysUntilExpiry <= 30 && (
                  <span className="badge-sm bg-amber-100 text-amber-700 dark:bg-amber-900/40 dark:text-amber-300">
                    {cert.daysUntilExpiry}d
                  </span>
                )}
                {cert.daysUntilExpiry > 30 && (
                  <span className="badge-sm bg-theme-elevated text-theme-text-secondary">
                    {cert.daysUntilExpiry}d
                  </span>
                )}
              </div>
            ))}
          </div>
        </Section>
      )}

      {/* Monitoring */}
      {(monitoring.podMonitorEnabled || (monitoring.customQueriesConfigMap && monitoring.customQueriesConfigMap.length > 0)) && (
        <Section title="Monitoring" icon={Activity} defaultExpanded>
          <PropertyList>
            <Property label="Pod Monitor" value={monitoring.podMonitorEnabled ? 'Enabled' : 'Disabled'} />
          </PropertyList>
          {monitoring.customQueriesConfigMap && monitoring.customQueriesConfigMap.length > 0 && (
            <div className="mt-2 pt-2 border-t border-theme-border">
              <div className="text-xs font-medium text-theme-text-secondary uppercase tracking-wider mb-1">Custom Queries</div>
              <div className="flex flex-wrap gap-1">
                {monitoring.customQueriesConfigMap.map((name: string) => (
                  <ResourceLink
                    key={name}
                    name={name}
                    kind="configmaps"
                    namespace={data.metadata?.namespace || ''}
                    onNavigate={onNavigate}
                  />
                ))}
              </div>
            </div>
          )}
        </Section>
      )}

      {/* Replication - only if this is a replica cluster */}
      {isReplica && (
        <Section title="Replica Cluster" icon={Shield} defaultExpanded>
          <PropertyList>
            <Property label="Role" value="Replica" />
            <Property label="Source" value={getCNPGClusterReplicaSource(data)} />
          </PropertyList>
        </Section>
      )}

      {/* PostgreSQL Parameters */}
      {Object.keys(postgresParams).length > 0 && (
        <Section title="PostgreSQL Parameters" defaultExpanded={false}>
          <div className="space-y-0.5">
            {Object.entries(postgresParams).map(([key, value]) => (
              <div key={key} className="flex items-center gap-2 text-xs">
                <span className="text-theme-text-secondary font-mono shrink-0">{key}</span>
                <span className="text-theme-text-tertiary">=</span>
                <span className="text-theme-text-primary font-mono break-all">{value}</span>
              </div>
            ))}
          </div>
        </Section>
      )}

      <ConditionsSection conditions={conditions} />
    </>
  )
}
