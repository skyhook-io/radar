import { useState } from 'react'
import { X } from 'lucide-react'
import { useCapabilities, useClusterInfo, useCloudInstallDiscover } from '../../api/client'
import { useConnection } from '../../context/ConnectionContext'
import { CloudHintLink } from '../cloudHints/CloudHintLink'
import { useCloudHintsEnabled } from '../cloudHints/cloudHints'
import { local, safeGet, safeSet } from '../cloudHints/hintStorage'
import { SIGNUP_QUERY } from '../cloudConnectHandoff'

// One line in the MCP setup dialog, under the local endpoint, saying what that
// endpoint covers and what Radar Cloud's covers. It shows only where the top
// bar's Radar Cloud button does (the server sends cloudConnect, and no host
// embeds Radar) and stays hidden once dismissed. The copy is about Radar
// Cloud's endpoint, never about other kubeconfig contexts: the in-product
// connect flow connects one cluster.

const DISMISS_KEY = 'radar.cloudHint.mcp.dismissed'
const DISCOVER_MAX_AGE_MS = 5 * 60_000

export function McpCloudLine({ onBeforeOpen }: { onBeforeOpen?: () => void }) {
  const hintsEnabled = useCloudHintsEnabled()
  const capabilities = useCapabilities()
  const cloudConnect = capabilities.data?.cloudConnect
  const clusterConnected = useConnection().connection.state === 'connected'
  const clusterInfo = useClusterInfo()
  const inCluster = capabilities.data?.deployment?.mode === 'in-cluster'
  const [dismissed, setDismissed] = useState(() => safeGet(local, DISMISS_KEY) === 'true')

  const enabled = hintsEnabled && !!cloudConnect && !dismissed
  // The same lookup the Cloud dialog runs when it opens: a Radar in this
  // cluster that already carries Cloud settings. Only the driver lane can run
  // it, and this line mounts only while the MCP dialog is open. An answer a few
  // minutes old is good enough for one line of wording.
  const lookup = enabled && cloudConnect?.lane === 'driver' && clusterConnected
  const discovered = useCloudInstallDiscover(lookup, clusterInfo.data?.context, { maxAgeMs: DISCOVER_MAX_AGE_MS })

  // Wait for the answer rather than swap one sentence for the other under the
  // reader's eyes.
  if (!enabled || (lookup && discovered.isPending)) return null

  // A cluster page link means that Radar points at this same Hub, so its
  // agent setup page is the right place to send someone setting up MCP.
  const connected = discovered.isError ? undefined : discovered.data?.connected[0]
  const agentsUrl = connected?.clusterUrl && cloudConnect.appUrl
    ? `${cloudConnect.appUrl}/agents${SIGNUP_QUERY}&utm_content=mcp-dialog-agents-link`
    : null

  const dismiss = () => {
    safeSet(local, DISMISS_KEY, 'true')
    setDismissed(true)
  }

  return (
    <div className="flex items-start gap-2 px-0.5 text-xs leading-relaxed text-theme-text-tertiary">
      <p className="flex-1">
        {agentsUrl ? (
          <>
            This cluster is already connected to{' '}
            <a
              href={agentsUrl}
              target="_blank"
              rel="noopener noreferrer"
              className="underline decoration-theme-border underline-offset-2 hover:text-theme-text-primary"
            >
              Radar Cloud
            </a>
            . Set up an agent there to use one endpoint for every connected cluster.
          </>
        ) : (
          <>
            {inCluster
              ? 'This endpoint covers this cluster only.'
              : 'This endpoint covers this cluster while Radar runs on this machine.'}{' '}
            <CloudHintLink
              entry="mcp"
              onBeforeOpen={(open) => {
                onBeforeOpen?.()
                open()
              }}
            />{' '}
            gives one endpoint for every connected cluster, reachable from anywhere.
          </>
        )}
      </p>
      <button
        type="button"
        onClick={dismiss}
        aria-label="Hide this line"
        className="mt-0.5 shrink-0 rounded p-0.5 text-theme-text-tertiary transition-colors hover:bg-theme-hover hover:text-theme-text-secondary"
      >
        <X className="h-3 w-3" aria-hidden />
      </button>
    </div>
  )
}
