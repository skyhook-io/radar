import { describe, expect, it } from 'vitest'
import type { ImageSourceSuspect, WorkloadImageSource, WorkloadSourceResponse } from '../types/workload-source'
import {
  appCodeChangesFromEvents,
  codeSetter,
  codeSetterDisplay,
  codeSideUnknownText,
  imageMatchesTemplate,
  normalizeImageRef,
  showTagsAsVersion,
  tagIsCommit,
  tagsAreCommits,
  compareCommits,
  compareEnvironments,
  envCommitLabel,
  summarizeEnv,
  unknownReasonLabel,
  type AppCodeEnvInput,
  type AppCodeWorkloadRead,
} from './app-code'

const SHA_A = 'a'.repeat(40)
const SHA_B = 'b'.repeat(40)
const REPO = 'https://github.com/acme/api'

function row(over: Partial<WorkloadImageSource> & { revision?: string; repo?: string; suspect?: ImageSourceSuspect }): WorkloadImageSource {
  const { revision, repo = REPO, suspect, ...rest } = over
  return {
    container: 'app',
    kind: 'container',
    image: 'ghcr.io/acme/api:1',
    digest: 'sha256:' + (revision ?? 'x').padEnd(64, '0').slice(0, 64),
    pods: 1,
    provenance: 'read',
    source: revision
      ? { revision: { value: revision, from: 'oci-label', suspect }, repository: repo ? { value: repo, from: 'oci-label' } : undefined }
      : {},
    ...rest,
  }
}

function source(name: string, images: WorkloadImageSource[], templateContainers?: string[]): WorkloadSourceResponse {
  return {
    workload: { group: 'apps', kind: 'Deployment', namespace: 'ns', name },
    observedAt: '2026-11-29T00:00:00Z',
    images,
    templateContainers,
  }
}

function ready(name: string, images: WorkloadImageSource[], templateContainers?: string[]): AppCodeWorkloadRead {
  return { workload: { kind: 'Deployment', group: 'apps', namespace: 'ns', name }, status: 'ready', source: source(name, images, templateContainers) }
}

function env(appKey: string, envName: string, workloads: AppCodeWorkloadRead[], extra: Partial<AppCodeEnvInput> = {}) {
  return summarizeEnv({ appKey, env: envName, workloads, ...extra })
}

describe('compareCommits', () => {
  const SHA256_A = 'a'.repeat(64)
  const SHA256_B = 'b'.repeat(64)

  it('compares full SHAs on their own', () => {
    expect(compareCommits({ revision: SHA_A }, { revision: SHA_A })).toBe('same')
    expect(compareCommits({ revision: SHA_A }, { revision: SHA_B })).toBe('differs')
    expect(compareCommits({ revision: SHA256_A }, { revision: SHA256_A })).toBe('same')
    expect(compareCommits({ revision: SHA256_A }, { revision: SHA256_B })).toBe('differs')
  })
  it('needs the same repository to call a short prefix the same', () => {
    expect(compareCommits({ revision: SHA_A.slice(0, 7), repository: REPO }, { revision: SHA_A, repository: `${REPO}.git` })).toBe('same')
    expect(compareCommits({ revision: SHA_A.slice(0, 7) }, { revision: SHA_A })).toBe('unknown')
    expect(compareCommits({ revision: 'aaaaaaa' }, { revision: 'bbbbbbb' })).toBe('differs')
    expect(compareCommits({ revision: SHA256_A.slice(0, 7), repository: REPO }, { revision: SHA256_A, repository: REPO })).toBe('same')
    expect(compareCommits({ revision: SHA256_A.slice(0, 7) }, { revision: SHA256_A })).toBe('unknown')
  })
  it('links and compares 64-hex SHA-256 commits across environments and recognises SHA-256 commit tags', () => {
    const staging = env('s', 'staging', [ready('api', [row({ revision: SHA256_A })])])
    const prod = env('p', 'prod', [ready('api', [row({ revision: SHA256_B })])])
    const [cmp] = compareEnvironments([staging, prod], 's')
    expect(cmp.verdict).toBe('differs')
    expect(cmp.compareUrl).toBe(`${REPO}/compare/${SHA256_B}..${SHA256_A}`)
    expect(tagIsCommit(SHA256_A, [{ revision: SHA256_A, repository: REPO }])).toBe(true)
    expect(showTagsAsVersion([SHA256_A], { ...staging, status: 'loading' })).toBe(false)
  })
})

