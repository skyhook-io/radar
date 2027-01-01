import { useEffect, useRef, useState } from 'react'
import { clsx } from 'clsx'
import {
  CheckCircle2,
  XCircle,
  AlertTriangle,
  HardDrive,
  Shield,
  SlidersHorizontal,
  HeartPulse,
  Terminal as TerminalIcon,
} from 'lucide-react'
import { Badge } from '../../ui/Badge'
import { Collapse, CollapseChevron, useDisclosure } from '../../ui/Collapse'
import { Tooltip } from '../../ui/Tooltip'
import {
  Section,
  PropertyList,
  Property,
  KeyValueBadgeList,
  ResourceLink,
  defaultConditionTone,
} from '../../ui/drawer-components'
import {
  parseCPUToNanocores,
  formatCPUNanocores,
  parseMemoryToBytes,
  formatMemoryBytes,
  formatCompactAge,
  formatRelativeAgeTime,
} from '../../../utils/format'

export interface ProbeSummary {
  kind: 'Startup' | 'Readiness' | 'Liveness'
  action: string
  timing: string
}

function formatHandlerAddress({ host = '', port = '' }: { host?: string; port?: string | number }): string {
  return `${host.includes(':') ? `[${host}]` : host}:${port}`
}

// Probes and lifecycle hooks declare the same actions; grpc is probe-only and sleep is hook-only.
function formatHandlerAction(handler: any): string {
  if (handler.httpGet) {
    const { path, protocol: declaredProtocol } = handler.httpGet
    const scheme = (handler.httpGet.scheme || 'HTTP').toUpperCase()
    const rawProtocol = declaredProtocol?.toUpperCase()
    const protocol = !rawProtocol || rawProtocol === 'HTTP1'
      ? ''
      : rawProtocol === 'HTTP2'
        ? scheme === 'HTTPS' ? ' (HTTP/2)' : ' (HTTP/2 h2c)'
        : ` (${declaredProtocol})`
    return `${scheme}${protocol} ${formatHandlerAddress(handler.httpGet)}${path || '/'}`
  }
  if (handler.grpc) {
    const mode = handler.grpc.mode && handler.grpc.mode.toUpperCase() === 'TLS' ? ' (TLS)' : ''
    const svc = handler.grpc.service ? `/${handler.grpc.service}` : ''
    return `gRPC${mode} :${handler.grpc.port}${svc}`
  }
  if (handler.tcpSocket) return `TCP ${formatHandlerAddress(handler.tcpSocket)}`
  if (handler.exec?.command?.length) return `Exec ${handler.exec.command.join(' ')}`
  if (handler.sleep) return `Sleep ${handler.sleep.seconds}s`
  return 'Configured'
}

export function formatProbeSummary(
  kind: ProbeSummary['kind'],
  probe: any,
): ProbeSummary | null {
  if (!probe) return null

  const timingParts: string[] = []
  if (probe.initialDelaySeconds) timingParts.push(`delay ${probe.initialDelaySeconds}s`)
  if (probe.periodSeconds) timingParts.push(`period ${probe.periodSeconds}s`)
  if (probe.timeoutSeconds) timingParts.push(`timeout ${probe.timeoutSeconds}s`)
  if (probe.failureThreshold) timingParts.push(`fail ×${probe.failureThreshold}`)
  return {
    kind,
    action: formatHandlerAction(probe),
    timing: timingParts.join(' · ') || 'default intervals',
  }
}

export function getContainerProbes(container: any): ProbeSummary[] {
  const out: ProbeSummary[] = []
  const s = formatProbeSummary('Startup', container?.startupProbe)
  const r = formatProbeSummary('Readiness', container?.readinessProbe)
  const l = formatProbeSummary('Liveness', container?.livenessProbe)
  if (s) out.push(s)
  if (r) out.push(r)
  if (l) out.push(l)
  return out
}

export interface VolumeSourceInfo {
  type: string
  targetKind?: string
  targetName?: string
  detail?: string
  isServiceAccountToken?: boolean
}

