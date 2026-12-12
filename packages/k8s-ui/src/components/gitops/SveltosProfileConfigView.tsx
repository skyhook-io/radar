import { useState, type ReactNode } from 'react'
import { clsx } from 'clsx'
import { Layers, Package, SlidersHorizontal, FileCode2 } from 'lucide-react'
import type { ResourceRef } from '../../types/core'
import { Badge } from '../ui/Badge'
import { Collapse, CollapseChevron, useDisclosure } from '../ui/Collapse'
import { LabelSelectorDisplay, Property, PropertyList, ResourceLink } from '../ui/drawer-components'
import { SveltosTargetLink } from '../resources/renderers/SveltosRenderers'
import {
  SVELTOS_CLUSTER_GROUP,
  formatSveltosChartVersion,
  sveltosStopMatchingBehaviorLabel,
  sveltosSyncModeLabel,
  sveltosClusterKey,
  sveltosPauseLabel,
  type SveltosProfileDetail,
} from './sveltos-display'

export type SveltosProfileConfigData = Pick<
  SveltosProfileDetail,
  | 'kind'
  | 'namespace'
  | 'syncMode'
  | 'modeNote'
  | 'pauseState'
  | 'reconciliationLabel'
  | 'maxUpdate'
  | 'tier'
  | 'dependsOn'
  | 'specSummary'
  | 'envelopeTruncated'
>

export interface SveltosProfileConfigViewProps {
  profile: SveltosProfileConfigData
  onOpenResource?: (ref: ResourceRef) => void
  onOpenDependency?: (profileName: string) => void
  /** Called when the raw spec YAML disclosure opens or closes so hosts can lazily fetch raw YAML. */
  onSpecYamlOpenChange?: (open: boolean) => void
  /** Rendered inside the "Raw spec YAML" disclosure when open. */
  renderSpecYaml?: () => ReactNode
}

function shortenedNote(shown: number, total?: number): string {
  return total != null && total > shown
    ? `List shortened (showing ${shown} of ${total})`
    : 'List shortened'
}

