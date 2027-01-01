import { createContext, useContext, useState, useCallback, useRef, useEffect, ReactNode } from 'react'
import { dockTransition } from '../../utils/animation'

export type DockTabType = 'terminal' | 'logs' | 'workload-logs' | 'node-terminal' | 'local-terminal' | 'traffic-flows'

export interface DockTab {
  id: string
  type: DockTabType
  title: string
  titleTooltip?: string
  // Common app context (optional — app-specific, used by tab content components)
  orgId?: string
  clusterId?: string
  clusterName?: string
  // Terminal / logs props
  namespace?: string
  podName?: string
  podUID?: string
  containerName?: string
  containers?: string[]
  /** Logs: open on History, read from the log store (Loki). */
  history?: boolean
  /** Logs: which of `containers` are init containers, labelled in the selector. */
  initContainers?: string[]
  /** Terminal: run this command instead of a shell (one argv element, e.g. "psql"). */
  shell?: string
  /** Terminal: a short line shown in the toolbar, e.g. what the session is connected to. */
  sessionNote?: string
  /** Terminal: the host's cluster connection when the tab opened. A tab from
   *  another connection is never reused, so reopening a terminal after that
   *  connection closed gives a fresh tab. */
  connectionId?: string
  /** An already-created debug container. Reconnects use the reviewed connection. */
  debugSession?: { connectionId?: string; apiBase: string; podUID: string; image: string }
  // Workload logs props
  workloadKind?: string
  workloadName?: string
  // Node terminal props
  nodeName?: string
  // Local terminal props
  initialCommand?: string
  localTerminalContext?: string
}

export interface DockContextValue {
  tabs: DockTab[]
  activeTabId: string | null
  isExpanded: boolean
  leftOffset: number
  height: number
  isMaximized: boolean
  isResizing: boolean
  /** The dock is on screen: it has tabs and its code has loaded. */
  isShown: boolean
  /** Its height eases from here on. The frame it appears in is a step. */
  heightEases: boolean
  addTab: (tab: Omit<DockTab, 'id'>) => string
  setTabTitle: (id: string, title: string, titleTooltip?: string) => void
  setTerminalContainer: (id: string, name: string) => void
  removeTab: (id: string) => void
  setActiveTab: (id: string) => void
  toggleExpanded: () => void
  setExpanded: (expanded: boolean) => void
  setLeftOffset: (offset: number) => void
  setHeight: (height: number) => void
  setMaximized: (maximized: boolean) => void
  setResizing: (resizing: boolean) => void
  setMounted: (mounted: boolean) => void
  closeAll: () => void
}

const DockContext = createContext<DockContextValue | null>(null)

let tabIdCounter = 0

const DOCK_DEFAULT_HEIGHT = 400
const DOCK_COLLAPSED_HEIGHT = 36

function matchesDockTab(t: DockTab, tabData: Omit<DockTab, 'id'>): boolean {
  if (t.type !== tabData.type) return false
  // Include orgId + clusterId so same-named pods/workloads on different clusters don't deduplicate
  if (t.orgId !== tabData.orgId || t.clusterId !== tabData.clusterId) return false
  if (t.type === 'workload-logs') {
    return t.namespace === tabData.namespace &&
           t.workloadKind === tabData.workloadKind &&
           t.workloadName === tabData.workloadName
  }
  if (t.type === 'node-terminal') {
    return t.nodeName === tabData.nodeName
  }
  if (t.type === 'local-terminal') {
    return false // Allow multiple local terminals
  }
  if (t.type === 'traffic-flows') {
    return true // Singleton — always reuse existing tab
  }
  if (t.podUID !== tabData.podUID || t.connectionId !== tabData.connectionId ||
      t.debugSession?.podUID !== tabData.debugSession?.podUID ||
      t.debugSession?.connectionId !== tabData.debugSession?.connectionId ||
      t.debugSession?.apiBase !== tabData.debugSession?.apiBase) return false
  return t.namespace === tabData.namespace &&
         t.podName === tabData.podName &&
         t.containerName === tabData.containerName &&
         t.shell === tabData.shell &&
         !!t.history === !!tabData.history
}

