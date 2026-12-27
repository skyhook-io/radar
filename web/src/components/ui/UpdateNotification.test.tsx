import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { renderToString } from 'react-dom/server'
import { beforeEach, describe, expect, it, vi } from 'vitest'

let deploymentMode = 'local'
let installMethod = 'direct'
let manualUpdate: 'appimage' | 'package' | 'download' | undefined
let applied = false
let updateAvailable = true
let latestVersion: string | undefined = '1.3.0'
let checkError: string | undefined
let lastOffered: boolean | undefined
let updateStatus: { state: string; version?: string } | undefined

vi.mock('../../api/client', () => ({
  useCapabilities: () => ({ data: { deployment: { mode: deploymentMode } } }),
  useVersionCheck: () => ({
    data: {
      currentVersion: '1.2.3',
      latestVersion,
      updateAvailable,
      error: checkError,
      lastOffered,
      installMethod,
      manualUpdate,
      releaseUrl: 'https://github.com/skyhook-io/radar/releases/tag/v1.3.0',
      // Off, so the Product Hunt launch day doesn't take the corner whatever today is.
      productHuntLaunch: { enabled: false, url: '', start: '0001-01-01T00:00:00Z', end: '0001-01-01T00:00:00Z' },
    },
  }),
  useStartDesktopUpdate: () => ({ mutate: vi.fn(), isPending: false }),
  useDesktopUpdateStatus: () => ({ data: updateStatus }),
  useApplyDesktopUpdate: () => ({ mutate: vi.fn(), isPending: false, isSuccess: applied }),
}))

import { UpdateNotification, manualCheckToast } from './UpdateNotification'
import type { VersionInfo } from '../../api/client'
import { ToastProvider } from './Toast'

function renderNotification() {
  const client = new QueryClient()
  return renderToString(
    <QueryClientProvider client={client}>
      <ToastProvider><UpdateNotification /></ToastProvider>
    </QueryClientProvider>,
  )
}

describe('UpdateNotification', () => {
  beforeEach(() => {
    deploymentMode = 'local'
    installMethod = 'direct'
    manualUpdate = undefined
    applied = false
    updateAvailable = true
    latestVersion = '1.3.0'
    checkError = undefined
    lastOffered = undefined
    updateStatus = undefined
  })

  it('keeps the update popup for local installations', () => {
    const html = renderNotification()
    expect(html).toContain('Update Available')
    expect(html).toContain('1.3.0')
  })

  it('offers the in-app update to desktop installs that can replace themselves', () => {
    installMethod = 'desktop'
    const html = renderNotification()
    // The in-app update button plus the dismiss button.
    expect(html.match(/<button/g)).toHaveLength(2)
    expect(html).not.toContain('href="https://github.com/skyhook-io/radar/releases/tag/v1.3.0"')
  })

  it.each(['appimage', 'package', 'download'] as const)('links %s desktop installs to the release instead of updating in place', how => {
    installMethod = 'desktop'
    manualUpdate = how
    const html = renderNotification()
    expect(html).toContain('href="https://github.com/skyhook-io/radar/releases/tag/v1.3.0"')
    // Only the dismiss button: no in-app update.
    expect(html.match(/<button/g)).toHaveLength(1)
  })

  it('keeps showing the restart once the new version is in place', () => {
    installMethod = 'desktop'
    applied = true
    const html = renderNotification()
    expect(html).toContain('Applying Update...')
    expect(html).not.toContain('Update Available')
  })

  it('names the version that was downloaded, not the one first offered', () => {
    installMethod = 'desktop'
    updateStatus = { state: 'ready', version: '1.3.1' }
    const html = renderNotification()
    expect(html).toContain('1.3.1')
    expect(html).not.toContain('1.3.0')
  })

  it('keeps the restart button for a finished download when a later check fails', () => {
    installMethod = 'desktop'
    updateAvailable = false
    updateStatus = { state: 'ready', version: '1.3.0' }
    // The check succeeded: the release was withdrawn.
    expect(renderNotification()).toBe('')
    checkError = 'GitHub API returned 500'
    lastOffered = false
    expect(renderNotification()).toBe('')
    lastOffered = true
    expect(renderNotification()).toContain('Install and restart')
    // A failed download with no current offer says so, whether or not it had picked a release.
    latestVersion = undefined
    for (const version of [undefined, '1.3.0']) {
      updateStatus = { state: 'error', version }
      const html = renderNotification()
      expect(html).toContain('Update Failed')
      expect(html).toContain('Retry')
      expect(html).not.toMatch(/is available|Update Available/)
    }
  })

  it('keeps naming the downloaded version while Radar restarts', () => {
    installMethod = 'desktop'
    applied = true
    updateAvailable = false
    checkError = 'GitHub API returned 500'
    updateStatus = { state: 'idle', version: '1.3.1' }
    const html = renderNotification()
    expect(html).toContain('Applying Update...')
    expect(html).toContain('1.3.1')
  })

  it('names the release Retry would install after a failed update', () => {
    installMethod = 'desktop'
    latestVersion = '1.3.1'
    updateStatus = { state: 'error', version: '1.3.0' }
    const html = renderNotification()
    expect(html).toContain('1.3.1')
    expect(html).not.toContain('1.3.0 is')
  })

  it('suppresses the update popup for shared in-cluster viewers', () => {
    deploymentMode = 'in-cluster'
    expect(renderNotification()).toBe('')
  })
})

describe('manualCheckToast', () => {
  const info = (over: Partial<VersionInfo>) => ({ currentVersion: '1.2.3', latestVersion: '1.3.0', updateAvailable: false, ...over }) as VersionInfo

  it('leaves a found update to the card, which shares its corner', () => {
    expect(manualCheckToast(info({ updateAvailable: true }), true)).toBeNull()
  })

  it('announces a found update when the card is held back', () => {
    expect(manualCheckToast(info({ updateAvailable: true }), false)?.message).toBe('Radar 1.3.0 is available')
  })

  it('says when a newer release has no desktop file yet', () => {
    expect(manualCheckToast(info({ latestVersion: '1.2.3', pendingVersion: '1.3.0' }), true)).toEqual({
      message: 'No desktop update yet', type: 'info', detail: "Radar 1.3.0 isn't available for desktop yet",
    })
    expect(manualCheckToast(info({ latestVersion: undefined, pendingVersion: '1.3.0', error: 'limit reached' }), true)?.type).toBe('info')
  })

  it('still answers when there is nothing to update to, or the check failed', () => {
    expect(manualCheckToast(info({}), true)?.message).toBe("You're up to date")
    expect(manualCheckToast(info({ buildChannel: 'development' }), true)?.message).toBe('Latest Radar release: 1.3.0')
    expect(manualCheckToast(info({ error: 'offline' }), true)).toMatchObject({ type: 'error', detail: 'offline' })
  })
})
