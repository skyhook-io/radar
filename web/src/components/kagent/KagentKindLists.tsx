import type { KindListProps } from '../../integrations/resourceHost'
import { refToSelectedResource } from '../../utils/navigation'
import { useConnection } from '../../context/ConnectionContext'
import { useCapabilities, useRadarFeature } from '../../api/client'
import { useKagentWorkspace, type KagentRef } from '../../api/kagent'
import { useWorkspaceNavigate } from '../workspace/useWorkspaceNavigate'
import { RefreshFailedNotice, ScreenBody } from '../workspace/layout'
import { KagentAgentsTable, KagentMCPServers, KagentModels } from './KagentLists'
import { CoverageNotice, KagentGate, useKagentRuntime } from './shared'
import { kagentPath } from './routes'

function KagentKindList({ screen, namespaces, onInspect }: KindListProps & { screen: 'agents' | 'mcpservers' | 'models' }) {
  const feature = useRadarFeature('kagentWorkspace')
  const { isPending: checking } = useCapabilities()
  const query = useKagentWorkspace(namespaces)
  const runtime = useKagentRuntime(namespaces, screen === 'agents')
  const navigate = useWorkspaceNavigate()
  const { connection } = useConnection()
  const onOpen = (ref: KagentRef) => {
    const path = kagentPath(ref, connection.context)
    if (path) navigate(path)
    else onInspect(refToSelectedResource(ref))
  }
  return (
    <KagentGate
      support={feature.support}
      checking={checking}
      loading={query.isPending}
      error={query.error && !query.data ? query.error : undefined}
      installed={query.data?.installed}
    >
      {query.data && (
        <ScreenBody>
          <RefreshFailedNotice queries={[query]} />
          <CoverageNotice coverage={query.data.coverage} />
          {screen === 'agents' ? (
            <KagentAgentsTable data={query.data} runtime={runtime} onOpen={onOpen} />
          ) : screen === 'mcpservers' ? (
            <KagentMCPServers data={query.data} onOpen={onOpen} />
          ) : (
            <KagentModels data={query.data} onOpen={onOpen} />
          )}
        </ScreenBody>
      )}
    </KagentGate>
  )
}

export function KagentAgentsKindList(props: KindListProps) {
  return <KagentKindList {...props} screen="agents" />
}

export function KagentMCPServersKindList(props: KindListProps) {
  return <KagentKindList {...props} screen="mcpservers" />
}

export function KagentModelsKindList(props: KindListProps) {
  return <KagentKindList {...props} screen="models" />
}
