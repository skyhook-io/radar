package architecture

import (
	"fmt"
	"net"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

const maxOutboundCallers = 20

// EndpointsResponse is the compact structured inventory returned by
// GET /api/architecture/endpoints. Built directly from a Snapshot before
// display-oriented host/brand collapsing so fleet consumers see exact hosts,
// per-host backends, private DNS targets, and non-secret cloud identities.
type EndpointsResponse struct {
	// Entries lists every declared inbound entry host (plus hostless routes and
	// per-port LoadBalancer Service ingress addresses), without collapsing multiple
	// hosts into "+N hosts".
	Entries []EndpointEntry `json:"entries"`
	// Outbound lists distinct external and tagged private-DNS (host, port) targets
	// grouped without collapsing to apex domain or cloud brand.
	Outbound []OutboundEndpoint `json:"outbound"`
	// CloudIdentities lists strictly non-secret cloud resource and identity references
	// extracted from Kubernetes metadata.
	CloudIdentities []CloudIdentityRef `json:"cloudIdentities"`
	// Domains summarizes inferred business domains in the snapshot.
	Domains []DomainSummary `json:"domains"`
	// Coverage reports input completeness, traffic status, and opaque-Secret posture.
	Coverage EndpointsCoverage `json:"coverage"`
	// GeneratedAt is the UTC timestamp when this projection was built; excluded from HTTP ETag hashing.
	GeneratedAt time.Time `json:"generatedAt"`
}

// EndpointEntry represents a single declared inbound host (or hostless route)
// with its exact per-host backend Services and workloads.
type EndpointEntry struct {
	// Host is the normalized lowercase hostname or LoadBalancer IP. Empty ("") for
	// hostless routes such as TCPRoute, UDPRoute, or an Ingress defaultBackend.
	Host string `json:"host"`
	// Wildcard is true when Host is "*" or starts with "*.".
	Wildcard bool `json:"wildcard,omitempty"`
	// Port is the external listener port when known from the resource itself (80/443
	// for Ingress, OpenShift Route, and Contour HTTPProxy; Service port for LoadBalancer
	// Services). Omitted (0) for Gateway API, Traefik, VirtualService, and Knative routes
	// whose external listener port lives on the Gateway/EntryPoint rather than the route.
	Port int `json:"port,omitempty"`
	// Protocol is the inferred entry protocol (e.g. "HTTP", "HTTPS", "gRPC", "TCP", "TLS", "UDP").
	Protocol string `json:"protocol,omitempty"`
	// Kind is the Kubernetes resource kind declaring this entry: Ingress, HTTPRoute,
	// GRPCRoute, TCPRoute, TLSRoute, UDPRoute, Route, IngressRoute, IngressRouteTCP,
	// IngressRouteUDP, VirtualService, HTTPProxy, or Service (LoadBalancer or Knative).
	Kind string `json:"kind"`
	// Group is the API group of Kind (omitted for core v1 Service).
	Group string `json:"group,omitempty"`
	// Namespace is the Kubernetes namespace of the entry resource.
	Namespace string `json:"namespace"`
	// Name is the Kubernetes resource name of the entry resource.
	Name string `json:"name"`
	// RouteStatus reports controller acceptance status for Gateway API routes and
	// OpenShift Routes: "accepted", "rejected", or "unknown". Omitted for other kinds.
	RouteStatus string `json:"routeStatus,omitempty"`
	// Backends lists the exact backend Services (or non-Service targets) routed to by Host.
	Backends []EndpointBackend `json:"backends"`
}

// EndpointBackend identifies a backend Service (or non-Service target) backing an EndpointEntry host.
type EndpointBackend struct {
	// Namespace is the target backend namespace (defaults to the entry's namespace).
	Namespace string `json:"namespace"`
	// ServiceName is the backend Kubernetes Service name (or non-Service target name when Kind is set).
	ServiceName string `json:"serviceName"`
	// Kind is the target resource kind ONLY for non-Service backends (e.g. unresolved
	// TraefikService or custom Gateway backendRef); omitted for core v1 Services.
	Kind string `json:"kind,omitempty"`
	// Group is the API group ONLY for non-Service backends; omitted for core v1 Services.
	Group string `json:"group,omitempty"`
	// Port is the backend Kubernetes Service port (0 when unspecified or unresolved).
	Port int `json:"port,omitempty"`
	// Path is the HTTP path match from Ingress or OpenShift Route, when declared.
	Path string `json:"path,omitempty"`
	// Workloads lists the Kubernetes workloads or Operator CRs selected by this Service.
	Workloads []EndpointWorkloadRef `json:"workloads,omitempty"`
	// ReadyEndpoints is the verified ready-Pod count when the Pods cache is complete.
	// Nil means readiness is unknown (e.g. Pods cache unavailable, ExternalName, or selectorless Service);
	// 0 means the Service is verified to have zero ready backing Pods.
	ReadyEndpoints *int `json:"readyEndpoints,omitempty"`
}

// EndpointWorkloadRef is a compact reference to a Kubernetes workload or Operator CR.
type EndpointWorkloadRef struct {
	// Group is the API group (e.g. "apps", "batch", "argoproj.io", "postgresql.cnpg.io");
	// omitted for core v1 kinds.
	Group string `json:"group,omitempty"`
	// Kind is the Kubernetes resource kind (e.g. "Deployment", "StatefulSet", "Rollout", "Cluster").
	Kind string `json:"kind"`
	// Namespace is the workload's Kubernetes namespace.
	Namespace string `json:"namespace"`
	// Name is the workload's Kubernetes object name.
	Name string `json:"name"`
}

// OutboundEndpoint represents a distinct external or tagged private-DNS (host, port)
// dependency without collapsing to apex domain or cloud provider brand.
type OutboundEndpoint struct {
	// Host is the exact normalized lowercase hostname or public IP (never collapsed to apex or brand).
	Host string `json:"host"`
	// Port is the target port (including default scheme ports such as 443/80/5432); 0 when unknown.
	Port int `json:"port,omitempty"`
	// Protocol is the inferred or observed protocol (e.g. "HTTPS", "PostgreSQL", "gRPC").
	Protocol string `json:"protocol,omitempty"`
	// HostScope classifies Host as "public" (public DNS/IP) or "private" (tagged private DNS
	// such as .internal, .corp, .ec2.internal, or .local from ExternalName or dependency-named env vars).
	HostScope string `json:"hostScope"`
	// Provider is an optional display label for recognized cloud/SaaS hosts (e.g. "AWS RDS", "Stripe"),
	// strictly separate from Host identity.
	Provider string `json:"provider,omitempty"`
	// Callers lists up to 20 calling workloads (or standalone ExternalName Services), sorted deterministically.
	Callers []OutboundCaller `json:"callers"`
	// TotalCallers is the full caller count before bounding Callers to 20.
	TotalCallers int `json:"totalCallers"`
	// Truncated is true when TotalCallers exceeds len(Callers).
	Truncated bool `json:"truncated,omitempty"`
}

// OutboundCaller identifies a workload (or standalone ExternalName Service) calling an OutboundEndpoint.
type OutboundCaller struct {
	// Component is the calling workload or standalone ExternalName Service name.
	Component string `json:"component"`
	// Namespace is the caller's Kubernetes namespace.
	Namespace string `json:"namespace"`
	// Group is the caller's API group (e.g. "apps", "batch", "argoproj.io"); omitted for core v1 Service.
	Group string `json:"group,omitempty"`
	// Kind is the caller's Kubernetes resource kind (e.g. "Deployment", "CronJob", "Service").
	Kind string `json:"kind"`
	// Sources lists all discovery mechanisms confirming this caller: one or more of
	// "env", "configmap", "external_name", "keda", "annotation", "command", "arg",
	// "traffic", and "service_entry".
	Sources []string `json:"sources"`
	// Evidence is a concise human-readable pointer to the primary config or traffic source.
	Evidence string `json:"evidence,omitempty"`
	// Observed carries live traffic telemetry when includeTraffic=true and flows were observed.
	Observed *ObservedEdgeMetrics `json:"observed,omitempty"`
}

// CloudIdentityRef captures strictly non-secret cloud resource/identity metadata
// discovered from Kubernetes objects (ExternalSecret remoteRef keys, ServiceAccount
// IRSA/Workload Identity annotations, Cloud SQL Auth Proxy instance flags, and
// strictly validated non-secret literal cloud resource env vars).
type CloudIdentityRef struct {
	// Kind identifies the cloud resource or identity type: "external_secret_ref",
	// "aws_iam_role", "gcp_service_account", "gcp_cloud_sql", "aws_s3_bucket",
	// "aws_sqs", "aws_sns", "aws_dynamodb", "gcp_gcs_bucket", or "gcp_pubsub".
	Kind string `json:"kind"`
	// Identifier is the exact non-secret cloud resource identifier (ARN, role, bucket, queue, remoteRef key, etc.).
	Identifier string `json:"identifier"`
	// Store is spec.secretStoreRef.name for "external_secret_ref" entries; omitted for other kinds.
	Store string `json:"store,omitempty"`
	// StoreKind is spec.secretStoreRef.kind ("SecretStore" or "ClusterSecretStore") for
	// "external_secret_ref" entries; omitted for other kinds.
	StoreKind string `json:"storeKind,omitempty"`
	// Source describes the Kubernetes metadata object or field where Identifier was found.
	Source string `json:"source"`
	// Namespace is the Kubernetes namespace of the referencing workloads or ExternalSecret.
	Namespace string `json:"namespace"`
	// Workloads lists the business workloads associated with this cloud identity or resource.
	Workloads []EndpointWorkloadRef `json:"workloads,omitempty"`
}

// DomainSummary is a compact representation of an inferred business domain.
type DomainSummary struct {
	// ID is the domain identifier (matching GET /api/architecture).
	ID string `json:"id"`
	// Name is the human-readable domain name.
	Name string `json:"name"`
	// Source describes how the domain was inferred (declaration, part-of, gitops, helm,
	// namespace-prefix, dependency-community, or namespace).
	Source string `json:"source"`
	// Status is the rolled-up health status: "healthy", "degraded", "unhealthy", or "neutral".
	Status string `json:"status"`
	// Namespaces lists the Kubernetes namespaces spanned by this domain.
	Namespaces []string `json:"namespaces,omitempty"`
	// Counts breaks down component counts by architectural layer.
	Counts LayerCounts `json:"counts"`
}

// EndpointsCoverage reports input completeness, traffic posture, and secret-opacity counts.
type EndpointsCoverage struct {
	// ServicesComplete is true when core/v1 Services were readable across the requested scope.
	ServicesComplete bool `json:"servicesComplete"`
	// WorkloadsComplete is true when core workload kinds (Deployments, StatefulSets, DaemonSets,
	// CronJobs, Jobs) were readable across the requested scope.
	WorkloadsComplete bool `json:"workloadsComplete"`
	// ServiceAccountsComplete is true when core/v1 ServiceAccounts were readable and authorized
	// across the requested scope (required for AWS IRSA and GCP Workload Identity annotations).
	ServiceAccountsComplete bool `json:"serviceAccountsComplete"`
	// TrafficStatus reports observed traffic enrichment state: "active", "truncated",
	// "none", "not_connected", "not_requested", or "error".
	TrafficStatus string `json:"trafficStatus"`
	// UninspectedSecretWorkloads counts business workloads that reference DB/API/endpoint env vars
	// via secretKeyRef or import opaque K8s Secrets via envFrom.secretRef whose values Radar never reads.
	UninspectedSecretWorkloads int `json:"uninspectedSecretWorkloads"`
	// PartialReasons lists human-readable explanations whenever any input is restricted or incomplete.
	PartialReasons []string `json:"partialReasons,omitempty"`
}

// Strict per-resource-type format allowlists for non-secret cloud resource identifiers.
var (
	// Cloud SQL connection name: project:region:instance (optional =tcp:... suffix stripped before matching).
	reCloudSQLInstance = regexp.MustCompile(`^[a-z][a-z0-9-]{4,30}:[a-z0-9-]+:[a-z0-9-]+$`)
	// S3 bucket name: 3-63 chars, lowercase alphanumeric, dots, hyphens (no IP or "..").
	reS3BucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	// AWS SQS queue URL (no query string, fragment, or userinfo), ARN, or queue name.
	reAWSSQSURL  = regexp.MustCompile(`^https://sqs\.[a-z0-9-]+\.amazonaws\.com(?:\.cn)?/\d{12}/[A-Za-z0-9_-]{1,80}(?:\.fifo)?$`)
	reAWSSQSARN  = regexp.MustCompile(`^arn:aws(?:-[a-z-]+)?:sqs:[a-z0-9-]+:\d{12}:[A-Za-z0-9_-]{1,80}(?:\.fifo)?$`)
	reAWSSQSName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}(?:\.fifo)?$`)
	// AWS SNS topic ARN or valid topic name.
	reAWSSNSARN  = regexp.MustCompile(`^arn:aws(?:-[a-z-]+)?:sns:[a-z0-9-]+:\d{12}:[A-Za-z0-9_-]{1,256}(?:\.fifo)?$`)
	reAWSSNSName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}(?:\.fifo)?$`)
	// AWS DynamoDB table name or table ARN.
	reAWSDynamoTable = regexp.MustCompile(`^[A-Za-z0-9_.-]{3,255}$`)
	reAWSDynamoARN   = regexp.MustCompile(`^arn:aws(?:-[a-z-]+)?:dynamodb:[a-z0-9-]+:\d{12}:table/[A-Za-z0-9_.-]{3,255}$`)
	// GCP GCS bucket name: lowercase alphanumeric, hyphens, underscores, dots (3-63 chars, or up to 222 with dots).
	reGCSBucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,220}[a-z0-9]$`)
	// GCP Pub/Sub resource path (projects/<p>/topics/<t> or .../subscriptions/<s>) or short topic/subscription name.
	reGCPPubSubPath = regexp.MustCompile(`^projects/[a-z][a-z0-9-]{4,29}/(?:topics|subscriptions)/[A-Za-z][A-Za-z0-9._~+%-]{2,254}$`)
	reGCPPubSubName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._-]{2,254}$`)
)

