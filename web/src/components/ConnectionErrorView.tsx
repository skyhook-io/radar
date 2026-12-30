import { ServerOff, RefreshCw, Loader2, Copy, Check, TerminalSquare, ArrowLeft } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import type { ConnectionState } from '../context/ConnectionContext'
import { ContextSwitcher } from './ContextSwitcher'
import { parseContextName } from '../utils/context-name'
import { ClusterName } from '@skyhook-io/k8s-ui'
import { useOpenLocalTerminal } from './dock/DockContext'
import { useAuthMe, useContexts } from '../api/client'
import { Tooltip } from './ui/Tooltip'
import { Collapse, CollapseChevron } from '@skyhook-io/k8s-ui/components/ui/Collapse'
import { allShellSafe, awsProfileFlag, isShellSafeContextName } from '../utils/shell-safe'
import { apiUrl } from '../api/config'
import { useCapabilitiesContext } from '../contexts/CapabilitiesContext'
import { outageSinceLabel } from './outageSince'
import { ClusterProxyForm } from './settings/ClusterProxyForm'
import { useNavCustomization } from '../context/NavCustomization'

interface ConnectionErrorViewProps {
  connection: ConnectionState
  onRetry: () => void
  isRetrying: boolean
  // A one-click way back to the cluster the person was using.
  back?: { label: string; onBack: () => void; disabled?: boolean }
  // 'switch': a switch Radar refused before leaving the current cluster.
  // Nothing re-checks that cluster in the background, so the note saying so
  // is left out.
  variant?: 'connection' | 'switch'
}

interface CommandHint {
  label: string
  command: string
  runnable?: boolean
}

interface AuthHints {
  title: string
  hints: string[]
  /** Primary auth command — usually sufficient on its own */
  authCommand?: CommandHint
  /** Secondary command shown as fallback if primary doesn't resolve the issue */
  fallbackCommand?: CommandHint
  /** Set when authCommand is a diagnostic rather than a re-auth — suppresses the "Authenticate in terminal" button */
  hideAuthButton?: boolean
}

// kubectl runs the same credential command and prints its real error, and a
// browser or MFA sign-in can finish there. Never offer the credential command
// itself: it prints a live access token.
function kubectlCheckCommand(context: string, runInTerminal: boolean): CommandHint | undefined {
  if (!isShellSafeContextName(context)) return undefined
  return {
    label: 'Run this to see the sign-in error and finish signing in:',
    command: `kubectl --context ${context} version`,
    runnable: runInTerminal,
  }
}

function getAuthHints(context: string, awsProfile?: string, runInTerminal = true): AuthHints {
  const parsed = parseContextName(context)

  switch (parsed.provider) {
    case 'GKE': {
      const result: AuthHints = {
        title: 'GKE Authentication Failed',
        hints: ['Radar could not get Google Cloud credentials for this context.'],
        authCommand: { label: 'Refresh Google Cloud credentials:', command: 'gcloud auth login' },
      }
      if (parsed.region && parsed.account && allShellSafe(parsed.clusterName, parsed.region, parsed.account)) {
        const isZone = /^[a-z]+-[a-z]+\d+-[a-z]$/.test(parsed.region)
        const flag = isZone ? '--zone' : '--region'
        result.fallbackCommand = {
          label: 'If that doesn\'t work, refresh cluster credentials:',
          command: `gcloud container clusters get-credentials ${parsed.clusterName} ${flag} ${parsed.region} --project ${parsed.account}`,
        }
      }
      return result
    }
    case 'EKS': {
      const profileFlag = awsProfileFlag(awsProfile)
      const result: AuthHints = {
        title: 'EKS Authentication Failed',
        hints: [
          'Radar could not get AWS credentials for this context.',
          'For AWS SSO contexts, the SSO session may need login.',
        ],
        authCommand: { label: 'If this context uses AWS SSO, refresh credentials:', command: `aws sso login${profileFlag}` },
      }
      if (parsed.region && allShellSafe(parsed.clusterName, parsed.region)) {
        result.fallbackCommand = {
          label: 'If that doesn\'t work, refresh cluster credentials:',
          command: `aws eks update-kubeconfig --name ${parsed.clusterName} --region ${parsed.region}${profileFlag}`,
        }
      }
      return result
    }
    case 'AKS':
      return {
        title: 'AKS Authentication Failed',
        hints: ['Radar could not get Azure credentials for this context.'],
        authCommand: { label: 'Refresh Azure credentials:', command: 'az login' },
        fallbackCommand: { label: 'If that doesn\'t work, refresh cluster credentials:', command: 'az aks get-credentials --name <cluster> --resource-group <rg>', runnable: false },
      }
    default:
      return {
        title: 'Authentication Failed',
        hints: [
          'Radar could not get Kubernetes credentials for this context',
          'Sign in again the way you usually do for this cluster, then use Retry Connection',
        ],
        authCommand: kubectlCheckCommand(context, runInTerminal),
      }
  }
}

