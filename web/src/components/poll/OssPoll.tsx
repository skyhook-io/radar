import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from 'react'
import { createPortal } from 'react-dom'
import { useSearchParams } from 'react-router-dom'
import { clsx } from 'clsx'
import { ArrowLeft, Cloud, MessageSquareHeart, X } from 'lucide-react'
import { DialogPortal } from '@skyhook-io/k8s-ui/components/ui/DialogPortal'
import { useCapabilities } from '../../api/client'
import { getApiBase } from '../../api/config'
import { recordUsageEvent } from '../../api/usage-data'
import { PollSubmitError, dismissPoll, recordPollShown, submitPoll, usePollStatus } from '../../api/poll'
import { useAnimatedUnmount } from '../../hooks/useAnimatedUnmount'
import { TRANSITION_MENU, overlayExitMs, overlayTransitionStyle } from '../../utils/animation'
import { openCloudFromPoll } from './pollCloud'
import { createPollSender } from './pollSender'
import { otherNudgeSeenThisLoad, useNudgeVisible, useOtherNudgeVisible } from '../nudges/activeNudges'
import { CURRENT_ROUND, POLL_COPY, type PollAnswers, type PollQuestion } from './pollDefinition'
import {
  type ClosingLine,
  type PollScreen,
  REACHED_CALL,
  closingLine,
  furthestScreen,
  looksLikeEmail,
  newSubmissionId,
  orderedOptions,
  pollScreens,
  pruneAnswers,
  toggleChoice,
} from './pollFlow'
import { useCloudHintsEnabled } from '../cloudHints/cloudHints'
import { type BrowserPollState, browserAllows, mergePollState, readPollState, recordActiveDay, writePollState } from './pollStorage'

const NUDGE_ID = 'oss-poll'
// Never the first thing someone sees: the card waits until Radar has been
// open for a minute and nothing else is asking for attention.
const CARD_DELAY_MS = 60_000
// `?poll-preview` opens the card at once, for review. No answers are sent and
// no showing, dismissal or answer is recorded, so it can be clicked through on
// any build.
// `?poll-preview=send-fails` shows what a failed send looks like.
const PREVIEW_PARAM = 'poll-preview'
const PREVIEW_SEND_FAILS = 'send-fails'

function storage(): Storage | null {
  try {
    return window.localStorage
  } catch {
    return null
  }
}

function subscribeTabVisible(onChange: () => void) {
  document.addEventListener('visibilitychange', onChange)
  return () => document.removeEventListener('visibilitychange', onChange)
}

const isTabVisible = () => document.visibilityState === 'visible'

/**
 * The in-product "help us improve Radar OSS" poll: a corner card that opens a
 * dialog of short question screens. The host must not mount it when Radar is
 * embedded in another app.
 */