export function describeVolumeSource(vol: any): VolumeSourceInfo {
  if (!vol) return { type: 'Volume' }
  if (vol.persistentVolumeClaim) {
    return {
      type: 'PVC',
      targetKind: 'persistentvolumeclaims',
      targetName: vol.persistentVolumeClaim.claimName,
      detail: vol.persistentVolumeClaim.readOnly ? 'read-only' : undefined,
    }
  }
  if (vol.configMap) {
    return {
      type: 'ConfigMap',
      targetKind: 'configmaps',
      targetName: vol.configMap.name,
      detail: vol.configMap.optional ? 'optional' : undefined,
    }
  }
  if (vol.secret) {
    return {
      type: 'Secret',
      targetKind: 'secrets',
      targetName: vol.secret.secretName,
      detail: vol.secret.optional ? 'optional' : undefined,
    }
  }
  if (vol.emptyDir !== undefined) {
    const mode =
      vol.emptyDir?.mode !== undefined && vol.emptyDir?.mode !== null
        ? `mode 0${Number(vol.emptyDir.mode).toString(8).padStart(3, '0')}`
        : undefined
    const parts = [vol.emptyDir?.medium, vol.emptyDir?.sizeLimit, mode].filter(Boolean)
    return { type: 'EmptyDir', detail: parts.join(' · ') || undefined }
  }
  if (vol.projected) {
    const sources = vol.projected.sources ?? []
    const isToken =
      vol.name?.startsWith('kube-api-access-') ||
      sources.some((s: any) => s.serviceAccountToken)
    const names = sources
      .map((s: any) => {
        if (s.serviceAccountToken) return 'SA token'
        if (s.configMap?.name) return `cm/${s.configMap.name}`
        if (s.secret?.name) return `secret/${s.secret.name}`
        if (s.downwardAPI) return 'downwardAPI'
        return null
      })
      .filter(Boolean)
    return {
      type: 'Projected',
      detail: names.join(', ') || `${sources.length} sources`,
      isServiceAccountToken: isToken,
    }
  }
  if (vol.csi) {
    return {
      type: 'CSI',
      detail: vol.csi.driver || 'csi',
    }
  }
  if (vol.hostPath) {
    return {
      type: 'HostPath',
      detail: vol.hostPath.path,
    }
  }
  if (vol.downwardAPI) {
    return { type: 'DownwardAPI' }
  }
  const key = Object.keys(vol).find((k) => k !== 'name')
  return { type: key || 'Volume' }
}

export interface PodVolumeMountRow {
  volumeName: string
  source: VolumeSourceInfo
  mounts: Array<{ containerName: string; mountPath: string; readOnly?: boolean; subPath?: string }>
}

export function buildPodVolumeRows(data: any): PodVolumeMountRow[] {
  const volumes: any[] = data?.spec?.volumes ?? []
  const allContainers: any[] = [
    ...(data?.spec?.initContainers ?? []),
    ...(data?.spec?.containers ?? []),
    ...(data?.spec?.ephemeralContainers ?? []),
  ]
  const mountsByVolume = new Map<
    string,
    Array<{ containerName: string; mountPath: string; readOnly?: boolean; subPath?: string }>
  >()
  for (const c of allContainers) {
    for (const m of c.volumeMounts ?? []) {
      const list = mountsByVolume.get(m.name) ?? []
      list.push({
        containerName: c.name,
        mountPath: m.mountPath,
        readOnly: m.readOnly,
        subPath: m.subPath,
      })
      mountsByVolume.set(m.name, list)
    }
  }
  return volumes.map((vol) => ({
    volumeName: vol.name,
    source: describeVolumeSource(vol),
    mounts: mountsByVolume.get(vol.name) ?? [],
  }))
}

export interface PodAggregateUsage {
  hasLive: boolean
  hasLiveCpu: boolean
  hasLiveMem: boolean
  liveCpuNano: number
  liveMemBytes: number
  reqCpuNano: number
  limCpuNano: number
  reqMemBytes: number
  limMemBytes: number
  cpuLabel: string | null
  memLabel: string | null
  reqCpuLabel: string | null
  limCpuLabel: string | null
  reqMemLabel: string | null
  limMemLabel: string | null
}

