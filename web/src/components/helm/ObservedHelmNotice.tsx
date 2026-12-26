import type { ReactNode } from 'react'
import { Info } from 'lucide-react'
import { Disclosure } from '@skyhook-io/k8s-ui/components/ui/Disclosure'
import { gapReasonText } from '@skyhook-io/k8s-ui/utils/read-actions'
import { SECRETS_NOT_COLLECTED_BODY, SECRETS_NOT_COLLECTED_TITLE } from '@skyhook-io/k8s-ui/utils/secret-collection'
import type { HelmInventoryResponse as HelmInventory } from '../../api/client'
import type { ObservedHelmReleaseDetail } from '../../types'

const TITLE = 'Built from labels and annotations, not Helm’s own records'

function Code({ children }: { children: string }) {
  return <code className="inline-block max-w-full rounded bg-theme-elevated px-1 font-mono text-xs [overflow-wrap:anywhere] text-theme-text-primary">{children}</code>
}

const AFFECTED: { heading: string; items: { term: ReactNode; detail?: ReactNode }[] }[] = [
  {
    heading: 'Where this comes from',
    items: [
      {
        term: <><Code>meta.helm.sh/release-name</Code> and <Code>meta.helm.sh/release-namespace</Code></>,
        detail: 'annotations name the release.',
      },
      { term: <Code>helm.sh/chart</Code>, detail: 'label gives the chart and version.' },
      { term: <Code>app.kubernetes.io/version</Code>, detail: 'label gives the app version.' },
    ],
  },
  {
    heading: 'Not shown',
    items: [
      { term: 'Status, revision and last update.', detail: 'A listed release may be failed or part-way through an upgrade.' },
      {
        term: 'History, compare, values, manifest, notes and hooks.',
        detail: 'Helm keeps these in the same Secrets. For a Flux-managed release, you’ll see the history Flux recorded if you can read its HelmRelease.',
      },
      { term: 'Install, upgrade, rollback and uninstall.', detail: 'Helm records each of them in those Secrets.' },
    ],
  },
  {
    heading: 'Not listed',
    items: [
      { term: 'Releases that failed before creating any object.' },
      { term: 'Releases with no object you can read.' },
      { term: <>Charts that deploy only CRDs from <Code>crds/</Code>.</>, detail: 'Helm doesn’t label those.' },
      { term: 'Releases whose objects all have a controller owner,', detail: 'as Helm operators arrange. Radar skips owned objects.' },
    ],
  },
  {
    heading: 'Can differ from Helm',
    items: [
      {
        term: 'A row is a claim, not proof.',
        detail: 'Anyone who can edit an object can set these annotations, so a listed release may not exist.',
      },
      {
        term: 'Objects kept after an uninstall',
        detail: <>can still show up as a release, for example with <Code>helm.sh/resource-policy: keep</Code>.</>,
      },
      {
        term: <>Charts without <Code>helm.sh/chart</Code></>,
        detail: <>show no chart or version. App version needs <Code>app.kubernetes.io/version</Code>.</>,
      },
      { term: 'A release can show a subchart as its chart', detail: 'if it’s named like one, or a subchart is all you can read.' },
      { term: 'Several charts on one release.', detail: 'If none matches the release name, Radar shows them all rather than pick one.' },
      { term: 'Object counts and health', detail: 'cover only what you can read, leaving out Secrets and kinds Radar isn’t watching.' },
    ],
  },
]

/** Where Helm's storage couldn't be read, for the opening sentence. */
function deniedScope(inventory: HelmInventory): string {
  const denied = inventory.storageDenied
  if (!denied || denied.extent === 'all') return 'Radar can’t read Helm’s release Secrets here'
  if (denied.extent === 'unknown') return 'Radar can’t read Helm’s release Secrets in some namespaces'
  const names = denied.names ?? []
  if (names.length > 0 && names.length <= 3) return `Radar can’t read Helm’s release Secrets in ${names.join(', ')}`
  return `Radar can’t read Helm’s release Secrets in ${denied.count} namespaces`
}

/** What the object read itself didn't reach, on top of what stamps can't say. */
function coverageSentence(coverage: HelmInventory['objectCoverage'], subject: string): string | null {
  const gaps = coverage?.gaps ?? []
  if (gaps.length === 0) return null
  const reasons = [...new Set(gaps.map((gap) => gapReasonText(gap.code)))]
  return `Some objects weren’t read (${reasons.join(', ')}), so ${subject} may be missing more than usual.`
}