export function OssPoll() {
  const capabilities = useCapabilities()
  const rawMode = capabilities.data ? (capabilities.data.deployment?.mode ?? 'local') : undefined
  const offerable = rawMode === 'local' || rawMode === 'in-cluster'
  const cloudHints = useCloudHintsEnabled()

  const status = usePollStatus(offerable)
  const [browserState, setBrowserState] = useState<BrowserPollState | null>(null)
  const apiBase = getApiBase()

  // Today counts as a day of use, once the server says this install may be
  // asked. A tab left open for days counts again each time it comes back into
  // view. Where the poll is off, nothing is recorded.
  const pollOn = !!status.data?.eligible
  useEffect(() => {
    if (!pollOn) return
    const count = () => {
      const store = storage()
      const current = store ? readPollState(store, apiBase) : null
      if (!store || !current) {
        setBrowserState(null)
        return
      }
      const next = recordActiveDay(current, Date.now())
      writePollState(store, apiBase, next)
      setBrowserState(next)
    }
    count()
    const onVisible = () => {
      if (document.visibilityState === 'visible') count()
    }
    document.addEventListener('visibilitychange', onVisible)
    return () => document.removeEventListener('visibilitychange', onVisible)
  }, [apiBase, pollOn])

  const updateBrowserState = useCallback(
    (patch: Partial<BrowserPollState>) => {
      const store = storage()
      const next = store ? mergePollState(store, apiBase, patch) : null
      if (next) setBrowserState(next)
    },
    [apiBase],
  )

  const allowed =
    offerable &&
    !!status.data?.eligible &&
    status.data.round === CURRENT_ROUND.id &&
    Date.now() < Date.parse(CURRENT_ROUND.endsAt) &&
    browserAllows(browserState, CURRENT_ROUND.id, Date.now())

  const [delayPassed, setDelayPassed] = useState(false)
  useEffect(() => {
    if (!allowed) return
    const t = window.setTimeout(() => setDelayPassed(true), CARD_DELAY_MS)
    return () => window.clearTimeout(t)
  }, [allowed])

  const [searchParams] = useSearchParams()
  // Read once: navigating inside the app drops the parameter, and a preview
  // must never turn into a poll that sends.
  const [preview] = useState(() => searchParams.has(PREVIEW_PARAM))
  const [previewSendFails] = useState(() => searchParams.get(PREVIEW_PARAM) === PREVIEW_SEND_FAILS)
  const [phase, setPhase] = useState<'idle' | 'card' | 'dialog' | 'done'>('idle')
  // The dialog mounts on Sure and stays mounted through its closing animation.
  const [opened, setOpened] = useState(false)
  const othersShowing = useOtherNudgeVisible(NUDGE_ID)
  const tabVisible = useSyncExternalStore(subscribeTabVisible, isTabVisible)

  useEffect(() => {
    if (preview && offerable && !othersShowing) setPhase((p) => (p === 'idle' ? 'card' : p))
  }, [preview, offerable, othersShowing])

  useEffect(() => {
    // A card nobody can see is not a showing: it would start the quiet period
    // unseen, so a background tab waits until the person comes back to it.
    if (preview || phase !== 'idle' || !allowed || !delayPassed || othersShowing || !tabVisible) return
    // One ask per visit: a load that already showed another nudge (an upgrade's
    // What's New, the usage-stats card, a star callout) is not the one to poll.
    if (otherNudgeSeenThisLoad(NUDGE_ID)) return
    // Another tab may have shown, dismissed or answered the poll since this
    // one loaded; its storage write is the only signal that reaches here.
    const store = storage()
    const fresh = store ? readPollState(store, apiBase) : null
    if (!browserAllows(fresh, CURRENT_ROUND.id, Date.now())) {
      setPhase('done')
      return
    }
    setPhase('card')
    recordPollShown()
    recordUsageEvent({ type: 'ui', name: 'poll:shown' })
    updateBrowserState({ lastShownAt: Date.now() })
  }, [preview, phase, allowed, delayPassed, othersShowing, tabVisible, updateBrowserState, apiBase])

  // The card also steps aside for a nudge that arrives after it, such as an
  // update notice whose version check lands late. The dialog, once opened, is
  // the person's choice and stays.
  const cardVisible = phase === 'card' && !othersShowing
  useNudgeVisible(NUDGE_ID, cardVisible || phase === 'dialog')

  const later = () => {
    if (!preview) {
      dismissPoll('snooze')
      recordUsageEvent({ type: 'ui', name: 'poll:later' })
    }
    setPhase('done')
  }
  const never = () => {
    if (!preview) {
      dismissPoll('never')
      recordUsageEvent({ type: 'ui', name: 'poll:never' })
      updateBrowserState({ never: true })
    }
    setPhase('done')
  }

  return (
    <>
      <PollCard
        show={cardVisible}
        onAccept={() => {
          if (!preview) recordUsageEvent({ type: 'ui', name: 'poll:opened' })
          setOpened(true)
          setPhase('dialog')
        }}
        onLater={later}
        onNever={never}
      />
      {opened && (
        <PollDialog
          open={phase === 'dialog'}
          cloudHints={cloudHints}
          onClose={() => setPhase('done')}
          onSubmitted={() => {
            if (!preview) updateBrowserState({ submittedRound: CURRENT_ROUND.id })
          }}
          preview={preview}
          previewSendFails={previewSendFails}
          contactAllowed={preview || status.data?.contactAllowed === true}
        />
      )}
    </>
  )
}

