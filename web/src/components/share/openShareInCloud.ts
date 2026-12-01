import { openCloudFunnel } from '../cloudHints/cloudHints'
import type { ShareSubject } from './shareLink'

// Opens the one Radar Cloud dialog from the share menu, tagged so its links say
// they came from here and framed around sharing this resource.
export function openShareInCloud(subject: ShareSubject | null, context?: string): void {
  openCloudFunnel('share', subject ? { intent: 'share', ...subject, ...(context ? { context } : {}) } : undefined)
}
