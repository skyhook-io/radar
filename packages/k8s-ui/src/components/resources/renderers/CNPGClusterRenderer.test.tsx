import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { CNPGClusterRenderer } from './CNPGClusterRenderer'
import { getCNPGClusterStatus } from '../resource-utils-cnpg'

const cluster = (phase: string, readyInstances: number, extra: any = {}) => ({
  apiVersion: 'postgresql.cnpg.io/v1',
  kind: 'Cluster',
  metadata: { name: 'pg', namespace: 'db' },
  spec: { instances: 3 },
  status: { phase, readyInstances, ...extra },
})

const html = (resource: any) => renderToString(<CNPGClusterRenderer data={resource} />)

describe('CNPGClusterRenderer — the drawer must not contradict the badge', () => {
  it('does not raise Degraded for a shortfall the phase already explains', () => {
    // Mid-switchover at 2/3 is the operation, not a fault. The badge says
    // "Switchover"; the drawer used to say "Degraded Cluster" beside it.
    const switching = cluster('Switchover in progress', 2)
    expect(getCNPGClusterStatus(switching).text).toBe('Switchover')
    expect(html(switching)).not.toContain('Degraded Cluster')
  })

  it.each([
    ['Upgrading cluster', 'transient'],
    ['Waiting for user action', 'attention'],
    ['Failing over', 'failing'],
    ['Cluster is unrecoverable and needs manual intervention', 'terminal'],
  ])('suppresses the Degraded banner during %s (%s)', (phase) => {
    expect(html(cluster(phase, 2))).not.toContain('Degraded Cluster')
  })

  it('still raises Degraded when the phase does NOT explain the shortfall', () => {
    // The regression guard for the fix: a settled cluster missing an instance
    // is a genuine problem, and both surfaces must say so.
    const settled = cluster('Cluster in healthy state', 2)
    expect(getCNPGClusterStatus(settled).text).toBe('Degraded')
    expect(html(settled)).toContain('Degraded Cluster')
  })

  it('still raises Cluster Down for a was-up cluster at zero ready, whatever the phase', () => {
    // No phase excuses a database that was serving and now has nothing ready.
    // readyInstances is OMITTED — the shape CNPG actually emits for zero ready —
    // and currentPrimary is the "was up" signal that tells this apart from a
    // first bootstrap.
    const wasUpDown = {
      apiVersion: 'postgresql.cnpg.io/v1',
      kind: 'Cluster',
      metadata: { name: 'pg', namespace: 'db' },
      spec: { instances: 3 },
      status: { phase: 'Upgrading cluster', currentPrimary: 'pg-1' },
    }
    expect(html(wasUpDown)).toContain('Cluster Down')
  })

  it('does not raise Cluster Down for a bootstrapping cluster with no primary yet', () => {
    // Reported (phase) but no primary elected and readyInstances omitted — the
    // shape a fresh cluster emits. A red banner here is the false alarm the
    // availability verdict exists to prevent.
    const bootstrapping = {
      apiVersion: 'postgresql.cnpg.io/v1',
      kind: 'Cluster',
      metadata: { name: 'pg', namespace: 'db' },
      spec: { instances: 3 },
      status: { phase: 'Setting up primary' },
    }
    expect(html(bootstrapping)).not.toContain('Cluster Down')
  })

  it('renders a failed last backup at the same tier as the badge and detector', () => {
    // Three surfaces, one severity: badge `degraded`, Go SeverityWarning, and
    // the banner. An error banner made the drawer the loudest of the three.
    const failed = cluster('Cluster in healthy state', 3, {
      conditions: [{ type: 'LastBackupSucceeded', status: 'False', reason: 'BackupFailed', message: 'upload rejected' }],
    })
    const out = html(failed)
    expect(out).toContain('Last backup failed')
    expect(getCNPGClusterStatus(failed).level).toBe('degraded')
    // AlertBanner keys its tone off the variant; the error tone must be absent
    // for this banner while the warning tone is present.
    const banner = out.slice(out.indexOf('Last backup failed') - 400, out.indexOf('Last backup failed'))
    expect(banner).not.toMatch(/status-unhealthy|text-red-/)
  })
})

