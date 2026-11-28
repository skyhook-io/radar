import { useState } from 'react'
import { RefreshCw } from 'lucide-react'
import { Tooltip } from '../ui/Tooltip'
import { isApiGroup } from '../resources/resource-utils-cnpg'

export type ExternalSecretRefreshState =
  | { state: 'none' }
  | { state: 'disabled'; reason: string }
  | { state: 'available' }

export function getExternalSecretRefreshState(data: any): ExternalSecretRefreshState {
  if (data?.kind !== 'ExternalSecret' || !isApiGroup(data?.apiVersion, 'external-secrets.io')) {
    return { state: 'none' }
  }
  if (data?.metadata?.deletionTimestamp) return { state: 'none' }

  if (data.apiVersion !== 'external-secrets.io/v1' && data.apiVersion !== 'external-secrets.io/v1beta1') {
    return { state: 'disabled', reason: 'Manual refresh is only supported for ExternalSecret v1 and v1beta1.' }
  }

  const policy = data?.spec?.refreshPolicy
  if (policy === 'CreatedOnce') {
    return { state: 'disabled', reason: 'Manual refresh is unavailable because this ExternalSecret only syncs once on creation.' }
  }
  if (policy !== undefined && policy !== null && policy !== '' && policy !== 'Periodic' && policy !== 'OnChange') {
    return { state: 'disabled', reason: 'Manual refresh is not supported by this ExternalSecret’s refresh policy.' }
  }

  return { state: 'available' }
}

export interface ExternalSecretRefreshActionProps {
  data: any
  namespace: string
  name: string
  onRefreshExternalSecret?: (params: { namespace: string; name: string; uid: string }) => void | Promise<unknown>
  isRefreshingExternalSecret?: boolean
}

export function ExternalSecretRefreshAction({
  data,
  namespace,
  name,
  onRefreshExternalSecret,
  isRefreshingExternalSecret,
}: ExternalSecretRefreshActionProps) {
  const refreshState = getExternalSecretRefreshState(data)
  const targetKey = `${namespace}/${name}`
  const targetUID = data?.metadata?.uid as string | undefined
  const [pending, setPending] = useState(false)
  const [requestedTarget, setRequestedTarget] = useState<{ key: string; uid?: string } | null>(null)

  if (!onRefreshExternalSecret || refreshState.state === 'none') return null

  if (refreshState.state === 'disabled') {
    return (
      <Tooltip content={refreshState.reason} delay={150}>
        <button
          type="button"
          disabled
          className="flex items-center gap-1.5 px-2.5 py-1.5 text-xs font-medium btn-brand-muted rounded-lg disabled:cursor-not-allowed disabled:opacity-50"
        >
          <RefreshCw className="w-3.5 h-3.5" />
          Request refresh
        </button>
      </Tooltip>
    )
  }

  const busy = Boolean(isRefreshingExternalSecret || pending)
  const wasRequested = !busy && requestedTarget !== null && requestedTarget.key === targetKey && requestedTarget.uid === targetUID

  const handleRequestRefresh = () => {
    if (!targetUID || busy) return
    setPending(true)
    setRequestedTarget(null)
    Promise.resolve(onRefreshExternalSecret({ namespace, name, uid: targetUID }))
      .then(() => {
        setRequestedTarget({ key: targetKey, uid: targetUID })
      })
      .catch(() => {
        setRequestedTarget(null)
      })
      .finally(() => setPending(false))
  }

  return (
    <div className="flex flex-wrap items-center gap-2">
      <Tooltip content="Ask External Secrets Operator to reconcile this ExternalSecret asynchronously" delay={150}>
        <button
          type="button"
          onClick={handleRequestRefresh}
          disabled={busy || !targetUID}
          aria-busy={busy}
          className="flex items-center gap-1.5 px-2.5 py-1.5 text-xs font-medium btn-brand-muted rounded-lg disabled:opacity-50"
        >
          <RefreshCw className={`w-3.5 h-3.5 ${busy ? 'animate-spin' : ''}`} />
          {busy ? 'Requesting refresh…' : 'Request refresh'}
        </button>
      </Tooltip>
      {wasRequested && (
        <span role="status" aria-live="polite" className="text-xs text-theme-text-secondary">
          Refresh requested
        </span>
      )}
    </div>
  )
}