describe('summarizeEnv', () => {
  it('ignores injected sidecars, rows without a digest, and suspect revisions', () => {
    const e = env('prod', 'prod', [
      ready('api', [
        row({ revision: SHA_A }),
        row({ container: 'istio-proxy', revision: SHA_B, repo: 'https://github.com/istio/proxy' }),
        row({ revision: SHA_B, digest: undefined }),
        row({ container: 'worker', revision: SHA_B, suspect: 'may_be_inherited' }),
      ], ['app', 'worker']),
    ])
    expect(e.commits).toEqual([{ revision: SHA_A, repository: REPO }])
    expect(e.workloads[0].unknownContainers.map((c) => c.container)).toEqual(['worker'])
    expect(e.status).toBe('partial')
    expect(envCommitLabel(e)).toBe('aaaaaaa')
  })

  it('counts regular containers and native sidecars, never init containers, when the template is unreadable', () => {
    const e = env('prod', 'prod', [ready('api', [
      row({ revision: SHA_A }),
      row({ container: 'proxy', kind: 'sidecar', revision: SHA_B }),
      row({ container: 'migrate', kind: 'init', revision: 'c'.repeat(40) }),
    ])])
    expect(e.commits.map((c) => c.revision)).toEqual([SHA_A, SHA_B])
  })

  it('reports tag-only images as unknown, never as a commit', () => {
    const e = env('prod', 'prod', [ready('api', [{ ...row({}), source: { revisionCandidate: { value: SHA_A, from: 'image-tag' } } }])])
    expect(e.status).toBe('unknown')
    expect(envCommitLabel(e)).toBeNull()
  })

  it('does not claim same code across different digests when label revision lacks a build timestamp', () => {
    const staging = env('s', 'staging', [ready('api', [
      row({ digest: 'sha256:' + '1'.repeat(64), platform: 'linux/amd64', revision: SHA_A, suspect: 'no_build_timestamp' }),
    ])])
    const prod = env('p', 'prod', [ready('api', [
      row({ digest: 'sha256:' + '2'.repeat(64), platform: 'linux/amd64', revision: SHA_A, suspect: 'no_build_timestamp' }),
    ])])
    const [cmp] = compareEnvironments([staging, prod], 's')
    expect(cmp.verdict).toBe('unknown')
    expect(staging.workloads[0].unknownReasons).toEqual([{ container: 'app', reason: 'no_build_timestamp' }])
    expect(unknownReasonLabel('no_build_timestamp')).toBe('image has no build timestamp to verify its commit label')
  })

  it('shows a count while a rollout runs two commits', () => {
    const e = env('prod', 'prod', [ready('api', [row({ revision: SHA_A }), row({ revision: SHA_B })])])
    expect(envCommitLabel(e)).toBe('2 commits')
  })
})