export function getAuthRejectedHints(context: string, awsProfile?: string): AuthHints {
  const parsed = parseContextName(context)

  switch (parsed.provider) {
    case 'EKS': {
      const profileFlag = awsProfileFlag(awsProfile)
      const result: AuthHints = {
        title: 'EKS Could Not Authenticate This Request',
        hints: [
          'EKS returned HTTP 401, so Kubernetes could not authenticate this request.',
          'The AWS credential may be missing, stale, or revoked, or its IAM principal may not be mapped through an EKS access entry or the cluster\'s legacy aws-auth configuration.',
          'If the credential is current, ask a cluster admin to verify the mapping for the IAM principal used by this context.',
          profileFlag
            ? 'The commands below use the AWS profile pinned by this context\'s kubeconfig exec block. If it also pins --role-arn, inspect that role instead.'
            : 'The diagnostic uses the terminal\'s current AWS profile. If the kubeconfig exec block pins AWS_PROFILE or --role-arn, use that profile or role instead.',
          'API and API_AND_CONFIG_MAP modes use access entries; CONFIG_MAP mode uses the aws-auth ConfigMap.',
        ],
        fallbackCommand: {
          label: profileFlag ? 'If this profile uses AWS SSO, re-login and retry:' : 'If this context uses the current AWS SSO profile, re-login and retry:',
          command: `aws sso login${profileFlag}`,
        },
      }
      if (parsed.region && allShellSafe(parsed.clusterName, parsed.region)) {
        result.authCommand = {
          label: profileFlag
            ? 'Inspect the caller and authentication mode for the pinned AWS profile:'
            : 'Inspect the caller and authentication mode for the current terminal AWS profile:',
          command: `aws sts get-caller-identity${profileFlag} && aws eks describe-cluster --name ${parsed.clusterName} --region ${parsed.region}${profileFlag} --query cluster.accessConfig.authenticationMode --output text`,
        }
        // A diagnostic, not a re-auth — the "Authenticate in terminal" button
        // would misrepresent what running it does.
        result.hideAuthButton = true
      }
      return result
    }
    case 'GKE': {
      const result: AuthHints = {
        title: 'GKE Could Not Authenticate This Request',
        hints: [
          'GKE returned HTTP 401, so Kubernetes could not authenticate this request.',
          'The credential or auth plugin may be missing or misconfigured, or the OAuth token may be stale or revoked.',
        ],
        authCommand: { label: 'Refresh Google Cloud credentials:', command: 'gcloud auth login' },
      }
      if (parsed.region && parsed.account && allShellSafe(parsed.clusterName, parsed.region, parsed.account)) {
        const isZone = /^[a-z]+-[a-z]+\d+-[a-z]$/.test(parsed.region)
        const flag = isZone ? '--zone' : '--region'
        result.fallbackCommand = {
          label: 'If that doesn\'t work, refresh cluster credentials:',
          command: `gcloud container clusters get-credentials ${parsed.clusterName} ${flag} ${parsed.region} --project ${parsed.account}`,
        }
      }
      return result
    }
    case 'AKS':
      return {
        title: 'AKS Could Not Authenticate This Request',
        hints: [
          'AKS returned HTTP 401, so Kubernetes could not authenticate this request.',
          'The credential may be missing, stale, or revoked — re-authenticating usually resolves this.',
        ],
        authCommand: { label: 'Refresh Azure credentials:', command: 'az login' },
        fallbackCommand: { label: 'If that doesn\'t work, refresh cluster credentials:', command: 'az aks get-credentials --name <cluster> --resource-group <rg>', runnable: false },
      }
    default:
      return {
        title: 'Kubernetes Could Not Authenticate This Request',
        hints: [
          'The Kubernetes API returned HTTP 401, so it could not authenticate this request.',
          'The kubeconfig user may not have supplied a credential, or its credential may be expired or revoked.',
          'If the cluster maps identities explicitly, the principal used by this context may not be mapped yet.',
        ],
      }
  }
}

