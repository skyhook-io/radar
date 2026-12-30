package architecture

import "time"

// Layer is the semantic architectural tier of a component.
// Workloads and Operator CRs may override inferred classification with the
// `radar.skyhook.io/layer` annotation (accepted values: entry, service, worker,
// data, external, platform). LayerWorker is also the default fallback for
// unexposed workloads that are not matched as data or platform.
type Layer string

const (
	LayerEntry    Layer = "entry"
	LayerService  Layer = "service"
	LayerWorker   Layer = "worker"
	LayerData     Layer = "data"
	LayerExternal Layer = "external"
	LayerPlatform Layer = "platform"
)

// EdgeKind describes how a dependency edge was discovered.
type EdgeKind string

const (
	EdgeObserved EdgeKind = "observed" // Live traffic (Hubble, Caretta, Istio, Calico, Beyla)
	EdgeConfig   EdgeKind = "config"   // Explicit K8s routing/eventing config (Ingress, Gateway, Route, ExternalName, Knative Eventing)
	EdgeInferred EdgeKind = "inferred" // Static inference (env vars, ConfigMaps, commands, DB hints) or transitive contraction across hidden platform nodes
)

// Graph is the semantic business-architecture view of a cluster.
type Graph struct {
	Nodes   []Node   `json:"nodes"`
	Edges   []Edge   `json:"edges"`
	Domains []Domain `json:"domains"`
	// DomainEdges aggregates cross-domain links for MCP summaries and direct Go
	// callers; GET /api/architecture omits it on REST (the UI derives grouped links
	// dynamically from filtered/expanded domains).
	DomainEdges   []DomainEdge `json:"domainEdges,omitempty"`
	TrafficSource string       `json:"trafficSource,omitempty"`
	// TrafficActive is true when observed flows were merged into this graph
	// (equivalent to Coverage.TrafficStatus being "active" or "truncated").
	TrafficActive bool           `json:"trafficActive"`
	Coverage      *GraphCoverage `json:"coverage,omitempty"`
	Stats         GraphStats     `json:"stats"`
	GeneratedAt   time.Time      `json:"generatedAt"` // Base build timestamp (UTC); excluded from HTTP ETag hashing
}

// GraphCoverage reports what inputs were complete, partial, or unavailable when
// building the graph so the UI never presents unknown state as missing or healthy.
// Signal fields (PodsComplete, NetworkPoliciesComplete, CNIPolicyCRDsDetected,
// ChangesAvailable, ChangesComplete) are only evaluated when SignalsIncluded is true.
type GraphCoverage struct {
	ServicesComplete        bool     `json:"servicesComplete"`
	WorkloadsComplete       bool     `json:"workloadsComplete"`
	TrafficStatus           string   `json:"trafficStatus"` // active | truncated | none | not_connected | not_requested | error
	PartialReasons          []string `json:"partialReasons,omitempty"`
	SignalsIncluded         bool     `json:"signalsIncluded,omitempty"`
	PodsComplete            bool     `json:"podsComplete,omitempty"`
	NetworkPoliciesComplete bool     `json:"networkPoliciesComplete,omitempty"`
	// CNIPolicyCRDsDetected is true when Cilium or Calico network policy CRDs are present.
	CNIPolicyCRDsDetected bool `json:"cniPolicyCRDsDetected,omitempty"`
	ChangesAvailable      bool `json:"changesAvailable,omitempty"`
	// ChangesComplete is true when the 24h recent-change query finished without
	// fetch saturation, output capping, or incomplete history retention.
	ChangesComplete bool `json:"changesComplete,omitempty"`
}

