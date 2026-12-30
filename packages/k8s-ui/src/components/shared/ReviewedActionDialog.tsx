import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState, type ReactNode, type Ref } from 'react'
import { AlertBanner } from '../ui/AlertBanner'
import { DialogPortal } from '../ui/DialogPortal'
import { ActionConfirmContent } from './ActionConfirmDialog'
import type {
  ResourceActionClientAdapter,
  ResourceActionExecuteResult,
  ResourceActionID,
  ResourceActionPreviewResponse,
} from '../../types/resource-actions'
import {
  createTargetReplacedError,
  isConnectionChangedError,
  isResourceActionDispatchUncertain,
  isTargetReplacedError,
  previewDeltaLines,
  previewFactItems,
  previewHasWarnings,
  previewWarnings,
  previewWrites,
  requiresReapproval,
  resourceActionDialogResult,
  resourceActionLockKey,
} from '../../utils/resource-actions'

export interface ReviewedActionStartConfig {
  slot?: string
  identity: string
  actionId: ResourceActionID
  kind: string
  subjectKind: string
  namespace: string
  name: string
  uid?: string
  parameters?: Record<string, unknown>
  title: string
  fallbackEffect: string
  confirmLabel: string
  pendingLabel?: string
  disruptive?: boolean
  autoExecuteIfClean?: boolean
  deferPreview?: boolean
  /** Replaces the default toast when the action applies; a no-op keeps the default. */
  successMessage?: (parameters: Record<string, unknown>) => string | undefined
  onCompleted?: (result: ResourceActionExecuteResult) => void
}

export interface ReviewedActionDraft {
  config: ReviewedActionStartConfig
  locator: string | null
  parameters: Record<string, unknown>
  connectionId?: string
  context?: string
  lockKey: string
  open: boolean
  preview: ResourceActionPreviewResponse | null
  isPreviewing: boolean
  isExecuting: boolean
  error: Error | null
  reapproveNotice: string | null
}

export interface ReviewedActionSession {
  draft: ReviewedActionDraft | null
  start: (config: ReviewedActionStartConfig) => void
  repreview: (parameters: Record<string, unknown>) => void
  clearPreview: (parameters?: Record<string, unknown>) => void
  confirm: () => Promise<void>
  close: () => void
  isBusy: (slot?: string) => boolean
  isExecuting: boolean
}

const DEFAULT_REAPPROVE_MSG = 'The target changed. Review the updated preview before confirming.'

function isTerminalSessionError(error: Error | null | undefined): boolean {
  return Boolean(
    error &&
      (isResourceActionDispatchUncertain(error) ||
        isTargetReplacedError(error) ||
        isConnectionChangedError(error)),
  )
}

function matchesPreviewTarget(config: ReviewedActionStartConfig, preview: ResourceActionPreviewResponse): boolean {
  if (preview.actionId !== config.actionId) return false
  if ((preview.target.namespace ?? '') !== config.namespace || preview.target.name !== config.name) return false
  if (config.uid && preview.target.uid !== config.uid) return false
  return true
}

/**
 * Shared single-target reviewed-action session managing target identity,
 * pinned connection, stale-response guarding, outcome locks, prepare/repreview,
 * clean low-risk auto-execute, and confirm/reapprove.
 *
 * Pass `activeLocator` (explicit resource locator key separate from UID) to keep
 * terminal `target_replaced` guidance visible if a refetch loads the replacement
 * UID at the same selected locator on the same connection. Omitting it safely
 * disables cross-UID retention.
 */
