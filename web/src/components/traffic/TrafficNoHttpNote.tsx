import { ExternalLink } from 'lucide-react'

const TRAFFIC_SOURCES_DOCS_URL = 'https://github.com/skyhook-io/radar/blob/main/docs/traffic-sources.md'

// Sits beside the source pill, where a user looking for request rates already
// looks. It is a calm note rather than a warning: nothing is broken, the
// source just never records HTTP.
export function TrafficNoHttpNote() {
  return (
    <a
      href={TRAFFIC_SOURCES_DOCS_URL}
      target="_blank"
      rel="noopener noreferrer"
      className="flex items-center gap-1.5 px-2 py-1 rounded-lg bg-theme-surface/90 backdrop-blur border border-theme-border text-[11px] text-theme-text-secondary hover:text-theme-text-primary transition-colors"
    >
      <span>No HTTP detail. Beyla and Istio record request rates.</span>
      <ExternalLink className="h-3 w-3" />
    </a>
  )
}
