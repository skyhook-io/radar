import { Fragment, useState, type ReactNode } from 'react'
import { Boxes, Code2, ExternalLink, FileDiff, Filter, Layers, Server, Tag } from 'lucide-react'
import type { ResourceRef } from '../../../types/core'
import { SEVERITY_BADGE } from '../../../utils/badge-colors'
import { apiVersionToGroup } from '../../../utils/navigation'
import { pluralize } from '../../../utils/pluralize'
import {
  SVELTOS_CAPI_GROUP,
  SVELTOS_CLUSTER_GROUP,
  SVELTOS_CONFIG_GROUP,
  sveltosClusterGitOpsPath,
  sveltosClusterKey,
  sveltosProfileGitOpsPath,
  type SveltosAppliedChart,
  type SveltosAppliedResource,
  type SveltosClusterRef,
} from '../../gitops/sveltos-display'
import { SveltosAppliedList } from '../../gitops/SveltosTargetEvidence'
import { DiffLine } from '../../shared/UnifiedDiff'
import { Badge, type BadgeSeverity } from '../../ui/Badge'
import { Collapse, CollapseChevron, useDisclosure } from '../../ui/Collapse'
import { KeyValueBadgeList, LabelSelectorDisplay, Property, PropertyList, ResourceLink } from '../../ui/drawer-components'
import { SveltosTargetLink } from './SveltosRenderers'
import { SveltosActionButton, SveltosCard, SveltosDetailLayout, SveltosTile, SveltosTileGrid } from './SveltosRendererLayout'

type Navigate = (ref: ResourceRef) => void

const SECRET_DIFF_WITHHELD = 'Radar withheld this diff: it holds the contents of a Secret.'
const VALUES_DIFF_WITHHELD = 'Radar withheld this values diff: rendered Helm values can include data read from Secrets.'

const REPORT_ACTION_TONE: Record<string, BadgeSeverity> = {
  Create: 'info',
  Install: 'info',
  Update: 'warning',
  'Update Values': 'warning',
  Upgrade: 'warning',
  Delete: 'alert',
  Conflict: 'error',
  Error: 'error',
}

const REPORT_ACTION_LABEL: Record<string, string> = {
  Create: 'create',
  Install: 'install',
  Update: 'update',
  'Update Values': 'values update',
  Upgrade: 'upgrade',
  Delete: 'delete',
  Conflict: 'conflict',
  Error: 'error',
}

const K8S_VERSION_COMPARISON: Record<string, string> = {
  Equal: '=',
  NotEqual: '≠',
  GreaterThan: '>',
  LessThan: '<',
  GreaterThanOrEqualTo: '≥',
  LessThanOrEqualTo: '≤',
}

function clusterRefFromTypeLabel(
  namespace: string | undefined,
  name: string | undefined,
  clusterType: string | undefined,
): SveltosClusterRef | undefined {
  if (!namespace || !name) return undefined
  if (clusterType === 'Capi') {
    return { group: SVELTOS_CAPI_GROUP, kind: 'Cluster', namespace, name }
  }
  if (clusterType === 'Sveltos') {
    return { group: SVELTOS_CLUSTER_GROUP, kind: 'SveltosCluster', namespace, name }
  }
  return undefined
}

function clusterRefFromObjectRef(ref: any, fallbackNamespace?: string): SveltosClusterRef | undefined {
  if (!ref || typeof ref !== 'object' || !ref.name) return undefined
  const kind = typeof ref.kind === 'string' && ref.kind ? ref.kind : 'SveltosCluster'
  const group = apiVersionToGroup(ref.apiVersion) || (kind === 'Cluster' ? SVELTOS_CAPI_GROUP : SVELTOS_CLUSTER_GROUP)
  const namespace = typeof ref.namespace === 'string' && ref.namespace ? ref.namespace : (fallbackNamespace ?? '')
  return { group, kind, namespace, name: String(ref.name) }
}

function ownerProfileFromMetadata(data: any): { kind: 'ClusterProfile' | 'Profile'; namespace: string; name: string } | undefined {
  const owners: any[] = Array.isArray(data?.metadata?.ownerReferences) ? data.metadata.ownerReferences : []
  for (const owner of owners) {
    if (!owner?.name) continue
    if (apiVersionToGroup(owner.apiVersion) !== SVELTOS_CONFIG_GROUP) continue
    if (owner.kind === 'ClusterProfile') {
      return { kind: 'ClusterProfile', namespace: '', name: owner.name }
    }
    if (owner.kind === 'Profile') {
      return { kind: 'Profile', namespace: data?.metadata?.namespace ?? '', name: owner.name }
    }
  }
  const labels = data?.metadata?.labels ?? {}
  if (typeof labels['projectsveltos.io/cluster-profile-name'] === 'string' && labels['projectsveltos.io/cluster-profile-name']) {
    return { kind: 'ClusterProfile', namespace: '', name: labels['projectsveltos.io/cluster-profile-name'] }
  }
  if (typeof labels['projectsveltos.io/profile-name'] === 'string' && labels['projectsveltos.io/profile-name']) {
    return { kind: 'Profile', namespace: data?.metadata?.namespace ?? '', name: labels['projectsveltos.io/profile-name'] }
  }
  return undefined
}

