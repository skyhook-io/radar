import { memo } from "react";
import { Handle, Position } from "@xyflow/react";
import { RolloutPromoteButton } from "../shared/RolloutPromote";
import {
  ChevronDown,
  ChevronUp,
  Clock3,
  Hand,
  Layers,
  Loader2,
  Pause,
  XCircle,
  Radio,
  TriangleAlert,
} from 'lucide-react'
import { clsx } from 'clsx'
import type { NodeKind, HealthStatus, PodSummary } from '../../types'
import { displayKind } from '../../types'
import { healthToSeverity, SEVERITY_DOT, SEVERITY_TEXT } from '../../utils/badge-colors'
import { workloadHue } from '../../utils/workload-colors'
import { ownershipOf } from '../../utils/topology-neighborhood'
import { RUN_GROUP_KIND, runGroupActionLabel, runGroupSummary, runGroupTitle } from '../../utils/topology-run-folding'
import { formatCompactAge, midTruncate } from '../../utils/format'
import { activityTicks, nodeActivity, type NodeActivity } from '../../utils/node-activity'
import { useNow } from '../../hooks/useNow'
import { getTopologyIcon } from '../../utils/resource-icons'
import { isApiGroup } from '../resources/resource-primitives'
import { Tooltip } from '../ui/Tooltip'
import { Badge } from '../ui/Badge'
import { AuditBadgeTooltip, type AuditBadgeMessage } from '../audit/AuditBadgeTooltip'
import { SEVERITY_TEXT_CLASS } from '../checks/severity'
import argoCdLogoAsset from '../../assets/gitops/argocd.png'
import fluxLogoAsset from '../../assets/gitops/flux.svg'
import { assetUrl } from '../../utils/asset-url'

const argoCdLogo = assetUrl(argoCdLogoAsset)
const fluxLogo = assetUrl(fluxLogoAsset)

// Get actionable tooltip content for health issues
function getIssueTooltip(issue: string | undefined): React.ReactNode {
  if (!issue) return null;

  const issueDetails: Record<
    string,
    { title: string; description: string; action: string }
  > = {
    OOMKilled: {
      title: "Out of Memory (OOMKilled)",
      description:
        "Container exceeded its memory limit and was killed by the kernel.",
      action: "Increase memory limits or optimize memory usage.",
    },
    CrashLoopBackOff: {
      title: "CrashLoopBackOff",
      description:
        "Container is repeatedly crashing and Kubernetes is backing off restarts.",
      action: "Check container logs for crash reason.",
    },
    ImagePullBackOff: {
      title: "ImagePullBackOff",
      description: "Kubernetes cannot pull the container image.",
      action: "Verify image name, tag, and registry credentials.",
    },
    ErrImagePull: {
      title: "Image Pull Error",
      description: "Failed to pull the container image.",
      action: "Check image name and registry access.",
    },
    CreateContainerConfigError: {
      title: "Container Config Error",
      description:
        "Invalid container configuration (e.g., missing ConfigMap/Secret).",
      action: "Verify referenced ConfigMaps and Secrets exist.",
    },
    Pending: {
      title: "Pending",
      description: "Pod is waiting to be scheduled to a node.",
      action:
        "Open the pod to see the scheduler verdict (taints, resources, affinity).",
    },
    FailedScheduling: {
      title: "Scheduling Failed",
      description: "No suitable node found for this pod.",
      action: "Check node resources, taints, tolerations, and affinity rules.",
    },
    Unschedulable: {
      title: "Unschedulable",
      description: "The scheduler tried every node and none fit.",
      action:
        "Open the pod for the decomposed reason — arch/OS mismatch, untolerated taint, insufficient resources, or affinity.",
    },
    QuotaExceeded: {
      title: "ResourceQuota Exceeded",
      description:
        "A namespace ResourceQuota is at its hard limit, so new pods are rejected at admission.",
      action:
        "Open the namespace to see quota usage; raise the quota or free usage.",
    },
    QuotaNearLimit: {
      title: "ResourceQuota Near Limit",
      description:
        "A namespace ResourceQuota is close to its hard limit and will soon block new pods.",
      action: "Open the namespace to see quota usage.",
    },
    IPExhaustion: {
      title: "IP Exhaustion (CNI)",
      description:
        "The pod was scheduled but the CNI could not assign an IP — the node/subnet pool is exhausted.",
      action:
        "Free IPs, scale the subnet/ENI pool, or move the pod to a node with capacity.",
    },
    SandboxCreationFailed: {
      title: "Sandbox Creation Failed",
      description: "The kubelet could not create the pod sandbox.",
      action: "Check kubelet/CNI events on the node.",
    },
    VolumeMount: {
      title: "Volume Mount Failed",
      description: "The pod was scheduled but a volume could not be mounted.",
      action: "Check the PVC/PV binding and the CSI driver on the node.",
    },
    VolumeAttach: {
      title: "Volume Attach Failed",
      description: "A volume could not be attached to the node.",
      action: "Check the CSI driver and cloud-provider attach limits.",
    },
    VolumeMultiAttach: {
      title: "Volume Multi-Attach",
      description:
        "The volume is still attached to another node — a RWO volume cannot attach in two places.",
      action:
        "Wait for the old pod to terminate, or cordon/drain the stale node.",
    },
    PodSecurityViolation: {
      title: "Pod Security Violation",
      description:
        "Pod Security Admission rejected the pod template at admission.",
      action: "Align the pod securityContext with the namespace PSA level.",
    },
    WebhookDenied: {
      title: "Admission Webhook Denied",
      description:
        "A validating/mutating admission webhook rejected pod creation.",
      action: "Check the webhook policy that denied the request.",
    },
    WebhookUnavailable: {
      title: "Admission Webhook Call Failed",
      description:
        "Pod creation was blocked because an admission webhook call failed.",
      action: "Check the reported error, webhook connectivity, TLS, and backend health.",
    },
    Evicted: {
      title: "Pod Evicted",
      description:
        "Pod was evicted from the node (usually due to resource pressure).",
      action:
        "Check node resource usage and set appropriate resource requests.",
    },
  };

  const details = issueDetails[issue];
  if (!details) {
    return (
      <div className="max-w-xs">
        <div className="font-medium text-red-400">{issue}</div>
        <div className="text-theme-text-secondary text-[10px] mt-1">
          Click to view details
        </div>
      </div>
    );
  }

  return (
    <div className="max-w-xs">
      <div className="font-medium text-red-400">{details.title}</div>
      <div className="text-theme-text-secondary text-[10px] mt-1">
        {details.description}
      </div>
      <div className="text-blue-400 text-[10px] mt-1.5 border-t border-theme-border pt-1.5">
        💡 {details.action}
      </div>
    </div>
  );
}

