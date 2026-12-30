import { readFileSync } from 'node:fs'
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { getKedaPause, getKedaScalerStatus, getScaledJobStatus, getScaledObjectStatus, kedaConditionTone } from './resource-utils-keda'
import { getCellFilterValue } from './resource-utils'
import { KedaPauseNotice } from './renderers/KedaPauseNotice'
import { KedaScaledJobRenderer } from './renderers/KedaScaledJobRenderer'
import { KedaScaledObjectRenderer } from './renderers/KedaScaledObjectRenderer'
import { getResourceStatus } from '../shared/ResourceRendererDispatch'

const vectors = JSON.parse(readFileSync(new URL('../../../../../pkg/health/testdata/keda.json', import.meta.url), 'utf8'))

const NO_PAUSE = { full: false, replicasUnreadable: false, replicasReported: false, scaleIn: false, scaleOut: false, reported: false, resumeRequested: false }

function scaler(annotations: Record<string, string>, conditions: Record<string, string>, extra: { kind?: string; count?: number; hpaName?: string; lastActiveTime?: string } = {}) {
  return {
    apiVersion: 'keda.sh/v1alpha1',
    kind: extra.kind ?? 'ScaledObject',
    metadata: {
      name: 'worker',
      namespace: 'shop',
      annotations: Object.fromEntries(Object.entries(annotations).map(([k, v]) => [`autoscaling.keda.sh/${k}`, v])),
    },
    spec: { scaleTargetRef: { name: 'web' } },
    status: {
      conditions: Object.entries(conditions).map(([type, status]) => ({ type, status })),
      ...(extra.count === undefined ? {} : { pausedReplicaCount: extra.count }),
      ...(extra.hpaName === undefined ? {} : { hpaName: extra.hpaName }),
      ...(extra.lastActiveTime === undefined ? {} : { lastActiveTime: extra.lastActiveTime }),
    },
  }
}

const RUNNING = { Ready: 'True', Active: 'True', Fallback: 'False', Paused: 'False', HPAActive: 'True' }
const PAUSED = { ...RUNNING, Paused: 'True' }
const notice = (data: any) => renderToStaticMarkup(<KedaPauseNotice data={data} />).replaceAll('&#x27;', "'")

describe('KEDA pause state across surfaces', () => {
  for (const vector of vectors) it(vector.name, () => {
    expect(getKedaPause(vector.object)).toEqual({ ...NO_PAUSE, ...vector.pause })
    expect(getKedaScalerStatus(vector.object)?.text ?? '').toBe(vector.text)
    if (!vector.text) return
    const plural = vector.object.kind === 'ScaledJob' ? 'scaledjobs' : 'scaledobjects'
    const status = vector.object.kind === 'ScaledJob' ? getScaledJobStatus : getScaledObjectStatus
    expect(status(vector.object)).toMatchObject({ text: vector.text, level: vector.level })
    expect(getResourceStatus(plural, vector.object)).toMatchObject({ text: vector.text, level: vector.level })
    expect(getCellFilterValue(vector.object, 'status', plural)).toBe(vector.text)
  })

  it('leaves unpaused scalers to their own conditions', () => {
    expect(getScaledObjectStatus(scaler({}, RUNNING)).text).toBe('Active')
    expect(getScaledObjectStatus(scaler({}, { ...RUNNING, Active: 'False' })).text).toBe('Idle')
    expect(getScaledObjectStatus(scaler({ paused: 'true' }, { ...PAUSED, Ready: 'False' })).level).toBe('unhealthy')
  })
})