function CollapsedCodeDisclosure({ label, code }: { label: string; code: string }) {
  const [open, setOpen] = useState(false)
  const { panelId, buttonProps } = useDisclosure(open)
  return (
    <div className="pt-1">
      <button
        type="button"
        {...buttonProps}
        onClick={() => setOpen(v => !v)}
        className="inline-flex items-center gap-1.5 text-xs text-theme-text-secondary hover:text-theme-text-primary transition-colors"
      >
        <CollapseChevron open={open} className="h-3.5 w-3.5" />
        <Code2 className="h-3.5 w-3.5" />
        <span>{label}</span>
      </button>
      <Collapse open={open} id={panelId} mountLazily>
        <pre className="mt-1.5 overflow-x-auto rounded border border-theme-border bg-theme-base p-2 font-mono text-[11px] text-theme-text-primary whitespace-pre">
          {code}
        </pre>
      </Collapse>
    </div>
  )
}

function ReportDiffDisclosure({ summary, diff }: { summary: ReactNode; diff: string }) {
  const [open, setOpen] = useState(false)
  const { panelId, buttonProps } = useDisclosure(open)
  return (
    <div>
      <button
        type="button"
        {...buttonProps}
        onClick={() => setOpen(v => !v)}
        className="flex w-full items-center gap-1.5 text-left text-xs text-theme-text-secondary hover:text-theme-text-primary transition-colors"
      >
        <CollapseChevron open={open} className="h-3.5 w-3.5 shrink-0" />
        {summary}
      </button>
      <Collapse open={open} id={panelId} mountLazily>
        <div className="mt-1.5 ml-5 overflow-x-auto rounded border border-theme-border bg-theme-base p-2 font-mono text-[11px]">
          {diff.split('\n').map((line, index) => (
            <DiffLine key={index} line={line} />
          ))}
        </div>
      </Collapse>
    </div>
  )
}

// ============================================================================
// ClusterConfiguration (config.projectsveltos.io)
// ============================================================================

interface AppliedProfileGroup {
  kind: 'ClusterProfile' | 'Profile'
  namespace?: string
  name: string
  resources: SveltosAppliedResource[]
  charts: SveltosAppliedChart[]
}

function parseAppliedFeatures(features: any[]): { resources: SveltosAppliedResource[]; charts: SveltosAppliedChart[] } {
  const resources: SveltosAppliedResource[] = []
  const charts: SveltosAppliedChart[] = []
  for (const feature of features) {
    if (!feature || typeof feature !== 'object') continue
    if (Array.isArray(feature.resources)) {
      for (const r of feature.resources) {
        if (!r || typeof r !== 'object' || !r.name) continue
        resources.push({
          group: typeof r.group === 'string' ? r.group : '',
          kind: typeof r.kind === 'string' ? r.kind : '',
          namespace: typeof r.namespace === 'string' && r.namespace ? r.namespace : undefined,
          name: String(r.name),
          deploymentType: typeof r.deploymentType === 'string' && r.deploymentType ? r.deploymentType : undefined,
          lastAppliedTime: typeof r.lastAppliedTime === 'string' && r.lastAppliedTime ? r.lastAppliedTime : undefined,
        })
      }
    }
    if (Array.isArray(feature.charts)) {
      for (const c of feature.charts) {
        if (!c || typeof c !== 'object' || !c.releaseName) continue
        charts.push({
          releaseName: String(c.releaseName),
          releaseNamespace: typeof c.namespace === 'string' && c.namespace ? c.namespace : undefined,
          chartVersion: typeof c.chartVersion === 'string' && c.chartVersion ? c.chartVersion : undefined,
          repoURL: typeof c.repoURL === 'string' && c.repoURL ? c.repoURL : undefined,
          lastAppliedTime: typeof c.lastAppliedTime === 'string' && c.lastAppliedTime ? c.lastAppliedTime : undefined,
        })
      }
    }
  }
  return { resources, charts }
}

function extractClusterConfigGroups(data: any): AppliedProfileGroup[] {
  const status = data?.status
  if (!status || typeof status !== 'object') return []
  const out: AppliedProfileGroup[] = []
  if (Array.isArray(status.clusterProfileResources)) {
    for (const entry of status.clusterProfileResources) {
      if (!entry || typeof entry !== 'object' || !entry.clusterProfileName) continue
      const { resources, charts } = parseAppliedFeatures(Array.isArray(entry.Features) ? entry.Features : [])
      out.push({
        kind: 'ClusterProfile',
        name: String(entry.clusterProfileName),
        resources,
        charts,
      })
    }
  }
  const configNs = data?.metadata?.namespace ?? ''
  if (Array.isArray(status.profileResources)) {
    for (const entry of status.profileResources) {
      if (!entry || typeof entry !== 'object' || !entry.profileName) continue
      const { resources, charts } = parseAppliedFeatures(Array.isArray(entry.Features) ? entry.Features : [])
      out.push({
        kind: 'Profile',
        namespace: configNs || undefined,
        name: String(entry.profileName),
        resources,
        charts,
      })
    }
  }
  return out
}

