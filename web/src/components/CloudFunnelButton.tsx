import { Suspense, useCallback, useEffect, useId, useRef, useState } from 'react'
import { useIsMutating, useMutation, useQueryClient } from '@tanstack/react-query'
import { Bell, Check, Cloud, Globe, History, Loader2, Sparkles, Users, X } from 'lucide-react'
import { Collapse, CollapseChevron } from '@skyhook-io/k8s-ui/components/ui/Collapse'
import { DialogPortal } from '@skyhook-io/k8s-ui/components/ui/DialogPortal'
import { prefersReducedMotion } from '@skyhook-io/k8s-ui/utils/animation'
import { Tooltip } from './ui/Tooltip'
import { ErrorBoundary } from './ui/ErrorBoundary'
import { lazyNamed } from '../utils/lazyNamed'
import {
  type CloudHintEntry,
  type CloudHintSubject,
  OPEN_CLOUD_FUNNEL_EVENT,
  readOpenRequest,
  withCloudHintEntry,
} from './cloudHints/cloudHints'
import { cloudResourceUrl } from './cloudHints/cloudLinks'
import {
  type Handoff,
  PRICING_URL,
  exitFor,
  handoffForBlocked,
  handoffForPrepareError,
  isHandoffOutcome,
  signupUrlFor as buildSignupUrl,
} from './cloudConnectHandoff'
import { CloudFreePlanLine } from './CloudFreePlanLine'
import { showApiError } from './ui/Toast'
import { useConnection } from '../context/ConnectionContext'
import {
  ApiError,
  cloudInstallActive,
  type CloudConnectSelf,
  type CloudInstallConnectedRadar,
  type CloudInstallBlocked,
  type CloudInstallStage,
  type CloudInstallStatus,
  prepareCloudInstall,
  useCapabilities,
  useCloudConnectInfo,
  useCloudConnectSelf,
  useCloudInstallDiscover,
  useCloudInstallStatus,
  useClusterInfo,
} from '../api/client'

const loadCloudConnectFlow = () => import('./CloudConnectFlow')
const loadSelfManagedStart = () => import('./SelfManagedStart')
const CloudConnectFlow = lazyNamed(loadCloudConnectFlow, 'CloudConnectFlow')
const SelfManagedStart = lazyNamed(loadSelfManagedStart, 'SelfManagedStart')
const preloadCloudModals = () => {
  void loadCloudConnectFlow().catch(() => {})
  void loadSelfManagedStart().catch(() => {})
}
const CLOUD_PANEL_FALLBACK = (
  <div className="flex min-h-[240px] items-center justify-center px-8 py-12">
    <Loader2 className="h-5 w-5 animate-spin text-theme-text-tertiary" aria-label="Loading" />
  </div>
)

// OSS → Cloud funnel: a quiet globe button in the top bar that opens a modal
// pitching Radar Cloud: Radar for you and your team, every cluster, around the
// clock. Alerts and hosted investigations lead because they are the two things
// the OSS binary cannot do at all. Two lanes (capabilities.cloudConnect): "driver" runs
// the in-product connect flow against this server; "wizard" links to the Hub's
// connect wizard.
//
// The only outbound call is the Hub's own copy, fetched when the dialog opens
// (never on a poll or a timer) and falling back per-field to the constants
// below. The request names the lane the footer renders and where this Radar
// runs, both closed enums. The links into the Hub carry utm_content naming
// the link that was clicked and, after an in-app attempt that did not connect,
// radar_outcome saying what happened; see cloudConnectHandoff.ts.
const FALLBACK_APP_URL = 'https://app.radarhq.io'

// Rendered until (or unless) the Hub states its own. Keeping the compiled-in
// copy as the fallback means an unreachable Hub, a self-hosted one, or an
// offline laptop all render exactly what Radar rendered before this fetch
// existed — the dialog never waits on the network and never shows a gap.
// Ordered by what matters most when deciding to connect a cluster: network
// posture, then reversibility, then attestation, then billing. Deliberately
// no data-locality claim — retention and alerts work because cluster data
// flows out through the relay, so the list describes the connection model
// instead. The SOC 2 line comes from the Hub's live list, which owns its
// wording; here it is only the offline fallback.
const DEFAULT_ASSURANCES = [
  'Secure outbound-only tunnel',
  'Disconnect and delete your data anytime',
  'SOC 2 Type II · SSO & SCIM on Enterprise',
  'Free tier, no card required',
]
// Other surfaces open this dialog through openCloudFunnel (see cloudHints).
export { openCloudFunnel } from './cloudHints/cloudHints'
const ABOUT_URL = 'https://radarhq.io/about'
const BENCHMARK_URL = 'https://radarhq.io/benchmark'
const SEEN_KEY = 'radar.cloudFunnel.seen'
const PREPARE_MUTATION_KEY = ['cloud-install-prepare']
// Unseen badge attention cue: noticeable finite burst shortly after mount, then
// occasional short reminders while unseen and visible. Ripple spans unmount on
// animationend so the compositor returns to idle between bursts.
const CLOUD_CUE_INITIAL_DELAY_MS = 350
const CLOUD_CUE_REMINDER_MS = 30_000
const CLOUD_CUE_INITIAL_MAX_MS = 4_200
const CLOUD_CUE_REMINDER_MAX_MS = 3_000

// localStorage access can throw (SecurityError) where storage is denied —
// sandboxed embeds, some privacy modes. This button mounts in the top bar
// outside the main error boundary, so an uncaught throw would take down the
// chrome; degrade to "not seen" / no-op persistence instead.
function readSeen(): boolean {
  if (typeof window === 'undefined') return false
  try {
    return window.localStorage.getItem(SEEN_KEY) === 'true'
  } catch {
    return false
  }
}

function markSeen() {
  try {
    window.localStorage.setItem(SEEN_KEY, 'true')
  } catch {
    // Storage denied — the ping dot reappears on next mount; harmless.
  }
}

