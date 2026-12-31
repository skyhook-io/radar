import { useEffect, useState } from 'react'
import { ArrowRight, Rocket } from 'lucide-react'
import { ActionConfirmDialog, Badge, Tooltip } from '@skyhook-io/k8s-ui'
import {
  useKargoCapabilities,
  useKargoPromote,
  useKargoRefresh,
  type KargoCapabilitiesResponse,
  type KargoFreightRefView,
  type KargoLagView,
  type KargoStageCapability,
  type KargoStageView,
} from '../../api/kargo'
import { actionDialogResult, actionErrorCode, capabilityReason } from '../../api/actions'
import { isRadarFeatureUnsupported } from '../../api/radarFeatures'
import { useOwnerGrantHint } from '../resources/pauseAction'
import { useToast } from '../ui/Toast'
import { freightLabel } from './presentation'

const BUTTON =
  'btn-secondary inline-flex shrink-0 items-center gap-1.5 whitespace-nowrap px-2.5 py-1 text-xs font-medium disabled:cursor-not-allowed disabled:opacity-50'

export const KARGO_PERMISSION_UNKNOWN = "Couldn't check your permissions. You can still try."

/** The version Promote is about: the one that can go now while the newest is held back, else the newest. */
const promoteTarget = (lag: KargoLagView) => lag.ready ?? lag.newest

/**
 * The capability entry that offers promoting the lag's waiting version, or
 * undefined. The server decides what is promotable (`waiting[].promotable`);
 * the button shows only when that answer is about the version the project read
 * names, so two reads at different moments never offer a version the
 * drawer doesn't name.
 */
export function promoteOffer(caps: KargoCapabilitiesResponse | undefined, stage: string, lag: KargoLagView): KargoStageCapability | undefined {
  const freight = promoteTarget(lag)?.name
  if (!caps || !freight) return undefined
  const entry = caps.stages.find((s) => s.name === stage)
  const waiting = entry?.facts.waiting.find((w) => w.origin === lag.origin && w.freight === freight)
  return waiting?.promotable ? entry : undefined
}

/** Answers that leave the promoting to a person: the drawer says the version can go now, or doesn't know why it hasn't. */
const PROMOTABLE_REASONS = new Set(['autoPromotionOff', 'lastPromotionFailed'])
const PROMOTABLE_CAUSES = new Set(['notPromotedYet', 'matchUpstream'])

/**
 * Why a version the drawer calls ready has no working Promote, so the button
 * can say it. Undefined when the version isn't ready, which the drawer
 * explains itself, or when nothing is known yet.
 */
export function promoteBlocked(caps: KargoCapabilitiesResponse | undefined, error: unknown, stage: string, lag: KargoLagView): string | undefined {
  const target = promoteTarget(lag)
  const ready = target && (lag.ready || PROMOTABLE_REASONS.has(lag.reason) || PROMOTABLE_CAUSES.has(lag.cause ?? ''))
  if (!ready) return undefined
  if (!caps) {
    if (!error || isRadarFeatureUnsupported(error)) return undefined
    return `Radar couldn’t check whether this can be promoted. ${error instanceof Error ? error.message : ''}`.trim()
  }
  const entry = caps.stages.find((s) => s.name === stage)
  const waiting = entry?.facts.waiting.find((w) => w.origin === lag.origin && w.freight === target.name)
  if (!entry || !waiting || waiting.promotable) return undefined
  return capabilityReason(entry.actions.promote) ?? 'Radar can’t promote this version. Promote it in Kargo.'
}

/**
 * Whether the versions the drawer shows (the project read) and the capability
 * facts the confirmation sends describe the same holdings. The confirmation
 * shows the first and binds the second, so it opens only when they agree.
 */
export function holdingsAgree(stage: KargoStageView, entry: KargoStageCapability): boolean {
  const shown = stage.current.map((f) => f.name).sort()
  const bound = [...entry.facts.current].sort()
  return shown.length === bound.length && shown.every((name, i) => name === bound[i])
}

/**
 * Who auto-promotion pauses for. Kargo holds auto-promotion per origin
 * (Warehouse), so a stage fed by several names the one this version is from.
 */
export function pauseScope(stage: KargoStageView, origin: string): string {
  const origins = new Set([...stage.current.map((f) => f.origin), ...stage.whyNotHere.map((l) => l.origin)])
  return origins.size > 1 ? `auto-promotion of versions from ${origin}` : 'auto-promotion'
}