const EMPTY_PROFILES_PREVIEW_LIMIT = 5

export function SveltosClusterConfigurationRenderer({
  data,
  expanded,
  sidebar,
  extraFooter,
  onNavigate,
  onNavigateGitOpsPath,
}: {
  data: any
  expanded?: boolean
  sidebar?: ReactNode
  extraFooter?: ReactNode
  onNavigate?: Navigate
  onNavigateGitOpsPath?: (path: string) => void
}) {
  const labels = data?.metadata?.labels ?? {}
  const clusterNs = data?.metadata?.namespace ?? ''
  const clusterName = typeof labels['projectsveltos.io/cluster-name'] === 'string' ? labels['projectsveltos.io/cluster-name'] : ''
  const clusterType = typeof labels['projectsveltos.io/cluster-type'] === 'string' ? labels['projectsveltos.io/cluster-type'] : ''
  const clusterRef = clusterRefFromTypeLabel(clusterNs, clusterName, clusterType)

  const hasStatus = data?.status != null && typeof data.status === 'object'
  const groups = extractClusterConfigGroups(data)
  const populatedGroups = groups.filter(g => g.resources.length > 0 || g.charts.length > 0)
  const emptyGroups = groups.filter(g => g.resources.length === 0 && g.charts.length === 0)
  const visibleEmptyGroups = emptyGroups.slice(0, EMPTY_PROFILES_PREVIEW_LIMIT)
  const hiddenEmptyCount = Math.max(0, emptyGroups.length - visibleEmptyGroups.length)
  const totalResources = groups.reduce((acc, g) => acc + g.resources.length, 0)
  const totalCharts = groups.reduce((acc, g) => acc + g.charts.length, 0)

  const managedClusterPath = clusterRef ? sveltosClusterGitOpsPath(clusterRef) : undefined
  const actions = managedClusterPath && onNavigateGitOpsPath ? (
    <div className="flex flex-wrap items-center gap-2">
      <SveltosActionButton variant="primary" onClick={() => onNavigateGitOpsPath(managedClusterPath)}>
        <ExternalLink className="h-3.5 w-3.5" />
        View managed cluster
      </SveltosActionButton>
    </div>
  ) : undefined

  const fallbackTarget: SveltosClusterRef = clusterRef ?? {
    group: SVELTOS_CLUSTER_GROUP,
    kind: 'SveltosCluster',
    namespace: clusterNs,
    name: clusterName || data?.metadata?.name || '',
  }

  const glance = (
    <SveltosTileGrid fullscreen={expanded} columns={3}>
      <SveltosTile
        fullscreen={expanded}
        label="Cluster"
        value={
          clusterRef ? (
            <SveltosTargetLink target={clusterRef} onNavigate={onNavigate} />
          ) : (
            <span className="text-theme-text-secondary">
              {[clusterNs, clusterName].filter(Boolean).join('/') || 'Not reported'}
            </span>
          )
        }
        subtitle={clusterRef?.kind}
      />
      <SveltosTile
        fullscreen={expanded}
        label="Profiles recorded"
        value={hasStatus ? String(groups.length) : 'Not reported yet'}
        subtitle="Recorded by Sveltos"
      />
      <SveltosTile
        fullscreen={expanded}
        label="Applied inventory"
        value={
          hasStatus
            ? (totalResources > 0 || totalCharts > 0
                ? [
                    totalResources > 0 && pluralize(totalResources, 'object'),
                    totalCharts > 0 && pluralize(totalCharts, 'Helm release'),
                  ].filter(Boolean).join(' · ')
                : 'None recorded')
            : 'Not reported yet'
        }
        subtitle="Recorded by Sveltos"
      />
    </SveltosTileGrid>
  )

  return (
    <SveltosDetailLayout
      fullscreen={expanded}
      sidebar={sidebar}
      extraFooter={extraFooter}
      actions={actions}
      glance={glance}
    >
      <SveltosCard
        title="Applied inventory"
        icon={Boxes}
        fullscreen={expanded}
        headerRight={<span className="text-xs text-theme-text-tertiary">Recorded by Sveltos</span>}
      >
        {!hasStatus || groups.length === 0 ? (
          <p className="text-xs text-theme-text-tertiary">Sveltos recorded nothing here yet.</p>
        ) : (
          <div className="space-y-3">
            {populatedGroups.map(group => {
              const countSummary = [
                group.charts.length > 0 && pluralize(group.charts.length, 'Helm release'),
                group.resources.length > 0 && pluralize(group.resources.length, 'object'),
              ].filter(Boolean).join(' · ')
              return (
                <div
                  key={`${group.kind}/${group.namespace ?? ''}/${group.name}`}
                  className="card-inner space-y-2"
                >
                  <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
                    <div className="flex flex-wrap items-center gap-1.5 min-w-0">
                      <Badge kind={group.kind} size="sm">{group.kind}</Badge>
                      <ResourceLink
                        name={group.name}
                        namespace={group.namespace}
                        kind={group.kind}
                        group={SVELTOS_CONFIG_GROUP}
                        label={[group.namespace, group.name].filter(Boolean).join('/')}
                        onNavigate={onNavigate}
                      />
                    </div>
                    <span className="text-theme-text-tertiary">{countSummary}</span>
                  </div>
                  <SveltosAppliedList
                    resources={group.resources}
                    charts={group.charts}
                    target={fallbackTarget}
                  />
                </div>
              )
            })}
            {emptyGroups.length > 0 && (
              <p className="text-xs text-theme-text-tertiary">
                {pluralize(emptyGroups.length, 'profile')} recorded nothing on this cluster:{' '}
                {visibleEmptyGroups.map((group, index) => (
                  <Fragment key={`${group.kind}/${group.namespace ?? ''}/${group.name}`}>
                    {index > 0 && ', '}
                    <ResourceLink
                      name={group.name}
                      namespace={group.namespace}
                      kind={group.kind}
                      group={SVELTOS_CONFIG_GROUP}
                      label={[group.namespace, group.name].filter(Boolean).join('/')}
                      onNavigate={onNavigate}
                    />
                  </Fragment>
                ))}
                {hiddenEmptyCount > 0 && ` +${hiddenEmptyCount}`}
              </p>
            )}
          </div>
        )}
      </SveltosCard>
    </SveltosDetailLayout>
  )
}

