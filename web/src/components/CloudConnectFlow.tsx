import { type ReactNode, useEffect, useRef, useState } from 'react'
import { useMutation } from '@tanstack/react-query'
import { AlertTriangle, ArrowUpRight, Check, Copy, ExternalLink, GitBranch, Info, Loader2, ShieldAlert, X } from 'lucide-react'
import { type AdminNoteContext, type BlockedExit, composeAdminNote, composeFailureNote, needsAdminHandoff, trimRefusal } from './cloudConnectHandoff'
import { copyText } from '@skyhook-io/k8s-ui/utils/clipboard'
import { parseContextName } from '@skyhook-io/k8s-ui/utils/context-name'
import { Collapse, CollapseChevron } from '@skyhook-io/k8s-ui/components/ui/Collapse'
import { Tooltip } from './ui/Tooltip'
import {
  ApiError,
  cancelCloudInstall,
  type CloudInstallBlocked,
  type CloudInstallRecoveryGuidance,
  type CloudInstallConnected,
  type CloudInstallStage,
  type CloudInstallStatus,
  dismissCloudInstall,
  startCloudInstall,
} from '../api/client'
import { showApiError } from './ui/Toast'

// The driver-lane connect flow rendered inside the Cloud funnel modal. The
// flow itself is server-owned (it survives modal close and page reloads);
// this component only renders the observed status and issues transitions.
export function CloudConnectFlow({
  status: observed,
  blocked,
  exit,
  where,
  onStatus,
  onExit,
  tagUrl = (url) => url,
  connectedAction,
  selfInstallUrl,
}: {
  status: CloudInstallStatus
  blocked: CloudInstallBlocked | null
  exit: BlockedExit
  // Marks the Hub approval link with which hint opened the dialog, so the
  // page the person opens can say where they came from.
  tagUrl?: (url: string) => string
  // What the person came to do once the cluster is in Radar Cloud (set up an
  // alert, open a resource with the team), offered as the connected card's
  // main action.
  connectedAction?: (connected: CloudInstallConnected) => { label: string; href: string } | null
  // Radar Cloud sign-up, whose connect page gives the Helm commands to run by
  // hand: offered on the plan card to someone who would rather not let this
  // Radar install anything.
  selfInstallUrl?: string
  // Which cluster this is, for the note a blocked person hands to an admin.
  where?: AdminNoteContext
  // Push a mutation's status response into the shared query state.
  onStatus: (st: CloudInstallStatus) => void
  // Leave the flow view (back to the pitch, or close after dismiss).
  onExit: () => void
}) {
  if (blocked) {
    return <BlockedView blocked={blocked} exit={exit} where={where} onExit={onExit} />
  }

  const status: CloudInstallStatus = {
    ...observed,
    ...(observed.connectUrl && { connectUrl: tagUrl(observed.connectUrl) }),
    ...(observed.connected?.clusterUrl && {
      connected: { ...observed.connected, clusterUrl: tagUrl(observed.connected.clusterUrl) },
    }),
  }

  switch (status.state) {
    case 'preparing':
      return <PreparingCard step={status.prepareStep} context={where?.context} />
    case 'ready':
      return <PlanCard status={status} onStatus={onStatus} onExit={onExit} tagUrl={tagUrl} selfInstallUrl={selfInstallUrl} />
    case 'starting':
    case 'awaiting_approval':
      return <ApprovalCard status={status} onStatus={onStatus} />
    case 'blocked':
      return null
    case 'provisioning':
    case 'waiting_tunnel':
      return <ProgressCard status={status} onStatus={onStatus} />
    case 'connected':
      return (
        <ConnectedCard
          status={status}
          onStatus={onStatus}
          onExit={onExit}
          action={status.connected && connectedAction ? connectedAction(status.connected) : null}
        />
      )
    case 'failed':
      return <FailedCard status={status} where={where} onStatus={onStatus} onExit={onExit} />
    default:
      return null
  }
}

