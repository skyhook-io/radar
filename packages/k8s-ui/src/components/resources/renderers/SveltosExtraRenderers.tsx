import { useState, type ReactNode } from 'react'
import { Boxes, Code2, ExternalLink, FileDiff, Filter, Layers, Server, Tag } from 'lucide-react'
import type { ResourceRef } from '../../../types/core'
import { SEVERITY_BADGE } from '../../../utils/badge-colors'
import { apiVersionToGroup } from '../../../utils/navigation'
import { pluralize } from '../../../utils/pluralize'
import {
  SVELTOS_CAPI_GROUP,
  SVELTOS_CLUSTER_GROUP,
  SVELTOS_CONFIG_GROUP,
  resolveSveltosDetailPath,
  sveltosClusterKey,
  type SveltosClusterRef,
  type SveltosConfigurationDrawerFacts,
  type SveltosDrawerDetailTarget,
  type SveltosReportDrawerFacts,
} from '../../gitops/sveltos-display'
import {
  SveltosAppliedList,
  SveltosEmptyAppliedProfilesLine,
  SveltosPlanEntryRow,
  planStructureReasonCopy,
} from '../../gitops/SveltosTargetEvidence'
import { Badge } from '../../ui/Badge'
import { Collapse, CollapseChevron, useDisclosure } from '../../ui/Collapse'
import { KeyValueBadgeList, LabelSelectorDisplay, Property, PropertyList, ResourceLink } from '../../ui/drawer-components'
import { SveltosTargetLink } from './SveltosRenderers'
import { SveltosActionButton, SveltosCard, SveltosDetailLayout, SveltosTile, SveltosTileGrid } from './SveltosRendererLayout'

type Navigate = (ref: ResourceRef) => void

const K8S_VERSION_COMPARISON: Record<string, string> = {
  Equal: '=',
  NotEqual: '≠',
  GreaterThan: '>',
  LessThan: '<',
  GreaterThanOrEqualTo: '≥',
  LessThanOrEqualTo: '≤',
}

