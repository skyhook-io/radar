import { useMemo, type ReactNode } from 'react'
import type { YamlPreviewResult } from './YamlReview'
import { parseAllDocuments } from 'yaml'
import { splitYamlDocuments } from '../../utils/yaml'
import { apiVersionToGroup } from '../../utils/navigation'
import { resourceKey } from '../../utils/resource-refs'
import { getCrossplanePauseState, isComposite, isCrossplanePaused, isManagedResource } from '../resources/resource-utils-crossplane'
import { AlertBanner } from './drawer-components'

const crossplaneFinalizers = new Set([
  'finalizer.managedresource.crossplane.io',
  'composite.apiextensions.crossplane.io',
  'finalizer.apiextensions.crossplane.io',
])

function isCrossplaneOperationResource(data: any): boolean {
  return isManagedResource(data) || isComposite(data) || getCrossplanePauseState(data) === 'acknowledged'
}

function isAnnotatedCrossplanePause(data: any): boolean {
  return isCrossplanePaused(data) && isCrossplaneOperationResource(data)
}

function resourceNames(resources: any[]): string {
  const names = resources.slice(0, 5).map(data =>
    `${data.kind ?? 'Resource'} ${data.metadata?.namespace ? `${data.metadata.namespace}/` : ''}${data.metadata?.name ?? 'Unnamed'}`,
  )
  if (resources.length > 5) names.push(`and ${resources.length - 5} more`)
  return names.join(', ')
}

export function CrossplaneDeleteNotice({ resources, force = false }: { resources: any[]; force?: boolean }) {
  const paused = resources.filter(isAnnotatedCrossplanePause)
  if (paused.length === 0) return null
  const blocked = paused.filter(data =>
    data.metadata?.finalizers?.some((finalizer: string) => crossplaneFinalizers.has(finalizer)),
  )
  const forceTargets = paused.filter(data => data.metadata?.finalizers?.length > 0)
  const alreadyDeleting = blocked.some(data => data.metadata?.deletionTimestamp)
  if (force ? forceTargets.length === 0 : blocked.length === 0) {
    return <p className="text-xs text-theme-text-secondary">
      Reconciliation pause is requested for {resourceNames(paused)}. The pause annotation alone does not block Kubernetes deletion; remaining finalizers determine whether cleanup must finish first.
    </p>
  }
  return <AlertBanner
    variant="warning"
    className="mb-2"
    title={force ? 'Force delete bypasses controller cleanup' : alreadyDeleting ? 'Deletion requested while reconciliation is paused' : 'Pause can hold deletion in Terminating'}
    message={<>
      {force
        ? resources.length === 1
          ? <p>Reconciliation pause is requested for {resourceNames(forceTargets)}. This resource has finalizers.</p>
          : <p>Of {resources.length} selected resources, {forceTargets.length} {forceTargets.length === 1 ? 'has' : 'have'} pause requested and finalizers: {resourceNames(forceTargets)}.</p>
        : resources.length === 1
          ? <p>Pause requested on {resourceNames(blocked)}. This resource holds a Crossplane finalizer.</p>
          : <p>Of {resources.length} selected resources, {blocked.length} {blocked.length === 1 ? 'has' : 'have'} pause requested and {blocked.length === 1 ? 'holds' : 'hold'} a Crossplane finalizer: {resourceNames(blocked)}.</p>}
      {force ? <p className="mt-1">Force delete strips finalizers and can leave external or related resources behind. It does not resume reconciliation or guarantee what other controllers will delete.</p> : <p className="mt-1">{alreadyDeleting ? resources.length === 1 ? 'Deletion has already been requested.' : 'Some deletions have already been requested.' : 'Kubernetes can accept the deletion request.'} The pause annotation tells {blocked.length === 1 ? 'this resource’s controller' : 'these resources’ controllers'} to defer finalizer cleanup. Removing the pause requests resumption and may allow pending work, including deletion under {blocked.length === 1 ? 'its policies' : 'their policies'}.</p>}
    </>}
  />
}

function targetIdentity(data: any): string {
  const group = typeof data?.apiVersion === 'string' ? apiVersionToGroup(data.apiVersion) : ''
  return resourceKey(group, data?.kind ?? '', data?.metadata?.namespace ?? '', data?.metadata?.name ?? '')
}

interface ApplyPreviewSummary {
  kept: any[]
  requested: any[]
  cleared: any[]
}

