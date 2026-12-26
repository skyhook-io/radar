/**
 * Structural contracts emitted by Radar evidence tools and consumed by the
 * investigation projection. These deliberately exclude any presentation or
 * transport envelope so the live Diagnose UI is not coupled to another route.
 */
import type { ChaosExperimentState, HPADiagnosisView } from "@skyhook-io/k8s-ui";

export interface DiagnosisFilteredLogs {
  lines: string[] | null;
  tail?: string[];
  totalLines: number;
  matchedLines: number;
  fallback: boolean;
}

export interface DiagnosisPodLogEntry {
  pod: string;
  container: string;
  logs?: DiagnosisFilteredLogs;
  error?: string;
}

export interface DiagnosisPodContainerRef {
  pod: string;
  container: string;
}

export interface DiagnosisCrashCause {
  pods: string[];
  container: string;
  state: string;
  reason?: string;
  exitCode: number;
  logLine: string;
  logSource: string;
  logLineSelection:
    | "fatal_pattern"
    | "traceback_header_only"
    | "last_matched_line"
    | "log_tail"
    | string;
}

export interface DiagnosisStartupBlocker {
  kind: string;
  name: string;
  reason: string;
  severity: string;
  message: string;
}

export interface DiagnosisResourceRef {
  kind: string;
  group?: string;
  namespace?: string;
  name: string;
  /** Set on a declared reference the caller may not read; never followed. */
  state?: "denied" | "access_unverified";
}

/** The HPA diagnosis Radar computes for the scaler itself, attached to the workload it scales. */
export interface DiagnosisHPASummary extends HPADiagnosisView {
  target?: DiagnosisResourceRef;
  metrics?: Array<{
    type: string;
    name: string;
    current?: string;
    target?: string;
    status: string;
  }>;
}

export interface DiagnosisScalerRef extends DiagnosisResourceRef {
  /** The KEDA ScaledObject that owns this HPA, when KEDA created it. */
  managedBy?: DiagnosisResourceRef;
  /** Present only for an HPA the caller may read; KEDA scalers carry the ref alone. */
  hpaSummary?: DiagnosisHPASummary;
}

export interface DiagnosisResourceContext {
  tier: "basic" | "diagnostic";
  owner?: DiagnosisResourceRef;
  managedBy?: DiagnosisResourceRef[];
  exposes?: DiagnosisResourceRef[];
  selectedBy?: DiagnosisResourceRef[];
  referencedBy?: {
    total: number;
    items?: Array<DiagnosisResourceRef & { paths?: string[] }>;
    truncated?: boolean;
  };
  uses?: {
    configMaps?: DiagnosisResourceRef[];
    secrets?: DiagnosisResourceRef[];
    serviceAccount?: DiagnosisResourceRef;
    pvcs?: DiagnosisResourceRef[];
  };
  runsOn?: DiagnosisResourceRef;
  scaledBy?: DiagnosisScalerRef[];
  dependencies?: DiagnosisResourceRef[];
  dependents?: DiagnosisResourceRef[];
  statusSummary?: {
    phase?: string;
    conditions?: Array<{
      type: string;
      status: string;
      reason?: string;
      message?: string;
      lastTransitionTime?: string;
    }>;
  };
  workloadSummary?: {
    replicas?: {
      desired?: number;
      ready?: number;
      available?: number;
      updated?: number;
      unavailable?: number;
    };
    rolloutRisk?: {
      reason: string;
      replicas: number;
      maxSurge: string;
      maxUnavailable: string;
      resolvedMaxSurge: number;
      resolvedMaxUnavailable: number;
      message: string;
      action: string;
    };
  };
  appReferences?: {
    staleSecretEnvTruncated?: boolean;
  };
  omitted?: Array<{
    field: string;
    reason: string;
  }>;
}

export interface DiagnosisChangeContext {
  changed: boolean;
  what?: string;
  when?: string;
  evidence?: string;
}

// A rewrite or template rule copied from a stored CoreDNS Corefile. It is what
// the ConfigMap says, with no verdict.
export interface DiagnosisCoreDNSRule {
  kind: string;
  namespace: string;
  name: string;
  key: string;
  line: number;
  text: string;
  truncated?: boolean;
}