describe('KEDA conditions', () => {
  it('shows no failing condition for a healthy idle scaler', () => {
    const idle = { ...RUNNING, Active: 'False' }
    expect(renderToStaticMarkup(<KedaScaledObjectRenderer data={scaler({}, idle)} />)).not.toContain('failing')
    expect(renderToStaticMarkup(<KedaScaledJobRenderer data={scaler({}, idle, { kind: 'ScaledJob' })} />)).not.toContain('failing')
  })

  it('still counts real failures', () => {
    const html = renderToStaticMarkup(<KedaScaledObjectRenderer data={scaler({}, { ...RUNNING, Fallback: 'True', HPAActive: 'False' })} />)
    expect(html).toContain('2 failing')
  })

  it('ignores the scaling conditions left over from before a confirmed full pause', () => {
    const tone = kedaConditionTone(scaler({ paused: 'true' }, { ...PAUSED, Fallback: 'True', HPAActive: 'False' }))
    for (const type of ['Active', 'HPAActive', 'Fallback']) expect(tone({ type, status: 'False' })).toBe('neutral')
    expect(tone({ type: 'Ready', status: 'False' })).toBeUndefined()
  })

  it('keeps the scaling conditions live until KEDA confirms, and during a one-way pause', () => {
    for (const data of [scaler({ paused: 'true' }, RUNNING), scaler({ 'paused-scale-in': 'true' }, PAUSED)]) {
      expect(kedaConditionTone(data)({ type: 'HPAActive', status: 'False' })).toBeUndefined()
    }
  })
})

