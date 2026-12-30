import { Loader2 } from 'lucide-react'

import { AlertBanner } from '../ui/drawer-components'
import { Disclosure } from '../ui/Disclosure'
import type { GitOpsSyncWindowSummary } from '../../types/gitops-insights'
import { formatSyncWindowNextChange, formatSyncWindowSentenceTiming, type SyncWindowDialogState } from './useSyncWindowRefresh'

interface SyncWindowDialogNoticeProps {
  operation: 'sync' | 'rollback'
  syncWindow?: GitOpsSyncWindowSummary | null
  syncWindowState?: SyncWindowDialogState
  dryRun?: boolean
  richResourceValidation?: boolean
}

export function SyncWindowDialogNotice({
  operation,
  syncWindow,
  syncWindowState,
  dryRun = false,
  richResourceValidation = false,
}: SyncWindowDialogNoticeProps) {
  const manualBlocked = !!syncWindow?.manualBlocked
  if (!manualBlocked) {
    if (syncWindowState === 'loading') {
      return (
        <p role="status" className="flex items-center gap-1.5 text-xs text-theme-text-tertiary">
          <Loader2 className="h-3.5 w-3.5 shrink-0 animate-spin" />
          Checking AppProject sync windows…
        </p>
      )
    }
    if (syncWindowState === 'unknown') {
      return (
        <AlertBanner
          variant="unknown"
          className=""
          title="Sync window status unknown"
          message={`Radar couldn't verify this project's sync policy. Argo CD may hold the submitted ${operation === 'rollback' ? 'rollback' : 'operation'} if a freeze window applies.`}
        />
      )
    }
    return null
  }

  const syncWindowChange = formatSyncWindowNextChange(syncWindow?.nextChange)
  const syncWindowTiming = formatSyncWindowSentenceTiming(syncWindow, syncWindowChange)
  const projects = syncWindow?.blockingProjects?.length
    ? syncWindow.blockingProjects.join(', ')
    : (syncWindow?.project || 'default')
  const plural = (syncWindow?.blockingProjects?.length ?? 0) > 1
  const isRollback = operation === 'rollback'
  const nounPlural = isRollback ? 'rollbacks' : 'operations'

  return (
    <AlertBanner
      variant="warning"
      className=""
      title={syncWindow?.invalidWindow ? 'Invalid sync window is blocking manual syncs' : 'Sync window is blocking manual syncs'}
      message={
        syncWindow?.invalidWindow ? (
          <>
            {plural ? 'AppProjects' : 'AppProject'}{' '}
            <span className="font-medium text-theme-text-primary">{projects}</span>{' '}
            {plural ? 'have' : 'has'} an invalid matching sync window with no scheduled reopening time. Submitting may leave a pending operation blocking other syncs until a project admin fixes it, or run immediately if not enforced.
          </>
        ) : (
          <>
            {plural ? 'AppProjects' : 'AppProject'}{' '}
            <span className="font-medium text-theme-text-primary">{projects}</span>{' '}
            {plural ? 'block' : 'blocks'} manual syncs{syncWindowTiming}.{' '}
            {dryRun
              ? "Even a dry run writes a pending operation that can block other syncs until the window opens, or run immediately on controllers that don't enforce manual sync windows."
              : richResourceValidation
                ? "Submitting a sync or Dry-run may hold it as Running — blocking other syncs until the window opens — or run it immediately on controllers that don't enforce manual sync windows."
                : `Submitting may hold the ${operation} as Running — blocking other syncs until it runs automatically when allowed — or run it immediately on controllers that don't enforce manual sync windows.`}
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
            ? `Argo CD 2.11+ holds submitted ${nounPlural} as Running until a project admin fixes the invalid sync window. Older controllers may run them immediately or hold operation termination until the AppProject is fixed.`
            : richResourceValidation
              ? 'Argo CD 2.11+ holds submitted syncs and Dry-run validations as Running until syncing is allowed. Older controllers may run them immediately or hold operation termination, and Dry-run may time out while leaving the operation pending.'
              : `Argo CD 2.11+ holds submitted ${nounPlural} as Running until syncing is allowed. Older controllers may run them immediately or hold operation termination until the window opens.`}
        </p>
      </Disclosure>
    </AlertBanner>
  )
}
