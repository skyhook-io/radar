import { useEffect, useLayoutEffect, useMemo, useRef, useState, type ComponentType, type ReactNode } from 'react'
import { Activity, Check, Copy, GitBranch, Terminal } from 'lucide-react'
import { clsx } from 'clsx'
import {
  Collapse,
  Disclosure,
  useDebouncedValue,
  CollapseChevron,
  EmptyState,
  ExternalLinksSection,
  FetchResult,
  StatusDot,
  mapHealthToTone,
  podDotClass,
  podStatusClass,
  podStatusLabel,
  workloadPodDetail,
  WorkflowShutdownBadge,
} from '@skyhook-io/k8s-ui'
import { copyText } from '@skyhook-io/k8s-ui/utils/clipboard'
import { buildWorkflowExecutionModel, flattenWorkflowExecution, type WorkflowExecutionActivity, type WorkflowExecutionModel, type WorkflowExecutionNode, type WorkflowExecutionRow, type WorkflowTemplateReference } from '@skyhook-io/k8s-ui/utils/workflow-execution'
import { formatJobBackoffLimit, formatJobIndexes, JOB_SUCCESS_RULES_NOTE } from '@skyhook-io/k8s-ui/utils/job-policy'
import { midTruncate } from '@skyhook-io/k8s-ui/utils/format'
import { isJobSetV1Alpha2 } from '@skyhook-io/k8s-ui/components/resources/resource-utils-jobset-lws'
import { JobSetRenderer } from '@skyhook-io/k8s-ui/components/resources/renderers/JobSetRenderer'
import { useResource, useWorkloadPods, useWorkloadRuns, useJobSetResources, type WorkloadRun } from '../../api/client'
import type { ResourceNavigationTarget } from '../../utils/navigation'
import { JobSetMemberComparison } from './JobSetMemberComparison'
import type { WorkloadPodInfo } from '../../types'
import { getScaledJobStatus } from '../resources/resource-utils-keda'
import { Tooltip } from '../ui/Tooltip'
import { ImageFilesystemModal } from '../resources/ImageFilesystemModal'
import { useIsAuthEnabled } from '../../contexts/CapabilitiesContext'
import { WorkflowRunStopAction } from './WorkflowRunStopAction'
import { executionDefinitionDiffers, executionDefinitionSummary, type ExecutionDefinitionSummary, type ExecutionUnitSummary } from './execution-definition'
import { batchRunHasContainerOutcome, batchRunNextStep, isFailedRunPhase, type BatchRunNextStep } from './batch-run-actions'
import { JobSetAdmission } from './JobSetAdmission'
import { runStateLabel } from './runState'

const EMPTY_RUNS: WorkloadRun[] = []
const SCHEDULED_KINDS = new Set(['CronJob', 'CronWorkflow', 'WorkflowTemplate', 'ClusterWorkflowTemplate', 'ScaledJob', 'JobSet'])
const RUN_KIND_LABEL: Record<string, string> = {
  jobs: 'Job',
  workflows: 'Workflow',
}

export function workloadRunKey(run: Pick<WorkloadRun, 'kind' | 'namespace' | 'name'>): string {
  return `${run.kind}/${run.namespace}/${run.name}`
}

export function selectedRunMissing(runs: WorkloadRun[], key: string): boolean {
  return Boolean(key) && !runs.some((run) => workloadRunKey(run) === key)
}

function isTemplateKind(kind: string): boolean {
  return kind === 'WorkflowTemplate' || kind === 'ClusterWorkflowTemplate'
}

function configurationTitle(kind: string): string {
  if (kind === 'CronJob') return 'Schedule & job definition'
  if (kind === 'CronWorkflow') return 'Schedule & workflow definition'
  if (kind === 'ScaledJob') return 'Trigger & job definition'
  if (isTemplateKind(kind)) return 'Current definition'
  if (kind === 'Job') return 'Job definition'
  if (kind === 'JobSet') return 'JobSet details'
  return 'Workflow definition'
}

export function workflowDefinitionTarget(kind: string, resource: any): { kind: string; namespace: string; name: string; group: string } | null {
  if (kind !== 'CronWorkflow') return null
  const ref = resource?.spec?.workflowSpec?.workflowTemplateRef
  if (!ref?.name) return null
  return {
    kind: ref.clusterScope ? 'clusterworkflowtemplates' : 'workflowtemplates',
    namespace: ref.clusterScope ? '' : resource?.metadata?.namespace || '',
    name: ref.name,
    group: 'argoproj.io',
  }
}

export function effectiveDefinitionResource(kind: string, resource: any, referencedDefinition: any): any {
  if (kind !== 'CronWorkflow' || !referencedDefinition) return resource
  const base = referencedDefinition.spec ?? {}
  const overlay = resource?.spec?.workflowSpec ?? {}
  return {
    ...resource,
    spec: {
      ...resource.spec,
      workflowSpec: {
        ...base,
        ...overlay,
        templates: overlay.templates ?? base.templates,
        arguments: mergeWorkflowArguments(base.arguments, overlay.arguments),
      },
    },
  }
}

function mergeWorkflowArguments(base: any, overlay: any): any {
  const parameters = new Map<string, any>()
  for (const parameter of base?.parameters ?? []) {
    if (parameter?.name) parameters.set(parameter.name, parameter)
  }
  for (const parameter of overlay?.parameters ?? []) {
    if (!parameter?.name) continue
    const merged = { ...parameters.get(parameter.name), ...parameter }
    if (Object.prototype.hasOwnProperty.call(parameter, 'value')) delete merged.valueFrom
    else if (Object.prototype.hasOwnProperty.call(parameter, 'valueFrom')) delete merged.value
    parameters.set(parameter.name, merged)
  }
  return { ...base, ...overlay, parameters: [...parameters.values()] }
}

interface BatchExecutionProps {
  leadContent?: ReactNode
  kind: string
  apiKind: string
  namespace: string
  name: string
  resource: any
  selectedRunKey?: string
  canViewLogs?: boolean
  onSelectRun?: (runKey: string) => void
  onSwitchToLogs?: () => void
  onSwitchToTimeline?: () => void
  onNavigateToResource?: (resource: ResourceNavigationTarget) => void
  /** The view's namespace selection; narrows a cluster-scoped template's runs. */
  viewNamespaces?: string[]
}

export function BatchExecutionFullscreen(props: BatchExecutionProps) {
  const { resource, namespace, name, onNavigateToResource } = props
  return (
    <div className="@container/batch-fs h-full min-h-0">
      {resource.apiVersion === 'batch/v1' && resource.kind === 'Job' ? (
        <JobSetAdmission resource={resource} namespace={namespace} name={name} onNavigate={onNavigateToResource}>
          {(admissionContent, kueueManaged) => <BatchExecutionContent {...props} admissionContent={admissionContent} kueueManaged={kueueManaged} />}
        </JobSetAdmission>
      ) : (
        <BatchExecutionContent {...props} />
      )}
    </div>
  )
}