// Full port list for the Service subtitle's hover affordance — the subtitle
// itself only ever shows the first port + a count, so this is the only place
// a multi-port Service's other ports are visible without opening the detail
// page. Formatting (hide targetPort when it matches port) mirrors
// ServicePortCards in ServiceRenderer.tsx so a Service's ports read the same
// whether glanced at in the graph or opened in the full resource view. Exported
// because the GitOps resource tree's Service node summarises ports the same way
// and needs the same hover to reach the ones the summary drops.
export function servicePortsTooltip(ports: ServicePortEntry[]): React.ReactNode | null {
  if (ports.length < 2) return null;
  return (
    <div className="max-w-xs space-y-0.5">
      {ports.map((p, i) => {
        const target =
          p.targetPort != null && p.targetPort !== String(p.port)
            ? ` → ${p.targetPort}`
            : "";
        const proto = p.appProtocol || p.protocol;
        return (
          <div key={i} className="text-[11px]">
            {p.name && <span className="text-theme-text-tertiary">{p.name} </span>}
            <span className="font-medium">{p.port}{target}</span>
            {proto && <span className="text-theme-text-tertiary"> ({proto})</span>}
          </div>
        );
      })}
    </div>
  );
}

// Default dimensions for unknown CRD kinds
// A domain-mapped Knative Service shows its custom domain as the subtitle; the
// tooltip lists every mapped domain, then the Service's own URL when it is
// public, and its cluster-internal address.
export function knativeDomainsTooltipLines(nodeData: Record<string, unknown>): { text: string; secondary?: boolean }[] {
  const mapped = (nodeData.mappedDomains as string[] | undefined) || [];
  if (mapped.length === 0) return [];
  const url = nodeData.url as string | undefined;
  const internalUrl = nodeData.internalUrl as string | undefined;
  const lines: { text: string; secondary?: boolean }[] = mapped.map((domain) => ({ text: domain }));
  if (url && url !== internalUrl) lines.push({ text: `Service URL: ${url}`, secondary: true });
  if (internalUrl) lines.push({ text: `Internal: ${internalUrl}`, secondary: true });
  return lines;
}

function knativeDomainsTooltip(nodeData: Record<string, unknown>): React.ReactNode | null {
  const lines = knativeDomainsTooltipLines(nodeData);
  if (lines.length === 0) return null;
  return (
    <div className="space-y-0.5">
      {lines.map((line) => (
        <div key={line.text} className={line.secondary ? 'text-theme-text-tertiary' : undefined}>{line.text}</div>
      ))}
    </div>
  );
}

export const DEFAULT_NODE_DIMENSIONS = { width: 260, height: 84 };

const NODE_NAME_LENGTH_LIMITS: Partial<Record<NodeKind, number>> = {
  Job: 40,
  Workflow: 48,
};

// Node dimensions for ELK layout - sized for typical K8s resource names
export const NODE_DIMENSIONS: Record<
  NodeKind,
  { width: number; height: number }
