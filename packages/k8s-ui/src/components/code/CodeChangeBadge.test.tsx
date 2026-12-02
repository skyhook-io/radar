import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { CodeChangeBadge, CodeSetterNote } from './CodeChangeBadge'

const OLD = '8d2a797' + '0'.repeat(33)
const NEW = '3bddd44' + '0'.repeat(33)
const REPO = 'https://github.com/acme/api'

describe('CodeChangeBadge', () => {
  it('links both commits, strikes the old one, and ends with Compare', () => {
    const html = renderToStaticMarkup(
      <CodeChangeBadge from={[{ revision: OLD, repository: REPO }]} to={{ revision: NEW, repository: REPO }} />,
    )
    expect(html).toContain(`href="${REPO}/commit/${OLD}"`)
    expect(html).toContain(`href="${REPO}/commit/${NEW}"`)
    expect(html).toMatch(/line-through[^>]*>8d2a797</)
    expect(html).toMatch(/font-semibold[^>]*>3bddd44</)
    expect(html).toContain(`href="${REPO}/compare/${OLD}..${NEW}"`)
    expect(html.indexOf('8d2a797')).toBeLessThan(html.indexOf('Compare'))
    expect(html).toContain('aria-label="Code changed from 8d2a797 to 3bddd44"')
    // Links focus with a ring inside the clipped badge.
    expect(html.match(/focus-visible:ring-inset/g)).toHaveLength(3)
  })

  it('offers no Compare when older sides were recorded only as a count', () => {
    const html = renderToStaticMarkup(
      <CodeChangeBadge from={[{ revision: OLD, repository: REPO }]} omittedFrom={1} to={{ revision: NEW, repository: REPO }} />,
    )
    expect(html).toContain('>+1<')
    expect(html).not.toContain('Compare')
  })

  it('shows the first of several old sides with a count, and no Compare', () => {
    const html = renderToStaticMarkup(
      <CodeChangeBadge
        from={[{ revision: OLD, repository: REPO }, { digest: 'r@sha256:' + 'c'.repeat(64) }]}
        omittedFrom={2}
        to={{ revision: NEW, repository: REPO }}
      />,
    )
    expect(html).toContain('>+3<')
    expect(html).not.toContain('Compare')
  })

  it('names an unknown side by its image tag or short digest, muted and unlinked', () => {
    const tags = renderToStaticMarkup(
      <CodeChangeBadge from={[{ image: 'ghcr.io/acme/api:v41' }]} to={{ image: 'ghcr.io/acme/api:v42' }} />,
    )
    expect(tags).toContain('>v41<')
    expect(tags).toContain('>v42<')
    expect(tags).not.toContain('href=')
    const digest = renderToStaticMarkup(
      <CodeChangeBadge from={[{ revision: OLD, repository: REPO }]} to={{ digest: 'r@sha256:' + 'b'.repeat(64), unknown: 'rate_limited' }} />,
    )
    expect(digest).toContain('>bbbbbbbbbbbb<')
    expect(digest).not.toContain('Compare')
  })

  it('shows a tag-only new side as an unverified tag, with no Compare', () => {
    const html = renderToStaticMarkup(
      <CodeChangeBadge
        from={[{ revision: OLD, repository: REPO }]}
        to={{ digest: 'r@sha256:' + 'b'.repeat(64), unverified: { value: '3bddd44', suspect: 'tag_only' } }}
      />,
    )
    expect(html).toContain('>tag 3bddd44<')
    expect(html).toMatch(/text-theme-text-secondary[^>]*>tag 3bddd44</)
    expect(html).not.toContain('Compare')
  })

  it('shows Rolled back with old struck through, new commit, and Compare', () => {
    const html = renderToStaticMarkup(
      <CodeChangeBadge from={[{ revision: NEW, repository: REPO }]} to={{ revision: OLD, repository: REPO }} rolledBack />,
    )
    expect(html.match(/rolled back/gi)).toHaveLength(2) // aria-label + visible label
    expect(html).toContain('>Rolled back<')
    expect(html).toMatch(/line-through[^>]*>3bddd44</)
    expect(html).toMatch(/font-semibold[^>]*>8d2a797</)
    expect(html).toContain(`href="${REPO}/compare/${NEW}..${OLD}"`)
    expect(html).toContain('aria-label="Code rolled back from 3bddd44 to 8d2a797"')
  })

  it('adds digests when both sides would read the same (a rebuild)', () => {
    const html = renderToStaticMarkup(
      <CodeChangeBadge
        from={[{ revision: OLD, repository: REPO, digest: 'r@sha256:' + 'a'.repeat(64) }]}
        to={{ revision: OLD, repository: REPO, digest: 'r@sha256:' + 'b'.repeat(64) }}
      />,
    )
    expect(html).toContain('8d2a797 · aaaaaaaaaaaa')
    expect(html).toContain('8d2a797 · bbbbbbbbbbbb')
  })

  it('reads "started" when the container had no earlier image', () => {
    const html = renderToStaticMarkup(<CodeChangeBadge from={[]} to={{ revision: NEW, repository: REPO }} />)
    expect(html).toContain('>started<')
    expect(html).not.toContain('→')
  })
})

describe('CodeSetterNote', () => {
  it('says who set the image, and flags a kubectl edit on a GitOps app', () => {
    expect(renderToStaticMarkup(<CodeSetterNote setBy={{ manager: 'argocd-controller', by: 'argocd' }} />)).toContain('image set by Argo CD')
    expect(renderToStaticMarkup(<CodeSetterNote setBy={{ manager: 'kubectl-set', by: 'kubectl' }} gitops />)).toContain('image set with kubectl, not from Git')
    expect(renderToStaticMarkup(<CodeSetterNote setBy={{ manager: 'kubectl-set', by: 'kubectl' }} />)).not.toContain('not from Git')
  })
})