function BatchExecutionContent({ leadContent, kind, apiKind, namespace, name, resource, selectedRunKey = '', canViewLogs = false, onSelectRun, onSwitchToLogs, onSwitchToTimeline, onNavigateToResource, viewNamespaces, admissionContent, kueueManaged = false }: BatchExecutionProps & { admissionContent?: ReactNode; kueueManaged?: boolean }) {
  const scheduled = SCHEDULED_KINDS.has(kind)
  const clusterScoped = kind === 'ClusterWorkflowTemplate'
  const jobSetRoot = isJobSetV1Alpha2(resource)
  const [runFilter, setRunFilter] = useState<'all' | 'active' | 'failed'>('all')
  const [runSearch, setRunSearch] = useState('')
  const debouncedSearch = useDebouncedValue(runSearch, 250, value => value === '')
  const [roleFilter, setRoleFilter] = useState('')
  const memberOptions = { role: roleFilter, search: debouncedSearch, state: runFilter, selected: selectedRunKey }
  const runsQuery = useWorkloadRuns(apiKind, namespace, name, true, { refetchActive: true, clusterScoped, namespaces: viewNamespaces, ownerUID: kind === 'CronJob' ? resource.metadata?.uid : undefined, ...(jobSetRoot ? memberOptions : {}) })
  const resourcesQuery = useJobSetResources(namespace, name, jobSetRoot ? resource.metadata?.uid : undefined, memberOptions)
  const memberCollection = runsQuery.data?.collection === 'members'
  const memberShell = memberCollection || (!runsQuery.data && jobSetRoot)
  const runs = runsQuery.data?.runs ?? EMPTY_RUNS
  const selectedRunFromResponse = runsQuery.data?.selected
  const resolvedRuns = useMemo(
    () => selectedRunFromResponse && !runs.some(run => workloadRunKey(run) === workloadRunKey(selectedRunFromResponse))
      ? [...runs, selectedRunFromResponse]
      : runs,
    [runs, selectedRunFromResponse],
  )
  const defaultRun = useMemo(() => memberCollection ? runs[0] : pickDefaultRun(runs), [memberCollection, runs])
  const previousSelection = useRef(selectedRunKey)
  const selectedDetail = useRef<HTMLElement>(null)
  const scrollToSelection = useRef(false)
  const selectMember = (key: string) => {
    if (key === selectedRunKey && selectedDetail.current) { selectedDetail.current.scrollIntoView({ behavior: 'smooth', block: 'start' }); return }
    scrollToSelection.current = true
    onSelectRun?.(key)
  }
  const referencedDefinitionTarget = workflowDefinitionTarget(kind, resource)
  const referencedDefinitionQuery = useResource<any>(
    referencedDefinitionTarget?.kind ?? '',
    referencedDefinitionTarget?.namespace ?? '',
    referencedDefinitionTarget?.name ?? '',
    referencedDefinitionTarget?.group,
    { enabled: Boolean(referencedDefinitionTarget) },
  )
  const definitionResource = useMemo(
    () => effectiveDefinitionResource(kind, resource, referencedDefinitionQuery.data),
    [kind, resource, referencedDefinitionQuery.data],
  )

  const selectionMissing = memberCollection && selectedRunMissing(resolvedRuns, selectedRunKey)

  useEffect(() => {
    if (!runsQuery.data || runsQuery.isPlaceholderData || selectionMissing) return
    if (resolvedRuns.length === 0) {
      if (selectedRunKey) onSelectRun?.('')
      return
    }
    if (!resolvedRuns.some((run) => workloadRunKey(run) === selectedRunKey)) {
      onSelectRun?.(workloadRunKey(defaultRun ?? runs[0]))
    }
  }, [runsQuery.data, runsQuery.isPlaceholderData, runs, resolvedRuns, selectedRunKey, defaultRun, onSelectRun, selectionMissing])

  const selectedRun = selectionMissing ? undefined : resolvedRuns.find((run) => workloadRunKey(run) === selectedRunKey) ?? defaultRun
  const selectedRunHeldByKueue = kueueManaged && selectedRun?.kind === 'jobs' && selectedRun.namespace === namespace && selectedRun.name === name && selectedRun.phase === 'Suspended'
  useEffect(() => {
    if (!selectedRun) return
    const selectionChanged = previousSelection.current !== selectedRunKey
    previousSelection.current = selectedRunKey
    if (selectionChanged && roleFilter && selectedRun?.jobset?.replicatedJob !== roleFilter) setRoleFilter('')
  }, [selectedRunKey, roleFilter, selectedRun])
  const shownMemberCounts = useMemo(() => {
    const counts = new Map<string, number>()
    for (const run of runs) {
      if (run.jobset?.replicatedJob) counts.set(run.jobset.replicatedJob, (counts.get(run.jobset.replicatedJob) ?? 0) + 1)
    }
    return counts
  }, [runs])
  const selectRole = (role: string) => {
    setRoleFilter(role)
    setRunFilter('all')
    setRunSearch('')
    onSelectRun?.('')
  }

  const shouldResolveLivePods = Boolean(
    selectedRun && (
      memberCollection ||
      (canViewLogs && isFailedRunPhase(selectedRun.phase) && batchRunHasContainerOutcome(selectedRun))
    ),
  )
  const selectedRunPodsQuery = useWorkloadPods(
    shouldResolveLivePods ? selectedRun?.kind ?? '' : '',
    selectedRun?.namespace ?? '',
    selectedRun?.name ?? '',
    {
      limit: memberCollection ? 20 : 1,
      refetchInterval: memberCollection && (selectedRun?.active || selectedRun?.phase === 'Scheduling blocked') ? 5000 : false,
    },
  )
  useEffect(() => {
    if (scrollToSelection.current && selectedRun && selectedDetail.current) {
      selectedDetail.current.scrollIntoView({ behavior: 'smooth', block: 'start' })
      scrollToSelection.current = false
    }
  }, [selectedRun, selectedRunKey])
  const hasLivePods = shouldResolveLivePods && selectedRunPodsQuery.isLoading
    ? undefined
    : Boolean(selectedRunPodsQuery.data?.pods.length)
  const nextStep = selectedRun
    ? memberCollection
      ? canViewLogs && hasLivePods ? 'logs' : null
      : batchRunNextStep(selectedRun, canViewLogs, hasLivePods)
    : null
  const visibleRuns = useMemo(() => memberCollection ? runs : runs.filter((run) => {
    if (runFilter === 'active' && !run.active && run.phase !== 'Scheduling blocked') return false
    if (runFilter === 'failed' && run.phase !== 'Failed' && run.phase !== 'Error') return false
    return !runSearch || run.name.toLowerCase().includes(runSearch.toLowerCase())
  }), [runs, runFilter, runSearch, memberCollection])
  const phaseCounts = countPhases(runs)
  const retentionCopy = memberCollection ? null : retentionHistoryCopy(kind, resource, phaseCounts)
  const fetchTarget = selectedRun && scheduled ? resourceTargetForRun(selectedRun) : null
  const selectedResourceQuery = useResource<any>(
    fetchTarget?.kind ?? '',
    fetchTarget?.namespace ?? '',
    fetchTarget?.name ?? '',
    fetchTarget?.group,
    { enabled: Boolean(fetchTarget), refetchInterval: selectedRun?.active || selectedRun?.phase === 'Scheduling blocked' ? 5000 : false },
  )
  const selectedResource = scheduled ? selectedResourceQuery.data : resource
  // A scheduled parent's selected run is a child Workflow with no action bar
  // of its own here; a standalone Workflow already has Stop in its bar.
  // An older Radar's run rows carry no group; the Workflow object's own
  // apiVersion still decides, in WorkflowStopAction.
  const selectedRunStoppable = scheduled && selectedRun?.kind === 'workflows' && (!selectedRun.group || selectedRun.group === 'argoproj.io')
  // Only the selected run's own, currently readable object: never the previous
  // selection's, nor a last copy kept after a failed refetch.
  const selectedWorkflow = selectedRunStoppable && !selectedResourceQuery.error &&
    selectedResource?.metadata?.name === selectedRun.name && selectedResource?.metadata?.namespace === selectedRun.namespace
    ? selectedResource
    : undefined
  const workflowExecution = useMemo(
    () => selectedResource && selectedRun?.kind === 'workflows' ? buildWorkflowExecutionModel(selectedResource) : null,
    [selectedResource, selectedRun?.kind],
  )
  const runsErrorMessage = runsQuery.error instanceof Error
    ? runsQuery.error.message
    : memberShell
      ? 'Radar could not load this JobSet’s child Jobs.'
      : 'Radar could not load retained runs.'

  if (runsQuery.isLoading && !jobSetRoot) {
    return (
      <div className="flex h-full min-h-0 flex-col overflow-auto">
        <div className="shrink-0 space-y-4 p-4 empty:hidden">
          {leadContent && <div>{leadContent}</div>}
          <ExternalLinksSection data={resource} variant="card" />
        </div>
        <FetchResult loading className="min-h-40 flex-1" />
      </div>
    )
  }

  if (runsQuery.error && !jobSetRoot) {
    return (
      <div className="h-full space-y-4 overflow-auto p-4">
        {leadContent && <div className="space-y-4">{leadContent}</div>}
        <EmptyState
          tone="neutral"
          variant="card"
          headline="Run history unavailable"
          body={runsErrorMessage}
        />
        <ExternalLinksSection data={resource} variant="card" />
      </div>
    )
  }

  return (
    <div className="flex h-full min-h-0 flex-col overflow-auto bg-theme-base @[860px]/batch-fs:flex-row @[860px]/batch-fs:overflow-hidden">
      {scheduled && !memberShell && (
        <aside className="flex max-h-72 w-full shrink-0 flex-col overflow-y-auto border-b border-theme-border bg-theme-surface @[860px]/batch-fs:max-h-none @[860px]/batch-fs:w-72 @[860px]/batch-fs:overflow-hidden @[860px]/batch-fs:border-b-0 @[860px]/batch-fs:border-r">
          <div className="border-b border-theme-border px-3 py-3">
            <div className="flex items-center justify-between gap-2">
              <div>
                <div className="text-xs font-medium uppercase tracking-wide text-theme-text-tertiary">
                  {isTemplateKind(kind) ? 'Workflows using this definition' : 'Run history'}
                </div>
                <div className="mt-1 text-sm font-semibold text-theme-text-primary">
                  {pluralizeRuns(runs.length)}
                </div>
              </div>
            </div>
            <div className="mt-2 flex flex-wrap gap-1 text-[10px] text-theme-text-tertiary">
              {phaseCounts.running > 0 && <span className="rounded bg-theme-hover px-1.5 py-0.5">{phaseCounts.running} running</span>}
              {phaseCounts.blocked > 0 && <span className="rounded bg-theme-hover px-1.5 py-0.5">{phaseCounts.blocked} blocked</span>}
              {phaseCounts.failed > 0 && <span className="rounded bg-theme-hover px-1.5 py-0.5">{phaseCounts.failed} failed</span>}
              {phaseCounts.succeeded > 0 && <span className="rounded bg-theme-hover px-1.5 py-0.5">{phaseCounts.succeeded} succeeded</span>}
            </div>
            <p className="mt-2 text-[10px] leading-4 text-theme-text-tertiary">
              Retained Kubernetes objects, not all-time history.
            </p>
            {retentionCopy && <p className="mt-1 text-[10px] leading-4 text-theme-text-secondary">{retentionCopy}</p>}
            {(runs.length > 8 || phaseCounts.failed > 0) && (
              <div className="mt-3 space-y-2">
                <div className="flex gap-1">
                  {(['all', 'active', 'failed'] as const).map((filter) => (
                    <button key={filter} type="button" onClick={() => setRunFilter(filter)} className={clsx('rounded px-2 py-1 text-[10px] font-medium capitalize', runFilter === filter ? 'selection' : 'text-theme-text-tertiary hover:bg-theme-hover')}>{filter}</button>
                  ))}
                </div>
                {runs.length > 20 && <input value={runSearch} onChange={(event) => setRunSearch(event.target.value)} placeholder="Filter run names" className="w-full rounded-md border border-theme-border bg-theme-elevated px-2 py-1.5 text-xs text-theme-text-primary placeholder:text-theme-text-tertiary" />}
              </div>
            )}
          </div>

          <div className="p-2 @[860px]/batch-fs:min-h-0 @[860px]/batch-fs:flex-1 @[860px]/batch-fs:overflow-y-auto">
            {runs.length === 0 ? (
              <div className="p-2">
                <EmptyState
                  tone="neutral"
                  variant="card"
                  headline={emptyRunsCopy(kind, resource).headline}
                  body={emptyRunsCopy(kind, resource).body}
                />
              </div>
            ) : visibleRuns.length === 0 ? (
              <EmptyState
                tone="filtered"
                variant="card"
                headline="No runs match these filters"
                body="Change the status filter or run-name search."
              />
            ) : (
              <div className="space-y-1">
                {visibleRuns.map((run) => (
                  <RunRailButton
                    key={workloadRunKey(run)}
                    run={run}
                    showNamespace={clusterScoped}
                    selected={Boolean(selectedRun && workloadRunKey(selectedRun) === workloadRunKey(run))}
                    onClick={() => onSelectRun?.(workloadRunKey(run))}
                  />
                ))}
              </div>
            )}
          </div>
        </aside>
      )}

      <main className="@container/batch-main min-w-0 shrink-0 @[860px]/batch-fs:flex-1 @[860px]/batch-fs:overflow-auto">
        <div className="space-y-4 p-4">
          {leadContent && <div className="space-y-4">{leadContent}</div>}
          {jobSetRoot && (
            <section className="rounded-lg border border-theme-border bg-theme-surface p-4" aria-label="JobSet overview">
              <JobSetRenderer data={resource} mode="overview" shownMemberCounts={shownMemberCounts} onSelectRole={memberCollection ? selectRole : undefined} />
            </section>
          )}
          {admissionContent}
          {jobSetRoot && <JobSetAdmission resource={resource} namespace={namespace} name={name} onNavigate={onNavigateToResource} />}
          {memberShell && <JobSetMemberComparison
            runs={runs} total={runsQuery.data?.total ?? 0} filteredTotal={runsQuery.data?.filteredTotal ?? runs.length}
            truncated={runsQuery.data?.truncated ?? false} loading={runsQuery.isLoading} error={runsQuery.error}
            role={roleFilter} onRoleChange={setRoleFilter} roles={resource.spec?.replicatedJobs?.map((role: { name: string }) => role.name) ?? []}
            search={runSearch} onSearchChange={setRunSearch} state={runFilter} onStateChange={setRunFilter}
            selected={selectedRunKey} onSelect={selectMember}
            resources={resourcesQuery.data?.uid === resource.metadata?.uid ? resourcesQuery.data : undefined}
            resourceError={resourcesQuery.error} resourcesLoading={resourcesQuery.isLoading} durationFor={formatRunDuration}
          />}
          {scheduled && selectedResourceQuery.error && (
            <EmptyState
              tone="neutral"
              variant="card"
              headline={memberCollection ? 'Selected Job unavailable' : 'Selected run unavailable'}
              body={
                selectedResourceQuery.error instanceof Error
                  ? selectedResourceQuery.error.message
                  : memberCollection
                    ? 'Radar could not load this child Job.'
                    : 'Radar could not load this retained run.'
              }
            />
          )}
          <div className={clsx('grid grid-cols-1 items-start gap-4', jobSetRoot ? '@[960px]/batch-main:grid-cols-[minmax(0,1.7fr)_minmax(320px,0.9fr)]' : '@[860px]/batch-main:grid-cols-[minmax(0,1.7fr)_minmax(320px,0.9fr)]')}>
            <section className="min-w-0 space-y-4">
              {memberShell && runsQuery.isLoading ? (
                <FetchResult loading className="min-h-40 rounded-lg border border-theme-border bg-theme-surface" />
              ) : memberShell && runsQuery.error ? (
                <EmptyState tone="neutral" variant="card" headline="Member Jobs unavailable" body={runsErrorMessage} />
              ) : selectedRun ? (
                <section ref={selectedDetail} className="scroll-mt-4 rounded-lg border border-theme-border bg-theme-surface">
                  <div className="flex items-start justify-between gap-3 border-b border-theme-border px-4 py-3">
                    <div className="min-w-0">
                      <div className="flex items-center gap-2">
                        <StatusDot tone={mapHealthToTone(phaseHealth(selectedRun.phase))} />
                        <div className="min-w-0">
                          <div className="text-[10px] font-medium uppercase tracking-wide text-theme-text-tertiary">{memberCollection ? 'Selected Job' : 'Selected run'}</div>
                          {onNavigateToResource ? (
                            <button type="button" className="block max-w-full truncate text-base font-semibold text-accent-text hover:underline" onClick={() => onNavigateToResource(resourceTargetForRun(selectedRun))}>{selectedRun.name}</button>
                          ) : <h3 className="truncate text-base font-semibold text-theme-text-primary">{selectedRun.name}</h3>}
                        </div>
                      </div>
                      <div className="mt-1 flex flex-wrap gap-x-3 gap-y-1 text-xs text-theme-text-tertiary">
                        <span>{RUN_KIND_LABEL[selectedRun.kind] ?? selectedRun.kind}</span>
                        {selectedRun.startedAt && <span>started {formatTimeAgo(selectedRun.startedAt)}</span>}
                        {selectedRun.trigger === 'manual' && <span>manual trigger</span>}
                        {selectedRun.trigger === 'event' && <span>event triggered</span>}
                        {selectedRun.scheduledAt && <span>scheduled {formatTimeAgo(selectedRun.scheduledAt)}</span>}
                        {selectedResourceQuery.isFetching && <span>refreshing</span>}
                      </div>
                    </div>
                    <div className="flex shrink-0 items-center gap-2">
                      {/* Stays mounted across selections so a request in flight keeps its dialog. */}
                      {selectedRunStoppable && (
                        <WorkflowRunStopAction workflow={selectedWorkflow} namespace={selectedRun.namespace} name={selectedRun.name} />
                      )}
                      {selectedWorkflow && <WorkflowShutdownBadge data={selectedWorkflow} />}
                      <span className={clsx('badge', selectedRunHeldByKueue ? 'status-neutral' : phaseBadgeClass(selectedRun.phase))}>{selectedRunHeldByKueue ? `Held by Kueue until admitted${selectedRun.deleting ? ' · deleting' : ''}` : runStateLabel(selectedRun)}</span>
                    </div>
                  </div>
                  {memberCollection && <div className="flex flex-wrap items-center gap-3 border-b border-theme-border px-4 py-2 text-xs">
                    {!runs.some(run => workloadRunKey(run) === selectedRunKey) && <span className="text-theme-text-secondary">Selected Job is outside the current filter or shown window.</span>}
                    {onNavigateToResource && <><button type="button" className="text-accent-text hover:underline" onClick={() => onNavigateToResource(resourceTargetForRun(selectedRun))}>Open Job</button><button type="button" className="text-accent-text hover:underline" onClick={() => onNavigateToResource({ ...resourceTargetForRun(selectedRun), tab: 'metrics' })}>Job metrics</button></>}
                    {canViewLogs && <button type="button" className="text-accent-text hover:underline" onClick={onSwitchToLogs}>Job logs</button>}
                  </div>}
                  <RunDetailList run={selectedRun} resource={selectedResource} workflowExecution={workflowExecution} scheduledParent={scheduled} memberCollection={memberCollection} />
                  <RunContext run={selectedRun} resource={selectedResource} definitionResource={definitionResource} workflowExecution={workflowExecution} currentWorkload={{ kind, namespace, name }} onNavigateToResource={onNavigateToResource} />
                  {(selectedRun.message || isFailedRunPhase(selectedRun.phase)) && (
                    <RunMessageDetails
                      run={selectedRun}
                      nextStep={nextStep}
                      onNextStep={nextStep === 'logs' ? onSwitchToLogs : nextStep === 'timeline' ? onSwitchToTimeline : undefined}
                    />
                  )}
                </section>
              ) : (
                <EmptyState
                  tone="neutral"
                  variant="card"
                  headline={selectionMissing ? 'Selected Job is currently unavailable' : memberCollection ? 'No selected Job' : 'No selected run'}
                  body={
                    selectionMissing
                      ? 'This Job is not currently retained. It may have been removed or be waiting for recreation. Your selection is preserved if it reappears; choose another shown Job to switch.'
                      : memberCollection
                      ? 'This JobSet has no readable child Jobs to inspect.'
                      : `There are no retained ${runKindPluralForSchedule(kind)} to inspect.`
                  }
                />
              )}

              {memberCollection && selectedRun && (
                <JobSetMemberPods
                  pods={selectedRunPodsQuery.data?.pods ?? []}
                  total={selectedRunPodsQuery.data?.total ?? 0}
                  truncated={selectedRunPodsQuery.data?.truncated ?? false}
                  loading={selectedRunPodsQuery.isLoading}
                  error={selectedRunPodsQuery.error}
                  namespace={selectedRun.namespace}
                  onNavigateToResource={onNavigateToResource}
                />
              )}

              {memberCollection && selectedRun && (
                <RunActivityPanel run={selectedRun} resource={selectedResource} workflowExecution={workflowExecution} />
              )}

              {selectedRun?.kind === 'workflows' && (
                <RunExecutionPanel run={selectedRun} workflowExecution={workflowExecution} loading={selectedResourceQuery.isLoading} onNavigateToResource={onNavigateToResource} />
              )}
            </section>

            <section className="min-w-0 space-y-4">
              <section className="rounded-lg border border-theme-border bg-theme-surface">
                <div className="border-b border-theme-border px-4 py-3">
                  <h3 className="text-sm font-semibold text-theme-text-primary">{configurationTitle(kind)}</h3>
                </div>
                <div className="space-y-3 p-4">
                  {jobSetRoot ? (
                    <JobSetRenderer data={resource} mode="configuration" />
                  ) : (
                    <SourceFacts
                      source={sourceFacts(kind, definitionResource, runs, kueueManaged)}
                      namespace={selectedRun?.namespace || namespace}
                      definitionLoading={Boolean(referencedDefinitionTarget) && referencedDefinitionQuery.isLoading}
                      definitionError={referencedDefinitionTarget ? referencedDefinitionQuery.error : undefined}
                    />
                  )}
                </div>
              </section>

              <ExternalLinksSection data={resource} variant="card" />

              {selectedRun && !memberCollection && (
                <RunActivityPanel run={selectedRun} resource={selectedResource} workflowExecution={workflowExecution} />
              )}
            </section>
          </div>
        </div>
      </main>
    </div>
  )
}

