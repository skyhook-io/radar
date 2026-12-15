package architecture

import (
	"fmt"
	"path"
	"strings"

	"github.com/skyhook-io/radar/pkg/packages"
)

// systemNamespacePatterns matches namespaces that host Kubernetes control plane,
// CNI, GitOps, observability, policy, or cluster-management machinery rather than
// user business workloads.
var systemNamespaceExact = map[string]bool{
	"kube-system":          true,
	"kube-public":          true,
	"kube-node-lease":      true,
	"kube-flannel":         true,
	"local-path-storage":   true,
	"amazon-metrics":       true,
	"amazon-cloudwatch":    true,
	"tigera-operator":      true,
	"calico-apiserver":     true,
	"cilium-secrets":       true,
	"projectsveltos":       true,
	"sveltos-registration": true,
	"platform-baseline":    true,
	"platform-guardrails":  true,
	"argocd":               true,
	"argo":                 true,
	"argo-rollouts":        true,
	"argo-events":          true,
	"cert-manager":         true,
	"keda":                 true,
	"velero":               true,
	"kserve":               true,
	"kuberay":              true,
	"kubeflow":             true,
	"knative-serving":      true,
	"knative-eventing":     true,
	"projectcontour":       true,
	"traefik":              true,
	"ingress-nginx":        true,
	"envoy-gateway-system": true,
	"istio-system":         true,
	"linkerd":              true,
	"caretta":              true,
	"trivy-system":         true,
	"kyverno":              true,
	"gatekeeper-system":    true,
	"external-secrets":     true,
	"vault":                true,
	"radar":                true,
	"radar-mimir":          true,
	"monitoring":           true,
	"observability":        true,
	"logging":              true,
	"prometheus":           true,
	"grafana":              true,
	"signoz":               true,
	"signoz-infra":         true,
	"datadog":              true,
	"groundcover":          true,
	"opentelemetry":        true,
	"jaeger":               true,
	"loki":                 true,
	"tempo":                true,
	"karpenter":            true,
	"metallb-system":       true,
	"longhorn-system":      true,
	"rook-ceph":            true,
	"openebs":              true,
}

func isPlatformNamespace(ns string) bool {
	n := strings.ToLower(strings.TrimSpace(ns))
	if n == "" {
		return false
	}
	if systemNamespaceExact[n] {
		return true
	}
	// Match well-known platform/infrastructure namespace prefixes rather than a
	// blanket "-system" suffix so business namespaces like "payments-system" stay visible.
	if strings.HasPrefix(n, "kube-") ||
		strings.HasPrefix(n, "istio-") ||
		strings.HasPrefix(n, "knative-") ||
		strings.HasPrefix(n, "flux-") ||
		strings.HasPrefix(n, "capi-") ||
		strings.HasPrefix(n, "capd-") ||
		strings.HasPrefix(n, "capz-") ||
		strings.HasPrefix(n, "capa-") ||
		strings.HasPrefix(n, "capg-") ||
		strings.HasPrefix(n, "cert-manager") ||
		strings.HasPrefix(n, "crossplane-") ||
		strings.HasPrefix(n, "kyverno") ||
		strings.HasPrefix(n, "gatekeeper-") ||
		strings.HasPrefix(n, "calico-") ||
		strings.HasPrefix(n, "cilium-") ||
		strings.HasPrefix(n, "tigera-") ||
		strings.HasPrefix(n, "envoy-gateway-") ||
		strings.HasPrefix(n, "gke-") ||
		strings.HasPrefix(n, "gmp-") ||
		strings.HasPrefix(n, "openshift-") ||
		strings.HasPrefix(n, "aks-") ||
		strings.HasPrefix(n, "amazon-") ||
		strings.HasPrefix(n, "aws-") ||
		strings.HasPrefix(n, "cnpg-") ||
		strings.HasPrefix(n, "velero") ||
		strings.HasPrefix(n, "keda") ||
		strings.HasPrefix(n, "external-secrets") ||
		strings.HasPrefix(n, "argocd") ||
		strings.HasPrefix(n, "argo-") ||
		strings.HasPrefix(n, "linkerd") ||
		strings.HasPrefix(n, "traefik") ||
		strings.HasPrefix(n, "contour") ||
		strings.HasPrefix(n, "kagent") ||
		strings.HasPrefix(n, "agent-sandbox") ||
		strings.HasPrefix(n, "projectsveltos") {
		return true
	}
	return false
}