function PollCard({ show,
  onAccept,
  onLater,
  onNever,
}: {
  show: boolean
  onAccept: () => void
  onLater: () => void
  onNever: () => void
}) {
  const { shouldRender, isOpen } = useAnimatedUnmount(show, overlayExitMs('menu'))
  if (!shouldRender) return null
  // Built like the usage-stats card, which uses the same corner.
  return (
    <div
      role="dialog"
      aria-labelledby="oss-poll-card-title"
      aria-describedby="oss-poll-card-body"
      inert={!show || undefined}
      className={clsx(
        'fixed bottom-4 right-4 z-40 w-[21rem] max-w-[calc(100vw-2rem)] rounded-xl border border-theme-border bg-theme-raised shadow-theme-lg overflow-hidden origin-bottom-right',
        TRANSITION_MENU,
        isOpen ? 'opacity-100 translate-y-0 scale-100' : 'opacity-0 translate-y-1 scale-[0.97]',
        !show && 'pointer-events-none',
      )}
      style={overlayTransitionStyle(isOpen, 'menu')}
    >
      <div className="relative flex gap-3 p-3.5 pr-9">
        <button
          type="button"
          onClick={onLater}
          aria-label="Close"
          className="absolute top-2.5 right-2.5 p-1 rounded text-theme-text-tertiary hover:text-theme-text-primary hover:bg-theme-elevated"
        >
          <X className="w-3.5 h-3.5" />
        </button>
        <span className="flex items-center justify-center w-8 h-8 shrink-0 rounded-lg bg-accent-muted text-accent">
          <MessageSquareHeart className="w-4 h-4" aria-hidden />
        </span>
        <div className="min-w-0">
          <p id="oss-poll-card-title" className="text-sm font-medium text-theme-text-primary text-pretty">
            {POLL_COPY.cardTitle}
          </p>
          <p id="oss-poll-card-body" className="mt-0.5 text-xs leading-relaxed text-theme-text-secondary">
            {POLL_COPY.cardBody}
          </p>
          <div className="flex flex-wrap items-center gap-x-1 gap-y-1.5 mt-2.5">
            <button
              type="button"
              onClick={onAccept}
              className="btn-brand mr-1 px-3 py-1 text-xs font-medium rounded-md whitespace-nowrap"
            >
              {POLL_COPY.cardAccept}
            </button>
            <button
              type="button"
              onClick={onLater}
              className="px-2 py-1 text-xs font-medium rounded-md whitespace-nowrap text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-elevated"
            >
              {POLL_COPY.cardLater}
            </button>
            <button
              type="button"
              onClick={onNever}
              className="px-2 py-1 text-xs rounded-md whitespace-nowrap text-theme-text-tertiary hover:text-theme-text-primary hover:bg-theme-elevated"
            >
              {POLL_COPY.cardNever}
            </button>
          </div>
        </div>
      </div>
    </div>
  )
}

type SendState =
  | { kind: 'idle' }
  | { kind: 'sending' }
  | { kind: 'failed'; message: string }
  | { kind: 'closed' }

type ContactState = 'none' | 'ok' | 'failed' | 'resending'