// BuildEndpoints builds the compact structured EndpointsResponse directly from snap
// without applying display collapsing (classifyExternalEndpoint or +N hosts merging)
// and without sole-local-DB Secret heuristics in outbound[].
func BuildEndpoints(snap Snapshot) *EndpointsResponse {
	now := time.Now().UTC()

	// Run Build() to reuse exact platform classification (including RBAC operators,
	// *-system propagation, and leaf platform folding) and business domain summaries.
	graph := Build(snap)

	// Index platform classification per workload ("ns/Kind/name") and per CR.
	platformMember := make(map[string]bool)
	memberLayer := make(map[string]Layer)
	for _, n := range graph.Nodes {
		for _, m := range n.Members {
			if m.Namespace != "" && m.Kind != "" && m.Name != "" {
				k := m.Namespace + "/" + m.Kind + "/" + m.Name
				memberLayer[k] = n.Layer
				if n.Layer == LayerPlatform {
					platformMember[k] = true
				}
			}
		}
	}
	isPlatformWorkload := func(w WorkloadInput) bool {
		k := w.Namespace + "/" + w.Kind + "/" + w.Name
		if l, ok := memberLayer[k]; ok {
			return l == LayerPlatform
		}
		if explicit, ok := explicitLayerAnnotation(w.Annotations); ok {
			return explicit == LayerPlatform
		}
		return isPlatformNamespace(w.Namespace)
	}

	// Index Services & cluster namespaces.
	svcByKey := make(map[string]ServiceInput, len(snap.Services))
	clusterNS := make(map[string]bool)
	for _, svc := range snap.Services {
		svcByKey[svc.Namespace+"/"+svc.Name] = svc
		if svc.Namespace != "" {
			clusterNS[svc.Namespace] = true
		}
	}
	for _, w := range snap.Workloads {
		if w.Namespace != "" {
			clusterNS[w.Namespace] = true
		}
	}
	for _, cr := range snap.OperatorCRs {
		if cr.Namespace != "" {
			clusterNS[cr.Namespace] = true
		}
	}
	for _, e := range snap.Entries {
		if e.Namespace != "" {
			clusterNS[e.Namespace] = true
		}
	}

	// Collect declared entry hosts so app self-URLs are never misclassified as outbound external hosts.
	// Skip bare "*" catch-all hosts so they never shadow external dependencies.
	selfHosts := make(map[string]bool)
	for _, e := range snap.Entries {
		for _, h := range e.Hosts {
			h = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(h), "."))
			if h != "" && h != "*" {
				selfHosts[h] = true
			}
		}
	}

	// Map Services -> backing workloads / Operator CRs using an O(W+S) label-inverted index.
	svcsByNSLabel := make(map[string][]int)
	svcByNSName := make(map[string]int, len(snap.Services))
	for i, svc := range snap.Services {
		svcByNSName[svc.Namespace+"/"+svc.Name] = i
		if len(svc.Selector) == 0 {
			continue
		}
		firstKey := ""
		for k := range svc.Selector {
			if firstKey == "" || k < firstKey {
				firstKey = k
			}
		}
		idxKey := svc.Namespace + "\x00" + firstKey + "=" + svc.Selector[firstKey]
		svcsByNSLabel[idxKey] = append(svcsByNSLabel[idxKey], i)
	}

	svcToWorkloads := make(map[string][]EndpointWorkloadRef)
	addSvcWorkload := func(svcKey string, ref EndpointWorkloadRef) {
		for _, existing := range svcToWorkloads[svcKey] {
			if existing == ref {
				return
			}
		}
		svcToWorkloads[svcKey] = append(svcToWorkloads[svcKey], ref)
	}

	// Map Operator CRs to their generated Services.
	for _, cr := range snap.OperatorCRs {
		if cr.Kind == "Broker" && cr.Group == "eventing.knative.dev" {
			continue
		}
		crRef := EndpointWorkloadRef{Group: cr.Group, Kind: cr.Kind, Namespace: cr.Namespace, Name: cr.Name}
		assocSet := make(map[string]bool, len(cr.AssociatedServices)+len(cr.AssociatedNames))
		for _, a := range cr.AssociatedServices {
			assocSet[a] = true
		}
		for _, a := range cr.AssociatedNames {
			assocSet[a] = true
		}
		for _, svc := range snap.Services {
			if svc.Namespace != cr.Namespace {
				continue
			}
			matched := svc.Name == cr.Name || assocSet[svc.Name]
			if !matched && (cr.Group == "postgresql.cnpg.io" || (cr.Group == "" && cr.Kind == "Cluster")) {
				matched = svc.Name == cr.Name+"-rw" ||
					svc.Name == cr.Name+"-ro" ||
					svc.Name == cr.Name+"-r" ||
					strings.HasPrefix(svc.Name, cr.Name+"-pooler")
			}
			if !matched && (cr.Group == "kafka.strimzi.io" || (cr.Group == "" && cr.Kind == "Kafka")) {
				matched = strings.HasPrefix(svc.Name, cr.Name+"-kafka")
			}
			if matched {
				addSvcWorkload(svc.Namespace+"/"+svc.Name, crRef)
			}
		}
	}

	// Map Workloads to matching Services.
	for _, w := range snap.Workloads {
		if w.Kind == "Job" || w.Kind == "CronJob" {
			continue
		}
		ref := EndpointWorkloadRef{Group: workloadGroupForKind(w.Kind), Kind: w.Kind, Namespace: w.Namespace, Name: w.Name}
		podLabels := w.PodLabels
		if len(podLabels) == 0 {
			podLabels = w.Labels
		}
		seenSvc := map[int]bool{}
		for k, v := range podLabels {
			for _, svcIdx := range svcsByNSLabel[w.Namespace+"\x00"+k+"="+v] {
				if seenSvc[svcIdx] {
					continue
				}
				svc := snap.Services[svcIdx]
				if selectorMatches(svc.Selector, podLabels) {
					seenSvc[svcIdx] = true
					addSvcWorkload(svc.Namespace+"/"+svc.Name, ref)
				}
			}
		}
		for _, svcName := range w.ExplicitServices {
			if svcIdx, ok := svcByNSName[w.Namespace+"/"+svcName]; ok && !seenSvc[svcIdx] {
				seenSvc[svcIdx] = true
				addSvcWorkload(w.Namespace+"/"+svcName, ref)
			} else if snap.ServicesUnavailable && svcName != "" {
				addSvcWorkload(w.Namespace+"/"+svcName, ref)
			}
		}
	}

	// Resolve ExternalName Services (including bounded internal alias chains up to depth 4).
	externalNameResolvedHost := make(map[string]string)
	for _, svc := range snap.Services {
		if svc.Type != "ExternalName" || strings.TrimSpace(svc.ExternalName) == "" {
			continue
		}
		startKey := svc.Namespace + "/" + svc.Name
		cur := svc
		visited := map[string]bool{startKey: true}
		for depth := 0; depth < 4; depth++ {
			targetHost := strings.TrimSuffix(strings.TrimSpace(cur.ExternalName), ".")
			if targetHost == "" {
				break
			}
			if aliasSvc, ok := resolveClusterServiceHost(targetHost, cur.Namespace, svcByKey); ok {
				if len(snap.ScopedNamespaces) > 0 && !snap.ScopedNamespaces[aliasSvc.Namespace] {
					break
				}
				aliasKey := aliasSvc.Namespace + "/" + aliasSvc.Name
				if visited[aliasKey] {
					break
				}
				visited[aliasKey] = true
				if aliasSvc.Type == "ExternalName" && strings.TrimSpace(aliasSvc.ExternalName) != "" {
					cur = aliasSvc
					continue
				}
				for _, ref := range svcToWorkloads[aliasKey] {
					addSvcWorkload(startKey, ref)
				}
				break
			}
			if isValidExplicitExternalName(targetHost) {
				externalNameResolvedHost[startKey] = strings.ToLower(targetHost)
			}
			break
		}
	}

	for svcKey := range svcToWorkloads {
		sortWorkloadRefs(svcToWorkloads[svcKey])
	}

	// ============================ 1. ENTRIES ============================
	entries := make([]EndpointEntry, 0, len(snap.Entries))
	selfHostHasBusinessTarget := make(map[string]bool)

	buildBackends := func(entryNS string, targets []EntryTarget) []EndpointBackend {
		seen := make(map[string]bool, len(targets))
		backends := make([]EndpointBackend, 0, len(targets))
		for _, t := range targets {
			if t.ServiceName == "" {
				continue
			}
			tNS := firstNonEmpty(t.ServiceNamespace, entryNS)
			var targetKind, targetGroup string
			if t.NonServiceRef {
				targetKind = t.TargetKind
				targetGroup = t.TargetGroup
			}
			bk := fmt.Sprintf("%t|%s|%s|%s/%s:%d|%s", t.NonServiceRef, targetGroup, targetKind, tNS, t.ServiceName, t.Port, t.Path)
			if seen[bk] {
				continue
			}
			seen[bk] = true
			var wls []EndpointWorkloadRef
			var ready *int
			if !t.NonServiceRef {
				svcKey := tNS + "/" + t.ServiceName
				if matched := svcToWorkloads[svcKey]; len(matched) > 0 {
					wls = append([]EndpointWorkloadRef(nil), matched...)
				}
				if svc, ok := svcByKey[svcKey]; ok && svc.ReadyEndpoints != nil {
					v := *svc.ReadyEndpoints
					ready = &v
				}
			}
			backends = append(backends, EndpointBackend{
				Namespace:      tNS,
				ServiceName:    t.ServiceName,
				Kind:           targetKind,
				Group:          targetGroup,
				Port:           t.Port,
				Path:           t.Path,
				Workloads:      wls,
				ReadyEndpoints: ready,
			})
		}
		sort.Slice(backends, func(i, j int) bool {
			if backends[i].Namespace != backends[j].Namespace {
				return backends[i].Namespace < backends[j].Namespace
			}
			if backends[i].Group != backends[j].Group {
				return backends[i].Group < backends[j].Group
			}
			if backends[i].Kind != backends[j].Kind {
				return backends[i].Kind < backends[j].Kind
			}
			if backends[i].ServiceName != backends[j].ServiceName {
				return backends[i].ServiceName < backends[j].ServiceName
			}
			if backends[i].Port != backends[j].Port {
				return backends[i].Port < backends[j].Port
			}
			return backends[i].Path < backends[j].Path
		})
		return backends
	}

	for _, entry := range snap.Entries {
		if strings.HasPrefix(strings.ToLower(entry.Name), "cm-acme-http-solver-") {
			continue
		}
		hasAnyTarget := false
		hasBusinessTarget := false
		for _, t := range entry.Targets {
			if t.NonServiceRef {
				continue
			}
			tNS := firstNonEmpty(t.ServiceNamespace, entry.Namespace)
			svcKey := tNS + "/" + t.ServiceName
			if externalNameResolvedHost[svcKey] != "" {
				hasAnyTarget = true
				hasBusinessTarget = true
				continue
			}
			for _, ref := range svcToWorkloads[svcKey] {
				hasAnyTarget = true
				if !platformMember[ref.Namespace+"/"+ref.Kind+"/"+ref.Name] {
					hasBusinessTarget = true
				}
			}
		}
		if isPlatformNamespace(entry.Namespace) && !hasBusinessTarget {
			continue
		}
		if hasAnyTarget && !hasBusinessTarget {
			continue
		}

		routeStatus := ""
		if entry.Group == "gateway.networking.k8s.io" || entry.Group == "route.openshift.io" {
			switch {
			case entry.Accepted:
				routeStatus = "accepted"
			case entry.Rejected:
				routeStatus = "rejected"
			default:
				routeStatus = "unknown"
			}
		}

		// Collect distinct normalized hosts (never collapse into +N hosts!).
		var distinctHosts []string
		hostSeen := make(map[string]bool, len(entry.Hosts))
		for _, rawH := range entry.Hosts {
			h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(rawH), "."))
			if h != "" && !hostSeen[h] {
				hostSeen[h] = true
				distinctHosts = append(distinctHosts, h)
			}
		}

		hasPerHostTargets := false
		for _, t := range entry.Targets {
			if strings.TrimSpace(t.Host) != "" {
				hasPerHostTargets = true
				break
			}
		}

		targetsHaveBusiness := func(targets []EntryTarget) bool {
			for _, t := range targets {
				if t.NonServiceRef {
					continue
				}
				tNS := firstNonEmpty(t.ServiceNamespace, entry.Namespace)
				svcKey := tNS + "/" + t.ServiceName
				if externalNameResolvedHost[svcKey] != "" {
					return true
				}
				for _, ref := range svcToWorkloads[svcKey] {
					if !platformMember[ref.Namespace+"/"+ref.Kind+"/"+ref.Name] {
						return true
					}
				}
			}
			return false
		}

		emitEntry := func(host string, hostTargets []EntryTarget) {
			if host != "" && host != "*" && !entry.Rejected && targetsHaveBusiness(hostTargets) {
				selfHostHasBusinessTarget[host] = true
			}
			backends := buildBackends(entry.Namespace, hostTargets)
			proto := ""
			firstTargetPort := 0
			for _, t := range hostTargets {
				if proto == "" && t.Protocol != "" {
					proto = t.Protocol
				}
				if firstTargetPort == 0 && t.Port > 0 {
					firstTargetPort = t.Port
				}
			}
			if proto == "" {
				switch {
				case entry.HasTLS:
					proto = "HTTPS"
				case entry.Kind == "Ingress" || entry.Kind == "Route" || entry.Kind == "HTTPProxy":
					proto = "HTTP"
				default:
					proto = protocolForPort(firstTargetPort, "")
				}
			}
			// Keep external listener port strictly separate from backend Service port:
			// only Ingress / OpenShift Route / HTTPProxy imply standard 80/443 external
			// ports; Gateway API / Traefik / VirtualService / Knative listener ports live
			// on the Gateway/EntryPoint rather than the route, so leave Port=0 (omitted)
			// while each backend retains its exact Service port.
			entryPort := 0
			if entry.Kind == "Ingress" || entry.Kind == "Route" || entry.Kind == "HTTPProxy" {
				if strings.EqualFold(proto, "HTTPS") {
					entryPort = 443
				} else {
					entryPort = 80
				}
			}
			entries = append(entries, EndpointEntry{
				Host:        host,
				Wildcard:    strings.HasPrefix(host, "*.") || host == "*",
				Port:        entryPort,
				Protocol:    proto,
				Kind:        entry.Kind,
				Group:       entry.Group,
				Namespace:   entry.Namespace,
				Name:        entry.Name,
				RouteStatus: routeStatus,
				Backends:    backends,
			})
		}

		if len(distinctHosts) > 0 {
			var hostlessTargets []EntryTarget
			if hasPerHostTargets {
				for _, t := range entry.Targets {
					if strings.TrimSpace(t.Host) == "" {
						hostlessTargets = append(hostlessTargets, t)
					}
				}
			}
			for _, h := range distinctHosts {
				var matchedTargets []EntryTarget
				if hasPerHostTargets {
					for _, t := range entry.Targets {
						th := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(t.Host), "."))
						if th == h {
							matchedTargets = append(matchedTargets, t)
						}
					}
					if len(matchedTargets) == 0 && len(hostlessTargets) > 0 {
						matchedTargets = hostlessTargets
					}
				} else {
					matchedTargets = entry.Targets
				}
				emitEntry(h, matchedTargets)
			}
			// Preserve hostless defaultBackend / catch-all targets alongside named host rules.
			if len(hostlessTargets) > 0 {
				emitEntry("", hostlessTargets)
			}
		} else if len(entry.Targets) > 0 {
			emitEntry("", entry.Targets)
		}
	}

	// Include LoadBalancer Services with assigned status.loadBalancer.ingress[].hostname / IP.
	for _, svc := range snap.Services {
		if svc.Type != "LoadBalancer" || len(svc.LoadBalancerIngress) == 0 {
			continue
		}
		svcKey := svc.Namespace + "/" + svc.Name
		wls := svcToWorkloads[svcKey]
		hasBusiness := false
		for _, ref := range wls {
			if !platformMember[ref.Namespace+"/"+ref.Kind+"/"+ref.Name] {
				hasBusiness = true
				break
			}
		}
		if isPlatformNamespace(svc.Namespace) && !hasBusiness {
			continue
		}
		if len(wls) > 0 && !hasBusiness {
			continue
		}
		// Emit one EndpointEntry per (loadBalancerIngressHost, servicePort) so multi-port
		// LoadBalancer Services expose all declared ports rather than only the first.
		var lbPorts []int
		seenPort := make(map[int]bool, len(svc.Ports))
		for _, sp := range svc.Ports {
			if sp.Port > 0 && !seenPort[sp.Port] {
				seenPort[sp.Port] = true
				lbPorts = append(lbPorts, sp.Port)
			}
		}
		if len(lbPorts) == 0 {
			lbPorts = []int{0}
		}
		var ready *int
		if svc.ReadyEndpoints != nil {
			v := *svc.ReadyEndpoints
			ready = &v
		}
		seenLB := map[string]bool{}
		for _, rawHost := range svc.LoadBalancerIngress {
			h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(rawHost), "."))
			if h == "" || seenLB[h] {
				continue
			}
			seenLB[h] = true
			for _, p := range lbPorts {
				var readyCopy *int
				if ready != nil {
					v := *ready
					readyCopy = &v
				}
				entries = append(entries, EndpointEntry{
					Host:      h,
					Port:      p,
					Protocol:  protocolForPort(p, ""),
					Kind:      "Service",
					Namespace: svc.Namespace,
					Name:      svc.Name,
					Backends: []EndpointBackend{{
						Namespace:      svc.Namespace,
						ServiceName:    svc.Name,
						Port:           p,
						Workloads:      append([]EndpointWorkloadRef(nil), wls...),
						ReadyEndpoints: readyCopy,
					}},
				})
			}
		}
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].Host != entries[j].Host {
			return entries[i].Host < entries[j].Host
		}
		if entries[i].Namespace != entries[j].Namespace {
			return entries[i].Namespace < entries[j].Namespace
		}
		if entries[i].Kind != entries[j].Kind {
			return entries[i].Kind < entries[j].Kind
		}
		if entries[i].Name != entries[j].Name {
			return entries[i].Name < entries[j].Name
		}
		return entries[i].Port < entries[j].Port
	})

	// ============================ 2. OUTBOUND ============================
	type outboundKey struct {
		host string
		port int
	}
	type outboundAcc struct {
		host      string
		port      int
		protocol  string
		hostScope string
		provider  string
		callers   map[string]*OutboundCaller
	}
	outboundMap := make(map[outboundKey]*outboundAcc)

	recordOutbound := func(host string, port int, proto, hostScope string, callerComp, callerNS, callerGroup, callerKind, evidence string, sources []string, obs *ObservedEdgeMetrics) {
		h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
		if h == "" {
			return
		}
		k := outboundKey{host: h, port: port}
		acc := outboundMap[k]
		if acc == nil {
			acc = &outboundAcc{
				host:      h,
				port:      port,
				protocol:  proto,
				hostScope: hostScope,
				provider:  externalServiceProvider(h),
				callers:   make(map[string]*OutboundCaller),
			}
			outboundMap[k] = acc
		}
		if acc.protocol == "" && proto != "" {
			acc.protocol = proto
		}
		if acc.hostScope == "" && hostScope != "" {
			acc.hostScope = hostScope
		}
		ck := callerNS + "/" + callerGroup + "/" + callerKind + "/" + callerComp
		caller := acc.callers[ck]
		if caller == nil {
			caller = &OutboundCaller{
				Component: callerComp,
				Namespace: callerNS,
				Group:     callerGroup,
				Kind:      callerKind,
				Evidence:  evidence,
			}
			acc.callers[ck] = caller
		}
		if caller.Evidence == "" && evidence != "" {
			caller.Evidence = evidence
		}
		for _, src := range sources {
			if src != "" {
				caller.Sources = appendUnique(caller.Sources, src)
			}
		}
		if obs != nil {
			if caller.Observed == nil {
				cp := *obs
				caller.Observed = &cp
			} else {
				caller.Observed.Connections += obs.Connections
				caller.Observed.RequestRate += obs.RequestRate
				caller.Observed.ErrorRate += obs.ErrorRate
				if obs.LatencyP95Ms > caller.Observed.LatencyP95Ms {
					caller.Observed.LatencyP95Ms = obs.LatencyP95Ms
				}
				caller.Observed.Health = observedFlowHealth(caller.Observed.RequestRate, caller.Observed.ErrorRate)
			}
		}
	}

	// Deterministic workload iteration order.
	sortedWorkloads := append([]WorkloadInput(nil), snap.Workloads...)
	sort.Slice(sortedWorkloads, func(i, j int) bool {
		if sortedWorkloads[i].Namespace != sortedWorkloads[j].Namespace {
			return sortedWorkloads[i].Namespace < sortedWorkloads[j].Namespace
		}
		if sortedWorkloads[i].Kind != sortedWorkloads[j].Kind {
			return sortedWorkloads[i].Kind < sortedWorkloads[j].Kind
		}
		return sortedWorkloads[i].Name < sortedWorkloads[j].Name
	})

	// Index workloads by GKN & name for KEDA and Flow attribution.
	workloadByGKN := make(map[string]WorkloadInput, len(sortedWorkloads))
	workloadByNSName := make(map[string]WorkloadInput, len(sortedWorkloads))
	ambiguousNSName := make(map[string]bool)
	for _, w := range sortedWorkloads {
		grp := workloadGroupForKind(w.Kind)
		workloadByGKN[grp+"/"+w.Kind+"/"+w.Namespace+"/"+w.Name] = w
		nk := w.Namespace + "/" + w.Name
		if prev, exists := workloadByNSName[nk]; exists && prev.Kind != w.Kind {
			ambiguousNSName[nk] = true
		} else {
			workloadByNSName[nk] = w
		}
	}

	referencedExternalNameSvcs := make(map[string]bool)
	for _, w := range sortedWorkloads {
		if isPlatformWorkload(w) {
			continue
		}
		candidates := extractHostCandidates(w, snap.ConfigMaps)
		for _, cand := range candidates {
			if svc, ok := resolveClusterServiceHost(cand.host, w.Namespace, svcByKey); ok {
				if svc.Namespace == "kube-system" && (svc.Name == "kube-dns" || svc.Name == "coredns") {
					continue
				}
				svcKey := svc.Namespace + "/" + svc.Name
				if extHost := externalNameResolvedHost[svcKey]; extHost != "" {
					referencedExternalNameSvcs[svcKey] = true
					scope, valid := classifyOutboundHost(extHost, true, selfHosts, clusterNS)
					if !valid {
						continue
					}
					port := firstNonZero(cand.port, firstPort(svc.Ports), defaultPortForScheme(cand.scheme))
					proto := protocolForPort(port, cand.scheme)
					srcs := []string{candidateSourceTag(cand), "external_name"}
					if _, matched, _ := matchServiceEntry(extHost, port, w.Namespace, snap.ServiceEntries); matched {
						srcs = append(srcs, "service_entry")
					}
					ev := fmt.Sprintf("%s -> ExternalName %s -> %s", formatCandidateSource(cand), svc.Name, extHost)
					recordOutbound(extHost, port, proto, scope, w.Name, w.Namespace, workloadGroupForKind(w.Kind), w.Kind, ev, srcs, nil)
				}
				continue
			}
			if hostMatchesEntryHosts(cand.host, selfHostHasBusinessTarget) {
				continue
			}
			isMountedCM := strings.HasPrefix(cand.envName, "ConfigMap ")
			isAnnotation := strings.HasPrefix(cand.envName, "Annotation ")
			isCmdOrArg := cand.envName == "arg" || cand.envName == "command"
			isEnv := !isMountedCM && !isAnnotation && !isCmdOrArg
			mountedKeyAllowsExternal := isMountedCM && cand.configKey != "" && envNameSignalsDependency(normalizeConfigKeyToEnvName(cand.configKey))
			allow := (isEnv && envNameSignalsDependency(cand.envName)) ||
				isAnnotation ||
				mountedKeyAllowsExternal ||
				((isMountedCM || isCmdOrArg) && isKnownExternalServiceHost(cand.host))
			if !allow {
				continue
			}
			// Tagged private DNS (.internal, .corp, .ec2.internal, .local) is allowed ONLY from
			// explicit ExternalName Services or dependency-named env vars.
			allowPrivateDNS := isEnv && envNameSignalsDependency(cand.envName)
			scope, valid := classifyOutboundHost(cand.host, allowPrivateDNS, selfHosts, clusterNS)
			if !valid {
				continue
			}
			port := firstNonZero(cand.port, defaultPortForScheme(cand.scheme))
			proto := protocolForPort(port, cand.scheme)
			srcs := []string{candidateSourceTag(cand)}
			if _, matched, _ := matchServiceEntry(cand.host, port, w.Namespace, snap.ServiceEntries); matched {
				srcs = append(srcs, "service_entry")
			}
			ev := fmt.Sprintf("%s -> %s", formatCandidateSource(cand), cand.host)
			recordOutbound(cand.host, port, proto, scope, w.Name, w.Namespace, workloadGroupForKind(w.Kind), w.Kind, ev, srcs, nil)
		}
	}

	// Standalone ExternalName Services in non-platform namespaces not already attributed to a workload.
	for _, svc := range snap.Services {
		if svc.Type != "ExternalName" || isPlatformNamespace(svc.Namespace) {
			continue
		}
		svcKey := svc.Namespace + "/" + svc.Name
		if referencedExternalNameSvcs[svcKey] {
			continue
		}
		extHost := externalNameResolvedHost[svcKey]
		if extHost == "" {
			continue
		}
		scope, valid := classifyOutboundHost(extHost, true, selfHosts, clusterNS)
		if !valid {
			continue
		}
		port := firstPort(svc.Ports)
		proto := protocolForPort(port, "")
		srcs := []string{"external_name"}
		if _, matched, _ := matchServiceEntry(extHost, port, svc.Namespace, snap.ServiceEntries); matched {
			srcs = append(srcs, "service_entry")
		}
		ev := fmt.Sprintf("ExternalName Service %s/%s -> %s", svc.Namespace, svc.Name, extHost)
		recordOutbound(extHost, port, proto, scope, svc.Name, svc.Namespace, "", "Service", ev, srcs, nil)
	}

	// KEDA consumer triggers pointing to explicit external addresses.
	for _, kt := range snap.KEDATriggers {
		if !IsAllowedKEDAConsumerTrigger(kt.TriggerType) || strings.TrimSpace(kt.Address) == "" {
			continue
		}
		w, ok := workloadByGKN[kt.TargetGroup+"/"+kt.TargetKind+"/"+kt.Namespace+"/"+kt.TargetName]
		if !ok || isPlatformWorkload(w) {
			continue
		}
		rawAddrs := []string{kt.Address}
		if !strings.Contains(kt.Address, "://") {
			rawAddrs = strings.Split(kt.Address, ",")
		}
		for _, rawAddr := range rawAddrs {
			host, port := parseTriggerAddress(rawAddr)
			if host == "" {
				continue
			}
			if _, inCluster := resolveClusterServiceHost(host, kt.Namespace, svcByKey); inCluster {
				continue
			}
			scope, valid := classifyOutboundHost(host, false, selfHosts, clusterNS)
			if !valid {
				continue
			}
			proto := protocolForPort(port, kt.TriggerType)
			ev := fmt.Sprintf("KEDA ScaledObject %s (%s) -> %s", kt.ScaledObjectName, kt.TriggerType, host)
			recordOutbound(host, port, proto, scope, w.Name, w.Namespace, workloadGroupForKind(w.Kind), w.Kind, ev, []string{"keda"}, nil)
		}
	}

	// Observed live external traffic (only present when caller opted in with includeTraffic=true).
	for _, f := range snap.Flows {
		if f.DirectionUnknown || f.LikelyOverlay || f.Port == 53 || strings.EqualFold(f.L7Protocol, "DNS") {
			continue
		}
		if f.DestKind != "External" {
			continue
		}
		host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(f.DestName), "."))
		if host == "" || host == "world" {
			continue
		}
		scope, valid := classifyOutboundHost(host, false, selfHosts, clusterNS)
		if !valid {
			continue
		}
		// Resolve source strictly to a real workload in this snapshot.
		srcComp, srcNS, srcGroup, srcKind := resolveFlowSourceCaller(f, workloadByGKN, workloadByNSName, ambiguousNSName, svcToWorkloads)
		if srcComp == "" || srcNS == "" {
			continue
		}
		if platformMember[srcNS+"/"+srcKind+"/"+srcComp] || isPlatformNamespace(srcNS) {
			continue
		}
		proto := f.L7Protocol
		if proto == "" {
			proto = protocolForPort(f.Port, f.Protocol)
		}
		if proto == "" {
			proto = strings.ToUpper(f.Protocol)
		}
		health := observedFlowHealth(f.RequestRate, f.ErrorRate)
		srcs := []string{"traffic"}
		if _, matched, _ := matchServiceEntry(host, f.Port, srcNS, snap.ServiceEntries); matched {
			srcs = append(srcs, "service_entry")
		}
		ev := fmt.Sprintf("Observed via %s", firstNonEmpty(snap.TrafficSource, "traffic"))
		recordOutbound(host, f.Port, proto, scope, srcComp, srcNS, srcGroup, srcKind, ev, srcs, &ObservedEdgeMetrics{
			Connections:  f.Connections,
			RequestRate:  f.RequestRate,
			ErrorRate:    f.ErrorRate,
			LatencyP95Ms: f.LatencyP95Ms,
			Health:       health,
		})
	}

	outbound := make([]OutboundEndpoint, 0, len(outboundMap))
	for _, acc := range outboundMap {
		callers := make([]OutboundCaller, 0, len(acc.callers))
		for _, c := range acc.callers {
			sort.Strings(c.Sources)
			callers = append(callers, *c)
		}
		sort.Slice(callers, func(i, j int) bool {
			if callers[i].Namespace != callers[j].Namespace {
				return callers[i].Namespace < callers[j].Namespace
			}
			if callers[i].Component != callers[j].Component {
				return callers[i].Component < callers[j].Component
			}
			if callers[i].Group != callers[j].Group {
				return callers[i].Group < callers[j].Group
			}
			return callers[i].Kind < callers[j].Kind
		})
		total := len(callers)
		truncated := false
		if total > maxOutboundCallers {
			callers = callers[:maxOutboundCallers]
			truncated = true
		}
		outbound = append(outbound, OutboundEndpoint{
			Host:         acc.host,
			Port:         acc.port,
			Protocol:     acc.protocol,
			HostScope:    acc.hostScope,
			Provider:     acc.provider,
			Callers:      callers,
			TotalCallers: total,
			Truncated:    truncated,
		})
	}
	sort.Slice(outbound, func(i, j int) bool {
		if outbound[i].Host != outbound[j].Host {
			return outbound[i].Host < outbound[j].Host
		}
		return outbound[i].Port < outbound[j].Port
	})

	// ============================ 3. CLOUD IDENTITIES ============================
	type cloudIDKey struct {
		kind       string
		namespace  string
		identifier string
		store      string
		storeKind  string
	}
	cloudIDMap := make(map[cloudIDKey]*CloudIdentityRef)
	addCloudID := func(kind, ns, identifier, store, storeKind, source string, wls ...EndpointWorkloadRef) {
		identifier = strings.TrimSpace(identifier)
		if kind == "" || identifier == "" {
			return
		}
		k := cloudIDKey{
			kind:       kind,
			namespace:  ns,
			identifier: identifier,
			store:      store,
			storeKind:  storeKind,
		}
		ref := cloudIDMap[k]
		if ref == nil {
			ref = &CloudIdentityRef{
				Kind:       kind,
				Identifier: identifier,
				Store:      store,
				StoreKind:  storeKind,
				Source:     source,
				Namespace:  ns,
			}
			cloudIDMap[k] = ref
		}
		for _, wl := range wls {
			if wl.Name == "" {
				continue
			}
			if !slices.Contains(ref.Workloads, wl) {
				ref.Workloads = append(ref.Workloads, wl)
			}
		}
	}

	// Build secret -> business workloads index for ExternalSecret mapping,
	// and scan workloads for SA annotations, Cloud SQL Auth Proxy, exact literal cloud env vars,
	// and uninspected opaque Secret workload count.
	secretToWorkloads := make(map[string][]EndpointWorkloadRef)
	uninspectedSecretWorkloads := 0

	for _, w := range sortedWorkloads {
		if isPlatformWorkload(w) {
			continue
		}
		wlRef := EndpointWorkloadRef{Group: workloadGroupForKind(w.Kind), Kind: w.Kind, Namespace: w.Namespace, Name: w.Name}

		// Record Secret references (names only, zero values!).
		seenSec := map[string]bool{}
		addSecRef := func(secName string) {
			if secName == "" || seenSec[secName] {
				return
			}
			seenSec[secName] = true
			sk := w.Namespace + "/" + secName
			if !slices.Contains(secretToWorkloads[sk], wlRef) {
				secretToWorkloads[sk] = append(secretToWorkloads[sk], wlRef)
			}
		}
		for _, ms := range w.MountedSecrets {
			addSecRef(ms)
		}

		// ServiceAccount IRSA & GKE Workload Identity annotations.
		// Skip defaulting to "default" when an Argo Rollout delegates its template via spec.workloadRef.
		saName := strings.TrimSpace(w.ServiceAccountName)
		if saName == "" && !w.UsesWorkloadRef {
			saName = "default"
		}
		if saName != "" {
			if anns := snap.ServiceAccountAnnotations[w.Namespace+"/"+saName]; len(anns) > 0 {
				saSource := fmt.Sprintf("ServiceAccount %s/%s", w.Namespace, saName)
				if roleARN := strings.TrimSpace(anns["eks.amazonaws.com/role-arn"]); roleARN != "" {
					addCloudID("aws_iam_role", w.Namespace, roleARN, "", "", saSource, wlRef)
				}
				if gcpSA := strings.TrimSpace(anns["iam.gke.io/gcp-service-account"]); gcpSA != "" {
					addCloudID("gcp_service_account", w.Namespace, gcpSA, "", "", saSource, wlRef)
				}
			}
		}

		hasOpaqueEndpointSecret := false
		for _, c := range w.Containers {
			if isInfraProxySidecar(c) {
				continue
			}

			// Cloud SQL Auth Proxy sidecar --instances=project:region:instance.
			if isCloudSQLProxyImage(c.Image) {
				for _, inst := range extractCloudSQLInstances(c.Command, c.Args) {
					if isValidCloudIdentityValue("gcp_cloud_sql", "", inst) {
						addCloudID("gcp_cloud_sql", w.Namespace, inst, "", "", "sidecar "+c.Name, wlRef)
					}
				}
			}

			explicitEnv := make(map[string]bool, len(c.Env))
			for _, e := range c.Env {
				explicitEnv[e.Name] = true
				if e.SecretRef != "" {
					addSecRef(e.SecretRef)
					if envNameSignalsOpaqueEndpoint(e.Name) {
						hasOpaqueEndpointSecret = true
					}
					// Strictly skip Secret-backed env vars for literal cloud identity extraction.
					continue
				}
				// Exact non-secret literal values of cloud resource env vars.
				if cidKind := cloudIdentityEnvKind(e.Name); cidKind != "" {
					val := strings.TrimSpace(e.Value)
					src := "env " + e.Name
					if val == "" && e.ConfigMapRef != "" && e.ConfigMapKey != "" {
						if cm := snap.ConfigMaps[w.Namespace+"/"+e.ConfigMapRef]; cm != nil {
							val = strings.TrimSpace(cm[e.ConfigMapKey])
							src = fmt.Sprintf("configmap %s/%s", e.ConfigMapRef, e.ConfigMapKey)
						}
					}
					if isValidCloudIdentityValue(cidKind, e.Name, val) {
						addCloudID(cidKind, w.Namespace, val, "", "", src, wlRef)
					}
				}
			}

			for _, ef := range c.EnvFromConfigMaps {
				cm := snap.ConfigMaps[w.Namespace+"/"+ef.Name]
				if len(cm) == 0 {
					continue
				}
				keys := make([]string, 0, len(cm))
				for k := range cm {
					keys = append(keys, k)
				}
				sort.Strings(keys)
				for _, k := range keys {
					effName := ef.Prefix + k
					if explicitEnv[effName] {
						continue
					}
					if cidKind := cloudIdentityEnvKind(effName); cidKind != "" {
						val := strings.TrimSpace(cm[k])
						if isValidCloudIdentityValue(cidKind, effName, val) {
							addCloudID(cidKind, w.Namespace, val, "", "", fmt.Sprintf("configmap %s/%s", ef.Name, k), wlRef)
						}
					}
				}
			}

			for _, ef := range c.EnvFromSecrets {
				addSecRef(ef.Name)
				esKeys := snap.ExternalSecretKeys[w.Namespace+"/"+ef.Name]
				if len(esKeys) == 0 {
					// Ordinary opaque K8s Secret imported via envFrom without ExternalSecret key metadata:
					// Radar never reads Secret data, so we cannot rule out hidden DB/API/endpoint env vars.
					hasOpaqueEndpointSecret = true
					continue
				}
				for _, k := range esKeys {
					effName := ef.Prefix + k
					if explicitEnv[effName] {
						continue
					}
					if envNameSignalsOpaqueEndpoint(effName) {
						hasOpaqueEndpointSecret = true
					}
				}
			}
		}

		if hasOpaqueEndpointSecret {
			uninspectedSecretWorkloads++
		}
	}

	// ExternalSecret remoteRef keys mapped to workloads referencing spec.target.name.
	for _, es := range snap.ExternalSecretRefs {
		wls := secretToWorkloads[es.Namespace+"/"+es.TargetSecretName]
		if isPlatformNamespace(es.Namespace) && len(wls) == 0 {
			continue
		}
		storeKind := strings.TrimSpace(es.SecretStoreKind)
		if storeKind == "" && es.SecretStoreName != "" {
			storeKind = "SecretStore"
		}
		src := fmt.Sprintf("ExternalSecret %s/%s", es.Namespace, es.Name)
		for _, rk := range es.RemoteKeys {
			addCloudID("external_secret_ref", es.Namespace, rk, es.SecretStoreName, storeKind, src, wls...)
		}
	}

	cloudIdentities := make([]CloudIdentityRef, 0, len(cloudIDMap))
	for _, ref := range cloudIDMap {
		sortWorkloadRefs(ref.Workloads)
		cloudIdentities = append(cloudIdentities, *ref)
	}
	sort.Slice(cloudIdentities, func(i, j int) bool {
		if cloudIdentities[i].Kind != cloudIdentities[j].Kind {
			return cloudIdentities[i].Kind < cloudIdentities[j].Kind
		}
		if cloudIdentities[i].Namespace != cloudIdentities[j].Namespace {
			return cloudIdentities[i].Namespace < cloudIdentities[j].Namespace
		}
		if cloudIdentities[i].Identifier != cloudIdentities[j].Identifier {
			return cloudIdentities[i].Identifier < cloudIdentities[j].Identifier
		}
		if cloudIdentities[i].StoreKind != cloudIdentities[j].StoreKind {
			return cloudIdentities[i].StoreKind < cloudIdentities[j].StoreKind
		}
		return cloudIdentities[i].Store < cloudIdentities[j].Store
	})

	// ============================ 4. DOMAINS ============================
	domains := make([]DomainSummary, 0, len(graph.Domains))
	for _, d := range graph.Domains {
		domains = append(domains, DomainSummary{
			ID:         d.ID,
			Name:       d.Name,
			Source:     d.Source,
			Status:     d.Status,
			Namespaces: append([]string(nil), d.Namespaces...),
			Counts:     d.Counts,
		})
	}

	// ============================ 5. COVERAGE ============================
	trafficStatus := snap.TrafficStatus
	if trafficStatus == "" && graph.Coverage != nil {
		trafficStatus = graph.Coverage.TrafficStatus
	}
	var partialReasons []string
	if len(snap.PartialReasons) > 0 {
		partialReasons = append([]string(nil), snap.PartialReasons...)
	}

	return &EndpointsResponse{
		Entries:         entries,
		Outbound:        outbound,
		CloudIdentities: cloudIdentities,
		Domains:         domains,
		Coverage: EndpointsCoverage{
			ServicesComplete:           !snap.ServicesUnavailable,
			WorkloadsComplete:          !snap.WorkloadsUnavailable,
			ServiceAccountsComplete:    !snap.ServiceAccountsUnavailable,
			TrafficStatus:              trafficStatus,
			UninspectedSecretWorkloads: uninspectedSecretWorkloads,
			PartialReasons:             partialReasons,
		},
		GeneratedAt: now,
	}
}

