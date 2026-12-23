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

function scaler(annotations: Record<string, string>, conditions: Record<string, string>, extra: { kind?: string; count?: number; hpaName?: string } = {}) {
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
    ['kept', scaler({ paused: 'true' }, PAUSED), 'Autoscaling paused<', 'The replica count stays as it is'],
    ['held', scaler({ 'paused-replicas': '3' }, PAUSED, { count: 3 }), 'Autoscaling paused at 3 replicas', 'whatever the load'],
    ['held at 0', scaler({ 'paused-replicas': '0' }, PAUSED, { count: 0 }), 'Autoscaling paused at 0 replicas', 'KEDA scaled this workload to 0'],
    ['not confirmed', scaler({ paused: 'true' }, RUNNING), 'Pause requested<', 'may still be scaling'],
    ['count not confirmed', scaler({ 'paused-replicas': '5' }, RUNNING), 'Pause requested at 5 replicas', 'may still be scaling'],
    ['paused, new count not confirmed', scaler({ 'paused-replicas': '5' }, PAUSED, { count: 3 }), 'Autoscaling paused<', "hasn't confirmed the 5 replicas requested"],
    ['paused, count never recorded', scaler({ 'paused-replicas': '1' }, PAUSED), 'Autoscaling paused<', "hasn't confirmed the 1 replica requested"],
    ['unreadable count', scaler({ 'paused-replicas': 'three' }, { ...PAUSED, Ready: 'False' }), "KEDA can't read the paused replica count", "KEDA doesn't scale the workload while it is set."],
    ['unreadable count KEDA has not acted on', scaler({ 'paused-replicas': 'three' }, RUNNING), "KEDA can't read the paused replica count", 'so it may still be scaling'],
    ['pause failed', scaler({ paused: 'true' }, { ...PAUSED, Ready: 'False' }), 'Pause requested<', "KEDA's last check failed"],
    ['scale-in', scaler({ 'paused-scale-in': 'true' }, PAUSED), 'Scale-in paused', "won't remove them"],
    ['scale-out', scaler({ 'paused-scale-out': 'true' }, PAUSED), 'Scale-out paused', "won't add them"],
    ['both directions', scaler({ 'paused-scale-in': 'true', 'paused-scale-out': 'true' }, PAUSED), 'Scale-in and scale-out paused', 'neither adds nor removes'],
    ['resumed', scaler({}, PAUSED), 'Resume requested', 'may not be scaling'],
    ['job paused', scaler({ paused: 'true' }, PAUSED, { kind: 'ScaledJob' }), 'Paused<', 'Jobs already running continue'],
    ['job not confirmed', scaler({ paused: 'true' }, RUNNING, { kind: 'ScaledJob' }), 'Pause requested<', 'may still start Jobs'],
    ['job resumed', scaler({}, PAUSED, { kind: 'ScaledJob' }), 'Resume requested', 'may not start Jobs'],
  ])('%s', (_name, data, title, message) => {
    expect(notice(data)).toContain(title)
    expect(notice(data)).toContain(message)
  })

  it('points at the operator whenever KEDA has not confirmed a change', () => {
    for (const data of [
      scaler({ paused: 'true' }, RUNNING),
      scaler({ 'paused-replicas': '3' }, RUNNING),
      scaler({ 'paused-scale-in': 'true' }, RUNNING),
      scaler({}, PAUSED),
      scaler({ paused: 'true' }, RUNNING, { kind: 'ScaledJob' }),
      scaler({}, PAUSED, { kind: 'ScaledJob' }),
    ]) expect(notice(data)).toContain('check that the KEDA operator is running')
  })

  it('renders nothing without a pause', () => {
    expect(notice(scaler({}, RUNNING))).toBe('')
    expect(notice(scaler({ paused: 'false' }, RUNNING))).toBe('')
  })
})

describe('Generated HPA', () => {
  const html = (data: any) => renderToStaticMarkup(<KedaScaledObjectRenderer data={data} />)
  const hpaName = 'keda-hpa-worker'

  it('does not link to an HPA that a pause may have deleted', () => {
    for (const data of [
      scaler({ paused: 'true' }, PAUSED, { hpaName }),
      scaler({ 'paused-replicas': '3' }, PAUSED, { hpaName, count: 3 }),
      scaler({ paused: 'true' }, { ...PAUSED, Ready: 'False' }, { hpaName }),
      scaler({}, PAUSED, { hpaName }),
    ]) expect(html(data)).toContain('keda-hpa-worker (may be deleted while paused)')
  })

  it('keeps the plain name while the HPA still works', () => {
    for (const data of [scaler({}, RUNNING, { hpaName }), scaler({ paused: 'true' }, RUNNING, { hpaName }), scaler({ 'paused-scale-in': 'true' }, PAUSED, { hpaName })]) {
      expect(html(data)).toContain(hpaName)
      expect(html(data)).not.toContain(`${hpaName} (`)
    }
  })
})