describe('the WAL banner must not claim nothing else looks wrong when something does', () => {
  const walFailing = (phase: string, ready: number) => cluster(phase, ready, {
    conditions: [{ type: 'ContinuousArchiving', status: 'False', reason: 'ContinuousArchivingFailing' }],
  })
  const CLAIM = 'All reported instances are ready'

  it('makes the claim on a genuinely healthy cluster', () => {
    expect(html(walFailing('Cluster in healthy state', 3))).toContain(CLAIM)
  })

  it('drops it mid-switchover, where a Switchover banner sits right above', () => {
    // Regression guard for a sibling the phase gate itself introduced: this
    // clause used to be suppressed by isDegraded, which a phase-explained
    // shortfall no longer sets.
    const out = html(walFailing('Switchover in progress', 2))
    expect(out).toContain('Switchover in Progress')
    expect(out).not.toContain(CLAIM)
  })

  it.each(['Waiting for user action', 'Upgrading cluster', 'Failing over'])('drops it during %s', (phase) => {
    expect(html(walFailing(phase, 2))).not.toContain(CLAIM)
  })

  it('includes operator message and transition age in tightened WAL archiving copy', () => {
    const twoHoursAgo = new Date(Date.now() - 2 * 60 * 60 * 1000).toISOString()
    const out = html(cluster('Cluster in healthy state', 3, {
      conditions: [{ type: 'ContinuousArchiving', status: 'False', reason: 'ContinuousArchivingFailing', message: 's3 upload denied', lastTransitionTime: twoHoursAgo }],
    }))
    expect(out).toContain('Last WAL archival failed')
    expect(out).toContain('failing for 2h')
    expect(out).toContain('All reported instances are ready.')
    expect(out).toContain('Operator: s3 upload denied')
  })

  it('drops "All reported instances are ready" when another chronic alert or unknown readiness is present', () => {
    const withUnusableVolume = cluster('Cluster in healthy state', 3, {
      unusablePVC: ['pg-3'],
      conditions: [{ type: 'ContinuousArchiving', status: 'False', reason: 'ContinuousArchivingFailing' }],
    })
    expect(html(withUnusableVolume)).not.toContain(CLAIM)

    const withFailedBackup = cluster('Cluster in healthy state', 3, {
      conditions: [
        { type: 'ContinuousArchiving', status: 'False', reason: 'ContinuousArchivingFailing' },
        { type: 'LastBackupSucceeded', status: 'False', reason: 'LastBackupFailed' },
      ],
    })
    expect(html(withFailedBackup)).not.toContain(CLAIM)

    const unknownPhase = cluster('Unknown phase', 3, {
      conditions: [{ type: 'ContinuousArchiving', status: 'False', reason: 'ContinuousArchivingFailing' }],
    })
    expect(html(unknownPhase)).not.toContain(CLAIM)

    const unknownReady = {
      apiVersion: 'postgresql.cnpg.io/v1',
      kind: 'Cluster',
      metadata: { name: 'pg', namespace: 'db' },
      spec: { instances: 3 },
      status: {
        phase: 'Cluster in healthy state',
        conditions: [{ type: 'ContinuousArchiving', status: 'False', reason: 'ContinuousArchivingFailing' }],
      },
    }
    expect(html(unknownReady)).not.toContain(CLAIM)
  })
})

