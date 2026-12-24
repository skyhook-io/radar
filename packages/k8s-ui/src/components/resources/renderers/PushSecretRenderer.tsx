import { useState } from 'react'
import { CloudUpload, KeyRound, RefreshCw } from 'lucide-react'
import { Section, PropertyList, Property, ConditionsSection, AlertBanner, LabelSelectorDisplay, ResourceLink, useOperationalIssuesShown } from '../../ui/drawer-components'
import { TimeValue } from '../../ui/ScheduleValue'
import { pluralize } from '../../../utils/pluralize'
import { SyncRequestedProperty } from './SyncRequestedProperty'
import {
  getExternalSecretRefreshInterval,
  getPushSecretBulkRules,
  getPushSecretMappings,
  getPushSecretRecordedKeys,
  getPushSecretSource,
  getPushSecretStatus,
  getPushSecretStores,
  getPushSecretTemplate,
  isPushedOnce,
  type PushSecretStoreRef,
} from '../resource-utils-eso'

const KEY_FOLD_LIMIT = 50

type Navigate = (ref: { kind: string; namespace: string; name: string; group?: string }) => void

function StoreRef({ store, namespace, onNavigate }: { store: PushSecretStoreRef; namespace: string; onNavigate?: Navigate }) {
  if (store.name) {
    return (
      <span>
        <ResourceLink name={store.name} kind={store.kind} group="external-secrets.io" namespace={store.kind === 'ClusterSecretStore' ? '' : namespace} onNavigate={onNavigate} />
        <span className="ml-1.5 text-xs text-theme-text-tertiary">{store.kind}</span>
      </span>
    )
  }
  return (
    <span className="flex flex-wrap items-center gap-1.5">
      <span className="text-theme-text-secondary">Every {store.kind} with</span>
      <LabelSelectorDisplay selector={store.selector} emptyText="any labels" inline />
    </span>
  )
}

function RecordedKeys({ store, keys }: { store: string; keys: string[] }) {
  const [showAll, setShowAll] = useState(false)
  const folded = !showAll && keys.length > KEY_FOLD_LIMIT
  return (
    <div className="card-inner">
      <div className="mb-1 text-xs text-theme-text-secondary">{store}</div>
      <ul className="space-y-0.5 font-mono text-xs text-theme-text-primary">
        {(folded ? keys.slice(0, KEY_FOLD_LIMIT) : keys).map(key => <li key={key} className="break-all">{key}</li>)}
      </ul>
      {folded && (
        <button
          type="button"
          onClick={() => setShowAll(true)}
          className="mt-1.5 rounded border border-theme-border px-2 py-0.5 text-xs text-theme-text-secondary transition-colors hover:bg-theme-elevated hover:text-theme-text-primary"
        >
          Show all {keys.length}
        </button>
      )}
    </div>
  )
}

