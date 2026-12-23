import { renderToStaticMarkup } from 'react-dom/server'
import { expect, it } from 'vitest'
import { WorkloadView } from './WorkloadView'

const workload = {
  apiVersion: 'apps/v1', kind: 'StatefulSet', metadata: { name: 'web', namespace: 'demo' },
  spec: { replicas: 12, selector: { matchLabels: { app: 'web' } }, template: { metadata: { labels: { app: 'web' } }, spec: { containers: [{ name: 'app', image: 'nginx' }] } } },
  status: { replicas: 12, readyReplicas: 12 },
}
type Pods = NonNullable<Parameters<typeof WorkloadView>[0]['workloadPods']>
const pod = (index: number, broken = false): Pods[number] => ({
  name: `web-${index}`, ready: !broken, containers: [], healthLevel: broken ? 'unhealthy' : 'healthy',
})

function podNames(pods: Pods): string[] {
  const html = renderToStaticMarkup(<WorkloadView kind="statefulsets" namespace="demo" name="web" onBack={() => {}} resource={workload} workloadPods={pods} />)
  return [...html.matchAll(/>(web-\d+)</g)].map((match) => match[1])
}

const arrival = [7, 2, 11, 0, 9, 4, 1, 10, 3, 8, 6, 5]

it('shows the lowest-numbered pods of a StatefulSet first', () => {
  expect(podNames(arrival.map((i) => pod(i))).slice(0, 5)).toEqual(['web-0', 'web-1', 'web-2', 'web-3', 'web-4'])
})

it('shows the lowest-numbered pods of an Indexed Job first', () => {
  const job = { apiVersion: 'batch/v1', kind: 'Job', metadata: { name: 'web', namespace: 'demo' }, spec: { completionMode: 'Indexed', completions: 12, template: { spec: { containers: [{ name: 'app', image: 'nginx' }] } } }, status: {} }
  const pods = arrival.map((i) => ({ kind: 'Pod', namespace: 'demo', name: `web-${i}` }))
  const html = renderToStaticMarkup(<WorkloadView kind="jobs" namespace="demo" name="web" onBack={() => {}} resource={job} relationships={{ pods }} />)
  expect([...html.matchAll(/>(web-\d+)</g)].map((match) => match[1]).slice(0, 5)).toEqual(['web-0', 'web-1', 'web-2', 'web-3', 'web-4'])
})

it('still puts a failing pod before the healthy ones', () => {
  expect(podNames(arrival.map((i) => pod(i, i === 10))).slice(0, 3)).toEqual(['web-10', 'web-0', 'web-1'])
})
