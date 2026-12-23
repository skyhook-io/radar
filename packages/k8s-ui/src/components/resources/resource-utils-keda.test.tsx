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
    ['kept', scaler({ paused: 'true' }, PAUSED), 'Autoscaling paused<', 'its replica count stays as it is'],
    ['held', scaler({ 'paused-replicas': '3' }, PAUSED, { count: 3 }), 'Autoscaling paused at 3 replicas', 'whatever the load'],
    ['held at 0', scaler({ 'paused-replicas': '0' }, PAUSED, { count: 0 }), 'Autoscaling paused at 0 replicas', "Triggers can't start Pods"],
    ['not confirmed', scaler({ paused: 'true' }, RUNNING), 'Pause requested<', 'may still be scaling'],
    ['count not confirmed', scaler({ 'paused-replicas': '5' }, RUNNING), 'Pause requested at 5 replicas', 'may still be scaling'],
    ['paused, count never recorded', scaler({ 'paused-replicas': '1' }, PAUSED), 'Autoscaling paused, 1 replica requested', "hasn't recorded the requested count yet. This normally takes seconds."],
    ['unreadable count', scaler({ 'paused-replicas': 'three' }, { ...PAUSED, Ready: 'False' }), "KEDA can't read the paused replica count", 'is &quot;three&quot;, but it must be a whole number, 0 or more. Scaling is paused'],
    ['unreadable count KEDA has not acted on', scaler({ 'paused-replicas': 'three' }, RUNNING), "KEDA can't read the paused replica count", 'so it may still be scaling'],
    ['pause failed', scaler({ paused: 'true' }, { ...PAUSED, Ready: 'False' }), 'Pause requested<', "KEDA's last check failed, so the pause may not be in effect. The Ready condition has the reason. To resume, remove the autoscaling.keda.sh/paused annotation."],
    ['resume failed', scaler({}, { ...PAUSED, Ready: 'False' }), 'Resume requested<', "KEDA's last check failed, so the resume may not be in effect. The Ready condition has the reason."],
    ['one-way not confirmed', scaler({ 'paused-scale-in': 'true' }, RUNNING), 'Pause requested<', 'may still scale both ways'],
    ['scale-in', scaler({ 'paused-scale-in': 'true' }, PAUSED), 'Scale-in paused', "won't remove them in response to load. To resume, remove the autoscaling.keda.sh/paused-scale-in annotation."],
    ['scale-out', scaler({ 'paused-scale-out': 'true' }, PAUSED), 'Scale-out paused', "won't add them in response to load, and triggers can't start Pods from 0. It can still raise the workload to its minimum, but not from 0 while a trigger is active or when idleReplicaCount is set."],
    ['both directions', scaler({ 'paused-scale-in': 'true', 'paused-scale-out': 'true' }, PAUSED), 'Scale-in/out paused', "neither adds nor removes replicas in response to load, and triggers can't start Pods from 0. It can still raise the workload to its minimum, but not from 0 while a trigger is active or when idleReplicaCount is set."],
    ['full pause next to a one-way pause', scaler({ paused: 'true', 'paused-scale-in': 'true' }, PAUSED), 'Autoscaling paused<', 'KEDA 2.18 and 2.19 keep scaling until every pause annotation is removed and you pause again. To resume, remove the autoscaling.keda.sh/paused annotation. autoscaling.keda.sh/paused-scale-in stays in effect until removed too.'],
    ['count next to a one-way pause', scaler({ 'paused-replicas': '3', 'paused-scale-in': 'true' }, PAUSED), '3 replicas requested', 'KEDA 2.18 and 2.19 keep scaling'],
    ['resumed', scaler({}, PAUSED), 'Resume requested', 'may not be scaling. No annotation pauses scaling any more. This normally takes seconds. If it stays, check'],
    ['resumed, triggers seen', scaler({}, PAUSED, { lastActiveTime: '2026-12-23T10:00:00Z' }), 'Resume requested', 'If it stays while Last Active keeps updating, KEDA has resumed'],
    ['paused=false on an old KEDA', scaler({ paused: 'false' }, PAUSED), 'Resume requested', 'so remove it.'],
    ['job paused', scaler({ paused: 'true' }, PAUSED, { kind: 'ScaledJob' }), 'Paused<', 'Jobs already running continue'],
    ['job not confirmed', scaler({ paused: 'true' }, RUNNING, { kind: 'ScaledJob' }), 'Pause requested<', 'may still start Jobs'],
    ['job resumed', scaler({}, PAUSED, { kind: 'ScaledJob', lastActiveTime: '2026-12-23T10:00:00Z' }), 'Resume requested', 'may not start Jobs. No annotation pauses scaling any more. This normally takes seconds. If it stays while new Jobs keep appearing, KEDA has resumed and its Paused condition is out of date, a known KEDA bug. If a trigger is active but no new Jobs appear, check'],
  ])('%s', (_name, data, title, message) => {
    expect(notice(data)).toContain(title)
    expect(notice(data)).toContain(message)
  })

  it.each([
    [{ paused: 'true' }, 'To resume, remove the autoscaling.keda.sh/paused annotation.'],
    [{ paused: 'false', 'paused-replicas': '3' }, 'To resume, remove the autoscaling.keda.sh/paused-replicas annotation.'],
    [{ paused: 'true', 'paused-replicas': '3' }, 'To resume, remove the autoscaling.keda.sh/paused and autoscaling.keda.sh/paused-replicas annotations.'],
    [{ paused: 'true', 'paused-scale-in': 'true', 'paused-scale-out': 'true' }, 'To resume, remove the autoscaling.keda.sh/paused annotation. autoscaling.keda.sh/paused-scale-in and autoscaling.keda.sh/paused-scale-out stay in effect until removed too.'],
    [{ 'paused-scale-in': 'true', 'paused-scale-out': 'true' }, 'To resume, remove the autoscaling.keda.sh/paused-scale-in and autoscaling.keda.sh/paused-scale-out annotations.'],
  ])('says how to resume from %j', (annotations, message) => {
    expect(notice(scaler(annotations as Record<string, string>, PAUSED, { count: 3 }))).toContain(message)
  })

  it('points at the operator whenever KEDA has not confirmed a change', () => {
    for (const data of [
      scaler({ paused: 'true' }, RUNNING),
      scaler({ 'paused-replicas': '3' }, RUNNING),
      scaler({ 'paused-scale-in': 'true' }, RUNNING),
      scaler({}, PAUSED),
      scaler({ paused: 'true' }, RUNNING, { kind: 'ScaledJob' }),
      scaler({}, PAUSED, { kind: 'ScaledJob' }),
    ]) expect(notice(data)).toContain('check that the KEDA operator')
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