function PollDialog({
  open,
  cloudHints,
  onClose,
  onSubmitted,
  preview,
  previewSendFails,
  contactAllowed,
}: {
  open: boolean
  cloudHints: boolean
  onClose: () => void
  onSubmitted: () => void
  preview: boolean
  previewSendFails: boolean
  contactAllowed: boolean
}) {
  const [answers, setAnswers] = useState<PollAnswers>({})
  const screens = useMemo(() => pollScreens(answers), [answers])
  // The answers as they stood when the person last pressed Next on each screen.
  // Something typed on a screen they then left with Back is not sent.
  const passed = useRef<PollAnswers>({})
  const [step, setStep] = useState(0)
  // The furthest screen opened, which going Back doesn't lower.
  const reached = useRef<string | null>(null)
  const [phase, setPhase] = useState<'questions' | 'contact' | 'thanks'>('questions')
  const [email, setEmail] = useState('')
  const [emailMissing, setEmailMissing] = useState(false)
  const [send, setSend] = useState<SendState>({ kind: 'idle' })
  const [contact, setContact] = useState<ContactState>('none')
  const [submitted, setSubmitted] = useState<PollAnswers>({})
  // One order per person for the shuffled lists, fixed for the whole poll.
  const [seed] = useState(() => Math.floor(Math.random() * 0x7fffffff))
  // One id for the whole response, so every send updates the same one and a
  // retry after a timeout can't be counted twice.
  const submissionId = useRef(newSubmissionId())
  // Answers go out as the person moves past each screen, so a poll left halfway
  // still counts. Preview sends nothing.
  // A 410 on any step means the round closed, so say so at once rather than
  // at the end.
  const sender = useMemo(
    () => (preview ? null : createPollSender(submitPoll, submissionId.current, (err) => {
      if (err instanceof PollSubmitError && err.status === 410) setSend({ kind: 'closed' })
    })),
    [preview],
  )
  const emailRef = useRef<HTMLInputElement>(null)

  const screen = screens[Math.min(step, screens.length - 1)]
  const setAnswer = (id: string, next: { choices?: string[]; text?: string }) =>
    setAnswers((prev) => ({ ...prev, [id]: { ...prev[id], ...next } }))

  const next = () => {
    // Without the call step, the last screen's send is the finished one.
    if (step + 1 >= screens.length && !contactAllowed) {
      void finish(false)
      return
    }
    reached.current = furthestScreen(reached.current, screens[step + 1]?.id ?? REACHED_CALL)
    for (const q of screen.questions) passed.current = { ...passed.current, [q.id]: answers[q.id] ?? {} }
    sender?.progress(pruneAnswers(passed.current), reached.current)
    if (step + 1 < screens.length) setStep(step + 1)
    else setPhase('contact')
  }
  const back = () => {
    if (send.kind === 'failed') setSend({ kind: 'idle' })
    if (phase === 'contact') {
      setPhase('questions')
      setStep(screens.length - 1)
    } else if (step > 0) setStep(step - 1)
  }

  const trimmedEmail = email.trim()

  const finish = async (withCall: boolean) => {
    if (withCall && !looksLikeEmail(trimmedEmail)) {
      setEmailMissing(true)
      emailRef.current?.focus()
      return
    }
    const clean = pruneAnswers(answers)
    if (preview && previewSendFails) {
      setSend({ kind: 'failed', message: POLL_COPY.sendFailed })
      return
    }
    if (preview) {
      console.info('[poll preview] would send', { answers: clean, email: withCall ? trimmedEmail : undefined })
      setSubmitted(clean)
      setContact(withCall ? 'ok' : 'none')
      setPhase('thanks')
      return
    }
    setSend({ kind: 'sending' })
    try {
      const result = await sender!.finish({
        answers: clean,
        reached: contactAllowed ? REACHED_CALL : screens[screens.length - 1].id,
        ...(withCall ? { email: trimmedEmail, wantsCall: true } : {}),
      })
      setSubmitted(clean)
      setContact(withCall ? (result?.contact === 'ok' ? 'ok' : 'failed') : 'none')
      setSend({ kind: 'idle' })
      setPhase('thanks')
      onSubmitted()
    } catch (err) {
      if (err instanceof PollSubmitError && err.status === 410) setSend({ kind: 'closed' })
      else if (err instanceof PollSubmitError && err.status === 413) setSend({ kind: 'failed', message: POLL_COPY.tooLong })
      else setSend({ kind: 'failed', message: POLL_COPY.sendFailed })
    }
  }

  const resendContact = async () => {
    setContact('resending')
    try {
      const result = await submitPoll({
        submissionId: submissionId.current,
        answers: {},
        email: trimmedEmail,
        wantsCall: true,
        contactOnly: true,
      })
      setContact(result.contact === 'ok' ? 'ok' : 'failed')
    } catch {
      setContact('failed')
    }
  }

  const titleId = 'oss-poll-dialog-title'
  // The call step and the thank-you replace the button that had focus; move
  // it to their heading so the new screen is announced.
  useEffect(() => {
    if (phase !== 'questions') document.getElementById(titleId)?.focus()
  }, [phase])
  const suggestion = answers.better?.text?.trim()

  return (
    <DialogPortal open={open} onClose={onClose} ariaLabelledBy={titleId} className="w-[600px] max-w-[calc(100vw-2rem)]">
      <div className="relative flex flex-col max-h-[85vh]">
        <button
          type="button"
          onClick={onClose}
          aria-label="Close"
          className="absolute top-4 right-4 p-1 rounded text-theme-text-tertiary hover:text-theme-text-primary hover:bg-theme-hover transition-colors"
        >
          <X className="w-4 h-4" />
        </button>

        {phase === 'questions' && screen && (
          <>
            <div className="px-7 pt-6 overflow-y-auto min-h-[min(22rem,55vh)]">
              <div className="flex items-center gap-3 pr-8">
                <p className="shrink-0 text-[11px] font-medium text-theme-text-tertiary tabular-nums">
                  {step + 1} of {screens.length}
                </p>
                <div className="h-1 flex-1 overflow-hidden rounded-full bg-theme-elevated" aria-hidden>
                  <div className="h-full rounded-full bg-accent" style={{ width: `${((step + 1) / screens.length) * 100}%` }} />
                </div>
              </div>
              {step === 0 && <p className="mt-3 text-xs leading-relaxed text-theme-text-secondary">{POLL_COPY.intro}</p>}
              <ScreenView
                key={screen.id}
                titleId={titleId}
                screen={screen}
                seed={seed}
                answers={answers}
                onChange={setAnswer}
              />
              {/* Without the call step, the last screen sends; say so if it can't. */}
              {send.kind === 'failed' && (
                <p className="mt-4 text-xs text-red-600 dark:text-red-400" role="alert">
                  {send.message}
                </p>
              )}
              {send.kind === 'closed' && (
                <p className="mt-4 text-xs text-theme-text-secondary" role="status">
                  {POLL_COPY.closed}
                </p>
              )}
            </div>
            <Footer
              onBack={step > 0 && send.kind !== 'sending' ? back : undefined}
              primary={
                send.kind === 'closed'
                  ? { label: POLL_COPY.done, onClick: onClose }
                  : {
                      label: step + 1 < screens.length || contactAllowed ? POLL_COPY.next : send.kind === 'sending' ? POLL_COPY.sending : POLL_COPY.finish,
                      onClick: next,
                      disabled: send.kind === 'sending',
                    }
              }
            />
          </>
        )}

        {phase === 'contact' && (
          <>
            <div className="px-7 pt-6 overflow-y-auto min-h-[min(22rem,55vh)]">
              {/* Same header row as the questions, so the last step doesn't look detached. */}
              <div className="flex items-center gap-3 pr-8 mb-4">
                <p className="shrink-0 text-[11px] font-medium text-theme-text-tertiary">{POLL_COPY.almostDone}</p>
                <div className="h-1 flex-1 overflow-hidden rounded-full bg-accent" aria-hidden />
              </div>
              {suggestion ? (
                <>
                  <p className="text-sm text-theme-text-secondary">{POLL_COPY.contactYouWrote}</p>
                  <p className="mt-1.5 pl-3 border-l-2 border-theme-border text-sm italic text-theme-text-primary line-clamp-3">
                    “{suggestion}”
                  </p>
                  <p className="mt-3 text-sm text-theme-text-secondary">{POLL_COPY.contactMore}</p>
                  <h3 id={titleId} tabIndex={-1} className="outline-none mt-1 text-base font-semibold text-theme-text-primary">
                    {POLL_COPY.contactAsk}
                  </h3>
                  <p className="mt-1 text-sm text-theme-text-secondary">{POLL_COPY.contactNotSales}</p>
                </>
              ) : (
                <>
                  <h3 id={titleId} tabIndex={-1} className="outline-none text-base font-semibold text-theme-text-primary pr-8">
                    {POLL_COPY.contactAsk}
                  </h3>
                  <p className="mt-1.5 text-sm text-theme-text-secondary">{POLL_COPY.contactBody}</p>
                </>
              )}
              <label className="block mt-5 text-sm font-medium text-theme-text-primary" htmlFor="oss-poll-email">
                {POLL_COPY.emailLabel}
              </label>
              <input
                ref={emailRef}
                id="oss-poll-email"
                type="email"
                autoComplete="email"
                placeholder={POLL_COPY.emailPlaceholder}
                value={email}
                onChange={(e) => {
                  setEmail(e.target.value)
                  if (emailMissing && looksLikeEmail(e.target.value)) setEmailMissing(false)
                }}
                aria-describedby="oss-poll-email-help"
                aria-invalid={emailMissing || undefined}
                className="mt-1.5 w-full rounded-md border border-theme-border bg-theme-field px-3 py-2 text-sm text-theme-text-primary placeholder:text-theme-text-tertiary focus:outline-none focus:ring-2 focus:ring-accent/40"
              />
              <p id="oss-poll-email-help" className="mt-1.5 text-xs text-theme-text-secondary">
                {POLL_COPY.emailHelp}
              </p>
              {emailMissing && (
                <p className="mt-2 text-xs text-warning-text" role="alert">
                  {POLL_COPY.emailNeeded}
                </p>
              )}
              {send.kind === 'failed' && (
                <p className="mt-4 text-xs text-red-600 dark:text-red-400" role="alert">
                  {send.message}
                </p>
              )}
              {send.kind === 'closed' && (
                <p className="mt-4 text-xs text-theme-text-secondary" role="status">
                  {POLL_COPY.closed}
                </p>
              )}
            </div>
            <div className="flex items-center justify-between gap-3 px-7 py-4 mt-5 border-t border-theme-border">
              {send.kind === 'sending' ? (
                <span className="text-sm text-theme-text-secondary">{POLL_COPY.sending}</span>
              ) : (
                <button
                  type="button"
                  onClick={back}
                  className="inline-flex items-center gap-1.5 -ml-1 px-1 py-1.5 text-sm text-theme-text-secondary hover:text-theme-text-primary transition-colors"
                >
                  <ArrowLeft className="w-3.5 h-3.5" /> {POLL_COPY.back}
                </button>
              )}
              {send.kind === 'closed' ? (
                <button type="button" onClick={onClose} className="btn-brand text-sm font-medium px-4 py-1.5">
                  {POLL_COPY.done}
                </button>
              ) : (
                <div className="flex items-center gap-2">
                  <button type="button" onClick={() => finish(false)} disabled={send.kind === 'sending'} className={CONTACT_BUTTON}>
                    {POLL_COPY.contactNo}
                  </button>
                  <button type="button" onClick={() => finish(true)} disabled={send.kind === 'sending'} className={CONTACT_BUTTON}>
                    {POLL_COPY.contactYes}
                  </button>
                </div>
              )}
            </div>
          </>
        )}

        {phase === 'thanks' && (
          <ThankYou
            titleId={titleId}
            preview={preview}
            line={closingLine(submitted, cloudHints)}
            contact={contact}
            onResendContact={resendContact}
            onClose={onClose}
            open={open}
          />
        )}
      </div>
    </DialogPortal>
  )
}

