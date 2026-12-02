// @vitest-environment jsdom
import { act } from 'react'
import { createRoot } from 'react-dom/client'
import { renderToStaticMarkup } from 'react-dom/server'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { WorkloadImageSource, WorkloadSourceResponse, WorkloadSourceState } from '../../types/workload-source'
import { WorkloadSourceSection, originLabel } from './WorkloadSourceSection'
import { RegistryAccessModeContext } from '../code/RegistryAccessContext'
import { WorkloadView } from './WorkloadView'
import { WorkloadRenderer } from '../resources/renderers/WorkloadRenderer'
import { Section } from '../ui/drawer-components'

;(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true

function makeResponse(overrides: Partial<WorkloadSourceResponse> = {}): WorkloadSourceResponse {
  return {
    workload: { group: 'apps', kind: 'Deployment', namespace: 'shop', name: 'web' },
    observedAt: '2026-11-29T00:00:00Z',
    images: [],
    deploymentUnknown: { reason: 'no_manager' },
    ...overrides,
  }
}

function makeImage(overrides: Partial<WorkloadImageSource> = {}): WorkloadImageSource {
  return {
    container: 'web',
    kind: 'container',
    image: 'ghcr.io/skyhook-io/web:v1',
    digest: 'ghcr.io/skyhook-io/web@sha256:1111111111111111111111111111111111111111111111111111111111111111',
    pods: 2,
    source: {},
    provenance: 'read',
    ...overrides,
  }
}

describe('WorkloadSourceSection', () => {
  let host: HTMLDivElement
  let root: ReturnType<typeof createRoot>

  beforeEach(() => {
    host = document.createElement('div')
    document.body.appendChild(host)
    root = createRoot(host)
  })

  afterEach(() => {
    act(() => root.unmount())
    host.remove()
  })

  it('renders nothing when state prop is omitted', () => {
    expect(renderToStaticMarkup(<WorkloadSourceSection />)).toBe('')
  })

  it('renders a theme-tokenized loading skeleton', () => {
    const html = renderToStaticMarkup(<WorkloadSourceSection state={{ status: 'loading' }} />)
    expect(html).toContain('aria-busy="true"')
    expect(html).toContain('bg-theme-elevated')
  })

  it('renders an error line with Retry button when onRetry is provided', () => {
    const onRetry = vi.fn()
    act(() => {
      root.render(
        <WorkloadSourceSection state={{ status: 'error', message: 'Forbidden', onRetry }} />,
      )
    })
    expect(host.textContent).toContain('Forbidden')
    const retry = [...host.querySelectorAll('button')].find((b) => b.textContent === 'Retry')
    expect(retry).toBeDefined()
    act(() => retry!.click())
    expect(onRetry).toHaveBeenCalledTimes(1)
  })

  it('renders a newer-Radar note when unsupported', () => {
    const html = renderToStaticMarkup(
      <WorkloadSourceSection
        state={{
          status: 'unsupported',
          upgrade: { feature: 'Workload source', currentVersion: 'v1.20.0' },
        }}
      />,
    )
    expect(html).toContain('Workload source')
    expect(html).toContain('newer Radar')
    expect(html).toContain('v1.20')
  })

  it('renders provenance row with GitHub repo and commit links', () => {
    const sha = 'a1b2c3d4e5f60718293a4b5c6d7e8f9012345678'
    const data = makeResponse({
      images: [
        makeImage({
          source: {
            repository: { value: 'https://github.com/skyhook-io/radar', from: 'provenance' },
            revision: { value: sha, from: 'provenance' },
          },
        }),
      ],
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data }} />)
    })

    const links = [...host.querySelectorAll('a')]
    expect(links.map((a) => a.getAttribute('href'))).toEqual([
      'https://github.com/skyhook-io/radar',
      `https://github.com/skyhook-io/radar/commit/${sha}`,
    ])
    expect(host.textContent).toContain('skyhook-io/radar')
    expect(host.textContent).toContain('a1b2c3d')
    expect(host.textContent).toContain('· from build provenance')
  })

  it('renders repo + commit unknown when only a repository label exists', () => {
    const data = makeResponse({
      images: [
        makeImage({
          source: {
            repository: { value: 'https://github.com/skyhook-io/radar', from: 'oci-label' },
          },
        }),
      ],
    })
    const html = renderToStaticMarkup(<WorkloadSourceSection state={{ status: 'ready', data }} />)
    expect(html).toContain('skyhook-io/radar')
    expect(html).toContain('commit unknown')
    expect(html).toContain('· from the image&#x27;s labels')
  })

  it('renders plain-word origins for label-schema, DD_GIT_* env, and unverified image-tag candidates', () => {
    const data = makeResponse({
      images: [
        makeImage({
          container: 'legacy',
          digest: 'sha256:aaa',
          source: {
            repository: { value: 'https://github.com/acme/legacy', from: 'label-schema' },
            revision: { value: 'deadbeef1234', from: 'label-schema' },
          },
        }),
        makeImage({
          container: 'worker',
          digest: 'sha256:bbb',
          source: {
            repository: { value: 'https://github.com/acme/worker', from: 'pod-env' },
            revision: { value: 'cafebabe5678', from: 'image-env' },
          },
        }),
        makeImage({
          container: 'tagged',
          digest: 'sha256:ccc',
          source: {
            revisionCandidate: { value: 'feedface99', from: 'image-tag' },
          },
        }),
        makeImage({
          container: 'repo-and-tag',
          digest: 'sha256:ddd',
          source: {
            repository: { value: 'https://github.com/acme/repo-and-tag', from: 'oci-label' },
            revisionCandidate: { value: 'abcdef99', from: 'image-tag' },
          },
        }),
      ],
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data }} />)
    })
    expect(host.textContent).toContain("· from the image's label-schema labels")
    expect(host.textContent).toContain("· repo from the Pod's DD_GIT_* variables · commit from the image's DD_GIT_* variables")
    expect(host.textContent).toContain('feedfac')
    expect(host.textContent).toContain('· tag looks like a commit (unverified)')
    expect(host.textContent).toContain("· repo from the image's labels · tag looks like a commit (unverified)")
    // Unverified tag candidate must never be linked as a confirmed commit.
    expect(host.querySelector('a[href*="feedface99"]')).toBeNull()

    expect(originLabel('provenance')).toBe('from build provenance')
    expect(originLabel('oci-label')).toBe("from the image's labels")
    expect(originLabel('label-schema')).toBe("from the image's label-schema labels")
    expect(originLabel('pod-env')).toBe("from the Pod's DD_GIT_* variables")
    expect(originLabel('image-env')).toBe("from the image's DD_GIT_* variables")
    expect(originLabel('image-tag')).toBe('tag looks like a commit (unverified)')
  })

  it('renders suspect warnings visibly for inherited values and dirty checkouts', () => {
    const data = makeResponse({
      images: [
        makeImage({
          container: 'inherited',
          digest: 'sha256:111',
          source: {
            repository: {
              value: 'https://github.com/chainguard-images/images',
              from: 'oci-label',
              suspect: 'may_be_inherited',
            },
            revision: {
              value: '1234567890abcdef',
              from: 'oci-label',
              suspect: 'may_be_inherited',
            },
          },
        }),
        makeImage({
          container: 'dirty',
          digest: 'sha256:222',
          source: {
            repository: { value: 'https://github.com/acme/app', from: 'provenance' },
            revision: {
              value: 'abcdef1234567890',
              from: 'provenance',
              suspect: 'dirty_checkout',
            },
          },
        }),
      ],
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data }} />)
    })
    expect(host.textContent).toContain('This value may come from the base image')
    expect(host.textContent).toContain('Built from a modified checkout')
    // A commit from a modified checkout is not one Radar can vouch for.
    const dirtyRow = host.querySelector('[data-container-kind] ~ [data-container-kind]') ?? host
    const dirtyPill = [...dirtyRow.querySelectorAll('[data-commit-pill]')].find((el) => el.textContent?.startsWith('abcdef1'))
    expect(dirtyPill?.getAttribute('data-commit-pill')).toBe('unverified')
    expect(dirtyPill?.tagName).not.toBe('A')

    const noTs = makeResponse({
      images: [
        makeImage({
          container: 'repro',
          digest: 'sha256:333',
          source: {
            repository: { value: 'https://github.com/acme/app', from: 'oci-label' },
            revision: { value: 'fedcba9876543210', from: 'oci-label', suspect: 'no_build_timestamp' },
          },
        }),
      ],
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data: noTs }} />)
    })
    expect(host.textContent).toContain('fedcba9')
    expect(host.textContent).toContain('no build timestamp')
    const reproPill = [...host.querySelectorAll('[data-commit-pill]')].find((el) => el.textContent?.startsWith('fedcba9'))
    expect(reproPill?.getAttribute('data-commit-pill')).toBe('unverified')
  })

  it('does not render "was <same tag>" on a mutable-tag re-push without a verified commit', () => {
    const data = makeResponse({
      images: [
        makeImage({
          container: 'api',
          image: 'ghcr.io/acme/api:latest',
          digest: 'sha256:' + '2'.repeat(64),
          source: {},
          unknown: { reason: 'no_source_metadata' },
          runningSince: '2026-11-30T10:00:00Z',
          runningSinceFrom: 'recorded',
          previous: {
            image: 'ghcr.io/acme/api:latest',
            digest: 'sha256:' + '1'.repeat(64),
          },
        }),
      ],
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data }} />)
    })
    const sinceLine = host.querySelector('[data-running-since]')?.textContent ?? ''
    expect(sinceLine).not.toContain('was latest')
    expect(sinceLine).toContain('was 111111111111')
  })

  it('names the rule that flagged an inherited commit, and offers the fix for it', () => {
    const inherited = (because?: 'provenance_differs' | 'label_older_than_image' | 'names_base_image') =>
      makeResponse({
        images: [
          makeImage({
            container: 'app',
            source: {
              repository: { value: 'https://github.com/stefanprodan/podinfo', from: 'oci-label', suspect: 'may_be_inherited', suspectBecause: because },
              revision: { value: '6b7aab8' + '0'.repeat(33), from: 'oci-label', suspect: 'may_be_inherited', suspectBecause: because },
            },
          }),
        ],
      })
    const cases = [
      ['label_older_than_image', "Probably the base image's commit, not yours: its label was set more than a day before this image was built"],
      ['provenance_differs', "Probably the base image's commit, not yours: build provenance names a different commit"],
      ['names_base_image', "Probably the base image's commit, not yours: it names the base image's own repository"],
    ] as const
    for (const [because, text] of cases) {
      act(() => {
        root.render(<WorkloadSourceSection state={{ status: 'ready', data: inherited(because) }} />)
      })
      expect(host.textContent).toContain(text)
      expect(host.textContent).not.toContain('This value may come from the base image')
      expect(host.querySelector('[data-commit-pill="suspect"]')).not.toBeNull()
    }
    // The provenance rule names the field it flagged.
    act(() => {
      root.render(
        <WorkloadSourceSection
          state={{
            status: 'ready',
            data: makeResponse({
              images: [makeImage({
                container: 'app',
                source: {
                  repository: { value: 'https://github.com/stefanprodan/podinfo', from: 'oci-label', suspect: 'may_be_inherited', suspectBecause: 'provenance_differs' },
                  revision: { value: 'a'.repeat(40), from: 'provenance' },
                },
              })],
            }),
          }}
        />,
      )
    })
    expect(host.textContent).toContain("Probably the base image's repository, not yours: build provenance names a different repository")
    // An older Radar names no rule: today's sentence stays.
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data: inherited() }} />)
    })
    expect(host.textContent).toContain('This value may come from the base image')

    const toggle = [...host.querySelectorAll('button')].find((b) => b.textContent?.includes('How to record your own commit'))
    expect(toggle).toBeDefined()
    expect([...host.querySelectorAll('button')].some((b) => b.textContent?.includes('How to add commits'))).toBe(false)
    act(() => toggle!.click())
    expect(host.textContent).toContain('on your final build stage (docker/metadata-action does), or keep BuildKit provenance on.')
  })

  it('offers no commit fix for an inherited commit on a sidecar', () => {
    act(() => {
      root.render(
        <WorkloadSourceSection
          state={{
            status: 'ready',
            data: makeResponse({
              images: [
                makeImage({ container: 'app', source: { repository: { value: 'https://github.com/acme/app', from: 'provenance' }, revision: { value: 'a'.repeat(40), from: 'provenance' } } }),
                makeImage({ container: 'proxy', kind: 'sidecar', source: { revision: { value: 'b'.repeat(40), from: 'oci-label', suspect: 'may_be_inherited' } } }),
              ],
            }),
          }}
        />,
      )
    })
    expect([...host.querySelectorAll('button')].some((b) => /How to (record|add)/.test(b.textContent ?? ''))).toBe(false)
  })

  it('refuses cross-origin commit links when either fact is may_be_inherited', () => {
    const appSha = 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa'
    const baseSha = 'bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb'
    const data = makeResponse({
      images: [
        makeImage({
          container: 'pod-env-plus-inherited-rev',
          digest: 'sha256:c1',
          source: {
            repository: { value: 'https://github.com/acme/app', from: 'pod-env' },
            revision: { value: baseSha, from: 'oci-label', suspect: 'may_be_inherited' },
          },
        }),
        makeImage({
          container: 'inherited-repo-plus-prov-rev',
          digest: 'sha256:c2',
          source: {
            repository: {
              value: 'https://github.com/chainguard-images/images',
              from: 'oci-label',
              suspect: 'may_be_inherited',
            },
            revision: { value: appSha, from: 'provenance' },
          },
        }),
      ],
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data }} />)
    })

    const rows = [...host.querySelectorAll<HTMLElement>('[data-container-kind]')]
    expect(rows).toHaveLength(2)

    // Repo link alone is fine; commit link must NOT be constructed across origins.
    expect([...rows[0].querySelectorAll('a')].map((a) => a.getAttribute('href'))).toEqual([
      'https://github.com/acme/app',
    ])
    expect(rows[0].querySelector(`a[href*="${baseSha}"]`)).toBeNull()
    expect(rows[0].textContent).toContain('This value may come from the base image')
    expect(rows[0].textContent).toContain('Commit from a different source than the repository')

    // The inherited repository is muted text, not a link; the provenance
    // commit, with no suspect of its own, is a verified pill without a link.
    expect(rows[1].querySelectorAll('a')).toHaveLength(0)
    expect(rows[1].textContent).toContain('chainguard-images/images')
    expect(rows[1].querySelector(`a[href*="${appSha}"]`)).toBeNull()
    expect(rows[1].querySelector('[data-commit-pill]')?.getAttribute('data-commit-pill')).toBe('verified')
    expect(rows[1].textContent).toContain('This value may come from the base image')
    expect(rows[1].textContent).toContain('Repository from a different source than the commit')
  })

  it('shows a pod-env commit beside an inherited label repository as verified, as the app header does', () => {
    const sha = '3bddd44' + '0'.repeat(33)
    act(() => {
      root.render(
        <WorkloadSourceSection
          state={{
            status: 'ready',
            data: makeResponse({
              images: [makeImage({
                container: 'app',
                source: {
                  repository: { value: 'https://github.com/stefanprodan/podinfo', from: 'oci-label', suspect: 'may_be_inherited' },
                  revision: { value: sha, from: 'pod-env' },
                },
              })],
            }),
          }}
        />,
      )
    })
    const pill = host.querySelector('[data-commit-pill]')
    expect(pill?.getAttribute('data-commit-pill')).toBe('verified')
    expect(pill?.tagName).not.toBe('A')
    expect(host.querySelector('a[href="https://github.com/stefanprodan/podinfo"]')).toBeNull()
    expect(host.textContent).toContain('stefanprodan/podinfo')
    expect(host.textContent).toContain('This value may come from the base image')
  })

  it('says since when each image runs, what ran before, and who set the image', () => {
    const since = new Date(Date.now() - 3 * 3600_000).toISOString()
    const data = makeResponse({
      deployment: { scope: 'manager', manager: { group: 'argoproj.io', kind: 'Application', namespace: 'argocd', name: 'web' }, tool: 'argocd', sources: [] },
      deploymentUnknown: undefined,
      imageSetBy: { web: { manager: 'kubectl-set' }, proxy: { manager: 'my-operator' } },
      images: [
        makeImage({
          container: 'web',
          runningSince: since,
          runningSinceFrom: 'recorded',
          previous: { revision: '8d2a797' + '0'.repeat(33), repository: 'https://github.com/acme/web', digest: 'r@sha256:1' },
          source: { repository: { value: 'https://github.com/acme/web', from: 'provenance' }, revision: { value: '3bddd44' + '0'.repeat(33), from: 'provenance' } },
        }),
        makeImage({ container: 'proxy', kind: 'sidecar', previous: { image: 'ghcr.io/acme/proxy:v41' } }),
      ],
    })
    vi.useFakeTimers()
    try {
      act(() => {
        root.render(<WorkloadSourceSection state={{ status: 'ready', data }} />)
      })
      const lines = [...host.querySelectorAll('[data-running-since]')]
      expect(lines).toHaveLength(2)
      expect(lines[0].textContent).toContain('running since 3h ago')
      expect(lines[0].textContent).toContain('was 8d2a797')
      expect(lines[0].textContent).toContain('image set outside Argo CD (kubectl)')
      expect(lines[1].textContent).toBe('was v41·image set outside Argo CD (my-operator)')
      const sinceEl = [...lines[0].querySelectorAll<HTMLElement>('span[tabindex="0"]')].find((el) => el.textContent?.startsWith('running since'))!
      act(() => sinceEl.focus())
      act(() => { vi.advanceTimersByTime(350) })
      const tip = document.body.querySelector('[role="tooltip"]')?.textContent ?? ''
      expect(tip).toContain(new Date(since).toLocaleString())
      expect(tip).toContain('from a running-code change Radar recorded')
    } finally {
      vi.useRealTimers()
    }
  })

  it('does not link the commit when the repository is flagged may_be_inherited from the same origin', () => {
    const sha = '3bddd44' + '0'.repeat(33)
    act(() => {
      root.render(
        <WorkloadSourceSection
          state={{
            status: 'ready',
            data: makeResponse({
              images: [
                makeImage({
                  container: 'app',
                  source: {
                    repository: { value: 'https://github.com/chainguard-images/images', from: 'oci-label', suspect: 'may_be_inherited', suspectBecause: 'names_base_image' },
                    revision: { value: sha, from: 'oci-label', suspect: 'may_be_inherited', suspectBecause: 'names_base_image' },
                  },
                }),
              ],
            }),
          }}
        />,
      )
    })
    const pill = host.querySelector('[data-commit-pill="suspect"]')
    expect(pill).not.toBeNull()
    expect(pill?.tagName).not.toBe('A')
    expect(pill?.className).toContain('border-dashed')
    expect(host.querySelector(`a[href*="${sha}"]`)).toBeNull()
  })

  it('does not link the commit when the revision is flagged may_be_inherited even if repository is not', () => {
    const sha = '4ceee55' + '0'.repeat(33)
    act(() => {
      root.render(
        <WorkloadSourceSection
          state={{
            status: 'ready',
            data: makeResponse({
              images: [
                makeImage({
                  container: 'app',
                  source: {
                    repository: { value: 'https://github.com/argoproj/argo-cd', from: 'oci-label' },
                    revision: { value: sha, from: 'oci-label', suspect: 'may_be_inherited', suspectBecause: 'label_older_than_image' },
                  },
                }),
              ],
            }),
          }}
        />,
      )
    })
    const pill = host.querySelector('[data-commit-pill="suspect"]')
    expect(pill).not.toBeNull()
    expect(pill?.tagName).not.toBe('A')
    expect(pill?.className).toContain('border-dashed')
    expect(host.querySelector(`a[href*="${sha}"]`)).toBeNull()
    // The non-inherited repository still links to the repo itself.
    expect(host.querySelector('a[href="https://github.com/argoproj/argo-cd"]')).not.toBeNull()
  })

  it('shows setBy on the template-matching newest cohort mid-rollout, not on index 0', () => {
    const data = makeResponse({
      deployment: { scope: 'manager', manager: { group: 'argoproj.io', kind: 'Application', namespace: 'argocd', name: 'web' }, tool: 'argocd', sources: [] },
      deploymentUnknown: undefined,
      imageSetBy: { web: { manager: 'kubectl-set' } },
      images: [
        makeImage({
          container: 'web',
          image: 'ghcr.io/acme/web:v1',
          digest: 'ghcr.io/acme/web@sha256:' + '1'.repeat(64),
          pods: 3,
          newestPodAt: '2026-11-29T00:00:00Z',
        }),
        makeImage({
          container: 'web',
          image: 'ghcr.io/acme/web:v2',
          digest: 'ghcr.io/acme/web@sha256:' + '2'.repeat(64),
          pods: 1,
          newestPodAt: '2026-11-29T01:00:00Z',
        }),
      ],
    })
    act(() => {
      root.render(
        <WorkloadSourceSection
          state={{ status: 'ready', data }}
          templateImages={{ web: 'ghcr.io/acme/web:v2' }}
        />,
      )
    })
    const rows = [...host.querySelectorAll('[data-container-kind="container"]')]
    expect(rows).toHaveLength(2)
    expect(rows[0].textContent).not.toContain('image set')
    expect(rows[1].textContent).toContain('image set outside Argo CD (kubectl)')
    expect(host.querySelector('[data-template-setter]')).toBeNull()
  })

  it('picks the newest matching cohort on a mutable-tag rollout', () => {
    const data = makeResponse({
      imageSetBy: { web: { manager: 'argocd-controller' } },
      images: [
        makeImage({
          container: 'web',
          image: 'ghcr.io/acme/web:latest',
          digest: 'ghcr.io/acme/web@sha256:' + '1'.repeat(64),
          pods: 3,
          newestPodAt: '2026-11-29T00:00:00Z',
        }),
        makeImage({
          container: 'web',
          image: 'ghcr.io/acme/web:latest',
          digest: 'ghcr.io/acme/web@sha256:' + '2'.repeat(64),
          pods: 1,
          newestPodAt: '2026-11-29T01:00:00Z',
        }),
      ],
    })
    act(() => {
      root.render(
        <WorkloadSourceSection
          state={{ status: 'ready', data }}
          templateImages={{ web: 'ghcr.io/acme/web:latest' }}
        />,
      )
    })
    const rows = [...host.querySelectorAll('[data-container-kind="container"]')]
    expect(rows).toHaveLength(2)
    expect(rows[0].textContent).not.toContain('image set')
    expect(rows[1].textContent).toContain('image set by Argo CD')
  })

  it('shows setBy at container level when no running row matches the current template image', () => {
    const data = makeResponse({
      deployment: { scope: 'manager', manager: { group: 'argoproj.io', kind: 'Application', namespace: 'argocd', name: 'web' }, tool: 'argocd', sources: [] },
      deploymentUnknown: undefined,
      imageSetBy: { web: { manager: 'kubectl-set' } },
      images: [
        makeImage({
          container: 'web',
          image: 'ghcr.io/acme/web:v1',
          digest: 'ghcr.io/acme/web@sha256:' + '1'.repeat(64),
          pods: 3,
        }),
      ],
    })
    act(() => {
      root.render(
        <WorkloadSourceSection
          state={{ status: 'ready', data }}
          templateImages={{ web: 'ghcr.io/acme/web:v2' }}
        />,
      )
    })
    const rows = [...host.querySelectorAll('[data-container-kind="container"]')]
    expect(rows).toHaveLength(1)
    expect(rows[0].textContent).not.toContain('image set')
    const containerSetter = host.querySelector('[data-template-setter="web"]')
    expect(containerSetter).not.toBeNull()
    expect(containerSetter?.textContent).toContain('web')
    expect(containerSetter?.textContent).toContain('image set outside Argo CD (kubectl)')
  })

  it('matches webhook-pinned digests and Docker Hub short names when placing setBy on a row', () => {
    const digestA = 'sha256:' + 'a'.repeat(64)
    const data = makeResponse({
      imageSetBy: { web: { manager: 'argocd-controller' }, proxy: { manager: 'argocd-controller' } },
      images: [
        makeImage({
          container: 'web',
          image: `index.docker.io/library/nginx:1.25@${digestA}`,
          digest: `index.docker.io/library/nginx@${digestA}`,
          pods: 1,
        }),
        makeImage({
          container: 'proxy',
          image: 'docker.io/library/busybox:latest',
          digest: `docker.io/library/busybox@${digestA}`,
          pods: 1,
        }),
      ],
    })
    act(() => {
      root.render(
        <WorkloadSourceSection
          state={{ status: 'ready', data }}
          templateImages={{ web: 'nginx:1.25', proxy: 'busybox' }}
        />,
      )
    })
    const rows = [...host.querySelectorAll('[data-container-kind="container"]')]
    expect(rows).toHaveLength(2)
    expect(rows[0].textContent).toContain('image set by Argo CD')
    expect(rows[1].textContent).toContain('image set by Argo CD')
    expect(host.querySelector('[data-template-setter]')).toBeNull()
  })

  it('matches digest-pinned template images across multi-arch rows of the newest cohort', () => {
    const newDigest = 'sha256:' + '2'.repeat(64)
    const data = makeResponse({
      imageSetBy: { web: { manager: 'argocd-controller' } },
      images: [
        makeImage({
          container: 'web',
          image: 'ghcr.io/acme/web:v1',
          digest: 'ghcr.io/acme/web@sha256:' + '1'.repeat(64),
          platform: 'linux/amd64',
          pods: 3,
        }),
        makeImage({
          container: 'web',
          image: 'ghcr.io/acme/web:v2',
          digest: `ghcr.io/acme/web@${newDigest}`,
          platform: 'linux/amd64',
          pods: 1,
        }),
        makeImage({
          container: 'web',
          image: 'ghcr.io/acme/web:v2',
          digest: `ghcr.io/acme/web@${newDigest}`,
          platform: 'linux/arm64',
          pods: 1,
        }),
      ],
    })
    act(() => {
      root.render(
        <WorkloadSourceSection
          state={{ status: 'ready', data }}
          templateImages={{ web: `ghcr.io/acme/web@${newDigest}` }}
        />,
      )
    })
    const rows = [...host.querySelectorAll('[data-container-kind="container"]')]
    expect(rows).toHaveLength(3)
    expect(rows[0].textContent).not.toContain('image set')
    expect(rows[1].textContent).toContain('image set by Argo CD')
    expect(rows[2].textContent).toContain('image set by Argo CD')
  })

  it('shows digest instead of repeating the same commit on a same-commit rebuild', () => {
    const sha = '3bddd44' + '0'.repeat(33)
    const data = makeResponse({
      images: [
        makeImage({
          container: 'web',
          image: 'ghcr.io/acme/web:latest',
          digest: 'ghcr.io/acme/web@sha256:' + 'b'.repeat(64),
          runningSince: new Date(Date.now() - 3600_000).toISOString(),
          runningSinceFrom: 'recorded',
          previous: { revision: sha, repository: 'https://github.com/acme/web', image: 'ghcr.io/acme/web:latest', digest: 'ghcr.io/acme/web@sha256:' + 'a'.repeat(64) },
          source: { repository: { value: 'https://github.com/acme/web', from: 'provenance' }, revision: { value: sha, from: 'provenance' } },
        }),
      ],
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data }} />)
    })
    const line = host.querySelector('[data-running-since]')
    expect(line?.textContent).not.toContain('was 3bddd44')
    expect(line?.textContent).toContain('was aaaaaaaaaaaa')
  })

  it('shows no since line when an older Radar sends none of those fields', () => {
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data: makeResponse({ images: [makeImage({ source: { revision: { value: 'a'.repeat(40), from: 'provenance' } } })] }) }} />)
    })
    expect(host.querySelector('[data-running-since]')).toBeNull()
  })

  it('adds the private-registry fix only when the host knows how Radar reaches registries', () => {
    const ecr = '123456789012.dkr.ecr.us-east-1.amazonaws.com/acme/web'
    const data = makeResponse({
      images: [
        makeImage({ container: 'private', image: `${ecr}:v1`, digest: `${ecr}@sha256:1`, unknown: { reason: 'registry_auth_required' } }),
        makeImage({ container: 'limited', digest: 'sha256:2', unknown: { reason: 'rate_limited' } }),
        // Needs access too, but on GHCR: the EKS fix doesn't apply to it.
        makeImage({ container: 'ghcr', image: 'ghcr.io/acme/web:v1', digest: 'sha256:3', unknown: { reason: 'registry_auth_required' } }),
      ],
    })
    act(() => {
      root.render(
        <RegistryAccessModeContext.Provider value="eks">
          <WorkloadSourceSection state={{ status: 'ready', data }} />
        </RegistryAccessModeContext.Provider>,
      )
    })
    const hints = [...host.querySelectorAll('[data-registry-howto]')]
    expect(hints).toHaveLength(1)
    expect(hints[0].textContent).toContain("Give Radar's ServiceAccount ECR read (IRSA) and set RADAR_ECR_REGISTRIES.")
    expect(hints[0].closest('[data-container-kind]')?.textContent).toContain('private')
    expect(host.textContent).toContain('Learn more')

    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data }} />)
    })
    expect(host.querySelector('[data-registry-howto]')).toBeNull()
    expect(host.textContent).toContain('Learn more')
  })

  it('shows a muted note when provenance is unreadable and image metadata evidence is shown', () => {
    const withEvidence = makeResponse({
      images: [
        makeImage({
          provenance: 'unreadable',
          source: {
            repository: { value: 'https://github.com/acme/app', from: 'oci-label' },
            revision: { value: '1234567890abcdef', from: 'oci-label' },
          },
        }),
      ],
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data: withEvidence }} />)
    })
    expect(host.textContent).toContain("Build provenance couldn't be read; showing image metadata only.")

    const withoutEvidence = makeResponse({
      images: [
        makeImage({
          provenance: 'unreadable',
          source: {},
          unknown: { reason: 'no_source_metadata' },
        }),
      ],
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data: withoutEvidence }} />)
    })
    expect(host.textContent).not.toContain("Build provenance couldn't be read; showing image metadata only.")
    expect(host.textContent).toContain("Build provenance couldn't be read, so Radar can't tell which commit this is.")
    expect(host.textContent).not.toContain("doesn't say which commit it was built from")
    expect(host.textContent).not.toContain('org.opencontainers.image.source')
  })

  it.each([
    ['rate_limited', "Build provenance couldn't be read (registry rate-limited lookups), so Radar can't tell which commit this is."],
    ['budget_exhausted', "Build provenance couldn't be read (lookup timed out or hit the per-request limit), so Radar can't tell which commit this is."],
    ['registry_unavailable', "Build provenance couldn't be read (couldn't reach the image registry), so Radar can't tell which commit this is."],
  ] as const)(
    'explains unreadable provenance with %s reason instead of no-metadata CI advice when a row has no facts',
    (reason, expectedCopy) => {
      const data = makeResponse({
        images: [
          makeImage({
            provenance: 'unreadable',
            source: {},
            unknown: { reason },
          }),
        ],
      })
      act(() => {
        root.render(<WorkloadSourceSection state={{ status: 'ready', data }} />)
      })
      expect(host.textContent).toContain(expectedCopy)
      expect(host.textContent).not.toContain("doesn't say which commit it was built from")
      expect(host.textContent).not.toContain('org.opencontainers.image.source')
      expect(host.textContent).not.toContain('showing image metadata only')
    },
  )

  it('renders unpaired lower facts as unverified with a muted note instead of linking cross-origin', () => {
    const provSha = '1111111111111111111111111111111111111111'
    const labelSha = '2222222222222222222222222222222222222222'
    const data = makeResponse({
      images: [
        makeImage({
          container: 'repo-unpaired',
          digest: 'sha256:repo-unpaired',
          source: {
            repository: {
              value: 'https://github.com/acme/repo-from-label',
              from: 'oci-label',
              suspect: 'unpaired',
            },
            revision: {
              value: provSha,
              from: 'provenance',
            },
          },
        }),
        makeImage({
          container: 'rev-unpaired',
          digest: 'sha256:rev-unpaired',
          source: {
            repository: {
              value: 'https://github.com/acme/repo-from-prov',
              from: 'provenance',
            },
            revision: {
              value: labelSha,
              from: 'oci-label',
              suspect: 'unpaired',
            },
          },
        }),
      ],
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data }} />)
    })

    const rows = [...host.querySelectorAll<HTMLElement>('[data-container-kind]')]
    expect(rows).toHaveLength(2)

    // Repo unpaired: neither repo nor cross-origin commit URL is linked; muted note shown.
    expect(rows[0].textContent).toContain('acme/repo-from-label')
    expect(rows[0].textContent).toContain('1111111')
    expect(rows[0].textContent).toContain('Repository from a different source than the commit')
    expect(rows[0].querySelectorAll('a')).toHaveLength(0)
    expect(rows[0].querySelector('.text-warning-text')).toBeNull()

    // Commit unpaired: repo stays linked, commit is not linked as confirmed; muted note shown.
    expect(rows[1].textContent).toContain('acme/repo-from-prov')
    expect(rows[1].textContent).toContain('2222222')
    expect(rows[1].textContent).toContain('Commit from a different source than the repository')
    const revRowLinks = [...rows[1].querySelectorAll('a')].map((a) => a.getAttribute('href'))
    expect(revRowLinks).toEqual(['https://github.com/acme/repo-from-prov'])
    expect(rows[1].querySelector('.text-warning-text')).toBeNull()
  })

  it('groups alternatives by field inside a Collapse disclosure (not native <details>)', () => {
    const data = makeResponse({
      images: [
        makeImage({
          source: {
            repository: { value: 'https://github.com/acme/app', from: 'provenance' },
            revision: { value: '1111111111111111111111111111111111111111', from: 'provenance' },
            alternatives: [
              {
                field: 'revision',
                value: '2222222222222222222222222222222222222222',
                from: 'oci-label',
                suspect: 'may_be_inherited',
              },
              {
                field: 'repository',
                value: 'https://github.com/base/image',
                from: 'oci-label',
                suspect: 'may_be_inherited',
              },
              {
                field: 'revision',
                value: '3333333333333333333333333333333333333333',
                from: 'image-env',
              },
            ],
          },
        }),
      ],
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data }} />)
    })
    expect(host.querySelector('details')).toBeNull()
    const trigger = host.querySelector<HTMLButtonElement>('button[aria-expanded]')
    expect(trigger).not.toBeNull()
    expect(trigger!.getAttribute('aria-expanded')).toBe('false')
    expect(trigger!.textContent).toContain('Other values seen (3)')

    act(() => trigger!.click())
    expect(trigger!.getAttribute('aria-expanded')).toBe('true')

    const groups = [...host.querySelectorAll<HTMLElement>('[data-alternative-group]')]
    expect(groups.map((g) => g.getAttribute('data-alternative-group'))).toEqual(['repository', 'revision'])
    expect(groups[0].textContent).toContain('Repository')
    expect(groups[0].textContent).toContain('base/image')
    expect(groups[0].textContent).toContain("(from the image's labels)")
    expect(groups[1].textContent).toContain('Commit')
    expect(groups[1].textContent).toContain('2222222')
    expect(groups[1].textContent).toContain('3333333')
    expect(groups[1].textContent).toContain("(from the image's DD_GIT_* variables)")
  })

  it('keeps distinct rows and shows platform badges when the same digest runs on multiple platforms', () => {
    const digest = 'ghcr.io/skyhook-io/web@sha256:9999999999999999999999999999999999999999999999999999999999999999'
    const data = makeResponse({
      images: [
        makeImage({
          digest,
          platform: 'linux/amd64',
          pods: 2,
          source: { repository: { value: 'https://github.com/acme/web', from: 'provenance' } },
        }),
        makeImage({
          digest,
          platform: 'linux/arm64',
          pods: 1,
          source: { repository: { value: 'https://github.com/acme/web', from: 'provenance' } },
        }),
      ],
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data }} />)
    })
    const rows = [...host.querySelectorAll<HTMLElement>('[data-container-kind]')]
    expect(rows).toHaveLength(2)
    expect(rows[0].textContent).toContain('linux/amd64')
    expect(rows[0].textContent).toContain('2 pods')
    expect(rows[1].textContent).toContain('linux/arm64')
    expect(rows[1].textContent).toContain('1 pod')
  })

  it('shows pod counts when the same container runs two digests (rollout skew) and orders sidecars/init lighter after main containers', () => {
    const data = makeResponse({
      images: [
        makeImage({
          container: 'istio-proxy',
          kind: 'sidecar',
          digest: 'sha256:sidecar',
          pods: 4,
          source: { repository: { value: 'https://github.com/istio/istio', from: 'oci-label' } },
        }),
        makeImage({
          container: 'migrate',
          kind: 'init',
          digest: 'sha256:init',
          pods: 1,
          source: { repository: { value: 'https://github.com/acme/migrations', from: 'oci-label' } },
        }),
        makeImage({
          container: 'web',
          kind: 'container',
          digest: 'sha256:new',
          pods: 3,
          source: {
            repository: { value: 'https://github.com/acme/web', from: 'provenance' },
            revision: { value: 'aaaaaaa1111111', from: 'provenance' },
          },
        }),
        makeImage({
          container: 'web',
          kind: 'container',
          digest: 'sha256:old',
          pods: 1,
          source: {
            repository: { value: 'https://github.com/acme/web', from: 'provenance' },
            revision: { value: 'bbbbbbb2222222', from: 'provenance' },
          },
        }),
      ],
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data }} />)
    })

    const rows = [...host.querySelectorAll<HTMLElement>('[data-container-kind]')]
    expect(rows.map((r) => r.getAttribute('data-container-kind'))).toEqual([
      'container',
      'container',
      'sidecar',
      'init',
    ])
    expect(rows[0].textContent).toContain('3 pods')
    expect(rows[1].textContent).toContain('1 pod')
    expect(rows[2].className).not.toContain('opacity-75')
    expect(rows[2].querySelector('.text-theme-text-tertiary')?.textContent).toBe('istio-proxy')
    expect(rows[2].textContent).toContain('sidecar')
    expect(rows[3].className).not.toContain('opacity-75')
    expect(rows[3].querySelector('.text-theme-text-tertiary')?.textContent).toBe('migrate')
    expect(rows[3].textContent).toContain('init')
  })

  it('keeps a missing commit to one line, with the CI fix behind a toggle', () => {
    const data = makeResponse({ images: [makeImage({ unknown: { reason: 'no_source_metadata' } })] })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data }} />)
    })
    expect(host.textContent).toContain("Commit not known: the image doesn't record it.")
    const toggle = [...host.querySelectorAll('button')].find((b) => b.textContent?.includes('How to add commits'))
    expect(toggle).toBeDefined()
    act(() => {
      toggle!.click()
    })
    expect(host.textContent).toContain('org.opencontainers.image.source')
    expect(host.querySelector('a')?.getAttribute('href')).toContain('docs/workload-source.md')
  })

  it('shows the CI fix once per workload, also for a tag-only commit', () => {
    const data = makeResponse({
      images: [
        makeImage({ container: 'api', unknown: { reason: 'no_source_metadata' } }),
        makeImage({ container: 'worker', digest: 'sha256:' + 'c'.repeat(64), unknown: { reason: 'no_source_metadata' } }),
      ],
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data }} />)
    })
    expect([...host.querySelectorAll('button')].filter((b) => b.textContent?.includes('How to add commits'))).toHaveLength(1)

    const tagOnly = makeResponse({
      images: [makeImage({ source: { revisionCandidate: { value: '3bddd44', from: 'image-tag' } } })],
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data: tagOnly }} />)
    })
    expect([...host.querySelectorAll('button')].some((b) => b.textContent?.includes('How to add commits'))).toBe(true)

    const denied = makeResponse({
      images: [makeImage({ source: { revisionCandidate: { value: '3bddd44', from: 'image-tag' } }, unknown: { reason: 'registry_auth_required' } })],
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data: denied }} />)
    })
    expect([...host.querySelectorAll('button')].some((b) => b.textContent?.includes('How to add commits'))).toBe(false)
  })

  it('gives sidecar and init images no CI instructions', () => {
    const data = makeResponse({
      images: [makeImage({ kind: 'sidecar', container: 'istio-proxy', unknown: { reason: 'no_source_metadata' } })],
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data }} />)
    })
    expect(host.textContent).toContain('Commit not known')
    expect([...host.querySelectorAll('button')].some((b) => b.textContent?.includes('How to add commits'))).toBe(false)
  })

  it.each([
    [
      'platform_unknown',
      "Radar can't tell which platform build these Pods run, and the builds it checked don't agree (or there were too many to check).",
      null,
    ],
    ['registry_auth_required', "can't read this private image's metadata", '#authorization-and-private-registry-credentials'],
    ['rate_limited', 'rate-limited', null],
    ['registry_unavailable', "Couldn't reach the image registry", null],
    ['registry_blocked', 'blocked this registry address', '#authorization-and-private-registry-credentials'],
    ['budget_exhausted', 'timed out', null],
    [
      'image_not_found',
      "The registry didn't return this image (it may be gone, or hidden behind credentials Radar can't use).",
      null,
    ],
    [
      'image_identity_unknown',
      'No registry digest is recorded for this container (not pulled yet, or loaded onto the node directly).',
      null,
    ],
  ] as const)('renders honest copy for unknown reason %s', (reason, expectedText, expectedHrefPart) => {
    const data = makeResponse({
      images: [makeImage({ unknown: { reason } })],
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data }} />)
    })
    expect(host.textContent).toContain(expectedText)
    const link = host.querySelector('a')
    if (expectedHrefPart) {
      expect(link?.getAttribute('href')).toContain(expectedHrefPart)
      expect(link?.textContent).toContain('Learn more')
    } else {
      expect(link).toBeNull()
    }
  })

  it('renders GitOps manager line for Argo CD and Flux (Kustomization + HelmRelease) with config and targetRevision', () => {
    const argoSha = '0123456789abcdef0123456789abcdef01234567'
    const argoData = makeResponse({
      deployment: {
        scope: 'manager',
        manager: { group: 'argoproj.io', kind: 'Application', namespace: 'argocd', name: 'payments' },
        tool: 'argocd',
        syncStatus: 'Synced',
        sources: [
          {
            repoURL: 'https://github.com/acme/gitops',
            path: 'apps/payments',
            targetRevision: 'main',
            revision: argoSha,
          },
        ],
      },
      deploymentUnknown: undefined,
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data: argoData }} />)
    })
    expect(host.textContent).toContain('GitOps manager:')
    expect(host.textContent).toContain('Argo CD Application payments')
    expect(host.textContent).toContain('acme/gitops/apps/payments')
    expect(host.textContent).toContain('target main')
    expect(host.textContent).toContain('config 0123456')
    expect(host.textContent).not.toContain('Deployed by')
    expect(host.textContent).not.toContain('OutOfSync')
    expect(
      host.querySelector(`a[href="https://github.com/acme/gitops/tree/${argoSha}/apps/payments"]`),
    ).not.toBeNull()
    expect(host.querySelector(`a[href="https://github.com/acme/gitops/commit/${argoSha}"]`)).not.toBeNull()

    const fluxData = makeResponse({
      deployment: {
        scope: 'manager',
        manager: { group: 'kustomize.toolkit.fluxcd.io', kind: 'Kustomization', namespace: 'flux-system', name: 'cluster' },
        tool: 'fluxcd',
        syncStatus: 'Synced',
        sources: [
          {
            repoURL: 'https://gitlab.com/acme/fleet',
            path: './clusters/prod',
            appliedRef: 'main',
            revision: 'fedcba9876543210',
          },
        ],
      },
      deploymentUnknown: undefined,
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data: fluxData }} />)
    })
    expect(host.textContent).toContain('Flux Kustomization cluster')
    expect(host.textContent).toContain('main')
    expect(host.textContent).toContain('acme/fleet/clusters/prod')
    expect(host.textContent).toContain('config fedcba9')
    expect(
      host.querySelector('a[href="https://gitlab.com/acme/fleet/-/tree/fedcba9876543210/clusters/prod"]'),
    ).not.toBeNull()
    expect(host.querySelector('a[href="https://gitlab.com/acme/fleet/-/commit/fedcba9876543210"]')).not.toBeNull()

    // Path with targetRevision (no deployed revision yet) links to the path at targetRevision;
    // Bitbucket without an explicit ref falls back to the repo root; entries without path link to repo root.
    const pathFallbackData = makeResponse({
      deployment: {
        scope: 'manager',
        manager: { group: 'argoproj.io', kind: 'Application', namespace: 'argocd', name: 'combo' },
        tool: 'argocd',
        syncStatus: 'Synced',
        sources: [
          {
            repoURL: 'https://github.com/acme/gitops',
            path: 'envs/staging',
            targetRevision: 'release/2026',
          },
          {
            repoURL: 'https://bitbucket.org/team/infra',
            path: 'k8s/app',
          },
          {
            repoURL: 'https://github.com/acme/root-only',
            revision: argoSha,
          },
          {
            repoURL: 'https://git.internal.example.com/acme/private',
            path: 'apps/internal',
            targetRevision: 'main',
          },
        ],
      },
      deploymentUnknown: undefined,
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data: pathFallbackData }} />)
    })
    expect(
      host.querySelector('a[href="https://github.com/acme/gitops/tree/release/2026/envs/staging"]'),
    ).not.toBeNull()
    expect(host.querySelector('a[href="https://bitbucket.org/team/infra"]')).not.toBeNull()
    expect(host.querySelector('a[href="https://github.com/acme/root-only"]')).not.toBeNull()
    expect(host.querySelector('a[href*="git.internal.example.com"]')).toBeNull()

    // Chart entry with a hex-like numeric version and github.com repoURL must never build a /commit/ link.
    const helmReleaseData = makeResponse({
      deployment: {
        scope: 'manager',
        manager: { group: 'helm.toolkit.fluxcd.io', kind: 'HelmRelease', namespace: 'shop', name: 'redis' },
        tool: 'fluxcd',
        syncStatus: 'Synced',
        sources: [
          {
            chart: 'redis',
            repoURL: 'https://github.com/bitnami/charts',
            targetRevision: '18.x',
            revision: '20261129',
          },
        ],
      },
      deploymentUnknown: undefined,
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data: helmReleaseData }} />)
    })
    expect(host.textContent).toContain('Flux HelmRelease redis')
    expect(host.textContent).toContain('redis')
    expect(host.textContent).toContain('target 18.x')
    expect(host.textContent).toContain('config 2026112')
    expect(host.querySelector('a')).toBeNull()
  })

  it('shows per-source comparedRevision (Argo and Flux Last attempted), appliedRef, sourceCurrent: false, multi-source ref/comparedRevision, and No deployment recorded yet', () => {
    const deployedSha = 'abc1234567890abcdef1234567890abcdef12345'
    const headSha = 'd55b1e0901234567890abcdef1234567890abcde'
    const syncedAt = new Date(Date.now() - 5 * 24 * 60 * 60 * 1000).toISOString()

    const outOfSyncData = makeResponse({
      deployment: {
        scope: 'manager',
        manager: { group: 'argoproj.io', kind: 'Application', namespace: 'argocd', name: 'payments' },
        tool: 'argocd',
        syncStatus: 'OutOfSync',
        syncedAt,
        sources: [
          {
            repoURL: 'https://github.com/acme/gitops',
            path: 'apps/payments',
            revision: deployedSha,
            comparedRevision: headSha,
          },
        ],
      },
      deploymentUnknown: undefined,
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data: outOfSyncData }} />)
    })
    expect(host.textContent).toContain('config abc1234')
    expect(host.textContent).toContain('Compared revision d55b1e0 (OutOfSync)')
    const nowrapGroup = [...host.querySelectorAll<HTMLElement>('.whitespace-nowrap')].find((el) =>
      el.textContent?.includes('config abc1234'),
    )
    expect(nowrapGroup).toBeDefined()
    expect(nowrapGroup!.textContent).toMatch(/config abc1234 · \d+d ago/)

    const syncedDifferentCompared = makeResponse({
      deployment: {
        scope: 'manager',
        manager: { group: 'argoproj.io', kind: 'Application', namespace: 'argocd', name: 'demo-app' },
        tool: 'argocd',
        syncStatus: 'Synced',
        syncedAt,
        sources: [
          {
            repoURL: 'https://github.com/acme/gitops',
            path: 'apps/demo-app',
            revision: deployedSha,
            comparedRevision: headSha,
          },
        ],
      },
      deploymentUnknown: undefined,
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data: syncedDifferentCompared }} />)
    })
    expect(host.textContent).toContain('Compared revision d55b1e0 (Synced)')
    expect(host.textContent).not.toContain('branch has moved')

    const emptySourcesSynced = makeResponse({
      deployment: {
        scope: 'manager',
        manager: { group: 'argoproj.io', kind: 'Application', namespace: 'argocd', name: 'selective-app' },
        tool: 'argocd',
        syncStatus: 'Synced',
        sources: [],
      },
      deploymentUnknown: undefined,
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data: emptySourcesSynced }} />)
    })
    expect(host.textContent).toContain('No deployment recorded yet')
    expect(host.textContent).not.toContain('Not synced yet')
    expect(host.textContent).not.toContain('branch has moved')

    // Flux sourceCurrent: false with unreadable source (no repoURL, keeps path)
    const sourceUnconfirmedData = makeResponse({
      deployment: {
        scope: 'manager',
        manager: { group: 'kustomize.toolkit.fluxcd.io', kind: 'Kustomization', namespace: 'flux-system', name: 'cluster' },
        tool: 'fluxcd',
        syncStatus: 'Reconciling',
        syncedAt,
        sourceCurrent: false,
        sources: [{ path: './clusters/prod', appliedRef: 'main', revision: 'fedcba9876543210' }],
      },
      deploymentUnknown: undefined,
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data: sourceUnconfirmedData }} />)
    })
    expect(host.textContent).toContain('Flux Kustomization cluster')
    expect(host.textContent).toContain('main')
    expect(host.textContent).toContain('clusters/prod')
    expect(host.textContent).toContain('config fedcba9')
    expect(host.textContent).toMatch(/· \d+d ago/)
    expect(host.textContent).toContain('Source may have changed since this was applied.')
    expect(host.querySelector('a')).toBeNull()

    // Flux sourceCurrent: false with readable repoURL/path/targetRevision and failing/pending comparedRevision
    const fluxAttemptedData = makeResponse({
      deployment: {
        scope: 'manager',
        manager: { group: 'kustomize.toolkit.fluxcd.io', kind: 'Kustomization', namespace: 'flux-system', name: 'payments' },
        tool: 'fluxcd',
        syncStatus: 'Reconciling',
        syncedAt,
        sourceCurrent: false,
        sources: [
          {
            repoURL: 'https://github.com/acme/fleet',
            path: './apps/payments',
            appliedRef: 'main',
            targetRevision: 'main',
            revision: deployedSha,
            comparedRevision: headSha,
          },
        ],
      },
      deploymentUnknown: undefined,
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data: fluxAttemptedData }} />)
    })
    expect(host.textContent).toContain('Flux Kustomization payments')
    expect(host.textContent).toContain('main')
    expect(host.textContent).toContain('acme/fleet/apps/payments')
    expect(host.textContent).toContain('target main')
    expect(host.textContent).toContain('config abc1234')
    expect(host.textContent).toContain('Source has changed since this was applied.')
    expect(host.textContent).toContain('Last attempted d55b1e0 (Reconciling)')
    expect(host.textContent).not.toContain('Compared revision')
    expect(
      host.querySelector(`a[href="https://github.com/acme/fleet/tree/${deployedSha}/apps/payments"]`),
    ).not.toBeNull()

    const multiSourceRefData = makeResponse({
      deployment: {
        scope: 'manager',
        manager: { group: 'argoproj.io', kind: 'Application', namespace: 'argocd', name: 'storefront' },
        tool: 'argocd',
        syncStatus: 'OutOfSync',
        syncedAt,
        sources: [
          {
            chart: 'storefront',
            revision: '2.4.0',
          },
          {
            ref: 'values',
            repoURL: 'https://github.com/acme/gitops-values',
            targetRevision: 'release-2',
            revision: deployedSha,
            comparedRevision: headSha,
          },
        ],
      },
      deploymentUnknown: undefined,
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data: multiSourceRefData }} />)
    })
    expect(host.textContent).toContain('storefront@2.4.0')
    expect(host.textContent).toContain('values')
    expect(host.textContent).toContain('acme/gitops-values@abc1234')
    expect(host.textContent).toContain('(target release-2)')
    expect(host.textContent).toContain('Compared revision d55b1e0 (OutOfSync)')

    const notSyncedData = makeResponse({
      deployment: {
        scope: 'manager',
        manager: { group: 'kustomize.toolkit.fluxcd.io', kind: 'Kustomization', namespace: 'flux-system', name: 'bootstrap' },
        tool: 'fluxcd',
        syncStatus: 'Reconciling',
        sources: [],
      },
      deploymentUnknown: undefined,
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data: notSyncedData }} />)
    })
    expect(host.textContent).toContain('Flux Kustomization bootstrap')
    expect(host.textContent).toContain('No deployment recorded yet')
    expect(host.textContent).toContain('Reconciling')

    const neverSyncedOutOfSync = makeResponse({
      deployment: {
        scope: 'manager',
        manager: { group: 'argoproj.io', kind: 'Application', namespace: 'argocd', name: 'new-app' },
        tool: 'argocd',
        syncStatus: 'OutOfSync',
        sources: [],
      },
      deploymentUnknown: undefined,
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data: neverSyncedOutOfSync }} />)
    })
    expect(host.textContent).toContain('No deployment recorded yet')
    expect(host.textContent).toContain('OutOfSync')
  })

  it('omits GitOps manager line for no_manager and shows honest copy for other deploymentUnknown reasons including native Helm', () => {
    const noManagerHtml = renderToStaticMarkup(
      <WorkloadSourceSection state={{ status: 'ready', data: makeResponse({ deploymentUnknown: { reason: 'no_manager' } }) }} />,
    )
    expect(noManagerHtml).not.toContain('GitOps manager:')
    expect(noManagerHtml).not.toContain('Running code')

    const noManagerFoundHtml = renderToStaticMarkup(
      <WorkloadSourceSection state={{ status: 'ready', data: makeResponse({ deploymentUnknown: { reason: 'no_manager_found' } }) }} />,
    )
    expect(noManagerFoundHtml).not.toContain('GitOps manager:')
    expect(noManagerFoundHtml).not.toContain("Radar couldn't tell what deployed this.")

    for (const [reason, snippet] of [
      ['manager_unknown', "Radar couldn't tell what deployed this."],
      ['manager_ambiguous', "Radar couldn't identify a single GitOps manager."],
      ['manager_unreadable', 'current permissions'],
      ['manager_unsupported', "doesn't expose a synced revision"],
      ['manager_unavailable', "Radar couldn't read ownership right now"],
    ] as const) {
      act(() => {
        root.render(
          <WorkloadSourceSection state={{ status: 'ready', data: makeResponse({ deploymentUnknown: { reason } }) }} />,
        )
      })
      expect(host.textContent).toContain(snippet)
    }

    act(() => {
      root.render(
        <WorkloadSourceSection
          state={{
            status: 'ready',
            data: makeResponse({ deploymentUnknown: { reason: 'manager_unsupported', tool: 'helm' } }),
          }}
        />,
      )
    })
    expect(host.textContent).toContain("Installed with Helm. Radar doesn't show Helm release revisions here yet.")
    expect(host.textContent).not.toContain("doesn't expose a synced revision")
  })

  it('shows no observed age; refresh error alongside cached data, and batch sample note when applicable', () => {
    const twoMinutesAgo = new Date(Date.now() - 2 * 60 * 1000).toISOString()
    const onRetry = vi.fn()
    const deployData = makeResponse({
      observedAt: twoMinutesAgo,
      images: [
        makeImage({
          source: {
            repository: { value: 'https://github.com/acme/web', from: 'provenance' },
            revision: { value: 'abcdef1234567890', from: 'provenance' },
          },
        }),
      ],
    })
    act(() => {
      root.render(
        <WorkloadSourceSection
          state={{ status: 'ready', data: deployData, refreshError: 'timeout', onRetry }}
        />,
      )
    })
    expect(host.textContent).toContain('acme/web')
    expect(host.textContent).not.toContain('observed')
    expect(host.textContent).toContain("couldn't refresh (timeout)")
    expect(host.textContent).not.toContain('based on the most recent Pods')
    const retry = [...host.querySelectorAll('button')].find((b) => b.textContent === 'Retry')
    expect(retry).toBeDefined()
    act(() => retry!.click())
    expect(onRetry).toHaveBeenCalledTimes(1)

    const threeMinutesAgo = new Date(Date.now() - 3 * 60 * 1000).toISOString()
    const twoHoursAgo = new Date(Date.now() - 2 * 60 * 60 * 1000).toISOString()
    const cronWithImages = makeResponse({
      workload: { group: 'batch', kind: 'CronJob', namespace: 'shop', name: 'nightly' },
      observedAt: twoMinutesAgo,
      images: [
        makeImage({
          container: 'nightly',
          digest: 'sha256:newest',
          pods: 1,
          newestPodAt: threeMinutesAgo,
          source: {
            repository: { value: 'https://github.com/acme/nightly', from: 'provenance' },
            revision: { value: '1111111aaaaaaa', from: 'provenance' },
          },
        }),
        makeImage({
          container: 'nightly',
          digest: 'sha256:older',
          pods: 3,
          newestPodAt: twoHoursAgo,
          source: {
            repository: { value: 'https://github.com/acme/nightly', from: 'provenance' },
            revision: { value: '2222222bbbbbbb', from: 'provenance' },
          },
        }),
      ],
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data: cronWithImages }} />)
    })
    expect(host.textContent).toContain('based on the most recent Pods')
    const batchRows = [...host.querySelectorAll<HTMLElement>('[data-container-kind]')]
    expect(batchRows).toHaveLength(2)
    expect(batchRows[0].textContent).toContain('1111111')
    expect(batchRows[0].textContent).toContain('latest run 3m ago')
    expect(batchRows[1].textContent).toContain('2222222')
    expect(batchRows[1].textContent).toContain('latest run 2h ago')

    // Replicated workloads do not display "latest run" even when newestPodAt is present.
    const deployWithNewestPodAt = makeResponse({
      observedAt: twoMinutesAgo,
      images: [
        makeImage({
          newestPodAt: threeMinutesAgo,
          source: {
            repository: { value: 'https://github.com/acme/web', from: 'provenance' },
            revision: { value: 'abcdef1234567890', from: 'provenance' },
          },
        }),
      ],
    })
    act(() => {
      root.render(<WorkloadSourceSection state={{ status: 'ready', data: deployWithNewestPodAt }} />)
    })
    expect(host.textContent).not.toContain('latest run')
  })

  it('exposes row details (image, digest, platform unknown), manager namespace tooltip, and keyboard-focusable truncated SHAs', () => {
    vi.useFakeTimers()
    try {
      const fullUnverifiedSha = 'abcdef0123456789abcdef0123456789abcdef01'
      const fullAltSha = '9999999999999999999999999999999999999999'
      const fullDeploySha = '8888888888888888888888888888888888888888'
      const fullComparedSha = '7777777777777777777777777777777777777777'
      const data = makeResponse({
        images: [
          makeImage({
            container: 'api',
            image: 'ghcr.io/acme/api:2026-11-29',
            digest: 'ghcr.io/acme/api@sha256:deadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeefdeadbeef',
            platform: 'linux/amd64',
            platformAssumed: true,
            source: {
              revisionCandidate: { value: fullUnverifiedSha, from: 'image-tag' },
              alternatives: [
                { field: 'revision', value: fullAltSha, from: 'oci-label' },
              ],
            },
          }),
        ],
        deployment: {
          scope: 'manager',
          manager: { group: 'argoproj.io', kind: 'Application', namespace: 'argocd-prod', name: 'api-app' },
          tool: 'argocd',
          syncStatus: 'OutOfSync',
          sources: [{ revision: fullDeploySha, comparedRevision: fullComparedSha }],
        },
        deploymentUnknown: undefined,
      })

      act(() => {
        root.render(<WorkloadSourceSection state={{ status: 'ready', data }} />)
      })

      // Open alternatives disclosure so AlternativeRow truncated SHA is mounted and focusable.
      const disclosureBtn = host.querySelector<HTMLButtonElement>('button[aria-expanded]')
      expect(disclosureBtn).not.toBeNull()
      act(() => disclosureBtn!.click())

      const focusAndReadTooltip = (el: HTMLElement) => {
        expect(el.getAttribute('tabindex')).toBe('0')
        expect(el.className).toContain('focus-visible:')
        act(() => {
          el.focus()
        })
        expect(document.activeElement).toBe(el)
        act(() => {
          vi.advanceTimersByTime(350)
        })
        const text = document.body.querySelector('[role="tooltip"]')?.textContent ?? ''
        act(() => {
          el.blur()
        })
        return text
      }

      const containerEl = [...host.querySelectorAll<HTMLElement>('span[tabindex="0"]')].find(
        (el) => el.textContent === 'api',
      )
      expect(containerEl).toBeDefined()
      const rowDetailsTip = focusAndReadTooltip(containerEl!)
      expect(rowDetailsTip).toContain('ghcr.io/acme/api:2026-11-29')
      expect(rowDetailsTip).toContain('sha256:deadbeef')
      expect(rowDetailsTip).toContain('platform unknown')

      const managerEl = [...host.querySelectorAll<HTMLElement>('span[tabindex="0"]')].find(
        (el) => el.textContent === 'Argo CD Application api-app',
      )
      expect(managerEl).toBeDefined()
      expect(focusAndReadTooltip(managerEl!)).toContain('argocd-prod')

      // The unverified commit pill carries its suffix in text and tooltip.
      const pillEl = host.querySelector<HTMLElement>('[data-commit-pill="unverified"]')
      expect(pillEl?.textContent).toBe('abcdef0 unverified')
      expect(focusAndReadTooltip(pillEl!)).toBe(`${fullUnverifiedSha} (unverified)`)

      // Truncated non-link SHAs: AlternativeRow, DeploymentRevisionValue, LatestRevisionSpan.
      for (const [short, full] of [
        ['9999999', fullAltSha],
        ['8888888', fullDeploySha],
        ['7777777', fullComparedSha],
      ] as const) {
        const shaEl = [...host.querySelectorAll<HTMLElement>('span[tabindex="0"]')].find(
          (el) => el.textContent === short,
        )
        expect(shaEl).toBeDefined()
        expect(focusAndReadTooltip(shaEl!)).toBe(full)
      }
    } finally {
      vi.useRealTimers()
    }
  })

  it('uses batch-appropriate empty-pods copy for CronJob/Job/Workflow vs replicated workloads', () => {
    const deployHtml = renderToStaticMarkup(
      <WorkloadSourceSection state={{ status: 'ready', data: makeResponse({ images: [] }) }} />,
    )
    expect(deployHtml).toContain('No active pods to inspect for running code.')

    const cronHtml = renderToStaticMarkup(
      <WorkloadSourceSection
        state={{
          status: 'ready',
          data: makeResponse({
            workload: { group: 'batch', kind: 'CronJob', namespace: 'shop', name: 'nightly' },
            images: [],
          }),
        }}
      />,
    )
    expect(cronHtml).toContain('No pods to inspect for running code.')
    expect(cronHtml).not.toContain('based on the most recent Pods')
  })
})

