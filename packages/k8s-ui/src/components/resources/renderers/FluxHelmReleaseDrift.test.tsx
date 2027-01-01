import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { FluxHelmReleaseRenderer } from './FluxHelmReleaseRenderer'
import { getFluxHelmReleaseMessage } from '../resource-utils-flux'

const intro = 'Cluster state of release apps/web.v3 has drifted from the desired state:'
const changed = 'Deployment/apps/web changed (0 additions, 1 changes, 0 removals)'

function release({ mode, suspend, drifted = 'True', objects = [changed], ready = 'True', readyGeneration = 1, driftedGeneration = 1 }: { mode?: string; suspend?: boolean; drifted?: string; objects?: string[]; ready?: string; readyGeneration?: number; driftedGeneration?: number }) {
  return {
    apiVersion: 'helm.toolkit.fluxcd.io/v2',
    kind: 'HelmRelease',
    metadata: { name: 'web', namespace: 'apps', generation: 2 },
    spec: { interval: '10m', suspend, ...(mode && { driftDetection: { mode } }) },
    status: {
      conditions: [
        { type: 'Ready', status: ready, reason: 'Ready', message: 'ready message', observedGeneration: readyGeneration },
        { type: 'Drifted', status: drifted, reason: 'DriftDetected', message: [intro, ...objects].join('\n'), observedGeneration: driftedGeneration },
      ],
    },
  }
}

const html = (data: ReturnType<typeof release>) => renderToString(<FluxHelmReleaseRenderer data={data} />).replaceAll('<!-- -->', '')

describe('HelmRelease drift', () => {
  it('names the objects and says whether Flux corrects them', () => {
    const warn = html(release({ mode: 'warn' }))
    expect(warn).toContain('Drift detected')
    expect(warn).toContain(`<span>${changed}</span>`)
    expect(warn).toContain('Flux only reports it.')
    expect(warn).toContain('Report only')
    expect(html(release({ mode: 'enabled' }))).toContain('Flux is set to correct them.')
  })

  it('reads a suspended release as last checked before it was suspended', () => {
    const out = html(release({ mode: 'warn', suspend: true }))
    expect(out).toContain('Drift detected before Flux was suspended')
    expect(out).not.toContain('Flux only reports it.')
    expect(out).toContain('bg-sky-50')
    const amberCondition = 'border-l-2 border-amber-400/60'
    expect(out).not.toContain(amberCondition)
    expect(html(release({ mode: 'warn' }))).toContain(amberCondition)
  })

  it.each([
    ['nothing drifted', { mode: 'warn', drifted: 'False' }],
    ['detection was turned off since', { mode: 'disabled' }],
    ['detection was removed since', {}],
    ['Ready describes a newer spec', { mode: 'warn', readyGeneration: 2 }],
  ])('says nothing when %s', (_, options) => {
    const out = html(release(options))
    expect(out).not.toContain('Drift detected')
    expect(out).not.toContain('failing')
    expect(getFluxHelmReleaseMessage(release(options))).toBe('')
  })

  it('ignores drift left from before an upgrade that failed', () => {
    const failed = release({ mode: 'warn', ready: 'False' })
    expect(html(failed)).not.toContain('Drift detected')
    expect(getFluxHelmReleaseMessage(failed)).toBe('ready message')
  })

  it('still reports drift while a correction keeps failing', () => {
    expect(html(release({ mode: 'enabled', ready: 'Unknown' }))).toContain('Flux is set to correct them.')
  })

  it('reports drift when the controller recorded no generation', () => {
    const data = release({ mode: 'warn' })
    delete (data.status.conditions[1] as { observedGeneration?: number }).observedGeneration
    expect(html(data)).toContain('Drift detected')
  })

  it('shows the first objects of a long list', () => {
    const objects = Array.from({ length: 8 }, (_, i) => `ConfigMap/apps/c${i} removed`)
    const out = html(release({ mode: 'warn', objects }))
    expect(out).toContain('<span>ConfigMap/apps/c4 removed</span>')
    expect(out).not.toContain('<span>ConfigMap/apps/c5 removed</span>')
    expect(out).toContain('3 more, listed under Conditions')
  })

  it('gives a Ready release its message in the table', () => {
    expect(getFluxHelmReleaseMessage(release({ mode: 'warn' }))).toBe(`Drifted: ${changed}`)
  })
})
