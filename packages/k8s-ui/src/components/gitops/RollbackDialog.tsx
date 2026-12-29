import { useState, useEffect, useId } from 'react'
import { History, Loader2 } from 'lucide-react'

import { DialogPortal } from '../ui/DialogPortal'
import { AlertBanner } from '../ui/drawer-components'
import { Disclosure } from '../ui/Disclosure'
import { Tooltip } from '../ui/Tooltip'
import type { GitOpsSyncWindowSummary } from '../../types/gitops-insights'
import { formatSyncWindowNextChange, formatSyncWindowSentenceTiming } from './useSyncWindowRefresh'

// =============================================================================
// RollbackDialog — Argo CD Application rollback confirmation. Shared
// between per-cluster Radar (OSS web/) and Radar Hub's fleet GitOps
// detail page. Presentational only; caller mints the historyId/revision
// from the clicked GitOpsHistoryItem and handles the POST to
// /api/argo/applications/{ns}/{name}/rollback in onConfirm.
//
// Defaults are conservative: no prune (avoid surprise deletions of
// resources added after the target revision), no dry-run (default is to
// actually roll back). Operators wanting a preview check Dry Run; the
// result lands in the Activity tab.
// =============================================================================

export interface RollbackDialogProps {
  open: boolean
  // Caller provides the user-visible revision (mono SHA / tag) and the
  // history id — Argo's API uses the id, the user reads the revision.
  appLabel: string
  revision: string
  historyId?: string
  disabledReason?: string
  source?: string
  // Either the current Application or the selected entry uses plural sources.
  multiSourceWarning?: boolean
  pending?: boolean
  blockedReason?: string
  syncWindow?: GitOpsSyncWindowSummary | null
  syncWindowState?: 'loading' | 'unknown' | 'ready'
  onCancel: () => void
  onConfirm: (opts: { prune: boolean; dryRun: boolean }) => void
}