// A verdict on a CoreDNS ConfigMap, in the `coreDNSFindings` shape. Some Radar
// versions send it in place of `coreDNSRules`, and Radar Hub shows their
// clusters with this UI.
export interface DiagnosisLegacyCoreDNSFinding {
  kind: string;
  namespace: string;
  name: string;
  severity?: string;
  reason?: string;
  message?: string;
}

export interface DiagnosisDNSContext {
  signals?: string[];
  coreDNSRules?: DiagnosisCoreDNSRule[];
  // Stored rules left out of coreDNSRules by the server's cap.
  omittedCoreDNSRules?: number;
  coreDNSFindings?: DiagnosisLegacyCoreDNSFinding[];
}

export type DiagnosisChaosState = ChaosExperimentState;

export interface DiagnosisChaosExperiment {
  ref: DiagnosisResourceRef;
  state: DiagnosisChaosState;
  chaos_kind?: string;
  action?: string;
  mode?: string;
  schedule?: string;
  last_run?: string;
  namespaces?: string[];
  selector?: string;
  duration?: string;
  injected_pods?: number;
  scheduled_by?: DiagnosisResourceRef;
}

export interface DiagnosisChaosContext {
  experiments: DiagnosisChaosExperiment[];
  omitted?: number;
  hint?: string;
}

export function activeChaosSummary(chaos: DiagnosisChaosContext): string {
  const total = chaos.experiments.length + (chaos.omitted ?? 0);
  const first = chaos.experiments[0];
  if (total === 1 && first) {
    const kind =
      first.ref.kind === "Schedule" && first.chaos_kind
        ? `${first.ref.kind} (${first.chaos_kind})`
        : first.ref.kind;
    const name = first.ref.namespace
      ? `${first.ref.namespace}/${first.ref.name}`
      : first.ref.name;
    const stateLabel =
      first.state === "recently_injected" ? "recently injected" : first.state;
    return [
      `${kind} ${name}`,
      first.action,
      first.mode ? `mode ${first.mode}` : undefined,
      stateLabel,
    ]
      .filter((part): part is string => Boolean(part))
      .join(" · ");
  }
  const injectingCount = chaos.experiments.filter(
    (exp) => exp.state === "injecting",
  ).length;
  const base = `${total} active chaos experiment${total === 1 ? "" : "s"}`;
  return injectingCount > 0 ? `${base} · ${injectingCount} injecting` : base;
}

// The configuration facts Radar sends as DNS signals. Each names a resource, so
// its text is never searched for failure words: a workload can be called
// "errors-api".
const DNS_CONFIGURATION_SIGNAL =
  / uses dnsPolicy=| sets dnsConfig\.|^CoreDNS Deployment |^Radar observed ConfigMap /;

// Whether a DNS signal reports a failed lookup, as opposed to a configuration
// fact such as a pod's dnsPolicy or a CoreDNS rollout.
export function dnsSignalReportsFailure(signal: string): boolean {
  return (
    !DNS_CONFIGURATION_SIGNAL.test(signal) &&
    /\b(errors?|failed|failures?|timeouts?|nxdomain|servfail)\b/i.test(signal)
  );
}

export function coreDNSRulesSummary(count: number): string {
  return `${count} CoreDNS rule${count === 1 ? "" : "s"}`;
}

export type DiagnosisEvidenceTone =
  "error" | "alert" | "warning" | "info" | "neutral";

export interface DiagnosisEvidenceLimitationBase {
  source: string;
  message: string;
  kind: "error" | "truncated" | "unknown";
}

export function diagnosisSeverityTone(severity: string): DiagnosisEvidenceTone {
  const value = severity.toLowerCase();
  if (value === "critical" || value === "error" || value === "failed")
    return "error";
  if (value === "high" || value === "alert") return "alert";
  if (value === "medium" || value === "warning" || value === "warn")
    return "warning";
  if (value === "low" || value === "info" || value === "informational")
    return "info";
  return "neutral";
}