export function CloudFunnelButton() {
  const [open, setOpen] = useState(false)
  const [seen, setSeen] = useState(readSeen)
  const [pulsePhase, setPulsePhase] = useState<'idle' | 'initial' | 'reminder'>('idle')
  const hasPlayedInitialRef = useRef(false)
  const pulseEndTimerRef = useRef<number | undefined>(undefined)
  const [inFlowView, setInFlowView] = useState(false)
  const [selfManaged, setSelfManaged] = useState(false)
  const [blocked, setBlocked] = useState<CloudInstallBlocked | null>(null)
  // The server flow this attempt was seen preparing, and the furthest check it
  // reached. A blocked preparation clears the flow before its request answers,
  // so a poll in between reads idle; the synthesized view resumes at this
  // step rather than the first. Only this flow can stand in for a prepare
  // answer that was lost: a status from before the click, or another flow
  // fetched late, says nothing about this attempt.
  const [seenPreparing, setSeenPreparing] = useState<{ flowId: string; step?: CloudInstallStage } | null>(null)
  // Identifies the latest Connect attempt. The status poll can show a plan
  // before its prepare request answers, so the person may move on and start
  // again; a late answer from an earlier attempt must not act on the new one.
  const attemptRef = useRef(0)
  // Set once an in-app attempt has ended without connecting, naming what
  // happened (a flow failure kind, a blocked plan, a canceled plan, or the
  // prepare call itself failing) and whether it is worth trying again. It
  // relabels the CTA "Try again" for a retryable failure and lets the browser
  // link say what the person is coming from. Survives closing the modal (the
  // outcome belongs to the cluster, not the dialog session) but not a reload,
  // and is reset below when the kubeconfig context changes — it must never
  // describe a cluster the user has switched away from.
  const [handoff, setHandoff] = useState<Handoff | null>(null)
  // Which in-context hint opened the dialog, and for a share the resource it
  // was about. Both last for one open: the globe button, or the next hint,
  // starts clean.
  const [entry, setEntry] = useState<CloudHintEntry | null>(null)
  const [subject, setSubject] = useState<CloudHintSubject | null>(null)
  const prepareFailed = handoff?.retryable ?? false

  const capabilities = useCapabilities()
  const clusterInfo = useClusterInfo()
  const lane = capabilities.data?.cloudConnect?.lane ?? 'wizard'
  const clusterConnected = useConnection().connection.state === 'connected'
  const pitchLane = lane === 'driver' && !clusterConnected ? 'wizard' : lane
  const appUrl = capabilities.data?.cloudConnect?.appUrl || FALLBACK_APP_URL
  // utm_content names the link that was clicked. It travels only in the link
  // the user opens; Radar sends nothing on its own. Only the blocked card may
  // deep-link the install page (see exitFor); the pitch buttons and the
  // footer link go to signup.
  const tag = (url: string) => withCloudHintEntry(url, entry)
  const signupUrl = tag(buildSignupUrl(appUrl, 'wizard-signup-button'))

  // Only while the dialog is open — never on the capabilities poll. The Hub
  // learns that someone opened it, which is congruent with what the dialog is
  // for; it must not learn that Radar is merely running.
  const connectInfo = useCloudConnectInfo(capabilities.data?.cloudConnect?.apiUrl, open, {
    lane: pitchLane,
    mode: capabilities.data?.deployment?.mode,
    entry,
  })

  // In-cluster Radar can't install its own connection, but it knows exactly
  // which install it is — so the wizard link can carry the real target, and a
  // GitOps-owned install can be told the imperative command isn't for it.
  const inCluster = capabilities.data?.deployment?.mode === 'in-cluster'
  const self = useCloudConnectSelf(open && inCluster)

  // Each time the dialog opens, look for a Radar in the cluster that already
  // carries Cloud settings — installed by a colleague after a handoff, or from
  // another machine. The plan would refuse to install over it; better to say
  // "already connected" and point at it than to offer a click that ends blocked.
  const discovered = useCloudInstallDiscover(open && lane === 'driver' && clusterConnected, clusterInfo.data?.context)
  // The server ranks these: one it can link to first. A failed lookup is
  // not a verdict — the CTA returns and the plan does its own inspection —
  // and neither is the previous opening's answer: this component outlives
  // the dialog, so a reopen refetches over cached data, and the gate must
  // hold for that refetch too (isFetching, not isPending) while a refetch
  // that fails must not keep showing what it found last time.
  const alreadyConnected = !clusterConnected || discovered.isError ? undefined : discovered.data?.connected[0]
  const discoverPending = lane === 'driver' && discovered.isFetching

  // The flow is server-owned: polling here both drives the live progress view
  // and re-attaches to an ongoing flow after a reload or modal close.
  const preparing = useIsMutating({ mutationKey: PREPARE_MUTATION_KEY }) > 0
  const flowStatus = useCloudInstallStatus(lane === 'driver', preparing)
  const flow = flowStatus.data
  const flowLive = cloudInstallActive(flow?.state) || flow?.state === 'connected' || flow?.state === 'failed'

  const queryClient = useQueryClient()
  const applyStatus = (st: CloudInstallStatus) => {
    if (st.state !== 'blocked') queryClient.setQueryData(['cloud-install-status'], st)
    flowStatus.invalidate()
  }

  // The variable is the attempt id, read back in the callbacks.
  const prepare = useMutation<CloudInstallStatus, Error, number>({
    mutationKey: PREPARE_MUTATION_KEY,
    mutationFn: () => prepareCloudInstall(),
    onSuccess: (st, attempt) => {
      if (attempt !== attemptRef.current) return
      if (st.state === 'blocked' && st.blocked) setBlocked(st.blocked)
      else applyStatus(st)
    },
    onError: (err, attempt) => {
      if (attempt !== attemptRef.current) return
      // A single-flight 409 is not a failure: its body IS the live flow (one
      // started in another tab, or before this tab's status cache refreshed).
      // Attach to it rather than showing an error over a running install.
      const live = err instanceof ApiError && err.status === 409 ? (err.data as CloudInstallStatus | undefined) : undefined
      if (live?.state) {
        applyStatus(live)
        return
      }
      // The status poll may already have seen this attempt's preparation
      // finish (and the flow move on from there): only this request's answer
      // was lost. Stay on what the server reports rather than calling a
      // finished inspection a failure.
      const polled = queryClient.getQueryData<CloudInstallStatus>(['cloud-install-status'])
      if (
        polled?.flowId &&
        polled.flowId === seenPreparing?.flowId &&
        polled.state !== 'idle' &&
        polled.state !== 'preparing'
      ) {
        flowStatus.invalidate()
        return
      }
      // Anything else failed before a flow existed. Return to the pitch rather
      // than leaving the flow view armed, where a later status change would
      // pull the user into a screen they did not ask for.
      exitFlow(handoffForPrepareError(err))
      showApiError('Could not inspect this cluster for Cloud connect', err instanceof Error ? err.message : undefined)
    },
    // No meta.errorMessage: the global handler cannot tell a single-flight 409
    // (a successful attach) from a real failure, and would report failure over
    // a running install. Toast explicitly on the paths that are failures.
  })

  const openModal = useCallback((event?: Event) => {
    const request = event ? readOpenRequest(event) : { entry: null, subject: null, view: 'pitch' }
    setEntry(request.entry)
    setSubject(request.subject)
    setOpen(true)
    setSelfManaged(request.view === 'self-managed')
    setSeen(true)
    setPulsePhase('idle')
    markSeen()
    // Re-open lands on a live flow if one is running.
    if (lane === 'driver' && flowLive) setInFlowView(true)
  }, [lane, flowLive])

  const startConnect = () => {
    setBlocked(null)
    setHandoff(null)
    setSeenPreparing(null)
    setInFlowView(true)
    attemptRef.current += 1
    prepare.mutate(attemptRef.current)
  }

  // A flow that ended without connecting returns to a pitch whose CTA must
  // not read like a first attempt, and whose browser link knows what happened.
  // The caller passes the outcome because dismissing already overwrote the
  // status by this point. Every exit sets it, null included, so a connected
  // flow clears what an earlier attempt left behind.
  const exitFlow = (outcome: Handoff | null = null) => {
    setHandoff(outcome)
    setInFlowView(false)
    setBlocked(null)
  }

  // What the person is coming from. A blocked plan is read from local state,
  // not the status: the status query keeps serving its last polled value
  // (idle, usually) while the blocked view is up. A blocked plan counts as an
  // attempt: the user tried the in-app path and was refused, and the wizard
  // is the right next step for a GitOps-owned install. A failed flow carries
  // the server's kind and its own verdict on retrying — the failed card
  // already honors retrySafe, and the pitch must not contradict it two clicks
  // later. Leaving a live plan is the user canceling it, not a failure. Only
  // a connected flow, or no flow at all, leaves nothing to carry.
  const outcomeOf = (st: CloudInstallStatus): Handoff | null => {
    if (blocked) return handoffForBlocked(blocked.reason, blocked.attempted)
    if (st.state === 'failed') {
      return {
        outcome: isHandoffOutcome(st.failure?.kind) ? st.failure.kind : 'failure_kind_unknown',
        retryable: st.failure?.retrySafe ?? false,
      }
    }
    if (st.state === 'blocked' && st.blocked) return handoffForBlocked(st.blocked.reason, st.blocked.attempted)
    if (st.state === 'connected' || st.state === 'idle') return null
    return { outcome: 'install_plan_canceled', retryable: false }
  }

  const observed = prepare.isPending && flow?.state === 'preparing' ? flow : undefined
  if (observed?.flowId) {
    const sameFlow = observed.flowId === seenPreparing?.flowId
    const step = observed.prepareStep ?? (sameFlow ? seenPreparing?.step : undefined)
    if (!sameFlow || step !== seenPreparing?.step) setSeenPreparing({ flowId: observed.flowId, step })
  }

  useEffect(() => {
    window.addEventListener(OPEN_CLOUD_FUNNEL_EVENT, openModal)
    return () => window.removeEventListener(OPEN_CLOUD_FUNNEL_EVENT, openModal)
  }, [openModal])

  // Re-attach to a server-owned flow whenever one is observed while the modal
  // is open — the status query may resolve after openModal ran.
  useEffect(() => {
    if (open && lane === 'driver' && flowLive) setInFlowView(true)
  }, [open, lane, flowLive])

  // handoff and a blocked plan outlive the dialog but must not outlive the
  // cluster they describe: a context switch swaps every query cache, yet this
  // component stays mounted, so without the reset cluster A's outcome would
  // relabel the CTA (and the link) for cluster B, and a blocked view left
  // armed would reopen on B with A's refusal, feeding it back into the
  // outcome on Back.
  const contextName = clusterInfo.data?.context
  useEffect(() => {
    setHandoff(null)
    setBlocked(null)
  }, [contextName])

  const showUnseenCue = Boolean(capabilities.data?.cloudConnect) && !seen && !cloudInstallActive(flow?.state) && !open
  const activePulse = showUnseenCue ? pulsePhase : 'idle'

  useEffect(() => {
    if (!showUnseenCue) return

    let startTimer: number | undefined
    let reminderTimer: number | undefined

    const clearEndTimer = () => {
      if (pulseEndTimerRef.current !== undefined) {
        window.clearTimeout(pulseEndTimerRef.current)
        pulseEndTimerRef.current = undefined
      }
    }

    const clearAllTimers = () => {
      if (startTimer !== undefined) {
        window.clearTimeout(startTimer)
        startTimer = undefined
      }
      if (reminderTimer !== undefined) {
        window.clearTimeout(reminderTimer)
        reminderTimer = undefined
      }
      clearEndTimer()
    }

    const scheduleReminder = () => {
      if (reminderTimer !== undefined) window.clearTimeout(reminderTimer)
      reminderTimer = window.setTimeout(() => {
        reminderTimer = undefined
        triggerPulse('reminder')
      }, CLOUD_CUE_REMINDER_MS)
    }

    const triggerPulse = (phase: 'initial' | 'reminder') => {
      if (document.visibilityState !== 'visible' || prefersReducedMotion()) return
      if (phase === 'initial') hasPlayedInitialRef.current = true
      setPulsePhase(phase)
      clearEndTimer()
      pulseEndTimerRef.current = window.setTimeout(
        () => {
          pulseEndTimerRef.current = undefined
          setPulsePhase('idle')
        },
        phase === 'initial' ? CLOUD_CUE_INITIAL_MAX_MS : CLOUD_CUE_REMINDER_MAX_MS,
      )
      scheduleReminder()
    }

    const armSchedule = () => {
      if (document.visibilityState !== 'visible' || prefersReducedMotion()) return
      if (!hasPlayedInitialRef.current) {
        if (startTimer === undefined) {
          startTimer = window.setTimeout(() => {
            startTimer = undefined
            triggerPulse('initial')
          }, CLOUD_CUE_INITIAL_DELAY_MS)
        }
      } else if (reminderTimer === undefined) {
        scheduleReminder()
      }
    }

    armSchedule()

    const onVisibilityChange = () => {
      if (document.visibilityState !== 'visible') {
        clearAllTimers()
        setPulsePhase('idle')
      } else if (!prefersReducedMotion()) {
        if (!hasPlayedInitialRef.current) {
          if (startTimer !== undefined) {
            window.clearTimeout(startTimer)
            startTimer = undefined
          }
          triggerPulse('initial')
        } else {
          armSchedule()
        }
      }
    }
    document.addEventListener('visibilitychange', onVisibilityChange)

    const motionQuery = typeof window.matchMedia === 'function' ? window.matchMedia('(prefers-reduced-motion: reduce)') : null
    const onMotionChange = () => {
      if (prefersReducedMotion()) {
        clearAllTimers()
        setPulsePhase('idle')
      } else {
        armSchedule()
      }
    }
    motionQuery?.addEventListener?.('change', onMotionChange)

    return () => {
      clearAllTimers()
      document.removeEventListener('visibilitychange', onVisibilityChange)
      motionQuery?.removeEventListener?.('change', onMotionChange)
      setPulsePhase('idle')
    }
  }, [showUnseenCue])

  const handlePulseEnd = () => {
    if (pulseEndTimerRef.current !== undefined) {
      window.clearTimeout(pulseEndTimerRef.current)
      pulseEndTimerRef.current = undefined
    }
    setPulsePhase('idle')
  }

  // The server owns the "nothing to pitch" decision: an already-tunneled
  // deployment gets no cloudConnect capability at all. Waiting for
  // capabilities (rather than defaulting to visible) keeps the funnel from
  // flashing at a connected cluster's operator before that answer arrives.
  if (!capabilities.data?.cloudConnect) return null

  const tagExit = (exit: ReturnType<typeof exitFor>) => ({ ...exit, href: tag(exit.href) })
  // Opened to share one resource: once Radar knows the Radar Cloud cluster
  // (already connected, or connected just now), the main action goes straight
  // to that resource in Cloud instead of the cluster's front page. Only when
  // that Cloud cluster is the subject's own: the same name on another cluster
  // is a different resource. clusterContext is where clusterUrl came from:
  // discovery runs on the current context, but an install flow keeps the
  // context it started on across a switch.
  const intentAction = (
    clusterUrl: string | undefined,
    clusterContext: string | undefined,
  ): { label: string; href: string } | null => {
    if (!subject || !clusterUrl || !clusterContext) return null
    if (subject.context !== clusterContext) return null
    const href = cloudResourceUrl(clusterUrl, subject)
    return href ? { label: `Open ${subject.name} in Radar Cloud`, href: tag(href) } : null
  }
  const connectedIntent = intentAction(alreadyConnected?.clusterUrl, contextName)
  // The share body describes the subject's cluster while the footer connects
  // the current one, so after a switch the dialog falls back to the pitch.
  const shareSubject = subject && subject.context === contextName ? subject : null

  const showFlow = inFlowView && (blocked !== null || prepare.isPending || flowLive)
  // The prepare POST can take tens of seconds (chart download + preflight);
  // until the status poll observes the server-side flow, synthesize the
  // preparing state so the modal never renders empty. A blocked result gets
  // the same treatment: it lives only in local state (never seeded into the
  // status query), so a slow or failed first /status fetch must not drop the
  // explanation back to the pitch.
  const flowForView: CloudInstallStatus | undefined =
    prepare.isPending && !flowLive
      ? { state: 'preparing', prepareStep: seenPreparing?.step }
      : (flow ?? (blocked ? { state: 'blocked', blocked } : undefined))

  return (
    <>
      {/* Tooltip is suppressed while the modal is open — it portals above the
          modal backdrop and would otherwise paint on top of the dialog. */}
      <Tooltip
        content={
          <>
            <span className="block font-semibold">Meet Radar Cloud</span>
            See all your clusters in one place, share with your team, and get alerts and automatic AI investigations.
          </>
        }
        delay={100}
        position="bottom"
        disabled={open}
      >
        <button
          onPointerEnter={preloadCloudModals}
          onFocus={preloadCloudModals}
          onClick={() => openModal()}
          aria-label="Radar Cloud"
          aria-haspopup="dialog"
          data-radar-cloud-button
          className="relative p-1.5 rounded-md bg-theme-elevated hover:bg-theme-hover text-theme-text-secondary hover:text-theme-text-primary transition-colors"
        >
          <Cloud
            className={`w-4 h-4 transition-colors ${activePulse === 'initial' ? 'text-emerald-700 dark:text-emerald-400 cloud-cue-icon-initial' : ''}`}
          />
          {cloudInstallActive(flow?.state) ? (
            <span className="absolute top-0.5 right-0.5 w-[7px] h-[7px] rounded-full bg-emerald-500 animate-pulse motion-reduce:animate-none" />
          ) : (
            !seen && (
              <span aria-hidden="true" className="absolute top-0.5 right-0.5 w-[7px] h-[7px] rounded-full bg-emerald-500 ring-2 ring-emerald-500/30">
                {activePulse !== 'idle' && (
                  <>
                    <span
                      className={`pointer-events-none absolute -inset-[2px] rounded-full border-[1.5px] border-emerald-600/85 dark:border-emerald-400/90 bg-emerald-500/20 opacity-0 ${
                        activePulse === 'initial' ? 'cloud-cue-ripple-initial' : 'cloud-cue-ripple-reminder'
                      }`}
                    />
                    <span
                      onAnimationEnd={handlePulseEnd}
                      className={`pointer-events-none absolute -inset-[2px] rounded-full border-[1.5px] border-emerald-600/70 dark:border-emerald-400/75 opacity-0 ${
                        activePulse === 'initial' ? 'cloud-cue-ripple-initial-delayed' : 'cloud-cue-ripple-reminder-delayed'
                      }`}
                    />
                  </>
                )}
              </span>
            )
          )}
        </button>
      </Tooltip>

      <DialogPortal
        open={open}
        onClose={() => setOpen(false)}
        ariaLabel="Radar Cloud"
        className="w-[580px] max-w-full max-h-[calc(100vh-2rem)] overflow-hidden flex flex-col"
      >
        <button
          onClick={() => setOpen(false)}
          aria-label="Close"
          className="absolute top-3.5 right-3.5 z-10 p-1.5 rounded-md text-theme-text-tertiary hover:text-theme-text-primary hover:bg-theme-hover transition-colors"
        >
          <X className="w-4 h-4" />
        </button>

        {/* Only the body scrolls on short viewports — the close control and
            the footer CTA stay pinned so they never scroll away. This matters
            more with the connect flow, whose plan card is the tallest state. */}
        {/* A request for the Self-Managed view wins over a hosted install in
            progress; that install continues, and Back returns to it. */}
        {!selfManaged && showFlow && flowForView ? (
          <div className="min-h-0 overflow-y-auto">
            <div className="px-8 pt-7">
              <Eyebrow />
            </div>
            <ErrorBoundary resetKey="cloud-flow" active={open} onDismiss={() => setOpen(false)}>
              <Suspense fallback={CLOUD_PANEL_FALLBACK}>
                <CloudConnectFlow
                  status={flowForView}
                  blocked={blocked}
                  exit={tagExit(exitFor(appUrl, 'driver-blocked-card-browser-link', outcomeOf(flowForView), clusterInfo.data?.context))}
                  tagUrl={tag}
                  connectedAction={(connected) => intentAction(connected.clusterUrl, flowForView.plan?.contextName)}
                  where={{ context: clusterInfo.data?.context, cluster: clusterInfo.data?.cluster }}
                  onStatus={applyStatus}
                  onExit={() => exitFlow(outcomeOf(flowForView))}
                />
              </Suspense>
            </ErrorBoundary>
          </div>
        ) : selfManaged ? (
          <>
            <div className="shrink-0 px-8 pt-7">
              <Eyebrow />
            </div>
            <ErrorBoundary resetKey="cloud-self" active={open} onDismiss={() => setOpen(false)}>
              <Suspense fallback={CLOUD_PANEL_FALLBACK}>
                <SelfManagedStart appUrl={appUrl} tagUrl={tag} freeTier={connectInfo.data?.freeTier} onBack={() => setSelfManaged(false)} />
              </Suspense>
            </ErrorBoundary>
          </>
        ) : (
          <>
            <div className="min-h-0 overflow-y-auto">
              {shareSubject ? (
                <ShareBody subject={shareSubject} connected={lane === 'driver' && !!alreadyConnected} />
              ) : (
                <PitchBody lane={pitchLane} />
              )}
            </div>
            <ModalFooter
              lane={lane}
              clusterConnected={clusterConnected}
              signupUrl={signupUrl}
              // One link name whether or not an attempt preceded the click; the
              // outcome, when present, is what says an attempt happened.
              driverBrowserUrl={tag(buildSignupUrl(appUrl, 'driver-footer-browser-link', handoff))}
              prepareFailed={prepareFailed}
              // A prepare error's reason, kept on the pitch after its toast is gone.
              prepareError={handoff?.detail}
              freeTier={connectInfo.data?.freeTier}
              assurances={connectInfo.data?.assurances}
              notice={connectInfo.data?.notice}
              self={inCluster && self.data ? { ...self.data, wizardUrl: self.data.wizardUrl && tag(self.data.wizardUrl) } : undefined}
              clusterName={clusterInfo.data?.context}
              alreadyConnected={alreadyConnected && { ...alreadyConnected, clusterUrl: alreadyConnected.clusterUrl && tag(alreadyConnected.clusterUrl) }}
              connectedIntent={connectedIntent}
              quiet={!!shareSubject}
              connectedCount={alreadyConnected ? (discovered.data?.connected.length ?? 0) : 0}
              discoverPending={discoverPending}
              clustersUrl={tag(`${appUrl}/clusters`)}
              // Also covers the capabilities query: until it resolves, lane
              // defaults to wizard and Radar does not yet know it is
              // in-cluster, so the CTA would escape before classification.
              selfLoading={inCluster && self.isPending}
              onConnect={startConnect}
              onSelfManaged={() => setSelfManaged(true)}
              onLater={() => setOpen(false)}
            />
          </>
        )}
      </DialogPortal>
    </>
  )
}

