import { useCallback, useEffect, type ReactNode } from 'react'
import { BottomDock as K8sBottomDock, DockTab, useDock, Input } from '@skyhook-io/k8s-ui'
import { useIsFeatureDisabled } from '../../context/NavCustomization'
import { TerminalTab } from './TerminalTab'
import { LogsTab } from './LogsTab'
import { WorkloadLogsTab } from './WorkloadLogsTab'
import { NodeTerminalTab } from './NodeTerminalTab'
import { LocalTerminalTab } from './LocalTerminalTab'
import { TrafficFlowListTab } from './TrafficFlowListTab'
import { WithStoredLogs } from '../logs/WithStoredLogs'
import { useOpenObserveLinks } from '../workload/useOpenObserveLinks'
import { useFlowSearch } from '../traffic/TrafficFlowListContext'
import { Search } from 'lucide-react'

function DockLogs({ kind, namespace, name, children }: { kind: string; namespace: string; name: string; children: ReactNode }) {
  const { links } = useOpenObserveLinks({ kind, namespace, name })
  return <WithStoredLogs href={links?.logs}>{children}</WithStoredLogs>
}

function renderTabContent(tab: DockTab, isActive: boolean, viewNamespaces: string[], removeTab: (id: string) => void, setTerminalContainer: (id: string, name: string) => void, trafficDisabled: boolean) {
  if (tab.type === 'terminal') {
    return (
      <TerminalTab
        namespace={tab.namespace!}
        podName={tab.podName!}
        podUID={tab.podUID}
        containerName={tab.containerName!}
        onContainerChange={name => setTerminalContainer(tab.id, name)}
        containers={tab.containers!}
        isActive={isActive}
        shell={tab.shell}
        note={tab.sessionNote}
        debugSession={tab.debugSession}
        onLeaveTerminal={() => removeTab(tab.id)}
      />
    )
  }

  if (tab.type === 'logs') {
    return (
      <DockLogs kind="pods" namespace={tab.namespace!} name={tab.podName!}>
        <LogsTab
          namespace={tab.namespace!}
          podName={tab.podName!}
          containers={tab.containers!}
          initialContainer={tab.containerName}
          initContainers={tab.initContainers}
          initialPrevious={tab.initialPrevious}
          runRequest={tab.logRequest}
        />
      </DockLogs>
    )
  }

  if (tab.type === 'workload-logs') {
    return (
      <DockLogs kind={tab.workloadKind!} namespace={tab.namespace!} name={tab.workloadName!}>
        <WorkloadLogsTab
          namespace={tab.namespace!}
          workloadKind={tab.workloadKind!}
          workloadName={tab.workloadName!}
          viewNamespaces={viewNamespaces}
        />
      </DockLogs>
    )
  }

  if (tab.type === 'node-terminal') {
    return (
      <NodeTerminalTab
        nodeName={tab.nodeName!}
        isActive={isActive}
      />
    )
  }

  if (tab.type === 'local-terminal') {
    return (
      <LocalTerminalTab tabId={tab.id} title={tab.title} intendedContext={tab.localTerminalContext} isActive={isActive} initialCommand={tab.initialCommand} />
    )
  }

  if (tab.type === 'traffic-flows') {
    return trafficDisabled ? null : <TrafficFlowListTab />
  }

  return null
}

function TrafficFlowSearchHeader() {
  const [search, setSearch] = useFlowSearch()
  return (
    <div className="flex-1 flex items-center ml-2">
      <div className="relative">
        <Search className="absolute left-1.5 top-1/2 -translate-y-1/2 w-3 h-3 text-theme-text-tertiary" />
        <Input
          value={search}
          onChange={e => setSearch(e.target.value)}
          placeholder="Filter flows..."
          className="w-48 pl-6 pr-2 py-1 text-[11px] rounded bg-theme-elevated border border-theme-border text-theme-text-primary placeholder:text-theme-text-tertiary focus:outline-none focus:ring-1 focus:ring-blue-500/50"
        />
      </div>
    </div>
  )
}

function renderTabHeaderExtra(tab: DockTab, trafficDisabled: boolean) {
  if (tab.type === 'traffic-flows') {
    return trafficDisabled ? null : <TrafficFlowSearchHeader />
  }
  return null
}

export function BottomDock({ viewNamespaces }: { viewNamespaces: string[] }) {
  const { leftOffset, tabs, removeTab, setTerminalContainer } = useDock()
  const trafficDisabled = useIsFeatureDisabled('traffic')
  useEffect(() => {
    if (!trafficDisabled) return
    for (const tab of tabs) {
      if (tab.type === 'traffic-flows') removeTab(tab.id)
    }
  }, [trafficDisabled, tabs, removeTab])
  const hasTrafficFlows = !trafficDisabled && tabs.some(t => t.type === 'traffic-flows')
  const renderContent = useCallback((tab: DockTab, isActive: boolean) => renderTabContent(tab, isActive, viewNamespaces, removeTab, setTerminalContainer, trafficDisabled), [viewNamespaces, removeTab, setTerminalContainer, trafficDisabled])
  const renderHeaderExtra = useCallback((tab: DockTab) => renderTabHeaderExtra(tab, trafficDisabled), [trafficDisabled])
  return <K8sBottomDock renderTabContent={renderContent} renderTabHeaderExtra={renderHeaderExtra} leftOffset={leftOffset} defaultHeight={hasTrafficFlows ? 300 : undefined} />
}