export function useReviewedActionSession(
  adapter: ResourceActionClientAdapter | undefined,
  activeIdentity: string | null,
  activeLocator?: string | null,
): ReviewedActionSession {
  const [draft, setDraft] = useState<ReviewedActionDraft | null>(null)
  const draftRef = useRef<ReviewedActionDraft | null>(null)
  draftRef.current = draft
  const normalizedLocator = activeLocator || null
  const activeIdentityRef = useRef(activeIdentity)
  const activeLocatorRef = useRef(normalizedLocator)
  useLayoutEffect(() => {
    activeIdentityRef.current = activeIdentity
    activeLocatorRef.current = normalizedLocator
    return () => {
      activeIdentityRef.current = null
      activeLocatorRef.current = null
    }
  }, [activeIdentity, normalizedLocator])
  const seqRef = useRef(0)
  const executingRef = useRef(false)

  const currentConnectionId = adapter?.getConnectionId?.()
  const currentContext = adapter?.context

  // Keep a terminal target_replaced error visible when a detail refetch loads the
  // replacement object's new UID at the same selected locator on the same
  // connection (before or after execute's catch settles), while still closing on
  // navigation, connection switch, null target, or non-terminal work.
  const retainTargetReplaced =
    draft !== null &&
    adapter !== undefined &&
    activeIdentity !== null &&
    !draft.isExecuting &&
    isTargetReplacedError(draft.error) &&
    draft.locator !== null &&
    normalizedLocator !== null &&
    draft.locator === normalizedLocator &&
    draft.connectionId === currentConnectionId &&
    (!draft.context || !currentContext || draft.context === currentContext)

  const staleIdentity =
    draft !== null &&
    !draft.isExecuting &&
    !retainTargetReplaced &&
    (activeIdentity === null || draft.config.identity !== activeIdentity)

  useEffect(() => {
    if (staleIdentity) {
      seqRef.current += 1
      setDraft(null)
    }
  }, [staleIdentity])

  const visibleDraft = staleIdentity ? null : draft

  const runExecute = useCallback(
    async (
      current: ReviewedActionDraft,
      parameters: Record<string, unknown>,
      preview: ResourceActionPreviewResponse,
      seq: number,
    ) => {
      const { config } = current
      if (!adapter || executingRef.current || seqRef.current !== seq || activeIdentityRef.current !== config.identity) return
      executingRef.current = true
      setDraft((prev) =>
        prev && seqRef.current === seq
          ? { ...prev, preview, isPreviewing: false, isExecuting: true, error: null, reapproveNotice: null }
          : prev,
      )
      try {
        const result = await adapter.execute({
          actionId: config.actionId,
          kind: config.kind,
          target: { namespace: config.namespace, name: config.name },
          uid: config.uid,
          parameters,
          preview,
          connectionId: current.connectionId,
          lockKey: current.lockKey,
          successMessage: config.successMessage?.(parameters),
        })
        if (seqRef.current !== seq) return
        if (activeIdentityRef.current === null || activeIdentityRef.current !== config.identity) {
          setDraft(null)
          return
        }
        if (result.status === 'reapprove') {
          if (result.preview && !matchesPreviewTarget(config, result.preview)) {
            setDraft((prev) =>
              prev
                ? {
                    ...prev,
                    open: true,
                    preview: null,
                    isExecuting: false,
                    error: createTargetReplacedError(),
                    reapproveNotice: null,
                  }
                : null,
            )
            return
          }
          setDraft((prev) =>
            prev
              ? {
                  ...prev,
                  open: true,
                  preview: result.preview ?? null,
                  isExecuting: false,
                  reapproveNotice: result.reason ?? DEFAULT_REAPPROVE_MSG,
                }
              : null,
          )
          return
        }
        setDraft(null)
        config.onCompleted?.(result)
      } catch (err) {
        if (seqRef.current !== seq) return
        const error = err instanceof Error ? err : new Error(String(err))
        const canRetainTargetReplaced =
          isTargetReplacedError(error) &&
          activeIdentityRef.current !== null &&
          current.locator !== null &&
          activeLocatorRef.current === current.locator &&
          current.connectionId === adapter.getConnectionId?.()
        if (
          !canRetainTargetReplaced &&
          (activeIdentityRef.current === null || activeIdentityRef.current !== config.identity)
        ) {
          setDraft(null)
          return
        }
        const invalidatePreview =
          isTargetReplacedError(error) || isConnectionChangedError(error) || requiresReapproval(error)
        setDraft((prev) =>
          prev
            ? {
                ...prev,
                open: true,
                ...(invalidatePreview ? { preview: null, reapproveNotice: null } : {}),
                isExecuting: false,
                error,
              }
            : null,
        )
      } finally {
        executingRef.current = false
      }
    },
    [adapter],
  )

  const runPreview = useCallback(
    (current: ReviewedActionDraft, parameters: Record<string, unknown>, autoExecuteIfClean: boolean) => {
      if (!adapter) return
      const retainedLock = adapter.getOutcomeError(current.lockKey)
      if (retainedLock) {
        seqRef.current += 1
        setDraft((prev) =>
          prev && prev.lockKey === current.lockKey
            ? { ...prev, parameters, open: true, preview: null, isPreviewing: false, error: retainedLock, reapproveNotice: null }
            : prev,
        )
        return
      }

      const seq = ++seqRef.current
      setDraft((prev) =>
        prev && prev.lockKey === current.lockKey
          ? { ...prev, parameters, preview: null, isPreviewing: true, error: null, reapproveNotice: null }
          : prev,
      )

      const { config } = current
      void adapter
        .preview({
          actionId: config.actionId,
          target: { namespace: config.namespace, name: config.name },
          parameters,
          connectionId: current.connectionId,
        })
        .then(
          (preview) => {
            if (seqRef.current !== seq || activeIdentityRef.current !== config.identity) return
            if (!matchesPreviewTarget(config, preview)) {
              setDraft((prev) =>
                prev && seqRef.current === seq
                  ? { ...prev, open: true, preview: null, isPreviewing: false, error: createTargetReplacedError() }
                  : prev,
              )
              return
            }
            if (autoExecuteIfClean && !previewHasWarnings(preview)) {
              void runExecute(current, parameters, preview, seq)
              return
            }
            setDraft((prev) =>
              prev && seqRef.current === seq ? { ...prev, open: true, preview, isPreviewing: false } : prev,
            )
          },
          (err: unknown) => {
            if (seqRef.current !== seq || activeIdentityRef.current !== config.identity) return
            setDraft((prev) =>
              prev && seqRef.current === seq
                ? {
                    ...prev,
                    open: true,
                    preview: null,
                    isPreviewing: false,
                    error: err instanceof Error ? err : new Error(String(err)),
                  }
                : prev,
            )
          },
        )
    },
    [adapter, runExecute],
  )

  const start = useCallback(
    (config: ReviewedActionStartConfig) => {
      if (!adapter || adapter.support !== 'supported' || executingRef.current) return
      const connectionId = adapter.getConnectionId?.()
      const parameters = config.parameters ?? {}
      const lockKey = resourceActionLockKey({
        actionId: config.actionId,
        namespace: config.namespace,
        name: config.name,
        uid: config.uid,
        connectionId,
      })
      const retainedLock = adapter.getOutcomeError(lockKey)
      const initial: ReviewedActionDraft = {
        config,
        locator: activeLocatorRef.current,
        parameters,
        connectionId,
        context: adapter.context,
        lockKey,
        open: !config.autoExecuteIfClean || retainedLock !== null,
        preview: null,
        isPreviewing: !config.deferPreview && retainedLock === null,
        isExecuting: false,
        error: retainedLock,
        reapproveNotice: null,
      }
      draftRef.current = initial
      setDraft(initial)

      if (retainedLock || config.deferPreview) {
        seqRef.current += 1
        return
      }
      runPreview(initial, parameters, Boolean(config.autoExecuteIfClean))
    },
    [adapter, runPreview],
  )

  const repreview = useCallback(
    (parameters: Record<string, unknown>) => {
      const current = draftRef.current
      if (!current || executingRef.current || current.isExecuting || isTerminalSessionError(current.error)) {
        return
      }
      runPreview(current, parameters, false)
    },
    [runPreview],
  )

  const clearPreview = useCallback((parameters?: Record<string, unknown>) => {
    if (executingRef.current) return
    seqRef.current += 1
    setDraft((prev) => {
      if (!prev) return null
      const keepTerminalError = isTerminalSessionError(prev.error)
      return {
        ...prev,
        ...(parameters ? { parameters } : {}),
        preview: null,
        isPreviewing: false,
        error: keepTerminalError ? prev.error : null,
        reapproveNotice: null,
      }
    })
  }, [])

  const confirm = useCallback(async () => {
    const current = draftRef.current
    if (
      !current ||
      !adapter ||
      !current.preview ||
      executingRef.current ||
      current.isExecuting ||
      isTerminalSessionError(current.error)
    ) {
      return
    }
    if (activeIdentityRef.current === null || current.config.identity !== activeIdentityRef.current) return
    if (adapter.getOutcomeError(current.lockKey)) return
    await runExecute(current, current.parameters, current.preview, seqRef.current)
  }, [adapter, runExecute])

  const close = useCallback(() => {
    if (executingRef.current || draftRef.current?.isExecuting) return
    seqRef.current += 1
    setDraft(null)
  }, [])

  const isBusy = useCallback(
    (slot?: string) =>
      Boolean(
        visibleDraft &&
          (slot === undefined || visibleDraft.config.slot === slot) &&
          (visibleDraft.isPreviewing || visibleDraft.isExecuting),
      ),
    [visibleDraft],
  )

  return {
    draft: visibleDraft,
    start,
    repreview,
    clearPreview,
    confirm,
    close,
    isBusy,
    isExecuting: Boolean(visibleDraft?.isExecuting),
  }
}

