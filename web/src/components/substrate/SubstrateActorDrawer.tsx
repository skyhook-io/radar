import { useEffect, useRef } from 'react'
import { Camera, Maximize2, ScrollText, X } from 'lucide-react'
import { PaneLoader, ResourceDetailDrawer, Tooltip, objectActionClass } from '@skyhook-io/k8s-ui'
import { substrateErrorCode, useSubstrateActor, type SubstrateRef } from '../../api/substrateWorkspace'
import { RefreshFailedNotice } from '../workspace/layout'
import { definitiveFailure } from './readings'
import { useAnimatedUnmount } from '../../hooks/useAnimatedUnmount'
import { overlayExitMs } from '../../utils/animation'
import { InDrawerHost, useDrawerHost } from '../../context/DrawerHost'
import { actorRowResource } from './SubstrateActors'
import type { OpenSubject } from './SubstrateAttentionList'
import { ActorReadFailure } from './SubstrateActorPage'
import { SubstrateActorOverview } from './SubstrateActorOverview'
import { ActorStateBadge, Term } from './shared'

/**
 * An actor's drawer: the Overview of its page, with Open full view. Actors
 * are not Kubernetes objects, so they have this drawer rather than the
 * resource drawer, which Kubernetes objects opened from here still use.
 */
export function SubstrateActorDrawer({
  actor: openActor,
  onClose,
  onOpenFull,
  onOpenSubject,
}: {
  actor: SubstrateRef | null
  onClose: () => void
  onOpenFull: (actor: SubstrateRef, tab?: string) => void
  onOpenSubject: OpenSubject
}) {
  const presence = useAnimatedUnmount(!!openActor, overlayExitMs('drawer'))
  // The last one stays in the drawer while it slides out.
  const lastActorRef = useRef(openActor)
  if (openActor) lastActorRef.current = openActor
  const actor = openActor ?? lastActorRef.current
  const host = useDrawerHost()
  useEffect(() => {
    if (!openActor) return
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape' && !e.defaultPrevented) onClose()
    }
    document.addEventListener('keydown', onKey)
    return () => document.removeEventListener('keydown', onKey)
  }, [openActor, onClose])
  if (!presence.shouldRender || !actor) return null
  // The resource drawer's frame (position, width, resizing), with an actor's content, in the
  // column the resource drawer itself lives in.
  return (
    <InDrawerHost host={host}>
      <ResourceDetailDrawer resource={actorRowResource(actor)} isOpen={presence.isOpen} isLeaving={presence.isLeaving} onClose={onClose}
        headerHeight={host?.headerHeight} rightInset={host?.rightInset}>
        {() => <ActorDrawerBody key={`${actor.atespace}/${actor.name}`} actor={actor} onClose={onClose} onOpenFull={onOpenFull} onOpenSubject={onOpenSubject} />}
      </ResourceDetailDrawer>
    </InDrawerHost>
  )
}

function ActorDrawerBody({ actor, onClose, onOpenFull, onOpenSubject }: { actor: SubstrateRef; onClose: () => void; onOpenFull: (actor: SubstrateRef, tab?: string) => void; onOpenSubject: OpenSubject }) {
  const query = useSubstrateActor(actor)
  const detail = definitiveFailure(substrateErrorCode(query.error)) ? undefined : query.data
  return (
    <div role="dialog" aria-label={`Actor ${actor.name}`} className="flex h-full min-h-0 flex-col">
      <div className="flex shrink-0 items-start gap-3 border-b border-theme-border px-4 py-3">
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-2">
            {detail && <ActorStateBadge state={detail.actor.state} impact={detail.row.workerImpact} updateTime={detail.actor.updateTime} />}
          </div>
          <h2 className="mt-1 truncate font-mono text-base font-semibold text-theme-text-primary">{actor.name}</h2>
          <div className="text-xs text-theme-text-tertiary"><Term term="atespace">Atespace</Term>: <span className="font-mono">{actor.atespace}</span></div>
        </div>
        <Tooltip content="Close (Esc)" delay={150} position="bottom">
          <button type="button" aria-label="Close" onClick={onClose} className="rounded-lg p-1.5 text-theme-text-secondary hover:bg-theme-elevated hover:text-theme-text-primary">
            <X className="h-4 w-4" />
          </button>
        </Tooltip>
      </div>
      <div className="min-h-0 flex-1 overflow-y-auto px-4 py-4">
        <RefreshFailedNotice queries={[query]} className="mb-3" />
        {!detail && query.isLoading ? (
          <PaneLoader label={`Loading ${actor.name}…`} />
        ) : !detail ? (
          <ActorReadFailure actor={actor} error={query.error} onBack={onClose} backLabel="Close" />
        ) : (
          <SubstrateActorOverview detail={detail} framed={false} onOpenSubject={onOpenSubject}
            onShowLogs={() => onOpenFull(actor, 'logs')} onShowSnapshots={() => onOpenFull(actor, 'snapshots')} onShowEgress={() => onOpenFull(actor, 'egress')}
            actions={<div className="flex flex-wrap gap-2">
              <button type="button" className={objectActionClass('open')} onClick={() => onOpenFull(actor)}><Maximize2 className="h-3.5 w-3.5" />Open actor</button>
              <button type="button" className={objectActionClass('open')} onClick={() => onOpenFull(actor, 'snapshots')}><Camera className="h-3.5 w-3.5" />Snapshots</button>
              <button type="button" className={objectActionClass('open')} onClick={() => onOpenFull(actor, 'logs')}><ScrollText className="h-3.5 w-3.5" />Logs</button>
            </div>}
          />
        )}
      </div>
    </div>
  )
}