describe('CNPGClusterRenderer — banner deduplication, cert consolidation, and overflow disclosure', () => {
  it.each(['Switchover in progress', 'Failing over'])('suppresses Switchover Pending during %s when targetPrimary differs', (phase) => {
    const out = html(cluster(phase, 2, { currentPrimary: 'pg-1', targetPrimary: 'pg-2' }))
    expect(out).not.toContain('Switchover Pending')
    expect(out).toContain('pg-1')
    expect(out).toContain('pg-2')
  })

  it('handles targetPrimary === "pending" cleanly during failover', () => {
    const out = html(cluster('Failing over', 2, { currentPrimary: 'pg-1', targetPrimary: 'pending' }))
    expect(out).toContain('Failing over from pg-1; waiting for a new primary.')
    expect(out).not.toContain('to pending')
    expect(out).toContain('Pending election')
    expect(out).not.toContain('Switchover Pending')
  })

  it('still shows Switchover Pending when targetPrimary differs outside active switchover or failover', () => {
    const out = html(cluster('Cluster in healthy state', 3, { currentPrimary: 'pg-1', targetPrimary: 'pg-2' }))
    expect(out).toContain('Switchover Pending')
  })

  it('consolidates expired, critical, and warning certificates into one banner at worst severity', () => {
    const daysFromNow = (days: number) => new Date(Date.now() + days * 24 * 60 * 60 * 1000).toISOString()
    const mixed = cluster('Cluster in healthy state', 3, {
      certificates: {
        expirations: {
          'pg-ca': daysFromNow(-2),
          'pg-server': daysFromNow(3),
          'pg-replication': daysFromNow(15),
        },
      },
    })
    const out = html(mixed)
    const beforeSection = out.slice(0, out.indexOf('Cluster Overview'))
    expect(beforeSection.match(/Certificates? Expir/g)).toHaveLength(1)
    expect(beforeSection).toContain('text-red-')
    expect(beforeSection).toContain('pg-ca')
    expect(beforeSection).toContain('pg-server')
    expect(beforeSection).toContain('pg-replication')

    const criticalPlusWarning = cluster('Cluster in healthy state', 3, {
      certificates: {
        expirations: {
          'pg-server': daysFromNow(3),
          'pg-replication': daysFromNow(15),
        },
      },
    })
    expect(html(criticalPlusWarning)).toContain('Certificates Expiring Soon')

    const warnOnly = cluster('Cluster in healthy state', 3, {
      certificates: {
        expirations: {
          'pg-server': daysFromNow(15),
          'pg-replication': daysFromNow(20),
        },
      },
    })
    const warnBeforeSection = html(warnOnly).slice(0, html(warnOnly).indexOf('Cluster Overview'))
    expect(warnBeforeSection).toContain('Certificate Expiry Warning')
    expect(warnBeforeSection).toContain('text-amber-')
    expect(warnBeforeSection).not.toContain('text-red-')
  })

  it('prioritises Cluster Down and Unusable storage volume above WAL failure and names the hidden alert with error styling', () => {
    const out = html(cluster('Cluster in healthy state', 0, {
      currentPrimary: 'pg-1',
      unusablePVC: ['pg-2'],
      conditions: [{ type: 'ContinuousArchiving', status: 'False', reason: 'ContinuousArchivingFailing' }],
    }))
    const beforeSection = out.slice(0, out.indexOf('Cluster Overview'))
    const disclosureStart = beforeSection.indexOf('aria-expanded="false"')
    expect(disclosureStart).toBeGreaterThan(-1)
    const visiblePart = beforeSection.slice(0, disclosureStart)
    const overflowPart = beforeSection.slice(disclosureStart)
    const summaryPart = overflowPart.slice(0, overflowPart.indexOf('inert=""'))

    expect(visiblePart).toContain('Cluster Down')
    expect(visiblePart).toContain('Unusable storage volume')
    expect(summaryPart).toContain('1 more alert: WAL archiving failing — latest recovery point uncertain')
    expect(summaryPart).toContain('text-red-')
    expect(overflowPart).toContain('inert=""')
  })

  it('ranks active availability incidents (failover, degraded) ahead of chronic WAL and cert alerts', () => {
    const daysFromNow = (days: number) => new Date(Date.now() + days * 24 * 60 * 60 * 1000).toISOString()
    for (const [phase, ready, expectedTitle] of [
      ['Failing over', 2, 'Failover in Progress'],
      ['Cluster in healthy state', 2, 'Degraded Cluster'],
    ] as const) {
      const out = html(cluster(phase, ready, {
        conditions: [{ type: 'ContinuousArchiving', status: 'False', reason: 'ContinuousArchivingFailing' }],
        certificates: { expirations: { 'pg-server': daysFromNow(3) } },
      }))
      const beforeSection = out.slice(0, out.indexOf('Cluster Overview'))
      const disclosureStart = beforeSection.indexOf('aria-expanded="false"')
      expect(disclosureStart).toBeGreaterThan(-1)
      const visiblePart = beforeSection.slice(0, disclosureStart)
      const summaryPart = beforeSection.slice(disclosureStart, beforeSection.indexOf('inert=""'))

      expect(visiblePart).toContain(expectedTitle)
      expect(visiblePart).toContain('WAL archiving is failing')
      expect(summaryPart).toContain('1 more alert: Certificate Expiring Soon')
      expect(summaryPart).toContain('text-red-')
    }
  })

  it('caps visible banners above Cluster Overview at 2, prioritises catastrophic alerts, and names hidden alerts in Disclosure', () => {
    const daysFromNow = (days: number) => new Date(Date.now() + days * 24 * 60 * 60 * 1000).toISOString()
    const catastrophic = cluster('Cluster is unrecoverable and needs manual intervention', 0, {
      currentPrimary: 'pg-1',
      instancesReportedState: {
        'pg-1': { isPrimary: true },
        'pg-2': { isPrimary: true },
      },
      conditions: [
        { type: 'ContinuousArchiving', status: 'False', reason: 'ContinuousArchivingFailing' },
        { type: 'LastBackupSucceeded', status: 'False', reason: 'LastBackupFailed' },
      ],
      certificates: {
        expirations: { 'pg-server': daysFromNow(15) },
      },
    })
    const out = html(catastrophic)
    const beforeSection = out.slice(0, out.indexOf('Cluster Overview'))
    const disclosureStart = beforeSection.indexOf('aria-expanded="false"')
    expect(disclosureStart).toBeGreaterThan(-1)
    const visiblePart = beforeSection.slice(0, disclosureStart)
    const overflowPart = beforeSection.slice(disclosureStart)
    const summaryPart = overflowPart.slice(0, overflowPart.indexOf('inert=""'))

    // Split-brain and terminal sit at the very top (top 2 directly rendered).
    expect(visiblePart).toContain('Potential Split-Brain Detected')
    expect(visiblePart).toContain('Cluster is unrecoverable')
    expect(visiblePart).not.toContain('WAL archiving is failing')
    expect(visiblePart).not.toContain('Last backup failed')

    // Overflow summary visibly names all hidden alerts with error styling.
    expect(summaryPart).toContain('4 more alerts: Cluster Down, WAL archiving failing — latest recovery point uncertain, Last backup failed, Certificate Expiry Warning')
    expect(summaryPart).toContain('text-red-')
    expect(overflowPart).toContain('inert=""')
  })

  it('ranks error alerts (unusable volume, WAL failure) above Switchover Pending warning', () => {
    const out = html(cluster('Cluster in healthy state', 3, {
      currentPrimary: 'pg-1',
      targetPrimary: 'pg-2',
      unusablePVC: ['pg-3'],
      conditions: [{ type: 'ContinuousArchiving', status: 'False', reason: 'ContinuousArchivingFailing' }],
    }))
    const beforeSection = out.slice(0, out.indexOf('Cluster Overview'))
    const disclosureStart = beforeSection.indexOf('aria-expanded="false"')
    const visiblePart = beforeSection.slice(0, disclosureStart)
    const summaryPart = beforeSection.slice(disclosureStart, beforeSection.indexOf('inert=""'))

    expect(visiblePart).toContain('Unusable storage volume')
    expect(visiblePart).toContain('WAL archiving is failing')
    expect(summaryPart).toContain('1 more alert: Switchover Pending')
    expect(summaryPart).toContain('text-amber-')
  })
})