> = {
  Internet: { width: 120, height: 52 },
  Ingress: { width: 300, height: 84 },
  Gateway: { width: 300, height: 84 },
  ListenerSet: { width: 300, height: 84 },
  HTTPRoute: { width: 300, height: 84 },
  GRPCRoute: { width: 300, height: 84 },
  TCPRoute: { width: 300, height: 84 },
  UDPRoute: { width: 300, height: 84 },
  TLSRoute: { width: 300, height: 84 },
  Service: { width: 260, height: 84 },
  Deployment: { width: 280, height: 84 },
  Rollout: { width: 280, height: 84 },
  Application: { width: 300, height: 84 }, // ArgoCD Application
  Kustomization: { width: 300, height: 84 }, // FluxCD Kustomization
  HelmRelease: { width: 280, height: 84 }, // FluxCD HelmRelease
  GitRepository: { width: 280, height: 84 }, // FluxCD GitRepository
  DaemonSet: { width: 280, height: 84 },
  StatefulSet: { width: 280, height: 84 },
  ReplicaSet: { width: 280, height: 84 },
  Pod: { width: 300, height: 84 },
  PodGroup: { width: 200, height: 64 },
  RunGroup: { width: 200, height: 64 },
  ConfigMap: { width: 180, height: 84 },
  Secret: { width: 180, height: 84 },
  ServiceAccount: { width: 220, height: 84 },
  SealedSecret: { width: 220, height: 84 },
  ServiceMonitor: { width: 240, height: 84 },
  PodMonitor: { width: 240, height: 84 },
  HorizontalPodAutoscaler: { width: 280, height: 84 },
  Job: { width: 300, height: 84 },
  CronJob: { width: 200, height: 84 },
  JobSet: { width: 260, height: 84 },
  Workflow: { width: 400, height: 84 },
  CronWorkflow: { width: 240, height: 84 },
  WorkflowTemplate: { width: 240, height: 84 },
  ClusterWorkflowTemplate: { width: 260, height: 84 },
  PersistentVolumeClaim: { width: 200, height: 84 },
  Namespace: { width: 180, height: 84 },
  Node: { width: 280, height: 84 },
  NodePool: { width: 260, height: 84 },
  NodeClaim: { width: 260, height: 84 },
  NodeClass: { width: 260, height: 84 },
  KnativeService: { width: 280, height: 84 },
  KnativeConfiguration: { width: 280, height: 84 },
  KnativeRevision: { width: 280, height: 84 },
  KnativeRoute: { width: 280, height: 84 },
  Broker: { width: 280, height: 84 },
  Channel: { width: 280, height: 84 },
  Trigger: { width: 280, height: 84 },
  PingSource: { width: 280, height: 84 },
  ApiServerSource: { width: 280, height: 84 },
  ContainerSource: { width: 280, height: 84 },
  SinkBinding: { width: 280, height: 84 },
  IngressRoute: { width: 280, height: 84 },
  IngressRouteTCP: { width: 280, height: 84 },
  IngressRouteUDP: { width: 280, height: 84 },
  Middleware: { width: 280, height: 84 },
  MiddlewareTCP: { width: 280, height: 84 },
  TraefikService: { width: 280, height: 84 },
  ServersTransport: { width: 280, height: 84 },
  ServersTransportTCP: { width: 300, height: 84 },
  TLSOption: { width: 280, height: 84 },
  TLSStore: { width: 280, height: 84 },
  HTTPProxy: { width: 280, height: 84 }, // Contour
  CAPICluster: { width: 280, height: 84 }, // Cluster API
  MachineDeployment: { width: 300, height: 84 },
  MachineSet: { width: 280, height: 84 },
  Machine: { width: 260, height: 84 },
  MachinePool: { width: 280, height: 84 },
  KubeadmControlPlane: { width: 300, height: 84 },
  ClusterClass: { width: 280, height: 84 },
  MachineHealthCheck: { width: 300, height: 84 },
  CalicoNetworkPolicy: { width: 300, height: 84 },
  CalicoGlobalNetworkPolicy: { width: 300, height: 84 },
  CalicoStagedNetworkPolicy: { width: 300, height: 84 },
  CalicoStagedGlobalNetworkPolicy: { width: 300, height: 84 },
  CalicoStagedKubernetesNetworkPolicy: { width: 300, height: 84 },
};

// Status indicator color (for dot and left bar) - uses centralized severity colors
function getStatusDotColor(status: HealthStatus): string {
  const severity = healthToSeverity(status);
  return SEVERITY_DOT[severity];
}

// Cached style objects for status states (avoid creating new objects each render)
const STATUS_STYLES: Record<HealthStatus, React.CSSProperties> = {
  degraded: {
    border: "2px solid rgb(234 179 8 / 0.6)",
    backgroundColor: "rgb(251 146 60 / 0.12)",
  },
  unhealthy: {
    border: "2px solid rgb(239 68 68 / 0.7)",
    backgroundColor: "rgb(248 113 113 / 0.15)",
  },
  // neutral = intentional/idle (suspended, scaled-to-0) — sky outline, calm.
  // Distinct from `unknown`/`healthy` which carry no outline.
  neutral: {
    border: "2px solid rgb(56 189 248 / 0.55)",
    backgroundColor: "rgb(56 189 248 / 0.1)",
  },
  healthy: {},
  unknown: {},
};

function getStatusStyle(status: HealthStatus): React.CSSProperties {
  return STATUS_STYLES[status] || STATUS_STYLES.healthy;
}

// Format subtitle based on node kind. In summary mode the pod tier is
// collapsed, so workload/service nodes carry a podSummary — append it so the
// count of pods (and any unhealthy/pending) is still visible without children.
export function getSubtitle(
  kind: NodeKind,
  nodeData: Record<string, unknown>,
): string {
  // An explicit override wins over the per-kind computed subtitle: the Reachability
  // diagram precomputes a functional one-liner (port→targetPort, readiness) the
  // generic per-kind logic can't know. '' is a deliberate "no subtitle", honored as
  // such. App-topology nodes never set this, so their behavior is unchanged.
  if (typeof nodeData.subtitleOverride === 'string') return nodeData.subtitleOverride;
  const base = baseSubtitle(kind, nodeData);
  const ps = nodeData.podSummary as PodSummary | undefined;
  if (ps && SUMMARY_POD_KINDS.has(kind)) {
    let suffix = `${ps.total} pods`;
    if (ps.unhealthy > 0) suffix += ` (${ps.unhealthy} unhealthy)`;
    else if (ps.degraded > 0) suffix += ` (${ps.degraded} pending)`;
    return base ? `${base} • ${suffix}` : suffix;
  }
  return base;
}

