import type { ReactNode } from 'react'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router-dom'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { describe, expect, it } from 'vitest'
import type { Issue } from '@skyhook-io/k8s-ui'
import type { KargoProjectResponse, KargoProjectSummary } from '../../api/kargo'
import { KargoProject } from './KargoProject'
import { KargoAttention } from './KargoAttention'
import { StageLag } from './StageLag'
import { failedMetricJob, outputLines } from './VerificationOutput'
import { blockedDownstream, causeId, failingSummary, failingWarehouses, groupKargoProblems, lagTone, normalizeCause, promotionFailure, stageFailing, stageListOrder, stageListRows, stageReady, stageSignals, stageSummary, freightUnreadNotice, unreadReason } from './presentation'
import { chooseKargoProject } from './routes'
import { kargoFailingCount } from './useKargoSidebarWorkspace'
import { project, stage } from './kargo.fixtures'

// The verification output reads the check's Job logs; static markup never fetches, so it shows Kargo's message.
const page = (node: ReactNode, url = '/kargo') => renderToStaticMarkup(
  <QueryClientProvider client={new QueryClient()}><MemoryRouter initialEntries={[url]}>{node}</MemoryRouter></QueryClientProvider>,
)

const text = (html: string) => html.replace(/&#x27;/g, "'").replace(/&quot;/g, '"').replace(/&amp;/g, '&')

// The list view: the map needs a browser to lay out.
function render(data: KargoProjectResponse) {
  const query = { data, error: null, isLoading: false, isFetching: false, refetch: async () => ({}) as never, isRefetchError: false, dataUpdatedAt: Date.now() }
  return text(page(<KargoProject query={query} onInspect={() => {}} inspected={null} />, '/kargo?view=list'))
}

const issue = (overrides: Partial<Issue>): Issue => ({ id: 'i', severity: 'critical', source: 'condition', category: 'operator_condition_failed', category_group: 'control_plane', grouping_scope: 'unknown', kind: 'Stage', group: 'kargo.akuity.io', namespace: 'storefront', name: 'x', reason: 'KargoVerificationFailed', message: '', ...overrides }) as Issue

// Live Kargo v1.12.7 messages from the storefront demo project.
const cloneFailure = (dir: string) => `step "step-1" met error threshold of 1: error running step "step-1": error cloning http://does-not-exist.invalid/repo.git: error cloning repo "http://does-not-exist.invalid/repo.git" into "/tmp/promotion-${dir}/repo-3895107930/repo"`
const cloneCause = (dir: string) => `error cloning http://does-not-exist.invalid/repo.git: error cloning repo "http://does-not-exist.invalid/repo.git" into "/tmp/promotion-${dir}/repo-3895107930/repo"`
const errorRate = 'Metric "error-rate" assessed Failed due to failed (1) > failureLimit (0)'

function storefront(): KargoProjectResponse {
  const errored = (name: string, dir: string) => stage({ name, depth: 3, upstream: ['canary'], warehouses: [], current: [], lastPromotion: { name: `${name}.01`, phase: 'Errored', failedStep: 'step-1', failure: cloneFailure(dir), failureCause: cloneCause(dir) } })
  const failedCheck = (name: string, metric = errorRate) => stage({ name, depth: 1, upstream: ['dev'], warehouses: [], verificationConfigured: true, verification: { phase: 'Failed', failed: true, message: metric.replace('error-rate', metric === errorRate ? 'error-rate' : 'latency-p99') } })
  const stages = [
    stage({ name: 'dev' }),
    failedCheck('qa-web'), failedCheck('qa-perf'), failedCheck('prod-us-west'), failedCheck('prod-eu-central'),
    failedCheck('qa-a11y', 'Metric "latency-p99" assessed Failed due to failed (1) > failureLimit (0)'),
    stage({ name: 'canary', depth: 2, upstream: ['dev'], warehouses: [] }),
    errored('prod-eu-west', '65a0ac1f-32db-44ca-8017-7eb4bbdb13c0'), errored('prod-ap-south', '5ed883a3-438a-489f-9969-f8dae6f4a8c5'), errored('prod-ap-east', 'c9b994a9-8c1f-4e4a-a891-16c38045c068'),
  ]
  const issues = [
    ...['qa-web', 'qa-perf', 'prod-us-west', 'prod-eu-central', 'qa-a11y'].map((n) => issue({ id: `v-${n}`, kind: 'Stage', name: n, reason: 'KargoVerificationFailed', message: `Verification in stage ${n} failed` })),
    ...['prod-eu-west', 'prod-ap-south', 'prod-ap-east'].map((n) => issue({ id: `p-${n}`, kind: 'Promotion', name: `${n}.01`, reason: 'KargoPromotionFailed', message: `Promotion to stage ${n} errored` })),
  ]
  return project({ name: 'storefront', stages, issues })
}

describe('Kargo pipeline', () => {
  it('lists stages that need attention first, each with its version, since and every problem it has', () => {
    const html = render(project())
    expect(html.indexOf('>uat<')).toBeLessThan(html.indexOf('>test<'))
    expect(html.indexOf('>prod<')).toBeLessThan(html.indexOf('>test<'))
    expect(html).toContain('illocutionary-skunk')
    expect(html).toContain('nginx:1.31.9')
    expect(html).toContain('since 2h ago')
    expect(html).toContain('Metric "error-rate" assessed Failed')
    expect(html).toContain('At step git-push: authentication required')
    expect(html).toContain('2 failing')
  })

  it('lists an old version a stage still holds next to the newest ten, and says how many older ones it leaves out', () => {
    const freight = Array.from({ length: 14 }, (_, i) => ({ metadata: { name: `f${i}` }, alias: `version-${i}`, discoveredAt: new Date(Date.UTC(2026, 0, 20 - i)).toISOString() }))
    const html = render(project({ freight, freightTotal: 14, stages: [stage({ name: 'prod', current: [{ name: 'f12', origin: 'kargo-demo', versions: ['web:1'] }] })] }))
    expect(html).toContain('version-9<')
    expect(html).toContain('version-12<')
    expect(html).not.toContain('version-10<')
    expect(html).toContain('Newest 10 and any a stage still holds. 3 older not listed')
    expect(render(project({ freight: freight.slice(0, 3), freightTotal: 3 }))).toContain('Newest first')
  })

  it('says in the stage drawer why a failed upstream check blocks the version, with its analysis run, and never suggests approving', () => {
    const html = text(renderToStaticMarkup(<StageLag project="kargo-demo" stage={project().stages[2]} />))
    expect(html).toContain('Failed verification in uat (error-rate). It can’t reach prod until it passes there.')
    expect(html).toContain('Open analysis run')
    expect(html).toContain('fallacious-robin')
    expect(html).not.toMatch(/approv/i)
    // The failure is uat's, and red there; prod's drawer explains the wait in a neutral tone.
    expect(lagTone(project().stages[2].whyNotHere[0])).toBe('neutral')
  })

  it('leads a failed promotion with its cause and keeps Kargo’s full message for the tooltip', () => {
    // A live Kargo v1.12.7 Errored promotion; failureCause is the server's Cause.
    const cause = "error pushing commits to remote: error pushing branch: error executing cmd [/usr/bin/git push origin HEAD:stage/test]: fatal: could not read Username for 'http://gitea.gitea.svc.cluster.local:3000': No such device or address"
    const failure = `step "promo-process::step-6" met error threshold of 1: error running step "promo-process::step-6": ${cause}`
    const last = { name: 'test.01', phase: 'Errored', failedStep: 'promo-process::step-6', failure, failureCause: cause }
    const shown = promotionFailure(last)
    expect(shown.cause.startsWith('error pushing commits to remote: … ')).toBe(true)
    expect(shown.cause).toContain("could not read Username for 'http://gitea.gitea.svc.cluster.local:3000': No such device or address")
    expect(shown.cause.length).toBeLessThan(cause.length)
    expect(shown.full).toBe(failure)
    const html = render(project({ stages: [stage({ lastPromotion: last })] }))
    expect(html).toContain(`At step promo-process::step-6: ${shown.cause}`)
    expect(html).not.toContain('met error threshold')
  })

  it('passes a short or unknown failure through and says when Kargo recorded none', () => {
    const longHead = `error executing cmd [git clone https://git.example.com/${'a'.repeat(120)}.git]: exit status 128: fatal: Authentication failed for the repository`
    const longShown = promotionFailure({ failure: longHead, failureCause: longHead }).cause
    expect(longShown.startsWith('… ')).toBe(true)
    expect(longShown).toContain('fatal: Authentication failed for the repository')
    expect(longShown.length).toBeLessThan(longHead.length)
    const twoParts = `error executing cmd [git clone https://git.example.com/${'b'.repeat(160)}.git]: authentication failed`
    expect(promotionFailure({ failure: twoParts, failureCause: twoParts }).cause).toBe('… authentication failed')
    expect(promotionFailure({ failure: 'change freeze until Monday', failureCause: 'change freeze until Monday' }).cause).toBe('change freeze until Monday')
    expect(promotionFailure({ failedStep: 'push' })).toEqual({ cause: 'Kargo recorded no reason.', step: 'push', full: 'Kargo recorded no reason.' })
  })

  it('keeps versions but says aliases and since are unavailable when Freight can’t be read', () => {
    const data = project({ freightRead: false, coverage: { stages: { state: 'full' }, freight: { state: 'denied' }, warehouses: { state: 'denied' } } })
    data.stages = data.stages.map((s) => ({ ...s, current: s.current.map((f) => ({ name: f.name, origin: f.origin, versions: f.versions })) }))
    data.warehouses = []
    const html = render(data)
    expect(html).toContain('You don’t have access to Freight in kargo-demo, so version names (aliases) and how long each stage has held its version aren’t shown. The versions themselves come from the stages.')
    expect(html).toContain('nginx:1.31.9')
    expect(html).not.toContain('illocutionary-skunk')
    expect(html).toContain('since unknown')
    expect(html).toContain('You don’t have access to warehouses in kargo-demo.')
    expect(html).not.toContain('This project has no warehouses.')
  })

  it('says whose access is missing when Freight can’t be read, never how Radar holds it', () => {
    expect(unreadReason({ state: 'denied' }, 'Freight', 'kargo-demo')).toBe('You don’t have access to Freight in kargo-demo')
    expect(unreadReason({ state: 'uncached', deniedNamespaces: ['kargo-demo'] }, 'Freight', 'kargo-demo')).toBe('You don’t have access to Freight in kargo-demo')
    expect(unreadReason({ state: 'uncached', uncachedNamespaces: ['kargo-demo'] }, 'Freight', 'kargo-demo')).toBe('The account Radar connects to the cluster with can’t read Freight in kargo-demo')
    expect(unreadReason({ state: 'syncing' }, 'Freight', 'kargo-demo')).toBe('Freight in kargo-demo is still loading')
    expect(unreadReason({ state: 'syncing' }, 'warehouses', 'kargo-demo')).toBe('Warehouses in kargo-demo are still loading')
    expect(unreadReason({ state: 'error' }, 'stages', 'kargo-demo')).toBe('Stages in kargo-demo couldn’t be read')
    expect(freightUnreadNotice({ state: 'syncing' }, 'kargo-demo')).toBe('Freight in kargo-demo is still loading, so version names (aliases) and how long each stage has held its version aren’t shown yet. The versions themselves come from the stages.')

    for (const freight of [{ state: 'uncached', uncachedNamespaces: ['kargo-demo'] }, { state: 'syncing' }, { state: 'error' }, { state: 'denied' }]) {
      const html = render(project({ freightRead: false, coverage: { stages: { state: 'full' }, freight, warehouses: { state: 'full' } } }))
      expect(html).toContain(`${unreadReason(freight, 'Freight', 'kargo-demo')}, so version names`)
      expect(html).not.toMatch(/cache|No Freight visible|Shown when you can read/)
    }
    const stagesUnread = render(project({ stages: [], coverage: { stages: { state: 'uncached', uncachedNamespaces: ['kargo-demo'] }, freight: { state: 'full' }, warehouses: { state: 'full' } } }))
    expect(stagesUnread).toContain('The account Radar connects to the cluster with can’t read stages in kargo-demo, so the pipeline can’t be shown.')
    expect(stagesUnread).not.toContain('cache')
  })

  it('calls a stage neither behind nor up to date when the newest version is one it ran before', () => {
    const message = 'test ran gaudy-hog (nginx:1.31.9) before and now holds deadly-grasshopper (nginx:1.31.11).'
    const ranBefore = stage({
      autoPromotion: false,
      whyNotHere: [{ origin: 'kargo-demo', state: 'current', reason: 'heldBefore', message, newest: { name: 'aaaaaaaaaaaa', origin: 'kargo-demo', alias: 'gaudy-hog', versions: ['nginx:1.31.9'] } }],
    })
    const drawer = text(renderToStaticMarkup(<StageLag project="kargo-demo" stage={ranBefore} />))
    expect(drawer).toContain('Moved off the newest version')
    expect(drawer).toContain(message)
    // An older build made later and a rollback from a newer one look the same, so neither is claimed.
    expect(drawer).not.toMatch(/Not here yet|Ready to promote|Already here|Nothing newer|Up to date/i)
    expect(stageSummary(ranBefore)).toEqual({ tone: 'healthy', text: 'Moved off the newest version', detail: message })
    expect(lagTone(ranBefore.whyNotHere[0])).toBe('neutral')
    expect(stageFailing(ranBefore)).toBe(false)
    expect(blockedDownstream(['uat'], [ranBefore])).toEqual([])
    const list = render(project({ stages: [ranBefore] }))
    expect(list).toContain('Moved off the newest version')
    expect(list).toContain(message)
    expect(list).not.toContain('Up to date')
    // An upstream stage Radar can't read doesn't turn it into "up to date" either.
    const qualified = `${message} Radar can't read upstream Stage qa, so a newer version may be there.`
    const unread = stage({ whyNotHere: [{ ...ranBefore.whyNotHere[0], message: qualified, unreadUpstream: ['qa'] }] })
    expect(stageSummary(unread)).toEqual({ tone: 'healthy', text: 'Moved off the newest version', detail: qualified })
  })

  it('says no Freight is offered yet in Kargo’s own words, not as up to date', () => {
    const none = { origin: 'kargo-demo', state: 'current' as const, reason: 'nothingUpstream', message: 'No Freight is available to prod yet.' }
    const drawer = text(renderToStaticMarkup(<StageLag project="kargo-demo" stage={stage({ whyNotHere: [none] })} />))
    expect(drawer).toContain('No Freight is available to prod yet.')
    expect(drawer).not.toMatch(/Already here|Nothing newer/)
    expect(lagTone(none)).toBe('neutral')
  })

  it('says why is unknown instead of guessing', () => {
    const html = text(renderToStaticMarkup(<StageLag project="kargo-demo" stage={stage({ whyNotHere: [{ origin: 'kargo-demo', state: 'unknown', reason: 'unknown', cause: 'promotionRunning', message: 'A promotion to test is running.' }] })} />))
    expect(html).toContain('Why: unknown. A promotion to test is running.')
  })

  it('says which upstream stage it couldn’t read instead of a plain "Already here"', () => {
    const lag = { origin: 'kargo-demo', state: 'current' as const, reason: 'upToDate', message: 'Up to date.' }
    const plain = text(renderToStaticMarkup(<StageLag project="kargo-demo" stage={stage({ whyNotHere: [lag] })} />))
    expect(plain).toContain('>Already here<')
    expect(plain).not.toContain('Radar can’t read')
    const one = text(renderToStaticMarkup(<StageLag project="kargo-demo" stage={stage({ whyNotHere: [{ ...lag, unreadUpstream: ['qa'] }] })} />))
    expect(one).toContain('Already here, as far as Radar can see')
    expect(one).toContain('Radar can’t read stage qa, so a newer version may be there.')
    const two = text(renderToStaticMarkup(<StageLag project="kargo-demo" stage={stage({ whyNotHere: [{ ...lag, unreadUpstream: ['qa', 'perf'] }] })} />))
    expect(two).toContain('Radar can’t read stages qa and perf, so a newer version may be there.')
  })

  it('shows each Kargo finding from Issues as a cause row', () => {
    const issue: Issue = { id: 'i1', severity: 'warning', source: 'condition', category: 'operator_condition_failed', category_group: 'control_plane', grouping_scope: 'unknown', kind: 'Promotion', group: 'kargo.akuity.io', namespace: 'kargo-demo', name: 'prod.01', reason: 'KargoPromotionFailed', message: 'Promotion to stage prod errored at step git-push: authentication required' } as Issue
    const html = render(project({ issues: [issue] }))
    expect(html).toContain('Promotion errored at step git-push')
    expect(html).toContain('Show in pipeline')
  })
})

describe('Kargo presentation', () => {
  it('keeps a healthy running version and a failed delivery as two separate problems', () => {
    const s1 = stage({ lastPromotion: { name: 'p', phase: 'Failed', failedStep: 'gate', failure: 'change freeze' } })
    expect(stageSignals(s1).map((x) => x.label)).toEqual(['Promotion failed'])
    expect(stageFailing(s1)).toBe(true)
    const both = stage({ verificationConfigured: true, verification: { phase: 'Failed', failed: true, message: errorRate }, lastPromotion: { name: 'p', phase: 'Errored', failure: 'boom' } })
    expect(stageSignals(both).map((x) => x.kind)).toEqual(['promotion', 'verification'])
    // Kargo records arrival as verified on a stage without checks; that isn't a failure or a pass.
    expect(stageFailing(stage({ verification: { phase: 'Failed' } }))).toBe(false)
    expect(stageSummary(stage()).text).toBe('Up to date')
    expect(stageSummary(stage({ current: [], whyNotHere: [] })).text).toBe('Waiting for a first version')
    // A stage that never held a version still says when one is waiting for a person to promote it.
    const waiting = { origin: 'kargo-demo', state: 'behind' as const, reason: 'autoPromotionOff', message: 'Ready to promote. Auto-promotion is off for prod, so it waits for someone to promote it in Kargo.' }
    expect(stageSummary(stage({ current: [], whyNotHere: [waiting] }))).toEqual({ tone: 'neutral', text: 'First version ready to promote', detail: waiting.message })
  })

  it('counts a stage Kargo marks failed for another reason, such as a reconcile error, as failing', () => {
    const s1 = stage({ phase: 'Failed' })
    expect(stageFailing(s1)).toBe(true)
    expect(stageSummary(s1).text).toBe('Not ready')
    // A failure already named isn't repeated as a second line.
    expect(stageSignals(stage({ phase: 'Failed', lastPromotion: { name: 'p', phase: 'Failed', failure: 'x' } })).map((x) => x.kind)).toEqual(['promotion'])
  })

  it('shows Kargo’s full promotion error in the tooltip, not the shortened line', () => {
    const long = 'step "promo-process::step-6" met error threshold of 1: error running step "promo-process::step-6": error pushing commits to remote: error pushing branch: error executing cmd [/usr/bin/git push origin HEAD:stage/test]: fatal: could not read Username for \'http://gitea.gitea.svc.cluster.local:3000\': No such device or address'
    const [signal] = stageSignals(stage({ lastPromotion: { name: 'p', phase: 'Errored', failedStep: 'promo-process::step-6', failure: long } }))
    expect(signal.full).toBe(long)
    expect(signal.detail!.length).toBeLessThan(long.length)
  })

  it('reads a stage whose upstream it can’t find as unknown, not failing', () => {
    const s1 = stage({ name: 'perf-soak', current: [], missingUpstream: ['qa-legacy'] })
    expect(stageFailing(s1)).toBe(false)
    expect(stageSummary(s1)).toMatchObject({ tone: 'unknown', text: 'Takes versions from qa-legacy' })
  })

  it('keeps a stage blocked by an upstream failure out of red: the failure is the upstream stage’s', () => {
    const prod = stage({ name: 'prod', whyNotHere: [{ ...project().stages[2].whyNotHere[0] }] })
    expect(stageFailing(prod)).toBe(false)
    expect(stageSummary(prod)).toMatchObject({ tone: 'neutral', text: 'Newer version failed upstream' })
  })

  it('orders the list problems first, then in pipeline order', () => {
    expect(stageListOrder(storefront().stages).map((s) => s.name).slice(0, 3)).toEqual(['qa-web', 'qa-perf', 'prod-us-west'])
    expect(stageListOrder(storefront().stages).slice(-2).map((s) => s.name)).toEqual(['dev', 'canary'])
  })

  it('groups failures with the same cause, setting aside stage names, temp paths and ids', () => {
    const data = storefront()
    const groups = groupKargoProblems(data.issues, data.stages)
    expect(groups.map((g) => [g.title, g.stages])).toEqual([
      ['Verification failed: error-rate', ['qa-web', 'qa-perf', 'prod-us-west', 'prod-eu-central']],
      ['Promotion errored at step step-1', ['prod-eu-west', 'prod-ap-south', 'prod-ap-east']],
      ['Verification failed: latency-p99', ['qa-a11y']],
    ])
    expect(groups[1].cause).toContain('does-not-exist.invalid')
    expect(normalizeCause(cloneCause('5ed883a3-438a-489f-9969-f8dae6f4a8c5'), 'x')).toBe(normalizeCause(cloneCause('c9b994a9-8c1f-4e4a-a891-16c38045c068'), 'y'))
  })

  it('keeps a failure at another step, or one it can’t tie to a stage, in its own group', () => {
    const data = storefront()
    data.stages[7] = { ...data.stages[7], lastPromotion: { ...data.stages[7].lastPromotion!, failedStep: 'step-2' } }
    const stray = issue({ id: 'stray', kind: 'Promotion', name: 'gone.01', reason: 'KargoPromotionFailed', message: 'Promotion to stage gone failed' })
    const groups = groupKargoProblems([...data.issues, stray], data.stages)
    expect(groups.find((g) => g.stages.includes('prod-eu-west'))?.stages).toEqual(['prod-eu-west'])
    expect(groups.find((g) => g.issues.includes(stray))?.stages).toEqual([])
  })

  it('never merges a different finding on the same stage, or promotions that failed without a recorded error', () => {
    const data = storefront()
    const health = issue({ id: 'h-qa-web', kind: 'Stage', name: 'qa-web', reason: 'KargoStageUnhealthy', message: 'deployment has no ready pods' })
    const noError = (n: string) => stage({ name: n, lastPromotion: { name: `${n}.01`, phase: 'Failed', failedStep: 'release-gate' } })
    const stages = [...data.stages, noError('gate-a'), noError('gate-b')]
    const issues = [...data.issues, health, ...['gate-a', 'gate-b'].map((n) => issue({ id: `p-${n}`, kind: 'Promotion', name: `${n}.01`, reason: 'KargoPromotionFailed' }))]
    const groups = groupKargoProblems(issues, stages)
    expect(groups.find((g) => g.issues.includes(health))?.kind).toBe('other')
    expect(groups.find((g) => g.kind === 'verification' && g.stages.includes('qa-web'))?.issues).not.toContain(health)
    expect(groups.filter((g) => g.stages.includes('gate-a') || g.stages.includes('gate-b')).map((g) => g.stages)).toEqual([['gate-a'], ['gate-b']])
  })

  it('shows each group once with every stage it covers, and qualifies "nothing" when some stages weren’t read', () => {
    const data = storefront()
    const attention = (d: KargoProjectResponse) => text(page(<KargoAttention data={d} groups={groupKargoProblems(d.issues, d.stages, d.warehouses)} selected={null} onSelect={() => {}} onInspect={() => {}} />))
    const html = attention(data)
    expect(html).toContain('3 causes, 8 stages')
    expect(html).toContain('Verification failed: error-rate<span class="font-normal text-theme-text-secondary"> · 4 stages')
    expect(html).toContain('Promotion errored at step step-1<span class="font-normal text-theme-text-secondary"> · 3 stages')
    for (const name of ['qa-web', 'qa-perf', 'prod-us-west', 'prod-eu-central', 'prod-eu-west', 'prod-ap-south', 'prod-ap-east']) expect(html).toContain(`>${name}<`)
    const partial = attention(project({ coverage: { stages: { state: 'partial' }, freight: { state: 'full' }, warehouses: { state: 'full' } } }))
    expect(partial).toContain('Nothing needs attention in the stages you can read.')
  })

  it('reads behind as neutral unless the last promotion failed', () => {
    expect(lagTone({ origin: 'w', state: 'behind', reason: 'autoPromotionOff', message: '' })).toBe('neutral')
    expect(lagTone({ origin: 'w', state: 'behind', reason: 'lastPromotionFailed', message: '' })).toBe('unhealthy')
    expect(lagTone({ origin: 'w', state: 'unknown', reason: 'unknown', message: '' })).toBe('unknown')
  })

  it('picks the requested project, else one deploying to the view, else a view project, else one with problems, else one with stages', () => {
    const p = (name: string, extra: Partial<KargoProjectSummary> = {}): KargoProjectSummary => ({ name, stages: 1, failingStages: 0, failingWarehouses: 0, ...extra })
    const empty = p('empty-demo', { stages: 0 })
    const demo = p('kargo-demo', { deployNamespaces: ['kargo-demo-prod', 'kargo-demo-uat'] })
    expect(chooseKargoProject([empty, demo], 'empty-demo', ['kargo-demo-prod'])).toEqual({ project: 'empty-demo' })
    expect(chooseKargoProject([empty, demo], null, ['kargo-demo-prod'])).toEqual({ project: 'kargo-demo' })
    expect(chooseKargoProject([empty, demo, p('b')], null, ['b'])).toEqual({ project: 'b' })
    expect(chooseKargoProject([empty, p('a'), p('b', { failingStages: 2 })], null, ['x'])).toEqual({ project: 'b' })
    expect(chooseKargoProject([empty, p('a'), p('b', { failingWarehouses: 1 })], null, ['x'])).toEqual({ project: 'b' })
    expect(chooseKargoProject([empty, p('a')], null, [])).toEqual({ project: 'a' })
    expect(chooseKargoProject([empty], null, [])).toEqual({ project: 'empty-demo' })
    expect(chooseKargoProject([empty, demo], 'waiting-demo', ['kargo-demo-prod'])).toEqual({ project: 'kargo-demo', missing: 'waiting-demo' })
    expect(chooseKargoProject([], 'waiting-demo', [])).toEqual({ project: undefined, missing: 'waiting-demo' })
  })

  it('shows a notice above the project when the URL named one that isn’t listed', () => {
    const query = { data: project(), error: null, isLoading: false, isFetching: false, refetch: async () => ({}) as never, isRefetchError: false, dataUpdatedAt: Date.now() }
    const html = text(renderToStaticMarkup(<MemoryRouter initialEntries={['/kargo?view=list']}><KargoProject query={query} onInspect={() => {}} inspected={null} notice={<span>Can’t find project waiting-demo</span>} /></MemoryRouter>))
    expect(html.indexOf('Can’t find project waiting-demo')).toBeLessThan(html.indexOf('>test<'))
  })

  it('adds up failing stages across projects, as a lower bound when some Stages were not read', () => {
    expect(kargoFailingCount({ installed: true, projects: [{ name: 'a', stages: 2, failingStages: 1, failingWarehouses: 0 }, { name: 'b', stages: 1, failingStages: 2, failingWarehouses: 0 }], coverage: { stages: { state: 'full' } } }).count).toBe(3)
    const partial = kargoFailingCount({ installed: true, projects: [], coverage: { stages: { state: 'partial' } } })
    expect(partial.count).toBe(0)
    expect(partial.lowerBound).toBe(true)
  })
})

describe('Kargo causes and the pipeline', () => {
  it('names the stages that only wait on a cause, without counting them as failing', () => {
    const behind = [{ origin: 'web', state: 'behind' as const, reason: 'verificationFailedUpstream', message: 'Failed verification upstream.' }]
    const stages = [
      stage({ name: 'qa', verificationConfigured: true, verification: { phase: 'Failed', failed: true, message: 'Metric "error-rate" assessed Failed' } }),
      stage({ name: 'staging', upstream: ['qa'], warehouses: [], whyNotHere: behind }),
      stage({ name: 'prod', upstream: ['staging'], warehouses: [], whyNotHere: behind }),
      stage({ name: 'other', upstream: ['dev'], warehouses: [], whyNotHere: behind }),
      // Behind for its own reason (a manual promotion is due), not because of qa.
      stage({ name: 'manual', upstream: ['qa'], warehouses: [], whyNotHere: [{ ...behind[0], reason: 'autoPromotionOff' }] }),
    ]
    expect(blockedDownstream(['qa'], stages)).toEqual(['staging', 'prod'])
    // Kargo names the stage the wait is on: a wait on a different upstream isn't this cause's.
    const two = [
      stage({ name: 'qa-web', verificationConfigured: true, verification: { phase: 'Failed', failed: true, message: 'x' } }),
      stage({ name: 'qa-api' }),
      stage({ name: 'prod', upstream: ['qa-web', 'qa-api'], warehouses: [], whyNotHere: [{ ...behind[0], reason: 'notVerifiedUpstream', stages: ['qa-api'] }] }),
    ]
    expect(blockedDownstream(['qa-web'], two)).toEqual([])
  })

  it('gives each cause an id that survives a refetch and changes with the cause', () => {
    const a = groupKargoProblems(storefront().issues, storefront().stages)
    const b = groupKargoProblems(storefront().issues, storefront().stages)
    expect(a.map((g) => g.id)).toEqual(b.map((g) => g.id))
    expect(new Set(a.map((g) => g.id)).size).toBe(a.length)
    expect(causeId('x')).not.toBe(causeId('y'))
  })

  it('says what a broken Warehouse means instead of a generic controller problem', () => {
    const discovery = "Artifact discovery failed: error discovering artifacts: error listing tags: GET https://public.ecr.aws/v2/x/tags/list: NAME_UNKNOWN: The repository with name 'worker' does not exist in the registry"
    const worker = { name: 'worker', conditions: [{ type: 'Healthy', status: 'False', reason: 'DiscoveryFailed', message: discovery }] } as never
    const found = issue({ id: 'w', kind: 'Warehouse', name: 'worker', reason: 'DiscoveryFailed', message: discovery })
    const [group] = groupKargoProblems([found], [stage({ name: 'api', warehouses: ['worker'] })], [worker])
    expect(group.title).toBe('Warehouse worker can’t discover new versions')
    expect(group.cause).toContain("The repository with name 'worker' does not exist")
    expect(group.warehouses).toEqual(['worker'])
    expect(group.blocks).toEqual(['api'])
  })

  it('counts a broken Warehouse on its own, next to the failing stages, in the heading and in Needs attention', () => {
    const discovery = 'Artifact discovery failed: error listing tags'
    const worker = { name: 'worker', conditions: [{ type: 'Healthy', status: 'False', reason: 'DiscoveryFailed', message: discovery }], freightCount: 0 }
    const data = storefront()
    data.warehouses = [worker]
    // The generic walk can file the same Warehouse under more than one condition.
    data.issues = [...data.issues, issue({ id: 'w1', kind: 'Warehouse', name: 'worker', reason: 'Healthy/DiscoveryFailed', message: discovery }), issue({ id: 'w2', kind: 'Warehouse', name: 'worker', reason: 'Ready/DiscoveryFailed', message: discovery })]
    expect(failingWarehouses(data.issues)).toEqual(['worker'])
    const html = render(data)
    expect(html).toContain('10 stages')
    expect(html).toContain('>8 failing, 1 warehouse with a problem<')
    expect(html).toMatch(/causes, 8 stages, 1 warehouse</)
    expect(failingSummary(11, 0)).toBe('11 failing')
    expect(failingSummary(0, 2)).toBe('2 warehouses with problems')
    expect(failingSummary(0, 0)).toBe('')
  })

  it('qualifies "Up to date" on the map and the list when an upstream stage couldn’t be read', () => {
    const lag = { origin: 'kargo-demo', state: 'current' as const, reason: 'upToDate', message: 'Up to date.' }
    expect(stageSummary(stage({ whyNotHere: [lag] }))).toEqual({ tone: 'healthy', text: 'Up to date' })
    const unread = stage({ name: 'uat', upstream: ['test', 'qa'], whyNotHere: [{ ...lag, unreadUpstream: ['qa'] }] })
    expect(stageSummary(unread)).toEqual({ tone: 'healthy', text: 'Up to date, as far as Radar can see', detail: 'Radar can’t read stage qa, so a newer version may be there.' })
    const html = render(project({ stages: [stage(), unread] }))
    expect(html).toContain('Up to date, as far as Radar can see')
    expect(html).toContain('Radar can’t read stage qa, so a newer version may be there.')
  })

  it('lists only the chosen cause’s stages when a cause is in the URL', () => {
    const data = storefront()
    const [first] = groupKargoProblems(data.issues, data.stages)
    const query = { data, error: null, isLoading: false, isFetching: false, refetch: async () => ({}) as never, isRefetchError: false, dataUpdatedAt: Date.now() }
    const html = text(page(<KargoProject query={query} onInspect={() => {}} inspected={null} />, `/kargo?view=list&cause=${first.id}`))
    expect(html).toContain('Showing')
    expect(html).toContain('Show everything')
    for (const name of first.stages) expect(html).toContain(`id="kargo-stage-storefront-${name}"`)
    expect(html).not.toContain('id="kargo-stage-storefront-prod-eu-west"')
    // A cause that's gone selects nothing.
    expect(text(page(<KargoProject query={query} onInspect={() => {}} inspected={null} />, '/kargo?view=list&cause=gone'))).not.toContain('Show everything')
  })

  it('narrows a chosen cause’s stages to those that need attention, and counts within the cause', () => {
    const behind = { origin: 'kargo-demo', state: 'behind' as const, reason: 'verificationFailedUpstream', message: 'Failed verification in uat.', stages: ['uat'] }
    const stages = [
      stage({ name: 'dev' }),
      stage({ name: 'uat', depth: 1, upstream: ['dev'], warehouses: [], verificationConfigured: true, verification: { phase: 'Failed', failed: true, message: errorRate } }),
      stage({ name: 'prod', depth: 2, upstream: ['uat'], warehouses: [], whyNotHere: [behind] }),
      stage({ name: 'lab', depth: 1, upstream: ['dev'], warehouses: [], lastPromotion: { name: 'lab.01', phase: 'Errored', failedStep: 'step-1', failure: 'boom' } }),
    ]
    const data = project({ stages, issues: [issue({ id: 'v-uat', kind: 'Stage', name: 'uat', reason: 'KargoVerificationFailed', message: 'Verification in stage uat failed' })] })
    const [group] = groupKargoProblems(data.issues, data.stages)
    expect([group.stages, group.blocks]).toEqual([['uat'], ['prod']])
    const only = [...group.stages, ...group.blocks]
    const names = (rows: { name: string }[]) => rows.map((s) => s.name)
    expect(names(stageListRows(stages, 'all', only))).toEqual(['uat', 'prod'])
    expect(names(stageListRows(stages, 'attention', only))).toEqual(['uat'])
    expect(names(stageListRows(stages, 'attention'))).toEqual(['uat', 'lab'])
    expect(names(stageListRows(stages, 'all'))).toEqual(['uat', 'lab', 'dev', 'prod'])

    const query = { data, error: null, isLoading: false, isFetching: false, refetch: async () => ({}) as never, isRefetchError: false, dataUpdatedAt: Date.now() }
    const count = (html: string, label: string) => html.match(new RegExp(`${label}<span[^>]*>(\\d+)</span>`))?.[1]
    const chosen = text(page(<KargoProject query={query} onInspect={() => {}} inspected={null} />, `/kargo?view=list&cause=${group.id}`))
    expect([count(chosen, 'All'), count(chosen, 'Needs attention')]).toEqual(['2', '1'])
    const everything = text(page(<KargoProject query={query} onInspect={() => {}} inspected={null} />, '/kargo?view=list'))
    expect([count(everything, 'All'), count(everything, 'Needs attention')]).toEqual(['4', '2'])
  })

  it('counts the stages a version can go to now, and says which version when a newer one is held back', () => {
    const v = (name: string) => ({ name, origin: 'kargo-demo', alias: name, versions: [`nginx:${name}`] })
    const held = { origin: 'kargo-demo', state: 'behind' as const, reason: 'verifyingUpstream', message: 'Verifying in uat.', newest: v('two') }
    const eu = stage({ name: 'eu', autoPromotion: false, whyNotHere: [{ ...held, ready: v('one') }] })
    const us = stage({ name: 'us', autoPromotion: false, whyNotHere: [{ ...held, reason: 'autoPromotionOff', message: 'Ready to promote.' }] })
    const waiting = stage({ name: 'asia', whyNotHere: [held] })
    const promoting = stage({ name: 'lab', currentPromotion: { name: 'lab.01' }, whyNotHere: [{ ...held, ready: v('one') }] })
    expect([eu, us, waiting, promoting].map(stageReady)).toEqual([true, true, false, false])
    expect(stageSummary(eu)).toEqual({ tone: 'neutral', text: 'Newer version ready to promote', detail: 'one can be promoted now. two is newer and can’t yet: Verifying in uat.' })
    expect(render(project({ stages: [eu, us, waiting, promoting] }))).toContain('2 ready to promote')
    expect(render(project({ stages: [waiting] }))).not.toContain('ready to promote')
    const drawer = text(page(<StageLag project="kargo-demo" stage={eu} />))
    expect(drawer.indexOf('Not here yet:')).toBeLessThan(drawer.indexOf('Can be promoted now:'))
    expect(drawer).toContain('nginx:one')
  })

  it('shows the first three causes and folds the rest', () => {
    const data = storefront()
    const extra = ['a', 'b'].map((n) => issue({ id: `x-${n}`, kind: 'Stage', name: `gone-${n}`, reason: 'Other', message: `problem ${n}` }))
    const groups = groupKargoProblems([...data.issues, ...extra], data.stages)
    const html = text(page(<KargoAttention data={data} groups={groups} selected={null} onSelect={() => {}} onInspect={() => {}} />))
    expect(html).toContain('Show 2 more causes')
  })

  it('finds the Job a failed metric ran and keeps the last lines it printed', () => {
    const run = { metadata: { namespace: 'storefront' }, status: { metricResults: [
      { name: 'ok', phase: 'Successful', measurements: [{ metadata: { 'job-name': 'ok-job' } }] },
      { name: 'error-rate', phase: 'Failed', measurements: [{ metadata: { 'job-name': 'old' } }, { metadata: { 'job-name': 'uid.error-rate.2' } }] },
    ] } }
    expect(failedMetricJob(run)).toEqual({ namespace: 'storefront', name: 'uid.error-rate.2' })
    // Two failed metrics: the one Kargo's message names wins.
    const two = { metadata: { namespace: 'storefront' }, status: { metricResults: [
      { name: 'latency', phase: 'Failed', measurements: [{ metadata: { 'job-name': 'latency-job' } }] },
      { name: 'error-rate', phase: 'Failed', measurements: [{ metadata: { 'job-name': 'error-job', 'job-namespace': 'checks' } }] },
    ] } }
    expect(failedMetricJob(two, 'error-rate')).toEqual({ namespace: 'checks', name: 'error-job' })
    expect(failedMetricJob({ status: { metricResults: [{ phase: 'Failed', measurements: [{}] }] } })).toBeUndefined()
    const logs = { pods: [], logs: [{ pod: 'p', container: 'c', timestamp: '', content: 'checking\n\nerror rate 7.2% above 5% budget\n' }] }
    expect(outputLines(logs, 1)).toEqual(['error rate 7.2% above 5% budget'])
    expect(outputLines(logs, 6)).toEqual(['checking', 'error rate 7.2% above 5% budget'])
  })
})
