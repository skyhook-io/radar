import { ArrowRight, Target } from 'lucide-react'
import type { ResourceRef } from '../../../types'
import { gatewayLocalResourceRef } from '../../../utils/gateway-references'
import { Badge } from '../../ui/Badge'
import { ResourceLink, ResourceRefBadge, Section } from '../../ui/drawer-components'

interface ReferenceGrantRendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
}

/** The group as written: a wrong one never matches, and only the exact text shows that. */
function ApiGroup({ group }: { group?: string }) {
  return <div className="mt-1 text-xs text-theme-text-tertiary break-all">API group {group || '"" (core)'}</div>
}

export function ReferenceGrantRenderer({ data, onNavigate }: ReferenceGrantRendererProps) {
  const from = data.spec?.from || []
  const to = data.spec?.to || []
  const namespace = data.metadata?.namespace || ''

  return (
    <>
      <Section title={`From (${from.length})`} icon={ArrowRight}>
        <p className="mb-2 text-xs text-theme-text-secondary">Objects of these kinds, in these namespaces, may use what is listed under To. Without a grant, the Gateway API refuses a reference to a backend or certificate in another namespace.</p>
        <div className="space-y-2">
          {from.map((source: any, i: number) => (
            <div key={i} className="card-inner text-sm">
              <div className="flex flex-wrap items-center gap-2">
                <Badge kind={source.kind || ''} size="sm">{source.kind || 'No kind'}</Badge>
                <span className="text-theme-text-secondary">
                  in namespace {source.namespace ? <ResourceLink name={source.namespace} kind="Namespace" onNavigate={onNavigate} /> : 'not set'}
                </span>
              </div>
              <ApiGroup group={source.group} />
            </div>
          ))}
        </div>
      </Section>

      <Section title={`To (${to.length})`} icon={Target}>
        <p className="mb-2 text-xs text-theme-text-secondary">In namespace {namespace}:</p>
        <div className="space-y-2">
          {to.map((target: any, i: number) => {
            const resourceRef = gatewayLocalResourceRef(target, namespace)
            return (
              <div key={i} className="card-inner text-sm">
                {resourceRef
                  ? <ResourceRefBadge resourceRef={resourceRef} onClick={target.group === 'core' ? undefined : onNavigate} />
                  : <span className="font-medium text-theme-text-primary">Any {target.kind || 'kind'} in this namespace</span>}
                <ApiGroup group={target.group} />
              </div>
            )
          })}
        </div>
      </Section>

      <p className="text-xs text-theme-text-tertiary">A ReferenceGrant has no status, so this page can't tell whether anything uses it. To find out, look at the objects listed under From.</p>
    </>
  )
}
