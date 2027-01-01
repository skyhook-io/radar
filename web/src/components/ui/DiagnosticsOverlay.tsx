import { useEffect, useState, useCallback, useRef } from 'react'
import { X, Copy, Check, ExternalLink } from 'lucide-react'
import { clsx } from 'clsx'
import { TRANSITION_BACKDROP, TRANSITION_PANEL, overlayTransitionStyle } from '../../utils/animation'
import { openExternal } from '../../utils/navigation'
import { useDiagnostics } from '../../api/client'
import type { DiagnosticsSnapshot, DiagEnvVar, DiagMetricsSourceHealth, DiagDropRecord, DiagErrorEntry, DiagCacheSyncStatus, DiagInformerSyncStatus, DiagSyncPhase, DiagSampleWindow } from '../../api/client'
import { getK8sUIPerfSnapshot, type K8sUIPerfSnapshot } from '@skyhook-io/k8s-ui'
import { SLACK_COLORS_ON_HOVER, SlackIcon } from '../community'

export type DiagnosticsFocus = 'timeline'

interface DiagnosticsOverlayProps {
  onClose: () => void
  /** Drives the transition; false until the closed state has painted. */
  isOpen?: boolean
  /** Whether it is open as far as the user is concerned, which starts before
   *  the entrance does. Escape and clicks follow this. Defaults to `isOpen`. */
  open?: boolean
  /** Section to scroll to on open, for callers linking to one specific problem. */
  focus?: DiagnosticsFocus
  communityUrl?: string
}

export function DiagnosticsOverlay({ onClose, isOpen = true, open = isOpen, focus, communityUrl }: DiagnosticsOverlayProps) {
  const { data, isLoading, isFetching, error, refetch } = useDiagnostics(true)
  const [copied, setCopied] = useState<'json' | 'formatted' | null>(null)
  const [reportOpened, setReportOpened] = useState(false)
  const timelineRef = useRef<HTMLDivElement>(null)
  const hasData = data != null

  // Once, when the snapshot first renders: the overlay polls, and re-scrolling
  // on every refresh would yank the reader back while they read other sections.
  useEffect(() => {
    if (isOpen && hasData && focus === 'timeline') {
      timelineRef.current?.scrollIntoView({ block: 'start' })
    }
  }, [isOpen, hasData, focus])

  // Close on Escape (capture phase) — only while logically open: the overlay
  // stays mounted through its exit.
  useEffect(() => {
    if (!open) return
    const handler = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.preventDefault()
        e.stopPropagation()
        onClose()
      }
    }
    document.addEventListener('keydown', handler, true)
    return () => document.removeEventListener('keydown', handler, true)
  }, [open, onClose])

  const copyToClipboard = useCallback(async (type: 'json' | 'formatted') => {
    if (!data) return
    const frontendPerf = getK8sUIPerfSnapshot()
    const text = type === 'json'
      ? JSON.stringify({ ...data, frontendPerf }, null, 2)
      : formatForGitHub(data, frontendPerf)
    try {
      await navigator.clipboard.writeText(text)
      setCopied(type)
      setTimeout(() => setCopied(null), 2000)
    } catch {
      // Clipboard API can fail on non-HTTPS origins or without focus
      console.warn('Failed to copy to clipboard')
    }
  }, [data])

  const openBugReport = useCallback(() => {
    if (!data) return
    const body = formatForBugReport(data, getK8sUIPerfSnapshot())
    const url = `https://github.com/skyhook-io/radar/issues/new?labels=bug&body=${encodeURIComponent(body)}`
    if (url.length > 8000) {
      // URL too long for GitHub — copy diagnostics to clipboard and open blank issue
      navigator.clipboard.writeText(body).catch(() => {})
      openExternal('https://github.com/skyhook-io/radar/issues/new?labels=bug&template=bug_report.md')
      setCopied('formatted')
      setTimeout(() => setCopied(null), 2000)
      return
    }
    openExternal(url)
    setReportOpened(true)
    setTimeout(() => setReportOpened(false), 2000)
  }, [data])

  return (
    <div className="fixed inset-0 z-[100] flex items-start justify-center pt-[8vh]" inert={!open || undefined}>
      {/* Backdrop */}
      <div
        className={clsx(
          'absolute inset-0 bg-theme-base/60 backdrop-blur-sm',
          TRANSITION_BACKDROP,
          isOpen ? 'opacity-100' : 'opacity-0',
          !open && 'pointer-events-none'
        )}
        style={overlayTransitionStyle(isOpen, 'dialog')}
        onClick={open ? onClose : undefined}
      />

      {/* Panel */}
      <div
        className={clsx(
          'relative w-full max-w-2xl mx-4 dialog overflow-hidden flex flex-col max-h-[84vh]',
          TRANSITION_PANEL,
          isOpen ? 'opacity-100 scale-100 translate-y-0' : 'opacity-0 scale-[0.97] translate-y-3'
        )}
        style={overlayTransitionStyle(isOpen, 'dialog')}
      >
        {/* Header */}
        <div className="flex items-center justify-between px-5 py-3.5 border-b border-theme-border shrink-0">
          <div className="flex items-center gap-3">
            <h2 className="text-sm font-semibold text-theme-text-primary">Diagnostics</h2>
            {data && (
              <span className="text-xs text-theme-text-tertiary">
                v{data.radarVersion} &middot; up {data.uptime}
              </span>
            )}
          </div>
          <button onClick={onClose} className="p-1 rounded-md text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-elevated/50">
            <X className="w-4 h-4" />
          </button>
        </div>

        {/* Content */}
        <div className="overflow-y-auto flex-1 px-5 py-4 space-y-4">
          {isLoading && (
            <div className="text-sm text-theme-text-tertiary text-center py-8">Loading diagnostics…</div>
          )}
          {error && (
            <div role="alert" className="text-sm text-center py-8 space-y-3">
              <p className="text-theme-text-primary">{error.message}</p>
              {data && <p className="text-theme-text-secondary">Showing the snapshot from {new Date(data.timestamp).toLocaleTimeString()}.</p>}
              <button type="button" className="btn-brand px-3 py-1.5 text-sm font-medium" disabled={isFetching} onClick={() => void refetch()}>{isFetching ? 'Retrying…' : 'Retry diagnostics'}</button>
            </div>
          )}
          {data && (
            <>
              <ErrorLogSection data={data} />
              <ConnectionSection data={data} />
              <KubeconfigSection data={data} />
              <ClusterSection data={data} />
              <CacheSection data={data} />
              <MetricsSection data={data} />
              <EventPipelineSection data={data} />
              <div ref={timelineRef} className="scroll-mt-4"><TimelineSection data={data} /></div>
              <InformersSection data={data} />
              <PrometheusSection data={data} />
              <TrafficSection data={data} />
              <PermissionsSection data={data} />
              <APIDiscoverySection data={data} />
              <PerfSection data={data} />
              <DesktopSection data={data} />
              <RuntimeSection data={data} />
              <ConfigSection data={data} />
              {data.errors && data.errors.length > 0 && (
                <Section title="Collection Errors" warn>
                  {data.errors.map((e, i) => <Row key={i} label={`Error ${i + 1}`} value={e} />)}
                </Section>
              )}
            </>
          )}
        </div>

        {/* Footer */}
        <div className="flex items-center gap-2 px-5 py-3 border-t border-theme-border shrink-0">
          <CopyButton disabled={!data} label="Copy as Markdown" onClick={() => copyToClipboard('formatted')} copied={copied === 'formatted'} />
          <CopyButton disabled={!data} label="Copy Raw JSON" onClick={() => copyToClipboard('json')} copied={copied === 'json'} />
          <div className="flex-1" />
          {communityUrl && (
            <a
              href={communityUrl}
              target="_blank"
              rel="noopener noreferrer"
              className="group flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium rounded-md transition-colors text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-elevated"
            >
              <SlackIcon className={clsx('w-3.5 h-3.5', SLACK_COLORS_ON_HOVER)} />
              Ask in Slack
            </a>
          )}
          <button
            onClick={openBugReport}
            disabled={!data}
            className={clsx(
              'flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium rounded-md transition-colors disabled:opacity-50 disabled:cursor-not-allowed',
              reportOpened
                ? 'bg-green-500/20 text-green-400'
                : 'bg-theme-elevated text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-elevated/80'
            )}
          >
            {reportOpened ? <Check className="w-3.5 h-3.5" /> : <ExternalLink className="w-3.5 h-3.5" />}
            {reportOpened ? 'Opened!' : 'Report Bug'}
          </button>
        </div>
      </div>
    </div>
  )
}

