import { parseHttpUrl } from './url-path'

const ARGOCD_LINK_PREFIX = 'link.argocd.argoproj.io/'

export interface ArgoCDExternalLink {
  /** Annotation key; unique per resource. */
  key: string
  /** Undefined when the annotation holds only an address. */
  title?: string
  /** The address as written, which Argo CD sorts by. */
  address: string
  url: URL
}

/**
 * The links Argo CD shows for a resource's `link.argocd.argoproj.io/*`
 * annotations: each value is `url` or `title|url`, addresses that aren't http(s)
 * are dropped, titled links come first by title, the rest follow by address.
 *
 * With exactly one `|` Argo CD always reads `title|url`, even when the title is
 * itself an address; with more, it opens the whole value. Where that leaves no
 * usable link (a titled address containing `|`, or an untitled one), Radar keeps
 * the reading that gives a valid address.
 */
export function argoCDExternalLinks(annotations: Record<string, string> | undefined | null): ArgoCDExternalLink[] {
  const links: ArgoCDExternalLink[] = []
  for (const [key, value] of Object.entries(annotations ?? {})) {
    if (!key.startsWith(ARGOCD_LINK_PREFIX)) continue
    const separator = value.indexOf('|')
    const whole = parseHttpUrl(value)
    const afterTitle = separator < 0 ? null : parseHttpUrl(value.slice(separator + 1))
    const titled = afterTitle && (!whole || !value.includes('|', separator + 1))
    const url = titled ? afterTitle : whole
    if (!url) continue
    links.push({
      key,
      title: (titled && value.slice(0, separator).trim()) || undefined,
      address: (titled ? value.slice(separator + 1) : value).trim(),
      url,
    })
  }
  return links.sort((a, b) =>
    Number(!a.title) - Number(!b.title)
    || compare(a.title ?? '', b.title ?? '')
    || compare(a.address, b.address))
}

function compare(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0
}