function BlockedView({
  blocked,
  exit,
  where,
  onExit,
}: {
  blocked: CloudInstallBlocked
  exit: BlockedExit
  where?: AdminNoteContext
  onExit: () => void
}) {
  const copy = blockedCopy(blocked, exit)
  // The person who can act is usually not the one reading this card. What
  // they need is an ask with the link and the evidence — not the card's
  // second-person explanation — so the note is composed on its own; the
  // CopyForAdmin action previews exactly what will be copied.
  const note = composeAdminNote(blocked, exit, where)
  const icon =
    blocked.reason === 'gitops' ? (
      <GitBranch className="w-4 h-4 shrink-0 mt-0.5 text-emerald-600 dark:text-emerald-400" />
    ) : blocked.reason === 'preflight' ? (
      <ShieldAlert className="w-4 h-4 shrink-0 mt-0.5 text-amber-500" />
    ) : (
      <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5 text-amber-500" />
    )
  return (
    <div className="px-8 pt-6 pb-5">
      <div className="card-inner-lg flex gap-2.5">
        {icon}
        <div className="min-w-0 space-y-3">
          <div className="text-[13px] font-semibold text-theme-text-primary">{copy.title}</div>
          <BlockedSection label="What Radar tried">{copy.tried}</BlockedSection>
          <BlockedSection label="Why it stopped">
            {copy.why}
            {blocked.blocking && blocked.blocking.length > 0 && <BlockingLines lines={blocked.blocking} />}
          </BlockedSection>
          <BlockedSection label="What to do">{copy.next}</BlockedSection>
        </div>
      </div>
      <div className="relative mt-4 flex items-center gap-4">
        <a
          href={exit.href}
          target="_blank"
          rel="noopener noreferrer"
          className="px-5 py-2 rounded-[10px] bg-emerald-500 hover:bg-emerald-400 text-emerald-950 text-[13.5px] font-bold shadow-[0_0_22px_rgba(16,185,129,0.35)] hover:shadow-[0_0_30px_rgba(16,185,129,0.5)] hover:-translate-y-px transition-all"
        >
          {exit.label}
        </a>
        <CopyForAdmin note={note} />
        <button
          onClick={onExit}
          className="ml-auto text-[12.5px] text-theme-text-tertiary hover:text-theme-text-primary transition-colors"
        >
          Back
        </button>
      </div>
    </div>
  )
}

// The person who can act is usually not the one reading a stop card. This
// hands them the composed note: a preview panel on hover or focus (card-wide,
// on the elevated surface, sized to the note — a block of text laid over the
// card, not a hint), and when the clipboard is refused the panel pins open
// with the note selected so copying is one keystroke.
function CopyForAdmin({ note }: { note: string }) {
  const [copied, setCopied] = useState<'idle' | 'done' | 'failed'>('idle')
  const [previewing, setPreviewing] = useState(false)
  const [pinned, setPinned] = useState(false)
  const noteRef = useRef<HTMLPreElement | null>(null)
  const panelRef = useRef<HTMLDivElement | null>(null)
  // The panel is anchored above the action row inside the dialog's scroll
  // area. A hover panel taller than the room visible above the row is only
  // partly on screen, and scrolling to see the rest moves it out from under
  // the pointer and closes it. So the ceiling is measured — the row's
  // distance from the visible top of the scroller — rather than guessed. A
  // normal note fits and shows whole; only a longer one scrolls inside.
  const [maxHeight, setMaxHeight] = useState<number>()
  const shown = previewing || pinned
  useEffect(() => {
    if (!shown) return
    const wrapper = panelRef.current
    // The positioned ancestor the panel is anchored to — the action row.
    const row = wrapper?.offsetParent as HTMLElement | null | undefined
    const scroller = row?.closest<HTMLElement>('.overflow-y-auto')
    if (!wrapper || !row || !scroller) return
    const visibleRoom = row.getBoundingClientRect().top - scroller.getBoundingClientRect().top
    const gap = wrapper.getBoundingClientRect().bottom - (wrapper.firstElementChild?.getBoundingClientRect().bottom ?? 0)
    setMaxHeight(Math.max(96, Math.floor(visibleRoom - gap - 8)))
  }, [shown])
  // Leaving closes on a short delay that entering the panel cancels, so the
  // pointer can cross the row's own space on its way up into the panel.
  const closeTimer = useRef<number | undefined>(undefined)
  const enter = () => {
    window.clearTimeout(closeTimer.current)
    setPreviewing(true)
  }
  const leave = () => {
    window.clearTimeout(closeTimer.current)
    closeTimer.current = window.setTimeout(() => setPreviewing(false), 200)
  }
  useEffect(() => () => window.clearTimeout(closeTimer.current), [])
  const copy = () => {
    // copyText also serves Radar on a plain-HTTP non-loopback address, where
    // the async Clipboard API is missing and the legacy command still works.
    void copyText(note).then((ok) => {
      setCopied(ok ? 'done' : 'failed')
      if (ok) setTimeout(() => setCopied('idle'), 2000)
      else setPinned(true)
    })
  }
  // The panel may not be mounted when the clipboard refuses (the pointer has
  // left the button), so the selection waits for the pinned render.
  useEffect(() => {
    if (!pinned) return
    const pre = noteRef.current
    const selection = window.getSelection()
    if (!pre || !selection) return
    selection.removeAllRanges()
    const range = document.createRange()
    range.selectNodeContents(pre)
    selection.addRange(range)
  }, [pinned])
  return (
    // Hover is tracked on this wrapper, which contains the panel, and the
    // gap between button and panel is padding rather than margin, so moving
    // the pointer up into the panel (to scroll a long note) never counts as
    // leaving.
    <span className="contents" onMouseEnter={enter} onMouseLeave={leave}>
      {shown && (
        <div ref={panelRef} className="absolute inset-x-0 bottom-full z-20 pb-3">
        <div
          id="admin-note-preview"
          role="tooltip"
          style={maxHeight ? { maxHeight } : undefined}
          className="flex flex-col rounded-xl border border-theme-border bg-theme-elevated p-4 shadow-theme-lg"
        >
          <div className="mb-1.5 flex items-center justify-between text-[10.5px] font-semibold uppercase tracking-wide text-theme-text-tertiary">
            <span>{pinned ? 'Select and copy' : 'What gets copied'}</span>
            {pinned && (
              <button
                type="button"
                onClick={() => {
                  setPinned(false)
                  setCopied('idle')
                }}
                aria-label="Close"
                className="rounded p-0.5 text-theme-text-tertiary hover:text-theme-text-primary transition-colors"
              >
                <X className="w-3 h-3" />
              </button>
            )}
          </div>
          <pre
            ref={noteRef}
            className="min-h-0 select-text overflow-y-auto whitespace-pre-wrap break-words font-mono text-[11px] leading-relaxed text-theme-text-primary"
          >
            {note}
          </pre>
        </div>
        </div>
      )}
      <button
        type="button"
        onClick={copy}
        onFocus={() => setPreviewing(true)}
        onBlur={() => setPreviewing(false)}
        aria-describedby={shown ? 'admin-note-preview' : undefined}
        className="inline-flex items-center gap-1.5 text-[12.5px] text-theme-text-secondary hover:text-theme-text-primary transition-colors"
      >
        {copied === 'done' ? (
          <>
            <Check className="w-3.5 h-3.5 text-emerald-600 dark:text-emerald-400" /> Copied
          </>
        ) : copied === 'failed' ? (
          'Couldn’t copy — the note is selected above, press ⌘C / Ctrl+C'
        ) : (
          <>
            <Copy className="w-3.5 h-3.5" /> Copy for a cluster admin
          </>
        )}
      </button>
    </span>
  )
}