describe('compareEnvironments', () => {
  it('says Differs with a compare link from the other environment to the viewed one', () => {
    const staging = env('s', 'staging', [ready('api-staging', [row({ revision: SHA_A })])])
    const prod = env('p', 'prod', [ready('api-prod', [row({ revision: SHA_B })])])
    const [cmp] = compareEnvironments([staging, prod], 's', new Set(['staging', 'prod']))
    expect(cmp.verdict).toBe('differs')
    expect(cmp.compareUrl).toBe(`${REPO}/compare/${SHA_B}..${SHA_A}`)
  })

  it('says Same only when every paired workload matches', () => {
    const a = env('s', 'staging', [ready('api', [row({ revision: SHA_A })])])
    const b = env('p', 'prod', [ready('api', [row({ revision: SHA_A })])])
    expect(compareEnvironments([a, b], 's')[0].verdict).toBe('same')
  })

  it('never says Same with an unpaired workload, an unreadable side or an incomplete environment', () => {
    const a = env('s', 'staging', [ready('api', [row({ revision: SHA_A })]), ready('worker', [row({ container: 'w', revision: SHA_B })])])
    const b = env('p', 'prod', [ready('api', [row({ revision: SHA_A })])])
    expect(compareEnvironments([a, b], 's')[0].verdict).toBe('unknown')

    const denied = env('d', 'prod', [{ workload: { kind: 'Deployment', namespace: 'prod', name: 'api' }, status: 'unreadable' }])
    expect(compareEnvironments([b, denied], 'p')[0].verdict).toBe('unknown')

    const partial = env('p2', 'prod', [ready('api', [row({ revision: SHA_A })])], { complete: false })
    expect(compareEnvironments([b, partial], 'p')[0].verdict).toBe('unknown')
  })

  it('keeps a no-metadata sidecar out of reason lines, and checks its digest across environments', () => {
    const proxy = (digest: string, reason = 'no_source_metadata') => ({ ...row({ container: 'proxy' }), digest, platform: 'linux/amd64', unknown: { reason } })
    const a = env('s', 'staging', [ready('api', [row({ revision: SHA_A }), proxy('sha256:1')], ['app', 'proxy'])])
    const b = env('p', 'prod', [ready('api', [row({ revision: SHA_A }), proxy('sha256:1')], ['app', 'proxy'])])
    const c = env('q', 'qa', [ready('api', [row({ revision: SHA_A }), proxy('sha256:2')], ['app', 'proxy'])])
    expect(compareEnvironments([a, b], 's')[0].verdict).toBe('same')
    expect(compareEnvironments([a, c], 's')[0].verdict).toBe('unknown')
    expect(a.status).toBe('known')
    expect(a.workloads[0].unknownReasons).toEqual([])
    expect(c.workloads[0].unknownReasons).toEqual([])

    const locked = (appKey: string, digest: string) => env(appKey, appKey, [ready('api', [row({ revision: SHA_A }), proxy(digest, 'registry_auth_required')], ['app', 'proxy'])])
    expect(compareEnvironments([locked('s', 'sha256:1'), locked('p', 'sha256:1')], 's')[0].verdict).toBe('same')
    expect(compareEnvironments([locked('s', 'sha256:1'), locked('q', 'sha256:2')], 's')[0].verdict).toBe('unknown')
  })

  it('does not quiet a sidecar that names a repository, or whose build info could not be read', () => {
    const side = (digest: string, extra: object) => ({ ...row({ container: 'worker' }), digest, platform: 'linux/amd64', ...extra })
    const named = (appKey: string, digest: string) => env(appKey, appKey, [ready('api', [row({ revision: SHA_A }), side(digest, { source: { repository: { value: REPO, from: 'oci-label' } } })], ['app', 'worker'])])
    expect(compareEnvironments([named('s', 'sha256:1'), named('p', 'sha256:2')], 's')[0].verdict).toBe('unknown')
    expect(named('s', 'sha256:1').workloads[0].unknownReasons).toEqual([{ container: 'worker', reason: 'no_commit_recorded' }])
    const unread = (appKey: string, digest: string) => env(appKey, appKey, [ready('api', [row({ revision: SHA_A }), side(digest, { provenance: 'unreadable', unknown: { reason: 'no_source_metadata' } })], ['app', 'worker'])])
    expect(compareEnvironments([unread('s', 'sha256:1'), unread('p', 'sha256:2')], 's')[0].verdict).toBe('unknown')
  })

  it('keeps the reason when no container of the workload has a commit', () => {
    const only = env('s', 'staging', [ready('api', [{ ...row({}), unknown: { reason: 'no_source_metadata' } }])])
    expect(only.workloads[0].unknownReasons).toEqual([{ container: 'app', reason: 'no_source_metadata' }])
  })

  it('names the differing workloads of a multi-workload app, relative to the viewed environment', () => {
    const viewed = env('s', 'staging', [ready('api', [row({ revision: SHA_A })]), ready('worker', [row({ container: 'w', revision: SHA_A })])])
    const prod = env('p', 'prod', [ready('api', [row({ revision: SHA_A })]), ready('worker', [row({ container: 'w', revision: SHA_B })])])
    const qa = env('q', 'qa', [ready('api', [row({ revision: SHA_A })]), ready('worker', [row({ container: 'w', revision: SHA_A })])])
    const cmps = compareEnvironments([viewed, prod, qa], 's')
    expect(cmps.map((c) => [c.env.env, c.verdict])).toEqual([['prod', 'differs'], ['qa', 'same']])
    expect(cmps[0].workloads.find((w) => w.name === 'worker')?.verdict).toBe('differs')
  })

  it('renders an em-dash commit label for an unreadable environment', () => {
    const denied = env('d', 'prod', [{ workload: { kind: 'Deployment', namespace: 'prod', name: 'api' }, status: 'unreadable' }])
    expect(envCommitLabel(denied)).toBe('—')
  })
})

