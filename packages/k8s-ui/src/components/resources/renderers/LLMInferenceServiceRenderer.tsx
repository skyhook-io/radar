import { Activity, Network } from 'lucide-react'
import type { ResourceRef } from '../../../types'
import { healthToSeverity } from '../../../utils/badge-colors'
import { Badge } from '../../ui/Badge'
import {
  AlertBanner,
  ConditionsSection,
  type ConditionTone,
  Property,
  PropertyList,
  ResourceLink,
  Section,
} from '../../ui/drawer-components'
import {
  LLM_INFORMATIONAL_CONDITIONS,
  getLLMInferenceServiceModel,
  getLLMInferenceServiceReplicas,
  getLLMInferenceServiceStatus,
  isLLMInferenceServiceStopped,
  isLLMInferenceServiceStopRequested,
} from '../resource-utils-kserve'

export interface LLMInferenceServiceRendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
}

export function llmInferenceServiceConditionTone(resource: any, condition: any): ConditionTone {
  if (LLM_INFORMATIONAL_CONDITIONS.has(condition.type)) return 'unknown'
  if (condition.type === 'GroupDegraded') {
    if (condition.status === 'True') return 'warning'
    if (condition.status === 'False') return 'ok'
    return 'unknown'
  }
  if (
    (condition.type === 'ScalingReady' || condition.type === 'PrefillScalingReady') &&
    condition.status === 'False' &&
    condition.reason === 'WVAUnsupported'
  ) {
    return 'unknown'
  }
  if (condition.status === 'False' && condition.reason === 'Stopped' && isLLMInferenceServiceStopRequested(resource)) {
    return 'unknown'
  }
  if (condition.status === 'True') return 'ok'
  if (condition.status === 'False') return 'warning'
  return 'unknown'
}

function formatParallelism(p: any): string | null {
  if (!p || typeof p !== 'object') return null
  const parts: string[] = []
  if (p.tensor != null) parts.push(`Tensor ${p.tensor}`)
  if (p.pipeline != null) parts.push(`Pipeline ${p.pipeline}`)
  if (p.data != null) parts.push(`Data ${p.data}`)
  if (p.dataLocal != null) parts.push(`Local Data ${p.dataLocal}`)
  return parts.length > 0 ? parts.join(' · ') : null
}

function mergeNamedRefs(specRefs: any[], statusRefs: any[], defaultNamespace?: string): Array<{ name: string; namespace?: string }> {
  const seen = new Set<string>()
  const out: Array<{ name: string; namespace?: string }> = []
  for (const r of [...statusRefs, ...specRefs]) {
    if (!r?.name || typeof r.name !== 'string') continue
    const ns = typeof r.namespace === 'string' && r.namespace ? r.namespace : defaultNamespace
    const key = `${ns || ''}/${r.name}`
    if (seen.has(key)) continue
    seen.add(key)
    out.push({ name: r.name, namespace: ns })
  }
  return out
}

