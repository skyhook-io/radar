import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, test } from 'vitest'

import type { GitOpsDrift } from '../../../types'
import { DriftPanel } from './DriftPanel'

describe('DriftPanel', () => {
  test('labels managedFields ownership drift without claiming Git desired state', () => {
    const drift: GitOpsDrift = {
      source: 'managedFields',
      entries: [{ path: 'spec.replicas', op: 'added', live: '5' }],
    }
    const html = renderToStaticMarkup(<DriftPanel drift={drift} />)
    expect(html).toContain("live fields outside the GitOps controller&#x27;s ownership")
    expect(html).toContain('via managedFields')
    expect(html).toContain('spec.replicas')
    expect(html).not.toContain('desired (Git) → live')
  })

  test('keeps the annotation comparison copy for last-applied drift', () => {
    const drift: GitOpsDrift = {
      source: 'lastAppliedAnnotation',
      entries: [{ path: 'spec.replicas', op: 'changed', desired: '1', live: '3' }],
    }
    const html = renderToStaticMarkup(<DriftPanel drift={drift} />)
    expect(html).toContain('desired (Git) → live')
    expect(html).not.toContain('via managedFields')
  })
})
