import { openCloudFunnel } from '../cloudHints/cloudHints'
import type { ShareSubject } from './shareLink'

// Opens the one Radar Cloud dialog from the share menu, tagged so its links say
// they came from here and framed around sharing this resource.
// Without the cluster's context the dialog can't tell which cluster the
// resource is on, so it opens on the general pitch instead.
export function openShareInCloud(subject: ShareSubject | null, context?: string): void {
  openCloudFunnel('share', subject && context ? { intent: 'share', ...subject, context } : undefined)
}