describe('appCodeChangesFromEvents', () => {
  const event = (over: Record<string, unknown>) => ({
    id: 'e1',
    timestamp: '2026-11-22T23:13:00Z',
    kind: 'Deployment',
    apiVersion: 'apps/v1',
    namespace: 'prod',
    name: 'api',
    reason: 'RunningCodeChanged',
    diff: {
      fields: [{
        path: 'running.app',
        oldValue: [{ digest: 'r@sha256:1', revision: { value: SHA_A.toUpperCase() } }, { digest: 'r@sha256:0', omittedOld: 2 }],
        newValue: { digest: 'r@sha256:2', revision: { value: SHA_B }, repository: { value: REPO }, transition: 'rolled_back' },
      }],
    },
    ...over,
  })

  it('keeps every old side, the omitted count and the rollback flag', () => {
    const [c] = appCodeChangesFromEvents([event({})], [{ kind: 'Deployment', group: 'apps', namespace: 'prod', name: 'api' }])
    expect(c.container).toBe('app')
    expect(c.from.map((s) => s.revision)).toEqual([SHA_A, undefined])
    expect(c.omittedFrom).toBe(2)
    expect(c.to).toMatchObject({ revision: SHA_B, repository: REPO })
    expect(c.rolledBack).toBe(true)
  })

  it('parses ordinary changes with omitted transition and tag-only rebuilt rows with omitted digest', () => {
    const [c] = appCodeChangesFromEvents([event({
      diff: {
        fields: [{
          path: 'running.app',
          oldValue: [{ image: 'ghcr.io/acme/api:v1', unknown: 'not_resolved' }],
          newValue: { image: 'ghcr.io/acme/api:v2', unknown: 'not_resolved', reconstructed: true },
        }],
      },
    })], [{ kind: 'Deployment', group: 'apps', namespace: 'prod', name: 'api' }])
    expect(c.rolledBack).toBe(false)
    expect(c.reconstructed).toBe(true)
    expect(c.from[0]).toEqual({ digest: undefined, image: 'ghcr.io/acme/api:v1', repository: undefined, revision: undefined, unknown: 'not_resolved' })
    expect(c.to).toEqual({ digest: undefined, image: 'ghcr.io/acme/api:v2', repository: undefined, revision: undefined, unknown: 'not_resolved' })
  })

  it('matches workloads by group, kind, namespace and name only', () => {
    const wl = [{ kind: 'Deployment', group: 'apps', namespace: 'prod', name: 'api' }]
    expect(appCodeChangesFromEvents([event({ name: 'other' })], wl)).toHaveLength(0)
    expect(appCodeChangesFromEvents([event({ apiVersion: 'example.io/v1' })], wl)).toHaveLength(0)
    expect(appCodeChangesFromEvents([event({ reason: 'Updated' })], wl)).toHaveLength(0)
  })
})

describe('unreadable environments', () => {
  it('says the viewer was refused only when every failed read was a denial', () => {
    const ref = { kind: 'Deployment', namespace: 'prod', name: 'api' }
    expect(env('d', 'prod', [{ workload: ref, status: 'unreadable', denied: true }]).denied).toBe(true)
    expect(env('e', 'prod', [{ workload: ref, status: 'unreadable', denied: false }]).denied).toBe(false)
  })
})

describe('evidence gaps', () => {
  it('does not call a container the same when one of its running images hides its commit', () => {
    const a = env('s', 'staging', [ready('api', [row({ revision: SHA_A }), { ...row({}), digest: 'sha256:other' }])])
    const b = env('p', 'prod', [ready('api', [row({ revision: SHA_A })])])
    expect(a.status).toBe('partial')
    expect(compareEnvironments([a, b], 's')[0].verdict).toBe('unknown')
  })

  it('counts declared native sidecars when an older Radar sends no template', () => {
    const a = env('s', 'staging', [ready('api', [row({ revision: SHA_A }), row({ container: 'agent', kind: 'sidecar', revision: SHA_A })])])
    const b = env('p', 'prod', [ready('api', [row({ revision: SHA_A }), row({ container: 'agent', kind: 'sidecar', revision: SHA_B })])])
    expect(compareEnvironments([a, b], 's')[0].verdict).toBe('differs')
  })

  it('leaves duplicate workload names unpaired instead of picking one', () => {
    const a = env('s', 'staging', [ready('api', [row({ revision: SHA_A })]), ready('api', [row({ revision: SHA_B })])])
    const b = env('p', 'prod', [ready('api', [row({ revision: SHA_B })])])
    expect(compareEnvironments([a, b], 's')[0].verdict).toBe('unknown')
  })
})

