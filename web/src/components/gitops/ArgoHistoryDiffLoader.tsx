import type { GitOpsHistoryItem } from '@skyhook-io/k8s-ui'
import { useArgoStatus, useArgoSyncDiff } from '../../api/client'
import { RenderedChanges } from '../applications/RenderedChanges'

interface ArgoHistoryDiffLoaderProps {
  appNamespace: string
  appName: string
  base: GitOpsHistoryItem
  target: GitOpsHistoryItem
  onOpenSettings?: () => void
}

function SyncDiffBody({
  appNamespace,
  appName,
  base,
  target,
}: {
  appNamespace: string
  appName: string
  base: GitOpsHistoryItem
  target: GitOpsHistoryItem
}) {
  const query = useArgoSyncDiff(
    appNamespace,
    appName,
    target.id ?? '',
    base.revision ?? '',
    target.revision ?? '',
    base.id,
  )
  if (query.isError) {
    return (
      <p role="status" className="text-xs text-theme-text-secondary">
        Rendered changes unavailable. {query.error.message}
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
  return <RenderedChanges diff={query.data} />
}

// Host wrapper for cross-revision Argo CD comparison on the GitOps Activity tab.
// Reuses the same Argo connection state, /sync-diff query, and RenderedChanges
// surface as Applications → Deploys while supporting non-adjacent retained syncs.
export function ArgoHistoryDiffLoader({
  appNamespace,
  appName,
  base,
  target,
  onOpenSettings,
}: ArgoHistoryDiffLoaderProps) {
  const status = useArgoStatus()
  const connected = !status.isError && status.data?.connected

  if (connected) {
    return <SyncDiffBody appNamespace={appNamespace} appName={appName} base={base} target={target} />
  }
  return (
    <p className="text-xs text-theme-text-secondary" role="status">
      {status.isPending ? (
        'Checking Argo CD connection…'
      ) : status.isError ? (
        'Rendered changes unavailable. Radar could not check the Argo CD connection.'
      ) : (
        <>
          To compare rendered resources across revisions,{' '}
          <button
            type="button"
            className="font-medium text-accent-text hover:underline"
            onClick={() => {
              if (onOpenSettings) onOpenSettings()
              else window.dispatchEvent(new CustomEvent('radar:open-settings', { detail: { section: 'argocd' } }))
            }}
          >
            connect the Argo CD API in Settings
          </button>
          .
        </>
      )}
    </p>
  )
}
