import { useEffect, useId, useRef, useState } from 'react'
import { useIsMutating, useMutation, useQueryClient } from '@tanstack/react-query'
import { Bell, Check, Cloud, Globe, History, Sparkles, Users, X } from 'lucide-react'
import { Collapse, CollapseChevron } from '@skyhook-io/k8s-ui/components/ui/Collapse'
import { DialogPortal } from '@skyhook-io/k8s-ui/components/ui/DialogPortal'
import { Tooltip } from './ui/Tooltip'
import { CSS_EASE, DURATION_HOVER_REVEAL_IN, prefersReducedMotion } from '../utils/animation'
import { CloudConnectFlow } from './CloudConnectFlow'
import { SelfManagedStart } from './SelfManagedStart'
import {
  type CloudAlertSubject,
  type CloudHintEntry,
  OPEN_CLOUD_FUNNEL_EVENT,
  readOpenRequest,
  withCloudHintEntry,
} from './cloudHints/cloudHints'
import { alertRuleUrl, cloudResourceUrl, clusterIdFromUrl } from './cloudHints/cloudLinks'
import {
  type Handoff,
  exitFor,
  handoffForBlocked,
  handoffForPrepareError,
  isHandoffOutcome,
  signupUrlFor as buildSignupUrl,
} from './cloudConnectHandoff'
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
// Two lines only: what it costs to start and what it is attested to. The
// connection model is in "What it costs and how it works", and a line about
// deleting your data read as a warning. The Hub's live list owns the wording;
// here it is only the offline fallback.
const DEFAULT_ASSURANCES = [
  '3 clusters free, no card required',
  'SOC 2 Type II · SSO & SCIM on Enterprise',
]
// Other surfaces open this dialog through openCloudFunnel (see cloudHints).
export { openCloudFunnel } from './cloudHints/cloudHints'
const ABOUT_URL = 'https://radarhq.io/about'
const BENCHMARK_URL = 'https://radarhq.io/benchmark'
const PRICING_URL = 'https://radarhq.io/pricing'
const SEEN_KEY = 'radar.cloudFunnel.seen'
const PREPARE_MUTATION_KEY = ['cloud-install-prepare']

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
  // Which in-context hint opened the dialog, and for an alert hint the
  // problem it was about. Both last for one open: the globe button, or the
  // next hint, starts clean.
  const [entry, setEntry] = useState<CloudHintEntry | null>(null)
  const [alertSubject, setAlertSubject] = useState<CloudAlertSubject | null>(null)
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

  const openModal = (event?: Event) => {
    const request = event ? readOpenRequest(event) : { entry: null, alert: null, view: 'pitch' }
    setEntry(request.entry)
    setAlertSubject(request.alert)
    setOpen(true)
    setSelfManaged(request.view === 'self-managed')
    setSeen(true)
    markSeen()
    // Re-open lands on a live flow if one is running.
    if (lane === 'driver' && flowLive) setInFlowView(true)
  }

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
  })

  const closeModal = () => setOpen(false)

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

  // The server owns the "nothing to pitch" decision: an already-tunneled
  // deployment gets no cloudConnect capability at all. Waiting for
  // capabilities (rather than defaulting to visible) keeps the funnel from
  // flashing at a connected cluster's operator before that answer arrives.
  if (!capabilities.data?.cloudConnect) return null

  const tagExit = (exit: ReturnType<typeof exitFor>) => ({ ...exit, href: tag(exit.href) })
  // Opened from a hint about one issue or resource: once Radar knows the Radar
  // Cloud cluster (already connected, or connected just now), the main action
  // goes straight to that thing in Cloud instead of the cluster's front page.
  const intentAction = (cluster: { id?: string; url?: string }): { label: string; href: string } | null => {
    if (!alertSubject) return null
    if (alertSubject.intent === 'team' || alertSubject.intent === 'share') {
      const href = cluster.url ? cloudResourceUrl(cluster.url, alertSubject) : null
      return href ? { label: `Open ${alertSubject.name} in Radar Cloud`, href: tag(href) } : null
    }
    const href = alertRuleUrl(appUrl, alertSubject, cluster.id ? { clusterId: cluster.id } : { context: clusterInfo.data?.context })
    return href ? { label: 'Set up this alert in Radar Cloud', href: tag(href) } : null
  }
  const connectedIntent = alreadyConnected?.clusterUrl
    ? intentAction({ id: clusterIdFromUrl(alreadyConnected.clusterUrl), url: alreadyConnected.clusterUrl })
    : null
  // Not connected here (or in-cluster), but the person may already use Radar
  // Cloud: the rule form can still open, matching the cluster by name.
  const unconnectedAlertLink = !alreadyConnected && alertSubject && alertSubject.intent !== 'team' ? intentAction({}) : null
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
          onClick={() => openModal()}
          aria-label="Radar Cloud"
          aria-haspopup="dialog"
          className="relative p-1.5 rounded-md bg-theme-elevated hover:bg-theme-hover text-theme-text-secondary hover:text-theme-text-primary transition-colors"
        >
          <Cloud className="w-4 h-4" />
          {cloudInstallActive(flow?.state) ? (
            <span className="absolute top-0.5 right-0.5 w-[7px] h-[7px] rounded-full bg-emerald-500 animate-pulse motion-reduce:animate-none" />
          ) : (
            !seen && (
              <span className="absolute top-0.5 right-0.5 w-[7px] h-[7px] rounded-full bg-emerald-500">
                <span className="absolute -inset-[3px] rounded-full border border-emerald-500/70 animate-ping motion-reduce:animate-none" />
              </span>
            )
          )}
        </button>
      </Tooltip>

      <DialogPortal
        open={open}
        onClose={closeModal}
        ariaLabel="Radar Cloud"
        className="w-[580px] max-w-full max-h-[calc(100vh-2rem)] overflow-hidden flex flex-col"
      >
        <button
          onClick={closeModal}
          aria-label="Close"
          className="absolute top-3.5 right-3.5 z-10 p-1.5 rounded-md text-theme-text-tertiary hover:text-theme-text-primary hover:bg-theme-hover transition-colors"
        >
          <X className="w-4 h-4" />
        </button>

        {/* Only the body scrolls on short viewports — the close control and
            the footer CTA stay pinned so they never scroll away. This matters
            more with the connect flow, whose plan card is the tallest state. */}
        {showFlow && flowForView ? (
          <div className="min-h-0 overflow-y-auto">
            <div className="px-8 pt-7">
              <Eyebrow />
            </div>
            <CloudConnectFlow
              status={flowForView}
              blocked={blocked}
              exit={tagExit(exitFor(appUrl, 'driver-blocked-card-browser-link', outcomeOf(flowForView), clusterInfo.data?.context))}
              tagUrl={tag}
              // The same Radar Cloud link the footer used to offer, under the
              // same name, so the Hub's reporting keeps counting it.
              selfInstallUrl={tag(buildSignupUrl(appUrl, 'driver-footer-browser-link', handoff))}
              connectedAction={(connected) => intentAction({ id: connected.clusterId, url: connected.clusterUrl })}
              where={{ context: clusterInfo.data?.context, cluster: clusterInfo.data?.cluster }}
              onStatus={applyStatus}
              onExit={() => exitFlow(outcomeOf(flowForView))}
            />
          </div>
        ) : selfManaged ? (
          <>
            <div className="shrink-0 px-8 pt-7">
              <Eyebrow />
            </div>
            <SelfManagedStart appUrl={appUrl} tagUrl={tag} onBack={() => setSelfManaged(false)} />
          </>
        ) : (
          <>
            <div className="min-h-0 overflow-y-auto">
              {alertSubject ? (
                <AlertBody subject={alertSubject} laterLink={unconnectedAlertLink?.href} />
              ) : (
                <PitchBody freeTier={connectInfo.data?.freeTier} />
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
              assurances={connectInfo.data?.assurances}
              notice={connectInfo.data?.notice}
              self={inCluster && self.data ? { ...self.data, wizardUrl: self.data.wizardUrl && tag(self.data.wizardUrl) } : undefined}
              alreadyConnected={alreadyConnected && { ...alreadyConnected, clusterUrl: alreadyConnected.clusterUrl && tag(alreadyConnected.clusterUrl) }}
              connectedIntent={connectedIntent}
              quiet={!!alertSubject}
              connectedCount={alreadyConnected ? (discovered.data?.connected.length ?? 0) : 0}
              discoverPending={discoverPending}
              clustersUrl={tag(`${appUrl}/clusters`)}
              // Also covers the capabilities query: until it resolves, lane
              // defaults to wizard and Radar does not yet know it is
              // in-cluster, so the CTA would escape before classification.
              selfLoading={inCluster && self.isPending}
              onConnect={startConnect}
              onSelfManaged={() => setSelfManaged(true)}
            />
          </>
        )}
      </DialogPortal>
    </>
  )
}

