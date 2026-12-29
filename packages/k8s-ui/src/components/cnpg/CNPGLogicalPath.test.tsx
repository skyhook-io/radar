import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { CNPGLogicalPathView } from './CNPGLogicalPath'
import type { CNPGLogicalPath } from './logicalReplication'

const path: CNPGLogicalPath = {
  subscription: { namespace: 'db', name: 'sub', cluster: 'pg', applied: true },
  externalCluster: { name: 'upstream', declared: true },
  publisher: { kind: 'external', reason: 'the external cluster names no host' },
  publication: { name: 'pub' },
  slot: { name: 'sub' },
  failover: { text: 'unknown', tone: 'unknown' },
}

describe('CNPGLogicalPathView', () => {
  it('says unknown parts of the path in words, never as "?"', () => {
    const html = renderToStaticMarkup(<CNPGLogicalPathView path={path} />)
    expect(html).toContain('external cluster upstream')
    expect(html).toContain('database unknown')
    expect(html).not.toMatch(/upstream<\/span>\/\?|\/\?/)
  })

  it('keeps raw CRD host paths and pg_stat_subscription details out of inline copy and distinguishes undeclared/unset external clusters', () => {
    const declared = renderToStaticMarkup(<CNPGLogicalPathView path={path} />)
    expect(declared).toContain('From external cluster upstream')
    expect(declared).toContain('Apply errors and replication lag are not reported')
    expect(declared).not.toContain('spec.externalClusters[')
    expect(declared).not.toContain('pg_stat_subscription')

    const undeclared = renderToStaticMarkup(
      <CNPGLogicalPathView path={{ ...path, externalCluster: { name: 'missing-ext', declared: false } }} />,
    )
    expect(undeclared).toContain('Subscription references missing-ext')
    expect(undeclared).not.toContain('From external cluster missing-ext')

    const unset = renderToStaticMarkup(
      <CNPGLogicalPathView path={{ ...path, externalCluster: { declared: false } }} />,
    )
    expect(unset).toContain('The Subscription does not name an external cluster')
    expect(unset).not.toContain('No external cluster configured on the subscriber')
  })
})
