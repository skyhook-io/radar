import type { ReactNode } from 'react'
import { PageArtProvider, type PageArtRenderer } from '@skyhook-io/k8s-ui'
import { PageDrawing } from './Drawing'

const render: PageArtRenderer = (page) => <PageDrawing page={page} />

// Radar's own binary draws on its page headers. Embedding hosts (Radar Hub)
// don't mount this, so their page headers stay as they style them.
export function RadarPageArt({ children }: { children: ReactNode }) {
  return <PageArtProvider render={render}>{children}</PageArtProvider>
}