// --- Section components ---

function Section({ title, children, warn }: { title: string; children: React.ReactNode; warn?: boolean }) {
  return (
    <div className={clsx(
      'rounded-lg border px-3.5 py-2.5',
      warn ? 'border-yellow-500/30 bg-yellow-500/5' : 'border-theme-border-light bg-theme-elevated/20'
    )}>
      <h3 className="text-[11px] font-semibold text-theme-text-tertiary uppercase tracking-wider mb-1.5">{title}</h3>
      <div className="space-y-0.5">{children}</div>
    </div>
  )
}

function Row({ label, value, warn }: { label: string; value: React.ReactNode; warn?: boolean }) {
  return (
    <div className="flex items-start justify-between gap-4 text-xs">
      <span className="text-theme-text-secondary shrink-0">{label}</span>
      <span className={clsx(
        'min-w-0 text-right break-words',
        warn ? 'text-yellow-400' : 'text-theme-text-primary'
      )}>{value}</span>
    </div>
  )
}

function ErrorLogSection({ data }: { data: DiagnosticsSnapshot }) {
  if (!data.recentErrors || data.recentErrors.length === 0) return null
  const entries = data.recentErrors.slice(-10).reverse()
  return (
    <Section title={`Recent Errors (${data.recentErrors.length}${data.totalErrorsRecorded && data.totalErrorsRecorded > data.recentErrors.length ? ` of ${data.totalErrorsRecorded} total` : ''})`} warn>
      {entries.map((e: DiagErrorEntry, i: number) => (
        <Row key={i} label={`[${e.source}] ${new Date(e.time).toLocaleTimeString()}`} value={e.message} warn={e.level === 'error'} />
      ))}
    </Section>
  )
}

function ConnectionSection({ data }: { data: DiagnosticsSnapshot }) {
  if (!data.connection) return null
  const c = data.connection
  const warn = c.state !== 'connected'
  return (
    <Section title="Connection" warn={warn}>
      <Row label="State" value={c.state} warn={warn} />
      <Row label="Context" value={c.context} />
      {c.clusterName && <Row label="Cluster" value={c.clusterName} />}
      {c.progressMessage && <Row label="Progress" value={c.progressMessage} />}
      {c.error && <Row label="Error" value={c.error} warn />}
      {c.errorType && <Row label="Error Type" value={c.errorType} warn />}
    </Section>
  )
}

