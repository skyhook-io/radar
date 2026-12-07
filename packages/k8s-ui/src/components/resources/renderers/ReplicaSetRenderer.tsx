import type { ReactNode } from 'react'
import { Server } from 'lucide-react'
import { Section, PropertyList, Property, LabelSelectorDisplay, ConditionsSection, AlertBanner, useOperationalIssuesShown } from '../../ui/drawer-components'

interface ReplicaSetRendererProps {
  data: any
  sourceSection?: ReactNode
}

// Extract problems from ReplicaSet status. When Operational Issues already
// owns problem presentation (e.g. grouped Pod issues on a standalone RS),
// suppress pod-readiness shortfalls while preserving RS-level condition failures
// such as ReplicaFailure (quota/admission rejections with no pods).
function getReplicaSetProblems(data: any, operationalIssuesShown = false): string[] {
  const problems: string[] = []
  const status = data.status || {}
  const spec = data.spec || {}
  const conditions = status.conditions || []

  const ready = status.readyReplicas || 0
  const desired = spec.replicas || 0
  const available = status.availableReplicas || 0

  if (!operationalIssuesShown) {
    // Check replica counts
    if (desired > 0 && ready < desired) {
      problems.push(`${desired - ready} of ${desired} pods are not ready`)
    }

    if (desired > 0 && available < desired) {
      problems.push(`${desired - available} pods are not available`)
    }
  }

  // Check conditions
  for (const cond of conditions) {
    if (cond.status === 'False' && cond.message) {
      problems.push(`${cond.type}: ${cond.message}`)
    }
    if (cond.status === 'True' && cond.type === 'ReplicaFailure' && cond.message) {
      problems.push(cond.message)
    }
  }

  return problems
}

export function ReplicaSetRenderer({ data, sourceSection }: ReplicaSetRendererProps) {
  const operationalIssuesShown = useOperationalIssuesShown()
  const ownerRef = data.metadata?.ownerReferences?.[0]
  const problems = getReplicaSetProblems(data, operationalIssuesShown)
  const hasProblems = problems.length > 0

  return (
    <>
      {/* Problems alert */}
      {hasProblems && (
        <AlertBanner variant="error" title="Issues Detected" items={problems} />
      )}

      <Section title="Status" icon={Server}>
        <PropertyList>
          <Property label="Replicas" value={`${data.status?.readyReplicas || 0}/${data.spec?.replicas || 0}`} />
          <Property label="Available" value={data.status?.availableReplicas} />
          {ownerRef && (
            <Property label="Owner" value={`${ownerRef.kind}/${ownerRef.name}`} />
          )}
          <Property label="Revision" value={data.metadata?.annotations?.['deployment.kubernetes.io/revision']} />
        </PropertyList>
      </Section>

      {sourceSection}

      <Section title="Selector">
        <LabelSelectorDisplay selector={data.spec?.selector} />
      </Section>

      <ConditionsSection conditions={data.status?.conditions} />
    </>
  )
}