export function LLMInferenceServiceRenderer({ data, onNavigate }: LLMInferenceServiceRendererProps) {
  const spec = data.spec ?? {}
  const status = data.status ?? {}
  const conditions: any[] = Array.isArray(status.conditions) ? status.conditions : []
  const namespace = data.metadata?.namespace
  const badge = getLLMInferenceServiceStatus(data)
  const stopped = isLLMInferenceServiceStopped(data)
  const stopRequested = isLLMInferenceServiceStopRequested(data)

  const model = getLLMInferenceServiceModel(data)
  const modelUri = spec.model?.uri
  const replicas = getLLMInferenceServiceReplicas(data)
  const prefillReplicas = spec.prefill?.replicas
  const parallelism = formatParallelism(spec.parallelism)

  const addresses: string[] = Array.isArray(status.addresses)
    ? status.addresses.map((a: any) => a?.url).filter((u: any) => typeof u === 'string' && u)
    : []

  const statusGateways: any[] = Array.isArray(status.router?.gateways) ? status.router.gateways : []
  const statusHTTPRoutes: any[] = statusGateways.flatMap((g: any) =>
    Array.isArray(g?.httpRoutes) ? g.httpRoutes : [],
  )
  const gatewayRefs = mergeNamedRefs(
    Array.isArray(spec.router?.gateway?.refs) ? spec.router.gateway.refs : [],
    statusGateways,
    namespace,
  )
  const httpRouteRefs = mergeNamedRefs(
    Array.isArray(spec.router?.route?.http?.refs) ? spec.router.route.http.refs : [],
    statusHTTPRoutes,
    namespace,
  )
  const poolRefName: string | undefined =
    status.router?.scheduler?.inferencePool?.name || spec.router?.scheduler?.pool?.ref?.name
  const poolRefGroup: string =
    status.router?.scheduler?.inferencePool?.group || 'inference.networking.k8s.io'

  const infoConds = conditions.filter((c) => LLM_INFORMATIONAL_CONDITIONS.has(c?.type))

  return (
    <>
      {stopped && (
        <AlertBanner
          variant="info"
          title="LLM serving stopped by request"
          message="Annotation serving.kserve.io/stop=true is set and readiness conditions report Stopped."
        />
      )}

      <Section title="LLM Serving Overview" icon={Activity} defaultExpanded>
        <PropertyList>
          <Property
            label="Status"
            value={<Badge severity={healthToSeverity(badge.level)} size="sm">{badge.text}</Badge>}
          />
          {model !== '-' && <Property label="Model" value={model} />}
          {modelUri && modelUri !== model && <Property label="Model URI" value={modelUri} />}
          {replicas !== '-' && <Property label="Decode / Main Replicas" value={replicas} />}
          {prefillReplicas != null && (
            <Property label="Prefill Replicas (Disaggregated)" value={String(prefillReplicas)} />
          )}
          {parallelism && <Property label="Parallelism" value={parallelism} />}
          {status.url && <Property label="URL" value={status.url} />}
          {addresses.length > 0 && (
            <Property label="Addresses" value={addresses.slice(0, 4).join(', ')} />
          )}
          {stopRequested && (
            <Property label="Stop Annotation" value="serving.kserve.io/stop=true" />
          )}
        </PropertyList>
        {infoConds.length > 0 && (
          <div className="mt-2.5 flex flex-wrap gap-1.5">
            {infoConds.map((c) => (
              <Badge key={c.type} tone="note" size="sm">
                {c.type}: {c.status}
                {c.reason ? ` (${c.reason})` : ''}
              </Badge>
            ))}
          </div>
        )}
      </Section>

      {(gatewayRefs.length > 0 || httpRouteRefs.length > 0 || poolRefName) && (
        <Section title="Routing & Inference Gateway" icon={Network} defaultExpanded>
          <PropertyList>
            {gatewayRefs.length > 0 && (
              <Property
                label="Gateways"
                value={
                  <div className="flex flex-wrap gap-1.5">
                    {gatewayRefs.slice(0, 4).map((g) => (
                      <ResourceLink
                        key={`${g.namespace || ''}/${g.name}`}
                        kind="gateways"
                        group="gateway.networking.k8s.io"
                        namespace={g.namespace}
                        name={g.name}
                        onNavigate={onNavigate}
                      />
                    ))}
                  </div>
                }
              />
            )}
            {httpRouteRefs.length > 0 && (
              <Property
                label="HTTPRoutes"
                value={
                  <div className="flex flex-wrap gap-1.5">
                    {httpRouteRefs.slice(0, 4).map((r) => (
                      <ResourceLink
                        key={`${r.namespace || ''}/${r.name}`}
                        kind="httproutes"
                        group="gateway.networking.k8s.io"
                        namespace={r.namespace}
                        name={r.name}
                        onNavigate={onNavigate}
                      />
                    ))}
                  </div>
                }
              />
            )}
            {poolRefName && (
              <Property
                label="InferencePool"
                value={
                  <ResourceLink
                    kind="inferencepools"
                    group={poolRefGroup}
                    namespace={namespace}
                    name={poolRefName}
                    onNavigate={onNavigate}
                  />
                }
              />
            )}
          </PropertyList>
        </Section>
      )}

      <ConditionsSection
        conditions={conditions}
        getConditionTone={(c) => llmInferenceServiceConditionTone(data, c)}
        defaultExpanded
      />
    </>
  )
}
