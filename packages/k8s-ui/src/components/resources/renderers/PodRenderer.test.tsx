import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { PodRenderer } from './PodRenderer'
import { describeVolumeSource, formatProbeSummary, getPodAggregateUsage, getPodRestartSummary, PodContainerSpecsSection, PodSchedulingSection } from './PodDetailHelpers'
import { ContainerEnvironmentSection } from './ContainerEnvironmentSection'
import { resolvedEnvFromKey } from '../../../utils/env-from'
import type { ResolvedEnvFrom } from '../../../types'
import type { PodEnvironmentResponse } from '../../../types'
import type { Issue } from '../../issues/types'

const pod = {
  metadata: { name: 'api', namespace: 'default' },
  spec: {
    containers: [{
      name: 'api',
      image: 'example/api:latest',
      envFrom: [
        { configMapRef: { name: 'shared' } },
        { secretRef: { name: 'shared' } },
      ],
    }],
  },
  status: { phase: 'Running' },
}

describe('PodRenderer completed readiness conditions', () => {
  const completionConditions = [
    { type: 'PodReadyToStartContainers', status: 'False' },
    { type: 'Initialized', status: 'True', reason: 'PodCompleted' },
    { type: 'Ready', status: 'False', reason: 'PodCompleted' },
    { type: 'ContainersReady', status: 'False', reason: 'PodCompleted' },
    { type: 'PodScheduled', status: 'True' },
  ]
  const renderConditions = (phase: string | undefined, conditions: any[] = completionConditions) => renderToString(
    <PodRenderer
      data={{ ...pod, status: { phase, conditions } }}
      onCopy={() => undefined}
      copied={null}
    />,
  )

  it('keeps completed readiness observations visible without counting them as failing', () => {
    const html = renderConditions('Succeeded')

    expect(html).toContain('Conditions (5)')
    expect(html).not.toContain('failing')
    expect(html).toContain('PodReadyToStartContainers')
    expect(html).toContain('ContainersReady')
    expect(html).toContain('PodCompleted')
  })

  it('uses successful completion even when readiness reasons are stale or absent', () => {
    const html = renderConditions('Succeeded', [
      { type: 'PodReadyToStartContainers', status: 'False' },
      { type: 'Ready', status: 'False', reason: 'ContainersNotReady' },
      { type: 'ContainersReady', status: 'False' },
    ])

    expect(html).toContain('Conditions (3)')
    expect(html).not.toContain('failing')
    expect(html).toContain('ContainersNotReady')
  })

  it.each(['Running', 'Failed', undefined])('retains readiness failures when phase is %s', (phase) => {
    const html = renderConditions(phase, [
      { type: 'PodReadyToStartContainers', status: 'False' },
      { type: 'Ready', status: 'False', reason: 'PodFailed' },
      { type: 'ContainersReady', status: 'False' },
    ])

    expect(html).toContain('Conditions (3)')
    expect(html).toContain('3<!-- --> failing')
  })

  it('does not let a completion reason hide readiness failures on a failed Pod', () => {
    const html = renderConditions('Failed')
    expect(html).toContain('Conditions (5)')
    expect(html).toContain('3<!-- --> failing')
  })

  it('retains unrelated false conditions after successful completion', () => {
    const html = renderConditions('Succeeded', [
      ...completionConditions,
      { type: 'example.com/controller-ready', status: 'False', reason: 'ControllerFailed' },
    ])

    expect(html).toContain('Conditions (6)')
    expect(html).toContain('1<!-- --> failing')
    expect(html).toContain('example.com/controller-ready')
    expect(html).toContain('ControllerFailed')
  })

  it('surfaces PodResizePending Infeasible as failing and Deferred as warning', () => {
    const infeasibleHtml = renderConditions('Running', [
      { type: 'Ready', status: 'True' },
      { type: 'PodResizePending', status: 'True', reason: 'Infeasible', message: 'Node lacks memory' },
    ])
    expect(infeasibleHtml).toContain('Conditions (2)')
    expect(infeasibleHtml).toContain('1<!-- --> failing')
    expect(infeasibleHtml).not.toContain('All 2 conditions healthy')

    const deferredHtml = renderConditions('Running', [
      { type: 'Ready', status: 'True' },
      { type: 'PodResizePending', status: 'True', reason: 'Deferred', message: 'Waiting for node headroom' },
    ])
    expect(deferredHtml).toContain('Conditions (2)')
    expect(deferredHtml).toContain('1<!-- --> <!-- -->warning')
    expect(deferredHtml).not.toContain('All 2 conditions healthy')
  })
})

const NOTHING_SET = 'with no probes, hooks, or security context set on this container.'