/** `connectionId` reports the host's current cluster connection; Pod terminal tabs record it. */
export function DockProvider({ children, connectionId }: { children: ReactNode; connectionId?: () => string | undefined }) {
  const [tabs, setTabs] = useState<DockTab[]>([])
  const [activeTabId, setActiveTabId] = useState<string | null>(null)
  const [isExpanded, setIsExpanded] = useState(false)
  const [leftOffset, setLeftOffset] = useState(0)
  const [height, setHeight] = useState(DOCK_DEFAULT_HEIGHT)
  const [isMaximized, setIsMaximized] = useState(false)
  const [isResizing, setIsResizing] = useState(false)
  const [mounted, setMounted] = useState(false)
  const isShown = mounted && tabs.length > 0
  const [settled, setSettled] = useState(false)
  useEffect(() => {
    if (!isShown) return
    // Two frames: the first paints it, and the page beside it, in place.
    let frame = requestAnimationFrame(() => {
      frame = requestAnimationFrame(() => setSettled(true))
    })
    return () => {
      cancelAnimationFrame(frame)
      setSettled(false)
    }
  }, [isShown])
  // Keep a ref to the latest tabs for deduplication without stale-closure issues
  const tabsRef = useRef<DockTab[]>(tabs)
  useEffect(() => { tabsRef.current = tabs }, [tabs])

  const addTab = useCallback((requested: Omit<DockTab, 'id'>) => {
    const tabData = requested.type === 'terminal' && connectionId ? { ...requested, connectionId: connectionId() } : requested
    const existingTab = tabsRef.current.find(tab => matchesDockTab(tab, tabData))

    if (existingTab) {
      if (tabData.type === 'terminal' && tabData.sessionNote !== undefined) {
        setTabs(prev => prev.map(tab => tab.id === existingTab.id ? { ...tab, sessionNote: tabData.sessionNote } : tab))
      }
      setActiveTabId(existingTab.id)
      setIsExpanded(true)
      return existingTab.id
    }

    const id = `dock-tab-${++tabIdCounter}`
    const newTab: DockTab = { ...tabData, id }

    setTabs(prev => [...prev, newTab])
    setActiveTabId(id)
    setIsExpanded(true)

    return id
  }, [connectionId])

  const removeTab = useCallback((id: string) => {
    setTabs(prev => {
      const newTabs = prev.filter(t => t.id !== id)

      if (activeTabId === id && newTabs.length > 0) {
        setActiveTabId(newTabs[newTabs.length - 1].id)
      } else if (newTabs.length === 0) {
        setActiveTabId(null)
        setIsExpanded(false)
      }

      return newTabs
    })
  }, [activeTabId])

  const setTabTitle = useCallback((id: string, title: string, titleTooltip?: string) => {
    setTabs(prev => prev.map(tab => tab.id === id ? { ...tab, title, titleTooltip } : tab))
  }, [])

  const setTerminalContainer = useCallback((id: string, name: string) => {
    const tab = tabsRef.current.find(item => item.id === id)
    if (!tab || tab.type !== 'terminal' || tab.shell || tab.debugSession || tab.containerName === name) return
    const target = { ...tab, containerName: name }
    const existing = tabsRef.current.find(item => matchesDockTab(item, target))
    if (existing) {
      setActiveTabId(existing.id)
      return
    }
    setTabs(prev => prev.map(item => {
      if (item.id !== id) return item
      const title = item.title === `${item.podName}/${item.containerName}` ? `${item.podName}/${name}` : item.title
      return { ...item, containerName: name, title }
    }))
  }, [])

  const setActiveTab = useCallback((id: string) => {
    setActiveTabId(id)
  }, [])

  const toggleExpanded = useCallback(() => {
    setIsExpanded(prev => !prev)
  }, [])

  const closeAll = useCallback(() => {
    setTabs([])
    setActiveTabId(null)
    setIsExpanded(false)
  }, [])

  return (
    <DockContext.Provider value={{
      tabs,
      activeTabId,
      isExpanded,
      leftOffset,
      height,
      isMaximized,
      isResizing,
      isShown,
      heightEases: settled && isShown && !isResizing,
      addTab,
      setTabTitle,
      setTerminalContainer,
      removeTab,
      setActiveTab,
      toggleExpanded,
      setExpanded: setIsExpanded,
      setLeftOffset,
      setHeight,
      setMaximized: setIsMaximized,
      setResizing: setIsResizing,
      setMounted,
      closeAll,
    }}>
      {children}
    </DockContext.Provider>
  )
}

export function useDock() {
  const context = useContext(DockContext)
  if (!context) {
    throw new Error('useDock must be used within a DockProvider')
  }
  return context
}

/**
 * Whether the dock's content is on screen. A collapsed dock keeps its tabs
 * mounted and the selected one still reports itself active. Safe without a
 * DockProvider ancestor (treated as shown).
 */
export function useDockContentVisible(): boolean {
  return useContext(DockContext)?.isExpanded ?? true
}

