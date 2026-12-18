import type { PageId } from '@skyhook-io/k8s-ui'
import { Drawing, type DrawingTone } from './Drawing'
import { PAGE_DRAWINGS } from './pageDrawings'

const PAGE_TONE: Record<PageId, DrawingTone> = {
  issues: 'alert',
  checks: 'ok',
  upgrade: 'info',
  vulnerabilities: 'crit',
  helm: 'info',
  gitops: 'ok',
  applications: 'info',
  cost: 'warn',
  capacity: 'info',
  velero: 'ok',
  cnpg: 'info',
  substrate: 'info',
  'agent-sandbox': 'info',
  kagent: 'info',
}

export function PageDrawing({ page }: { page: PageId }) {
  return <Drawing drawing={PAGE_DRAWINGS[page]} tone={PAGE_TONE[page]} />
}