/** What the confirmation showed, frozen when it opened. */
interface Reviewed {
  entry: KargoStageCapability
  next: KargoFreightRefView
  current?: KargoFreightRefView
  apps: NonNullable<KargoStageView['argoCDApps']>
}

const sameReview = (a: KargoStageCapability, b: KargoStageCapability) => a.uid === b.uid && JSON.stringify(a.facts) === JSON.stringify(b.facts)

/**
 * "Promote <version>" for one origin of a stage: creates a Kargo Promotion
 * of the version the drawer says is waiting, as the caller. Shown only when
 * the server says that version can go to the stage now; disabled with the
 * reason when the caller's account may not promote there.
 */
export function KargoPromote({ project, stage, lag, onOpenPromotion }: {
  project: string
  stage: KargoStageView
  lag: KargoLagView
  onOpenPromotion?: (promotion: string) => void
}) {
  const caps = useKargoCapabilities(project)
  const refresh = useKargoRefresh()
  const [reviewed, setReviewed] = useState<Reviewed | null>(null)
  const mutation = useKargoPromote(project, reviewed?.entry.context ?? caps.data?.context)
  const { showSuccess } = useToast()
  const ownerHint = useOwnerGrantHint('kargo', 'Kargo', 'promote on the stage and create on promotions')
  const entry = promoteOffer(caps.data, stage.name, lag)
  const agree = !!entry && holdingsAgree(stage, entry)
  // The project and the capability answer were read at different moments: read
  // both again rather than confirm one while showing the other.
  const mismatchKey = entry && !agree ? `${entry.uid}:${entry.facts.current.join(',')}:${stage.current.map((f) => f.name).join(',')}` : ''
  useEffect(() => {
    if (mismatchKey) refresh()
  }, [mismatchKey, refresh])
  const scope = pauseScope(stage, lag.origin)
  const target = promoteTarget(lag)
  const blocked = promoteBlocked(caps.data, caps.error, stage.name, lag)
  // An open confirmation stays up through a refetch that no longer offers it.
  if ((!entry || !target) && !reviewed && !blocked) return null

  const fresh: Reviewed | undefined = entry && agree && target
    ? { entry, next: target, current: stage.current.find((f) => f.origin === lag.origin), apps: stage.argoCDApps ?? [] }
    : undefined

  const button = blocked && target ? (
    <Tooltip content={blocked} position="bottom">
      <span className="inline-flex">
        <button type="button" className={BUTTON} disabled>
          <Rocket className="h-3.5 w-3.5" aria-hidden />
          Promote {freightLabel(target)}
        </button>
      </span>
    </Tooltip>
  ) : entry && target && (() => {
    const cap = entry.actions.promote
    const reason = !agree
      ? `${stage.name} changed while Radar was reading it. Radar is reading it again.`
      : cap.permission === 'unknown' ? KARGO_PERMISSION_UNKNOWN
        : cap.permission === 'denied' && ownerHint ? `${capabilityReason(cap)} ${ownerHint}`
          : capabilityReason(cap)
    const control = (
      <button
        type="button"
        className={BUTTON}
        disabled={!cap.allowed || !fresh}
        onClick={() => {
          if (!fresh) return
          mutation.reset()
          setReviewed(fresh)
        }}
      >
        <Rocket className="h-3.5 w-3.5" aria-hidden />
        Promote {freightLabel(target)}
      </button>
    )
    return reason ? <Tooltip content={reason} position="bottom"><span className="inline-flex">{control}</span></Tooltip> : control
  })()

  const error = mutation.outcomeError ?? mutation.error
  const changed = actionErrorCode(error) === 'changed'
  const reviewAgain = changed && reviewed && fresh && !sameReview(fresh.entry, reviewed.entry) ? fresh : undefined
  const rereading = !!fresh || (!!entry && !agree) || caps.isFetching

  return (
    <>
      {button}
      {reviewed && (
        <PromoteDialog
          project={project}
          stage={stage.name}
          scope={scope}
          reviewed={reviewed}
          isLoading={mutation.isPending}
          error={error}
          changedReason={!changed ? undefined : reviewAgain
            ? `Review ${stage.name} as it is now, then promote again.`
            : rereading
              ? `Radar is reading ${stage.name} again. Its current state shows here when it's ready.`
              : `Nothing can be promoted to ${stage.name} right now. Close this and check the stage.`}
          onReviewAgain={reviewAgain ? () => {
            mutation.reset()
            setReviewed(reviewAgain)
          } : undefined}
          onClose={() => setReviewed(null)}
          onConfirm={() =>
            mutation.mutate(
              {
                stage: stage.name,
                request: { reviewedContext: reviewed.entry.context, uid: reviewed.entry.uid, facts: reviewed.entry.facts, params: { freight: reviewed.next.name } },
              },
              {
                onSuccess: (res) => {
                  setReviewed(null)
                  showSuccess(
                    res.autoPromotionPaused
                      ? `Promotion started for ${stage.name}. Once it runs, ${scope} stays paused for ${stage.name} until someone resumes it.`
                      : `Promotion started for ${stage.name}`,
                    undefined,
                    onOpenPromotion ? { label: 'Open', onClick: () => onOpenPromotion(res.promotion) } : undefined,
                  )
                },
              },
            )
          }
        />
      )}
    </>
  )
}