// ============================================================================
// ClusterReport (config.projectsveltos.io — NOT openreports.io)
// ============================================================================

interface ParsedReportEntry {
  source: 'Helm' | 'Resources' | 'Kustomize'
  action: string
  kind: string
  namespace?: string
  name: string
  version?: string
  diff?: string
  note?: string
  withheld?: string
}

function classifyReportMessage(
  message: string | undefined,
  isCoreSecret: boolean,
  isRelease: boolean,
): Pick<ParsedReportEntry, 'diff' | 'note' | 'withheld'> {
  if (!message) return {}
  if (message === SECRET_DIFF_WITHHELD) return { withheld: SECRET_DIFF_WITHHELD }
  if (message === VALUES_DIFF_WITHHELD) return { withheld: VALUES_DIFF_WITHHELD }
  if (message.trimStart().startsWith('--- ')) {
    if (isCoreSecret) return { withheld: SECRET_DIFF_WITHHELD }
    if (isRelease) return { withheld: VALUES_DIFF_WITHHELD }
    return { diff: message }
  }
  return { note: message }
}

function extractClusterReportEntries(data: any): ParsedReportEntry[] {
  const status = data?.status
  if (!status || typeof status !== 'object') return []
  const out: ParsedReportEntry[] = []

  const pushResourceReports = (source: 'Helm' | 'Resources' | 'Kustomize', raw: unknown) => {
    if (!Array.isArray(raw)) return
    for (const item of raw) {
      if (!item || typeof item !== 'object') continue
      const res = (item as any).resource
      if (!res || typeof res !== 'object') continue
      const action = typeof (item as any).action === 'string' && (item as any).action ? (item as any).action : 'Unknown'
      const group = typeof res.group === 'string' ? res.group : ''
      const kind = typeof res.kind === 'string' ? res.kind : ''
      const msg = typeof (item as any).message === 'string' ? (item as any).message : ''
      const classified = classifyReportMessage(msg, kind === 'Secret' && group === '', false)
      out.push({
        source,
        action,
        kind: kind || 'Resource',
        namespace: typeof res.namespace === 'string' && res.namespace ? res.namespace : undefined,
        name: typeof res.name === 'string' ? res.name : '',
        ...classified,
      })
    }
  }

  if (Array.isArray(status.releaseReports)) {
    for (const item of status.releaseReports) {
      if (!item || typeof item !== 'object') continue
      const action = typeof item.action === 'string' && item.action ? item.action : 'Unknown'
      const msg = typeof item.message === 'string' ? item.message : ''
      const classified = classifyReportMessage(msg, false, true)
      out.push({
        source: 'Helm',
        action,
        kind: 'Helm release',
        namespace: typeof item.releaseNamespace === 'string' && item.releaseNamespace ? item.releaseNamespace : undefined,
        name: String(item.releaseName || item.chartName || ''),
        version: typeof item.chartVersion === 'string' && item.chartVersion ? item.chartVersion : undefined,
        ...classified,
      })
    }
  }

  pushResourceReports('Helm', status.helmResourceReports)
  pushResourceReports('Resources', status.resourceReports)
  pushResourceReports('Kustomize', status.kustomizeResourceReports)
  return out
}