export function getPodAggregateUsage(
  data: any,
  metrics?: { containers?: Array<{ name: string; usage?: { cpu?: string; memory?: string } }> },
): PodAggregateUsage {
  const activeContainers: any[] = [
    ...(data?.spec?.containers ?? []),
    ...((data?.spec?.initContainers ?? []).filter((c: any) => c.restartPolicy === 'Always')),
  ]
  let reqCpuNano = 0
  let limCpuNano = 0
  let reqMemBytes = 0
  let limMemBytes = 0
  let allCpuLimits = activeContainers.length > 0
  let allMemLimits = activeContainers.length > 0
  for (const c of activeContainers) {
    if (c.resources?.requests?.cpu) reqCpuNano += parseCPUToNanocores(c.resources.requests.cpu)
    if (c.resources?.limits?.cpu) limCpuNano += parseCPUToNanocores(c.resources.limits.cpu)
    else allCpuLimits = false
    if (c.resources?.requests?.memory) reqMemBytes += parseMemoryToBytes(c.resources.requests.memory)
    if (c.resources?.limits?.memory) limMemBytes += parseMemoryToBytes(c.resources.limits.memory)
    else allMemLimits = false
  }
  if (!allCpuLimits) limCpuNano = 0
  if (!allMemLimits) limMemBytes = 0
  if (data?.spec?.resources?.requests?.cpu) reqCpuNano = parseCPUToNanocores(data.spec.resources.requests.cpu)
  if (data?.spec?.resources?.limits?.cpu) limCpuNano = parseCPUToNanocores(data.spec.resources.limits.cpu)
  if (data?.spec?.resources?.requests?.memory) reqMemBytes = parseMemoryToBytes(data.spec.resources.requests.memory)
  if (data?.spec?.resources?.limits?.memory) limMemBytes = parseMemoryToBytes(data.spec.resources.limits.memory)

  let liveCpuNano = 0
  let liveMemBytes = 0
  let hasLiveCpu = false
  let hasLiveMem = false
  for (const cm of metrics?.containers ?? []) {
    if (cm.usage?.cpu) {
      liveCpuNano += parseCPUToNanocores(cm.usage.cpu)
      hasLiveCpu = true
    }
    if (cm.usage?.memory) {
      liveMemBytes += parseMemoryToBytes(cm.usage.memory)
      hasLiveMem = true
    }
  }
  const hasLive = hasLiveCpu || hasLiveMem

  return {
    hasLive,
    hasLiveCpu,
    hasLiveMem,
    liveCpuNano,
    liveMemBytes,
    reqCpuNano,
    limCpuNano,
    reqMemBytes,
    limMemBytes,
    cpuLabel: hasLiveCpu ? formatCPUNanocores(liveCpuNano) : null,
    memLabel: hasLiveMem ? formatMemoryBytes(liveMemBytes) : null,
    reqCpuLabel: reqCpuNano > 0 ? formatCPUNanocores(reqCpuNano) : null,
    limCpuLabel: limCpuNano > 0 ? formatCPUNanocores(limCpuNano) : null,
    reqMemLabel: reqMemBytes > 0 ? formatMemoryBytes(reqMemBytes) : null,
    limMemLabel: limMemBytes > 0 ? formatMemoryBytes(limMemBytes) : null,
  }
}

export interface PodRestartSummary {
  totalRestarts: number
  readyCount: number
  totalCount: number
  lastExit: {
    containerName: string
    reason?: string
    exitCode?: number
    finishedAt?: string
    /** True when the reported exit comes from `lastState.terminated` (previous run). */
    previous?: boolean
  } | null
}

export function getPodRestartSummary(data: any): PodRestartSummary {
  const containers: any[] = data?.spec?.containers ?? []
  const sidecarInits: any[] = (data?.spec?.initContainers ?? []).filter((c: any) => c.restartPolicy === 'Always')
  const statuses: any[] = data?.status?.containerStatuses ?? []
  const initStatuses: any[] = data?.status?.initContainerStatuses ?? []
  const allStatuses = [...statuses, ...initStatuses]

  const sidecarNames = new Set(sidecarInits.map((c: any) => c.name))
  const readyCount =
    statuses.filter((s) => s.ready).length +
    initStatuses.filter((s) => sidecarNames.has(s.name) && s.ready).length
  const totalCount = containers.length + sidecarInits.length

  let totalRestarts = 0
  let lastExit: PodRestartSummary['lastExit'] = null
  let latestMs = -1
  const allMainTerminated =
    containers.length > 0 &&
    containers.every((c: any) => statuses.some((s) => s.name === c.name && Boolean(s.state?.terminated)))

  for (const st of allStatuses) {
    totalRestarts += st.restartCount || 0
    if (sidecarNames.has(st.name) && st.state?.terminated && allMainTerminated) {
      // Kubelet stops native sidecars (often SIGKILL/137) after all main
      // containers finish; don't let teardown mask the main container's exit.
      continue
    }
    const curTerm = st.state?.terminated
    const prevTerm = st.lastState?.terminated
    // Prefer a failing current termination over an older lastState failure;
    // when a container retried and then exited cleanly (Completed/0), keep
    // lastState so the earlier crash exit stays surfaced and links to previous.
    const curIsFailure = Boolean(curTerm && (curTerm.exitCode !== 0 || curTerm.reason === 'Error'))
    const prevIsFailure = Boolean(prevTerm && (prevTerm.exitCode !== 0 || prevTerm.reason === 'Error'))
    const usePrev = Boolean(prevTerm && !curIsFailure && (prevIsFailure || !curTerm))
    const previous = usePrev
    const term = usePrev ? prevTerm : (curTerm || prevTerm)
    if (term && (term.exitCode !== 0 || (st.restartCount || 0) > 0)) {
      const ms = term.finishedAt ? new Date(term.finishedAt).getTime() : 0
      if (!lastExit || ms >= latestMs) {
        latestMs = ms
        lastExit = {
          containerName: st.name,
          reason: term.reason,
          exitCode: term.exitCode,
          finishedAt: term.finishedAt,
          previous,
        }
      }
    }
  }

  return { totalRestarts, readyCount, totalCount, lastExit }
}