function getAuthPluginStuckHints(context: string, backgroundRecovery = true, runInTerminal = true): AuthHints {
  return {
    title: 'Credential Plugin Stopped Responding',
    hints: [
      'The credential command configured by this kubeconfig did not return before the deadline.',
      'Check that your cloud-provider CLI and its identity-provider or network dependencies are responsive.',
      backgroundRecovery
        ? 'Radar will keep checking in the background and reconnect when the credential command recovers.'
        : 'Once the credential command responds, use Retry Connection.',
    ],
    authCommand: kubectlCheckCommand(context, runInTerminal),
  }
}

function getTimeoutHints(context: string, awsProfile?: string): AuthHints | null {
  const parsed = parseContextName(context)
  const baseHints = [
    'The Kubernetes API did not respond before the deadline.',
    'Check VPN, firewall rules, and whether the cluster endpoint is reachable.',
  ]

  switch (parsed.provider) {
    case 'GKE': {
      const result: AuthHints = {
        title: 'Connection Timed Out',
        hints: [...baseHints, 'If the endpoint is reachable, Google Cloud credentials may need refresh.'],
        authCommand: { label: 'If network access looks healthy, refresh Google Cloud credentials:', command: 'gcloud auth login' },
      }
      if (parsed.region && parsed.account && allShellSafe(parsed.clusterName, parsed.region, parsed.account)) {
        const isZone = /^[a-z]+-[a-z]+\d+-[a-z]$/.test(parsed.region)
        const flag = isZone ? '--zone' : '--region'
        result.fallbackCommand = {
          label: 'If that does not work, refresh cluster credentials:',
          command: `gcloud container clusters get-credentials ${parsed.clusterName} ${flag} ${parsed.region} --project ${parsed.account}`,
        }
      }
      return result
    }
    case 'EKS': {
      const profileFlag = awsProfileFlag(awsProfile)
      const result: AuthHints = {
        title: 'Connection Timed Out',
        hints: [...baseHints, 'If the endpoint is reachable, AWS credentials or SSO may need refresh.'],
        authCommand: { label: 'If this context uses AWS SSO and network access looks healthy, refresh credentials:', command: `aws sso login${profileFlag}` },
      }
      if (parsed.region && allShellSafe(parsed.clusterName, parsed.region)) {
        result.fallbackCommand = {
          label: 'If that does not work, refresh cluster credentials:',
          command: `aws eks update-kubeconfig --name ${parsed.clusterName} --region ${parsed.region}${profileFlag}`,
        }
      }
      return result
    }
    case 'AKS':
      return {
        title: 'Connection Timed Out',
        hints: [...baseHints, 'If the endpoint is reachable, Azure credentials may need refresh.'],
        authCommand: { label: 'If network access looks healthy, refresh Azure credentials:', command: 'az login' },
        fallbackCommand: { label: 'If that does not work, refresh cluster credentials:', command: 'az aks get-credentials --name <cluster> --resource-group <rg>', runnable: false },
      }
    default:
      return null
  }
}