export function PushSecretRenderer({ data, onNavigate }: { data: any; onNavigate?: Navigate }) {
  const namespace = data.metadata?.namespace || ''
  const conditions = data.status?.conditions || []
  const readyCond = conditions.find((c: any) => c.type === 'Ready')
  const operationalIssuesShown = useOperationalIssuesShown()

  const source = getPushSecretSource(data)
  const stores = getPushSecretStores(data)
  const mappings = getPushSecretMappings(data)
  const bulkRules = getPushSecretBulkRules(data)
  const recorded = getPushSecretRecordedKeys(data)
  const template = getPushSecretTemplate(data)
  const sourceDeleted = readyCond?.reason === 'SourceDeleted'
  const failed = readyCond?.status === 'False' && !sourceDeleted
  const keepsExisting = data.spec?.updatePolicy === 'IfNotExists'
  const whenSourceIsGone = source?.type === 'secret'
    ? isPushedOnce(data)
      ? ' Once the source Secret is gone, operator 2.4.1 or newer also asks for removal at the next requested sync or change to this PushSecret.'
      : ' Operator 2.4.1 or newer also asks for removal when the source Secret is gone.'
    : source?.type === 'selector' ? ' If no Secret matches the labels at the next sync, the entries stay, and deleting this PushSecret no longer removes them.' : ''

  return (
    <>
      {readyCond?.status === 'False' && !operationalIssuesShown && (
        <AlertBanner
          variant={sourceDeleted ? 'warning' : 'error'}
          title={sourceDeleted ? 'Source Secret Deleted' : 'PushSecret Not Synced'}
          message={readyCond.message || 'The PushSecret is not in a synced state.'}
        />
      )}

      <Section title="Sync Status" icon={RefreshCw} defaultExpanded>
        <PropertyList>
          <Property label="Status" value={(
            <span>
              {getPushSecretStatus(data).text}
              {failed && <span className="mt-0.5 block text-xs text-theme-text-secondary">The full error is in the operator's log.</span>}
            </span>
          )} />
          <Property label="Last Sync" value={<TimeValue timestamp={data.status?.refreshTime} />} />
          {/* The operator has acted on the request by then, without recording a sync. */}
          {!sourceDeleted && <SyncRequestedProperty resource={data} />}
          <Property label="Refresh Interval" value={(
            <span>
              {getExternalSecretRefreshInterval(data)}
              {isPushedOnce(data) && (
                <span className="mt-0.5 block text-xs text-theme-text-secondary">
                  Pushes once. After a successful push, the operator runs it again only when this PushSecret changes or a sync is requested.
                </span>
              )}
            </span>
          )} />
        </PropertyList>
      </Section>

      <Section title="Source and Destination" icon={CloudUpload} defaultExpanded>
        <PropertyList>
          {source?.type === 'secret' && (
            <Property label="Source Secret" value={<ResourceLink name={source.name} kind="secrets" group="" namespace={namespace} onNavigate={onNavigate} />} />
          )}
          {source?.type === 'selector' && (
            <Property label="Source Secrets" value={<LabelSelectorDisplay selector={source.selector} emptyText="Every Secret in this namespace" />} />
          )}
          {source?.type === 'generator' && (
            <Property label="Source" value={`Generator ${source.kind}/${source.name}`} />
          )}
          <Property label={stores.length === 1 ? 'Store' : 'Stores'} value={(
            <div className="space-y-1">
              {stores.length === 0 && '-'}
              {stores.map((store, i) => <div key={i}><StoreRef store={store} namespace={namespace} onNavigate={onNavigate} /></div>)}
            </div>
          )} />
          <Property label="Update Policy" value={keepsExisting
            ? "IfNotExists: writes an entry only if the provider doesn't have it yet. Later changes to the source don't update it."
            : "Replace: overwrites entries that already exist in the provider. Some providers refuse entries that the operator didn't create."} />
          <Property label="Deletion Policy" value={data.spec?.deletionPolicy === 'Delete'
            ? `Delete: the operator asks the provider to remove recorded entries, even ones older than this PushSecret, when this PushSecret is deleted or no longer produces them; some providers keep entries the operator didn't create.${whenSourceIsGone}`
            : 'None: pushed entries stay in the provider when this PushSecret or its source is deleted'} />
        </PropertyList>
      </Section>

      {mappings.length > 0 && (
        <Section title={`Secret Mappings (${mappings.length})`} icon={KeyRound} defaultExpanded>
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
                {mappings.map((mapping, i) => (
                  <tr key={i} className="border-t border-theme-border/50">
                    <td className="py-1.5 pr-3 text-theme-text-primary text-xs">
                      {mapping.secretKey ? <span className="font-mono">{mapping.secretKey}</span> : 'All keys'}
                    </td>
                    <td className="py-1.5 pr-3 text-theme-text-secondary font-mono text-xs break-all">{mapping.remoteKey || '-'}</td>
                    <td className="py-1.5 text-theme-text-secondary text-xs">{mapping.property || '-'}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </Section>
      )}

      {bulkRules.length > 0 && (
        <Section title={`Bulk Rules (${bulkRules.length})`} defaultExpanded>
          <div className="space-y-1">
            {bulkRules.map((rule, i) => (
              <div key={i} className="card-inner">
                <PropertyList>
                  <Property label="Keys" value={rule.keyPattern ? <>Matching <span className="font-mono text-xs break-all">{rule.keyPattern}</span></> : 'All keys'} />
                  <Property label="Pushed As" value={rule.remoteKey ? <>One entry at <span className="font-mono text-xs break-all">{rule.remoteKey}</span></> : 'One entry per key'} />
                  {rule.store && <Property label="Store" value={<StoreRef store={rule.store} namespace={namespace} onNavigate={onNavigate} />} />}
                  {rule.rewrites > 0 && <Property label="Renaming" value={pluralize(rule.rewrites, 'rewrite rule')} />}
                </PropertyList>
              </div>
            ))}
          </div>
        </Section>
      )}

      {recorded.length > 0 && (
        <Section title="Recorded in Stores" defaultExpanded>
          <div className="mb-2 text-xs text-theme-text-secondary">
            Entries the operator tracks in each store{keepsExisting && ', including ones it found there and kept'}.
          </div>
          <div className="space-y-1">
            {recorded.map(({ store, keys }) => <RecordedKeys key={store} store={store} keys={keys} />)}
          </div>
        </Section>
      )}

      {template && (
        <Section title="Template" defaultExpanded>
          <PropertyList>
            <Property label="Keys" value={template.keys.join(', ')} />
            <Property label="Templates From" value={template.from.join(', ')} />
          </PropertyList>
        </Section>
      )}

      <ConditionsSection conditions={conditions} />
    </>
  )
}
