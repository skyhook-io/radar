// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { CloudInstallStage } from '../api/client'
import { CloudConnectFlow } from './CloudConnectFlow'

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true })
let root: Root

beforeEach(() => {
  const element = document.createElement('div')
  document.body.appendChild(element)
  root = createRoot(element)
})

afterEach(async () => {
  await act(async () => root.unmount())
  document.body.replaceChildren()
})

async function renderPreparing(prepareStep?: CloudInstallStage, context?: string) {
  await act(async () => {
    root.render(
      <QueryClientProvider client={new QueryClient()}>
        <CloudConnectFlow
          status={{ state: 'preparing', prepareStep }}
          blocked={null}
          where={{ context }}
          exit={{ href: 'https://cloud.example', label: 'Continue in Radar Cloud', install: false }}
          onStatus={() => {}}
          onExit={() => {}}
        />
      </QueryClientProvider>,
    )
  })
}

function rows() {
  return Array.from(document.querySelectorAll('li')).map(li => {
    const icon = li.querySelector('svg')
    const state = !icon ? 'todo' : icon.classList.contains('animate-spin') ? 'active' : 'done'
    return `${state}: ${li.textContent}`
  })
}

describe('Cloud connect preparation steps', () => {
  it.each([
    [undefined, ['active', 'todo', 'todo']],
    ['inspect', ['active', 'todo', 'todo']],
    ['prepare', ['done', 'active', 'todo']],
    ['preflight', ['done', 'done', 'active']],
  ] as const)('step %s marks the rows %j', async (step, states) => {
    await renderPreparing(step)
    expect(rows()).toEqual([
      `${states[0]}: Looking for an existing Radar install`,
      `${states[1]}: Preparing the Radar Helm chart`,
      `${states[2]}: Checking your permissions with a dry run`,
    ])
    expect(document.body.textContent).toContain('Checking this cluster')
    expect(document.body.textContent).toContain('Nothing is installed in this step.')
  })

  it('names the cluster from its kubeconfig context, keeping the full name on hover', async () => {
    await renderPreparing('inspect', 'gke_my-project_us-east1_prod-eu')
    const title = document.querySelector('h4')!
    expect(title.textContent).toBe('Checking prod-eu')

    // The full context is reachable through the themed Tooltip, not a native
    // title attribute (which the no-native-title lint check forbids).
    expect(title.querySelector('[title]')).toBeNull()
    const trigger = title.querySelector('span')!
    vi.useFakeTimers()
    try {
      await act(async () => {
        trigger.dispatchEvent(new MouseEvent('mouseover', { bubbles: true }))
        vi.advanceTimersByTime(400)
      })
      const tip = document.querySelector('[role="tooltip"]')
      expect(tip?.textContent).toBe('gke_my-project_us-east1_prod-eu')
    } finally {
      vi.useRealTimers()
    }
  })
})

describe('Cloud connect plan card', () => {
  const ready = {
    state: 'ready' as const,
    flowId: 'f1',
    plan: { mode: 'fresh' as const, contextName: 'kind-a', namespace: 'radar', release: 'radar', defaultClusterName: 'kind-a', targetChartVersion: '1.22.1', targetAppVersion: '1.22.1' },
  }
  async function renderReady(selfInstallUrl?: string) {
    await act(async () => {
      root.render(
        <QueryClientProvider client={new QueryClient()}>
          <CloudConnectFlow
            status={ready}
            blocked={null}
            exit={{ href: 'https://cloud.example', label: 'Continue in Radar Cloud', install: false }}
            selfInstallUrl={selfInstallUrl}
            onStatus={() => {}}
            onExit={() => {}}
          />
        </QueryClientProvider>,
      )
    })
  }

  it('offers the hand-run install from Radar Cloud under the plan', async () => {
    const url = 'https://cloud.example/signup?utm_source=radar-oss&utm_medium=app&utm_campaign=cloud-modal&utm_content=driver-footer-browser-link'
    await renderReady(url)
    const link = Array.from(document.querySelectorAll('a')).find(a => a.textContent === 'Get the Helm commands from Radar Cloud →')
    expect(link?.getAttribute('href')).toBe(url)
    expect(document.body.textContent).toContain('Rather install it yourself?')
  })

  it('leaves the line out when the host has no link for it', async () => {
    await renderReady()
    expect(document.body.textContent).not.toContain('Rather install it yourself?')
  })
})
