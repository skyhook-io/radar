import type { LogsRunRequest } from '@skyhook-io/k8s-ui'
import { LogsViewer } from '../logs/LogsViewer'

interface LogsTabProps {
  namespace: string
  podName: string
  containers: string[]
  initialContainer?: string
  initContainers?: string[]
  initialPrevious?: boolean
  runRequest?: LogsRunRequest
}

export function LogsTab({
  namespace,
  podName,
  containers,
  initialContainer,
  initContainers,
  initialPrevious,
  runRequest,
}: LogsTabProps) {
  return (
    <div className="h-full">
      <LogsViewer
        namespace={namespace}
        podName={podName}
        containers={containers}
        initialContainer={initialContainer}
        initContainers={initContainers}
        initialPrevious={initialPrevious}
        runRequest={runRequest}
      />
    </div>
  )
}