export function pickDefaultRun(runs: WorkloadRun[]): WorkloadRun | undefined {
  return [...runs].sort(compareRuns)[0]
}

function pickLatestRun(runs: WorkloadRun[]): WorkloadRun | undefined {
  return [...runs].sort((a, b) => {
    const timeDiff = runTime(b) - runTime(a)
    if (timeDiff !== 0) return timeDiff
    return compareRuns(a, b)
  })[0]
}

function compareRuns(a: WorkloadRun, b: WorkloadRun): number {
  if (a.active !== b.active) return a.active ? -1 : 1
  const timeDiff = runTime(b) - runTime(a)
  if (timeDiff !== 0) return timeDiff
  const phaseDiff = phaseRank(a.phase) - phaseRank(b.phase)
  if (phaseDiff !== 0) return phaseDiff
  return a.name.localeCompare(b.name)
}

function phaseRank(phase: string): number {
  switch (phase) {
    case 'Failed':
    case 'Error':
      return 0
    case 'Running':
    case 'Pending':
      return 1
    case 'Succeeded':
      return 2
    default:
      return 3
  }
}

function runTime(run: WorkloadRun): number {
  let out = 0
  for (const value of [run.startedAt, run.scheduledAt, run.finishedAt]) {
    if (!value) continue
    const t = Date.parse(value)
    if (!Number.isNaN(t) && t > out) out = t
  }
  return out
}

function jobPhase(job: any): string {
  if (!job) return 'Pending'
  const conditions = job.status?.conditions ?? []
  if (conditions.some((c: any) => c.type === 'Complete' && c.status === 'True')) return 'Succeeded'
  if (conditions.some((c: any) => c.type === 'Failed' && c.status === 'True')) return 'Failed'
  if (job.spec?.suspend === true || (job.spec?.suspend == null && conditions.some((c: any) => c.type === 'Suspended' && c.status === 'True'))) return 'Suspended'
  const finalizing = Boolean(job.metadata?.deletionTimestamp) || conditions.some((c: any) => (c.type === 'FailureTarget' || c.type === 'SuccessCriteriaMet') && c.status === 'True')
  if (!finalizing && conditions.some((c: any) => c.type === 'SchedulingBlocked' && c.status === 'True')) return 'Scheduling blocked'
  if ((job.status?.active ?? 0) > 0) return 'Running'
  return 'Pending'
}

function scaledJobState(resource: any): string {
  return getScaledJobStatus(resource).text
}

function scaledJobTone(resource: any): 'info' | 'warning' | 'success' | 'error' {
  switch (getScaledJobStatus(resource).level) {
    case 'healthy':
      return 'success'
    case 'unhealthy':
    case 'alert':
      return 'error'
    case 'degraded':
      return 'warning'
    default:
      return 'info'
  }
}

