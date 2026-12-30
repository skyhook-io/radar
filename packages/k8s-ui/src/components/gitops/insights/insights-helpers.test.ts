import { describe, it, expect } from 'vitest'
import { SEVERITY_DOT } from '../../../utils/badge-colors'
import type { GitOpsChange } from '../../../types'
import {
  changeMatchesFacets,
  changeHealth,
  changeMatchesSearch,
  compactSource,
  entryTone,
  formatActivityEventHeading,
  gitopsToSeverity,
  healthStatusRank,
  historyRollbackBlockedReason,
  isArgoResourceSyncEligible,
  messageToPhase,
  missingResourceMessage,
  phaseToTone,
  resourceStatusCounts,
  syncStatusRank,
} from './insights-helpers'

function change(partial: Partial<GitOpsChange> & { ref: GitOpsChange['ref'] }): GitOpsChange {
  return { category: 'Unknown', hasDesired: true, hasLive: true, partial: false, ...partial }
}

describe('confirmed missing resources', () => {
  it('counts, filters and enables sync independently of stale health and sync', () => {
    const item = change({ ref: { kind: 'Secret', name: 'values' }, missing: true, hasLive: false, health: 'Healthy', sync: 'Synced' })
    expect(changeHealth(item)).toBe('Missing')
    expect(resourceStatusCounts([item]).missing).toBe(1)
    expect(changeMatchesFacets(item, new Set(['missing']))).toBe(true)
    expect(isArgoResourceSyncEligible(item, true)).toBe(true)
  })

  it.each(['OutOfSync', 'Unknown', undefined])('defers to the hazard before rollback advice for %s', (sync) => {
    expect(missingResourceMessage(sync, { hazard: 'Sync can delete resources.', rolledBack: true })).toBe('Not present in the cluster. See the sync warning above before syncing this Application.')
    expect(missingResourceMessage(sync, { hazard: 'Sync can delete resources.' })).toBe('Not present in the cluster. See the sync warning above before syncing this Application.')
  })

  it('keeps refresh advice for Synced even with hazard and rollback context', () => {
    expect(missingResourceMessage('Synced', { hazard: 'Sync can delete resources.', rolledBack: true })).toBe(missingResourceMessage('Synced'))
  })

  it('uses named rollback context and treats an empty hazard as absent', () => {
    expect(missingResourceMessage('OutOfSync', { rolledBack: true })).toBe('Declared in Git but not present in the cluster after a rollback. Sync can recreate it and undo the rollback.')
    expect(missingResourceMessage('OutOfSync', { hazard: '', rolledBack: true })).toBe(missingResourceMessage('OutOfSync', { rolledBack: true }))
    expect(missingResourceMessage('OutOfSync', { rolledBack: false })).toBe(missingResourceMessage('OutOfSync'))
  })

  it('defers creation advice to the sync hazard while preserving stale Synced refresh advice', () => {
    for (const sync of ['OutOfSync', 'Unknown', undefined]) {
      expect(missingResourceMessage(sync, { hazard: 'Resolve shared ownership before syncing.' })).toBe(
        'Not present in the cluster. See the sync warning above before syncing this Application.',
      )
    }
    expect(missingResourceMessage('Synced', { hazard: 'A pruning sync could delete everything.' })).toContain('Refresh')
  })

  it('warns that recreating a missing resource can undo a rollback', () => {
    for (const sync of ['OutOfSync', 'Unknown', undefined]) {
      expect(missingResourceMessage(sync, { rolledBack: true })).toBe(
        'Declared in Git but not present in the cluster after a rollback. Sync can recreate it and undo the rollback.',
      )
    }
  })

  it('prioritizes the sync hazard over rollback advice', () => {
    for (const sync of ['OutOfSync', 'Unknown', undefined]) {
      expect(missingResourceMessage(sync, { hazard: 'Resolve shared tracking.', rolledBack: true })).toBe(
        'Not present in the cluster. See the sync warning above before syncing this Application.',
      )
    }
    // Argo calling it Synced means the cluster view is stale: refresh, whatever the context.
    expect(missingResourceMessage('Synced', { hazard: 'Resolve shared tracking.', rolledBack: true })).toContain('Refresh the application')
    expect(missingResourceMessage('OutOfSync', {})).toContain('Review the desired changes and sync policy before deciding whether to sync.')
  })

  it('asks for a refresh when Argo still reports Synced', () => {
    expect(missingResourceMessage('Synced')).toContain('Refresh')
    expect(missingResourceMessage('Synced')).not.toContain('Review the desired changes and sync policy before deciding whether to sync.')
    expect(missingResourceMessage('OutOfSync')).toContain('Review the desired changes and sync policy before deciding whether to sync.')
  })

  it('explains wave-gated missing resources while preserving Synced and hazard precedence', () => {
    const blockedBy = [{ group: 'apps', kind: 'Deployment', namespace: 'shop', name: 'db' }]
    expect(missingResourceMessage('OutOfSync', { blockedBy })).toBe(
      'Not present in the cluster — did not run after Deployment/db failed.',
    )
    expect(missingResourceMessage('OutOfSync', { blockedBy, waveHeaderNamesBlocker: true })).toBe(
      'Not present — blocked by failed step above.',
    )
    expect(missingResourceMessage('OutOfSync', { blockedBy, rolledBack: true })).toContain('after Deployment/db failed')
    expect(missingResourceMessage('OutOfSync', { hazard: 'Resolve shared ownership.', blockedBy })).toContain('See the sync warning above')
    expect(missingResourceMessage('Synced', { blockedBy })).toContain('Refresh')
  })
})