/**
 * Smart Conditions display:
 * - When all conditions are healthy, collapses to a crisp 1-line summary bar
 *   so healthy pods don't burn 180px on 5 green checkmarks.
 * - When ANY condition is unhealthy/false (excluding expected Succeeded teardown),
 *   auto-expands with failing rows highlighted first.
 */
export function PodConditionsCompact({
  conditions,
  phase,
  framed = false,
}: {
  conditions?: any[]
  phase?: string
  framed?: boolean
}) {
  const list = conditions ?? []
  const classified = list.map((cond) => {
    const isExpectedSucceededTeardown =
      phase === 'Succeeded' &&
      cond?.status === 'False' &&
      ['Ready', 'ContainersReady', 'PodReadyToStartContainers'].includes(cond?.type)
    const tone = isExpectedSucceededTeardown ? 'unknown' : defaultConditionTone(cond)
    return { cond, tone, isFailing: tone === 'fail', isWarning: tone === 'warning' }
  })
  const failing = classified.filter((c) => c.isFailing)
  const warnings = classified.filter((c) => c.isWarning)
  const hasFailing = failing.length > 0
  const hasWarning = warnings.length > 0
  const attentionLevel = hasFailing ? 2 : hasWarning ? 1 : 0
  const allHealthy = attentionLevel === 0 && classified.every((c) => c.tone === 'ok')
  const [open, setOpen] = useState(attentionLevel > 0)
  const prevAttentionLevel = useRef(attentionLevel)
  useEffect(() => {
    if (attentionLevel > prevAttentionLevel.current) {
      setOpen(true)
    }
    prevAttentionLevel.current = attentionLevel
  }, [attentionLevel])
  const disclosure = useDisclosure(open)

  if (list.length === 0) return null

  const tonePriority = (c: { isFailing: boolean; isWarning: boolean }) => (c.isFailing ? 2 : c.isWarning ? 1 : 0)
  const sorted = [...classified].sort((a, b) => tonePriority(b) - tonePriority(a))

  const inner = (
    <>
      <button
        type="button"
        {...disclosure.buttonProps}
        onClick={() => setOpen((v) => !v)}
        className="flex w-full items-center justify-between gap-2 text-left"
      >
        <div className="flex items-center gap-2 min-w-0">
          <CollapseChevron open={open} className="w-3.5 h-3.5 shrink-0 text-theme-text-tertiary" />
          {hasFailing ? (
            <XCircle className="w-4 h-4 shrink-0 text-red-500" />
          ) : hasWarning ? (
            <AlertTriangle className="w-4 h-4 shrink-0 text-amber-500" />
          ) : allHealthy ? (
            <CheckCircle2 className="w-4 h-4 shrink-0 text-emerald-500" />
          ) : (
            <AlertTriangle className="w-4 h-4 shrink-0 text-theme-text-tertiary" />
          )}
          <span className="text-xs font-semibold text-theme-text-primary">
            {allHealthy
              ? `All ${list.length} conditions healthy`
              : `Conditions (${list.length})`}
          </span>
        </div>
        {hasFailing ? (
          <Badge severity="error" size="sm">{failing.length} failing</Badge>
        ) : hasWarning ? (
          <Badge severity="warning" size="sm">{warnings.length} {warnings.length === 1 ? 'warning' : 'warnings'}</Badge>
        ) : allHealthy ? (
          <Badge severity="success" size="sm">Healthy</Badge>
        ) : (
          <Badge severity="neutral" size="sm">No failures</Badge>
        )}
      </button>

      <Collapse open={open} id={disclosure.panelId}>
        <div className="mt-2.5 space-y-2">
          {sorted.map(({ cond, tone }) => (
            <div
              key={cond.type}
              className={clsx(
                'flex items-start gap-2 rounded-lg px-2.5 py-1.5 text-xs',
                tone === 'fail'
                  ? 'border border-red-500/30 bg-red-500/5'
                  : tone === 'warning'
                    ? 'border border-amber-500/30 bg-amber-500/5'
                    : 'bg-theme-elevated/40',
              )}
            >
              {tone === 'fail' ? (
                <XCircle className="w-3.5 h-3.5 mt-0.5 shrink-0 text-red-500" />
              ) : tone === 'warning' ? (
                <AlertTriangle className="w-3.5 h-3.5 mt-0.5 shrink-0 text-amber-500" />
              ) : tone === 'ok' ? (
                <CheckCircle2 className="w-3.5 h-3.5 mt-0.5 shrink-0 text-emerald-500" />
              ) : (
                <AlertTriangle className="w-3.5 h-3.5 mt-0.5 shrink-0 text-theme-text-tertiary" />
              )}
              <div className="min-w-0 flex-1">
                <div className="flex items-baseline justify-between gap-2">
                  <span
                    className={clsx(
                      'font-medium',
                      tone === 'fail'
                        ? 'text-red-600 dark:text-red-400'
                        : tone === 'warning'
                          ? 'text-amber-600 dark:text-amber-400'
                          : 'text-theme-text-primary',
                    )}
                  >
                    {cond.type}
                  </span>
                  {cond.lastTransitionTime && (
                    <span className="text-[11px] text-theme-text-tertiary shrink-0">
                      {formatCompactAge(cond.lastTransitionTime)}
                    </span>
                  )}
                </div>
                {cond.reason && (
                  <div className="text-[11px] font-mono text-theme-text-secondary mt-0.5">
                    {cond.reason}
                  </div>
                )}
                {cond.message && (
                  <div className="text-[11px] text-theme-text-tertiary mt-0.5 break-words">
                    {cond.message}
                  </div>
                )}
              </div>
            </div>
          ))}
        </div>
      </Collapse>
    </>
  )

  if (framed) {
    return (
      <div className="rounded-xl border border-theme-border bg-theme-surface p-4 shadow-theme-sm">
        {inner}
      </div>
    )
  }

  return <div className="border-b-subtle pb-3">{inner}</div>
}

