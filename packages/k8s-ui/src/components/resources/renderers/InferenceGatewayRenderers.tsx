import { Network, Server, SlidersHorizontal } from 'lucide-react'
import { clsx } from 'clsx'
import { Section, PropertyList, Property, ConditionsSection, ResourceLink, LabelSelectorDisplay, AlertBanner, type ConditionTone } from '../../ui/drawer-components'
import type { ResourceRef } from '../../../types'
import {
  getInferenceObjectivePoolRef,
  getInferenceObjectivePriority,
  getInferenceObjectiveStatus,
  getInferencePoolExtensionRef,
  getInferencePoolStatus,
  getInferencePoolTargetPorts,
} from '../resource-utils-inference-gateway'

interface RendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
}

function inferenceConditionTone(condition: any): ConditionTone {
  const status = String(condition?.status ?? '')
  if (status === 'True') return 'ok'
  if (status === 'False') return 'fail'
  return 'unknown'
}

function getRealPoolParents(data: any): any[] {
  const raw = Array.isArray(data?.status?.parents)
    ? data.status.parents
    : Array.isArray(data?.status?.parent)
      ? data.status.parent
      : []
  return raw.filter((p: any) => {
    const ref = p?.parentRef
    if (!ref?.name) return false
    return !(ref.kind === 'Status' && ref.name === 'default')
  })
}

function getPoolSelectorMap(data: any): Record<string, string> {
  const selector = data?.spec?.selector
  if (!selector || typeof selector !== 'object') return {}
  const source = selector.matchLabels && typeof selector.matchLabels === 'object' ? selector.matchLabels : selector
  const out: Record<string, string> = {}
  for (const [k, v] of Object.entries(source)) {
    if (typeof v === 'string' || typeof v === 'number') {
      out[k] = String(v)
    }
  }
  return out
}