describe('gitopsToSeverity', () => {
  it.each([
    ['critical', 'error'],
    ['Failed', 'error'],
    ['UpgradeFailed', 'error'],
    ['alert', 'alert'],
    ['warning', 'warning'],
    ['Terminating', 'warning'],
    ['Pending', 'warning'],
    ['info', 'info'],
    ['Progressing', 'info'],
    ['Reconciling', 'info'],
    ['Succeeded', 'success'],
    ['Healthy', 'success'],
    ['', 'neutral'],
    [undefined, 'neutral'],
    ['mystery-phase', 'neutral'],
  ] as const)('%s → %s', (input, expected) => {
    expect(gitopsToSeverity(input)).toBe(expected)
  })
})

describe('phaseToTone', () => {
  it('returns SEVERITY_DOT class for known phases', () => {
    expect(phaseToTone('Succeeded')).toBe(SEVERITY_DOT.success)
    expect(phaseToTone('Failed')).toBe(SEVERITY_DOT.error)
    expect(phaseToTone('Progressing')).toBe(SEVERITY_DOT.info)
    expect(phaseToTone('Pending')).toBe(SEVERITY_DOT.warning)
  })
  it('returns null when phase has no meaningful signal', () => {
    expect(phaseToTone(undefined)).toBeNull()
    expect(phaseToTone('')).toBeNull()
    expect(phaseToTone('mystery')).toBeNull()
  })
})

describe('messageToPhase', () => {
  it('detects success language', () => {
    expect(messageToPhase('Application was synced successfully')).toBe('succeeded')
    expect(messageToPhase('reconcile succeeded')).toBe('succeeded')
  })
  it('detects failure language', () => {
    expect(messageToPhase('reconciliation failed: context deadline')).toBe('failed')
    expect(messageToPhase('Helm upgrade error')).toBe('failed')
  })
  it('detects in-flight language', () => {
    expect(messageToPhase('progressing toward target state')).toBe('progressing')
    expect(messageToPhase('still reconciling')).toBe('progressing')
  })
  it('returns undefined when nothing matches', () => {
    expect(messageToPhase(undefined)).toBeUndefined()
    expect(messageToPhase('')).toBeUndefined()
    expect(messageToPhase('plain note')).toBeUndefined()
  })
})

describe('entryTone', () => {
  it('uses explicit phase when present', () => {
    const tone = entryTone({ phase: 'Succeeded' })
    expect(tone.dot).toBe(SEVERITY_DOT.success)
    expect(tone.inferredFrom).toBeUndefined()
  })
  it('falls back to message inference when phase is missing', () => {
    const tone = entryTone({ message: 'reconciliation failed' })
    expect(tone.dot).toBe(SEVERITY_DOT.error)
    expect(tone.inferredFrom).toBe('inferred from message')
  })
  it('returns neutral when neither phase nor message carries signal', () => {
    const tone = entryTone({})
    expect(tone.dot).toBe(SEVERITY_DOT.neutral)
    expect(tone.inferredFrom).toBe('no phase information')
  })
  it('gives warning dot to Argo Normal ResourceUpdated degradation transitions without miscoloring generic Normal prose', () => {
    expect(entryTone({ kind: 'event', reason: 'ResourceUpdated', phase: 'Normal', message: 'Updated health status: Healthy -> Degraded' }).dot).toBe(SEVERITY_DOT.warning)
    expect(entryTone({ kind: 'event', reason: 'ResourceUpdated', phase: 'Normal', message: 'Updated health status: -> Missing' }).dot).toBe(SEVERITY_DOT.warning)
    expect(entryTone({ kind: 'event', reason: 'ResourceUpdated', phase: 'Normal', message: 'Updated health status: Degraded -> Healthy' }).dot).toBe(SEVERITY_DOT.neutral)
    expect(entryTone({ kind: 'event', reason: 'ResourceUpdated', phase: 'Normal', message: 'Updated health status: error cleared' }).dot).toBe(SEVERITY_DOT.neutral)
  })
})