const errorHints: Record<string, { title: string; hints: string[] }> = {
  config: {
    title: 'Kubeconfig Problem',
    hints: [
      'Radar could not load a usable kubeconfig for this context',
      'If the file exists, check the local Radar logs for the exact parse or load failure',
      'If no kubeconfig is configured, Radar checks ~/.kube/config; set KUBECONFIG or pass --kubeconfig <path> for another location',
    ],
  },
  rbac: {
    title: 'Insufficient Permissions',
    hints: [
      'Your user account can connect but lacks required RBAC permissions',
      'Ask your cluster admin for a ClusterRole with list/watch access',
      'For read-only access, the built-in "view" ClusterRole is usually sufficient',
      'You can also try: kubectl auth can-i --list',
    ],
  },
  network: {
    title: 'Network Unreachable',
    hints: [
      'The cluster may be unreachable from your network',
      'Check if VPN connection is required',
      'Verify firewall rules allow access',
      'Confirm the cluster is running',
    ],
  },
  tls: {
    title: 'Certificate Error',
    hints: [
      'Radar reached the Kubernetes API, but the TLS handshake failed',
      'If the error mentions "bad certificate" or "certificate required", the cluster rejected Radar\'s client certificate — it may have expired (kubeadm certs expire after a year). Renew it (e.g. kubeadm certs renew) or re-download the kubeconfig',
      'Otherwise check the kubeconfig cluster server hostname and certificate-authority settings',
      'If this cluster intentionally uses a private CA, refresh the kubeconfig for this context',
    ],
  },
  timeout: {
    title: 'Connection Timed Out',
    hints: [
      'The cluster is taking too long to respond',
      'The cluster may be under heavy load',
      'Network latency may be too high',
      'Try again or check cluster health',
    ],
  },
  unknown: {
    title: 'Connection Failed',
    hints: [
      'Check your kubeconfig is valid',
      'Verify the cluster endpoint is correct',
      'Try switching to a different context',
    ],
  },
}

export function CopyableCommand({ command, onRunInTerminal }: { command: string; onRunInTerminal?: (command: string) => void }) {
  const [copied, setCopied] = useState(false)
  const commandParts = command.split(/(\s+)/)

  const handleCopy = () => {
    navigator.clipboard.writeText(command).then(() => {
      setCopied(true)
      setTimeout(() => setCopied(false), 2000)
    }).catch(() => {
      // Clipboard API may be unavailable (e.g., non-HTTPS context)
    })
  }

  return (
    <div className="mt-2 flex items-center gap-2 bg-theme-elevated border border-theme-border rounded-md px-3 py-2 group">
      <code className="text-xs font-mono text-theme-text-primary flex-1 min-w-0 select-all whitespace-pre-wrap break-normal">
        {commandParts.map((part, index) => (
          /\s+/.test(part) ? part : <span key={index} className="inline-block whitespace-nowrap">{part}</span>
        ))}
      </code>
      {onRunInTerminal && (
        <Tooltip content="Run in terminal" wrapperClassName="shrink-0">
          <button
            type="button"
            onClick={() => onRunInTerminal(command)}
            aria-label="Run command in terminal"
            className="shrink-0 text-theme-text-tertiary hover:text-theme-text-secondary transition-colors"
          >
            <TerminalSquare className="w-3.5 h-3.5" />
          </button>
        </Tooltip>
      )}
      <Tooltip content="Copy to clipboard" wrapperClassName="shrink-0">
        <button
          type="button"
          onClick={handleCopy}
          aria-label="Copy command to clipboard"
          className="shrink-0 text-theme-text-tertiary hover:text-theme-text-secondary transition-colors"
        >
          {copied ? (
            <Check className="w-3.5 h-3.5 text-green-400" />
          ) : (
            <Copy className="w-3.5 h-3.5" />
          )}
        </button>
      </Tooltip>
    </div>
  )
}

export function selectConnectionHints(errorType: string | undefined, context: string, originalContext?: string, awsProfile?: string, backgroundRecovery = true, runInTerminal = true): AuthHints | null {
  const parsedContext = originalContext || context
  switch (errorType) {
    case 'auth':
      return getAuthHints(parsedContext, awsProfile, runInTerminal)
    case 'auth-rejected':
      return getAuthRejectedHints(parsedContext, awsProfile)
    case 'auth-plugin-stuck':
      return getAuthPluginStuckHints(parsedContext, backgroundRecovery, runInTerminal)
    case 'timeout':
      return getTimeoutHints(parsedContext, awsProfile)
    default:
      return null
  }
}