func sortWorkloadRefs(refs []EndpointWorkloadRef) {
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].Namespace != refs[j].Namespace {
			return refs[i].Namespace < refs[j].Namespace
		}
		if refs[i].Group != refs[j].Group {
			return refs[i].Group < refs[j].Group
		}
		if refs[i].Kind != refs[j].Kind {
			return refs[i].Kind < refs[j].Kind
		}
		return refs[i].Name < refs[j].Name
	})
}

func defaultPortForScheme(scheme string) int {
	switch strings.ToLower(strings.TrimSpace(scheme)) {
	case "https", "grpcs":
		return 443
	case "http":
		return 80
	case "postgres", "postgresql":
		return 5432
	case "mysql":
		return 3306
	case "redis", "rediss":
		return 6379
	case "mongodb", "mongodb+srv":
		return 27017
	case "amqp":
		return 5672
	case "amqps":
		return 5671
	case "kafka":
		return 9092
	default:
		return 0
	}
}

func candidateSourceTag(cand hostCandidate) string {
	switch {
	case strings.HasPrefix(cand.envName, "ConfigMap "):
		return "configmap"
	case strings.HasPrefix(cand.envName, "Annotation "):
		return "annotation"
	case cand.envName == "command":
		return "command"
	case cand.envName == "arg":
		return "arg"
	default:
		return "env"
	}
}