// The Hub's list renders verbatim — no client-side additions, so the Hub owns
// the wording and can update it without a binary release.
function assuranceItems(fromHub?: string[]): string[] {
  return fromHub?.length ? fromHub : DEFAULT_ASSURANCES
}

// Where CloudFreePlanLine shows, the tick that repeats it is dropped.
function repeatsFreePlan(item: string, freeTier?: string): boolean {
  const terms = freeTier?.trim().toLowerCase()
  return /\bno (credit )?card\b/i.test(item) || (!!terms && item.toLowerCase().includes(terms))
}

function RadarSweep() {
  return (
    <div
      aria-hidden
      className="relative w-[30px] h-[30px] rounded-full overflow-hidden shrink-0 border border-emerald-400/60 shadow-[0_0_12px_rgba(16,185,129,0.35)]"
      style={{ background: 'radial-gradient(circle at 50% 50%, #072920 0%, #03180f 70%, #010a06 100%)' }}
    >
      <div className="absolute inset-[16%] rounded-full border border-emerald-600/50" />
      <div
        className="absolute inset-0 rounded-full animate-[spin_4s_linear_infinite] motion-reduce:animate-none"
        style={{ background: 'conic-gradient(from 0deg, rgba(167,243,208,0.85) 0deg, rgba(16,185,129,0.25) 40deg, transparent 90deg)' }}
      />
    </div>
  )
}

