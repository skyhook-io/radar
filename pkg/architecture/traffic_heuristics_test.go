package architecture

import (
	"strings"
	"testing"
)

func TestTrafficHeuristics_ObservedPortDatastoreAndWorkerRefinement(t *testing.T) {
	snap := Snapshot{
		Workloads: []WorkloadInput{
			// Custom private-image ClickHouse wrapper with NO declared ports in spec!
			{
				Kind: "Deployment", Namespace: "prod", Name: "analytics-store",
				PodLabels:  map[string]string{"app": "analytics-store"},
				Status:     "healthy",
				Containers: []ContainerInput{{Name: "store", Image: "123456789012.dkr.ecr.eu-central-1.amazonaws.com/astelia/store:v4"}},
			},
			// Worker that has a headless metrics Service (so static exposed=true!) and gets scraped by Prometheus.
			{
				Kind: "Deployment", Namespace: "prod", Name: "vuln-scanner",
				PodLabels:  map[string]string{"app": "vuln-scanner"},
				Status:     "healthy",
				Containers: []ContainerInput{{Name: "scanner", Image: "123456789012.dkr.ecr.eu-central-1.amazonaws.com/astelia/scanner:v2"}},
			},
			// Public API receiving live traffic directly from External / ingress-nginx (no K8s Ingress object).
			{
				Kind: "Deployment", Namespace: "prod", Name: "public-api",
				PodLabels:  map[string]string{"app": "public-api"},
				Status:     "healthy",
				Containers: []ContainerInput{{Name: "api", Image: "123456789012.dkr.ecr.eu-central-1.amazonaws.com/astelia/api:v3"}},
			},
			// Platform Prometheus scraper + ingress controller
			{
				Kind: "Deployment", Namespace: "monitoring", Name: "prometheus",
				Status:     "healthy",
				Containers: []ContainerInput{{Name: "prom", Image: "quay.io/prometheus/prometheus:v2.50"}},
			},
			{
				Kind: "Deployment", Namespace: "ingress-nginx", Name: "ingress-nginx-controller",
				Status:     "healthy",
				Containers: []ContainerInput{{Name: "ctrl", Image: "registry.k8s.io/ingress-nginx/controller:v1.15"}},
			},
		},
		Services: []ServiceInput{
			{Namespace: "prod", Name: "analytics-store", Selector: map[string]string{"app": "analytics-store"}, Ports: []ServicePortInput{{Port: 8123}}},
			{Namespace: "prod", Name: "vuln-scanner-metrics", Selector: map[string]string{"app": "vuln-scanner"}, Ports: []ServicePortInput{{Port: 9090}}},
			{Namespace: "prod", Name: "public-api", Selector: map[string]string{"app": "public-api"}, Ports: []ServicePortInput{{Port: 8080}}},
		},
		Flows: []FlowInput{
			// Prometheus scrapes vuln-scanner (platform caller — must NOT keep vuln-scanner as Service!)
			{SourceKind: "Workload", SourceNamespace: "monitoring", SourceWorkload: "prometheus", DestKind: "Workload", DestNamespace: "prod", DestWorkload: "vuln-scanner", Protocol: "http", Port: 9090, Connections: 50},
			// vuln-scanner writes to analytics-store on ClickHouse port 8123
			{SourceKind: "Workload", SourceNamespace: "prod", SourceWorkload: "vuln-scanner", DestKind: "Workload", DestNamespace: "prod", DestWorkload: "analytics-store", Protocol: "tcp", Port: 8123, Connections: 40},
			// ingress-nginx -> public-api -> analytics-store (8123)
			{SourceKind: "Workload", SourceNamespace: "ingress-nginx", SourceWorkload: "ingress-nginx-controller", DestKind: "Workload", DestNamespace: "prod", DestWorkload: "public-api", Protocol: "http", Port: 8080, Connections: 200},
			{SourceKind: "Workload", SourceNamespace: "prod", SourceWorkload: "public-api", DestKind: "Workload", DestNamespace: "prod", DestWorkload: "analytics-store", Protocol: "tcp", Port: 8123, Connections: 100},
		},
		TrafficSource: "hubble",
	}

	g := Build(snap)

	store := findNode(g, "analytics-store")
	if store == nil || store.Layer != LayerData || store.Tech != "clickhouse" {
		t.Fatalf("expected analytics-store promoted to clickhouse Data via observed port 8123, got %+v", store)
	}

	scanner := findNode(g, "vuln-scanner")
	if scanner == nil || scanner.Layer != LayerWorker {
		t.Fatalf("expected outbound-only vuln-scanner (despite metrics Service + Prometheus scrape) to become Worker, got %+v", scanner)
	}

	api := findNode(g, "public-api")
	if api == nil || api.Layer != LayerService {
		t.Fatalf("expected public-api to remain Service, got %+v", api)
	}
	hasEdgeBadge := false
	for _, b := range api.Badges {
		if b == "edge-entry" {
			hasEdgeBadge = true
		}
	}
	if !hasEdgeBadge {
		t.Fatalf("expected public-api receiving ingress-nginx traffic to get edge-entry badge, got badges=%v", api.Badges)
	}
}

