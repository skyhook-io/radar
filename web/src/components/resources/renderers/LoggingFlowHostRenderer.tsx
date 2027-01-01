import { useMemo } from 'react'
import { LoggingFlowRenderer } from '@skyhook-io/k8s-ui/components/resources/renderers/LoggingRenderers'
import { LOGGING_GROUP } from '@skyhook-io/k8s-ui/components/resources/resource-utils-logging'
import type { ResourceRef } from '@skyhook-io/k8s-ui'
import { LookupFailureNote } from '@skyhook-io/k8s-ui/components/resources/renderers/LookupFailureNote'
import { useResources } from '../../../api/client'

// controlNamespacesOf lists the control namespaces of the Loggings with the
// flow's loggingRef, the only ones that process it. Undefined unless every
// Logging was read: a partial, failed or unknown read must not mark a
// ClusterFlow "not counted". A complete read that found none is [], and then no
// ClusterFlow is counted. A Logging that takes cluster resources from every
// namespace counts ClusterFlows anywhere, so it too leaves the drawer claiming
// nothing.
export function controlNamespacesOf(items: any[] | undefined, complete: boolean, loggingRef = ''): string[] | undefined {
  if (!items || !complete) return undefined
  const own = items.filter((l) => (l?.spec?.loggingRef ?? '') === loggingRef)
  if (own.some((l) => l?.spec?.allowClusterResourcesFromAllNamespaces)) return undefined
  return [...new Set(own.map((l) => l?.spec?.controlNamespace).filter(Boolean))]
}

/**
 * Only a read that says it covered every namespace: one narrowed to what the
 * user or Radar may read is complete for its scope, yet can miss a Logging or
 * output. An older Radar says nothing.
 */
export function loggingsReadComplete(read: { isError: boolean; coverage?: { status: string; narrowedBy?: string[] } }): boolean {
  return !read.isError && read.coverage?.status === 'complete' && !read.coverage.narrowedBy?.length
}

// flowOwners are the Loggings that process the flow, by the operator's rule: the
// flow's loggingRef and, for a Flow, watching its namespace (status.watchNamespaces,
// what the operator resolved, wins over the spec) or, for a ClusterFlow, taking
// cluster resources from it. Undefined when a namespace selector, which Radar
// doesn't evaluate, leaves one of them open.
export function flowOwners(flow: any, loggings: any[]): any[] | undefined {
  const ns = flow?.metadata?.namespace
  const owners: any[] = []
  for (const l of loggings) {
    if ((l?.spec?.loggingRef ?? '') !== (flow?.spec?.loggingRef ?? '')) continue
    if (flow?.kind === 'ClusterFlow') {
      if (l?.spec?.allowClusterResourcesFromAllNamespaces || l?.spec?.controlNamespace === ns) owners.push(l)
      continue
    }
    const resolved: string[] = l?.status?.watchNamespaces ?? []
    const selector = l?.spec?.watchNamespaceSelector
    const named: string[] = selector && Object.keys(selector).length === 0 ? [] : l?.spec?.watchNamespaces ?? []
    const open = !!selector && Object.keys(selector).length > 0
    if (resolved.length > 0 ? resolved.includes('*') || resolved.includes(ns) : named.includes(ns) || (named.length === 0 && !open)) owners.push(l)
    else if (resolved.length === 0 && open) return undefined
  }
  return owners
}

/**
 * The output refs that make a flow invalid: an output missing for its Logging,
 * or, for a namespaced Flow, a protected ClusterOutput. Each Logging resolves
 * them among its own outputs, so a flow several process is invalid only when
 * none of them can render it. Undefined loggings or outputs weren't read
 * completely, and then nothing that depends on them is claimed.
 */
export function invalidOutputRefs(flow: any, loggings: any[] | undefined, clusterOutputs: any[] | undefined, outputs: any[] | undefined): { missing: string[]; protectedRefs: string[] } {
  const ref = flow?.spec?.loggingRef ?? ''
  const named = (items: any[], name: string) => items.find((o) => o?.metadata?.name === name && (o?.spec?.loggingRef ?? '') === ref)
  const localMissing = outputs
    ? (flow?.spec?.localOutputRefs ?? []).filter((name: string) => !named(outputs.filter((o) => o?.metadata?.namespace === flow?.metadata?.namespace), name)).map((name: string) => `Output ${name}`)
    : []
  const perOwner = ((loggings && flowOwners(flow, loggings)) ?? []).map((l) => {
    const missing: string[] = []
    const protectedRefs: string[] = []
    const own = clusterOutputs
      ?.filter((o) => l?.spec?.allowClusterResourcesFromAllNamespaces || o?.metadata?.namespace === l?.spec?.controlNamespace)
      .sort((a, b) => (a?.metadata?.namespace < b?.metadata?.namespace ? -1 : 1))
    if (own) for (const name of flow?.spec?.globalOutputRefs ?? []) {
      const output = named(own, name)
      if (!output) missing.push(`ClusterOutput ${name}`)
      else if (flow?.kind === 'Flow' && output.spec?.protected === true) protectedRefs.push(name)
    }
    return { missing: [...missing, ...localMissing], protectedRefs }
  })
  const renderable = perOwner.some((o) => o.missing.length + o.protectedRefs.length === 0)
  return renderable || perOwner.length === 0 ? { missing: [], protectedRefs: [] } : perOwner[0]
}

/** Host wrapper: tells Flow and ClusterFlow drawers where the Loggings' control namespaces are, and which output refs don't resolve. */
export function LoggingFlowHostRenderer({ data, onNavigate }: { data: any; onNavigate?: (ref: ResourceRef) => void }) {
  const loggings = useResources<any>('loggings', '', LOGGING_GROUP)
  const clusterOutputs = useResources<any>('clusteroutputs', '', LOGGING_GROUP)
  const outputs = useResources<any>('outputs', data?.metadata?.namespace ?? '', LOGGING_GROUP, { enabled: data?.kind === 'Flow' })
  const complete = loggingsReadComplete(loggings)
  const loggingRef = data?.spec?.loggingRef ?? ''
  const controlNamespaces = useMemo(() => controlNamespacesOf(loggings.data, complete, loggingRef), [loggings.data, complete, loggingRef])
  const clusterOutputsRead = loggingsReadComplete(clusterOutputs) ? clusterOutputs.data : undefined
  const outputsRead = loggingsReadComplete(outputs) ? outputs.data : undefined
  const loggingsRead = complete ? loggings.data : undefined
  const invalid = useMemo(() => invalidOutputRefs(data, loggingsRead, clusterOutputsRead, outputsRead), [data, loggingsRead, clusterOutputsRead, outputsRead])
  // A failed outputs read only withholds the "invalid" claim; say so rather than look checked.
  return (
    <>
      <LoggingFlowRenderer data={data} onNavigate={onNavigate} controlNamespaces={controlNamespaces} missingOutputs={invalid.missing} protectedOutputs={invalid.protectedRefs} loggingsUnreadable={!!loggings.error || loggings.coverage?.status === 'partial'} />
      <LookupFailureNote errors={[clusterOutputs.error, data?.kind === 'Flow' ? outputs.error : null]} what="whether this flow's outputs exist" />
    </>
  )
}