// DomainEdge aggregates cross-domain (or domain -> external/backbone) links
// for MCP summaries and Go callers. Omitted from GET /api/architecture REST payloads.
type DomainEdge struct {
	ID               string   `json:"id"`
	Source           string   `json:"source"` // Domain ID or External/Backbone Node ID
	Target           string   `json:"target"` // Domain ID or External/Backbone Node ID
	LinkCount        int      `json:"linkCount"`
	ObservedCount    int      `json:"observedCount,omitempty"`
	ConfigCount      int      `json:"configCount,omitempty"`
	InferredCount    int      `json:"inferredCount,omitempty"`
	Protocols        []string `json:"protocols,omitempty"`
	RequestRate      float64  `json:"requestRate,omitempty"`      // Requests per second across merged links
	Connections      int64    `json:"connections,omitempty"`      // Observed connection count over the lookback window
	Health           string   `json:"health,omitempty"`           // Worst child edge health: ok | warning | error
	DirectionUnknown bool     `json:"directionUnknown,omitempty"` // True only when every child link is unoriented
}

// Node represents a collapsed semantic component in the architecture.
type Node struct {
	ID              string      `json:"id"` // Opaque identifier; may change if siblings collapse into a version group
	Name            string      `json:"name"`
	Namespace       string      `json:"namespace,omitempty"`
	Kind            string      `json:"kind"` // Primary K8s kind (with API group in Members[0].Group), or "External" for external hosts
	Layer           Layer       `json:"layer"`
	DomainID        string      `json:"domainId,omitempty"` // Empty for platform, external, and split shared-backbone nodes
	Status          string      `json:"status"`             // healthy | degraded | unhealthy | neutral (scaled-to-zero, external, or unknown)
	Tech            string      `json:"tech,omitempty"`
	Reason          string      `json:"reason"` // Human-readable explanation of layer classification (and route health for entries)
	ReadyReplicas   int         `json:"readyReplicas,omitempty"`
	DesiredReplicas int         `json:"desiredReplicas,omitempty"` // Unset (0) for batch kinds (CronJob/Job) and external nodes
	Members         []MemberRef `json:"members,omitempty"`
	// Badges carries concise UI display chips ("PVC", "HPA", "PgBouncer", "No backend")
	// plus the "edge-entry" marker when a service receives direct ingress/external traffic.
	Badges         []string       `json:"badges,omitempty"`
	Provenance     Provenance     `json:"provenance,omitempty"`
	SharedBackbone bool           `json:"sharedBackbone,omitempty"` // High fan-in service called across multiple namespaces/callers
	CallerCount    int            `json:"callerCount,omitempty"`    // Non-entry, non-platform callers (observed + config + inferred)
	ExternalHints  []ExternalHint `json:"externalHints,omitempty"`
	Signals        *NodeSignals   `json:"signals,omitempty"`
}

// ExternalHint records an inferred cloud/SaaS SDK or credential reference
// surfaced in the Inspector without cluttering the default Structure graph.
type ExternalHint struct {
	Provider string `json:"provider"`
	EnvName  string `json:"envName"`
}

// NodeSignals carries opt-in lens signals (Health & Changes, Entry & Policy)
// attached only when requested by authorized UI callers (never on MCP).
type NodeSignals struct {
	UnhealthyPods int               `json:"unhealthyPods,omitempty"`
	DegradedPods  int               `json:"degradedPods,omitempty"`
	RecentChange  *RecentChangeInfo `json:"recentChange,omitempty"`
	NetworkPolicy *NetPolPosture    `json:"networkPolicy,omitempty"`
	Privileged    bool              `json:"privileged,omitempty"`
	HostNetwork   bool              `json:"hostNetwork,omitempty"`
}

// RecentChangeInfo summarizes the most recent meaningful workload change in the last 24h.
type RecentChangeInfo struct {
	Timestamp string `json:"timestamp"` // RFC3339 timestamp
	Summary   string `json:"summary"`
}

// NetPolPosture reports factual Kubernetes NetworkPolicy selection over a workload's pods.
type NetPolPosture struct {
	IngressIsolated bool     `json:"ingressIsolated,omitempty"`
	EgressIsolated  bool     `json:"egressIsolated,omitempty"`
	MixedReplicas   bool     `json:"mixedReplicas,omitempty"` // True when replicas/members disagree on isolation; flags above then mean at least one matches
	PolicyNames     []string `json:"policyNames,omitempty"`
}

