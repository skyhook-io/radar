import { Fragment, type ReactNode } from 'react'
import { Globe, Clock, Radio, Network } from 'lucide-react'
import { Section, PropertyList, Property, KeyValueBadgeList, CopyHandler, AlertBanner, ResourceLink, useOperationalIssuesShown } from '../../ui/drawer-components'
import { describeMetalLBAnnouncementGap, getMetalLBServicePools, type MetalLBAnnouncements } from '../resource-utils-metallb'
import type { ResourceRef } from '../../../types'

export interface ServicePortRenderProps {
  namespace: string
  serviceName: string
  port: number
  protocol: string
  name?: string
  appProtocol?: string
}

interface ServiceRendererProps {
  data: any
  onCopy: CopyHandler
  copied: string | null
  endpointSlices?: any[]
  endpointSlicesLoading?: boolean
  endpointSlicesEnabled?: boolean
  endpointSlicesError?: string
  endpointSlicesTruncated?: boolean
  /** DaemonSets that explain an empty Service: no node currently matches them. */
  idleDaemonSets?: string[]
  /** The nodes MetalLB reports for this Service. Omit when the host doesn't read them. */
  metalLBAnnouncements?: { data?: MetalLBAnnouncements; loading?: boolean; error?: string }
  onNavigate?: (ref: ResourceRef) => void
  renderPortAction?: (props: ServicePortRenderProps) => ReactNode
  renderPortPanel?: (props: ServicePortRenderProps) => ReactNode
}

function endpointSliceAddressCount(slice: any): number {
  return (slice.endpoints || []).reduce((total: number, endpoint: any) => total + (endpoint.addresses?.length || 0), 0)
}

function endpointSliceReadyCount(slice: any): number {
  return (slice.endpoints || []).filter((endpoint: any) => endpoint?.conditions?.ready !== false).length
}

function endpointSliceReadyClass(ready: number, total: number): string {
  if (total === 0) return 'status-unknown'
  if (ready === total) return 'status-healthy'
  if (ready > 0) return 'status-degraded'
  return 'status-unhealthy'
}

