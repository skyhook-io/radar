import { Fragment } from 'react'
import { Cpu, HardDrive, Monitor, Network } from 'lucide-react'
import type { ResourceRef } from '../../../types'
import { formatMemoryBytes } from '../../../utils/format'
import { healthToSeverity } from '../../../utils/badge-colors'
import { issueReasonLabel } from '../../../utils/issue-reason-labels'
import { Badge } from '../../ui/Badge'
import { AlertBanner, ConditionsSection, Property, PropertyList, ResourceLink, Section, useOperationalIssuesShown } from '../../ui/drawer-components'
import {
  KUBEVIRT_GROUP,
  getGuestOS,
  getKubeVirtConditionTone,
  getKubeVirtCPU,
  getKubeVirtDisks,
  getKubeVirtMemory,
  getKubeVirtNetworks,
  getVirtualMachineInstanceStatus,
  getVirtualMachineStatus,
  getVMISpec,
  getVMRunStrategy,
  isKubeVirtFailing,
  objects,
  type KubeVirtStatus,
} from '../resource-utils-kubevirt'

interface Props { data: any; onNavigate?: (ref: ResourceRef) => void }

const findCondition = (data: any, type: string): any => objects(data.status?.conditions).find(c => c.type === type)

function FailureBanner({ status }: { status: KubeVirtStatus }) {
  if (useOperationalIssuesShown() || !isKubeVirtFailing(status) || !status.reason) return null
  return <AlertBanner
    variant={status.level === 'unhealthy' ? 'error' : 'warning'}
    title={issueReasonLabel(status.reason)}
    message={status.message && <span className="break-words">{status.message}</span>}
  />
}

const statusBadge = (status: KubeVirtStatus) => <Badge severity={healthToSeverity(status.level)}>{status.text}</Badge>

function ComputeSection({ data }: { data: any }) {
  const { domain, architecture } = getVMISpec(data)
  const { instancetype, preference } = data.spec ?? {}
  const cpu = getKubeVirtCPU(data)
  const memory = getKubeVirtMemory(data)
  const unset = instancetype ? 'Set by the instancetype' : 'Not set'
  return <Section title="Compute" icon={Cpu} defaultExpanded>
    <PropertyList>
      <Property label="Instancetype" value={instancetype?.name} />
      <Property label="Preference" value={preference?.name} />
      <Property label="vCPUs" value={cpu ? String(cpu.vcpus) : unset} />
      <Property label="CPU topology" value={cpu?.topology} />
      <Property label="CPU model" value={domain?.cpu?.model} />
      <Property label="Memory" value={memory ? formatMemoryBytes(memory) : unset} />
      <Property label="Architecture" value={architecture} />
      <Property label="Machine type" value={data.status?.machine?.type ?? domain?.machine?.type} />
    </PropertyList>
  </Section>
}

function DisksSection({ data, onNavigate }: Props) {
  const disks = getKubeVirtDisks(data)
  const namespace = data.metadata?.namespace ?? ''
  const templates = new Set(objects(data.spec?.dataVolumeTemplates).map(t => t.metadata?.name))
  return <Section title={`Disks (${disks.length})`} icon={HardDrive} defaultExpanded>
    {disks.length === 0 ? <p className="text-sm text-theme-text-secondary">No disks in the spec</p> : <div className="space-y-2">
      {disks.map(disk => <div key={disk.name} className="card-inner text-sm">
        <div className="flex flex-wrap items-center gap-x-2">
          <span className="font-medium text-theme-text-primary">{disk.name}</span>
          <span className="text-theme-text-tertiary">
            {[disk.device ?? 'Not attached as a disk', disk.target, disk.bootOrder && `boot order ${disk.bootOrder}`].filter(Boolean).join(' · ')}
          </span>
        </div>
        <div className="break-words text-theme-text-secondary">
          {disk.source}{disk.refs?.map((ref, i) => <Fragment key={ref.name}>{i > 0 ? ', ' : ' '}<ResourceLink {...ref} namespace={namespace} onNavigate={onNavigate} />
            {ref.kind === 'DataVolume' && templates.has(ref.name) && ', from a template in this virtual machine'}</Fragment>)}
        </div>
      </div>)}
    </div>}
  </Section>
}