// knownInfraImagePrefixes match well-known third-party cluster operators,
// controllers, CNI, observability, and platform machinery images.
var knownInfraImagePrefixes = []string{
	"registry.k8s.io/metrics-server/",
	"registry.k8s.io/ingress-nginx/",
	"registry.k8s.io/cluster-api/",
	"registry.k8s.io/coredns/",
	"registry.k8s.io/kube-",
	"registry.k8s.io/sig-storage/",
	"registry.k8s.io/jobset/",
	"registry.k8s.io/agent-sandbox/",
	"registry.k8s.io/autoscaling/",
	"registry.k8s.io/external-dns/",
	"registry.k8s.io/dns/",
	"k8s.gcr.io/metrics-server/",
	"k8s.gcr.io/ingress-nginx/",
	"k8s.gcr.io/coredns/",
	"gcr.io/k8s-staging-",
	"gcr.io/kubebuilder/",
	"gcr.io/knative-releases/",
	"quay.io/jetstack/",
	"quay.io/argoproj/",
	"quay.io/prometheus/",
	"quay.io/prometheus-operator/",
	"quay.io/thanos/",
	"quay.io/brancz/",
	"quay.io/cilium/",
	"quay.io/calico/",
	"quay.io/groundcover/",
	"quay.io/kiwigrid/",
	"xpkg.crossplane.io/",
	"ghcr.io/cloudnative-pg/cloudnative-pg",
	"ghcr.io/fluxcd/",
	"ghcr.io/kedacore/",
	"ghcr.io/open-telemetry/",
	"ghcr.io/kyverno/",
	"ghcr.io/external-secrets/",
	"ghcr.io/dexidp/",
	"ghcr.io/skyhook-io/radar",
	"docker.io/projectsveltos/",
	"docker.io/istio/",
	"docker.io/grafana/",
	"grafana/",
	"prom/",
	"amazon/aws-otel-collector",
	"602401143452.dkr.ecr.", // AWS EKS managed add-ons account
	"public.ecr.aws/eks/",
	"public.ecr.aws/aws-secrets-manager/",
	"public.ecr.aws/karpenter/",
	"datadog/",
	"gcr.io/datadoghq/",
	"kserve/kserve-controller",
	"signoz/",
}

// sidecarImageHints identify common sidecar containers that should not dictate
// the primary type or classification of an application pod (Coroot weighting pattern).
var sidecarImageHints = []string{
	"istio/proxyv2",
	"envoyproxy/envoy",
	"linkerd/proxy",
	"hashicorp/vault",
	"vault-agent",
	"cloud-sql-proxy",
	"cloudsql-proxy",
	"aws-xray-daemon",
	"otel/opentelemetry-collector",
	"datadog/agent",
	"fluent-bit",
	"promtail",
	"oauth2-proxy",
	"config-reloader",
	"configmap-reload",
	"git-sync",
	"kube-rbac-proxy",
}

type dataTechRule struct {
	tech     string
	tokens   []string
	ports    []int
	category string // database | cache | queue | search | storage
}