function ApplyNoticeBody({
  resources,
  unknownResources = [],
  omissionUnverified = false,
  preview,
  children,
}: {
  resources: any[]
  unknownResources?: any[]
  omissionUnverified?: boolean
  preview?: ApplyPreviewSummary
  children?: ReactNode
}) {
  const paused = resources.filter(isAnnotatedCrossplanePause)
  if (paused.length === 0 && unknownResources.length === 0) return null

  const pausedKeys = new Set(paused.map(targetIdentity))
  const unknownKeys = new Set(unknownResources.map(targetIdentity))
  const previewKeys = new Set([
    ...(preview?.kept ?? []),
    ...(preview?.requested ?? []),
    ...(preview?.cleared ?? []),
  ].map(targetIdentity))

  // Deduplicate overlapping resources so each resource, the deferral rule,
  // and the server-side apply omission caveat appear at most once.
  const unlistedPaused = paused.filter(data => !previewKeys.has(targetIdentity(data)))
  const pausedVerified = unlistedPaused.filter(data => !unknownKeys.has(targetIdentity(data)))
  const pausedUnverified = unlistedPaused.filter(data => unknownKeys.has(targetIdentity(data)))
  const previewedUnverified = paused.filter(data => previewKeys.has(targetIdentity(data)) && unknownKeys.has(targetIdentity(data)))
  const additionalUnknown = unknownResources.filter(data => !pausedKeys.has(targetIdentity(data)))

  const showOmissionCaveat = Boolean(
    omissionUnverified || unknownResources.some(data => !isCrossplanePaused(data)),
  )

  const hasPreview = Boolean(preview && (preview.kept.length > 0 || preview.requested.length > 0 || preview.cleared.length > 0))
  const hasPausedLine = pausedVerified.length > 0 || pausedUnverified.length > 0
  const hasLeadingLine = hasPreview || hasPausedLine

  return <AlertBanner
    variant="info"
    className="mb-2"
    title={paused.length > 0 ? 'Pause affects reconciliation' : 'Existing pause state is unknown'}
    message={<>
      {preview?.kept.length ? <p>Server preview keeps the pause request on {resourceNames(preview.kept)}.</p> : null}
      {preview?.requested.length ? <p className={preview.kept.length ? 'mt-1' : undefined}>Server preview requests a pause on {resourceNames(preview.requested)}.</p> : null}
      {preview?.cleared.length ? <p className={preview.kept.length || preview.requested.length ? 'mt-1' : undefined}>Server preview clears the pause request on {resourceNames(preview.cleared)}.</p> : null}
      {hasPausedLine && (
        <p className={hasPreview ? 'mt-1' : undefined}>
          {pausedVerified.length > 0 && pausedUnverified.length > 0
            ? `${resourceNames(pausedVerified)}; ${resourceNames(pausedUnverified)} (live pause state is unverified).`
            : pausedUnverified.length > 0
              ? `${resourceNames(pausedUnverified)} (live pause state is unverified).`
              : `${resourceNames(pausedVerified)}.`}
        </p>
      )}
      {previewedUnverified.length > 0 && (
        <p className="mt-1">Live pause state is unverified against a baseline.</p>
      )}
      {additionalUnknown.length > 0 && (
        <p className={hasLeadingLine || previewedUnverified.length > 0 ? 'mt-1' : undefined}>
          {pausedUnverified.length > 0 || previewedUnverified.length > 0
            ? `Also unverified: ${resourceNames(additionalUnknown)}.`
            : `Live pause state is unverified for ${resourceNames(additionalUnknown)}.`}
        </p>
      )}
      {paused.length > 0 ? (
        <p className="mt-1">
          Kubernetes accepts edits, but reconciliation is deferred while <code>crossplane.io/paused</code> is <code>&quot;true&quot;</code> (other resources&apos; controllers continue independently). Removing <code>crossplane.io/paused</code> requests resumption and may allow pending work, including deletion.
        </p>
      ) : (
        <p className="mt-1">
          If <code>crossplane.io/paused</code> is <code>&quot;true&quot;</code> on an existing resource, reconciliation stays deferred.
        </p>
      )}
      {showOmissionCaveat && (
        <p className="mt-1">
          Omitting <code>crossplane.io/paused</code> from server-side apply YAML does not guarantee removing a live pause.
        </p>
      )}
      {children}
    </>}
  />
}

