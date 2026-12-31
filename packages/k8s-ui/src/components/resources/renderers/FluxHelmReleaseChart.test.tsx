import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { FluxHelmReleaseRenderer } from './FluxHelmReleaseRenderer'
import { FluxHelmReleaseCell } from './flux-cells'

const release = (spec: object, history: object[] = []) => ({
  apiVersion: 'helm.toolkit.fluxcd.io/v2', kind: 'HelmRelease', metadata: { name: 'cache', namespace: 'infra' },
  spec, status: { history },
})
const rows = (data: object) => {
  const html = renderToStaticMarkup(<FluxHelmReleaseRenderer data={data} />)
  const section = html.slice(html.indexOf('>Chart<'), html.indexOf('>Configuration<'))
  return section.replace(/<[^>]*(>|$)/g, ' ').replace(/\s+/g, ' ').replace(/^>Chart /, '').trim()
}
const chartRef = { chartRef: { kind: 'OCIRepository', name: 'cache-oci', namespace: 'flux-system' } }
const failed = { version: 2, status: 'failed', chartName: 'redis', chartVersion: '19.0.0' }
const deployed = { version: 1, status: 'deployed', chartName: 'redis', chartVersion: '18.6.1' }

describe('HelmRelease chart', () => {
  it('names the source of spec.chartRef and claims no version constraint or strategy', () => {
    expect(rows(release(chartRef, [failed, deployed]))).toBe('Chart redis Source Kind OCIRepository Source Name cache-oci Source Namespace flux-system')
    expect(rows(release(chartRef))).toBe('Source Kind OCIRepository Source Name cache-oci Source Namespace flux-system')
  })
  it('keeps the template fields and Flux defaults of spec.chart', () => {
    const template = { chart: { spec: { chart: 'redis', sourceRef: { kind: 'HelmRepository', name: 'bitnami' } } } }
    expect(rows(release(template))).toBe('Chart redis Version * Source Kind HelmRepository Source Name bitnami Reconcile Strategy ChartVersion')
  })
  it('names the chart in the table once Flux has installed it', () => {
    const cell = (history: object[]) => renderToStaticMarkup(<FluxHelmReleaseCell resource={release(chartRef, history)} column="chart" />)
    expect(cell([failed, deployed])).toContain('redis')
    expect(cell([failed])).toContain('redis')
    expect(cell([deployed, { ...failed, chartName: 'valkey' }])).toContain('redis')
    expect(cell([])).toContain('>-<')
    const replaced = { chart: { spec: { chart: 'valkey', sourceRef: {} } } }
    expect(renderToStaticMarkup(<FluxHelmReleaseCell resource={release(replaced, [failed, deployed])} column="chart" />)).toContain('redis')
    expect(renderToStaticMarkup(<FluxHelmReleaseCell resource={release(replaced)} column="chart" />)).toContain('valkey')
  })
})
