import type { DashboardResponse } from '../../api/client'
import { ArrowRight } from 'lucide-react'
import { assetUrl } from '@skyhook-io/k8s-ui/utils/asset-url'
import { pluralize } from '@skyhook-io/k8s-ui/utils/pluralize'
import { parseContextName } from '@skyhook-io/k8s-ui/utils/context-name'
import type { ReadNameSet } from '@skyhook-io/k8s-ui/types/read-coverage'
import { Tooltip } from '../ui/Tooltip'
import { parseMajorMinor } from '../../utils/version'
import gkeIcon from '../../assets/platform-icons/google_kubernetes_engine.png'
import eksIcon from '../../assets/platform-icons/aws_eks.png'
import aksIcon from '../../assets/platform-icons/azure-aks.svg'

const gkeIconUrl = assetUrl(gkeIcon)
const eksIconUrl = assetUrl(eksIcon)
const aksIconUrl = assetUrl(aksIcon)

// Get platform display name and icon path
export function getPlatformInfo(platform: string): { name: string; icon: string | null } {
  const platformLower = platform.toLowerCase()
  if (platformLower.includes('gke') || platformLower.includes('google')) {
    return { name: 'Google Kubernetes Engine', icon: gkeIconUrl }
  }
  if (platformLower.includes('eks') || platformLower.includes('amazon') || platformLower.includes('aws')) {
    return { name: 'Amazon EKS', icon: eksIconUrl }
  }
  if (platformLower.includes('aks') || platformLower.includes('azure')) {
    return { name: 'Azure Kubernetes Service', icon: aksIconUrl }
  }
  if (platformLower.includes('openshift')) {
    return { name: 'OpenShift', icon: null }
  }
  if (platformLower.includes('rke2')) {
    return { name: 'RKE2', icon: null }
  }
  if (platformLower.includes('rancher')) {
    return { name: 'Rancher', icon: null }
  }
  if (platformLower.includes('k3s')) {
    return { name: 'K3s', icon: null }
  }
  if (platformLower.includes('kind')) {
    return { name: 'kind', icon: null }
  }
  if (platformLower.includes('minikube')) {
    return { name: 'Minikube', icon: null }
  }
  if (platformLower.includes('docker')) {
    return { name: 'Docker Desktop', icon: null }
  }
  if (platformLower === 'nkp') {
    return { name: 'Nutanix Kubernetes Platform', icon: null }
  }
  if (platformLower === 'nutanix') {
    return { name: 'Nutanix', icon: null }
  }
  // The Go backend returns "generic" for unrecognized platforms — that
  // literal string is no better than the empty case, so fall back to
  // the friendlier "Kubernetes" label for both. Only pass the platform
  // string through when it's actually a recognizable name.
  if (!platform || platformLower === 'generic') {
    return { name: 'Kubernetes', icon: null }
  }
  return { name: platform, icon: null }
}

// `name` is the kubeconfig context. A renamed cloud context
// (`aws eks update-kubeconfig --alias`) no longer parses, but its kubeconfig
// cluster entry still carries the account and region.
export function clusterIdentity(cluster: Pick<DashboardResponse['cluster'], 'name' | 'kubeconfigCluster'>) {
  const raw = cluster.name || ''
  const parsed = parseContextName(raw)
  const located = parsed.provider ? parsed : parseContextName(cluster.kubeconfigCluster || '')
  const location = [located.account, located.region].filter(Boolean).join(' · ')
  return { raw, headline: parsed.clusterName || raw || 'Cluster', location }
}

// How many minors the running version trails the newest one the upgrade-impact
// catalog covers. Cross-major comparisons return 0 — better a missing hint than
// a wrong count on an exotic version string.
export function minorsBehind(current: string, reviewedThrough?: string): number {
  const cur = parseMajorMinor(current)
  const latest = reviewedThrough ? parseMajorMinor(reviewedThrough) : null
  if (!cur || !latest || latest.major !== cur.major) return 0
  return Math.max(0, latest.minor - cur.minor)
}

export function KubernetesVersionLine({
  version,
  reviewedThrough,
  onNavigate,
}: {
  version: string
  reviewedThrough?: string
  onNavigate?: () => void
}) {
  if (!onNavigate) {
    return <span>Kubernetes {version}</span>
  }

  const behind = minorsBehind(version, reviewedThrough)

  return (
    <Tooltip
      content={
        behind > 0
          ? `Radar's upgrade checks cover Kubernetes through ${reviewedThrough}. Click to assess the next minor upgrade.`
          : 'Assess the next minor Kubernetes upgrade.'
      }
      wrapperClassName="w-fit"
    >
      {/* Inline text, not flex: flex items shrink and wrap separately, which
          splits a long distribution version and the link into two columns. */}
      <button
        onClick={onNavigate}
        className="group text-left hover:text-theme-text-secondary transition-colors"
      >
        Kubernetes {version}
        {behind > 0 && (
          <> · <span className="whitespace-nowrap">Upgrade impact</span></>
        )}
        <ArrowRight className="inline-block w-3 h-3 ml-1 align-[-2px] opacity-0 group-hover:opacity-100 transition-opacity" />
      </button>
    </Tooltip>
  )
}

// The namespaces whose pods the requests sum, or null when they cover the cluster.
export function resolveRequestsScope(
  serverScope: ReadNameSet | undefined,
  selectedNamespaces?: string[],
): ReadNameSet | null {
  if (serverScope) return serverScope
  // An older Radar omits requestsNamespaces; fall back to the picker selection
  // the UI sent so picked namespaces still show their scope.
  if (selectedNamespaces && selectedNamespaces.length > 0) {
    const unique = [...new Set(selectedNamespaces)].sort()
    return { count: unique.length, names: unique }
  }
  return null
}

export function formatRequestsScopeLabel(scope: ReadNameSet): string {
  if (scope.count === 1 && scope.names?.length === 1) {
    return `in ${scope.names[0]}`
  }
  return `in ${pluralize(scope.count, 'namespace')}`
}