export function CrossplaneApplyNotice({ resources, unknownResources = [], children }: { resources: any[]; unknownResources?: any[]; children?: ReactNode }) {
  return <ApplyNoticeBody resources={resources} unknownResources={unknownResources}>{children}</ApplyNoticeBody>
}

function yamlObjects(yaml: string): any[] {
  try {
    return parseAllDocuments(yaml).map(document => document.errors.length ? null : document.toJS({ maxAliasCount: 100 }))
  } catch {
    return []
  }
}

export function CrossplaneYamlApplyNotice({ yaml, baselineYaml = '', baselineUnavailable = false, previewDocuments, mode = 'apply', resourceData }: {
  yaml: string
  baselineYaml?: string
  baselineUnavailable?: boolean
  previewDocuments?: YamlPreviewResult[]
  mode?: 'apply' | 'create' | 'update'
  resourceData?: unknown
}) {
  const context = useMemo(() => {
    const submitted = splitYamlDocuments(yaml).map(document => document.content)
    const original = splitYamlDocuments(baselineYaml).map(document => document.content)
    const matchesTarget = (data: any, target: any) => Boolean(data && target
      && typeof data.apiVersion === 'string' && typeof target.apiVersion === 'string'
      && resourceKey(apiVersionToGroup(data.apiVersion), data.kind, data.metadata?.namespace ?? '', data.metadata?.name)
        === resourceKey(apiVersionToGroup(target.apiVersion), target.kind, target.metadata?.namespace ?? '', target.metadata?.name))
    const pairs = (previewDocuments
      ? previewDocuments.map(preview => ({
          after: yamlObjects(preview.predictedYaml || preview.submittedYaml || submitted[preview.index] || '')[0],
          before: yamlObjects(preview.baselineYaml || original[preview.index] || '')[0],
          preview,
        }))
      : Array.from({ length: Math.max(submitted.length, original.length) }, (_, index) => ({
          after: yamlObjects(submitted[index] || '')[0],
          before: yamlObjects(original[index] || '')[0],
          preview: undefined,
        }))).map(pair => matchesTarget(pair.before, pair.after) ? pair : { ...pair, before: undefined })
    const rawSource = pairs.length === 1 && isAnnotatedCrossplanePause(resourceData) ? resourceData as any : undefined
    const matchesRaw = (data: any) => matchesTarget(data, rawSource)
    const rawPause = matchesRaw(pairs[0]?.after) ? rawSource : undefined
    const hasPause = (data: any) => isCrossplanePaused(data) && (isCrossplaneOperationResource(data) || Boolean(rawPause && matchesRaw(data)))
    const resources = pairs.flatMap(pair => {
      const source = hasPause(pair.after) ? pair.after : hasPause(pair.before) ? pair.before : undefined
      return source ? [isAnnotatedCrossplanePause(source) ? source : rawPause] : []
    })
    const unknownResources = pairs.filter(pair => mode !== 'create' && (baselineUnavailable || pair.preview?.status === 'unavailable' && !pair.preview.predictedYaml && !pair.preview.baselineYaml && !pair.before && pair.preview.action !== 'create'))
      .map(pair => pair.after).filter(data => data && (isCrossplaneOperationResource(data) || Boolean(rawPause && matchesRaw(data))))
    const kept = pairs.filter(pair => pair.preview?.predictedYaml && hasPause(pair.before) && hasPause(pair.after)).map(pair => pair.after)
    const requested = pairs.filter(pair => pair.preview?.predictedYaml && !hasPause(pair.before) && hasPause(pair.after)).map(pair => pair.after)
    const cleared = pairs.filter(pair => pair.preview?.predictedYaml && hasPause(pair.before) && !isCrossplanePaused(pair.after)).map(pair => pair.before)
    const omissionUnverified = pairs.some(pair => !pair.preview?.predictedYaml && hasPause(pair.before) && pair.after?.metadata?.annotations?.['crossplane.io/paused'] === undefined)
    return { resources, unknownResources, kept, requested, cleared, omissionUnverified }
  }, [yaml, baselineYaml, baselineUnavailable, previewDocuments, mode, resourceData])
  return (
    <ApplyNoticeBody
      resources={context.resources}
      unknownResources={context.unknownResources}
      omissionUnverified={context.omissionUnverified}
      preview={{ kept: context.kept, requested: context.requested, cleared: context.cleared }}
    />
  )
}