var dataTechRules = []dataTechRule{
	{tech: "postgres", tokens: []string{"postgres", "postgis", "timescaledb", "cockroach", "pgbouncer"}, ports: []int{5432}, category: "database"},
	{tech: "clickhouse", tokens: []string{"clickhouse"}, ports: []int{8123, 9000}, category: "database"},
	{tech: "mysql", tokens: []string{"mysql", "mariadb", "percona", "vitess"}, ports: []int{3306}, category: "database"},
	{tech: "mongodb", tokens: []string{"mongo"}, ports: []int{27017}, category: "database"},
	{tech: "cassandra", tokens: []string{"cassandra", "scylla"}, ports: []int{9042}, category: "database"},
	{tech: "redis", tokens: []string{"redis", "valkey", "dragonfly", "keydb"}, ports: []int{6379}, category: "cache"},
	{tech: "memcached", tokens: []string{"memcached"}, ports: []int{11211}, category: "cache"},
	{tech: "kafka", tokens: []string{"kafka", "redpanda", "strimzi/kafka", "zookeeper"}, ports: []int{9092}, category: "queue"},
	{tech: "rabbitmq", tokens: []string{"rabbitmq"}, ports: []int{5672}, category: "queue"},
	{tech: "nats", tokens: []string{"nats"}, ports: []int{4222}, category: "queue"},
	{tech: "elasticsearch", tokens: []string{"elasticsearch", "opensearch"}, ports: []int{9200}, category: "search"},
	{tech: "minio", tokens: []string{"minio"}, ports: []int{9000, 9001}, category: "storage"},
	{tech: "qdrant", tokens: []string{"qdrant", "milvus", "weaviate", "chroma"}, ports: []int{6333, 19530}, category: "database"},
	{tech: "influxdb", tokens: []string{"influxdb"}, ports: []int{8086}, category: "database"},
	{tech: "neo4j", tokens: []string{"neo4j"}, ports: []int{7687}, category: "database"},
}

// infraProxySidecarImageHints identify infrastructure mesh, logging, and reloader
// sidecars whose env/args should be ignored during dependency extraction. App-level
// native sidecars (e.g. cloud-sql-proxy, thanos-sidecar, storage plugins) are excluded
// here so their real upstream dependencies are still discovered.
var infraProxySidecarImageHints = []string{
	"istio/proxyv2",
	"envoyproxy/envoy",
	"linkerd/proxy",
	"aws-xray-daemon",
	"datadog/agent",
	"fluent-bit",
	"promtail",
	"config-reloader",
	"configmap-reload",
	"kube-rbac-proxy",
}

// isDatastoreTech reports whether tech is a recognized database/cache/queue/storage
// technology (used so datastores in platform namespaces like argocd-redis still
// participate in Secret-name and DB-env matching).
func isDatastoreTech(tech string) bool {
	if tech == "" {
		return false
	}
	for _, r := range dataTechRules {
		if r.tech == tech {
			return true
		}
	}
	return false
}

// isInfraProxySidecar returns true only for mesh/logging/reloader sidecars that
// should be skipped during connection and hint extraction.
func isInfraProxySidecar(c ContainerInput) bool {
	img := strings.ToLower(c.Image)
	name := strings.ToLower(c.Name)
	if name == "istio-proxy" || name == "envoy" || name == "linkerd-proxy" ||
		name == "kube-rbac-proxy" || strings.HasSuffix(name, "-reloader") {
		return true
	}
	for _, hint := range infraProxySidecarImageHints {
		if strings.Contains(img, hint) {
			return true
		}
	}
	return false
}

// isSidecarContainer returns true if a container is explicitly marked sidecar or
// runs a well-known sidecar proxy/reloader image.
func isSidecarContainer(c ContainerInput) bool {
	if c.IsSidecar {
		return true
	}
	img := strings.ToLower(c.Image)
	name := strings.ToLower(c.Name)
	if name == "istio-proxy" || name == "envoy" || name == "linkerd-proxy" ||
		name == "kube-rbac-proxy" || strings.HasSuffix(name, "-reloader") {
		return true
	}
	for _, hint := range sidecarImageHints {
		if strings.Contains(img, hint) {
			return true
		}
	}
	return false
}

// primaryContainer picks the highest-signal container in a workload (skipping sidecars).
func primaryContainer(containers []ContainerInput) (ContainerInput, bool) {
	if len(containers) == 0 {
		return ContainerInput{}, false
	}
	// Prefer a non-sidecar data container, then any non-sidecar container, else first.
	var firstNonSidecar *ContainerInput
	for i := range containers {
		c := containers[i]
		if isSidecarContainer(c) || c.IsInit {
			continue
		}
		if _, ok := matchDataImage(c.Image); ok {
			return c, true
		}
		if firstNonSidecar == nil {
			cp := c
			firstNonSidecar = &cp
		}
	}
	if firstNonSidecar != nil {
		return *firstNonSidecar, true
	}
	return containers[0], true
}

