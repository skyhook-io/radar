import { describe, expect, it } from 'vitest'
import {
  formatFreightLabel,
  formatFreightVersions,
  getFreightAlias,
  getFreightSince,
  getFreightVersions,
  getKargoColumnValue,
  getKargoStatus,
  getPromotionError,
  getPromotionPhaseTone,
  getPromotionSteps,
  getStageArgoCDApps,
  getStageCurrentFreight,
  getStageStatus,
  getWarehouseStatus,
  getWarehouseSubscriptions,
  isKargoKind,
  formatGoDurationWords,
  parseGoDuration,
  repoShortName,
  sortFreightNewestFirst,
  type KargoStage,
} from './resource-utils-kargo'
import { hasCuratedColumns } from './ResourcesView'
import {
  NEW_FREIGHT,
  OLD_FREIGHT,
  erroredPromotion,
  failedPromotion,
  newFreight,
  oldFreight,
  prodStage,
  testStage,
  uatStage,
  warehouse,
} from './kargo-test-fixtures'

const withStatus = (stage: KargoStage, status: NonNullable<KargoStage['status']>): KargoStage => ({ ...stage, status: { ...stage.status, ...status } })

describe('identity', () => {
  it('claims only the exact kargo.akuity.io group', () => {
    expect(isKargoKind(testStage, 'Stage')).toBe(true)
    expect(isKargoKind({ ...testStage, apiVersion: 'tekton.dev/v1' }, 'Stage')).toBe(false)
    expect(isKargoKind({ ...testStage, apiVersion: 'sub.kargo.akuity.io/v1alpha1' }, 'Stage')).toBe(false)
    expect(getKargoStatus({ apiVersion: 'example.com/v1', kind: 'Stage' })).toBeNull()
  })
})

describe('freight display', () => {
  it('names Freight by alias and versions, never by its SHA', () => {
    expect(getFreightAlias(newFreight)).toBe('illocutionary-skunk')
    expect(getFreightAlias({ metadata: { labels: { 'kargo.akuity.io/alias': 'from-label' } } })).toBe('from-label')
    expect(formatFreightVersions(newFreight)).toBe('nginx:1.31.10')
    expect(formatFreightLabel(newFreight, 'illocutionary-skunk')).toBe('illocutionary-skunk (nginx:1.31.10)')
    expect(formatFreightLabel({ name: NEW_FREIGHT })).toBe('b56f6e3')
  })

  it('tells two images behind the same moving tag apart', () => {
    const at = (tag: string, digest: string) => formatFreightVersions({ images: [{ repoURL: 'ghcr.io/acme/web', tag, digest }] })
    expect(at('latest', 'sha256:1234567890abcdef')).toBe('web:latest@sha256:1234567890ab')
    expect(at('latest', 'sha256:fedcba0987654321')).toBe('web:latest@sha256:fedcba098765')
    expect(at('stable-v2', 'sha256:1234567890abcdef')).toBe('web:stable-v2@sha256:1234567890ab')
    expect(at('3f2a9c1', 'sha256:1234567890abcdef')).toBe('web:3f2a9c1')
    expect(at('1.2.0', 'sha256:1234567890abcdef')).toBe('web:1.2.0')
  })

  it('reads commits, charts and digests as short versions', () => {
    const versions = getFreightVersions({
      commits: [{ repoURL: 'https://git.example.com/acme/config.git', id: 'abcdef1234567' }, { repoURL: 'https://git.example.com/acme/app', id: 'ffff', tag: 'v2.0.0' }],
      charts: [{ repoURL: 'oci://ghcr.io/acme/charts', name: 'web', version: '0.4.0' }],
      images: [{ repoURL: 'ghcr.io/acme/api', digest: 'sha256:1234567890abcdef' }],
    })
    expect(versions.map(v => `${v.type}:${v.source}:${v.version}`)).toEqual([
      'image:api:@sha256:1234567890ab', 'commit:config:abcdef1', 'commit:app:v2.0.0', 'chart:web:0.4.0',
    ])
  })

  // As Kargo's timeline does: by discovery, so Freight added by hand after an
  // automatic one sorts first even when it carries the older version.
  it('orders Freight newest first by discovery time', () => {
    expect(sortFreightNewestFirst([newFreight, oldFreight]).map(f => f.alias)).toEqual(['fallacious-robin', 'illocutionary-skunk'])
  })
})

