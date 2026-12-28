import { useCallback } from 'react'
import { useQuery, useQueryClient } from '@tanstack/react-query'
import type { Issue, KargoFreight } from '@skyhook-io/k8s-ui'
import type { WorkspaceKindCoverage } from '../components/workspace/coverage'
import { actionErrorCode, type ActionCapability, type ActionErrorCode, type ActionRequest } from './actions'
import { fetchJSON, useRadarFeature } from './client'
import { apiUrl, getApiBase } from './config'
import { useReviewedActionMutation } from './reviewedActionMutation'
import { shouldRetryRadarQuery } from './radarFeatures'

// Wire types of internal/server/kargo_workspace.go.

export interface KargoProjectSummary {
  name: string
  stages: number
  /** Stages whose delivery or running version is broken, by the rule the project page counts "failing" with. */
  failingStages: number
  /** Warehouses with a Kargo finding in Issues. */
  failingWarehouses: number
  /** The namespaces its Stages' Argo CD Applications deploy to in this cluster. */
  deployNamespaces?: string[]
}

export interface KargoWorkspaceResponse {
  installed: boolean
  projects: KargoProjectSummary[]
  /** "stages": where the caller's projects were looked for. */
  coverage: Record<string, WorkspaceKindCoverage>
}

export interface KargoFreightRefView {
  name: string
  /** The Warehouse it came from. */
  origin: string
  /** Set only when the caller can read the Freight. */
  alias?: string
  versions: string[]
  /** When the Stage received it; absent when unknown. */
  since?: string
}

export interface KargoLagView {
  origin: string
  state: 'current' | 'behind' | 'unknown'
  reason: string
  cause?: string
  message: string
  newest?: KargoFreightRefView
  /** The newest version that can go to the stage now, while `newest` is still held back upstream. */
  ready?: KargoFreightRefView
  stages?: string[]
  promotion?: string
  /** Upstream stages Radar couldn't read, which a current or behind answer doesn't cover. */
  unreadUpstream?: string[]
  /** The AnalysisRuns of failed upstream verifications. */
  analysisRuns?: { namespace: string; name: string }[]
}

export interface KargoPromotionView {
  name: string
  phase?: string
  finishedAt?: string
  freight?: string
  failedStep?: string
  /** Kargo's full failure message. */
  failure?: string
  /** The failure without Kargo's own wrappers, so the step's error leads. */
  failureCause?: string
}

export interface KargoStageView {
  name: string
  depth: number
  upstream?: string[]
  warehouses?: string[]
  missingUpstream?: string[]
  phase: string
  controlFlow?: boolean
  autoPromotion: boolean
  current: KargoFreightRefView[]
  health?: { status: string; issues?: string[] }
  verificationConfigured: boolean
  /** `failed`: it failed or couldn't run, and still counts against the stage. */
  verification?: { phase: string; failed?: boolean; message?: string; analysisRun?: { namespace: string; name: string }; finishedAt?: string }
  lastPromotion?: KargoPromotionView
  currentPromotion?: KargoPromotionView
  argoCDApps?: { namespace: string; name: string; health?: string; sync?: string }[]
  whyNotHere: KargoLagView[]
}

export interface KargoWarehouseView {
  name: string
  conditions?: { type: string; status?: string; reason?: string; message?: string }[]
  latest?: KargoFreightRefView
  freightCount: number
}

export interface KargoVerificationRun {
  name: string
  namespace: string
  stage: string
  phase?: string
  finishedAt?: string
}

export interface KargoProjectResponse {
  name: string
  /** "stages", "freight" and "warehouses" for this project. */
  coverage: Record<string, WorkspaceKindCoverage>
  freightRead: boolean
  stages: KargoStageView[]
  warehouses: KargoWarehouseView[]
  /** Newest first. */
  freight: KargoFreight[]
  freightTotal: number
  /** How many Freight each Warehouse has in all; `freight` holds each one's newest. Set when Freight was read. */
  freightByWarehouse?: Record<string, number>
  /** By Freight name; absent when Stages were not read. */
  verificationRuns?: Record<string, KargoVerificationRun[]>
  issues: Issue[]
}