describe('round-two evidence rules', () => {
  it('an image without a digest blocks Same but not a proven difference', () => {
    const pending = { ...row({ revision: SHA_B }), digest: undefined }
    const a = env('s', 'staging', [ready('api', [row({ revision: SHA_A }), pending])])
    const same = env('p', 'prod', [ready('api', [row({ revision: SHA_A })])])
    const other = env('q', 'qa', [ready('api', [row({ revision: SHA_B })])])
    expect(compareEnvironments([a, same], 's')[0].verdict).toBe('unknown')
    expect(compareEnvironments([a, other], 's')[0].verdict).toBe('differs')
  })

  it('a running image with a hidden commit blocks both Same and Differs', () => {
    const hidden = { ...row({}), digest: 'sha256:hidden' }
    const a = env('s', 'staging', [ready('api', [row({ revision: SHA_A }), hidden])])
    const b = env('p', 'prod', [ready('api', [row({ revision: SHA_B })])])
    expect(compareEnvironments([a, b], 's')[0].verdict).toBe('unknown')
  })

  it('compares commit-less images by digest and platform', () => {
    const img = (platform: string) => ({ ...row({ container: 'proxy' }), digest: 'sha256:index', platform, unknown: { reason: 'registry_auth_required' } })
    const a = env('s', 'staging', [ready('api', [row({ revision: SHA_A }), img('linux/amd64')], ['app', 'proxy'])])
    const b = env('p', 'prod', [ready('api', [row({ revision: SHA_A }), img('linux/arm64')], ['app', 'proxy'])])
    expect(compareEnvironments([a, b], 's')[0].verdict).toBe('unknown')
  })

  it('offers no single compare link when two containers differ', () => {
    const a = env('s', 'staging', [ready('api', [row({ revision: SHA_A }), row({ container: 'worker', revision: SHA_A })], ['app', 'worker'])])
    const b = env('p', 'prod', [ready('api', [row({ revision: SHA_B }), row({ container: 'worker', revision: SHA_B })], ['app', 'worker'])])
    const [cmp] = compareEnvironments([a, b], 's')
    expect(cmp.verdict).toBe('differs')
    expect(cmp.compareUrl).toBeUndefined()
  })

  it('a stale refresh blocks both Same and Differs', () => {
    const sameStale = env('s', 'staging', [ready('api', [row({ revision: SHA_A })])], { stale: true })
    const sameFresh = env('p', 'prod', [ready('api', [row({ revision: SHA_A })])])
    expect(compareEnvironments([sameStale, sameFresh], 's')[0].verdict).toBe('unknown')

    const diffFresh = env('s', 'staging', [ready('api', [row({ revision: SHA_A })])])
    const diffStale = env('p', 'prod', [ready('api', [row({ revision: SHA_B })])], { stale: true })
    const [cmp] = compareEnvironments([diffFresh, diffStale], 's')
    expect(cmp.verdict).toBe('unknown')
    expect(cmp.compareUrl).toBeUndefined()
    expect(cmp.workloads[0].verdict).toBe('unknown')
    expect(diffStale.stale).toBe(true)
  })
})

it('never matches commit-less images whose platform is unknown', () => {
  const img = { ...row({ container: 'proxy' }), digest: 'sha256:index', platformAssumed: true, unknown: { reason: 'registry_auth_required' } }
  const a = env('s', 'staging', [ready('api', [row({ revision: SHA_A }), img], ['app', 'proxy'])])
  const b = env('p', 'prod', [ready('api', [row({ revision: SHA_A }), img], ['app', 'proxy'])])
  expect(compareEnvironments([a, b], 's')[0].verdict).toBe('unknown')
})

describe('tags that are commits', () => {
  it('matches a short or full SHA tag to a verified commit, and nothing else', () => {
    const commits = [{ revision: SHA_A, repository: REPO }]
    expect(tagIsCommit('aaaaaaa', commits)).toBe(true)
    expect(tagIsCommit(SHA_A, commits)).toBe(true)
    expect(tagIsCommit('v1.2.3', commits)).toBe(false)
    expect(tagIsCommit('bbbbbbb', commits)).toBe(false)
    const e = env('s', 'staging', [ready('api', [row({ revision: SHA_A })])])
    expect(tagsAreCommits(['aaaaaaa'], e)).toBe(true)
    expect(tagsAreCommits(['aaaaaaa', 'v2'], e)).toBe(false)
    expect(tagsAreCommits([], e)).toBe(false)
  })
})