func TestTrafficHeuristics_SplitsFlatProdNamespaceByCommunities(t *testing.T) {
	// Simulate a realistic flat "prod" namespace with 3 distinct business subsystems
	// (billing, search, auth) all living in one namespace without part-of / GitOps labels,
	// even with a light cross-link from a gateway!
	mkWl := func(name, img string) WorkloadInput {
		return WorkloadInput{
			Kind: "Deployment", Namespace: "prod", Name: name,
			PodLabels:  map[string]string{"app": name},
			Status:     "healthy",
			Containers: []ContainerInput{{Name: "app", Image: img}},
		}
	}
	mkSvc := func(name string, port int) ServiceInput {
		return ServiceInput{Namespace: "prod", Name: name, Selector: map[string]string{"app": name}, Ports: []ServicePortInput{{Port: port}}}
	}
	mkFlow := func(src, dst string, port int, conns int64) FlowInput {
		return FlowInput{
			SourceKind: "Workload", SourceNamespace: "prod", SourceWorkload: src,
			DestKind: "Workload", DestNamespace: "prod", DestWorkload: dst,
			Protocol: "tcp", Port: port, Connections: conns,
		}
	}

	ecr := "123456789012.dkr.ecr.us-east-1.amazonaws.com/acme/"
	snap := Snapshot{
		Workloads: []WorkloadInput{
			// Billing cluster (3)
			mkWl("billing-api", ecr+"billing-api:1"),
			mkWl("billing-worker", ecr+"billing-worker:1"),
			mkWl("billing-db", "postgres:16"),
			// Search cluster (3)
			mkWl("search-api", ecr+"search-api:1"),
			mkWl("search-indexer", ecr+"search-indexer:1"),
			mkWl("search-es", "elasticsearch:8"),
			// Auth cluster (3)
			mkWl("auth-api", ecr+"auth-api:1"),
			mkWl("auth-session", ecr+"auth-session:1"),
			mkWl("auth-redis", "redis:7"),
		},
		Services: []ServiceInput{
			mkSvc("billing-api", 8080), mkSvc("billing-worker", 8080), mkSvc("billing-db", 5432),
			mkSvc("search-api", 8080), mkSvc("search-indexer", 8080), mkSvc("search-es", 9200),
			mkSvc("auth-api", 8080), mkSvc("auth-session", 8080), mkSvc("auth-redis", 6379),
		},
		Flows: []FlowInput{
			// Billing tight traffic
			mkFlow("billing-api", "billing-worker", 8080, 120),
			mkFlow("billing-api", "billing-db", 5432, 300),
			mkFlow("billing-worker", "billing-db", 5432, 250),
			// Search tight traffic
			mkFlow("search-api", "search-indexer", 8080, 90),
			mkFlow("search-api", "search-es", 9200, 400),
			mkFlow("search-indexer", "search-es", 9200, 350),
			// Auth tight traffic
			mkFlow("auth-api", "auth-session", 8080, 200),
			mkFlow("auth-api", "auth-redis", 6379, 500),
			mkFlow("auth-session", "auth-redis", 6379, 450),
			// Light cross-subsystem call (billing-api checks auth-api)
			mkFlow("billing-api", "auth-api", 8080, 15),
		},
		TrafficSource: "hubble",
	}

	g := Build(snap)

	if len(g.Domains) != 3 {
		t.Fatalf("expected flat prod namespace to split into 3 dependency-community domains, got %d: %+v", len(g.Domains), g.Domains)
	}
	names := map[string]bool{}
	for _, d := range g.Domains {
		if d.Source != "dependency-community" {
			t.Fatalf("expected source=dependency-community, got %+v", d)
		}
		if !strings.Contains(d.Reason, "live traffic") {
			t.Fatalf("expected reason to mention live traffic, got %q", d.Reason)
		}
		names[d.Name] = true
	}
	for _, want := range []string{"billing", "search", "auth"} {
		if !names[want] {
			t.Fatalf("expected community domain %q, got %v", want, names)
		}
	}
}

