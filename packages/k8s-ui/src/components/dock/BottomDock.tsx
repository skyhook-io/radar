import { useCallback, useRef, useEffect, useLayoutEffect, ReactNode } from 'react'
import { DURATION_DOCK, dockTransition } from '../../utils/animation'
import { X, ChevronDown, ChevronUp, Terminal, FileText, Trash2, Layers, Maximize2, Minimize2, Activity } from 'lucide-react'
import { clsx } from 'clsx'
import { useDock, DockTab } from './DockContext'
import { useRegisterShortcuts } from '../../hooks/useKeyboardShortcuts'
import { Tooltip } from '../ui/Tooltip'

const MIN_HEIGHT = 200
const MAX_HEIGHT_RATIO = 0.7
const MAXIMIZED_TOP_OFFSET = 48

interface BottomDockProps {
  renderTabContent: (tab: DockTab, isActive: boolean) => ReactNode
  /** Optional extra content rendered in the dock header bar (between tabs and action buttons) */
  renderTabHeaderExtra?: (tab: DockTab) => ReactNode
  /** Offset from the left edge in px — use to avoid overlapping a fixed sidebar */
  leftOffset?: number
  /** Override the default dock height in px */
  defaultHeight?: number
}

export function BottomDock({ renderTabContent, renderTabHeaderExtra, leftOffset: leftOffsetProp, defaultHeight }: BottomDockProps) {
  const { tabs, activeTabId, isExpanded, leftOffset: leftOffsetCtx, height, isMaximized, heightEases, setHeight, setMaximized, setResizing, setMounted, removeTab, setActiveTab, toggleExpanded, closeAll } = useDock()
  const leftOffset = leftOffsetProp ?? leftOffsetCtx
  const prevDefaultHeight = useRef<number | undefined>(undefined)
  useEffect(() => {
    if (defaultHeight != null && defaultHeight !== prevDefaultHeight.current) {
      setHeight(defaultHeight)
    }
    prevDefaultHeight.current = defaultHeight
  }, [defaultHeight, setHeight])
  const isDragging = useRef(false)
  const startY = useRef(0)
  const startHeight = useRef(0)

  const handleMouseDown = useCallback((e: React.MouseEvent) => {
    isDragging.current = true
    setResizing(true)
    startY.current = e.clientY
    startHeight.current = height
    document.body.style.cursor = 'ns-resize'
    document.body.style.userSelect = 'none'
  }, [height, setResizing])

  useEffect(() => {
    const handleMouseMove = (e: MouseEvent) => {
      if (!isDragging.current) return
      const maxHeight = window.innerHeight * MAX_HEIGHT_RATIO
      const newHeight = Math.min(maxHeight, Math.max(MIN_HEIGHT, startHeight.current - (e.clientY - startY.current)))
      setHeight(newHeight)
    }

    const handleMouseUp = () => {
      if (isDragging.current) {
        isDragging.current = false
        setResizing(false)
      }
      document.body.style.cursor = ''
      document.body.style.userSelect = ''
    }

    document.addEventListener('mousemove', handleMouseMove)
    document.addEventListener('mouseup', handleMouseUp)

    return () => {
      document.removeEventListener('mousemove', handleMouseMove)
      document.removeEventListener('mouseup', handleMouseUp)
      if (isDragging.current) {
        isDragging.current = false
        setResizing(false)
        document.body.style.cursor = ''
        document.body.style.userSelect = ''
      }
    }
  }, [setHeight, setResizing])

  const toggleMaximized = useCallback(() => {
    setMaximized(!isMaximized)
  }, [isMaximized, setMaximized])

  useEffect(() => {
    if (!isMaximized) return
    const handleKeyDown = (e: KeyboardEvent) => {
      if (e.key === 'Escape') setMaximized(false)
    }
    window.addEventListener('keydown', handleKeyDown)
    return () => window.removeEventListener('keydown', handleKeyDown)
  }, [isMaximized, setMaximized])

  useRegisterShortcuts([
    {
      id: 'dock-toggle-backtick',
      keys: 'Ctrl+`',
      description: 'Toggle dock',
      category: 'Dock',
      scope: 'global',
      handler: () => toggleExpanded(),
      enabled: tabs.length > 0,
    },
    {
      id: 'dock-toggle-j',
      keys: 'Cmd+J',
      description: 'Toggle dock',
      category: 'Dock',
      scope: 'global',
      handler: () => toggleExpanded(),
      enabled: tabs.length > 0,
    },
  ])

  // The page makes room for the dock in the frame it appears in.
  useLayoutEffect(() => {
    setMounted(true)
    return () => setMounted(false)
  }, [setMounted])

  if (tabs.length === 0) {
    return null
  }

  const effectiveHeight = !isExpanded ? 36 : isMaximized ? `calc(100% - ${MAXIMIZED_TOP_OFFSET}px)` : height

  return (
    <div
      className="absolute bottom-0 right-0 bg-theme-base border-t border-theme-border flex flex-col z-40 overflow-hidden"
      style={{
        height: effectiveHeight,
        left: leftOffset,
        // On the same gate as what makes room for it: a tab's default height,
        // set just after the dock appears, applies to both at once.
        transition: heightEases
          ? `${dockTransition('height')}, left ${DURATION_DOCK}ms ease-out`
          : `left ${DURATION_DOCK}ms ease-out`,
      }}
    >
      {isExpanded && !isMaximized && (
        <div
          className="absolute top-0 left-0 right-0 h-1 cursor-ns-resize hover:bg-skyhook-500/50 transition-colors"
          onMouseDown={handleMouseDown}
        />
      )}

      <div className="flex items-center h-9 px-2 bg-theme-surface border-b border-theme-border">
        <div className="flex items-center gap-1 flex-1 overflow-x-auto">
          {tabs.map(tab => (
            <TabButton
              key={tab.id}
              tab={tab}
              isActive={tab.id === activeTabId}
              onSelect={() => {
                setActiveTab(tab.id)
                if (!isExpanded) toggleExpanded()
              }}
              onClose={() => removeTab(tab.id)}
            />
          ))}
        </div>

        {/* Per-tab extra header content */}
        {renderTabHeaderExtra && activeTabId && (() => {
          const activeTab = tabs.find(t => t.id === activeTabId)
          return activeTab ? renderTabHeaderExtra(activeTab) : null
        })()}

        <div className="flex items-center gap-1 ml-2">
          {tabs.length > 1 && (
            <button
              onClick={closeAll}
              className="p-1 text-theme-text-tertiary hover:text-theme-text-primary hover:bg-theme-elevated rounded"
              title="Close all"
            >
              <Trash2 className="w-3.5 h-3.5" />
            </button>
          )}
          {isExpanded && (
            <button
              onClick={toggleMaximized}
              className="p-1 text-theme-text-tertiary hover:text-theme-text-primary hover:bg-theme-elevated rounded"
              title={isMaximized ? 'Restore (Esc)' : 'Maximize'}
            >
              {isMaximized ? (
                <Minimize2 className="w-3.5 h-3.5" />
              ) : (
                <Maximize2 className="w-3.5 h-3.5" />
              )}
            </button>
          )}
          <button
            onClick={() => { if (isMaximized) setMaximized(false); toggleExpanded() }}
            className="p-1 text-theme-text-tertiary hover:text-theme-text-primary hover:bg-theme-elevated rounded"
            title={isExpanded ? 'Collapse' : 'Expand'}
          >
            {isExpanded ? (
              <ChevronDown className="w-4 h-4" />
            ) : (
              <ChevronUp className="w-4 h-4" />
            )}
          </button>
        </div>
      </div>

      <div className="flex-1 overflow-hidden w-full relative">
        {tabs.map(tab => (
          <div
            key={tab.id}
            className={tab.id === activeTabId ? 'absolute inset-0' : 'absolute inset-0 invisible'}
          >
            {renderTabContent(tab, tab.id === activeTabId)}
          </div>
        ))}
      </div>
    </div>
  )
}