function KubeconfigSection({ data }: { data: DiagnosticsSnapshot }) {
  if (!data.kubeconfig) return null
  const k = data.kubeconfig
  // Missing exec plugins are the single strongest signal for desktop-app
  // multi-cluster failures (radar#411) — GUI apps often don't inherit the
  // user's PATH, so aws/gcloud/doctl/kubelogin can be invisible even though
  // the CLI works fine. Highlight the whole section when that's the case.
  const missing = k.execPluginsMissing ?? []
  const present = k.execPluginsPresent ?? []
  const hasMissing = missing.length > 0
  return (
    <Section title="Kubeconfig" warn={hasMissing || k.kubeconfigEnvIgnored}>
      <Row label="Mode" value={k.mode || '(not initialized)'} />
      <Row label="Files Loaded" value={k.fileCount} />
      {(k.mode === 'multi-dir' || k.mode === 'multi-source') && (
        <Row label="Directory Files Loaded" value={k.directoryFileCount} />
      )}
      <Row label="Contexts (after source resolution)" value={k.contextCount} />
      <Row label="KUBECONFIG Captured From Shell" value={k.enrichedFromShell ? 'Yes' : 'No'} />
      <Row
        label="KUBECONFIG Ignored"
        value={k.kubeconfigEnvIgnored ? `Yes — ${k.kubeconfigEnvIgnoredReason}` : 'No'}
        warn={k.kubeconfigEnvIgnored}
      />
      {k.currentContextUsesExec !== undefined && (
        <Row label="Current Context Uses Exec" value={k.currentContextUsesExec ? 'Yes' : 'No'} />
      )}
      {present.length > 0 && (
        <Row label="Exec Plugins on PATH" value={present.join(', ')} />
      )}
      {hasMissing && (
        <Row
          label="Exec Plugins MISSING from PATH"
          value={missing.join(', ')}
          warn
        />
      )}
    </Section>
  )
}

function ClusterSection({ data }: { data: DiagnosticsSnapshot }) {
  if (!data.cluster) return null
  const c = data.cluster
  return (
    <Section title="Cluster">
      {c.observedAt && <Row label="Last observed" value={new Date(c.observedAt).toLocaleString()} />}
      <Row label="Platform" value={c.platform} />
      <Row label="Kubernetes" value={c.kubernetesVersion} />
      <Row label="Nodes" value={c.nodeCount} />
      <Row label="Namespaces" value={c.namespaceCount} />
      {c.inCluster && <Row label="In-Cluster" value="Yes" />}
    </Section>
  )
}

function CacheSection({ data }: { data: DiagnosticsSnapshot }) {
  if (!data.cache) return null
  return (
    <Section title="Cache">
      <Row label="Total Resources" value={data.cache.totalResources.toLocaleString()} />
      <Row label="Watched Kinds" value={data.cache.watchedKinds.length} />
      {data.cache.firstLoad && <Row label="First load" value={data.cache.firstLoad} />}
    </Section>
  )
}

function MetricsSection({ data }: { data: DiagnosticsSnapshot }) {
  if (!data.metrics) return null
  const m = data.metrics
  const pod = m.podMetrics
  const node = m.nodeMetrics
  const warn = pod.consecutiveErrors > 0 || node.consecutiveErrors > 0
  return (
    <Section title="Metrics Collection" warn={warn}>
      <MetricsSourceRow label="Pod Metrics" source={pod} />
      <MetricsSourceRow label="Node Metrics" source={node} />
      <Row label="Poll Loop" value={`${m.totalCollections} collections, every ${m.pollIntervalSec}s, buffer ${m.bufferSize} points`} />
      {m.lastAttempt && <Row label="Last Attempt" value={new Date(m.lastAttempt).toLocaleTimeString()} />}
    </Section>
  )
}

function MetricsSourceRow({ label, source }: { label: string; source: DiagMetricsSourceHealth }) {
  const status = source.collecting ? 'collecting' : source.consecutiveErrors > 0 ? `${source.consecutiveErrors} errors` : 'idle'
  const warn = source.consecutiveErrors > 0
  return (
    <>
      <Row label={label} value={`${status} (${source.trackedCount} tracked, ${source.totalDataPoints} points)`} warn={warn} />
      {source.lastError && <Row label={`  Last Error`} value={source.lastError} warn />}
    </>
  )
}

function EventPipelineSection({ data }: { data: DiagnosticsSnapshot }) {
  if (!data.eventPipeline) return null
  const ep = data.eventPipeline
  const totalDropped = Object.values(ep.dropped).reduce((a, b) => a + b, 0)
  const totalReceived = Object.values(ep.received).reduce((a, b) => a + b, 0)
  const warn = totalDropped > 0
  return (
    <Section title="Event Pipeline" warn={warn}>
      <Row label="Total Received" value={totalReceived.toLocaleString()} />
      <Row label="Total Dropped" value={totalDropped.toLocaleString()} warn={warn} />
      <Row label="Uptime" value={ep.uptime} />
      {ep.recentDrops && ep.recentDrops.length > 0 && (
        <div className="mt-1.5 pt-1.5 border-t border-theme-border-light">
          <span className="text-[10px] text-theme-text-tertiary uppercase">Recent Drops ({ep.recentDrops.length})</span>
          {ep.recentDrops.slice(0, 5).map((d: DiagDropRecord, i: number) => (
            <Row key={i} label={`${d.kind}/${d.name}`} value={d.reason} warn />
          ))}
        </div>
      )}
    </Section>
  )
}

function TimelineSection({ data }: { data: DiagnosticsSnapshot }) {
  if (!data.timeline) return null
  const t = data.timeline
  return (
    <Section title="Timeline" warn={t.degraded}>
      <Row label="Storage" value={t.storageType} warn={t.degraded} />
      {t.degraded && t.degradedReason && <Row label="Unavailable" value={t.degradedReason} warn />}
      {/* An unreachable database has no count to report; 0 would read as empty. */}
      {(!t.degraded || t.storageType === 'memory') && <Row label="Events" value={t.totalEvents.toLocaleString()} />}
      <Row label="Dropped" value={t.totalDrops.toLocaleString()} warn={t.totalDrops > 0} />
    </Section>
  )
}