function Eyebrow() {
  return (
    <div className="flex items-center gap-3 mb-5">
      <RadarSweep />
      <span className="font-mono text-[16px] tracking-[0.12em] uppercase text-emerald-600 dark:text-emerald-400">Radar Cloud</span>
    </div>
  )
}

function ModalFooter({
  lane,
  clusterConnected,
  signupUrl,
  driverBrowserUrl,
  prepareFailed,
  prepareError,
  freeTier,
  assurances,
  notice,
  self,
  selfLoading,
  clusterName,
  alreadyConnected,
  connectedCount = 0,
  discoverPending = false,
  clustersUrl,
  connectedIntent,
  quiet = false,
  onConnect,
  onSelfManaged,
  onLater,
}: {
  lane: 'driver' | 'wizard'
  clusterConnected: boolean
  signupUrl: string
  // Same destination as signupUrl, distinct utm_content, and the outcome of
  // an in-app attempt when one preceded this render.
  driverBrowserUrl: string
  prepareFailed: boolean
  prepareError?: string
  // Live copy from the Hub; undefined until (or unless) it arrives.
  freeTier?: string
  assurances?: string[]
  notice?: string
  // Present only in-cluster: what this Radar knows about its own install.
  self?: CloudConnectSelf
  // True while in-cluster self-classification is still in flight.
  selfLoading?: boolean
  // The kubeconfig context, named under the CTA so the click is about a
  // specific cluster — kept out of the button, whose width must not depend
  // on the name.
  clusterName?: string
  // Driver lane: a Radar in the cluster that already carries Cloud settings.
  alreadyConnected?: CloudInstallConnectedRadar
  connectedCount?: number
  // True while that lookup is in flight: a click now would start the very
  // plan the lookup exists to pre-empt, and the flow view would then hide
  // its answer.
  discoverPending?: boolean
  // The configured Hub's clusters list — where to look when an install's
  // settings say it is connected but not where.
  clustersUrl?: string
  // Opened to share a resource and this cluster is already in Radar Cloud: go
  // straight to that resource there.
  connectedIntent?: { label: string; href: string } | null
  // Opened to share one resource: the dialog stays about that, so it carries
  // no free-plan line and no assurance ticks.
  quiet?: boolean
  onConnect: () => void
  onSelfManaged: () => void
  onLater: () => void
}) {
  const gitops = self?.ownership === 'gitops'
  const ambiguous = self?.ownership === 'ambiguous'
  // The server decides who gets a link: it withholds wizardUrl whenever the
  // handoff must inspect before it acts (ambiguous ownership, or GitOps
  // evidence it could not verify). A GitOps install with a link goes to the
  // wizard's Argo/Flux tab, which generates a values patch for the repo rather
  // than an imperative command the controller would revert.
  const nkp = self?.platform === 'nkp'
  const cliOnly = (gitops || ambiguous) && !self?.wizardUrl
  // Until classification resolves we cannot know which lane applies, and a
  // fast click would escape to signup before we could route this install.
  const selfPending = selfLoading === true
  // Not for a cluster that is already connected: beside "Open in Radar Cloud"
  // it would read as that cluster's plan.
  const showFreePlan = !quiet && !(lane === 'driver' && alreadyConnected)
  const ticks = assuranceItems(assurances).filter((item) => !(showFreePlan && repeatsFreePlan(item, freeTier)))
  return (
    <div className="shrink-0 px-8 py-6 bg-theme-base border-t border-theme-border">
      {self && (self.ownership !== 'unknown' || nkp) && (
        <div className="mb-3.5 card-inner p-3 text-[12px] leading-relaxed text-theme-text-secondary">
          {nkp ? (
            <>
              NKP manages this Radar, so a change made to it directly would be undone. Radar Cloud gives you
              settings to paste into the Radar app&apos;s configuration in NKP. They apply to every cluster in the
              workspace.
            </>
          ) : ambiguous ? (
            <>
              Radar found conflicting management metadata on this install, so it can't say whether a Helm
              upgrade or a repository change is the right move. Run{' '}
              <code className="font-mono text-[11px]">radar cloud install</code> from a machine with
              kubectl. It inspects the release and refuses rather than guessing.
            </>
          ) : gitops ? (
            <>
              This Radar is managed by{' '}
              <b className="text-theme-text-primary">{self.controller || 'a GitOps controller'}</b>, so
              connecting it is a values change in your repository; an imperative upgrade would be reverted.{' '}
              {cliOnly ? (
                <>
                  Radar found that evidence but couldn't confirm it against the live object, so run{' '}
                  <code className="font-mono text-[11px]">radar cloud install</code> from a machine with
                  kubectl. It inspects the release before generating anything.
                </>
              ) : (
                <>
                  The wizard generates the values patch for that controller, plus the one command that
                  creates the token Secret. The token never goes into your repository.
                </>
              )}
            </>
          ) : (
            <>
              Detected this install: namespace{' '}
              <code className="font-mono text-[11px] text-theme-text-primary">{self.namespace}</code>, release{' '}
              <code className="font-mono text-[11px] text-theme-text-primary">{self.release}</code>. The
              wizard will target it directly.
            </>
          )}
        </div>
      )}
      {notice && (
        <div className="mb-3.5 card-inner p-3 text-[12px] leading-relaxed text-theme-text-secondary">{notice}</div>
      )}
      {lane === 'driver' && alreadyConnected && (
        <div className="mb-3.5 card-inner p-3 text-[12px] leading-relaxed text-theme-text-secondary">
          <span className="font-semibold text-theme-text-primary">This cluster is already connected to Radar Cloud.</span>{' '}
          Found release{' '}
          <code className="font-mono text-[11px] text-theme-text-primary">{alreadyConnected.release || alreadyConnected.deployment}</code>{' '}
          in namespace <code className="font-mono text-[11px] text-theme-text-primary">{alreadyConnected.namespace}</code>{' '}
          {alreadyConnected.hubHost ? (
            <>
              configured for a Radar Cloud at{' '}
              <code className="font-mono text-[11px] text-theme-text-primary">{alreadyConnected.hubHost}</code> — open that one to see
              this cluster.
            </>
          ) : alreadyConnected.clusterUrl ? (
            <>configured to connect. Open Radar Cloud to see it; if it isn’t there, its page shows the recovery options.</>
          ) : (
            <>
              with Cloud settings Radar can’t read from here. Look for it in Radar Cloud; if it isn’t there, an admin can
              recover the pairing with <code className="font-mono text-[11px] text-theme-text-primary">radar cloud status</code>.
            </>
          )}
          {connectedCount > 1 && <> {connectedCount - 1} more install{connectedCount > 2 ? 's' : ''} carry Cloud settings too.</>}
        </div>
      )}
      {showFreePlan && <CloudFreePlanLine freeTier={freeTier} />}
      <div className="flex flex-wrap items-center gap-x-5 gap-y-2.5">
        {lane === 'driver' && alreadyConnected ? (
          // Another Hub is named, not linked: the link would open ours.
          !alreadyConnected.hubHost && (
            <a
              href={connectedIntent?.href ?? (alreadyConnected.clusterUrl || clustersUrl)}
              target="_blank"
              rel="noopener noreferrer"
              className="whitespace-nowrap px-6 py-2.5 rounded-[10px] bg-emerald-500 hover:bg-emerald-400 text-emerald-950 text-[14px] font-bold shadow-[0_0_22px_rgba(16,185,129,0.35)] hover:shadow-[0_0_30px_rgba(16,185,129,0.5)] hover:-translate-y-px transition-all"
            >
              {connectedIntent?.label ?? (alreadyConnected.clusterUrl ? 'Open in Radar Cloud' : 'Open Radar Cloud')}
            </a>
          )
        ) : lane === 'driver' && clusterConnected ? (
          <>
            <button
              onClick={onConnect}
              disabled={discoverPending}
              className={`whitespace-nowrap px-6 py-2.5 rounded-[10px] bg-emerald-500 hover:bg-emerald-400 text-emerald-950 text-[14px] font-bold shadow-[0_0_22px_rgba(16,185,129,0.35)] hover:shadow-[0_0_30px_rgba(16,185,129,0.5)] hover:-translate-y-px transition-all ${discoverPending ? 'opacity-60 pointer-events-none' : ''}`}
            >
              {/* Trailing ellipsis: further input follows the click — the
                  inspect step and a plan the user approves in the browser. */}
              {prepareFailed ? 'Try again' : 'Connect this cluster…'}
            </button>
          </>
        ) : cliOnly ? null : (
          <a
            href={lane === 'driver' ? driverBrowserUrl : self?.wizardUrl || signupUrl}
            aria-disabled={selfPending}
            target="_blank"
            rel="noopener noreferrer"
            onClick={(e) => { if (selfPending) e.preventDefault() }}
            className={`px-5 py-2 rounded-[10px] bg-emerald-500 hover:bg-emerald-400 text-emerald-950 text-[13.5px] font-bold shadow-[0_0_22px_rgba(16,185,129,0.35)] hover:shadow-[0_0_30px_rgba(16,185,129,0.5)] hover:-translate-y-px transition-all ${selfPending ? 'opacity-60 pointer-events-none' : ''}`}
          >
            {lane === 'driver' ? 'Continue in Radar Cloud' : nkp ? 'Connect your NKP workspace' : self?.ownership === 'helm' || gitops ? 'Connect this cluster' : 'Try Cloud free'}
          </a>
        )}
        {/* Self-Managed has its own license and install flow, so it gets a real
            button beside the hosted CTA rather than a link near the exit, the
            way GitLab and n8n show their self-managed tiers. Outlined, so the
            hosted CTA stays the default. */}
        {!(lane === 'driver' && alreadyConnected) && (
          <button
            type="button"
            onClick={onSelfManaged}
            className="whitespace-nowrap px-4 py-2 rounded-[10px] border border-theme-border bg-theme-surface hover:bg-theme-hover text-theme-text-primary text-[13px] font-medium transition-colors"
          >
            Run Radar Cloud yourself
          </button>
        )}
        <button onClick={onLater} className="ml-auto whitespace-nowrap text-[12px] text-theme-text-tertiary hover:text-theme-text-primary transition-colors">
          {lane === 'driver' && alreadyConnected ? 'Close' : 'Maybe later'}
        </button>
      </div>
      {/* The last attempt's stop, when Radar could not even inspect the
          cluster: the toast that first said so is gone in seconds, and "Try
          again" alone does not say what to try again for. The footer link
          above is the way around it. */}
      {lane === 'driver' && prepareError && (
        <p className="mt-2.5 text-[11.5px] leading-relaxed text-amber-600 dark:text-amber-400">
          Radar couldn’t inspect this cluster: {prepareError}
        </p>
      )}
      {/* Mechanics, not marketing: a falsifiable claim the plan card then
          fulfills. Sits next to the button whose click it de-risks. */}
      {lane === 'driver' && clusterConnected && !alreadyConnected && (
        <p className="mt-2.5 text-[11px] leading-relaxed text-theme-text-tertiary">
          Nothing installs on click. You&apos;ll see what gets installed in{' '}
          {clusterName ? <span className="text-theme-text-secondary">{clusterName}</span> : 'this cluster'} and approve
          it before anything changes.{' '}
          {/* Always offered: the browser wizard is a different workflow, not a
              recovery path. Install-averse operators need this door before
              anything fails, or they close the dialog instead. */}
          <a
            href={driverBrowserUrl}
            target="_blank"
            rel="noopener noreferrer"
            className="whitespace-nowrap text-theme-text-secondary underline underline-offset-2 hover:text-theme-text-primary"
          >
            Or set up in the browser →
          </a>
        </p>
      )}
      {/* A 2-column grid, not flex-wrap: the ticks don't fit one row at this
          width, and columns keep them aligned at any length the Hub sends. */}
      {!quiet && (
        <div className="mt-5 grid grid-cols-2 gap-x-3 gap-y-2 text-[11px] text-theme-text-tertiary">
          {ticks.map((item) => (
            <span key={item} className="flex items-center gap-1">
              <Check className="w-3 h-3 shrink-0 text-emerald-600 dark:text-emerald-400" />
              {item}
            </span>
          ))}
        </div>
      )}
    </div>
  )
}

