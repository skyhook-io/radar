import { useNow } from '../../../hooks/useNow'
import { Property } from '../../ui/drawer-components'
import { TimeValue } from '../../ui/ScheduleValue'
import { getPendingSyncRequest } from '../resource-utils-eso'

const EXPECTED_WITHIN_MS = 60_000

/** An External Secrets sync request that no sync has answered yet. Renders
 *  nothing once one has, because Last Sync then says so. */
export function SyncRequestedProperty({ resource, noEffectReason }: { resource: any; noEffectReason?: string | null }) {
  const pending = getPendingSyncRequest(resource)
  const now = useNow(pending !== null, 5000)
  if (!pending) return null

  // While syncs fail, the status shows no new attempt and the operator's error is
  // already on the page, so only a silent object suggests it isn't being run.
  const failing = (resource.status?.conditions ?? []).some((c: any) => c.type === 'Ready' && c.status === 'False')
  const overdue = !failing && now - pending.requestedAt > EXPECTED_WITHIN_MS
  const outcome = noEffectReason ? 'has no effect' : overdue ? 'not completed' : 'not completed yet'
  const detail = noEffectReason ?? (overdue ? 'The operator may be stopped or may not manage this object.' : null)

  return (
    <Property
      label="Sync Requested"
      value={(
        <span>
          <TimeValue timestamp={new Date(pending.requestedAt).toISOString()} />, {outcome}
          {detail && <span className="mt-0.5 block text-xs text-theme-text-secondary">{detail}</span>}
        </span>
      )}
    />
  )
}