describe('Kubernetes 1.38 Beta Pod spec helpers', () => {
  it('formats HTTP2 (h2c) and gRPC TLS probes while keeping HTTP1 and defaults unchanged', () => {
    expect(formatProbeSummary('Readiness', { httpGet: { port: 8080, path: '/healthz', protocol: 'HTTP2' } })?.action).toBe('HTTP (HTTP/2 h2c) :8080/healthz')
    expect(formatProbeSummary('Readiness', { httpGet: { scheme: 'HTTPS', port: 8443, path: '/healthz', protocol: 'HTTP2' } })?.action).toBe('HTTPS (HTTP/2) :8443/healthz')
    expect(formatProbeSummary('Readiness', { httpGet: { port: 8080, path: '/healthz', protocol: 'HTTP1' } })?.action).toBe('HTTP :8080/healthz')
    expect(formatProbeSummary('Readiness', { httpGet: { port: 8080, path: '/healthz' } })?.action).toBe('HTTP :8080/healthz')
    expect(formatProbeSummary('Liveness', { grpc: { port: 50051, service: 'health', mode: 'TLS' } })?.action).toBe('gRPC (TLS) :50051/health')
    expect(formatProbeSummary('Liveness', { grpc: { port: 50051, mode: 'Plaintext' } })?.action).toBe('gRPC :50051')
  })

  it('names the host a probe calls when it is not the Pod itself', () => {
    expect(formatProbeSummary('Readiness', { httpGet: { host: '127.0.0.1', port: 9879, path: '/healthz' } })?.action).toBe('HTTP 127.0.0.1:9879/healthz')
    expect(formatProbeSummary('Liveness', { tcpSocket: { host: '::1', port: 9000 } })?.action).toBe('TCP [::1]:9000')
  })

  it('formats emptyDir.mode as octal permissions', () => {
    expect(describeVolumeSource({ name: 'tmp', emptyDir: { medium: 'Memory', sizeLimit: '64Mi', mode: 493 } }).detail).toBe('Memory · 64Mi · mode 0755')
    expect(describeVolumeSource({ name: 'sticky', emptyDir: { mode: 1023 } }).detail).toBe('mode 01777')
    expect(describeVolumeSource({ name: 'plain', emptyDir: {} }).detail).toBeUndefined()
  })

  it('renders container lifecycle.stopSignal in Pod spec details', () => {
    const html = renderToString(
      <PodContainerSpecsSection
        data={{
          metadata: { name: 'graceful', namespace: 'default' },
          spec: {
            os: { name: 'linux' },
            containers: [{ name: 'app', image: 'nginx:1.27', lifecycle: { stopSignal: 'SIGQUIT' } }],
          },
          status: { phase: 'Running' },
        }}
      />,
    )
    expect(html).toContain('Stop signal:')
    expect(html).toContain('SIGQUIT')
    expect(html).not.toContain(NOTHING_SET)
  })
})

function renderContainerSpecs(container: object) {
  return renderToString(
    <PodContainerSpecsSection data={{ spec: { containers: [{ name: 'app', image: 'nginx', ...container }] } }} />,
  ).replaceAll('<!-- -->', '')
}