function BlockedSection({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div>
      <div className="text-[10.5px] font-semibold uppercase tracking-wide text-theme-text-tertiary">{label}</div>
      <div className="mt-0.5 text-[12px] leading-relaxed text-theme-text-secondary">{children}</div>
    </div>
  )
}

// Each line is a Go error chain; the card shows what was attempted and why
// it was refused, with the whole chain a hover away.
function BlockingLines({ lines }: { lines: string[] }) {
  return (
    <ul className="mt-1.5 space-y-1 text-[11.5px] text-theme-text-tertiary">
      {lines.map((line) => {
        const shown = trimRefusal(line)
        return (
          <li key={line} className="flex items-start gap-1.5">
            <span className="mt-[6px] w-1 h-1 rounded-full bg-amber-500 shrink-0" />
            <Tooltip
              content={line}
              position="bottom"
              className="max-w-md whitespace-normal"
              // Off when the trim only added the period, so the hover never repeats the line.
              disabled={shown === line.trim().replace(/\.?$/, '.')}
            >
              <span>{shown}</span>
            </Tooltip>
          </li>
        )
      })}
    </ul>
  )
}

// The blocked card stands in for the plan card the person never saw, so it
// carries what Radar did first, then why it stopped, then the way forward.
// Three short labeled parts, not one paragraph. Every card ends the same way
// — an admin with cluster access, in Radar Cloud — and the exit says whether
// that is a deep-linked install command or Radar Cloud itself.
function blockedCopy(blocked: CloudInstallBlocked, exit: BlockedExit): { title: string; tried: ReactNode; why: ReactNode; next: ReactNode } {
  const a = blocked.attempted
  const release = a && (
    <>
      release <code className="font-mono text-[11px] text-theme-text-primary">{a.release}</code> in namespace{' '}
      <code className="font-mono text-[11px] text-theme-text-primary">{a.namespace}</code>
    </>
  )
  const operation = a?.mode === 'adopt' ? 'a Helm upgrade of your existing' : 'a fresh Helm install of'
  // What Radar did is told by the stage it reached, not by the plan it had:
  // a target can be known from discovery before any chart was rendered or
  // dry-run, and the card must not claim work that did not happen.
  const tried =
    !a ? (
      <>Radar was looking for an existing Radar install in this cluster, as your kubeconfig identity. Nothing was changed.</>
    ) : a.mode === 'gitops' ? (
      <>Radar found {release} and traced how it is managed before planning anything. Nothing was changed.</>
    ) : a.stage === 'inspect' ? (
      a.mode === 'adopt' ? (
        <>
          Radar found {release} and was reading its Helm state, as your kubeconfig identity, before planning anything.
          Nothing was changed.
        </>
      ) : (
        <>
          Radar found no Radar running anywhere in this cluster and was checking Helm’s release records in namespace{' '}
          <code className="font-mono text-[11px] text-theme-text-primary">{a.namespace}</code>, as your kubeconfig
          identity, before planning anything. Nothing was changed.
        </>
      )
    ) : a.stage === 'prepare' ? (
      <>
        Radar planned {operation} {release} with the Cloud connection enabled and was preparing the chart, as your
        kubeconfig identity. Nothing was changed.
      </>
    ) : (
      <>
        Radar prepared {operation} {release} with the Cloud connection enabled, and dry-ran it against the cluster as
        your kubeconfig identity. Nothing was changed.
      </>
    )

  // Where the exit is an install command, Radar Cloud confirms the cluster name (prefilled from the context)
  // first, then shows the instructions — say so, rather than promising a
  // command on the next screen.
  const installNext = (
    <>
      Have an admin with cluster access get the install command from Radar Cloud: it confirms the cluster name, then
      shows the Helm, Argo CD or Flux instructions to review before running.
    </>
  )
  const genericNext = (
    <>
      Have an admin with cluster access resolve the issue above, then connect — or recover — this cluster from Radar
      Cloud.
    </>
  )
  const unknownNext = (
    <>
      Have an admin with cluster access connect it from Radar Cloud.{' '}
      {a?.partialScan ? (
        <>
          Radar could only check namespace{' '}
          <code className="font-mono text-[11px] text-theme-text-primary">{a.namespace}</code> for an existing install,
          so they should check the rest of the cluster first.
        </>
      ) : (
        <>Radar couldn’t tell whether it is already installed here, so they should check first.</>
      )}
    </>
  )

  if (blocked.reason === 'gitops') {
    return {
      title: 'This install is managed by GitOps',
      tried,
      why: blocked.message,
      next: exit.install ? (
        <>
          Have an admin with repo access get the values patch from Radar Cloud: it confirms the cluster name, then shows
          the patch for your controller and the one command that creates the token Secret.
        </>
      ) : (
        genericNext
      ),
    }
  }
  if (blocked.reason === 'unsupported') {
    return { title: 'Radar can’t connect this cluster from here', tried, why: blocked.message, next: genericNext }
  }
  // Fresh offered on "nothing running" alone: say what was not confirmed.
  const unconfirmedNext = (
    <>
      An admin with cluster access should confirm nothing is installed — Radar couldn’t read Helm’s release records —
      then get the install command from Radar Cloud: it confirms the cluster name, then shows the Helm, Argo CD or Flux
      instructions to review before running.
    </>
  )
  const next = exit.install ? (a?.releaseUnread ? unconfirmedNext : installNext) : unknownNext
  switch (blocked.cause) {
    case 'permissions':
      return {
        title: 'Your Kubernetes identity can’t do this install',
        tried,
        why: 'Your credentials lack permissions this needs (below). Anyone with them can complete this exact install.',
        next,
      }
    case 'verification':
      return {
        title: 'This version of Radar can’t install this chart version from here',
        tried,
        why: 'The chart renders something this Radar build can’t check before applying, so it won’t install it unseen. A limitation of this Radar, not of your cluster or your access.',
        next,
      }
    default:
      return {
        title: 'The cluster blocked part of this install',
        tried,
        why: 'The cluster refused: something already there conflicts with the install, or a policy rejects it. More permission wouldn’t change that.',
        next: exit.install ? (
          <>
            Once the refusals above are resolved, have an admin with cluster access get the install command from Radar
            Cloud: it confirms the cluster name, then shows the Helm, Argo CD or Flux instructions to review before
            running.
          </>
        ) : (
          next
        ),
      }
  }
}

