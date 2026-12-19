import { MarkerType, type Edge, type Node } from '@xyflow/react'
import type { ELK, ElkNode } from 'elkjs/lib/elk.bundled.js'
import type { ArchDomain, ArchEdge, ArchNode } from '../architectureTypes'
import {
  DOMAIN_PAD_BOTTOM,
  DOMAIN_PAD_TOP,
  DOMAIN_PAD_X,
  FAST_ELK_NODE_THRESHOLD,
  MIN_DOMAIN_W,
  NODE_H,
  NODE_W,
  formatEdgeLabel,
  isHotObservedEdge,
  nodeWidth,
  observedEdgeColor,
  observedEdgeWidth,
} from './constants'
import type { DomainBoxGeometry } from './semanticZoom'

let bundledElkPromise: Promise<ELK> | null = null
let layoutWorker: Worker | null = null
let workerIdleTimer: ReturnType<typeof setTimeout> | null = null
let workerDisabled = false
let nextRequestId = 0
const pendingWorkerRequests = new Map<
  number,
  { resolve: (result: ElkNode) => void; reject: (err: Error) => void; timer: ReturnType<typeof setTimeout> }
>()
const WORKER_LAYOUT_TIMEOUT_MS = 20_000
const WORKER_IDLE_TIMEOUT_MS = 30_000

function loadBundledElk(): Promise<ELK> {
  bundledElkPromise ??= import('elkjs/lib/elk.bundled.js')
    .then(({ default: ELKImpl }) => new ELKImpl({ algorithms: ['layered'] }))
    .catch((err) => {
      bundledElkPromise = null
      throw err
    })
  return bundledElkPromise
}

function destroyLayoutWorker(): void {
  if (workerIdleTimer !== null) {
    clearTimeout(workerIdleTimer)
    workerIdleTimer = null
  }
  if (layoutWorker) {
    const worker = layoutWorker
    layoutWorker = null
    worker.onmessage = null
    worker.onerror = null
    worker.onmessageerror = null
    worker.terminate()
  }
}

function failWorkerRequests(reason: string): void {
  workerDisabled = true
  destroyLayoutWorker()
  const pending = Array.from(pendingWorkerRequests.values())
  pendingWorkerRequests.clear()
  for (const entry of pending) {
    clearTimeout(entry.timer)
    entry.reject(new Error(reason))
  }
}

function scheduleWorkerIdleTeardown(): void {
  if (workerIdleTimer !== null) clearTimeout(workerIdleTimer)
  if (!layoutWorker || pendingWorkerRequests.size > 0) return
  workerIdleTimer = setTimeout(() => {
    workerIdleTimer = null
    if (pendingWorkerRequests.size === 0) destroyLayoutWorker()
  }, WORKER_IDLE_TIMEOUT_MS)
}

function getLayoutWorker(): Worker | null {
  if (workerDisabled || typeof Worker === 'undefined') return null
  if (layoutWorker) return layoutWorker
  try {
    const worker = new Worker(new URL('./archLayout.worker.ts', import.meta.url), { type: 'module' })
    worker.onmessage = (e: MessageEvent<{ requestId: number; result?: ElkNode; error?: string }>) => {
      if (layoutWorker !== worker) return
      const { requestId, result, error } = e.data ?? {}
      const entry = pendingWorkerRequests.get(requestId)
      if (!entry) return
      pendingWorkerRequests.delete(requestId)
      clearTimeout(entry.timer)
      if (error || !result) {
        entry.reject(new Error(error || 'ELK worker returned an empty layout'))
      } else {
        entry.resolve(result)
      }
      if (pendingWorkerRequests.size === 0) scheduleWorkerIdleTeardown()
    }
    worker.onerror = () => {
      if (layoutWorker !== worker) return
      failWorkerRequests('ELK worker failed to load')
    }
    worker.onmessageerror = () => {
      if (layoutWorker !== worker) return
      failWorkerRequests('ELK worker message error')
    }
    layoutWorker = worker
    return worker
  } catch {
    workerDisabled = true
    return null
  }
}

