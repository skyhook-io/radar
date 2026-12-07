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
  type SveltosPlanEntry,
  type SveltosReportDrawerFacts,
} from '../../gitops/sveltos-display'
import { SveltosAppliedList, SveltosPlanEntryRow } from '../../gitops/SveltosTargetEvidence'
import { Badge } from '../../ui/Badge'
import { Collapse, CollapseChevron, useDisclosure } from '../../ui/Collapse'
import { KeyValueBadgeList, LabelSelectorDisplay, Property, PropertyList, ResourceLink } from '../../ui/drawer-components'
import { SveltosTargetLink } from './SveltosRenderers'
import { SveltosActionButton, SveltosCard, SveltosDetailLayout, SveltosTile, SveltosTileGrid } from './SveltosRendererLayout'

type Navigate = (ref: ResourceRef) => void

const SECRET_DIFF_WITHHELD = 'Radar withheld this diff: it holds the contents of a Secret.'
const VALUES_DIFF_WITHHELD = 'Radar withheld this values diff: rendered Helm values can include data read from Secrets.'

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

function hasLabelSelectorCriteria(selector: any): boolean {
  if (!selector || typeof selector !== 'object' || Array.isArray(selector)) return false
  if ('matchLabels' in selector || 'matchExpressions' in selector) {
    const hasLabels =
      selector.matchLabels != null &&
      typeof selector.matchLabels === 'object' &&
      Object.keys(selector.matchLabels).length > 0
    const hasExprs = Array.isArray(selector.matchExpressions) && selector.matchExpressions.length > 0
    return hasLabels || hasExprs
  }
  return Object.keys(selector).length > 0
}

function extractEvaluateCEL(raw: unknown): Array<{ name?: string; code: string }> {
  if (typeof raw === 'string') {
    return raw.trim() ? [{ code: raw }] : []
  }
  if (!Array.isArray(raw)) return []
  const out: Array<{ name?: string; code: string }> = []
  for (const item of raw) {
    if (typeof item === 'string') {
      if (item.trim()) out.push({ code: item })
      continue
    }
    if (!item || typeof item !== 'object') continue
    const obj = item as Record<string, unknown>
    const code =
      typeof obj.rule === 'string' && obj.rule.trim()
        ? obj.rule
        : typeof obj.expression === 'string' && obj.expression.trim()
          ? obj.expression
          : ''
    if (!code) continue
    const name = typeof obj.name === 'string' && obj.name.trim() ? obj.name.trim() : undefined
    out.push({ name, code })
  }
  return out
}

function EmptyProfilesLine({
  groups,
  onNavigate,
}: {
  groups: AppliedProfileGroup[]
  onNavigate?: Navigate
}) {
  const [expanded, setExpanded] = useState(false)
  const { panelId, buttonProps } = useDisclosure(expanded)
  const previewGroups = groups.slice(0, EMPTY_PROFILES_PREVIEW_LIMIT)
  const overflowGroups = groups.slice(EMPTY_PROFILES_PREVIEW_LIMIT)

  const renderLink = (group: AppliedProfileGroup) => (
    <ResourceLink
      name={group.name}
      namespace={group.namespace}
      kind={group.kind}
      group={SVELTOS_CONFIG_GROUP}
      label={[group.namespace, group.name].filter(Boolean).join('/')}
      onNavigate={onNavigate}
    />
  )

  return (
    <div className="space-y-1 text-xs text-theme-text-tertiary">
      <p>
        {pluralize(groups.length, 'profile')} recorded nothing on this cluster:{' '}
        {previewGroups.map((group, index) => (
          <Fragment key={`${group.kind}/${group.namespace ?? ''}/${group.name}`}>
            {index > 0 && ', '}
            {renderLink(group)}
          </Fragment>
        ))}
        {overflowGroups.length > 0 && (
          <>
            {' '}
            <button
              type="button"
              {...buttonProps}
              onClick={() => setExpanded(v => !v)}
              className="font-medium text-accent-text hover:underline"
            >
              {expanded ? 'Show fewer' : `+${overflowGroups.length} more`}
            </button>
          </>
        )}
      </p>
      {overflowGroups.length > 0 && (
        <Collapse open={expanded} id={panelId} mountLazily>
          <p>
            {overflowGroups.map((group, index) => (
              <Fragment key={`${group.kind}/${group.namespace ?? ''}/${group.name}`}>
                {index > 0 && ', '}
                {renderLink(group)}
              </Fragment>
            ))}
          </p>
        </Collapse>
      )}
    </div>
  )
}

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
              <EmptyProfilesLine
                key={data?.metadata?.uid || `${clusterNs}/${data?.metadata?.name ?? ''}`}
                groups={emptyGroups}
                onNavigate={onNavigate}
              />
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