describe('formatActivityEventHeading', () => {
  it('promotes Argo ResourceUpdated status transitions into scannable headings', () => {
    expect(formatActivityEventHeading({
      kind: 'event',
      reason: 'ResourceUpdated',
      message: 'Updated health status: Healthy -> Degraded',
    })).toEqual({
      heading: 'Health: Healthy → Degraded',
      humanReadable: true,
      rawReason: 'ResourceUpdated',
      detailMessage: undefined,
    })
    expect(formatActivityEventHeading({
      kind: 'event',
      reason: 'ResourceUpdated',
      message: 'Updated sync status: -> OutOfSync',
    })).toEqual({
      heading: 'Sync: OutOfSync',
      humanReadable: true,
      rawReason: 'ResourceUpdated',
      detailMessage: undefined,
    })
    expect(formatActivityEventHeading({
      kind: 'event',
      reason: 'ResourceUpdated',
      message: 'Updated health status: Healthy -> Degraded, pod crashed',
    })).toEqual({
      heading: 'Health: Healthy → Degraded',
      humanReadable: true,
      rawReason: 'ResourceUpdated',
      detailMessage: 'pod crashed',
    })
    expect(formatActivityEventHeading({
      kind: 'event',
      reason: 'SyncError',
      message: 'repo unreachable',
    })).toEqual({
      heading: 'SyncError',
      humanReadable: false,
      detailMessage: 'repo unreachable',
    })
  })
})

describe('compactSource', () => {
  it('strips https://github.com/ prefix and collapses deep paths', () => {
    const got = compactSource('https://github.com/KoalaOps/deployment · argocd/addons/karpenter/default-nodepool/overlays/nonprod-cluster-us-east1')
    expect(got).toBe('KoalaOps/deployment · argocd/…/nonprod-cluster-us-east1')
  })
  it('keeps short paths intact', () => {
    expect(compactSource('https://github.com/org/repo · charts/foo')).toBe('org/repo · charts/foo')
  })
  it('handles trailing slash and no path', () => {
    expect(compactSource('https://github.com/org/repo/')).toBe('org/repo')
    expect(compactSource('https://github.com/org/repo')).toBe('org/repo')
  })
  it('strips http and www prefixes', () => {
    expect(compactSource('http://www.github.com/org/repo')).toBe('org/repo')
  })
  it('returns empty string for missing input', () => {
    expect(compactSource(undefined)).toBe('')
    expect(compactSource('')).toBe('')
  })
})

describe('changeMatchesSearch', () => {
  const c = change({ ref: { kind: 'Deployment', name: 'guestbook-ui', namespace: 'demo', group: 'apps' } })
  it('matches on kind, name, namespace, and group (case-insensitive)', () => {
    expect(changeMatchesSearch(c, 'deploy')).toBe(true)
    expect(changeMatchesSearch(c, 'GUESTBOOK')).toBe(true)
    expect(changeMatchesSearch(c, 'demo')).toBe(true)
    expect(changeMatchesSearch(c, 'apps')).toBe(true)
  })
  it('empty/whitespace query matches everything', () => {
    expect(changeMatchesSearch(c, '')).toBe(true)
    expect(changeMatchesSearch(c, '   ')).toBe(true)
  })
  it('non-matching query is filtered out', () => {
    expect(changeMatchesSearch(c, 'nomatch')).toBe(false)
  })
})

