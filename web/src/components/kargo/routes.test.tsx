// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { expect, it } from 'vitest'
import type { KargoProjectSummary } from '../../api/kargo'
import { MemoryRouter, useLocation, useNavigate } from 'react-router-dom'
import { useChosenKargoProject, useKargoProjectParam } from './routes'

const summary = (name: string, failingStages: number): KargoProjectSummary => ({ name, stages: 3, failingStages, failingWarehouses: 0 })

it('keeps the project that opened when a refresh changes which one is failing', async () => {
  const root = createRoot(document.createElement('div'))
  let shown: string | undefined
  const Page = ({ projects, namespaces, requested = null }: { projects: KargoProjectSummary[]; namespaces: string[]; requested?: string | null }) => {
    shown = useChosenKargoProject(projects, requested, namespaces).project
    return null
  }
  const show = async (projects: KargoProjectSummary[], namespaces: string[] = [], requested?: string) => {
    await act(async () => { root.render(<Page projects={projects} namespaces={namespaces} requested={requested} />) })
    return shown
  }
  expect(await show([summary('a', 0), summary('b', 1)])).toBe('b')
  expect(await show([summary('a', 1), summary('b', 0)])).toBe('b')
  expect(await show([summary('a', 1), summary('b', 0)], ['a'])).toBe('a')
  expect(await show([summary('a', 1), summary('b', 0)], ['a'], 'b')).toBe('b')
  expect(await show([summary('a', 0)], ['a'])).toBe('a')
  expect(await show([summary('a', 0), summary('b', 1)], [], 'gone')).toBe('b')
  expect(await show([summary('a', 1), summary('b', 0)], [], 'gone')).toBe('b')
  await act(async () => { root.unmount() })
})

it('names the project in the URL, so a copied link opens the same one', async () => {
  const root = createRoot(document.createElement('div'))
  let shown: string | undefined
  let url = ''
  let go: ReturnType<typeof useNavigate> = () => {}
  const Page = ({ projects, namespaces }: { projects: KargoProjectSummary[]; namespaces: string[] }) => {
    shown = useKargoProjectParam(projects, namespaces).project
    const { pathname, search } = useLocation()
    url = pathname + search
    go = useNavigate()
    return null
  }
  const show = (projects: KargoProjectSummary[], namespaces: string[] = []) => act(async () => {
    root.render(<MemoryRouter initialEntries={['/kargo?view=list']}><Page projects={projects} namespaces={namespaces} /></MemoryRouter>)
  })
  const projects = [summary('a', 0), summary('b', 1), summary('c', 0)]
  await show(projects)
  expect([shown, url]).toEqual(['b', '/kargo?view=list&project=b'])
  // The page chose b, so a new namespace filter may still choose another.
  await show(projects, ['a'])
  expect([shown, url]).toEqual(['a', '/kargo?view=list&project=a'])
  // A pick stays through a filter change, and Back returns to the project before it.
  await act(async () => { go('/kargo?project=c') })
  await show(projects, ['b'])
  expect([shown, url]).toEqual(['c', '/kargo?project=c'])
  await act(async () => { go(-1) })
  expect([shown, url]).toEqual(['a', '/kargo?view=list&project=a'])
  await act(async () => { go('/kargo?project=gone') })
  expect(url).toBe('/kargo?project=gone')
  await act(async () => { root.unmount() })
})