// parseImageParts splits an image into normalized registry, repo (without tag/digest), and short name.
func parseImageParts(image string) (registry, repo, shortName string) {
	v := strings.ToLower(strings.TrimSpace(image))
	if v == "" {
		return "", "", ""
	}
	if at := strings.Index(v, "@"); at >= 0 {
		v = v[:at]
	}
	slash := strings.LastIndex(v, "/")
	colon := strings.LastIndex(v, ":")
	if colon > slash {
		v = v[:colon]
	}
	parts := strings.Split(v, "/")
	if len(parts) == 1 {
		return "docker.io", "docker.io/library/" + parts[0], parts[0]
	}
	first := parts[0]
	if strings.Contains(first, ".") || strings.Contains(first, ":") || first == "localhost" {
		return first, v, parts[len(parts)-1]
	}
	return "docker.io", "docker.io/" + v, parts[len(parts)-1]
}

// isPrivateFirstPartyRegistry detects customer-private cloud or org registries,
// explicitly excluding public registries and AWS's managed EKS add-on account.
func isPrivateFirstPartyRegistry(registry, repo string, hasPullSecrets bool) (bool, string) {
	if registry == "" {
		return false, ""
	}
	// Public registries / AWS system add-on registries are never private by registry alone.
	switch registry {
	case "docker.io", "registry.k8s.io", "k8s.gcr.io", "quay.io", "public.ecr.aws", "mcr.microsoft.com", "xpkg.crossplane.io", "registry.istio.io":
		return false, ""
	}
	if strings.HasPrefix(registry, "602401143452.dkr.ecr.") {
		return false, ""
	}
	if strings.Contains(registry, ".dkr.ecr.") {
		return true, "private ECR registry"
	}
	if strings.HasSuffix(registry, "-docker.pkg.dev") {
		// Exclude Google-owned OSS demos / k8s-artifacts if needed? Actually online-boutique-ci is
		// a real app project in Artifact Registry, which IS the app in that cluster!
		if strings.Contains(repo, "/k8s-artifacts-prod/") || strings.Contains(repo, "/gke-release/") {
			return false, ""
		}
		return true, "Artifact Registry (" + registry + ")"
	}
	if strings.HasSuffix(registry, ".azurecr.io") {
		return true, "private ACR registry"
	}
	if strings.HasPrefix(registry, "gcr.io") {
		if strings.HasPrefix(repo, "gcr.io/knative-releases/") ||
			strings.HasPrefix(repo, "gcr.io/k8s-staging-") ||
			strings.HasPrefix(repo, "gcr.io/kubebuilder/") ||
			strings.HasPrefix(repo, "gcr.io/datadoghq/") ||
			strings.HasPrefix(repo, "gcr.io/google-containers/") ||
			strings.HasPrefix(repo, "gcr.io/google_containers/") ||
			strings.HasPrefix(repo, "gcr.io/distroless/") {
			return false, ""
		}
		return true, "GCR project registry"
	}
	if hasPullSecrets && registry != "ghcr.io" {
		return true, "private pull-secret registry (" + registry + ")"
	}
	if hasPullSecrets && registry == "ghcr.io" {
		return true, "private GHCR image (imagePullSecrets)"
	}
	return false, ""
}

func matchInfraImage(image string) (string, bool) {
	_, repo, _ := parseImageParts(image)
	if repo == "" {
		return "", false
	}
	raw := strings.ToLower(strings.TrimSpace(image))
	for _, prefix := range knownInfraImagePrefixes {
		if strings.HasPrefix(repo, prefix) || strings.HasPrefix(raw, prefix) {
			return strings.TrimSuffix(prefix, "/"), true
		}
	}
	return "", false
}

func matchDataImage(image string) (string, bool) {
	_, repo, short := parseImageParts(image)
	if short == "" {
		return "", false
	}
	// Do not confuse an operator controller image with the database itself.
	if strings.Contains(short, "operator") || strings.Contains(short, "controller") || strings.Contains(short, "exporter") {
		return "", false
	}
	for _, rule := range dataTechRules {
		for _, tok := range rule.tokens {
			if short == tok ||
				strings.HasPrefix(short, tok+"-") ||
				strings.HasSuffix(short, "-"+tok) ||
				strings.Contains(repo, "/"+tok+"/") ||
				strings.HasSuffix(repo, "/"+tok) {
				return rule.tech, true
			}
		}
	}
	return "", false
}