function classifyReportMessage(
  message: string | undefined,
  isCoreSecret: boolean,
  isRelease: boolean,
): Pick<SveltosPlanEntry, 'diff' | 'note' | 'withheld'> {
  if (!message) return {}
  if (message === SECRET_DIFF_WITHHELD) return { withheld: 'secret' }
  if (message === VALUES_DIFF_WITHHELD) return { withheld: 'values' }
  if (message.trimStart().startsWith('--- ')) {
    if (isCoreSecret) return { withheld: 'secret' }
    if (isRelease) return { withheld: 'values' }
    return { diff: message }
  }
  return { note: message }
}

function extractClusterReportEntries(data: any): SveltosPlanEntry[] {
  const status = data?.status
  if (!status || typeof status !== 'object') return []
  const out: SveltosPlanEntry[] = []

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
        group,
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

function summarizeReportActions(entries: readonly SveltosPlanEntry[]): string {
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
  facts,
  expanded,
  sidebar,
  extraFooter,
  onNavigate,
  onNavigateGitOpsPath,
}: {
  data: any
  facts?: SveltosReportDrawerFacts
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
  const structureOnly = facts?.detail === 'structure'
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
      <SveltosCard
        title="Reported changes"
        icon={FileDiff}
        fullscreen={expanded}
        headerRight={structureOnly ? <Badge tone="note" size="sm">Structure only</Badge> : undefined}
      >
        {structureOnly && (
          <p className="mb-2 text-xs text-theme-text-secondary">
            Diffs need access to ClusterReports.
          </p>
        )}
        {entries.length === 0 ? (
          <p className="text-xs text-theme-text-tertiary">No dry-run entries recorded yet.</p>
        ) : (
          <ul className="space-y-2">
            {entries.map((entry, index) => (
              <SveltosPlanEntryRow
                key={`${entry.source}/${entry.action}/${entry.kind}/${entry.namespace ?? ''}/${entry.name}/${index}`}
                entry={entry}
                showSource
                className="card-inner text-xs"
              />
            ))}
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

interface ClassifierClusterRow {
  key: string
  ref?: SveltosClusterRef
  matched: boolean
  status?: string
  failureMessage?: string
  managedLabels: string[]
  unManagedLabels: { key: string; failureMessage?: string }[]
}

function mergeClassifierClusterStatuses(matchedStatuses: any[], clusterInfo: any[]): ClassifierClusterRow[] {
  const byKey = new Map<string, ClassifierClusterRow>()
  const rows: ClassifierClusterRow[] = []

  const getOrCreate = (ref: SveltosClusterRef | undefined, fallbackKey: string): ClassifierClusterRow => {
    const key = ref ? sveltosClusterKey(ref) : fallbackKey
    const existing = byKey.get(key)
    if (existing) return existing
    const created: ClassifierClusterRow = {
      key,
      ref,
      matched: false,
      managedLabels: [],
      unManagedLabels: [],
    }
    byKey.set(key, created)
    rows.push(created)
    return created
  }

  for (let i = 0; i < clusterInfo.length; i++) {
    const info = clusterInfo[i]
    if (!info || typeof info !== 'object') continue
    const ref = clusterRefFromObjectRef(info.cluster ?? info.clusterRef)
    const row = getOrCreate(ref, `info-${i}`)
    if (typeof info.status === 'string' && info.status) row.status = info.status
    if (typeof info.failureMessage === 'string' && info.failureMessage) row.failureMessage = info.failureMessage
  }

  for (let i = 0; i < matchedStatuses.length; i++) {
    const entry = matchedStatuses[i]
    if (!entry || typeof entry !== 'object') continue
    const ref = clusterRefFromObjectRef(entry.clusterRef ?? entry.cluster)
    const row = getOrCreate(ref, `match-${i}`)
    row.matched = true
    if (Array.isArray(entry.managedLabels)) {
      for (const label of entry.managedLabels) {
        if (typeof label === 'string' && label && !row.managedLabels.includes(label)) {
          row.managedLabels.push(label)
        }
      }
    }
    if (Array.isArray(entry.unManagedLabels)) {
      for (const item of entry.unManagedLabels) {
        if (item && typeof item === 'object' && typeof item.key === 'string' && item.key) {
          row.unManagedLabels.push({
            key: item.key,
            failureMessage: typeof item.failureMessage === 'string' && item.failureMessage ? item.failureMessage : undefined,
          })
        }
      }
    }
    if (!row.status && typeof entry.status === 'string' && entry.status) row.status = entry.status
    if (!row.failureMessage && typeof entry.failureMessage === 'string' && entry.failureMessage) {
      row.failureMessage = entry.failureMessage
    }
  }

  // Surface failed clusters first so failures from clusterInfo are never buried.
  rows.sort((a, b) => {
    const aFailed = Boolean(a.failureMessage || a.status === 'Failed' || a.unManagedLabels.length > 0)
    const bFailed = Boolean(b.failureMessage || b.status === 'Failed' || b.unManagedLabels.length > 0)
    if (aFailed !== bFailed) return aFailed ? -1 : 1
    return 0
  })
  return rows
}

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
  const deployedConstraint =
    spec.deployedResourceConstraint && typeof spec.deployedResourceConstraint === 'object'
      ? spec.deployedResourceConstraint
      : undefined
  const resourceSelectors: any[] = Array.isArray(deployedConstraint?.resourceSelectors)
    ? deployedConstraint.resourceSelectors
    : []
  const aggregatedLua =
    typeof deployedConstraint?.aggregatedClassification === 'string'
      ? deployedConstraint.aggregatedClassification
      : ''
  const matchedStatuses: any[] = Array.isArray(status.machingClusterStatuses) ? status.machingClusterStatuses : []
  const clusterInfo: any[] = Array.isArray(status.clusterInfo) ? status.clusterInfo : []
  const clusterRows = mergeClassifierClusterStatuses(matchedStatuses, clusterInfo)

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
        value={String(resourceSelectors.length)}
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
        {k8sConstraints.length === 0 && resourceSelectors.length === 0 && !aggregatedLua ? (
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

            {(resourceSelectors.length > 0 || aggregatedLua) && (
              <div className="space-y-2">
                <div className="flex flex-wrap items-center gap-1.5">
                  <h4 className="text-xs font-medium text-theme-text-secondary">Resource constraints</h4>
                  {deployedConstraint?.minMatches != null && (
                    <Badge tone="structural" size="sm">min {deployedConstraint.minMatches}</Badge>
                  )}
                  {deployedConstraint?.maxMatches != null && (
                    <Badge tone="structural" size="sm">max {deployedConstraint.maxMatches}</Badge>
                  )}
                </div>
                {resourceSelectors.map((selector, index) => {
                  const groupVersion = [selector?.group, selector?.version].filter(Boolean).join('/')
                  const labelFilters: any[] = Array.isArray(selector?.labelFilters) ? selector.labelFilters : []
                  const fieldFilters: any[] = Array.isArray(selector?.fieldFilters) ? selector.fieldFilters : []
                  const evaluateLua = typeof selector?.evaluate === 'string' ? selector.evaluate : ''
                  const evaluateCEL = extractEvaluateCEL(selector?.evaluateCEL)
                  return (
                    <div key={`${selector?.kind ?? 'rule'}-${index}`} className="card-inner space-y-1.5 text-xs">
                      <div className="flex flex-wrap items-center gap-1.5">
                        {selector?.kind && <Badge kind={selector.kind} size="sm">{selector.kind}</Badge>}
                        {groupVersion && <span className="font-mono text-theme-text-tertiary">{groupVersion}</span>}
                        {selector?.namespace && (
                          <span className="text-theme-text-secondary">
                            in namespace <span className="font-mono">{selector.namespace}</span>
                          </span>
                        )}
                        {selector?.name && (
                          <span className="text-theme-text-secondary">
                            named <span className="font-mono">{selector.name}</span>
                          </span>
                        )}
                      </div>
                      {hasLabelSelectorCriteria(selector?.selector) && (
                        <div className="flex flex-wrap items-center gap-1">
                          <span className="text-theme-text-tertiary">Selector:</span>
                          <LabelSelectorDisplay selector={selector.selector} inline />
                        </div>
                      )}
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
                      {evaluateLua && (
                        <CollapsedCodeDisclosure label="Lua script" code={evaluateLua} />
                      )}
                      {evaluateCEL.map((cel, celIdx) => (
                        <CollapsedCodeDisclosure
                          key={`${cel.name ?? 'cel'}-${celIdx}`}
                          label={cel.name ? `CEL: ${cel.name}` : 'CEL expression'}
                          code={cel.code}
                        />
                      ))}
                    </div>
                  )
                })}
                {aggregatedLua && (
                  <div className="card-inner text-xs">
                    <CollapsedCodeDisclosure label="Aggregated classification Lua" code={aggregatedLua} />
                  </div>
                )}
              </div>
            )}
          </div>
        )}
      </SveltosCard>

      {clusterRows.length > 0 && (
        <SveltosCard title="Reported cluster status" icon={Server} fullscreen={expanded}>
          <ul className="space-y-1.5 text-xs">
            {clusterRows.map((row, index) => (
              <li key={row.key} className="card-inner space-y-1">
                <div className="flex flex-wrap items-center justify-between gap-2">
                  {row.ref ? (
                    <SveltosTargetLink target={row.ref} onNavigate={onNavigate} />
                  ) : (
                    <span className="text-theme-text-secondary">Cluster {index + 1}</span>
                  )}
                  <div className="flex flex-wrap items-center gap-1.5">
                    {row.matched && (
                      <Badge severity="info" size="sm">Matched</Badge>
                    )}
                    {row.status && (
                      <Badge
                        severity={row.failureMessage || row.status === 'Failed' ? 'error' : row.status === 'Provisioned' ? 'success' : 'neutral'}
                        size="sm"
                      >
                        {row.status}
                      </Badge>
                    )}
                  </div>
                </div>
                {row.failureMessage && (
                  <p className="whitespace-pre-wrap break-words text-theme-text-secondary">{row.failureMessage}</p>
                )}
                {row.unManagedLabels.length > 0 && (
                  <div className="space-y-0.5 text-theme-text-secondary">
                    {row.unManagedLabels.map((item, uIdx) => (
                      <p key={`${item.key}-${uIdx}`} className="whitespace-pre-wrap break-words">
                        Label <span className="font-mono">{item.key}</span> not managed{item.failureMessage ? `: ${item.failureMessage}` : ''}
                      </p>
                    ))}
                  </div>
                )}
              </li>
            ))}
          </ul>
        </SveltosCard>
      )}
    </SveltosDetailLayout>
  )
}
