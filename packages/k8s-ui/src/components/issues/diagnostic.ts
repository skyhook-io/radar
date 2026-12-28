import type { IssueIncidentParent } from './types';

// Shared labels for rendering an issue's DiagnosticContext (the causal-link
// surface). Used by both the cluster Issues queue (IssuesView) and the
// per-resource Operational Issues block (ResourceIssuesSection) so the two
// can't drift on wording.

// Operator-facing — describes the issue's place in the causal picture in plain
// language, not Radar's internal role taxonomy.
export function diagnosticRoleLabel(role: string): string {
  switch (role) {
    case 'candidate':
      return 'Possible cause';
    case 'affected':
      return 'Affected';
    case 'rollup':
      return 'Grouped';
    default:
      return 'Context';
  }
}

// Operator-facing fact labels — plain language over the implementation-shaped
// internal type names.
export function diagnosticFactLabel(type: string): string {
  switch (type) {
    case 'explicit_reference':
      return 'Missing reference';
    case 'node_startup_corroboration':
      return 'Same-node failures';
    case 'evicted_from_node':
      return 'Evicted by node';
    case 'owner_rollup':
      return 'Grouped resources';
    case 'selected_backend_issue':
      return 'Backend pods';
    case 'service_config_mismatch':
      return 'Service config';
    case 'service_env_reference':
      return 'Referenced service';
    case 'probe_target_mismatch':
      return 'Probe target';
    case 'blocked_init_container':
      return 'Init container';
    case 'restart_cause':
      return 'Restart evidence';
    case 'pod_template_divergence':
      return 'Pod/template differences';
    case 'node_blast_radius':
      return 'Affected workloads';
    case 'pvc_blast_radius':
      return 'Blocked pods';
    case 'apiservice_hpa':
      return 'Stalled autoscalers';
    case 'secret_not_ready':
      return 'Dependent pods';
    case 'admission_webhook_backend':
      return 'Admission dependency';
    case 'network_policy_isolates':
      return 'Affected resources';
    case 'tls_certificate_consumers':
      return 'Used for TLS by';
    case 'device_node':
      return 'Node';
    case 'node_fault_accelerator_pods':
      return 'GPU pods on this node';
    case 'kueue_admission':
      return 'Kueue admission';
    case 'kueue_queue':
      return 'Queue';
    case 'kueue_affected_runs':
      return 'Blocked runs';
    case 'velero_late_schedules':
      return 'Missed runs';
    case 'velero_rejected_runs':
      return 'Rejected runs';
    case 'kueue_admission_check':
      return 'Admission check';
    case 'kueue_provisioning_request':
      return 'Provisioning request';
    case 'karpenter_pool_provisioning':
    case 'karpenter_pinned_pool':
      return 'Karpenter NodePool';
    case 'certificate_issuance_blocker':
      return 'Stopped at';
    case 'active_chaos_experiment':
      return 'Chaos experiment';
    default:
      return type.replace(/_/g, ' ');
  }
}

// Operator-facing lead-in for the symptom→root pointer chip. Honest per fact
// type: a declared PVC/Secret edge is a cause; a co-located node is only
// "related" (node pressure can be a shared victim, not the root), so it must not
// claim "caused by".
export function incidentParentLabel(factType?: string, confidence?: string): string {
  switch (factType) {
    case 'pvc_blast_radius':
    case 'secret_not_ready':
    case 'admission_webhook_backend':
    case 'kueue_queue':
      return 'Caused by';
    case 'apiservice_hpa':
      return 'Likely cause';
    case 'node_blast_radius':
      return 'Related';
    case 'kargo_verification':
      return 'Verification check for Kargo stage';
    default:
      return confidence === 'high' ? 'Caused by' : 'Possible cause';
  }
}

// The parent named after the lead-in. A Kargo verification's lead-in already
// says it is a stage, so only the stage's name follows.
export function incidentParentSubject(parent: Pick<IssueIncidentParent, 'fact_type' | 'ref'>): string {
  return parent.fact_type === 'kargo_verification' ? parent.ref.name : `${parent.ref.kind} / ${parent.ref.name}`;
}

// Plain-language gloss for the confidence chip's tooltip — the operator should
// know a medium link is "these are co-located, the node may be the cause", not a
// proven fact.
export function confidenceTitle(confidence: string): string {
  switch (confidence) {
    case 'high':
      return 'High confidence: a declared structural link (selector, owner, or claim reference).';
    case 'medium':
      return 'Medium confidence: these resources are related, but causation is inferred — verify before acting.';
    case 'low':
      return 'Low confidence: a heuristic match.';
    default:
      return '';
  }
}
