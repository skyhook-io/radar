import type { KagentModel, KagentReading } from '../../api/kagent'

export function mcpStatus(reading: Pick<KagentReading, 'state' | 'text'> & { previous?: { state: string } }, failing?: boolean) {
  const lastState = (reading.previous ?? reading).state
  const failed = failing ?? (lastState === 'failed' || lastState === 'notReady')
  if (reading.state === 'stale') return failed ? 'Not processed · last discovery failed' : 'Latest change not processed'
  if (reading.state === 'notReady') return 'Not accepted'
  if (failed) return 'Discovery failed'
  if (reading.state === 'ready') return 'Discovery OK'
  if (reading.state === 'discoveryOff') return 'Discovery disabled'
  return reading.state === 'notReported' ? 'Discovery not reported' : reading.text
}

export function modelStatus(reading: Pick<KagentModel['reading'], 'state' | 'reason' | 'condition' | 'text'>) {
  if (reading.state === 'stale') return 'Latest change not processed'
  if (reading.state === 'ready') return 'References resolved'
  if (reading.reason === 'APIKeySecretNotFound') return 'API key Secret missing'
  if (reading.reason === 'APIKeySecretKeyNotFound') return 'API key Secret key missing'
  if (reading.condition === 'Accepted' && reading.state === 'failed') return 'Not accepted'
  return reading.state === 'notReported' ? 'Not reported' : reading.text
}