function sourceFacts(kind: string, resource: any, runs: WorkloadRun[], kueueManaged = false) {
  const spec = resource?.spec ?? {}
  const status = resource?.status ?? {}
  const latest = pickLatestRun(runs)
  const definition = executionDefinitionSummary(kind, resource)
  if (kind === 'CronJob') {
    return {
      state: spec.suspend ? 'Suspended' : (status.active?.length ?? 0) > 0 ? 'Active' : 'Enabled',
      stateTone: spec.suspend ? 'warning' : 'info',
      schedule: spec.schedule,
      concurrency: spec.concurrencyPolicy || 'Allow',
      progress: latest?.progress,
      duration: latest ? formatRunDuration(latest) : '',
      work: `${status.active?.length ?? 0} active`,
      facts: [
        ['Last schedule', status.lastScheduleTime ? formatTimeAgo(status.lastScheduleTime) : 'Never'],
        ['Last success', status.lastSuccessfulTime ? formatTimeAgo(status.lastSuccessfulTime) : 'Never'],
        ['Time zone', spec.timeZone ?? 'Controller local time (zone not reported)'],
        ['Starting deadline', spec.startingDeadlineSeconds != null ? `${spec.startingDeadlineSeconds}s` : 'None'],
      ],
      definition,
    }
  }
  if (kind === 'CronWorkflow') {
    const schedules = Array.isArray(spec.schedules) ? spec.schedules.join(', ') : spec.schedule
    const template = spec.workflowSpec?.workflowTemplateRef?.name || spec.workflowSpec?.entrypoint
    return {
      state: spec.suspend ? 'Suspended' : (status.active?.length ?? 0) > 0 ? 'Active' : 'Scheduled',
      stateTone: spec.suspend ? 'warning' : 'info',
      schedule: schedules,
      concurrency: spec.concurrencyPolicy || 'Allow',
      progress: latest?.progress,
      duration: latest ? formatRunDuration(latest) : '',
      work: `${runs.filter((run) => run.active).length} active`,
      facts: [
        ['Timezone', spec.timezone || 'Cluster default'],
        ['Template', template || '-'],
        ['Starting deadline', spec.startingDeadlineSeconds ? `${spec.startingDeadlineSeconds}s` : 'None'],
      ],
      parameters: workflowDefinitionParameters(kind, resource),
      definition,
    }
  }
  if (kind === 'WorkflowTemplate') {
    return {
      state: 'Definition',
      stateTone: 'info',
      progress: latest?.progress,
      duration: latest ? formatRunDuration(latest) : '',
      work: `${runs.filter((run) => run.active).length} active`,
      facts: [],
      parameters: workflowDefinitionParameters(kind, resource),
      definition,
    }
  }
  if (kind === 'ClusterWorkflowTemplate') {
    return {
      state: 'Definition',
      stateTone: 'info',
      progress: latest?.progress,
      duration: latest ? formatRunDuration(latest) : '',
      work: `${runs.filter((run) => run.active).length} active`,
      facts: [['Scope', 'Cluster']],
      parameters: workflowDefinitionParameters(kind, resource),
      definition,
    }
  }
  if (kind === 'ScaledJob') {
    const active = runs.filter((run) => run.active).length
    const triggers = Array.isArray(spec.triggers) ? spec.triggers : []
    return {
      state: scaledJobState(resource),
      stateTone: scaledJobTone(resource),
      progress: latest?.progress,
      duration: latest ? formatRunDuration(latest) : '',
      work: `${active} active`,
      facts: [
        ['Triggers', triggers.length ? triggers.map((trigger: any) => trigger.type || 'trigger').join(', ') : '-'],
        ['Polling interval', spec.pollingInterval != null ? `${spec.pollingInterval}s` : 'Default'],
        ['Replica range', `${spec.minReplicaCount ?? 0} min / ${spec.maxReplicaCount ?? '-'} max`],
      ],
      definition,
    }
  }
  if (kind === 'Job') {
    const phase = jobPhase(resource)
    const heldByKueue = kueueManaged && phase === 'Suspended'
    return {
      state: heldByKueue ? 'Held by Kueue until admitted' : phase,
      stateTone: heldByKueue ? 'info' : phaseTone(phase),
      progress: latest?.progress,
      duration: latest ? formatRunDuration(latest) : '',
      work: latest ? workCount(latest) : '',
      facts: [],
      definition,
    }
  }
  return {
    state: status.phase || 'Pending',
    stateTone: phaseTone(status.phase || 'Pending'),
    progress: status.progress,
    duration: latest ? formatRunDuration(latest) : '',
    work: latest ? workCount(latest) : '',
    facts: [
      ['Template', spec.workflowTemplateRef?.name || '-'],
      ['Priority', spec.priority != null ? String(spec.priority) : '-'],
    ],
    definition,
  }
}

function SourceFacts({ source, namespace, definitionLoading = false, definitionError }: { source: ReturnType<typeof sourceFacts>; namespace: string; definitionLoading?: boolean; definitionError?: unknown }) {
  const parameters = 'parameters' in source ? source.parameters : undefined
  return (
    <>
      <div className="grid grid-cols-2 gap-2">
        {source.state !== 'Definition' && <FactTile label="State" value={source.state} tone={source.stateTone} wrap />}
        {source.schedule && <FactTile label="Schedule" value={source.schedule} mono />}
        {source.concurrency && <FactTile label="Concurrency" value={source.concurrency} />}
      </div>
      {definitionLoading ? (
        <div className="border-t border-theme-border pt-3"><FetchResult loading /></div>
      ) : definitionError ? (
        <EmptyState tone="neutral" variant="card" headline="Referenced definition unavailable" body={definitionError instanceof Error ? definitionError.message : 'Radar could not load the referenced workflow definition.'} />
      ) : source.definition ? (
        <ExecutionDefinitionDetails summary={source.definition} namespace={namespace} />
      ) : null}
      <div className="space-y-2">
        {source.facts.map(([label, value]) => (
          <div key={label} className="flex items-start justify-between gap-3 text-sm">
            <span className="text-theme-text-tertiary">{label}</span>
            <span className="min-w-0 truncate text-right text-theme-text-primary">{value}</span>
          </div>
        ))}
      </div>
      {parameters && parameters.length > 0 && (
        <ParameterSection title="Inputs" parameters={parameters} showDescription />
      )}
    </>
  )
}

function ExecutionDefinitionDetails({ summary, namespace, compact = false, showSettings = !compact }: { summary: ExecutionDefinitionSummary; namespace: string; compact?: boolean; showSettings?: boolean }) {
  const visibleUnits = summary.units.slice(0, compact ? 1 : 3)
  return (
    <div className={clsx(!compact && 'border-t border-theme-border pt-3')}>
      {!compact && <div className="mb-2 text-xs font-medium uppercase tracking-wide text-theme-text-tertiary">What it runs</div>}
      <div className="space-y-2">
        <DefinitionFact label="Execution" value={summary.shape} />
        {visibleUnits.map((unit) => <ExecutionUnitDetails key={`${unit.type}/${unit.name}`} unit={unit} namespace={namespace} pullSecrets={summary.imagePullSecrets} compact={compact} />)}
        {summary.units.length > visibleUnits.length && <div className="text-right text-xs text-theme-text-tertiary">+{summary.units.length - visibleUnits.length} more executable {summary.units.length - visibleUnits.length === 1 ? 'template' : 'templates'}</div>}
        {summary.externalTemplates.length > 0 && <DefinitionFact label="Uses" value={summary.externalTemplates.join(', ')} mono />}
        {showSettings && (
          <>
            <DefinitionFact label="Retries" value={summary.retry} />
            {summary.maxFailedIndexes && <DefinitionFact label="Max failed indexes" value={summary.maxFailedIndexes} />}
            {summary.podFailureRules && <DefinitionRules label="Pod failure rules" rules={summary.podFailureRules} note={summary.podFailureNote} />}
            {summary.successRules && <DefinitionRules label="Success rules" rules={summary.successRules} note={JOB_SUCCESS_RULES_NOTE} />}
            {summary.deadline && <DefinitionFact label="Deadline" value={summary.deadline} />}
            {summary.parallelism && <DefinitionFact label="Parallelism" value={summary.parallelism} />}
            <DefinitionFact label="Service account" value={summary.serviceAccount} mono />
            {summary.configMaps.length > 0 && <DefinitionFact label="ConfigMaps" value={summary.configMaps.join(', ')} mono />}
            {summary.secrets.length > 0 && <DefinitionFact label="Secrets" value={summary.secrets.join(', ')} mono />}
            {summary.ttlAfterFinished && <DefinitionFact label="TTL after finish" value={summary.ttlAfterFinished} />}
          </>
        )}
      </div>
    </div>
  )
}

function ExecutionUnitDetails({ unit, namespace, pullSecrets, compact }: { unit: ExecutionUnitSummary; namespace: string; pullSecrets: string[]; compact: boolean }) {
  const [browseImage, setBrowseImage] = useState(false)
  const authEnabled = useIsAuthEnabled()
  // With auth on, images are browsed through a Pod; a template has none.
  const canBrowseImage = !authEnabled
  return (
    <>
      <div className={clsx(!compact && 'rounded-md bg-theme-elevated/40 px-3 py-2')}>
        {!compact && <div className="mb-1 flex items-center justify-between gap-3"><span className="truncate text-xs font-medium text-theme-text-primary">{unit.name}</span><span className="text-[10px] uppercase tracking-wide text-theme-text-tertiary">{unit.type}</span></div>}
        <div className="space-y-1">
          {unit.image && <DefinitionFact label="Image" value={unit.image} mono onClick={canBrowseImage ? () => setBrowseImage(true) : undefined} tooltip={canBrowseImage ? 'Browse image filesystem from registry' : IMAGE_BROWSE_VIA_POD} hint={!canBrowseImage} />}
          {unit.command && <CommandFact key={unit.command} command={unit.command} />}
          {!compact && unit.requests && <DefinitionFact label="Requests" value={unit.requests} />}
          {!compact && unit.limits && <DefinitionFact label="Limits" value={unit.limits} />}
        </div>
      </div>
      {unit.image && canBrowseImage && (
        <ImageFilesystemModal
          open={browseImage}
          onClose={() => setBrowseImage(false)}
          image={unit.image}
          namespace={namespace}
          podName=""
          pullSecrets={pullSecrets}
        />
      )}
    </>
  )
}

const IMAGE_BROWSE_VIA_POD = "With sign-in on, browse an image's files from one of its Pods."

// A command (command plus args, often a whole `sh -c` script) can be far wider and
// taller than the card. It gets its own full-width line, keeps the script's line
// breaks, clamps to a few lines with an explicit toggle when it overflows, and
// copies whole; a hover tooltip can't hold or copy a script.
export function CommandFact({ command }: { command: string }) {
  const ref = useRef<HTMLElement>(null)
  const [expanded, setExpanded] = useState(false)
  const [overflows, setOverflows] = useState(false)
  const [copied, setCopied] = useState(false)

  useLayoutEffect(() => {
    const el = ref.current
    if (!el || expanded) return
    const measure = () => setOverflows(el.scrollHeight > el.clientHeight + 1)
    measure()
    if (typeof ResizeObserver === 'undefined') return
    const observer = new ResizeObserver(measure)
    observer.observe(el)
    return () => observer.disconnect()
  }, [expanded])

  useEffect(() => {
    if (!copied) return
    const timer = setTimeout(() => setCopied(false), 1500)
    return () => clearTimeout(timer)
  }, [copied])

  return (
    <div className="text-sm">
      <div className="flex items-center justify-between gap-3">
        <span className="text-theme-text-tertiary">Command</span>
        <button
          type="button"
          onClick={() => { void copyText(command).then((ok) => { if (ok) setCopied(true) }) }}
          aria-label={copied ? 'Command copied' : 'Copy command'}
          className="rounded p-0.5 text-theme-text-tertiary hover:bg-theme-hover hover:text-theme-text-primary"
        >
          {copied ? <Check className="h-3.5 w-3.5" /> : <Copy className="h-3.5 w-3.5" />}
        </button>
      </div>
      {/* Padding sits on the wrapper: inside the clamped box it would expose the top of the next line. */}
      <div className="mt-1 rounded bg-theme-well px-2 py-1.5">
        <code
          ref={ref}
          data-testid="definition-command"
          className={clsx(
            'whitespace-pre-wrap font-mono text-xs text-theme-text-primary [overflow-wrap:anywhere]',
            expanded ? 'block' : 'line-clamp-4',
          )}
        >
          {command}
        </code>
      </div>
      {(overflows || expanded) && (
        <button type="button" aria-expanded={expanded} onClick={() => setExpanded((open) => !open)} className="mt-1 text-xs text-accent-text hover:underline">
          {expanded ? 'Show less' : 'Show all'}
        </button>
      )}
    </div>
  )
}

