import { describe, expect, it } from 'vitest'
import { executionDefinitionDiffers, executionDefinitionFingerprint, executionDefinitionSummary } from './execution-definition'

describe('executionDefinitionSummary', () => {
  it('explains a Kubernetes Job pod template and effective defaults', () => {
    const summary = executionDefinitionSummary('CronJob', {
      spec: {
        jobTemplate: {
          spec: {
            completions: 2,
            template: {
              spec: {
                containers: [{
                  name: 'backup',
                  image: 'example/backup:v2',
                  command: ['/bin/backup'],
                  args: ['--full'],
                  envFrom: [{ configMapRef: { name: 'backup-config' } }],
                  resources: { requests: { cpu: '100m', memory: '256Mi' }, limits: { cpu: '1', memory: '1Gi' } },
                }],
                restartPolicy: 'OnFailure',
                imagePullSecrets: [{ name: 'registry-credentials' }],
                volumes: [{ name: 'projected', projected: { sources: [{ secret: { name: 'projected-secret' } }, { configMap: { name: 'projected-config' } }] } }],
              },
            },
          },
        },
      },
    })

    expect(summary).toMatchObject({
      shape: 'Pod · 1 container',
      serviceAccount: 'default',
      retry: 'Backoff limit 6 · restart OnFailure',
      parallelism: '1 parallel · 2 completions · NonIndexed',
      configMaps: ['backup-config', 'projected-config'],
      secrets: ['projected-secret', 'registry-credentials'],
      imagePullSecrets: ['registry-credentials'],
      externalTemplates: [],
      units: [{
        name: 'backup',
        type: 'Container',
        image: 'example/backup:v2',
        command: '/bin/backup --full',
        requests: 'CPU 0.10 cores · memory 256 MiB',
        limits: 'CPU 1 core · memory 1.00 GiB',
      }],
    })
  })

  describe.each(['Job', 'CronJob', 'ScaledJob'])('%s retention', (kind) => {
    function resource(jobSpec: Record<string, unknown>) {
      if (kind === 'CronJob') return { spec: { jobTemplate: { spec: jobSpec } } }
      if (kind === 'ScaledJob') return { spec: { jobTargetRef: jobSpec } }
      return { spec: jobSpec }
    }

    it.each([0, 300])('keeps a configured TTL of %i seconds separate from the execution deadline', (ttl) => {
      expect(executionDefinitionSummary(kind, resource({
        ttlSecondsAfterFinished: ttl,
        activeDeadlineSeconds: 60,
      }))).toMatchObject({ ttlAfterFinished: `${ttl}s`, deadline: '60s' })
    })

    it('does not invent a TTL when cleanup retention is unconfigured', () => {
      expect(executionDefinitionSummary(kind, resource({}))).not.toHaveProperty('ttlAfterFinished')
    })
  })

  it('explains Argo DAG shape, executable templates, policy, and dependencies', () => {
    const summary = executionDefinitionSummary('WorkflowTemplate', {
      spec: {
        entrypoint: 'main',
        serviceAccountName: 'migrator',
        parallelism: 3,
        activeDeadlineSeconds: 600,
        imagePullSecrets: [{ name: 'workflow-registry' }],
        templates: [
          { name: 'main', dag: { tasks: [{ name: 'prepare' }, { name: 'publish' }] } },
          {
            name: 'worker',
            imagePullSecrets: [{ name: 'template-registry' }],
            retryStrategy: { limit: 2, retryPolicy: 'OnError', backoff: { duration: '5s' } },
            container: {
              image: 'example/worker:v3',
              command: ['worker'],
              env: [{ name: 'TOKEN', valueFrom: { secretKeyRef: { name: 'worker-secret', key: 'token' } } }],
            },
          },
        ],
      },
    })

    expect(summary).toMatchObject({
      shape: 'DAG · main · 2 tasks',
      serviceAccount: 'migrator',
      retry: 'worker: 2 retries · OnError · 5s backoff',
      deadline: '600s',
      parallelism: '3 maximum',
      secrets: ['template-registry', 'worker-secret', 'workflow-registry'],
      imagePullSecrets: ['template-registry', 'workflow-registry'],
      units: [{ name: 'worker', type: 'Container', image: 'example/worker:v3', command: 'worker' }],
    })
  })

  it('uses the stored WorkflowTemplate snapshot for a retained Workflow run', () => {
    const run = {
      spec: { workflowTemplateRef: { name: 'current-definition' } },
      status: {
        storedWorkflowTemplateSpec: {
          entrypoint: 'main',
          templates: [{ name: 'main', container: { image: 'example/job:old', command: ['old-command'] } }],
        },
      },
    }
    const current = executionDefinitionSummary('WorkflowTemplate', {
      spec: { entrypoint: 'main', templates: [{ name: 'main', container: { image: 'example/job:new', command: ['new-command'] } }] },
    })
    const stored = executionDefinitionSummary('Workflow', run)

    expect(stored?.units[0]).toMatchObject({ image: 'example/job:old', command: 'old-command' })
    expect(executionDefinitionFingerprint(stored)).not.toBe(executionDefinitionFingerprint(current))
  })

  it('does not report drift for an equivalent stored template snapshot', () => {
    const current = executionDefinitionSummary('WorkflowTemplate', {
      spec: { entrypoint: 'main', templates: [{ name: 'main', container: { name: 'job', image: 'example/job:v1', resources: { limits: { cpu: '1000m' } } } }] },
    })
    const stored = executionDefinitionSummary('Workflow', {
      status: {
        storedWorkflowTemplateSpec: {
          entrypoint: 'main',
          workflowTemplateRef: { name: 'definition' },
          templates: [{ name: 'main', container: { name: 'job', image: 'example/job:v1', resources: { limits: { cpu: '1' } } } }],
        },
      },
    })

    expect(executionDefinitionFingerprint(stored)).toBe(executionDefinitionFingerprint(current))
  })

  it('only reports drift when both definitions are comparable', () => {
    const captured = executionDefinitionSummary('Job', {
      spec: { template: { spec: { containers: [{ name: 'worker', image: 'example/worker:v1' }] } } },
    })
    const changed = executionDefinitionSummary('Job', {
      spec: { template: { spec: { containers: [{ name: 'worker', image: 'example/worker:v2' }] } } },
    })

    expect(executionDefinitionDiffers(null, captured)).toBe(false)
    expect(executionDefinitionDiffers(captured, null)).toBe(false)
    expect(executionDefinitionDiffers(captured, captured)).toBe(false)
    expect(executionDefinitionDiffers(captured, changed)).toBe(true)
  })

  it('matches a per-index CronJob template to the run the API server defaulted', () => {
    const template = { spec: { restartPolicy: 'Never', containers: [{ name: 'worker', image: 'example/worker:v1' }] } }
    const spec = {
      completions: 3,
      completionMode: 'Indexed',
      backoffLimitPerIndex: 1,
      maxFailedIndexes: 2,
      podFailurePolicy: { rules: [{ action: 'FailJob', onExitCodes: { operator: 'In', values: [42] } }] },
      template,
    }
    const current = executionDefinitionSummary('CronJob', { spec: { jobTemplate: { spec } } })
    const run = executionDefinitionSummary('Job', { spec: { ...spec, parallelism: 1, backoffLimit: 2147483647, podReplacementPolicy: 'Failed' } })

    expect(executionDefinitionDiffers(current, run)).toBe(false)
    expect(run).toMatchObject({
      retry: 'Backoff limit 1 per index, stops early above 2 failed indexes · restart Never',
      podFailureRules: ['Exit code 42 → fail the whole Job'],
    })
    expect(executionDefinitionDiffers(current, executionDefinitionSummary('Job', { spec: { ...spec, backoffLimitPerIndex: 2, backoffLimit: 2147483647 } }))).toBe(true)
  })

  it('matches a per-index ScaledJob without a restart policy to the run KEDA created', () => {
    const current = executionDefinitionSummary('ScaledJob', { spec: { jobTargetRef: { backoffLimitPerIndex: 1 } } })
    const run = executionDefinitionSummary('Job', { spec: { backoffLimitPerIndex: 1, backoffLimit: 2147483647, template: { spec: { restartPolicy: 'OnFailure' } } } })
    expect(executionDefinitionDiffers(current, run)).toBe(false)
  })

  it('says when Kubernetes would reject the failure rules a ScaledJob declares', () => {
    const podFailurePolicy = { rules: [{ action: 'FailJob', onExitCodes: { operator: 'In', values: [42] } }] }
    const definition = (jobSpec: object, restartPolicy?: string) => executionDefinitionSummary('ScaledJob', {
      spec: { jobTargetRef: { ...jobSpec, template: { spec: { restartPolicy } } } },
    })
    expect(definition({ podFailurePolicy }, 'Never')?.podFailureNote).toContain('the first matching rule applies')
    const rejected = definition({ podFailurePolicy })
    expect(rejected?.podFailureRules).toEqual(['Exit code 42 → fail the whole Job'])
    expect(rejected?.podFailureNote).toBe('Kubernetes rejects these unless the restart policy is Never.')
    const olderRun = executionDefinitionSummary('Job', { spec: { backoffLimit: 6, template: { spec: { restartPolicy: 'OnFailure' } } } })
    expect(executionDefinitionDiffers(definition({}), olderRun)).toBe(false)
    expect(executionDefinitionDiffers(rejected, olderRun)).toBe(true)
  })

  it('reads a ScaledJob embedded Job target', () => {
    const summary = executionDefinitionSummary('ScaledJob', {
      spec: {
        jobTargetRef: {
          backoffLimit: 2,
          activeDeadlineSeconds: 90,
          template: { spec: { serviceAccountName: 'worker', containers: [{ name: 'worker', image: 'example/worker:v4' }] } },
        },
      },
    })

    expect(summary).toMatchObject({
      shape: 'Pod · 1 container',
      serviceAccount: 'worker',
      retry: 'Backoff limit 2 · restart OnFailure',
      deadline: '90s',
      units: [{ image: 'example/worker:v4' }],
    })
  })

  it('summarizes init and multiple application containers', () => {
    const summary = executionDefinitionSummary('Job', {
      spec: {
        template: {
          spec: {
            initContainers: [{ name: 'prepare', image: 'example/prepare:v1' }],
            containers: [{ name: 'worker', image: 'example/worker:v1' }, { name: 'sidecar', image: 'example/sidecar:v1' }],
          },
        },
      },
    })

    expect(summary).toMatchObject({
      shape: 'Pod · 2 containers · 1 init',
      units: [
        { name: 'prepare', type: 'Init container' },
        { name: 'worker', type: 'Container' },
        { name: 'sidecar', type: 'Container' },
      ],
    })
  })

  it('summarizes an inline CronWorkflow steps entrypoint', () => {
    const summary = executionDefinitionSummary('CronWorkflow', {
      spec: {
        workflowSpec: {
          entrypoint: 'main',
          templates: [
            { name: 'main', steps: [[{ name: 'first', template: 'run' }, { name: 'second', template: 'run' }], [{ name: 'third', template: 'run' }]] },
            { name: 'run', script: { image: 'example/script:v1', command: ['sh'], source: 'echo done' } },
          ],
        },
      },
    })

    expect(summary).toMatchObject({
      shape: 'Steps · main · 3 steps in 2 groups',
      units: [{ name: 'run', type: 'Script', image: 'example/script:v1', command: 'sh' }],
    })
  })

  it('summarizes a container set entrypoint', () => {
    const summary = executionDefinitionSummary('WorkflowTemplate', {
      spec: {
        entrypoint: 'main',
        templates: [{
          name: 'main',
          containerSet: {
            containers: [
              { name: 'first', image: 'example/first:v1' },
              { name: 'second', image: 'example/second:v1', command: ['second'] },
            ],
          },
        }],
      },
    })

    expect(summary).toMatchObject({
      shape: 'Container set · main · 2 containers',
      units: [
        { name: 'first', type: 'Container', image: 'example/first:v1' },
        { name: 'second', type: 'Container', image: 'example/second:v1', command: 'second' },
      ],
    })
  })
})