function summarizeReportActions(entries: readonly ParsedReportEntry[]): string {
  if (entries.length === 0) return 'Not reported yet'
  const order: string[] = []
  const counts = new Map<string, number>()
  for (const entry of entries) {
    if (entry.action === 'No Action') continue
    const label = REPORT_ACTION_LABEL[entry.action] ?? entry.action.toLowerCase()
    if (!counts.has(label)) order.push(label)
    counts.set(label, (counts.get(label) ?? 0) + 1)
  }
  if (order.length === 0) return 'No changes reported'
  return order.map(label => pluralize(counts.get(label) ?? 0, label)).join(' · ')
}

export function getSveltosClusterReportStatus(data: any): { text: string; color: string; level?: string } | null {
  const entries = extractClusterReportEntries(data)
  if (entries.length === 0) return null
  const hasConflict = entries.some(e => e.action === 'Conflict')
  const hasError = entries.some(e => e.action === 'Error')
  if (hasConflict) return { text: 'Conflict', color: SEVERITY_BADGE.error, level: 'unhealthy' }
  if (hasError) return { text: 'Error', color: SEVERITY_BADGE.error, level: 'unhealthy' }
  const changes = entries.filter(e => e.action !== 'No Action').length
  if (changes === 0) return { text: 'No changes', color: SEVERITY_BADGE.neutral, level: 'unknown' }
  return { text: pluralize(changes, 'change'), color: SEVERITY_BADGE.info, level: 'neutral' }
}

export function SveltosClusterReportRenderer({
  data,
  expanded,
  sidebar,
  extraFooter,
  onNavigate,
  onNavigateGitOpsPath,
}: {
  data: any
  expanded?: boolean
  sidebar?: ReactNode
  extraFooter?: ReactNode
  onNavigate?: Navigate
  onNavigateGitOpsPath?: (path: string) => void
}) {
  const spec = data?.spec ?? {}
  const labels = data?.metadata?.labels ?? {}
  const clusterNs = typeof spec.clusterNamespace === 'string' ? spec.clusterNamespace : (data?.metadata?.namespace ?? '')
  const clusterName = typeof spec.clusterName === 'string' ? spec.clusterName : ''
  const clusterType = typeof labels['projectsveltos.io/cluster-type'] === 'string' ? labels['projectsveltos.io/cluster-type'] : ''
  const clusterRef = clusterRefFromTypeLabel(clusterNs, clusterName, clusterType)
  const owner = ownerProfileFromMetadata(data)
  const entries = extractClusterReportEntries(data)
  const actionSummary = summarizeReportActions(entries)
  const planPath = owner
    ? sveltosProfileGitOpsPath(owner.kind, owner.namespace, owner.name, clusterRef)
    : undefined

  const actions = planPath && onNavigateGitOpsPath ? (
    <div className="flex flex-wrap items-center gap-2">
      <SveltosActionButton variant="primary" onClick={() => onNavigateGitOpsPath(planPath)}>
        <ExternalLink className="h-3.5 w-3.5" />
        View plan in GitOps
      </SveltosActionButton>
    </div>
  ) : undefined

  const glance = (
    <SveltosTileGrid fullscreen={expanded} columns={3}>
      <SveltosTile
        fullscreen={expanded}
        label="Cluster"
        value={
          clusterRef ? (
            <SveltosTargetLink target={clusterRef} onNavigate={onNavigate} />
          ) : (
            <span className="text-theme-text-secondary">
              {[clusterNs, clusterName].filter(Boolean).join('/') || 'Not reported'}
            </span>
          )
        }
        subtitle={clusterRef?.kind}
      />
      <SveltosTile
        fullscreen={expanded}
        label="Profile"
        value={
          owner ? (
            <ResourceLink
              name={owner.name}
              namespace={owner.namespace || undefined}
              kind={owner.kind}
              group={SVELTOS_CONFIG_GROUP}
              label={[owner.namespace, owner.name].filter(Boolean).join('/')}
              onNavigate={onNavigate}
            />
          ) : (
            <span className="text-theme-text-secondary">Not reported</span>
          )
        }
        subtitle={owner?.kind}
      />
      <SveltosTile
        fullscreen={expanded}
        label="Reported changes"
        value={actionSummary}
        subtitle={entries.length > 0 ? pluralize(entries.length, 'entry', 'entries') : undefined}
      />
    </SveltosTileGrid>
  )

  return (
    <SveltosDetailLayout
      fullscreen={expanded}
      sidebar={sidebar}
      extraFooter={extraFooter}
      actions={actions}
      glance={glance}
    >
      <SveltosCard title="Reported changes" icon={FileDiff} fullscreen={expanded}>
        {entries.length === 0 ? (
          <p className="text-xs text-theme-text-tertiary">No dry-run entries recorded yet.</p>
        ) : (
          <ul className="space-y-2">
            {entries.map((entry, index) => {
              const targetLabel = [entry.namespace, entry.name].filter(Boolean).join('/')
              const head = (
                <span className="flex min-w-0 flex-wrap items-center gap-1.5">
                  <Badge severity={REPORT_ACTION_TONE[entry.action] ?? 'neutral'} size="sm">
                    {entry.action}
                  </Badge>
                  <Badge tone="structural" size="sm">{entry.source}</Badge>
                  <span className="text-theme-text-primary font-medium">{entry.kind}</span>
                  {targetLabel && <span className="font-mono text-theme-text-secondary break-all">{targetLabel}</span>}
                  {entry.version && <Badge tone="structural" size="sm">{entry.version}</Badge>}
                </span>
              )
              return (
                <li
                  key={`${entry.source}/${entry.action}/${entry.kind}/${entry.namespace ?? ''}/${entry.name}/${index}`}
                  className="card-inner space-y-1.5 text-xs"
                >
                  {entry.diff ? (
                    <ReportDiffDisclosure summary={head} diff={entry.diff} />
                  ) : (
                    <div>{head}</div>
                  )}
                  {entry.withheld && (
                    <p className="italic text-theme-text-secondary">{entry.withheld}</p>
                  )}
                  {entry.note && (
                    <p className="whitespace-pre-wrap break-words text-theme-text-secondary">{entry.note}</p>
                  )}
                </li>
              )
            })}
          </ul>
        )}
      </SveltosCard>
    </SveltosDetailLayout>
  )
}