function DefinitionFact({ label, value, mono = false, onClick, tooltip, hint = false }: { label: string; value: string; mono?: boolean; onClick?: () => void; tooltip?: string; hint?: boolean }) {
  const valueClassName = clsx('min-w-0 text-theme-text-primary [overflow-wrap:anywhere]', mono && 'font-mono text-xs', onClick && 'text-accent-text hover:underline', hint && 'cursor-help underline decoration-dotted decoration-theme-text-tertiary underline-offset-2')
  return (
    <div className="flex items-start justify-between gap-3 text-sm">
      <span className="shrink-0 text-theme-text-tertiary">{label}</span>
      <Tooltip content={tooltip ?? value} delay={300} wrapperClassName="min-w-0 text-right">
        {onClick
          ? <button type="button" onClick={onClick} className={clsx(valueClassName, 'text-right')}>{value}</button>
          : <span className={valueClassName} tabIndex={hint ? 0 : undefined}>{value}{hint && tooltip && <span className="sr-only">. {tooltip}</span>}</span>}
      </Tooltip>
    </div>
  )
}

function DefinitionRules({ label, rules, note }: { label: string; rules: string[]; note?: string }) {
  return (
    <div className="text-sm">
      <div className="text-theme-text-tertiary">{label}</div>
      <ul className="mt-1 list-disc space-y-1 pl-4 text-theme-text-primary [overflow-wrap:anywhere]">
        {rules.map((rule, index) => <li key={index}>{rule}</li>)}
      </ul>
      {note && <p className="mt-1 text-xs text-theme-text-tertiary">{note}</p>}
    </div>
  )
}

interface WorkflowParameter {
  name: string
  value?: unknown
  valueFrom?: unknown
  description?: string
  enum?: unknown[]
}

export function workflowDefinitionParameters(kind: string, resource: any): WorkflowParameter[] {
  const parameters = kind === 'CronWorkflow'
    ? resource?.spec?.workflowSpec?.arguments?.parameters
    : isTemplateKind(kind)
      ? resource?.spec?.arguments?.parameters
      : undefined
  return Array.isArray(parameters) ? parameters.filter((parameter) => parameter?.name) : []
}

function ParameterSection({ title, parameters, showDescription = false, divided = true }: { title: string; parameters: WorkflowParameter[]; showDescription?: boolean; divided?: boolean }) {
  return (
    <div className={clsx(divided && 'border-t border-theme-border pt-3')}>
      <div className="mb-2 text-xs font-medium uppercase tracking-wide text-theme-text-tertiary">{title}</div>
      <div className="space-y-2">
        {parameters.map((parameter) => (
          <div key={parameter.name} className="rounded-md bg-theme-elevated/40 px-3 py-2 text-sm">
            <div className="flex items-start justify-between gap-3">
              <span className="min-w-0 break-words font-mono text-xs text-theme-text-primary">{parameter.name}</span>
              <span className="min-w-0 break-words text-right text-xs text-theme-text-secondary">
                {showDescription && parameter.value !== undefined && parameter.value !== null ? `Default · ${parameterValue(parameter)}` : parameterValue(parameter)}
              </span>
            </div>
            {showDescription && parameter.description && <div className="mt-1 text-xs leading-4 text-theme-text-tertiary">{parameter.description}</div>}
            {showDescription && Array.isArray(parameter.enum) && parameter.enum.length > 0 && <div className="mt-1 text-xs text-theme-text-tertiary">Allowed: {parameter.enum.map(String).join(', ')}</div>}
          </div>
        ))}
      </div>
    </div>
  )
}

function parameterValue(parameter: WorkflowParameter): string {
  if (parameter.value !== undefined && parameter.value !== null) {
    return typeof parameter.value === 'string' ? parameter.value : (JSON.stringify(parameter.value) ?? String(parameter.value))
  }
  if (parameter.valueFrom) return 'Resolved at runtime'
  return 'Required'
}

function RunDetailList({ run, resource, workflowExecution, scheduledParent, memberCollection }: { run: WorkloadRun; resource: any; workflowExecution: WorkflowExecutionModel | null; scheduledParent: boolean; memberCollection: boolean }) {
  const isWorkflowRun = run.kind === 'workflows' || !!workflowExecution
  // A JobSet recreates members under the same name, so the fetched Job can be a
  // different attempt than this run.
  const status = run.jobset ? undefined : resource?.status
  const completedIndexes = formatJobIndexes(status?.completedIndexes, resource?.spec?.completions)
  const failedIndexes = formatJobIndexes(status?.failedIndexes, resource?.spec?.completions)
  const advancedRows: Array<[string, string]> = [
    ...(run.jobset?.jobIndex ? [['Job index', formatIndexedCount(run.jobset?.jobIndex, run.jobset?.replicatedJobReplicas)]] as Array<[string, string]> : []),
    ...(run.jobset?.globalIndex ? [['Global index', formatIndexedCount(run.jobset?.globalIndex, run.jobset?.globalReplicas)]] as Array<[string, string]> : []),
    ...(run.jobset?.groupName ? [['Group', run.jobset?.groupName]] as Array<[string, string]> : []),
    ...(run.jobset?.groupIndex ? [['Group index', formatIndexedCount(run.jobset?.groupIndex, run.jobset?.groupReplicas)]] as Array<[string, string]> : []),
  ]
  const rows: Array<[string, string]> = [
    ...(run.jobset?.replicatedJob ? [['Role', run.jobset?.replicatedJob]] as Array<[string, string]> : []),
    ...(run.jobset?.restartAttempt ? [['JobSet restart attempt', `#${run.jobset?.restartAttempt}`]] as Array<[string, string]> : []),
    ...(run.jobset?.jobRestartAttempt ? [['Job restart attempt', `#${run.jobset?.jobRestartAttempt}`]] as Array<[string, string]> : []),
    ['Started', run.startedAt ? formatTimeAgo(run.startedAt) : '-'],
    ['Finished', run.finishedAt ? formatTimeAgo(run.finishedAt) : run.phase === 'Scheduling blocked' ? 'Blocked' : run.active ? 'Running' : '-'],
    ['Duration', formatRunDuration(run) || '-'],
    ...(run.progress ? [['Progress', run.progress]] as Array<[string, string]> : []),
    ...(!memberCollection && (scheduledParent || run.trigger || run.scheduledAt) ? [
      ['Trigger', run.trigger === 'manual' ? 'Manual' : run.trigger === 'event' ? 'Event' : run.scheduledAt ? 'Cron schedule' : '-'],
    ] as Array<[string, string]> : []),
    ...(run.scheduledAt ? [
      ['Cron scheduled', formatTimeAgo(run.scheduledAt)],
      ['Start delay', formatScheduleDelay(run) || '-'],
    ] as Array<[string, string]> : []),
    ['Parallelism', String((isWorkflowRun || run.jobset ? undefined : resource?.spec?.parallelism) ?? run.parallelism ?? '-')],
    ['Pods', podBreakdown(run, workflowExecution) || '-'],
    ...(isWorkflowRun ? [
      ['Execution nodes', executionNodeBreakdown(workflowExecution) || '-'],
      ...(workflowExecution?.resourcesDuration ? [['Resource duration', formatResourceDuration(workflowExecution.resourcesDuration)]] as Array<[string, string]> : []),
    ] as Array<[string, string]> : [
      ['Backoff limit', resource ? formatJobBackoffLimit(resource.spec) : '-'],
      ...(completedIndexes ? [['Completed indexes', completedIndexes]] as Array<[string, string]> : []),
      ...(failedIndexes ? [['Failed indexes', failedIndexes]] as Array<[string, string]> : []),
    ] as Array<[string, string]>),
  ]
  return (
    <div className="@container/run-details"><div className="grid grid-cols-1 gap-x-8 gap-y-2 p-4 @[520px]/run-details:grid-cols-2">
      {rows.map(([label, value]) => (
        <div key={label} className="flex items-start justify-between gap-3 text-sm">
          <span className="text-theme-text-tertiary">{label}</span>
          <span className="min-w-0 break-words text-right text-theme-text-primary">{value}</span>
        </div>
      ))}
    </div>{advancedRows.length > 0 && <Disclosure summary="Member indices" className="px-4 pb-3" summaryClassName="text-xs text-theme-text-tertiary"><div className="flex flex-wrap gap-x-4 gap-y-1 pt-2 text-xs text-theme-text-secondary">{advancedRows.map(([label, value]) => <span key={label}>{label}: {value}</span>)}</div></Disclosure>}</div>
  )
}

function formatIndexedCount(index: string, total?: string): string {
  return total ? `#${index} / ${total}` : `#${index}`
}

function RunMessageDetails({ run, nextStep, onNextStep }: { run: WorkloadRun; nextStep: BatchRunNextStep | null; onNextStep?: () => void }) {
  const [open, setOpen] = useState(false)
  const failed = isFailedRunPhase(run.phase)
  const action = nextStep && onNextStep ? <RunNextStep step={nextStep} onClick={onNextStep} /> : null
  const message = run.message ?? ''
  const messageLabel = run.launcher?.kind === 'JobSet' ? 'Job message' : 'Run message'
  if (!runMessageNeedsDisclosure(message)) {
    return (
      <div className="flex flex-wrap items-start gap-x-3 gap-y-2 border-t border-theme-border px-4 py-3 text-sm">
        <div className="flex min-w-0 flex-1 items-start gap-3">
          <span className={clsx('shrink-0 font-medium', failed ? 'text-red-700 dark:text-red-300' : 'text-theme-text-primary')}>{failed ? 'Failure' : messageLabel}</span>
          {message && <span className="min-w-0 break-words text-theme-text-tertiary">{message}</span>}
        </div>
        {action}
      </div>
    )
  }
  return (
    <div className="border-t border-theme-border">
      <div className="flex items-center gap-2 pr-4 hover:bg-theme-hover/50">
        <button type="button" aria-expanded={open} onClick={() => setOpen((value) => !value)} className="flex min-w-0 flex-1 items-center gap-2 px-4 py-3 text-left">
          <CollapseChevron open={open} className="h-4 w-4" />
          <span className={clsx('shrink-0 text-sm font-medium', failed ? 'text-red-700 dark:text-red-300' : 'text-theme-text-primary')}>
            {failed ? 'Failure details' : messageLabel}
          </span>
          <span className="min-w-0 truncate text-xs text-theme-text-tertiary">{message}</span>
        </button>
        {action}
      </div>
      <Collapse open={open}>
        <div className="p-4">
          <div className={clsx('whitespace-pre-wrap break-words rounded-md border px-3 py-2 text-sm', failed ? 'border-red-500/30 bg-red-500/10 text-red-700 dark:text-red-300' : 'border-theme-border bg-theme-elevated/40 text-theme-text-secondary')}>
            {message}
          </div>
        </div>
      </Collapse>
    </div>
  )
}