// Opened to share one resource: the same dialog and footer, with a body about
// sharing it instead of the general pitch. It says where the link works and
// for whom, and nothing about how the connection works; the footer carries
// that for the lane.
function ShareBody({ subject, connected }: { subject: CloudHintSubject; connected: boolean }) {
  const chips = [
    `${subject.kind} ${subject.name}`,
    subject.namespace ? `namespace ${subject.namespace}` : undefined,
    subject.context,
  ].filter((c): c is string => !!c)
  return (
    <div className="px-8 pt-7 pb-4">
      <Eyebrow />
      <h3 className="flex items-center gap-2.5 text-[20px] font-semibold leading-tight tracking-tight text-theme-text-primary mb-4">
        <Users className="w-5 h-5 shrink-0 text-emerald-600 dark:text-emerald-400" />
        {`Share ${subject.name} with your team`}
      </h3>
      <div className="card-inner p-3 mb-4">
        <div className="text-[10.5px] font-semibold uppercase tracking-[0.08em] text-theme-text-tertiary mb-2">Resource</div>
        <div className="flex flex-wrap gap-1.5">
          {chips.map((chip) => (
            <span key={chip} className="rounded-md bg-theme-elevated px-2 py-0.5 text-[12px] text-theme-text-primary">
              {chip}
            </span>
          ))}
        </div>
      </div>
      <p className="text-[13.5px] leading-relaxed text-theme-text-secondary">
        In <b className="font-semibold text-theme-text-primary">Radar Cloud</b>, anyone on your team can open this link. They see what
        their RBAC allows.
      </p>
      {/* Sharing starts by connecting the whole cluster, so say what that keeps,
          as the general pitch does. */}
      {!connected && (
        <p className="mt-2.5 text-[12.5px] leading-relaxed text-theme-text-tertiary">
          Connecting the cluster lets Radar Cloud store its event history, changes and investigation results.
        </p>
      )}
    </div>
  )
}

