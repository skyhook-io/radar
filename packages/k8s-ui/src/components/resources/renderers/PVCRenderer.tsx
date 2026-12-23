import type { ReactNode } from 'react'
import { HardDrive } from 'lucide-react'
import { clsx } from 'clsx'
import { Section, PropertyList, Property, ConditionsSection, AlertBanner, ResourceLink, useOperationalIssuesShown, type ConditionTone } from '../../ui/drawer-components'
import { Badge } from '../../ui/Badge'
import { Tooltip } from '../../ui/Tooltip'
import { resourceQuantitiesEqual } from '../../../utils/pod-resize'
import { getPVCClassChange, getPVCResize, type PVCChange } from '../../../utils/pvc-changes'
import { formatAge } from '../resource-utils'

interface PVCRendererProps {
  data: any
  onNavigate?: (ref: { kind: string; namespace: string; name: string }) => void
  /** Optional host-provided section, used for a Prometheus-derived usage gauge. */
  extraSections?: ReactNode
}

const accessModeShorthand: Record<string, string> = {
  ReadWriteOnce: 'RWO',
  ReadOnlyMany: 'ROX',
  ReadWriteMany: 'RWX',
  ReadWriteOncePod: 'RWOP',
}

function formatAccessModes(modes: string[] | undefined): string | undefined {
  if (!modes || modes.length === 0) return undefined
  return modes.map(m => accessModeShorthand[m] || m).join(', ')
}

const PROGRESS_CONDITIONS = new Set(['Resizing', 'FileSystemResizePending', 'ModifyingVolume'])
const ERROR_CONDITIONS = new Set(['ControllerResizeError', 'NodeResizeError', 'ModifyVolumeError'])

function pvcConditionTone(condition: any, changes: (PVCChange | undefined)[]): ConditionTone | undefined {
  if (condition?.type === 'Unused') return condition.status === 'False' ? 'ok' : 'unknown'
  if (PROGRESS_CONDITIONS.has(condition?.type)) return 'neutral'
  if (!ERROR_CONDITIONS.has(condition?.type)) return undefined
  if (condition.status !== 'True') return condition.status === 'False' ? 'ok' : 'unknown'
  const change = changes.find((c) => c?.failure === condition)
  if (!change) return 'neutral'
  return change.severity === 'warning' ? 'warning' : 'fail'
}

function ChangeState({ change }: { change: PVCChange }) {
  return (
    <span>
      <Badge severity={change.severity} size="sm">{change.label}</Badge>
      {change.note && <span className="mt-1 block text-xs text-theme-text-secondary">{change.note}</span>}
    </span>
  )
}

function ChangeFailedBanner({ title, change }: { title: string; change?: PVCChange }) {
  if (change?.severity !== 'error') return null
  return <AlertBanner variant="error" title={title} message={change.failure?.message || 'Kubernetes gave no reason.'} />
}

