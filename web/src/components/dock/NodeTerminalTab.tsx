import { useRef, useState } from 'react'
import { NodeTerminalTab as SharedNodeTerminalTab, type NodeTerminalTabProps as SharedNodeTerminalTabProps } from '@skyhook-io/k8s-ui'
import { apiUrl, getWsUrl } from '../../api/config'
import { apiFetch, useResource } from '../../api/client'
import { connectionHeaders, useCurrentConnectionId, useOpenedConnection, withConnectionParam } from '../../api/connectionBinding'
import { readErrorBody } from '../../api/httpErrors'
import { useCanExec } from '../../contexts/CapabilitiesContext'
import { NodeGpuDebugHints, gpuDebugHintState } from './NodeGpuDebugHints'

interface NodeTerminalTabProps {
  nodeName: string
  isActive?: boolean
}

export function NodeTerminalTab({ nodeName, isActive }: NodeTerminalTabProps) {
  const connection = useOpenedConnection()
  // After a cluster switch the tab still talks to the cluster it opened on, so
  // the current cluster's node (possibly a same-named one) must not drive the hints.
  const currentConnection = useCurrentConnectionId()
  const retired = connection !== undefined && currentConnection !== connection
  const canExec = useCanExec()
  const [shellFailed, setShellFailed] = useState(false)
  const createAttempt = useRef(0)
  const { data: node } = useResource<any>('nodes', '', nodeName, undefined, { enabled: !retired })
  const createNodeDebugPod = async (name: string) => {
    // Only the latest attempt speaks for the shell; an abandoned one can settle later.
    const attempt = ++createAttempt.current
    try {
      const response = await apiFetch(apiUrl(`/nodes/${encodeURIComponent(name)}/debug`), {
        method: 'POST',
        headers: { 'Content-Type': 'application/json', ...connectionHeaders(connection) },
        body: JSON.stringify({}),
      })
      if (!response.ok) {
        const err = await readErrorBody(response)
        throw new Error(err.error || `HTTP ${response.status}`)
      }
      const pod = await response.json()
      if (attempt === createAttempt.current) setShellFailed(false)
      return pod
    } catch (err) {
      if (attempt === createAttempt.current) setShellFailed(true)
      throw err
    }
  }

  const cleanupNodeDebugPod: SharedNodeTerminalTabProps['cleanupNodeDebugPod'] = async (name, pod) => {
    const query = new URLSearchParams({ namespace: pod.namespace, podName: pod.podName, uid: pod.uid })
    try {
      const response = await apiFetch(apiUrl(`/nodes/${encodeURIComponent(name)}/debug?${query}`), {
        method: 'DELETE',
        keepalive: true,
      })
      if (!response.ok) throw new Error(`HTTP ${response.status}`)
    } catch (err) {
      console.warn(`[NodeTerminal] Failed to cleanup debug pod for node ${name}:`, err)
    }
  }

  const createSession = async (namespace: string, podName: string, containerName: string) => ({
    wsUrl: withConnectionParam(getWsUrl(`/pods/${encodeURIComponent(namespace)}/${encodeURIComponent(podName)}/exec?container=${encodeURIComponent(containerName)}`), connection),
  })

  return (
    <div className="h-full flex flex-col">
      <NodeGpuDebugHints state={retired || shellFailed ? 'hidden' : gpuDebugHintState(node, canExec)} />
      <div className="flex-1 min-h-0">
        <SharedNodeTerminalTab
          nodeName={nodeName}
          isActive={isActive}
          createNodeDebugPod={createNodeDebugPod}
          cleanupNodeDebugPod={cleanupNodeDebugPod}
          createSession={createSession}
        />
      </div>
    </div>
  )
}
