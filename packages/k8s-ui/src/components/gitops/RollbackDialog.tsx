import { useState, useEffect, useId } from 'react'
import { History, Loader2 } from 'lucide-react'

import { DialogPortal } from '../ui/DialogPortal'
import { Disclosure } from '../ui/Disclosure'
import { AlertBanner } from '../ui/drawer-components'
import { Tooltip } from '../ui/Tooltip'
import type { GitOpsSyncWindowSummary } from '../../types/gitops-insights'
import { SyncWindowDialogNotice } from './SyncWindowDialogNotice'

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
  const [multiSourceOpen, setMultiSourceOpen] = useState(false)
  const manualSyncWindowBlocked = !!syncWindow?.manualBlocked

  useEffect(() => {
    if (open) {
      setPrune(false)
      setDryRun(false)
      setMultiSourceOpen(false)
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
          <Disclosure
            open={multiSourceOpen}
            onOpenChange={setMultiSourceOpen}
            summary="Older Argo CD (< 2.12) compatibility note"
            summaryClassName="text-xs font-medium text-theme-text-tertiary hover:text-theme-text-secondary"
            chevronClassName="h-3 w-3 shrink-0"
          >
            <p className="mt-1.5 pl-4 text-xs leading-relaxed text-theme-text-secondary">
              On Argo CD before 2.12, rolling back across a single-source/multi-source change or to a multi-source entry can deploy the wrong revisions or render nothing; with prune, it can delete resources.
            </p>
          </Disclosure>
        )}
        {blockedReason && <p className="text-xs text-theme-text-secondary">{blockedReason}</p>}
        <SyncWindowDialogNotice
          operation="rollback"
          syncWindow={syncWindow}
          syncWindowState={syncWindowState}
          dryRun={dryRun}
        />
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