function PlanCard({
  status,
  onStatus,
  onExit,
  tagUrl,
  selfInstallUrl,
}: {
  status: CloudInstallStatus
  onStatus: (st: CloudInstallStatus) => void
  onExit: () => void
  tagUrl: (url: string) => string
  selfInstallUrl?: string
}) {
  const plan = status.plan
  const [clusterName, setClusterName] = useState(plan?.defaultClusterName ?? '')
  const [acceptAdoption, setAcceptAdoption] = useState(false)
  const [ackUncertainty, setAckUncertainty] = useState(false)
  const [ackShared, setAckShared] = useState(false)
  const [notesOpen, setNotesOpen] = useState(false)

  // The approval tab is opened synchronously by the click below (popup
  // blockers reject window.open from an async callback) and navigated once the
  // Hub returns the URL. A blocked or closed tab degrades to "Open again".
  const approvalTab = useRef<Window | null>(null)
  const start = useMutation({
    mutationFn: () =>
      startCloudInstall({
        flowId: status.flowId ?? '',
        clusterName,
        acceptAdoption,
        acknowledgeIncompleteDiscovery: ackUncertainty,
        acknowledgeSharedListener: ackShared,
      }),
    onSuccess: (st) => {
      // Only navigate to an approval the server still considers live. A cancel
      // from another tab (or a server-side failure) can land while start is in
      // flight, and opening its connectUrl anyway would present an approvable
      // request for a flow the user already stopped.
      if (st.connectUrl && st.state === 'awaiting_approval') {
        const connectUrl = tagUrl(st.connectUrl)
        if (approvalTab.current && !approvalTab.current.closed) {
          approvalTab.current.location.href = connectUrl
        } else {
          window.open(connectUrl, '_blank', 'noopener')
        }
      } else {
        approvalTab.current?.close()
      }
      approvalTab.current = null
      onStatus(st)
    },
    onError: () => {
      approvalTab.current?.close()
      approvalTab.current = null
    },
    meta: { errorMessage: 'Could not start the Cloud connection' },
  })
  const discard = useMutation({
    mutationFn: () => cancelCloudInstall(status.flowId ?? ''),
    onSuccess: (st) => {
      onStatus(st)
      onExit()
    },
    meta: { errorMessage: 'Could not discard the connection plan' },
  })

  if (!plan) return null
  const adopt = plan.mode === 'adopt'
  const startDisabled =
    start.isPending ||
    (adopt && !acceptAdoption) ||
    (!!plan.uncertainty && !ackUncertainty) ||
    (!!plan.sharedListener && !ackShared)

  return (
    <div className="px-8 pt-6 pb-5">
      <h4 className="text-[15px] font-semibold text-theme-text-primary mb-3">
        {adopt ? 'Adopt and connect this cluster' : 'Connect this cluster'}
      </h4>
      <div className="card-inner-lg space-y-1.5 text-[12px] text-theme-text-secondary">
        <PlanRow label="Kubernetes context" value={plan.contextName} mono />
        <PlanRow label="Target" value={`namespace ${plan.namespace} · release ${plan.release}`} mono />
        {adopt ? (
          <>
            <PlanRow label="Action" value="Atomically upgrade and connect the existing Helm release" />
            <PlanRow label="Chart" value={`${plan.currentChartVersion} → ${plan.targetChartVersion}`} mono />
            <PlanRow
              label="If anything fails"
              value={`Helm rolls back to the pre-adoption release (revision ${plan.currentRevision})`}
            />
          </>
        ) : (
          <>
            <PlanRow label="Action" value="Install a new connected Radar release" />
            <PlanRow label="Chart" value={`${plan.targetChartVersion} (Radar ${plan.targetAppVersion})`} mono />
          </>
        )}
        {plan.currentImageTag && (
          <PlanRow
            label="Note"
            value={`Pinned image.tag "${plan.currentImageTag}" will be cleared so the chart's stable Radar runs`}
          />
        )}
        {plan.preservedImageRepository && (
          <PlanRow label="Image repository" value={`${plan.preservedImageRepository} (preserved)`} mono />
        )}
      </div>

      {/* Advisories come from the preflight in CLI prose (long, and usually the
          benign "namespace doesn't exist yet" note on a fresh install). Keep
          their presence visible so nobody approves blind, but don't let the
          wall of text bury the decision. */}
      {plan.advisories && plan.advisories.length > 0 && (
        <div className="mt-2.5">
          <button
            type="button"
            onClick={() => setNotesOpen((v) => !v)}
            aria-expanded={notesOpen}
            className="flex items-center gap-1.5 text-[11.5px] text-theme-text-tertiary hover:text-theme-text-primary transition-colors"
          >
            <CollapseChevron open={notesOpen} className="w-3.5 h-3.5" />
            <Info className="w-3.5 h-3.5 shrink-0" />
            {plan.advisories.length === 1 ? '1 preflight note' : `${plan.advisories.length} preflight notes`}
          </button>
          <Collapse open={notesOpen}>
            <ul className="mt-1.5 space-y-1.5 pl-5">
              {plan.advisories.map((note) => (
                <li key={note} className="text-[11.5px] leading-snug text-theme-text-tertiary">
                  {note}
                </li>
              ))}
            </ul>
          </Collapse>
        </div>
      )}

      <label className="mt-3.5 block">
        <span className="text-[11.5px] font-medium text-theme-text-secondary">Cluster name in Radar</span>
        <input
          value={clusterName}
          onChange={(e) => setClusterName(e.target.value)}
          maxLength={80}
          className="mt-1 w-full px-2.5 py-1.5 rounded-md bg-theme-elevated border border-theme-border text-[13px] text-theme-text-primary focus:outline-none focus:border-emerald-500/60"
        />
      </label>

      {plan.sharedListener && (
        <ConsentRow checked={ackShared} onChange={setAckShared} tone="amber">
          This Radar answers beyond localhost, so anyone who can open this page could connect this cluster to
          their own Radar organization. Continue anyway.
        </ConsentRow>
      )}

      {plan.uncertainty && (
        <ConsentRow checked={ackUncertainty} onChange={setAckUncertainty} tone="amber">
          {plan.uncertainty} Continue with this target anyway.
        </ConsentRow>
      )}
      {adopt && (
        <ConsentRow checked={acceptAdoption} onChange={setAcceptAdoption} tone="emerald">
          Upgrade and connect the existing Radar installation. Sign-in and final approval happen in the
          browser before anything changes.
        </ConsentRow>
      )}

      <div className="mt-4 flex items-center gap-4">
        <button
          onClick={() => {
            // 'noopener' in the features string makes window.open return null,
            // which would lose the handle this pre-open exists to keep — sever
            // opener on the handle instead.
            const tab = window.open('about:blank', '_blank')
            if (tab) tab.opener = null
            approvalTab.current = tab
            start.mutate()
          }}
          disabled={startDisabled}
          className="px-5 py-2 rounded-[10px] bg-emerald-500 hover:bg-emerald-400 disabled:opacity-50 disabled:cursor-not-allowed text-emerald-950 text-[13px] font-bold transition-all"
        >
          {start.isPending ? 'Starting…' : 'Continue in browser'}
        </button>
        {/* Disabled while start is in flight: cancelling there only marks the
            server flow canceling, and start's own success would still land
            afterwards — reopening the approval tab and overwriting the newer
            status with a stale one. */}
        <button
          onClick={() => discard.mutate()}
          disabled={start.isPending || discard.isPending}
          className="text-[12.5px] text-theme-text-tertiary hover:text-theme-text-primary disabled:opacity-50 disabled:cursor-not-allowed transition-colors"
        >
          Cancel
        </button>
      </div>
      {/* Radar has no Hub identity here — that is what the device flow is for —
       *  so this cannot assert whether an account already exists. Phrased to
       *  read correctly for a returning operator and a first-time one alike. */}
      <p className="mt-2.5 text-[11px] text-theme-text-tertiary">
        Nothing is installed yet. You'll approve this cluster in the browser, creating your account and
        organization first if you don't have one.{' '}
        {adopt ? 'Then your existing Radar is upgraded and connected.' : 'Then Radar is installed in your cluster.'}
      </p>
      {selfInstallUrl && (
        <p className="mt-4 border-t border-theme-border pt-4 text-[11.5px] leading-relaxed text-theme-text-tertiary">
          Rather install it yourself?{' '}
          <a
            href={selfInstallUrl}
            target="_blank"
            rel="noopener noreferrer"
            className="whitespace-nowrap text-theme-text-secondary underline underline-offset-2 decoration-theme-border hover:text-theme-text-primary"
          >
            Get the Helm commands from Radar Cloud →
          </a>
        </p>
      )}
    </div>
  )
}