describe('recovery points must be readable as ages, not raw machine timestamps', () => {
  const withBackup = (lastSuccessful: string) => ({
    apiVersion: 'postgresql.cnpg.io/v1',
    kind: 'Cluster',
    metadata: { name: 'pg', namespace: 'db' },
    spec: { instances: 2, backup: { barmanObjectStore: { destinationPath: 's3://bucket' } } },
    status: {
      phase: 'Cluster in healthy state',
      readyInstances: 2,
      lastSuccessfulBackup: lastSuccessful,
      firstRecoverabilityPoint: lastSuccessful,
    },
  })

  it('states how old the last successful backup is', () => {
    const old = new Date(Date.now() - 200 * 24 * 60 * 60 * 1000).toISOString()
    const html = renderToString(<CNPGClusterRenderer data={withBackup(old)} />)
    // The age is the whole point: a raw ISO string requires the reader to do
    // date arithmetic to notice their newest backup is 200 days old.
    expect(html).toContain('200d ago')
    // And the ISO form with its milliseconds must not survive as the display value.
    expect(html).not.toContain(old)
  })

  it('keeps the absolute timestamp beside the age', () => {
    // Age alone is the wrong unit here: "1d ago" next to "1d ago" is the same
    // string for events a week apart in a failure history.
    const at = '2026-01-30T09:40:37.000Z'
    const html = renderToString(<CNPGClusterRenderer data={withBackup(at)} />)
    expect(html).toContain('2026-01-30 09:40:37 UTC')
  })
})

