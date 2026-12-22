import { parseHttpUrl } from './url-path'

const ARGOCD_LINK_PREFIX = 'link.argocd.argoproj.io/'

export interface ArgoCDExternalLink {
  /** Annotation key; unique per resource. */
  key: string
  /** Undefined when the annotation holds only an address. */
  title?: string
  /** The address as written in the annotation. */
  address: string
  href: string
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
    const title = separator < 0 ? '' : value.slice(0, separator).trim()
    const titled = separator < 0 ? null : parseHttpUrl(value.slice(separator + 1))
    const url = titled ?? parseHttpUrl(value)
    if (!url) continue
    const address = (titled ? value.slice(separator + 1) : value).trim()
    links.push({ key, title: titled && title && title !== address ? title : undefined, address, href: url.href })
  }
  return links.sort((a, b) =>
    Number(!a.title) - Number(!b.title)
    || compare(a.title ?? '', b.title ?? '')
    || compare(a.address, b.address))
}

function compare(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0
}