function PlanRow({ label, value, mono }: { label: string; value: string; mono?: boolean }) {
  return (
    <div className="flex gap-2">
      <span className="w-[130px] shrink-0 text-theme-text-tertiary">{label}</span>
      <span className={`min-w-0 text-theme-text-primary ${mono ? 'font-mono text-[11.5px]' : ''}`}>{value}</span>
    </div>
  )
}

function ConsentRow({
  checked,
  onChange,
  tone,
  children,
}: {
  checked: boolean
  onChange: (v: boolean) => void
  tone: 'emerald' | 'amber'
  children: ReactNode
}) {
  return (
    <label className="mt-3 flex items-start gap-2 cursor-pointer">
      <input
        type="checkbox"
        checked={checked}
        onChange={(e) => onChange(e.target.checked)}
        className={tone === 'amber' ? 'mt-0.5 accent-amber-500' : 'mt-0.5 accent-emerald-500'}
      />
      <span className="text-[11.5px] leading-snug text-theme-text-secondary">{children}</span>
    </label>
  )
}

function ApprovalCard({ status, onStatus }: { status: CloudInstallStatus; onStatus: (st: CloudInstallStatus) => void }) {
  const cancel = useCancelButton(status, onStatus)
  const starting = status.state === 'starting'
  return (
    <div className="px-8 pt-6 pb-5">
      <div className="flex items-center gap-2.5 mb-3">
        <Loader2 className="w-4 h-4 animate-spin text-emerald-600 dark:text-emerald-400" />
        <h4 className="text-[15px] font-semibold text-theme-text-primary">
          {starting ? 'Opening the approval page…' : 'Waiting for browser approval'}
        </h4>
      </div>
      <p className="text-[12.5px] leading-relaxed text-theme-text-secondary mb-3.5">
        Approve connecting <b className="text-theme-text-primary">{status.clusterName}</b> in the browser tab.
        Sign-in and org setup happen there too, and this screen advances automatically.
      </p>
      {status.connectUrl && (
        <div className="card-inner flex items-center gap-2">
          <span className="flex-1 min-w-0 truncate font-mono text-[11px] text-theme-text-tertiary">
            {status.connectUrl}
          </span>
          <button
            onClick={() => window.open(status.connectUrl, '_blank', 'noopener')}
            className="shrink-0 flex items-center gap-1 text-[11.5px] font-semibold text-emerald-600 dark:text-emerald-400 hover:underline underline-offset-2"
          >
            Open again <ExternalLink className="w-3 h-3" />
          </button>
        </div>
      )}
      <div className="mt-4">{cancel}</div>
    </div>
  )
}

