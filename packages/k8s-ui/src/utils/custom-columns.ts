// User-defined table columns sourcing a metadata.labels[path] or
// metadata.annotations[path] value. Persisted per-kind in localStorage and
// materialized (in ResourcesView) into a self-contained ExtraColumn so they
// ride the existing render/sort/filter override rails.

export type CustomColumnSource = 'label' | 'annotation'

export interface CustomColumnDef {
  source: CustomColumnSource
  path: string
}

// Stable identity used as the React key, ExtraColumn.key, visibility-set
// membership, and dedupe key. Built-in column keys never use a `:` prefix, so
// `label:`/`annotation:` can't collide with them. It also travels in shared
// links as a filter's column, so parseCustomColumnKey must keep reading it.
export function customColumnKey(d: CustomColumnDef): string {
  return `${d.source}:${d.path}`
}

/** Inverse of customColumnKey; null when the key isn't a custom column's. */
export function parseCustomColumnKey(key: string): CustomColumnDef | null {
  const colon = key.indexOf(':')
  if (colon < 0) return null
  const source = key.slice(0, colon)
  const path = key.slice(colon + 1)
  if ((source !== 'label' && source !== 'annotation') || !path || path !== path.trim()) return null
  return { source, path }
}

export function readCustomColumnValue(resource: any, d: CustomColumnDef): string {
  const bag = d.source === 'label' ? resource?.metadata?.labels : resource?.metadata?.annotations
  // The path can come from a link, so it must not reach the object prototype.
  const v = bag && Object.hasOwn(bag, d.path) ? bag[d.path] : undefined
  return typeof v === 'string' ? v : v == null ? '' : String(v)
}

// Drop anything that isn't a well-formed def — guards the localStorage load
// boundary where a corrupted/hand-edited blob could otherwise be a non-array
// (crashing a later .map) or carry empty/invalid entries (dead columns).
// TypeScript's guarantees stop at JSON.parse, so this is the one place the
// (source, non-empty path) invariant must be enforced at runtime. Paths are
// trimmed and deduped by key so the load path produces the same defs the add
// path would — a hand-edited blob can't yield a padded key or two columns
// sharing one key.
export function sanitizeCustomColumnDefs(raw: unknown): CustomColumnDef[] {
  if (!Array.isArray(raw)) return []
  const seen = new Set<string>()
  const out: CustomColumnDef[] = []
  for (const c of raw) {
    if (!c || (c.source !== 'label' && c.source !== 'annotation') || typeof c.path !== 'string') continue
    const def: CustomColumnDef = { source: c.source, path: c.path.trim() }
    if (def.path === '') continue
    const key = customColumnKey(def)
    if (seen.has(key)) continue
    seen.add(key)
    out.push(def)
  }
  return out
}
