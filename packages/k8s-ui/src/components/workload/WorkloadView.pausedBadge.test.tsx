// @vitest-environment jsdom
import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it, vi } from 'vitest'
import { WorkloadView } from './WorkloadView'

vi.mock('../shared/ResourceRendererDispatch', async (original) => ({
  ...await original<typeof import('../shared/ResourceRendererDispatch')>(),
  ResourceRendererDispatch: () => <div />,
}))

const settled = { observedGeneration: 2, replicas: 1, updatedReplicas: 1, readyReplicas: 1, availableReplicas: 1 }
const held = { ...settled, updatedReplicas: 0 }

const deployment = (spec: Record<string, unknown>, status: Record<string, unknown> = settled, apiVersion = 'apps/v1') => ({
  apiVersion,
  kind: 'Deployment',
  metadata: { name: 'web', namespace: 'prod', generation: 2 },
  spec: { replicas: 1, ...spec },
  status,
})

function header(resource: ReturnType<typeof deployment>, expanded: boolean) {
  return renderToStaticMarkup(
    <WorkloadView kind="deployments" namespace="prod" name="web" group="apps" resource={resource} onBack={() => {}} activeTab="overview" expanded={expanded} />,
  )
}

const pausedBadge = />\s*(<svg[^>]*>.*?<\/svg>)?\s*Paused\s*</
const statusChip = /class="badge(?: whitespace-nowrap)? status-[a-z]+"[^>]*>Rollout paused</

it('withholds the rollout notice when the host still supplies the previous Deployment', () => {
  const resource = deployment({ paused: true }, held)
  const render = (name: string) => renderToStaticMarkup(
    <WorkloadView kind="deployments" group="apps" namespace="prod" name={name} resource={resource}
      onBack={() => {}} activeTab="details" extraTabs={[{ id: 'details', label: 'Details', render: () => 'Host panel' }]} />,
  )
  expect(render('web')).toContain('Paused at 0/1 updated')
  const next = render('worker')
  expect(next).toContain('Host panel')
  expect(next).not.toContain('Paused at 0/1 updated')
})

describe.each([['full view', true], ['drawer', false]])('Paused badge in the %s', (_, expanded) => {
  it('is the paused signal when nothing is pending', () => {
    const html = header(deployment({ paused: true }), expanded)

    expect(html).toMatch(pausedBadge)
    expect(html).not.toMatch(statusChip)
  })

  it('gives way to the status chip while a rollout is held', () => {
    const html = header(deployment({ paused: true }, held), expanded)

    expect(html).toMatch(statusChip)
    expect(html).not.toMatch(pausedBadge)
  })

  it('stays while the status chip says something else', () => {
    const html = header(deployment({ paused: true }, { ...held, observedGeneration: 1 }), expanded)

    expect(html).toMatch(/>Applying change</)
    expect(html).toMatch(pausedBadge)
  })

  it('stays away from an unpaused Deployment and a same-named CRD', () => {
    expect(header(deployment({ paused: false }), expanded)).not.toMatch(pausedBadge)
    expect(header(deployment({}), expanded)).not.toMatch(pausedBadge)
    expect(header(deployment({ paused: true }, settled, 'vendor.io/v1'), expanded)).not.toMatch(pausedBadge)
  })
})

describe('Sveltos dry-run header and drawer GitOps link placement', () => {
  const dryRunProfile = {
    apiVersion: 'config.projectsveltos.io/v1beta1',
    kind: 'ClusterProfile',
    metadata: { name: 'guardrails-next' },
    spec: { syncMode: 'DryRun' },
  }

  it.each([['drawer', false], ['full view', true]])('keeps Dry run as the single primary status badge for a thin DryRun ClusterProfile in %s', (_, expanded) => {
    const cleanDryRunHtml = renderToStaticMarkup(
      <WorkloadView
        kind="clusterprofiles"
        group="config.projectsveltos.io"
        namespace=""
        name="guardrails-next"
        resource={dryRunProfile}
        sveltos={{
          profile: {
            kind: 'ClusterProfile' as const, namespace: '', name: 'platform', uid: 'uid-platform',
            matchingCount: 2,
            syncMode: 'DryRun',
            paused: false,
            pauseAnnotationPresent: false,
            pauseState: 'active',
            specSummary: {},
            detailTarget: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', name: 'guardrails-next' },
            detailLabel: 'Open dry-run plan',
          },
        }}
        onBack={() => {}}
        activeTab="overview"
        expanded={expanded}
      />,
    )
    expect(cleanDryRunHtml.match(/>Dry run</g)).toHaveLength(1)
  })

  it.each([
    [
      'Sveltos ClusterProfile',
      'clusterprofiles',
      'config.projectsveltos.io',
      '',
      'guardrails-next',
      dryRunProfile,
      {
        profile: {
          kind: 'ClusterProfile' as const, namespace: '', name: 'platform', uid: 'uid-platform',
          matchingCount: 2,
          syncMode: 'DryRun',
          paused: false,
          pauseAnnotationPresent: false,
          pauseState: 'active' as const,
          specSummary: {},
          detailTarget: { group: 'config.projectsveltos.io', kind: 'ClusterProfile', name: 'guardrails-next' },
          detailLabel: 'Open dry-run plan',
        },
      },
      'Open dry-run plan',
    ],
    ['Argo CD Application', 'applications', 'argoproj.io', 'argocd', 'guestbook', { apiVersion: 'argoproj.io/v1alpha1', kind: 'Application', metadata: { name: 'guestbook', namespace: 'argocd' } }, undefined, 'Open in GitOps'],
    ['Flux Kustomization', 'kustomizations', 'kustomize.toolkit.fluxcd.io', 'flux-system', 'apps', { apiVersion: 'kustomize.toolkit.fluxcd.io/v1', kind: 'Kustomization', metadata: { name: 'apps', namespace: 'flux-system' } }, undefined, 'Open in GitOps'],
  ])('puts the %s GitOps link on the actions row in the drawer (left of YAML)', (_, kind, group, namespace, name, resource, sveltos, expectedLabel) => {
    const html = renderToStaticMarkup(
      <WorkloadView
        kind={kind}
        group={group}
        namespace={namespace}
        name={name}
        resource={resource}
        sveltos={sveltos}
        onBack={() => {}}
        onNavigateGitOpsPath={() => {}}
        activeTab="overview"
        expanded={false}
      />,
    )
    const doc = new DOMParser().parseFromString(html, 'text/html')
    const objectGroup = doc.querySelector('[data-action-group="object"]')
    const utilityGroup = doc.querySelector('[data-action-group="utility"]')
    expect(objectGroup?.textContent).toContain(expectedLabel)
    expect(utilityGroup?.textContent).toContain('YAML')
    // Both groups live in the same actions bar container.
    expect(objectGroup?.parentElement).toBe(utilityGroup?.parentElement)
  })
})
