import type { GitOpsComparableHistoryItem } from '@skyhook-io/k8s-ui'
import { useArgoStatus, useArgoSyncDiff } from '../../api/client'
import { RenderedChanges } from '../applications/RenderedChanges'

interface ArgoHistoryDiffLoaderProps {
  appNamespace: string
  appName: string
  renderKey?: string
  base: GitOpsComparableHistoryItem
  target: GitOpsComparableHistoryItem
  onOpenSettings?: () => void
}

function isRetryableCompareError(err: Error): boolean {
  const status = (err as { status?: number }).status
  // Only suppress Retry on deterministic client validation errors; keep Retry
  // available on 401/403/502/409/5xx so operators who fix RBAC or renew the
  // Argo CD token can retry inline without closing and reopening the panel.
  return status !== 400 && status !== 422
}

function SyncDiffBody({
  appNamespace,
  appName,
  renderKey,
  base,
  target,
}: {
  appNamespace: string
  appName: string
  renderKey?: string
  base: GitOpsComparableHistoryItem
  target: GitOpsComparableHistoryItem
}) {
  const query = useArgoSyncDiff(
    appNamespace,
    appName,
    target.id,
    base.revision,
    target.revision,
    base.id,
    renderKey,
  )
  if (query.isError) {
    const retryable = isRetryableCompareError(query.error)
    return (
      <p role="status" className="text-xs text-theme-text-secondary">
        Rendered changes unavailable. {query.error.message}
        {retryable && (
          <>
            {' '}
            <button
              type="button"
              className="font-medium text-accent-text hover:underline"
              onClick={() => { void query.refetch() }}
            >
              Retry
            </button>
          </>
        )}
      </p>
    )
  }
  if (query.isFetching || !query.data) {
    return (
      <p role="status" className="text-xs text-theme-text-secondary">
        Comparing rendered resources…
      </p>
    )
  }
  const fromLabel = `Revision #${base.id} (${base.revision.slice(0, 7)})`
  const toLabel = `Revision #${target.id} (${target.revision.slice(0, 7)})`
  return <RenderedChanges diff={query.data} fromLabel={fromLabel} toLabel={toLabel} embedded />
}

// Host wrapper for cross-revision Argo CD comparison on the GitOps Activity tab.
// Reuses the same Argo connection state, /sync-diff query, and RenderedChanges
// surface as Applications → Deploys while supporting non-adjacent retained syncs.
export function ArgoHistoryDiffLoader({
  appNamespace,
  appName,
  renderKey,
  base,
  target,
  onOpenSettings,
}: ArgoHistoryDiffLoaderProps) {
  const status = useArgoStatus()
  if (!base.id || !target.id || !base.revision || !target.revision) {
    return (
      <p role="status" className="text-xs text-theme-text-secondary">
        Rendered changes unavailable. Both retained sync IDs and Git revisions are required.
      </p>
    )
  }
  const connected = !status.isError && status.data?.connected
  const configured = !status.isError && !!status.data?.configured
  const connecting = !status.isError && !!status.data?.connecting

  if (connected) {
    return <SyncDiffBody appNamespace={appNamespace} appName={appName} renderKey={renderKey} base={base} target={target} />
  }
  const openSettings = () => {
    if (onOpenSettings) onOpenSettings()
    else window.dispatchEvent(new CustomEvent('radar:open-settings', { detail: { section: 'argocd' } }))
  }
  return (
    <p className="text-xs text-theme-text-secondary" role="status">
      {status.isPending || connecting ? (
        'Connecting to Argo CD…'
      ) : status.isError ? (
        'Rendered changes unavailable. Radar could not check the Argo CD connection.'
      ) : configured ? (
        <>
          Argo CD is configured but currently unavailable{status.data?.reason ? ` (${status.data.reason})` : ''}.{' '}
          <button
            type="button"
            className="font-medium text-accent-text hover:underline"
            onClick={openSettings}
          >
            Check Argo CD in Settings
          </button>
          .
        </>
      ) : (
        <>
          To compare rendered resources across revisions,{' '}
          <button
            type="button"
            className="font-medium text-accent-text hover:underline"
            onClick={openSettings}
          >
            connect the Argo CD API in Settings
          </button>
          .
        </>
      )}
    </p>
  )
}