func matchDataPort(port int) (string, bool) {
	// Skip ambiguous 9000 unless paired with clickhouse/minio image or name.
	for _, rule := range dataTechRules {
		for _, p := range rule.ports {
			if p == port && port != 9000 {
				return rule.tech, true
			}
		}
	}
	return "", false
}

func isWorkerName(name string) bool {
	n := strings.ToLower(name)
	suffixes := []string{
		"-worker", "-workers", "-consumer", "-consumers", "-cron", "-cronjob",
		"-scheduler", "-processor", "-indexer", "-dispatcher", "-job", "-jobs",
		"-ingester", "-migrator", "-seeder", "-poller", "-syncer",
	}
	for _, s := range suffixes {
		if strings.HasSuffix(n, s) {
			return true
		}
	}
	return n == "loadgenerator" || n == "loadgen" || strings.HasPrefix(n, "loadgen-") || strings.HasSuffix(n, "-loadgen")
}

// classifyWorkload assigns a single architectural layer, optional tech tag,
// firstParty flag, and a one-sentence human-readable reason.
func classifyWorkload(
	w WorkloadInput,
	exposed bool,
	scraperNamespaces int,
	layerOverride Layer,
) (layer Layer, tech string, firstParty bool, reason string) {
	// 1. Explicit override (UI override or radar.skyhook.io/layer annotation).
	if layerOverride != "" {
		return layerOverride, detectTech(w), false, "Set explicitly by user override"
	}
	if ann := strings.ToLower(strings.TrimSpace(w.Annotations["radar.skyhook.io/layer"])); ann != "" {
		switch Layer(ann) {
		case LayerEntry, LayerService, LayerWorker, LayerData, LayerExternal, LayerPlatform:
			return Layer(ann), detectTech(w), false, fmt.Sprintf("Declared via annotation radar.skyhook.io/layer=%s", ann)
		}
	}

	primary, hasPrimary := primaryContainer(w.Containers)
	var registry, repo string
	if hasPrimary {
		registry, repo, _ = parseImageParts(primary.Image)
		fp, _ := isPrivateFirstPartyRegistry(registry, repo, len(w.ImagePullSecrets) > 0)
		firstParty = fp
	}

	// 2. System / platform namespaces.
	if isPlatformNamespace(w.Namespace) {
		return LayerPlatform, detectTech(w), firstParty, fmt.Sprintf("Runs in platform namespace %s", w.Namespace)
	}

	// 3. Radar's single-source-of-truth add-on classifier.
	chart := w.HelmChart
	if chart == "" {
		chart = w.Labels["helm.sh/chart"]
	}
	if addon, why := packages.ClassifyAddon(
		chart,
		w.Labels["app.kubernetes.io/name"],
		w.Labels["app.kubernetes.io/part-of"],
		w.Name,
		w.Labels["addonmanager.kubernetes.io/mode"],
		primary.Image,
	); addon {
		return LayerPlatform, detectTech(w), false, fmt.Sprintf("Platform add-on (%s)", why)
	}

	// 4. DaemonSet node agents (almost always CNI / log shippers / telemetry sensors).
	if w.Kind == "DaemonSet" {
		return LayerPlatform, detectTech(w), firstParty, "DaemonSet node agent"
	}

	// 4b. RBAC cluster-scoped operator/controller detection (catches custom internal
	// operators even in arbitrary namespaces with private images).
	if w.HasClusterOperatorRBAC {
		if w.ClusterOperatorRole != "" {
			return LayerPlatform, detectTech(w), firstParty, fmt.Sprintf("Holds cluster-wide controller RBAC (ClusterRole %s)", w.ClusterOperatorRole)
		}
		return LayerPlatform, detectTech(w), firstParty, "Holds cluster-wide controller permissions"
	}

	// 5. Known platform/operator image repositories.
	if hasPrimary {
		if matched, ok := matchInfraImage(primary.Image); ok {
			return LayerPlatform, detectTech(w), false, fmt.Sprintf("Uses platform image (%s)", matched)
		}
	}

	// 6. Live traffic fan-out scraper/collector signature (touches >=40% / >=3 namespaces).
	if scraperNamespaces >= 3 {
		return LayerPlatform, "monitoring", false, fmt.Sprintf("Scrapes or collects telemetry across %d namespaces", scraperNamespaces)
	}

	// 6b. Scheduled/batch Jobs and CronJobs are always Workers (e.g. clickhouse-backup
	// CronJob running a clickhouse image is a backup worker, not a datastore).
	fpNote := ""
	if firstParty {
		_, fpWhy := isPrivateFirstPartyRegistry(registry, repo, len(w.ImagePullSecrets) > 0)
		if fpWhy != "" {
			fpNote = " (" + fpWhy + ")"
		}
	}
	if w.Kind == "CronJob" || w.Kind == "Job" {
		return LayerWorker, "", firstParty, fmt.Sprintf("Scheduled or batch %s%s", w.Kind, fpNote)
	}

	// 7. Data / state tier (image match first, then data port on non-first-party workload).
	if hasPrimary {
		if dt, ok := matchDataImage(primary.Image); ok {
			return LayerData, dt, false, fmt.Sprintf("Runs %s datastore image", dt)
		}
	}
	if !firstParty {
		for _, c := range w.Containers {
			if isSidecarContainer(c) || c.IsInit {
				continue
			}
			for _, p := range c.Ports {
				if dt, ok := matchDataPort(p); ok {
					return LayerData, dt, false, fmt.Sprintf("Exposes %s port %d", dt, p)
				}
			}
		}
	}

	// 8. Worker / batch vs request-serving Business Service.
	if isWorkerName(w.Name) {
		return LayerWorker, "", firstParty, fmt.Sprintf("Background worker workload%s", fpNote)
	}
	if !exposed {
		if w.HasPVC && w.Kind == "StatefulSet" {
			return LayerData, "storage", firstParty, "StatefulSet with persistent storage"
		}
		return LayerWorker, "", firstParty, fmt.Sprintf("Unexposed background workload%s", fpNote)
	}
	return LayerService, "", firstParty, fmt.Sprintf("Request-serving workload%s", fpNote)
}

