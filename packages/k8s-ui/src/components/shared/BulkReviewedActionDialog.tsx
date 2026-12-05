import { useEffect, useMemo, useRef, useState } from 'react'
import { Minus, Plus } from 'lucide-react'
import { useDebouncedValue } from '../../hooks/useDebouncedValue'
import { ActionConfirmDialog, type ActionConfirmResult, type ActionWrite } from './ActionConfirmDialog'
import type {
  ResourceActionClientAdapter,
  ResourceActionID,
  ResourceActionPreviewResponse,
} from '../../types/resource-actions'
import {
  createTargetReplacedError,
  formatResourceActionErrorMessage,
  isConnectionChangedError,
  isResourceActionDispatchUncertain,
  isTargetReplacedError,
  previewDeltaLines,
  previewFactItems,
  previewWarnings,
  previewWrites,
  readResourceActionError,
  requiresReapproval,
  resourceActionDialogResult,
  resourceActionLockKey,
} from '../../utils/resource-actions'

export interface BulkReviewedTargetItem {
  kind: string
  group?: string
  namespace: string
  name: string
  uid?: string
}

export interface BulkReviewedActionDialogProps {
  open: boolean
  mode: 'restart' | 'scale'
  kindLabel: string
  actionId: ResourceActionID
  items: BulkReviewedTargetItem[]
  connectionId?: string
  adapter: ResourceActionClientAdapter
  initialReplicas?: number
  commonCurrentReplicas?: number | null
  onClose: () => void
  onCompleted: () => void
}

interface ItemPreviewEntry {
  item: BulkReviewedTargetItem
  label: string
  lockKey: string
  preview?: ResourceActionPreviewResponse
  error?: Error
  reapproveNotice?: string
  completed?: boolean
}