export function ConnectionErrorView({ connection, onRetry, isRetrying, back, variant = 'connection' }: ConnectionErrorViewProps) {
  // For auth errors, generate context-aware hints with a specific re-auth command
  const isAuth = connection.errorType === 'auth'
  const isAuthRejected = connection.errorType === 'auth-rejected'
  const isAuthPluginStuck = connection.errorType === 'auth-plugin-stuck'
  const isAuthError = isAuth || isAuthRejected || isAuthPluginStuck
  const { data: contexts, isLoading: contextsLoading } = useContexts()
  const matchedContext = contexts?.find((context) => context.name === connection.context)
  const originalContext = matchedContext?.originalName
  const awsProfile = contextsLoading ? undefined : matchedContext?.awsProfile
  const since = outageSinceLabel(connection.disconnectedAt)
  const { localTerminal, clusterProxy } = useCapabilitiesContext()
  // After a refused switch the terminal opens on the current cluster's
  // kubeconfig, which may not hold the target context, so that screen is copy-only.
  const commandInfo = selectConnectionHints(connection.errorType, connection.context || '', originalContext, awsProfile, variant === 'connection' && !connection.autoRetryStopped, variant === 'connection')
  const errorInfo = commandInfo || errorHints[connection.errorType || 'unknown'] || errorHints.unknown
  const openLocalTerminal = useOpenLocalTerminal()
  const { data: authMe } = useAuthMe()
  const headerHidden = useNavCustomization().embedded === true
  const rawErrorDefaultOpen = !connection.errorType || connection.errorType === 'unknown'
  const [showRawError, setShowRawError] = useState(rawErrorDefaultOpen)
  const savedProxyUrl = matchedContext?.proxyUrl
  const proxyStoreError = matchedContext?.proxyError
  // Opens on its own when a proxy is already saved, or the saved proxies
  // can't be read, since either may be the cause.
  const [showProxy, setShowProxy] = useState<boolean | null>(null)
  const proxyOpen = showProxy ?? !!(savedProxyUrl || proxyStoreError)
  // A proxy save outlives this screen. Its retry must not: the user may have
  // gone back, or be looking at another cluster's failure by then.
  const shownContext = useRef<string | undefined>(undefined)
  useEffect(() => {
    shownContext.current = connection.context
    return () => { shownContext.current = undefined }
  }, [connection.context])
  const retryAfterProxySave = () => {
    if (shownContext.current === connection.context) onRetry()
  }

  useEffect(() => {
    setShowRawError(rawErrorDefaultOpen)
  }, [connection.error, rawErrorDefaultOpen])

  // The local terminal is only available in unauthenticated local mode, but
  // authMe may still be loading when the capability response arrives.
  const retryCmd = `curl -s -X POST http://${window.location.host}${apiUrl('/connection/retry')} > /dev/null`

  const handleAuthInTerminal = () => {
    if (!commandInfo?.authCommand) return
    // The follow-up retry reconnects the current context, so it only belongs on
    // the screen for a lost connection, not on one for a refused switch.
    const cmd = authMe?.authEnabled === false && variant === 'connection'
      ? `${commandInfo.authCommand.command} && ${retryCmd}`
      : commandInfo.authCommand.command
    openLocalTerminal({
      initialCommand: cmd,
      title: 'Auth',
    })
  }

  const handleRunInTerminal = (command: string) => {
    openLocalTerminal({ initialCommand: command, title: 'Auth' })
  }

  if (connection.errorType === 'switch-stopped') {
    return (
      <div className="flex-1 flex flex-col items-center justify-center gap-3 px-8 text-center">
        <h2 className="text-xl font-semibold text-theme-text-primary">Cluster switch stopped</h2>
        <p className="text-sm text-theme-text-secondary">The previous connection was closed. Choose a cluster to reconnect.</p>
        <div className="flex flex-wrap items-center justify-center gap-3">
          <ContextSwitcher triggerName="Choose a cluster" />
          {back && <button type="button" className="btn-secondary px-3 py-1.5" disabled={back.disabled} onClick={back.onBack}>Reconnect to {back.label}</button>}
        </div>
      </div>
    )
  }

  // A startup setting kept Radar from connecting, and the error names the
  // setting to change. Settings are read at startup, so retrying or switching
  // context can't clear it: only the message, no recovery actions.
  if (connection.errorType === 'settings') {
    return (
      <div className="flex-1 flex items-start justify-center pt-12 px-8">
        <div className="max-w-xl w-full flex flex-col items-center text-center">
          <div className="w-14 h-14 rounded-full bg-red-500/10 flex items-center justify-center mb-5">
            <ServerOff className="w-8 h-8 text-red-400" />
          </div>
          <h2 className="text-xl font-semibold text-theme-text-primary mb-6">Settings Need a Change</h2>
          <div className="w-full bg-theme-surface border border-theme-border rounded-lg p-4 text-left">
            <p className="text-sm text-theme-text-secondary break-words">{connection.error}</p>
          </div>
        </div>
      </div>
    )
  }

  const showAuthButton = Boolean(localTerminal && isAuthError && !commandInfo?.hideAuthButton && commandInfo?.authCommand && commandInfo.authCommand.runnable !== false)
  // The next step leads: log in when Radar can run the login for you; after a
  // refused switch, go back to the cluster that still works; otherwise retry.
  const primary = showAuthButton ? 'auth' : variant === 'switch' && back ? 'back' : 'retry'
  const title = variant === 'switch'
    ? <>Couldn&apos;t switch to {connection.context ? <ClusterName name={connection.context} /> : 'the cluster'}</>
    : errorInfo.title

  const retryButton = (
    <button
      key="retry"
      onClick={onRetry}
      disabled={isRetrying}
      className={`inline-flex items-center gap-2 px-4 py-2 rounded-lg whitespace-nowrap ${primary === 'retry' ? 'btn-brand' : 'btn-secondary'}`}
    >
      {isRetrying ? <Loader2 className="w-4 h-4 animate-spin" /> : <RefreshCw className="w-4 h-4" />}
      {isRetrying ? 'Connecting...' : 'Retry Connection'}
    </button>
  )
  const backButton = back && (
    <button
      key="back"
      onClick={back.onBack}
      disabled={back.disabled}
      className={`inline-flex items-center gap-2 px-4 py-2 rounded-lg whitespace-nowrap ${primary === 'back' ? 'btn-brand' : 'btn-secondary'}`}
    >
      <ArrowLeft className="w-4 h-4" />
      Back to {back.label}
    </button>
  )
  const authButton = showAuthButton && (
    <button key="auth" onClick={handleAuthInTerminal} className="inline-flex items-center gap-2 px-4 py-2 btn-brand rounded-lg whitespace-nowrap">
      <TerminalSquare className="w-4 h-4" />
      Authenticate in terminal
    </button>
  )
  const actions = primary === 'auth'
    ? [authButton, retryButton, backButton]
    : primary === 'back'
      ? [backButton, retryButton]
      : [retryButton, backButton]

  // Sits a little above the middle when there is room, and rises to the top,
  // then scrolls, when the bottom dock takes the space: the buttons stay above it.
  return (
    <div className="flex-1 min-h-0 overflow-y-auto flex flex-col px-8">
      <div className="flex-[2_1_0] min-h-6" />
      <div className="max-w-xl w-full mx-auto shrink-0">
        <div className="flex flex-col items-center text-center">
          <div className="w-14 h-14 rounded-full bg-red-500/10 flex items-center justify-center mb-4">
            <ServerOff className="w-8 h-8 text-red-400" />
          </div>

          <h2 className="text-xl font-semibold text-theme-text-primary mb-1.5 inline-flex flex-wrap items-center justify-center gap-x-1.5">
            {title}
          </h2>

          <div className="space-y-1">
            {variant === 'switch' ? (
              <p className="text-sm text-theme-text-secondary">
                {errorInfo.title}
                {back && <> · You&apos;re still on <span className="font-medium text-theme-text-primary">{back.label}</span></>}
              </p>
            ) : (
              <p className="text-sm text-theme-text-secondary inline-flex items-center gap-1.5">
                Context: {connection.context ? (
                  <ClusterName name={connection.context} />
                ) : (
                  <span className="inline-code">(none)</span>
                )}
                {since && <span>· since {since}</span>}
              </p>
            )}

            {connection.clusterName && (
              <p className="text-sm text-theme-text-secondary">
                Cluster: <span className="inline-code">{connection.clusterName}</span>
              </p>
            )}
          </div>

          <div className="mt-5 flex flex-wrap items-center justify-center gap-3">
            {actions}
            {/* With a way back on screen, the header picker covers switching
                elsewhere, unless an embedding host hides the header. */}
            {connection.context && (!back || headerHidden) && <ContextSwitcher triggerName="Switch context" />}
          </div>

          {isAuthError && variant === 'connection' && (
            <p className="mt-3 text-xs text-theme-text-tertiary">
              {connection.autoRetryStopped ? 'Radar stopped checking automatically. Sign in, then use Retry Connection.' : isAuthRejected
                ? 'Radar re-checks in the background — access changes are picked up automatically. Use Retry Connection to check immediately.'
                : isAuthPluginStuck
                  ? 'Radar re-checks in the background and reconnects when the credential plugin responds. Use Retry Connection to check immediately.'
                  : 'Radar re-checks in the background and reconnects once credentials are refreshed. Use Retry Connection to check immediately.'}
            </p>
          )}

          <div className="w-full mt-6 bg-theme-surface border border-theme-border rounded-lg p-4 text-left">
            <h3 className="text-sm font-medium text-theme-text-primary mb-2">
              {commandInfo?.authCommand ? 'How to fix' : 'What to check'}
            </h3>
            <ul className="text-sm text-theme-text-secondary space-y-1">
              {errorInfo.hints.map((hint, i) => (
                <li key={i} className="flex items-start gap-2">
                  <span className="text-theme-text-tertiary mt-0.5">-</span>
                  <span>{hint}</span>
                </li>
              ))}
            </ul>
            {commandInfo?.authCommand && (
              <div className="mt-3">
                <p className="text-xs text-theme-text-tertiary">{commandInfo.authCommand.label}</p>
                <CopyableCommand command={commandInfo.authCommand.command} onRunInTerminal={!localTerminal || commandInfo.authCommand.runnable === false ? undefined : handleRunInTerminal} />
              </div>
            )}
            {commandInfo?.fallbackCommand && (
              <div className="mt-4 pt-3 border-t border-theme-border/50">
                <p className="text-xs text-theme-text-tertiary">{commandInfo.fallbackCommand.label}</p>
                <CopyableCommand command={commandInfo.fallbackCommand.command} onRunInTerminal={!localTerminal || commandInfo.fallbackCommand.runnable === false ? undefined : handleRunInTerminal} />
              </div>
            )}
            {connection.error && (
              <div className="mt-4 pt-3 border-t border-theme-border/50">
                <button
                  type="button"
                  aria-expanded={showRawError}
                  aria-controls="connection-raw-error"
                  onClick={() => setShowRawError((open) => !open)}
                  className="flex items-center gap-1 text-xs font-medium text-theme-text-tertiary hover:text-theme-text-secondary transition-colors"
                >
                  <CollapseChevron open={showRawError} className="h-3.5 w-3.5" />
                  Raw error
                </button>
                <Collapse open={showRawError} id="connection-raw-error">
                  <div className="mt-2 bg-theme-elevated border border-theme-border rounded-md p-3 overflow-auto max-h-32">
                    <code className="text-xs text-theme-text-tertiary font-mono whitespace-pre-wrap break-words">
                      {connection.error}
                    </code>
                  </div>
                </Collapse>
              </div>
            )}
          </div>

          {clusterProxy && connection.context && connection.errorType !== 'config' && (
            <div className="w-full bg-theme-surface border border-theme-border rounded-lg p-4 mt-4 text-left">
              <button
                type="button"
                aria-expanded={proxyOpen}
                aria-controls="connection-proxy"
                onClick={() => setShowProxy(!proxyOpen)}
                className="flex items-center gap-1 text-sm font-medium text-theme-text-primary"
              >
                <CollapseChevron open={proxyOpen} className="h-3.5 w-3.5" />
                Connect through a proxy
              </button>
              <Collapse open={proxyOpen} id="connection-proxy">
                <div className="mt-3">
                  <ClusterProxyForm key={connection.context} context={connection.context} savedProxyUrl={savedProxyUrl} issue={matchedContext?.proxyIssue} storeError={proxyStoreError} onSaved={retryAfterProxySave} />
                </div>
              </Collapse>
            </div>
          )}
        </div>
      </div>
      <div className="flex-[3_1_0] min-h-6" />
    </div>
  )
}
