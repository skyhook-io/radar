package k8s

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	authv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/skyhook-io/radar/internal/cloud"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/capacityapi"
	"github.com/skyhook-io/radar/pkg/k8score"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"golang.org/x/sync/singleflight"
)

// ResourcePermissions indicates which resource types the user can list/watch
type ResourcePermissions struct {
	Pods                     bool `json:"pods"`
	Services                 bool `json:"services"`
	Deployments              bool `json:"deployments"`
	DaemonSets               bool `json:"daemonSets"`
	StatefulSets             bool `json:"statefulSets"`
	ReplicaSets              bool `json:"replicaSets"`
	Ingresses                bool `json:"ingresses"`
	IngressClasses           bool `json:"ingressClasses"`
	ConfigMaps               bool `json:"configMaps"`
	Secrets                  bool `json:"secrets"`
	Events                   bool `json:"events"`
	PersistentVolumeClaims   bool `json:"persistentVolumeClaims"`
	Nodes                    bool `json:"nodes"`
	Namespaces               bool `json:"namespaces"`
	Jobs                     bool `json:"jobs"`
	CronJobs                 bool `json:"cronJobs"`
	HorizontalPodAutoscalers bool `json:"horizontalPodAutoscalers"`
	PersistentVolumes        bool `json:"persistentVolumes"`
	StorageClasses           bool `json:"storageClasses"`
	PodDisruptionBudgets     bool `json:"podDisruptionBudgets"`
	NetworkPolicies          bool `json:"networkPolicies"`
	ServiceAccounts          bool `json:"serviceAccounts"`
	Roles                    bool `json:"roles"`
	ClusterRoles             bool `json:"clusterRoles"`
	RoleBindings             bool `json:"roleBindings"`
	ClusterRoleBindings      bool `json:"clusterRoleBindings"`
	LimitRanges              bool `json:"limitRanges"`
	ResourceQuotas           bool `json:"resourceQuotas"`
	Gateways                 bool `json:"gateways"`
	HTTPRoutes               bool `json:"httpRoutes"`
	VerticalPodAutoscalers   bool `json:"verticalPodAutoscalers"`
}

// PermissionCheckResult holds the result of resource access probes.
//
// Two views over the same probe pass:
//   - Perms / NamespaceScoped / Namespace: a uniform projection (Perm=true if
//     any scope works; NamespaceScoped=true if at least one kind ended up
//     namespace-scoped). Used by callers that just want a "can the user see
//     anything?" answer.
//   - Scopes / ScopeNamespaces: the per-kind authoritative map that drives
//     informer wiring — some kinds may be cluster-wide while others are
//     namespace-scoped on the same cluster, and a namespace-scoped kind may
//     be readable in several explicitly named namespaces.
type PermissionCheckResult struct {
	Perms           *ResourcePermissions
	NamespaceScoped bool   // True if at least one resource type ended up namespace-scoped
	Namespace       string // The fallback namespace used for namespace-scoped probes
	// NamespaceProbeErrors keeps each credential rejection (401) a kind's
	// namespace probes hit, by kind and namespace, including kinds another
	// namespace's probe enabled.
	NamespaceProbeErrors map[string]map[string]error
	// ProbeErrors keeps a 401 for each kind that ended disabled because of
	// one, and nothing else: credentialsRejectedEverywhere counts its entries
	// against Scopes.
	ProbeErrors              map[string]error
	Scopes                   map[string]k8score.ResourceScope
	ScopeNamespaces          map[string][]string // Per-kind namespace-scoped informer fanout; nil/empty means use Scopes[key].Namespace
	ScopeCandidates          []string            // The candidate namespaces the probe walked — the dynamic CRD cache probes these per-GVR as its namespace fallbacks
	ScopeCandidatesTruncated bool                // Candidate set is incomplete: namespace enumeration was non-authoritative or MaxScopeCandidates omitted entries
	// DeniedNamespaces holds, per kind, the candidate namespaces whose list
	// returned 403. A candidate in neither this nor the kind's grants wasn't
	// answered: the probe ran out of time, hit a transient error, or had its
	// credentials rejected.
	DeniedNamespaces map[string][]string
}

// CredentialRejectedNamespaces returns, sorted, the namespaces among
// namespaces (nil: every namespace) where Kubernetes rejected Radar's
// credentials (401) when it checked its access to resource.
func (r *PermissionCheckResult) CredentialRejectedNamespaces(resource string, namespaces []string) []string {
	if r == nil {
		return nil
	}
	var out []string
	for ns, err := range r.NamespaceProbeErrors[resource] {
		if apierrors.IsUnauthorized(err) && (namespaces == nil || slices.Contains(namespaces, ns)) {
			out = append(out, ns)
		}
	}
	slices.Sort(out)
	return out
}

type OwnerAccessSetup struct {
	NamespaceScoped bool              `json:"namespaceScoped"`
	Mode            string            `json:"mode"`
	Blocked         map[string]string `json:"blocked,omitempty"`
}

// Capabilities represents the features available based on RBAC permissions
type Capabilities struct {
	OwnerAccess      *[]string         `json:"ownerAccess,omitempty"`
	OwnerAccessSetup *OwnerAccessSetup `json:"ownerAccessSetup,omitempty"`
	ConfigManagement string            `json:"configManagement"`
	Exec             bool              `json:"exec"` // Can create pods/exec (terminal feature)
	PodExecUID       bool              `json:"podExecUID,omitempty"`
	PodDebugImage    string            `json:"podDebugImage,omitempty"`
	PodDebug         bool              `json:"podDebug,omitempty"` // Scoped to the requested namespace.
	LocalTerminal    bool              `json:"localTerminal"`      // Local terminal available (not in-cluster, not disabled)
	ClusterProxy     bool              `json:"clusterProxy"`       // A per-context proxy can be saved (PUT /api/contexts/{name}/proxy)
	LocalShell       string            `json:"localShell"`         // Shell family where a hand-off command runs: "powershell" on Windows, else "posix"
	Logs             bool              `json:"logs"`               // Can get pods/log (log viewer)
	PortForward      bool              `json:"portForward"`        // Can create pods/portforward
	// NamespaceProtected: the requested namespace is blocked in Radar for this
	// person, so the UI offers no write, shell or port-forward there at all,
	// not even a kubectl command to copy.
	NamespaceProtected     bool                                  `json:"namespaceProtected,omitempty"`
	Secrets                bool                                  `json:"secrets"`          // Can list secrets
	SecretsUpdate          bool                                  `json:"secretsUpdate"`    // Can update secrets (inline editing)
	SecretCollection       SecretCollection                      `json:"secretCollection"` // Whether Radar collects Secrets (--secret-access)
	HelmWrite              bool                                  `json:"helmWrite"`        // Helm write ops (detected via secrets/create as sentinel RBAC check)
	NodeWrite              bool                                  `json:"nodeWrite"`        // Can patch nodes (cordon/uncordon/drain)
	WorkloadWrites         WorkloadWritePermissions              `json:"workloadWrites"`   // Permissions for workload actions
	MCPReadOnly            bool                                  `json:"mcpReadOnly"`
	MCPExecTools           bool                                  `json:"mcpExecTools"`
	MCPHelmTools           bool                                  `json:"mcpHelmTools"` // Native Helm MCP tool registered; target Kubernetes permissions still required
	MCPHTTPTools           bool                                  `json:"mcpHttpTools"`
	MCPApplicationEvidence bool                                  `json:"mcpApplicationEvidence"`
	MCPEnabled             bool                                  `json:"mcpEnabled"`                // MCP server is running
	Deployment             DeploymentInfo                        `json:"deployment"`                // How / where this Radar binary is running. Tells the UI which chrome to render or suppress (e.g. embedded mode hides the cluster headline + local-MCP card because the hub already renders both).
	Features               FeatureCapabilities                   `json:"features"`                  // Versioned server features that newer embedded frontends must negotiate
	ReviewedActions        *pkgactions.ReviewedActionsCapability `json:"reviewedActions,omitempty"` // Review-capable D4 action IDs and contract version
	AuthEnabled            bool                                  `json:"authEnabled,omitempty"`     // Auth is enabled on the server
	Username               string                                `json:"username,omitempty"`        // Authenticated username (when auth enabled)
	Resources              *ResourcePermissions                  `json:"resources,omitempty"`       // Per-resource-type permissions
	Visibility             *VisibilitySummary                    `json:"visibility,omitempty"`      // Present when resource visibility is limited enough to make diagnostics incomplete
	Karpenter              IntegrationCapability                 `json:"karpenter"`                 // Per-request Karpenter discovery + NodePool read state; populated by the HTTP layer after user SAR.
	PolicyReports          *PolicyReportStatus                   `json:"policyReports,omitempty"`   // Why the Kyverno PolicyReport index is (or is not) populated, so an empty policy view can say which.
	CloudConnect           *CloudConnectCapability               `json:"cloudConnect,omitempty"`
	// Impersonation reports how Radar impersonates users; omitted when it
	// doesn't impersonate (sign-in off, or user-token mode).
	Impersonation *ImpersonationCapability `json:"impersonation,omitempty"`
	// NodeDebug overrides Exec for the node terminal. It is false for Cloud
	// non-owners and shared installs without sign-in. Constrained impersonation
	// checks the debug pod permissions in default separately.
	NodeDebug *bool `json:"nodeDebug,omitempty"`
	// Reasons says why each false capability above is false, keyed by its
	// JSON name ("exec", "workloadWrites.deployments"). Constrained
	// impersonation only; a false capability with no entry is the user's own
	// permission, as before.
	Reasons map[string]AccessReason `json:"reasons,omitempty"`
	// Needs names, for each capability the ceiling refused, what the operator
	// would grant to allow it ("operate in shop"), keyed like Reasons.
	Needs map[string]CeilingNeed `json:"needs,omitempty"`
	// GPUAdvisory: always true on current Radar; kept for older Hub clients
	// that check this flag alongside features.gpuAdvisory.
	GPUAdvisory bool `json:"gpuAdvisory,omitempty"`

	// SubstrateLocalConnection allows reading and editing the saved connection on a private local Radar.
	SubstrateLocalConnection bool `json:"substrateLocalConnection"`

	// ChecksIncomplete: an access check errored, so a false above may be a
	// failed check rather than a denial. The server re-checks after a short
	// TTL; the UI should refetch soon.
	ChecksIncomplete bool `json:"checksIncomplete,omitempty"`

	// HelmWriteUnavailable records a failed or unavailable Helm-write lookup from CheckCapabilities.
	// It is internal preflight state, not a wire capability.
	HelmWriteUnavailable bool `json:"-"`
}

type IntegrationCapability struct {
	State      capacityapi.IntegrationState `json:"state"`
	ReasonCode string                       `json:"reasonCode,omitempty"`
	// CacheUnavailable marks "integration detected but its cache cannot serve
	// right now" — a distinct condition every consumer must map to unavailable
	// coverage, never to an observed/available source.
	CacheUnavailable bool `json:"cacheUnavailable,omitempty"`
}

// CloudConnectCapability tells the frontend which Cloud-connect lane this
// deployment gets: "driver" (the in-product connect flow can run here) or
// "wizard" (route to the Hub's connect wizard at AppURL instead).
type CloudConnectCapability struct {
	Lane   string `json:"lane"`
	AppURL string `json:"appUrl"`
	// APIURL is the Hub API origin the connect dialog reads its live copy
	// from. Omitted when the dialog must not fetch — the frontend treats its
	// absence as "render the compiled-in copy", so disabling the fetch is a
	// server-side decision rather than client policy.
	APIURL string `json:"apiUrl,omitempty"`
	// HintsOff hides the in-app Radar Cloud hints (RADAR_CLOUD_HINTS=off)
	// while the Radar Cloud button stays.
	HintsOff bool `json:"hintsOff,omitempty"`
}

