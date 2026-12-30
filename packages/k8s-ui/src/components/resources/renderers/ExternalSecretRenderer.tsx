import { KeyRound, RefreshCw, CloudCog } from 'lucide-react'
import type { ResourceRef } from '../../../types'
import { Section, PropertyList, Property, ConditionsSection, AlertBanner, ResourceLink, useOperationalIssuesShown } from '../../ui/drawer-components'
import { TimeValue } from '../../ui/ScheduleValue'
import { SyncRequestedProperty } from './SyncRequestedProperty'
import {
  getExternalSecretStatus,
  getExternalSecretStore,
  getExternalSecretRefreshInterval,
  getExternalSecretTargetName,
  getExternalSecretTargetCreationPolicy,
  getExternalSecretTargetDeletionPolicy,
  getExternalSecretDataMappings,
  getExternalSecretDataFromSources,
  getExternalSecretSyncNoEffectReason,
} from '../resource-utils-eso'

interface ExternalSecretRendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
}

export function ExternalSecretRenderer({ data, onNavigate }: ExternalSecretRendererProps) {
  const status = data.status || {}
  const conditions = status.conditions || []

  const esStatus = getExternalSecretStatus(data)
  const store = getExternalSecretStore(data)
  const dataMappings = getExternalSecretDataMappings(data)
  const dataFromSources = getExternalSecretDataFromSources(data)
  const refreshPolicy = data.spec?.refreshPolicy
  const targetTemplate = data.spec?.target?.template

  const overrideLink = (ref: typeof store) => (
    <ResourceLink name={ref.name} kind={ref.kind} group="external-secrets.io" label={`${ref.kind}/${ref.name}`}
      namespace={ref.kind === 'ClusterSecretStore' ? '' : data.metadata?.namespace} onNavigate={onNavigate} />
  )

  // Problem detection
  const readyCond = conditions.find((c: any) => c.type === 'Ready')
  const isNotReady = readyCond?.status === 'False'
  const operationalIssuesShown = useOperationalIssuesShown()

  return (
    <>
      {/* Alert if not synced */}
      {isNotReady && !operationalIssuesShown && (
        <AlertBanner
          variant="error"
          title="ExternalSecret Not Synced"
          message={readyCond?.message || 'The ExternalSecret is not in a synced state.'}
        />
      )}

      {/* Status section */}
      <Section title="Sync Status" icon={RefreshCw} defaultExpanded>
        <PropertyList>
          <Property label="Reported Status" value={esStatus.text} />
          <Property label="Last Sync" value={<TimeValue timestamp={data.status?.refreshTime} />} />
          <SyncRequestedProperty resource={data} noEffectReason={getExternalSecretSyncNoEffectReason(data)} />
          {refreshPolicy && refreshPolicy !== 'Periodic'
            ? <Property label="Refresh Policy" value={refreshPolicy} />
            : <Property label="Refresh Interval" value={getExternalSecretRefreshInterval(data)} />}
          {data.spec?.target?.immutable === true && <Property label="Immutable" value="Yes" />}
          <Property label="Target Secret" value={(() => {
            const targetName = getExternalSecretTargetName(data)
            if (targetName && targetName !== '-') {
              return (
                <ResourceLink
                  name={targetName}
                  kind="secrets"
                  namespace={data.metadata?.namespace || ''}
                  onNavigate={onNavigate}
                />
              )
            }
            return targetName
          })()} />
          {status.syncedResourceVersion && (
            <Property label="Synced Version" value={status.syncedResourceVersion} />
          )}
          {status.binding?.name && (
            <Property label="Binding" value={status.binding.name} />
          )}
        </PropertyList>
      </Section>

      {/* Store Reference */}
      <Section title="Store Reference" icon={CloudCog} defaultExpanded>
        <PropertyList>
          <Property label="Store Name" value={(() => {
            if (store.name && store.name !== '-') {
              const storeKindSingular = store.kind || 'SecretStore'
              return (
                <ResourceLink
                  name={store.name}
                  kind={storeKindSingular}
                  namespace={storeKindSingular === 'ClusterSecretStore' ? '' : (data.metadata?.namespace || '')}
                  onNavigate={onNavigate}
                />
              )
            }
            return store.name
          })()} />
          <Property label="Store Kind" value={store.kind} />
        </PropertyList>
      </Section>

      {/* Secret Mappings - data[] */}
      {dataMappings.length > 0 && (
        <Section title={`Secret Mappings (${dataMappings.length})`} icon={KeyRound} defaultExpanded>
          <div className="overflow-x-auto">
            <table className="w-full text-sm">
              <thead>
                <tr className="text-theme-text-secondary text-left text-xs uppercase tracking-wider">
                  <th className="pb-2 pr-3 font-medium">Secret Key</th>
                  <th className="pb-2 pr-3 font-medium">Remote Key</th>
                  <th className="pb-2 font-medium">Property</th>
                </tr>
              </thead>
              <tbody>
                {dataMappings.map((mapping, i) => (
                  <tr key={i} className="border-t border-theme-border/50">
                    <td className="py-1.5 pr-3 text-theme-text-primary font-mono text-xs">{mapping.secretKey || '-'}</td>
                    <td className="py-1.5 pr-3 text-theme-text-secondary font-mono text-xs break-all">
                      {mapping.remoteKey || '-'}
                      {mapping.store && <div className="text-theme-text-tertiary">{overrideLink(mapping.store)}</div>}
                    </td>
                    <td className="py-1.5 text-theme-text-secondary text-xs">
                      {mapping.remoteProperty || '-'}
                      {mapping.remoteVersion && (
                        <span className="ml-1 text-theme-text-tertiary">v{mapping.remoteVersion}</span>
                      )}
                    </td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </Section>
      )}

      {/* DataFrom sources */}
      {dataFromSources.length > 0 && (
        <Section title={`Data Sources (${dataFromSources.length})`} defaultExpanded>
          <div className="space-y-1">
            {dataFromSources.map((source, i) => (
              <div key={i} className="card-inner">
                <div className="flex flex-wrap items-center gap-2 text-sm">
                  <span className="badge-sm bg-theme-hover text-theme-text-secondary">
                    {source.type}
                  </span>
                  {source.store && <span className="text-xs text-theme-text-secondary break-all">{overrideLink(source.store)}</span>}
                  {source.details && (
                    <span className="text-theme-text-tertiary text-xs font-mono break-all">{source.details}</span>
                  )}
                </div>
              </div>
            ))}
          </div>
        </Section>
      )}

      {/* Target Configuration */}
      <Section title="Target Configuration" defaultExpanded={false}>
        <PropertyList>
          <Property label="Target Name" value={getExternalSecretTargetName(data)} />
          <Property label="Creation Policy" value={getExternalSecretTargetCreationPolicy(data)} />
          <Property label="Deletion Policy" value={getExternalSecretTargetDeletionPolicy(data)} />
          {targetTemplate?.type && (
            <Property label="Template Type" value={targetTemplate.type} />
          )}
          {targetTemplate?.engineVersion && (
            <Property label="Engine Version" value={targetTemplate.engineVersion} />
          )}
          {targetTemplate?.metadata?.labels && (
            <Property label="Template Labels" value={Object.entries(targetTemplate.metadata.labels).map(([k, v]) => `${k}=${v}`).join(', ')} />
          )}
          {targetTemplate?.metadata?.annotations && (
            <Property label="Template Annotations" value={Object.entries(targetTemplate.metadata.annotations).map(([k, v]) => `${k}=${v}`).join(', ')} />
          )}
        </PropertyList>
      </Section>

      <ConditionsSection conditions={conditions} />
    </>
  )
}