export function InferencePoolRenderer({ data, onNavigate }: RendererProps) {
  const status = getInferencePoolStatus(data)
  const namespace = data?.metadata?.namespace || ''
  const targetPorts = getInferencePoolTargetPorts(data)
  const selectorMap = getPoolSelectorMap(data)
  const extRef = data?.spec?.endpointPickerRef || data?.spec?.extensionRef
  const extName = getInferencePoolExtensionRef(data)
  const extIsCoreService = Boolean(extRef?.name) && (!extRef.group || extRef.group === '') && (!extRef.kind || extRef.kind === 'Service')
  const extPort = extRef?.port?.number ?? extRef?.portNumber
  const failureMode = extRef?.failureMode
  const parents = getRealPoolParents(data)
  const failedParentCond = parents
    .flatMap((p: any) =>
      (Array.isArray(p?.conditions) ? p.conditions : []).map((c: any) => ({
        parentKind: p?.parentRef?.kind || 'Gateway',
        parentName: p?.parentRef?.namespace && p.parentRef.namespace !== namespace
          ? `${p.parentRef.namespace}/${p.parentRef.name}`
          : p?.parentRef?.name || 'Gateway',
        cond: c,
      })),
    )
    .find(
      ({ cond }) =>
        (cond?.type === 'ResolvedRefs' || cond?.type === 'Accepted') && cond?.status === 'False',
    )

  return (
    <>
      {failedParentCond && (
        <AlertBanner
          variant={failedParentCond.cond.type === 'ResolvedRefs' ? 'error' : 'warning'}
          title={failedParentCond.cond.reason || `${failedParentCond.cond.type}=False`}
          message={
            failedParentCond.cond.message
              ? `${failedParentCond.parentKind} ${failedParentCond.parentName}: ${failedParentCond.cond.message}`
              : `${failedParentCond.parentKind} ${failedParentCond.parentName} reported ${failedParentCond.cond.type}=False.`
          }
        />
      )}

      <Section title="Inference Pool" icon={Network} defaultExpanded>
        <PropertyList>
          <Property
            label="Status"
            value={
              <span className={clsx('badge-sm', status.color)}>
                {status.text}
              </span>
            }
          />
          <Property label="Target Ports" value={targetPorts} />
          <Property
            label="Endpoint Picker"
            value={
              extIsCoreService && onNavigate ? (
                <ResourceLink
                  name={extPort ? `${extRef.name}:${extPort}` : extRef.name}
                  kind="services"
                  namespace={namespace}
                  onNavigate={() =>
                    onNavigate({
                      kind: 'Service',
                      group: '',
                      namespace,
                      name: extRef.name,
                    })
                  }
                />
              ) : extName !== '-' ? (
                <span>
                  {extPort ? `${extName}:${extPort}` : extName}
                  {extRef?.kind && extRef.kind !== 'Service' ? ` (${extRef.group ? `${extRef.group}/` : ''}${extRef.kind})` : ''}
                </span>
              ) : (
                '—'
              )
            }
          />
          {failureMode && <Property label="Failure Mode" value={failureMode} />}
        </PropertyList>
      </Section>

      {Object.keys(selectorMap).length > 0 && (
        <Section title="Model Server Selector" icon={Server} defaultExpanded>
          <LabelSelectorDisplay selector={{ matchLabels: selectorMap }} />
        </Section>
      )}

      {parents.length > 0 && (
        <Section title={`Gateway Attachments (${parents.length})`} icon={Network} defaultExpanded>
          <div className="space-y-3">
            {parents.map((parent: any, idx: number) => {
              const ref = parent?.parentRef ?? {}
              const parentNS = ref.namespace || namespace
              const parentGroup = ref.group || ''
              const parentKind = ref.kind || 'Gateway'
              const isGateway = (!ref.group || ref.group === 'gateway.networking.k8s.io') && parentKind === 'Gateway'
              const conds = Array.isArray(parent?.conditions) ? parent.conditions : []
              return (
                <div
                  key={`${parentGroup}/${parentKind}/${parentNS}/${ref.name || idx}`}
                  className="rounded-lg border border-theme-border bg-theme-surface/50 p-3 space-y-2"
                >
                  <div className="flex items-center justify-between gap-2 text-xs">
                    <span className="font-medium text-theme-text-primary">
                      {isGateway && onNavigate ? (
                        <ResourceLink
                          name={parentNS && parentNS !== namespace ? `${parentNS}/${ref.name}` : ref.name}
                          kind="gateways"
                          namespace={parentNS}
                          onNavigate={() =>
                            onNavigate({
                              kind: 'Gateway',
                              group: 'gateway.networking.k8s.io',
                              namespace: parentNS,
                              name: ref.name,
                            })
                          }
                        />
                      ) : (
                        `${parentKind}: ${parentNS && parentNS !== namespace ? `${parentNS}/${ref.name}` : ref.name}`
                      )}
                    </span>
                    {parent?.controllerName && (
                      <span className="font-mono text-[11px] text-theme-text-tertiary truncate">
                        {parent.controllerName}
                      </span>
                    )}
                  </div>
                  {conds.length > 0 && (
                    <ConditionsSection conditions={conds} getConditionTone={inferenceConditionTone} />
                  )}
                </div>
              )
            })}
          </div>
        </Section>
      )}
    </>
  )
}

export function InferenceObjectiveRenderer({ data, onNavigate }: RendererProps) {
  const status = getInferenceObjectiveStatus(data)
  const namespace = data?.metadata?.namespace || ''
  const poolRef = data?.spec?.poolRef
  const poolName = getInferenceObjectivePoolRef(data)
  const priority = getInferenceObjectivePriority(data)
  const poolGroup = poolRef?.group || 'inference.networking.k8s.io'
  const poolKindValid = !poolRef?.kind || poolRef.kind === 'InferencePool'
  const poolGroupValid =
    poolGroup === 'inference.networking.k8s.io' || poolGroup === 'inference.networking.x-k8s.io'
  const conditions = Array.isArray(data?.status?.conditions) ? data.status.conditions : []

  return (
    <>
      <Section title="Inference Objective" icon={SlidersHorizontal} defaultExpanded>
        <PropertyList>
          <Property
            label="Status"
            value={
              <span className={clsx('badge-sm', status.color)}>
                {status.text}
              </span>
            }
          />
          <Property
            label="Inference Pool"
            value={
              poolName !== '-' && poolKindValid && poolGroupValid && onNavigate ? (
                <ResourceLink
                  name={poolName}
                  kind="inferencepools"
                  namespace={namespace}
                  onNavigate={() =>
                    onNavigate({
                      kind: 'InferencePool',
                      group: poolGroup,
                      namespace,
                      name: poolName,
                    })
                  }
                />
              ) : (
                poolName
              )
            }
          />
          <Property label="Priority" value={priority} />
        </PropertyList>
      </Section>

      {conditions.length > 0 && (
        <ConditionsSection conditions={conditions} getConditionTone={inferenceConditionTone} />
      )}
    </>
  )
}