// FeatureCapabilities advertises endpoints by meaning rather than by version,
// so an embedding host running a newer frontend (Radar Hub) can tell what this
// binary serves. A flag, once added, is always true here: older binaries simply
// lack it, and the frontend falls back to a minimum-version check for them.
//
// A new endpoint that the frontend calls as an optional feature gets its flag
// here in the same change, plus an entry in web/src/api/radarFeatures.ts
// (TestFeatureFlagsHaveFrontendGates enforces the pairing).
type FeatureCapabilities struct {
	// GET /api/architecture — heuristic business-architecture view in Topology.
	Architecture bool `json:"architecture"`
	// GET /api/architecture?signals=1 — opt-in Health & Changes and Entry & Policy lens signals.
	ArchitectureSignals bool `json:"architectureSignals"`
	// GET /api/architecture/endpoints — compact structured ingress/outbound/cloud-identity inventory.
	ArchitectureEndpoints bool `json:"architectureEndpoints"`
	HelmSourceIdentity    bool `json:"helmSourceIdentity"`
	// GET /api/helm/inventory and /api/helm/inventory/{namespace}/{name}, and
	// error_code release_read_denied on a Helm release read.
	HelmInventory bool `json:"helmInventory"`
	// With Secret collection off (secretCollection disabled-by-policy), a
	// signed-in person's Secrets list and Secret page are read live as them.
	SecretLiveRead       bool `json:"secretLiveRead"`
	SecretReveal         bool `json:"secretReveal"`
	DatadogRightsizing   bool `json:"datadogRightsizing"`
	DatadogAgentPresence bool `json:"datadogAgentPresence"`
	SveltosInventory     bool `json:"sveltosInventory"`
	ResourceReadCoverage bool `json:"resourceReadCoverage"`
	SearchCoverage       bool `json:"searchCoverage"`
	ApplicationEvidence  bool `json:"applicationEvidence"`
	SearchEventContent   bool `json:"searchEventContent"`
	YAMLReview           bool `json:"yamlReview"`
	YAMLSchemas          bool `json:"yamlSchemas"`
	WorkloadImages       bool `json:"workloadImages"`
	DeploymentPause      bool `json:"deploymentPause"`
	// GET /api/prometheus/substrate/workerpools/{namespace}/{name} and /api/prometheus/substrate/nodes/{name}.
	SubstrateHealthMetrics bool `json:"substrateHealthMetrics"`
	ResourceIssues         bool `json:"resourceIssues"`        // GET /api/issues/resource/{kind}/{namespace}/{name}
	ResourceIssueCoverage  bool `json:"resourceIssueCoverage"` // Resource issues with ?coverage=1
	ResourceActiveChaos    bool `json:"resourceActiveChaos"`   // GET /api/issues/resource/{kind}/{namespace}/{name}/chaos
	// Resource issues with ?correlate=<issueID>: that issue's correlated
	// changes over a window anchored on when it was first seen; and
	// GET /api/issues/recent-changes, the one change each listed issue row
	// names.
	IssueCorrelation bool `json:"issueCorrelation"`
	PodDebugAccess   bool `json:"podDebugAccess"`
	// POST /api/pods/{namespace}/{name}/debug accepts {profile}; an older Radar
	// ignores it and starts an Automatic container.
	PodDebugProfiles bool `json:"podDebugProfiles"`
	PodDebugStop     bool `json:"podDebugStop"`    // POST /api/pods/{namespace}/{name}/debug/stop
	PodEnvironment   bool `json:"podEnvironment"`  // GET /api/pods/{namespace}/{name}/environment
	PolicyResource   bool `json:"policyResource"`  // GET /api/policy/resource/{kind}/{namespace}/{name}
	WorkloadHistory  bool `json:"workloadHistory"` // GET /api/workloads/{kind}/{namespace}/{name}/history
	WorkloadSource   bool `json:"workloadSource"`  // GET /api/workloads/{kind}/{ns}/{name}/source
	// Substrate workspace routes, including /api/substrate/workerpools/{namespace}/{name}.
	SubstrateWorkspace bool `json:"substrateWorkspace"`
	RunningCodeHistory bool `json:"runningCodeHistory"`
	// kagent Agent attribution on Substrate's actors, templates and workers,
	// the agent and kagent filters of GET /api/substrate/actors, and GET
	// /api/substrate/kagent/agents/{namespace}/{name}/sessions. An older
	// Radar ignores the filters and lists every actor.
	KagentAttribution bool `json:"kagentAttribution"`
	// GET /api/kagent/workspace, GET /api/substrate/kagent/summary and kagent=sessions on the actors list.
	KagentWorkspace bool `json:"kagentWorkspace"`
	// The workspace and its read/action surfaces, excluding protection setup.
	CNPGWorkspace       bool `json:"cnpgWorkspace"`
	CNPGProtectionSetup bool `json:"cnpgProtectionSetup"`
	CNPGPostureChecks   bool `json:"cnpgPostureChecks"` // Cluster posture Checks in the workspace's audit findings
	// GET /api/agentsandbox/workspace
	AgentSandboxWorkspace bool `json:"agentSandboxWorkspace"`
	// GET /api/velero/workspace and GET /api/velero/schedules/{namespace}/{name}/activity
	VeleroWorkspace     bool `json:"veleroWorkspace"`
	VeleroBackupNow     bool `json:"veleroBackupNow"`     // POST /api/velero/schedules/{namespace}/{name}/backup
	VeleroSchedulePause bool `json:"veleroSchedulePause"` // POST /api/velero/schedules/{namespace}/{name}/{pause|resume}
	VeleroRunVolumes    bool `json:"veleroRunVolumes"`    // Run volume record and current operations
	VeleroRunArtifacts  bool `json:"veleroRunArtifacts"`  // POST /api/velero/{backups|restores}/{namespace}/{name}/{contents|log}
	VeleroLogDownload   bool `json:"veleroLogDownload"`   // POST /api/velero/{backups|restores}/{namespace}/{name}/log/download
	VeleroRuns          bool `json:"veleroRuns"`          // GET /api/velero/runs/{backups|restores}
	// POST /api/velero/backups/{namespace}/{name}/delete and GET .../deletion
	VeleroDeleteBackup bool `json:"veleroDeleteBackup"`
	// DELETE /api/resources/... honours ?uid=&resourceVersion= preconditions
	ResourceDeletePreconditions bool `json:"resourceDeletePreconditions"`
	// POST /api/workloads/{kind}/{ns}/{name}/restart accepts {uid, resourceVersion};
	// an older Radar ignores the body and restarts unconditionally.
	WorkloadRestartPreconditions bool `json:"workloadRestartPreconditions"`
	// POST /api/rollouts/{ns}/{name}/promote accepts {gate} and refuses with
	// 409 pause_changed once the Rollout waits elsewhere; topology's awaiting
	// carries the gate. An older Radar ignores the body.
	RolloutPromoteGate       bool `json:"rolloutPromoteGate"`
	ResourceActions          bool `json:"resourceActions"`          // GET /api/resource-actions and POST /api/resource-actions/{group}/{kind}/{verb}/{access,preview,execute,observe}
	ServiceEndpointSlices    bool `json:"serviceEndpointSlices"`    // GET /api/services/{namespace}/{name}/endpointslices
	ServicePodCounts         bool `json:"servicePodCounts"`         // GET /api/services/pod-counts
	MetalLBAnnouncements     bool `json:"metalLBAnnouncements"`     // GET /api/services/{namespace}/{name}/metallb-announcements
	GatewayRoutes            bool `json:"gatewayRoutes"`            // GET /api/gateways/{namespace}/{name}/routes
	TrafficRecords           bool `json:"trafficRecords"`           // GET /api/traffic/flows/records
	GitOpsWriteEvidence      bool `json:"gitopsWriteEvidence"`      // POST /api/gitops/write-evidence
	OwnerAccessGrantReview   bool `json:"ownerAccessGrantReview"`   // GET /api/cloud/owner-access/review
	CloudClusterAccess       bool `json:"cloudClusterAccess"`       // GET /api/cloud/cluster-access
	GitOpsActionCapabilities bool `json:"gitopsActionCapabilities"` // GET /api/gitops/capabilities/{kind}/{namespace}/{name}
	AgentSigninCheck         bool `json:"agentSigninCheck"`         // GET /api/agents/signin
	// POST /api/argo/applications/{namespace}/{name}/rollback starts a sync to
	// the history entry (id 0 included), and .../resume also clears
	// spec.syncPolicy.automated.enabled: false. An older Radar writes an
	// operation.rollback the API server prunes, and leaves enabled: false set.
	ArgoRollbackSync bool `json:"argoRollbackSync"`
	// POST /api/argo/applications/{namespace}/{name}/sync (and
	// .../validate-resource) with syncOptions omitted uses the Application's
	// spec.syncPolicy.syncOptions, and an omitted prune does not prune. An
	// older Radar syncs with no options and prunes. Also signals that enabling
	// auto-sync on a never-suspended Application starts with prune off.
	ArgoSyncInheritance bool `json:"argoSyncInheritance"`
	// Enabling auto-sync on a never-suspended Application starts with selfHeal
	// off, as in Argo CD. An older Radar turns it on.
	ArgoEnableSelfHealOff bool `json:"argoEnableSelfHealOff"`
	// PUT/DELETE /api/resources/{kind}/_/{name} and GET /api/audit/resource/{kind}/_/{name}
	// read "_" as a cluster-scoped resource.
	ClusterScopedPlaceholder bool `json:"clusterScopedPlaceholder"`
	// GET /api/kueue/position/{namespace}/{name}
	KueuePendingPosition bool `json:"kueuePendingPosition"`
	// GET /api/workloads/rayclusters/{namespace}/{name}/pods?ownerUID=. Radars
	// from v1.15.0 serve the route without advertising this flag.
	RayClusterPods bool `json:"rayClusterPods"`
	ReplicaSetLogs bool `json:"replicaSetLogs"`
	// Workload Pod info marks native sidecars (containerStatuses[].sidecar);
	// without this, an absent mark doesn't mean "not a sidecar".
	PodSidecarMarks bool `json:"podSidecarMarks"`
	// GET /api/kueue/clusterqueues/{name}/workloads and
	// /api/kueue/localqueues/{namespace}/{name}/workloads
	KueueQueueWorkloads bool `json:"kueueQueueWorkloads"`
	// GET /api/capacity carries kueueAdmission when Kueue is detected.
	CapacityKueueAdmission  bool `json:"capacityKueueAdmission"`
	PodFileUpload           bool `json:"podFileUpload"`           // POST /api/pods/{namespace}/{name}/files/upload
	PodFileEdit             bool `json:"podFileEdit"`             // PUT /api/pods/{namespace}/{name}/files/content
	Vulnerabilities         bool `json:"vulnerabilities"`         // GET /api/vulnerabilities
	VulnerabilitiesExport   bool `json:"vulnerabilitiesExport"`   // GET /api/vulnerabilities/export
	RuntimeAdvisoryChecks   bool `json:"runtimeAdvisoryChecks"`   // GET /api/vulnerabilities/java4shell
	RuntimeAdvisoryProgress bool `json:"runtimeAdvisoryProgress"` // GET /api/vulnerabilities/java4shell/stream
	VulnerabilityIntel      bool `json:"vulnerabilityIntel"`      // /api/vulnerabilities carries KEV and EPSS when Radar Cloud provides them, and answers kev=1
	// GET /api/sealedsecrets/controller
	SealedSecretsController bool `json:"sealedSecretsController"`
	LokiConnection          bool `json:"lokiConnection"` // GET /api/loki/status
	LokiPodHistory          bool `json:"lokiPodHistory"` // GET /api/loki/pods/{namespace}/{name}/logs
	LokiJobRuns             bool `json:"lokiJobRuns"`    // GET /api/loki/jobs/{namespace}/{name}/logs
	// GET /api/traefik/routes
	TraefikRoutes bool `json:"traefikRoutes"`
	// POST /api/cronjobs/{namespace}/{name}/trigger accepts {"jobName": ...};
	// an older Radar ignores the body and names the Job itself.
	CronJobTriggerJobName bool `json:"cronJobTriggerJobName"`
	// POST /api/jobs/{namespace}/{name}/rerun
	JobRerun bool `json:"jobRerun"`
	// GET /api/sealedsecrets/cert
	SealedSecretsCert bool `json:"sealedSecretsCert"`
	// POST /api/workflows/{namespace}/{name}/stop
	WorkflowStop bool `json:"workflowStop"`
	// POST /api/workflowtemplates/{namespace}/{name}/submit
	WorkflowTemplateSubmit bool `json:"workflowTemplateSubmit"`
	// POST /api/resource-actions/keda.sh/{ScaledObject,ScaledJob}/{pause,resume}/...
	KedaPause bool `json:"kedaPause"`

	// GET /api/metrics/openobserve/collector.
	OpenObserveCollectorPresence bool `json:"openobserveCollectorPresence"`
	// GET/DELETE /api/integrations/openobserve, POST .../setup and DELETE
	// .../cluster: local Radar's OpenObserve setup in Settings → Metrics.
	OpenObserveLocalSetup bool `json:"openobserveLocalSetup"`
	// GET /api/integrations/openobserve/links.
	OpenObserveLinks bool `json:"openobserveLinks"`
	// GET /api/workloads/managed-health
	ManagedWorkloadHealth        bool `json:"managedWorkloadHealth"`
	ManagedWorkloadHealthSveltos bool `json:"managedWorkloadHealthSveltos"`
	// GET /api/sveltos/destinations — the API server address and CA fingerprints of each Sveltos registration.
	SveltosDestinations bool `json:"sveltosDestinations"`
	// GET /api/nodes/{name}/allocated — per-node scheduled resource requests with Pod visibility coverage.
	NodeAllocatedResources bool `json:"nodeAllocatedResources"`
	// GET /api/metrics/top/nodes?coverage=1 — the same sums for every Node, with a Pod limit of its own.
	TopNodesCoverage bool `json:"topNodesCoverage"`
	// Pod limits and Pods without a limit, per Node, on /api/nodes/{name}/allocated and /api/metrics/top/nodes?coverage=1.
	NodeLimits bool `json:"nodeLimits"`
	// GET /api/prometheus/gpu/{cluster,nodes/{name},workloads/{kind}/{namespace}/{name}}.
	GPUTelemetry bool `json:"gpuTelemetry"`
	// GET /api/gpus/workspace, /api/gpus/devices, /api/gpus/workloads.
	GPUWorkspace bool `json:"gpuWorkspace"`
	// GET /api/prometheus/gpu/workloads/{kind}/{namespace}/{name}/advisory and
	// /api/prometheus/gpu/nodes/{name}/advisory, served only while
	// Capabilities.GPUAdvisory is on.
	GPUAdvisory bool `json:"gpuAdvisory"`
	// GET /api/gpus/advisories.
	GPUAdvisoryFleet bool `json:"gpuAdvisoryFleet"`
	// ?range= on the GPU telemetry routes labels samples of another compute
	// metric, and the workload route accepts ?previousPods=true.
	GPUHistory bool `json:"gpuHistory"`
	// GET /api/gpus/telemetry: live Compute and GPU memory for the /gpus
	// Devices and Workloads tabs.
	GPUFleetTelemetry bool `json:"gpuFleetTelemetry"`
	// ?sort=compute|memory on GET /api/gpus/devices and /api/gpus/workloads
	// orders every matching row; an older Radar ignores it.
	GPUTelemetrySort bool `json:"gpuTelemetrySort"`
	// GET /api/prometheus/serving/workloads/{kind}/{namespace}/{name}: curated
	// vLLM & SGLang serving telemetry on the Workload Metrics tab.
	ServingMetrics bool `json:"servingMetrics"`

	// Capabilities' impersonation and reasons, error_code radar_ceiling,
	// impersonation_identity_unsupported and impersonation_unavailable, and
	// reasonCode on the dedicated permission checks.
	ConstrainedImpersonation bool `json:"constrainedImpersonation"`
	// GET /api/resources/{kind}/{namespace}/{name}/delete-access
	ResourceDeleteAccess bool `json:"resourceDeleteAccess"`
}

// WorkloadWritePermissions records the permissions used by workload actions.
type WorkloadWritePermissions struct {
	Deployments  bool `json:"deployments"`
	DaemonSets   bool `json:"daemonSets"`
	StatefulSets bool `json:"statefulSets"`
	Rollouts     bool `json:"rollouts"`
	Workflows    bool `json:"workflows"` // Argo Workflows: Stop and Terminate patch spec.shutdown
	// Argo Workflows: create, to submit a WorkflowTemplate.
	CreateWorkflows bool `json:"createWorkflows"`
	CronJobs        bool `json:"cronJobs"`   // Suspend and Resume patch spec.suspend
	CreateJobs      bool `json:"createJobs"` // Trigger creates a Job from the CronJob's template
}

type WorkloadWriteCapabilityErrors struct {
	Deployments     bool
	DaemonSets      bool
	StatefulSets    bool
	Rollouts        bool
	Workflows       bool
	CreateWorkflows bool
	CronJobs        bool
	CreateJobs      bool
}

