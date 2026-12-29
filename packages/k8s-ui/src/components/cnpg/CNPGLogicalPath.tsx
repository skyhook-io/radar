import type { ReactNode } from 'react'
import { ArrowRight } from 'lucide-react'
import { CNPG_GROUP } from '../resources/resource-utils-cnpg'
import { type Fact } from '../facts'
import { cnpgLogicalLocation, type CNPGLogicalPath } from './logicalReplication'
import { type NavigateToRef, RefLink } from '../ui/RefLink'
import { Tooltip } from '../ui/Tooltip'
import { toneTextClass } from '../ui/status-tone'
import { FactGrid, FactRow, FactSource, FactValue } from '../facts'

// A hop after the first carries its arrow, so a wrapped line never ends on an
// arrow pointing at nothing.
function Hop({ label, children, from }: { label: string; children: ReactNode; from?: boolean }) {
  return (
    <div className="flex min-w-0 items-start gap-2">
      {from && <ArrowRight className="mt-4 h-3.5 w-3.5 shrink-0 text-theme-text-tertiary" />}
      <div className="min-w-0">
        <div className="text-[11px] uppercase tracking-wide text-theme-text-tertiary">{label}</div>
        <div className="min-w-0 break-words text-sm">{children}</div>
      </div>
    </div>
  )
}

/**
 * One Subscription's path to its publisher: publication, the slot the
 * publisher keeps for it, and whether that slot survives a publisher
 * failover. `slot` is the host's reading of the publisher primary; absent
 * means it was not read.
 */
export function CNPGLogicalPathView({
  path,
  slot,
  onNavigate,
  compact,
  notice,
}: {
  path: CNPGLogicalPath
  slot?: Fact
  onNavigate?: NavigateToRef
  compact?: boolean
  /** The host's word on the slot reading, e.g. that its latest refresh failed. */
  notice?: ReactNode
}) {
  const s = path.subscription
  const pub = path.publication
  const publisher = path.publisher
  const slotFact: Fact = slot ?? { text: path.slot.name ? `Slot ${path.slot.name}: not read` : path.slot.reason ?? 'No slot', tone: 'unknown' }
  const chain = (
    <div className="flex flex-wrap items-start gap-x-2 gap-y-1">
      <Hop label="Subscription">
        <RefLink refTo={{ kind: 'Subscription', group: CNPG_GROUP, namespace: s.namespace, name: s.name }} onNavigate={onNavigate} mono>
          {s.sqlName ?? s.name}
        </RefLink>
        <span className="text-xs text-theme-text-tertiary"> on {cnpgLogicalLocation(s.cluster ?? 'an unknown cluster', s.dbname)}</span>
      </Hop>
      <Hop label="Publication" from>
        {pub.object ? (
          <RefLink refTo={{ kind: 'Publication', group: CNPG_GROUP, namespace: pub.object.namespace, name: pub.object.name }} onNavigate={onNavigate} mono>
            {pub.name}
          </RefLink>
        ) : pub.name ? (
          <span className="font-mono">{pub.name}</span>
        ) : (
          <span className="text-theme-text-tertiary">name unknown</span>
        )}
        <span className="text-xs text-theme-text-tertiary">
          {' '}
          on{' '}
          {publisher.kind === 'cluster' ? (
            <RefLink refTo={{ kind: 'Cluster', group: CNPG_GROUP, namespace: publisher.namespace, name: publisher.name }} onNavigate={onNavigate}>
              {publisher.namespace === s.namespace && publisher.name === s.cluster ? 'the same cluster' : `${publisher.namespace}/${publisher.name}`}
            </RefLink>
          ) : (
            <span>{path.externalCluster.host ?? (path.externalCluster.name ? `external cluster ${path.externalCluster.name}` : 'an unnamed external cluster')}</span>
          )}
          {pub.dbname ? `/${pub.dbname}` : ' · database unknown'}
        </span>
      </Hop>
      <Hop label="Slot on the publisher" from>
        <FactValue fact={slotFact} />
      </Hop>
    </div>
  )
  if (compact) {
    return (
      <div className="space-y-1">
        {notice}
        {chain}
        <div className={`text-xs ${toneTextClass(path.failover.tone)}`}>Failover: {path.failover.text}</div>
      </div>
    )
  }
  return (
    <div className="space-y-3">
      {notice}
      {chain}
      <FactGrid>
        <FactRow label="Publisher">
          {publisher.kind === 'cluster' ? (
            <span>
              {publisher.namespace}/{publisher.name} <span className="text-xs text-theme-text-tertiary">via {publisher.via}</span>
            </span>
          ) : (
            <span className="text-theme-text-secondary">Outside Radar's view: {publisher.reason}</span>
          )}
          <div className="mt-0.5 text-[11.5px] text-theme-text-tertiary">
            {path.externalCluster.name && path.externalCluster.declared ? (
              <Tooltip content={`Subscriber spec.externalClusters[${path.externalCluster.name}].connectionParameters.host`}>
                <span>From external cluster {path.externalCluster.name}</span>
              </Tooltip>
            ) : path.externalCluster.name ? (
              <Tooltip
                content={
                  path.externalCluster.subscriberVisible
                    ? `From the Subscription's spec.externalClusterName; not found in subscriber's spec.externalClusters`
                    : `From the Subscription's spec.externalClusterName; subscriber Cluster is not visible so this reference could not be checked`
                }
              >
                <span>Subscription references {path.externalCluster.name}</span>
              </Tooltip>
            ) : (
              <Tooltip content="Subscription spec.externalClusterName is not set">
                <span>The Subscription does not name an external cluster</span>
              </Tooltip>
            )}
          </div>
        </FactRow>
        <FactRow label="Publication object">
          {pub.object ? (
            <span className={pub.object.applied === false ? toneTextClass('degraded') : undefined}>
              {pub.object.applied === true ? 'Applied' : pub.object.applied === false ? 'Not applied' : 'Pending'}
            </span>
          ) : (
            <span className="text-theme-text-tertiary">
              {publisher.kind !== 'cluster'
                ? 'Unknown'
                : pub.unavailable
                  ? `Unknown: ${pub.unavailable} in ${publisher.namespace}`
                  : 'No Publication object declares it: it may exist in SQL only'}
            </span>
          )}
        </FactRow>
        <FactRow label="Slot">
          <FactValue fact={slotFact} />
          {slotFact.detail ? (
            <div>
              <Tooltip content={slotFact.detail}>
                <FactSource fact={slotFact} />
              </Tooltip>
            </div>
          ) : (
            <FactSource fact={slotFact} />
          )}
        </FactRow>
        <FactRow label="Survives failover">
          <FactValue fact={path.failover} />
          {path.failover.detail ? (
            <div>
              <Tooltip content={path.failover.detail}>
                <FactSource fact={path.failover} />
              </Tooltip>
            </div>
          ) : (
            <FactSource fact={path.failover} />
          )}
        </FactRow>
        <FactRow label="Subscription status">
          {s.applied === false ? (
            <span className={toneTextClass('degraded')}>Not applied{s.message ? `: ${s.message}` : ''}</span>
          ) : s.applied === true ? (
            'Applied'
          ) : (
            <span className="text-theme-text-tertiary">Pending</span>
          )}
          <div className="mt-0.5 text-[11.5px] text-theme-text-tertiary">
            <Tooltip content="CloudNativePG's default exporter does not query pg_stat_subscription">
              <span>Apply errors and replication lag are not reported</span>
            </Tooltip>
          </div>
        </FactRow>
      </FactGrid>
    </div>
  )
}
