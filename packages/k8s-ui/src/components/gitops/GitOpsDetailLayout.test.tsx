import { describe, expect, it } from 'vitest'
import { renderToString } from 'react-dom/server'
import { GitOpsDetailTabBar } from './GitOpsDetailHeader'
import { GitOpsDetailLayout, type GitOpsDetailLayoutProps } from './GitOpsDetailLayout'

const noop = () => {}

const shell: Omit<GitOpsDetailLayoutProps, 'identity' | 'isArgoApp'> = {
  status: null,
  terminating: false,
  terminatingChipTooltip: '',
  terminatingActionTooltip: '',
  insight: null,
  insightLoading: false,
  isFlux: false,
  isFluxWorkload: false,
  activeTab: 'topology',
  onTabChange: noop,
  fullscreen: false,
  onToggleFullscreen: noop,
  renderTabBody: () => null,
  onNavigateRoot: noop,
}

describe('GitOpsDetailLayout', () => {
  it.each([false, true])('shows tree limits without insights, including fullscreen=%s', (fullscreen) => {
    const warning = 'Some generated resources could not be checked; the resource tree may be incomplete.'
    const html = renderToString(
      <GitOpsDetailLayout
        {...shell}
        identity={{ kind: 'applications', group: 'argoproj.io', namespace: 'shop', name: 'wordpress', kindLabel: 'Application' }}
        isArgoApp
        fullscreen={fullscreen}
        warnings={[warning, warning]}
      />,
    )
    expect(html).toContain('Limited resource view')
    expect(html.split(warning)).toHaveLength(2)
  })

  it('shows the tool chip, facts and Argo operations for an Argo CD Application', () => {
    const html = renderToString(
      <GitOpsDetailLayout
        {...shell}
        identity={{ kind: 'applications', group: 'argoproj.io', namespace: 'shop', name: 'wordpress', toolLabel: 'ArgoCD', kindLabel: 'Application' }}
        detail={{ project: 'default', destination: 'in-cluster' }}
        isArgoApp
        argo={{
          onSyncRequested: noop, onRefresh: noop, onTerminate: noop, onSuspend: noop, onResume: noop,
          syncing: false, refreshing: false, refreshingKind: 'normal', terminating: false, suspending: false, resuming: false,
          isRunning: false, autoSyncEnabled: false,
        }}
      />,
    )
    expect(html).toContain('ArgoCD')
    expect(html).toContain('Project')
    expect(html).toContain('Sync…')
    expect(html).not.toContain('Limited resource view')
  })

  it.each([false, true])('keeps the Argo CD parent crumb, status and fleet destination in order when terminating=%s', (terminating) => {
    const html = renderToString(
      <GitOpsDetailLayout
        {...shell}
        identity={{ kind: 'applications', group: 'argoproj.io', namespace: 'shop', name: 'wordpress', toolLabel: 'ArgoCD', kindLabel: 'Application' }}
        parent={{ kind: 'applications', group: 'argoproj.io', namespace: 'argocd', name: 'bootstrap' }}
        onNavigateParent={noop}
        status={{ sync: 'Synced', health: 'Healthy', suspended: false }}
        isArgoApp
        isFleetContext
        destinationCluster={{ id: 'production', name: 'Production' }}
        terminating={terminating}
        terminatingChipTooltip="Deletion requested"
      />,
    ).replace(/<!-- -->/g, '')

    expect(html).toMatch(/<button[^>]*title="Open parent: argocd\/bootstrap"[^>]*>argocd\/bootstrap<\/button>/)
    const status = terminating ? ['Terminating'] : ['Synced', 'Healthy']
    const texts = ['argocd/bootstrap</button>', 'shop/wordpress</h1>', ...status, 'ArgoCD · Application', 'Deployed to: Production']
    let previous = -1
    for (const text of texts) {
      const position = html.indexOf(text, previous + 1)
      expect(position).toBeGreaterThan(previous)
      previous = position
    }
    if (terminating) {
      expect(html).not.toContain('Synced')
      expect(html).not.toContain('Healthy')
    }
  })

  it('calls out resources needing attention without treating unknown health as healthy', () => {
    const html = renderToString(
      <GitOpsDetailLayout
        {...shell}
        identity={{ kind: 'applications', group: 'argoproj.io', namespace: 'shop', name: 'wordpress', kindLabel: 'Application' }}
        isArgoApp
        insight={{
          summary: { tool: 'argocd', kind: 'Application', namespace: 'shop', name: 'wordpress' },
          changes: [
            { category: 'Synced', health: 'Unknown', hasDesired: true, hasLive: true, partial: false, ref: { kind: 'ConfigMap', name: 'values' } },
            { category: 'Degraded', health: 'Degraded', hasDesired: true, hasLive: true, partial: false, ref: { kind: 'Deployment', name: 'web' } },
          ],
        }}
      />,
    )
    expect(html.replace(/<!-- -->/g, '')).toContain('Resources: 1 degraded')
    expect(html).not.toContain('1 healthy')
  })

  // A root that is not a GitOps resource gets one state: its name and why
  // there is no GitOps view, with no tool label, facts or operations.
  it('shows only the refusal for a root that is not a GitOps resource', () => {
    const message = 'Application.app.k8s.io shop/wordpress is not a supported Argo CD or Flux resource, so it has no GitOps view'
    const html = renderToString(
      <GitOpsDetailLayout
        {...shell}
        identity={{ kind: 'applications', group: 'app.k8s.io', namespace: 'shop', name: 'wordpress', kindLabel: 'Application' }}
        isArgoApp={false}
        resourceError={new Error(message)}
      />,
    )
    expect(html).toContain('wordpress')
    expect(html).toContain(message)
    expect(html).not.toContain('ArgoCD')
    expect(html).not.toContain('FluxCD')
    expect(html).not.toContain('Project')
    expect(html).not.toContain('Sync…')
    expect(html).not.toContain('Reconcile')
  })

  it('shows the Outside Flux tab and count only when the host passes them', () => {
    const flux = (outsideChanges?: { count?: number; attention?: number; lowerBound?: boolean }) => renderToString(
      <GitOpsDetailLayout
        {...shell}
        identity={{ kind: 'helmreleases', group: 'helm.toolkit.fluxcd.io', namespace: 'prod', name: 'api', kindLabel: 'HelmRelease', toolLabel: 'FluxCD' }}
        isArgoApp={false}
        isFlux
        isFluxWorkload
        outsideChanges={outsideChanges}
      />,
    ).replace(/<!-- -->/g, '')
    expect(flux()).not.toContain('Outside Flux')
    const two = flux({ count: 3, attention: 2 })
    expect(two).toContain('Outside Flux (3)')
    expect(two).toContain('2 objects changed outside Flux')
    const partial = flux({ count: 3, attention: 2, lowerBound: true })
    expect(partial).toContain('Outside Flux (≥3)')
    expect(partial).toContain('≥2 objects changed outside Flux')
    expect(flux({ count: 2, attention: 0 })).not.toContain('changed outside Flux')
    const none = flux({ count: 0 })
    expect(none).toContain('Outside Flux (0)')
    expect(none).not.toContain('changed outside Flux')
    expect(flux({})).toContain('>Outside Flux<')
    expect(flux({ count: 1, attention: 1 })).toContain('1 object changed outside Flux')
  })

  it('renders GitOpsDetailTabBar as an underlined tablist matching DetailShell tabs', () => {
    const html = renderToString(
      <GitOpsDetailTabBar
        ariaLabel="Detail view"
        tabs={[
          { id: 'clusters', label: 'Clusters', count: 3 },
          { id: 'yaml', label: 'YAML' },
        ]}
        activeTab="clusters"
        onTabChange={noop}
        center={<span>Summary</span>}
        right={<button type="button">Explain</button>}
      />,
    )
    expect(html).toContain('aria-selected="false"')
    expect(html).not.toContain('aria-pressed')
    expect(html).not.toContain('<nav')
    expect(html).toContain('focus-visible:ring-accent')
  })

  it('renders the Topology, Resources and Activity tabs as an underlined tablist', () => {
    const html = renderToString(
      <GitOpsDetailLayout
        {...shell}
        identity={{ kind: 'applications', group: 'argoproj.io', namespace: 'shop', name: 'wordpress', kindLabel: 'Application' }}
        isArgoApp
        activeTab="changes"
      />,
    )
    expect(html).toContain('role="tablist"')
    expect(html.match(/role="tab"/g)).toHaveLength(3)
    expect(html.match(/aria-selected="true"/g)).toHaveLength(1)
    expect(html).toContain('border-b-2')
    expect(html).not.toContain('bg-skyhook-500 text-white')
    expect(html).not.toContain('Fullscreen')
    // Nothing to put after the tabs, so no empty trailing group to wrap.
    expect(html).not.toContain('justify-end gap-2 pl-2')
  })
})