// workloadWriteChecks lists the workload write permissions in the order their
// checks are started. Each is checked globally and per namespace, as Radar and as the
// caller, and merged per namespace by MergeWorkloadWrites.
var workloadWriteChecks = []struct {
	key, group, resource, verb string
	permission                 func(*WorkloadWritePermissions) *bool
	apiError                   func(*WorkloadWriteCapabilityErrors) *bool
}{
	{"workloadWrites.deployments", "apps", "deployments", "patch", func(p *WorkloadWritePermissions) *bool { return &p.Deployments }, func(e *WorkloadWriteCapabilityErrors) *bool { return &e.Deployments }},
	{"workloadWrites.daemonSets", "apps", "daemonsets", "patch", func(p *WorkloadWritePermissions) *bool { return &p.DaemonSets }, func(e *WorkloadWriteCapabilityErrors) *bool { return &e.DaemonSets }},
	{"workloadWrites.statefulSets", "apps", "statefulsets", "patch", func(p *WorkloadWritePermissions) *bool { return &p.StatefulSets }, func(e *WorkloadWriteCapabilityErrors) *bool { return &e.StatefulSets }},
	{"workloadWrites.rollouts", "argoproj.io", "rollouts", "patch", func(p *WorkloadWritePermissions) *bool { return &p.Rollouts }, func(e *WorkloadWriteCapabilityErrors) *bool { return &e.Rollouts }},
	{"workloadWrites.workflows", "argoproj.io", "workflows", "patch", func(p *WorkloadWritePermissions) *bool { return &p.Workflows }, func(e *WorkloadWriteCapabilityErrors) *bool { return &e.Workflows }},
	{"workloadWrites.createWorkflows", "argoproj.io", "workflows", "create", func(p *WorkloadWritePermissions) *bool { return &p.CreateWorkflows }, func(e *WorkloadWriteCapabilityErrors) *bool { return &e.CreateWorkflows }},
	{"workloadWrites.cronJobs", "batch", "cronjobs", "patch", func(p *WorkloadWritePermissions) *bool { return &p.CronJobs }, func(e *WorkloadWriteCapabilityErrors) *bool { return &e.CronJobs }},
	{"workloadWrites.createJobs", "batch", "jobs", "create", func(p *WorkloadWritePermissions) *bool { return &p.CreateJobs }, func(e *WorkloadWriteCapabilityErrors) *bool { return &e.CreateJobs }},
}

// MergeWorkloadWrites folds one namespace's workload write answers into the
// global ones, field by field, in table order.
func MergeWorkloadWrites(global *WorkloadWritePermissions, namespaced WorkloadWritePermissions, errs WorkloadWriteCapabilityErrors, merge func(global, namespaced, errored bool) bool) {
	for _, c := range workloadWriteChecks {
		*c.permission(global) = merge(*c.permission(global), *c.permission(&namespaced), *c.apiError(&errs))
	}
}

type NamespaceCapabilityErrors struct {
	PodDebug       bool
	Exec           bool
	Logs           bool
	PortForward    bool
	HelmWrite      bool
	WorkloadWrites WorkloadWriteCapabilityErrors
}

// NamespaceCapabilities holds the effective capabilities for a specific namespace.
type NamespaceCapabilities struct {
	PodDebug       bool                      `json:"podDebug"`
	Exec           bool                      `json:"exec"`
	Logs           bool                      `json:"logs"`
	PortForward    bool                      `json:"portForward"`
	HelmWrite      bool                      `json:"helmWrite"` // Helm writes a release as a Secret in its namespace
	WorkloadWrites WorkloadWritePermissions  `json:"workloadWrites"`
	Errors         NamespaceCapabilityErrors `json:"-"`
	// Reasons and Needs are Capabilities.Reasons and Needs for the
	// namespace's checks.
	Reasons map[string]AccessReason `json:"-"`
	Needs   map[string]CeilingNeed  `json:"-"`
}

// DeploymentInfo describes how / where this Radar binary is running.
// The frontend uses Mode to gate chrome that only makes sense in some
// topologies — e.g. cloud-connected mode hides the cluster headline
// because Radar Cloud's hub renders it in the top bar; in-cluster mode
// falls back to the platform label for the cluster name because the
// kubeconfig context is the meaningless "in-cluster" sentinel.
//
// The set is closed; if a new topology ships (air-gapped, on-prem-SAML,
// BYOC, ...), add a member here and update consumers — the bool
// alternative would force every consumer to grow `mode-A || mode-B`
// disjunctions ad hoc.
type DeploymentMode string

const (
	// DeploymentModeLocal: Radar binary running on a developer's
	// machine with a kubeconfig. The most common OSS path.
	DeploymentModeLocal DeploymentMode = "local"
	// DeploymentModeInCluster: Radar pod running inside the cluster
	// it's observing, with no kubeconfig. The kubeconfig context name
	// is set to the literal "in-cluster" sentinel during bootstrap.
	// Frontend should fall back to the platform label for headlines.
	DeploymentModeInCluster DeploymentMode = "in-cluster"
	// DeploymentModeCloud: Radar pod running in-cluster AND tunneled
	// to Radar Cloud's hub (RADAR_CLOUD_MODE=true; technically a
	// superset of in-cluster mode plus the outbound tunnel). The hub
	// shell renders cluster identity + MCP discovery surfaces, so the
	// embedded UI suppresses both.
	DeploymentModeCloud DeploymentMode = "cloud"
)

// DeploymentInfo is exposed in the Capabilities response. Currently
// just Mode; reserved as a struct so future deployment-scoped facts
// (region, cluster id surface, helm chart version) can be added
// without another wire-shape change.
type DeploymentInfo struct {
	Mode DeploymentMode `json:"mode"`
}

type permissionState struct {
	readCaches          sync.Map // host permission cache -> cache for reads bound to this connection
	resourcePermsMu     sync.RWMutex
	cachedPermResult    *PermissionCheckResult
	resourcePermsExpiry time.Time

	capabilitiesMu     sync.RWMutex
	cachedCapabilities *Capabilities
	capabilitiesExpiry time.Time

	// Namespace re-checks can grant exec/logs/portForward where both the
	// cluster-wide and the effective-namespace checks denied them.
	nsCapMu    sync.RWMutex
	nsCapCache map[string]*nsCapEntry

	// SAR verdicts, including Helm writes, depend on both username and groups.
	userCapabilitiesCache          sync.Map // map[string]*userCapEntry
	userNamespaceCapabilitiesCache sync.Map // map[string]*userNSCapEntry
	// Each identity's check costs up to two SubjectAccessReviews per capability.
	userCapabilitiesFlight singleflight.Group
}

func (c *Connection) permissions() *permissionState {
	if c == nil {
		return &permissionState{}
	}
	if s := c.perms.Load(); s != nil {
		return s
	}
	c.perms.CompareAndSwap(nil, &permissionState{})
	return c.perms.Load()
}

// PermissionCacheFor returns the permission cache for ctx's bound connection.
// Each connection has a separate cache per host cache. Without a bound
// connection or when host is nil, it returns host.
func PermissionCacheFor(ctx context.Context, host *pkgauth.PermissionCache) *pkgauth.PermissionCache {
	conn := ConnectionFrom(ctx)
	if conn == nil || host == nil {
		return host
	}
	caches := &conn.permissions().readCaches
	if found, ok := caches.Load(host); ok {
		return found.(*pkgauth.PermissionCache)
	}
	// Keyed like the host's, so discovery and reviews on this connection's
	// cache are accepted for it.
	generation := strconv.FormatUint(conn.ClientGeneration(), 10)
	found, _ := caches.LoadOrStore(host, pkgauth.NewPermissionCache().WithConnectionKey(func() string { return generation }))
	return found.(*pkgauth.PermissionCache)
}

// ResetPermissions retires in-flight checks along with their cache. Each
// check keeps the state it took before reading its scope.
func (c *Connection) ResetPermissions() {
	if c != nil {
		c.perms.Store(&permissionState{})
	}
}

const (
	capabilitiesTTL       = 60 * time.Second
	capabilitiesErrorTTL  = 5 * time.Second // Retry fail-closed API errors sooner.
	userCapabilitiesTTL   = 60 * time.Second
	resourcePermsTTL      = 60 * time.Second
	resourcePermsErrorTTL = 5 * time.Second
)

var (
	// ForceDisableHelmWrite disables the Helm write preflight and manage_helm registration.
	// Signed-in global repository/OCI management and Cloud install/upgrade are unaffected.
	ForceDisableHelmWrite bool
	// ForceDisableExec turns off exec (--disable-exec): the capability reports false
	// and the exec, debug and pod-file routes refuse requests.
	ForceDisableExec bool
	// ForceDisableLocalTerminal turns the local terminal off (--disable-local-terminal)
	ForceDisableLocalTerminal bool
	// ForceDisableSelfUpgrade turns off upgrading Radar from Radar Cloud
	// (--disable-self-upgrade): the capability is advertised as unavailable and
	// the self-upgrade endpoint refuses, whatever Radar's RBAC allows.
	ForceDisableSelfUpgrade bool
)

// HelmWriteAvailable reports whether Helm writes can run at all, before any
// RBAC check. authEnabled says whether callers are signed-in people, whose
// writes run as them; without it Radar's own identity does the writes, and
// those can't run with Secret collection off because Helm stores each
// release as a Secret.
func HelmWriteAvailable(authEnabled bool) bool {
	return !ForceDisableHelmWrite && (authEnabled || !ForceDisableSecretCollection)
}

type nsCapEntry struct {
	caps   NamespaceCapabilities
	expiry time.Time
}

// CheckCapabilities checks RBAC permissions using SelfSubjectAccessReview.
// Results are cached for 60 seconds normally, or 5 seconds when API errors
// caused fail-closed results (to allow rapid retry without long UI disruption).
func CheckCapabilities(ctx context.Context) (*Capabilities, error) {
	conn := BoundOrCurrent(ctx)
	state := conn.permissions()
	state.capabilitiesMu.RLock()
	if state.cachedCapabilities != nil && time.Now().Before(state.capabilitiesExpiry) {
		caps := *state.cachedCapabilities
		state.capabilitiesMu.RUnlock()
		return &caps, nil
	}
	state.capabilitiesMu.RUnlock()

	// Compute capabilities WITHOUT holding the write lock.
	// Multiple concurrent callers may race, but redundant checks are harmless.

	if conn.Client() == nil {
		// Return all false if client not initialized (fail closed)
		log.Printf("Warning: K8s client not initialized, returning restricted capabilities")
		caps := &Capabilities{HelmWriteUnavailable: true}
		applySecretCollection(caps)
		return caps, nil
	}

	// Don't start RBAC checks when disconnected — the exec credential plugin
	// serializes all API calls per-process, so browser-polled capability checks
	// would block retry/context-switch connectivity tests.
	if GetConnectionStatus().State == StateDisconnected {
		caps := &Capabilities{HelmWriteUnavailable: true}
		applySecretCollection(caps)
		return caps, nil
	}

	// Use the operation context so RBAC checks are canceled on context switch.
	// This prevents stale exec plugin calls from serializing and blocking the
	// new context's connectivity test.
	checkCtx, cancel := NewOperationContext(10 * time.Second)
	defer cancel()

	capStart := time.Now()
	logTiming("   [caps] CheckCapabilities starting RBAC checks")

	// Check each capability in parallel.
	// Try cluster-wide first, then namespace-scoped as fallback for namespace-scoped users.
	// Track API errors to avoid caching transient failures for the full TTL.
	server := RunsAsServer()
	localTerminal := !server && !ForceDisableLocalTerminal
	// Radar's own identity does the Helm writes these capabilities describe.
	disableHelmWrite, disableExec := !HelmWriteAvailable(false), ForceDisableExec
	fallbackNs := conn.capabilityProbeNamespace()
	var hadErrors atomic.Bool

	type capCheck struct {
		group             string
		resource          string
		verb              string
		result            *bool
		namespaceFallback bool
	}

	caps := &Capabilities{}
	checks := []capCheck{
		{resource: "pods/exec", verb: "create", result: &caps.Exec, namespaceFallback: true},
		{resource: "pods/log", verb: "get", result: &caps.Logs, namespaceFallback: true},
		{resource: "pods/portforward", verb: "create", result: &caps.PortForward, namespaceFallback: true},
		{resource: "secrets", verb: "list", result: &caps.Secrets, namespaceFallback: true},
		{resource: "secrets", verb: "update", result: &caps.SecretsUpdate, namespaceFallback: true},
		{resource: "secrets", verb: "create", result: &caps.HelmWrite, namespaceFallback: true},
		{resource: "nodes", verb: "patch", result: &caps.NodeWrite, namespaceFallback: true},
	}
	for _, w := range workloadWriteChecks {
		checks = append(checks, capCheck{group: w.group, resource: w.resource, verb: w.verb, result: w.permission(&caps.WorkloadWrites)})
	}

	var wg sync.WaitGroup
	wg.Add(len(checks))

	for _, check := range checks {
		go func(c capCheck) {
			defer wg.Done()
			allowed, apiErr := conn.canI(checkCtx, "", c.group, c.resource, c.verb)
			if allowed {
				*c.result = true
				return
			}
			if fallbackNs != "" && c.namespaceFallback {
				allowed, nsApiErr := conn.canI(checkCtx, fallbackNs, c.group, c.resource, c.verb)
				if allowed {
					*c.result = true
					return
				}
				apiErr = apiErr || nsApiErr
			}
			if apiErr {
				hadErrors.Store(true)
				if c.result == &caps.HelmWrite {
					caps.HelmWriteUnavailable = true
				}
			}
		}(check)
	}

	wg.Wait()
	logTiming("   [caps] CheckCapabilities RBAC checks done (%v)", time.Since(capStart))

	// Local terminal is not RBAC-gated — it depends on runtime mode only
	caps.LocalTerminal = localTerminal

	// Port-forward binds a local TCP listener on the radar host; like the local
	// terminal it's meaningless in a pod (the listener would be on the radar
	// pod, not the user's machine), so force it off regardless of RBAC. The HTTP
	// capabilities handler re-applies this after its namespace merge.
	if server {
		caps.PortForward = false
	}

	if disableHelmWrite {
		caps.HelmWrite = false
	}
	if disableExec {
		caps.Exec = false
	}
	applySecretCollection(caps)

	// Cache the result. Use a short TTL if API errors caused fail-closed results,
	// so transient K8s API failures don't hide UI controls for a full minute.
	ttl := capabilitiesTTL
	caps.ChecksIncomplete = hadErrors.Load()
	if caps.ChecksIncomplete {
		ttl = capabilitiesErrorTTL
		log.Printf("Warning: capability checks had API errors, using short cache TTL (%v)", ttl)
	}
	state.capabilitiesMu.Lock()
	state.cachedCapabilities = caps
	state.capabilitiesExpiry = time.Now().Add(ttl)
	state.capabilitiesMu.Unlock()

	return caps, nil
}