export function PromoteDialog({ project, stage, scope, reviewed, isLoading, error, changedReason, onReviewAgain, onClose, onConfirm }: {
  project: string
  stage: string
  /** Who auto-promotion pauses for: "auto-promotion", or one origin's versions. */
  scope: string
  reviewed: Reviewed
  isLoading: boolean
  error: Error | null
  /** Set after a "changed" refusal: Promote stays off until the user reviews the stage again. */
  changedReason?: string
  /** Swaps in the stage as it is now, once Radar has read it again. */
  onReviewAgain?: () => void
  onClose: () => void
  onConfirm: () => void
}) {
  const label = freightLabel(reviewed.next)
  const cap = reviewed.entry.actions.promote
  return (
    <ActionConfirmDialog
      open
      onClose={onClose}
      onConfirm={onConfirm}
      onBack={onReviewAgain}
      backLabel="Review current state"
      title={`Promote ${label} to ${stage}`}
      subject={{ kind: 'Stage', namespace: project, name: stage }}
      context={reviewed.entry.context}
      effect={`Kargo runs ${stage}'s promotion steps to move it to ${label}.`}
      notes={[`If auto-promotion is on for ${stage} and this isn't the version it would pick, Kargo pauses ${scope} for ${stage}.`]}
      writes={[{ summary: `create Promotion in namespace ${project}`, detail: `spec.stage: ${stage}\nspec.freight: ${reviewed.next.name}` }]}
      confirmLabel="Promote"
      isLoading={isLoading}
      result={actionDialogResult(error, { error: 'Nothing was promoted', unknown: 'A promotion request to this project may have gone through' })}
      disabledReason={changedReason ?? (cap.allowed ? undefined : capabilityReason(cap))}
    >
      <div className="space-y-3">
        <div className="grid grid-cols-[minmax(0,1fr)_auto_minmax(0,1fr)] items-start gap-2">
          <VersionColumn heading="Now" freight={reviewed.current} />
          <ArrowRight className="mt-6 h-4 w-4 text-theme-text-tertiary" aria-hidden />
          <VersionColumn heading="After" freight={reviewed.next} />
        </div>
        {reviewed.apps.length > 0 && (
          <div className="text-xs text-theme-text-secondary">
            <div className="mb-0.5 text-theme-text-tertiary">Argo CD apps {stage}'s last promotion updated</div>
            <ul className="space-y-0.5">
              {reviewed.apps.map((app) => <li key={`${app.namespace}/${app.name}`} className="font-mono">{app.namespace}/{app.name}</li>)}
            </ul>
          </div>
        )}
      </div>
    </ActionConfirmDialog>
  )
}

function VersionColumn({ heading, freight }: { heading: string; freight?: KargoFreightRefView }) {
  return (
    <div className="min-w-0 rounded-lg border border-theme-border bg-theme-base/40 p-2">
      <div className="text-xs text-theme-text-tertiary">{heading}</div>
      {freight ? (
        <>
          <div className="truncate text-sm font-medium text-theme-text-primary">{freightLabel(freight)}</div>
          <div className="mt-1 flex flex-wrap gap-1">
            {freight.versions.length === 0
              ? <span className="text-xs text-theme-text-tertiary">No versions recorded</span>
              : freight.versions.map((v) => <Badge key={v} tone="structural" size="sm">{v}</Badge>)}
          </div>
        </>
      ) : (
        <div className="text-sm text-theme-text-tertiary">No version yet</div>
      )}
    </div>
  )
}