export function PodVolumesSection({
  data,
  namespace,
  onNavigate,
  defaultExpanded = false,
  compact = false,
  bare = false,
}: {
  data: any
  namespace: string
  onNavigate?: (ref: { kind: string; namespace: string; name: string }) => void
  defaultExpanded?: boolean
  compact?: boolean
  bare?: boolean
}) {
  const [showAllCompact, setShowAllCompact] = useState(false)
  const rows = buildPodVolumeRows(data)
  if (rows.length === 0) return null

  const userRows = rows.filter((r) => !r.source.isServiceAccountToken)
  const tokenRows = rows.filter((r) => r.source.isServiceAccountToken)
  const baseRows = compact && userRows.length > 0 ? userRows : rows
  const COMPACT_LIMIT = 5
  const hasMoreCompact = compact && !showAllCompact && baseRows.length > COMPACT_LIMIT
  const displayRows = hasMoreCompact ? baseRows.slice(0, COMPACT_LIMIT) : baseRows
  const multiContainer =
    (data?.spec?.containers?.length ?? 0) + (data?.spec?.initContainers?.length ?? 0) > 1

  const content = (
    <div className="space-y-1.5">
      <div className="rounded-lg border border-theme-border-subtle bg-theme-elevated/25 divide-y divide-theme-border-subtle">
        {displayRows.map((row) => {
          const singleMount = row.mounts.length === 1 ? row.mounts[0] : null
          const normalizedDetail = row.source.detail?.replace(/\/+$/, '')
          const normalizedSingleMount = singleMount?.mountPath?.replace(/\/+$/, '')
          const redundantDetail =
            row.source.type === 'HostPath' &&
            normalizedDetail &&
            normalizedSingleMount &&
            normalizedDetail === normalizedSingleMount

          return (
            <div key={row.volumeName} className="px-2.5 py-1.5 text-xs">
              <div className="flex items-baseline justify-between gap-2 min-w-0">
                <div className="flex items-baseline gap-1.5 min-w-0">
                  <span className="font-medium text-theme-text-primary truncate">{row.volumeName}</span>
                  <span className="text-[10px] font-medium uppercase tracking-wide text-theme-text-tertiary shrink-0">
                    {row.source.type}
                  </span>
                </div>
                {row.source.targetKind && row.source.targetName ? (
                  <span className="shrink-0">
                    <ResourceLink
                      name={row.source.targetName}
                      kind={row.source.targetKind}
                      namespace={namespace}
                      onNavigate={onNavigate}
                    />
                  </span>
                ) : row.source.detail && !redundantDetail ? (
                  <Tooltip content={row.source.detail} delay={150}>
                    <span className="font-mono text-[11px] text-theme-text-tertiary truncate max-w-[13rem]">
                      {row.source.detail}
                    </span>
                  </Tooltip>
                ) : null}
              </div>
              {row.mounts.length > 0 && (
                <div className="mt-0.5 space-y-0.5">
                  {row.mounts.map((m, idx) => (
                    <div
                      key={`${m.containerName}-${m.mountPath}-${idx}`}
                      className="flex flex-wrap items-center gap-1.5 text-[11px] leading-snug"
                    >
                      <code className="font-mono text-theme-text-secondary break-all">{m.mountPath}</code>
                      {m.subPath && (
                        <span className="text-theme-text-tertiary font-mono">({m.subPath})</span>
                      )}
                      {m.readOnly && (
                        <span className="rounded bg-theme-elevated px-1 py-px text-[10px] font-mono text-theme-text-tertiary">
                          ro
                        </span>
                      )}
                      {multiContainer && (
                        <span className="text-theme-text-tertiary">· {m.containerName}</span>
                      )}
                    </div>
                  ))}
                </div>
              )}
            </div>
          )
        })}
      </div>
      {hasMoreCompact && (
        <button
          type="button"
          onClick={() => setShowAllCompact(true)}
          className="text-xs font-medium text-accent-text hover:underline"
        >
          Show all {baseRows.length} mounts…
        </button>
      )}
      {compact && tokenRows.length > 0 && userRows.length > 0 && (
        <div className="text-[11px] text-theme-text-tertiary">
          + {tokenRows.length} projected service-account token mount{tokenRows.length === 1 ? '' : 's'}
        </div>
      )}
    </div>
  )

  if (compact || bare) return content

  return (
    <Section title={`Volumes & Mounts (${rows.length})`} icon={HardDrive} defaultExpanded={defaultExpanded}>
      {content}
    </Section>
  )
}