describe('codeSideUnknownText', () => {
  it('names a registry failure before an unverified tag or label', () => {
    expect(codeSideUnknownText({ unknown: 'rate_limited', unverified: { value: '3bddd44', suspect: 'tag_only' } })).toBe('registry rate-limited')
    expect(codeSideUnknownText({ unknown: 'no_source_metadata', unverified: { value: '3bddd44', suspect: 'tag_only' } })).toBe('only a tag, unverified')
    expect(codeSideUnknownText({ revision: 'a'.repeat(40) })).toBeNull()
  })
})

describe('showTagsAsVersion', () => {
  const loading = summarizeEnv({ appKey: 'a', env: 'prod', workloads: [{ workload: { kind: 'Deployment', namespace: 'p', name: 'api' }, status: 'loading' }] })
  it('waits for the code while every tag looks like a SHA, and shows other tags at once', () => {
    expect(showTagsAsVersion(['3bddd44'], loading)).toBe(false)
    expect(showTagsAsVersion(['v1.2.0', '3bddd44'], loading)).toBe(true)
    expect(showTagsAsVersion(['3bddd44'], undefined)).toBe(true)
    expect(showTagsAsVersion([], loading)).toBe(false)
  })
})

describe('running since', () => {
  const row = (container: string, since?: string) => ({
    container, kind: 'container' as const, image: 'r/api:1', digest: `sha256:${container}`, platform: 'linux/amd64', pods: 1, provenance: 'read' as const,
    source: { revision: { value: 'a'.repeat(40), from: 'provenance' as const } }, ...(since ? { runningSince: since } : {}),
  })
  const env = (rows: ReturnType<typeof row>[]) => summarizeEnv({ appKey: 'a', env: 'prod', workloads: [{ workload: { kind: 'Deployment', namespace: 'p', name: 'api' }, status: 'ready', source: { workload: { group: 'apps', kind: 'Deployment', namespace: 'p', name: 'api' }, observedAt: '', images: rows } }] })
  it('dates a commit from when its last image started, and not at all when one image does not say', () => {
    expect(env([row('a', '2026-11-20T10:00:00Z'), row('b', '2026-11-21T10:00:00Z')]).commits[0].since).toBe('2026-11-21T10:00:00Z')
    expect(env([row('a', '2026-11-20T10:00:00Z'), row('b')]).commits[0].since).toBeUndefined()
  })
  it('reads an approximate rebuilt time from the new side', () => {
    const changes = appCodeChangesFromEvents([{
      id: 'e', timestamp: '2026-11-20T10:00:00Z', kind: 'Deployment', apiVersion: 'apps/v1', namespace: 'p', name: 'api', reason: 'RunningCodeChanged',
      diff: { fields: [{ path: 'running.app', oldValue: [{ image: 'r/api:v1' }], newValue: { image: 'r/api:v2', reconstructed: true, approximateTime: true } }] },
    }], [{ kind: 'Deployment', group: 'apps', namespace: 'p', name: 'api' }])
    expect(changes[0].approximateTime).toBe(true)
    expect(changes[0].reconstructed).toBe(true)
  })
})