// Kinds that own pods and therefore carry a podSummary in summary mode.
const SUMMARY_POD_KINDS = new Set<NodeKind>([
  "Deployment",
  "StatefulSet",
  "DaemonSet",
  "Rollout",
  "Job",
  "CronJob",
  "Workflow",
  "CronWorkflow",
  "StrimziPodSet",
  "Service",
]);

// Shape of one entry in a Service node's nodeData.ports (pkg/topology/builder.go's
// serviceTopologyPorts). name/appProtocol are omitted server-side when unset.
export interface ServicePortEntry {
  name?: string;
  port: number;
  targetPort?: string;
  protocol?: string;
  appProtocol?: string;
}

export function baseSubtitle(kind: NodeKind, nodeData: Record<string, unknown>): string {
  if (typeof nodeData.earlierJobRun === 'string') {
    const state = Number(nodeData.terminating) > 0 ? ' • terminating' : ''
    return `Earlier run${state}`
  }
  if (nodeData.deploymentMembership === 'source-only') {
    return `Declared by ${nodeData.deploymentSourceLabel ?? 'deployment source'}`
  }
  switch (kind) {
    case "Deployment":
    case "Rollout":
    case "DaemonSet":
    case "StatefulSet":
    case "ReplicaSet": {
      // Use statusSummary if available (includes issue info like "0/3 OOMKilled")
      const statusSummary = nodeData.statusSummary as string;
      if (statusSummary) {
        return statusSummary;
      }
      const ready = nodeData.readyReplicas ?? 0;
      const total = nodeData.totalReplicas ?? 0;
      return `${ready}/${total} ready`;
    }
    case "Application": {
      // ArgoCD Application - show sync and health status
      const syncStatus = (nodeData.syncStatus as string) || "Unknown";
      const healthStatus = (nodeData.healthStatus as string) || "Unknown";
      return `${syncStatus} • ${healthStatus}`;
    }
    case "Kustomization": {
      // FluxCD Kustomization - show ready status and resource count
      const ready = nodeData.suspended ? "Suspended" : (nodeData.ready as string) || "Unknown";
      const resources = nodeData.resourceCount as number;
      return resources ? `${ready} • ${resources} resources` : ready;
    }
    case "HelmRelease": {
      // FluxCD HelmRelease - show ready status and revision
      const ready = nodeData.suspended ? "Suspended" : (nodeData.ready as string) || "Unknown";
      const revision = nodeData.revision as number;
      return revision ? `${ready} • rev ${revision}` : ready;
    }
    case "GitRepository": {
      // FluxCD GitRepository - show ready status and branch/revision
      const ready = nodeData.suspended ? "Suspended" : (nodeData.ready as string) || "Unknown";
      const branch = nodeData.branch as string;
      return branch ? `${ready} • ${branch}` : ready;
    }
    case "Pod": {
      const phase = (nodeData.phase as string) || "Unknown";
      if (Number(nodeData.terminating) > 0) {
        // Phase stays Running while a deleted Pod drains; kubectl shows Terminating.
        // A Pod that already finished keeps its outcome visible.
        return phase === "Failed" || phase === "Succeeded" ? `${phase} • terminating` : "Terminating";
      }
      return phase;
    }
    case "Service": {
      const svcType = (nodeData.type as string) || "ClusterIP";
      const ports = (nodeData.ports as ServicePortEntry[] | undefined) || [];
      if (ports.length === 0) return svcType;
      const more = ports.length > 1 ? ` +${ports.length - 1} more` : "";
      return `${svcType} :${ports[0].port}${more}`;
    }
    case "CalicoNetworkPolicy":
    case "CalicoGlobalNetworkPolicy":
    case "CalicoStagedNetworkPolicy":
    case "CalicoStagedGlobalNetworkPolicy":
    case "CalicoStagedKubernetesNetworkPolicy": {
      // A staged deletion carries no selector; reading that as "all workloads"
      // would show a removal as the broadest possible protection.
      if (String(nodeData.stagedAction ?? "").toLowerCase() === "delete") {
        return "staged deletion";
      }
      return (nodeData.selector as string) || "all workloads";
    }
    case "Ingress":
      return (nodeData.hostname as string) || "No host";
    case "Gateway":
    case "ListenerSet": {
      const listeners = (nodeData.listenerCount as number) || 0;
      const addresses = nodeData.addresses as string[];
      const addr = addresses?.length ? addresses[0] : "";
      return addr
        ? `${listeners} listeners • ${addr}`
        : `${listeners} listeners`;
    }
    case "HTTPRoute":
    case "GRPCRoute":
    case "TCPRoute":
    case "TLSRoute":
    case "UDPRoute": {
      const hostnames = nodeData.hostnames as string[];
      const rulesCount = (nodeData.rulesCount as number) || 0;
      const host = hostnames?.length ? hostnames[0] : "";
      return host ? `${host} • ${rulesCount} rules` : `${rulesCount} rules`;
    }
    case "HorizontalPodAutoscaler": {
      const min = nodeData.minReplicas ?? 1;
      const max = nodeData.maxReplicas ?? 10;
      const current = nodeData.current ?? 0;
      return `${current} (${min}-${max})`;
    }
    case 'ConfigMap':
      return `${nodeData.keys ?? 0} keys`
    case 'Secret':
      return `${nodeData.keys ?? 0} keys`
    case 'WorkflowTemplate':
    case 'ClusterWorkflowTemplate': {
      const entrypoint = nodeData.entrypoint as string
      const templateCount = nodeData.templateCount as number
      if (entrypoint && templateCount) return `${entrypoint} • ${templateCount} templates`
      if (entrypoint) return entrypoint
      return templateCount ? `${templateCount} templates` : ''
    }
    case 'ServiceAccount':
      return 'Workload identity'
    case 'SealedSecret':
      return nodeData.targetSecret ? `Creates ${nodeData.targetSecret}` : 'Encrypted secret'
    case 'ServiceMonitor':
    case 'PodMonitor': {
      const count = (nodeData.endpointCount as number) || 0
      return `${count} scrape endpoint${count === 1 ? '' : 's'}`
    }
    case 'PersistentVolumeClaim': {
      const storage = (nodeData.storage as string) || ''
      const phase = (nodeData.phase as string) || ''
      return storage ? `${storage} (${phase})` : phase
    }
    case "PodGroup": {
      const count = (nodeData.podCount as number) || 0;
      const healthy = (nodeData.healthy as number) || 0;
      const unhealthy = (nodeData.unhealthy as number) || 0;
      // Termination and health are separate: a draining Pod can be healthy.
      // The card is narrow, so the unhealthy count comes first and survives truncation.
      const pods = (nodeData.pods as Array<{ terminating?: boolean }> | undefined) || [];
      const terminating = pods.filter(p => p.terminating === true).length;
      if (terminating > 0) {
        const draining = `${terminating === count ? 'all' : terminating} terminating`;
        return unhealthy > 0 ? `${count} pods • ${unhealthy} unhealthy • ${draining}` : `${count} pods • ${draining}`;
      }
      if (unhealthy > 0) {
        return `${count} pods (${unhealthy} unhealthy)`;
      }
      return `${count} pods (${healthy} healthy)`;
    }
    case RUN_GROUP_KIND:
      return runGroupSummary(nodeData);
    case "KnativeService": {
      const mapped = (nodeData.mappedDomains as string[] | undefined) || [];
      if (mapped.length > 0) {
        return mapped.length > 1 ? `${mapped[0]} +${mapped.length - 1}` : mapped[0];
      }
      const url = nodeData.url as string;
      if (url) {
        // Show just the hostname from the URL for compactness
        try {
          return new URL(url).hostname;
        } catch {
          return url;
        }
      }
      return (nodeData.latestRevision as string) || "";
    }
    case "Node": {
      const instanceType = nodeData.instanceType as string;
      return instanceType || "";
    }
    case "JobSet": {
      // Another API group's JobSet comes from the generic pass, without these fields.
      if (!String(nodeData.apiVersion ?? "").startsWith("jobset.x-k8s.io/")) return "";
      // Declared, not observed: a JobSet holding roles behind dependencies
      // has created fewer Jobs than its spec asks for.
      // An older Radar draws an owned JobSet without a phase; its status
      // color then comes from generic conditions, so don't claim "Unknown".
      const phase = (nodeData.phase as string) || "";
      if (!phase) return "";
      const declared = nodeData.declaredJobs as number | undefined;
      return typeof declared === "number" ? `${phase} • ${declared} ${declared === 1 ? "Job" : "Jobs"} declared` : phase;
    }
    case "Kafka":
    case "KafkaNodePool":
    case "StrimziPodSet":
      // Another API group's kind of the same name has no phase.
      return isApiGroup(nodeData.apiVersion, kind === "StrimziPodSet" ? "core.strimzi.io" : "kafka.strimzi.io") ? (nodeData.phase as string) || "" : "";
    case "AnalysisRun": {
      const phase = (nodeData.phase as string) || "Unknown";
      const trigger = nodeData.trigger as string;
      return trigger ? `${trigger} • ${phase}` : phase;
    }
    case "Internet":
      return "";
    default:
      return "";
  }
}

