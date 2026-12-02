import { describe, expect, it } from 'vitest'
import { collapseCidrRuns, summarizeNetworkPolicy } from './network-policy-summary'
import { largePolicySpec, nameIn } from './network-policy-fixtures'

const onlyGroup = (spec: any, ns = 'ns1', dir: 'ingress' | 'egress' = 'ingress') => {
  const rules = summarizeNetworkPolicy(spec, ns)[dir].rules
  expect(rules).toHaveLength(1)
  return rules[0].groups
}

describe('summarizeNetworkPolicy', () => {
  it('names the target in words', () => {
    expect(summarizeNetworkPolicy({ podSelector: {} }, 'payments').target).toBe('All pods in payments')
    expect(summarizeNetworkPolicy({ podSelector: {} }).target).toBe('All pods in this namespace')
    expect(
      summarizeNetworkPolicy({ podSelector: { matchExpressions: [{ key: 'tier', operator: 'In', values: ['web'] }] } }).target,
    ).toBe('tier In (web)')
  })

  it('says when policyTypes were defaulted', () => {
    expect(summarizeNetworkPolicy({ podSelector: {} }).defaultedTypes).toBe(true)
    expect(summarizeNetworkPolicy({ podSelector: {}, policyTypes: ['Ingress'] }).defaultedTypes).toBe(false)
  })

  it('reads a direction with no rules as deny-all', () => {
    const s = summarizeNetworkPolicy({ podSelector: {} })
    expect(s.ingress).toEqual({ restricted: true, denyAll: true, allowsAll: false, rules: [] })
    expect(s.egress.restricted).toBe(false)

    const e = summarizeNetworkPolicy({ podSelector: {}, policyTypes: ['Egress'] })
    expect(e.egress.denyAll).toBe(true)
    expect(e.ingress.restricted).toBe(false)
  })

  it('reads a rule with no peers and no ports as allowing everything', () => {
    expect(summarizeNetworkPolicy({ podSelector: {}, ingress: [{}] }).ingress.allowsAll).toBe(true)
    expect(summarizeNetworkPolicy({ podSelector: {}, ingress: [{ from: [] }, { from: [{ podSelector: {} }] }] }).ingress.allowsAll).toBe(true)
    expect(summarizeNetworkPolicy({ podSelector: {}, ingress: [{ ports: [{ port: 80 }] }] }).ingress.allowsAll).toBe(false)
    expect(summarizeNetworkPolicy({ podSelector: {}, ingress: [{ from: [{ namespaceSelector: {} }] }] }).ingress.allowsAll).toBe(false)
  })

  it('reads an empty or missing peer list as any source / destination', () => {
    expect(onlyGroup({ ingress: [{ from: [] }] })).toEqual([
      expect.objectContaining({ kind: 'any', title: 'Any source' }),
    ])
    expect(onlyGroup({ ingress: [{}] })[0]).toMatchObject({ kind: 'any', title: 'Any source' })
    expect(onlyGroup({ policyTypes: ['Egress'], egress: [{ ports: [{ port: 53 }] }] }, 'ns1', 'egress')[0])
      .toMatchObject({ kind: 'any', title: 'Any destination' })
  })

  it('groups plain pod selectors into one group', () => {
    expect(onlyGroup({ ingress: [{ from: [{ podSelector: {} }] }] })[0]).toMatchObject({ kind: 'pods', title: 'Any pod in ns1' })

    const two = onlyGroup({
      ingress: [{ from: [{ podSelector: { matchLabels: { app: 'a' } } }, { podSelector: { matchLabels: { app: 'b' } } }] }],
    })
    expect(two).toHaveLength(1)
    expect(two[0]).toMatchObject({ kind: 'pods', title: 'Pods in ns1 matching any of' })
    expect(two[0].items.map((i) => i.label)).toEqual(['app=a', 'app=b'])

    const withAll = onlyGroup({ ingress: [{ from: [{ podSelector: {} }, { podSelector: { matchLabels: { app: 'a' } } }] }] })
    expect(withAll).toHaveLength(1)
    expect(withAll[0].title).toBe('Any pod in ns1')
  })

  it('merges name-only namespace peers into one namespaces group', () => {
    const groups = onlyGroup({
      ingress: [{
        from: [
          { namespaceSelector: nameIn('a', 'b') },
          { namespaceSelector: { matchLabels: { 'kubernetes.io/metadata.name': 'c' } } },
          { podSelector: {}, namespaceSelector: { matchLabels: { 'kubernetes.io/metadata.name': 'd' } } },
        ],
      }],
    })
    expect(groups).toHaveLength(1)
    expect(groups[0]).toMatchObject({ kind: 'namespaces', title: 'Any pod in 4 namespaces', raw: ['a', 'b', 'c', 'd'] })
    expect(groups[0].items.map((i) => i.label)).toEqual(['a', 'b', 'c', 'd'])

    const single = onlyGroup({ ingress: [{ from: [{ namespaceSelector: nameIn('analytics') }] }] })[0]
    expect(single).toMatchObject({ title: 'Any pod in analytics', raw: ['analytics'], items: [] })
    expect(onlyGroup({ ingress: [{ from: [{ namespaceSelector: {} }] }] })[0].title).toBe('Any pod in any namespace')

    const other = onlyGroup({ ingress: [{ from: [{ namespaceSelector: { matchLabels: { team: 'x' } } }] }] })[0]
    expect(other).toMatchObject({ kind: 'namespaceSelector', title: 'Any pod in namespaces matching any of' })
    expect(other.items[0].label).toBe('team=x')
  })

  it('keeps a pod selector inside a namespace selector as one AND peer', () => {
    const g = onlyGroup({
      ingress: [{
        from: [{
          podSelector: { matchLabels: { app: 'radar' } },
          namespaceSelector: { matchLabels: { 'kubernetes.io/metadata.name': 'radar' } },
        }],
      }],
    })
    expect(g).toHaveLength(1)
    expect(g[0].kind).toBe('podsInNamespaces')
    expect(g[0].items[0]).toMatchObject({ label: 'app=radar', detail: 'in kubernetes.io/metadata.name=radar' })
  })

  it('groups the large ipBlock rule and collapses the /32 run', () => {
    const rules = summarizeNetworkPolicy(largePolicySpec, 'payments').ingress.rules
    const ip = rules[2].groups[0]
    expect(ip).toMatchObject({ kind: 'ipBlocks', title: '261 IP ranges' })
    expect(ip.raw).toHaveLength(261)
    expect(ip.items).toHaveLength(6)
    const [run, ...networks] = ip.items
    expect(run.label).toBe('10.42.0–255.0/32')
    expect(networks.map((i) => i.label)).toEqual([
      '192.168.10.0/24', '192.168.12.0/24', '192.168.20.0/24', '192.168.30.0/24', '192.168.40.0/24',
    ])
    expect(run).toMatchObject({ detail: '× 256' })
    expect(run.members).toHaveLength(256)
  })

  it('counts one IP range in the singular and never collapses an except block', () => {
    expect(onlyGroup({ ingress: [{ from: [{ ipBlock: { cidr: '10.0.0.0/8' } }] }] })[0].title).toBe('1 IP range')

    const g = onlyGroup({
      ingress: [{
        from: [
          { ipBlock: { cidr: '10.0.0.0/24' } },
          { ipBlock: { cidr: '10.0.1.0/24', except: ['10.0.1.0/28'] } },
          { ipBlock: { cidr: '10.0.2.0/24' } },
        ],
      }],
    })[0]
    expect(g.items.map((i) => i.label)).toEqual(['10.0.0.0/24', '10.0.2.0/24', '10.0.1.0/24'])
    expect(g.items[2].detail).toBe('except 10.0.1.0/28')
    expect(g.raw).toContain('10.0.1.0/24 except 10.0.1.0/28')
  })

  it('counts and copies a duplicated CIDR once', () => {
    const g = onlyGroup({ ingress: [{ from: [{ ipBlock: { cidr: '10.0.0.0/24' } }, { ipBlock: { cidr: '10.0.0.0/24' } }, { ipBlock: { cidr: '10.0.1.0/24' } }] }] })[0]
    expect(g.title).toBe('2 IP ranges')
    expect(g.raw).toEqual(['10.0.0.0/24', '10.0.1.0/24'])
  })

  it('still shows a source when name requirements select no namespace', () => {
    const g = onlyGroup({
      ingress: [{ from: [{ namespaceSelector: { matchLabels: { 'kubernetes.io/metadata.name': 'a' }, matchExpressions: [{ key: 'kubernetes.io/metadata.name', operator: 'In', values: ['b'] }] } }] }],
    })
    expect(g).toHaveLength(1)
    expect(g[0].kind).toBe('namespaceSelector')
    expect(g[0].items[0].label).toContain('kubernetes.io/metadata.name=a')
  })

  it('shows a duplicated except block once', () => {
    const peer = { ipBlock: { cidr: '10.0.0.0/8', except: ['10.1.0.0/16'] } }
    const g = onlyGroup({ ingress: [{ from: [peer, peer] }] })[0]
    expect(g.items).toHaveLength(1)
    expect(g.raw).toEqual(['10.0.0.0/8 except 10.1.0.0/16'])
  })

  it('intersects large name lists quickly', () => {
    const names = Array.from({ length: 60000 }, (_, i) => `ns-${i}`)
    const selector = {
      matchExpressions: [
        { key: 'kubernetes.io/metadata.name', operator: 'In', values: names },
        { key: 'kubernetes.io/metadata.name', operator: 'In', values: [...names].reverse() },
      ],
    }
    const started = performance.now()
    const g = onlyGroup({ ingress: [{ from: [{ namespaceSelector: selector }] }] })[0]
    expect(performance.now() - started).toBeLessThan(500)
    expect(g.raw).toHaveLength(60000)
  })

  it('handles a namespace list longer than the engine argument limit', () => {
    const names = Array.from({ length: 200000 }, (_, i) => `n${i}`)
    const spec = { ingress: [{ from: [{ namespaceSelector: { matchExpressions: [{ key: 'kubernetes.io/metadata.name', operator: 'In', values: names }] } }] }] }
    expect(onlyGroup(spec)[0].title).toBe('Any pod in 200000 namespaces')
  })

  it('orders groups inside a rule', () => {
    const g = onlyGroup({
      ingress: [{
        from: [
          { ipBlock: { cidr: '10.0.0.0/8' } },
          { podSelector: { matchLabels: { a: 'b' } }, namespaceSelector: { matchLabels: { t: 'x' } } },
          { namespaceSelector: { matchLabels: { t: 'x' } } },
          { namespaceSelector: nameIn('n') },
          { podSelector: {} },
        ],
      }],
    })
    expect(g.map((x) => x.kind)).toEqual(['pods', 'namespaces', 'namespaceSelector', 'podsInNamespaces', 'ipBlocks'])
  })

  it('formats ports and numbers rules from 1', () => {
    const rules = summarizeNetworkPolicy(largePolicySpec, 'payments').ingress.rules
    expect(rules.map((r) => r.index)).toEqual([1, 2, 3, 4])
    expect(rules[0].ports).toEqual([])
    expect(rules[3].ports).toEqual(['TCP/5432'])
  })

  it('survives malformed input', () => {
    expect(onlyGroup({ ingress: [{ from: null }] })[0].title).toBe('Any source')

    const empty = onlyGroup({ ingress: [{ from: [{}] }] })[0]
    expect(empty).toMatchObject({ kind: 'pods', title: 'Pods in ns1 matching any of' })
    expect(empty.items[0].label).toBe('?')

    expect(onlyGroup({ ingress: [{ from: [{ ipBlock: {} }] }] })[0].items[0].label).toBe('?')
    expect(onlyGroup({ ingress: [{ from: [{ podSelector: { matchLabels: { port: 80 } } }] }] })[0].items[0].label).toBe('port=80')
  })
})