// applySecretCollection records the Secret collection setting. With
// collection off, Radar's own identity gets no Secret capabilities, whatever
// its RBAC allows.
func applySecretCollection(caps *Capabilities) {
	caps.SecretCollection = CurrentSecretCollection()
	if ForceDisableSecretCollection {
		caps.Secrets = false
		caps.SecretsUpdate = false
	}
}

// applyPersonSecretCollection is applySecretCollection for a person's own
// capabilities. With collection off, a signed-in person reads and saves
// Secrets live as themselves, so their own RBAC decides.
func applyPersonSecretCollection(caps *Capabilities, username string) {
	list, update := caps.Secrets, caps.SecretsUpdate
	applySecretCollection(caps)
	if LiveSecretReadAvailable(&pkgauth.User{Username: username}) {
		caps.Secrets, caps.SecretsUpdate = list, update
	}
}

// canI checks if the current user/service account can perform an action.
// Returns (allowed, apiErr) — wraps k8score.CanI with the probe's client.
func (conn *Connection) canI(ctx context.Context, namespace, group, resource, verb string) (allowed bool, apiErr bool) {
	if ctx.Err() != nil {
		logTiming("   [caps] canI(%s %s) skipped: context canceled", verb, resource)
		return false, true
	}
	return k8score.CanI(ctx, conn.Client(), namespace, group, resource, verb)
}

// GetCachedCapabilities returns the cached capabilities without triggering
// RBAC checks. Returns nil if no cached result is available.
func GetCachedCapabilities() *Capabilities {
	return Current().CachedCapabilities()
}

// CachedCapabilities returns c's cached capabilities without triggering RBAC
// checks, or nil if none are cached.
func (c *Connection) CachedCapabilities() *Capabilities {
	if c == nil || c.closed.Load() {
		return nil
	}
	state := c.permissions()
	state.capabilitiesMu.RLock()
	defer state.capabilitiesMu.RUnlock()
	if state.cachedCapabilities == nil {
		return nil
	}
	caps := *state.cachedCapabilities
	return &caps
}

// CheckNamespaceCapabilities performs namespace-scoped RBAC checks for
// capabilities that drive resource-level controls.
func CheckNamespaceCapabilities(ctx context.Context, namespace string) (*NamespaceCapabilities, error) {
	if namespace == "" {
		return nil, nil
	}

	conn := BoundOrCurrent(ctx)
	state := conn.permissions()
	// Check namespace cache
	state.nsCapMu.RLock()
	if state.nsCapCache != nil {
		if entry, ok := state.nsCapCache[namespace]; ok && time.Now().Before(entry.expiry) {
			result := entry.caps
			state.nsCapMu.RUnlock()
			return &result, nil
		}
	}
	state.nsCapMu.RUnlock()

	if conn.Client() == nil {
		return nil, nil // No override — caller will use global caps
	}

	checkCtx, cancel := NewOperationContext(10 * time.Second)
	defer cancel()

	result := &NamespaceCapabilities{}

	type capCheck struct {
		group    string
		resource string
		verb     string
		result   *bool
		apiError *bool
	}

	var checks []capCheck
	if !ForceDisableExec {
		checks = append(checks,
			capCheck{resource: "pods/exec", verb: "create", result: &result.Exec, apiError: &result.Errors.Exec},
			capCheck{resource: "pods/ephemeralcontainers", verb: "update", result: &result.PodDebug, apiError: &result.Errors.PodDebug},
		)
	}
	checks = append(checks,
		capCheck{resource: "pods/log", verb: "get", result: &result.Logs, apiError: &result.Errors.Logs},
		capCheck{resource: "pods/portforward", verb: "create", result: &result.PortForward, apiError: &result.Errors.PortForward},
	)
	for _, w := range workloadWriteChecks {
		checks = append(checks, capCheck{group: w.group, resource: w.resource, verb: w.verb, result: w.permission(&result.WorkloadWrites), apiError: w.apiError(&result.Errors.WorkloadWrites)})
	}
	if HelmWriteAvailable(false) {
		checks = append(checks, capCheck{resource: "secrets", verb: "create", result: &result.HelmWrite, apiError: &result.Errors.HelmWrite})
	}

	var hadErrors atomic.Bool
	var wg sync.WaitGroup
	wg.Add(len(checks))
	for _, check := range checks {
		go func(c capCheck) {
			defer wg.Done()
			allowed, apiErr := conn.canI(checkCtx, namespace, c.group, c.resource, c.verb)
			if allowed {
				*c.result = true
			}
			if apiErr {
				*c.apiError = true
				hadErrors.Store(true)
			}
		}(check)
	}
	wg.Wait()

	// Cache the result. Use short TTL when API errors caused fail-closed results,
	// matching the pattern in CheckCapabilities.
	ttl := capabilitiesTTL
	if hadErrors.Load() {
		ttl = capabilitiesErrorTTL
		log.Printf("Warning: namespace %s capability checks had API errors, using short cache TTL (%v)", namespace, ttl)
	}
	state.nsCapMu.Lock()
	if state.nsCapCache == nil {
		state.nsCapCache = make(map[string]*nsCapEntry)
	}
	state.nsCapCache[namespace] = &nsCapEntry{
		caps:   *result,
		expiry: time.Now().Add(ttl),
	}
	state.nsCapMu.Unlock()

	return result, nil
}

type userCapEntry struct {
	caps      *Capabilities
	expiresAt time.Time
	// lastGood is the newest complete result while later checks fail, taken
	// at goodAt; it is served during a re-check, never past lastGoodMaxAge.
	lastGood *Capabilities
	goodAt   time.Time
}

const lastGoodMaxAge = 2 * time.Minute

type userNSCapEntry struct {
	caps      NamespaceCapabilities
	expiresAt time.Time
}

func userNamespaceCapabilitiesCacheKey(user *pkgauth.User, namespace string) string {
	return pkgauth.UserIdentityCacheKey(user) + "\x00" + namespace
}

// CheckCapabilitiesForUser runs SubjectAccessReview as the given user
// to determine what the user can do (exec, logs, delete, helm, etc.)
// Results are cached per identity (username + groups) with 60s TTL, or 5s
// when a check errored (the result then fails closed and says so).
// Concurrent callers for one identity share a single check; while the
// re-check after a failed one runs, callers get the last complete result.
func CheckCapabilitiesForUser(ctx context.Context, user *pkgauth.User) (*Capabilities, error) {
	conn := BoundOrCurrent(ctx)
	state := conn.permissions()
	identityKey := pkgauth.UserIdentityCacheKey(user)
	var lastGood *Capabilities
	if entry, ok := state.userCapabilitiesCache.Load(identityKey); ok {
		e := entry.(*userCapEntry)
		if time.Now().Before(e.expiresAt) {
			caps := *e.caps
			return &caps, nil
		}
		if e.lastGood != nil && time.Since(e.goodAt) < lastGoodMaxAge {
			lastGood = e.lastGood
		}
	}

	fallbackNs := conn.capabilityProbeNamespace()
	ch := state.userCapabilitiesFlight.DoChan(identityKey, func() (any, error) {
		return state.checkCapabilitiesForUser(conn, fallbackNs, identityKey, user), nil
	})
	var shared *Capabilities
	if lastGood != nil {
		select {
		case r := <-ch:
			shared = r.Val.(*Capabilities)
		default:
			shared = lastGood
		}
	} else {
		shared = (<-ch).Val.(*Capabilities)
	}
	caps := *shared
	return &caps, nil
}

func (state *permissionState) checkCapabilitiesForUser(conn *Connection, fallbackNs, identityKey string, user *pkgauth.User) *Capabilities {
	username, groups := user.Username, user.Groups
	k8sClient := conn.Client()
	if k8sClient == nil || GetConnectionStatus().State == StateDisconnected {
		caps := &Capabilities{}
		applySecretCollection(caps)
		return caps
	}

	checkCtx, cancel := NewOperationContext(10 * time.Second)
	defer cancel()

	disableHelmWrite, disableExec := ForceDisableHelmWrite, ForceDisableExec

	type capCheck struct {
		key               string
		namespace         string
		group             string
		resource          string
		verb              string
		result            *bool
		namespaceFallback bool
	}

	caps := &Capabilities{}
	checks := []capCheck{
		{key: "exec", resource: "pods/exec", verb: "create", result: &caps.Exec, namespaceFallback: true},
		{key: "logs", resource: "pods/log", verb: "get", result: &caps.Logs, namespaceFallback: true},
		{key: "portForward", resource: "pods/portforward", verb: "create", result: &caps.PortForward, namespaceFallback: true},
		{key: "secrets", resource: "secrets", verb: "list", result: &caps.Secrets, namespaceFallback: true},
		{key: "secretsUpdate", resource: "secrets", verb: "update", result: &caps.SecretsUpdate, namespaceFallback: true},
		{key: "helmWrite", resource: "secrets", verb: "create", result: &caps.HelmWrite, namespaceFallback: true},
		{key: "nodeWrite", resource: "nodes", verb: "patch", result: &caps.NodeWrite, namespaceFallback: true},
	}
	for _, w := range workloadWriteChecks {
		checks = append(checks, capCheck{key: w.key, group: w.group, resource: w.resource, verb: w.verb, result: w.permission(&caps.WorkloadWrites)})
	}
	var nodeDebugPods, nodeDebugExec bool
	if pkgauth.ConstrainedImpersonation() && !disableExec {
		caps.NodeDebug = new(bool)
		checks = append(checks,
			capCheck{key: "nodeDebug", namespace: nodeDebugNamespace, resource: "pods", verb: "create", result: &nodeDebugPods},
			capCheck{key: "nodeDebug", namespace: nodeDebugNamespace, resource: "pods/exec", verb: "create", result: &nodeDebugExec},
		)
	}

	ttl := userCapabilitiesTTL
	if block := impersonationBlockReasonFor(conn, username, groups); block != "" {
		caps.Reasons = make(map[string]AccessReason, len(checks))
		for _, c := range checks {
			caps.Reasons[c.key] = block
		}
		if block == ReasonImpersonationUnavailable {
			ttl = capabilitiesErrorTTL
		}
		state.userCapabilitiesCache.Store(identityKey, &userCapEntry{caps: caps, expiresAt: time.Now().Add(ttl)})
		return caps
	}
	groups = ImpersonationSystemGroups(username, groups)

	reasons := make([]AccessReason, len(checks))
	var hadErrors atomic.Bool
	var wg sync.WaitGroup
	wg.Add(len(checks))

	for i, check := range checks {
		go func(i int, c capCheck) {
			defer wg.Done()
			allowed, apiErr, reason := decideForUser(checkCtx, conn, k8sClient, user, groups, c.namespace, c.group, c.resource, c.verb)
			if allowed {
				*c.result = true
				return
			}
			// Try namespace-scoped fallback
			if fallbackNs != "" && c.namespaceFallback {
				allowed, nsAPIErr, nsReason := decideForUser(checkCtx, conn, k8sClient, user, groups, fallbackNs, c.group, c.resource, c.verb)
				if allowed {
					*c.result = true
					return
				}
				apiErr = apiErr || nsAPIErr
				reason = worseReason(reason, nsReason)
			}
			reasons[i] = reason
			if apiErr {
				hadErrors.Store(true)
			}
		}(i, check)
	}

	wg.Wait()
	caps.ChecksIncomplete = hadErrors.Load()
	if pkgauth.ConstrainedImpersonation() {
		caps.Reasons = map[string]AccessReason{}
		for i, c := range checks {
			if !*c.result && reasons[i] != "" {
				caps.Reasons[c.key] = reasons[i]
				if c.key == "nodeDebug" {
					if reasons[i] == ReasonRadarCeiling {
						addNeed(&caps.Needs, c.key, need("", CapabilityNodeDebug))
					}
					continue
				}
				addCeilingNeed(&caps.Needs, c.key, reasons[i], "", c.group, c.resource, c.verb)
			}
		}
	}
	if caps.NodeDebug != nil {
		*caps.NodeDebug = nodeDebugPods && nodeDebugExec
	}

	if disableHelmWrite {
		caps.HelmWrite = false
		disabledByOperator(&caps.Reasons, caps.Needs, "helmWrite")
	}
	if disableExec {
		caps.Exec = false
	}
	applyPersonSecretCollection(caps, user.Username)

	if caps.ChecksIncomplete {
		ttl = capabilitiesErrorTTL
		log.Printf("Warning: capability checks for user %s had API errors, using short cache TTL (%v)", SanitizeForLog(user.Username), ttl)
	}
	if impersonationUnchecked(conn) {
		ttl = capabilitiesErrorTTL
	}
	entry := &userCapEntry{caps: caps, expiresAt: time.Now().Add(ttl)}
	if caps.ChecksIncomplete {
		if prev, ok := state.userCapabilitiesCache.Load(identityKey); ok {
			p := prev.(*userCapEntry)
			if !p.caps.ChecksIncomplete {
				entry.lastGood, entry.goodAt = p.caps, p.expiresAt.Add(-userCapabilitiesTTL)
			} else {
				entry.lastGood, entry.goodAt = p.lastGood, p.goodAt
			}
		}
	}
	state.userCapabilitiesCache.Store(identityKey, entry)

	return caps
}