describe('container lifecycle hooks', () => {
  it.each([
    [{ exec: { command: ['sh', '-c', 'nginx -s quit'] } }, 'Exec sh -c nginx -s quit'],
    [{ httpGet: { port: 'admin', path: '/drain', scheme: 'HTTP' } }, 'HTTP :admin/drain'],
    [{ httpGet: { host: 'lb.example.com', port: 443, path: '/drain', scheme: 'HTTPS' } }, 'HTTPS lb.example.com:443/drain'],
    [{ httpGet: { host: '::1', port: 9879, path: '/healthz' } }, 'HTTP [::1]:9879/healthz'],
    [{ tcpSocket: { port: 9000 } }, 'TCP :9000'],
    [{ tcpSocket: { host: '10.0.0.1', port: 9000 } }, 'TCP 10.0.0.1:9000'],
    [{ sleep: { seconds: 15 } }, 'Sleep 15s'],
    [{ sleep: { seconds: 0 } }, 'Sleep 0s'],
  ])('describes the action of %j', (handler, action) => {
    for (const hook of ['postStart', 'preStop']) {
      const html = renderContainerSpecs({ lifecycle: { [hook]: handler } })
      expect(html).toContain(`${hook} hook: </span><code class="font-mono">${action}</code>`)
      expect(html).not.toContain(NOTHING_SET)
    }
  })

  it('keeps the line breaks of a multi-line script', () => {
    const html = renderContainerSpecs({ lifecycle: { preStop: { exec: { command: ['sh', '-c', '# drain\nsleep 2\n'] } } } })
    expect(html).toMatch(/<div class="[^"]*whitespace-pre-wrap[^"]*"><span[^>]*>preStop hook: <\/span><code[^>]*>Exec sh -c # drain\nsleep 2\n<\/code>/)
  })
})

describe('container with nothing set', () => {
  it.each([
    ['a bare container', {}],
    ['empty objects', { lifecycle: {}, securityContext: {}, command: [], args: [] }],
  ])('says so for %s', (_, container) => {
    expect(renderContainerSpecs(container)).toContain(NOTHING_SET)
  })

  it.each([
    ['a command', { command: ['sh'] }],
    ['args', { args: ['--debug'] }],
    ['a working directory', { workingDir: '/srv' }],
    ['a probe', { startupProbe: { tcpSocket: { port: 80 } } }],
    ['a displayed security field', { securityContext: { runAsUser: 0 } }],
    ['a security field the card does not show', { securityContext: { appArmorProfile: { type: 'RuntimeDefault' } } }],
    ['a security field explicitly turned off', { securityContext: { privileged: false } }],
  ])('does not say so with %s', (_, container) => {
    expect(renderContainerSpecs(container)).not.toContain(NOTHING_SET)
  })
})

it('shows a container seccomp profile with the Pod-level wording', () => {
  expect(renderContainerSpecs({ securityContext: { seccompProfile: { type: 'RuntimeDefault' } } })).toContain('seccomp=RuntimeDefault')
})

describe('PodRenderer envFrom expansion', () => {
  it('keeps same-name ConfigMap and Secret values separate', () => {
    const resolvedEnvFrom: ResolvedEnvFrom = {
      [resolvedEnvFromKey('configmap', 'shared')]: {
        keys: ['PUBLIC_URL'],
        values: { PUBLIC_URL: 'https://example.com' },
        isSecret: false,
      },
      [resolvedEnvFromKey('secret', 'shared')]: {
        keys: ['API_TOKEN'],
        values: { API_TOKEN: 'secret-value' },
        isSecret: true,
      },
    }

    const html = renderToString(
      <PodRenderer
        data={pod}
        onCopy={() => undefined}
        copied={null}
        resolvedEnvFrom={resolvedEnvFrom}
      />,
    )

    expect(html).toContain('ConfigMap')
    expect(html).toContain('PUBLIC_URL')
    expect(html).toContain('https://example.com')
    expect(html).toContain('Secret')
    expect(html).toContain('API_TOKEN')
    expect(html).not.toContain('PUBLIC_URL<!-- -->=')
  })
})

describe('PodRenderer resolved environment', () => {
  it('explains Secret coverage without placing Secret values in the initial markup', () => {
    const environment: PodEnvironmentResponse = {
      containers: [{
        name: 'api',
        role: 'container',
        rows: [
          { name: 'PUBLIC_URL', value: 'https://example.com', state: 'resolved', source: { kind: 'ConfigMap', name: 'shared', key: 'PUBLIC_URL' } },
          { name: 'API_TOKEN', state: 'masked', sensitive: true, source: { kind: 'Secret', name: 'shared', key: 'API_TOKEN' } },
        ],
      }],
      coverage: { observedSince: '2026-08-02T00:00:00Z' },
    }

    const html = renderToString(
      <PodRenderer
        data={pod}
        onCopy={() => undefined}
        copied={null}
        environment={environment}
        onRevealEnvironment={async () => ({ value: 'sentinel-secret-value', encoding: 'utf8' })}
      />,
    )

    expect(html).toContain('2 variables')
    expect(html).toContain('1 from Secrets')
    expect(html).toContain('Secret values stay hidden until you reveal them.')
    expect(html).not.toContain('Value if restarted now')
    expect(html).toContain('Only variables declared on the Pod are shown.')
    expect(html).not.toContain('Changes observed')
    expect(html).toContain('Secret<!-- -->/<!-- -->shared')
    expect(html).toContain('flex-wrap items-center gap-x-1.5 gap-y-0.5')
    expect(html).toContain('@container/env')
    expect(html).toContain('table-fixed')
    expect(html).toContain('w-[46%]')
    expect(html).toContain('table-divide-subtle')
    expect(html).not.toContain('overflow-x-auto')
    expect(html).not.toContain('space-y-2.5 px-3 py-3 text-xs')
    expect(html).not.toContain('title=')
    expect(html).not.toContain('sentinel-secret-value')
  })

  it('only allocates a status column when a row needs attention', () => {
    const environment: PodEnvironmentResponse = {
      containers: [{
        name: 'api',
        role: 'container',
        rows: [{ name: 'PUBLIC_URL', value: 'https://example.com', state: 'resolved', source: { kind: 'Direct' } }],
      }],
      coverage: {},
    }
    const render = (value: PodEnvironmentResponse) => renderToString(
      <ContainerEnvironmentSection
        environment={value}
        namespace="default"
        onCopy={() => undefined}
        copied={null}
      />,
    )

    const normal = render(environment)
    expect(normal).toContain('w-[46%]')
    expect(normal).not.toContain('>Status</span>')
    expect(normal).toContain('lucide-equal')
    expect(normal).not.toContain('lucide-pencil')

    const optional = render({
      ...environment,
      containers: [{
        ...environment.containers[0],
        rows: [{ name: 'FEATURE', state: 'missing', optional: true, source: { kind: 'ConfigMap', name: 'settings', key: 'feature' }, message: 'Optional key feature is absent.' }],
      }],
    })
    expect(optional).toContain('Not set')
    expect(optional).toContain('w-[46%]')
    expect(optional).not.toContain('>Status</span>')
    expect(optional).toContain('!cursor-help')
    expect(optional).not.toContain('<button class="badge-sm')

    const navigable = renderToString(
      <ContainerEnvironmentSection
        environment={{
          ...environment,
          containers: [{
            ...environment.containers[0],
            rows: [{ name: 'PUBLIC_URL', value: 'https://example.com', state: 'resolved', source: { kind: 'ConfigMap', name: 'settings', key: 'url' } }],
          }],
        }}
        namespace="default"
        onNavigate={() => undefined}
        onCopy={() => undefined}
        copied={null}
      />,
    )
    expect(navigable).toContain('cursor-pointer')
    expect(navigable).toContain('<button class="badge-sm')

    const runtime = render({
      ...environment,
      containers: [{
        ...environment.containers[0],
        rows: [{ name: 'RUNTIME_VALUE', value: '$(SERVICE_HOST)', state: 'unavailable', runtimeDependent: true, source: { kind: 'Direct' } }],
      }],
    })
    expect(runtime).toContain('Set at startup')
    expect(runtime).toContain('w-[46%]')
    expect(runtime).not.toContain('>Status</span>')

    const restartBlocked = render({
      ...environment,
      containers: [{
        ...environment.containers[0],
        rows: [{
          name: 'REQUIRED',
          state: 'missing',
          missingImpact: 'restartBlocked',
          source: { kind: 'ConfigMap', name: 'settings', key: 'required' },
          message: 'The running container cannot restart while this is missing.',
          evidence: { kind: 'removed', changedAt: '2026-08-02T00:00:00Z', message: 'Removed after the container started.' },
        }],
      }],
    })
    expect(restartBlocked).toContain('Restart blocked')
    expect(restartBlocked).not.toContain('>Removed after start</span>')
    expect(restartBlocked).toContain('>Status</span>')

    const startupBlocked = render({
      ...environment,
      containers: [{
        ...environment.containers[0],
        rows: [{ name: 'REQUIRED', state: 'missing', missingImpact: 'startupBlocked', source: { kind: 'Secret', name: 'credentials', key: 'required' } }],
      }],
    })
    expect(startupBlocked).toContain('Prevents start')
    expect(startupBlocked).toContain('>Status</span>')

    const limitedHistory = render({
      ...environment,
      coverage: { degraded: true, degradedReason: 'Change history is limited to this Radar session.', saturated: true },
    })
    expect(limitedHistory).toContain('Change history is limited to this Radar session.')
    expect(limitedHistory).toContain('Some recent changes may not be shown.')

    const changed = render({
      ...environment,
      containers: [{
        ...environment.containers[0],
        rows: [{
          ...environment.containers[0].rows[0],
          evidence: { kind: 'modified', changedAt: '2026-08-02T00:00:00Z', message: 'Changed after the container started.' },
        }],
      }],
    })
    expect(changed).toContain('w-[42%]')
    expect(changed).toContain('>Status</span>')
  })

  it('selects the first regular container instead of an init container', () => {
    const html = renderToString(
      <ContainerEnvironmentSection
        environment={{
          containers: [
            { name: 'migrate', role: 'init', rows: [{ name: 'INIT_ONLY', value: 'yes', state: 'resolved', source: { kind: 'Direct' } }] },
            { name: 'api', role: 'container', rows: [{ name: 'API_ONLY', value: 'yes', state: 'resolved', source: { kind: 'Direct' } }] },
          ],
          coverage: {},
        }}
        namespace="default"
        onCopy={() => undefined}
        copied={null}
      />,
    )

    expect(html).toContain('API_ONLY')
    expect(html).not.toContain('INIT_ONLY')
    expect(html).toContain('aria-selected="false"')
    expect(html).toContain('aria-selected="true"')
  })

  it('offers copy for concrete values and confirms success', () => {
    const environment: PodEnvironmentResponse = {
      containers: [{
        name: 'api',
        role: 'container',
        rows: [{ name: 'PUBLIC_URL', value: 'https://example.com', state: 'resolved', source: { kind: 'Direct' } }],
      }],
      coverage: {},
    }
    const render = (copied: string | null) => renderToString(
      <ContainerEnvironmentSection
        environment={environment}
        namespace="default"
        onCopy={() => undefined}
        copied={copied}
      />,
    )

    const ready = render(null)
    expect(ready).toContain('group-hover/value:opacity-100')
    expect(ready).toContain('aria-label="Copy value"')
    expect(ready).toContain('lucide-copy')

    const confirmed = render('api\u0000PUBLIC_URL')
    expect(confirmed).toContain('aria-label="Value copied"')
    expect(confirmed).toContain('lucide-check')
    expect(confirmed).toContain('text-green-400')
  })

  it('keeps the declaration view when resolved sources contain no usable variables', () => {
    const html = renderToString(
      <PodRenderer
        data={pod}
        onCopy={() => undefined}
        copied={null}
        environment={{ containers: [{ name: 'api', role: 'container', rows: [] }], coverage: {} }}
      />,
    )

    expect(html).toContain('Environment Variables')
    expect(html).toContain('ConfigMap')
    expect(html).toContain('Secret')
    expect(html).toContain('(all keys)')
  })
})

describe('PodRenderer issues banner', () => {
  it('renders pod status messages for evicted pods', () => {
    const html = renderToString(
      <PodRenderer
        data={{
          metadata: { name: 'nginx', namespace: 'default' },
          spec: { containers: [{ name: 'nginx', image: 'nginx:latest' }] },
          status: {
            phase: 'Failed',
            reason: 'Evicted',
            message: 'Usage of EmptyDir volume "logs-nginx" exceeds the limit "2Gi".',
          },
        }}
        onCopy={() => undefined}
        copied={null}
      />,
    )

    expect(html).toContain('Issues Detected')
    expect(html).toContain('Evicted')
    expect(html).toContain('Usage of EmptyDir volume')
    expect(html).toContain('exceeds the limit')
  })

  it('wraps long issue detail text inside the banner', () => {
    const html = renderToString(
      <PodRenderer
        data={{
          metadata: { name: 'api', namespace: 'default' },
          spec: { containers: [{ name: 'api', image: 'registry.example.com/api:missing' }] },
          status: {
            phase: 'Pending',
            containerStatuses: [
              {
                name: 'api',
                restartCount: 0,
                state: {
                  waiting: {
                    reason: 'ImagePullBackOff',
                    message: `Back-off pulling image "${'a'.repeat(240)}"`,
                  },
                },
              },
            ],
          },
        }}
        onCopy={() => undefined}
        copied={null}
      />,
    )

    expect(html).toContain('ImagePullBackOff')
    expect(html).toContain('min-w-0 break-words')
  })
})

describe('PodRenderer node fault banner', () => {
  const scheduled = { ...pod, spec: { ...pod.spec, nodeName: 'gpu-node-1' } }
  const fault = (severity: 'critical' | 'warning', reason: string, message: string): Issue => ({
    id: reason, severity, source: 'problem', category: 'node_fault', category_group: 'node', grouping_scope: 'node',
    kind: 'Node', name: 'gpu-node-1', reason, message, first_seen: new Date(Date.now() - 2 * 3600_000).toISOString(),
  })
  const render = (nodeFaults?: Issue[], expanded = false) => renderToString(
    <PodRenderer data={scheduled} nodeFaults={nodeFaults} expanded={expanded} onCopy={() => undefined} copied={null} />,
  )

  it('names the node, the monitor report and how long it has held', () => {
    const faults = [fault('critical', 'GpuMemWatch', 'NVSentinel reports GpuMemWatch=True (GpuMemWatchIsNotHealthy): GPU:0')]
    for (const html of [render(faults), render(faults, true)]) {
      expect(html).toContain('reports <!-- -->a fault')
      expect(html).toContain('gpu-node-1')
      expect(html).toContain('NVSentinel reports GpuMemWatch=True')
      expect(html).toContain('since <!-- -->2h ago')
      expect(html).toContain('text-red-')
    }
  })

  it('uses the warning tone when no fault is critical', () => {
    const html = render([fault('warning', 'NVLinkDown', 'AKS GPU health monitoring reports NVLinkDown=True')])
    expect(html).toContain('NVLinkDown=True')
    expect(html).not.toContain('text-red-')
  })

  it('shows nothing when the node has no fault or the host passed none', () => {
    expect(render([])).not.toContain("This Pod&#x27;s node")
    expect(render(undefined)).not.toContain("This Pod&#x27;s node")
  })
})

describe('PodRenderer metrics', () => {
  it('renders a calm unavailable state when metrics-server is absent', () => {
    const html = renderToString(
      <PodRenderer
        data={pod}
        onCopy={() => undefined}
        copied={null}
        metricsUnavailable
        metricsHistory={{
          containers: [],
          metricsUnavailableReason: 'the server could not find the requested resource',
        }}
      />,
    )

    expect(html).toContain('Resource Usage')
    expect(html).toContain('Metrics unavailable')
    expect(html).toContain('Radar cannot read metrics.k8s.io')
    expect(html).toContain('Metrics error details')
    expect(html).not.toContain('Install or repair metrics-server and its APIService')
    expect(html).not.toContain('Metrics collection error')
    expect(html).not.toContain('Collecting metrics data')
  })

  it('does not let stale live metrics hide an unavailable state', () => {
    const html = renderToString(
      <PodRenderer
        data={pod}
        onCopy={() => undefined}
        copied={null}
        metricsUnavailable
        metrics={{
          containers: [{ name: 'api', usage: { cpu: '100m', memory: '256Mi' } }],
          timestamp: '2026-06-30T00:00:00Z',
        }}
      />,
    )

    expect(html).toContain('Metrics unavailable')
    expect(html).not.toContain('100m')
    expect(html).not.toContain('Last updated')
  })

  it('keeps buffered historical charts visible under an unavailable notice', () => {
    const html = renderToString(
      <PodRenderer
        data={pod}
        onCopy={() => undefined}
        copied={null}
        metricsUnavailable
        metricsHistory={{
          containers: [{
            name: 'api',
            dataPoints: [{ timestamp: '2026-06-30T00:00:00Z', cpu: 100000000, memory: 268435456 }],
          }],
        }}
      />,
    )

    expect(html).toContain('Metrics unavailable')
    expect(html).toContain('CPU')
    expect(html).toContain('Memory')
    expect(html).not.toContain('Last updated')
  })

  it('keeps non-absence collection errors visible', () => {
    const html = renderToString(
      <PodRenderer
        data={pod}
        onCopy={() => undefined}
        copied={null}
        metricsHistory={{ containers: [], collectionError: 'forbidden: no access to pods.metrics.k8s.io' }}
      />,
    )

    expect(html).toContain('Metrics collection error')
    expect(html).toContain('forbidden: no access to pods.metrics.k8s.io')
  })

  it('warns about non-absence collection errors even when historical samples exist', () => {
    const html = renderToString(
      <PodRenderer
        data={pod}
        onCopy={() => undefined}
        copied={null}
        metricsHistory={{
          collectionError: 'forbidden: no access to pods.metrics.k8s.io',
          containers: [{
            name: 'api',
            dataPoints: [{ timestamp: '2026-06-30T00:00:00Z', cpu: 100000000, memory: 268435456 }],
          }],
        }}
      />,
    )

    expect(html).toContain('Metrics collection error')
    expect(html).toContain('forbidden: no access to pods.metrics.k8s.io')
    expect(html).toContain('CPU')
  })
})

describe('PodRenderer on a Radar without variable sources', () => {
  it('falls back to the spec view with an upgrade note, not an error', () => {
    const unsupported = Object.assign(new Error('unsupported'), {
      radarUpgrade: { feature: 'Values from ConfigMaps and Secrets', minimumVersion: 'v1.9.0', currentVersion: 'v1.7.2' },
    })
    const html = renderToString(
      <PodRenderer data={pod} onCopy={() => undefined} copied={null} environmentError={unsupported} />,
    )
    expect(html).toContain('Values from ConfigMaps and Secrets')
    expect(html).toContain('need Radar v1.9 or newer on this cluster. It runs v1.7.2.')
    expect(html).toContain('ConfigMap')
    expect(html).not.toContain('could not be loaded')
  })
})

describe('PodRenderer pending Pods, including non-CNPG workloads', () => {
  const pending = { apiVersion: 'v1', kind: 'Pod', metadata: { name: 'nginx-join', namespace: 'default' }, spec: { containers: [{ name: 'nginx', image: 'nginx' }], initContainers: [{ name: 'setup', image: 'busybox' }] }, status: { phase: 'Pending' } }
  const render = (data: any, metricsHistory: any = { containers: [], metricsAPIReachable: true }) => renderToString(<PodRenderer data={data} onCopy={() => {}} copied={null} metricsUnavailable metricsHistory={metricsHistory} />)
  it('shows no usage yet only with a successful metrics API collection', () => {
    expect(render(pending)).toContain('No usage yet: this Pod is not running')
    expect(render(pending)).not.toContain('Radar cannot read metrics.k8s.io')
    expect(render(pending, { containers: [], metricsAPIReachable: false })).toContain('Radar cannot read metrics.k8s.io')
    expect(render(pending, { containers: [], collectionError: 'forbidden' })).toContain('forbidden')
    expect(render({ ...pending, status: { phase: 'Running' } })).toContain('Radar cannot read metrics.k8s.io')
    expect(render({ ...pending, status: { phase: 'Pending', initContainerStatuses: [{ name: 'setup', state: { running: {} } }] } })).not.toContain('No usage yet')
  })
  it('shows unstarted regular and init containers neutrally', () => {
    const html = render(pending)
    expect(html.match(/Not started/g)).toHaveLength(2)
    expect(html).not.toContain('Not Ready')
    expect(html).not.toMatch(/>unknown</)
  })
  it.each(['ContainerCreating', 'PodInitializing', 'ImagePullBackOff', 'CrashLoopBackOff'])('tones reported waiting reason %s appropriately', (reason) => {
    const html = render({ ...pending, status: { phase: 'Pending', containerStatuses: [{ name: 'nginx', state: { waiting: { reason } } }] } })
    const bad = ['ImagePullBackOff', 'CrashLoopBackOff'].includes(reason)
    expect(html).toContain(bad ? 'bg-red-100' : 'bg-theme-hover/50')
    if (bad) expect(html).toContain(reason)
  })
})

it('shows reported running-but-unready nginx readiness as degraded', () => {
  const data = { ...pod, status: { phase: 'Running', containerStatuses: [{ name: pod.spec.containers[0].name, ready: false, state: { running: {} } }] } }
  const html = renderToString(<PodRenderer data={data} onCopy={() => {}} copied={null} />)
  expect(html).toMatch(/bg-amber-100[^>]*>Not Ready</)
  expect(html).toMatch(/>running</)
})

describe('PodRenderer secondary networks', () => {
  const render = (annotations?: Record<string, string>) => renderToString(
    <PodRenderer
      data={{ ...pod, metadata: { ...pod.metadata, annotations } }}
      onCopy={() => undefined}
      copied={null}
    />,
  )

  it('leaves a Pod without Multus annotations exactly as it was', () => {
    const withoutAnnotations = render(undefined)
    expect(withoutAnnotations).not.toContain('Secondary Networks')
    expect(render({ 'example.com/other': 'value' })).toBe(withoutAnnotations)
  })

  it('shows the section for a requested attachment and not for the default network alone', () => {
    expect(render({ 'k8s.v1.cni.cncf.io/networks': 'macvlan-conf' })).toContain('Secondary Networks')
    expect(render({
      'k8s.v1.cni.cncf.io/network-status': JSON.stringify([{ name: 'ovn-kubernetes', interface: 'eth0', default: true }]),
    })).not.toContain('Secondary Networks')
  })
})

describe('finished Pod resource usage',()=>{
 it.each(['Succeeded','Failed'])('explains ended live usage for %s without cluster repair advice',phase=>{
  const html=renderToString(<PodRenderer data={{...pod,status:{phase}}} onCopy={()=>{}} copied={null} metricsUnavailable metricsHistory={{containers:[],metricsUnavailableReason:'not found'}} />)
  expect(html).toContain('Live resource usage has ended for this Pod')
  expect(html).toContain('No recorded usage is available.')
  expect(html).not.toContain('Metrics collection error:')
  expect(html).not.toContain('Radar cannot read metrics.k8s.io')
  expect(html).not.toContain('No usage yet: this Pod is not running')
 })
 it('keeps a genuine collector error qualified as current on a finished Pod',()=>{
  const html=renderToString(<PodRenderer data={{...pod,status:{phase:'Succeeded'}}} onCopy={()=>{}} copied={null} metricsHistory={{containers:[],collectionError:'forbidden: list pods.metrics.k8s.io'}} />)
  expect(html).toContain('Current cluster metrics collection error:')
  expect(html).toContain('forbidden: list pods.metrics.k8s.io')
  expect(html).toContain('Live resource usage has ended for this Pod')
 })
 it('keeps recorded history and hides cached live usage after completion',()=>{
  const html=renderToString(<PodRenderer data={{...pod,status:{phase:'Succeeded'}}} onCopy={()=>{}} copied={null}
   metrics={{timestamp:'2026-10-25T12:00:00Z',containers:[{name:'cached-live',usage:{cpu:'100m',memory:'1Mi'}}]}}
   metricsHistory={{containers:[{name:'recorded-history',dataPoints:[{timestamp:'2026-10-25T11:59:00Z',cpu:100,memory:1024}]}]}} />)
  expect(html).toContain('recorded-history')
  expect(html).not.toContain('cached-live')
  expect(html).not.toContain('Last updated:')
 })
 it('distinguishes loading from a loaded empty terminal history',()=>{
  const html=renderToString(<PodRenderer data={{...pod,status:{phase:'Succeeded'}}} onCopy={()=>{}} copied={null} metricsHistoryLoading />)
  expect(html).toContain('Loading recorded usage...')
  expect(html).not.toContain('No recorded usage is available.')
 })
 it('shows a failed terminal history fetch without claiming empty history',()=>{
  const html=renderToString(<PodRenderer data={{...pod,status:{phase:'Failed'}}} onCopy={()=>{}} copied={null} metricsHistoryError={new Error('Metrics history not available')} />)
  expect(html).toContain('Recorded usage could not be loaded')
  expect(html).toContain('Metrics history not available')
  expect(html).not.toContain('No recorded usage is available.')
 })
 it('retains cached history when its refresh fails',()=>{
  const html=renderToString(<PodRenderer data={{...pod,status:{phase:'Succeeded'}}} onCopy={()=>{}} copied={null}
   metricsHistory={{containers:[{name:'recorded-history',dataPoints:[{timestamp:'2026-10-25T11:59:00Z',cpu:100,memory:1024}]}]}}
   metricsHistoryError={new Error('Network request failed')} />)
  expect(html).toContain('Recorded usage could not be refreshed')
  expect(html).toContain('recorded-history')
  expect(html).not.toContain('No recorded usage is available.')
 })

 it('keeps usage absent when the host wires no metrics state',()=>{
  const html=renderToString(<PodRenderer data={{...pod,status:{phase:'Succeeded'}}} onCopy={()=>{}} copied={null} />)
  expect(html).not.toContain('Resource Usage')
  expect(html).not.toContain('Live resource usage has ended')
 })

})

describe('PodRenderer OOMKilled limit hint', () => {
  const oomPod = (podLimit: string | undefined, containerLimit: string | undefined) => ({
    metadata: { name: 'api', namespace: 'default' },
    spec: {
      ...(podLimit ? { resources: { limits: { memory: podLimit } } } : {}),
      containers: [{
        name: 'api',
        image: 'example/api:latest',
        ...(containerLimit ? { resources: { limits: { memory: containerLimit } } } : {}),
      }],
    },
    status: {
      phase: 'Running',
      containerStatuses: [{
        name: 'api',
        ready: false,
        restartCount: 3,
        state: { waiting: { reason: 'CrashLoopBackOff' } },
        lastState: { terminated: { reason: 'OOMKilled', exitCode: 137 } },
      }],
    },
  })
  const render = (podLimit?: string, containerLimit?: string) => renderToString(
    <PodRenderer data={oomPod(podLimit, containerLimit)} onCopy={() => undefined} copied={null} />,
  )

  // The OOM exit row only, not the resource summaries or KPI strip around it.
  const afterOOM = (html: string, value: string) => {
    const start = html.indexOf('Last exit:')
    return start >= 0 && html.slice(start, html.indexOf('</div>', start)).includes(value)
  }

  it('shows the pod-level memory limit beside the OOM exit when the container sets none', () => {
    expect(afterOOM(render('48Mi'), '48Mi')).toBe(true)
  })

  it('shows both limits when the container and the pod each set one', () => {
    const html = render('256Mi', '96Mi')
    expect(afterOOM(html, '96Mi')).toBe(true)
    expect(afterOOM(html, '256Mi')).toBe(true)
  })

  it('shows only the container limit when the pod sets none', () => {
    const html = render(undefined, '96Mi')
    expect(afterOOM(html, '96Mi')).toBe(true)
    expect(afterOOM(html, 'pod limit')).toBe(false)
  })
})

describe('PodRenderer Agent Substrate worker note', () => {
  it('names the pool and says the Pod is shared by the actors it hosts', () => {
    const html = renderToString(
      <PodRenderer
        data={{ ...pod, metadata: { ...pod.metadata, labels: { 'ate.dev/worker-pool': 'agent-pool' } } }}
        onCopy={() => undefined}
        copied={null}
        onNavigate={() => undefined}
      />,
    )
    expect(html).toContain('Agent Substrate worker')
    expect(html).toContain('agent-pool')
    expect(html).toContain('shared by every actor it has hosted')
  })

  it('stays quiet on other Pods', () => {
    const html = renderToString(<PodRenderer data={pod} onCopy={() => undefined} copied={null} />)
    expect(html).not.toContain('Agent Substrate worker')
  })
})

describe('PodDetailHelpers usage and sidecar readiness', () => {
  it('tracks CPU and memory live metrics independently so missing resources stay null', () => {
    const cpuOnly = getPodAggregateUsage(pod, {
      containers: [{ name: 'api', usage: { cpu: '250m' } }],
    })
    expect(cpuOnly.hasLive).toBe(true)
    expect(cpuOnly.hasLiveCpu).toBe(true)
    expect(cpuOnly.hasLiveMem).toBe(false)
    expect(cpuOnly.cpuLabel).toBe('0.25 cores')
    expect(cpuOnly.memLabel).toBeNull()

    const memOnly = getPodAggregateUsage(pod, {
      containers: [{ name: 'api', usage: { memory: '128Mi' } }],
    })
    expect(memOnly.hasLive).toBe(true)
    expect(memOnly.hasLiveCpu).toBe(false)
    expect(memOnly.hasLiveMem).toBe(true)
    expect(memOnly.cpuLabel).toBeNull()
    expect(memOnly.memLabel).toBe('128 MiB')
  })

  it('includes native sidecar init containers in readiness counts but not one-shot init containers', () => {
    const sidecarPod = {
      metadata: { name: 'mesh-app', namespace: 'default' },
      spec: {
        initContainers: [
          { name: 'db-migrate', image: 'migrate:1' },
          { name: 'envoy', image: 'envoy:1', restartPolicy: 'Always' },
        ],
        containers: [{ name: 'app', image: 'app:1' }],
      },
      status: {
        phase: 'Running',
        initContainerStatuses: [
          { name: 'db-migrate', ready: false, restartCount: 0, state: { terminated: { exitCode: 0 } } },
          { name: 'envoy', ready: false, restartCount: 1 },
        ],
        containerStatuses: [{ name: 'app', ready: true, restartCount: 0 }],
      },
    }
    const summary = getPodRestartSummary(sidecarPod)
    expect(summary.readyCount).toBe(1)
    expect(summary.totalCount).toBe(2)
    expect(summary.totalRestarts).toBe(1)
  })
})

describe('PodRenderer in-place resize display', () => {
  it('shows Pod-scope resize conditions and container desired vs applied resources without spec.resources', () => {
    const resizingPod = {
      metadata: { name: 'api-0', namespace: 'default' },
      spec: {
        containers: [{
          name: 'api',
          image: 'example/api:latest',
          resources: { requests: { cpu: '2', memory: '4Gi' }, limits: { memory: '4Gi' } },
        }],
      },
      status: {
        phase: 'Running',
        conditions: [
          { type: 'Ready', status: 'True' },
          { type: 'PodResizePending', status: 'True', reason: 'Infeasible', message: 'Node lacks memory headroom' },
          { type: 'PodResizeInProgress', status: 'True', reason: 'Error', message: 'memory limit below current usage' },
        ],
        containerStatuses: [{
          name: 'api',
          ready: true,
          restartCount: 0,
          state: { running: {} },
          resources: { requests: { cpu: '1', memory: '2Gi' }, limits: { memory: '2Gi' } },
        }],
      },
    }
    const html = renderToString(<PodRenderer data={resizingPod} onCopy={() => undefined} copied={null} />)
    expect(html).toContain('In-place resize')
    expect(html).toContain('Resize infeasible')
    expect(html).toContain('Resize error')
    expect(html).toContain('Node lacks memory headroom')
    expect(html).toContain('memory limit below current usage')
    expect(html).toContain('Desired Req')
    expect(html).toContain('Applied Req')
    expect(html).not.toContain('Pod (aggregate)')
  })

  it('does not show Desired vs Applied mismatch on a healthy Pod whose status.resources includes runtime overhead', () => {
    const healthyPodWithOverhead = {
      metadata: { name: 'sandbox-0', namespace: 'default', generation: 1 },
      spec: {
        resources: { requests: { cpu: '2', memory: '4Gi' }, limits: { memory: '4Gi' } },
        containers: [{
          name: 'api',
          image: 'example/api:latest',
          resources: { requests: { cpu: '1', memory: '2Gi' }, limits: { memory: '2Gi' } },
        }],
      },
      status: {
        phase: 'Running',
        conditions: [{ type: 'Ready', status: 'True' }],
        // Runtime overhead added to Pod.status.resources on a healthy Pod with no active resize.
        resources: { requests: { cpu: '2250m', memory: '4256Mi' }, limits: { memory: '4256Mi' } },
        containerStatuses: [{
          name: 'api',
          ready: true,
          restartCount: 0,
          state: { running: {} },
          resources: { requests: { cpu: '1', memory: '2Gi' }, limits: { memory: '2Gi' } },
        }],
      },
    }
    const html = renderToString(<PodRenderer data={healthyPodWithOverhead} onCopy={() => undefined} copied={null} />)
    expect(html).toContain('Pod (aggregate)')
    expect(html).toContain('Requests')
    expect(html).not.toContain('Desired requests')
    expect(html).not.toContain('Applied requests')
    expect(html).not.toContain('In-place resize')
  })
})

describe('PodSchedulingSection tolerations', () => {
  const renderTolerations = (tolerations: any[]) =>
    renderToString(<PodSchedulingSection data={{ metadata: { namespace: 'default' }, spec: { tolerations } }} />)

  it('shows the value of a toleration whose operator is left out, which means Equal', () => {
    const html = renderTolerations([{ key: 'dedicated', value: 'gpu', effect: 'NoSchedule' }])
    expect(html).toContain('dedicated=gpu:NoSchedule')
  })

  it('shows the comparison of an Lt or Gt toleration', () => {
    const html = renderTolerations([
      { key: 'gpu-count', operator: 'Gt', value: '3', effect: 'NoSchedule' },
      { key: 'disk-gb', operator: 'Lt', value: '500' },
    ])
    expect(html).toContain('gpu-count&gt;3:NoSchedule')
    expect(html).toContain('disk-gb&lt;500')
  })

  it('keeps Equal, Exists and keyless tolerations as before', () => {
    const html = renderTolerations([
      { key: 'team', operator: 'Equal', value: 'ml', effect: 'NoSchedule' },
      { key: 'node.kubernetes.io/not-ready', operator: 'Exists', effect: 'NoExecute', tolerationSeconds: 300 },
      { operator: 'Exists', effect: 'NoSchedule' },
      { operator: 'Exists' },
    ])
    expect(html).toContain('team=ml:NoSchedule')
    expect(html).toContain('node.kubernetes.io/not-ready:NoExecute')
    expect(html).toContain('*:NoSchedule')
    expect(html).toContain('>*<')
  })
})
