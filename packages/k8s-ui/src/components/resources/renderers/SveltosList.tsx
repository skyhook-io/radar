import { useId, useRef, useState, type ReactNode } from 'react'
import { SearchBox } from '../../ui/SearchBox'
import { FilterPill } from '../../ui/FilterPill'

export const scanLimit = 10
const pageSize = 25

export function resultLabel(state: string, count: number) {
  return `${count} ${state === 'No access' ? 'inaccessible' : state.toLowerCase()}`
}

interface ListProps<T> {
  filterLabel?: string
  items: T[]
  search: (item: T) => string
  placeholder: string
  result?: (item: T) => string | undefined
  children: (page: T[]) => ReactNode
}

export function SveltosList<T>(props: ListProps<T>) {
  return props.items.length <= scanLimit ? props.children(props.items) : <PagedList {...props} />
}

function PagedList<T>({ filterLabel = 'Delivery results', items, search, placeholder, result, children }: ListProps<T>) {
  const id = useId()
  const rows = useRef<HTMLDivElement>(null)
  const [query, setQuery] = useState('')
  const [selected, setSelected] = useState('')
  const [page, setPage] = useState(0)

  const counts = new Map<string, number>()
  if (result) {
    for (const item of items) {
      const state = result(item)
      if (state) counts.set(state, (counts.get(state) ?? 0) + 1)
    }
  }
  if (selected && !counts.has(selected)) counts.set(selected, 0)
  const term = query.trim().toLowerCase()
  const filtered = items.filter(item => (!selected || result?.(item) === selected) && (!term || search(item).toLowerCase().includes(term)))
  const last = Math.max(0, Math.ceil(filtered.length / pageSize) - 1)
  if (page > last) setPage(last)
  const start = Math.min(page, last) * pageSize
  const end = Math.min(start + pageSize, filtered.length)
  const range = filtered.length ? `${start + 1}–${end} of ${filtered.length}` : 'No results'
  const context = [selected, query.trim() && `“${query.trim()}”`].filter(Boolean).join(' · ')
  const turn = (next: number) => {
    setPage(next)
    rows.current?.focus({ preventScroll: true })
    rows.current?.scrollIntoView?.({ block: 'start' })
  }
  const choose = (value: string) => {
    setSelected(value)
    setPage(0)
  }
  return <>
    {counts.size > 0 && <div role="group" aria-label={filterLabel} className="mb-2 flex flex-wrap gap-1">
      <FilterPill label="All" count={items.length} active={!selected} onClick={() => choose('')} />
      {Array.from(counts, ([state, count]) => <FilterPill key={state} label={state} count={count}
        active={selected === state} onClick={() => choose(selected === state ? '' : state)} />)}
    </div>}
    <SearchBox scope="resources" shortcutEnabled={false} shortcutId={id} placeholder={placeholder} ariaLabel={placeholder}
      value={query} onChange={value => { setQuery(value); setPage(0) }} />
    <div ref={rows} tabIndex={-1} role="group" aria-labelledby={id + '-range'} className="[overflow-wrap:anywhere]">
      <div className="flex flex-wrap items-center gap-2 py-1 text-xs text-theme-text-secondary">
        <span id={id + '-range'} role="status">{range}{context && ` · ${context}`}</span>
        {(query || selected) && <button type="button" className="hover:underline" onClick={() => { setQuery(''); choose('') }}>Clear filters</button>}
      </div>
      {children(filtered.slice(start, end))}
    </div>
    {last > 0 && <div className="flex justify-end gap-2 text-xs text-theme-text-secondary">
      <button type="button" className="min-h-7 px-1 hover:underline disabled:opacity-50" disabled={!page} onClick={() => turn(page - 1)}>Previous</button>
      <button type="button" className="min-h-7 px-1 hover:underline disabled:opacity-50" disabled={page === last} onClick={() => turn(page + 1)}>Next</button>
    </div>}
  </>
}
