import { useState, useRef, useEffect, useMemo, type ReactNode } from 'react'
import { Search } from 'lucide-react'
import { Input } from '@skyhook-io/k8s-ui/components/ui/Input'

export function LargeClusterNamespacePicker({ namespaces, error, onSelect, ranked = false, renderMeta }: {
  namespaces: { name: string }[] | undefined
  /** Why the namespace list couldn't be read, when it couldn't. */
  error?: string | null
  onSelect: (ns: string) => void
  /** Keep the given order (already ranked) instead of sorting by name. */
  ranked?: boolean
  /** Extra detail shown at the end of a namespace's row. */
  renderMeta?: (name: string) => ReactNode
}) {
  const [search, setSearch] = useState('')
  const inputRef = useRef<HTMLInputElement>(null)

  useEffect(() => {
    inputRef.current?.focus()
  }, [])

  const sorted = useMemo(() => {
    if (!namespaces) return []
    if (ranked) return namespaces
    return [...namespaces].sort((a, b) => a.name.localeCompare(b.name))
  }, [namespaces, ranked])

  const filtered = useMemo(() => {
    if (!search.trim()) return sorted
    const q = search.toLowerCase()
    return sorted.filter(ns => ns.name.toLowerCase().includes(q))
  }, [sorted, search])

  return (
    <div className="text-left">
      <div className="relative mb-2">
        <Search className="absolute left-2.5 top-1/2 -translate-y-1/2 w-4 h-4 text-theme-text-tertiary" />
        <Input
          ref={inputRef}
          value={search}
          onChange={(e) => setSearch(e.target.value)}
          placeholder="Search namespaces..."
          className="w-full bg-theme-field text-theme-text-primary text-sm rounded-lg px-3 py-2 pl-9 border border-theme-border-light focus:outline-none focus:ring-2 focus:ring-blue-500/50 focus:border-blue-500/50 placeholder:text-theme-text-tertiary"
        />
      </div>
      <div className="max-h-[240px] overflow-y-auto rounded-lg border border-theme-border bg-theme-well">
        {!namespaces && error ? (
          <div role="alert" className="px-3 py-6 text-center text-sm text-theme-text-secondary">
            {error}
          </div>
        ) : !namespaces ? (
          <div className="px-3 py-6 text-center text-sm text-theme-text-tertiary">
            Loading namespaces…
          </div>
        ) : filtered.length === 0 ? (
          <div className="px-3 py-6 text-center text-sm text-theme-text-tertiary">
            No namespaces match &ldquo;{search}&rdquo;
          </div>
        ) : (
          filtered.map((ns) => (
            <button
              key={ns.name}
              type="button"
              onClick={() => onSelect(ns.name)}
              className="w-full flex items-center justify-between gap-3 text-left px-3 py-2 text-sm text-theme-text-primary hover:bg-theme-hover transition-colors border-b border-theme-border last:border-b-0"
            >
              <span className="truncate">{ns.name}</span>
              {renderMeta?.(ns.name)}
            </button>
          ))
        )}
      </div>
      {sorted.length > 0 && (
        <p className="mt-2 text-xs text-theme-text-tertiary text-center">
          {filtered.length === sorted.length
            ? `${sorted.length} namespaces`
            : `${filtered.length} of ${sorted.length} namespaces`}
        </p>
      )}
    </div>
  )
}
