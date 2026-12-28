import { useEffect, useState } from 'react'
import { useLocation, useSearchParams } from 'react-router-dom'
import { KARGO_GROUP } from '@skyhook-io/k8s-ui'
import type { APIResource } from '../../types'
import type { KargoProjectSummary } from '../../api/kargo'

export { KARGO_GROUP }

export const KARGO_PATH = '/kargo'
export const KARGO_TITLE = 'Kargo pipelines'

/** The Resources sidebar category Kargo kinds are listed under (api-resources.ts formats kargo.akuity.io so). */
export const KARGO_SIDEBAR_CATEGORY = 'Akuity Kargo'

/** Kargo's name in the sidebar's Integrations, the page it opens; "Akuity Kargo" sits beneath it. */
export const KARGO_SIDEBAR_LABEL = KARGO_TITLE

/** The namespace picker's tooltip on the Kargo screen, which picks a project itself. */
export const KARGO_NAMESPACE_FILTER_TOOLTIP = 'Pick a Kargo project on this page. The namespace filter doesn’t apply here.'

export const KARGO_PROJECT_PARAM = 'project'
export const KARGO_STAGE_PARAM = 'stage'

/** The pipeline page for a project, focused on one Stage when stage is given. */
export function kargoPipelinePath(project: string, stage?: string): string {
  const params = new URLSearchParams({ [KARGO_PROJECT_PARAM]: project })
  if (stage) params.set(KARGO_STAGE_PARAM, stage)
  return `${KARGO_PATH}?${params.toString()}`
}

export function kargoDiscovered(apiResources: APIResource[] | undefined): boolean {
  return !!apiResources?.some((r) => r.group === KARGO_GROUP && r.kind === 'Stage')
}

/**
 * The project to show: the one in the URL when it is listed; else one whose
 * Stages deploy to a view namespace; else a view namespace that is a project;
 * else one with a failing Stage or Warehouse; else one with Stages; else the first. missing is the
 * URL's project when it isn't listed.
 */
export function chooseKargoProject(projects: KargoProjectSummary[], requested: string | null, viewNamespaces: string[]): { project?: string; missing?: string } {
  const missing = requested && !projects.some((p) => p.name === requested) ? requested : undefined
  if (requested && !missing) return { project: requested }
  const chosen =
    projects.find((p) => p.deployNamespaces?.some((ns) => viewNamespaces.includes(ns))) ??
    projects.find((p) => viewNamespaces.includes(p.name)) ??
    projects.find((p) => p.failingStages + p.failingWarehouses > 0) ??
    projects.find((p) => p.stages > 0) ??
    projects[0]
  return { project: chosen?.name, missing }
}

/**
 * The choice depends on what is failing, so unless the URL names a project
 * that is there, a refresh could move the page to another one. Keep the project that opened
 * until the namespace filter changes or it is gone.
 */
export function useChosenKargoProject(projects: KargoProjectSummary[], requested: string | null, viewNamespaces: string[]): ReturnType<typeof chooseKargoProject> {
  const scope = viewNamespaces.join(',')
  const [opened, setOpened] = useState<{ scope: string; project: string }>()
  const kept = opened?.scope === scope && projects.some((p) => p.name === opened.project) ? opened.project : null
  const asked = chooseKargoProject(projects, requested, viewNamespaces)
  const choice = kept && (!requested || asked.missing) ? { ...asked, project: kept } : asked
  if (choice.project && (opened?.scope !== scope || opened.project !== choice.project)) setOpened({ scope, project: choice.project })
  return choice
}

/**
 * The project on the page, always named in the URL so a copied link or a
 * refresh opens the same one. A project the page put there itself still gives
 * way when the namespace filter changes; one from a link or a pick doesn't.
 */
export function useKargoProjectParam(projects: KargoProjectSummary[], viewNamespaces: string[]): ReturnType<typeof chooseKargoProject> {
  const [params, setParams] = useSearchParams()
  const location = useLocation()
  const [written, setWritten] = useState<string>()
  const inUrl = params.get(KARGO_PROJECT_PARAM)
  const requested = inUrl === written ? null : inUrl
  const choice = useChosenKargoProject(projects, requested, viewNamespaces)
  const { project } = choice
  useEffect(() => {
    if (requested) {
      setWritten(undefined)
      return
    }
    if (!project || project === inUrl) return
    setWritten(project)
    setParams((prev) => {
      const next = new URLSearchParams(prev)
      next.set(KARGO_PROJECT_PARAM, project)
      return next
    }, { replace: true, state: location.state })
  }, [project, requested, inUrl, setParams, location.state])
  return choice
}