function clusterRefFromObjectRef(ref: any, fallbackNamespace?: string): SveltosClusterRef | undefined {
  if (!ref || typeof ref !== 'object' || !ref.name) return undefined
  const kind = typeof ref.kind === 'string' && ref.kind ? ref.kind : 'SveltosCluster'
  const group = apiVersionToGroup(ref.apiVersion) || (kind === 'Cluster' ? SVELTOS_CAPI_GROUP : SVELTOS_CLUSTER_GROUP)
  const namespace = typeof ref.namespace === 'string' && ref.namespace ? ref.namespace : (fallbackNamespace ?? '')
  return { group, kind, namespace, name: String(ref.name) }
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

export function SveltosClusterConfigurationRenderer({
  data,
  facts,
  expanded,
  sidebar,
  extraFooter,
  onNavigate,
  onNavigateGitOpsPath,
  onOpenSveltosDetail,
  headerHasGitOpsLink,
}: {
  data?: any
  facts?: SveltosConfigurationDrawerFacts
  expanded?: boolean
  sidebar?: ReactNode
  extraFooter?: ReactNode
  onNavigate?: Navigate
  onNavigateGitOpsPath?: (path: string) => void
  onOpenSveltosDetail?: (target: SveltosDrawerDetailTarget) => void
  headerHasGitOpsLink?: boolean
}) {
  if (!facts) {
    return (
      <SveltosDetailLayout fullscreen={expanded} sidebar={sidebar} extraFooter={extraFooter}>
        <SveltosCard title="Applied inventory" icon={Boxes} fullscreen={expanded}>
          <p className="text-xs text-theme-text-tertiary">Sveltos configuration facts are not available for this read.</p>
        </SveltosCard>
      </SveltosDetailLayout>
    )
  }

  const clusterRef = facts.target
  const hasStatus = Boolean(facts.hasStatus)
  const groups = facts.groups ?? []
  const populatedGroups = groups.filter(g => (g.resources?.length ?? 0) > 0 || (g.charts?.length ?? 0) > 0)
  const emptyGroups = groups.filter(g => (g.resources?.length ?? 0) === 0 && (g.charts?.length ?? 0) === 0)
  const totalResources = facts.resourcesTotal ?? groups.reduce((acc, g) => acc + (g.resourcesTotal ?? g.resources?.length ?? 0), 0)
  const totalCharts = facts.chartsTotal ?? groups.reduce((acc, g) => acc + (g.chartsTotal ?? g.charts?.length ?? 0), 0)
  const totalGroups = facts.groupsTotal ?? groups.length

  const fallbackTarget: SveltosClusterRef = clusterRef ?? {
    group: SVELTOS_CLUSTER_GROUP,
    kind: 'SveltosCluster',
    namespace: data?.metadata?.namespace ?? '',
    name: data?.metadata?.name ?? '',
  }

  const openDetail = facts.detailTarget && !headerHasGitOpsLink
    ? onOpenSveltosDetail
      ? () => onOpenSveltosDetail(facts.detailTarget!)
      : onNavigateGitOpsPath
        ? () => onNavigateGitOpsPath(resolveSveltosDetailPath(facts.detailTarget!))
        : undefined
    : undefined

  const actions = openDetail ? (
    <div className="flex flex-wrap items-center gap-2">
      <SveltosActionButton variant="primary" onClick={openDetail}>
        <ExternalLink className="h-3.5 w-3.5" />
        {facts.detailLabel || 'Open in GitOps'}
      </SveltosActionButton>
    </div>
  ) : undefined

  const glance = (
    <SveltosTileGrid fullscreen={expanded} columns={2}>
      <SveltosTile
        fullscreen={expanded}
        label="Cluster"
        value={
          clusterRef ? (
            <SveltosTargetLink target={clusterRef} onNavigate={onNavigate} />
          ) : (
            <span className="text-theme-text-secondary">Not reported</span>
          )
        }
        subtitle={clusterRef?.kind}
      />
      <SveltosTile
        fullscreen={expanded}
        label="Applied"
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
        subtitle={hasStatus ? `From ${pluralize(totalGroups, 'profile')}` : undefined}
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
              const resources = group.resources ?? []
              const charts = group.charts ?? []
              const resCount = group.resourcesTotal ?? resources.length
              const chartCount = group.chartsTotal ?? charts.length
              const countSummary = [
                chartCount > 0 && pluralize(chartCount, 'Helm release'),
                resCount > 0 && pluralize(resCount, 'object'),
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
                    resources={resources}
                    charts={charts}
                    target={fallbackTarget}
                  />
                </div>
              )
            })}
            {emptyGroups.length > 0 && (
              <SveltosEmptyAppliedProfilesLine
                key={data?.metadata?.uid || `${fallbackTarget.namespace}/${fallbackTarget.name}`}
                profiles={emptyGroups}
                label={`${pluralize(emptyGroups.length, 'profile')} recorded nothing on this cluster:`}
                renderProfile={group => (
                  <ResourceLink
                    name={group.name}
                    namespace={group.namespace}
                    kind={group.kind}
                    group={SVELTOS_CONFIG_GROUP}
                    label={[group.namespace, group.name].filter(Boolean).join('/')}
                    onNavigate={onNavigate}
                  />
                )}
              />
            )}
            {facts.truncated && (
              <p className="text-xs text-theme-text-tertiary">Applied inventory was shortened to fit the response size limit.</p>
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

export function SveltosClusterReportRenderer({
  facts,
  expanded,
  sidebar,
  extraFooter,
  onNavigate,
  onNavigateGitOpsPath,
  onOpenSveltosDetail,
  headerHasGitOpsLink,
}: {
  data?: any
  facts?: SveltosReportDrawerFacts
  expanded?: boolean
  sidebar?: ReactNode
  extraFooter?: ReactNode
  onNavigate?: Navigate
  onNavigateGitOpsPath?: (path: string) => void
  onOpenSveltosDetail?: (target: SveltosDrawerDetailTarget) => void
  headerHasGitOpsLink?: boolean
}) {
  if (!facts) {
    return (
      <SveltosDetailLayout fullscreen={expanded} sidebar={sidebar} extraFooter={extraFooter}>
        <SveltosCard title="Reported changes" icon={FileDiff} fullscreen={expanded}>
          <p className="text-xs text-theme-text-tertiary">Sveltos report facts are not available for this read.</p>
        </SveltosCard>
      </SveltosDetailLayout>
    )
  }

  const clusterRef = facts.target
  const owner = facts.ownerProfile
  const plan = facts.plan
  const entries = plan?.entries ?? []
  const excludedNoAction = plan?.entriesExcludedNoAction ?? 0
  const structureOnly = plan?.detail === 'structure'
  const actionSummary = plan?.summary || (entries.length === 0 ? 'Not reported yet' : undefined)

  const openDetail = facts.detailTarget && !headerHasGitOpsLink
    ? onOpenSveltosDetail
      ? () => onOpenSveltosDetail(facts.detailTarget!)
      : onNavigateGitOpsPath
        ? () => onNavigateGitOpsPath(resolveSveltosDetailPath(facts.detailTarget!))
        : undefined
    : undefined

  const actions = openDetail ? (
    <div className="flex flex-wrap items-center gap-2">
      <SveltosActionButton variant="primary" onClick={openDetail}>
        <FileDiff className="h-3.5 w-3.5" />
        {facts.detailLabel || 'Open in GitOps'}
      </SveltosActionButton>
    </div>
  ) : undefined

  const glance = (
    <SveltosTileGrid fullscreen={expanded} columns={2}>
      <SveltosTile
        fullscreen={expanded}
        label="Cluster"
        value={
          clusterRef ? (
            <SveltosTargetLink target={clusterRef} onNavigate={onNavigate} />
          ) : (
            <span className="text-theme-text-secondary">Not reported</span>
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
              kind={owner.kind || 'ClusterProfile'}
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
    </SveltosTileGrid>
  )

  const reportHeaderRight = (actionSummary || structureOnly) ? (
    <div className="flex items-center gap-2">
      {actionSummary && (
        <span className="text-xs text-theme-text-tertiary">{actionSummary}</span>
      )}
      {structureOnly && <Badge tone="note" size="sm">Structure only</Badge>}
    </div>
  ) : undefined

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
        headerRight={reportHeaderRight}
      >
        {structureOnly && (
          <p className="mb-2 text-xs text-theme-text-secondary">
            {planStructureReasonCopy(plan?.structureReason)}
          </p>
        )}
        {(plan?.actionCounts?.other ?? 0) > 0 && (
          <p className="mb-2 text-xs text-theme-text-secondary">
            Plan may be partial: Sveltos reported an unrecognized action.
          </p>
        )}
        {entries.length === 0 ? (
          <p className="text-xs text-theme-text-tertiary">
            {excludedNoAction > 0
              ? `No changes reported (${pluralize(excludedNoAction, 'unchanged entry', 'unchanged entries')} omitted).`
              : 'No dry-run entries recorded yet.'}
          </p>
        ) : (
          <div className="space-y-2">
            <ul className="space-y-2">
              {entries.map((entry, index) => (
                <SveltosPlanEntryRow
                  key={`${entry.source}/${entry.action}/${entry.ref.kind}/${entry.ref.namespace ?? ''}/${entry.ref.name}/${index}`}
                  entry={entry}
                  showSource
                  className="card-inner text-xs"
                />
              ))}
            </ul>
            {excludedNoAction > 0 && (
              <p className="text-xs text-theme-text-tertiary">
                {pluralize(excludedNoAction, 'unchanged entry', 'unchanged entries')} omitted.
              </p>
            )}
            {plan?.truncated && (
              <p className="text-xs text-theme-text-tertiary">Plan entries were shortened to fit the response size limit.</p>
            )}
          </div>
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
        subtitle={maxReplicas != null ? `Max ${maxReplicas}` : 'No limit'}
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
                  <li key={sveltosClusterKey(ref)} className="card-inner inline-flex items-baseline gap-1.5 py-1 px-2 text-xs">
                    <SveltosTargetLink target={ref} onNavigate={onNavigate} />
                    <span className="text-theme-text-tertiary">{ref.kind}</span>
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
                  <li key={sveltosClusterKey(ref)} className="card-inner inline-flex items-baseline gap-1.5 py-1 px-2 text-xs">
                    <SveltosTargetLink target={ref} onNavigate={onNavigate} />
                    <span className="text-theme-text-tertiary">{ref.kind}</span>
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

  const totalRules = k8sConstraints.length + resourceSelectors.length
  const glance = (
    <SveltosTileGrid fullscreen={expanded} columns={2}>
      <SveltosTile
        fullscreen={expanded}
        label="Labels assigned"
        value={String(Object.keys(labelsMap).length)}
      />
      <SveltosTile
        fullscreen={expanded}
        label="Match rules"
        value={totalRules === 0 ? 'None' : String(totalRules)}
        subtitle={
          totalRules === 0
            ? undefined
            : `${pluralize(k8sConstraints.length, 'version rule')} · ${pluralize(resourceSelectors.length, 'resource rule')}`
        }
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