// CheckNamespaceCapabilitiesForUser runs namespace-scoped SubjectAccessReview
// checks as the authenticated user.
func CheckNamespaceCapabilitiesForUser(ctx context.Context, user *pkgauth.User, namespace string) (*NamespaceCapabilities, error) {
	if namespace == "" {
		return nil, nil
	}

	username, groups := user.Username, user.Groups
	conn := BoundOrCurrent(ctx)
	state := conn.permissions()
	cacheKey := userNamespaceCapabilitiesCacheKey(user, namespace)
	if entry, ok := state.userNamespaceCapabilitiesCache.Load(cacheKey); ok {
		e := entry.(*userNSCapEntry)
		if time.Now().Before(e.expiresAt) {
			result := e.caps
			return &result, nil
		}
	}

	k8sClient := conn.Client()
	if k8sClient == nil {
		return nil, nil
	}

	if GetConnectionStatus().State == StateDisconnected {
		return nil, nil
	}

	checkCtx, cancel := NewOperationContext(10 * time.Second)
	defer cancel()

	result := &NamespaceCapabilities{}

	type capCheck struct {
		key      string
		group    string
		resource string
		verb     string
		result   *bool
		apiError *bool
	}

	var checks []capCheck
	if !ForceDisableExec {
		checks = append(checks,
			capCheck{key: "exec", resource: "pods/exec", verb: "create", result: &result.Exec, apiError: &result.Errors.Exec},
			capCheck{key: "podDebug", resource: "pods/ephemeralcontainers", verb: "update", result: &result.PodDebug, apiError: &result.Errors.PodDebug},
		)
	}
	checks = append(checks,
		capCheck{key: "logs", resource: "pods/log", verb: "get", result: &result.Logs, apiError: &result.Errors.Logs},
		capCheck{key: "portForward", resource: "pods/portforward", verb: "create", result: &result.PortForward, apiError: &result.Errors.PortForward},
	)
	for _, w := range workloadWriteChecks {
		checks = append(checks, capCheck{key: w.key, group: w.group, resource: w.resource, verb: w.verb, result: w.permission(&result.WorkloadWrites), apiError: w.apiError(&result.Errors.WorkloadWrites)})
	}
	if !ForceDisableHelmWrite {
		checks = append(checks, capCheck{key: "helmWrite", resource: "secrets", verb: "create", result: &result.HelmWrite, apiError: &result.Errors.HelmWrite})
	}

	if block := impersonationBlockReasonFor(conn, username, groups); block != "" {
		result.Reasons = make(map[string]AccessReason, len(checks))
		for _, c := range checks {
			result.Reasons[c.key] = block
		}
		ttl := userCapabilitiesTTL
		if block == ReasonImpersonationUnavailable {
			ttl = capabilitiesErrorTTL
		}
		state.userNamespaceCapabilitiesCache.Store(cacheKey, &userNSCapEntry{caps: *result, expiresAt: time.Now().Add(ttl)})
		return result, nil
	}
	groups = ImpersonationSystemGroups(username, groups)

	reasons := make([]AccessReason, len(checks))
	var hadErrors atomic.Bool
	var wg sync.WaitGroup
	wg.Add(len(checks))
	for i, check := range checks {
		go func(i int, c capCheck) {
			defer wg.Done()
			allowed, apiErr, reason := decideForUser(checkCtx, conn, k8sClient, user, groups, namespace, c.group, c.resource, c.verb)
			if allowed {
				*c.result = true
			}
			reasons[i] = reason
			if apiErr {
				*c.apiError = true
				hadErrors.Store(true)
			}
		}(i, check)
	}
	wg.Wait()
	if pkgauth.ConstrainedImpersonation() {
		result.Reasons = map[string]AccessReason{}
		for i, c := range checks {
			if !*c.result && reasons[i] != "" {
				result.Reasons[c.key] = reasons[i]
				addCeilingNeed(&result.Needs, c.key, reasons[i], namespace, c.group, c.resource, c.verb)
			}
		}
	}
	if ForceDisableHelmWrite {
		disabledByOperator(&result.Reasons, result.Needs, "helmWrite")
	}

	ttl := userCapabilitiesTTL
	if hadErrors.Load() {
		ttl = capabilitiesErrorTTL
		log.Printf("Warning: namespace %s capability checks for user %s had API errors, using short cache TTL (%v)", SanitizeForLog(namespace), SanitizeForLog(user.Username), ttl)
	}
	if impersonationUnchecked(conn) {
		ttl = capabilitiesErrorTTL
	}
	state.userNamespaceCapabilitiesCache.Store(cacheKey, &userNSCapEntry{
		caps:      *result,
		expiresAt: time.Now().Add(ttl),
	})

	return result, nil
}

func decideForUser(ctx context.Context, conn *Connection, client *kubernetes.Clientset, user *pkgauth.User, groups []string, namespace, group, resource, verb string) (allowed, apiErr bool, reason AccessReason) {
	baseResource, subresource, _ := strings.Cut(resource, "/")
	if _, refused := BlockedRefusal(user, namespace, verb, group, baseResource, subresource, ""); refused {
		return false, false, ""
	}
	return decideAs(ctx, conn, client, user.Username, groups, namespace, group, resource, verb)
}

// decideAs is canIAs plus, in constrained mode, the operator's ceiling: the
// action is allowed only when both allow it, and the reason says which one
// didn't. When both refuse, the user's own denial leads: a grant would not
// let them do it. A user check that failed, or that answered with no
// decision, leaves the ceiling's refusal.
func decideAs(ctx context.Context, conn *Connection, client *kubernetes.Clientset, username string, groups []string, namespace, group, resource, verb string) (allowed, apiErr bool, reason AccessReason) {
	status, apiErr := reviewAs(ctx, client, username, groups, namespace, group, resource, verb)
	allowed = status.Allowed
	if !pkgauth.ConstrainedImpersonation() {
		return allowed, apiErr, ""
	}
	base := conn.Config()
	if base == nil {
		return false, true, ReasonCheckFailed
	}
	baseResource, subresource, _ := strings.Cut(resource, "/")
	ceiling, err := ceilingAllows(ctx, base, authv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authv1.ResourceAttributes{
		Namespace: namespace, Group: group, Verb: verb, Resource: baseResource, Subresource: subresource,
	}})
	switch {
	case err != nil:
		if ctx.Err() == nil {
			log.Printf("Warning: ceiling check failed for %s %s: %v", SanitizeForLog(verb), SanitizeForLog(resource), err)
		}
		return false, true, ReasonCheckFailed
	case !apiErr && ReviewStatusReason(status) == ReasonUserDenied:
		return false, false, ReasonUserDenied
	case !ceiling:
		return false, apiErr, ReasonRadarCeiling
	case apiErr:
		return false, true, ReasonCheckFailed
	case !allowed:
		return false, false, ReasonUserDenied
	}
	return true, false, ""
}

// worseReason keeps the reason a person can do least about: a failed check
// beats the ceiling, which beats the user's own permissions.
func worseReason(a, b AccessReason) AccessReason {
	rank := map[AccessReason]int{"": 0, ReasonUserDenied: 1, ReasonRadarCeiling: 2, ReasonCheckFailed: 3}
	if rank[b] > rank[a] {
		return b
	}
	return a
}

func impersonationBlockReasonFor(conn *Connection, username string, groups []string) AccessReason {
	if !pkgauth.ConstrainedImpersonation() {
		return ""
	}
	if IdentityRefusal(&pkgauth.User{Username: username, Groups: groups}) != "" {
		return ReasonIdentityUnsupported
	}
	if base := conn.Config(); base != nil && impersonationUnavailable(base) {
		return ReasonImpersonationUnavailable
	}
	return ""
}

// canIAs checks if a specific user can perform an action using SubjectAccessReview.
// Unlike canI which uses SelfSubjectAccessReview (checks the ServiceAccount),
// this checks on behalf of a specific user.
func canIAs(ctx context.Context, client *kubernetes.Clientset, username string, groups []string, namespace, group, resource, verb string) (bool, bool) {
	status, apiErr := reviewAs(ctx, client, username, groups, namespace, group, resource, verb)
	return status.Allowed, apiErr
}

// reviewAs is canIAs with the review's whole status, so a caller can tell a
// denial from an answer with no decision.
func reviewAs(ctx context.Context, client *kubernetes.Clientset, username string, groups []string, namespace, group, resource, verb string) (authv1.SubjectAccessReviewStatus, bool) {
	if ctx.Err() != nil {
		return authv1.SubjectAccessReviewStatus{}, true
	}
	if client == nil {
		return authv1.SubjectAccessReviewStatus{}, true
	}

	// Split "pods/exec" as k8score.CanI does: webhook authorizers only
	// recognize a subresource in its own field.
	baseResource, subresource, _ := strings.Cut(resource, "/")
	review := &authv1.SubjectAccessReview{
		Spec: authv1.SubjectAccessReviewSpec{
			User:   username,
			Groups: groups,
			ResourceAttributes: &authv1.ResourceAttributes{
				Namespace:   namespace,
				Group:       group,
				Verb:        verb,
				Resource:    baseResource,
				Subresource: subresource,
			},
		},
	}

	result, err := client.AuthorizationV1().SubjectAccessReviews().Create(ctx, review, metav1.CreateOptions{})
	if err != nil {
		if ctx.Err() == nil {
			log.Printf("Warning: SubjectAccessReview failed for user=%s %s %s: %v", SanitizeForLog(username), SanitizeForLog(verb), SanitizeForLog(resource), err)
		}
		return authv1.SubjectAccessReviewStatus{}, true
	}

	status := result.Status
	return status, !status.Allowed && !status.Denied && status.EvaluationError != ""
}

// resourceProbe describes one typed-resource probe target. The probe issues
// `list?limit=1` against this resource (cluster-wide first, then namespace-scoped
// fallback for non-cluster-scoped kinds when a fallback namespace is set), and
// the result drives whether an informer is created and at what scope.
type resourceProbe struct {
	key         string                      // ResourceType key (k8score.Pods etc.)
	gvr         schema.GroupVersionResource // For dynamic-client probe
	clusterOnly bool                        // true: cannot be namespace-scoped (nodes, namespaces, PV, storageclasses)
	field       *bool                       // Pointer into the boolean view on ResourcePermissions
	// requiresDiscovery marks dynamic-cache CRDs. For these, a NotFound on
	// the list probe means "CRD isn't installed" and we report the field
	// as false. Without this gate, capabilities.resources would
	// optimistically report true on clusters that don't have the CRD
	// installed, because probeListAccessWith treats NotFound the same as
	// any other transient error.
	requiresDiscovery bool
}

// resourceProbeTargets returns the resource kinds we probe access for.
// Includes dynamic-cache CRDs (those tagged requiresDiscovery) so their
// booleans land on ResourcePermissions for the UI snapshot — the dynamic
// cache doesn't write here itself.
func resourceProbeTargets(perms *ResourcePermissions) []resourceProbe {
	return []resourceProbe{
		{key: k8score.Pods, gvr: schema.GroupVersionResource{Version: "v1", Resource: "pods"}, field: &perms.Pods},
		{key: k8score.Services, gvr: schema.GroupVersionResource{Version: "v1", Resource: "services"}, field: &perms.Services},
		{key: k8score.ConfigMaps, gvr: schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}, field: &perms.ConfigMaps},
		{key: k8score.Secrets, gvr: schema.GroupVersionResource{Version: "v1", Resource: "secrets"}, field: &perms.Secrets},
		{key: k8score.Events, gvr: schema.GroupVersionResource{Version: "v1", Resource: "events"}, field: &perms.Events},
		{key: k8score.PersistentVolumeClaims, gvr: schema.GroupVersionResource{Version: "v1", Resource: "persistentvolumeclaims"}, field: &perms.PersistentVolumeClaims},
		{key: k8score.ServiceAccounts, gvr: schema.GroupVersionResource{Version: "v1", Resource: "serviceaccounts"}, field: &perms.ServiceAccounts},
		{key: k8score.LimitRanges, gvr: schema.GroupVersionResource{Version: "v1", Resource: "limitranges"}, field: &perms.LimitRanges},
		{key: k8score.ResourceQuotas, gvr: schema.GroupVersionResource{Version: "v1", Resource: "resourcequotas"}, field: &perms.ResourceQuotas},
		{key: k8score.Nodes, gvr: schema.GroupVersionResource{Version: "v1", Resource: "nodes"}, clusterOnly: true, field: &perms.Nodes},
		{key: k8score.Namespaces, gvr: schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}, clusterOnly: true, field: &perms.Namespaces},
		{key: k8score.PersistentVolumes, gvr: schema.GroupVersionResource{Version: "v1", Resource: "persistentvolumes"}, clusterOnly: true, field: &perms.PersistentVolumes},
		{key: k8score.Deployments, gvr: schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}, field: &perms.Deployments},
		{key: k8score.DaemonSets, gvr: schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "daemonsets"}, field: &perms.DaemonSets},
		{key: k8score.StatefulSets, gvr: schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "statefulsets"}, field: &perms.StatefulSets},
		{key: k8score.ReplicaSets, gvr: schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "replicasets"}, field: &perms.ReplicaSets},
		{key: k8score.Ingresses, gvr: schema.GroupVersionResource{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses"}, field: &perms.Ingresses},
		{key: k8score.IngressClasses, gvr: schema.GroupVersionResource{Group: "networking.k8s.io", Version: "v1", Resource: "ingressclasses"}, clusterOnly: true, field: &perms.IngressClasses},
		{key: k8score.NetworkPolicies, gvr: schema.GroupVersionResource{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies"}, field: &perms.NetworkPolicies},
		{key: k8score.Jobs, gvr: schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "jobs"}, field: &perms.Jobs},
		{key: k8score.CronJobs, gvr: schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "cronjobs"}, field: &perms.CronJobs},
		{key: k8score.HorizontalPodAutoscalers, gvr: schema.GroupVersionResource{Group: "autoscaling", Version: "v2", Resource: "horizontalpodautoscalers"}, field: &perms.HorizontalPodAutoscalers},
		{key: k8score.StorageClasses, gvr: schema.GroupVersionResource{Group: "storage.k8s.io", Version: "v1", Resource: "storageclasses"}, clusterOnly: true, field: &perms.StorageClasses},
		{key: k8score.PodDisruptionBudgets, gvr: schema.GroupVersionResource{Group: "policy", Version: "v1", Resource: "poddisruptionbudgets"}, field: &perms.PodDisruptionBudgets},
		{key: k8score.Roles, gvr: schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "roles"}, field: &perms.Roles},
		{key: k8score.ClusterRoles, gvr: schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterroles"}, clusterOnly: true, field: &perms.ClusterRoles},
		{key: k8score.RoleBindings, gvr: schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "rolebindings"}, field: &perms.RoleBindings},
		{key: k8score.ClusterRoleBindings, gvr: schema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterrolebindings"}, clusterOnly: true, field: &perms.ClusterRoleBindings},
		// Dynamic-cache CRDs — the bool surfaces in the UI even though they're
		// served via the dynamic informer path, not buildInformerSetups().
		// requiresDiscovery makes IsNotFound deny instead of optimistically
		// allow, so we don't claim a CRD is supported when it isn't installed.
		{key: "gateways", gvr: schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways"}, field: &perms.Gateways, requiresDiscovery: true},
		{key: "httproutes", gvr: schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}, field: &perms.HTTPRoutes, requiresDiscovery: true},
		{key: "verticalpodautoscalers", gvr: schema.GroupVersionResource{Group: "autoscaling.k8s.io", Version: "v1", Resource: "verticalpodautoscalers"}, field: &perms.VerticalPodAutoscalers, requiresDiscovery: true},
	}
}