function InformersSection({ data }: { data: DiagnosticsSnapshot }) {
  if (!data.informers) return null
  const inf = data.informers
  const sync = inf.syncStatus
  const phaseWarn = sync ? sync.phase !== 'complete' : false
  const criticalWarn = sync ? sync.criticalSynced < sync.criticalTotal : false
  const promoted = sync?.promotedKinds ?? []
  const pendingCritical = sync?.pendingCritical ?? []
  const pendingDeferred = sync?.pendingDeferred ?? []
  const sectionWarn = phaseWarn || criticalWarn || promoted.length > 0
  return (
    <Section title="Informers" warn={sectionWarn}>
      <Row label="Typed" value={inf.typedCount} />
      <Row label="Dynamic (CRDs)" value={inf.dynamicCount ?? 'Unavailable'} />
      {sync && (
        <>
          <Row
            label="Sync Phase"
            value={`${formatSyncPhase(sync.phase)} (${formatElapsed(sync.elapsedSec)})`}
            warn={phaseWarn}
          />
          <Row
            label="Critical Synced"
            value={`${sync.criticalSynced} / ${sync.criticalTotal}`}
            warn={criticalWarn}
          />
          <Row
            label="Deferred Synced"
            value={`${sync.deferredSynced} / ${sync.deferredTotal}`}
          />
          {promoted.length > 0 && (
            <Row label="Promoted to Deferred" value={promoted.join(', ')} warn />
          )}
          {(pendingCritical.length > 0 || pendingDeferred.length > 0) && (
            <PendingInformers sync={sync} />
          )}
        </>
      )}
      {inf.watchedCRDs && inf.watchedCRDs.length > 0 && (
        <Row label="Watched CRDs" value={inf.watchedCRDs.join(', ')} />
      )}
    </Section>
  )
}

function PendingInformers({ sync }: { sync: DiagCacheSyncStatus }) {
  const pending = getPendingInformers(sync)
  if (pending.length === 0) return null
  return (
    <div className="mt-1.5 pt-1.5 border-t border-theme-border-light">
      <span className="text-[10px] text-theme-text-tertiary uppercase">Pending Informers ({pending.length})</span>
      {pending.map((i: DiagInformerSyncStatus) => (
        <Row
          key={i.kind}
          label={`${i.kind} (${i.deferred ? 'deferred' : 'critical'})`}
          value={`${i.items.toLocaleString()} items so far`}
          warn={!i.deferred}
        />
      ))}
    </div>
  )
}

function getPendingInformers(sync: DiagCacheSyncStatus): DiagInformerSyncStatus[] {
  const pendingNames = new Set([
    ...(sync.pendingCritical ?? []),
    ...(sync.pendingDeferred ?? []),
  ])
  return sync.informers
    .filter((i) => pendingNames.has(i.kind))
    .sort((a, b) => Number(a.deferred) - Number(b.deferred) || a.kind.localeCompare(b.kind))
}

function formatSyncPhase(phase: DiagSyncPhase): string {
  switch (phase) {
    case 'not_started': return 'not started'
    case 'syncing_critical': return 'syncing critical'
    case 'syncing_deferred': return 'syncing deferred'
    case 'complete': return 'complete'
  }
}

function formatElapsed(sec: number): string {
  const s = Math.max(0, sec)
  if (s < 1) return `${Math.round(s * 1000)}ms`
  if (s < 60) return `${s.toFixed(1)}s`
  const total = Math.round(s)
  const m = Math.floor(total / 60)
  const rem = total - m * 60
  return `${m}m ${rem}s`
}

function PrometheusSection({ data }: { data: DiagnosticsSnapshot }) {
  if (!data.prometheus) return null
  const p = data.prometheus
  const warn = !p.connected
  return (
    <Section title="Prometheus" warn={warn}>
      <Row label="Connected" value={p.connected ? 'Yes' : 'No'} warn={warn} />
      {p.address && <Row label="Address" value={p.address} />}
      {p.serviceName && <Row label="Service" value={`${p.serviceNamespace}/${p.serviceName}`} />}
    </Section>
  )
}

function TrafficSection({ data }: { data: DiagnosticsSnapshot }) {
  if (!data.traffic) return null
  const t = data.traffic
  return (
    <Section title="Traffic">
      <Row label="Active Source" value={t.activeSource || 'none'} />
      {t.detected && t.detected.length > 0 && <Row label="Detected" value={t.detected.join(', ')} />}
      {t.notDetected && t.notDetected.length > 0 && <Row label="Not Detected" value={t.notDetected.join(', ')} />}
    </Section>
  )
}

function PermissionsSection({ data }: { data: DiagnosticsSnapshot }) {
  if (!data.permissions) return null
  const p = data.permissions
  const warn = (p.restricted && p.restricted.length > 0) || false
  return (
    <Section title="Permissions" warn={warn}>
      <Row label="Capabilities" value={[
        p.exec && 'exec', p.logs && 'logs', p.portForward && 'port-forward',
        p.secrets && 'secrets', p.helmWrite && 'helm-write',
      ].filter(Boolean).join(', ') || 'none'} />
      {p.namespaceScoped && <Row label="Scope" value={`namespace: ${p.namespace}`} warn />}
      {p.restricted && p.restricted.length > 0 && (
        <Row label="Restricted" value={p.restricted.join(', ')} warn />
      )}
    </Section>
  )
}

function APIDiscoverySection({ data }: { data: DiagnosticsSnapshot }) {
  if (!data.apiDiscovery) return null
  const d = data.apiDiscovery
  return (
    <Section title="API Discovery">
      <Row label="Total Resources" value={d.totalResources} />
      <Row label="CRDs" value={d.crdCount} />
      {d.lastRefresh && <Row label="Last Refresh" value={new Date(d.lastRefresh).toLocaleTimeString()} />}
    </Section>
  )
}