describe('CNPGClusterRenderer — the replica-cluster role tracks live state, not stanza presence', () => {
  const withReplica = (replica: any, name = 'pg-eu') => ({
    apiVersion: 'postgresql.cnpg.io/v1',
    kind: 'Cluster',
    metadata: { name, namespace: 'db' },
    spec: { instances: 3, replica },
    status: { phase: 'Cluster in healthy state', readyInstances: 3 },
  })

  it('shows the Replica Cluster section for a genuine replica (replica mode enabled)', () => {
    const out = renderToString(<CNPGClusterRenderer data={withReplica({ source: 'pg-us', enabled: true })} />)
    expect(out).toContain('Replica Cluster')
    expect(out).toContain('Role')
    expect(out).toContain('pg-us')
  })

  it('shows Replica for a distributed-topology cluster whose primary is elsewhere', () => {
    const out = renderToString(
      <CNPGClusterRenderer data={withReplica({ source: 'pg-us', primary: 'pg-us', self: 'pg-eu' })} />,
    )
    expect(out).toContain('Replica Cluster')
  })

  it('drops the Replica label once a distributed replica is promoted, though the stanza remains', () => {
    // Promotion sets replica.primary to this cluster; the stanza is not removed.
    const out = renderToString(
      <CNPGClusterRenderer data={withReplica({ source: 'pg-us', primary: 'pg-eu', self: 'pg-eu' })} />,
    )
    expect(out).not.toContain('Replica Cluster')
  })

  it('drops the Replica label once a standalone replica is promoted (replica.enabled off)', () => {
    const out = renderToString(<CNPGClusterRenderer data={withReplica({ source: 'pg-us', enabled: false })} />)
    expect(out).not.toContain('Replica Cluster')
  })

  it('a normal standalone cluster shows no Replica Cluster section', () => {
    const out = renderToString(<CNPGClusterRenderer data={cluster('Cluster in healthy state', 3)} />)
    expect(out).not.toContain('Replica Cluster')
  })
})