describe('codeSetter and codeSetterDisplay', () => {
  it('maps known and arbitrary field managers to client labels and flags outside-manager edits', () => {
    // Both Argo CD manager names resolve as Argo CD.
    for (const mgr of ['argocd-controller', 'argocd-application-controller']) {
      const s = codeSetter(mgr)!
      expect(s).toEqual({ manager: mgr, by: 'argocd', client: 'Argo CD' })
      expect(codeSetterDisplay(s, 'argocd')).toEqual({ text: 'image set by Argo CD', outsideManager: false })
      expect(codeSetterDisplay(s, 'flux')).toEqual({ text: 'image set outside Flux (Argo CD)', outsideManager: true })
      expect(codeSetterDisplay(s)).toEqual({ text: 'image set by Argo CD', outsideManager: false })
    }

    // Flux controllers resolve as Flux.
    for (const mgr of ['kustomize-controller', 'helm-controller']) {
      const s = codeSetter(mgr)!
      expect(s).toEqual({ manager: mgr, by: 'flux', client: 'Flux' })
      expect(codeSetterDisplay(s, 'fluxcd')).toEqual({ text: 'image set by Flux', outsideManager: false })
      expect(codeSetterDisplay(s, 'argocd')).toEqual({ text: 'image set outside Argo CD (Flux)', outsideManager: true })
    }

    // Any client other than the GitOps manager is flagged in amber as outside <Manager> (<client>).
    const cases: Array<[string, string, string]> = [
      ['kubectl-set', 'kubectl', 'kubectl'],
      ['kubectl-patch', 'kubectl', 'kubectl'],
      ['kubectl-edit', 'kubectl', 'kubectl'],
      ['kubectl-replace', 'kubectl', 'kubectl'],
      ['helm', 'helm', 'helm'],
      ['k9s', 'other', 'k9s'],
      ['radar', 'radar', 'Radar'],
      ['kubectl-radar', 'radar', 'Radar'],
      ['my-operator', 'other', 'my-operator'],
    ]
    for (const [raw, by, client] of cases) {
      const s = codeSetter(raw)!
      expect(s).toEqual({ manager: raw, by, client })
      expect(codeSetterDisplay(s, 'argocd')).toEqual({ text: `image set outside Argo CD (${client})`, outsideManager: true })
      expect(codeSetterDisplay(s, 'fluxcd')).toEqual({ text: `image set outside Flux (${client})`, outsideManager: true })
      expect(codeSetterDisplay(s)).toEqual({ text: `image set by ${client}`, outsideManager: false })
    }

    // kubectl-client-side-apply is ambiguous under Argo CD (older Argo CD versions
    // record client-side apply under that manager), but stays outside under Flux
    // and plain under no manager.
    const csa = codeSetter('kubectl-client-side-apply')!
    expect(csa).toEqual({ manager: 'kubectl-client-side-apply', by: 'kubectl', client: 'kubectl' })
    expect(codeSetterDisplay(csa, 'argocd')).toEqual({ text: 'image set by kubectl apply', outsideManager: false })
    expect(codeSetterDisplay(csa, 'fluxcd')).toEqual({ text: 'image set outside Flux (kubectl)', outsideManager: true })
    expect(codeSetterDisplay(csa)).toEqual({ text: 'image set by kubectl', outsideManager: false })

    expect(codeSetter(undefined)).toBeUndefined()
    expect(codeSetter('')).toBeUndefined()
  })
})

describe('normalizeImageRef and imageMatchesTemplate', () => {
  it('canonicalizes Docker Hub short names and aliases', () => {
    expect(normalizeImageRef('nginx:1.25')).toBe('docker.io/library/nginx:1.25')
    expect(normalizeImageRef('docker.io/library/nginx:1.25')).toBe('docker.io/library/nginx:1.25')
    expect(normalizeImageRef('index.docker.io/library/nginx:1.25')).toBe('docker.io/library/nginx:1.25')
    expect(normalizeImageRef('docker.io/nginx:1.25')).toBe('docker.io/library/nginx:1.25')
    expect(normalizeImageRef('nginx')).toBe('docker.io/library/nginx:latest')
    expect(normalizeImageRef('acme/api:v1-RC1')).toBe('docker.io/acme/api:v1-RC1')
    expect(normalizeImageRef('localhost:5000/app')).toBe('localhost:5000/app:latest')
  })

  it('strips webhook-pinned @sha256:... when template has none and honors template digests', () => {
    const shaA = 'sha256:' + 'a'.repeat(64)
    const shaB = 'sha256:' + 'b'.repeat(64)
    expect(imageMatchesTemplate(`ghcr.io/acme/api:v2@${shaA}`, '', 'ghcr.io/acme/api:v2')).toBe(true)
    expect(imageMatchesTemplate(`index.docker.io/library/nginx:1.25@${shaA}`, '', 'nginx:1.25')).toBe(true)
    expect(imageMatchesTemplate(`nginx:1.24@${shaA}`, '', 'nginx:1.25')).toBe(false)
    expect(imageMatchesTemplate('ghcr.io/acme/api:v1', `ghcr.io/acme/api@${shaA}`, `ghcr.io/acme/api@${shaA}`)).toBe(true)
    expect(imageMatchesTemplate(`nginx:1.25@${shaA}`, `docker.io/library/nginx@${shaA}`, `nginx:1.25@${shaB}`)).toBe(false)
  })
})