function PerfSection({ data }: { data: DiagnosticsSnapshot }) {
  const backend = data.perf
  const frontend = getK8sUIPerfSnapshot()
  if (!backend && frontend.totalLayouts === 0 && frontend.totalStructureKeyComputes === 0) return null
  // Warn when SSE has dropped frames, the topology payload window's p95 exceeds
  // 5 MB, or the frontend ELK layout p95 exceeds 1s — these are the load-bearing
  // thresholds for "the tab is going to feel bad."
  const warn =
    (backend?.sse.totalDrops ?? 0) > 0 ||
    (backend?.topology.payloadBytes.p95 ?? 0) > 5 * 1024 * 1024 ||
    frontend.layoutMs.p95 > 1000
  return (
    <Section title="Performance" warn={warn}>
      {backend && (
        <>
          <Row label="Topology Builds" value={backend.topology.totalBuilds.toLocaleString()} />
          <Row label="  Duration" value={formatSampleDuration(backend.topology.durationUs)} />
          <Row label="  Node Count" value={formatSampleCount(backend.topology.nodeCount)} />
          <Row label="  Edge Count" value={formatSampleCount(backend.topology.edgeCount)} />
          <Row label="  Payload" value={formatSampleBytes(backend.topology.payloadBytes)} warn={backend.topology.payloadBytes.p95 > 5 * 1024 * 1024} />
          <Row label="  Estimated Nodes" value={formatSampleCount(backend.topology.estimatedNodes)} />
          <Row label="SSE Broadcasts" value={backend.sse.totalBroadcasts.toLocaleString()} />
          <Row label="SSE Drops" value={backend.sse.totalDrops.toLocaleString()} warn={backend.sse.totalDrops > 0} />
        </>
      )}
      {(frontend.totalLayouts > 0 || frontend.totalStructureKeyComputes > 0) && (
        <>
          <Row label="Frontend Layouts" value={`${frontend.totalLayouts.toLocaleString()} (skipped ${frontend.totalLayoutsSkipped.toLocaleString()})`} />
          <Row label="  ELK Duration" value={formatFrontendMs(frontend.layoutMs)} warn={frontend.layoutMs.p95 > 1000} />
          <Row label="  Last Rendered" value={`${frontend.lastLayoutNodeCount.toLocaleString()} nodes / ${frontend.lastLayoutEdgeCount.toLocaleString()} edges`} />
          <Row label="Frontend structureKey" value={`${frontend.totalStructureKeyComputes.toLocaleString()} computes`} />
          <Row label="  Duration" value={formatFrontendUs(frontend.structureKeyUs)} />
        </>
      )}
    </Section>
  )
}

function formatSampleDuration(w: DiagSampleWindow): string {
  if (w.count === 0) return 'no samples'
  const ms = (us: number) => (us / 1000).toFixed(us < 1000 ? 2 : 1)
  return `last ${ms(w.last)}ms · p50 ${ms(w.p50)} · p95 ${ms(w.p95)} · max ${ms(w.max)}ms (n=${w.count})`
}

function formatSampleCount(w: DiagSampleWindow): string {
  if (w.count === 0) return 'no samples'
  return `last ${w.last.toLocaleString()} · p50 ${w.p50.toLocaleString()} · p95 ${w.p95.toLocaleString()} · max ${w.max.toLocaleString()}`
}

function formatSampleBytes(w: DiagSampleWindow): string {
  if (w.count === 0) return 'no samples'
  const kb = (b: number) => b < 1024 * 1024 ? `${(b / 1024).toFixed(1)}KB` : `${(b / 1024 / 1024).toFixed(2)}MB`
  return `last ${kb(w.last)} · p50 ${kb(w.p50)} · p95 ${kb(w.p95)} · max ${kb(w.max)}`
}

function formatFrontendMs(w: { count: number; last: number; p50: number; p95: number; max: number }): string {
  if (w.count === 0) return 'no samples'
  const fmt = (v: number) => v < 100 ? v.toFixed(1) : Math.round(v).toString()
  return `last ${fmt(w.last)}ms · p50 ${fmt(w.p50)} · p95 ${fmt(w.p95)} · max ${fmt(w.max)}ms (n=${w.count})`
}

function formatFrontendUs(w: { count: number; last: number; p50: number; p95: number; max: number }): string {
  if (w.count === 0) return 'no samples'
  const fmt = (v: number) => v < 1000 ? `${v.toFixed(0)}μs` : `${(v / 1000).toFixed(2)}ms`
  return `last ${fmt(w.last)} · p50 ${fmt(w.p50)} · p95 ${fmt(w.p95)} · max ${fmt(w.max)} (n=${w.count})`
}

// An override present but empty is not the same as one that was never set —
// merely existing is enough to suppress the desktop app's WebKit defaults.
export function formatEnvValue(v: DiagEnvVar): string {
  if (!v.set) return '(unset)'
  return v.value === '' ? '(empty)' : v.value
}

function DesktopSection({ data }: { data: DiagnosticsSnapshot }) {
  if (!data.desktop) return null
  const d = data.desktop
  const overrides = d.renderOverrides ?? []
  const sandbox = d.sandbox ?? []
  return (
    <Section title="Desktop">
      {d.displayServer && <Row label="Display Server" value={d.displayServer} />}
      <Row label="Session Type" value={d.sessionType || '(unset)'} />
      <Row label="Desktop Environment" value={d.desktopEnvironment || '(unset)'} />
      {d.webkitLibrary && <Row label="Webview Library" value={d.webkitLibrary} />}
      {d.gpuPolicy && <Row label="Webview GPU Policy" value={d.gpuPolicy} />}
      {overrides.map((v) => (
        <Row key={v.key} label={v.key} value={formatEnvValue(v)} />
      ))}
      {sandbox.map((v) => (
        <Row key={v.key} label={`Sandbox: ${v.key}`} value={v.value} />
      ))}
    </Section>
  )
}

function RuntimeSection({ data }: { data: DiagnosticsSnapshot }) {
  if (!data.runtime) return null
  const rt = data.runtime
  return (
    <Section title="Runtime">
      <Row label="Heap" value={`${rt.heapMB.toFixed(1)} MB (${rt.heapObjectsK.toFixed(1)}K objects)`} />
      <Row label="Goroutines" value={rt.goroutines} />
      <Row label="CPUs" value={rt.numCPU} />
      {data.sse && <Row label="SSE Clients" value={data.sse.connectedClients} />}
    </Section>
  )
}