// The detail sits behind a disclosure so the first screen stays short.
function PitchBody({ lane }: { lane: 'driver' | 'wizard' }) {
  const [moreOpen, setMoreOpen] = useState(false)
  const moreId = useId()
  // lead is the scannable anchor (medium, primary); rest stays secondary.
  // Each bullet is one line at the dialog's width, so the first screen stays
  // skimmable. Alerts and investigations lead: they are the two things the
  // OSS binary cannot do at all. Team, fleet and history follow.
  const highlights = [
    { icon: Bell, lead: 'Alerts', rest: ' to Slack or any webhook. One per failure, not per crash-looping pod.' },
    { icon: Sparkles, lead: 'AI investigations', rest: ': root cause with evidence, automatic on alerts or on demand' },
    { icon: Users, lead: 'Your team', rest: ': share any view with just a link, scoped by your existing RBAC' },
    { icon: Globe, lead: 'Every cluster', rest: ': the whole fleet in one view and one MCP endpoint' },
    { icon: History, lead: 'History', rest: ': events and changes kept long after Kubernetes deletes them' },
  ]
  return (
    <div className="px-8 pt-7 pb-5">
      <Eyebrow />
      <h3 className="text-[22px] font-semibold leading-tight tracking-tight text-theme-text-primary mb-3 text-balance">
        Close the laptop. Radar keeps watching.
      </h3>
      <p className="text-[14px] leading-relaxed text-theme-text-secondary mb-1.5">
        Radar Cloud is the hosted side of Radar: alerts, AI root cause and every cluster in one place, for
        you and your team.
      </p>
      <p className="text-[14px] leading-relaxed text-theme-text-secondary mb-6">
        The Radar you're running{' '}
        <b className="text-theme-text-primary font-semibold">stays free and open source, always.</b>
      </p>
      <ul className="space-y-2.5 mb-3">
        {highlights.map(({ icon: Icon, lead, rest }) => (
          <li key={lead} className="flex items-start gap-2.5 text-[13px] leading-relaxed text-theme-text-secondary">
            <Icon className="w-4 h-4 shrink-0 mt-[3px] text-emerald-600 dark:text-emerald-400" />
            <span>
              <span className="font-medium text-theme-text-primary">{lead}</span>
              {rest}
            </span>
          </li>
        ))}
      </ul>
      {/* Underlined on purpose: at the bullet list's own color and size, and
          with a leading glyph, it otherwise reads as one more bullet. */}
      <button
        type="button"
        onClick={() => setMoreOpen((v) => !v)}
        aria-expanded={moreOpen}
        aria-controls={moreId}
        className="flex items-center gap-1.5 mt-5 mb-3 text-[12.5px] text-theme-text-secondary underline underline-offset-2 decoration-theme-border hover:text-theme-text-primary transition-colors"
      >
        <CollapseChevron open={moreOpen} className="w-3.5 h-3.5" />
        How it works and what it costs
      </button>
      <Collapse open={moreOpen}>
        <div id={moreId} className="pt-1 pb-3 pl-[18px] space-y-3.5">
          <section>
            {/* No heading: the disclosure's own label already names this one. */}
            <p className="text-[12px] leading-relaxed text-theme-text-secondary">
              {lane === 'driver'
                ? "Setup runs here in the app: Radar is installed in your cluster and tunnels outward to Radar Cloud, so there's no ingress to open."
                : "Radar runs in your cluster and tunnels outward to Radar Cloud, so there's no ingress to open."}{' '}
              Live views are fetched from your cluster when someone opens them, within their permissions. Radar
              Cloud stores event history, changes and investigation results, so you can go back in time to
              debug.
            </p>
          </section>
          <section>
            <h4 className="text-[12.5px] font-semibold text-theme-text-primary mb-0.5">Investigations</h4>
            <p className="text-[12px] leading-relaxed text-theme-text-secondary">
              In our public benchmark, the same agent diagnosed faults 3× faster on average with Radar than with
              plain kubectl, and Radar answered 1.6–3.6× faster on average than the other AI SRE tools we tested.
              Run it automatically on the alert rules you choose, or on demand from any issue, with no CLI or API
              key.{' '}
              <a href={BENCHMARK_URL} target="_blank" rel="noopener noreferrer" className="whitespace-nowrap text-theme-text-secondary underline underline-offset-2 hover:text-theme-text-primary">
                See the benchmarks →
              </a>
            </p>
          </section>
          <section>
            <h4 className="text-[12.5px] font-semibold text-theme-text-primary mb-0.5">What it costs</h4>
            <p className="text-[12px] leading-relaxed text-theme-text-secondary">
              The Free plan includes 100 investigations a month. Paid plans add more, with optional $1 overage,
              plus enterprise features like SSO and SCIM.{' '}
              <a href={PRICING_URL} target="_blank" rel="noopener noreferrer" className="whitespace-nowrap text-theme-text-secondary underline underline-offset-2 hover:text-theme-text-primary">
                See pricing →
              </a>
            </p>
          </section>
          <section>
            {/* No heading: "built by Skyhook" already answers who is behind it. */}
            <p className="text-[12px] leading-relaxed text-theme-text-secondary">
              Built in the open by Skyhook, a CNCF Silver member and a small team you can actually talk to.{' '}
              <a href={ABOUT_URL} target="_blank" rel="noopener noreferrer" className="whitespace-nowrap text-theme-text-secondary underline underline-offset-2 hover:text-theme-text-primary">
                Meet us →
              </a>
            </p>
          </section>
        </div>
      </Collapse>
    </div>
  )
}