// ============================================================================
// ClusterSet / Set (lib.projectsveltos.io)
// ============================================================================

function parseClusterRefList(raw: unknown, fallbackNamespace?: string): SveltosClusterRef[] {
  if (!Array.isArray(raw)) return []
  const out: SveltosClusterRef[] = []
  for (const item of raw) {
    const ref = clusterRefFromObjectRef(item, fallbackNamespace)
    if (ref) out.push(ref)
  }
  return out
}

export function getSveltosClusterSetStatus(data: any): { text: string; color: string; level?: string } | null {
  const status = data?.status
  if (!status || !Array.isArray(status.selectedClusterRefs)) return null
  const selected = status.selectedClusterRefs.length
  const max = typeof data?.spec?.maxReplicas === 'number' ? data.spec.maxReplicas : undefined
  const text = max != null ? `${selected}/${max} selected` : `${selected} selected`
  return {
    text,
    color: selected > 0 ? SEVERITY_BADGE.success : SEVERITY_BADGE.neutral,
    level: selected > 0 ? 'healthy' : 'unknown',
  }
}

export function SveltosClusterSetRenderer({
  data,
  expanded,
  sidebar,
  extraFooter,
  onNavigate,
}: {
  data: any
  expanded?: boolean
  sidebar?: ReactNode
  extraFooter?: ReactNode
  onNavigate?: Navigate
}) {
  const spec = data?.spec ?? {}
  const status = data?.status
  const setNs = data?.kind === 'Set' ? (data?.metadata?.namespace ?? '') : undefined
  const hasSelected = status != null && typeof status === 'object' && Array.isArray(status.selectedClusterRefs)
  const hasMatching = status != null && typeof status === 'object' && Array.isArray(status.matchingClusterRefs)
  const selectedRefs = hasSelected ? parseClusterRefList(status.selectedClusterRefs, setNs) : []
  const matchingRefs = hasMatching ? parseClusterRefList(status.matchingClusterRefs, setNs) : []
  const selectedKeys = new Set(selectedRefs.map(ref => sveltosClusterKey(ref)))
  const matchingNotSelected = matchingRefs.filter(ref => !selectedKeys.has(sveltosClusterKey(ref)))
  const explicitRefs = parseClusterRefList(spec.clusterRefs, setNs)
  const maxReplicas = typeof spec.maxReplicas === 'number' ? spec.maxReplicas : undefined

  const glance = (
    <SveltosTileGrid fullscreen={expanded} columns={2}>
      <SveltosTile
        fullscreen={expanded}
        label="Selected"
        value={hasSelected ? String(selectedRefs.length) : 'Not reported yet'}
        subtitle={maxReplicas != null ? `of ${maxReplicas} max` : 'No limit'}
      />
      <SveltosTile
        fullscreen={expanded}
        label="Matching"
        value={hasMatching ? String(matchingRefs.length) : 'Not reported yet'}
      />
    </SveltosTileGrid>
  )

  return (
    <SveltosDetailLayout fullscreen={expanded} sidebar={sidebar} extraFooter={extraFooter} glance={glance}>
      <SveltosCard
        title="Membership"
        icon={Server}
        fullscreen={expanded}
        headerRight={<span className="text-xs text-theme-text-tertiary">Recorded by Sveltos</span>}
      >
        <div className="space-y-3">
          <div className="space-y-1.5">
            <h4 className="text-xs font-medium text-theme-text-secondary">Selected members</h4>
            {!hasSelected ? (
              <p className="text-xs text-theme-text-tertiary">Not reported yet</p>
            ) : selectedRefs.length === 0 ? (
              <p className="text-xs text-theme-text-tertiary">No clusters selected.</p>
            ) : (
              <ul className="flex flex-wrap gap-2">
                {selectedRefs.map(ref => (
                  <li key={sveltosClusterKey(ref)} className="card-inner inline-flex items-center gap-1.5 py-1 px-2 text-xs">
                    <SveltosTargetLink target={ref} onNavigate={onNavigate} />
                    <Badge tone="structural" size="sm">{ref.kind}</Badge>
                  </li>
                ))}
              </ul>
            )}
          </div>

          {hasMatching && matchingNotSelected.length > 0 && (
            <div className="space-y-1.5 border-t border-theme-border-subtle pt-3">
              <h4 className="text-xs font-medium text-theme-text-secondary">
                Matching, not selected ({matchingNotSelected.length})
              </h4>
              <ul className="flex flex-wrap gap-2">
                {matchingNotSelected.map(ref => (
                  <li key={sveltosClusterKey(ref)} className="card-inner inline-flex items-center gap-1.5 py-1 px-2 text-xs">
                    <SveltosTargetLink target={ref} onNavigate={onNavigate} />
                    <Badge tone="structural" size="sm">{ref.kind}</Badge>
                  </li>
                ))}
              </ul>
            </div>
          )}
        </div>
      </SveltosCard>

      <SveltosCard title="Selector and references" icon={Layers} fullscreen={expanded}>
        <PropertyList>
          <Property
            label="Cluster selector"
            value={<LabelSelectorDisplay selector={spec.clusterSelector} emptyText="No label selector specified" />}
          />
          <Property
            label="Cluster references"
            value={
              explicitRefs.length > 0 ? (
                <div className="flex flex-wrap gap-x-3 gap-y-1">
                  {explicitRefs.map(ref => (
                    <SveltosTargetLink key={sveltosClusterKey(ref)} target={ref} onNavigate={onNavigate} />
                  ))}
                </div>
              ) : undefined
            }
          />
        </PropertyList>
      </SveltosCard>
    </SveltosDetailLayout>
  )
}