// Two answers of equal weight: neither is the "right" one.
const CONTACT_BUTTON =
  'px-3.5 py-1.5 text-sm font-medium rounded-md border border-theme-border text-theme-text-primary bg-theme-surface hover:bg-theme-hover whitespace-nowrap transition-colors disabled:opacity-60'

function Footer({
  onBack,
  primary,
}: {
  onBack?: () => void
  primary: { label: string; onClick: () => void; disabled?: boolean }
}) {
  return (
    <div className="flex items-center justify-between gap-3 px-7 py-4 mt-5 border-t border-theme-border">
      {onBack ? (
        <button
          type="button"
          onClick={onBack}
          className="inline-flex items-center gap-1.5 -ml-1 px-1 py-1.5 text-sm text-theme-text-secondary hover:text-theme-text-primary transition-colors"
        >
          <ArrowLeft className="w-3.5 h-3.5" /> {POLL_COPY.back}
        </button>
      ) : (
        <span />
      )}
      <div className="flex items-center gap-2">
        <button type="button" onClick={primary.onClick} disabled={primary.disabled} className="btn-brand text-sm font-medium px-4 py-1.5 whitespace-nowrap disabled:opacity-60">
          {primary.label}
        </button>
      </div>
    </div>
  )
}

function ScreenView({
  titleId,
  screen,
  seed,
  answers,
  onChange,
}: {
  titleId: string
  screen: PollScreen
  seed: number
  answers: PollAnswers
  onChange: (id: string, next: { choices?: string[]; text?: string }) => void
}) {
  const headingRef = useRef<HTMLHeadingElement>(null)
  // A new screen: move focus to its heading so screen readers announce it
  // instead of staying on the Next button.
  useEffect(() => {
    headingRef.current?.focus()
  }, [])
  const grouped = screen.questions.length > 1
  return (
    <div className="mt-3">
      {screen.title && (
        <h3 ref={headingRef} tabIndex={-1} id={titleId} className="text-base font-semibold text-theme-text-primary pr-8 outline-none">
          {screen.title}
        </h3>
      )}
      {screen.questions.map((q, i) => (
        <QuestionView
          key={q.id}
          headingRef={!screen.title && i === 0 ? headingRef : undefined}
          titleId={!screen.title && i === 0 ? titleId : undefined}
          question={q}
          seed={seed}
          compact={grouped && !!screen.title}
          first={i === 0}
          answer={answers[q.id]}
          onChange={(a) => onChange(q.id, a)}
        />
      ))}
    </div>
  )
}

