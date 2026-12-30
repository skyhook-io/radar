import { useRef, useEffect, useState, useCallback, type ReactNode } from 'react'
import { X, Copy, Check, Radio, Terminal, MessageSquare, Code2, Pin } from 'lucide-react'
import { apiUrl, getAuthHeaders, getCredentialsMode } from '../../api/config'
import { MCP_TOOL_CATALOG } from './mcpToolCatalog'
import { Tooltip } from '../ui/Tooltip'
import { Disclosure } from '@skyhook-io/k8s-ui/components/ui/Disclosure'
import { copyText } from '@skyhook-io/k8s-ui/utils/clipboard'

const MCP_EXAMPLE_PROMPT ="Use Radar to find what's broken in my cluster and why."

interface MCPSetupDialogProps {
  open: boolean
  onClose: () => void
  readOnly?: boolean
  execTools?: boolean
  httpTools?: boolean
  /** Whether the native Helm MCP tool is registered; target Kubernetes permissions still required. */
  helmTools?: boolean
  /** Whether the cluster serves Trivy's reports, the only place list_vulnerabilities is listed. */
  vulnerabilityTools?: boolean
  applicationEvidenceAvailable?: boolean
  mcpUrl: string
  /** Opens Radar's own investigation composer. Omit where investigations can't run. */
  onInvestigate?: () => void
  /** A line under the endpoint about Radar Cloud's endpoint; it gates itself. */
  cloudLine?: ReactNode
}

function CopyButton({ text }: { text: string }) {
  const [copied, setCopied] = useState(false)

  const handleCopy = () => {
    // Plain-HTTP origins and denied permission reject the async Clipboard API;
    // copyText falls back, and the tick must not claim a copy that didn't happen.
    void copyText(text).then((ok) => {
      if (!ok) return
      setCopied(true)
      setTimeout(() => setCopied(false), 2000)
    })
  }

  return (
    <Tooltip content="Copy to clipboard" position="left" wrapperClassName="absolute top-2 right-2">
    <button
      onClick={handleCopy}
      aria-label={copied ? 'Copied' : 'Copy to clipboard'}
      className="p-1.5 rounded-md bg-theme-elevated/50 hover:bg-theme-elevated text-theme-text-tertiary hover:text-theme-text-secondary transition-colors"
    >
      {copied ? <Check className="w-3.5 h-3.5 text-green-500" /> : <Copy className="w-3.5 h-3.5" />}
    </button>
    </Tooltip>
  )
}

function CodeBlock({ children }: { children: string }) {
  return (
    <div className="relative group">
      <pre className="bg-theme-well rounded-md px-3 py-2.5 text-xs font-mono text-theme-text-secondary overflow-x-auto whitespace-pre-wrap break-all">
        {children}
      </pre>
      <CopyButton text={children} />
    </div>
  )
}