export function SveltosProfileConfigView({
  profile,
  onOpenResource,
  onOpenDependency,
  onSpecYamlOpenChange,
  renderSpecYaml,
}: SveltosProfileConfigViewProps) {
  const [rawOpen, setRawOpen] = useState(false)
  const rawDisclosure = useDisclosure(rawOpen)

  const { specSummary, syncMode, modeNote, pauseState, reconciliationLabel, maxUpdate, tier, dependsOn, envelopeTruncated } = profile
  const cut = new Set(envelopeTruncated ?? [])
  const selector = specSummary.clusterSelector
  const matchLabels = selector?.matchLabels?.items ?? []
  const matchExpressions = selector?.matchExpressions?.items ?? []
  const matchLabelsCount = matchLabels.length
  const matchExpressionsCount = matchExpressions.length
  const hasSelector = matchLabelsCount > 0 || matchExpressionsCount > 0
  const selectorShortened =
    cut.has('specSummary.clusterSelector.matchLabels') ||
    cut.has('specSummary.clusterSelector.matchExpressions') ||
    (selector?.matchLabels?.total ?? 0) > matchLabelsCount ||
    (selector?.matchExpressions?.total ?? 0) > matchExpressionsCount

  const clusterRefs = specSummary.clusterRefs?.items ?? []
  const refsShortened = cut.has('specSummary.clusterRefs?.items') || (specSummary.clusterRefs?.total ?? 0) > clusterRefs.length
  const setRefs = specSummary.setRefs?.items ?? []
  const setsShortened = cut.has('specSummary.setRefs?.items') || (specSummary.setRefs?.total ?? 0) > setRefs.length

  const helmCharts = specSummary.helmCharts?.items ?? []
  const helmShortened = cut.has('specSummary.helmCharts?.items') || (specSummary.helmCharts?.total ?? 0) > helmCharts.length
  const policyRefs = specSummary.policyRefs?.items ?? []
  const policyShortened = cut.has('specSummary.policyRefs?.items') || (specSummary.policyRefs?.total ?? 0) > policyRefs.length
  const kustomizeRefs = specSummary.kustomizationRefs?.items ?? []
  const kustomizeShortened = cut.has('specSummary.kustomizationRefs?.items') || (specSummary.kustomizationRefs?.total ?? 0) > kustomizeRefs.length
  const hasPayload = helmCharts.length > 0 || policyRefs.length > 0 || kustomizeRefs.length > 0 || helmShortened || policyShortened || kustomizeShortened

  const deps = dependsOn ?? []
  const depsShortened = cut.has('dependsOn')
  const pauseLabel = sveltosPauseLabel(pauseState, reconciliationLabel)
  const setKind = profile.kind === 'ClusterProfile' ? 'ClusterSet' : 'Set'

  const toggleRaw = () => {
    const next = !rawOpen
    setRawOpen(next)
    onSpecYamlOpenChange?.(next)
  }

  return (
    <div className="space-y-4">
      <div className="grid grid-cols-1 gap-4 lg:grid-cols-2">
        {/* Targeting */}
        <section className="rounded-xl border border-theme-border bg-theme-surface shadow-theme-sm">
          <div className="flex items-center gap-2 border-b border-theme-border-subtle px-4 py-3">
            <Layers className="h-4 w-4 text-theme-text-tertiary" aria-hidden />
            <h2 className="text-sm font-medium text-theme-text-primary">Targeting</h2>
          </div>
          <div className="p-4">
            <PropertyList>
              <Property
                label="Cluster selector"
                value={
                  <div className="space-y-1">
                    {hasSelector || !selectorShortened ? (
                      <LabelSelectorDisplay selector={hasSelector ? {
                        matchLabels: Object.fromEntries(matchLabels.map(({ key, value }) => [key, value])),
                        matchExpressions: matchExpressions.map(({ key, operator, values }) => ({ key, operator, values: values?.items })),
                      } : undefined} emptyText="No label selector specified" />
                    ) : null}
                    {selectorShortened && <p className="text-xs text-theme-text-tertiary">List shortened</p>}
                  </div>
                }
              />
              <Property
                label="Cluster references"
                value={
                  clusterRefs.length > 0 || refsShortened ? (
                    <div className="space-y-1">
                      {clusterRefs.length > 0 && (
                        <div className="flex flex-wrap gap-x-3 gap-y-1">
                          {clusterRefs.map(target => (
                            <SveltosTargetLink key={sveltosClusterKey(target)} target={target} onNavigate={onOpenResource} />
                          ))}
                        </div>
                      )}
                      {refsShortened && (
                        <p className="text-xs text-theme-text-tertiary">{shortenedNote(clusterRefs.length, specSummary.clusterRefs?.total)}</p>
                      )}
                    </div>
                  ) : undefined
                }
              />
              <Property
                label={profile.kind === 'ClusterProfile' ? 'Cluster sets' : 'Sets'}
                value={
                  setRefs.length > 0 || setsShortened ? (
                    <div className="space-y-1">
                      {setRefs.length > 0 && (
                        <div className="flex flex-wrap gap-x-3 gap-y-1">
                          {setRefs.map(setName => (
                            onOpenResource ? (
                              <ResourceLink
                                key={setName}
                                name={setName}
                                namespace={profile.kind === 'Profile' ? profile.namespace : ''}
                                kind={setKind}
                                group={SVELTOS_CLUSTER_GROUP}
                                label={setName}
                                onNavigate={onOpenResource}
                              />
                            ) : (
                              <span key={setName} className="font-mono text-xs">{setName}</span>
                            )
                          ))}
                        </div>
                      )}
                      {setsShortened && (
                        <p className="text-xs text-theme-text-tertiary">{shortenedNote(setRefs.length, specSummary.setRefs?.total)}</p>
                      )}
                    </div>
                  ) : undefined
                }
              />
            </PropertyList>
          </div>
        </section>

        {/* Rollout & reconciliation */}
        <section className="rounded-xl border border-theme-border bg-theme-surface shadow-theme-sm">
          <div className="flex items-center gap-2 border-b border-theme-border-subtle px-4 py-3">
            <SlidersHorizontal className="h-4 w-4 text-theme-text-tertiary" aria-hidden />
            <h2 className="text-sm font-medium text-theme-text-primary">Rollout &amp; reconciliation</h2>
          </div>
          <div className="p-4">
            <PropertyList>
              <Property
                label="Sync mode"
                value={
                  <div className="space-y-0.5">
                    <span>{(sveltosSyncModeLabel(syncMode) ?? 'Unknown')}</span>
                    {modeNote?.text && modeNote.text.toLowerCase() !== (sveltosSyncModeLabel(syncMode) ?? 'Unknown').toLowerCase() && (
                      <p className="text-xs text-theme-text-tertiary">{modeNote.text}</p>
                    )}
                  </div>
                }
              />
              <Property
                label="When a cluster stops matching"
                value={sveltosStopMatchingBehaviorLabel(specSummary.stopMatchingBehavior)}
              />
              <Property label="Max update" value={maxUpdate || undefined} />
              <Property label="Tier" value={tier} />
              <Property
                label="Reconciliation"
                value={pauseLabel ? <Badge severity="neutral">{pauseLabel}</Badge> : 'Active'}
              />
              <Property label="Suspension reason" value={specSummary.suspensionReason || undefined} />
              <Property
                label="Depends on"
                value={
                  deps.length > 0 || depsShortened ? (
                    <div className="space-y-1">
                      {deps.length > 0 && (
                        <div className="flex flex-wrap gap-x-3 gap-y-1">
                          {deps.map(dep => (
                            onOpenDependency ? (
                              <button
                                key={dep}
                                type="button"
                                onClick={() => onOpenDependency(dep)}
                                className="text-accent-text hover:underline"
                              >
                                {dep}
                              </button>
                            ) : (
                              <span key={dep}>{dep}</span>
                            )
                          ))}
                        </div>
                      )}
                      {depsShortened && <p className="text-xs text-theme-text-tertiary">List shortened</p>}
                    </div>
                  ) : undefined
                }
              />
            </PropertyList>
          </div>
        </section>
      </div>

      {/* What it deploys */}
      <section className="rounded-xl border border-theme-border bg-theme-surface shadow-theme-sm">
        <div className="flex items-center gap-2 border-b border-theme-border-subtle px-4 py-3">
          <Package className="h-4 w-4 text-theme-text-tertiary" aria-hidden />
          <h2 className="text-sm font-medium text-theme-text-primary">Deploys</h2>
        </div>
        <div className="space-y-4 p-4">
          {!hasPayload && (
            <p className="text-xs text-theme-text-tertiary">
              No Helm charts, policy references, or Kustomize sources declared in this profile summary.
            </p>
          )}

          {(helmCharts.length > 0 || helmShortened) && (
            <div className="space-y-2">
              <h3 className="text-xs font-medium uppercase tracking-wide text-theme-text-tertiary">
                Helm charts{specSummary.helmCharts?.total ? ` (${specSummary.helmCharts?.total})` : ''}
              </h3>
              {helmCharts.length > 0 && (
                <div className="overflow-x-auto rounded-lg border border-theme-border">
                  <table className="w-full text-left text-xs">
                    <thead className="border-b border-theme-border bg-theme-base text-theme-text-tertiary">
                      <tr>
                        <th className="px-3 py-2 font-medium">Chart</th>
                        <th className="px-3 py-2 font-medium">Version</th>
                        <th className="px-3 py-2 font-medium">Release</th>
                        <th className="px-3 py-2 font-medium">Repository</th>
                        <th className="px-3 py-2 font-medium">Action</th>
                      </tr>
                    </thead>
                    <tbody className="divide-y divide-theme-border-subtle">
                      {helmCharts.map((chart, index) => (
                        <tr key={`${chart.releaseNamespace ?? ''}/${chart.releaseName ?? chart.chartName ?? index}`}>
                          <td className="px-3 py-2 font-mono text-theme-text-primary">
                            {chart.chartName || '—'}
                          </td>
                          <td className={clsx('px-3 py-2 text-theme-text-secondary', chart.chartVersion && !chart.chartVersion.includes('{{') && 'font-mono')}>
                            {formatSveltosChartVersion(chart.chartVersion) || '—'}
                          </td>
                          <td className="px-3 py-2 font-mono text-theme-text-primary">
                            {[chart.releaseNamespace, chart.releaseName].filter(Boolean).join('/') || '—'}
                          </td>
                          <td className="max-w-xs truncate px-3 py-2 text-theme-text-secondary" title={chart.repositoryURL || chart.repositoryName}>
                            {chart.repositoryURL || chart.repositoryName || '—'}
                          </td>
                          <td className="px-3 py-2 text-theme-text-secondary">
                            {chart.helmChartAction || 'Install'}
                          </td>
                        </tr>
                      ))}
                    </tbody>
                  </table>
                </div>
              )}
              {helmShortened && (
                <p className="text-xs text-theme-text-tertiary">
                  {shortenedNote(helmCharts.length, specSummary.helmCharts?.total)}
                </p>
              )}
            </div>
          )}

          {(policyRefs.length > 0 || policyShortened) && (
            <div className="space-y-2">
              <h3 className="text-xs font-medium uppercase tracking-wide text-theme-text-tertiary">
                Policy references{specSummary.policyRefs?.total ? ` (${specSummary.policyRefs?.total})` : ''}
              </h3>
              {policyRefs.length > 0 && (
                <ul className="divide-y divide-theme-border-subtle rounded-lg border border-theme-border bg-theme-base px-3">
                  {policyRefs.map((ref, index) => {
                    const label = [ref.namespace, ref.name].filter(Boolean).join('/')
                    return (
                      <li key={`${ref.kind}/${ref.namespace ?? ''}/${ref.name}/${index}`} className="flex flex-wrap items-center justify-between gap-2 py-2 text-xs">
                        <div className="flex min-w-0 items-center gap-2">
                          <Badge kind={ref.kind} size="sm">{ref.kind}</Badge>
                          {onOpenResource && (ref.kind === 'ConfigMap' || ref.kind === 'Secret') ? (
                            <ResourceLink
                              kind={ref.kind}
                              group=""
                              namespace={ref.namespace || profile.namespace || ''}
                              name={ref.name}
                              label={label}
                              onNavigate={onOpenResource}
                            />
                          ) : (
                            <span className="font-mono text-theme-text-primary">{label}</span>
                          )}
                        </div>
                        {ref.deploymentType && (
                          <Badge tone="note" size="sm">{ref.deploymentType}</Badge>
                        )}
                      </li>
                    )
                  })}
                </ul>
              )}
              {policyShortened && (
                <p className="text-xs text-theme-text-tertiary">
                  {shortenedNote(policyRefs.length, specSummary.policyRefs?.total)}
                </p>
              )}
            </div>
          )}

          {(kustomizeRefs.length > 0 || kustomizeShortened) && (
            <div className="space-y-2">
              <h3 className="text-xs font-medium uppercase tracking-wide text-theme-text-tertiary">
                Kustomize sources{specSummary.kustomizationRefs?.total ? ` (${specSummary.kustomizationRefs?.total})` : ''}
              </h3>
              {kustomizeRefs.length > 0 && (
                <ul className="divide-y divide-theme-border-subtle rounded-lg border border-theme-border bg-theme-base px-3">
                  {kustomizeRefs.map((ref, index) => {
                    const label = [ref.namespace, ref.name].filter(Boolean).join('/')
                    return (
                      <li key={`${ref.kind}/${ref.namespace ?? ''}/${ref.name}/${index}`} className="flex flex-wrap items-center justify-between gap-2 py-2 text-xs">
                        <div className="flex min-w-0 items-center gap-2">
                          <Badge kind={ref.kind} size="sm">{ref.kind}</Badge>
                          <span className="font-mono text-theme-text-primary">{label}</span>
                        </div>
                        {ref.path && (
                          <span className="font-mono text-theme-text-tertiary">{ref.path}</span>
                        )}
                      </li>
                    )
                  })}
                </ul>
              )}
              {kustomizeShortened && (
                <p className="text-xs text-theme-text-tertiary">
                  {shortenedNote(kustomizeRefs.length, specSummary.kustomizationRefs?.total)}
                </p>
              )}
            </div>
          )}
        </div>
      </section>

      {/* Raw spec YAML disclosure */}
      {renderSpecYaml && (
        <section className="rounded-xl border border-theme-border bg-theme-surface shadow-theme-sm">
          <button
            type="button"
            {...rawDisclosure.buttonProps}
            onClick={toggleRaw}
            className="flex w-full items-center gap-2 px-4 py-3 text-left text-sm font-medium text-theme-text-primary hover:bg-theme-hover/50"
          >
            <CollapseChevron open={rawOpen} className="h-4 w-4 text-theme-text-tertiary" />
            <FileCode2 className="h-4 w-4 text-theme-text-tertiary" aria-hidden />
            <span>Raw spec YAML</span>
          </button>
          <Collapse open={rawOpen} id={rawDisclosure.panelId} unmountOnExit>
            <div className="border-t border-theme-border-subtle p-4">
              {renderSpecYaml()}
            </div>
          </Collapse>
        </section>
      )}
    </div>
  )
}
