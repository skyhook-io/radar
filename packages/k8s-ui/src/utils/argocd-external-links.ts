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
 * Reads a resource's `link.argocd.argoproj.io/*` annotations as Argo CD does:
 * each value is `url` or `title|url`, titled links come first by title, the rest
 * follow by address.
 *
 * With exactly one `|` Argo CD always reads `title|url`, even when the title is
 * itself an address; with more, it opens the whole value. Where that reading
 * gives no address because the address itself contains `|`, Radar uses the other.
 * An untitled address counts as containing a lone `|` only in its query or
 * fragment, so a title that is a plain address doesn't stand in for an unusable
 * one.
 *
 * Radar is deliberately stricter about what may be a link: only `http://` and
 * `https://` addresses. Other values come back in `text`, unparsed, to be shown
 * without a link; Argo CD hides them.
 */
export function argoCDExternalLinks(annotations: Record<string, string> | undefined | null): {
  links: ArgoCDExternalLink[]
  text: { key: string; name: string; value: string }[]
} {
  const links: ArgoCDExternalLink[] = []
  const text: { key: string; name: string; value: string }[] = []
  for (const [key, value] of Object.entries(annotations ?? {})) {
    if (!key.startsWith(ARGOCD_LINK_PREFIX) || !value.trim()) continue
    const separator = value.indexOf('|')
    const lone = separator >= 0 && separator === value.lastIndexOf('|')
    const whole = lone && !/[?#]/.test(value.slice(0, separator)) ? null : parseHttpUrl(value)
    const afterTitle = separator < 0 ? null : parseHttpUrl(value.slice(separator + 1))
    const titled = afterTitle && (!whole || lone)
    const url = titled ? afterTitle : whole
    if (!url) {
      text.push({ key, name: key.slice(ARGOCD_LINK_PREFIX.length), value: value.trim() })
      continue
    }
    const title = titled ? value.slice(0, separator).trim() : ''
    const address = (titled ? value.slice(separator + 1) : value).trim()
    links.push({ key, title: title && title !== address ? title : undefined, address, url })
  }
  links.sort((a, b) =>
    Number(!a.title) - Number(!b.title)
    || compare(a.title ?? '', b.title ?? '')
    || compare(a.address, b.address))
  text.sort((a, b) => compare(a.name, b.name))
  return { links, text }
}

function compare(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0
}