describe('changeMatchesFacets', () => {
  const outOfSync = change({ ref: { kind: 'Service', name: 'a' }, sync: 'OutOfSync', health: 'Healthy' })
  const degraded = change({ ref: { kind: 'Deployment', name: 'b' }, sync: 'Synced', health: 'Degraded' })
  const missing = change({ ref: { kind: 'Secret', name: 'c' }, sync: 'OutOfSync', health: 'Missing' })
  const healthy = change({ ref: { kind: 'ConfigMap', name: 'd' }, sync: 'Synced', health: 'Healthy' })

  it('empty facet set matches everything', () => {
    const none = new Set<never>()
    expect(changeMatchesFacets(outOfSync, none)).toBe(true)
    expect(changeMatchesFacets(healthy, none)).toBe(true)
  })
  it('outOfSync keys off sync status', () => {
    const f = new Set(['outOfSync'] as const)
    expect(changeMatchesFacets(outOfSync, f)).toBe(true)
    expect(changeMatchesFacets(degraded, f)).toBe(false)
  })
  it('degraded/missing key off health status', () => {
    expect(changeMatchesFacets(degraded, new Set(['degraded'] as const))).toBe(true)
    expect(changeMatchesFacets(missing, new Set(['missing'] as const))).toBe(true)
    expect(changeMatchesFacets(healthy, new Set(['degraded'] as const))).toBe(false)
  })
  it('multiple facets union (OR)', () => {
    const f = new Set(['degraded', 'missing'] as const)
    expect(changeMatchesFacets(degraded, f)).toBe(true)
    expect(changeMatchesFacets(missing, f)).toBe(true)
    expect(changeMatchesFacets(outOfSync, f)).toBe(false)
  })
})

describe('resourceStatusCounts', () => {
  it('counts each facet independently (a resource can be both OutOfSync and Missing)', () => {
    const counts = resourceStatusCounts([
      change({ ref: { kind: 'Service', name: 'a' }, sync: 'OutOfSync', health: 'Healthy' }),
      change({ ref: { kind: 'Secret', name: 'c' }, sync: 'OutOfSync', health: 'Missing' }),
      change({ ref: { kind: 'Deployment', name: 'b' }, sync: 'Synced', health: 'Degraded' }),
      change({ ref: { kind: 'ConfigMap', name: 'd' }, sync: 'Synced', health: 'Healthy' }),
    ])
    expect(counts).toEqual({ outOfSync: 2, degraded: 1, missing: 1 })
  })
})

describe('isArgoResourceSyncEligible', () => {
  const outOfSync = change({ ref: { group: 'apps', kind: 'Deployment', namespace: 'demo', name: 'web' }, sync: 'OutOfSync' })

  it('allows declared OutOfSync and Missing resources', () => {
    expect(isArgoResourceSyncEligible(outOfSync, true)).toBe(true)
    expect(isArgoResourceSyncEligible(change({ ref: { kind: 'Service', name: 'missing' }, health: 'Missing' }), true)).toBe(true)
  })

  it('excludes generated, hook, and already-synced resources', () => {
    expect(isArgoResourceSyncEligible(outOfSync, false)).toBe(false)
    expect(isArgoResourceSyncEligible(outOfSync, true, 'PreSync')).toBe(false)
    expect(isArgoResourceSyncEligible(change({ ref: { kind: 'Service', name: 'ready' }, sync: 'Synced', health: 'Healthy' }), true)).toBe(false)
  })
})

describe('syncStatusRank / healthStatusRank', () => {
  it('ascending sync rank surfaces OutOfSync before Synced', () => {
    expect(syncStatusRank('OutOfSync')).toBeLessThan(syncStatusRank('Synced'))
    expect(syncStatusRank('OutOfSync')).toBeLessThan(syncStatusRank('Unknown'))
  })
  it('ascending health rank surfaces Missing/Degraded before Healthy', () => {
    expect(healthStatusRank('Missing')).toBeLessThan(healthStatusRank('Degraded'))
    expect(healthStatusRank('Degraded')).toBeLessThan(healthStatusRank('Healthy'))
  })
})

describe('historyRollbackBlockedReason', () => {
  const autoSync = 'Auto-sync is enabled.'
  it('allows an entry the backend marks rollbackable', () => {
    expect(historyRollbackBlockedReason({ id: '0', rollbackable: true })).toBeUndefined()
  })
  it('blocks an entry that records no source', () => {
    expect(historyRollbackBlockedReason({ id: '1', rollbackable: false })).toMatch(/records no source/)
  })
  // Turning auto-sync off would not make this entry rollbackable.
  it('names the missing source over auto-sync', () => {
    expect(historyRollbackBlockedReason({ id: '1', rollbackable: false }, autoSync)).toMatch(/records no source/)
  })
  it('passes the app-wide reason through for a rollbackable entry', () => {
    expect(historyRollbackBlockedReason({ id: '0', rollbackable: true }, autoSync)).toBe(autoSync)
  })
  // A Radar that predates the field omits it; the rollback API decides.
  it('leaves an entry without the field enabled', () => {
    expect(historyRollbackBlockedReason({ id: '2' })).toBeUndefined()
  })
})
