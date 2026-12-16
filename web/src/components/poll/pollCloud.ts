import { openCloudFunnel, type CloudFunnelView } from '../cloudHints/cloudHints'

// Opens the Radar Cloud dialog from the poll, on the view that fits the answer.
export function openCloudFromPoll(view: CloudFunnelView) {
  openCloudFunnel('oss-poll', undefined, view)
}