type StepState = 'done' | 'active' | 'todo'

function StepList({ steps }: { steps: Array<{ label: string; state: StepState }> }) {
  return (
    <ul className="space-y-2.5">
      {steps.map((step) => (
        <li key={step.label} className="flex items-center gap-2.5 text-[12.5px]">
          {step.state === 'done' ? (
            <Check className="w-4 h-4 text-emerald-600 dark:text-emerald-400" />
          ) : step.state === 'active' ? (
            <Loader2 className="w-4 h-4 animate-spin text-emerald-600 dark:text-emerald-400" />
          ) : (
            <span className="w-4 h-4 grid place-items-center">
              <span className="w-1.5 h-1.5 rounded-full bg-theme-border" />
            </span>
          )}
          <span className={step.state === 'todo' ? 'text-theme-text-tertiary' : 'text-theme-text-secondary'}>
            {step.label}
          </span>
        </li>
      ))}
    </ul>
  )
}

const PREPARE_STEPS: Array<{ stage: CloudInstallStage; label: string }> = [
  { stage: 'inspect', label: 'Looking for an existing Radar install' },
  { stage: 'prepare', label: 'Preparing the Radar Helm chart' },
  { stage: 'preflight', label: 'Checking your permissions with a dry run' },
]

// Before the first status poll answers (or from a server that does not
// report steps) the first check is the one shown as running.
export function PreparingCard({ step, context }: { step?: CloudInstallStage; context?: string }) {
  const current = Math.max(0, PREPARE_STEPS.findIndex((s) => s.stage === step))
  return (
    <div className="px-8 pt-6 pb-5">
      <h4 className="text-[15px] font-semibold text-theme-text-primary mb-3.5 break-words">
        Checking{' '}
        {context ? (
          <Tooltip content={context} position="bottom">
            <span>{parseContextName(context).clusterName}</span>
          </Tooltip>
        ) : (
          'this cluster'
        )}
      </h4>
      <StepList
        steps={PREPARE_STEPS.map((s, i) => ({
          label: s.label,
          state: i < current ? 'done' : i === current ? 'active' : 'todo',
        }))}
      />
      <p className="mt-4 text-[11px] text-theme-text-tertiary">
        Nothing is installed in this step. You’ll see the plan before anything changes.
      </p>
    </div>
  )
}