// MemberRef points to an underlying Kubernetes object collapsed into a Node.
type MemberRef struct {
	Group     string `json:"group,omitempty"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace,omitempty"`
	Name      string `json:"name"`
	Variant   string `json:"variant,omitempty"` // Release variant label/suffix when siblings collapse (e.g. "v2", "canary")
	Status    string `json:"status,omitempty"`
}

// Provenance summarizes how a component is built and deployed.
type Provenance struct {
	ManagedBy string `json:"managedBy,omitempty"` // e.g. "ArgoCD/boutique", "Flux/apps", "Helm/radar"
	HelmChart string `json:"helmChart,omitempty"` // Raw helm.sh/chart label value (includes chart version)
	Image     string `json:"image,omitempty"`     // Primary container image of the representative member
}

// Edge represents a directed dependency between two semantic Nodes.
type Edge struct {
	ID               string               `json:"id"`
	Source           string               `json:"source"`
	Target           string               `json:"target"`
	Kind             EdgeKind             `json:"kind"`
	Protocol         string               `json:"protocol,omitempty"`
	Port             int                  `json:"port,omitempty"`
	Evidence         []string             `json:"evidence,omitempty"`   // Bounded (up to 4 observed + 4 static lines)
	Via              []string             `json:"via,omitempty"`        // Hidden platform intermediary names in hop order for contracted edges
	Contracted       bool                 `json:"contracted,omitempty"` // True when transitively contracted across hidden platform intermediaries
	DirectionUnknown bool                 `json:"directionUnknown,omitempty"`
	RouteRejected    bool                 `json:"routeRejected,omitempty"` // True when every Gateway route contributing to this edge was rejected
	Observed         *ObservedEdgeMetrics `json:"observed,omitempty"`
}

// ObservedEdgeMetrics carries live traffic telemetry when observed.
// RequestRate and ErrorRate are both in requests/errors per second (divide ErrorRate/RequestRate
// for error percentage). LatencyP95Ms is the max group p95 across merged flows. Health is
// omitted when no request-rate denominator is measured ("ok" <=1%, "warning" >1..5%, "error" >5%).
type ObservedEdgeMetrics struct {
	Connections  int64   `json:"connections,omitempty"`
	RequestRate  float64 `json:"requestRate,omitempty"`
	ErrorRate    float64 `json:"errorRate,omitempty"`
	LatencyP95Ms float64 `json:"latencyP95Ms,omitempty"`
	Health       string  `json:"health,omitempty"` // "" (unmeasured) | ok | warning | error
}

// Domain groups related business components into a bounded system/subsystem.
// Workloads and Operator CRs may declare explicit membership via the
// `app.skyhook.io/app` or `radar.skyhook.io/domain` annotation (`Source: "declaration"`).
type Domain struct {
	ID         string      `json:"id"` // Opaque identifier; community IDs may shift as dependency graphs change
	Name       string      `json:"name"`
	Source     string      `json:"source"` // declaration | part-of | gitops | helm | namespace-prefix | dependency-community | namespace
	Reason     string      `json:"reason"`
	Namespaces []string    `json:"namespaces,omitempty"`
	NodeIDs    []string    `json:"nodeIds"`
	Counts     LayerCounts `json:"counts"`
	Status     string      `json:"status"`
}

// LayerCounts summarizes component counts inside a domain.
// External and Platform are omitted when zero (business domains exclude both).
type LayerCounts struct {
	Entry    int `json:"entry"`
	Service  int `json:"service"`
	Worker   int `json:"worker"`
	Data     int `json:"data"`
	External int `json:"external,omitempty"`
	Platform int `json:"platform,omitempty"`
}

// GraphStats provides component and non-platform edge counts for summary views.
// Edge counters exclude edges touching platform nodes.
type GraphStats struct {
	BusinessNodes  int `json:"businessNodes"` // Entry + Service + Worker + Data nodes
	PlatformNodes  int `json:"platformNodes"`
	ExternalNodes  int `json:"externalNodes"`
	DomainCount    int `json:"domainCount"`
	ObservedEdges  int `json:"observedEdges"`
	ConfigEdges    int `json:"configEdges"`
	InferredEdges  int `json:"inferredEdges"`
	CollapsedCount int `json:"collapsedCount"` // Collapsed siblings, CR-folded workloads, and merged host routes
}