function ConfigSection({ data }: { data: DiagnosticsSnapshot }) {
  if (!data.config) return null
  const cfg = data.config
  return (
    <Section title="Config">
      <Row label="Port" value={cfg.port} />
      <Row label="Dev Mode" value={cfg.devMode ? 'Yes' : 'No'} />
      <Row label="Profiling (pprof)" value={cfg.pprof === undefined ? 'Unknown' : cfg.pprof ? 'Yes' : 'No'} />
      {cfg.namespace && <Row label="Namespace Filter" value={cfg.namespace} />}
      <Row label="Timeline Storage" value={cfg.timelineStorage} />
      <Row label="History Limit" value={cfg.historyLimit.toLocaleString()} />
      <Row label="MCP Enabled" value={cfg.mcpEnabled ? 'Yes' : 'No'} />
      <Row label="Prometheus URL" value={cfg.hasPrometheusURL ? 'Set' : 'Auto-discover'} />
      <Row label="Prometheus Headers" value={cfg.hasPrometheusHeaders ? 'Set' : 'None'} />
    </Section>
  )
}

// --- Copy button ---

function CopyButton({ label, onClick, copied, disabled }: { label: string; onClick: () => void; copied: boolean; disabled: boolean }) {
  return (
    <button
      disabled={disabled}
      onClick={onClick}
      className={clsx(
        'flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium rounded-md transition-colors disabled:opacity-50',
        copied
          ? 'bg-green-500/20 text-green-400'
          : 'bg-theme-elevated text-theme-text-secondary hover:text-theme-text-primary hover:bg-theme-elevated/80'
      )}
    >
      {copied ? <Check className="w-3.5 h-3.5" /> : <Copy className="w-3.5 h-3.5" />}
      {copied ? 'Copied!' : label}
    </button>
  )
}

// --- GitHub-friendly formatting ---