interface K8sResourceNodeProps {
  data: {
    kind: NodeKind;
    name: string;
    status: HealthStatus;
    nodeData: Record<string, unknown>;
    selected?: boolean;
    /** Subtle seed-anchor ring when drilling into a component from Architecture. */
    anchored?: boolean;
    /** Hover-focus: when a sibling workload is focused, non-members dim. */
    dimmed?: boolean
    onExpand?: (nodeId: string) => void
    onCollapse?: (nodeId: string) => void
    isExpanded?: boolean
    onToggleReplicaSets?: (ownerID: string) => void
  }
  id: string
}

export const K8sResourceNode = memo(function K8sResourceNode({
  data,
  id,
}: K8sResourceNodeProps) {
  const { kind, name, status, nodeData, selected, anchored, dimmed, onExpand, onCollapse, isExpanded, onToggleReplicaSets } = data
  // Cluster Audit findings joined onto this node by the host (web/ enriches each
  // node's data by auditKey). The host only counts "badge-worthy" findings —
  // reference-integrity / lifecycle, "this resource is actually broken" — not the
  // posture/best-practice nags that fire near-universally, so the indicator stays
  // a signal. The counters retain the raw transport names, but presentation
  // follows the canonical Checks severity ladder (High, then Medium).
  const auditHigh =
    typeof nodeData.auditDanger === "number" ? nodeData.auditDanger : 0;
  const auditMedium =
    typeof nodeData.auditWarning === "number" ? nodeData.auditWarning : 0;
  const auditTotal = auditHigh + auditMedium;
  const auditMessages = Array.isArray(nodeData.auditMessages)
    ? (nodeData.auditMessages as AuditBadgeMessage[])
    : [];
  // Workload ownership (application graph): when present, it owns the node fill.
  // Kind is shown by a real icon, not arbitrary color; health remains dot/border.
  const { ownerColorIndex } = ownershipOf(nodeData)
  const hue = ownerColorIndex !== null ? workloadHue(ownerColorIndex) : undefined
  const subtitle = getSubtitle(kind, nodeData)
  const portsTooltip = kind === 'Service'
    ? servicePortsTooltip((nodeData.ports as ServicePortEntry[] | undefined) || [])
    : kind === 'KnativeService'
      ? knativeDomainsTooltip(nodeData)
      : null
  const clusterLocal = kind === 'KnativeService' && nodeData.visibility === 'cluster-local'
  const isInternet = kind === 'Internet'
  const isPodGroup = kind === 'PodGroup'
  const isRunGroup = kind === RUN_GROUP_KIND
  const isSmallNode = kind === 'ConfigMap' || kind === 'Secret' || kind === 'ServiceAccount' || kind === 'SealedSecret' || kind === 'ServiceMonitor' || kind === 'PodMonitor' || kind === 'HorizontalPodAutoscaler'
  const canExpand = isPodGroup && onExpand && !isExpanded
  const canCollapse = isPodGroup && onCollapse && isExpanded
  const statusIssue = nodeData.statusIssue as string | undefined
  const issueTooltip = getIssueTooltip(statusIssue)
  const policyStatus = nodeData.policyStatus as string | undefined
  const deploymentMembership = nodeData.deploymentMembership as 'runtime-only' | 'source-only' | undefined
  const deploymentSourceLabel = nodeData.deploymentSourceLabel as string | undefined
  // Argo Rollouts canary/stable (or blue-green active/preview) traffic role,
  // set server-side on Pod/ReplicaSet/Service nodes owned by or matched to a
  // Rollout. canary/preview are the "being tested" side, stable/active the
  // "serving" side — tone only tells the two apart, it carries no other meaning.
  const trafficRole = nodeData.trafficRole as 'canary' | 'stable' | 'active' | 'preview' | undefined
  // What the node's controller is doing now (utils/node-activity), the same
  // reading the GitOps tree shows. The clock ticks only while the card shows
  // something that changes with time, every 5 seconds on one clock shared by
  // every card: a topology can hold hundreds of cards in flight.
  const now = useNow(activityTicks(nodeActivity(nodeData)), 5000)
  const activity = nodeActivity(nodeData, now)

  const Icon = getTopologyIcon(kind);

  if (isInternet) {
    return (
      <>
        <Handle
          type="target"
          position={Position.Left}
          className="!bg-transparent !border-0 !w-0 !h-0"
        />
        <div
          className={clsx(
            "flex items-center gap-2 px-4 py-2 rounded-full",
            "selection border border-skyhook-500/30",
            "shadow-lg shadow-skyhook-500/20",
            selected && "ring-2 ring-skyhook-400",
          )}
        >
          <Icon className="h-5 w-5 shrink-0 text-accent-text" aria-hidden />
          <span className="text-sm font-medium text-skyhook-300">Internet</span>
          <span className="w-2 h-2 rounded-full bg-green-500" />
        </div>
        <Handle
          type="source"
          position={Position.Right}
          className="!bg-transparent !border-0 !w-0 !h-0"
        />
      </>
    );
  }

  return (
    <>
      <Handle
        type="target"
        position={Position.Left}
        className="!bg-transparent !border-0 !w-0 !h-0"
      />

      <div
        className={clsx(
          "relative rounded-lg overflow-hidden transition-opacity duration-150",
          "bg-theme-surface topology-node-card",
          selected && "topology-node-selected",
          !selected && anchored && "topology-node-anchor",
          !selected && dimmed && "opacity-30",
          isSmallNode && !dimmed && "opacity-90",
          // Status bar via CSS pseudo-element (defined in index.css)
          (status === "healthy" || status === "unknown") &&
            "topology-node-status-bar",
          status === "healthy" && "topology-node-status-healthy",
          status === "unknown" && "topology-node-status-unknown",
          // Waiting for approval is the one card nothing will change until
          // it's approved, so it gets its own ring.
          activity?.kind === "awaiting" && !selected && "topology-node-awaiting",
        )}
        style={{
          width: NODE_DIMENSIONS[kind]?.width ?? DEFAULT_NODE_DIMENSIONS.width,
          ...getStatusStyle(status),
          ...(hue ? { backgroundColor: hue.wash } : undefined),
        }}
      >
        {/* Content */}
        <div className={clsx("pl-3 pr-3", isSmallNode ? "py-2" : "py-2.5")}>
          {/* Header row: icon + kind label + (right-aligned) policy badge + expand/collapse + status dot */}
          <div className="flex items-center gap-1.5 mb-0.5">
            <Icon
              className="h-3.5 w-3.5 shrink-0 text-theme-text-tertiary"
              aria-hidden
            />
            <span className="text-[10px] uppercase tracking-wide text-theme-text-tertiary font-medium">
              {isPodGroup ? "Pod Group" : isRunGroup ? "Runs" : displayKind(kind)}
            </span>
            <div className="ml-auto flex items-center gap-1.5">
              {deploymentMembership && (
                <Tooltip
                  content={deploymentMembership === 'runtime-only'
                    ? `Observed in runtime but not present in the visible ${deploymentSourceLabel ?? 'deployment'} inventory.`
                    : `Declared by ${deploymentSourceLabel ?? 'the deployment source'} but not connected to the current runtime neighborhood.`}
                  position="right"
                >
                  <span className="inline-flex cursor-help items-center gap-1 rounded bg-theme-elevated px-1 py-0.5 text-[9px] font-medium normal-case tracking-normal text-theme-text-tertiary">
                    {deploymentMembership === 'runtime-only'
                      ? <Radio className="h-2.5 w-2.5" aria-hidden />
                      : deploymentSourceLabel === 'Argo CD'
                        ? <img src={argoCdLogo} alt="" className="h-2.5 w-2.5 object-contain" />
                        : deploymentSourceLabel === 'Flux'
                          ? <img src={fluxLogo} alt="" className="h-2.5 w-2.5 object-contain" />
                          : <Layers className="h-2.5 w-2.5" aria-hidden />}
                    {!isSmallNode && (deploymentMembership === 'runtime-only' ? 'Runtime only' : `${deploymentSourceLabel ?? 'Source'} only`)}
                  </span>
                </Tooltip>
              )}
              {clusterLocal && (
                <Tooltip content="Reachable only inside the cluster, so it has no Internet edge" position="right">
                  <Badge tone="note" size="sm" className="!text-[9px] !px-1 !py-0.5 normal-case tracking-normal cursor-help">
                    Cluster-local
                  </Badge>
                </Tooltip>
              )}
              {trafficRole && (
                <Badge
                  tone={trafficRole === 'canary' || trafficRole === 'preview' ? 'accent1' : 'accent2'}
                  size="sm"
                  className="!text-[9px] !px-1 !py-0.5 normal-case tracking-normal"
                >
                  {trafficRole[0].toUpperCase() + trafficRole.slice(1)}
                </Badge>
              )}
              {onToggleReplicaSets && (
                <Tooltip content={nodeData.replicaSetsCollapsed ? 'Show ReplicaSet' : 'Hide stable ReplicaSet'} position="right">
                  <button
                    type="button"
                    onClick={(event) => {
                      event.stopPropagation()
                      onToggleReplicaSets(id)
                    }}
                    className="inline-flex items-center gap-1 rounded px-1 py-0.5 text-[9px] font-medium text-theme-text-tertiary hover:bg-theme-elevated hover:text-theme-text-primary"
                  >
                    {nodeData.replicaSetCount as number} RS
                    {nodeData.replicaSetsCollapsed ? <ChevronDown className="h-3 w-3" aria-hidden /> : <ChevronUp className="h-3 w-3" aria-hidden />}
                  </button>
                </Tooltip>
              )}
              {policyStatus && (
                <Tooltip
                  content={
                    policyStatus === "protected"
                      ? "Protected by NetworkPolicy"
                      : "No NetworkPolicy coverage"
                  }
                  position="right"
                >
                  <span
                    className={clsx(
                      "inline-flex items-center justify-center w-3 h-3 rounded-sm text-[8px] font-bold cursor-help leading-none",
                      policyStatus === "protected"
                        ? "bg-green-500/20 text-green-500 border border-green-500/30"
                        : "bg-yellow-500/20 text-yellow-500 border border-yellow-500/30",
                    )}
                  >
                    {policyStatus === "protected" ? "✓" : "!"}
                  </span>
                </Tooltip>
              )}
              {canExpand && (
                <Tooltip
                  content="Expand to show individual pods"
                  position="right"
                >
                  <button
                    onClick={(e) => {
                      e.stopPropagation();
                      onExpand(id);
                    }}
                    className="p-0.5 hover:bg-theme-elevated rounded transition-colors"
                  >
                    <ChevronDown className="w-3.5 h-3.5 text-theme-text-secondary" />
                  </button>
                </Tooltip>
              )}
              {canCollapse && (
                <Tooltip content="Collapse back to group" position="right">
                  <button
                    onClick={(e) => {
                      e.stopPropagation();
                      onCollapse(id);
                    }}
                    className="p-0.5 hover:bg-theme-elevated rounded transition-colors"
                  >
                    <ChevronUp className="w-3.5 h-3.5 text-theme-text-secondary" />
                  </button>
                </Tooltip>
              )}
              {auditTotal > 0 && (
                <Tooltip
                  content={
                    auditMessages.length > 0 ? (
                      <AuditBadgeTooltip
                        messages={auditMessages}
                        clickHint={false}
                      />
                    ) : (
                      `${auditTotal} audit ${auditTotal === 1 ? "finding" : "findings"}${auditHigh > 0 ? ` · ${auditHigh} high` : ""}${auditMedium > 0 ? ` · ${auditMedium} medium` : ""}`
                    )
                  }
                  position="right"
                >
                  <TriangleAlert
                    className={clsx(
                      "w-3 h-3 cursor-help",
                      auditHigh > 0
                        ? SEVERITY_TEXT_CLASS.high
                        : SEVERITY_TEXT_CLASS.medium,
                    )}
                  />
                </Tooltip>
              )}
              {issueTooltip ? (
                <Tooltip content={issueTooltip} position="right">
                  <span
                    className={clsx(
                      "w-1.5 h-1.5 rounded-full cursor-help",
                      getStatusDotColor(status),
                    )}
                  />
                </Tooltip>
              ) : (
                <span
                  className={clsx(
                    "w-1.5 h-1.5 rounded-full",
                    getStatusDotColor(status),
                  )}
                />
              )}
            </div>
          </div>

          {/* Name — middle-ellipsis so the differentiating suffix survives
              (a column of pods sharing a long prefix must stay tellable apart). */}
          <div className="text-sm font-medium text-theme-text-primary truncate pr-1">
            {isRunGroup ? runGroupTitle(nodeData) : midTruncate(name, NODE_NAME_LENGTH_LIMITS[kind] ?? 34)}
          </div>

          {/* Subtitle */}
          {activity ? (
            <TopologyActivityLine activity={activity} subtitle={subtitle} now={now} namespace={typeof nodeData.namespace === "string" ? nodeData.namespace : ""} name={name} />
          ) : subtitle && (
            portsTooltip ? (
              <Tooltip content={portsTooltip} position="bottom" wrapperClassName="max-w-full mt-0.5">
                <div className="text-xs text-theme-text-secondary truncate cursor-help">
                  {subtitle}
                </div>
              </Tooltip>
            ) : (
              <div className="text-xs text-theme-text-secondary truncate mt-0.5" title={typeof nodeData.earlierJobRun === 'string' ? `Earlier run of Job ${nodeData.earlierJobRun}` : undefined}>
                {subtitle}
              </div>
            )
          )}
        </div>
        {/* The whole box is one button. It has no onClick: the click reaches
            the graph's node click, which opens the run history. */}
        {isRunGroup && (
          <Tooltip content={runGroupActionLabel(name)} wrapperClassName="absolute inset-0">
            <button
              type="button"
              aria-label={`${[runGroupTitle(nodeData), runGroupSummary(nodeData)].filter(Boolean).join(', ')}. ${runGroupActionLabel(name)}`}
              className="h-full w-full cursor-pointer rounded-lg focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-accent"
            />
          </Tooltip>
        )}
      </div>

      <Handle
        type="source"
        position={Position.Right}
        className="!bg-transparent !border-0 !w-0 !h-0"
      />
    </>
  );
});