function RunNextStep({ step, onClick }: { step: BatchRunNextStep; onClick: () => void }) {
  const Icon = step === 'logs' ? Terminal : Activity
  const label = step === 'logs' ? 'View logs' : 'View timeline'
  return (
    <button type="button" onClick={onClick} className="inline-flex shrink-0 items-center gap-1 text-xs font-medium text-accent-text hover:underline">
      <Icon className="h-3.5 w-3.5" />
      {label}
    </button>
  )
}

export function runMessageNeedsDisclosure(message: string): boolean {
  return message.includes('\n') || message.length > 140
}

function RunExecutionPanel({ run, workflowExecution, loading, onNavigateToResource }: { run: WorkloadRun; workflowExecution: WorkflowExecutionModel | null; loading: boolean; onNavigateToResource?: BatchExecutionProps['onNavigateToResource'] }) {
  const [showAll, setShowAll] = useState(false)
  if (run.kind === 'workflows') {
    if (loading && !workflowExecution) {
      return <Panel title="Run execution" icon={GitBranch}><FetchResult loading /></Panel>
    }
    if (!workflowExecution || workflowExecution.executionNodes.length === 0) {
      return (
        <Panel title="Run execution" icon={GitBranch}>
          <EmptyState tone="neutral" variant="card" headline="Execution detail unavailable" body={run.active ? 'This Workflow has not reported execution nodes yet.' : 'This retained Workflow no longer has execution-node detail.'} />
        </Panel>
      )
    }
    const rows = flattenWorkflowExecution(workflowExecution)
    const visibleRows = showAll || !workflowExecution.isLarge ? rows : executionPreviewRows(rows, workflowExecution)
    const messageOwners = new Map<string, { id: string; depth: number; leaf: boolean }>()
    for (const row of visibleRows) {
      const message = row.node.message?.trim()
      if (!message) continue
      const candidate = { id: row.node.id, depth: row.depth, leaf: row.node.childIds.length === 0 }
      const current = messageOwners.get(message)
      if (!current || (candidate.leaf && !current.leaf) || candidate.leaf === current.leaf && candidate.depth > current.depth) messageOwners.set(message, candidate)
    }
    const runMessage = run.message?.trim()
    const renderedRows = visibleRows.map((row) => {
      const nodeMessage = row.node.message?.trim()
      const repeatedRunMessage = Boolean(nodeMessage && runMessage && (runMessage.includes(nodeMessage) || nodeMessage.includes(runMessage)))
      return { ...row, showMessage: Boolean(nodeMessage) && !repeatedRunMessage && messageOwners.get(nodeMessage!)?.id === row.node.id }
    })
    return (
      <Panel title="Run execution" icon={GitBranch} detail={`${workflowExecution.executionNodes.length} ${workflowExecution.executionNodes.length === 1 ? 'node' : 'nodes'}`}>
        <div className="divide-y divide-theme-border rounded-md border border-theme-border">
          {renderedRows.map(({ node, depth, showMessage }) => <ExecutionNodeRow key={node.id} node={node} depth={depth} showMessage={showMessage} namespace={run.namespace} onNavigateToResource={onNavigateToResource} />)}
        </div>
        {visibleRows.length < rows.length && <button type="button" className="mt-3 text-sm font-medium text-accent-text hover:underline" onClick={() => setShowAll(true)}>Show all {rows.length} nodes</button>}
      </Panel>
    )
  }

  return null
}

function executionPreviewRows(rows: WorkflowExecutionRow[], workflowExecution: WorkflowExecutionModel): WorkflowExecutionRow[] {
  const preview = rows.slice(0, 40)
  const included = new Set(preview.map((row) => row.node.id))
  const rowByID = new Map(rows.map((row) => [row.node.id, row]))
  for (const path of workflowExecution.focusPaths) {
    for (const node of path.nodes) {
      const row = rowByID.get(node.id)
      if (!row || included.has(node.id)) continue
      preview.push(row)
      included.add(node.id)
    }
  }
  return preview
}

function RunActivityPanel({ run, resource, workflowExecution }: { run: WorkloadRun; resource: any; workflowExecution: WorkflowExecutionModel | null }) {
  const [showAll, setShowAll] = useState(false)
  const activity = run.kind === 'workflows' ? workflowExecution?.activity ?? [] : jobActivity(run, resource)
  const defaultItems = activity.length <= 10 ? activity : activityPreviewItems(activity)
  const overflowItems = activity.slice(defaultItems.length)
  return (
    <Panel title={run.launcher?.kind === 'JobSet' ? 'Job activity' : 'Run activity'} icon={Activity} detail={activity.length ? `${activity.length} events` : undefined}>
      {activity.length === 0 ? (
        <EmptyState tone="neutral" variant="card" headline="No activity yet" body={run.launcher?.kind === 'JobSet' ? 'This Job has not reported timing details yet.' : 'This run has not reported timing details yet.'} />
      ) : (
        <div className="divide-y divide-theme-border border-y border-theme-border">
          {defaultItems.map((item) => <RunActivityRow key={item.id} item={item} runMessage={run.message} />)}
          {overflowItems.length > 0 && (
            <Collapse open={showAll} mountLazily>
              <div className="divide-y divide-theme-border border-t border-theme-border">
                {overflowItems.map((item) => <RunActivityRow key={item.id} item={item} runMessage={run.message} />)}
              </div>
            </Collapse>
          )}
        </div>
      )}
      {overflowItems.length > 0 && (
        <button type="button" className="mt-3 inline-flex items-center gap-1 text-sm font-medium text-accent-text hover:underline" onClick={() => setShowAll((open) => !open)} aria-expanded={showAll}>
          <CollapseChevron open={showAll} className="h-3.5 w-3.5" />
          {showAll ? 'Show fewer events' : `Show all ${activity.length} events`}
        </button>
      )}
    </Panel>
  )
}

export function activityPreviewItems(activity: WorkflowExecutionActivity[], limit = 8): WorkflowExecutionActivity[] {
  return activity.slice(0, Math.max(0, limit))
}

function RunActivityRow({ item, runMessage }: { item: WorkflowExecutionActivity; runMessage?: string }) {
  return (
    <div className="flex gap-3 px-2 py-2">
      <ActivityDot tone={item.tone} />
      <div className="min-w-0 flex-1">
        <div className="flex items-start justify-between gap-3">
          <div className="truncate text-sm font-medium text-theme-text-primary">{item.label}</div>
          <div className="shrink-0 text-xs text-theme-text-tertiary">{formatTimeAgo(item.at)}</div>
        </div>
        {item.detail && item.detail !== runMessage && item.tone !== 'danger' && <div className="mt-0.5 break-words text-xs text-theme-text-secondary">{item.detail}</div>}
      </div>
    </div>
  )
}

function RunContext({ run, resource, definitionResource, workflowExecution, currentWorkload, onNavigateToResource }: { run: WorkloadRun; resource: any; definitionResource: any; workflowExecution: WorkflowExecutionModel | null; currentWorkload: { kind: string; namespace: string; name: string }; onNavigateToResource?: BatchExecutionProps['onNavigateToResource'] }) {
  const launcher = run.launcher && !sameResource(run.launcher, currentWorkload) ? run.launcher : null
  const workflowDefinition = workflowExecution?.templateRefs.find((ref) => ref.source === 'workflow')
  const definition = workflowDefinition && !sameResource({ kind: workflowDefinition.kind, namespace: workflowDefinition.namespace, name: workflowDefinition.name }, currentWorkload) ? workflowDefinition : null
  const uses = dedupeResourceRefs(workflowExecution?.templateRefs.filter((ref) => ref.source === 'task') ?? [])
  const arguments_ = workflowRunArguments(resource, currentWorkload.kind, definitionResource)
  const outputs = workflowOutputParameters(resource)
  const runDefinition = executionDefinitionSummary(run.kind, resource)
  const currentDefinition = executionDefinitionSummary(currentWorkload.kind, definitionResource)
  const parentDefinesRun = !isDirectRunKind(currentWorkload.kind, run.kind)
  const showRunConfiguration = parentDefinesRun && Boolean(runDefinition)
  const definitionDiffers = showRunConfiguration && executionDefinitionDiffers(currentDefinition, runDefinition)
  if (!launcher && !definition && uses.length === 0 && arguments_.length === 0 && outputs.length === 0 && !showRunConfiguration) return null
  return (
    <div className="border-t border-theme-border p-4">
      {(launcher || definition || uses.length > 0) && (
        <div>
          <h4 className="mb-3 text-xs font-medium uppercase tracking-wide text-theme-text-tertiary">Run context</h4>
          <div className="space-y-3">
            {launcher && <ContextRow label={launcher.kind === 'ScaledJob' ? 'Triggered by' : launcher.kind === 'JobSet' ? 'Member of' : 'Scheduled by'}><GenericResourceButton refInfo={launcher} selectedMember={launcher.kind === 'JobSet' ? workloadRunKey(run) : undefined} onNavigateToResource={onNavigateToResource} /></ContextRow>}
            {definition && <ContextRow label="Definition"><ResourceButton refInfo={definition} onNavigateToResource={onNavigateToResource} /></ContextRow>}
            {uses.length > 0 && (
              <ContextRow label="Uses">
                <span className="flex flex-wrap justify-end gap-2">
                  {uses.map((ref) => <ResourceButton key={`${ref.resourceKind}/${ref.namespace}/${ref.name}`} refInfo={ref} onNavigateToResource={onNavigateToResource} />)}
                </span>
              </ContextRow>
            )}
          </div>
        </div>
      )}
      {arguments_.length > 0 && <div className={clsx((launcher || definition || uses.length > 0) && 'mt-4')}><ParameterSection title="Run arguments" parameters={arguments_} divided={Boolean(launcher || definition || uses.length > 0)} /></div>}
      {outputs.length > 0 && <div className={clsx((launcher || definition || uses.length > 0 || arguments_.length > 0) && 'mt-4')}><ParameterSection title="Outputs" parameters={outputs} divided={Boolean(launcher || definition || uses.length > 0 || arguments_.length > 0)} /></div>}
      {showRunConfiguration && runDefinition && (
        <div className={clsx((launcher || definition || uses.length > 0 || arguments_.length > 0 || outputs.length > 0) && 'mt-4 border-t border-theme-border pt-3')}>
          <div className="mb-2 flex items-center justify-between gap-3">
            <h4 className="text-xs font-medium uppercase tracking-wide text-theme-text-tertiary">Run configuration</h4>
            <span className={clsx('text-[10px] font-medium', definitionDiffers ? phaseTextClass('warning') : 'text-theme-text-tertiary')}>
              {definitionDiffers ? 'Execution differs from current definition' : 'Execution captured for this run'}
            </span>
          </div>
          <ExecutionDefinitionDetails summary={runDefinition} namespace={run.namespace} compact showSettings={definitionDiffers} />
        </div>
      )}
    </div>
  )
}

export function isDirectRunKind(currentKind: string, runKind: string): boolean {
  const current = currentKind.toLowerCase()
  const run = runKind.toLowerCase()
  return (current === 'job' || current === 'jobs') && (run === 'job' || run === 'jobs')
    || (current === 'workflow' || current === 'workflows') && (run === 'workflow' || run === 'workflows')
}