async function runElkLayout(graph: ElkNode): Promise<ElkNode> {
  const worker = getLayoutWorker()
  if (worker) {
    if (workerIdleTimer !== null) {
      clearTimeout(workerIdleTimer)
      workerIdleTimer = null
    }
    try {
      return await new Promise<ElkNode>((resolve, reject) => {
        const requestId = ++nextRequestId
        const timer = setTimeout(() => {
          if (pendingWorkerRequests.delete(requestId)) {
            failWorkerRequests('ELK worker layout timed out')
            reject(new Error('ELK worker layout timed out'))
          }
        }, WORKER_LAYOUT_TIMEOUT_MS)
        pendingWorkerRequests.set(requestId, { resolve, reject, timer })
        worker.postMessage({ requestId, graph })
      })
    } catch {
      // If the worker failed to boot or timed out (e.g. non-Vite bundler or strict CSP),
      // transparently retry on the shared bundled main-thread engine.
      if (!workerDisabled) {
        failWorkerRequests('ELK worker layout failed')
      }
    }
  }
  const fallback = await loadBundledElk()
  return fallback.layout(graph)
}

async function layoutSingleGraph(
  nodes: ArchNode[],
  edges: ArchEdge[],
): Promise<Map<string, { x: number; y: number }>> {
  const nodeIds = new Set(nodes.map((n) => n.id))
  const validEdges = edges.filter((e) => nodeIds.has(e.source) && nodeIds.has(e.target))

  // Instant O(N) fast-path for edge-free domains (common for small/standalone namespaces):
  // avoids spawning dozens of ELK passes on 50+ namespace clusters while keeping tidy grids.
  if (validEdges.length === 0) {
    const layerOrder: Record<string, number> = { entry: 0, service: 1, worker: 2, data: 3, external: 4, platform: 5 }
    const sorted = [...nodes].sort(
      (a, b) => (layerOrder[a.layer] ?? 9) - (layerOrder[b.layer] ?? 9) || a.name.localeCompare(b.name),
    )
    const positions = new Map<string, { x: number; y: number }>()
    const cols = Math.min(3, Math.max(1, Math.ceil(Math.sqrt(sorted.length))))
    const colWidths = Array.from({ length: cols }, () => NODE_W)
    for (let i = 0; i < sorted.length; i++) {
      const c = i % cols
      colWidths[c] = Math.max(colWidths[c], nodeWidth(sorted[i]))
    }
    const colX: number[] = []
    let cx = 0
    for (let c = 0; c < cols; c++) {
      colX.push(cx)
      cx += colWidths[c] + 36
    }
    for (let i = 0; i < sorted.length; i++) {
      const r = Math.floor(i / cols)
      const c = i % cols
      positions.set(sorted[i].id, { x: colX[c], y: r * (NODE_H + 32) })
    }
    return positions
  }

  // Pin only Entry (left), Data (right), and External (far right), letting ELK
  // place intermediate Services and Workers naturally by call depth!
  const elkNodes: ElkNode[] = nodes.map((n) => {
    const layoutOptions: Record<string, string> = {}
    if (n.layer === 'entry' || n.badges?.includes('edge-entry')) {
      layoutOptions['elk.layered.layering.layerConstraint'] = 'FIRST'
    } else if (n.layer === 'external') {
      layoutOptions['elk.layered.layering.layerConstraint'] = 'LAST'
    } else if (n.layer === 'data') {
      // If any external node exists, put data slightly before LAST via partition
      layoutOptions['elk.partitioning.partition'] = '3'
    } else if (n.layer === 'service' || n.layer === 'worker') {
      layoutOptions['elk.partitioning.partition'] = '1'
    }
    return {
      id: n.id,
      width: nodeWidth(n),
      height: NODE_H,
      layoutOptions,
    }
  })

  // Adaptive ELK placement: NETWORK_SIMPLEX looks sharpest on <=36 nodes (<50ms),
  // while BRANDES_KOEPF + thoroughness=1 avoids super-cubic blowup on larger domains
  // (~50x faster: 160 nodes in ~100ms instead of ~5s).
  const useFastPlacement = nodes.length > FAST_ELK_NODE_THRESHOLD
  const elkGraph: ElkNode = {
    id: 'root',
    layoutOptions: {
      'elk.algorithm': 'layered',
      'elk.direction': 'RIGHT',
      'elk.edgeRouting': 'ORTHOGONAL',
      'elk.spacing.nodeNode': '36',
      'elk.layered.spacing.nodeNodeBetweenLayers': '128',
      'elk.layered.spacing.edgeNodeBetweenLayers': '36',
      'elk.layered.nodePlacement.strategy': useFastPlacement ? 'BRANDES_KOEPF' : 'NETWORK_SIMPLEX',
      'elk.layered.crossingMinimization.strategy': 'LAYER_SWEEP',
      ...(useFastPlacement ? { 'elk.layered.thoroughness': '1' } : {}),
      'elk.partitioning.activate': 'true',
      'elk.separateConnectedComponents': 'true',
      'elk.spacing.componentComponent': '44',
    },
    children: elkNodes,
    edges: validEdges.map((e) => ({
      id: e.id,
      sources: [e.source],
      targets: [e.target],
    })),
  }

  const laid = await runElkLayout(elkGraph)
  const positions = new Map<string, { x: number; y: number }>()
  for (const child of laid.children ?? []) {
    positions.set(child.id, { x: child.x ?? 0, y: child.y ?? 0 })
  }
  return positions
}