// ============================ INPUT SNAPSHOT ============================

// Snapshot is the pure, cache-free input to Build().
type Snapshot struct {
	Workloads                 []WorkloadInput
	OperatorCRs               []OperatorCRInput
	Services                  []ServiceInput
	Entries                   []EntryInput
	KEDATriggers              []KEDATriggerInput
	ServiceEntries            []ServiceEntryInput
	KnativeEventLinks         []KnativeEventLinkInput
	Flows                     []FlowInput
	TrafficSource             string
	ConfigMaps                map[string]map[string]string // "ns/name" -> key -> value
	ExternalSecretKeys        map[string][]string          // "ns/targetSecretName" -> declared secretKey names (zero values!)
	ExternalSecretRefs        []ExternalSecretRefInput     // Declared ExternalSecret remoteRef metadata (zero values!)
	ServiceAccountAnnotations map[string]map[string]string // "ns/saName" -> allowlisted cloud identity annotations
	// ScopedNamespaces restricts dangling-route detection to namespaces actually
	// loaded in this snapshot (nil/empty = cluster-wide scope).
	ScopedNamespaces map[string]bool
	// Coverage hints set by the server handler when caches or traffic are partial/unavailable.
	ServicesUnavailable        bool
	WorkloadsUnavailable       bool
	ServiceAccountsUnavailable bool
	TrafficStatus              string // active | truncated | none | not_connected | not_requested | error
	PartialReasons             []string
}

// ExternalSecretRefInput records strictly non-secret metadata from an ExternalSecret CR
// (remoteRef.key + secretStoreRef.name -> target Secret name, zero Secret values).
type ExternalSecretRefInput struct {
	Namespace        string
	Name             string
	TargetSecretName string
	SecretStoreName  string
	SecretStoreKind  string
	RemoteKeys       []string
}

// KEDATriggerInput describes a KEDA ScaledObject trigger targeting a workload.
type KEDATriggerInput struct {
	ScaledObjectName string
	Namespace        string
	TargetGroup      string
	TargetKind       string
	TargetName       string
	TriggerType      string
	Address          string // Allowlisted host/URL from trigger metadata (never credentials)
}

// ServiceEntryInput captures an Istio ServiceEntry external host declaration.
type ServiceEntryInput struct {
	Namespace string
	Name      string
	Hosts     []string
	Ports     []int
	ExportTo  []string
}

// KnativeEventLinkInput describes a Knative Eventing Trigger (Broker -> subscriber)
// or SinkBinding (workload -> Broker/Service) relationship resolved via pkg/configrefs.
type KnativeEventLinkInput struct {
	Kind            string // Trigger | SinkBinding
	Namespace       string
	Name            string
	SourceGroup     string
	SourceKind      string
	SourceNamespace string
	SourceName      string
	TargetGroup     string
	TargetKind      string
	TargetNamespace string
	TargetName      string
}

type WorkloadInput struct {
	Kind                   string
	Namespace              string
	Name                   string
	Labels                 map[string]string
	Annotations            map[string]string
	PodLabels              map[string]string
	OwnerKind              string
	OwnerGroup             string
	OwnerName              string
	ReadyReplicas          int
	DesiredReplicas        int
	Status                 string // healthy | degraded | unhealthy | neutral
	Containers             []ContainerInput
	ImagePullSecrets       []string
	HasPVC                 bool
	HasHPA                 bool
	ManagedBy              string // e.g. "ArgoCD/boutique", "Flux/apps"
	HelmChart              string
	MountedConfigMaps      []string            // Volume-mounted ConfigMaps (e.g. application.yaml, nginx.conf)
	MountedConfigMapKeys   map[string][]string // Optional per-ConfigMap key allowlist from volume items; absent/empty = all keys mounted
	MountedSecrets         []string            // Volume-mounted Secret names only (zero values!)
	ServiceAccountName     string              // PodSpec.ServiceAccountName (empty implies "default" unless UsesWorkloadRef is true)
	UsesWorkloadRef        bool                // True for Argo Rollouts delegating pod template to spec.workloadRef
	ExplicitServices       []string            // Services explicitly named by strategy (e.g. Argo Rollouts canary/stable/active/preview)
	HasClusterOperatorRBAC bool                // ServiceAccount holds cluster-scoped controller/operator ClusterRole
	ClusterOperatorRole    string              // Name of the ClusterRole granting operator permissions
}

