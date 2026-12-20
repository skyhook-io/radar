import { createElement, useMemo, useState } from 'react'
import { clsx } from 'clsx'
import {
  ArrowRight,
  Box,
  ChevronDown,
  ChevronRight,
  ExternalLink,
  Network,
} from 'lucide-react'
import { Badge, Tooltip, TruncatedText } from '@skyhook-io/k8s-ui'
import { getTopologyIcon } from '@skyhook-io/k8s-ui/utils/resource-icons'
import { useTopology } from '../../../api/client'
import type { ArchNode } from '../architectureTypes'
import {
  buildComponentK8sAnatomy,
  distinctNamespacesForSeeds,
  seedsForArchNode,
  type K8sAnatomyItem,
  type K8sAnatomyPod,
} from './archK8sScope'
import { statusDotClass } from './constants'

const INITIAL_VISIBLE_PODS = 3
const INITIAL_VISIBLE_CONFIG = 6

function AnatomyResourceRow({
  item,
  emphasize = false,
  onOpen,
}: {
  item: K8sAnatomyItem
  emphasize?: boolean
  onOpen: () => void
}) {
  const metaParts: string[] = [item.shortKind]
  if (item.variant) metaParts.push(item.variant)
  if (item.subtitle) metaParts.push(item.subtitle)

  return (
    <button
      type="button"
      onClick={onOpen}
      className={clsx(
        'group w-full flex items-center justify-between gap-2 px-2 py-1.5 rounded-md text-left transition-colors',
        emphasize
          ? 'bg-theme-surface border border-theme-border/90 hover:border-skyhook-500/60 hover:bg-theme-hover'
          : 'hover:bg-theme-hover',
      )}
    >
      <div className="flex items-center gap-2 min-w-0 flex-1">
        {createElement(getTopologyIcon(item.kind), {
          className: 'w-3.5 h-3.5 text-theme-text-tertiary shrink-0',
        })}
        <div className="min-w-0 flex-1">
          <div className="flex items-center gap-1.5 min-w-0">
            <TruncatedText
              text={item.name}
              className="text-[11px] font-medium text-theme-text-primary"
            />
          </div>
          <div className="text-[10px] text-theme-text-tertiary truncate">
            {metaParts.join(' · ')}
          </div>
        </div>
      </div>

      <div className="flex items-center gap-1.5 shrink-0">
        {item.replicas && (
          <span className="inline-flex items-center gap-1 px-1.5 py-0.5 rounded bg-theme-well border border-theme-border-subtle text-[10px] font-mono tabular-nums text-theme-text-secondary">
            <span className={clsx('h-1.5 w-1.5 rounded-full shrink-0', statusDotClass(item.status))} />
            {item.replicas}
          </span>
        )}
        {!item.replicas && (item.status === 'degraded' || item.status === 'unhealthy') && (
          <span className={clsx('h-1.5 w-1.5 rounded-full shrink-0', statusDotClass(item.status))} />
        )}
        <ExternalLink className="w-3 h-3 text-theme-text-tertiary opacity-55 group-hover:opacity-100 transition-opacity shrink-0" />
      </div>
    </button>
  )
}

function AnatomyPodRow({
  pod,
  onOpen,
}: {
  pod: K8sAnatomyPod
  onOpen: () => void
}) {
  const detail = pod.statusIssue
    ? pod.statusIssue
    : pod.terminating
      ? 'Terminating'
      : pod.phase || ''
  const restartBadge =
    typeof pod.restarts === 'number' && pod.restarts > 0 ? `${pod.restarts}r` : null

  return (
    <button
      type="button"
      onClick={onOpen}
      className="group w-full flex items-center justify-between gap-2 px-2 py-1 rounded-md hover:bg-theme-hover text-left transition-colors"
    >
      <div className="flex items-center gap-1.5 min-w-0 flex-1">
        <span className={clsx('h-1.5 w-1.5 rounded-full shrink-0', statusDotClass(pod.status))} />
        <TruncatedText
          text={pod.name}
          className="text-[11px] font-mono text-theme-text-primary"
        />
      </div>
      <div className="flex items-center gap-1.5 shrink-0">
        {detail && (
          <span
            className={clsx(
              'text-[10px] truncate max-w-[92px]',
              pod.status === 'unhealthy'
                ? 'text-red-500 font-medium'
                : pod.status === 'degraded'
                  ? 'text-amber-500 font-medium'
                  : 'text-theme-text-tertiary',
            )}
          >
            {detail}
          </span>
        )}
        {restartBadge && (
          <span className="text-[10px] font-mono tabular-nums text-amber-500">
            {restartBadge}
          </span>
        )}
        <ExternalLink className="w-2.5 h-2.5 text-theme-text-tertiary opacity-0 group-hover:opacity-100 transition-opacity shrink-0" />
      </div>
    </button>
  )
}