export function BulkReviewedActionDialog({
  open,
  mode,
  kindLabel,
  actionId,
  items,
  connectionId,
  adapter,
  initialReplicas = 0,
  commonCurrentReplicas = null,
  onClose,
  onCompleted,
}: BulkReviewedActionDialogProps) {
  const [replicas, setReplicas] = useState(initialReplicas)
  const [entries, setEntries] = useState<ItemPreviewEntry[]>([])
  const [isPreviewing, setIsPreviewing] = useState(false)
  const [isExecuting, setIsExecuting] = useState(false)
  const [resultBanner, setResultBanner] = useState<ActionConfirmResult | undefined>(undefined)
  const seqRef = useRef(0)
  const executingRef = useRef(false)
  const completedKeysRef = useRef(new Set<string>())
  const prevSessionKeyRef = useRef<string | null>(null)
  const connectionChangedRef = useRef(false)
  const replacedErrorsRef = useRef(new Map<string, Error>())

  useEffect(() => {
    if (open) {
      setReplicas(initialReplicas)
      setResultBanner(undefined)
    }
  }, [open, initialReplicas])

  const debouncedReplicas = useDebouncedValue(replicas, 250, (v) => v === initialReplicas)
  const isScaleDebouncing = mode === 'scale' && replicas !== debouncedReplicas
  const parameters = useMemo<Record<string, unknown>>(
    () => (mode === 'scale' ? { replicas: debouncedReplicas } : {}),
    [mode, debouncedReplicas],
  )
  const batchReplicas = mode === 'scale' ? debouncedReplicas : null
  useEffect(() => {
    completedKeysRef.current = new Set()
  }, [open, actionId, connectionId, batchReplicas])

  const { support: adapterSupport, preview: previewAction } = adapter
  const getOutcomeErrorRef = useRef(adapter.getOutcomeError)
  getOutcomeErrorRef.current = adapter.getOutcomeError

  useEffect(() => {
    const sessionKey = JSON.stringify([
      open,
      actionId,
      connectionId ?? '',
      items.map((item) => [item.namespace, item.name, item.uid ?? '']),
    ])
    if (prevSessionKeyRef.current !== sessionKey) {
      prevSessionKeyRef.current = sessionKey
      connectionChangedRef.current = false
      replacedErrorsRef.current = new Map()
    }

    if (!open || items.length === 0) {
      seqRef.current += 1
      setEntries([])
      setIsPreviewing(false)
      return
    }

    if (connectionChangedRef.current) {
      return
    }

    const completedKeys = completedKeysRef.current
    const replacedErrors = replacedErrorsRef.current
    const baseEntries: ItemPreviewEntry[] = items.map((item) => {
      const lockKey = resourceActionLockKey({ actionId, namespace: item.namespace, name: item.name, uid: item.uid, connectionId })
      const retained = adapterSupport === 'unknown' ? null : getOutcomeErrorRef.current(lockKey)
      const replaced = replacedErrors.get(lockKey)
      return {
        item,
        label: item.namespace ? `${item.namespace}/${item.name}` : item.name,
        lockKey,
        completed: completedKeys.has(lockKey),
        ...(retained ? { error: retained } : replaced ? { error: replaced } : {}),
      }
    })

    if (adapterSupport === 'unknown') {
      setEntries(baseEntries)
      setIsPreviewing(false)
      return
    }

    const seq = ++seqRef.current
    setResultBanner(undefined)
    setIsPreviewing(true)
    setEntries(baseEntries)

    void Promise.all(
      baseEntries.map(async (entry): Promise<ItemPreviewEntry> => {
        if (entry.completed || entry.error) return entry
        try {
          const preview = await previewAction({
            actionId,
            target: { namespace: entry.item.namespace, name: entry.item.name },
            parameters,
            connectionId,
          })
          if (entry.item.uid && preview.target.uid !== entry.item.uid) {
            const error = createTargetReplacedError()
            return { ...entry, error }
          }
          return { ...entry, preview }
        } catch (err) {
          return { ...entry, error: err instanceof Error ? err : new Error(String(err)) }
        }
      }),
    ).then((resolved) => {
      if (seqRef.current !== seq) return
      for (const entry of resolved) {
        if (!entry.error || isResourceActionDispatchUncertain(entry.error)) continue
        if (isConnectionChangedError(entry.error)) connectionChangedRef.current = true
        else if (isTargetReplacedError(entry.error)) replacedErrorsRef.current.set(entry.lockKey, entry.error)
      }
      setEntries(resolved.map((entry) =>
        completedKeys.has(entry.lockKey) ? { ...entry, completed: true, preview: undefined } : entry,
      ))
      setIsPreviewing(false)
    })
  }, [open, items, actionId, connectionId, adapterSupport, previewAction, parameters])

  const activeErrorFor = (entry: ItemPreviewEntry) => adapter.getOutcomeError(entry.lockKey) ?? entry.error
  const lockedEntry = entries.find((e) => {
    const err = activeErrorFor(e)
    return Boolean(adapter.getOutcomeError(e.lockKey) || (err && isResourceActionDispatchUncertain(err)))
  })
  const hasOutcomeLock = Boolean(lockedEntry)
  const hasConnectionChanged = Boolean(
    !hasOutcomeLock &&
      entries.some((e) => {
        const err = activeErrorFor(e)
        return Boolean(err && isConnectionChangedError(err) && !isResourceActionDispatchUncertain(err))
      }),
  )

  const executableEntries: ItemPreviewEntry[] = []
  const blockedEntries: ItemPreviewEntry[] = []
  for (const entry of entries) {
    if (entry.completed) continue
    const blocked = Boolean(activeErrorFor(entry))
    if (blocked) blockedEntries.push(entry)
    else if (entry.preview) executableEntries.push(entry)
  }

  const { warnings, notes, writes } = useMemo(() => {
    const warnSet = new Set<string>()
    const noteSet = new Set<string>()
    const nextWrites: ActionWrite[] = []
    for (const entry of entries) {
      if (!entry.preview) continue
      const prefix = entries.length > 1 ? `${entry.label}: ` : ''
      const facts = previewFactItems(entry.preview.facts)
      for (const w of [...previewWarnings(entry.preview), ...facts.warnings]) warnSet.add(`${prefix}${w}`)
      for (const n of facts.notes) noteSet.add(`${prefix}${n}`)
      nextWrites.push(...previewWrites(entry.preview))
    }
    return { warnings: [...warnSet], notes: [...noteSet], writes: nextWrites }
  }, [entries])

  const isPreviewPending = isPreviewing || isScaleDebouncing

  const handleConfirm = async () => {
    if (executingRef.current || isExecuting || isPreviewPending || hasOutcomeLock || hasConnectionChanged || executableEntries.length === 0) return
    executingRef.current = true
    setIsExecuting(true)
    setResultBanner(undefined)
    const seq = seqRef.current
    const completedKeys = completedKeysRef.current

    let succeeded = 0
    let noopCount = 0
    let unknownCount = 0
    const failedMessages: string[] = []
    const nextByKey = new Map<string, ItemPreviewEntry>()

    try {
      await Promise.all(
        executableEntries.map(async (entry) => {
          if (!entry.preview) return
          try {
            const result = await adapter.execute({
              actionId,
              kind: entry.item.kind,
              target: { namespace: entry.item.namespace, name: entry.item.name },
              uid: entry.item.uid,
              parameters,
              preview: entry.preview,
              connectionId,
              lockKey: entry.lockKey,
              suppressToast: true,
            })
            if (result.status === 'reapprove') {
              if (entry.item.uid && result.preview && result.preview.target.uid !== entry.item.uid) {
                const error = createTargetReplacedError()
                replacedErrorsRef.current.set(entry.lockKey, error)
                failedMessages.push(`${entry.label}: ${formatResourceActionErrorMessage(error)}`)
                nextByKey.set(entry.lockKey, { ...entry, preview: undefined, reapproveNotice: undefined, error })
                return
              }
              nextByKey.set(entry.lockKey, {
                ...entry,
                preview: result.preview ?? entry.preview,
                reapproveNotice: result.reason ?? 'Target changed before execution; review and confirm again.',
              })
              failedMessages.push(`${entry.label}: ${result.reason ?? 'target changed'}`)
              return
            }
            succeeded += 1
            if (result.response?.outcome === 'noop') noopCount += 1
            nextByKey.set(entry.lockKey, { ...entry, completed: true, reapproveNotice: undefined })
          } catch (err) {
            const error = err instanceof Error ? err : new Error(String(err))
            const uncertain = isResourceActionDispatchUncertain(error)
            if (uncertain) unknownCount += 1
            else if (isConnectionChangedError(error)) connectionChangedRef.current = true
            else if (isTargetReplacedError(error)) replacedErrorsRef.current.set(entry.lockKey, error)
            failedMessages.push(`${entry.label}: ${formatResourceActionErrorMessage(error)}`)
            const invalidatePreview =
              isTargetReplacedError(error) || isConnectionChangedError(error) || requiresReapproval(error)
            nextByKey.set(entry.lockKey, {
              ...entry,
              ...(invalidatePreview ? { preview: undefined, reapproveNotice: undefined } : {}),
              error,
            })
          }
        }),
      )

      adapter.invalidateBulk?.()
      if (completedKeys !== completedKeysRef.current) return
      for (const entry of nextByKey.values()) {
        if (entry.completed) completedKeys.add(entry.lockKey)
      }
      if (seqRef.current !== seq) {
        setEntries((prev) => prev.map((entry) =>
          completedKeys.has(entry.lockKey) ? { ...entry, completed: true, preview: undefined } : entry,
        ))
        return
      }
      adapter.reportBulkResult?.({ action: mode, requested: executableEntries.length, succeeded, noopCount, failedMessages, unknownCount })

      if (failedMessages.length === 0 && blockedEntries.length === 0) {
        onCompleted()
        return
      }

      const nextEntries = entries.map((e) => nextByKey.get(e.lockKey) ?? e)
      setEntries(nextEntries)
      if (unknownCount > 0) {
        setResultBanner({ state: 'unknown', title: 'Radar could not tell whether every change took effect', message: failedMessages.join('\n') })
      } else if (failedMessages.length > 0) {
        const errors = [...nextByKey.values()].map((e) => e.error).filter((e): e is Error => Boolean(e))
        const connErr = errors.find((e) => isConnectionChangedError(e))
        const identityErr = errors.find((e) => readResourceActionError(e)?.code === 'identity_required')
        const replacedOnly = errors.length > 0 && errors.every((e) => isTargetReplacedError(e))
        const remainingExecutableCount = nextEntries.filter(
          (e) => !e.completed && !adapter.getOutcomeError(e.lockKey) && !e.error && Boolean(e.preview),
        ).length
        const mixedReplaced = replacedOnly && remainingExecutableCount > 0
        setResultBanner({
          state: 'error',
          title: connErr
            ? 'Cluster connection changed'
            : identityErr
              ? 'User identity required'
              : mixedReplaced
                ? 'Some targets changed'
                : replacedOnly
                  ? 'Target changed'
                  : `Failed for ${failedMessages.length} of ${executableEntries.length} workloads`,
          message: mixedReplaced
            ? `${failedMessages.join('\n')}\nOnly the remaining ${remainingExecutableCount} ${remainingExecutableCount === 1 ? 'workload' : 'workloads'} can run.`
            : failedMessages.join('\n'),
        })
      }
    } finally {
      executingRef.current = false
      setIsExecuting(false)
    }
  }

  const effectiveResult = useMemo<ActionConfirmResult | undefined>(() => {
    if (resultBanner) return resultBanner
    if (lockedEntry) {
      const err = adapter.getOutcomeError(lockedEntry.lockKey) ?? lockedEntry.error
      return {
        state: 'unknown',
        title: 'Radar could not tell whether a previous attempt took effect',
        message: err?.message ?? 'Inspect the current state in Kubernetes first, then reload this page and review the action again.',
      }
    }
    const entryErrors = entries
      .map((e) => adapter.getOutcomeError(e.lockKey) ?? e.error)
      .filter((err): err is Error => Boolean(err))
    const connErr = entryErrors.find((err) => isConnectionChangedError(err))
    if (connErr) return resourceActionDialogResult(connErr)
    const identityErr = entryErrors.find((err) => readResourceActionError(err)?.code === 'identity_required')
    if (identityErr) return resourceActionDialogResult(identityErr)
    const replacedErrors = entryErrors.filter((err) => isTargetReplacedError(err))
    if (replacedErrors.length > 0) {
      if (executableEntries.length > 0) {
        const replacedCount = replacedErrors.length
        const remainingCount = executableEntries.length
        return {
          state: 'error',
          title: 'Some targets changed',
          message: `${replacedCount} selected ${replacedCount === 1 ? 'workload was' : 'workloads were'} replaced and will be skipped. Only the remaining ${remainingCount} ${remainingCount === 1 ? 'workload' : 'workloads'} can run.`,
        }
      }
      return resourceActionDialogResult(replacedErrors[0])
    }
    return undefined
  }, [resultBanner, lockedEntry, entries, adapter, executableEntries.length])

  const allBlockedTargetReplaced =
    !hasOutcomeLock &&
    !hasConnectionChanged &&
    executableEntries.length === 0 &&
    blockedEntries.length > 0 &&
    blockedEntries.every((e) => {
      const err = activeErrorFor(e)
      return Boolean(err && isTargetReplacedError(err))
    })

  const disabledReason =
    adapter.support === 'unknown'
      ? (adapter.blockedReason ?? "Checking this cluster's Radar…")
      : !isPreviewPending && entries.length > 0 && executableEntries.length === 0 && !hasOutcomeLock && !hasConnectionChanged && !allBlockedTargetReplaced
        ? (blockedEntries[0]?.error ? formatResourceActionErrorMessage(blockedEntries[0].error) : undefined) ||
          (entries.every((entry) => entry.completed)
            ? 'All selected workloads completed.'
            : 'None of the selected workloads can run this action.')
        : undefined

  const incompleteReason = hasOutcomeLock
    ? undefined
    : hasConnectionChanged
      ? 'Reload required'
      : allBlockedTargetReplaced
        ? 'Reselection required'
        : isPreviewPending
          ? 'Preparing previews…'
          : undefined

  const targetCount = executableEntries.length || items.length
  const pluralKind = `${kindLabel}${items.length > 1 ? 's' : ''}`
  const pluralWorkloads = `workload${targetCount === 1 ? '' : 's'}`

  return (
    <ActionConfirmDialog
      open={open}
      onClose={() => { if (!executingRef.current && !isExecuting) onClose() }}
      onConfirm={handleConfirm}
      title={mode === 'restart' ? `Restart ${items.length} ${pluralKind}?` : `Scale ${items.length} ${pluralKind}?`}
      subject={{ kind: pluralKind, name: `${items.length} selected` }}
      context={adapter.context}
      effect={
        mode === 'restart'
          ? `Triggers a rolling restart for ${targetCount} selected ${pluralWorkloads}.`
          : `Set ${targetCount} selected ${pluralWorkloads} to ${replicas} replica${replicas === 1 ? '' : 's'}.`
      }
      warnings={warnings}
      notes={notes}
      writes={writes}
      disabledReason={disabledReason}
      incompleteReason={incompleteReason}
      confirmLabel={
        mode === 'restart'
          ? isExecuting ? 'Restarting...' : `Restart ${targetCount} ${pluralWorkloads}`
          : isExecuting ? 'Scaling...' : `Scale to ${replicas}`
      }
      disruptive={mode === 'scale' && replicas === 0}
      isLoading={isExecuting}
      result={effectiveResult}
    >
      <div className="space-y-3">
        {mode === 'scale' && (
          <div className="space-y-2">
            <div className="flex items-center justify-center gap-3">
              <button
                type="button"
                aria-label="Decrease replicas"
                onClick={() => setReplicas(Math.max(0, replicas - 1))}
                disabled={isExecuting || replicas <= 0}
                className="p-2 rounded-lg bg-theme-elevated hover:bg-theme-hover text-theme-text-secondary hover:text-theme-text-primary transition-colors disabled:opacity-50 disabled:cursor-not-allowed"
              >
                <Minus className="w-5 h-5" />
              </button>
              <input
                type="number"
                min="0"
                max="10000"
                value={replicas}
                aria-label="Replicas"
                disabled={isExecuting}
                onChange={(e) => setReplicas(Math.min(10000, Math.max(0, Number.parseInt(e.target.value, 10) || 0)))}
                className="w-24 text-center text-2xl font-semibold bg-theme-elevated border border-theme-border rounded-lg py-2 text-theme-text-primary focus:outline-none focus:border-skyhook-500"
                autoFocus
              />
              <button
                type="button"
                aria-label="Increase replicas"
                onClick={() => setReplicas(Math.min(10000, replicas + 1))}
                disabled={isExecuting || replicas >= 10000}
                className="p-2 rounded-lg bg-theme-elevated hover:bg-theme-hover text-theme-text-secondary hover:text-theme-text-primary transition-colors disabled:opacity-50 disabled:cursor-not-allowed"
              >
                <Plus className="w-5 h-5" />
              </button>
            </div>
            <div className="text-xs text-theme-text-tertiary text-center">
              {commonCurrentReplicas === null ? 'Current replicas vary across the selected workloads.' : `Current: ${commonCurrentReplicas} replicas`}
            </div>
          </div>
        )}

        <div className="max-h-48 overflow-y-auto rounded-lg border border-theme-border bg-theme-well/60 p-2.5 text-xs">
          <div className="mb-1.5 font-medium text-theme-text-secondary">Selected targets ({items.length})</div>
          <ul className="space-y-1.5">
            {entries.map((entry) => {
              const deltas = previewDeltaLines(entry.preview).filter((d) => d.path)
              const err = activeErrorFor(entry)
              return (
                <li key={entry.lockKey} className="space-y-0.5">
                  <div className="flex items-center justify-between gap-2">
                    <span className="font-mono text-theme-text-primary">{entry.label}</span>
                    {entry.completed ? (
                      <span className="text-emerald-400">Done</span>
                    ) : err ? (
                      <span className="text-red-400">Failed</span>
                    ) : entry.preview ? (
                      <span className="font-mono text-theme-text-secondary">
                        {deltas[0] ? `${deltas[0].before ?? 'unset'} → ${deltas[0].after ?? 'unset'}` : entry.preview.summary}
                      </span>
                    ) : isPreviewing ? (
                      <span className="text-theme-text-tertiary">Previewing…</span>
                    ) : null}
                  </div>
                  {entry.reapproveNotice && <div className="text-warning-text">{entry.reapproveNotice}</div>}
                  {err && <div className="text-red-400 break-words">{formatResourceActionErrorMessage(err)}</div>}
                </li>
              )
            })}
          </ul>
        </div>
      </div>
    </ActionConfirmDialog>
  )
}