func formatCandidateSource(cand hostCandidate) string {
	switch {
	case strings.HasPrefix(cand.envName, "ConfigMap "):
		if cand.configKey != "" {
			return fmt.Sprintf("Mounted %s (%s)", cand.envName, cand.configKey)
		}
		return "Mounted " + cand.envName
	case strings.HasPrefix(cand.envName, "Annotation "):
		return cand.envName
	case cand.envName == "command":
		return "Container command"
	case cand.envName == "arg":
		return "Container arg"
	default:
		return "Env " + cand.envName
	}
}

func resolveFlowSourceCaller(
	f FlowInput,
	workloadByGKN map[string]WorkloadInput,
	workloadByNSName map[string]WorkloadInput,
	ambiguousNSName map[string]bool,
	svcToWorkloads map[string][]EndpointWorkloadRef,
) (comp, ns, group, kind string) {
	if f.SourceKind == "Host" || f.SourceKind == "External" || f.SourceNamespace == "" {
		return "", "", "", ""
	}
	ns = f.SourceNamespace
	lookup := func(wlKind, name string) (WorkloadInput, bool) {
		if name == "" {
			return WorkloadInput{}, false
		}
		if wlKind != "" {
			grp := workloadGroupForKind(wlKind)
			if w, ok := workloadByGKN[grp+"/"+wlKind+"/"+ns+"/"+name]; ok {
				return w, true
			}
		}
		nk := ns + "/" + name
		if !ambiguousNSName[nk] {
			if w, ok := workloadByNSName[nk]; ok {
				return w, true
			}
		}
		return WorkloadInput{}, false
	}
	if w, ok := lookup(f.SourceWorkloadKind, f.SourceWorkload); ok {
		return w.Name, w.Namespace, workloadGroupForKind(w.Kind), w.Kind
	}
	if w, ok := lookup(f.SourceWorkloadKind, f.SourceName); ok {
		return w.Name, w.Namespace, workloadGroupForKind(w.Kind), w.Kind
	}
	if f.SourceName != "" {
		if wls := svcToWorkloads[ns+"/"+f.SourceName]; len(wls) == 1 {
			return wls[0].Name, wls[0].Namespace, wls[0].Group, wls[0].Kind
		}
	}
	return "", "", "", ""
}