export function workflowRunArguments(resource: any, currentKind: string, definitionResource: any): WorkflowParameter[] {
  const parameters = resource?.spec?.arguments?.parameters
  if (!Array.isArray(parameters)) return []
  const values = parameters.filter((parameter) => parameter?.name)
  const defaults = new Map(workflowDefinitionParameters(currentKind, definitionResource).map((parameter) => [parameter.name, parameterValue(parameter)]))
  if (defaults.size === 0) return values
  return values.filter((parameter) => defaults.get(parameter.name) !== parameterValue(parameter))
}

function workflowOutputParameters(resource: any): WorkflowParameter[] {
  const parameters = resource?.status?.outputs?.parameters
  return Array.isArray(parameters) ? parameters.filter((parameter) => parameter?.name) : []
}

function ContextRow({ label, children }: { label: string; children: ReactNode }) {
  return <div className="flex items-start justify-between gap-3 text-sm"><span className="shrink-0 text-theme-text-tertiary">{label}</span><span className="min-w-0 break-words text-right text-theme-text-primary">{children}</span></div>
}

function sameResource(ref: { kind: string; namespace?: string; name: string }, current: { kind: string; namespace: string; name: string }): boolean {
  return ref.kind === current.kind && (ref.namespace ?? '') === current.namespace && ref.name === current.name
}

function GenericResourceButton({ refInfo, selectedMember, onNavigateToResource }: { selectedMember?: string; refInfo: NonNullable<WorkloadRun['launcher']>; onNavigateToResource?: BatchExecutionProps['onNavigateToResource'] }) {
  const label = `${refInfo.kind} · ${refInfo.namespace ? `${refInfo.namespace}/` : ''}${refInfo.name}`
  if (!onNavigateToResource) return <span>{label}</span>
  return <button type="button" className="text-accent-text hover:underline" onClick={() => onNavigateToResource({ kind: pluralKind(refInfo.kind), namespace: refInfo.namespace ?? '', name: refInfo.name, group: refInfo.group, run: selectedMember })}>{label}</button>
}

function dedupeResourceRefs(refs: WorkflowTemplateReference[]): WorkflowTemplateReference[] {
  const seen = new Set<string>()
  return refs.filter((ref) => {
    const key = `${ref.resourceKind}/${ref.namespace}/${ref.name}`
    if (seen.has(key)) return false
    seen.add(key)
    return true
  })
}

function Panel({ title, icon: Icon, detail, children }: { title: string; icon: ComponentType<{ className?: string }>; detail?: string; children: ReactNode }) {
  return (
    <section className="rounded-lg border border-theme-border bg-theme-surface">
      <div className="flex items-center justify-between gap-3 border-b border-theme-border px-4 py-3">
        <div className="flex items-center gap-2 text-sm font-semibold text-theme-text-primary">
          <Icon className="h-4 w-4 text-theme-text-secondary" />
          {title}
        </div>
        {detail && <span className="text-xs text-theme-text-tertiary">{detail}</span>}
      </div>
      <div className="p-4">{children}</div>
    </section>
  )
}

function JobSetMemberPods({
  pods,
  total,
  truncated,
  loading,
  error,
  namespace,
  onNavigateToResource,
}: {
  pods: WorkloadPodInfo[]
  total: number
  truncated: boolean
  loading: boolean
  error: unknown
  namespace: string
  onNavigateToResource?: BatchExecutionProps['onNavigateToResource']
}) {
  return (
    <Panel
      title="Pods for selected Job"
      icon={GitBranch}
      detail={total ? `${total} ${total === 1 ? 'Pod' : 'Pods'}` : undefined}
    >
      {loading ? (
        <FetchResult loading />
      ) : error ? (
        <EmptyState
          tone="neutral"
          variant="card"
          headline="Pods unavailable"
          body={error instanceof Error ? error.message : 'Radar could not load Pods for this Job.'}
        />
      ) : pods.length === 0 ? (
        <EmptyState
          tone="neutral"
          variant="card"
          headline="No Pods currently retained"
          body="No readable Pods owned by this Job are currently available. They may not exist yet or may already have been cleaned up."
        />
      ) : (
        <div className="divide-y divide-theme-border rounded-md border border-theme-border">
          {pods.map((pod) => (
            <div key={pod.name} className="flex items-center gap-3 px-3 py-2">
              <span className={clsx('h-2 w-2 shrink-0 rounded-full', podDotClass(pod.healthLevel, pod.ready))} />
              <div className="min-w-0 flex-1">
                {onNavigateToResource ? (
                  <button
                    type="button"
                    className="block max-w-full truncate text-sm font-medium text-accent-text hover:underline"
                    onClick={() => onNavigateToResource({ kind: 'pods', namespace, name: pod.name })}
                  >
                    {pod.name}
                  </button>
                ) : (
                  <div className="truncate text-sm font-medium text-theme-text-primary">{pod.name}</div>
                )}
                <div className="truncate text-xs text-theme-text-tertiary">{workloadPodDetail(pod)}</div>
                {pod.nodeName && <div className="truncate text-xs text-theme-text-tertiary">Node {pod.nodeName}</div>}
              </div>
              <span className={clsx('badge-sm shrink-0', podStatusClass(pod.healthLevel, pod.ready))}>
                {podStatusLabel(pod.healthLevel, pod.ready)}
              </span>
            </div>
          ))}
          {truncated && (
            <div className="px-3 py-2 text-xs text-theme-text-tertiary">
              Showing {pods.length} of {total} Pods, with problems first.
            </div>
          )}
        </div>
      )}
    </Panel>
  )
}

function ExecutionNodeRow({ node, depth, showMessage, namespace, onNavigateToResource }: { node: WorkflowExecutionNode; depth: number; showMessage: boolean; namespace: string; onNavigateToResource?: BatchExecutionProps['onNavigateToResource'] }) {
  return (
    <div className="flex items-start gap-3 px-3 py-2" style={{ paddingLeft: `${12 + Math.min(depth, 8) * 18}px` }}>
      <StatusDot tone={mapHealthToTone(phaseHealth(node.phase))} className="mt-1" />
      <div className="min-w-0 flex-1">
        <div className="flex flex-wrap items-center gap-2">
          <span className="truncate text-sm font-medium text-theme-text-primary">{node.displayLabel}</span>
          <span className="text-[10px] tracking-wide text-theme-text-tertiary">{node.displayType}</span>
        </div>
        {showMessage && (node.phase === 'Failed' || node.phase === 'Error') && <div className="mt-0.5 line-clamp-2 text-xs text-red-600 dark:text-red-400">{node.message}</div>}
        <div className="mt-1 flex flex-wrap gap-2 text-xs">
          {node.podName && <GenericResourceButton refInfo={{ kind: 'Pod', namespace, name: node.podName }} onNavigateToResource={onNavigateToResource} />}
          {node.templateRef && <ResourceButton refInfo={node.templateRef} onNavigateToResource={onNavigateToResource} />}
          {!node.templateRef && node.templateName && node.templateName !== node.displayLabel && <span className="font-mono text-theme-text-tertiary">{node.templateName}</span>}
        </div>
      </div>
      <span className={clsx('badge-sm shrink-0', phaseBadgeClass(node.phase))}>{node.phase}</span>
    </div>
  )
}

function ActivityDot({ tone }: { tone: string }) {
  return <span className={clsx('mt-1 h-2.5 w-2.5 shrink-0 rounded-full', toneDotClass(tone))} />
}

function ResourceButton({ refInfo, onNavigateToResource }: { refInfo: WorkflowTemplateReference; onNavigateToResource?: BatchExecutionProps['onNavigateToResource'] }) {
  const label = refInfo.clusterScope ? `${refInfo.name} (cluster)` : refInfo.name
  if (!onNavigateToResource) return <span className="text-sm font-medium text-theme-text-primary">{label}</span>
  return (
    <button
      type="button"
      className="truncate text-sm font-medium text-accent-text hover:underline"
      onClick={() => onNavigateToResource({ kind: refInfo.resourceKind, namespace: refInfo.namespace, name: refInfo.name, group: 'argoproj.io' })}
    >
      {label}
    </button>
  )
}

function RunRailButton({ run, selected, showNamespace, onClick }: { run: WorkloadRun; selected: boolean; showNamespace: boolean; onClick: () => void }) {
  return (
    <button
      type="button"
      onClick={onClick}
      className={clsx(
        'flex w-full items-start gap-2 rounded-md px-2 py-2 text-left transition-colors',
        selected ? 'selection selection-ring' : 'hover:bg-theme-hover',
      )}
    >
      <span className="min-w-0 flex-1">
        <Tooltip content={run.name} delay={300} wrapperClassName="block min-w-0">
          <span className="block truncate text-xs font-medium text-theme-text-primary">{showNamespace ? `${run.namespace}/` : ''}{midTruncate(run.name, 34)}</span>
        </Tooltip>
        <span className="mt-0.5 block truncate text-[10px] text-theme-text-tertiary">
          {formatRunTime(run) || 'time unknown'}{formatRunDuration(run) ? ` · ${formatRunDuration(run)}` : ''} · {workCount(run)}
        </span>
      </span>
      <span className={clsx('badge-sm shrink-0', phaseBadgeClass(run.phase))}>{runStateLabel(run, shortPhase)}</span>
    </button>
  )
}

function FactTile({ label, value, tone, mono, wrap = false }: { label: string; value: string | number; tone?: string; mono?: boolean; wrap?: boolean }) {
  return (
    <div className="rounded-md border border-theme-border bg-theme-surface px-3 py-2">
      <div className="text-[10px] font-medium uppercase tracking-wide text-theme-text-tertiary">{label}</div>
      <div className={clsx('mt-1 text-sm font-semibold text-theme-text-primary', wrap ? 'break-words' : 'truncate', mono && 'font-mono', tone && phaseTextClass(tone))}>{value}</div>
    </div>
  )
}

function phaseBadgeClass(phase: string): string {
  switch (phase) {
    case 'Succeeded':
    case 'Complete':
      return 'status-healthy'
    case 'Running':
      return 'status-neutral'
    case 'Failed':
    case 'Error':
      return 'status-unhealthy'
    case 'Pending':
    case 'Suspended':
    case 'Scheduling blocked':
      return 'status-degraded'
    default:
      return 'status-unknown'
  }
}

function phaseTone(phase: string): string {
  switch (phase) {
    case 'Succeeded':
    case 'Complete':
      return 'success'
    case 'Running':
    case 'Idle':
      return 'info'
    case 'Failed':
    case 'Error':
      return 'error'
    case 'Pending':
    case 'Suspended':
    case 'Scheduling blocked':
      return 'warning'
    default:
      return 'neutral'
  }
}

function phaseTextClass(tone: string): string {
  switch (tone) {
    case 'success':
      return 'text-emerald-600 dark:text-emerald-400'
    case 'warning':
      return 'text-amber-600 dark:text-amber-400'
    case 'error':
      return 'text-red-600 dark:text-red-400'
    case 'info':
      return 'text-sky-600 dark:text-sky-400'
    default:
      return ''
  }
}

