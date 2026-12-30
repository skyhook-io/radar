import { describe, expect, it } from 'vitest'
import { trafficSourceName } from './sourceName'

describe('trafficSourceName', () => {
  it('spells known sources as their products do, and capitalizes the rest', () => {
    expect(trafficSourceName('istio')).toBe('Istio')
    expect(trafficSourceName('cilium')).toBe('Cilium')
  })
})