function TabButton({
  tab,
  isActive,
  onSelect,
  onClose,
}: {
  tab: DockTab
  isActive: boolean
  onSelect: () => void
  onClose: () => void
}) {
  const Icon = tab.type === 'terminal' || tab.type === 'node-terminal' || tab.type === 'local-terminal'
    ? Terminal : tab.type === 'workload-logs' ? Layers : tab.type === 'traffic-flows' ? Activity : FileText

  return (
    <div
      className={clsx(
        'flex items-center gap-1.5 px-2 py-1 rounded text-xs cursor-pointer group',
        isActive
          ? 'bg-theme-elevated text-theme-text-primary'
          : 'text-theme-text-tertiary hover:text-theme-text-primary hover:bg-theme-elevated/50'
      )}
      onClick={onSelect}
    >
      <Icon className="w-3.5 h-3.5" />
      {tab.titleTooltip ? (
        <Tooltip content={tab.titleTooltip} wrapperClassName="min-w-0">
          <span className="block truncate max-w-[120px]">{tab.title}</span>
        </Tooltip>
      ) : (
        <span className="truncate max-w-[120px]">{tab.title}</span>
      )}
      <button
        onClick={(e) => {
          e.stopPropagation()
          onClose()
        }}
        aria-label={`Close ${tab.title}`}
        className="p-0.5 rounded opacity-0 transition-opacity group-hover:opacity-100 focus-visible:opacity-100 hover:bg-theme-hover"
      >
        <X className="w-3 h-3" />
      </button>
    </div>
  )
}