function phaseHealth(phase: string): 'healthy' | 'degraded' | 'unhealthy' | 'neutral' | 'unknown' {
  switch (phase) {
    case 'Succeeded':
    case 'Complete':
      return 'healthy'
    case 'Running':
      return 'neutral'
    case 'Failed':
    case 'Error':
      return 'unhealthy'
    case 'Pending':
    case 'Suspended':
    case 'Scheduling blocked':
      return 'degraded'
    default:
      return 'unknown'
  }
}

function shortPhase(phase: string): string {
  if (phase === 'Succeeded') return 'OK'
  if (phase === 'Running') return 'Run'
  if (phase === 'Pending') return 'Pend'
  return phase
}

function countPhases(runs: WorkloadRun[]) {
  return {
    running: runs.filter((run) => run.active && run.phase !== 'Scheduling blocked').length,
    blocked: runs.filter((run) => run.phase === 'Scheduling blocked').length,
    failed: runs.filter((run) => run.phase === 'Failed' || run.phase === 'Error').length,
    succeeded: runs.filter((run) => run.phase === 'Succeeded').length,
  }
}

export function retentionHistoryCopy(kind: string, resource: any, counts: { succeeded: number; failed: number }): string | null {
  const spec = resource?.spec ?? {}
  const defaults = kind === 'CronJob' || kind === 'CronWorkflow'
  const succeeded = numericLimit(spec.successfulJobsHistoryLimit, defaults ? 3 : undefined)
  const failed = numericLimit(spec.failedJobsHistoryLimit, defaults ? 1 : undefined)
  if (kind !== 'CronJob' && kind !== 'CronWorkflow' && kind !== 'ScaledJob') return null
  if (succeeded == null && failed == null) return null

  const retained = [retentionLimitCopy(succeeded, 'succeeded'), retentionLimitCopy(failed, 'failed')].filter(Boolean)
  const reached = [
    succeeded != null && succeeded > 0 && counts.succeeded >= succeeded ? 'success' : '',
    failed != null && failed > 0 && counts.failed >= failed ? 'failure' : '',
  ].filter(Boolean)
  const reachedCopy = reached.length === 2 ? ' Success and failure limits reached.' : reached.length === 1 ? ` ${reached[0] === 'success' ? 'Success' : 'Failure'} limit reached.` : ''
  return `Keeps ${retained.join(' / ')}.${reachedCopy}`
}

function numericLimit(value: unknown, fallback?: number): number | undefined {
  return typeof value === 'number' ? value : fallback
}

function retentionLimitCopy(limit: number | undefined, phase: string): string {
  if (limit == null) return ''
  return limit === 0 ? `no ${phase}` : `latest ${limit} ${phase}`
}

export function resourceTargetForRun(run: WorkloadRun) {
  return {
    kind: run.kind,
    namespace: run.namespace,
    name: run.name,
    group: run.group,
  }
}

function pluralKind(kind: string): string {
  switch (kind) {
    case 'Pod': return 'pods'
    case 'Job': return 'jobs'
    case 'CronJob': return 'cronjobs'
    case 'Workflow': return 'workflows'
    case 'CronWorkflow': return 'cronworkflows'
    case 'WorkflowTemplate': return 'workflowtemplates'
    case 'ClusterWorkflowTemplate': return 'clusterworkflowtemplates'
    case 'ScaledJob': return 'scaledjobs'
    default: return kind.toLowerCase()
  }
}

function workCount(run: WorkloadRun): string {
  if (run.podTotal) {
    if (run.podRunning) return `${run.podRunning} ${run.kind === 'jobs' ? 'active' : 'running'} ${pluralize('pod', run.podRunning)}`
    if (run.podPending && !run.podSucceeded && !run.podFailed) return `${run.podPending} pending ${pluralize('pod', run.podPending)}`
    if (run.podFailed && run.phase !== 'Succeeded') return `${run.podFailed}/${run.podTotal} pods failed`
    return `${run.podSucceeded ?? 0}/${run.podTotal} completed pods`
  }
  if (run.desired) return `${run.succeeded ?? 0}/${run.desired} completions`
  return 'work unknown'
}

function podBreakdown(run: WorkloadRun, workflowExecution?: WorkflowExecutionModel | null): string | null {
  const counts = workflowExecution?.counts
  const podTotal = counts?.podTotal ?? run.podTotal
  if (!podTotal) return null
  const parts = [
    (counts?.podRunning ?? run.podRunning) ? `${counts?.podRunning ?? run.podRunning} ${run.kind === 'jobs' ? 'active' : 'running'}` : '',
    (counts?.podSucceeded ?? run.podSucceeded) ? `${counts?.podSucceeded ?? run.podSucceeded} succeeded` : '',
    (counts?.podFailed ?? run.podFailed) ? `${counts?.podFailed ?? run.podFailed} failed` : '',
    (counts?.podPending ?? run.podPending) ? `${counts?.podPending ?? run.podPending} pending` : '',
  ].filter(Boolean)
  return parts.join(' · ') || `${podTotal} total`
}

function executionNodeBreakdown(workflowExecution?: WorkflowExecutionModel | null): string | null {
  const counts = workflowExecution?.counts
  if (!counts?.nodeTotal) return null
  const parts = [
    counts.nodeRunning ? `${counts.nodeRunning} running` : '',
    counts.nodeSucceeded ? `${counts.nodeSucceeded} succeeded` : '',
    counts.nodeFailed ? `${counts.nodeFailed} failed` : '',
    counts.nodeSkipped ? `${counts.nodeSkipped} skipped` : '',
  ].filter(Boolean)
  return parts.join(' · ') || `${counts.nodeTotal} total`
}

function formatScheduleDelay(run: WorkloadRun): string {
  if (!run.scheduledAt || !run.startedAt) return ''
  const scheduled = Date.parse(run.scheduledAt)
  const started = Date.parse(run.startedAt)
  if (Number.isNaN(scheduled) || Number.isNaN(started) || started < scheduled) return ''
  return formatDuration(started - scheduled)
}

function formatResourceDuration(resources: Record<string, number>): string {
  return Object.entries(resources)
    .map(([resource, seconds]) => `${resource}: ${formatDuration(seconds * 1000)}`)
    .join(' · ')
}

function jobActivity(run: WorkloadRun, resource: any): WorkflowExecutionActivity[] {
  const items: WorkflowExecutionActivity[] = []
  if (run.scheduledAt) items.push({ id: 'scheduled', at: run.scheduledAt, label: 'Cron scheduled', tone: 'info' })
  if (run.startedAt) items.push({ id: 'started', at: run.startedAt, label: 'Job started', tone: 'info' })
  const conditions = Array.isArray(resource?.status?.conditions) ? resource.status.conditions : []
  const hasComplete = hasJobCondition(conditions, 'Complete')
  const hasFailed = hasJobCondition(conditions, 'Failed')
  for (const condition of conditions) {
    const at = condition.lastTransitionTime || condition.lastProbeTime
    if (!at || condition.status !== 'True') continue
    if (condition.type === 'SuccessCriteriaMet' && hasComplete) continue
    if (condition.type === 'FailureTarget' && hasFailed) continue
    const mapped = jobConditionActivity(condition.type)
    items.push({
      id: `condition-${condition.type}`,
      at,
      label: mapped.label,
      detail: condition.message || condition.reason,
      tone: mapped.tone,
    })
  }
  if (items.length === 0 && run.finishedAt) {
    items.push({ id: 'finished', at: run.finishedAt, label: `Job ${run.phase.toLowerCase()}`, detail: run.message, tone: run.phase === 'Failed' ? 'danger' : 'success' })
  }
  return items.sort((a, b) => Date.parse(a.at) - Date.parse(b.at))
}

function hasJobCondition(conditions: any[], type: string): boolean {
  return conditions.some((condition) => condition?.type === type && condition?.status === 'True')
}

function jobConditionActivity(type: string): { label: string; tone: WorkflowExecutionActivity['tone'] } {
  switch (type) {
    case 'Complete':
      return { label: 'Job completed', tone: 'success' }
    case 'Failed':
      return { label: 'Job failed', tone: 'danger' }
    case 'FailureTarget':
      return { label: 'Job is failing', tone: 'danger' }
    case 'SuccessCriteriaMet':
      return { label: 'Completion target reached', tone: 'success' }
    case 'Suspended':
      return { label: 'Job suspended', tone: 'warning' }
    default:
      return { label: splitConditionName(type), tone: 'info' }
  }
}

function splitConditionName(type: string): string {
  return type
    .replace(/([a-z0-9])([A-Z])/g, '$1 $2')
    .replace(/_/g, ' ')
}

function toneDotClass(tone: string): string {
  switch (tone) {
    case 'success':
      return 'bg-emerald-500'
    case 'danger':
      return 'bg-red-500'
    case 'warning':
      return 'bg-amber-500'
    case 'info':
      return 'bg-accent'
    default:
      return 'bg-theme-border'
  }
}

function formatRunDuration(run: WorkloadRun): string {
  if (!run.startedAt) return ''
  const start = Date.parse(run.startedAt)
  const end = run.finishedAt ? Date.parse(run.finishedAt) : Date.now()
  if (Number.isNaN(start) || Number.isNaN(end) || end < start) return ''
  return formatDuration(end - start)
}

function formatRunTime(run: WorkloadRun): string {
  const raw = run.startedAt || run.scheduledAt || run.finishedAt
  return raw ? formatTimeAgo(raw) : ''
}

function formatTimeAgo(value: string): string {
  const t = Date.parse(value)
  if (Number.isNaN(t)) return value
  const diff = Date.now() - t
  if (diff < 60_000) return 'just now'
  return `${formatDuration(diff)} ago`
}

function formatDuration(ms: number): string {
  const seconds = Math.max(0, Math.floor(ms / 1000))
  if (seconds < 60) return `${seconds}s`
  const minutes = Math.floor(seconds / 60)
  if (minutes < 60) return `${minutes}m ${seconds % 60}s`
  const hours = Math.floor(minutes / 60)
  if (hours < 48) return `${hours}h ${minutes % 60}m`
  const days = Math.floor(hours / 24)
  return `${days}d ${hours % 24}h`
}

function pluralizeRuns(count: number): string {
  return count === 1 ? '1 retained run' : `${count} retained runs`
}

function runKindPluralForSchedule(kind: string): string {
  if (kind === 'CronJob' || kind === 'ScaledJob') return 'Jobs'
  if (kind === 'CronWorkflow' || kind === 'WorkflowTemplate' || kind === 'ClusterWorkflowTemplate') return 'Workflows'
  return 'runs'
}

function emptyRunsCopy(kind: string, resource: any): { headline: string; body: string } {
  if (isTemplateKind(kind)) {
    return { headline: 'No retained Workflows use this definition', body: 'No readable Workflow objects currently reference this definition.' }
  }
  const lastScheduled = resource?.status?.lastScheduleTime || resource?.status?.lastScheduledTime
  if (lastScheduled) {
    return { headline: 'No retained runs', body: `This resource last scheduled work ${formatTimeAgo(lastScheduled)}, but its ${runKindPluralForSchedule(kind)} are no longer retained in Kubernetes.` }
  }
  return { headline: 'No runs yet', body: `Kubernetes does not currently have retained ${runKindPluralForSchedule(kind)} for this resource.` }
}

function pluralize(word: string, count: number): string {
  return count === 1 ? word : `${word}s`
}