describe('collapseCidrRuns', () => {
  it('collapses three or more consecutive addresses regardless of input order', () => {
    expect(collapseCidrRuns(['10.0.0.3/32', '10.0.0.1/32', '10.0.0.2/32'])).toEqual([
      { label: '10.0.0.1–3/32', detail: '× 3', members: ['10.0.0.1/32', '10.0.0.2/32', '10.0.0.3/32'] },
    ])
  })

  it('leaves two consecutive addresses alone', () => {
    expect(collapseCidrRuns(['10.0.0.1/32', '10.0.0.2/32']).map((i) => i.label)).toEqual(['10.0.0.1/32', '10.0.0.2/32'])
  })

  it('splits a run at a gap', () => {
    const labels = collapseCidrRuns(['10.0.0.1/32', '10.0.0.2/32', '10.0.0.4/32', '10.0.0.5/32', '10.0.0.6/32']).map((i) => i.label)
    expect(labels).toEqual(['10.0.0.1/32', '10.0.0.2/32', '10.0.0.4–6/32'])
  })

  it('finds a run even when a range of another prefix length sorts inside it', () => {
    expect(collapseCidrRuns(['10.0.0.0/24', '10.0.1.0/24', '10.0.1.128/25', '10.0.2.0/24']).map((i) => i.label)).toEqual([
      '10.0.0–2.0/24',
      '10.0.1.128/25',
    ])
  })

  it('does not run across prefix lengths', () => {
    expect(collapseCidrRuns(['10.0.0.0/24', '10.0.1.0/32', '10.0.2.0/24'])).toHaveLength(3)
  })

  it('keeps IPv6 and unparsable values after IPv4, in input order', () => {
    expect(collapseCidrRuns(['fd00::/64', '10.0.0.0/8', 'bogus']).map((i) => i.label)).toEqual(['10.0.0.0/8', 'fd00::/64', 'bogus'])
  })

  it('folds tens of thousands of addresses quickly', () => {
    const cidrs = Array.from({ length: 40000 }, (_, i) => `10.${(i >> 16) & 255}.${(i >> 8) & 255}.${i & 255}/32`)
    const start = performance.now()
    const items = collapseCidrRuns(cidrs)
    expect(performance.now() - start).toBeLessThan(500)
    expect(items.reduce((n, item) => n + item.members.length, 0)).toBe(40000)
  })

  it('counts an exact duplicate once and never merges overlapping ranges', () => {
    expect(collapseCidrRuns(['10.0.0.1/32', '10.0.0.1/32'])).toHaveLength(1)
    expect(collapseCidrRuns(['10.1.0.0/16', '10.0.0.0/8']).map((i) => i.label)).toEqual(['10.0.0.0/8', '10.1.0.0/16'])
  })
})
