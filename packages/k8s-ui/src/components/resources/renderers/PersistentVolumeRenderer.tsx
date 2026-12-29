import { HardDrive, Link, Database, Server } from 'lucide-react'
import type { ResourceRef } from '../../../types'
import { clsx } from 'clsx'
import { Section, PropertyList, Property, ConditionsSection, AlertBanner, ResourceLink, useOperationalIssuesShown } from '../../ui/drawer-components'
import { TimeValue } from '../../ui/ScheduleValue'

interface PersistentVolumeRendererProps {
  data: any
  onNavigate?: (ref: ResourceRef) => void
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

export function PersistentVolumeRenderer({ data, onNavigate }: PersistentVolumeRendererProps) {
  const status = data.status || {}
  const spec = data.spec || {}
  const phase = status.phase

  const claimRef = spec.claimRef
  const csi = spec.csi
  const nodeAffinity = spec.nodeAffinity

  // Problem detection
  const isFailed = phase === 'Failed'
  const isReleased = phase === 'Released'
  const operationalIssuesShown = useOperationalIssuesShown()

  return (
    <>
      {/* Problem alerts */}
      {isFailed && !operationalIssuesShown && (
        <AlertBanner
          variant="error"
          title="Reclaim failed"
          message={status.message || 'Kubernetes gave no reason.'}
        />
      )}

      {isReleased && (
        <AlertBanner
          variant="warning"
          title="Issues Detected"
          message="PV is released but not yet available or reclaimed"
        />
      )}

      {/* Status */}
      <Section title="Status" icon={HardDrive}>
        <PropertyList>
          <Property
            label="Phase"
            value={
              <span>
                <span className={clsx(
                  (phase === 'Bound' || phase === 'Available') && 'text-green-400',
                  phase === 'Released' && 'text-yellow-400',
                  phase === 'Failed' && 'text-red-400',
                )}>
                  {phase}
                </span>
                {isFailed && (
                  <span className="mt-1 block text-xs text-theme-text-secondary">
                    Kubernetes couldn't clean up this volume after its claim was deleted. The disk may still exist in your storage system.
                  </span>
                )}
              </span>
            }
          />
          <Property label="Phase Changed" value={<TimeValue timestamp={status.lastPhaseTransitionTime} fallback="Not reported" />} />
          <Property label="Message" value={isFailed && !operationalIssuesShown ? undefined : status.message} />
          <Property label="Capacity" value={spec.capacity?.storage} />
          <Property label="Access Modes" value={formatAccessModes(spec.accessModes)} />
          <Property label="Volume Mode" value={spec.volumeMode} />
          <Property
            label="Reclaim Policy"
            value={
              spec.persistentVolumeReclaimPolicy ? (
                <span className={clsx(
                  spec.persistentVolumeReclaimPolicy === 'Delete' && 'text-red-400',
                  spec.persistentVolumeReclaimPolicy === 'Retain' && 'text-green-400',
                )}>
                  {spec.persistentVolumeReclaimPolicy}
                </span>
              ) : undefined
            }
          />
          <Property label="Storage Class" value={
            spec.storageClassName ? <ResourceLink name={spec.storageClassName} kind="storageclasses" namespace="" onNavigate={onNavigate} /> : undefined
          } />
          <Property label="Attributes Class" value={spec.volumeAttributesClassName && (
            <ResourceLink name={spec.volumeAttributesClassName} kind="volumeattributesclasses" group="storage.k8s.io" onNavigate={onNavigate} />
          )} />
        </PropertyList>
      </Section>

      {/* Claim Reference */}
      {claimRef && (
        <Section title="Claim" icon={Link}>
          <PropertyList>
            <Property label="Namespace" value={claimRef.namespace} />
            <Property label="Name" value={
              claimRef.name ? <ResourceLink name={claimRef.name} kind="persistentvolumeclaims" namespace={claimRef.namespace || ''} onNavigate={onNavigate} /> : undefined
            } />
            <Property label="UID" value={claimRef.uid} />
          </PropertyList>
        </Section>
      )}

      {/* CSI */}
      {csi && (
        <Section title="CSI" icon={Database}>
          <PropertyList>
            <Property label="Driver" value={csi.driver} />
            <Property label="Volume Handle" value={csi.volumeHandle} />
            <Property label="FS Type" value={csi.fsType} />
          </PropertyList>
        </Section>
      )}

      {/* Node Affinity */}
      {nodeAffinity?.required?.nodeSelectorTerms && nodeAffinity.required.nodeSelectorTerms.length > 0 && (
        <Section title="Node Affinity" icon={Server}>
          <div className="space-y-2">
            {nodeAffinity.required.nodeSelectorTerms.map((term: any, termIdx: number) => (
              <div key={termIdx} className="space-y-1">
                {term.matchExpressions?.map((expr: any, exprIdx: number) => (
                  <div key={exprIdx} className="flex flex-wrap gap-1">
                    <span className="badge bg-theme-elevated text-theme-text-secondary">
                      {expr.key} {expr.operator} {expr.values?.join(', ')}
                    </span>
                  </div>
                ))}
              </div>
            ))}
          </div>
        </Section>
      )}

      {/* Conditions */}
      <ConditionsSection conditions={status.conditions} />
    </>
  )
}