describe('WorkloadView workloadSource integration', () => {
  const readyState: WorkloadSourceState = {
    status: 'ready',
    data: makeResponse({
      images: [
        makeImage({
          source: {
            repository: { value: 'https://github.com/skyhook-io/radar', from: 'provenance' },
            revision: { value: 'abcdef1234567890', from: 'provenance' },
          },
        }),
      ],
    }),
  }

  const deployment = {
    apiVersion: 'apps/v1',
    kind: 'Deployment',
    metadata: { name: 'web', namespace: 'shop' },
    spec: { replicas: 1, template: { spec: { containers: [{ name: 'web', image: 'ghcr.io/skyhook-io/web:v1' }] } } },
    status: { readyReplicas: 1, replicas: 1 },
  }

  const job = {
    apiVersion: 'batch/v1',
    kind: 'Job',
    metadata: { name: 'migrate', namespace: 'shop' },
    spec: { template: { spec: { containers: [{ name: 'migrate', image: 'ghcr.io/skyhook-io/web:v1' }] } } },
    status: { active: 1 },
  }

  const cronJob = {
    apiVersion: 'batch/v1',
    kind: 'CronJob',
    metadata: { name: 'nightly', namespace: 'shop' },
    spec: { schedule: '0 * * * *', jobTemplate: { spec: { template: { spec: { containers: [{ name: 'job', image: 'ghcr.io/skyhook-io/web:v1' }] } } } } },
    status: {},
  }

  it('renders nothing when workloadSource is omitted and renders in expanded + drawer Deployment views when provided', () => {
    const withoutProp = renderToStaticMarkup(
      <WorkloadView kind="deployments" group="apps" namespace="shop" name="web" resource={deployment} onBack={() => {}} />,
    )
    expect(withoutProp).not.toContain('skyhook-io/radar')

    const expandedHtml = renderToStaticMarkup(
      <WorkloadView kind="deployments" group="apps" namespace="shop" name="web" resource={deployment} workloadSource={readyState} onBack={() => {}} />,
    )
    expect(expandedHtml).toContain('skyhook-io/radar')
    expect(expandedHtml).toContain('abcdef1')

    const drawerHtml = renderToStaticMarkup(
      <WorkloadView kind="deployments" group="apps" namespace="shop" name="web" resource={deployment} expanded={false} workloadSource={readyState} onBack={() => {}} />,
    )
    expect(drawerHtml).toContain('skyhook-io/radar')
    expect(drawerHtml).toContain('abcdef1')
    expect(drawerHtml).toMatch(/<button[^>]*aria-expanded="true"[^>]*>[^]*?Source<\/span>/)
  })

  it('renders in Job and CronJob views (expanded and drawer)', () => {
    const jobHtml = renderToStaticMarkup(
      <WorkloadView kind="jobs" group="batch" namespace="shop" name="migrate" resource={job} workloadSource={readyState} onBack={() => {}} />,
    )
    expect(jobHtml).toContain('skyhook-io/radar')
    expect(jobHtml).toContain('abcdef1')

    const cronExpandedHtml = renderToStaticMarkup(
      <WorkloadView kind="cronjobs" group="batch" namespace="shop" name="nightly" resource={cronJob} workloadSource={readyState} onBack={() => {}} />,
    )
    expect(cronExpandedHtml).toContain('skyhook-io/radar')
    expect(cronExpandedHtml).toContain('abcdef1')

    const cronDrawerHtml = renderToStaticMarkup(
      <WorkloadView kind="cronjobs" group="batch" namespace="shop" name="nightly" resource={cronJob} expanded={false} workloadSource={readyState} onBack={() => {}} />,
    )
    expect(cronDrawerHtml).toContain('skyhook-io/radar')
    expect(cronDrawerHtml).toContain('abcdef1')
  })

  it('places Source directly after Status and before Policy / Vulnerabilities / Strategy in drawer mode', () => {
    const drawerHtml = renderToStaticMarkup(
      <WorkloadView
        kind="deployments"
        group="apps"
        namespace="shop"
        name="web"
        resource={deployment}
        expanded={false}
        workloadSource={readyState}
        onBack={() => {}}
        rendererOverrides={{
          WorkloadRenderer: (props) => (
            <WorkloadRenderer
              {...props}
              policyData={{
                evaluated: true,
                status: 'ok',
                liveUpdates: true,
                counts: { pass: 1, fail: 0, warn: 0, error: 0, skip: 0 },
                findings: [],
              }}
              vulnerabilitySection={<Section title="Vulnerabilities"><div>0 CVEs</div></Section>}
            />
          ),
        }}
      />,
    )

    const statusIdx = drawerHtml.indexOf('>Status<')
    const sourceIdx = drawerHtml.indexOf('>Source<')
    const policyIdx = drawerHtml.indexOf('>Policy<')
    const vulnIdx = drawerHtml.indexOf('>Vulnerabilities<')
    const strategyIdx = drawerHtml.indexOf('>Strategy<')

    expect(statusIdx).toBeGreaterThan(-1)
    expect(sourceIdx).toBeGreaterThan(statusIdx)
    expect(policyIdx).toBeGreaterThan(sourceIdx)
    expect(vulnIdx).toBeGreaterThan(policyIdx)
    expect(strategyIdx).toBeGreaterThan(vulnIdx)

    const jobDrawerHtml = renderToStaticMarkup(
      <WorkloadView kind="jobs" group="batch" namespace="shop" name="migrate" resource={job} expanded={false} workloadSource={readyState} onBack={() => {}} />,
    )
    expect(jobDrawerHtml.indexOf('>Source<')).toBeGreaterThan(jobDrawerHtml.indexOf('>Status<'))
    expect(jobDrawerHtml.indexOf('>Configuration<')).toBeGreaterThan(jobDrawerHtml.indexOf('>Source<'))

    const cronDrawerHtml = renderToStaticMarkup(
      <WorkloadView kind="cronjobs" group="batch" namespace="shop" name="nightly" resource={cronJob} expanded={false} workloadSource={readyState} onBack={() => {}} />,
    )
    expect(cronDrawerHtml.indexOf('>Source<')).toBeGreaterThan(cronDrawerHtml.indexOf('>Schedule<'))
    expect(cronDrawerHtml.indexOf('>Configuration<')).toBeGreaterThan(cronDrawerHtml.indexOf('>Source<'))

    const replicaSet = {
      apiVersion: 'apps/v1',
      kind: 'ReplicaSet',
      metadata: { name: 'web-abc', namespace: 'shop' },
      spec: { replicas: 1, selector: { matchLabels: { app: 'web' } } },
      status: { readyReplicas: 1, replicas: 1 },
    }
    const rsDrawerHtml = renderToStaticMarkup(
      <WorkloadView kind="replicasets" group="apps" namespace="shop" name="web-abc" resource={replicaSet} expanded={false} workloadSource={readyState} onBack={() => {}} />,
    )
    expect(rsDrawerHtml.indexOf('>Source<')).toBeGreaterThan(rsDrawerHtml.indexOf('>Status<'))
    expect(rsDrawerHtml.indexOf('>Selector<')).toBeGreaterThan(rsDrawerHtml.indexOf('>Source<'))

    const rollout = {
      apiVersion: 'argoproj.io/v1alpha1',
      kind: 'Rollout',
      metadata: { name: 'web-rollout', namespace: 'shop' },
      spec: { replicas: 1, strategy: { canary: {} } },
      status: { phase: 'Healthy', availableReplicas: 1 },
    }
    const rolloutDrawerHtml = renderToStaticMarkup(
      <WorkloadView kind="rollouts" group="argoproj.io" namespace="shop" name="web-rollout" resource={rollout} expanded={false} workloadSource={readyState} onBack={() => {}} />,
    )
    expect(rolloutDrawerHtml.indexOf('>Source<')).toBeGreaterThan(rolloutDrawerHtml.indexOf('>Status<'))
    expect(rolloutDrawerHtml.indexOf('>Strategy<')).toBeGreaterThan(rolloutDrawerHtml.indexOf('>Source<'))

    const workflow = {
      apiVersion: 'argoproj.io/v1alpha1',
      kind: 'Workflow',
      metadata: { name: 'build-1', namespace: 'shop' },
      spec: { arguments: { parameters: [{ name: 'env', value: 'prod' }] } },
      status: { phase: 'Running' },
    }
    const workflowDrawerHtml = renderToStaticMarkup(
      <WorkloadView kind="workflows" group="argoproj.io" namespace="shop" name="build-1" resource={workflow} expanded={false} workloadSource={readyState} onBack={() => {}} />,
    )
    expect(workflowDrawerHtml.indexOf('>Source<')).toBeGreaterThan(workflowDrawerHtml.indexOf('>Status<'))
    expect(workflowDrawerHtml.indexOf('>Arguments (1)<')).toBeGreaterThan(workflowDrawerHtml.indexOf('>Source<'))
  })

  it('keeps expanded Deployment placement inside the Runtime card above Pods', () => {
    const expandedHtml = renderToStaticMarkup(
      <WorkloadView kind="deployments" group="apps" namespace="shop" name="web" resource={deployment} workloadSource={readyState} onBack={() => {}} />,
    )
    const runtimeIdx = expandedHtml.indexOf('>Runtime<')
    const sourceIdx = expandedHtml.indexOf('>Source<', runtimeIdx)
    const podsIdx = expandedHtml.indexOf('>Pods<', runtimeIdx)
    expect(runtimeIdx).toBeGreaterThan(-1)
    expect(sourceIdx).toBeGreaterThan(runtimeIdx)
    expect(podsIdx).toBeGreaterThan(sourceIdx)
  })
})