function NetworksSection({ data }: { data: any }) {
  const networks = getKubeVirtNetworks(data)
  const podNetworkAdded = getVMISpec(data).domain?.devices?.autoattachPodInterface !== false
  return <Section title={`Networks (${networks.length})`} icon={Network} defaultExpanded>
    {networks.length === 0 ? <p className="text-sm text-theme-text-secondary">
      {podNetworkAdded ? 'None in the spec. KubeVirt uses the pod network by default.' : 'No networks'}
    </p> : <div className="space-y-2">
      {networks.map((n, i) => <div key={`${n.name}-${i}`} className="card-inner text-sm">
        <div className="flex flex-wrap items-center gap-x-2">
          <span className="font-medium text-theme-text-primary">{n.name}</span>
          <span className="text-theme-text-tertiary">{[n.network, n.binding, n.model].filter(Boolean).join(' · ')}</span>
        </div>
        {(n.ips.length > 0 || n.mac) && <div className="break-words font-mono text-xs text-theme-text-secondary">{[...n.ips, n.mac].filter(Boolean).join(' · ')}</div>}
      </div>)}
    </div>}
  </Section>
}

export function VirtualMachineRenderer({ data, onNavigate }: Props) {
  const status = getVirtualMachineStatus(data)
  const restart = findCondition(data, 'RestartRequired')
  const { name, namespace = '' } = data.metadata ?? {}
  return <>
    <FailureBanner status={status} />
    {restart?.status === 'True' && <AlertBanner variant="info" title="Restart needed to apply spec changes" message={restart.message} />}
    <Section title="Virtual Machine" icon={Monitor} defaultExpanded>
      <PropertyList>
        <Property label="Status" value={statusBadge(status)} />
        <Property label="Run strategy" value={getVMRunStrategy(data) ?? 'Not set'} />
        <Property label="Instance" value={data.status?.created === true
          ? <ResourceLink name={name} kind="VirtualMachineInstance" group={KUBEVIRT_GROUP} namespace={namespace} onNavigate={onNavigate} />
          : data.status ? 'None' : 'Not reported'} />
      </PropertyList>
    </Section>
    <ComputeSection data={data} />
    <DisksSection data={data} onNavigate={onNavigate} />
    <NetworksSection data={data} />
    <ConditionsSection conditions={objects(data.status?.conditions)} getConditionTone={c => getKubeVirtConditionTone(status, c)} />
  </>
}

export function VirtualMachineInstanceRenderer({ data, onNavigate }: Props) {
  const status = getVirtualMachineInstanceStatus(data)
  const { nodeName } = data.status ?? {}
  const agent = findCondition(data, 'AgentConnected')?.status
  return <>
    <FailureBanner status={status} />
    <Section title="Virtual Machine Instance" icon={Monitor} defaultExpanded>
      <PropertyList>
        <Property label="Status" value={statusBadge(status)} />
        <Property label="Node" value={nodeName ? <ResourceLink name={nodeName} kind="Node" onNavigate={onNavigate} /> : data.status ? 'Not assigned' : 'Not reported'} />
        <Property label="Guest agent" value={agent === 'True' ? 'Connected' : agent === 'False' ? 'Not connected' : 'Not reported'} />
        <Property label="Guest OS" value={getGuestOS(data) ?? (agent === 'True' ? 'Not reported' : 'Not reported, needs the guest agent')} />
      </PropertyList>
    </Section>
    <ComputeSection data={data} />
    <DisksSection data={data} onNavigate={onNavigate} />
    <NetworksSection data={data} />
    <ConditionsSection conditions={objects(data.status?.conditions)} getConditionTone={c => getKubeVirtConditionTone(status, c)} />
  </>
}