describe('KEDA pause notice', () => {
  it.each([
    ['kept', scaler({ paused: 'true' }, PAUSED), 'Autoscaling paused<', 'replicas stay as they are, even at 0'],
    ['held', scaler({ 'paused-replicas': '3' }, PAUSED, { count: 3 }), 'Autoscaling paused at 3 replicas', 'whatever the load'],
    ['held at 0', scaler({ 'paused-replicas': '0' }, PAUSED, { count: 0 }), 'Autoscaling paused at 0 replicas', "Triggers can't start Pods"],
    ['not confirmed', scaler({ paused: 'true' }, RUNNING), 'Pause requested<', 'may still be scaling'],
    ['count not confirmed', scaler({ 'paused-replicas': '5' }, RUNNING), 'Pause requested at 5 replicas', 'may still be scaling'],
    ['paused, count never recorded', scaler({ 'paused-replicas': '1' }, PAUSED), 'Autoscaling paused, 1 replica requested', "hasn't recorded the requested count yet."],
    ['unreadable count', scaler({ 'paused-replicas': 'three' }, { ...PAUSED, Ready: 'False' }), "KEDA can't read the paused replica count", 'is &quot;three&quot;, but it must be a whole number, 0 or more. Scaling is paused'],
    ['unreadable count KEDA has not acted on', scaler({ 'paused-replicas': 'three' }, RUNNING), "KEDA can't read the paused replica count", 'so it may still be scaling'],
    ['pause failed', scaler({ paused: 'true' }, { ...PAUSED, Ready: 'False' }), 'Pause requested<', "KEDA's last check failed, so the pause may not be in effect. The Ready condition has the reason. To resume, remove the autoscaling.keda.sh/paused annotation."],
    ['resume failed', scaler({}, { ...PAUSED, Ready: 'False' }), 'Resume requested<', "KEDA's last check failed, so the resume may not be in effect. The Ready condition has the reason."],
    ['one-way not confirmed', scaler({ 'paused-scale-in': 'true' }, RUNNING), 'Pause requested<', 'may still scale both ways'],
    ['scale-in', scaler({ 'paused-scale-in': 'true' }, PAUSED), 'Scale-in paused', "won't remove them in response to load. To resume, remove the autoscaling.keda.sh/paused-scale-in annotation."],
    ['scale-out', scaler({ 'paused-scale-out': 'true' }, PAUSED), 'Scale-out paused', "won't add them for load, and triggers can't start Pods from 0 (it may still enforce minReplicaCount)."],
    ['both directions', scaler({ 'paused-scale-in': 'true', 'paused-scale-out': 'true' }, PAUSED), 'Scale-in/out paused', "won't add or remove replicas for load, and triggers can't start Pods from 0 (it may still enforce minReplicaCount)."],
    ['full pause next to a one-way pause', scaler({ paused: 'true', 'paused-scale-in': 'true' }, PAUSED), 'Pause may not be in effect<', 'If its HPA still exists or replicas still change with load, remove all pause annotations, wait until KEDA no longer reports a pause, then pause again (KEDA can scale the workload in between).'],
    ['count next to a one-way pause', scaler({ 'paused-replicas': '3', 'paused-scale-in': 'true' }, PAUSED), 'Pause may not be in effect (requested 3 replicas)', 'scaling may still be active because a one-way pause is also set'],
    ['resumed', scaler({}, PAUSED), 'Resume requested', 'No pause annotation is active, but KEDA still reports a pause and may not be scaling. This normally clears within seconds.'],
    ['resumed, triggers seen', scaler({}, PAUSED, { lastActiveTime: '2026-12-23T10:00:00Z' }), 'Resume requested', 'If Last Active keeps updating, KEDA has resumed'],
    ['paused=false on an old KEDA', scaler({ paused: 'false' }, PAUSED), 'Resume requested', 'Remove autoscaling.keda.sh/paused completely'],
    ['job paused', scaler({ paused: 'true' }, PAUSED, { kind: 'ScaledJob' }), 'Paused<', 'Jobs already running continue'],
    ['job not confirmed', scaler({ paused: 'true' }, RUNNING, { kind: 'ScaledJob' }), 'Pause requested<', 'may still start Jobs'],
    ['job resumed', scaler({}, PAUSED, { kind: 'ScaledJob', lastActiveTime: '2026-12-23T10:00:00Z' }), 'Resume requested', 'If new Jobs keep appearing, KEDA has resumed and its Paused condition is out of date'],
  ])('%s', (_name, data, title, message) => {
    expect(notice(data)).toContain(title)
    expect(notice(data)).toContain(message)
  })

  it.each([
    [{ paused: 'true' }, 'To resume, remove the autoscaling.keda.sh/paused annotation.'],
    [{ paused: 'false', 'paused-replicas': '3' }, 'To resume, remove the autoscaling.keda.sh/paused-replicas annotation.'],
    [{ paused: 'true', 'paused-replicas': '3' }, 'To resume, remove the autoscaling.keda.sh/paused and autoscaling.keda.sh/paused-replicas annotations.'],
    [{ paused: 'true', 'paused-scale-in': 'true', 'paused-scale-out': 'true' }, 'To end the pause instead, remove the autoscaling.keda.sh/paused annotation. autoscaling.keda.sh/paused-scale-in and autoscaling.keda.sh/paused-scale-out stay in effect until removed too.'],
    [{ 'paused-scale-in': 'true', 'paused-scale-out': 'true' }, 'To resume, remove the autoscaling.keda.sh/paused-scale-in and autoscaling.keda.sh/paused-scale-out annotations.'],
  ])('says how to resume from %j', (annotations, message) => {
    expect(notice(scaler(annotations as Record<string, string>, PAUSED, { count: 3 }))).toContain(message)
  })

  it('points at the operator whenever KEDA has not confirmed a change, inside a collapsed disclosure', () => {
    for (const data of [
      scaler({ paused: 'true' }, RUNNING),
      scaler({ 'paused-replicas': '3' }, RUNNING),
      scaler({ 'paused-scale-in': 'true' }, RUNNING),
      scaler({}, PAUSED),
      scaler({ paused: 'true' }, RUNNING, { kind: 'ScaledJob' }),
      scaler({}, PAUSED, { kind: 'ScaledJob' }),
    ]) {
      const html = notice(data)
      expect(html).toContain('aria-expanded="false"')
      expect(html).toMatch(/check that the KEDA operator/i)
      const [visible, collapsed] = html.split('inert=""')
      expect(visible).not.toContain('keda-operator in the keda namespace')
      expect(collapsed).toContain('keda-operator in the keda namespace')
    }
  })

  it('keeps silent-scaling risk, unsupported-version warning, zero-replica impact, and resume steps visible while collapsing version matrices', () => {
    const switchedCount = notice(scaler({ 'paused-replicas': '0', 'paused-scale-in': 'true' }, PAUSED))
    const [visible, collapsed] = switchedCount.split('inert=""')
    expect(visible).toContain('Pause may not be in effect (requested 0 replicas)')
    expect(visible).toContain('bg-amber-50')
    expect(visible).toContain('If its HPA still exists or replicas still change with load, remove all pause annotations, wait until KEDA no longer reports a pause, then pause again (KEDA can scale the workload in between).')
    expect(visible).toContain('To end the pause instead, remove the autoscaling.keda.sh/paused-replicas annotation.')
    expect(visible).not.toContain('Autoscaling paused')
    expect(visible).not.toContain("KEDA isn't scaling this workload")
    expect(visible).not.toContain("triggers can't start Pods at 0")
    expect(visible).not.toContain('2.18')
    expect(collapsed).toContain('KEDA 2.18 and 2.19 keep scaling')
    expect(collapsed).toContain('status.pausedReplicaCount')
    expect(collapsed).toContain('keda-operator in the keda namespace')

    const unswitchedZero = notice(scaler({ 'paused-replicas': '0' }, PAUSED))
    const [zeroVisible, zeroCollapsed] = unswitchedZero.split('inert=""')
    expect(zeroVisible).toContain("KEDA reports this workload as paused (triggers can't start Pods at 0)")
    expect(zeroVisible).toContain('If replicas still change or the count does not appear')
    expect(zeroVisible).not.toContain("KEDA isn't scaling this workload")
    expect(zeroCollapsed).toContain('Replacing a one-way pause with a full pause on KEDA 2.18 or 2.19')

    const plainFull = notice(scaler({ paused: 'true' }, PAUSED))
    const [plainVisible, plainCollapsed] = plainFull.split('inert=""')
    expect(plainVisible).toContain('KEDA reports this workload as paused — replicas stay as they are, even at 0.')
    expect(plainVisible).toContain('If replicas still change')
    expect(plainCollapsed).toContain('Replacing a one-way pause with a full pause on KEDA 2.18 or 2.19')

    const unconfirmedFull = notice(scaler({ paused: 'true' }, RUNNING))
    const [fullVisible, fullCollapsed] = unconfirmedFull.split('inert=""')
    expect(fullVisible).toContain('If this persists, your KEDA version may not support this pause.')
    expect(fullVisible).not.toContain('2.12')
    expect(fullCollapsed).toContain('KEDA older than 2.12 ignores autoscaling.keda.sh/paused.')

    const unconfirmedOneWay = notice(scaler({ 'paused-scale-in': 'true' }, RUNNING))
    const [oneWayVisible, oneWayCollapsed] = unconfirmedOneWay.split('inert=""')
    expect(oneWayVisible).toContain('If this persists, your KEDA version may not support this pause.')
    expect(oneWayVisible).not.toContain('2.18')
    expect(oneWayCollapsed).toContain('KEDA older than 2.18 ignores one-way pauses.')

    const failedCheck = notice(scaler({ paused: 'true' }, { ...PAUSED, Ready: 'False' }))
    expect(failedCheck).not.toContain('aria-expanded=')
  })

  it('renders nothing without a pause', () => {
    expect(notice(scaler({}, RUNNING))).toBe('')
    expect(notice(scaler({ paused: 'false' }, RUNNING))).toBe('')
  })
})