function ProgressCard({ status, onStatus }: { status: CloudInstallStatus; onStatus: (st: CloudInstallStatus) => void }) {
  const provisioning = status.state === 'provisioning'
  const cancel = useCancelButton(status, onStatus)
  const steps: Array<{ label: string; state: StepState }> = [
    { label: 'Approved in browser', state: 'done' },
    { label: `Installing Radar (namespace ${status.plan?.namespace ?? 'radar'})`, state: provisioning ? 'active' : 'done' },
    { label: 'Waiting for Radar to connect to Cloud', state: provisioning ? 'todo' : 'active' },
  ]
  return (
    <div className="px-8 pt-6 pb-5">
      <h4 className="text-[15px] font-semibold text-theme-text-primary mb-3.5">
        Connecting {status.clusterName}
      </h4>
      <StepList steps={steps} />
      <div className="mt-4">
        {provisioning ? (
          <p className="text-[11px] text-theme-text-tertiary">
            Installing. This step completes atomically and can’t be canceled midway.
          </p>
        ) : (
          cancel
        )}
      </div>
    </div>
  )
}

function useCancelButton(status: CloudInstallStatus, onStatus: (st: CloudInstallStatus) => void) {
  const cancel = useMutation({
    mutationFn: () => cancelCloudInstall(status.flowId ?? ''),
    onSuccess: onStatus,
    meta: { errorMessage: 'Could not cancel the connection' },
  })
  return (
    <button
      onClick={() => cancel.mutate()}
      disabled={cancel.isPending}
      className="flex items-center gap-1 text-[12px] text-theme-text-tertiary hover:text-theme-text-primary transition-colors disabled:opacity-50"
    >
      <X className="w-3.5 h-3.5" /> Cancel connection
    </button>
  )
}

function ConnectedCard({
  status,
  onStatus,
  onExit,
  action,
}: {
  status: CloudInstallStatus
  onStatus: (st: CloudInstallStatus) => void
  onExit: () => void
  action?: { label: string; href: string } | null
}) {
  const dismiss = useDismiss(status, onStatus, onExit)
  const connected = status.connected
  if (!connected) return null
  return (
    <div className="px-8 pt-6 pb-5">
      <div className="flex items-center gap-2.5 mb-3">
        <span className="w-7 h-7 rounded-full bg-emerald-500/20 grid place-items-center">
          <Check className="w-4 h-4 text-emerald-600 dark:text-emerald-400" />
        </span>
        <h4 className="text-[15px] font-semibold text-theme-text-primary">
          {status.clusterName} is connected to Radar Cloud
        </h4>
      </div>
      <p className="text-[12.5px] leading-relaxed text-theme-text-secondary mb-4">
        Radar is live in the cluster and connected to Radar Cloud. The Radar you're running keeps working,
        and the cluster is now also reachable for your team at one URL.
      </p>
      <div className="flex items-center gap-4 mb-4">
        <a
          href={action?.href ?? connected.clusterUrl}
          target="_blank"
          rel="noopener noreferrer"
          className="px-5 py-2 rounded-[10px] bg-emerald-500 hover:bg-emerald-400 text-emerald-950 text-[13px] font-bold transition-all inline-flex items-center gap-1.5"
        >
          {action?.label ?? 'Open in Radar Cloud'} <ArrowUpRight className="w-3.5 h-3.5" />
        </a>
        {action && (
          <a
            href={connected.clusterUrl}
            target="_blank"
            rel="noopener noreferrer"
            className="text-[12.5px] text-theme-text-secondary hover:text-theme-text-primary hover:underline underline-offset-2"
          >
            Open the cluster
          </a>
        )}
        <button onClick={dismiss} className="text-[12.5px] text-theme-text-tertiary hover:text-theme-text-primary transition-colors">
          Done
        </button>
      </div>
      <p className="text-[11px] text-theme-text-tertiary mb-3">
        Watch the rollout locally:{' '}
        <code className="font-mono text-[10.5px] text-theme-text-secondary">{connected.trackCommand}</code>
      </p>
      {connected.rollback && <GuidanceDetails title="How to undo this later" guidance={connected.rollback} />}
    </div>
  )
}