export function PVCRenderer({ data, onNavigate, extraSections }: PVCRendererProps) {
  const status = data.status || {}
  const spec = data.spec || {}
  const annotations = data.metadata?.annotations || {}
  const phase = status.phase

  // Lost is a genuine failure (bound volume disappeared). Pending is a normal
  // lifecycle state (provisioning / WaitForFirstConsumer), surfaced calmly below.
  const isLost = phase === 'Lost'
  const isPending = phase === 'Pending'

  // Provisioner info from annotations
  const provisioner = annotations['volume.kubernetes.io/storage-provisioner']
  const selectedNode = annotations['volume.kubernetes.io/selected-node']
  const bindCompleted = annotations['pv.kubernetes.io/bind-completed']
  const hasProvisionerInfo = provisioner || selectedNode || bindCompleted
  const operationalIssuesShown = useOperationalIssuesShown()
  const resize = getPVCResize(data)
  const classChange = getPVCClassChange(data)
  const allocated = status.allocatedResources?.storage
  const requestedClass = spec.volumeAttributesClassName
  const currentClass = status.currentVolumeAttributesClassName
  const unused = Array.isArray(status.conditions)
    ? status.conditions.find((condition: any) => condition?.type === 'Unused' && condition.status === 'True')
    : undefined

  return (
    <>
      {/* Problem alerts */}
      {isLost && !operationalIssuesShown && (
        <AlertBanner
          variant="error"
          title="Issues Detected"
          message="PVC has lost its bound volume"
        />
      )}

      {!operationalIssuesShown && (
        <>
          <ChangeFailedBanner title="Resize failed" change={resize} />
          <ChangeFailedBanner title="Class change failed" change={classChange} />
        </>
      )}

      {isPending && (
        <AlertBanner
          variant="info"
          title="Pending — not yet bound"
          message="A PVC stays Pending while its volume is provisioned, or for a WaitForFirstConsumer StorageClass until a Pod that mounts it is scheduled. If it stays Pending, check the StorageClass, its provisioner, and storage quota."
        />
      )}

      {unused && (
        <AlertBanner
          variant="info"
          title={unused.lastTransitionTime ? `Unused for about ${formatAge(unused.lastTransitionTime)}` : 'Unused'}
          message="No non-terminal Pod currently references this claim. Verify its retention policy and data ownership before deleting it."
        />
      )}

      <Section title="Status" icon={HardDrive}>
        <PropertyList>
          <Property
            label="Phase"
            value={
              <span className={clsx(
                phase === 'Bound' && 'text-green-400',
                phase === 'Pending' && 'text-yellow-400',
                phase === 'Lost' && 'text-red-400',
              )}>
                {phase}
              </span>
            }
          />
          <Property label="Capacity" value={status.capacity?.storage} />
          <Property label="Requested" value={spec.resources?.requests?.storage} />
          {allocated && !resourceQuantitiesEqual(allocated, status.capacity?.storage) && (
            <Property
              label={
                <Tooltip content="The size the current resize is working towards. Storage quota counts this or the request, whichever is larger." position="right">
                  <span className="border-b border-dotted border-theme-text-tertiary cursor-help">Allocated</span>
                </Tooltip>
              }
              value={allocated}
            />
          )}
          {resize && <Property label="Resize" value={<ChangeState change={resize} />} />}
          <Property label="Storage Class" value={
            spec.storageClassName ? <ResourceLink name={spec.storageClassName} kind="storageclasses" namespace="" onNavigate={onNavigate} /> : undefined
          } />
          {(requestedClass || currentClass || classChange) && (
            <Property label="Attributes Class" value={
              <span>
                <span className="break-words">{requestedClass || (classChange ? 'None' : currentClass)}</span>
                {classChange && (
                  <span className="mt-1 block">
                    <ChangeState change={classChange} />
                    {(requestedClass || '') !== (currentClass || '') && (
                      <span className="mt-1 block text-xs text-theme-text-secondary break-words">Current: {currentClass || 'none'}</span>
                    )}
                  </span>
                )}
              </span>
            } />
          )}
          <Property label="Access Modes" value={formatAccessModes(spec.accessModes)} />
          <Property label="Volume Mode" value={spec.volumeMode} />
          <Property label="Volume Name" value={
            spec.volumeName ? <ResourceLink name={spec.volumeName} kind="persistentvolumes" namespace="" onNavigate={onNavigate} /> : undefined
          } />
        </PropertyList>
      </Section>

      {hasProvisionerInfo && (
        <Section title="Provisioner Info">
          <PropertyList>
            <Property label="Provisioner" value={provisioner} />
            <Property label="Selected Node" value={selectedNode} />
            <Property label="Bind Completed" value={bindCompleted} />
          </PropertyList>
        </Section>
      )}

      {extraSections}

      <ConditionsSection conditions={status.conditions} getConditionTone={(condition) => pvcConditionTone(condition, [resize, classChange])} />
    </>
  )
}