describe('Generated HPA', () => {
  const html = (data: any) => renderToStaticMarkup(<KedaScaledObjectRenderer data={data} onNavigate={() => {}} />)
  const hpaName = 'keda-hpa-worker'

  it('says when the linked HPA may be gone', () => {
    const paused = 'keda-hpa-worker</button> (usually deleted during a pause)'
    expect(html(scaler({ paused: 'true' }, PAUSED, { hpaName }))).toContain(paused)
    expect(html(scaler({ 'paused-replicas': '3' }, PAUSED, { hpaName, count: 3 }))).toContain(paused)
    expect(html(scaler({ paused: 'true' }, { ...PAUSED, Ready: 'False' }, { hpaName }))).toContain(paused)
    expect(html(scaler({}, PAUSED, { hpaName }))).toContain('keda-hpa-worker</button> (may not be recreated yet)')
  })

  it('keeps the plain name while the HPA still works', () => {
    for (const data of [scaler({}, RUNNING, { hpaName }), scaler({ paused: 'true' }, RUNNING, { hpaName }), scaler({ 'paused-scale-in': 'true' }, PAUSED, { hpaName })]) {
      expect(html(data)).toContain(hpaName)
      expect(html(data)).not.toMatch(/deleted during a pause|recreated yet/)
    }
  })
})
