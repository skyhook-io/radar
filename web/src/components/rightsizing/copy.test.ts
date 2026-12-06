import { describe, expect, it } from 'vitest'
import {
  getRightsizingMetricsRequiredBody,
  getRightsizingScanSurfaceState,
  RIGHTSIZING_EMBEDDED_METRICS_REQUIRED_BODY,
  RIGHTSIZING_METRICS_REQUIRED_BODY,
  RIGHTSIZING_METRICS_REQUIRED_TITLE,
  RIGHTSIZING_SCAN_DESCRIPTION,
  RIGHTSIZING_SCAN_METHODOLOGY,
} from './RightsizingScanView'

describe('rightsizing scan copy', () => {
  it('sets expectations without claiming efficiency or savings', () => {
    const copy = `${RIGHTSIZING_SCAN_DESCRIPTION} ${RIGHTSIZING_SCAN_METHODOLOGY}`
    expect(copy).toContain('CPU and memory requests')
    expect(copy).toContain('increase, reduce, or review')
    expect(copy).toContain('Radar never changes them')
    expect(copy).toContain('CPU P95 and memory maximum')
    expect(copy).toContain('Memory reductions require verifiable restart history')
    expect(copy.toLowerCase()).not.toContain('efficiency')
    expect(copy.toLowerCase()).not.toContain('savings')
  })

  it('describes the metrics contract without assuming one provider or cost source', () => {
    const copy = `${RIGHTSIZING_METRICS_REQUIRED_TITLE} ${RIGHTSIZING_METRICS_REQUIRED_BODY}`
    expect(copy).toContain('Metrics history')
    expect(copy).toContain('PromQL-compatible metrics backend')
    expect(copy).toContain('7 days')
    expect(copy).toContain('Prometheus, VictoriaMetrics, Thanos, or Mimir')
    expect(RIGHTSIZING_METRICS_REQUIRED_BODY).toContain('\nCost Overview')
    expect(copy).not.toContain('OpenCost')
    expect(copy).not.toContain('Kubecost')
  })

  it('routes embedded configuration through the host instead of standalone Settings', () => {
    expect(RIGHTSIZING_EMBEDDED_METRICS_REQUIRED_BODY).toContain('host application')
    expect(RIGHTSIZING_EMBEDDED_METRICS_REQUIRED_BODY).not.toContain('Settings')
  })

  it('omits Cost Overview from metrics-required copy when cost is disabled', () => {
    const standalone = getRightsizingMetricsRequiredBody({
      settingsAvailable: true,
      costDisabled: true,
    })
    expect(standalone).toContain('7 days of Kubernetes workload history')
    expect(standalone).not.toContain('Cost Overview')

    const embedded = getRightsizingMetricsRequiredBody({
      settingsAvailable: false,
      costDisabled: true,
    })
    expect(embedded).toContain('7 days of Kubernetes workload history')
    expect(embedded).toContain('host application')
    expect(embedded).not.toContain('Cost Overview')

    expect(
      getRightsizingMetricsRequiredBody({ settingsAvailable: true, costDisabled: false }),
    ).toBe(RIGHTSIZING_METRICS_REQUIRED_BODY)
    expect(
      getRightsizingMetricsRequiredBody({ settingsAvailable: false, costDisabled: false }),
    ).toBe(RIGHTSIZING_EMBEDDED_METRICS_REQUIRED_BODY)
  })

  it('retains a prior snapshot after a failed rerun but treats a first-run failure as fatal', () => {
    expect(
      getRightsizingScanSurfaceState({
        statusLoading: false,
        hasStatus: true,
        connected: true,
        pending: false,
        hasResult: true,
        hasError: true,
        resultState: 'complete',
      }),
    ).toBe('results')
    expect(
      getRightsizingScanSurfaceState({
        statusLoading: false,
        hasStatus: true,
        connected: true,
        pending: false,
        hasResult: false,
        hasError: true,
      }),
    ).toBe('fatal_error')
  })

  it('waits for the retained scan lookup before offering a first run', () => {
    expect(getRightsizingScanSurfaceState({
      statusLoading: false, hasStatus: true, connected: true, scanLoading: true,
      pending: false, hasResult: false, hasError: false,
    })).toBe('loading_scan')
  })

  it('does not auto-scan a connected first visit', () => {
    expect(
      getRightsizingScanSurfaceState({
        statusLoading: false,
        hasStatus: true,
        connected: true,
        pending: false,
        hasResult: false,
        hasError: false,
      }),
    ).toBe('first_run')
  })
})