function QuestionView({
  headingRef,
  titleId,
  question,
  seed,
  compact,
  first,
  answer,
  onChange,
}: {
  headingRef?: React.RefObject<HTMLHeadingElement | null>
  titleId?: string
  question: PollQuestion
  seed: number
  compact: boolean
  first: boolean
  answer: { choices?: string[]; text?: string } | undefined
  onChange: (next: { choices?: string[]; text?: string }) => void
}) {
  const options = orderedOptions(question, seed)
  const chosen = answer?.choices ?? []
  const showText =
    question.kind === 'text' || (question.textOption !== undefined && chosen.includes(question.textOption))
  const inputType = question.kind === 'single' ? 'radio' : 'checkbox'
  const legendId = `${question.id}-legend`

  return (
    <fieldset className={clsx(compact ? (first ? 'mt-4' : 'mt-5') : first ? 'mt-0' : 'mt-6')} aria-labelledby={titleId ?? legendId}>
      {headingRef ? (
        <h3 ref={headingRef} tabIndex={-1} id={titleId} className="text-base font-semibold text-theme-text-primary pr-8 outline-none">
          {question.title}
        </h3>
      ) : (
        <p id={legendId} className={clsx(compact ? 'text-sm font-medium text-theme-text-primary' : 'text-base font-semibold text-theme-text-primary pr-8')}>
          {question.title}
        </p>
      )}
      {question.hint && <p className="mt-1 text-xs text-theme-text-tertiary">{question.hint}</p>}

      {options.length > 0 && (
        <div className={clsx(compact ? 'mt-2 grid grid-cols-2 gap-1.5' : 'mt-4 space-y-1.5')}>
          {options.map((o) => {
            const checked = chosen.includes(o.id)
            return (
              <label
                key={o.id}
                className={clsx(
                  'flex items-start gap-2.5 rounded-md border px-3 py-2 text-sm cursor-pointer transition-colors',
                  checked
                    ? 'border-accent/60 bg-accent-muted text-theme-text-primary'
                    : 'border-theme-border text-theme-text-secondary hover:bg-theme-hover hover:text-theme-text-primary',
                )}
              >
                <input
                  type={inputType}
                  name={question.id}
                  checked={checked}
                  onChange={() => onChange({ choices: toggleChoice(question, chosen, o.id) })}
                  // A checked radio fires no change when clicked again; this is
                  // what lets an optional single-choice answer be cleared.
                  onClick={() => {
                    if (question.kind === 'single' && checked) onChange({ choices: [] })
                  }}
                  className="mt-0.5 accent-skyhook-600"
                />
                <span>{o.label}</span>
              </label>
            )
          })}
        </div>
      )}

      {showText && (
        <div className="mt-3">
          {question.kind !== 'text' && (
            <label htmlFor={`${question.id}-text`} className="block text-sm font-medium text-theme-text-primary mb-1.5">
              {POLL_COPY.otherPlaceholder}
            </label>
          )}
          <textarea
            id={`${question.id}-text`}
            aria-label={question.kind === 'text' ? question.title : undefined}
            value={answer?.text ?? ''}
            maxLength={2000}
            rows={question.kind === 'text' ? 4 : 2}
            placeholder={question.textPlaceholder}
            onChange={(e) => onChange({ text: e.target.value })}
            className="w-full resize-y rounded-md border border-theme-border bg-theme-field px-3 py-2 text-sm text-theme-text-primary placeholder:text-theme-text-tertiary focus:outline-none focus:ring-2 focus:ring-accent/40"
          />
        </div>
      )}
    </fieldset>
  )
}