export function PodContainerSpecsSection({ data }: { data: any }) {
  const containers: any[] = [
    ...(data?.spec?.initContainers ?? []).map((c: any) => ({ ...c, _role: c.restartPolicy === 'Always' ? 'Sidecar' : 'Init' })),
    ...(data?.spec?.containers ?? []).map((c: any) => ({ ...c, _role: 'App' })),
  ]
  if (containers.length === 0) return null

  return (
    <div className="space-y-3">
      {containers.map((c) => {
        const probes = getContainerProbes(c)
        const sc = c.securityContext || {}
        const secItems: string[] = []
        if (sc.privileged) secItems.push('privileged')
        if (sc.runAsNonRoot) secItems.push('runAsNonRoot')
        if (sc.runAsUser !== undefined) secItems.push(`uid=${sc.runAsUser}`)
        if (sc.runAsGroup !== undefined) secItems.push(`gid=${sc.runAsGroup}`)
        if (sc.readOnlyRootFilesystem) secItems.push('readOnlyRootFS')
        if (sc.allowPrivilegeEscalation === false) secItems.push('noPrivEscalation')
        if (sc.capabilities?.drop?.length) secItems.push(`drop: ${sc.capabilities.drop.join(',')}`)
        if (sc.capabilities?.add?.length) secItems.push(`add: ${sc.capabilities.add.join(',')}`)
        if (sc.seccompProfile?.type) secItems.push(`seccomp=${sc.seccompProfile.type}`)

        const hasCustomSettings =
          c.command?.length > 0 ||
          c.args?.length > 0 ||
          !!c.workingDir ||
          probes.length > 0 ||
          Object.keys(c.lifecycle ?? {}).length > 0 ||
          Object.keys(sc).length > 0

        return (
          <div key={`${c._role}-${c.name}`} className="rounded-lg border border-theme-border-subtle bg-theme-elevated/30 p-3 text-xs space-y-2">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div className="flex items-center gap-1.5">
                <TerminalIcon className="w-3.5 h-3.5 text-theme-text-tertiary" />
                <span className="font-medium text-theme-text-primary">{c.name}</span>
                {c._role !== 'App' && <Badge severity="info" size="sm">{c._role}</Badge>}
              </div>
              {c.imagePullPolicy && (
                <Badge severity="neutral" size="sm">Pull: {c.imagePullPolicy}</Badge>
              )}
            </div>

            {c.command?.length > 0 && (
              <div>
                <div className="text-[10px] uppercase tracking-wide text-theme-text-tertiary">Command</div>
                <code className="mt-0.5 block rounded bg-theme-well px-2 py-1 font-mono text-[11px] text-theme-text-primary break-all">
                  {c.command.join(' ')}
                </code>
              </div>
            )}
            {c.args?.length > 0 && (
              <div>
                <div className="text-[10px] uppercase tracking-wide text-theme-text-tertiary">Args</div>
                <code className="mt-0.5 block rounded bg-theme-well px-2 py-1 font-mono text-[11px] text-theme-text-secondary break-all">
                  {c.args.join(' ')}
                </code>
              </div>
            )}
            {c.workingDir && (
              <div className="text-[11px] text-theme-text-secondary">
                <span className="text-theme-text-tertiary">Workdir: </span>
                <code className="font-mono">{c.workingDir}</code>
              </div>
            )}
            {(['postStart', 'preStop'] as const).map((hook) => c.lifecycle?.[hook] && (
              <div key={hook} className="text-[11px] text-theme-text-secondary whitespace-pre-wrap break-words">
                <span className="text-theme-text-tertiary">{hook} hook: </span>
                <code className="font-mono">{formatHandlerAction(c.lifecycle[hook])}</code>
              </div>
            ))}
            {c.lifecycle?.stopSignal && (
              <div className="text-[11px] text-theme-text-secondary">
                <span className="text-theme-text-tertiary">Stop signal: </span>
                <code className="font-mono">{c.lifecycle.stopSignal}</code>
              </div>
            )}

            {probes.length > 0 && (
              <div>
                <div className="text-[10px] uppercase tracking-wide text-theme-text-tertiary mb-1 flex items-center gap-1">
                  <HeartPulse className="w-3 h-3" /> Probes
                </div>
                <div className="space-y-1">
                  {probes.map((p) => (
                    <div key={p.kind} className="flex flex-wrap items-center gap-1.5 text-[11px]">
                      <Badge severity="neutral" size="sm">{p.kind}</Badge>
                      <code className="font-mono text-theme-text-primary">{p.action}</code>
                      <span className="text-theme-text-tertiary">({p.timing})</span>
                    </div>
                  ))}
                </div>
              </div>
            )}

            {secItems.length > 0 && (
              <div>
                <div className="text-[10px] uppercase tracking-wide text-theme-text-tertiary mb-1 flex items-center gap-1">
                  <Shield className="w-3 h-3" /> Security Context
                </div>
                <div className="flex flex-wrap gap-1">
                  {secItems.map((item) => (
                    <Badge key={item} severity={item === 'privileged' ? 'warning' : 'neutral'} size="sm">
                      {item}
                    </Badge>
                  ))}
                </div>
              </div>
            )}

            {!hasCustomSettings && (
              <div className="text-[11px] text-theme-text-tertiary">
                Runs the image&apos;s own command, with no probes, hooks, or security context set on this container.
              </div>
            )}
          </div>
        )
      })}
    </div>
  )
}

