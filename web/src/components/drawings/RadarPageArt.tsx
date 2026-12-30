import { Component, Suspense, type ErrorInfo, type ReactNode } from 'react'
import { PageArtProvider, type PageArtRenderer } from '@skyhook-io/k8s-ui/components/ui/PageArt'
import { lazyNamed } from '../../utils/lazyNamed'

const PageDrawing = lazyNamed(() => import('./PageDrawing'), 'PageDrawing')

const PLACEHOLDER = <div className="h-[44px] w-[44px] shrink-0" aria-hidden />

class PageArtBoundary extends Component<{ children: ReactNode }, { failed: boolean }> {
  state = { failed: false }

  static getDerivedStateFromError() {
    return { failed: true }
  }

  componentDidCatch(error: Error, info: ErrorInfo) {
    console.error('[PageArtBoundary]', error, info.componentStack)
  }

  render() {
    return this.state.failed ? PLACEHOLDER : this.props.children
  }
}

const render: PageArtRenderer = (page) => (
  <PageArtBoundary>
    <Suspense fallback={PLACEHOLDER}>
      <PageDrawing page={page} />
    </Suspense>
  </PageArtBoundary>
)

// Radar's own binary draws on its page headers. Embedding hosts (Radar Hub)
// don't mount this, so their page headers stay as they style them.
export function RadarPageArt({ children }: { children: ReactNode }) {
  return <PageArtProvider render={render}>{children}</PageArtProvider>
}