export function ArchK8sAnatomySection({
  node,
  onOpenResourceDrawer,
  onInspectK8sGraph,
}: {
  node: ArchNode
  onOpenResourceDrawer: (
    kind: string,
    namespace: string | undefined,
    name: string,
    group?: string,
  ) => void
  onInspectK8sGraph?: (node: ArchNode) => void
}) {
  const [expandedPodsNodeId, setExpandedPodsNodeId] = useState<string | null>(null)
  const [expandedConfigNodeId, setExpandedConfigNodeId] = useState<string | null>(null)
  const showAllPods = expandedPodsNodeId === node.id
  const showAllConfig = expandedConfigNodeId === node.id

  const seeds = useMemo(() => seedsForArchNode(node), [node])
  const seedNamespaces = useMemo(() => distinctNamespacesForSeeds(seeds), [seeds])

  const { data: topology, isLoading } = useTopology(seedNamespaces, 'resources', {
    enabled: seeds.length > 0,
    includeReplicaSets: false,
  })

  const anatomy = useMemo(() => buildComponentK8sAnatomy(node, topology), [node, topology])

  const podCounts = useMemo(() => {
    if (anatomy.pods.length > 0) {
      let healthy = 0
      let degraded = 0
      let unhealthy = 0
      for (const p of anatomy.pods) {
        if (p.status === 'unhealthy') unhealthy++
        else if (p.status === 'degraded') degraded++
        else if (p.status === 'healthy') healthy++
      }
      return { total: anatomy.pods.length, healthy, degraded, unhealthy }
    }
    if (anatomy.podSummary) return anatomy.podSummary
    return null
  }, [anatomy.pods, anatomy.podSummary])

  if (seeds.length === 0) return null

  const hasRuntimeOrConfig =
    anatomy.pods.length > 0 ||
    anatomy.podSummary !== null ||
    anatomy.configAndPolicy.length > 0

  const runtimeDotClass =
    podCounts && podCounts.unhealthy > 0
      ? 'bg-red-500'
      : podCounts && podCounts.degraded > 0
        ? 'bg-amber-500'
        : podCounts && podCounts.healthy > 0
          ? 'bg-emerald-500'
          : 'bg-slate-400'

  const visiblePods = showAllPods
    ? anatomy.pods
    : anatomy.pods.slice(0, INITIAL_VISIBLE_PODS)
  const hiddenPodCount = Math.max(0, anatomy.pods.length - visiblePods.length)

  const visibleConfig = showAllConfig
    ? anatomy.configAndPolicy
    : anatomy.configAndPolicy.slice(0, INITIAL_VISIBLE_CONFIG)
  const hiddenConfigCount = Math.max(0, anatomy.configAndPolicy.length - visibleConfig.length)

  return (
    <div className="space-y-2">
      <div className="flex items-center justify-between gap-2">
        <div className="flex items-center gap-1.5 min-w-0">
          <span className="text-[11px] font-medium text-theme-text-secondary whitespace-nowrap">
            K8s Resources
          </span>
          {anatomy.totalCount > 0 && (
            <Badge tone="structural" size="sm">
              {anatomy.totalCount}
            </Badge>
          )}
          {isLoading && !topology && (
            <span className="text-[10px] text-theme-text-tertiary truncate">Loading…</span>
          )}
        </div>
        {onInspectK8sGraph && (
          <Tooltip
            content={`Open Resources view scoped strictly to ${node.name}'s Services, Pods, Routes, and Config`}
            position="left"
          >
            <button
              type="button"
              onClick={() => onInspectK8sGraph(node)}
              className="inline-flex items-center gap-1 px-2 py-1 rounded-md border border-skyhook-500/45 bg-skyhook-600/10 hover:border-skyhook-500/75 hover:bg-skyhook-600/18 text-[11px] font-medium text-accent-text transition-colors whitespace-nowrap shrink-0"
            >
              <Network className="w-3 h-3 shrink-0" />
              <span>Inspect K8s Graph</span>
              <ArrowRight className="w-3 h-3 shrink-0" />
            </button>
          </Tooltip>
        )}
      </div>

      {/* Structured 3-tier K8s mini-tree: Routing -> Workload -> Runtime & Config */}
      <div className="rounded-lg border border-theme-border bg-theme-well/60 p-2 space-y-2.5">
        {anatomy.routing.length > 0 && (
          <div className="space-y-1">
            <div className="flex items-center gap-1.5 px-0.5">
              <span className="h-1.5 w-1.5 rounded-full bg-indigo-500 shrink-0" />
              <span className="text-[10px] font-semibold uppercase tracking-wider text-theme-text-tertiary">
                Routing
              </span>
            </div>
            <div className="ml-0.5 pl-2 border-l border-theme-border space-y-0.5">
              {anatomy.routing.map((item) => (
                <AnatomyResourceRow
                  key={item.id}
                  item={item}
                  emphasize={Boolean(item.isSeed)}
                  onOpen={() =>
                    onOpenResourceDrawer(item.kind, item.namespace || undefined, item.name, item.group)
                  }
                />
              ))}
            </div>
          </div>
        )}

        {anatomy.workloads.length > 0 && (
          <div className="space-y-1">
            <div className="flex items-center gap-1.5 px-0.5">
              <span className="h-1.5 w-1.5 rounded-full bg-skyhook-500 shrink-0" />
              <span className="text-[10px] font-semibold uppercase tracking-wider text-theme-text-tertiary">
                Workload
              </span>
            </div>
            <div className="ml-0.5 pl-2 border-l border-theme-border space-y-1">
              {anatomy.workloads.map((item) => (
                <AnatomyResourceRow
                  key={item.id}
                  item={item}
                  emphasize={Boolean(item.isSeed)}
                  onOpen={() =>
                    onOpenResourceDrawer(item.kind, item.namespace || undefined, item.name, item.group)
                  }
                />
              ))}
            </div>
          </div>
        )}

        {hasRuntimeOrConfig && (
          <div className="space-y-1">
            <div className="flex items-center gap-1.5 px-0.5">
              <span className={clsx('h-1.5 w-1.5 rounded-full shrink-0', runtimeDotClass)} />
              <span className="text-[10px] font-semibold uppercase tracking-wider text-theme-text-tertiary">
                Runtime &amp; Config
              </span>
            </div>
            <div className="ml-0.5 pl-2 border-l border-theme-border space-y-1">
              {podCounts && (
                <div className="space-y-0.5">
                  <div className="flex items-center justify-between gap-2 px-2 py-0.5 text-[10px]">
                    <span className="inline-flex items-center gap-1.5 font-medium text-theme-text-secondary">
                      <Box className="w-3 h-3 text-theme-text-tertiary shrink-0" />
                      Pods ({podCounts.total})
                    </span>
                    <span className="text-theme-text-tertiary tabular-nums">
                      {podCounts.unhealthy > 0 ? (
                        <span className="text-red-500 font-medium">
                          {podCounts.unhealthy} unhealthy
                        </span>
                      ) : podCounts.degraded > 0 ? (
                        <span className="text-amber-500 font-medium">
                          {podCounts.degraded} degraded
                        </span>
                      ) : (
                        `${podCounts.healthy}/${podCounts.total} healthy`
                      )}
                    </span>
                  </div>

                  {visiblePods.length > 0 && (
                    <div className="space-y-0.5">
                      {visiblePods.map((pod) => (
                        <AnatomyPodRow
                          key={pod.id}
                          pod={pod}
                          onOpen={() =>
                            onOpenResourceDrawer('Pod', pod.namespace || undefined, pod.name)
                          }
                        />
                      ))}
                      {(hiddenPodCount > 0 || showAllPods) && anatomy.pods.length > INITIAL_VISIBLE_PODS && (
                        <button
                          type="button"
                          onClick={() =>
                            setExpandedPodsNodeId((prev) => (prev === node.id ? null : node.id))
                          }
                          className="w-full flex items-center gap-1 px-2 py-1 rounded-md text-[10px] font-medium text-accent-text hover:bg-theme-hover transition-colors"
                        >
                          {showAllPods ? (
                            <>
                              <ChevronDown className="w-3 h-3 shrink-0" />
                              Show fewer pods
                            </>
                          ) : (
                            <>
                              <ChevronRight className="w-3 h-3 shrink-0" />
                              Show {hiddenPodCount} more {hiddenPodCount === 1 ? 'pod' : 'pods'}
                            </>
                          )}
                        </button>
                      )}
                    </div>
                  )}
                </div>
              )}

              {visibleConfig.length > 0 && (
                <div className="space-y-0.5 pt-0.5">
                  {visibleConfig.map((item) => (
                    <AnatomyResourceRow
                      key={item.id}
                      item={item}
                      onOpen={() =>
                        onOpenResourceDrawer(
                          item.kind,
                          item.namespace || undefined,
                          item.name,
                          item.group,
                        )
                      }
                    />
                  ))}
                  {(hiddenConfigCount > 0 || showAllConfig) &&
                    anatomy.configAndPolicy.length > INITIAL_VISIBLE_CONFIG && (
                      <button
                        type="button"
                        onClick={() =>
                          setExpandedConfigNodeId((prev) => (prev === node.id ? null : node.id))
                        }
                        className="w-full flex items-center gap-1 px-2 py-1 rounded-md text-[10px] font-medium text-accent-text hover:bg-theme-hover transition-colors"
                      >
                        {showAllConfig ? (
                          <>
                            <ChevronDown className="w-3 h-3 shrink-0" />
                            Show fewer objects
                          </>
                        ) : (
                          <>
                            <ChevronRight className="w-3 h-3 shrink-0" />
                            Show {hiddenConfigCount} more{' '}
                            {hiddenConfigCount === 1 ? 'object' : 'objects'}
                          </>
                        )}
                      </button>
                    )}
                </div>
              )}
            </div>
          </div>
        )}
      </div>
    </div>
  )
}
