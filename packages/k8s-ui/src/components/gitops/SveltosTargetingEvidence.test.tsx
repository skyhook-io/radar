import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { SveltosTargetingEvidence } from './SveltosTargetingEvidence'
import type { SveltosTargetExplanation } from '../../types/sveltos'

const clusterRef = { group: 'lib.projectsveltos.io', kind: 'SveltosCluster', namespace: 'fleet', name: 'spoke-a' }

describe('SveltosTargetingEvidence', () => {
  it('renders clause checks for a non-matching profile', () => {
    const explanation: SveltosTargetExplanation = {
      ref: clusterRef,
      verdict: 'no_match',
      reason: 'Selector env In [prod] · cluster has env=demo',
      recorded: 'no_match',
      checks: { items: [
        { result: 'match', text: 'Cluster is ready' },
        { result: 'no_match', text: 'Selector env In [prod] · cluster has env=demo' },
        { result: 'no_match', text: 'No explicit reference to this cluster' },
      ], total: 3 },
    }
    const html = renderToStaticMarkup(<SveltosTargetingEvidence explanation={explanation} />)
    expect(html).toContain('Doesn’t match')
    expect(html).toContain('No target recorded')
    expect(html).toContain('Selector env In [prod] · cluster has env=demo')
    expect(html).toContain('Yes')
    expect(html).toMatch(/text-warning-text[^>]*>No<\/span>/)
    expect(html).not.toContain('Delivery')
  })

  it('renders unknown verdict with Unknown badge', () => {
    const explanation: SveltosTargetExplanation = {
      ref: clusterRef,
      verdict: 'unknown',
      reason: "Radar couldn't read ClusterSet tier-1",
      recorded: 'no_match',
      checks: { items: [
        { result: 'unknown', text: "Radar couldn't read ClusterSet tier-1" },
      ], total: 1 },
    }
    const html = renderToStaticMarkup(<SveltosTargetingEvidence explanation={explanation} />)
    expect(html).toContain('Can’t tell')
    expect(html).toContain('Unknown')
    expect(html).toContain('ClusterSet tier-1')
  })

  it('renders disagreement notes, delivery state, and pause/disconnect flags', () => {
    const recordedDisagree: SveltosTargetExplanation = {
      ref: clusterRef,
      verdict: 'no_match',
      reason: 'Selector env In [prod] · cluster has env=demo',
      recorded: 'match',
      disagreement: true,
      targetDelivery: { ref: clusterRef, state: 'blocked', reason: 'Waiting on podinfo' },
      summaryPaused: true,
      clusterPaused: true,
      disconnected: true,
      checks: { items: [{ result: 'no_match', text: 'Selector env In [prod] · cluster has env=demo' }], total: 1 },
    }
    const html = renderToStaticMarkup(<SveltosTargetingEvidence explanation={recordedDisagree} />)
    expect(html).toContain('Target recorded')
    expect(html).toContain('Sveltos’ last recorded evaluation differs.')
    expect(html).toContain('Blocked')
    expect(html).toContain('Waiting on podinfo')
    expect(html).toContain('ClusterSummary reconciliation is paused.')
    expect(html).toContain('Cluster reconciliation is paused.')
    expect(html).toContain('Sveltos reports the cluster as not connected.')

    const unrecordedMatch: SveltosTargetExplanation = {
      ref: clusterRef,
      verdict: 'match',
      reason: 'Cluster matches the selector',
      recorded: 'no_match',
      disagreement: true,
      checks: { items: [{ result: 'match', text: 'Cluster is ready' }], total: 1 },
    }
    const htmlMatch = renderToStaticMarkup(<SveltosTargetingEvidence explanation={unrecordedMatch} />)
    expect(htmlMatch).toContain('Matches')
    expect(htmlMatch).toContain('Sveltos hasn’t recorded this match yet.')

    const pausedNotEval: SveltosTargetExplanation = {
      ref: clusterRef,
      verdict: 'match',
      reason: 'Cluster matches the selector',
      recorded: 'not_evaluated',
      profilePaused: true,
      summaryPaused: true,
      checks: { items: [], total: 0 },
    }
    const htmlPaused = renderToStaticMarkup(<SveltosTargetingEvidence explanation={pausedNotEval} />)
    expect(htmlPaused).toContain('Targets not evaluated')
    expect(htmlPaused).toContain('Profile reconciliation is paused.')
    expect(htmlPaused).not.toContain('ClusterSummary reconciliation is paused.')
  })

  it('guards null or omitted checks and renders checksTruncated note', () => {
    const omittedChecks = {
      ref: clusterRef,
      verdict: 'no_match',
      reason: 'Selector mismatch',
      recorded: 'no_match',
      checks: { items: null, total: 3000 },
    } as unknown as SveltosTargetExplanation
    const html = renderToStaticMarkup(<SveltosTargetingEvidence explanation={omittedChecks} />)
    expect(html).toContain('Doesn’t match')
    expect(html).toContain('Showing 0 of 3000 checks to fit the response size limit.')
  })
})
