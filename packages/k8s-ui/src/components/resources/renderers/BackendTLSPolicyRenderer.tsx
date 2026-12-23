import { Lock } from 'lucide-react'
import type { ResourceRef } from '../../../types'
import { isConditionStale, staleConditionsNote } from '../../../utils/condition-generation'
import { GATEWAY_API_GROUP, gatewayLocalResourceRef, gatewayParentResourceRef } from '../../../utils/gateway-references'
import { Badge } from '../../ui/Badge'
import { AlertBanner, ConditionsSection, KeyValueBadgeList, Property, PropertyList, ResourceRefBadge, Section } from '../../ui/drawer-components'
import { isPolicyEffectFailure } from '../gateway-policy-status'
import { currentConditions, getBackendTLSPolicyStatus, oldPolicyReports, policyFailures, problemLine, type PolicyFailure } from '../resource-utils-gateway'
import { NamespacedRefBadge, StaleReportBanner } from './GatewayListeners'

interface BackendTLSPolicyRendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
}

/** What to do about a failure, and what it means until then for the ancestors that report it. */
function advice(reason: string, reportedBy: string[], validation: any): string | undefined {
  if (reason === 'Conflicted') return "Another BackendTLSPolicy for the same target takes precedence, so this one isn't used for it."
  if (reason !== 'NoValidCACertificate') return undefined
  const usesConfigMap = (validation?.caCertificateRefs || []).some((ref: any) => ref.kind === 'ConfigMap')
  return `${usesConfigMap ? 'Put the CA certificate in the ConfigMap under Trusted CA, in its ca.crt key, or name another ConfigMap. ' : ''}Until the policy has a valid CA certificate, expect requests to its targets through ${reportedBy.join(', ')} to fail with a 5xx response.`
}

/** What a sectionName selects: a port on a Service, a listener on a Gateway or ListenerSet. */
function sectionText(ref: { kind?: string; group?: string }, sectionName: string): string {
  if (ref.kind === 'Service' && !ref.group) return `port ${sectionName}`
  if (ref.group === GATEWAY_API_GROUP && (ref.kind === 'Gateway' || ref.kind === 'ListenerSet')) return `listener ${sectionName}`
  return `section ${sectionName}`
}

export function BackendTLSPolicyRenderer({ data, onNavigate }: BackendTLSPolicyRendererProps) {
  const spec = data.spec || {}
  const validation = spec.validation || {}
  const namespace = data.metadata?.namespace || ''
  const targets = spec.targetRefs || []
  const caRefs = validation.caCertificateRefs || []
  const altNames = validation.subjectAltNames || []
  const ancestors = data.status?.ancestors || []

  return (
    <>
      <PolicyBanner data={data} />

      <Section title="Backend TLS" icon={Lock}>
        <PropertyList>
          <Property label="Targets" value={targets.length > 0 ? (
            <div className="space-y-1">
              {targets.map((ref: any, i: number) => (
                <TargetRow key={i} target={ref} namespace={namespace} onNavigate={onNavigate} />
              ))}
            </div>
          ) : 'Not set'} />
          <Property label="Server Name" value={validation.hostname || 'Not set'} />
          <Property label="Certificate Must Match" value={altNames.length > 0 ? (
            <div className="space-y-1">
              {altNames.length > 1 && <div className="text-xs text-theme-text-tertiary">any of</div>}
              {altNames.map((name: any, i: number) => (
                <div key={i} className="flex flex-wrap items-center gap-2">
                  <span className="min-w-0 break-all">{name.hostname || name.uri || '-'}</span>
                  <Badge tone="note" size="sm">{name.type === 'URI' ? 'URI' : 'hostname'}</Badge>
                </div>
              ))}
            </div>
          ) : validation.hostname || 'Not set'} />
          <Property label="Trusted CA" value={caRefs.length > 0 ? (
            <div className="flex flex-wrap gap-1">
              {caRefs.map((ref: any, i: number) => {
                const resourceRef = gatewayLocalResourceRef(ref, namespace)
                return resourceRef && <ResourceRefBadge key={i} resourceRef={resourceRef} onClick={onNavigate} />
              })}
            </div>
          ) : validation.wellKnownCACertificates === 'System' ? 'System trust store' : validation.wellKnownCACertificates || 'Not set'} />
          {spec.options && Object.keys(spec.options).length > 0 && <Property label="Options" value={<KeyValueBadgeList items={spec.options} />} />}
        </PropertyList>
      </Section>

      {ancestors.length > 0 && (
        <Section title={`Policy Status (${ancestors.length})`} defaultExpanded>
          {getBackendTLSPolicyStatus(data).level === 'healthy' && (
            <p className="mb-2 text-xs text-theme-text-secondary">
              Accepted means the controller took these settings. It doesn't test the connection. If TLS still fails, check that the backend serves TLS on the port the route uses, that its certificate has a name listed under Certificate Must Match, and that the Trusted CA signed it.
            </p>
          )}
          <div className="space-y-2">
            {ancestors.map((ancestor: any, i: number) => (
              <AncestorCard key={i} ancestor={ancestor} targets={targets} namespace={namespace} generation={data.metadata?.generation} onNavigate={onNavigate} />
            ))}
          </div>
        </Section>
      )}
    </>
  )
}