describe('stage reading', () => {
  it('takes what a Stage holds from freightHistory[0], one entry per Warehouse', () => {
    const current = getStageCurrentFreight(uatStage, { [NEW_FREIGHT]: newFreight })
    expect(current).toHaveLength(1)
    expect(current[0]).toMatchObject({ origin: 'kargo-demo', name: NEW_FREIGHT, alias: 'illocutionary-skunk' })
    expect(getStageCurrentFreight(uatStage)[0].alias).toBeUndefined()
  })

  it('shows every origin when a Stage holds Freight from several Warehouses', () => {
    const multi = withStatus(testStage, {
      freightHistory: [{ items: { 'Warehouse/b-charts': { name: 'b', origin: { kind: 'Warehouse', name: 'b-charts' }, charts: [{ name: 'web', version: '1.0.0' }] }, 'Warehouse/a-images': { name: 'a', origin: { kind: 'Warehouse', name: 'a-images' }, images: [{ repoURL: 'x/api', tag: '2' }] } } }],
    })
    expect(getStageCurrentFreight(multi).map(f => f.origin)).toEqual(['a-images', 'b-charts'])
    expect(getKargoColumnValue(multi, 'kargoFreight')).toBe('api:2; web 1.0.0')
  })

  it('takes "since" only from Freight.currentlyIn, unknown otherwise', () => {
    expect(getFreightSince(newFreight, 'uat')).toBe('2026-11-25T13:09:05Z')
    expect(getFreightSince(newFreight, 'prod')).toBeUndefined()
  })

  it('reads Argo CD apps from the annotation and the health output', () => {
    expect(getStageArgoCDApps(prodStage)).toEqual([{ name: 'kargo-demo-prod', namespace: 'argocd', health: 'Healthy', healthMessage: undefined, sync: 'Synced' }])
    // test's last promotion errored, so Kargo wrote no health output; the annotation still names the app.
    expect(getStageArgoCDApps(testStage)).toEqual([{ name: 'kargo-demo-test', namespace: 'argocd' }])
    expect(getStageArgoCDApps({ metadata: { annotations: { 'kargo.akuity.io/argocd-context': 'not json' } } })).toEqual([])
  })

  it.each([
    [prodStage, 'Ready', 'healthy'],
    [testStage, 'Promotion errored', 'unhealthy'],
    [uatStage, 'Verification failed', 'unhealthy'],
    [withStatus(prodStage, { conditions: [{ type: 'Ready', status: 'False', reason: 'NoFreight' }] }), 'No Freight yet', 'neutral'],
    [withStatus(testStage, { conditions: [{ type: 'Promoting', status: 'True', reason: 'ActivePromotion' }, { type: 'Ready', status: 'False', reason: 'ActivePromotion' }] }), 'Promoting', 'neutral'],
    [withStatus(testStage, { conditions: [{ type: 'Ready', status: 'False', reason: 'WaitingForVerification' }] }), 'Verifying', 'neutral'],
    [withStatus(testStage, { conditions: [{ type: 'Ready', status: 'False', reason: 'LastPromotionAborted' }] }), 'Promotion aborted', 'neutral'],
    [withStatus(testStage, { conditions: [{ type: 'Ready', status: 'False', reason: 'Unhealthy' }] }), 'Unhealthy', 'unhealthy'],
    [withStatus(testStage, { conditions: [{ type: 'Ready', status: 'False', reason: 'Pending' }] }), 'Waiting', 'neutral'],
    [{ apiVersion: 'kargo.akuity.io/v1alpha1', kind: 'Stage' }, 'Not reported', 'unknown'],
  ] as const)('reads Stage status %#', (stage, text, level) => {
    expect(getStageStatus(stage)).toMatchObject({ text, level })
  })
})

describe('promotion reading', () => {
  it('colors Failed and Errored red and a cancelled one neutral', () => {
    expect(getPromotionPhaseTone('Failed')).toBe('unhealthy')
    expect(getPromotionPhaseTone('Errored')).toBe('unhealthy')
    expect(getPromotionPhaseTone('Aborted')).toBe('neutral')
    expect(getPromotionPhaseTone('Succeeded')).toBe('healthy')
    expect(getPromotionPhaseTone(undefined)).toBe('unknown')
  })

  it('zips steps with their execution status', () => {
    const steps = getPromotionSteps(erroredPromotion)
    expect(steps.map(s => [s.alias, s.uses, s.status])).toEqual([
      ['promo-process::step-1', 'git-clone', 'Succeeded'],
      ['promo-process::step-2', 'git-clear', 'Succeeded'],
      ['promo-process::update', 'kustomize-set-image', 'Succeeded'],
      ['promo-process::step-4', 'kustomize-build', 'Succeeded'],
      ['promo-process::commit', 'git-commit', 'Skipped'],
      ['promo-process::step-6', 'git-push', 'Errored'],
      ['promo-process::step-7', 'argocd-update', 'Skipped'],
    ])
  })

  it('takes the error from the first failed step that does not continue on error', () => {
    expect(getPromotionError(erroredPromotion)?.step?.uses).toBe('git-push')
    expect(getPromotionError(erroredPromotion)?.message).toContain('could not read Username')
    expect(getPromotionError(failedPromotion)).toMatchObject({ step: { alias: 'release-gate' }, message: 'step "release-gate": failed: change freeze in effect for prod' })

    const skipsContinue = {
      ...failedPromotion,
      status: {
        ...failedPromotion.status,
        stepExecutionMetadata: [
          { alias: 'a', status: 'Failed', message: 'ignored', continueOnError: true },
          { alias: 'b', status: 'Failed', message: 'the real one' },
        ],
      },
    }
    expect(getPromotionError(skipsContinue)?.message).toBe('the real one')
  })

  it('falls back to status.message, then to nothing', () => {
    const noSteps = { ...failedPromotion, status: { phase: 'Failed', message: 'whole promotion failed' } }
    expect(getPromotionError(noSteps)).toEqual({ step: undefined, message: 'whole promotion failed' })
    expect(getPromotionError({ status: { phase: 'Failed' } })).toEqual({ step: undefined, message: undefined })
    expect(getPromotionError({ status: { phase: 'Succeeded' } })).toBeNull()
    expect(getPromotionError({ status: { phase: 'Aborted' } })).toBeNull()
  })

  it('shows the Freight in the Promotion list', () => {
    expect(getKargoColumnValue(erroredPromotion, 'kargoFreight')).toBe('nginx:1.31.10')
    expect(getKargoColumnValue(erroredPromotion, 'kargoStage')).toBe('test')
    expect(getKargoColumnValue(erroredPromotion, 'status')).toBe('Errored')
  })
})

