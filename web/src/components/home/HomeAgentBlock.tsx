import { Suspense, useId, useState } from 'react'
import { Loader2, Radio, Sparkles } from 'lucide-react'
import { DialogPortal } from '@skyhook-io/k8s-ui/components/ui/DialogPortal'
import { useDiagnose } from '../diagnose/DiagnoseContext'
import { notReadyTooltip } from '../diagnose/LocalDiagnoseAction'
import { useNavCustomization } from '../../context/NavCustomization'
import { lazyNamed } from '../../utils/lazyNamed'
import { Tooltip } from '../ui/Tooltip'
import { ErrorBoundary } from '../ui/ErrorBoundary'
import { McpCloudLine } from './McpCloudLine'

const loadMcpSetup = () => import('./MCPSetupDialog')
const MCPSetup = lazyNamed(loadMcpSetup, 'MCPSetup')
const preloadMcpSetup = () => {
  void loadMcpSetup().catch(() => {})
}

// The Home card's AI entry, one row: start an investigation with the user's own
// agent, and connect an agent to this Radar's MCP server. The investigation line
// follows the other AI entry points: hidden where investigations can't run
// here, a setup prompt when no agent is ready.
export function HomeAgentBlock({
  mcpUrl,
  readOnly,
  execTools,
  httpTools,
  helmTools,
  vulnerabilityTools,
  applicationEvidenceAvailable,
}: {
  mcpUrl: string
  readOnly?: boolean
  execTools?: boolean
  httpTools?: boolean
  /** Whether the native Helm MCP tool is registered; target Kubernetes permissions still required. */
  helmTools?: boolean
  vulnerabilityTools?: boolean
  applicationEvidenceAvailable?: boolean
}) {
  const [mcpDialogOpen, setMcpDialogOpen] = useState(false)
  const mcpTitleId = useId()
  const closeMcp = () => setMcpDialogOpen(false)
  const d = useDiagnose()
  const { embedded } = useNavCustomization()
  const showInvestigate = !embedded && d.setupState !== 'off' && d.setupState !== 'unknown'

  return (
    <div className="flex min-w-0 items-center gap-2">
      {showInvestigate && <InvestigateLine />}
      <div className="ml-auto flex min-w-0 items-center gap-1.5 rounded-md border border-purple-500/25 bg-purple-500/5 px-2 py-1.5 text-[11px]">
        <Radio className="h-3 w-3 shrink-0 text-purple-600 dark:text-purple-400" aria-hidden />
        <Tooltip content={`Radar's MCP server is live at ${mcpUrl}: connect Claude Code, Cursor or any MCP client`} wrapperClassName="shrink-0">
          <span className="font-medium text-purple-600 dark:text-purple-400">
            {readOnly ? 'MCP live (read-only)' : 'MCP live'}
          </span>
        </Tooltip>
        {/* The address only where Home has room for it; the label's tooltip names it everywhere. */}
        <Tooltip content={mcpUrl} wrapperClassName="min-w-0 !hidden @[1400px]:!inline-flex">
          <span className="truncate font-mono text-theme-text-tertiary">{mcpUrl.replace(/^https?:\/\//, '')}</span>
        </Tooltip>
        <button
          type="button"
          onPointerEnter={preloadMcpSetup}
          onFocus={preloadMcpSetup}
          onClick={() => setMcpDialogOpen(true)}
          aria-label="Connect your agent"
          className="ml-auto shrink-0 whitespace-nowrap font-medium text-purple-600 hover:underline dark:text-purple-400"
        >
          Connect
        </button>
      </div>
      {/* Full height from the start, so it doesn't grow when its content arrives. */}
      <DialogPortal open={mcpDialogOpen} onClose={closeMcp} ariaLabelledBy={mcpTitleId} className="flex h-[85vh] w-full max-w-3xl flex-col">
        <ErrorBoundary resetKey="mcp">
          <Suspense fallback={<LoadingMcpSetup titleId={mcpTitleId} />}>
            <MCPSetup
              titleId={mcpTitleId}
              onClose={closeMcp}
              mcpUrl={mcpUrl}
              readOnly={readOnly}
              execTools={execTools}
              httpTools={httpTools}
              helmTools={helmTools}
              vulnerabilityTools={vulnerabilityTools}
              onInvestigate={showInvestigate && d.available ? () => openComposer(d) : undefined}
              applicationEvidenceAvailable={applicationEvidenceAvailable}
              cloudLine={<McpCloudLine onBeforeOpen={closeMcp} />}
            />
          </Suspense>
        </ErrorBoundary>
      </DialogPortal>
    </div>
  )
}

function LoadingMcpSetup({ titleId }: { titleId: string }) {
  return (
    <div className="flex flex-1 items-center justify-center">
      <span id={titleId} className="sr-only">Loading MCP setup</span>
      <Loader2 className="h-5 w-5 animate-spin text-theme-text-tertiary" aria-hidden />
    </div>
  )
}

function openComposer(d: ReturnType<typeof useDiagnose>) {
  if (d.questions) d.openQuestion({})
  else d.openWorkspace()
}

function InvestigateLine() {
  const d = useDiagnose()
  if (!d.available) {
    const label = d.setupState === 'needs-restart' ? 'Check agent setup' : 'Set up an agent'
    return (
      <Tooltip content={notReadyTooltip(d)} wrapperClassName="min-w-0 flex-1">
        <button
          type="button"
          onClick={d.openHome}
          className="flex w-full items-center gap-2 rounded px-0.5 text-left text-xs font-medium text-accent-text hover:underline"
        >
          <Sparkles className="h-3.5 w-3.5 shrink-0 text-accent" aria-hidden />
          {label}
        </button>
      </Tooltip>
    )
  }
  const where = d.hosted ? `powered by ${d.agentLabel}` : `runs your own ${d.agentLabel} locally`
  return (
    <Tooltip content={`Start an AI investigation — ${where}`} wrapperClassName="min-w-0 flex-1">
      <button
        type="button"
        // Opens the investigations panel's question composer, focused: the
        // composer is where the scope and look-back are chosen before a run.
        onClick={() => openComposer(d)}
        className="flex w-full items-center gap-2 rounded-md border border-accent/35 bg-accent/5 px-2.5 py-1.5 text-left text-[13px] text-theme-text-secondary shadow-theme-sm transition-colors hover:border-accent/60 hover:bg-accent/10 hover:text-theme-text-primary"
      >
        <Sparkles className="h-4 w-4 shrink-0 text-accent" aria-hidden />
        <span className="truncate">
          {d.questions ? `Ask ${d.agentLabel} about this cluster…` : `Investigate with ${d.agentLabel}`}
        </span>
        <span aria-hidden className="ml-auto shrink-0 font-medium text-accent-text">→</span>
      </button>
    </Tooltip>
  )
}