func TestTrafficHeuristics_DoesNotOverSplitCohesiveBoutique(t *testing.T) {
	// Full 12-service Online Boutique topology in one namespace with dense hub overlap:
	// must NOT over-split into fake sub-domains!
	services := []string{
		"frontend", "adservice", "cartservice", "checkoutservice",
		"currencyservice", "emailservice", "paymentservice",
		"productcatalogservice", "recommendationservice", "shippingservice",
		"redis-cart", "loadgenerator",
	}
	var wls []WorkloadInput
	var svcs []ServiceInput
	for _, name := range services {
		img := "us-central1-docker.pkg.dev/online-boutique-ci/microservices-demo/" + name + ":v0.10.7"
		if name == "redis-cart" {
			img = "redis:alpine"
		}
		wls = append(wls, WorkloadInput{
			Kind: "Deployment", Namespace: "boutique", Name: name,
			PodLabels:  map[string]string{"app": name},
			Status:     "healthy",
			Containers: []ContainerInput{{Name: "server", Image: img}},
		})
		if name != "loadgenerator" {
			svcs = append(svcs, ServiceInput{Namespace: "boutique", Name: name, Selector: map[string]string{"app": name}, Ports: []ServicePortInput{{Port: 8080}}})
		}
	}
	mkF := func(s, d string, c int64) FlowInput {
		return FlowInput{
			SourceKind: "Workload", SourceNamespace: "boutique", SourceWorkload: s,
			DestKind: "Workload", DestNamespace: "boutique", DestWorkload: d,
			Protocol: "tcp", Port: 8080, Connections: c,
		}
	}
	flows := []FlowInput{
		mkF("loadgenerator", "frontend", 278),
		mkF("frontend", "adservice", 24),
		mkF("frontend", "cartservice", 31),
		mkF("frontend", "checkoutservice", 10),
		mkF("frontend", "currencyservice", 29),
		mkF("frontend", "productcatalogservice", 22),
		mkF("frontend", "recommendationservice", 25),
		mkF("frontend", "shippingservice", 21),
		mkF("checkoutservice", "cartservice", 12),
		mkF("checkoutservice", "currencyservice", 12),
		mkF("checkoutservice", "emailservice", 8),
		mkF("checkoutservice", "paymentservice", 8),
		mkF("checkoutservice", "productcatalogservice", 12),
		mkF("checkoutservice", "shippingservice", 12),
		mkF("recommendationservice", "productcatalogservice", 22),
		mkF("cartservice", "redis-cart", 49),
	}

	g := Build(Snapshot{Workloads: wls, Services: svcs, Flows: flows, TrafficSource: "hubble"})
	if len(g.Domains) != 1 || g.Domains[0].Name != "boutique" {
		t.Fatalf("cohesive Online Boutique should stay 1 unified domain, got %d: %+v", len(g.Domains), g.Domains)
	}
}