// TopologyActivityLine replaces the subtitle while a controller is at work or
// a rollout waits: a spinner with how long the pass has run, an amber hand for
// a wait only an approval ends, a pause or clock for a rollout holding between
// steps, a red cross for one that can't proceed, an amber warning with its
// age for a reconcile request Flux hasn't picked up. The card's own subtitle
// (readiness, failing Pods) follows the label, so a wait never hides a
// problem. The hover says what it is doing or waiting for.
function TopologyActivityLine({ activity, subtitle, now, namespace, name }: { activity: NodeActivity; subtitle: string; now: number; namespace: string; name: string }) {
  let line: React.ReactNode
  if (activity.kind === 'awaiting') {
    line = (
      <>
        <Hand className={clsx('h-3 w-3 shrink-0', SEVERITY_TEXT.warning)} aria-hidden />
        <span className="truncate"><span className={clsx('font-medium', SEVERITY_TEXT.warning)}>{activity.label}</span>{subtitle ? ` · ${subtitle}` : ''}</span>
        {activity.gate && namespace && (
          <span className="ml-auto pl-1">
            <RolloutPromoteButton target={{ namespace, name, gate: activity.gate, label: activity.label, detail: activity.note }} />
          </span>
        )}
      </>
    )
  } else if (activity.kind === 'blocked') {
    line = (
      <>
        <XCircle className={clsx('h-3 w-3 shrink-0', SEVERITY_TEXT.error)} aria-hidden />
        <span className="truncate"><span className={clsx('font-medium', SEVERITY_TEXT.error)}>{activity.label}</span>{subtitle ? ` · ${subtitle}` : ''}</span>
      </>
    )
  } else if (activity.kind === 'unanswered') {
    line = (
      <>
        <TriangleAlert className={clsx('h-3 w-3 shrink-0', SEVERITY_TEXT.warning)} aria-hidden />
        <span className="truncate"><span className={clsx('font-medium', SEVERITY_TEXT.warning)}>{activity.label}</span>{subtitle ? ` · ${subtitle}` : ''}</span>
        {activity.requestedAt && (
          <span className="shrink-0 tabular-nums text-theme-text-tertiary">· {formatCompactAge(activity.requestedAt, now)} ago</span>
        )}
      </>
    )
  } else if (activity.kind === 'holding') {
    const Icon = activity.phase === 'paused' ? Pause : Clock3
    line = (
      <>
        <Icon className="h-3 w-3 shrink-0 text-theme-text-tertiary" aria-hidden />
        <span className="truncate">{[activity.label, subtitle].filter(Boolean).join(' · ')}</span>
      </>
    )
  } else {
    const text = [activity.label, subtitle].filter(Boolean).join(' · ')
    line = (
      <>
        <Loader2 className={clsx('h-3 w-3 shrink-0 animate-spin', SEVERITY_TEXT.info)} aria-label="In progress" />
        <span className="truncate">{text}</span>
        {activity.since && (
          <span className="shrink-0 tabular-nums text-theme-text-tertiary">· {formatCompactAge(activity.since, now)}</span>
        )}
      </>
    )
  }
  const row = <div className="mt-0.5 flex min-w-0 items-center gap-1 text-xs text-theme-text-secondary">{line}</div>
  // The hover carries the subtitle whole too, since the label can push it past
  // the card's edge.
  const hover = [activity.note, subtitle].filter(Boolean)
  return hover.length > 0
    ? <Tooltip content={<div className="space-y-0.5">{hover.map((text) => <div key={text}>{text}</div>)}</div>} position="bottom" wrapperClassName="max-w-full">{row}</Tooltip>
    : row
}