/**
 * Reserved vertical space at the bottom of the viewport for the dock, in px.
 * Drawers and main-content spacers subtract this so they don't sit behind the dock.
 * Maximized returns 0 — the dock covers everything by design. So does a dock whose
 * code is still loading: there is nothing to make room for yet.
 *
 * Safe to call without a DockProvider ancestor (returns 0) — the shared
 * @skyhook/k8s-ui package exports drawers that may be consumed without a dock.
 */
export function useDockReservedHeight(): number {
  const context = useContext(DockContext)
  if (!context) return 0
  const { isShown, isExpanded, isMaximized, height } = context
  if (!isShown) return 0
  // Order matches BottomDock's effectiveHeight: collapsed tab bar wins over
  // maximized so the (maximized=true, expanded=false) state — reachable by
  // Cmd+J / Ctrl+` while maximized — still reserves the 36px tab bar height.
  if (!isExpanded) return DOCK_COLLAPSED_HEIGHT
  if (isMaximized) return 0
  return height
}

/**
 * Inline transition for the property that holds useDockReservedHeight(), so that
 * edge moves with the dock's. None while the dock is dragged, or when it comes or
 * goes, which it does in one frame.
 */
export function useDockInsetTransition(property: string): string {
  const context = useContext(DockContext)
  return context?.heightEases ? dockTransition(property) : `${property} 0ms`
}

// Convenience hooks for adding specific tab types

export function useOpenTerminal() {
  const { addTab, setTabTitle } = useDock()

  return (opts: {
    namespace: string
    podName: string
    podUID?: string
    containerName: string
    containers: string[]
    orgId?: string
    clusterId?: string
    clusterName?: string
    shell?: string
    sessionNote?: string
    debugSession?: DockTab['debugSession']
    title?: string
  }) => {
    const id = addTab({
      type: 'terminal',
      title: opts.title ?? `${opts.podName}/${opts.containerName}`,
      namespace: opts.namespace,
      podName: opts.podName,
      containerName: opts.containerName,
      containers: opts.containers,
      podUID: opts.podUID,
      shell: opts.shell,
      sessionNote: opts.sessionNote,
      debugSession: opts.debugSession,
      orgId: opts.orgId,
      clusterId: opts.clusterId,
      clusterName: opts.clusterName,
    })
    if (opts.title !== undefined) setTabTitle(id, opts.title)
  }
}

export function useOpenLogs() {
  const { addTab } = useDock()

  return (opts: {
    namespace: string
    podName: string
    containers: string[]
    containerName?: string
    initContainers?: string[]
    orgId?: string
    clusterId?: string
    clusterName?: string
    /** Open on History (logs from Loki), e.g. for a pod that is gone. */
    history?: boolean
  }) => {
    const title = (opts.containerName
      ? `${opts.podName}/${opts.containerName}`
      : opts.podName) + (opts.history ? ' (history)' : '')

    addTab({
      type: 'logs',
      title,
      namespace: opts.namespace,
      podName: opts.podName,
      containerName: opts.containerName,
      containers: opts.containers,
      history: opts.history,
      initContainers: opts.initContainers,
      orgId: opts.orgId,
      clusterId: opts.clusterId,
      clusterName: opts.clusterName,
    })
  }
}

export function useOpenWorkloadLogs() {
  const { addTab } = useDock()

  return (opts: {
    namespace: string
    workloadKind: string
    workloadName: string
    orgId?: string
    clusterId?: string
    clusterName?: string
  }) => {
    addTab({
      type: 'workload-logs',
      title: `${opts.workloadName} logs`,
      namespace: opts.namespace,
      workloadKind: opts.workloadKind,
      workloadName: opts.workloadName,
      orgId: opts.orgId,
      clusterId: opts.clusterId,
      clusterName: opts.clusterName,
    })
  }
}

export function useOpenNodeTerminal() {
  const { addTab } = useDock()

  return (opts: {
    nodeName: string
    orgId?: string
    clusterId?: string
    clusterName?: string
  }) => {
    addTab({
      type: 'node-terminal',
      title: `node: ${opts.nodeName}`,
      nodeName: opts.nodeName,
      orgId: opts.orgId,
      clusterId: opts.clusterId,
      clusterName: opts.clusterName,
    })
  }
}

export function useOpenLocalTerminal() {
  const { addTab } = useDock()

  return (opts?: { initialCommand?: string; title?: string }) => {
    addTab({
      type: 'local-terminal',
      title: opts?.title || 'Terminal',
      initialCommand: opts?.initialCommand,
    })
  }
}