export interface KargoFreightAliasesResponse {
  /** "namespace/freightName" -> alias. */
  aliases: Record<string, string>
  coverage: WorkspaceKindCoverage
}

// Radar Hub points one query client at many clusters, so the API base is in
// every key and a previous answer is kept only for the same cluster.

// /api/kargo/workspace: the projects the caller can read Stages in.
export function useKargoWorkspace(options?: { enabled?: boolean }) {
  const { guard, gatedKey } = useRadarFeature('kargoWorkspace')
  const base = getApiBase()
  return useQuery<KargoWorkspaceResponse>({
    queryKey: ['kargo', 'workspace', base, ...gatedKey],
    queryFn: ({ signal }) => guard(() => fetchJSON<KargoWorkspaceResponse>('/kargo/workspace', signal)),
    enabled: options?.enabled ?? true,
    staleTime: 10_000,
    refetchInterval: 30_000,
    placeholderData: (prev, prevQuery) => (prevQuery?.queryKey[2] === base ? prev : undefined),
    retry: shouldRetryRadarQuery,
  })
}

// /api/kargo/projects/{project}: the pipeline, Warehouses, Freight and
// findings of one project. Also feeds the Kargo drawers.
export function useKargoProject(project: string | undefined, options?: { enabled?: boolean }) {
  const { guard, gatedKey } = useRadarFeature('kargoWorkspace')
  const base = getApiBase()
  return useQuery<KargoProjectResponse>({
    queryKey: ['kargo', 'project', base, project, ...gatedKey],
    queryFn: ({ signal }) => guard(() => fetchJSON<KargoProjectResponse>(`/kargo/projects/${encodeURIComponent(project ?? '')}`, signal)),
    enabled: (options?.enabled ?? true) && !!project,
    staleTime: 10_000,
    refetchInterval: (query) => kargoRefetchInterval(base, project, query.state.data),
    // Another project's answer must never stand in for this one while it loads.
    placeholderData: (prev, prevQuery) => (prev && prevQuery?.queryKey[2] === base && prev.name === project ? prev : undefined),
    retry: shouldRetryRadarQuery,
  })
}

// /api/kargo/freight-aliases: Freight aliases for the Stage and Promotion lists.
export function useKargoFreightAliases(namespaces: string[], options?: { enabled?: boolean }) {
  const { guard, gatedKey } = useRadarFeature('kargoWorkspace')
  const base = getApiBase()
  const query = namespaces.length ? `?namespaces=${encodeURIComponent(namespaces.join(','))}` : ''
  return useQuery<KargoFreightAliasesResponse>({
    queryKey: ['kargo', 'freight-aliases', base, namespaces, ...gatedKey],
    queryFn: ({ signal }) => guard(() => fetchJSON<KargoFreightAliasesResponse>(`/kargo/freight-aliases${query}`, signal)),
    enabled: options?.enabled ?? true,
    staleTime: 30_000,
    placeholderData: (prev, prevQuery) => (prevQuery?.queryKey[2] === base ? prev : undefined),
    retry: shouldRetryRadarQuery,
  })
}

// While a promotion runs, or for a while after Radar started one, the project
// is read every few seconds, so "Promoting now" and then the result show up
// soon after they happen. Nothing is shown optimistically.
const FAST_REFETCH_MS = 3_000
const SLOW_REFETCH_MS = 30_000
const FOLLOW_ACTION_MS = 2 * 60_000
const followUntil = new Map<string, number>()

function followKey(base: string, project: string | undefined) {
  return `${base}\u0000${project ?? ''}`
}

export function kargoRefetchInterval(base: string, project: string | undefined, data: KargoProjectResponse | undefined): number {
  const following = (followUntil.get(followKey(base, project)) ?? 0) > Date.now()
  return following || data?.stages.some((s) => s.currentPromotion) ? FAST_REFETCH_MS : SLOW_REFETCH_MS
}