function FailedCard({
  status,
  where,
  onStatus,
  onExit,
}: {
  status: CloudInstallStatus
  where?: AdminNoteContext
  onStatus: (st: CloudInstallStatus) => void
  onExit: () => void
}) {
  const dismiss = useDismiss(status, onStatus, onExit)
  const failure = status.failure
  if (!failure) return null
  // After the Hub approved, the guidance is written for an operator — inspect
  // commands, keep this Hub cluster, don't rerun. Hand it over the same way a
  // blocked card does, as a request to finish the connection.
  const handoff = needsAdminHandoff(failure)
  return (
    <div className="px-8 pt-6 pb-5">
      <div className="flex items-start gap-2.5 mb-3">
        <AlertTriangle className="w-4 h-4 shrink-0 mt-1 text-amber-500" />
        <h4 className="text-[14px] font-semibold leading-snug text-theme-text-primary">{failure.message}</h4>
      </div>
      {failure.guidance && (
        <GuidanceBlock
          guidance={failure.guidance}
          showSummary={failure.guidance.summary !== failure.message}
        />
      )}
      <div className="relative mt-4 flex items-center gap-4">
        <button
          onClick={dismiss}
          className="px-4 py-1.5 rounded-[10px] bg-theme-elevated hover:bg-theme-hover border border-theme-border text-[12.5px] font-semibold text-theme-text-primary transition-colors"
        >
          {failure.retrySafe ? 'Start over' : 'Close'}
        </button>
        {handoff && (
          <CopyForAdmin
            // The flow's own record of the cluster: a context switch after
            // the install started must not relabel the note for another.
            note={composeFailureNote(failure, { context: status.plan?.contextName ?? where?.context, cluster: where?.cluster })}
          />
        )}
      </div>
    </div>
  )
}

function useDismiss(status: CloudInstallStatus, onStatus: (st: CloudInstallStatus) => void, onExit: () => void) {
  const dismiss = useMutation({
    mutationFn: () => dismissCloudInstall(status.flowId ?? ''),
    onSuccess: (st) => {
      onStatus(st)
      onExit()
    },
    onError: (err) => {
      // 410: the flow is already gone — another tab dismissed it, or the
      // server restarted. Nothing is left to dismiss, so exiting IS the
      // requested outcome; erroring would leave a card whose only button
      // fails forever. Push idle into the shared status too (the same shape
      // the success path receives from the server): terminal states are not
      // polled, so a cached one would re-attach this dead card on reopen.
      if (err instanceof ApiError && err.status === 410) {
        onStatus({ state: 'idle' })
        onExit()
        return
      }
      showApiError('Could not dismiss the connection flow', err instanceof Error ? err.message : undefined)
    },
    // No meta.errorMessage: the global handler would also toast the 410
    // already-gone case, which this mutation treats as success.
  })
  return () => dismiss.mutate()
}

function GuidanceBlock({
  guidance,
  showSummary,
}: {
  guidance: CloudInstallRecoveryGuidance
  // Suppressed where the surrounding UI already states the summary — the
  // failure headline, or the rollback disclosure's own title.
  showSummary?: boolean
}) {
  return (
    <div className="card-inner-lg space-y-2 text-[11.5px] leading-relaxed text-theme-text-secondary">
      {showSummary && guidance.summary && (
        <p className="font-semibold text-theme-text-primary">{guidance.summary}</p>
      )}
      {guidance.lines?.map((line) => <p key={line}>{line}</p>)}
      {guidance.inspect && guidance.inspect.length > 0 && (
        <pre className="p-2 rounded-md bg-theme-elevated overflow-x-auto font-mono text-[10.5px] text-theme-text-primary">
          {guidance.inspect.join('\n')}
        </pre>
      )}
      {guidance.clusterUrl && (
        <a
          href={guidance.clusterUrl}
          target="_blank"
          rel="noopener noreferrer"
          className="inline-flex items-center gap-1 text-emerald-600 dark:text-emerald-400 hover:underline underline-offset-2"
        >
          Open in Radar Cloud <ExternalLink className="w-3 h-3" />
        </a>
      )}
    </div>
  )
}

function GuidanceDetails({ title, guidance }: { title: string; guidance: CloudInstallRecoveryGuidance }) {
  const [open, setOpen] = useState(false)
  return (
    <div>
      <button
        type="button"
        onClick={() => setOpen((v) => !v)}
        aria-expanded={open}
        className="flex items-center gap-1.5 text-[11.5px] text-theme-text-tertiary hover:text-theme-text-primary transition-colors"
      >
        <CollapseChevron open={open} className="w-3.5 h-3.5" />
        {title}
      </button>
      <Collapse open={open}>
        <div className="mt-2">
          <GuidanceBlock guidance={guidance} />
        </div>
      </Collapse>
    </div>
  )
}