// SanitizeForLog strips CR/LF from a string before it's written to a log.
// Use this for any value that originates from user-controlled input
// (HTTP request bodies, kubeconfig fields edited by the user, etc.) —
// without it, an attacker-controlled string containing newlines could
// inject forged log entries. CodeQL's `Log entries created from user
// input` rule fires on tainted strings even when wrapped in %q because
// the taint analyzer doesn't model fmt's escaping behavior; an explicit
// strings.ReplaceAll terminates the taint flow.
func SanitizeForLog(s string) string {
	s = strings.ReplaceAll(s, "\n", "")
	s = strings.ReplaceAll(s, "\r", "")
	return s
}

// probeListAccessWith attempts a list?limit=1 against the GVR using the
// given dynamic client. Returns:
//   - allowed=true: list succeeded — informer can run.
//   - allowed=false, forbidden=true: explicit 403/401 — gate the informer;
//     a 401 is also returned as the error, so startup can tell a credential
//     rejection from a denial.
//   - allowed=true, transient!=nil: non-auth error (network, 503, NotFound for
//     missing CRD, etc.). Treated as "allow optimistically" so a transient API
//     hiccup doesn't permanently disable the resource for the session — the
//     informer's reflector will retry. Same convention as the dynamic cache
//     probe in pkg/k8score/dynamic_cache.go.
//
// Exposed (lowercase but called from tests in the same package) so tests can
// drive it with a fake dynamic.Interface.
func probeListAccessWith(ctx context.Context, dyn dynamic.Interface, gvr schema.GroupVersionResource, namespace string) (allowed bool, forbidden bool, transient error) {
	if dyn == nil {
		return false, false, nil
	}
	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	opts := metav1.ListOptions{Limit: 1}
	var err error
	if namespace != "" {
		_, err = dyn.Resource(gvr).Namespace(namespace).List(probeCtx, opts)
	} else {
		_, err = dyn.Resource(gvr).List(probeCtx, opts)
	}
	if err == nil {
		return true, false, nil
	}
	if apierrors.IsUnauthorized(err) {
		return false, true, err
	}
	if apierrors.IsForbidden(err) {
		return false, true, nil
	}
	return true, false, err
}

// probeKindAccess probes a resource kind. For typed probes (single GVR)
// this is a thin wrapper over probeListAccessWith. For dynamic CRD probes
// (requiresDiscovery=true) it walks every version registered in
// supportedCRDFallbacks for the (group, resource) and treats the kind as
// "not installed" only when every version returns NotFound — otherwise
// a cluster serving only v1beta1 Gateway API would be wrongly reported
// as having no Gateway API at all.
func probeKindAccess(ctx context.Context, dyn dynamic.Interface, p resourceProbe, namespace string) (allowed bool, forbidden bool, transient error) {
	if !p.requiresDiscovery {
		return probeListAccessWith(ctx, dyn, p.gvr, namespace)
	}
	gvrs := resolveProbeGVRs(p)
	var (
		sawForbidden    bool
		lastNonNotFound error
	)
	for _, gvr := range gvrs {
		a, f, t := probeListAccessWith(ctx, dyn, gvr, namespace)
		if a && t == nil {
			return true, false, nil
		}
		if apierrors.IsUnauthorized(t) {
			return false, true, t
		}
		if f {
			// Native K8s RBAC is version-agnostic (apiGroups stanza names
			// the group, not specific versions), so a 403 on any version
			// almost always means all versions are denied — short-circuit.
			// Webhook authorizers (OPA, Kyverno, GKE IAM) can theoretically
			// gate by version but rarely do; we accept the false-negative
			// on those clusters in exchange for not multiplying probe
			// latency by the number of CRD versions.
			sawForbidden = true
			break
		}
		if t != nil && !apierrors.IsNotFound(t) {
			lastNonNotFound = t
		}
	}
	if sawForbidden {
		return false, true, nil
	}
	if lastNonNotFound != nil {
		// At least one version hit a real transient (5xx, network, etc.).
		// Preserve optimistic-allow so the informer can retry rather than
		// permanently disabling the resource for the session — matches the
		// behavior for typed kinds in probeListAccessWith.
		return true, false, lastNonNotFound
	}
	// All versions returned NotFound — CRD truly not installed. Cached for
	// the full 60s TTL (transient=nil → hadErrors stays false). If the
	// CRD installs mid-cache, the user sees stale capabilities until the
	// next TTL expiry or context-switch invalidation; CRD installs are
	// operator-initiated and rare enough that this is acceptable.
	return false, false, nil
}

// resolveProbeGVRs returns every version registered in supportedCRDFallbacks
// for a dynamic probe, so the probe matches what the dynamic cache can
// actually serve. Typed probes return their single configured GVR.
func resolveProbeGVRs(p resourceProbe) []schema.GroupVersionResource {
	if !p.requiresDiscovery {
		return []schema.GroupVersionResource{p.gvr}
	}
	for _, c := range supportedCRDFallbacks {
		if c.Group != p.gvr.Group || c.Resource != p.gvr.Resource {
			continue
		}
		out := make([]schema.GroupVersionResource, 0, len(c.Versions))
		for _, v := range c.Versions {
			out = append(out, schema.GroupVersionResource{Group: c.Group, Version: v, Resource: c.Resource})
		}
		if len(out) > 0 {
			return out
		}
	}
	return []schema.GroupVersionResource{p.gvr}
}

// CheckResourcePermissions probes list access for every typed resource and
// returns per-kind scope plus a uniform projection. Results are cached for
// 60s (5s on transient errors or rejected credentials).
//
// The second return reports whether the probe's connection is still installed.
// The caller still gets the result from the connection it probed.
//
// Per-kind probe behavior:
//   - Cluster-wide list?limit=1 first.
//   - If 403 and the kind is namespaceable AND fallback namespaces are set,
//     retry scoped to those namespaces.
//   - A 401 rejects Radar's identity, not one scope, so a cluster-wide 401
//     skips the namespace walk and keeps the rejection. A 401 from a namespace
//     probe is kept even when another namespace grants access.
//   - Anything still 403/401 → that scope is denied.
//   - Anything that returns a non-auth error → optimistically allowed
//     cluster-wide, except dynamic-cache probes use NotFound to mean the
//     CRD is not installed.
//
// This is authoritative because it IS the operation the informer will perform.
// SelfSubjectAccessReview is one indirection too many — it can disagree with
// reality on clusters using webhook authorizers (e.g. GKE IAM).
func CheckResourcePermissions(ctx context.Context) (*PermissionCheckResult, bool) {
	return BoundOrCurrent(ctx).CheckResourcePermissions(ctx)
}

func (c *Connection) CheckResourcePermissions(ctx context.Context) (*PermissionCheckResult, bool) {
	probe := c.probeResourcePermissions(ctx, false, c.Dynamic())
	return probe.result, publishResourcePermissions(probe)
}

// Startup may discard a retry and publish the first result instead.
type permissionProbe struct {
	conn        *Connection
	state       *permissionState
	result      *PermissionCheckResult
	hadErrors   bool
	unpublished bool
}

func (c *Connection) probeResourcePermissions(ctx context.Context, bypassCache bool, dyn dynamic.Interface) permissionProbe {
	return c.probeResourcePermissionsWith(ctx, bypassCache, dyn, nil)
}

// probeResourcePermissionsWith uses handedOff, when set, as the manual Secret
// scan instead of probing every namespace again.
func (c *Connection) probeResourcePermissionsWith(ctx context.Context, bypassCache bool, dyn dynamic.Interface, handedOff *manualSecretScan) permissionProbe {
	state := c.permissions()
	probe := permissionProbe{conn: c, state: state}
	state.resourcePermsMu.RLock()
	if !bypassCache && state.cachedPermResult != nil && time.Now().Before(state.resourcePermsExpiry) {
		probe.result = clonePermissionCheckResult(state.cachedPermResult)
		state.resourcePermsMu.RUnlock()
		return probe
	}
	state.resourcePermsMu.RUnlock()

	if c.Client() == nil || dyn == nil {
		log.Printf("Warning: K8s client not initialized, returning no resource permissions")
		probe.result = &PermissionCheckResult{Perms: &ResourcePermissions{}, Scopes: map[string]k8score.ResourceScope{}}
		return probe
	}

	inputs := c.namespaceListInputs()
	scopeNamespaces, incomplete := c.buildScopeCandidates(ctx, inputs)
	if inputs.forceNamespace {
		if inputs.target != "" {
			scopeNamespaces = mergeForcedScopeCandidate(inputs.target, scopeNamespaces)
		} else {
			log.Printf("Warning: --namespace-scope enabled but no namespace target is configured")
		}
	}

	probe.result, probe.hadErrors = probeResourceAccess(ctx, dyn, scopeNamespaces, inputs.forceNamespace)
	probe.result.ScopeCandidatesTruncated = incomplete
	if ManualSecretAccess {
		var scan manualSecretScan
		if handedOff != nil {
			scan = *handedOff
		} else {
			forced := scopeNamespaces
			if inputs.forceNamespace {
				forced = scopeNamespaces[:min(1, len(scopeNamespaces))]
			}
			scan = c.scanManualSecretAccess(ctx, dyn, inputs, scopeNamespaces, forced, nil)
		}
		applyManualSecretScan(probe.result, scan)
		if scan.hadErrors {
			probe.hadErrors = true
		}
	}
	probe.unpublished = true
	return probe
}

func publishResourcePermissions(probe permissionProbe) bool {
	probe.publish()
	return probe.conn.permissionStateIsCurrent(probe.state)
}

func (probe permissionProbe) publish() {
	if !probe.unpublished {
		return
	}
	ttl := resourcePermsTTL
	if probe.hadErrors {
		ttl = resourcePermsErrorTTL
		log.Printf("Warning: resource access probes had API errors, using short cache TTL (%v)", ttl)
	}
	state := probe.state
	state.resourcePermsMu.Lock()
	state.cachedPermResult = probe.result
	state.resourcePermsExpiry = time.Now().Add(ttl)
	state.resourcePermsMu.Unlock()
}

func (c *Connection) permissionStateIsCurrent(state *permissionState) bool {
	// A scope change swaps the state, so a probe that read the old scope is superseded.
	return c == Current() && c.perms.Load() == state
}

// MaxScopeCandidates was promoted to a package variable in deadlines.go
// (default 20) so operators with clusters carrying more namespaces than the
// original cap can widen the fanout via flag/env without recompiling.

// buildScopeCandidates returns the namespace candidates for the fallback
// probe when cluster-wide list is denied. Kubeconfig context (or
// --namespace) first; then namespaces from GetAccessibleNamespaces, in the
// cluster-list order (alphabetical). The bool reports an incomplete candidate
// set: either namespace enumeration was non-authoritative or the safety cap
// omitted candidates. Empty and incomplete is materially different from an
// authoritative empty set — dynamic-resource denial must remain partial.
func (c *Connection) buildScopeCandidates(ctx context.Context, inputs namespaceListInputs) ([]string, bool) {
	accessible, source := c.accessibleNamespaces(ctx, inputs)
	authoritative := source.Complete()
	out, dropped := mergeScopeCandidateLists(c.contextNamespace, inputs.candidates, accessible, authoritative)
	if dropped > 0 {
		// Capped: kinds the user can list only in a dropped namespace stay
		// marked denied. This must log on the non-authoritative path too —
		// that is where operator-named --namespaces entries get dropped
		// (e.g. a full-cap list plus a distinct kubeconfig context ns).
		log.Printf("RBAC: candidate namespaces truncated (cap=%d, %d dropped); kinds reachable only in dropped namespaces will be marked denied", MaxScopeCandidates, dropped)
	}
	if !authoritative {
		// Authoritative=false means the user can't list namespaces. Without
		// that list the probe can only try whatever the operator named
		// explicitly — log it so an operator diagnosing "Radar disabled my
		// kinds" has a breadcrumb instead of silence.
		log.Printf("RBAC: namespace discovery non-authoritative (cluster-wide list namespaces denied); fallback candidates limited to %v", out)
	}
	return out, scopeCandidateSetIncomplete(authoritative, dropped)
}

func scopeCandidateSetIncomplete(authoritative bool, dropped int) bool {
	return !authoritative || dropped > 0
}

func mergeForcedScopeCandidate(target string, candidates []string) []string {
	if target == "" {
		return candidates
	}
	out := []string{target}
	for _, ns := range candidates {
		if ns == "" || ns == target {
			continue
		}
		out = append(out, ns)
	}
	return out
}

// mergeScopeCandidates is the pure-function core of buildScopeCandidates:
// dedup + cap + drop-counting with no globals or network calls. When
// authoritative is false the accessible list is ignored — the caller has
// already decided that list is not trustworthy as a probe target.
func mergeScopeCandidates(ctxNs, flagNs string, accessible []string, authoritative bool) (out []string, dropped int) {
	return mergeScopeCandidateLists(ctxNs, []string{flagNs}, accessible, authoritative)
}

func mergeScopeCandidateLists(ctxNs string, flagNamespaces []string, accessible []string, authoritative bool) (out []string, dropped int) {
	seen := map[string]bool{}
	// MaxScopeCandidates is operator-set and can be huge; size by the input.
	out = make([]string, 0, min(MaxScopeCandidates, 1+len(flagNamespaces)+len(accessible)))
	atCap := false
	add := func(ns string) {
		if ns == "" || seen[ns] {
			return
		}
		if atCap {
			dropped++
			return
		}
		seen[ns] = true
		out = append(out, ns)
		if len(out) >= MaxScopeCandidates {
			atCap = true
		}
	}
	add(ctxNs)
	for _, ns := range flagNamespaces {
		add(ns)
	}
	if !authoritative {
		// Operator-named namespaces can exceed the cap too — report those
		// drops instead of discarding the count, or the truncation warning
		// can never fire for exactly the users who typed the list out.
		return out, dropped
	}
	// Iterate the full accessible list after cap so add() counts drops.
	for _, ns := range accessible {
		add(ns)
	}
	return out, dropped
}

