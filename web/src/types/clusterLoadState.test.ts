import { describe, expect, it } from 'vitest'
import { dashboardClusterLoadState } from './clusterLoadState'

describe('dashboardClusterLoadState', () => {
  it('says custom resources are loading in words', () => {
    expect(dashboardClusterLoadState({ partialData: ['custom resources'] })).toMatchObject({
      loading: true,
      message: 'Loading custom resources…',
    })
  })

  it('lists kinds when more than custom resources are loading', () => {
    expect(dashboardClusterLoadState({ partialData: ['Pod', 'custom resources'] }).message).toBe(
      'Still loading: Pod, custom resources',
    )
  })

  it('is idle once nothing is loading', () => {
    expect(dashboardClusterLoadState({}).loading).toBe(false)
  })
})