export function formatForGitHub(data: DiagnosticsSnapshot, frontendPerf?: K8sUIPerfSnapshot, includeRawJson = true): string {
  const lines: string[] = []
  lines.push(`## Radar Diagnostics`)
  lines.push(``)
  lines.push(`**Version:** ${data.radarVersion} | **Go:** ${data.goVersion} | **OS:** ${data.goos}/${data.goarch} | **Uptime:** ${data.uptime}`)
  lines.push(``)

  if (data.connection) {
    const c = data.connection
    lines.push(`### Connection`)
    lines.push(`- State: \`${c.state}\``)
    lines.push(`- Context: \`${c.context}\``)
    if (c.progressMessage) lines.push(`- Progress: ${c.progressMessage}`)
    if (c.clusterName) lines.push(`- Cluster: \`${c.clusterName}\``)
    if (c.error) lines.push(`- Error: ${c.error}`)
    if (c.errorType) lines.push(`- Error Type: \`${c.errorType}\``)
    lines.push(``)
  }

  if (data.kubeconfig) {
    const k = data.kubeconfig
    lines.push(`### Kubeconfig`)
    const directoryFiles = k.mode === 'multi-dir' || k.mode === 'multi-source'
      ? ` | Directory Files: ${k.directoryFileCount}`
      : ''
    lines.push(`- Mode: \`${k.mode || '(not initialized)'}\` | Files: ${k.fileCount}${directoryFiles} | Contexts (after source resolution): ${k.contextCount}`)
    lines.push(`- KUBECONFIG Captured From Shell: ${k.enrichedFromShell ? 'Yes' : 'No'} | Ignored: ${k.kubeconfigEnvIgnored ? `Yes — ${k.kubeconfigEnvIgnoredReason}` : 'No'}`)
    if (k.currentContextUsesExec !== undefined) {
      lines.push(`- Current Context Uses Exec: ${k.currentContextUsesExec ? 'Yes' : 'No'}`)
    }
    if (k.execPluginsPresent && k.execPluginsPresent.length > 0) {
      lines.push(`- Exec Plugins on PATH: \`${k.execPluginsPresent.join('`, `')}\``)
    }
    if (k.execPluginsMissing && k.execPluginsMissing.length > 0) {
      lines.push(`- **Exec Plugins MISSING from PATH:** \`${k.execPluginsMissing.join('`, `')}\``)
    }
    lines.push(``)
  }

  if (data.cluster) {
    const c = data.cluster
    lines.push(`### Cluster`)
    if (c.observedAt) lines.push(`- Last observed: ${c.observedAt}`)
    lines.push(`- Platform: \`${c.platform}\` | K8s: \`${c.kubernetesVersion}\` | Nodes: ${c.nodeCount} | Namespaces: ${c.namespaceCount}${c.inCluster ? ' | In-Cluster' : ''}`)
    lines.push(``)
  }

  if (data.cache) {
    lines.push(`### Cache`)
    lines.push(`- Total Resources: ${data.cache.totalResources.toLocaleString()} | Watched Kinds: ${data.cache.watchedKinds.length}${data.cache.firstLoad ? ` | First load: ${data.cache.firstLoad}` : ''}`)
    lines.push(``)
  }

  if (data.metrics) {
    const m = data.metrics
    const pod = m.podMetrics
    const node = m.nodeMetrics
    lines.push(`### Metrics Collection`)
    lines.push(`- Pod: ${pod.collecting ? 'collecting' : 'idle'} (${pod.trackedCount} tracked, ${pod.totalDataPoints} points, ${pod.consecutiveErrors} errors)`)
    lines.push(`- Node: ${node.collecting ? 'collecting' : 'idle'} (${node.trackedCount} tracked, ${node.totalDataPoints} points, ${node.consecutiveErrors} errors)`)
    lines.push(`- Poll loop: ${m.totalCollections} collections, every ${m.pollIntervalSec}s, buffer ${m.bufferSize} points`)
    if (pod.lastError) lines.push(`- Pod Error: ${pod.lastError}`)
    if (node.lastError) lines.push(`- Node Error: ${node.lastError}`)
    lines.push(``)
  }

  if (data.eventPipeline) {
    const ep = data.eventPipeline
    const totalReceived = Object.values(ep.received).reduce((a, b) => a + b, 0)
    const totalDropped = Object.values(ep.dropped).reduce((a, b) => a + b, 0)
    lines.push(`### Event Pipeline`)
    lines.push(`- Received: ${totalReceived.toLocaleString()} | Dropped: ${totalDropped.toLocaleString()} | Uptime: ${ep.uptime}`)
    if (ep.recentDrops && ep.recentDrops.length > 0) {
      lines.push(`- Recent drops: ${ep.recentDrops.slice(0, 5).map(d => `${d.kind}/${d.name} (${d.reason})`).join(', ')}`)
    }
    lines.push(``)
  }

  if (data.timeline) {
    const t = data.timeline
    lines.push(`### Timeline`)
    lines.push(`- Storage: \`${t.storageType}\` | Events: ${t.totalEvents.toLocaleString()} | Errors: ${t.storeErrors} | Drops: ${t.totalDrops}`)
    if (t.degraded && t.degradedReason) {
      lines.push(`- Unavailable: ${t.degradedReason}`)
    }
    lines.push(``)
  }

  if (data.informers) {
    const inf = data.informers
    lines.push(`### Informers`)
    lines.push(`- Typed: ${inf.typedCount} | Dynamic: ${inf.dynamicCount ?? 'unavailable'}`)
    if (inf.syncStatus) {
      const sync = inf.syncStatus
      lines.push(`- Sync Phase: \`${sync.phase}\` (${formatElapsed(sync.elapsedSec)})`)
      lines.push(`- Critical: ${sync.criticalSynced}/${sync.criticalTotal} synced | Deferred: ${sync.deferredSynced}/${sync.deferredTotal} synced`)
      if (sync.promotedKinds && sync.promotedKinds.length > 0) {
        lines.push(`- **Promoted to Deferred:** ${sync.promotedKinds.join(', ')}`)
      }
      const pending = getPendingInformers(sync)
      if (pending.length > 0) {
        const parts = pending.map((i) => {
          const flags = [i.deferred ? 'deferred' : 'critical', `${i.items.toLocaleString()} items`]
          if (i.forbiddenSeen) flags.push('forbidden')
          if (i.lastError) flags.push(`err: ${i.lastError}`)
          return `${i.kind}(${flags.join(', ')})`
        })
        lines.push(`- **Pending:** ${parts.join(', ')}`)
      }
      // Synced informers that have since hit a watch error or 403 — a count of 0
      // from one of these is a stale/forbidden lister, not an empty cluster.
      const errored = sync.informers.filter((i) => !pending.includes(i) && (i.lastError || i.forbiddenSeen))
      if (errored.length > 0) {
        const parts = errored.map((i) => {
          const flags: string[] = []
          if (i.forbiddenSeen) flags.push('forbidden')
          if (i.lastError) flags.push(`err: ${i.lastError}`)
          return `${i.kind}(${flags.join(', ')})`
        })
        lines.push(`- **Informer errors:** ${parts.join(', ')}`)
      }
    }
    if (inf.watchedCRDs && inf.watchedCRDs.length > 0) {
      lines.push(`- CRDs: ${inf.watchedCRDs.join(', ')}`)
    }
    lines.push(``)
  }

  if (data.prometheus) {
    const p = data.prometheus
    lines.push(`### Prometheus`)
    lines.push(`- Connected: ${p.connected ? 'Yes' : 'No'}${p.serviceName ? ` | Service: ${p.serviceNamespace}/${p.serviceName}` : ''}`)
    lines.push(``)
  }

  if (data.traffic) {
    const t = data.traffic
    lines.push(`### Traffic`)
    lines.push(`- Active: \`${t.activeSource || 'none'}\`${t.detected?.length ? ` | Detected: ${t.detected.join(', ')}` : ''}`)
    lines.push(``)
  }

  if (data.permissions) {
    const p = data.permissions
    const caps = [p.exec && 'exec', p.logs && 'logs', p.portForward && 'port-forward', p.secrets && 'secrets', p.helmWrite && 'helm-write'].filter(Boolean).join(', ')
    lines.push(`### Permissions`)
    lines.push(`- Capabilities: ${caps || 'none'}${p.namespaceScoped ? ` | Scope: namespace \`${p.namespace}\`` : ''}`)
    if (p.restricted && p.restricted.length > 0) lines.push(`- Restricted: ${p.restricted.join(', ')}`)
    lines.push(``)
  }

  if (data.apiDiscovery) {
    const d = data.apiDiscovery
    lines.push(`### API Discovery`)
    lines.push(`- Total Resources: ${d.totalResources} | CRDs: ${d.crdCount}`)
    lines.push(``)
  }

  if (data.perf || (frontendPerf && (frontendPerf.totalLayouts > 0 || frontendPerf.totalStructureKeyComputes > 0))) {
    lines.push(`### Performance`)
    if (data.perf) {
      const p = data.perf
      const fmtMs = (us: number) => (us / 1000).toFixed(us < 1000 ? 2 : 1)
      const fmtKB = (b: number) => b < 1024 * 1024 ? `${(b / 1024).toFixed(1)}KB` : `${(b / 1024 / 1024).toFixed(2)}MB`
      lines.push(`- Topology Builds: ${p.topology.totalBuilds.toLocaleString()}`)
      if (p.topology.durationUs.count > 0) {
        lines.push(`  - Duration (ms): last ${fmtMs(p.topology.durationUs.last)} · p50 ${fmtMs(p.topology.durationUs.p50)} · p95 ${fmtMs(p.topology.durationUs.p95)} · max ${fmtMs(p.topology.durationUs.max)}`)
        lines.push(`  - Nodes: last ${p.topology.nodeCount.last} · p95 ${p.topology.nodeCount.p95} · max ${p.topology.nodeCount.max}`)
        lines.push(`  - Edges: last ${p.topology.edgeCount.last} · p95 ${p.topology.edgeCount.p95} · max ${p.topology.edgeCount.max}`)
        lines.push(`  - Payload: last ${fmtKB(p.topology.payloadBytes.last)} · p95 ${fmtKB(p.topology.payloadBytes.p95)} · max ${fmtKB(p.topology.payloadBytes.max)}`)
        lines.push(`  - Estimated Nodes: last ${p.topology.estimatedNodes.last} · p95 ${p.topology.estimatedNodes.p95}`)
      }
      lines.push(`- SSE: ${p.sse.totalBroadcasts.toLocaleString()} broadcasts, ${p.sse.totalDrops.toLocaleString()} drops`)
    }
    if (frontendPerf && (frontendPerf.totalLayouts > 0 || frontendPerf.totalStructureKeyComputes > 0)) {
      const fmt = (v: number) => v < 100 ? v.toFixed(1) : Math.round(v).toString()
      lines.push(`- Frontend Layouts: ${frontendPerf.totalLayouts.toLocaleString()} (${frontendPerf.totalLayoutsSkipped.toLocaleString()} skipped)`)
      if (frontendPerf.layoutMs.count > 0) {
        lines.push(`  - ELK (ms): last ${fmt(frontendPerf.layoutMs.last)} · p50 ${fmt(frontendPerf.layoutMs.p50)} · p95 ${fmt(frontendPerf.layoutMs.p95)} · max ${fmt(frontendPerf.layoutMs.max)}`)
        lines.push(`  - Last rendered: ${frontendPerf.lastLayoutNodeCount.toLocaleString()} nodes / ${frontendPerf.lastLayoutEdgeCount.toLocaleString()} edges`)
      }
      if (frontendPerf.structureKeyUs.count > 0) {
        const fmtUs = (v: number) => v < 1000 ? `${Math.round(v)}μs` : `${(v / 1000).toFixed(2)}ms`
        lines.push(`  - structureKey: ${frontendPerf.totalStructureKeyComputes.toLocaleString()} computes · p50 ${fmtUs(frontendPerf.structureKeyUs.p50)} · p95 ${fmtUs(frontendPerf.structureKeyUs.p95)} · max ${fmtUs(frontendPerf.structureKeyUs.max)}`)
      }
    }
    lines.push(``)
  }

  if (data.desktop) {
    const d = data.desktop
    lines.push(`### Desktop`)
    lines.push(`- Display Server: \`${d.displayServer || '(none)'}\` | Session Type: \`${d.sessionType || '(unset)'}\` | Desktop: \`${d.desktopEnvironment || '(unset)'}\``)
    if (d.webkitLibrary) lines.push(`- Webview Library: \`${d.webkitLibrary}\``)
    if (d.gpuPolicy) lines.push(`- Webview GPU Policy: \`${d.gpuPolicy}\``)
    if (d.renderOverrides && d.renderOverrides.length > 0) {
      lines.push(`- Render Overrides: ${d.renderOverrides.map((v) => `\`${v.key}=${formatEnvValue(v)}\``).join(' ')}`)
    }
    if (d.sandbox && d.sandbox.length > 0) {
      lines.push(`- Sandbox: ${d.sandbox.map((v) => `\`${v.key}=${v.value}\``).join(' ')}`)
    }
    lines.push(``)
  }

  if (data.runtime) {
    const rt = data.runtime
    lines.push(`### Runtime`)
    lines.push(`- Heap: ${rt.heapMB.toFixed(1)} MB | Objects: ${rt.heapObjectsK.toFixed(1)}K | Goroutines: ${rt.goroutines} | CPUs: ${rt.numCPU}`)
    if (data.sse) lines.push(`- SSE Clients: ${data.sse.connectedClients}`)
    lines.push(``)
  }

  if (data.config) {
    const cfg = data.config
    lines.push(`### Config`)
    lines.push(`- Port: ${cfg.port} | Dev: ${cfg.devMode} | Pprof: ${cfg.pprof ?? 'unknown'} | Timeline: \`${cfg.timelineStorage}\` | History: ${cfg.historyLimit} | MCP: ${cfg.mcpEnabled} | Prometheus URL: ${cfg.hasPrometheusURL ? 'manual' : 'auto'}`)
    lines.push(``)
  }

  if (data.errors && data.errors.length > 0) {
    lines.push(`### Collection Errors`)
    for (const e of data.errors) {
      lines.push(`- ${e}`)
    }
    lines.push(``)
  }

  if (data.recentErrors && data.recentErrors.length > 0) {
    lines.push(`### Recent Errors (${data.recentErrors.length}${data.totalErrorsRecorded && data.totalErrorsRecorded > data.recentErrors.length ? ` of ${data.totalErrorsRecorded} total` : ''})`)
    for (const e of data.recentErrors.slice(-10).reverse()) {
      lines.push(`- **[${e.source}]** ${e.message} _(${new Date(e.time).toLocaleTimeString()})_`)
    }
    lines.push(``)
  }

  if (includeRawJson) {
    lines.push(`<details><summary>Raw JSON</summary>`)
    lines.push(``)
    lines.push('```json')
    lines.push(JSON.stringify(data, null, 2))
    lines.push('```')
    lines.push(`</details>`)
  }

  return lines.join('\n')
}

function formatForBugReport(data: DiagnosticsSnapshot, frontendPerf?: K8sUIPerfSnapshot): string {
  const diagnostics = formatForGitHub(data, frontendPerf, false)

  const lines: string[] = []
  lines.push(`## Describe the bug`)
  lines.push(``)
  lines.push(`<!-- A clear and concise description of what the bug is. -->`)
  lines.push(``)
  lines.push(`## To reproduce`)
  lines.push(``)
  lines.push(`<!-- Steps to reproduce the behavior -->`)
  lines.push(``)
  lines.push(`## Expected behavior`)
  lines.push(``)
  lines.push(`<!-- What you expected to happen -->`)
  lines.push(``)
  lines.push(`## Diagnostics`)
  lines.push(``)
  lines.push(`<details><summary>Diagnostics snapshot</summary>`)
  lines.push(``)
  lines.push(diagnostics)
  lines.push(``)
  lines.push(`</details>`)

  return lines.join('\n')
}