function PolicyBanner({ data }: { data: any }) {
  const ancestors: any[] = data.status?.ancestors || []
  if (ancestors.length === 0) {
    return (
      <AlertBanner
        variant="unknown"
        title="No Status Reported"
        message="No controller has reported on this policy. Controllers usually report once a route uses one of its targets as a backend. Check that a route does, and that the target's name and port are right. If they are, the controller may not support BackendTLSPolicy for that route."
      />
    )
  }
  const failures = policyFailures(data)
  if (failures.length === 0) {
    const old = oldPolicyReports(data)
    if (!old) return null
    if (!old.all) {
      return (
        <AlertBanner
          variant="unknown"
          title={old.text}
          message="Every other report is about the current policy. An old one is replaced when its controller sees the edit, and can stay if that controller was removed or no longer uses this policy. Old reports are marked below."
        />
      )
    }
    return (
      <StaleReportBanner note={old.text}>
        <p className="mt-1 text-xs text-theme-text-secondary">
          If this doesn't change, check that a route uses one of the targets as a backend, and that the target's name and port are right.
        </p>
      </StaleReportBanner>
    )
  }

  const failing = (type?: string) => ancestors.filter(a => currentConditions(a.conditions, data.metadata?.generation).some(c => isPolicyEffectFailure(c) && (!type || c.type === type))).length
  const count = failing()
  const verdict = failing('Accepted') === count ? 'Policy Not Accepted'
    : failing('ResolvedRefs') === count ? 'Unresolved References'
      : 'Policy Not Applied'
  const title = count === ancestors.length ? verdict : `${verdict} (${count} of ${ancestors.length} reports)`
  const line = (f: PolicyFailure) => <><span className="font-medium">{f.ancestors.join(', ')}</span>: {problemLine(f)}</>
  const reportedBy = (reason: string) => [...new Set(failures.filter(f => f.reason === reason).flatMap(f => f.ancestors))]
  const consequences = [...new Set(failures.map(f => advice(f.reason, reportedBy(f.reason), data.spec?.validation)).filter((text): text is string => !!text))]
  return (
    <AlertBanner
      variant="error"
      title={title}
      message={failures.length === 1 ? line(failures[0]) : undefined}
      items={failures.length > 1 ? failures.map(line) : undefined}
    >
      {consequences.map(text => (
        <p key={text} className="mt-1 text-xs text-theme-text-secondary">{text}</p>
      ))}
    </AlertBanner>
  )
}

function TargetRow({ target, namespace, onNavigate }: { target: any; namespace: string; onNavigate?: (ref: ResourceRef) => void }) {
  const resourceRef = gatewayLocalResourceRef(target, namespace)
  if (!resourceRef) return null
  const covers = target.sectionName ? sectionText(resourceRef, target.sectionName)
    : resourceRef.kind === 'Service' && !resourceRef.group ? 'all ports' : ''
  return (
    <div className="flex flex-wrap items-center gap-2">
      <ResourceRefBadge resourceRef={resourceRef} onClick={onNavigate} />
      {covers && <span className="text-xs text-theme-text-secondary">{covers}</span>}
    </div>
  )
}

function AncestorCard({ ancestor, targets, namespace, generation, onNavigate }: {
  ancestor: any
  targets: any[]
  namespace: string
  generation?: number
  onNavigate?: (ref: ResourceRef) => void
}) {
  const ref = ancestor.ancestorRef || {}
  const conditions = ancestor.conditions || []
  const resourceRef = ref.name ? gatewayParentResourceRef(ref, '') : undefined
  // Controllers copy a route's parentRef, whose missing namespace means the
  // route's own, which this policy doesn't record. Only the policy's targets
  // are known to be in its namespace, so nothing else is linked on a guess.
  const isTarget = !!resourceRef && targets.some(t => t.name === resourceRef.name && t.kind === resourceRef.kind && (t.group ?? '') === resourceRef.group)
  const known = resourceRef && (ref.namespace || isTarget) ? { ...resourceRef, namespace: ref.namespace || namespace } : undefined
  const old = conditions.filter((c: any) => isConditionStale(c, generation))
  const oldNote = staleConditionsNote(old, generation)
  return (
    <div className="card-inner">
      <div className="mb-1.5 flex flex-wrap items-center gap-2">
        {known ? <NamespacedRefBadge resourceRef={known} namespace={namespace} onNavigate={onNavigate} />
          : resourceRef ? (
            <>
              <span className="text-sm text-theme-text-primary break-all">{resourceRef.kind} {resourceRef.name}</span>
              <span className="text-xs text-theme-text-tertiary">not linked: the controller didn't report its namespace</span>
            </>
          ) : <span className="text-sm text-theme-text-secondary">unnamed</span>}
        {ref.sectionName && <span className="text-xs text-theme-text-secondary">{sectionText(resourceRef ?? ref, ref.sectionName)}</span>}
        {ref.port != null && <span className="text-xs text-theme-text-secondary">port {ref.port}</span>}
      </div>
      {ancestor.controllerName && <div className="mb-1.5 text-xs text-theme-text-tertiary break-all">Reported by {ancestor.controllerName}</div>}
      {oldNote && (
        <div className="mb-1.5 text-xs text-theme-text-tertiary">
          {old.length < conditions.length && `${old.map((c: any) => c.type).join(', ')}: `}{oldNote}
        </div>
      )}
      <ConditionsSection variant="plain" conditions={conditions} />
    </div>
  )
}