function ThankYou({
  titleId,
  preview,
  line,
  contact,
  onResendContact,
  onClose,
  open,
}: {
  titleId: string
  preview: boolean
  line: ClosingLine
  contact: ContactState
  onResendContact: () => void
  onClose: () => void
  open: boolean
}) {
  return (
    <>
      <div className="px-7 pt-6 overflow-y-auto space-y-4">
        <h3 id={titleId} tabIndex={-1} className="outline-none text-base font-semibold text-theme-text-primary pr-8">
          {POLL_COPY.thanks}
        </h3>
        {preview && <p className="text-xs text-theme-text-tertiary">Preview: nothing was sent.</p>}

        {contact === 'failed' || contact === 'resending' ? (
          <div className="text-sm text-theme-text-secondary">
            <p>{POLL_COPY.contactFailed}</p>
            <button
              type="button"
              onClick={onResendContact}
              disabled={contact === 'resending'}
              className="mt-1.5 text-sm text-accent underline underline-offset-2 disabled:opacity-60"
            >
              {contact === 'resending' ? POLL_COPY.sending : POLL_COPY.contactRetry}
            </button>
          </div>
        ) : null}

        {line?.kind === 'enough' && <p className="text-sm text-theme-text-secondary">{POLL_COPY.enough}</p>}
        {line && line.kind !== 'enough' && <CloudPointerLine line={line} onOpen={onClose} glow={open} />}
      </div>
      <Footer primary={{ label: POLL_COPY.done, onClick: onClose }} />
    </>
  )
}