function NoticeCard({ title = TITLE, children }: { title?: string; children: ReactNode }) {
  return (
    <section aria-label={title} className="mx-4 mt-4 rounded-xl border border-theme-border bg-theme-surface p-4 shadow-theme-sm [contain:inline-size]">
      <div className="flex items-start gap-3">
        <Info className="mt-0.5 h-4 w-4 shrink-0 text-accent" aria-hidden />
        <div className="min-w-0 flex-1">
          <h2 className="text-sm font-semibold text-theme-text-primary">{title}</h2>
          <div className="mt-1 text-sm text-theme-text-secondary">{children}</div>
        </div>
      </div>
    </section>
  )
}

/** The callout above a Helm list that isn't entirely from Helm's storage. */
// Radar not collecting Secrets is an admin's chart setting, so more access for
// the reader wouldn't help: the notice says so instead of how to get access.
export function ObservedHelmNotice({ inventory }: { inventory: HelmInventory }) {
  const coverage = coverageSentence(inventory.objectCoverage, 'this list')
  const mixed = inventory.releases.length > 0
  const notCollected = Boolean(inventory.storageNotCollected)
  return (
    <NoticeCard title={notCollected ? SECRETS_NOT_COLLECTED_TITLE : TITLE}>
      {notCollected ? (
        <p>
          {SECRETS_NOT_COLLECTED_BODY} Helm keeps its releases in Secrets, so this list comes from labels and annotations on deployed
          objects. It can miss releases, and a failed release can look fine.
        </p>
      ) : (
        <p>
          {deniedScope(inventory)}, so {mixed ? 'releases there come' : 'this list comes'} from labels and annotations on deployed
          objects. Those Secrets are the source of truth Helm itself uses, so this view can miss things, and a failed release can look fine.
        </p>
      )}
      {coverage && <p className="mt-1">{coverage}</p>}
      {inventory.storageProtectedNamespace && (
        <p className="mt-2">
          Radar protects its own namespace, <Code>{inventory.storageProtectedNamespace}</Code>. Even owners need to use Helm outside
          Radar to inspect release records there.
        </p>
      )}
      {!notCollected && (!inventory.storageProtectedNamespace || (inventory.storageDenied?.count ?? 0) > 1) && (
        <p className="mt-2">
          {inventory.storageProtectedNamespace ? 'In the other namespaces' : 'If Kubernetes denied the read'}, Helm needs get and list access to Secrets in the storage namespace. That opens every Secret there
          to whoever holds it. Without sign-in, that includes everyone who can open Radar.
        </p>
      )}
      <Disclosure summary="What’s affected" className="mt-3" summaryClassName="font-medium text-accent-text">
        <div className="mt-3 grid grid-cols-[repeat(auto-fit,minmax(15rem,1fr))] gap-x-8 gap-y-5 border-t border-theme-border pt-3">
          {AFFECTED.map(({ heading, items }) => (
            <section key={heading} aria-label={heading}>
              <h3 className="mb-2 font-semibold text-theme-text-primary">{heading}</h3>
              <ul className="space-y-2 text-xs leading-5">
                {items.map(({ term, detail }, index) => (
                  <li key={index}>
                    <span className="font-medium text-theme-text-primary">{term}</span>{detail && <> {detail}</>}
                  </li>
                ))}
              </ul>
            </section>
          ))}
        </div>
      </Disclosure>
    </NoticeCard>
  )
}

/** The drawer's short form: the list carries the detail. */
export function ObservedHelmDrawerNote({ coverage, notCollected, refreshFailed }: { coverage?: ObservedHelmReleaseDetail['objectCoverage']; notCollected?: boolean; refreshFailed?: boolean }) {
  const gaps = coverageSentence(coverage, 'this release')
  return (
    <NoticeCard title={notCollected ? SECRETS_NOT_COLLECTED_TITLE : TITLE}>
      {notCollected ? (
        <>
          {SECRETS_NOT_COLLECTED_BODY} Helm keeps this release in a Secret, so it comes from labels and annotations on its objects, and a
          failed release can look fine. Helm’s history, manifest, values and hooks aren’t available.
        </>
      ) : (
        <>
          Radar can’t read Helm’s release Secrets here, Helm’s source of truth, so this view can miss things, and a failed release can look
          fine. Helm’s history, manifest, values and hooks aren’t available.
        </>
      )}
      {gaps && <p className="mt-1">{gaps}</p>}
      {refreshFailed && <p className="mt-1">Radar couldn’t refresh this, so it shows the last read.</p>}
    </NoticeCard>
  )
}
