import { TimelineSwimlanes as TimelineSwimlanesUI, type TimelineSwimlanesProps } from '@skyhook-io/k8s-ui'
import { useWorkspaceNavigate } from '../workspace/useWorkspaceNavigate'
import { useHasLimitedAccess } from '../../contexts/CapabilitiesContext'

// Thin radar/web host wrapper over the shared k8s-ui TimelineSwimlanes: injects
// the RBAC capability flag (radar's CapabilitiesContext) and router-based
// navigation for GitOps lane labels. The presentational component lives in
// @skyhook-io/k8s-ui so Radar Hub can reuse it fed by its own (tunnel) data.
export function TimelineSwimlanes(props: Omit<TimelineSwimlanesProps, 'hasLimitedAccess' | 'onNavigatePath'>) {
  const navigate = useWorkspaceNavigate()
  const hasLimitedAccess = useHasLimitedAccess()
  return <TimelineSwimlanesUI {...props} hasLimitedAccess={hasLimitedAccess} onNavigatePath={navigate} />
}