export function RollbackDialog({ open, appLabel, revision, historyId, source, multiSourceWarning, disabledReason, pending, blockedReason, syncWindow, syncWindowState, onCancel, onConfirm }: RollbackDialogProps) {
  const titleId = useId()
  const [prune, setPrune] = useState(false)
  const [dryRun, setDryRun] = useState(false)
  const manualSyncWindowBlocked = !!syncWindow?.manualBlocked
  const syncWindowChange = manualSyncWindowBlocked ? formatSyncWindowNextChange(syncWindow?.nextChange) : null
  const syncWindowTiming = manualSyncWindowBlocked ? formatSyncWindowSentenceTiming(syncWindow, syncWindowChange) : ''
  const syncWindowProjects = syncWindow?.blockingProjects?.length ? syncWindow.blockingProjects.join(', ') : (syncWindow?.project || 'default')
  const syncWindowPlural = (syncWindow?.blockingProjects?.length ?? 0) > 1

  useEffect(() => {
    if (open) {
      setPrune(false)
      setDryRun(false)
    }
  }, [open])

  return (
    <DialogPortal ariaLabelledBy={titleId} open={open} onClose={pending ? () => {} : onCancel} className="flex max-h-[calc(100vh-2rem)] w-[440px] flex-col" closable={!pending}>
      <div className="shrink-0 border-b border-theme-border px-4 py-3">
        <h2 id={titleId} className="text-sm font-semibold text-theme-text-primary">Roll back application</h2>
        <p className="mt-0.5 text-xs text-theme-text-tertiary">{appLabel}</p>
      </div>
      <div className="min-h-0 flex-1 space-y-4 overflow-y-auto px-4 py-4 text-sm">
        <div className="rounded-md border border-theme-border-subtle bg-theme-well px-3 py-2 text-xs text-theme-text-secondary">
          {dryRun
            ? 'Argo will preview syncing this application to a previous revision without applying changes.'
            : 'Argo will sync this application to a previous revision. Auto-sync is off. Later changes can still cause drift. Syncing or enabling auto-sync deploys the current revision and can undo the rollback.'}
        </div>
        {multiSourceWarning && (
          <p className="text-xs text-warning-text">
            On Argo CD before 2.12, rolling back across a single-source/multi-source change or to a multi-source entry can deploy the wrong revisions or render nothing; with prune, it can delete resources.
          </p>
        )}
        {blockedReason && <p className="text-xs text-theme-text-secondary">{blockedReason}</p>}
        {!manualSyncWindowBlocked && syncWindowState === 'loading' && (
          <p role="status" className="flex items-center gap-1.5 text-xs text-theme-text-tertiary">
            <Loader2 className="h-3.5 w-3.5 shrink-0 animate-spin" />
            Checking AppProject sync windows…
          </p>
        )}
        {!manualSyncWindowBlocked && syncWindowState === 'unknown' && (
          <AlertBanner
            variant="unknown"
            className=""
            title="Sync window status unknown"
            message="Radar couldn't verify this project's sync policy. Argo CD may hold the submitted rollback if a freeze window applies."
          />
        )}
        {manualSyncWindowBlocked && (
          <AlertBanner
            variant="warning"
            className=""
            title={syncWindow?.invalidWindow ? 'Invalid sync window is blocking manual syncs' : 'Sync window is blocking manual syncs'}
            message={
              syncWindow?.invalidWindow ? (
                <>
                  {syncWindowPlural ? 'AppProjects' : 'AppProject'}{' '}
                  <span className="font-medium text-theme-text-primary">{syncWindowProjects}</span>{' '}
                  {syncWindowPlural ? 'have' : 'has'} an invalid matching sync window with no scheduled reopening time. Submitting may leave a pending operation blocking other syncs until a project admin fixes it, or run immediately if not enforced.
                </>
              ) : (
                <>
                  {syncWindowPlural ? 'AppProjects' : 'AppProject'}{' '}
                  <span className="font-medium text-theme-text-primary">{syncWindowProjects}</span>{' '}
                  {syncWindowPlural ? 'block' : 'blocks'} manual syncs{syncWindowTiming}.{' '}
                  {dryRun
                    ? 'Even a dry run writes a pending operation that can block other syncs until the window opens, or run immediately on controllers that don\'t enforce manual sync windows.'
                    : 'Submitting may hold the rollback as Running — blocking other syncs until it runs automatically when allowed — or run it immediately on controllers that don\'t enforce manual sync windows.'}
                </>
              )
            }
          >
            <Disclosure
              className="mt-1.5"
              chevronClassName="h-3 w-3 shrink-0"
              summaryClassName="text-[11px] font-medium text-theme-text-tertiary hover:text-theme-text-secondary"
              summary="How Argo CD handles this"
            >
              <p className="mt-1 text-[11px] leading-relaxed text-theme-text-secondary">
                {syncWindow?.invalidWindow
                  ? 'Argo CD 2.11+ holds submitted rollbacks as Running until a project admin fixes the invalid sync window. Older controllers may run them immediately or hold operation termination until the AppProject is fixed.'
                  : 'Argo CD 2.11+ holds submitted rollbacks as Running until syncing is allowed. Older controllers may run them immediately or hold operation termination until the window opens.'}
              </p>
            </Disclosure>
          </AlertBanner>
        )}
        <dl className="grid grid-cols-[80px_minmax(0,1fr)] gap-x-3 gap-y-1 text-xs">
          <dt className="text-theme-text-tertiary">Revision</dt>
          <dd className="min-w-0">
            <Tooltip content={revision} delay={400} disabled={!revision} wrapperClassName="block max-w-full">
              <span className="block truncate font-mono text-theme-text-primary">{revision || '-'}</span>
            </Tooltip>
          </dd>
          {source && (
            <>
              <dt className="text-theme-text-tertiary">Source</dt>
              <dd className="min-w-0 break-words text-theme-text-primary">{source}</dd>
            </>
          )}
          {historyId && (
            <>
              <dt className="text-theme-text-tertiary">History ID</dt>
              <dd className="font-mono text-theme-text-primary">#{historyId}</dd>
            </>
          )}
        </dl>
        <div className="space-y-2">
          <p className="text-xs text-theme-text-tertiary">Uses the Application's current sync options. Sync hooks don't run.</p>
          <label className="flex items-start gap-2">
            <input
              type="checkbox"
              checked={prune}
              onChange={(e) => setPrune(e.target.checked)}
              disabled={pending}
              className="mt-0.5 h-3.5 w-3.5 cursor-pointer accent-sky-500 disabled:cursor-not-allowed"
            />
            <div className="min-w-0">
              <div className="text-xs text-theme-text-primary">Delete tracked resources that aren't in the rollback target</div>
              <div className="text-[11px] text-theme-text-tertiary">Off by default. The target's resources are still applied; other tracked resources are kept.</div>
            </div>
          </label>
          <label className="flex items-start gap-2">
            <input
              type="checkbox"
              checked={dryRun}
              onChange={(e) => setDryRun(e.target.checked)}
              disabled={pending}
              className="mt-0.5 h-3.5 w-3.5 cursor-pointer accent-sky-500 disabled:cursor-not-allowed"
            />
            <div className="min-w-0">
              <div className="text-xs text-theme-text-primary">Dry run</div>
              <div className="text-[11px] text-theme-text-tertiary">Preview the rollback without applying it.</div>
            </div>
          </label>
        </div>
      </div>
      <div className="shrink-0 border-t border-theme-border bg-theme-base px-4 py-3">
        {disabledReason && <AlertBanner variant="warning" title="Action unavailable" message={disabledReason} />}
        <div className="flex items-center justify-end gap-2">
        <button
          type="button"
          onClick={onCancel}
          disabled={pending}
          className="rounded-md border border-theme-border bg-theme-surface px-3 py-1.5 text-xs text-theme-text-secondary hover:bg-theme-hover hover:text-theme-text-primary disabled:cursor-not-allowed disabled:opacity-50"
        >
          Cancel
        </button>
        <button
          type="button"
          onClick={() => !blockedReason && !disabledReason && onConfirm({ prune, dryRun })}
          disabled={pending || !!blockedReason || !!disabledReason}
          className={
            manualSyncWindowBlocked
              ? 'inline-flex items-center gap-1.5 rounded-md bg-amber-700 px-3 py-1.5 text-xs font-medium text-white hover:bg-amber-800 disabled:cursor-not-allowed disabled:opacity-50'
              : 'inline-flex items-center gap-1.5 rounded-md border border-amber-500/40 bg-amber-500/10 px-3 py-1.5 text-xs font-medium text-amber-700 hover:bg-amber-500/20 disabled:cursor-not-allowed disabled:opacity-50 dark:text-amber-400'
          }
        >
          {pending ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <History className="h-3.5 w-3.5" />}
          {manualSyncWindowBlocked
            ? (dryRun ? 'Submit dry-run' : 'Submit rollback')
            : (dryRun ? 'Run dry-run' : 'Roll back')}
        </button>
        </div>
      </div>
    </DialogPortal>
  )
}