// pickPrimaryNs picks the namespace that PermissionCheckResult.Namespace
// reports — the stable primary for single-namespace consumers (legacy
// diagnostics, the dynamic cache's last-resort single fallback). The dynamic
// CRD cache fans out across ScopeCandidates per-GVR, so this is no longer
// the only namespace CRDs can watch. Walk candidates in order and pick the
// first one any typed kind landed in. Fall back to scopeNamespaces[0] when
// nothing was granted — the dynamic cache short-circuits on
// NamespaceScoped=false in that case, so the value is only used by the
// diagnostics page (preserves prior shape).
func pickPrimaryNs(scopeNamespaces []string, scopes map[string]k8score.ResourceScope) string {
	granted := map[string]bool{}
	for _, s := range scopes {
		if s.Enabled && s.Namespace != "" {
			granted[s.Namespace] = true
		}
	}
	for _, ns := range scopeNamespaces {
		if granted[ns] {
			return ns
		}
	}
	if len(scopeNamespaces) > 0 {
		return scopeNamespaces[0]
	}
	return ""
}

// probeResourceAccess is the testable inner of CheckResourcePermissions.
// It does the actual probing with the supplied dynamic client and namespaces,
// with no caching and no global state. The returned bool is true when at
// least one probe hit a transient error or rejected credentials — caller uses this to
// shorten the cache TTL so the next attempt re-probes.
//
// scopeNamespaces are candidate fallback namespaces; see buildScopeCandidates
// for how production callers populate it. Pass nil/empty to disable fallback.
//
// forceNamespace describes the role of scopeNamespaces:
//   - false: probe cluster-wide first; on 403 walk candidates until one
//     grants list. Per-user view filtering happens at the HTTP layer (see
//     internal/server/namespace_scope.go), so the cache preferentially boots
//     cluster-wide.
//   - true: probe namespaced kinds ONLY in the first scopeNamespaces entry.
//     Used by --namespace-scope to pin the informer cache. Cluster-only kinds
//     (nodes, namespaces, PV, storageclasses, ingressclasses) are still probed
//     cluster-wide since they have no namespace dimension to pin to.
func probeResourceAccess(ctx context.Context, dyn dynamic.Interface, scopeNamespaces []string, forceNamespace bool) (*PermissionCheckResult, bool) {
	perms := &ResourcePermissions{}
	probes := resourceProbeTargets(perms)
	if ForceDisableSecretCollection || ManualSecretAccess {
		// Leaving Secrets out of the scope map, rather than recording them as
		// denied, is what makes reads report the kind as not collected instead
		// of Radar being forbidden. Under manual, probeManualSecretAccess
		// probes them separately, in every namespace.
		probes = slices.DeleteFunc(probes, func(p resourceProbe) bool { return p.key == k8score.Secrets })
	}

	type probeOutcome struct {
		scope            k8score.ResourceScope
		namespaces       []string
		namespaceErrors  map[string]error
		probeError       error
		deniedNamespaces []string
	}
	outcomes := make([]probeOutcome, len(probes))

	var forcedNs string
	if forceNamespace && len(scopeNamespaces) > 0 {
		forcedNs = scopeNamespaces[0]
	}

	logTiming("   [perms] Probing list access for %d typed resources (scopeNamespaces=%q forced=%v)", len(probes), scopeNamespaces, forceNamespace)
	probeStart := time.Now()
	var wg sync.WaitGroup
	var hadErrors atomic.Bool
	var truncatedMu sync.Mutex
	var truncatedKinds []string
	wg.Add(len(probes))

	for i, p := range probes {
		go func(i int, p resourceProbe) {
			defer wg.Done()
			// A panic inside the dynamic client (codec issues, nil-interface
			// returns from a misbehaving fake in tests, version-skew bugs
			// in client-go) would otherwise crash the whole server. Recover
			// so one bad GVR can't take down capabilities probing.
			defer func() {
				if r := recover(); r != nil {
					log.Printf("[perms] panic probing %s: %v", SanitizeForLog(p.key), r)
					hadErrors.Store(true)
				}
			}()

			if forceNamespace {
				// Cluster-only kinds (nodes, namespaces, PV…) have no namespace
				// dimension — pin them cluster-wide regardless of the picked
				// namespace, so a cluster-admin who scoped to a namespace still
				// sees Node counts, Namespace lists, and node metrics.
				if p.clusterOnly {
					allowed, _, transient := probeKindAccess(ctx, dyn, p, "")
					if apierrors.IsUnauthorized(transient) {
						outcomes[i].probeError = transient
					}
					if transient != nil {
						hadErrors.Store(true)
					}
					if allowed {
						outcomes[i] = probeOutcome{scope: k8score.ResourceScope{Enabled: true, Namespace: ""}}
					}
					return
				}
				if forcedNs == "" {
					return
				}
				nsAllowed, _, nsTransient := probeKindAccess(ctx, dyn, p, forcedNs)
				if apierrors.IsUnauthorized(nsTransient) {
					outcomes[i].probeError = nsTransient
					outcomes[i].namespaceErrors = map[string]error{forcedNs: nsTransient}
				}
				if nsTransient != nil {
					hadErrors.Store(true)
				}
				if nsAllowed {
					outcomes[i] = probeOutcome{scope: k8score.ResourceScope{Enabled: true, Namespace: forcedNs}}
				}
				return
			}

			allowed, forbidden, transient := probeKindAccess(ctx, dyn, p, "")
			if apierrors.IsUnauthorized(transient) {
				outcomes[i].probeError = transient
				hadErrors.Store(true)
				return
			}
			if transient != nil {
				hadErrors.Store(true)
			}
			if allowed {
				outcomes[i] = probeOutcome{scope: k8score.ResourceScope{Enabled: true, Namespace: ""}}
				return
			}
			// Cluster-wide denied. Cluster-scoped kinds have no fallback.
			// Dynamic CRDs that were marked not-installed (all versions
			// returned NotFound) also skip the fallback — the namespace
			// probe would hit the same NotFound for every version.
			if !forbidden || p.clusterOnly || len(scopeNamespaces) == 0 {
				return
			}
			// Try candidate namespaces in priority order. Every grant becomes
			// part of the per-kind informer fanout; Namespace keeps the first
			// grant as the stable primary for legacy diagnostics and dynamic
			// fallback paths.
			grantedNamespaces := make([]string, 0, len(scopeNamespaces))
			for _, ns := range scopeNamespaces {
				if ctx.Err() != nil {
					// Probe budget exhausted mid-fanout. Keep the grants
					// collected so far, but record the cut so the operator
					// can see why later candidates came up missing instead
					// of silently treating them as denied.
					hadErrors.Store(true)
					truncatedMu.Lock()
					truncatedKinds = append(truncatedKinds, p.key)
					truncatedMu.Unlock()
					break
				}
				nsAllowed, nsForbidden, nsTransient := probeKindAccess(ctx, dyn, p, ns)
				if !nsAllowed && nsForbidden && nsTransient == nil {
					outcomes[i].deniedNamespaces = append(outcomes[i].deniedNamespaces, ns)
				}
				if apierrors.IsUnauthorized(nsTransient) {
					if outcomes[i].namespaceErrors == nil {
						outcomes[i].namespaceErrors = make(map[string]error)
					}
					outcomes[i].namespaceErrors[ns] = nsTransient
					outcomes[i].probeError = nsTransient
				}
				if nsTransient != nil {
					hadErrors.Store(true)
				}
				if nsAllowed {
					grantedNamespaces = append(grantedNamespaces, ns)
				}
			}
			if len(grantedNamespaces) > 0 {
				outcomes[i].scope = k8score.ResourceScope{Enabled: true, Namespace: grantedNamespaces[0]}
				outcomes[i].namespaces = grantedNamespaces
			}
		}(i, p)
	}

	wg.Wait()
	logTiming("    Probe phase (%d resources): %v", len(probes), time.Since(probeStart))

	if ctx.Err() != nil {
		// Deadline expired mid-probe. Keep every outcome that completed —
		// returning empty scopes here would silently start Radar with no
		// typed informers at all. hadErrors forces the short error TTL, so
		// a full re-probe happens soon regardless.
		hadErrors.Store(true)
		if len(truncatedKinds) > 0 {
			sort.Strings(truncatedKinds)
			log.Printf("RBAC: probe deadline expired before all candidate namespaces were tried for %d kind(s) (%s); untried namespaces are treated as denied until the next probe", len(truncatedKinds), strings.Join(truncatedKinds, ", "))
		} else {
			logTiming("   [perms] Probe deadline expired; keeping completed outcomes")
		}
	}

	// Apply outcomes to perms (boolean projection) and build the scope map.
	scopes := make(map[string]k8score.ResourceScope, len(probes))
	probeErrors := make(map[string]error)
	namespaceProbeErrors := make(map[string]map[string]error)
	scopeNamespacesByKind := make(map[string][]string)
	deniedNamespacesByKind := make(map[string][]string)
	namespaceScoped := false
	var (
		restricted   []string
		nsScopedKeys []string
	)
	for i, p := range probes {
		r := outcomes[i]
		scopes[p.key] = r.scope
		if len(r.deniedNamespaces) > 0 {
			deniedNamespacesByKind[p.key] = r.deniedNamespaces
		}
		if len(r.namespaceErrors) > 0 {
			namespaceProbeErrors[p.key] = r.namespaceErrors
		}
		if !r.scope.Enabled && r.probeError != nil {
			probeErrors[p.key] = r.probeError
		}
		if r.scope.Enabled {
			*p.field = true
			if r.scope.Namespace != "" {
				namespaceScoped = true
				nsScopedKeys = append(nsScopedKeys, p.key)
				if len(r.namespaces) > 1 {
					scopeNamespacesByKind[p.key] = append([]string(nil), r.namespaces...)
				}
			}
		} else {
			restricted = append(restricted, p.key)
		}
	}

	// Strip CR/LF defensively before logging — candidates come from
	// operator-controlled config (kubeconfig context, --namespace flag,
	// accessible-namespaces list); a malicious kubeconfig could otherwise
	// inject lines. CodeQL doesn't model %q escaping, so be explicit.
	scopedDetail := make([]string, 0, len(nsScopedKeys))
	for _, k := range nsScopedKeys {
		if namespaces := scopeNamespacesByKind[k]; len(namespaces) > 1 {
			safeNamespaces := make([]string, 0, len(namespaces))
			for _, ns := range namespaces {
				safeNamespaces = append(safeNamespaces, SanitizeForLog(ns))
			}
			scopedDetail = append(scopedDetail, fmt.Sprintf("%s=%q", k, safeNamespaces))
		} else {
			scopedDetail = append(scopedDetail, fmt.Sprintf("%s=%s", k, SanitizeForLog(scopes[k].Namespace)))
		}
	}
	sort.Strings(scopedDetail)
	candidatesLog := make([]string, 0, len(scopeNamespaces))
	for _, ns := range scopeNamespaces {
		candidatesLog = append(candidatesLog, SanitizeForLog(ns))
	}
	if len(restricted) > 0 {
		sort.Strings(restricted)
		if namespaceScoped {
			log.Printf("RBAC: mixed scope (candidates=%q; ns-scoped: %s); denied: %s",
				candidatesLog, strings.Join(scopedDetail, ", "), strings.Join(restricted, ", "))
		} else {
			log.Printf("RBAC: restricted resources (no list permission): %s", strings.Join(restricted, ", "))
		}
	} else if namespaceScoped {
		log.Printf("RBAC: mixed scope (candidates=%q; ns-scoped: %s); all kinds accessible",
			candidatesLog, strings.Join(scopedDetail, ", "))
	}

	// In forced-namespace mode the user's intent is to be ns-scoped — even
	// if every typed probe failed (e.g. they picked a namespace they have
	// no access to). Force NamespaceScoped=true so the dynamic cache scopes
	// CRD informers to the same namespace and doesn't silently fall through
	// to cluster-wide watches.
	if forceNamespace && forcedNs != "" {
		namespaceScoped = true
	}

	// Namespace is the single-valued anchor consumed by the dynamic CRD
	// cache (internal/k8s/dynamic_cache.go) as NamespaceFallback and by
	// the diagnostics page (internal/server/diagnostics.go). It must be a
	// namespace where the user actually has reads — otherwise CRD informers
	// silently 403. Walk candidates in order and pick the first one that
	// granted at least one typed kind. Fall back to scopeNamespaces[0]
	// when nothing was granted (NamespaceScoped is false in that case, so
	// the dynamic cache ignores this field anyway).
	primaryNs := pickPrimaryNs(scopeNamespaces, scopes)
	return &PermissionCheckResult{
		Perms:                perms,
		NamespaceScoped:      namespaceScoped,
		Namespace:            primaryNs,
		Scopes:               scopes,
		ProbeErrors:          probeErrors,
		NamespaceProbeErrors: namespaceProbeErrors,
		ScopeNamespaces:      scopeNamespacesByKind,
		ScopeCandidates:      append([]string(nil), scopeNamespaces...),
		DeniedNamespaces:     deniedNamespacesByKind,
	}, hadErrors.Load()
}

// manualSecretProbeConcurrency bounds the per-namespace Secret probes under
// --secret-access=manual, which can run once per namespace on a large cluster.
const manualSecretProbeConcurrency = 16

// The manual Secret scan's own budget: listing namespaces, then one request
// per namespace. At the client's 50 requests a second, 1,000 namespaces take
// about 20 seconds; the budget allows three times that.
var (
	manualSecretScanBase         = 30 * time.Second
	manualSecretScanPerNamespace = 60 * time.Millisecond
)

// errPermissionProbeBudget is the cause set when the startup probe budget runs
// out. It fits the general probes; the manual Secret scan outlives it.
var errPermissionProbeBudget = errors.New("resource access probe budget exhausted")

// manualSecretScanContext gives the manual Secret scan a deadline sized for n
// namespaces. It still ends when ctx is cancelled, or hits a deadline other
// than the startup probe budget.
func manualSecretScanContext(ctx context.Context, n int) (context.Context, context.CancelFunc) {
	scanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), manualSecretScanBase+time.Duration(n)*manualSecretScanPerNamespace)
	stop := context.AfterFunc(ctx, func() {
		if !errors.Is(context.Cause(ctx), errPermissionProbeBudget) {
			cancel()
		}
	})
	return scanCtx, func() { stop(); cancel() }
}

