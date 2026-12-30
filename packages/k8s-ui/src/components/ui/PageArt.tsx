import { createContext, useContext, type ReactNode } from 'react'

/**
 * The pages whose title can carry a drawing. Every page header names its page
 * here, so the drawings are chosen in one place (the PageArtProvider's
 * renderer) instead of at each header.
 */
export type PageId =
  | 'issues'
  | 'checks'
  | 'upgrade'
  | 'vulnerabilities'
  | 'helm'
  | 'gitops'
  | 'applications'
  | 'cost'
  | 'capacity'
  | 'velero'
  | 'cnpg'
  | 'substrate'
  | 'agent-sandbox'
  | 'kagent'

/** Returns the drawing for a page, or null for none. */
export type PageArtRenderer = (page: PageId) => ReactNode

const PageArtContext = createContext<PageArtRenderer | null>(null)

/** Supplies page drawings to every header below it. Without a provider, headers show none. */
export function PageArtProvider({ render, children }: { render: PageArtRenderer | null; children: ReactNode }) {
  return <PageArtContext.Provider value={render}>{children}</PageArtContext.Provider>
}

/** The drawing for this page, or null when there is none or no page was named. */
export function usePageArt(page: PageId | undefined): ReactNode {
  const render = useContext(PageArtContext)
  if (!page || !render) return null
  return render(page) ?? null
}

/**
 * Puts the page's drawing to the left of a header that has its own layout.
 * With no drawing it renders the header unchanged.
 */
export function PageArtFrame({ page, children }: { page: PageId; children: ReactNode }) {
  const art = usePageArt(page)
  if (!art) return <>{children}</>
  return (
    <div className="flex items-start gap-3">
      <div className="shrink-0">{art}</div>
      <div className="min-w-0 flex-1">{children}</div>
    </div>
  )
}