// The Hub's list renders verbatim — no client-side additions, so the Hub owns
// the wording and can update it without a binary release.
export function assuranceItems(fromHub: string[] | undefined): string[] {
  return fromHub?.length ? fromHub : DEFAULT_ASSURANCES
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
  assurances,
  notice,
  self,
  selfLoading,
  alreadyConnected,
  connectedCount = 0,
  discoverPending = false,
  clustersUrl,
  connectedIntent,
  quiet = false,
  onConnect,
  onSelfManaged,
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
  assurances?: string[]
  notice?: string
  // Present only in-cluster: what this Radar knows about its own install.
  self?: CloudConnectSelf
  // True while in-cluster self-classification is still in flight.
  selfLoading?: boolean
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
  // Opened from a hint and this cluster is already in Radar Cloud: go straight
  // to that alert rule or resource there.
  connectedIntent?: { label: string; href: string } | null
  // Opened from a hint about one issue or resource: the dialog stays about
  // the alert or the team, so it carries no assurance ticks (and so no
  // free-tier line, which belongs to the general pitch).
  quiet?: boolean
  onConnect: () => void
  onSelfManaged: () => void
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
  return (
    <div className="shrink-0 px-8 py-6 bg-theme-base border-t border-theme-border">
      {self && (nkp || ambiguous || gitops) && (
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
          ) : (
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
        {/* Self-Managed, a paid product with its own trial, as a quiet link
            beside the hosted CTA: offered, never competing with it. The X
            closes the dialog, so there is no "Maybe later". */}
        {!(lane === 'driver' && alreadyConnected) && (
          <button
            type="button"
            onClick={onSelfManaged}
            className="whitespace-nowrap text-[12.5px] text-theme-text-secondary underline underline-offset-2 decoration-theme-border hover:text-theme-text-primary transition-colors"
          >
            {SELF_HOST_LABEL}
          </button>
        )}
      </div>
      {/* Mechanics, not marketing: a claim the plan card then fulfils, next
          to the button whose click it de-risks. */}
      {lane === 'driver' && clusterConnected && !alreadyConnected && (
        <p className="mt-2.5 text-[11.5px] leading-relaxed text-theme-text-tertiary">Nothing installs until you approve it.</p>
      )}
      {lane === 'wizard' && self?.ownership === 'helm' && !nkp && (
        <p className="mt-2.5 text-[11.5px] leading-relaxed text-theme-text-tertiary">
          The wizard targets release <code className="font-mono text-[11px] text-theme-text-secondary">{self.release}</code> in
          namespace <code className="font-mono text-[11px] text-theme-text-secondary">{self.namespace}</code>.
        </p>
      )}
      {/* The last attempt's stop, when Radar could not even inspect the
          cluster: the toast that first said so is gone in seconds, and "Try
          again" alone does not say what to try again for. */}
      {lane === 'driver' && prepareError && (
        <p className="mt-2.5 text-[11.5px] leading-relaxed text-amber-600 dark:text-amber-400">
          Radar couldn’t inspect this cluster: {prepareError}
        </p>
      )}
      {/* After an attempt that didn't connect there is no plan card to offer
          the hand-run route, so it is offered here. */}
      {lane === 'driver' && clusterConnected && !alreadyConnected && (prepareFailed || prepareError) && (
        <p className="mt-2.5 text-[11.5px] leading-relaxed text-theme-text-tertiary">
          Rather install it yourself?{' '}
          <a
            href={driverBrowserUrl}
            target="_blank"
            rel="noopener noreferrer"
            className="whitespace-nowrap text-theme-text-secondary underline underline-offset-2 decoration-theme-border hover:text-theme-text-primary"
          >
            Get the Helm commands from Radar Cloud →
          </a>
        </p>
      )}
      {!quiet && (
        <div className="mt-3 flex flex-wrap gap-x-4 gap-y-1.5 text-[11px] text-theme-text-tertiary">
          {assuranceItems(assurances).map((item) => (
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

// Opened from a hint about one issue or resource: the same dialog and footer,
// with a body about what the person asked for instead of the general pitch. It
// says where that runs and why, and nothing about how the connection works;
// the footer carries that for the lane.
function AlertBody({ subject, laterLink }: { subject: CloudAlertSubject; laterLink?: string }) {
  const share = subject.intent === 'share'
  // Share reuses the team dialog: the same resource, a different headline.
  const team = subject.intent === 'team' || share
  const chips = [
    team ? undefined : subject.category,
    `${subject.kind} ${subject.name}`,
    subject.namespace ? `namespace ${subject.namespace}` : undefined,
    subject.context,
  ].filter((c): c is string => !!c)
  const Icon = team ? Users : Bell
  return (
    <div className="px-8 pt-7 pb-4">
      <Eyebrow />
      <h3 className="flex items-center gap-2.5 text-[20px] font-semibold leading-tight tracking-tight text-theme-text-primary mb-4">
        <Icon className="w-5 h-5 shrink-0 text-emerald-600 dark:text-emerald-400" />
        {share ? `Share ${subject.name} with your team` : team ? 'Investigate this with your team' : 'Alert me when this happens again'}
      </h3>
      <div className="card-inner p-3 mb-4">
        <div className="text-[10.5px] font-semibold uppercase tracking-[0.08em] text-theme-text-tertiary mb-2">
          {team ? 'Resource' : 'Alert when'}
        </div>
        <div className="flex flex-wrap gap-1.5">
          {chips.map((chip) => (
            <span key={chip} className="rounded-md bg-theme-elevated px-2 py-0.5 text-[12px] text-theme-text-primary">
              {chip}
            </span>
          ))}
        </div>
      </div>
      {share ? (
        <p className="text-[13.5px] leading-relaxed text-theme-text-secondary">
          In <b className="font-semibold text-theme-text-primary">Radar Cloud</b>, anyone on your team can open this link. They see what
          their RBAC allows.
        </p>
      ) : team ? (
        <p className="text-[13.5px] leading-relaxed text-theme-text-secondary">
          In <b className="font-semibold text-theme-text-primary">Radar Cloud</b>, the investigation runs in your cluster where the whole team
          can see it and pick it up. It starts fresh from the cluster, so it can reach a different conclusion than this local run.
        </p>
      ) : (
        <>
          <p className="text-[13.5px] leading-relaxed text-theme-text-secondary">
            Radar only watches the cluster while it's open. Alerts need something watching around the clock. They run in{' '}
            <b className="font-semibold text-theme-text-primary">Radar Cloud</b>, so you get the alert even when nobody has Radar open.
          </p>
          {subject.issueId && (
            <p className="mt-2.5 text-[12.5px] leading-relaxed text-theme-text-tertiary">
              Radar Cloud opens the rule filled in for this issue; you review it and save.
              {laterLink && (
                <>
                  {' '}
                  <a href={laterLink} target="_blank" rel="noopener noreferrer" className="font-medium text-accent-text hover:underline underline-offset-2">
                    Already use Radar Cloud? Set up this alert
                  </a>
                </>
              )}
            </p>
          )}
        </>
      )}
    </div>
  )
}

// What Radar Cloud adds, as five tiles. Pointing at one (hover, focus or
// click) shows its sentence in the line under the row; leaving keeps the last
// one, so nothing flickers. Alerts and investigations lead: they are the two
// things the OSS binary cannot do at all.
const PITCH_TILES = [
  { icon: Bell, label: 'Alerts', rest: ' to Slack or any webhook. One per failure, not per crash-looping pod.' },
  { icon: Sparkles, label: 'AI investigations', rest: ': root cause with evidence, automatic on alerts or on demand.' },
  { icon: Users, label: 'Your team', rest: ': share any view with just a link, scoped by your existing RBAC.' },
  { icon: Globe, label: 'Every cluster', rest: ': the whole fleet in one view and one MCP endpoint.' },
  { icon: History, label: 'History', rest: ': events and changes kept long after Kubernetes deletes them.' },
]

// The footer's quiet link into the Self-Managed view.
export const SELF_HOST_LABEL = 'Self-host Radar Cloud in your network'

const LINK_QUIET = 'whitespace-nowrap underline underline-offset-2 decoration-theme-border hover:text-theme-text-primary'

function PitchBody({ freeTier }: { freeTier?: string }) {
  const [active, setActive] = useState(0)
  const detailId = useId()
  const tile = PITCH_TILES[active]
  return (
    <div className="px-8 pt-7 pb-5">
      <Eyebrow />
      <h3 className="text-[22px] font-semibold leading-tight tracking-tight text-theme-text-primary mb-3 text-balance">
        Close the laptop. Radar keeps watching.
      </h3>
      <p className="text-[14px] leading-relaxed text-theme-text-secondary mb-5">
        Radar Cloud is the hosted side of Radar, for you and your team. The Radar you&apos;re running{' '}
        <b className="text-theme-text-primary font-semibold">stays free and open source, always.</b>
      </p>
      <ul className="grid grid-cols-3 gap-2 min-[480px]:grid-cols-5">
        {PITCH_TILES.map(({ icon: Icon, label }, i) => {
          const on = i === active
          return (
            <li key={label}>
              <button
                type="button"
                aria-controls={detailId}
                aria-pressed={on}
                onMouseEnter={() => setActive(i)}
                onFocus={() => setActive(i)}
                onClick={() => setActive(i)}
                className={`flex h-full w-full flex-col items-center gap-2 rounded-[10px] border px-1.5 pt-3.5 pb-3 text-center transition-colors focus:outline-none focus-visible:ring-2 focus-visible:ring-emerald-500/50 ${on ? 'border-emerald-500/60 bg-emerald-500/[0.08]' : 'border-theme-border bg-theme-surface hover:bg-theme-hover'}`}
              >
                <span
                  className={`flex h-9 w-9 items-center justify-center rounded-full transition-colors ${on ? 'bg-emerald-500 text-emerald-950' : 'bg-emerald-500/10 text-emerald-600 dark:text-emerald-400'}`}
                >
                  <Icon className="h-[18px] w-[18px]" aria-hidden />
                </span>
                <span className="flex min-h-[30px] items-center text-[12.5px] font-medium leading-tight text-theme-text-primary">
                  {label}
                </span>
              </button>
            </li>
          )
        })}
      </ul>
      <div id={detailId} aria-live="polite" className="relative mt-3 rounded-[10px] border border-theme-border bg-theme-elevated px-4 py-3">
        {/* The caret points at the selected tile on the five-column row; on
            the narrow three-column wrap it has no single place to point. */}
        <span
          aria-hidden
          className="absolute -top-[6px] hidden h-[11px] w-[11px] rotate-45 border-l border-t border-theme-border bg-theme-elevated min-[480px]:block"
          style={{
            left: `calc((100% - 32px) / 5 * ${active} + 8px * ${active} + (100% - 32px) / 10 - 6px)`,
            transition: prefersReducedMotion() ? undefined : `left ${DURATION_HOVER_REVEAL_IN}ms ${CSS_EASE}`,
          }}
        />
        <p className="text-[13px] leading-relaxed text-theme-text-secondary">
          <span className="font-medium text-theme-text-primary">{tile.label}</span>
          {tile.rest}
        </p>
      </div>
      <CostAndHow freeTier={freeTier} />
    </div>
  )
}

// Cost first: it is why most people open this.
function CostAndHow({ freeTier }: { freeTier?: string }) {
  const [open, setOpen] = useState(false)
  const id = useId()
  // Hub-served prose fragment; the compiled fallback carries the same
  // staleness trade as DEFAULT_ASSURANCES (rendered only when the Hub is
  // unreachable or predates the field).
  const freeLine = freeTier || 'free for 3 clusters'
  return (
    <>
      {/* Underlined on purpose: next to the tiles, a plain label reads as one
          more piece of the pitch rather than something to open. */}
      <button
        type="button"
        onClick={() => setOpen((v) => !v)}
        aria-expanded={open}
        aria-controls={id}
        className="flex items-center gap-1.5 mt-5 text-[12.5px] text-theme-text-secondary underline underline-offset-2 decoration-theme-border hover:text-theme-text-primary transition-colors"
      >
        <CollapseChevron open={open} className="w-3.5 h-3.5" />
        What it costs and how it works
      </button>
      <Collapse open={open}>
        <div id={id} className="pt-3 pb-1 pl-[18px] space-y-2.5 text-[12.5px] leading-relaxed text-theme-text-secondary">
          <p>
            <span className="font-medium text-theme-text-primary">Radar Cloud is {freeLine}</span>, including 100
            investigations a month. Paid plans add investigations for every cluster, optional $1 overage, and SSO, SCIM
            and audit logs.{' '}
            <a href={PRICING_URL} target="_blank" rel="noopener noreferrer" className={LINK_QUIET}>See pricing →</a>
          </p>
          <p>
            Radar runs in your cluster and connects out to Radar Cloud, so there&apos;s no ingress to open. People see
            only what their permissions allow.
          </p>
          <p>
            In our public benchmark, the same agent diagnosed faults 3× faster on average with Radar than with plain
            kubectl.{' '}
            <a href={BENCHMARK_URL} target="_blank" rel="noopener noreferrer" className={LINK_QUIET}>See the benchmarks →</a>
          </p>
          <p>
            Built in the open by Skyhook, a CNCF Silver member.{' '}
            <a href={ABOUT_URL} target="_blank" rel="noopener noreferrer" className={LINK_QUIET}>Meet us →</a>
          </p>
        </div>
      </Collapse>
    </>
  )
}