// manualSecretScan is one probe of the namespaces Radar may list Secrets in
// under --secret-access=manual. granted and denied keep the order of
// namespaces. failed lists the namespaces whose probe got no answer; granted
// includes them, as startup collects a kind optimistically on a transient
// error. hadErrors marks a scan that did not get an answer for every
// namespace. perNamespace is set when the scan probed namespace by namespace,
// after a refused cluster-wide list or under --namespace-scope. onlyNamespaces
// is set when it probed only namespaces, not every namespace Radar can see.
type manualSecretScan struct {
	namespaces      []string
	scope           k8score.ResourceScope
	granted, denied []string
	failed          []string
	nsErrors        map[string]error
	probeErr        error
	hadErrors       bool
	perNamespace    bool
	onlyNamespaces  bool
}

// settle applies the scan's definite answers to current, the namespaces Radar
// collects Secrets in now. A namespace that answered is added or removed; one
// whose probe failed, or that the scan didn't reach, keeps its state, so a
// confirmed revocation takes effect even when other probes failed, and a
// failed probe never adds a grant. ok is false when the scan answered nothing
// definite.
func (s manualSecretScan) settle(current []string) (manualSecretScan, bool) {
	if s.scope.Enabled && s.scope.Namespace == "" {
		return s, !s.hadErrors
	}
	if !s.perNamespace {
		return s, false
	}
	if !s.hadErrors && !s.onlyNamespaces {
		return s, true
	}
	answered := func(ns string) bool { return slices.Contains(s.granted, ns) && !slices.Contains(s.failed, ns) }
	var next []string
	for _, ns := range current {
		if ns != allSecretNamespaces && !slices.Contains(s.denied, ns) && !answered(ns) {
			next = append(next, ns)
		}
	}
	for _, ns := range s.granted {
		if answered(ns) {
			next = append(next, ns)
		}
	}
	slices.Sort(next)
	settled := s
	settled.granted = next
	settled.scope = k8score.ResourceScope{}
	if len(next) > 0 {
		settled.scope = k8score.ResourceScope{Enabled: true, Namespace: next[0]}
	}
	return settled, true
}

// collected is the scan's granted set in the form collectedSecretNamespaces
// reports a cache's.
func (s manualSecretScan) collected() []string {
	switch {
	case !s.scope.Enabled:
		return []string{}
	case s.scope.Namespace == "":
		return []string{allSecretNamespaces}
	}
	return s.granted
}

// scanManualSecretAccess probes Secrets in every namespace Radar can see,
// past the scope-candidate cap: an admin's grant in any namespace must be
// found. fallback is probed when the namespace list is incomplete, and the
// scan then counts as having errors. forced is the namespace probed under
// --namespace-scope. first is probed before the rest.
func (c *Connection) scanManualSecretAccess(ctx context.Context, dyn dynamic.Interface, inputs namespaceListInputs, fallback, forced, first []string) manualSecretScan {
	namespaces := forced
	listIncomplete := false
	if !inputs.forceNamespace {
		listCtx, cancel := manualSecretScanContext(ctx, 0)
		accessible, source := c.accessibleNamespaces(listCtx, inputs)
		cancel()
		namespaces = fallback
		if source.Complete() {
			namespaces = accessible
		} else {
			listIncomplete = true
		}
	}
	scanCtx, cancel := manualSecretScanContext(ctx, len(namespaces))
	defer cancel()
	scan := probeSecretNamespacesFirst(scanCtx, dyn, namespaces, inputs.forceNamespace, first)
	if listIncomplete && !(scan.scope.Enabled && scan.scope.Namespace == "") {
		// Only cluster-wide access is a full answer without the namespace list.
		scan.hadErrors = true
	}
	return scan
}

// applyManualSecretScan records a manual Secret scan in result.
func applyManualSecretScan(result *PermissionCheckResult, scan manualSecretScan) {
	scope := scan.scope
	result.Scopes[k8score.Secrets] = scope
	result.Perms.Secrets = scope.Enabled
	if scope.Enabled && scope.Namespace != "" {
		result.NamespaceScoped = true
	}
	setOrDelete := func(m map[string][]string, v []string) {
		if len(v) > 0 {
			m[k8score.Secrets] = v
		} else {
			delete(m, k8score.Secrets)
		}
	}
	if result.ScopeNamespaces == nil {
		result.ScopeNamespaces = map[string][]string{}
	}
	if result.DeniedNamespaces == nil {
		result.DeniedNamespaces = map[string][]string{}
	}
	if len(scan.granted) > 1 {
		setOrDelete(result.ScopeNamespaces, scan.granted)
	} else {
		setOrDelete(result.ScopeNamespaces, nil)
	}
	setOrDelete(result.DeniedNamespaces, scan.denied)
	if result.NamespaceProbeErrors == nil {
		result.NamespaceProbeErrors = map[string]map[string]error{}
	}
	if len(scan.nsErrors) > 0 {
		result.NamespaceProbeErrors[k8score.Secrets] = scan.nsErrors
	} else {
		delete(result.NamespaceProbeErrors, k8score.Secrets)
	}
	if result.ProbeErrors == nil {
		result.ProbeErrors = map[string]error{}
	}
	if !scope.Enabled && scan.probeErr != nil {
		result.ProbeErrors[k8score.Secrets] = scan.probeErr
	} else {
		delete(result.ProbeErrors, k8score.Secrets)
	}
	if scope.Enabled && scope.Namespace != "" {
		log.Printf("RBAC: Secrets collected in %d of %d namespaces (rbac.secretAccess: manual)", len(scan.granted), len(scan.namespaces))
	} else if !scope.Enabled {
		log.Printf("RBAC: Secrets granted in none of %d namespaces (rbac.secretAccess: manual)", len(scan.namespaces))
	}
}

// probeSecretNamespaces lists Secrets cluster-wide, then, when that is
// forbidden, in each of namespaces.
func probeSecretNamespaces(ctx context.Context, dyn dynamic.Interface, namespaces []string, forceNamespace bool) manualSecretScan {
	return probeSecretNamespacesFirst(ctx, dyn, namespaces, forceNamespace, nil)
}

// probeSecretNamespacesFirst is probeSecretNamespaces probing the namespaces
// in first before the others, so they get an answer when the scan runs out
// of time. The scan keeps the order of namespaces.
func probeSecretNamespacesFirst(ctx context.Context, dyn dynamic.Interface, namespaces []string, forceNamespace bool, first []string) manualSecretScan {
	scan := manualSecretScan{namespaces: namespaces, perNamespace: true}
	p := resourceProbe{key: k8score.Secrets, gvr: secretsGVR}
	if !forceNamespace {
		allowed, forbidden, transient := probeKindAccess(ctx, dyn, p, "")
		switch {
		case apierrors.IsUnauthorized(transient):
			scan.probeErr, scan.hadErrors, scan.perNamespace = transient, true, false
			return scan
		case allowed:
			scan.scope, scan.hadErrors, scan.perNamespace = k8score.ResourceScope{Enabled: true}, transient != nil, false
			return scan
		case !forbidden:
			scan.hadErrors, scan.perNamespace = transient != nil, false
			return scan
		}
	}
	type outcome struct {
		allowed, denied bool
		err             error
	}
	outcomes := make([]outcome, len(namespaces))
	order := make([]int, 0, len(namespaces))
	for i, ns := range namespaces {
		if slices.Contains(first, ns) {
			order = append(order, i)
		}
	}
	for i, ns := range namespaces {
		if !slices.Contains(first, ns) {
			order = append(order, i)
		}
	}
	sem := make(chan struct{}, manualSecretProbeConcurrency)
	var wg sync.WaitGroup
	for _, i := range order {
		ns := namespaces[i]
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer func() { <-sem; wg.Done() }()
			if ctx.Err() != nil {
				outcomes[i].err = ctx.Err()
				return
			}
			allowed, forbidden, transient := probeKindAccess(ctx, dyn, p, ns)
			outcomes[i] = outcome{allowed: allowed, denied: !allowed && forbidden && transient == nil, err: transient}
		}()
	}
	wg.Wait()
	for i, ns := range namespaces {
		o := outcomes[i]
		switch {
		case o.allowed:
			scan.granted = append(scan.granted, ns)
		case o.denied:
			scan.denied = append(scan.denied, ns)
		}
		if o.err != nil {
			scan.hadErrors = true
			scan.failed = append(scan.failed, ns)
			if apierrors.IsUnauthorized(o.err) {
				if scan.nsErrors == nil {
					scan.nsErrors = map[string]error{}
				}
				scan.nsErrors[ns] = o.err
				scan.probeErr = o.err
			}
		}
	}
	if len(scan.granted) > 0 {
		scan.scope = k8score.ResourceScope{Enabled: true, Namespace: scan.granted[0]}
	}
	return scan
}

// GetCachedPermissionResult returns the cached permission check result, if
// available. Returns a deep copy so callers can mutate Perms or Scopes
// without corrupting the cache (mirrors the cache-hit path in
// CheckResourcePermissions).
func GetCachedPermissionResult() *PermissionCheckResult {
	return Current().cachedPermissionResult()
}

// CachedPermissionResult is GetCachedPermissionResult for this connection.
func (c *Connection) CachedPermissionResult() *PermissionCheckResult {
	return c.cachedPermissionResult()
}

func (c *Connection) cachedPermissionResult() *PermissionCheckResult {
	if c == nil || c.closed.Load() {
		return nil
	}
	state := c.permissions()
	state.resourcePermsMu.RLock()
	defer state.resourcePermsMu.RUnlock()
	return clonePermissionCheckResult(state.cachedPermResult)
}

func clonePermissionCheckResult(result *PermissionCheckResult) *PermissionCheckResult {
	if result == nil {
		return nil
	}
	permsCopy := *result.Perms
	scopesCopy := make(map[string]k8score.ResourceScope, len(result.Scopes))
	for k, v := range result.Scopes {
		scopesCopy[k] = v
	}
	scopeNamespacesCopy := make(map[string][]string, len(result.ScopeNamespaces))
	for k, v := range result.ScopeNamespaces {
		scopeNamespacesCopy[k] = append([]string(nil), v...)
	}
	deniedCopy := make(map[string][]string, len(result.DeniedNamespaces))
	for k, v := range result.DeniedNamespaces {
		deniedCopy[k] = append([]string(nil), v...)
	}
	namespaceErrorsCopy := maps.Clone(result.NamespaceProbeErrors)
	for kind, errors := range namespaceErrorsCopy {
		namespaceErrorsCopy[kind] = maps.Clone(errors)
	}
	return &PermissionCheckResult{
		Perms:                    &permsCopy,
		NamespaceScoped:          result.NamespaceScoped,
		Namespace:                result.Namespace,
		Scopes:                   scopesCopy,
		ProbeErrors:              maps.Clone(result.ProbeErrors),
		NamespaceProbeErrors:     namespaceErrorsCopy,
		ScopeNamespaces:          scopeNamespacesCopy,
		ScopeCandidates:          append([]string(nil), result.ScopeCandidates...),
		ScopeCandidatesTruncated: result.ScopeCandidatesTruncated,
		DeniedNamespaces:         deniedCopy,
	}
}

// MergeCapabilityReasons replaces the cluster-wide reasons and needs with the
// namespace's, as the namespace's values replace the cluster-wide values: a
// capability that ends up true has no reason, and one that ends up false
// takes the namespace's reason, or none when the namespace gave none.
func MergeCapabilityReasons(caps *Capabilities, ns *NamespaceCapabilities) {
	flags := map[string]bool{"exec": caps.Exec, "podDebug": caps.PodDebug, "logs": caps.Logs, "portForward": caps.PortForward, "helmWrite": caps.HelmWrite}
	for _, w := range workloadWriteChecks {
		flags[w.key] = *w.permission(&caps.WorkloadWrites)
	}
	// caps is a copy of a cached result, and the maps are shared with it.
	reasons, needs := maps.Clone(caps.Reasons), maps.Clone(caps.Needs)
	for key, allowed := range flags {
		delete(reasons, key)
		delete(needs, key)
		if allowed {
			continue
		}
		if reason, ok := ns.Reasons[key]; ok {
			if reasons == nil {
				reasons = map[string]AccessReason{}
			}
			reasons[key] = reason
		}
		if need, ok := ns.Needs[key]; ok {
			if needs == nil {
				needs = map[string]CeilingNeed{}
			}
			needs[key] = need
		}
	}
	caps.Reasons, caps.Needs = reasons, needs
}

// disabledByOperator records that an operator switch, not permissions or the
// ceiling, turned a capability off, so no grant is named for it.
func disabledByOperator(reasons *map[string]AccessReason, needs map[string]CeilingNeed, key string) {
	if *reasons == nil {
		*reasons = map[string]AccessReason{}
	}
	(*reasons)[key] = ReasonRadarDisabled
	delete(needs, key)
}

// addCeilingNeed records what would let the ceiling allow a capability it
// refused.
func addCeilingNeed(needs *map[string]CeilingNeed, key string, reason AccessReason, namespace, group, resource, verb string) {
	if reason != ReasonRadarCeiling {
		return
	}
	baseResource, subresource, _ := strings.Cut(resource, "/")
	need, ok := CeilingNeedFor(authv1.ResourceAttributes{Namespace: namespace, Group: group, Resource: baseResource, Subresource: subresource, Verb: verb})
	// Without a namespace, a namespaced capability has nowhere to be granted.
	if !ok || (namespace == "" && !slices.Contains(need.Capabilities, string(CapabilityNodes))) {
		return
	}
	addNeed(needs, key, need)
}

// nodeDebugNamespace is where k8score.CreateNodeDebugPod creates node debug
// pods, and where the chart binds node-debug.
const nodeDebugNamespace = "default"

// CheckNodeDebugPodAccess applies the Cloud owner rule to existing node
// shells. Kubernetes still authorizes each operation as the caller.
func CheckNodeDebugPodAccess(ctx context.Context, namespace, name string) error {
	if k8score.IsNodeDebugPodName(namespace, name) && cloud.Mode() && pkgauth.CloudRoleFromContext(ctx) != pkgauth.RoleOwner {
		return errors.New("Only Radar Cloud owners can run commands in a node debug Pod.")
	}
	return nil
}

func addNeed(needs *map[string]CeilingNeed, key string, need CeilingNeed) {
	if *needs == nil {
		*needs = map[string]CeilingNeed{}
	}
	(*needs)[key] = need
}
