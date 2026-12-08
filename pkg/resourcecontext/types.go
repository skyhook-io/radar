// Package resourcecontext defines the canonical data-transfer types for
// radar's normalized resource-context layer.
//
// The layer is the unified server-side projection of facts that today are
// scattered across topology relationships, the audit engine, the issues
// composer, PolicyReport informers, GitOps owner detection, and other
// per-resource lookups. Consumers — both MCP tools and REST handlers —
// receive the same shape; presentation specifics (token budgets, prose
// hints, tier-based filtering) live in the caller, not in this package.
//
// This package has no internal/* dependencies; hosts supply their data sources.
//
// All enum string values are snake_case — both for readability in Go code
// and for stable, machine-friendly JSON output.
package resourcecontext

import (
	"time"

	"github.com/skyhook-io/radar/pkg/health"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

// ResourceContext is the top-level enrichment block attached to a resource
// response. Every field is optional; the zero value is a valid (empty)
// "basic"-tier context.
//
// Observed relationship lists preview up to 20 readable references per field.
// Exposes is the union of both displayed routing directions. A budget_exceeded
// omission means the display or access-check limit left the total unknown.
//
// Context carries structured evidence rather than generated triage prose.
// Provider field notes may supply fixed writer semantics keyed to raw fields;
// they must not compose a verdict or hint from the resource's values.
type ResourceContext struct {
	// RelatedFindings is an optional association bundle; absence is not an all-clear.
	RelatedFindings []issuesapi.RelatedFindingsGroup `json:"relatedFindings,omitempty"`
	// AutoInstrumentation contains provider-specific declared injection evidence,
	// not successful injection or telemetry delivery. Absence is not an all-clear.
	AutoInstrumentation *AutoInstrumentationContext `json:"autoInstrumentation,omitempty"`
	CrossplanePause     CrossplanePauseState        `json:"crossplanePause,omitempty"`

	Reflection *ReflectionContext `json:"reflection,omitempty"`
	Tier       ContextTier        `json:"tier"`
	Owner      *ContextRef        `json:"owner,omitempty"`
	// Children names current direct children supplied by the host,
	// resolved by owner-reference UID, never labels or generated names. Hosts
	// currently supply this for Collector/Canary roots only; absent is not empty.
	Children *ChildrenContext `json:"children,omitempty"`
	// ManagedBy names the highest readable controller, climbing no further
	// than the first GitOps manager above the resource (an Argo CD
	// Application, not the ApplicationSet that controls it), and separately
	// observed non-GitOps managing controllers. Manager carries GitOps/Helm
	// evidence. An incomplete controller walk below that manager is reported
	// in Omitted; what stopped the walk above it doesn't qualify the answer.
	ManagedBy []ContextRef `json:"managedBy,omitempty"`
	// Manager is what manages the resource, weighed from GitOps managers'
	// status lists and the resource's own tracking metadata, or its
	// controller's when its own doesn't settle it.
	Manager        *ManagerContext `json:"manager,omitempty"`
	Exposes        []ContextRef    `json:"exposes,omitempty"`        // Union of upstream routing resources and backends; retained for compatibility.
	ExposedBy      []ContextRef    `json:"exposedBy,omitempty"`      // Upstream resources routing to this resource.
	Backends       []ContextRef    `json:"backends,omitempty"`       // Resources this routes to.
	Monitors       []ContextRef    `json:"monitors,omitempty"`       // Prometheus Operator monitors scraping this resource.
	MonitorTargets []ContextRef    `json:"monitorTargets,omitempty"` // Targets scraped by this monitor.
	Protects       []ContextRef    `json:"protects,omitempty"`       // Targets selected by this budget or policy.
	HealthChecks   []ContextRef    `json:"healthChecks,omitempty"`   // MachineHealthChecks associated with this Cluster.
	StagedPolicies []ContextRef    `json:"stagedPolicies,omitempty"` // Non-enforcing staged policy selectors.
	SelectedBy     []ContextRef    `json:"selectedBy,omitempty"`
	ReferencedBy   *ReferencedBy   `json:"referencedBy,omitempty"`
	Uses           *UsesBlock      `json:"uses,omitempty"`
	RunsOn         *ContextRef     `json:"runsOn,omitempty"`
	Dependencies   []ContextRef    `json:"dependencies,omitempty"`
	Dependents     []ContextRef    `json:"dependents,omitempty"`
	// RuleReferences are what this resource names through one of the org's
	// relationship rules, and RuleReferrers the resources that name it
	// through one. A rule records only that a field names an object; its
	// meaning is the rule's, not Radar's.
	RuleReferences        []ContextRef           `json:"ruleReferences,omitempty"`
	RuleReferrers         []ContextRef           `json:"ruleReferrers,omitempty"`
	ScaledBy              []ScalerRef            `json:"scaledBy,omitempty"`
	StatusSummary         *StatusSummary         `json:"statusSummary,omitempty"`
	Scheduling            *SchedulingSummary     `json:"scheduling,omitempty"`
	Execution             *ExecutionSummary      `json:"execution,omitempty"`
	Serving               *ServingSummary        `json:"serving,omitempty"`
	PodSummary            *PodSummary            `json:"podSummary,omitempty"`
	WorkloadSummary       *WorkloadSummary       `json:"workloadSummary,omitempty"`
	ServiceSummary        *ServiceSummary        `json:"serviceSummary,omitempty"`
	IngressSummary        *IngressSummary        `json:"ingressSummary,omitempty"`
	ServiceAccountSummary *ServiceAccountSummary `json:"serviceAccountSummary,omitempty"`
	NodeSummary           *NodeSummary           `json:"nodeSummary,omitempty"`
	PVCSummary            *PVCSummary            `json:"pvcSummary,omitempty"`
	JobSummary            *JobSummary            `json:"jobSummary,omitempty"`
	CronJobSummary        *CronJobSummary        `json:"cronJobSummary,omitempty"`
	HPASummary            *HPASummary            `json:"hpaSummary,omitempty"`
	IssueSummary          *IssueSummary          `json:"issueSummary,omitempty"`
	AuditSummary          *AuditSummary          `json:"auditSummary,omitempty"`
	PolicySummary         *PolicySummary         `json:"policySummary,omitempty"`
	AppReferences         *AppReferences         `json:"appReferences,omitempty"`
	// TemplateDivergence compares live Pods with their owner's current
	// template. It is context, not proof: it says what differs and what could
	// have changed it, never who did.
	TemplateDivergence *TemplateDivergence `json:"templateDivergence,omitempty"`
	Sveltos            *SveltosContext     `json:"sveltos,omitempty"`
	Omitted            []OmittedField      `json:"omitted,omitempty"`
}

// SveltosContext holds bounded Sveltos delivery context attached to
// ClusterProfile, Profile, ClusterSummary, SveltosCluster, and CAPI Cluster
// resourceContext blocks.
type SveltosContext struct {
	Profile             *SveltosProfileContext      `json:"profile,omitempty"`
	Summary             *sveltos.SummaryDrawerFacts `json:"summary,omitempty"`
	Cluster             *SveltosClusterContext      `json:"cluster,omitempty"`
	ParentProfile       *SveltosProfileContext      `json:"parentProfile,omitempty"`
	ParentProfileNotice string                      `json:"parentProfileNotice,omitempty"`
}

// SveltosClusterContext is the compact cluster-detail projection reused across
// get_resource (SveltosCluster and CAPI Cluster) and diagnose (SveltosCluster).
type SveltosClusterContext struct {
	Registration                            sveltos.RegistrationOverview      `json:"registration"`
	Profiles                                []sveltos.ClusterProfileTargeting `json:"profiles"`
	ProfilesTotal                           int                               `json:"profilesTotal"`
	ProfilesTruncated                       bool                              `json:"profilesTruncated,omitempty"`
	Applied                                 []sveltos.AppliedGroup            `json:"applied,omitempty"`
	AppliedGroupsTotal                      int                               `json:"appliedGroupsTotal,omitempty"`
	AppliedOmittedGroups                    int                               `json:"appliedOmittedGroups,omitempty"`
	AppliedState                            sveltos.AppliedState              `json:"appliedState,omitempty"`
	AppliedUnavailableCode                  readreason.Code                   `json:"appliedUnavailableCode,omitempty"`
	AppliedTruncated                        bool                              `json:"appliedTruncated,omitempty"`
	TargetingDisagreements                  []sveltos.NonTargetingProfile     `json:"targetingDisagreements,omitempty"`
	TargetingDisagreementsTotal             int                               `json:"targetingDisagreementsTotal,omitempty"`
	TargetingDisagreementsTruncated         bool                              `json:"targetingDisagreementsTruncated,omitempty"`
	TargetingDisagreementsTotalIsLowerBound bool                              `json:"targetingDisagreementsTotalIsLowerBound,omitempty"`
	EvidenceOmitted                         string                            `json:"evidenceOmitted,omitempty"`
	Partial                                 bool                              `json:"partial,omitempty"`
	Coverage                                map[string]*resourceapi.Coverage  `json:"coverage,omitempty"`
}

// SveltosProfileContext is the compact profile-detail projection reused across
// get_resource and diagnose on ClusterProfile and Profile objects.
type SveltosProfileContext struct {
	Kind                      string                           `json:"kind,omitempty"`
	Namespace                 string                           `json:"namespace,omitempty"`
	Name                      string                           `json:"name,omitempty"`
	SyncMode                  string                           `json:"syncMode"`
	StopMatchingBehavior      string                           `json:"stopMatchingBehavior,omitempty"`
	ModeNote                  string                           `json:"modeNote,omitempty"`
	Paused                    bool                             `json:"paused"`
	PauseState                sveltos.PauseState               `json:"pauseState"`
	Worst                     sveltos.TargetState              `json:"worst,omitempty"`
	BoardState                sveltos.TargetState              `json:"boardState,omitempty"`
	DeliveryLabel             string                           `json:"deliveryLabel"`
	Partial                   bool                             `json:"partial,omitempty"`
	Counts                    sveltos.DeliveryCounts           `json:"counts"`
	TargetCount               int                              `json:"targetCount"`
	RolloutHaltedBy           []sveltos.ClusterRef             `json:"rolloutHaltedBy,omitempty"`
	RolloutHaltedByTotal      int                              `json:"rolloutHaltedByTotal,omitempty"`
	DriftTargets              int                              `json:"driftTargets,omitempty"`
	HasClusterPausedTarget    bool                             `json:"hasClusterPausedTarget,omitempty"`
	HasNonRetriableFailure    bool                             `json:"hasNonRetriableFailure,omitempty"`
	Targets                   []sveltos.TargetDetail           `json:"targets,omitempty"`
	TargetsTotal              int                              `json:"targetsTotal,omitempty"`
	TargetsTruncated          bool                             `json:"targetsTruncated,omitempty"`
	PinnedTarget              *sveltos.TargetDetail            `json:"pinnedTarget,omitempty"`
	Cleanup                   []sveltos.CleanupRecord          `json:"cleanup,omitempty"`
	CleanupTotal              int                              `json:"cleanupTotal,omitempty"`
	CleanupTruncated          bool                             `json:"cleanupTruncated,omitempty"`
	PinnedCleanup             *sveltos.CleanupRecord           `json:"pinnedCleanup,omitempty"`
	PlanOverview              []sveltos.PlanGroup              `json:"planOverview,omitempty"`
	PlanOverviewTotal         int                              `json:"planOverviewTotal,omitempty"`
	PlanOverviewOmittedGroups int                              `json:"planOverviewOmittedGroups,omitempty"`
	PlanUnavailableCount      int                              `json:"planUnavailableCount,omitempty"`
	Targeting                 []sveltos.TargetExplanation      `json:"targeting,omitempty"`
	TargetingTotal            int                              `json:"targetingTotal,omitempty"`
	TargetingTruncated        bool                             `json:"targetingTruncated,omitempty"`
	EvidenceTruncated         bool                             `json:"evidenceTruncated,omitempty"`
	EvidenceOmitted           string                           `json:"evidenceOmitted,omitempty"`
	Coverage                  map[string]*resourceapi.Coverage `json:"coverage,omitempty"`
}

// AutoInstrumentationContext separates native provider observations. Missing
// providers were not established; this is not an exhaustive injector inventory.
type AutoInstrumentationContext struct {
	OpenTelemetry *OpenTelemetryAutoInstrumentationContext `json:"openTelemetry,omitempty"`
}

// OpenTelemetryAutoInstrumentationContext checks each language's current reference for a
// hypothetical new Pod. This is not the combined webhook admission result:
// one failing language selection can prevent injection of the other languages.
// Workload metadata annotations do not configure Pods created from its template.
type OpenTelemetryAutoInstrumentationContext struct {
	// NamespaceDefaultsUnknown means Namespace annotations could not be read;
	// absent requests do not rule out inherited configuration for other languages.
	NamespaceDefaultsUnknown bool `json:"namespaceDefaultsUnknown,omitempty"`

	RequestsIfPodCreatedNow []OpenTelemetryInjectionRequest `json:"requestsIfPodCreatedNow,omitempty"`
	// IgnoredWorkloadMetadataAnnotations contains supported injection annotation
	// keys, not values, found on workload metadata instead of the Pod template.
	// Omitted means no such supported keys were detected, not all keys checked.
	IgnoredWorkloadMetadataAnnotations []string `json:"ignoredWorkloadMetadataAnnotations,omitempty"`
}

// OpenTelemetryInjectionResolution is a per-language reference lookup result,
// not evidence that this or any other language will be injected.
type OpenTelemetryInjectionResolution string

const (
	OpenTelemetryInjectionDisabled         OpenTelemetryInjectionResolution = "disabled"
	OpenTelemetryInjectionResolved         OpenTelemetryInjectionResolution = "resolved"
	OpenTelemetryInjectionMissing          OpenTelemetryInjectionResolution = "missing"
	OpenTelemetryInjectionInvalidReference OpenTelemetryInjectionResolution = "invalid_reference"
	OpenTelemetryInjectionUnknown          OpenTelemetryInjectionResolution = "unknown"
	OpenTelemetryInjectionDefaultResolved  OpenTelemetryInjectionResolution = "default_resolved"
	OpenTelemetryInjectionDefaultMissing   OpenTelemetryInjectionResolution = "default_missing"
	OpenTelemetryInjectionDefaultAmbiguous OpenTelemetryInjectionResolution = "default_ambiguous"
)

// OpenTelemetryInjectionRequest evaluates configuration for a hypothetical Pod created
// now. It does not describe the admission history of an existing Pod.
type OpenTelemetryInjectionRequest struct {
	// Language is the native injection component identifier: the exact suffix of
	// instrumentation.opentelemetry.io/inject-. It includes sdk and server modules
	// as well as application languages; it is not a provider-neutral language enum.
	Language string `json:"language"`
	// Source names the Pod, workload template's object, or Namespace whose
	// effective annotation was used. Pod=true can inherit a Namespace name.
	Source ContextRef `json:"source"`
	// Resolution: disabled, resolved, missing, invalid_reference, unknown,
	// default_resolved, default_missing, or default_ambiguous. Missing requires
	// a synced, caller-readable inventory; unknown never means absent. Unknown
	// can reflect hidden Namespace inheritance, a named ref that could not be
	// checked, or unreadable default-selection inventory; inspect the context
	// qualifiers and declared Instrumentation coordinates to choose a follow-up.
	Resolution OpenTelemetryInjectionResolution `json:"resolution"`
	// Instrumentation is the declared/selected reference. When Resolution is
	// unknown a named annotation still supplies coordinates, not existence proof.
	Instrumentation *ContextRef `json:"instrumentation,omitempty"`
	// AnnotationPath is the JSON pointer within Source, including Pod-template
	// nesting for workloads, and the escaped annotation key.
	AnnotationPath string `json:"annotationPath"`
	// AssumesOperatorCRDMode qualifies every true/default selection. If the
	// operator uses inline configuration instead, its selection can differ.
	AssumesOperatorCRDMode bool `json:"assumesOperatorCRDMode,omitempty"`
}

// TemplateDivergence reports differences between live Pods and the current
// template of their immediate ReplicaSet or Job. For a Pod, PodsCompared is 1
// and ExamplePod is empty. For a workload, the counts cover the current Pods
// compared (each against its own ReplicaSet or Job) and Differences describe
// ExamplePod. Differences that
// admission defaulting routinely produces (injected containers, added
// tolerations, limit-to-request copies) are not reported. Pre-computed by
// callers; access to every Pod and template behind it was checked there.
type TemplateDivergence struct {
	Summary       string `json:"summary"`
	PodsCompared  int    `json:"podsCompared"`
	PodsDiffering int    `json:"podsDiffering"`
	// PodsCapped: only the most recent Pods were compared.
	PodsCapped bool `json:"podsCapped,omitempty"`
	// PodsNotCompared counts current Pods left out because their own
	// template is unreadable or no longer exists.
	PodsNotCompared int      `json:"podsNotCompared,omitempty"`
	ExamplePod      string   `json:"examplePod,omitempty"`
	Baseline        string   `json:"baseline,omitempty"`
	Differences     []string `json:"differences"`
	// Sources lists objects that currently could have produced the
	// differences, every one named within a budget, plus what could not be
	// inspected. List order does not indicate likelihood.
	Sources []string `json:"sources,omitempty"`
}

// ContextTier signals how much enrichment is included. "basic" is the
// always-on tier; "diagnostic" carries extra signals and is only produced when
// explicitly requested.
type ContextTier string

const (
	TierBasic      ContextTier = "basic"
	TierDiagnostic ContextTier = "diagnostic"
)

// ContextRef is a typed pointer to another Kubernetes object that the
// subject relates to. Group is omitted for core/v1 kinds; Namespace is
// omitted for cluster-scoped objects. The structural reason for the link
// is implied by the parent field name (selectedBy → selector match,
// runsOn → node binding, etc.) rather than re-encoded per-ref.
type ContextRef struct {
	Kind      string `json:"kind"`
	Group     string `json:"group,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	// State qualifies a reference the subject declares, as
	// topology.ResourceRef.State does: "denied" when the caller may not read
	// the target, or "access_unverified" when Radar couldn't check the
	// caller's access to it. The
	// target's existence and state are unknown then. Empty means no qualifier
	// was recorded, which is not proof the target exists.
	State string `json:"state,omitempty"`
	// Label is what the relationship rule that linked this object says the
	// link means, set only on ruleReferences and ruleReferrers.
	Label string `json:"label,omitempty"`
}

// ScalerRef is one scaledBy entry: the scaler's identity plus, when the
// scaler is an HPA the caller may read, the same diagnosis the HPA's own
// context carries under hpaSummary. Scalers Radar does not diagnose (KEDA
// ScaledObject/ScaledJob) carry the identity alone.
type ScalerRef struct {
	ContextRef
	// ManagedBy names the KEDA ScaledObject that owns this HPA, when the HPA
	// is one KEDA created rather than one a person wrote.
	ManagedBy  *ContextRef `json:"managedBy,omitempty"`
	HPASummary *HPASummary `json:"hpaSummary,omitempty"`
}

// ManagerContext is what manages a resource, compacted from its ownership
// answer. It names no winner the evidence doesn't support.
type ManagerContext struct {
	// State: "agree" or "listed" (one GitOps manager's status lists it),
	// "disagree" (a list names it and its metadata names another manager),
	// "shared" (several lists name it), "claimed" (only its metadata names a
	// manager), "unknown" (no evidence, and Radar couldn't look everywhere) or
	// "none" (no evidence in what Radar reads; not "unmanaged"). A native Helm
	// release's annotations count only without GitOps evidence: Flux's
	// helm-controller writes them for the release it manages.
	State string `json:"state"`
	// Lead is the manager to look at first, when the state has one.
	Lead *ContextRef `json:"lead,omitempty"`
	// Via is the controller ancestor whose evidence answers, when the
	// resource's own doesn't, as for a Pod whose Deployment a list names.
	Via *ContextRef `json:"via,omitempty"`
	// ListedBy are the managers whose status lists name the resource, or
	// Via.
	ListedBy []ContextRef `json:"listedBy,omitempty"`
	// Claims are the managers the metadata of the resource, or Via, names,
	// with what checking each found.
	Claims []ManagerClaimContext `json:"claims,omitempty"`
	// AlsoClaimed are the managers named by the metadata of the objects the
	// walk passed and, with Via, of the resource itself: metadata commonly
	// inherited from a template or a parent, which didn't settle the question
	// but isn't disproven either.
	AlsoClaimed []ManagerClaimContext `json:"alsoClaimed,omitempty"`
	// Narrowed: the caller may read only part of what could name a manager.
	Narrowed bool `json:"narrowed,omitempty"`
}

// ManagerClaimContext is a manager named by metadata.
type ManagerClaimContext struct {
	Manager ContextRef `json:"manager"`
	// Check: "recorded", "omitted" (its list was read and doesn't name the
	// resource), "unreadable", "remote", "missing", "not-recording" (a native
	// Helm release), "unresolved" (no namespace), "withheld" (the caller may
	// not read the manager), "unchecked" (Radar couldn't establish what its list says),
	// "local" (the Sveltos profile exists here) or "off-cluster" (the claimed
	// ClusterProfile is absent locally and cannot be checked remotely).
	Check string `json:"check"`
	// RegisteredCluster is the destination registration named by a Sveltos claim.
	RegisteredCluster string `json:"registeredCluster,omitempty"`
	// On is the object whose metadata makes the claim, in AlsoClaimed.
	On *ContextRef `json:"on,omitempty"`
}

// ManagedByRef is the compact form of a "managed-by" pointer used in
// ResourceSummaryContext (list/search rows). Carries Kind alongside Source so
// consumers can distinguish e.g. a Flux Kustomization from a Flux
// HelmRelease without re-parsing Source. Native controller/spec references
// include Group unless their identity matches the built-in kind and group.
// "native" describes the relationship, including custom controllers, not a vendor.
type ManagedByRef struct {
	Kind      string `json:"kind"` // "Application" | "Kustomization" | "HelmRelease" | "Deployment" | "DaemonSet" | "StatefulSet" | "Rollout" | …
	Group     string `json:"group,omitempty"`
	Source    string `json:"source"` // "argocd" | "flux" | "helm" | "native"
	Name      string `json:"name"`
	Namespace string `json:"namespace,omitempty"`
}

// ResourceSummaryContext is the per-row enrichment attached to
// list_resources and search hits. The row-tier companion to
// ResourceContext (the detail-tier enrichment on GET responses) —
// bounded to triage facts. Always-on when the caller did not opt out via
// context=none.
type ResourceSummaryContext struct {
	CrossplanePause CrossplanePauseState `json:"crossplanePause,omitempty"`

	// ManagedBy is one controller-first inspection lead, not an edit target.
	ManagedBy *ManagedByRef `json:"managedBy,omitempty"`
	Health    string        `json:"health,omitempty"`
	// IssueCount is omitted at zero; an Omitted entry for issueCount instead
	// means the count is unknown.
	IssueCount int         `json:"issueCount,omitempty"`
	Scanned    *ScannedRef `json:"scanned,omitempty"`
	// Omitted qualifies missing or incomplete fields, including a present pointer.
	Omitted []OmittedField `json:"omitted,omitempty"`
}

// ScannedRef names the object a security-scan report (Trivy Operator) is
// about. A report can outlive the image it describes: a Deployment keeps old
// ReplicaSets after a rollout, and Trivy Operator keeps their reports when
// vulnerabilityScannerScanOnlyCurrentRevisions is false (its default, true,
// deletes them). Replicas is a scanned ReplicaSet's desired count, so zero
// usually marks findings about an image the workload no longer runs, though a
// Deployment scaled to zero reads zero too. Missing means the scanned object
// isn't in Radar's cache. Neither says the scanned image is what runs now.
type ScannedRef struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Container string `json:"container,omitempty"`
	Replicas  *int32 `json:"replicas,omitempty"`
	Missing   bool   `json:"missing,omitempty"`
}

// UsesBlock groups declared configuration, volume, image-pull and identity
// references from the workload PodSpec. It does not establish current usage.
type UsesBlock struct {
	ConfigMaps     []ContextRef `json:"configMaps,omitempty"`
	Secrets        []ContextRef `json:"secrets,omitempty"`
	ServiceAccount *ContextRef  `json:"serviceAccount,omitempty"`
	PVCs           []ContextRef `json:"pvcs,omitempty"`
}

type AppReferences struct {
	ServiceEnv              []ServiceEnvReference        `json:"serviceEnv,omitempty"`
	DuplicateEnv            []DuplicateEnvVarReference   `json:"duplicateEnv,omitempty"`
	RemovedServiceEnv       []RemovedServiceEnvReference `json:"removedServiceEnv,omitempty"`
	StaleSecretEnv          []StaleSecretEnvReference    `json:"staleSecretEnv,omitempty"`
	StaleSecretEnvTruncated bool                         `json:"staleSecretEnvTruncated,omitempty"`
}

type ServiceEnvReference struct {
	Status         string     `json:"status"`
	Container      string     `json:"container"`
	Env            string     `json:"env"`
	Value          string     `json:"value"`
	Service        ContextRef `json:"service"`
	ReferencedPort int32      `json:"referencedPort,omitempty"`
	ServicePorts   []string   `json:"servicePorts,omitempty"`
	Message        string     `json:"message,omitempty"`
}

type DuplicateEnvVarReference struct {
	Container         string                      `json:"container"`
	Env               string                      `json:"env"`
	Count             int                         `json:"count"`
	Occurrences       []DuplicateEnvVarOccurrence `json:"occurrences"`
	LastDeclaredValue string                      `json:"lastDeclaredValue"`
	Message           string                      `json:"message,omitempty"`
}

type DuplicateEnvVarOccurrence struct {
	// Path is a 0-based JSON pointer to the declaration in the object as
	// Radar last saw it, e.g. /spec/template/spec/containers/0/env/23.
	Path  string `json:"path"`
	Value string `json:"value"`
}

type RemovedServiceEnvReference struct {
	Container      string     `json:"container"`
	Env            string     `json:"env"`
	OldValue       string     `json:"oldValue"`
	Service        ContextRef `json:"service"`
	ReferencedPort int32      `json:"referencedPort,omitempty"`
	RemovedAt      time.Time  `json:"removedAt"`
	Message        string     `json:"message,omitempty"`
}

type StaleSecretEnvReference struct {
	Pod                string     `json:"pod,omitempty"`
	AffectedPods       int        `json:"affectedPods,omitempty"`
	Container          string     `json:"container"`
	Env                string     `json:"env,omitempty"`
	ReferenceKind      string     `json:"referenceKind"`
	EvidenceSource     string     `json:"evidenceSource"`
	Prefix             string     `json:"prefix,omitempty"`
	Secret             ContextRef `json:"secret"`
	Key                string     `json:"key,omitempty"`
	ContainerStartedAt time.Time  `json:"containerStartedAt"`
	SecretChangedAt    time.Time  `json:"secretChangedAt"`
	Message            string     `json:"message,omitempty"`
}

// ReferencedBy lists the objects whose own spec, status or labels name the
// subject, such as workloads, Ingresses and custom resources, with the paths
// that name it. Total counts what the caller may read; Items is capped. It is intentionally factual: dynamic API reads and app-specific
// naming conventions are not inferred.
type ReferencedBy struct {
	Total     int            `json:"total"`
	Items     []ReferenceUse `json:"items,omitempty"`
	Truncated bool           `json:"truncated,omitempty"`
}

type ReferenceUse struct {
	Kind      string   `json:"kind"`
	Group     string   `json:"group,omitempty"`
	Namespace string   `json:"namespace,omitempty"`
	Name      string   `json:"name"`
	Paths     []string `json:"paths,omitempty"`
}

// StatusSummary is the generic, deterministic status projection used for
// built-ins and CRDs. It intentionally carries raw condition facts rather than
// prose conclusions.
type StatusSummary struct {
	Phase      string             `json:"phase,omitempty"`
	Conditions []ConditionSummary `json:"conditions,omitempty"`
	// ConditionsTruncated reports a cap on the source array, before invalid entries are skipped.
	ConditionsTruncated bool `json:"conditionsTruncated,omitempty"`
}

// ConditionSummary preserves one Kubernetes condition as bounded factual
// evidence, including the generation for which a controller computed it.
type ConditionSummary struct {
	Type               string `json:"type"`
	Status             string `json:"status"`
	Reason             string `json:"reason,omitempty"`
	Message            string `json:"message,omitempty"`
	ObservedGeneration int64  `json:"observedGeneration,omitempty"`
	LastTransitionTime string `json:"lastTransitionTime,omitempty"`
}

// SchedulingSummary composes the independent scheduling decisions that can
// apply to one resource. Each observation retains the source's native detail
// instead of forcing admission, group placement, and Pod placement into one
// lifecycle.
type SchedulingSummary struct {
	Observations []SchedulingObservation `json:"observations,omitempty"`
}

// SchedulingObservation is one controller's decision for one scheduling
// domain and subject. Decision describes the domain, not the subject's whole
// lifecycle; provider-specific outcome and phase must be read together with
// it. Disruptions contains only affirmative conditions in the current object
// snapshot; historical transitions belong in Timeline. Adapters emit
// observations in a stable source-defined order.
type SchedulingObservation struct {
	Source            SchedulingSource   `json:"source"`
	Domain            SchedulingDomain   `json:"domain"`
	Subject           ContextRef         `json:"subject"`
	SubjectGeneration int64              `json:"subjectGeneration,omitempty"`
	Decision          SchedulingDecision `json:"decision"`
	PrimaryCondition  *ConditionSummary  `json:"primaryCondition,omitempty"`
	Queues            []SchedulingQueue  `json:"queues,omitempty"`
	Gates             []SchedulingGate   `json:"gates,omitempty"`
	Disruptions       []ConditionSummary `json:"disruptions,omitempty"`
	Kueue             *KueueScheduling   `json:"kueue,omitempty"`
}

// SchedulingSource identifies the controller or native API that produced an
// observation.
type SchedulingSource string

const (
	// SchedulingSourceKueue identifies Kueue Workload admission evidence.
	SchedulingSourceKueue SchedulingSource = "kueue"
)

// SchedulingDomain identifies the independent scheduling question answered by
// an observation.
type SchedulingDomain string

const (
	// SchedulingDomainAdmission answers whether a workload may consume quota
	// and start.
	SchedulingDomainAdmission SchedulingDomain = "admission"
	// SchedulingDomainGroupPlacement answers whether a multi-Pod group has been
	// placed as a unit.
	SchedulingDomainGroupPlacement SchedulingDomain = "group_placement"
	// SchedulingDomainPodPlacement answers whether an individual Pod can bind
	// to a node.
	SchedulingDomainPodPlacement SchedulingDomain = "pod_placement"
)

// SchedulingDecision is the normalized answer for one scheduling domain.
// Held means the subject's own state explicitly pauses progress. Unsatisfied
// means the controller evaluated the request but its requirements are not met,
// including when a referenced queue is inactive.
type SchedulingDecision string

const (
	// SchedulingDecisionSatisfied means the domain's requirements are met.
	SchedulingDecisionSatisfied SchedulingDecision = "satisfied"
	// SchedulingDecisionUnsatisfied means evaluated requirements are not met.
	SchedulingDecisionUnsatisfied SchedulingDecision = "unsatisfied"
	// SchedulingDecisionHeld means progress is explicitly paused.
	SchedulingDecisionHeld SchedulingDecision = "held"
	// SchedulingDecisionUnknown means the available evidence cannot answer.
	SchedulingDecisionUnknown SchedulingDecision = "unknown"
)

// SchedulingQueue describes a provider-owned queue in the scheduling path.
// Name remains available when RBAC prevents Radar from exposing a navigable
// Ref. Adapters order queues from submission toward entitlement and Roles in
// the constant order below; one queue may play both roles.
type SchedulingQueue struct {
	Name  string                `json:"name"`
	Roles []SchedulingQueueRole `json:"roles"`
	Ref   *ContextRef           `json:"ref,omitempty"`
}

// SchedulingQueueRole describes how a queue participates in admission.
type SchedulingQueueRole string

const (
	// SchedulingQueueSubmission is the queue to which the subject was
	// submitted.
	SchedulingQueueSubmission SchedulingQueueRole = "submission"
	// SchedulingQueueEntitlement is the queue or cohort that evaluates quota
	// entitlement.
	SchedulingQueueEntitlement SchedulingQueueRole = "entitlement"
)

// SchedulingGate is one named prerequisite for a scheduling decision. Name is
// provider-owned evidence; Ref is optional navigation and independently RBAC-
// gated. Decision describes this gate only. Adapters emit gates in a stable,
// actionable-first order.
type SchedulingGate struct {
	Kind                SchedulingGateKind `json:"kind"`
	Name                string             `json:"name"`
	Ref                 *ContextRef        `json:"ref,omitempty"`
	NativeState         string             `json:"nativeState,omitempty"`
	Decision            SchedulingDecision `json:"decision"`
	Message             string             `json:"message,omitempty"`
	LastTransitionTime  string             `json:"lastTransitionTime,omitempty"`
	RequeueAfterSeconds *int64             `json:"requeueAfterSeconds,omitempty"`
	RetryCount          *int64             `json:"retryCount,omitempty"`
}

// SchedulingGateKind identifies the native gate family without forcing all
// controllers to expose the same state vocabulary.
type SchedulingGateKind string

const (
	// SchedulingGateAdmissionCheck is a controller-managed admission check.
	SchedulingGateAdmissionCheck SchedulingGateKind = "admission_check"
	// SchedulingGatePreemption governs whether a workload may trigger
	// preemption; a closed gate does not by itself mean admission is blocked.
	SchedulingGatePreemption SchedulingGateKind = "preemption_gate"
	// SchedulingGatePodScheduling is a Pod spec scheduling gate.
	SchedulingGatePodScheduling SchedulingGateKind = "pod_scheduling_gate"
)

// KueueScheduling preserves Kueue-specific evidence alongside the normalized
// observation. Outcome describes terminal completion and must be interpreted
// with Phase and the observation Decision.
type KueueScheduling struct {
	Phase                      KueuePhase                `json:"phase"`
	Outcome                    KueueOutcome              `json:"outcome,omitempty"`
	Active                     *bool                     `json:"active,omitempty"`
	PodsReady                  *ConditionSummary         `json:"podsReady,omitempty"`
	WaitingForReplacementPods  *ConditionSummary         `json:"waitingForReplacementPods,omitempty"`
	PodSetAssignments          []KueuePodSetAssignment   `json:"podSetAssignments,omitempty"`
	PodSetAssignmentsTruncated bool                      `json:"podSetAssignmentsTruncated,omitempty"`
	RequeueState               *KueueRequeueState        `json:"requeueState,omitempty"`
	ConcurrentAdmission        *KueueConcurrentAdmission `json:"concurrentAdmission,omitempty"`
	Admission                  *KueueAdmissionState      `json:"admission,omitempty"`
	PendingPosition            *KueuePendingPosition     `json:"pendingPosition,omitempty"`
}

// KueuePhase is Radar's compact projection of the Kueue admission lifecycle.
type KueuePhase string

const (
	// KueuePhasePending means quota has not been reserved.
	KueuePhasePending KueuePhase = "pending"
	// KueuePhaseQuotaReserved means quota is reserved but admission is not
	// complete.
	KueuePhaseQuotaReserved KueuePhase = "quota_reserved"
	// KueuePhaseAdmitted means Kueue admitted the workload.
	KueuePhaseAdmitted KueuePhase = "admitted"
	// KueuePhaseFinished means Kueue reports a terminal condition.
	KueuePhaseFinished KueuePhase = "finished"
)

// KueueOutcome is the terminal result reported by Kueue.
type KueueOutcome string

const (
	// KueueOutcomeSucceeded is a successful terminal result.
	KueueOutcomeSucceeded KueueOutcome = "succeeded"
	// KueueOutcomeFailed is a failed terminal result.
	KueueOutcomeFailed KueueOutcome = "failed"
)

// KueuePodSetAssignment is the admitted count and resource assignment for one
// Kueue PodSet. Adapters emit assignments in stable name order and report
// truncation explicitly.
type KueuePodSetAssignment struct {
	Name               string                    `json:"name"`
	Count              *int64                    `json:"count,omitempty"`
	Resources          []KueueResourceAssignment `json:"resources,omitempty"`
	ResourcesTruncated bool                      `json:"resourcesTruncated,omitempty"`
}

// KueueResourceAssignment is one resource quantity and optional flavor. Flavor
// remains visible as native evidence when FlavorRef navigation is RBAC-denied.
type KueueResourceAssignment struct {
	Name      string      `json:"name"`
	Flavor    string      `json:"flavor,omitempty"`
	FlavorRef *ContextRef `json:"flavorRef,omitempty"`
	Usage     string      `json:"usage,omitempty"`
}

// KueueRequeueState is Kueue's retry count and next eligible admission time.
type KueueRequeueState struct {
	Count     *int64 `json:"count,omitempty"`
	RequeueAt string `json:"requeueAt,omitempty"`
}

// KueueConcurrentAdmission identifies the controller parent of a Kueue
// Workload variant. ParentName remains visible when ParentRef is RBAC-denied.
type KueueConcurrentAdmission struct {
	ParentName string      `json:"parentName"`
	ParentRef  *ContextRef `json:"parentRef,omitempty"`
}

// ExecutionSummary describes the root's last reported execution, not Pod
// readiness or object deletion. Exactly one detail block matches Controller;
// quantities stay there because controllers count different units and populations.
// SubjectGeneration identifies the spec revision of this execution subject.
// PrimaryCondition.ObservedGeneration applies only to that condition, not to
// counters or the whole snapshot.
// SuspendRequested is intent: nil means unavailable, false means not requested.
type ExecutionSummary struct {
	Controller        ExecutionController `json:"controller"`
	SubjectGeneration int64               `json:"subjectGeneration,omitempty"`
	Phase             ExecutionPhase      `json:"phase"`
	Outcome           ExecutionOutcome    `json:"outcome,omitempty"`
	PrimaryCondition  *ConditionSummary   `json:"primaryCondition,omitempty"`
	NativeState       string              `json:"nativeState,omitempty"`
	SuspendRequested  *bool               `json:"suspendRequested,omitempty"`
	JobSet            *JobSetExecution    `json:"jobset,omitempty"`
}

type ExecutionController string

const ExecutionControllerJobSet ExecutionController = "jobset"

// Pending requires observed inactivity; absent evidence is Unknown. Active
// includes startup, retries and cleanup, not proof that user code is running.
// Suspended requires controller evidence, not just requested intent. Finished
// requires a root outcome; all other phases omit it. Child failures are not root outcomes.
type ExecutionPhase string

const (
	ExecutionPending   ExecutionPhase = "pending"
	ExecutionActive    ExecutionPhase = "active"
	ExecutionSuspended ExecutionPhase = "suspended"
	ExecutionFinished  ExecutionPhase = "finished"
	ExecutionUnknown   ExecutionPhase = "unknown"
)

// ExecutionOutcome is extensible. Consumers must retain unfamiliar values as
// unclassified outcomes rather than coerce them to success or failure.
type ExecutionOutcome string

const (
	ExecutionSucceeded ExecutionOutcome = "succeeded"
	ExecutionFailed    ExecutionOutcome = "failed"
)

// JobSetExecution keeps declarations separate from reported child-Job counts.
// ObservedRoles counts reported entries, not identity completeness or freshness.
// Nil observed groups mean unavailable; present zero values mean observed zero.
type JobSetExecution struct {
	DeclaredRoles int64                `json:"declaredRoles"`
	DeclaredJobs  int64                `json:"declaredJobs"`
	ObservedRoles *int64               `json:"observedRoles,omitempty"`
	Jobs          *ChildJobCounts      `json:"jobs,omitempty"`
	Restarts      *JobSetRestartCounts `json:"restarts,omitempty"`
}

// ChildJobCounts uses the child-Job semantics shared by JobSet and TrainJob.
// Ready can include completed Pods, active can include Pending Pods, and the
// counters overlap. A nil block distinguishes unreported status from zero.
type ChildJobCounts struct {
	Ready     int64 `json:"ready"`
	Active    int64 `json:"active"`
	Succeeded int64 `json:"succeeded"`
	Failed    int64 `json:"failed"`
	Suspended int64 `json:"suspended"`
}

// JobSetRestartCounts separates global and individual Job recreation and the
// counts charged to the restart limit. These are not in-place/container retries.
type JobSetRestartCounts struct {
	Global                    *int64 `json:"global,omitempty"`
	GlobalCountTowardsMax     *int64 `json:"globalCountTowardsMax,omitempty"`
	Individual                *int64 `json:"individual,omitempty"`
	IndividualCountTowardsMax *int64 `json:"individualCountTowardsMax,omitempty"`
}

type PodSummary struct {
	Phase        string                  `json:"phase,omitempty"`
	Ready        bool                    `json:"ready"`
	RestartCount int32                   `json:"restartCount,omitempty"`
	Containers   []ContainerStateSummary `json:"containers,omitempty"`
}

type ContainerStateSummary struct {
	Name                  string `json:"name"`
	Ready                 bool   `json:"ready"`
	RestartCount          int32  `json:"restartCount,omitempty"`
	State                 string `json:"state,omitempty"`
	Reason                string `json:"reason,omitempty"`
	LastTerminationReason string `json:"lastTerminationReason,omitempty"`
}

type WorkloadSummary struct {
	Replicas    *ReplicaSummary     `json:"replicas,omitempty"`
	Conditions  []ConditionSummary  `json:"conditions,omitempty"`
	RolloutRisk *RolloutRiskSummary `json:"rolloutRisk,omitempty"`
}

type ReplicaSummary struct {
	Desired     int32 `json:"desired,omitempty"`
	Ready       int32 `json:"ready,omitempty"`
	Available   int32 `json:"available,omitempty"`
	Updated     int32 `json:"updated,omitempty"`
	Unavailable int32 `json:"unavailable,omitempty"`
}

type RolloutRiskSummary struct {
	Reason                 string `json:"reason"`
	Replicas               int32  `json:"replicas"`
	MaxSurge               string `json:"maxSurge"`
	MaxUnavailable         string `json:"maxUnavailable"`
	ResolvedMaxSurge       int32  `json:"resolvedMaxSurge"`
	ResolvedMaxUnavailable int32  `json:"resolvedMaxUnavailable"`
	Message                string `json:"message"`
	Action                 string `json:"action"`
}

// ServiceSummary adds realized backend state for a Service. The raw Service
// spec already contains type/ports/selector; this block focuses on facts that
// require looking at related resources.
type ServiceSummary struct {
	SelectedPods *PodSelectionSummary `json:"selectedPods,omitempty"`
	// Workloads groups the selected Pods by the workload that runs them. Set
	// only when they come from more than one workload, which is often
	// deliberate (canary, blue/green); the mixed_backends warning is
	// what marks it as a likely mistake.
	Workloads []ServiceBackendWorkload `json:"workloads,omitempty"`
	// WorkloadsTruncated: more workloads were selected than Workloads lists.
	WorkloadsTruncated bool `json:"workloadsTruncated,omitempty"`
	// MixedBackends explains the mixed_backends warning: the workloads,
	// whether they are different applications, and any targetPort some of
	// them don't declare.
	MixedBackends string           `json:"mixedBackends,omitempty"`
	Warnings      []ServiceWarning `json:"warnings,omitempty"`
}

type ServiceBackendWorkload struct {
	ContextRef
	Pods  int `json:"pods"`
	Ready int `json:"ready"`
}

type PodSelectionSummary struct {
	Total        int          `json:"total"`
	Ready        int          `json:"ready"`
	NotReady     int          `json:"notReady,omitempty"`
	ReadyPods    []ContextRef `json:"readyPods,omitempty"`
	NotReadyPods []ContextRef `json:"notReadyPods,omitempty"`
	Truncated    bool         `json:"truncated,omitempty"`
}

type ServiceWarning string

const (
	ServiceWarningNoSelector     ServiceWarning = "no_selector"
	ServiceWarningNoSelectedPods ServiceWarning = "no_selected_pods"
	ServiceWarningNoReadyPods    ServiceWarning = "no_ready_pods"
	// ServiceWarningMixedBackends: the selected workloads run
	// different image repositories, or some declare the numeric targetPort
	// while others declare other ports but not it.
	ServiceWarningMixedBackends ServiceWarning = "mixed_backends"
)

type IngressSummary struct {
	Class           string           `json:"class,omitempty"`
	Addresses       []string         `json:"addresses,omitempty"`
	BackendServices []ContextRef     `json:"backendServices,omitempty"`
	TLSSecrets      []ContextRef     `json:"tlsSecrets,omitempty"`
	Warnings        []IngressWarning `json:"warnings,omitempty"`
}

type IngressWarning string

const (
	IngressWarningNoAddress IngressWarning = "no_address"
	IngressWarningNoClass   IngressWarning = "no_class"
	IngressWarningNoRules   IngressWarning = "no_rules"
)

type NodeSummary struct {
	Lifecycle     *health.NodeLifecycleState `json:"lifecycle,omitempty"`
	ReadyStatus   string                     `json:"readyStatus,omitempty"`
	Unschedulable bool                       `json:"unschedulable,omitempty"`
	Capacity      map[string]string          `json:"capacity,omitempty"`
	Allocatable   map[string]string          `json:"allocatable,omitempty"`
	Taints        []TaintSummary             `json:"taints,omitempty"`
	Warnings      []NodeWarning              `json:"warnings,omitempty"`
}

type TaintSummary struct {
	Key    string `json:"key"`
	Value  string `json:"value,omitempty"`
	Effect string `json:"effect"`
}

type NodeWarning string

const (
	NodeWarningUnschedulable      NodeWarning = "unschedulable"
	NodeWarningNotReady           NodeWarning = "not_ready"
	NodeWarningDiskPressure       NodeWarning = "disk_pressure"
	NodeWarningMemoryPressure     NodeWarning = "memory_pressure"
	NodeWarningPIDPressure        NodeWarning = "pid_pressure"
	NodeWarningNetworkUnavailable NodeWarning = "network_unavailable"
)

type PVCSummary struct {
	Phase            string       `json:"phase,omitempty"`
	StorageClassName string       `json:"storageClassName,omitempty"`
	VolumeName       string       `json:"volumeName,omitempty"`
	RequestedStorage string       `json:"requestedStorage,omitempty"`
	CapacityStorage  string       `json:"capacityStorage,omitempty"`
	AccessModes      []string     `json:"accessModes,omitempty"`
	VolumeMode       string       `json:"volumeMode,omitempty"`
	Provisioner      string       `json:"provisioner,omitempty"`
	SelectedNode     string       `json:"selectedNode,omitempty"`
	BindCompleted    string       `json:"bindCompleted,omitempty"`
	Warnings         []PVCWarning `json:"warnings,omitempty"`
}

type PVCWarning string

const (
	PVCWarningPending PVCWarning = "pending"
	PVCWarningLost    PVCWarning = "lost"
)

type JobSummary struct {
	Active                   int32                     `json:"active,omitempty"`
	Succeeded                int32                     `json:"succeeded,omitempty"`
	Failed                   int32                     `json:"failed,omitempty"`
	Completions              int32                     `json:"completions,omitempty"`
	Parallelism              int32                     `json:"parallelism,omitempty"`
	BackoffLimit             int32                     `json:"backoffLimit,omitempty"`
	Suspended                bool                      `json:"suspended,omitempty"`
	ContainerCompletionSplit *ContainerCompletionSplit `json:"containerCompletionSplit,omitempty"`
}

type CronJobSummary struct {
	Schedule                 string                    `json:"schedule,omitempty"`
	Suspended                bool                      `json:"suspended,omitempty"`
	ActiveJobs               []ContextRef              `json:"activeJobs,omitempty"`
	LastScheduleTime         string                    `json:"lastScheduleTime,omitempty"`
	LastSuccessfulTime       string                    `json:"lastSuccessfulTime,omitempty"`
	ContainerCompletionSplit *ContainerCompletionSplit `json:"containerCompletionSplit,omitempty"`
}

// ContainerCompletionSplit is a fact-only observation. The running containers
// must be inspected before treating any as a stuck sidecar.
type ContainerCompletionSplit struct {
	Pod               string   `json:"pod,omitempty"`
	Job               string   `json:"job,omitempty"`
	ExitedContainer   string   `json:"exitedContainer,omitempty"`
	RunningContainers []string `json:"runningContainers,omitempty"`
	SinceSeconds      int64    `json:"sinceSeconds,omitempty"`
	Note              string   `json:"note,omitempty"`
}

type HPASummary struct {
	State   string             `json:"state"`
	Summary string             `json:"summary"`
	Target  *ContextRef        `json:"target,omitempty"`
	Bounds  *HPAReplicaBounds  `json:"bounds,omitempty"`
	Metrics []HPAMetricSummary `json:"metrics,omitempty"`
	Reasons []HPAReasonSummary `json:"reasons,omitempty"`
}

type HPAReplicaBounds struct {
	Min                int32 `json:"min"`
	Max                int32 `json:"max"`
	Current            int32 `json:"current"`
	Desired            int32 `json:"desired"`
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	Generation         int64 `json:"generation,omitempty"`
}

type HPAReasonSummary struct {
	ID              string `json:"id"`
	Message         string `json:"message"`
	Detail          string `json:"detail,omitempty"`
	ConditionType   string `json:"conditionType,omitempty"`
	ConditionReason string `json:"conditionReason,omitempty"`
}

type HPAMetricSummary struct {
	Type    string `json:"type"`
	Name    string `json:"name"`
	Current string `json:"current,omitempty"`
	Target  string `json:"target,omitempty"`
	Status  string `json:"status"`
}

// IssueSummary is a rollup of internal issue-engine findings scoped to
// the subject resource. Pre-computed by callers and passed into the
// generator — this package does not import internal/issues.
type IssueSummary struct {
	Count           int    `json:"count"`
	HighestSeverity string `json:"highestSeverity,omitempty"`
	TopReason       string `json:"topReason,omitempty"`
	// TopSubject names the resource the top issue is about when that isn't
	// the summarized resource, such as the NetworkPolicy isolating a Service,
	// so a reader can go to it without another lookup.
	TopSubject *ContextRef    `json:"topSubject,omitempty"`
	BySource   map[string]int `json:"bySource,omitempty"`
	// Unchecked lists checks Radar couldn't make that it attributes to this
	// resource, so an absent issue there is not established. Count can be 0
	// with it. Its absence means no such gap was attributed, not that every
	// check about the resource was made.
	Unchecked []issuesapi.UncheckedSource `json:"unchecked,omitempty"`
}

// AuditSummary is a rollup of static posture findings scoped to the subject
// resource. HighestSeverity uses the canonical Checks severity ladder; it is
// remediation priority, not proof of an active outage.
type AuditSummary struct {
	// MissingInputs describes unavailable inputs in the underlying audit scan,
	// not additional findings or proof that this resource failed a check.
	MissingInputs   []string `json:"missingInputs,omitempty"`
	Count           int      `json:"count"`
	HighestSeverity string   `json:"highestSeverity,omitempty"`
	TopFinding      string   `json:"topFinding,omitempty"`
}

// PolicySummary aggregates external policy-engine signals. Only Kyverno
// is wired in v1; the type is a struct (not a map) so additional engines
// can be added without breaking JSON consumers.
type PolicySummary struct {
	Kyverno *KyvernoSummary `json:"kyverno,omitempty"`
}

// KyvernoSummary rolls up PolicyReport results for the subject. Top
// carries up to 3 noteworthy findings.
type KyvernoSummary struct {
	Fail int              `json:"fail"`
	Warn int              `json:"warn"`
	Pass int              `json:"pass"`
	Top  []KyvernoFinding `json:"top,omitempty"`
}

// KyvernoFinding is a single PolicyReport result for the subject.
type KyvernoFinding struct {
	Policy  string `json:"policy"`
	Rule    string `json:"rule"`
	Result  string `json:"result"`
	Message string `json:"message,omitempty"`
}

// OmittedField records an unavailable field or an incomplete value. A readable
// managedBy prefix can coexist with a note that its controller walk is incomplete.
// Paths are relative to the containing resourceContext or summaryContext:
//   - top-level field: bare name (e.g. "selectedBy")
//   - nested: dotted path (e.g. "policySummary.kyverno")
//   - whole resourceContext skipped: "*"
type OmittedField struct {
	Field  string        `json:"field"`
	Reason OmittedReason `json:"reason"`
}

// OmittedReason explains an unavailable field or incomplete value.
type OmittedReason string

const (
	OmittedRBACDenied     OmittedReason = "rbac_denied"
	OmittedBudgetExceeded OmittedReason = "budget_exceeded"
	OmittedCacheCold      OmittedReason = "cache_cold"
	OmittedNotInstalled   OmittedReason = "not_installed"
	OmittedUnavailable    OmittedReason = "unavailable"
)

// ReflectionContext contains declared metadata and authorized cached observations,
// never a synchronization verdict. VisibleMirrors is not a complete inventory.
type ReflectionContext struct {
	DeclaredSource        string       `json:"declaredSource,omitempty"`
	Source                *ContextRef  `json:"source,omitempty"`
	SourceResourceVersion string       `json:"sourceResourceVersion,omitempty"`
	RecordedSourceVersion string       `json:"recordedSourceVersion,omitempty"`
	RecordedAt            string       `json:"recordedAt,omitempty"`
	Automatic             *bool        `json:"automatic,omitempty"`
	VisibleMirrors        []ContextRef `json:"visibleMirrors,omitempty"`
	Truncated             bool         `json:"truncated,omitempty"`
}

// ChildrenContext previews direct owner-reference children of any resource kind,
// not an operator's runtime set. An absent block is not an empty inventory.
type ChildrenContext struct {
	Items []ContextRef `json:"items"`
	// Complete means every direct child in the caller-readable scope is included.
	// False means this was not established, not necessarily that children are missing.
	// Uncollected kinds, loading/read/unresolved inventory gaps or truncation
	// make this false, without implying a runtime failure.
	Complete bool `json:"complete"`
	// Narrowed means permissions may exclude children, not that hidden children exist.
	Narrowed bool `json:"narrowed,omitempty"`
	// Truncated means known children were omitted by the response cap.
	// When true, Complete is false; false does not rule out inventory gaps.
	Truncated bool `json:"truncated,omitempty"`
}

// ServiceAccountSummary distinguishes declared Secret associations from pull
// credentials. Neither list asserts that an existing Pod reads those Secrets.
type ServiceAccountSummary struct {
	SecretRefs       []ContextRef `json:"secretRefs,omitempty"`
	ImagePullSecrets []ContextRef `json:"imagePullSecrets,omitempty"`
}