/** The facts a Promote confirmation binds; sent back unchanged. */
export interface KargoStageFacts {
  generation: number
  /** The Freight the stage holds, by name. */
  current: string[]
  currentPromotion: string
  lastPromotion: string
  /** Promotions of the stage that haven't finished; null when they can't be listed. */
  openPromotions: string[] | null
  /** The versions each origin waits for, and whether Radar offers each now. */
  waiting: { origin: string; freight: string; promotable: boolean }[]
}

export interface KargoStageCapability {
  name: string
  context: string
  uid: string
  facts: KargoStageFacts
  actions: { promote: ActionCapability }
}

export interface KargoCapabilitiesResponse {
  context: string
  stages: KargoStageCapability[]
}

export interface KargoPromoteResult {
  promotion: string
  freight: string
  /** Kargo will pause auto-promotion for this stage once the promotion runs. */
  autoPromotionPaused: boolean
}

// /api/kargo/projects/{project}/capabilities: per stage, the facts a
// confirmation binds and whether the caller may promote to it.
export function useKargoCapabilities(project: string | undefined, options?: { enabled?: boolean }) {
  const { guard, gatedKey, support } = useRadarFeature('kargoPromote')
  const base = getApiBase()
  return useQuery<KargoCapabilitiesResponse>({
    queryKey: ['kargo', 'capabilities', base, project, ...gatedKey],
    queryFn: ({ signal }) => guard(() => fetchJSON<KargoCapabilitiesResponse>(`/kargo/projects/${encodeURIComponent(project ?? '')}/capabilities`, signal)),
    enabled: (options?.enabled ?? true) && !!project && support === 'supported',
    staleTime: 5_000,
    refetchInterval: (query) => (query.state.data?.stages.some((s) => s.facts.currentPromotion) ? FAST_REFETCH_MS : kargoRefetchInterval(base, project, undefined)),
    retry: shouldRetryRadarQuery,
  })
}

/** Refusals the Kargo handlers add to the shared ones. */
export type KargoActionErrorCode = ActionErrorCode | 'rbac_denied' | 'freight_not_available' | 'kargo_webhook_unavailable'

export function kargoActionErrorCode(err: unknown): KargoActionErrorCode | undefined {
  return actionErrorCode<KargoActionErrorCode>(err)
}

type KargoPromoteVariables = { stage: string; request: ActionRequest<KargoStageFacts, { freight: string }> }

// No mutation meta: a refusal stays in the dialog, and the caller words the
// success toast from the result. Promotions to one project share a target, so
// a second confirmation waits for the first one's answer.
export function useKargoPromote(project: string, reviewedContext: string | undefined) {
  const { guard } = useRadarFeature('kargoPromote')
  const queryClient = useQueryClient()
  const base = getApiBase()
  const path = `/kargo/projects/${encodeURIComponent(project)}`
  return useReviewedActionMutation<KargoPromoteResult, KargoPromoteVariables>(apiUrl(path), reviewedContext, {
    mutationFn: ({ stage, request }) => guard(() =>
      fetchJSON<KargoPromoteResult>(`${path}/stages/${encodeURIComponent(stage)}/promote`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(request),
      })),
    onSuccess: () => {
      followUntil.set(followKey(base, project), Date.now() + FOLLOW_ACTION_MS)
      queryClient.invalidateQueries({ queryKey: ['kargo'] })
    },
    // A refusal over changed facts re-reads them, so the drawer shows the stage as it is now.
    onError: (err) => {
      if (kargoActionErrorCode(err) !== undefined) queryClient.invalidateQueries({ queryKey: ['kargo'] })
    },
  })
}

/** Reads the project and its capabilities again, for a project read and a capability answer that disagree. */
export function useKargoRefresh() {
  const queryClient = useQueryClient()
  return useCallback(() => { void queryClient.invalidateQueries({ queryKey: ['kargo'] }) }, [queryClient])
}