type EnvFromRef struct {
	Name   string
	Prefix string
}

type ContainerInput struct {
	Name              string
	Image             string
	IsSidecar         bool
	IsInit            bool
	Ports             []int
	Env               []EnvInput
	EnvFromConfigMaps []EnvFromRef
	EnvFromSecrets    []EnvFromRef
	Command           []string
	Args              []string
}

type EnvInput struct {
	Name         string
	Value        string
	ConfigMapRef string
	ConfigMapKey string
	SecretRef    string
	SecretKey    string
}

type OperatorCRInput struct {
	Group              string
	Kind               string
	Namespace          string
	Name               string
	Tech               string // postgres | kafka | clickhouse | redis | mysql | mongodb
	Instances          int
	ReadyInstances     int
	Status             string
	Labels             map[string]string
	Annotations        map[string]string
	ManagedBy          string
	AssociatedNames    []string // Workloads folded into this CR (e.g. CNPG pooler deployments, Strimzi workloads)
	AssociatedServices []string // Service names aliased to this CR (never absorbs unrelated workloads)
}

type ServiceInput struct {
	Namespace           string
	Name                string
	Type                string // ClusterIP | NodePort | LoadBalancer | ExternalName
	ExternalName        string
	LoadBalancerIngress []string // status.loadBalancer.ingress[].hostname or .ip
	Ports               []ServicePortInput
	Selector            map[string]string
	// ReadyEndpoints is the verified ready backend count (from ready Pods matching
	// Selector when Pods cache is complete). Nil means backend readiness is unknown.
	ReadyEndpoints *int
}

type ServicePortInput struct {
	Port int
}

type EntryInput struct {
	Group     string // Canonical API group (e.g. "networking.k8s.io", "gateway.networking.k8s.io", "networking.istio.io")
	Kind      string // Ingress | HTTPRoute | GRPCRoute | TLSRoute | TCPRoute | UDPRoute | IngressRoute | VirtualService | HTTPProxy | Service
	Namespace string
	Name      string
	Hosts     []string
	Targets   []EntryTarget
	Status    string
	Accepted  bool // True when a Gateway route parent explicitly reported Accepted=True
	Rejected  bool // True when Gateway route parents reported Accepted=False and none Accepted=True
	HasTLS    bool // True when TLS is configured on Ingress / OpenShift Route
}

type EntryTarget struct {
	Host             string // Optional per-rule host binding (Ingress / Traefik); empty means all EntryInput.Hosts
	ServiceNamespace string
	ServiceName      string
	Port             int
	Protocol         string
	Path             string
	// NonServiceRef is true for non-Service backends (e.g. TraefikService, cloud bucket)
	// so they are never falsely flagged as a missing Kubernetes Service.
	NonServiceRef bool
	TargetGroup   string // API group for NonServiceRef targets (empty for core Services)
	TargetKind    string // Kind for NonServiceRef targets (empty for core Services)
}

type FlowInput struct {
	SourceKind         string // Workload | Pod | Service | External | Host | Unknown
	SourceNamespace    string
	SourceName         string
	SourceWorkload     string
	SourceWorkloadKind string // Deployment | StatefulSet | DaemonSet | CronJob | Job | Rollout | ...
	SourceIP           string
	DestKind           string
	DestNamespace      string
	DestName           string
	DestWorkload       string
	DestWorkloadKind   string
	DestIP             string
	Protocol           string
	L7Protocol         string
	Port               int
	Connections        int64
	RequestRate        float64
	ErrorRate          float64
	LatencyP95Ms       float64
	DirectionUnknown   bool
	LikelyOverlay      bool
}
