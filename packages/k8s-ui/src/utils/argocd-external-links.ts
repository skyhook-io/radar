import { parseHttpUrl } from './url-path'

const ARGOCD_LINK_PREFIX = 'link.argocd.argoproj.io/'

export interface ArgoCDExternalLink {
  /** Annotation key; unique per resource. */
  key: string
  /** Undefined when the annotation holds only an address. */
  title?: string
  url: URL
}

/**
 * The links Argo CD shows for a resource's `link.argocd.argoproj.io/*`
 * annotations: each value is `url` or `title|url`, addresses that aren't http(s)
 * are dropped, titled links come first by title, the rest follow by address.
 *
 * Only the first `|` separates a title, so an address may contain more of them.
 * Argo CD drops or breaks those links; Radar keeps them working.
 */
export function argoCDExternalLinks(annotations: Record<string, string> | undefined | null): ArgoCDExternalLink[] {
  const links: ArgoCDExternalLink[] = []
  for (const [key, value] of Object.entries(annotations ?? {})) {
    if (!key.startsWith(ARGOCD_LINK_PREFIX)) continue
    const separator = value.indexOf('|')
    const titledURL = separator < 0 ? null : parseHttpUrl(value.slice(separator + 1))
    const url = titledURL ?? parseHttpUrl(value)
    if (!url) continue
    links.push({ key, title: (titledURL && value.slice(0, separator).trim()) || undefined, url })
  }
  return links.sort((a, b) =>
    Number(!a.title) - Number(!b.title)
    || compare(a.title ?? '', b.title ?? '')
    || compare(a.url.href, b.url.href))
}

function compare(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0
}