func detectTech(w WorkloadInput) string {
	if c, ok := primaryContainer(w.Containers); ok {
		if dt, ok := matchDataImage(c.Image); ok {
			return dt
		}
		_, _, short := parseImageParts(c.Image)
		switch {
		case strings.Contains(short, "nginx"):
			return "nginx"
		case strings.Contains(short, "envoy"):
			return "envoy"
		case strings.Contains(short, "grafana"):
			return "grafana"
		case strings.Contains(short, "prometheus"):
			return "prometheus"
		}
	}
	return ""
}

// cleanNamespacePrefix extracts a domain name from microservice-per-namespace naming
// like "radar-lt-checkout-api" -> ("radar-lt-checkout", true).
var roleNamespaceSuffixes = map[string]bool{
	"api": true, "web": true, "ui": true, "frontend": true, "backend": true,
	"worker": true, "workers": true, "cache": true, "db": true, "data": true,
	"consumer": true, "dispatcher": true, "gateway": true, "indexer": true,
	"processor": true, "scheduler": true, "webhook": true, "cron": true,
	"jobs": true, "service": true, "svc": true, "proxy": true, "ingress": true,
}

func splitRoleNamespace(ns string) (prefix string, ok bool) {
	idx := strings.LastIndex(ns, "-")
	if idx <= 0 || idx >= len(ns)-1 {
		return "", false
	}
	suffix := strings.ToLower(ns[idx+1:])
	if !roleNamespaceSuffixes[suffix] {
		return "", false
	}
	return ns[:idx], true
}

// matchGlobSimple supports simple "*" glob overrides like "argocd/*".
func matchOverride(overrides map[string]Layer, ns, kind, name string) Layer {
	if len(overrides) == 0 {
		return ""
	}
	candidates := []string{
		ns + "/" + kind + "/" + name,
		ns + "/" + name,
		name,
	}
	for _, c := range candidates {
		if l, ok := overrides[c]; ok {
			return l
		}
	}
	full := ns + "/" + name
	for pattern, l := range overrides {
		if strings.ContainsAny(pattern, "*?") {
			if ok, _ := path.Match(pattern, full); ok {
				return l
			}
		}
	}
	return ""
}