export interface ReviewedActionDialogProps {
  session: ReviewedActionSession
  adapter: ResourceActionClientAdapter | undefined
  effect?: ReactNode
  fallbackEffect?: string
  disruptive?: boolean
  incompleteReason?: string
  notes?: ReactNode[]
  /** The host's own warnings, before the server's. */
  warnings?: string[]
  /** A field-level GitOps warning. Any value, null included, hides the server's coarser GitOps line. */
  guard?: ReactNode
  /** False blocks confirm, also while the guard is still loading. Omitted never blocks. */
  guardSatisfied?: boolean
  dialogClassName?: string
  children?: ReactNode
}

export interface ReviewedActionContentProps extends ReviewedActionDialogProps {
  onClose?: () => void
  onBack?: () => void
  backLabel?: string
  titleId?: string
  titleRef?: Ref<HTMLHeadingElement>
}

export function ReviewedActionContent({
  session,
  adapter,
  effect,
  fallbackEffect,
  disruptive,
  incompleteReason: callerIncompleteReason,
  notes: extraNotes,
  warnings: extraWarnings,
  guard,
  guardSatisfied,
  children,
  onClose,
  onBack,
  backLabel,
  titleId,
  titleRef,
}: ReviewedActionContentProps) {
  const draft = session.draft
  if (!draft || !draft.open) return null

  const { config } = draft
  const activeError = adapter?.getOutcomeError(draft.lockKey) ?? draft.error
  const { gitops: _gitops, ...factsWithoutGitOps } = draft.preview?.facts ?? {}
  const factItems = previewFactItems(guard === undefined ? draft.preview?.facts : factsWithoutGitOps)
  const warnings = [...new Set([...(extraWarnings ?? []), ...previewWarnings(draft.preview), ...factItems.warnings])]
  const previewUser = draft.preview?.previewedAs?.user?.trim()
  const notes = [
    ...factItems.notes,
    ...(extraNotes ?? []),
    ...(previewUser && previewUser !== 'local-kubeconfig' ? [`Previewed as ${previewUser}`] : []),
  ]
  const isOutcomeLocked = Boolean(activeError && isResourceActionDispatchUncertain(activeError))
  const isTargetReplaced = Boolean(activeError && isTargetReplacedError(activeError))
  const isConnectionChanged = Boolean(activeError && isConnectionChangedError(activeError))
  const incompleteReason = isOutcomeLocked
    ? undefined
    : isTargetReplaced
      ? 'Reselection required'
      : isConnectionChanged
        ? 'Reload required'
        : callerIncompleteReason ??
          (draft.isPreviewing
            ? 'Preparing preview…'
            : !draft.preview
              ? (activeError ? 'Preview failed' : 'Preview required')
              : undefined)
  const deltas = previewDeltaLines(draft.preview).filter((d) => d.path)
  const showPreviewBlock = draft.isPreviewing || Boolean(draft.reapproveNotice) || deltas.length > 0

  return (
    <ActionConfirmContent
      open={draft.open}
      titleId={titleId}
      titleRef={titleRef}
      onClose={onClose ?? session.close}
      onConfirm={session.confirm}
      onBack={onBack}
      backLabel={backLabel}
      isLoading={draft.isExecuting}
      title={config.title}
      subject={{ kind: config.subjectKind, namespace: config.namespace, name: config.name }}
      context={adapter?.context}
      effect={effect ?? (draft.preview?.summary || fallbackEffect || config.fallbackEffect)}
      warnings={warnings}
      notes={notes}
      guard={guard}
      guardSatisfied={guardSatisfied}
      writes={deltas.length > 0 ? [] : previewWrites(draft.preview)}
      incompleteReason={incompleteReason}
      confirmLabel={draft.isExecuting && config.pendingLabel ? config.pendingLabel : config.confirmLabel}
      disruptive={disruptive ?? config.disruptive}
      result={resourceActionDialogResult(activeError)}
    >
      {(children || showPreviewBlock) && (
        <div className="space-y-3">
          {children}
          {showPreviewBlock && (
            <div className="space-y-2">
              {draft.reapproveNotice && (
                <AlertBanner variant="warning" title="Changed since you reviewed it" message={draft.reapproveNotice} className="" />
              )}
              {draft.isPreviewing && <div className="text-xs text-theme-text-secondary">Preparing preview…</div>}
              {!draft.isPreviewing && deltas.length > 0 && (
                <div className="rounded-lg border border-theme-border bg-theme-well/60 p-2.5 text-xs">
                  <div className="mb-1.5 font-medium text-theme-text-secondary">Planned changes</div>
                  <ul className="space-y-1 font-mono text-[11.5px] text-theme-text-primary">
                    {deltas.map((d, idx) => (
                      <li key={`${d.object}-${d.path}-${idx}`} className="break-all">
                        <span className="text-theme-text-secondary">{d.path}:</span>{' '}
                        {d.before !== undefined && d.after !== undefined ? (
                          <>
                            <span className="text-theme-text-tertiary">{d.before}</span>
                            {' → '}
                            <span className="font-semibold text-theme-text-primary">{d.after}</span>
                          </>
                        ) : d.after !== undefined ? (
                          <span className="font-semibold text-theme-text-primary">{d.after}</span>
                        ) : d.before !== undefined ? (
                          <>
                            <span className="text-theme-text-tertiary">{d.before}</span>
                            {' → '}
                            <span className="text-theme-text-secondary">unset</span>
                          </>
                        ) : null}
                      </li>
                    ))}
                  </ul>
                </div>
              )}
            </div>
          )}
        </div>
      )}
    </ActionConfirmContent>
  )
}

export function ReviewedActionDialog(props: ReviewedActionDialogProps) {
  const titleId = useId()
  const draft = props.session.draft
  if (!draft || !draft.open) return null

  return (
    <DialogPortal
      open={draft.open}
      onClose={props.session.close}
      closable={!draft.isExecuting}
      className={`confirm-dialog flex flex-col ${props.dialogClassName ?? 'w-full max-w-xl'}`}
      ariaLabelledBy={titleId}
    >
      <ReviewedActionContent {...props} titleId={titleId} />
    </DialogPortal>
  )
}