function MetalLBSection({ service, announcements, onNavigate }: {
  service: any
  announcements: ServiceRendererProps['metalLBAnnouncements']
  onNavigate?: (ref: ResourceRef) => void
}) {
  const { requested, assigned } = getMetalLBServicePools(service)
  if (!requested && !assigned && !announcements) return null
  const { data, loading, error } = announcements ?? {}
  return (
    <Section title="MetalLB" icon={Network} defaultExpanded>
      <PropertyList>
        {requested && requested !== assigned && <Property label="Requested pool" value={requested} />}
        {assigned && <Property label="Address pool" value={assigned} />}
        {data?.items.map((a) => (
          <Property
            key={`${a.mode}/${a.node}`}
            label={a.mode === 'bgp' ? 'Advertised over BGP by' : 'Announced by'}
            value={<>
              <ResourceLink kind="nodes" name={a.node} onNavigate={onNavigate} />
              {a.interfaces?.length ? ` on ${a.interfaces.join(', ')}` : ''}
              {a.peers?.length ? ` to ${a.peers.join(', ')}` : ''}
            </>}
          />
        ))}
      </PropertyList>
      {announcements && (
        <div className="mt-2 space-y-1 text-xs text-theme-text-tertiary">
          {loading && <div>Loading announcing nodes…</div>}
          {error && <div>Couldn't read which node announces this Service: {error}</div>}
          {data && data.items.length === 0 && data.gaps.length === 0 && <div>MetalLB hasn't reported a node for this Service.</div>}
          {data?.gaps.map((gap) => <div key={gap.mode}>{describeMetalLBAnnouncementGap(gap)}</div>)}
          {data?.truncated && <div>More nodes report this Service than are shown.</div>}
          {data?.items.some((a) => a.mode === 'bgp') && <div>BGP nodes and peers are as configured. MetalLB doesn't report whether the sessions are up.</div>}
        </div>
      )}
    </Section>
  )
}

export function ServiceRenderer({ data, onCopy, copied, endpointSlices, endpointSlicesLoading, endpointSlicesEnabled, endpointSlicesError, endpointSlicesTruncated, idleDaemonSets, metalLBAnnouncements, onNavigate, renderPortAction, renderPortPanel }: ServiceRendererProps) {
  const spec = data.spec || {}
  const ports = spec.ports || []
  const lbIngress = data.status?.loadBalancer?.ingress || []
  const namespace = data.metadata?.namespace

  const isLoadBalancer = spec.type === 'LoadBalancer'
  const isExternalName = spec.type === 'ExternalName'
  const operationalIssuesShown = useOperationalIssuesShown()
  const lbPending = isLoadBalancer && lbIngress.length === 0
  const hasNoSelector = !spec.selector || Object.keys(spec.selector).length === 0

  return (
    <>
      {/* LoadBalancer pending warning */}
      {lbPending && !operationalIssuesShown && (
        <AlertBanner
          variant="warning"
          icon={Clock}
          title="Load Balancer Pending"
          message="External IP/hostname has not been assigned yet. This may take a few minutes. Check Events below if provisioning is stuck."
        />
      )}

      {/* No selector warning (manual endpoints) */}
      {hasNoSelector && !isExternalName && (
        <AlertBanner
          variant="info"
          title="No Pod Selector"
          message="This service has no selector — endpoints must be managed manually or by an external controller."
        />
      )}

      {idleDaemonSets && idleDaemonSets.length > 0 && (
        <AlertBanner
          variant="info"
          title="No matching nodes"
          message={<>
            No node matches {idleDaemonSets.length === 1 ? 'DaemonSet ' : 'DaemonSets '}
            {idleDaemonSets.map((name, i) => (
              <Fragment key={name}>
                {i > 0 && ', '}
                <ResourceLink name={name} kind="daemonsets" group="apps" namespace={namespace} onNavigate={onNavigate} />
              </Fragment>
            ))}
            , so this Service has no endpoints. That's normal if the cluster has no such nodes. Otherwise check the node selector, affinity and tolerations.
          </>}
        />
      )}

      <Section title="Service" icon={Globe}>
        <PropertyList>
          <Property label="Type" value={spec.type || 'ClusterIP'} />
          {isExternalName ? (
            <Property label="External Name" value={spec.externalName} copyable onCopy={onCopy} copied={copied} />
          ) : (
            <Property label="Cluster IP" value={spec.clusterIP} copyable onCopy={onCopy} copied={copied} />
          )}
          {spec.externalIPs?.length > 0 && (
            <Property label="External IPs" value={spec.externalIPs.join(', ')} copyable onCopy={onCopy} copied={copied} />
          )}
          {lbIngress.map((ing: any, i: number) => (
            <Property
              key={i}
              label={lbIngress.length > 1 ? `Load Balancer ${i + 1}` : 'Load Balancer'}
              value={ing.ip || ing.hostname}
              copyable
              onCopy={onCopy}
              copied={copied}
            />
          ))}
          {lbPending && <Property label="Load Balancer" value="Pending" />}
          <Property label="Session Affinity" value={spec.sessionAffinity} />
          <Property label="External Traffic" value={spec.externalTrafficPolicy} />
          <Property label="Internal Traffic" value={spec.internalTrafficPolicy} />
          {spec.ipFamilyPolicy && <Property label="IP Family Policy" value={spec.ipFamilyPolicy} />}
          {spec.ipFamilies?.length > 0 && <Property label="IP Families" value={spec.ipFamilies.join(', ')} />}
        </PropertyList>
      </Section>

      {isLoadBalancer && <MetalLBSection service={data} announcements={metalLBAnnouncements} onNavigate={onNavigate} />}

      {ports.length > 0 && (
        <Section title="Ports" defaultExpanded contentClassName="">
          <ServicePortCards service={data} renderPortAction={renderPortAction} renderPortPanel={renderPortPanel} />
        </Section>
      )}

      {spec.selector && (
        <Section title="Selector">
          <KeyValueBadgeList items={spec.selector} />
        </Section>
      )}

      {!isExternalName && (hasNoSelector || endpointSlicesEnabled) && (
        <Section title="EndpointSlices" icon={Radio} defaultExpanded contentClassName="">
          {endpointSlicesLoading ? (
            <div className="text-sm text-theme-text-tertiary">Loading EndpointSlices…</div>
          ) : endpointSlicesError ? (
            <AlertBanner variant="warning" title="EndpointSlice inventory unavailable" message={endpointSlicesError} />
          ) : endpointSlices && endpointSlices.length > 0 ? (
            <div className="space-y-2">
              {endpointSlices.map((slice: any) => {
                const sliceName = slice.metadata?.name
                const endpoints = slice.endpoints || []
                const ready = endpointSliceReadyCount(slice)
                const addresses = endpointSliceAddressCount(slice)
                return (
                  <button
                    key={slice.metadata?.uid || sliceName}
                    type="button"
                    className="card-inner w-full text-left hover:bg-theme-hover transition-colors"
                    onClick={() => onNavigate?.({
                      kind: 'EndpointSlice',
                      group: 'discovery.k8s.io',
                      namespace,
                      name: sliceName,
                    })}
                  >
                    <div className="flex items-center justify-between gap-3">
                      <div className="min-w-0">
                        <div className="text-sm font-medium text-theme-text-primary truncate">{sliceName}</div>
                        <div className="text-xs text-theme-text-tertiary mt-0.5">{slice.addressType || 'Unknown'} address type</div>
                      </div>
                      <div className="flex flex-wrap items-center justify-end gap-1.5 shrink-0">
                        <span className={`badge-sm ${endpointSliceReadyClass(ready, endpoints.length)}`}>{ready}/{endpoints.length} ready</span>
                        <span className="badge-sm bg-theme-elevated text-theme-text-secondary border border-theme-border">{addresses} addresses</span>
                      </div>
                    </div>
                  </button>
                )
              })}
              {endpointSlicesTruncated && (
                <div className="text-xs text-theme-text-tertiary">Showing the first {endpointSlices.length} EndpointSlices.</div>
              )}
            </div>
          ) : (
            <div className="text-sm text-theme-text-tertiary">No EndpointSlices found for this Service.</div>
          )}
        </Section>
      )}
    </>
  )
}

export function ServicePortCards({
  service,
  renderPortAction,
  renderPortPanel,
}: {
  service: any
  renderPortAction?: (props: ServicePortRenderProps) => ReactNode
  renderPortPanel?: (props: ServicePortRenderProps) => ReactNode
}) {
  const ports = service?.spec?.ports || []
  const namespace = service?.metadata?.namespace || ''
  const serviceName = service?.metadata?.name || ''
  return (
    <div className="space-y-2">
      {ports.map((port: any, i: number) => {
        const props: ServicePortRenderProps = {
          namespace,
          serviceName,
          port: port.port,
          protocol: port.protocol || 'TCP',
          name: port.name,
          appProtocol: port.appProtocol,
        }
        return (
          <div key={`${serviceName}-${port.name || i}-${port.port}-${port.protocol || 'TCP'}`} className="card-inner text-sm">
            <div className="flex items-center justify-between gap-2">
              <div className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-0.5">
                <span className="font-medium text-theme-text-primary">{port.name || `port-${i + 1}`}</span>
                <span className="text-xs text-theme-text-tertiary">{port.protocol || 'TCP'}</span>
                <span className="font-mono text-xs text-theme-text-secondary">
                  {port.port}{port.targetPort != null && port.targetPort !== port.port ? ` → ${port.targetPort}` : ''}
                  {port.nodePort ? ` (NodePort: ${port.nodePort})` : ''}
                </span>
              </div>
              <div className="flex shrink-0 items-center gap-2">
                {renderPortAction?.(props)}
              </div>
            </div>
            {renderPortPanel?.(props)}
          </div>
        )
      })}
    </div>
  )
}