func isCloudSQLProxyImage(img string) bool {
	l := strings.ToLower(img)
	return strings.Contains(l, "cloud-sql-proxy") ||
		strings.Contains(l, "cloudsql-proxy") ||
		strings.Contains(l, "cloudsql-docker/gce-proxy")
}

// extractCloudSQLInstances parses Cloud SQL Auth Proxy v1 (-instances= / --instances=)
// and v2 positional project:region:instance arguments, stripping optional =tcp:... suffixes.
func extractCloudSQLInstances(command, args []string) []string {
	tokens := make([]string, 0, len(command)+len(args))
	tokens = append(tokens, command...)
	tokens = append(tokens, args...)

	var out []string
	seen := map[string]bool{}
	addInstances := func(raw string) {
		for _, part := range strings.Split(raw, ",") {
			p := strings.TrimSpace(part)
			if eq := strings.IndexByte(p, '='); eq > 0 {
				p = p[:eq]
			}
			p = strings.Trim(p, `"'`)
			if reCloudSQLInstance.MatchString(p) && !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}

	nextIsInstances := false
	for _, tok := range tokens {
		t := strings.TrimSpace(tok)
		if t == "" {
			continue
		}
		if nextIsInstances {
			nextIsInstances = false
			addInstances(t)
			continue
		}
		lower := strings.ToLower(t)
		switch {
		case lower == "--instances" || lower == "-instances":
			nextIsInstances = true
		case strings.HasPrefix(lower, "--instances="):
			addInstances(t[len("--instances="):])
		case strings.HasPrefix(lower, "-instances="):
			addInstances(t[len("-instances="):])
		case !strings.HasPrefix(t, "-"):
			// Cloud SQL Auth Proxy v2 accepts connection names as positional arguments.
			addInstances(t)
		}
	}
	return out
}

// cloudIdentityEnvKind maps exact non-secret cloud resource env var names to their
// CloudIdentityRef kind.
func cloudIdentityEnvKind(envName string) string {
	switch strings.ToUpper(strings.TrimSpace(envName)) {
	case "S3_BUCKET", "S3_BUCKET_NAME", "AWS_S3_BUCKET", "AWS_S3_BUCKET_NAME":
		return "aws_s3_bucket"
	case "SQS_QUEUE_URL", "SQS_QUEUE_NAME", "AWS_SQS_QUEUE_URL", "AWS_SQS_QUEUE_NAME":
		return "aws_sqs"
	case "SNS_TOPIC_ARN", "AWS_SNS_TOPIC_ARN":
		return "aws_sns"
	case "DYNAMODB_TABLE", "DYNAMODB_TABLE_NAME", "AWS_DYNAMODB_TABLE":
		return "aws_dynamodb"
	case "GCS_BUCKET", "GCS_BUCKET_NAME", "GOOGLE_CLOUD_STORAGE_BUCKET":
		return "gcp_gcs_bucket"
	case "PUBSUB_TOPIC", "PUBSUB_SUBSCRIPTION", "GCP_PUBSUB_TOPIC", "GOOGLE_PUBSUB_TOPIC":
		return "gcp_pubsub"
	default:
		return ""
	}
}

// isValidCloudIdentityValue enforces strict per-resource-type format allowlists
// so only well-formed, non-secret cloud resource identifiers are emitted.
// Rejects whitespace, '?', '#', '@', templates, known credential prefixes, and
// any string that fails its resource type's canonical format.
func isValidCloudIdentityValue(kind, envName, val string) bool {
	v := strings.TrimSpace(val)
	if v == "" || len(v) > 256 || strings.ContainsAny(v, " \t\r\n?#@\"'\\") {
		return false
	}
	if strings.Contains(v, "$(") || strings.Contains(v, "${") || strings.Contains(v, "{{") {
		return false
	}
	for _, pref := range []string{
		"AKIA", "ASIA", "sk_live_", "sk_test_", "ghp_", "gho_", "glpat-",
		"xoxb-", "xoxp-", "AIza", "-----BEGIN", "eyJ",
	} {
		if strings.HasPrefix(v, pref) {
			return false
		}
	}
	switch kind {
	case "aws_s3_bucket":
		return reS3BucketName.MatchString(v) && !strings.Contains(v, "..") && net.ParseIP(v) == nil
	case "aws_sqs":
		if strings.HasSuffix(strings.ToUpper(strings.TrimSpace(envName)), "_URL") {
			return reAWSSQSURL.MatchString(v)
		}
		if strings.Contains(v, "://") {
			return reAWSSQSURL.MatchString(v)
		}
		if strings.HasPrefix(v, "arn:") {
			return reAWSSQSARN.MatchString(v)
		}
		return reAWSSQSName.MatchString(v)
	case "aws_sns":
		if strings.HasPrefix(v, "arn:") {
			return reAWSSNSARN.MatchString(v)
		}
		return reAWSSNSName.MatchString(v)
	case "aws_dynamodb":
		if strings.HasPrefix(v, "arn:") {
			return reAWSDynamoARN.MatchString(v)
		}
		return reAWSDynamoTable.MatchString(v)
	case "gcp_gcs_bucket":
		if !reGCSBucketName.MatchString(v) || strings.Contains(v, "..") || net.ParseIP(v) != nil {
			return false
		}
		if !strings.Contains(v, ".") && len(v) > 63 {
			return false
		}
		return true
	case "gcp_pubsub":
		if strings.Contains(v, "/") {
			return reGCPPubSubPath.MatchString(v)
		}
		return reGCPPubSubName.MatchString(v)
	case "gcp_cloud_sql":
		return reCloudSQLInstance.MatchString(v)
	default:
		return false
	}
}

// envNameSignalsOpaqueEndpoint reports whether a Secret-backed env var name likely
// hides a database, broker, or API endpoint host/URL (as opposed to a pure password/API key).
func envNameSignalsOpaqueEndpoint(name string) bool {
	if isCredentialEnvName(name) || isBlockedDisplayEnvName(name) {
		return false
	}
	if envNameSignalsDependency(name) {
		return true
	}
	tech, genericDB := inferEnvDataTech(name)
	return tech != "" || genericDB
}