// ============================================================================
// Classifier (lib.projectsveltos.io)
// ============================================================================

export function SveltosClassifierRenderer({
  data,
  expanded,
  sidebar,
  extraFooter,
  onNavigate,
}: {
  data: any
  expanded?: boolean
  sidebar?: ReactNode
  extraFooter?: ReactNode
  onNavigate?: Navigate
}) {
  const spec = data?.spec ?? {}
  const status = data?.status ?? {}
  const rawLabels: any[] = Array.isArray(spec.classifierLabels) ? spec.classifierLabels : []
  const labelsMap: Record<string, string> = {}
  for (const item of rawLabels) {
    if (item && typeof item === 'object' && typeof item.key === 'string' && item.key) {
      labelsMap[item.key] = item.value != null ? String(item.value) : ''
    }
  }
  const k8sConstraints: any[] = Array.isArray(spec.kubernetesVersionConstraints) ? spec.kubernetesVersionConstraints : []
  const resourceConstraints: any[] = Array.isArray(spec.deployedResourceConstraints) ? spec.deployedResourceConstraints : []
  const matchedStatuses: any[] = Array.isArray(status.machingClusterStatuses) ? status.machingClusterStatuses : []
  const clusterInfo: any[] = Array.isArray(status.clusterInfo) ? status.clusterInfo : []

  const glance = (
    <SveltosTileGrid fullscreen={expanded} columns={3}>
      <SveltosTile
        fullscreen={expanded}
        label="Labels assigned"
        value={String(Object.keys(labelsMap).length)}
      />
      <SveltosTile
        fullscreen={expanded}
        label="Kubernetes rules"
        value={String(k8sConstraints.length)}
      />
      <SveltosTile
        fullscreen={expanded}
        label="Resource rules"
        value={String(resourceConstraints.length)}
      />
    </SveltosTileGrid>
  )

  return (
    <SveltosDetailLayout fullscreen={expanded} sidebar={sidebar} extraFooter={extraFooter} glance={glance}>
      <SveltosCard title="Labels assigned on match" icon={Tag} fullscreen={expanded}>
        {Object.keys(labelsMap).length > 0 ? (
          <KeyValueBadgeList items={labelsMap} />
        ) : (
          <p className="text-xs text-theme-text-tertiary">No labels configured.</p>
        )}
      </SveltosCard>

      <SveltosCard title="Match criteria" icon={Filter} fullscreen={expanded}>
        {k8sConstraints.length === 0 && resourceConstraints.length === 0 ? (
          <p className="text-xs text-theme-text-tertiary">No version or resource constraints configured.</p>
        ) : (
          <div className="space-y-3">
            {k8sConstraints.length > 0 && (
              <div className="space-y-1.5">
                <h4 className="text-xs font-medium text-theme-text-secondary">Kubernetes version constraints</h4>
                <div className="flex flex-wrap gap-1.5">
                  {k8sConstraints.map((c, index) => {
                    const op = K8S_VERSION_COMPARISON[c?.comparison] ?? c?.comparison ?? ''
                    return (
                      <Badge key={`${c?.comparison ?? ''}-${c?.version ?? index}`} tone="structural" size="sm">
                        {`${op} ${c?.version ?? ''}`.trim()}
                      </Badge>
                    )
                  })}
                </div>
              </div>
            )}

            {resourceConstraints.length > 0 && (
              <div className="space-y-2">
                <h4 className="text-xs font-medium text-theme-text-secondary">Resource constraints</h4>
                {resourceConstraints.map((constraint, index) => {
                  const groupVersion = [constraint?.group, constraint?.version].filter(Boolean).join('/')
                  const labelFilters: any[] = Array.isArray(constraint?.labelFilters) ? constraint.labelFilters : []
                  const fieldFilters: any[] = Array.isArray(constraint?.fieldFilters) ? constraint.fieldFilters : []
                  const luaScript =
                    (typeof constraint?.script === 'string' && constraint.script) ||
                    (typeof constraint?.aggregatedClassification === 'string' && constraint.aggregatedClassification) ||
                    ''
                  return (
                    <div key={`${constraint?.kind ?? 'rule'}-${index}`} className="card-inner space-y-1.5 text-xs">
                      <div className="flex flex-wrap items-center gap-1.5">
                        {constraint?.kind && <Badge kind={constraint.kind} size="sm">{constraint.kind}</Badge>}
                        {groupVersion && <span className="font-mono text-theme-text-tertiary">{groupVersion}</span>}
                        {constraint?.namespace && (
                          <span className="text-theme-text-secondary">in namespace <span className="font-mono">{constraint.namespace}</span></span>
                        )}
                        {constraint?.minCount != null && <Badge tone="structural" size="sm">min {constraint.minCount}</Badge>}
                        {constraint?.maxCount != null && <Badge tone="structural" size="sm">max {constraint.maxCount}</Badge>}
                      </div>
                      {labelFilters.length > 0 && (
                        <div className="flex flex-wrap items-center gap-1">
                          <span className="text-theme-text-tertiary">Labels:</span>
                          {labelFilters.map((f, fIdx) => (
                            <Badge key={`${f?.key ?? fIdx}`} tone="structural" size="sm">
                              {`${f?.key ?? ''} ${f?.operation === 'Different' ? '!=' : '='} ${f?.value ?? ''}`.trim()}
                            </Badge>
                          ))}
                        </div>
                      )}
                      {fieldFilters.length > 0 && (
                        <div className="flex flex-wrap items-center gap-1">
                          <span className="text-theme-text-tertiary">Fields:</span>
                          {fieldFilters.map((f, fIdx) => (
                            <Badge key={`${f?.field ?? fIdx}`} tone="structural" size="sm">
                              {`${f?.field ?? ''} ${f?.operation ?? '='} ${f?.value ?? ''}`.trim()}
                            </Badge>
                          ))}
                        </div>
                      )}
                      {luaScript && (
                        <CollapsedCodeDisclosure label="Lua script" code={luaScript} />
                      )}
                    </div>
                  )
                })}
              </div>
            )}
          </div>
        )}
      </SveltosCard>

      {(matchedStatuses.length > 0 || clusterInfo.length > 0) && (
        <SveltosCard title="Reported cluster status" icon={Server} fullscreen={expanded}>
          <ul className="space-y-1.5 text-xs">
            {(matchedStatuses.length > 0 ? matchedStatuses : clusterInfo).map((entry, index) => {
              const ref = clusterRefFromObjectRef(entry?.clusterRef ?? entry?.cluster)
              const statusText = typeof entry?.status === 'string' ? entry.status : undefined
              const failure = typeof entry?.failureMessage === 'string' && entry.failureMessage ? entry.failureMessage : undefined
              return (
                <li key={ref ? sveltosClusterKey(ref) : `cluster-${index}`} className="card-inner space-y-1">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    {ref ? (
                      <SveltosTargetLink target={ref} onNavigate={onNavigate} />
                    ) : (
                      <span className="text-theme-text-secondary">Cluster {index + 1}</span>
                    )}
                    {statusText && (
                      <Badge
                        severity={failure || statusText === 'Failed' ? 'error' : statusText === 'Provisioned' ? 'success' : 'neutral'}
                        size="sm"
                      >
                        {statusText}
                      </Badge>
                    )}
                  </div>
                  {failure && <p className="whitespace-pre-wrap break-words text-theme-text-secondary">{failure}</p>}
                </li>
              )
            })}
          </ul>
        </SveltosCard>
      )}
    </SveltosDetailLayout>
  )
}