describe('warehouse reading', () => {
  it('lists subscriptions with their constraint', () => {
    expect(getWarehouseSubscriptions(warehouse)).toEqual([{ type: 'image', name: undefined, repoURL: 'public.ecr.aws/nginx/nginx', constraint: '^1.29.0' }])
    expect(getWarehouseSubscriptions({ spec: { subscriptions: [{ git: { repoURL: 'https://g/r.git', branch: 'main' } }, { chart: { repoURL: 'oci://c', name: 'web' } }] } }).map(s => s.constraint))
      .toEqual(['branch main', undefined])
  })

  it('reads a discovery failure as unhealthy and discovery in progress as neutral', () => {
    expect(getWarehouseStatus(warehouse)).toMatchObject({ text: 'Ready', level: 'healthy' })
    expect(getWarehouseStatus({ status: { conditions: [{ type: 'Healthy', status: 'False', reason: 'DiscoveryFailed', message: 'auth required' }, { type: 'Ready', status: 'False', reason: 'DiscoveryFailure' }] } }))
      .toMatchObject({ text: 'DiscoveryFailed', level: 'unhealthy' })
    expect(getWarehouseStatus({ status: { conditions: [{ type: 'Ready', status: 'False', reason: 'DiscoveryInProgress' }] } }))
      .toMatchObject({ text: 'Discovering', level: 'neutral' })
  })
})

describe('repoShortName', () => {
  it.each([
    ['ghcr.io/acme/web', 'web'], ['https://github.com/acme/app.git', 'app'], ['https://github.com/acme/app//', 'app'], ['', ''],
  ])('names %s', (url, name) => expect(repoShortName(url)).toBe(name))
})

describe('parseGoDuration', () => {
  it.each([
    ['1h0m0s', 3_600_000], ['90s', 90_000], ['1.5h', 5_400_000], ['500ms', 500], ['0s', 0], ['0', 0], ['1m30s', 90_000], ['2µs', 0.002],
  ])('parses %s', (text, ms) => expect(parseGoDuration(text)).toBe(ms))
  it('rejects text that is not a duration', () => {
    expect(parseGoDuration('soon')).toBeUndefined()
    expect(parseGoDuration('1h junk')).toBeUndefined()
    expect(parseGoDuration('5')).toBeUndefined()
    expect(parseGoDuration('1.h')).toBeUndefined()
    expect(parseGoDuration('h')).toBeUndefined()
  })
})

describe('formatGoDurationWords', () => {
  it.each([
    ['5m0s', '5 minutes'], ['1m0s', '1 minute'], ['1h30m0s', '1 hour 30 minutes'], ['90s', '1 minute 30 seconds'], ['48h0m0s', '2 days'], ['0s', '0 seconds'],
  ])('reads %s as %s', (text, words) => expect(formatGoDurationWords(text)).toBe(words))
  it('keeps text it cannot put in words as written', () => {
    expect(formatGoDurationWords('soon')).toBe('soon')
    expect(formatGoDurationWords('500ms')).toBe('500ms')
    expect(formatGoDurationWords(undefined)).toBeUndefined()
  })
})

describe('curated columns', () => {
  it('curates Stage and Promotion lists only for kargo.akuity.io', () => {
    expect(hasCuratedColumns('stages', 'kargo.akuity.io')).toBe(true)
    expect(hasCuratedColumns('Stage', 'kargo.akuity.io')).toBe(true)
    expect(hasCuratedColumns('promotions', 'kargo.akuity.io')).toBe(true)
    expect(hasCuratedColumns('stages', 'tekton.dev')).toBe(false)
    expect(hasCuratedColumns('promotions', 'example.com')).toBe(false)
    // Freight and Warehouse keep Kargo's own printer columns.
    expect(hasCuratedColumns('freights', 'kargo.akuity.io')).toBe(false)
    expect(hasCuratedColumns('warehouses', 'kargo.akuity.io')).toBe(false)
  })

  it('keeps the Freight name out of the Stage cell text', () => {
    expect(getKargoColumnValue(prodStage, 'kargoFreight')).toBe('nginx:1.31.9')
    expect(getKargoColumnValue(prodStage, 'kargoFreight')).not.toContain(OLD_FREIGHT.slice(0, 7))
  })
})