type CloudReply = Exclude<ClosingLine, null | { kind: 'enough' }>

const POINTER_LEADS = {
  first_heard: POLL_COPY.pointerLeadFirstHeard,
  heard: POLL_COPY.pointerLeadHeard,
  looked: POLL_COPY.pointerLeadLooked,
} as const

// One sentence that answers what the person said, then a pointer at the
// header's Radar Cloud button, which glows while this screen is up.
function CloudPointerLine({ line, onOpen, glow }: { line: CloudReply; onOpen: () => void; glow: boolean }) {
  const wantsSetUp = line.kind === 'self_host' && line.interested
  const text =
    line.kind === 'self_host'
      ? wantsSetUp
        ? POLL_COPY.selfHostSetUp
        : POLL_COPY.selfHost
      : line.kind === 'free_tier'
        ? POLL_COPY.freeTier
        : line.lead
          ? `${POINTER_LEADS[line.lead]} ${POLL_COPY.pointerWhat}`
          : POLL_COPY.pointerWhat
  const open = () => {
    onOpen()
    openCloudFromPoll(line.kind === 'self_host' ? 'self-managed' : 'pitch')
  }
  return (
    <div className="pt-4 border-t border-theme-border text-sm text-theme-text-secondary">
      <p>{text}</p>
      <button
        type="button"
        onClick={open}
        className="mt-2 inline-flex items-center gap-1.5 text-left text-theme-text-primary hover:underline underline-offset-2"
      >
        <Cloud className="w-3.5 h-3.5 shrink-0 text-emerald-500" aria-hidden />
        {wantsSetUp ? POLL_COPY.selfHostSteps : POLL_COPY.pointerWhere}
      </button>
      {glow && <CloudButtonGlow onOpen={open} />}
    </div>
  )
}

// Draws over the header's Radar Cloud button, above the dialog's dimmed
// backdrop, so the real button reads clearly and glows in Radar's green.
// Clicking it opens the Radar Cloud dialog, as the button itself would.
// Nothing renders where the button doesn't exist (hints off, embedded).
function CloudButtonGlow({ onOpen }: { onOpen: () => void }) {
  const [rect, setRect] = useState<DOMRect | null>(null)
  useLayoutEffect(() => {
    const el = document.querySelector('[data-radar-cloud-button]')
    if (!el) return
    const measure = () => {
      const r = el.getBoundingClientRect()
      // A hidden button has no size; there is nothing to point at.
      setRect(r.width > 0 && r.height > 0 ? r : null)
    }
    measure()
    const observer = new ResizeObserver(measure)
    observer.observe(el)
    observer.observe(document.body)
    window.addEventListener('resize', measure)
    return () => {
      observer.disconnect()
      window.removeEventListener('resize', measure)
    }
  }, [])
  if (!rect) return null
  // aria-hidden and out of the tab order: the line in the dialog is the
  // accessible way to the same action.
  return createPortal(
    <div aria-hidden className="fixed z-[60]" style={{ top: rect.top, left: rect.left, width: rect.width, height: rect.height }}>
      <span className="cloud-glow-halo pointer-events-none absolute -inset-3 rounded-2xl bg-emerald-400/60 blur-lg" />
      <span className="cloud-glow-ring pointer-events-none absolute -inset-1 rounded-lg ring-2 ring-emerald-400" />
      <button
        type="button"
        tabIndex={-1}
        onClick={onOpen}
        className="relative flex items-center justify-center w-full h-full rounded-md bg-theme-surface text-emerald-600 dark:text-emerald-400 ring-2 ring-emerald-500 shadow-theme-lg"
      >
        <Cloud className="w-4 h-4" />
      </button>
    </div>,
    document.body,
  )
}