export async function computeGroupedLayout(
  visibleNodes: ArchNode[],
  visibleEdges: ArchEdge[],
  domains: ArchDomain[],
  focusedDomainId: string | null,
  onFocusDomain: (id: string) => void,
  quietEdgeIds?: Set<string>,
): Promise<{
  rfNodes: Node[]
  rfEdges: Edge[]
  domainGeometries: DomainBoxGeometry[]
  nodeToDomainId: Map<string, string>
}> {
  const layoutEdges =
    quietEdgeIds && quietEdgeIds.size > 0
      ? visibleEdges.filter((e) => !quietEdgeIds.has(e.id))
      : visibleEdges
  const byId = new Map(visibleNodes.map((n) => [n.id, n]))
  // Only use domain container boxes when multiple domains exist AND they aren't mostly
  // 1-node scraps (e.g. a cross-domain Ego neighborhood touching 20 namespaces).
  const activeDomainCount = domains.filter((d) => d.nodeIds.some((id) => byId.has(id))).length
  const useDomainBoxes =
    !focusedDomainId &&
    activeDomainCount > 1 &&
    visibleNodes.length / activeDomainCount >= 1.8

  const rfNodes: Node[] = []
  const domainGeometries: DomainBoxGeometry[] = []
  const nodeToDomainId = new Map<string, string>()

  if (!useDomainBoxes) {
    const pos = await layoutSingleGraph(visibleNodes, layoutEdges)
    for (const n of visibleNodes) {
      const p = pos.get(n.id) ?? { x: 0, y: 0 }
      rfNodes.push({
        id: n.id,
        type: 'archComponent',
        position: p,
        data: { arch: n, dimmed: false, highlighted: false, selected: false },
      })
    }
  } else {
    // Two-phase layout: pre-index internal edges per domain in O(N + E), lay out
    // domains concurrently (pipelined to the ELK Web Worker, with edge-free domains
    // taking the synchronous grid fast-path), then pack domain containers.
    const assignedIds = new Set<string>()
    const activeDomains: Array<{ domain: ArchDomain; nodes: ArchNode[] }> = []
    for (const d of domains) {
      const dNodes = d.nodeIds.map((id) => byId.get(id)).filter((n): n is ArchNode => !!n)
      if (dNodes.length === 0) continue
      for (const n of dNodes) {
        assignedIds.add(n.id)
        nodeToDomainId.set(n.id, d.id)
      }
      activeDomains.push({ domain: d, nodes: dNodes })
    }

    const internalEdgesByDomain = new Map<string, ArchEdge[]>()
    for (const e of layoutEdges) {
      const sDom = nodeToDomainId.get(e.source)
      if (sDom && sDom === nodeToDomainId.get(e.target)) {
        let list = internalEdgesByDomain.get(sDom)
        if (!list) {
          list = []
          internalEdgesByDomain.set(sDom, list)
        }
        list.push(e)
      }
    }

    const domainBoxes = await Promise.all(
      activeDomains.map(async ({ domain: d, nodes: dNodes }) => {
        const dEdges = internalEdgesByDomain.get(d.id) ?? []
        const relPos = await layoutSingleGraph(dNodes, dEdges)
        let minX = Infinity
        let minY = Infinity
        let maxX = -Infinity
        let maxY = -Infinity
        for (const n of dNodes) {
          const p = relPos.get(n.id) ?? { x: 0, y: 0 }
          minX = Math.min(minX, p.x)
          minY = Math.min(minY, p.y)
          maxX = Math.max(maxX, p.x + nodeWidth(n))
          maxY = Math.max(maxY, p.y + NODE_H)
        }
        if (!Number.isFinite(minX)) {
          minX = 0
          minY = 0
          maxX = NODE_W
          maxY = NODE_H
        }
        // Normalize relative coords inside box padding
        const norm = new Map<string, { x: number; y: number }>()
        for (const n of dNodes) {
          const p = relPos.get(n.id) ?? { x: 0, y: 0 }
          norm.set(n.id, {
            x: p.x - minX + DOMAIN_PAD_X,
            y: p.y - minY + DOMAIN_PAD_TOP,
          })
        }
        return {
          domain: d,
          nodes: dNodes,
          relPos: norm,
          width: Math.max(MIN_DOMAIN_W, maxX - minX + DOMAIN_PAD_X * 2),
          height: maxY - minY + DOMAIN_PAD_TOP + DOMAIN_PAD_BOTTOM,
        }
      }),
    )

    // General Left-to-Right macro layout across domain containers & External nodes:
    // Because every card flows Left -> Right (incoming handle left, outgoing handle right),
    // any domain or external service called by another domain (e.g. staging -> redis,
    // prod -> clickhouse -> AWS S3) is placed in a column to the RIGHT of its callers
    // and vertically aligned to the average Y of those callers.
    const extras = visibleNodes.filter((n) => !assignedIds.has(n.id))
    const extraIdSet = new Set(extras.map((n) => n.id))

    // Count directed macro edges between domains (and domain -> extras) using ALL visible
    // edges — including quiet shared-service edges — so shared hub domains and data stores
    // stay ranked to the RIGHT of their callers instead of drifting left or into the standalone grid.
    const domPairWeight = new Map<string, number>()
    const domOutboundCount = new Map<string, number>()
    const domInboundCount = new Map<string, number>()
    const extraCallerDoms = new Map<string, Set<string>>()

    for (const e of visibleEdges) {
      const sDom = nodeToDomainId.get(e.source)
      const tDom = nodeToDomainId.get(e.target)
      if (sDom && tDom && sDom !== tDom) {
        const k = `${sDom}=>${tDom}`
        domPairWeight.set(k, (domPairWeight.get(k) ?? 0) + 1)
      } else if (sDom && extraIdSet.has(e.target)) {
        domOutboundCount.set(sDom, (domOutboundCount.get(sDom) ?? 0) + 1)
        const set = extraCallerDoms.get(e.target) ?? new Set<string>()
        set.add(sDom)
        extraCallerDoms.set(e.target, set)
      }
    }

    // Build acyclic macro calls between domains (breaking 2-cycles by heavier direction).
    const domCallsDom = new Map<string, string[]>()
    for (const [key, w] of domPairWeight.entries()) {
      const [sDom, tDom] = key.split('=>')
      const rev = domPairWeight.get(`${tDom}=>${sDom}`) ?? 0
      if (w > rev || (w === rev && sDom < tDom)) {
        const list = domCallsDom.get(sDom) ?? []
        list.push(tDom)
        domCallsDom.set(sDom, list)
        domOutboundCount.set(sDom, (domOutboundCount.get(sDom) ?? 0) + w)
        domInboundCount.set(tDom, (domInboundCount.get(tDom) ?? 0) + w)
      }
    }

    // Compute longest-path topological rank for domains (0 = upstream/app, >=1 = downstream dependency).
    const domRank = new Map<string, number>()
    for (const b of domainBoxes) domRank.set(b.domain.id, 0)
    for (let iter = 0; iter < domainBoxes.length; iter++) {
      let changed = false
      for (const [sDom, targets] of domCallsDom.entries()) {
        const sr = domRank.get(sDom) ?? 0
        for (const tDom of targets) {
          const nextR = Math.min(3, sr + 1)
          if (nextR > (domRank.get(tDom) ?? 0)) {
            domRank.set(tDom, nextR)
            changed = true
          }
        }
      }
      if (!changed) break
    }

    const hasMacroCrossEdges =
      domCallsDom.size > 0 || extraCallerDoms.size > 0

    type MacroItem =
      | { kind: 'domain'; box: (typeof domainBoxes)[number]; width: number; height: number; id: string }
      | { kind: 'extra'; node: ArchNode; width: number; height: number; id: string }

    const GAP_X = 96
    const GAP_Y = 52
    const itemsByCol = new Map<number, MacroItem[]>()
    const domCol = new Map<string, number>()
    const pushItem = (col: number, item: MacroItem) => {
      const list = itemsByCol.get(col) ?? []
      list.push(item)
      itemsByCol.set(col, list)
    }

    let firstDownstreamCol: number
    let lastConnectedCol = -1
    if (!hasMacroCrossEdges) {
      // Purely disconnected domains: balance across a compact multi-column grid
      // (2 cols for small clusters, scaling up to 5 cols for 25–75+ namespaces).
      const numCols = Math.min(5, Math.max(2, Math.ceil(Math.sqrt(domainBoxes.length))))
      const colH = Array.from({ length: numCols }, () => 0)
      for (const box of domainBoxes) {
        let bestCol = 0
        for (let c = 1; c < numCols; c++) {
          if (colH[c] < colH[bestCol]) bestCol = c
        }
        domCol.set(box.domain.id, bestCol)
        pushItem(bestCol, { kind: 'domain', box, width: box.width, height: box.height, id: box.domain.id })
        colH[bestCol] += box.height + GAP_Y
      }
      firstDownstreamCol = numCols
      for (const n of extras) {
        pushItem(numCols, { kind: 'extra', node: n, width: NODE_W, height: NODE_H, id: n.id })
      }
    } else {
      const rootStandalone = domainBoxes.filter(
        (b) => (domRank.get(b.domain.id) ?? 0) === 0 && (domOutboundCount.get(b.domain.id) ?? 0) === 0,
      )
      const rootCallers = domainBoxes.filter(
        (b) => (domRank.get(b.domain.id) ?? 0) === 0 && (domOutboundCount.get(b.domain.id) ?? 0) > 0,
      )
      // For small clusters (<= 4 standalone groups), keep standalone groups in col 0
      // beside callers. For large clusters with many standalone groups (> 4), place the
      // connected architecture first and tile standalone groups into a balanced grid to
      // the right so the diagram stays compact instead of forming a 20,000px vertical strip.
      const tileStandaloneRight = rootStandalone.length > 4
      const hasLeftStandaloneCol = !tileStandaloneRight && rootStandalone.length > 0 && rootCallers.length > 0
      const callerCol = hasLeftStandaloneCol ? 1 : 0
      firstDownstreamCol = callerCol + 1

      if (!tileStandaloneRight) {
        for (const box of rootStandalone) {
          domCol.set(box.domain.id, 0)
          pushItem(0, { kind: 'domain', box, width: box.width, height: box.height, id: box.domain.id })
        }
      }
      for (const box of rootCallers) {
        domCol.set(box.domain.id, callerCol)
        pushItem(callerCol, { kind: 'domain', box, width: box.width, height: box.height, id: box.domain.id })
        lastConnectedCol = Math.max(lastConnectedCol, callerCol)
      }
      for (const box of domainBoxes) {
        const r = domRank.get(box.domain.id) ?? 0
        if (r === 0) continue
        const c = callerCol + r
        domCol.set(box.domain.id, c)
        pushItem(c, { kind: 'domain', box, width: box.width, height: box.height, id: box.domain.id })
        lastConnectedCol = Math.max(lastConnectedCol, c)
      }
      // Place each External node in the column immediately to the right of its rightmost caller domain
      // (so staging -> redis AND staging -> MongoDB Atlas share the same clean right-hand tier,
      // while prod -> clickhouse -> AWS S3 flows naturally across 3 tiers!).
      for (const n of extras) {
        const callers = extraCallerDoms.get(n.id)
        let c = firstDownstreamCol
        if (callers && callers.size > 0) {
          let maxCallerCol = 0
          for (const cd of callers) {
            maxCallerCol = Math.max(maxCallerCol, domCol.get(cd) ?? callerCol)
          }
          c = maxCallerCol + 1
        }
        pushItem(c, { kind: 'extra', node: n, width: NODE_W, height: NODE_H, id: n.id })
        lastConnectedCol = Math.max(lastConnectedCol, c)
      }

      if (tileStandaloneRight && rootStandalone.length > 0) {
        const baseCol = Math.max(firstDownstreamCol, lastConnectedCol + 1)
        const numCols = Math.min(5, Math.max(2, Math.ceil(Math.sqrt(rootStandalone.length))))
        const colH = Array.from({ length: numCols }, () => 0)
        // Put larger / internally connected standalone groups first so they sit at top-left of the grid.
        const sortedStandalone = [...rootStandalone].sort(
          (a, b) => b.nodes.length - a.nodes.length || a.domain.name.localeCompare(b.domain.name),
        )
        for (const box of sortedStandalone) {
          let bestCol = 0
          for (let c = 1; c < numCols; c++) {
            if (colH[c] < colH[bestCol]) bestCol = c
          }
          const colIdx = baseCol + bestCol
          domCol.set(box.domain.id, colIdx)
          pushItem(colIdx, { kind: 'domain', box, width: box.width, height: box.height, id: box.domain.id })
          colH[bestCol] += box.height + GAP_Y
        }
      }
    }

    // Lay out columns left-to-right, aligning downstream domains & External nodes vertically
    // with the average Y of their callers from earlier columns.
    const sortedCols = Array.from(itemsByCol.keys()).sort((a, b) => a - b)
    const absYByNodeId = new Map<string, number>()
    let curX = 0

    for (const col of sortedCols) {
      const items = itemsByCol.get(col) ?? []
      if (items.length === 0) continue
      const colWidth = Math.max(...items.map((it) => it.width))

      const shouldAlignToCallers =
        hasMacroCrossEdges && col >= firstDownstreamCol && (lastConnectedCol < 0 || col <= lastConnectedCol)
      const ordered = items.map((item, idx) => {
        if (!shouldAlignToCallers) return { item, targetY: idx * 100 }
        let sum = 0
        let cnt = 0
        if (item.kind === 'extra') {
          for (const e of layoutEdges) {
            if (e.target === item.node.id && absYByNodeId.has(e.source)) {
              sum += absYByNodeId.get(e.source)!
              cnt++
            }
          }
        } else {
          const memberSet = new Set(item.box.nodes.map((n) => n.id))
          for (const e of layoutEdges) {
            if (memberSet.has(e.target) && !memberSet.has(e.source) && absYByNodeId.has(e.source)) {
              sum += absYByNodeId.get(e.source)!
              cnt++
            }
          }
        }
        const targetY = cnt > 0 ? sum / cnt : idx * (NODE_H + 34)
        return { item, targetY }
      })
      if (shouldAlignToCallers) {
        ordered.sort((a, b) => a.targetY - b.targetY || a.item.id.localeCompare(b.item.id))
      }

      let nextMinY = 0
      for (const { item, targetY } of ordered) {
        const gap = item.kind === 'extra' ? 30 : GAP_Y
        const y = shouldAlignToCallers ? Math.max(nextMinY, Math.round(targetY)) : nextMinY
        if (item.kind === 'domain') {
          const box = item.box
          const boxNodeId = `box:${box.domain.id}`
          const techs = Array.from(
            new Set(box.nodes.map((n) => n.tech).filter((t): t is string => Boolean(t && t !== 'external'))),
          ).slice(0, 3)
          domainGeometries.push({
            domainId: box.domain.id,
            x: curX,
            y,
            width: box.width,
            height: box.height,
            nodeCount: box.nodes.length,
          })
          const layerRank: Record<string, number> = { entry: 0, service: 1, data: 2, worker: 3, platform: 4, external: 5 }
          const statusRank = (s: string) => (s === 'unhealthy' || s === 'error' ? 0 : s === 'degraded' || s === 'warning' ? 1 : 2)
          const topComponents = [...box.nodes]
            .sort(
              (a, b) =>
                statusRank(a.status) - statusRank(b.status) ||
                (layerRank[a.layer] ?? 9) - (layerRank[b.layer] ?? 9) ||
                (b.callerCount ?? 0) - (a.callerCount ?? 0) ||
                a.name.localeCompare(b.name),
            )
            .slice(0, 6)
            .map((n) => ({ name: n.name, layer: n.layer, status: n.status }))
          rfNodes.push({
            id: boxNodeId,
            type: 'domainBox',
            position: { x: curX, y },
            zIndex: -1,
            draggable: true,
            dragHandle: '.domain-drag-handle',
            selectable: false,
            data: {
              domain: box.domain,
              width: box.width,
              height: box.height,
              techs,
              topComponents,
              collapsed: false,
              onFocusDomain,
            },
          })
          // Clamp child drags below the domain header strip (y >= DOMAIN_PAD_TOP - 8)
          // so cards can never be dragged on top of the group title or Isolate button.
          const childExtent: [[number, number], [number, number]] = [
            [0, DOMAIN_PAD_TOP - 8],
            [box.width, box.height],
          ]
          for (const n of box.nodes) {
            const rel = box.relPos.get(n.id) ?? { x: DOMAIN_PAD_X, y: DOMAIN_PAD_TOP }
            absYByNodeId.set(n.id, y + rel.y)
            rfNodes.push({
              id: n.id,
              type: 'archComponent',
              parentId: boxNodeId,
              extent: childExtent,
              position: rel,
              data: { arch: n, dimmed: false, highlighted: false, selected: false },
            })
          }
        } else {
          absYByNodeId.set(item.node.id, y)
          rfNodes.push({
            id: item.node.id,
            type: 'archComponent',
            position: { x: curX, y },
            data: { arch: item.node, dimmed: false, highlighted: false, selected: false },
          })
        }
        nextMinY = y + item.height + gap
      }
      curX += colWidth + GAP_X
    }
  }

  // Track which domain each node belongs to so cross-domain wires use smooth curved
  // beziers at calm idle opacity (brightening on hover) instead of sharp orthogonal
  // rulers cutting across namespace headers.
  const domOfNode = new Map<string, string>()
  if (useDomainBoxes) {
    for (const d of domains) {
      for (const id of d.nodeIds) domOfNode.set(id, d.id)
    }
  }

  let maxObsRate = 0
  let maxObsConns = 0
  for (const e of visibleEdges) {
    if (e.kind === 'observed' && e.observed) {
      if ((e.observed.requestRate ?? 0) > maxObsRate) maxObsRate = e.observed.requestRate!
      if ((e.observed.connections ?? 0) > maxObsConns) maxObsConns = e.observed.connections!
    }
  }

  const showAllEdgeLabels = layoutEdges.length <= 10
  const rfEdges: Edge[] = visibleEdges.map((e) => {
    const isQuiet = Boolean(quietEdgeIds?.has(e.id))
    const isObserved = e.kind === 'observed'
    const isInferred = e.kind === 'inferred'
    const isCrossDomain =
      useDomainBoxes && domOfNode.get(e.source) !== domOfNode.get(e.target)
    const isHotObs = isHotObservedEdge(e)
    const stroke = isObserved
      ? observedEdgeColor(e)
      : isInferred
        ? 'var(--text-tertiary)'
        : 'var(--brand-500)'
    const computedLabel = formatEdgeLabel(e)

    return {
      id: e.id,
      source: e.source,
      target: e.target,
      type: isCrossDomain ? 'default' : 'smoothstep',
      // Keep observed traffic SOLID (animated in ReactFlow forces a dashed stroke
      // which blurs the visual distinction from dashed inferred static edges).
      animated: false,
      label: ((showAllEdgeLabels && !isCrossDomain && !isQuiet) || isHotObs) ? computedLabel : undefined,
      labelStyle: {
        fontSize: 10,
        fontWeight: isHotObs ? 600 : 500,
        fill: isHotObs ? stroke : 'var(--text-secondary)',
      },
      labelBgStyle: {
        fill: 'var(--bg-raised)',
        fillOpacity: 0.94,
      },
      labelBgPadding: [5, 3] as [number, number],
      labelBgBorderRadius: 4,
      // Unoriented conversations (e.g. Beyla flows without confirmed initiator) render
      // without an arrowhead so the diagram never asserts a fabricated caller direction.
      markerEnd: e.directionUnknown
        ? undefined
        : {
            type: MarkerType.ArrowClosed,
            width: 13,
            height: 13,
            color: stroke,
          },
      style: {
        stroke,
        strokeWidth: isObserved
          ? observedEdgeWidth(e, maxObsRate, maxObsConns)
          : e.contracted
            ? 1.8
            : 1.5,
        strokeDasharray: isInferred || e.contracted ? '5 4' : undefined,
        opacity: isHotObs ? 0.98 : isCrossDomain ? (isObserved ? 0.72 : 0.42) : isObserved ? 0.95 : 0.82,
      },
      data: { archEdge: e, fullLabel: computedLabel, quiet: isQuiet, hotObserved: isHotObs },
    }
  })

  return { rfNodes, rfEdges, domainGeometries, nodeToDomainId }
}