export function MCPSetupDialog({ open, onClose, mcpUrl, readOnly = false, execTools, httpTools, helmTools, vulnerabilityTools = false, onInvestigate, applicationEvidenceAvailable = false, cloudLine }: MCPSetupDialogProps) {
  const dialogRef = useRef<HTMLDivElement>(null)
  const [isDesktop, setIsDesktop] = useState(false)
  const [portPinned, setPortPinned] = useState(false)
  const [pinning, setPinning] = useState(false)
  const [pinSuccess, setPinSuccess] = useState(false)
  const [pinError, setPinError] = useState('')

  useEffect(() => {
    if (!open) return
    setPinSuccess(false)
    setPinError('')
    fetch(apiUrl('/config'), { credentials: getCredentialsMode(), headers: getAuthHeaders() })
      .then((res) => res.ok ? res.json() : null)
      .then((data) => {
        if (data) {
          setIsDesktop(data.isDesktop ?? false)
          setPortPinned(data.file?.port != null && data.file.port > 0)
        }
      })
      .catch((err) => console.warn('[mcp-setup] Failed to load config:', err))
  }, [open])

  const handlePinPort = useCallback(async () => {
    const currentPort = Number(window.location.port) || 80
    setPinning(true)
    setPinError('')
    try {
      const configRes = await fetch(apiUrl('/config'), { credentials: getCredentialsMode(), headers: getAuthHeaders() })
      if (!configRes.ok) {
        setPinError('Failed to load current config')
        return
      }
      const configData = await configRes.json()
      const updated = { ...configData.file, port: currentPort }
      const res = await fetch(apiUrl('/config'), {
        method: 'PUT',
        credentials: getCredentialsMode(),
        headers: { 'Content-Type': 'application/json', ...getAuthHeaders() },
        body: JSON.stringify(updated),
      })
      if (res.ok) {
        setPortPinned(true)
        setPinSuccess(true)
      } else {
        setPinError('Failed to save port configuration')
      }
    } catch {
      setPinError('Failed to pin port — check server connection')
    } finally {
      setPinning(false)
    }
  }, [])

  useEffect(() => {
    if (!open) return
    const handleKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') onClose()
    }
    document.addEventListener('keydown', handleKeyDown)
    return () => document.removeEventListener('keydown', handleKeyDown)
  }, [open, onClose])

  useEffect(() => {
    if (open && dialogRef.current) {
      dialogRef.current.focus()
    }
  }, [open])

  if (!open) return null

  const currentPort = Number(window.location.port) || 80

  const tools = MCP_TOOL_CATALOG
    .filter((tool) => (!readOnly || !tool.write) && (tool.name !== 'exec_pod' || execTools) && (tool.name !== 'curl_service' || httpTools) && (tool.name !== 'manage_helm' || helmTools) && (tool.name !== 'list_vulnerabilities' || vulnerabilityTools) && (!tool.localOnly || (!readOnly && applicationEvidenceAvailable)))
    .map((tool) => readOnly && tool.name === 'diagnose'
      ? { ...tool, params: tool.params.filter((param) => param.arg !== 'in_cluster') }
      : tool)

  const mcpServersUrlConfig = (key: 'url' | 'serverUrl') => JSON.stringify({
    mcpServers: {
      radar: {
        [key]: mcpUrl,
      }
    }
  }, null, 2)

  const vsCodeConfig = JSON.stringify({
    servers: {
      radar: {
        type: "http",
        url: mcpUrl,
      }
    }
  }, null, 2)

  const opencodeConfig = JSON.stringify({
    mcp: {
      radar: {
        type: "remote",
        url: mcpUrl,
        enabled: true,
      }
    }
  }, null, 2)

  const clineConfig = JSON.stringify({
    mcpServers: {
      radar: {
        type: "streamableHttp",
        url: mcpUrl,
      }
    }
  }, null, 2)

  // mcp-remote rejects plain http:// unless the host is localhost/127.0.0.1 or --allow-http is passed.
  const parsedMcpUrl = new URL(mcpUrl)
  const mcpRemoteNeedsAllowHttp = parsedMcpUrl.protocol === 'http:' && parsedMcpUrl.hostname !== 'localhost' && parsedMcpUrl.hostname !== '127.0.0.1'
  const mcpRemoteArgs = ['-y', 'mcp-remote', mcpUrl, ...(mcpRemoteNeedsAllowHttp ? ['--allow-http'] : [])]
  const claudeDesktopConfig = JSON.stringify({
    mcpServers: {
      radar: {
        command: "npx",
        args: mcpRemoteArgs,
      }
    }
  }, null, 2)

  const zedConfig = JSON.stringify({
    context_servers: {
      radar: {
        url: mcpUrl,
      }
    }
  }, null, 2)

  const geminiConfig = JSON.stringify({
    mcpServers: {
      radar: {
        httpUrl: mcpUrl,
      }
    }
  }, null, 2)

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center">
      <div className="absolute inset-0 bg-black/60 backdrop-blur-sm" onClick={onClose} />
      <div
        ref={dialogRef}
        tabIndex={-1}
        className="relative dialog max-w-3xl w-full mx-4 outline-none max-h-[85vh] flex flex-col"
      >
        {/* Header */}
        <div className="flex items-center justify-between px-6 py-4 border-b border-theme-border/50 shrink-0">
          <div className="flex items-center gap-3">
            <Radio className="w-5 h-5 text-purple-400" />
            <h3 className="text-lg font-semibold text-theme-text-primary">MCP Server</h3>
          </div>
          <button onClick={onClose} className="p-1.5 hover:bg-theme-elevated rounded-md transition-colors">
            <X className="w-5 h-5 text-theme-text-tertiary" />
          </button>
        </div>

        {/* Scrollable content */}
        <div className="overflow-y-auto flex-1 min-h-0 px-6 py-5 space-y-6">
          {/* Explanation */}
          <div className="space-y-3">
            <h4 className="text-sm font-semibold text-theme-text-primary">AI meets your cluster</h4>
            <p className="text-sm text-theme-text-secondary leading-relaxed">
              Radar exposes a{' '}
              <a href="https://modelcontextprotocol.io" target="_blank" rel="noopener noreferrer" className="text-purple-400 hover:text-purple-300 underline underline-offset-2">
                Model Context Protocol
              </a>{' '}
              (MCP) server that lets AI agents {readOnly ? 'inspect and investigate' : 'inspect, investigate, and operate'} your cluster through Radar.
              Unlike raw kubectl access, Radar gives your AI pre-processed, enriched data —
              topology graphs, health assessments, deduplicated events, filtered logs — so it
              can understand your cluster state quickly without burning through context on
              verbose YAML output.
            </p>
            <p className="text-sm text-theme-text-secondary leading-relaxed">
              {readOnly ? 'Read-only mode blocks write tools and diagnostic options that create temporary Kubernetes resources. It does not restrict the Radar UI or REST API.' : <>Most read tools do not change cluster state. An in-cluster route probe can create up
              to five self-deleting probe pods when explicitly requested. Write tools (restart,
              scale, sync, apply, node drain) are annotated as destructive so your AI client
              can flag them and prompt before running.</>}
            </p>
          </div>

          {/* Endpoint */}
          <div className="space-y-2">
            <h4 className="text-sm font-semibold text-theme-text-primary">Endpoint</h4>
            <div className="relative">
              <div className="flex items-center gap-3 bg-theme-well rounded-md px-3 py-2.5">
                <span className="badge text-purple-400 bg-purple-500/10">HTTP</span>
                <code className="inline-code text-sm">{mcpUrl}</code>
              </div>
              <CopyButton text={mcpUrl} />
            </div>

            {isDesktop && !portPinned && (
              <div className="flex items-center gap-2 px-3 py-2 text-xs bg-amber-500/10 border border-amber-500/20 rounded-md">
                <span className="text-amber-700 dark:text-amber-300 flex-1">
                  Port changes on every restart. Pin it to keep a stable MCP endpoint.
                </span>
                <button
                  onClick={handlePinPort}
                  disabled={pinning}
                  className="shrink-0 flex items-center gap-1 px-2.5 py-1 text-xs font-medium text-amber-800 dark:text-amber-200 hover:text-amber-900 dark:hover:text-white bg-amber-500/20 hover:bg-amber-500/30 rounded transition-colors disabled:opacity-50"
                >
                  <Pin className="w-3 h-3" />
                  Pin port {currentPort}
                </button>
              </div>
            )}

            {isDesktop && pinSuccess && (
              <p className="text-xs text-green-700 dark:text-green-400/80 px-0.5">
                Port {currentPort} pinned. MCP endpoint will remain stable across restarts.
              </p>
            )}

            {isDesktop && pinError && (
              <p className="text-xs text-red-600 dark:text-red-400 px-0.5">
                {pinError}
              </p>
            )}

            {isDesktop && (
              <p className="text-xs text-theme-text-tertiary px-0.5">
                You can change the port in{' '}
                <button
                  onClick={() => { onClose(); window.dispatchEvent(new Event('radar:open-settings')) }}
                  className="text-purple-500 dark:text-purple-400 hover:underline underline-offset-2"
                >
                  Settings
                </button>.
              </p>
            )}

            {cloudLine}
          </div>

          {/* Setup instructions */}
          <div className="space-y-2">
            <h4 className="text-sm font-semibold text-theme-text-primary">Connect your AI tool</h4>

            {[
              { icon: Terminal, name: 'Claude Code', path: '', config: `claude mcp add --transport http radar ${mcpUrl}` },
              { icon: Terminal, name: 'Codex', path: '', config: `codex mcp add radar --url ${mcpUrl}` },
              { icon: Code2, name: 'Cursor', path: '~/.cursor/mcp.json', config: mcpServersUrlConfig('url') },
              { icon: Code2, name: 'VS Code (GitHub Copilot)', path: '.vscode/mcp.json', config: vsCodeConfig },
              { icon: Terminal, name: 'GitHub Copilot CLI', path: '', config: `copilot mcp add --transport http radar ${mcpUrl}` },
              { icon: Terminal, name: 'OpenCode', path: '~/.config/opencode/opencode.json', config: opencodeConfig },
              { icon: Code2, name: 'Google Antigravity', path: '~/.gemini/config/mcp_config.json', config: mcpServersUrlConfig('serverUrl') },
              { icon: Code2, name: 'Kiro', path: '~/.kiro/settings/mcp.json', config: mcpServersUrlConfig('url') },
              { icon: Code2, name: 'JetBrains AI Assistant / Junie', path: 'AI Assistant settings or ~/.junie/mcp/mcp.json', config: mcpServersUrlConfig('url') },
              { icon: Code2, name: 'Cline', path: 'Cline MCP settings (via UI)', config: clineConfig },
              { icon: Code2, name: 'Devin Desktop (formerly Windsurf)', path: '~/.config/devin/mcp_config.json', config: mcpServersUrlConfig('url') },
              { icon: MessageSquare, name: 'Claude Desktop', path: '~/Library/Application Support/Claude/claude_desktop_config.json', config: claudeDesktopConfig },
              { icon: Code2, name: 'Zed', path: 'Zed settings.json', config: zedConfig },
              { icon: Terminal, name: 'Gemini CLI (Code Assist Standard/Enterprise)', path: '~/.gemini/settings.json', config: geminiConfig },
            ].map((agent) => (
              <Disclosure
                key={agent.name}
                className="rounded-md border border-theme-border/50 bg-theme-well/30"
                summaryClassName="gap-2 px-3 py-2 select-none hover:bg-theme-hover/50 rounded-md transition-colors"
                summary={
                  <>
                    <agent.icon className="w-4 h-4 text-theme-text-tertiary" />
                    <span className="text-sm font-medium text-theme-text-primary">{agent.name}</span>
                    {agent.path && <span className="text-[10px] text-theme-text-tertiary ml-auto">{agent.path}</span>}
                  </>
                }
              >
                <div className="px-3 pb-3 pt-1">
                  <CodeBlock>{agent.config}</CodeBlock>
                </div>
              </Disclosure>
            ))}

            <p className="pt-1 text-xs text-theme-text-tertiary leading-relaxed">
              <span className="font-medium text-theme-text-secondary">Tip:</span> name Radar in your prompt so your
              agent uses Radar instead of kubectl, e.g. <code className="inline-code">{MCP_EXAMPLE_PROMPT}</code>
            </p>
            {onInvestigate && (
              <button
                type="button"
                onClick={() => { onClose(); onInvestigate() }}
                className="text-xs text-accent-text hover:underline underline-offset-2"
              >
                Or investigate from Radar itself →
              </button>
            )}
          </div>

          {/* Available tools */}
          <div className="space-y-2">
            <div className="flex items-baseline justify-between">
              <h4 className="text-sm font-semibold text-theme-text-primary">Tools</h4>
              <span className="text-[11px] text-theme-text-tertiary">{tools.length} tools</span>
            </div>
            {!readOnly && execTools === false && (
              <p className="text-xs text-theme-text-tertiary">
                <code className="inline-code">exec_pod</code> is disabled. The Radar operator can enable
                container commands by restarting with <code className="inline-code">--mcp-exec-tools</code>{' '}
                and without <code className="inline-code">--disable-exec</code>. See{' '}
                <a href="https://github.com/skyhook-io/radar/blob/main/docs/mcp.md#exec_pod"
                  target="_blank" rel="noopener noreferrer" className="text-accent hover:underline">
                  configuration options
                </a>{' '}for Desktop and Helm. Kubernetes permissions still apply.
              </p>
            )}
            <div className="grid grid-cols-1 gap-1.5">
              {tools.map((tool) => (
                <div key={tool.name} className="card-inner space-y-1.5">
                  <div className="flex items-center gap-2">
                    <code className="inline-code text-[11px]">{tool.name}</code>
                    {tool.write && (
                      <Tooltip content="Write tool — annotated as destructive">
                      <span className="badge-sm bg-amber-500/10 text-amber-600 dark:text-amber-400">
                        write
                      </span>
                      </Tooltip>
                    )}
                  </div>
                  <p className="text-[11px] text-theme-text-tertiary leading-relaxed">{tool.desc}</p>
                  {tool.params.length > 0 && (
                    <div className="flex flex-wrap gap-1.5 pt-0.5">
                      {tool.params.map((p) => (
                        <Tooltip key={p.arg} content={p.desc}>
                        <span className="inline-code text-[11px]">
                          <span>{p.arg}</span>
                          {p.required && <span className="text-red-400">*</span>}
                        </span>
                        </Tooltip>
                      ))}
                    </div>
                  )}
                </div>
              ))}
            </div>
          </div>
        </div>

        {/* Footer */}
        <div className="flex items-center justify-between px-6 py-3 border-t border-theme-border/50 shrink-0">
          <a
            href="https://github.com/skyhook-io/radar/blob/main/docs/mcp.md"
            target="_blank"
            rel="noopener noreferrer"
            className="text-xs text-theme-text-tertiary hover:text-purple-400 transition-colors"
          >
            Documentation
          </a>
          <button
            onClick={onClose}
            className="px-4 py-2 text-sm font-medium rounded-lg hover:bg-theme-elevated transition-colors text-theme-text-secondary"
          >
            Close
          </button>
        </div>
      </div>
    </div>
  )
}