// The API server doesn't default a toleration's operator: an omitted one
// arrives unset and still means Equal.
const TOLERATION_VALUE_OPERATORS = new Map([['', '='], ['Equal', '='], ['Lt', '<'], ['Gt', '>']])

export function PodSchedulingSection({
  data,
  onNavigate,
}: {
  data: any
  onNavigate?: (ref: { kind: string; namespace: string; name: string }) => void
}) {
  const spec = data?.spec || {}
  const tolerations: any[] = spec.tolerations ?? []
  const nodeSelector = spec.nodeSelector
  const hasNodeSelector = nodeSelector && Object.keys(nodeSelector).length > 0
  const imagePullSecrets: any[] = spec.imagePullSecrets ?? []
  const podSC = spec.securityContext || {}
  const podSecItems: string[] = []
  if (podSC.runAsNonRoot) podSecItems.push('runAsNonRoot')
  if (podSC.runAsUser !== undefined) podSecItems.push(`uid=${podSC.runAsUser}`)
  if (podSC.fsGroup !== undefined) podSecItems.push(`fsGroup=${podSC.fsGroup}`)
  if (podSC.seccompProfile?.type) podSecItems.push(`seccomp=${podSC.seccompProfile.type}`)

  return (
    <div className="space-y-3 text-xs">
      <PropertyList>
        <Property label="Restart Policy" value={spec.restartPolicy || 'Always'} />
        <Property
          label="Grace Period"
          value={spec.terminationGracePeriodSeconds !== undefined ? `${spec.terminationGracePeriodSeconds}s` : '30s'}
        />
        <Property label="DNS Policy" value={spec.dnsPolicy} />
        <Property label="Scheduler" value={spec.schedulerName} />
        {spec.priorityClassName && (
          <Property
            label="Priority Class"
            value={
              <ResourceLink
                name={spec.priorityClassName}
                kind="priorityclasses"
                group="scheduling.k8s.io"
                onNavigate={onNavigate}
              />
            }
          />
        )}
        {spec.priority !== undefined && <Property label="Priority" value={String(spec.priority)} />}
        {spec.runtimeClassName && (
          <Property
            label="Runtime Class"
            value={
              <ResourceLink
                name={spec.runtimeClassName}
                kind="runtimeclasses"
                group="node.k8s.io"
                onNavigate={onNavigate}
              />
            }
          />
        )}
        {spec.hostNetwork && <Property label="Host Network" value={<Badge severity="warning" size="sm">Enabled</Badge>} />}
        {spec.hostPID && <Property label="Host PID" value={<Badge severity="warning" size="sm">Enabled</Badge>} />}
        {imagePullSecrets.length > 0 && (
          <Property
            label="Image Pull Secrets"
            value={
              <div className="flex flex-wrap gap-1">
                {imagePullSecrets.map((s: any) => (
                  <ResourceLink
                    key={s.name}
                    name={s.name}
                    kind="secrets"
                    namespace={data?.metadata?.namespace || ''}
                    onNavigate={onNavigate}
                  />
                ))}
              </div>
            }
          />
        )}
      </PropertyList>

      {hasNodeSelector && (
        <div>
          <div className="text-[10px] uppercase tracking-wide text-theme-text-tertiary mb-1">Node Selector</div>
          <KeyValueBadgeList items={nodeSelector} />
        </div>
      )}

      {tolerations.length > 0 && (
        <div>
          <div className="text-[10px] uppercase tracking-wide text-theme-text-tertiary mb-1">
            Tolerations ({tolerations.length})
          </div>
          <div className="flex flex-wrap gap-1">
            {tolerations.map((t, i) => {
              const valueOp = TOLERATION_VALUE_OPERATORS.get(t.operator ?? '')
              const expr = t.key
                ? `${t.key}${valueOp && t.value ? `${valueOp}${t.value}` : ''}${t.effect ? `:${t.effect}` : ''}`
                : t.effect
                  ? `*:${t.effect}`
                  : '*'
              return (
                <Tooltip
                  key={i}
                  content={t.tolerationSeconds ? `Toleration seconds: ${t.tolerationSeconds}s` : `Operator: ${t.operator || 'Equal'}`}
                >
                  <Badge severity="neutral" size="sm" className="font-mono">
                    {expr}
                  </Badge>
                </Tooltip>
              )
            })}
          </div>
        </div>
      )}

      {spec.affinity && (
        <div>
          <div className="text-[10px] uppercase tracking-wide text-theme-text-tertiary mb-1">Affinity</div>
          <div className="flex flex-wrap gap-1">
            {spec.affinity.nodeAffinity && <Badge severity="info" size="sm">Node affinity</Badge>}
            {spec.affinity.podAffinity && <Badge severity="info" size="sm">Pod affinity</Badge>}
            {spec.affinity.podAntiAffinity && <Badge severity="info" size="sm">Pod anti-affinity</Badge>}
          </div>
        </div>
      )}

      {spec.topologySpreadConstraints?.length > 0 && (
        <div>
          <div className="text-[10px] uppercase tracking-wide text-theme-text-tertiary mb-1">
            Topology Spread ({spec.topologySpreadConstraints.length})
          </div>
          <div className="flex flex-wrap gap-1">
            {spec.topologySpreadConstraints.map((c: any, i: number) => (
              <Badge key={i} severity="neutral" size="sm" className="font-mono">
                {c.topologyKey} (skew ≤ {c.maxSkew})
              </Badge>
            ))}
          </div>
        </div>
      )}

      {podSecItems.length > 0 && (
        <div>
          <div className="text-[10px] uppercase tracking-wide text-theme-text-tertiary mb-1">
            Pod Security Context
          </div>
          <div className="flex flex-wrap gap-1">
            {podSecItems.map((item) => (
              <Badge key={item} severity="neutral" size="sm">{item}</Badge>
            ))}
          </div>
        </div>
      )}
    </div>
  )
}

export function formatLastExitPill(lastExit: PodRestartSummary['lastExit']): string | null {
  if (!lastExit) return null
  const parts: string[] = []
  if (lastExit.reason) parts.push(lastExit.reason)
  if (lastExit.exitCode !== undefined) parts.push(`Exit ${lastExit.exitCode}`)
  if (lastExit.finishedAt) parts.push(formatRelativeAgeTime(lastExit.finishedAt))
  return parts.join(' · ')
}

export const ConfigTabIcon = SlidersHorizontal
