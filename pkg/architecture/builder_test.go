package architecture

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func findNode(g *Graph, name string) *Node {
	for i := range g.Nodes {
		if g.Nodes[i].Name == name {
			return &g.Nodes[i]
		}
	}
	return nil
}

func findEdge(g *Graph, srcName, dstName string) *Edge {
	byID := map[string]Node{}
	for _, n := range g.Nodes {
		byID[n.ID] = n
	}
	for i := range g.Edges {
		e := &g.Edges[i]
		if byID[e.Source].Name == srcName && byID[e.Target].Name == dstName {
			return e
		}
	}
	return nil
}

func TestBuild_StaticBoutiqueInference(t *testing.T) {
	snap := Snapshot{
		Workloads: []WorkloadInput{
			{
				Kind: "Deployment", Namespace: "boutique", Name: "loadgenerator",
				PodLabels: map[string]string{"app": "loadgenerator"},
				Status:    "healthy",
				Containers: []ContainerInput{{
					Name:  "main",
					Image: "us-central1-docker.pkg.dev/online-boutique-ci/microservices-demo/loadgenerator:v0.10.7",
					Env:   []EnvInput{{Name: "FRONTEND_ADDR", Value: "frontend:80"}},
				}},
			},
			{
				Kind: "Deployment", Namespace: "boutique", Name: "frontend",
				PodLabels: map[string]string{"app": "frontend"},
				Status:    "healthy",
				Containers: []ContainerInput{{
					Name:  "server",
					Image: "us-central1-docker.pkg.dev/online-boutique-ci/microservices-demo/frontend:v0.10.7",
					Env: []EnvInput{
						{Name: "CART_SERVICE_ADDR", Value: "cartservice:7070"},
						{Name: "CHECKOUT_SERVICE_ADDR", Value: "checkoutservice:5050"},
					},
				}},
			},
			{
				Kind: "Deployment", Namespace: "boutique", Name: "cartservice",
				PodLabels: map[string]string{"app": "cartservice"},
				Status:    "healthy",
				Containers: []ContainerInput{{
					Name:  "server",
					Image: "us-central1-docker.pkg.dev/online-boutique-ci/microservices-demo/cartservice:v0.10.7",
					Env:   []EnvInput{{Name: "REDIS_ADDR", Value: "redis-cart:6379"}},
				}},
			},
			{
				Kind: "Deployment", Namespace: "boutique", Name: "checkoutservice",
				PodLabels: map[string]string{"app": "checkoutservice"},
				Status:    "healthy",
				Containers: []ContainerInput{{
					Name:  "server",
					Image: "us-central1-docker.pkg.dev/online-boutique-ci/microservices-demo/checkoutservice:v0.10.7",
					Env:   []EnvInput{{Name: "CART_SERVICE_ADDR", Value: "cartservice:7070"}},
				}},
			},
			{
				Kind: "Deployment", Namespace: "boutique", Name: "redis-cart",
				PodLabels: map[string]string{"app": "redis-cart"},
				Status:    "healthy",
				Containers: []ContainerInput{{
					Name:  "redis",
					Image: "redis:alpine",
					Ports: []int{6379},
				}},
			},
		},
		Services: []ServiceInput{
			{Namespace: "boutique", Name: "frontend", Selector: map[string]string{"app": "frontend"}, Ports: []ServicePortInput{{Port: 80}}},
			{Namespace: "boutique", Name: "cartservice", Selector: map[string]string{"app": "cartservice"}, Ports: []ServicePortInput{{Port: 7070}}},
			{Namespace: "boutique", Name: "checkoutservice", Selector: map[string]string{"app": "checkoutservice"}, Ports: []ServicePortInput{{Port: 5050}}},
			{Namespace: "boutique", Name: "redis-cart", Selector: map[string]string{"app": "redis-cart"}, Ports: []ServicePortInput{{Port: 6379}}},
		},
	}

	g := Build(snap)

	if n := findNode(g, "loadgenerator"); n == nil || n.Layer != LayerWorker {
		t.Fatalf("expected loadgenerator in worker layer, got %+v", n)
	}
	if n := findNode(g, "frontend"); n == nil || n.Layer != LayerService || !strings.Contains(n.Reason, "Artifact Registry") {
		t.Fatalf("expected frontend as first-party service, got %+v", n)
	}
	if n := findNode(g, "redis-cart"); n == nil || n.Layer != LayerData || n.Tech != "redis" {
		t.Fatalf("expected redis-cart as redis data node, got %+v", n)
	}
	if e := findEdge(g, "loadgenerator", "frontend"); e == nil || e.Kind != EdgeInferred {
		t.Fatalf("expected inferred edge loadgenerator -> frontend, got %+v", e)
	}
	if e := findEdge(g, "cartservice", "redis-cart"); e == nil || e.Kind != EdgeInferred || e.Protocol != "Redis" {
		t.Fatalf("expected inferred Redis edge cartservice -> redis-cart, got %+v", e)
	}
	if e := findEdge(g, "checkoutservice", "cartservice"); e == nil {
		t.Fatalf("expected checkoutservice -> cartservice edge")
	}
}

func TestBuild_RadarSelfHosted_IngressDBAndExternal(t *testing.T) {
	snap := Snapshot{
		Entries: []EntryInput{{
			Kind: "Ingress", Namespace: "radar-self-hosted", Name: "radar-hub",
			Hosts:   []string{"acme.radarhq.io"},
			Targets: []EntryTarget{{ServiceName: "radar-hub-web", Port: 80, Path: "/"}},
			Status:  "healthy",
		}},
		Workloads: []WorkloadInput{
			{
				Kind: "Deployment", Namespace: "radar-self-hosted", Name: "radar-hub-web",
				PodLabels: map[string]string{"app.kubernetes.io/component": "web"},
				Status:    "healthy",
				Containers: []ContainerInput{{
					Name:  "web",
					Image: "782091842160.dkr.ecr.us-east-1.amazonaws.com/radar-hub-web:acme-test-3",
					Env:   []EnvInput{{Name: "HUB_UPSTREAM", Value: "http://radar-hub-hub.radar-self-hosted.svc.cluster.local:8080"}},
				}},
			},
			{
				Kind: "Deployment", Namespace: "radar-self-hosted", Name: "radar-hub-hub",
				PodLabels: map[string]string{"app.kubernetes.io/component": "hub"},
				Status:    "healthy",
				Containers: []ContainerInput{{
					Name:  "hub",
					Image: "782091842160.dkr.ecr.us-east-1.amazonaws.com/radar-hub:acme-test-2",
					Env: []EnvInput{
						{Name: "HUB_DB_DSN", SecretRef: "radar-hub-secrets", SecretKey: "dsn"},
						{Name: "RADAR_HUB_OIDC_ISSUER", Value: "https://dev-kzms0barerqjrb4o.us.auth0.com/"},
						// Display URLs must NOT become external nodes!
						{Name: "RADAR_HUB_BRAND_DOCS_URL", Value: "https://acme.example/docs"},
						{Name: "HUB_FRONTEND_URL", Value: "https://acme.radarhq.io"},
					},
				}},
			},
			{
				Kind: "Deployment", Namespace: "radar-self-hosted", Name: "radar-hub-postgres",
				PodLabels: map[string]string{"app": "radar-hub-postgres"},
				Status:    "healthy",
				Containers: []ContainerInput{{
					Name:  "postgres",
					Image: "postgres:17-alpine",
					Ports: []int{5432},
				}},
			},
		},
		Services: []ServiceInput{
			{Namespace: "radar-self-hosted", Name: "radar-hub-web", Selector: map[string]string{"app.kubernetes.io/component": "web"}, Ports: []ServicePortInput{{Port: 80}}},
			{Namespace: "radar-self-hosted", Name: "radar-hub-hub", Selector: map[string]string{"app.kubernetes.io/component": "hub"}, Ports: []ServicePortInput{{Port: 8080}}},
			{Namespace: "radar-self-hosted", Name: "radar-hub-postgres", Selector: map[string]string{"app": "radar-hub-postgres"}, Ports: []ServicePortInput{{Port: 5432}}},
		},
	}

	g := Build(snap)

	if e := findEdge(g, "acme.radarhq.io", "radar-hub-web"); e == nil || e.Kind != EdgeConfig {
		t.Fatalf("expected config edge acme.radarhq.io -> radar-hub-web, got %+v", e)
	}
	if e := findEdge(g, "radar-hub-web", "radar-hub-hub"); e == nil || e.Kind != EdgeInferred {
		t.Fatalf("expected inferred edge radar-hub-web -> radar-hub-hub, got %+v", e)
	}
	if e := findEdge(g, "radar-hub-hub", "radar-hub-postgres"); e == nil || e.Kind != EdgeInferred {
		t.Fatalf("expected inferred DB edge radar-hub-hub -> radar-hub-postgres, got %+v", e)
	}
	if e := findEdge(g, "radar-hub-hub", "Auth0"); e == nil || e.Kind != EdgeInferred {
		t.Fatalf("expected inferred external Auth0 edge, got %+v", e)
	}
	if n := findNode(g, "acme.example"); n != nil {
		t.Fatalf("display URL acme.example should not become an external node")
	}
}

func TestBuild_VersionCollapse_OperatorCR_LeafPropagation_AndContraction(t *testing.T) {
	snap := Snapshot{
		OperatorCRs: []OperatorCRInput{{
			Group: "postgresql.cnpg.io", Kind: "Cluster", Namespace: "shop", Name: "orders",
			Tech: "postgres", Instances: 2, ReadyInstances: 2, Status: "healthy",
			AssociatedNames: []string{"orders-pooler-rw"},
		}},
		Workloads: []WorkloadInput{
			// Versioned siblings behind Service/reviews -> collapse into 1 node
			{Kind: "Deployment", Namespace: "shop", Name: "reviews-v1", PodLabels: map[string]string{"app": "reviews", "version": "v1"}, Status: "healthy", Containers: []ContainerInput{{Name: "reviews", Image: "782091842160.dkr.ecr.us-east-1.amazonaws.com/reviews:1"}}},
			{Kind: "Deployment", Namespace: "shop", Name: "reviews-v2", PodLabels: map[string]string{"app": "reviews", "version": "v2"}, Status: "healthy", Containers: []ContainerInput{{Name: "reviews", Image: "782091842160.dkr.ecr.us-east-1.amazonaws.com/reviews:2"}}},
			// CNPG pooler collapses into orders CR
			{Kind: "Deployment", Namespace: "shop", Name: "orders-pooler-rw", Status: "healthy", Containers: []ContainerInput{{Name: "pgbouncer", Image: "ghcr.io/cloudnative-pg/pgbouncer:1.25"}}},
			// Platform proxy between productpage and reviews -> should contract!
			{Kind: "Deployment", Namespace: "shop", Name: "productpage", PodLabels: map[string]string{"app": "productpage"}, Status: "healthy", Containers: []ContainerInput{{Name: "web", Image: "782091842160.dkr.ecr.us-east-1.amazonaws.com/productpage:1"}}},
			{Kind: "Deployment", Namespace: "istio-system", Name: "istio-waypoint", Status: "healthy", Containers: []ContainerInput{{Name: "envoy", Image: "docker.io/istio/proxyv2:1.24"}}},
			// Platform workload calling a Redis in a normal namespace -> leaf propagation folds helper-redis into platform!
			{Kind: "Deployment", Namespace: "tools", Name: "argocd-server", Labels: map[string]string{"helm.sh/chart": "argo-cd-5.0"}, Status: "healthy", Containers: []ContainerInput{{Name: "server", Image: "quay.io/argoproj/argocd:v3.0"}}},
			{Kind: "Deployment", Namespace: "tools", Name: "helper-redis", Status: "healthy", Containers: []ContainerInput{{Name: "redis", Image: "redis:7-alpine", Ports: []int{6379}}}},
		},
		Services: []ServiceInput{
			{Namespace: "shop", Name: "reviews", Selector: map[string]string{"app": "reviews"}, Ports: []ServicePortInput{{Port: 9080}}},
			{Namespace: "shop", Name: "productpage", Selector: map[string]string{"app": "productpage"}, Ports: []ServicePortInput{{Port: 9080}}},
			{Namespace: "shop", Name: "orders-rw", Ports: []ServicePortInput{{Port: 5432}}},
		},
		Flows: []FlowInput{
			{SourceKind: "Workload", SourceNamespace: "shop", SourceWorkload: "productpage", DestKind: "Workload", DestNamespace: "istio-system", DestWorkload: "istio-waypoint", Protocol: "http", Port: 80, Connections: 10},
			{SourceKind: "Workload", SourceNamespace: "istio-system", SourceWorkload: "istio-waypoint", DestKind: "Workload", DestNamespace: "shop", DestWorkload: "reviews-v1", Protocol: "http", Port: 9080, Connections: 10},
			{SourceKind: "Workload", SourceNamespace: "shop", SourceWorkload: "reviews-v2", DestKind: "Service", DestNamespace: "shop", DestName: "orders-rw", Protocol: "tcp", Port: 5432, Connections: 5},
			{SourceKind: "Workload", SourceNamespace: "tools", SourceWorkload: "argocd-server", DestKind: "Workload", DestNamespace: "tools", DestWorkload: "helper-redis", Protocol: "tcp", Port: 6379, Connections: 20},
		},
		TrafficSource: "istio",
	}

	g := Build(snap)

	reviews := findNode(g, "reviews")
	if reviews == nil || len(reviews.Members) != 2 {
		t.Fatalf("expected collapsed reviews node with 2 members, got %+v", reviews)
	}
	orders := findNode(g, "orders")
	if orders == nil || orders.Layer != LayerData || len(orders.Members) != 2 {
		t.Fatalf("expected CNPG orders data node with pooler collapsed (2 members), got %+v", orders)
	}
	helperRedis := findNode(g, "helper-redis")
	if helperRedis == nil || helperRedis.Layer != LayerPlatform {
		t.Fatalf("expected helper-redis to inherit platform layer from argocd-server, got %+v", helperRedis)
	}
	// Transitive contraction across istio-waypoint!
	contracted := findEdge(g, "productpage", "reviews")
	if contracted == nil || !contracted.Contracted || len(contracted.Via) != 1 || contracted.Via[0] != "istio-waypoint" {
		t.Fatalf("expected contracted edge productpage -> reviews via istio-waypoint, got %+v", contracted)
	}
	// Direct observed edge from reviews-v2 to orders-rw -> reviews -> orders
	if e := findEdge(g, "reviews", "orders"); e == nil || e.Kind != EdgeObserved {
		t.Fatalf("expected observed edge reviews -> orders, got %+v", e)
	}
}

func TestBuild_RoleNamespacePrefixFolding(t *testing.T) {
	snap := Snapshot{
		Workloads: []WorkloadInput{
			{Kind: "Deployment", Namespace: "radar-lt-checkout-api", Name: "checkout-api", Status: "healthy", Containers: []ContainerInput{{Name: "api", Image: "nginx"}}},
			{Kind: "Deployment", Namespace: "radar-lt-checkout-worker", Name: "checkout-worker", Status: "healthy", Containers: []ContainerInput{{Name: "w", Image: "busybox"}}},
			{Kind: "Deployment", Namespace: "radar-lt-checkout-cache", Name: "checkout-cache", Status: "healthy", Containers: []ContainerInput{{Name: "r", Image: "redis:7"}}},
		},
	}

	g := Build(snap)
	if len(g.Domains) != 1 || g.Domains[0].Name != "radar-lt-checkout" || g.Domains[0].Source != "namespace-prefix" {
		t.Fatalf("expected 1 folded domain 'radar-lt-checkout', got %+v", g.Domains)
	}
}

func TestBuild_RealClusterRegressions(t *testing.T) {
	snap := Snapshot{
		// 1. Two sibling CNPG clusters where orders-pooler has PGHOST: must NOT infer orders -> payments.
		OperatorCRs: []OperatorCRInput{
			{Group: "postgresql.cnpg.io", Kind: "Cluster", Namespace: "cnpg", Name: "orders", Tech: "postgres", Instances: 2, ReadyInstances: 2, Status: "healthy", AssociatedNames: []string{"orders-pooler-rw"}},
			{Group: "postgresql.cnpg.io", Kind: "Cluster", Namespace: "cnpg", Name: "payments", Tech: "postgres", Instances: 1, ReadyInstances: 1, Status: "healthy"},
		},
		// 2. Cross-namespace part-of unites into 1 domain.
		// 3. Same-namespace Entry + Data absorb into connected Helm domain.
		Entries: []EntryInput{{
			Kind: "Ingress", Namespace: "self-hosted", Name: "hub-ing",
			Hosts: []string{"hub.acme.io"}, Targets: []EntryTarget{{ServiceName: "hub-web", Port: 80}}, Status: "healthy",
		}},
		Workloads: []WorkloadInput{
			{Kind: "Deployment", Namespace: "cnpg", Name: "orders-pooler-rw", Status: "healthy", Containers: []ContainerInput{{Name: "pgbouncer", Image: "ghcr.io/cloudnative-pg/pgbouncer:1.25", Env: []EnvInput{{Name: "PGHOST", Value: "orders-rw"}}}}},
			{Kind: "Deployment", Namespace: "ml-a", Name: "trainer", Labels: map[string]string{"app.kubernetes.io/part-of": "northstar"}, Status: "healthy", Containers: []ContainerInput{{Name: "app", Image: "python:3.12"}}},
			{Kind: "Deployment", Namespace: "ml-b", Name: "scorer", Labels: map[string]string{"app.kubernetes.io/part-of": "northstar"}, Status: "healthy", Containers: []ContainerInput{{Name: "app", Image: "python:3.12"}}},
			{Kind: "Deployment", Namespace: "self-hosted", Name: "hub-web", ManagedBy: "Helm/radar-hub", PodLabels: map[string]string{"app": "hub-web"}, Status: "healthy", Containers: []ContainerInput{{Name: "web", Image: "nginx", Env: []EnvInput{{Name: "API_URL", Value: "http://hub-api:8080"}}}}},
			{Kind: "Deployment", Namespace: "self-hosted", Name: "hub-api", ManagedBy: "Helm/radar-hub", PodLabels: map[string]string{"app": "hub-api"}, Status: "healthy", Containers: []ContainerInput{{Name: "api", Image: "golang", Env: []EnvInput{{Name: "DB_DSN", SecretRef: "db-sec"}}}}},
			{Kind: "Deployment", Namespace: "self-hosted", Name: "hub-db", PodLabels: map[string]string{"app": "hub-db"}, Status: "healthy", Containers: []ContainerInput{{Name: "pg", Image: "postgres:17", Ports: []int{5432}}}},
		},
		Services: []ServiceInput{
			{Namespace: "self-hosted", Name: "hub-web", Selector: map[string]string{"app": "hub-web"}, Ports: []ServicePortInput{{Port: 80}}},
			{Namespace: "self-hosted", Name: "hub-api", Selector: map[string]string{"app": "hub-api"}, Ports: []ServicePortInput{{Port: 8080}}},
			{Namespace: "self-hosted", Name: "hub-db", Selector: map[string]string{"app": "hub-db"}, Ports: []ServicePortInput{{Port: 5432}}},
		},
	}

	g := Build(snap)
	if e := findEdge(g, "orders", "payments"); e != nil {
		t.Fatalf("CNPG pooler PGHOST must not infer sibling DB edge orders -> payments, got %+v", e)
	}
	northstarCount := 0
	var hubDom *Domain
	for i := range g.Domains {
		if g.Domains[i].Name == "northstar" {
			northstarCount++
			if len(g.Domains[i].Namespaces) != 2 {
				t.Fatalf("expected northstar to span 2 namespaces, got %+v", g.Domains[i])
			}
		}
		if g.Domains[i].Name == "radar-hub" {
			hubDom = &g.Domains[i]
		}
	}
	if northstarCount != 1 {
		t.Fatalf("expected 1 unified northstar domain, got %d", northstarCount)
	}
	if hubDom == nil || len(hubDom.NodeIDs) != 4 {
		t.Fatalf("expected radar-hub to absorb Ingress + Postgres (4 total nodes), got %+v", hubDom)
	}
}

func TestBuild_RealWorldEKSAndGKERegressions(t *testing.T) {
	snap := Snapshot{
		Entries: []EntryInput{
			// 3 Ingresses sharing app.prod.skyhook.io -> must collapse into ONE Entry card.
			{Kind: "Ingress", Namespace: "prod", Name: "billing", Hosts: []string{"app.prod.skyhook.io"}, Targets: []EntryTarget{{ServiceName: "billing", Port: 80}}, Status: "healthy"},
			{Kind: "Ingress", Namespace: "prod", Name: "deployments", Hosts: []string{"app.prod.skyhook.io"}, Targets: []EntryTarget{{ServiceName: "deployments", Port: 80}}, Status: "healthy"},
			{Kind: "Ingress", Namespace: "prod", Name: "vcs", Hosts: []string{"app.prod.skyhook.io"}, Targets: []EntryTarget{{ServiceName: "vcs", Port: 80}}, Status: "healthy"},
			// Separate Ingress for cluster-agent-controller (referenced via URL by deployments!).
			{Kind: "Ingress", Namespace: "prod", Name: "cac", Hosts: []string{"cac.prod.koalaops.com"}, Targets: []EntryTarget{{ServiceName: "cluster-agent-controller", Port: 80}}, Status: "healthy"},
			// Ephemeral ACME solver Ingress -> must be dropped.
			{Kind: "Ingress", Namespace: "prod", Name: "cm-acme-http-solver-4t9sp", Hosts: []string{"api.radarhq.io"}, Targets: []EntryTarget{{ServiceName: "cm-acme-http-solver-svc", Port: 8089}}, Status: "healthy"},
			// Platform-only Ingress in non-system namespace -> must be dropped.
			{Kind: "Ingress", Namespace: "grafana-mcp", Name: "grafana-mcp", Hosts: []string{"grafana-mcp.admin.example.io"}, Targets: []EntryTarget{{ServiceName: "grafana-mcp", Port: 80}}, Status: "healthy"},
		},
		Workloads: []WorkloadInput{
			{
				Kind: "Deployment", Namespace: "prod", Name: "billing",
				PodLabels: map[string]string{"app": "billing"}, Status: "healthy",
				Containers: []ContainerInput{{
					Name: "app", Image: "me-west1-docker.pkg.dev/koala/billing:v1",
					Env: []EnvInput{
						{Name: "SMTP_HOST", Value: "email-smtp.eu-north-1.amazonaws.com"},
						{Name: "KAFKA_BROKERS", Value: "b-1.demo.kafka.eu-central-1.amazonaws.com:9092"},
						{Name: "OTEL_EXPORTER_TRACES_ENDPOINT", Value: "http://opentelemetry-collector.observability:4317"},
						{Name: "SENTRY_CSP_URI", Value: "https://gankster.gg/csp"},
					},
				}},
			},
			{
				Kind: "Deployment", Namespace: "prod", Name: "deployments",
				PodLabels: map[string]string{"app": "deployments"}, Status: "healthy",
				Containers: []ContainerInput{{
					Name: "app", Image: "me-west1-docker.pkg.dev/koala/deployments:v1",
					Env: []EnvInput{
						{Name: "CAC_SERVICE_URL", Value: "https://cac.prod.koalaops.com"},
						{Name: "VCS_SERVICE_URL", Value: "http://vcs:8080"},
					},
				}},
			},
			{
				Kind: "Deployment", Namespace: "prod", Name: "vcs",
				PodLabels: map[string]string{"app": "vcs"}, Status: "healthy",
				Containers: []ContainerInput{{Name: "app", Image: "me-west1-docker.pkg.dev/koala/vcs:v1"}},
			},
			{
				Kind: "Deployment", Namespace: "prod", Name: "cluster-agent-controller",
				PodLabels: map[string]string{"app": "cac"}, Status: "healthy",
				Containers: []ContainerInput{{Name: "app", Image: "me-west1-docker.pkg.dev/koala/cac:v1"}},
			},
			// Batch Job sharing app=billing label -> must NOT be targeted by billing Service/Ingress.
			{
				Kind: "Job", Namespace: "prod", Name: "billing-migrate",
				PodLabels: map[string]string{"app": "billing"}, Status: "healthy",
				Containers: []ContainerInput{{Name: "migrate", Image: "me-west1-docker.pkg.dev/koala/billing:v1"}},
			},
			// ClickHouse backup CronJob + 2 Altinity ClickHouse shards
			{
				Kind: "CronJob", Namespace: "clickhouse", Name: "clickhouse-backup-daily", Status: "healthy",
				Containers: []ContainerInput{{Name: "backup", Image: "altinity/clickhouse-backup:2.5"}},
			},
			{
				Kind: "StatefulSet", Namespace: "clickhouse", Name: "chi-timeline-timeline-0-0",
				PodLabels: map[string]string{"app": "chi-timeline"}, Status: "healthy",
				Containers: []ContainerInput{{Name: "ch", Image: "clickhouse/clickhouse-server:24.8"}},
			},
			{
				Kind: "StatefulSet", Namespace: "clickhouse", Name: "chi-timeline-timeline-0-1",
				PodLabels: map[string]string{"app": "chi-timeline"}, Status: "healthy",
				Containers: []ContainerInput{{Name: "ch", Image: "clickhouse/clickhouse-server:24.8"}},
			},
			// Platform add-on in non-system namespace
			{
				Kind: "Deployment", Namespace: "grafana-mcp", Name: "grafana-mcp", HelmChart: "grafana-mcp",
				PodLabels: map[string]string{"app": "grafana-mcp"}, Status: "healthy",
				Containers: []ContainerInput{{Name: "mcp", Image: "grafana/mcp-grafana:0.1"}},
			},
			// Env-isolated part-of across dev & staging must NOT merge into 1 domain
			{Kind: "Deployment", Namespace: "dev", Name: "duos-web", Labels: map[string]string{"app.kubernetes.io/part-of": "duos"}, PodLabels: map[string]string{"app": "duos-web"}, Status: "healthy", Containers: []ContainerInput{{Name: "a", Image: "123456789012.dkr.ecr.eu-central-1.amazonaws.com/duos-web:1"}}},
			{Kind: "Deployment", Namespace: "dev", Name: "duos-api", Labels: map[string]string{"app.kubernetes.io/part-of": "duos"}, PodLabels: map[string]string{"app": "duos-api"}, Status: "healthy", Containers: []ContainerInput{{Name: "a", Image: "123456789012.dkr.ecr.eu-central-1.amazonaws.com/duos-api:1"}}},
			{Kind: "Deployment", Namespace: "staging", Name: "duos-web", Labels: map[string]string{"app.kubernetes.io/part-of": "duos"}, PodLabels: map[string]string{"app": "duos-web"}, Status: "healthy", Containers: []ContainerInput{{Name: "a", Image: "123456789012.dkr.ecr.eu-central-1.amazonaws.com/duos-web:1"}}},
			{Kind: "Deployment", Namespace: "staging", Name: "duos-api", Labels: map[string]string{"app.kubernetes.io/part-of": "duos"}, PodLabels: map[string]string{"app": "duos-api"}, Status: "healthy", Containers: []ContainerInput{{Name: "a", Image: "123456789012.dkr.ecr.eu-central-1.amazonaws.com/duos-api:1"}}},
		},
		Services: []ServiceInput{
			{Namespace: "prod", Name: "billing", Selector: map[string]string{"app": "billing"}, Ports: []ServicePortInput{{Port: 80}}},
			{Namespace: "prod", Name: "deployments", Selector: map[string]string{"app": "deployments"}, Ports: []ServicePortInput{{Port: 80}}},
			{Namespace: "prod", Name: "vcs", Selector: map[string]string{"app": "vcs"}, Ports: []ServicePortInput{{Port: 80}}},
			{Namespace: "prod", Name: "cluster-agent-controller", Selector: map[string]string{"app": "cac"}, Ports: []ServicePortInput{{Port: 80}}},
			{Namespace: "grafana-mcp", Name: "grafana-mcp", Selector: map[string]string{"app": "grafana-mcp"}, Ports: []ServicePortInput{{Port: 80}}},
		},
	}

	g := Build(snap)

	// 1. Entry deduplication + ACME/platform filtering
	entryCount := 0
	for _, n := range g.Nodes {
		if n.Layer == LayerEntry {
			entryCount++
			if n.Name == "api.radarhq.io" || n.Name == "grafana-mcp.admin.example.io" {
				t.Fatalf("expected ACME solver / platform-only Entry to be dropped, got %+v", n)
			}
		}
	}
	if entryCount != 2 {
		t.Fatalf("expected 2 collapsed Entry nodes (app.prod.skyhook.io + cac.prod.koalaops.com), got %d", entryCount)
	}
	// 2. Job excluded from Ingress edge & CronJob backup is Worker (not Data)
	if e := findEdge(g, "app.prod.skyhook.io", "billing-migrate"); e != nil {
		t.Fatalf("batch Job must not receive Ingress edge, got %+v", e)
	}
	backup := findNode(g, "clickhouse-backup-daily")
	if backup == nil || backup.Layer != LayerWorker {
		t.Fatalf("expected clickhouse-backup-daily CronJob to be Worker, got %+v", backup)
	}
	// 3. ClickHouse shards collapsed into 1 logical Data node "timeline"
	ch := findNode(g, "timeline")
	if ch == nil || ch.Layer != LayerData || ch.Tech != "clickhouse" || len(ch.Members) != 2 {
		t.Fatalf("expected 2 Altinity ClickHouse shards collapsed into 'timeline', got %+v", ch)
	}
	// 4. In-cluster Ingress URL wired directly, OTel & CSP filtered, AWS MSK/SES named cleanly
	if e := findEdge(g, "deployments", "cluster-agent-controller"); e == nil {
		t.Fatalf("expected CAC_SERVICE_URL Ingress host to wire deployments -> cluster-agent-controller")
	}
	if findNode(g, "koalaops.com") != nil || findNode(g, "opentelemetry-collector.observability") != nil || findNode(g, "gankster.gg") != nil {
		t.Fatalf("expected no bogus external nodes (koalaops.com / otel / gankster.gg), got nodes=%+v", g.Nodes)
	}
	if findNode(g, "AWS SES") == nil || findNode(g, "AWS MSK") == nil {
		t.Fatalf("expected AWS SES and AWS MSK external nodes")
	}
	// 5. Env-isolated part-of domains kept separate (dev/duos vs staging/duos) and prod NOT over-split
	hasDevDuos, hasStgDuos := false, false
	prodDomains := 0
	for _, d := range g.Domains {
		if d.Name == "dev/duos" {
			hasDevDuos = true
		}
		if d.Name == "staging/duos" {
			hasStgDuos = true
		}
		for _, ns := range d.Namespaces {
			if ns == "prod" {
				prodDomains++
			}
		}
	}
	if !hasDevDuos || !hasStgDuos {
		t.Fatalf("expected separate dev/duos and staging/duos domains, got %+v", g.Domains)
	}
	if prodDomains != 1 {
		t.Fatalf("expected prod namespace to stay 1 unified domain (not shattered by Ingress pairs), got %d: %+v", prodDomains, g.Domains)
	}
}

func TestBuild_ScopedBrokenRouteWarnings(t *testing.T) {
	snap := Snapshot{
		ScopedNamespaces: map[string]bool{"app": true},
		Entries: []EntryInput{
			// Missing Service in in-scope namespace -> "No backend" + unhealthy
			{Kind: "Ingress", Namespace: "app", Name: "broken", Hosts: []string{"broken.acme.io"}, Targets: []EntryTarget{{ServiceNamespace: "app", ServiceName: "does-not-exist", Port: 80}}, Status: "healthy"},
			// Target Service exists, workload has 0/2 ready -> "0 ready" + degraded
			{Kind: "Ingress", Namespace: "app", Name: "down", Hosts: []string{"down.acme.io"}, Targets: []EntryTarget{{ServiceNamespace: "app", ServiceName: "down-svc", Port: 80}}, Status: "healthy"},
			// Target in out-of-scope namespace -> MUST NOT falsely warn!
			{Kind: "HTTPRoute", Namespace: "app", Name: "cross-ns", Hosts: []string{"cross.acme.io"}, Targets: []EntryTarget{{ServiceNamespace: "other-ns", ServiceName: "remote-svc", Port: 80}}, Status: "healthy"},
			// Non-Service backend (e.g. TraefikService) -> MUST NOT falsely warn!
			{Kind: "IngressRoute", Namespace: "app", Name: "traefik-svc", Hosts: []string{"tf.acme.io"}, Targets: []EntryTarget{{ServiceNamespace: "app", ServiceName: "my-traefik-svc", NonServiceRef: true}}, Status: "healthy"},
		},
		Workloads: []WorkloadInput{
			{Kind: "Deployment", Namespace: "app", Name: "down-api", PodLabels: map[string]string{"app": "down"}, ReadyReplicas: 0, DesiredReplicas: 2, Status: "unhealthy", Containers: []ContainerInput{{Name: "api", Image: "nginx"}}},
		},
		Services: []ServiceInput{
			{Namespace: "app", Name: "down-svc", Selector: map[string]string{"app": "down"}, Ports: []ServicePortInput{{Port: 80}}},
		},
	}

	g := Build(snap)
	broken := findNode(g, "broken.acme.io")
	if broken == nil || broken.Status != "unhealthy" || !slicesContains(broken.Badges, "No backend") {
		t.Fatalf("expected broken.acme.io unhealthy + No backend, got %+v", broken)
	}
	down := findNode(g, "down.acme.io")
	if down == nil || down.Status != "degraded" || !slicesContains(down.Badges, "0 ready") {
		t.Fatalf("expected down.acme.io degraded + 0 ready, got %+v", down)
	}
	cross := findNode(g, "cross.acme.io")
	if cross == nil || cross.Status != "healthy" || slicesContains(cross.Badges, "No backend") {
		t.Fatalf("out-of-scope cross-ns route must NOT warn, got %+v", cross)
	}
	tf := findNode(g, "tf.acme.io")
	if tf == nil || tf.Status != "healthy" || slicesContains(tf.Badges, "No backend") {
		t.Fatalf("non-Service ref must NOT warn, got %+v", tf)
	}
}

func TestBuild_ReviewHardeningRegressions(t *testing.T) {
	// 1. Empty snapshot must serialize domains/nodes/edges as JSON [] (never null).
	empty := Build(Snapshot{})
	raw, err := json.Marshal(empty)
	if err != nil {
		t.Fatalf("marshal empty graph: %v", err)
	}
	if strings.Contains(string(raw), `"domains":null`) || strings.Contains(string(raw), `"nodes":null`) {
		t.Fatalf("empty graph serialized null array: %s", raw)
	}

	// 2. ServicesUnavailable suppresses false "No backend"; multi-target host preserves partial missing backend;
	//    NonServiceRef does not accidentally wire to an unrelated core Service of the same name.
	unavail := Build(Snapshot{
		ServicesUnavailable: true,
		Entries: []EntryInput{
			{Kind: "Ingress", Namespace: "app", Name: "ing", Hosts: []string{"app.acme.io"}, Targets: []EntryTarget{{ServiceNamespace: "app", ServiceName: "missing"}}},
		},
	})
	if n := findNode(unavail, "app.acme.io"); n == nil || slicesContains(n.Badges, "No backend") || n.Status == "unhealthy" {
		t.Fatalf("ServicesUnavailable must suppress No backend, got %+v", n)
	}

	partial := Build(Snapshot{
		Workloads: []WorkloadInput{
			{Kind: "Deployment", Namespace: "app", Name: "ok-api", PodLabels: map[string]string{"app": "ok"}, ReadyReplicas: 2, DesiredReplicas: 2, Status: "healthy", Containers: []ContainerInput{{Name: "c", Image: "acme/ok:1"}}},
		},
		Services: []ServiceInput{
			{Namespace: "app", Name: "ok-svc", Selector: map[string]string{"app": "ok"}, Ports: []ServicePortInput{{Port: 80}}},
		},
		Entries: []EntryInput{
			{
				Kind: "Ingress", Namespace: "app", Name: "multi", Hosts: []string{"multi.acme.io"},
				Targets: []EntryTarget{
					{ServiceNamespace: "app", ServiceName: "ok-svc", Port: 80},
					{ServiceNamespace: "app", ServiceName: "missing-svc", Port: 80},
				},
			},
			{
				Kind: "IngressRoute", Namespace: "app", Name: "non-svc", Hosts: []string{"delegate.acme.io"},
				Targets: []EntryTarget{{ServiceNamespace: "app", ServiceName: "ok-svc", NonServiceRef: true}},
			},
		},
	})
	if m := findNode(partial, "multi.acme.io"); m == nil || m.Status != "degraded" || !slicesContains(m.Badges, "Missing backend") {
		t.Fatalf("multi-target host with 1 missing target must warn Missing backend, got %+v", m)
	}
	if e := findEdge(partial, "delegate.acme.io", "ok-api"); e != nil {
		t.Fatalf("NonServiceRef must not wire to unrelated core Service of same name, got %+v", e)
	}

	// 3. ErrorRate is errors/sec (not ratio): 1 err/s at 1000 req/s (0.1%) is ok; 10 err/s at 100 req/s (10%) is error.
	//    DirectionUnknown propagates to Edge.
	trafficGraph := Build(Snapshot{
		TrafficSource: "istio",
		Workloads: []WorkloadInput{
			{Kind: "Deployment", Namespace: "app", Name: "web", Status: "healthy", Containers: []ContainerInput{{Name: "c", Image: "acme/web:1"}}},
			{Kind: "Deployment", Namespace: "app", Name: "fast-api", Status: "healthy", Containers: []ContainerInput{{Name: "c", Image: "acme/api:1"}}},
			{Kind: "Deployment", Namespace: "app", Name: "bad-api", Status: "healthy", Containers: []ContainerInput{{Name: "c", Image: "acme/bad:1"}}},
		},
		Flows: []FlowInput{
			{SourceKind: "Workload", SourceNamespace: "app", SourceWorkload: "web", DestKind: "Workload", DestNamespace: "app", DestWorkload: "fast-api", Protocol: "tcp", L7Protocol: "HTTP", Port: 8080, RequestRate: 1000, ErrorRate: 1, DirectionUnknown: true},
			{SourceKind: "Workload", SourceNamespace: "app", SourceWorkload: "web", DestKind: "Workload", DestNamespace: "app", DestWorkload: "bad-api", Protocol: "tcp", L7Protocol: "HTTP", Port: 8080, RequestRate: 100, ErrorRate: 10},
		},
	})
	fastEdge := findEdge(trafficGraph, "web", "fast-api")
	if fastEdge == nil || fastEdge.Observed == nil || fastEdge.Observed.Health != "ok" || !fastEdge.DirectionUnknown {
		t.Fatalf("expected 1 err/s at 1000 req/s to be health=ok & DirectionUnknown=true, got %+v", fastEdge)
	}
	badEdge := findEdge(trafficGraph, "web", "bad-api")
	if badEdge == nil || badEdge.Observed == nil || badEdge.Observed.Health != "error" {
		t.Fatalf("expected 10 err/s at 100 req/s to be health=error, got %+v", badEdge)
	}

	// 4. Platform bridge contraction emits EdgeInferred (never EdgeObserved) AND skips quadratic 20x20 hub blowup.
	var hubWls []WorkloadInput
	var hubFlows []FlowInput
	hubWls = append(hubWls, WorkloadInput{Kind: "Deployment", Namespace: "kube-system", Name: "shared-proxy", Status: "healthy", Containers: []ContainerInput{{Name: "c", Image: "envoyproxy/envoy:v1"}}})
	hubWls = append(hubWls, WorkloadInput{Kind: "Deployment", Namespace: "kube-system", Name: "tiny-proxy", Status: "healthy", Containers: []ContainerInput{{Name: "c", Image: "envoyproxy/envoy:v1"}}})
	hubWls = append(hubWls,
		WorkloadInput{Kind: "Deployment", Namespace: "app", Name: "caller-a", Status: "healthy", Containers: []ContainerInput{{Name: "c", Image: "acme/a:1"}}},
		WorkloadInput{Kind: "Deployment", Namespace: "app", Name: "callee-b", Status: "healthy", Containers: []ContainerInput{{Name: "c", Image: "acme/b:1"}}},
		WorkloadInput{Kind: "Deployment", Namespace: "app", Name: "caller-c", Status: "healthy", Containers: []ContainerInput{{Name: "c", Image: "acme/c:1"}}},
	)
	hubFlows = append(hubFlows,
		// Reversed stored order on an undirected Beyla hop (tiny-proxy -> caller-a with DirectionUnknown)
		// must still contract caller-a -- tiny-proxy -- callee-b without dropping the shortcut.
		FlowInput{SourceKind: "Workload", SourceNamespace: "kube-system", SourceWorkload: "tiny-proxy", DestKind: "Workload", DestNamespace: "app", DestWorkload: "caller-a", Protocol: "tcp", Port: 8080, Connections: 10, DirectionUnknown: true},
		FlowInput{SourceKind: "Workload", SourceNamespace: "kube-system", SourceWorkload: "tiny-proxy", DestKind: "Workload", DestNamespace: "app", DestWorkload: "callee-b", Protocol: "tcp", Port: 8080, Connections: 10},
		FlowInput{SourceKind: "Workload", SourceNamespace: "app", SourceWorkload: "caller-c", DestKind: "Workload", DestNamespace: "app", DestWorkload: "callee-b", Protocol: "tcp", Port: 8080, Connections: 10},
	)
	for i := 0; i < 15; i++ {
		s := fmt.Sprintf("src-%02d", i)
		d := fmt.Sprintf("dst-%02d", i)
		hubWls = append(hubWls,
			WorkloadInput{Kind: "Deployment", Namespace: "app", Name: s, Status: "healthy", Containers: []ContainerInput{{Name: "c", Image: "acme/s:1"}}},
			WorkloadInput{Kind: "Deployment", Namespace: "app", Name: d, Status: "healthy", Containers: []ContainerInput{{Name: "c", Image: "acme/d:1"}}},
		)
		hubFlows = append(hubFlows,
			FlowInput{SourceKind: "Workload", SourceNamespace: "app", SourceWorkload: s, DestKind: "Workload", DestNamespace: "kube-system", DestWorkload: "shared-proxy", Protocol: "tcp", Port: 8080, Connections: 5},
			FlowInput{SourceKind: "Workload", SourceNamespace: "kube-system", SourceWorkload: "shared-proxy", DestKind: "Workload", DestNamespace: "app", DestWorkload: d, Protocol: "tcp", Port: 8080, Connections: 5},
		)
	}
	hubGraph := Build(Snapshot{TrafficSource: "hubble", Workloads: hubWls, Flows: hubFlows})
	contracted := findEdge(hubGraph, "caller-a", "callee-b")
	if contracted == nil || !contracted.Contracted || contracted.Kind != EdgeInferred || !contracted.DirectionUnknown {
		t.Fatalf("expected contracted platform bridge edge to be EdgeInferred with DirectionUnknown=true, got %+v", contracted)
	}
	if badContracted := findEdge(hubGraph, "src-00", "dst-00"); badContracted != nil {
		t.Fatalf("expected 15x15=225 > 64 platform hub NOT to synthesize quadratic contracted edges, got %+v", badContracted)
	}

	// 5. Argo Rollout strategy-declared Services (whose live selector includes
	//    rollouts-pod-template-hash absent from static template labels) still wire routes.
	twoReady := 2
	rolloutGraph := Build(Snapshot{
		Workloads: []WorkloadInput{
			{
				Kind:             "Rollout",
				Namespace:        "app",
				Name:             "checkout",
				PodLabels:        map[string]string{"app": "checkout"},
				ExplicitServices: []string{"checkout-stable", "checkout-canary"},
				Status:           "healthy",
				ReadyReplicas:    2,
				DesiredReplicas:  2,
				Containers:       []ContainerInput{{Name: "c", Image: "acme/checkout:v2", Ports: []int{8080}}},
			},
		},
		Services: []ServiceInput{
			{Namespace: "app", Name: "checkout-stable", Selector: map[string]string{"app": "checkout", "rollouts-pod-template-hash": "abc123"}, ReadyEndpoints: &twoReady},
		},
		Entries: []EntryInput{
			{Kind: "Ingress", Namespace: "app", Name: "checkout-ing", Hosts: []string{"checkout.example.com"}, Targets: []EntryTarget{{ServiceNamespace: "app", ServiceName: "checkout-stable", Port: 80}}},
			{Kind: "Ingress", Namespace: "app", Name: "missing-ing", Hosts: []string{"missing.example.com"}, Targets: []EntryTarget{{ServiceNamespace: "app", ServiceName: "checkout-canary", Port: 80}}},
		},
	})
	rolloutEdge := findEdge(rolloutGraph, "checkout.example.com", "checkout")
	if rolloutEdge == nil || rolloutEdge.Kind != EdgeConfig {
		t.Fatalf("expected Ingress -> Argo Rollout edge via existing ExplicitServices, got %+v", rolloutEdge)
	}
	if missingEdge := findEdge(rolloutGraph, "missing.example.com", "checkout"); missingEdge != nil {
		t.Fatalf("expected missing strategy Service NOT to draw a configured route when Services inventory is complete, got %+v", missingEdge)
	}

	// 6. InitContainers (e.g. DB migration / wait-for-db) and KServe storage-initializer-sourceuri
	//    annotations infer in-cluster Service and external bucket edges without overriding primaryContainer.
	kserveGraph := Build(Snapshot{
		Workloads: []WorkloadInput{
			{
				Kind:      "Deployment",
				Namespace: "ml",
				Name:      "fraud-predictor",
				PodLabels: map[string]string{"app": "fraud-predictor"},
				Annotations: map[string]string{
					"internal.serving.kserve.io/storage-initializer-sourceuri": "http://model-store.ml.svc.cluster.local:8080/model.joblib",
				},
				Status: "healthy",
				Containers: []ContainerInput{
					{Name: "wait-db", Image: "busybox:1.36", IsInit: true, Args: []string{"http://postgres.ml.svc.cluster.local:5432"}},
					{Name: "server", Image: "kserve/sklearnserver:v0.20.0", Ports: []int{8080}},
				},
			},
			{
				Kind:      "Deployment",
				Namespace: "ml",
				Name:      "gcs-predictor",
				PodLabels: map[string]string{"app": "gcs-predictor"},
				Annotations: map[string]string{
					"internal.serving.kserve.io/storage-initializer-sourceuri": "https://storage.googleapis.com/models/v1",
				},
				Status:     "healthy",
				Containers: []ContainerInput{{Name: "server", Image: "kserve/sklearnserver:v0.20.0", Ports: []int{8080}}},
			},
			{
				Kind:       "Deployment",
				Namespace:  "ml",
				Name:       "model-store",
				PodLabels:  map[string]string{"app": "model-store"},
				Status:     "healthy",
				Containers: []ContainerInput{{Name: "models", Image: "nginx:1.28", Ports: []int{8080}}},
			},
			{
				Kind:       "StatefulSet",
				Namespace:  "ml",
				Name:       "postgres",
				PodLabels:  map[string]string{"app": "postgres"},
				Status:     "healthy",
				Containers: []ContainerInput{{Name: "pg", Image: "postgres:16", Ports: []int{5432}}},
			},
		},
		Services: []ServiceInput{
			{Namespace: "ml", Name: "fraud-predictor", Selector: map[string]string{"app": "fraud-predictor"}, Ports: []ServicePortInput{{Port: 80}}},
			{Namespace: "ml", Name: "gcs-predictor", Selector: map[string]string{"app": "gcs-predictor"}, Ports: []ServicePortInput{{Port: 80}}},
			{Namespace: "ml", Name: "model-store", Selector: map[string]string{"app": "model-store"}, Ports: []ServicePortInput{{Port: 8080}}},
			{Namespace: "ml", Name: "postgres", Selector: map[string]string{"app": "postgres"}, Ports: []ServicePortInput{{Port: 5432}}},
		},
	})
	if e := findEdge(kserveGraph, "fraud-predictor", "model-store"); e == nil {
		t.Fatalf("expected KServe annotation edge fraud-predictor -> model-store")
	}
	if e := findEdge(kserveGraph, "fraud-predictor", "postgres"); e == nil {
		t.Fatalf("expected initContainer arg edge fraud-predictor -> postgres")
	}
	if e := findEdge(kserveGraph, "gcs-predictor", "Google Cloud Storage"); e == nil {
		t.Fatalf("expected KServe external GCS edge gcs-predictor -> Google Cloud Storage, edges=%+v", kserveGraph.Edges)
	}
}

func TestBuild_Phase2Enrichment(t *testing.T) {
	// 1. ExternalName before Entry route resolution + internal DNS alias chain + cycle guard + unknown readiness.
	extGraph := Build(Snapshot{
		Workloads: []WorkloadInput{
			{
				Kind:            "Deployment",
				Namespace:       "app",
				Name:            "api",
				PodLabels:       map[string]string{"app": "api"},
				ReadyReplicas:   2,
				DesiredReplicas: 2,
				Status:          "healthy",
				Containers: []ContainerInput{{
					Name:    "api",
					Image:   "acme/api:v1",
					Command: []string{"/bin/app", "--listen", "0.0.0.0:8080", "--upstream=http://db-alias:5432", "http://$DYNAMIC_HOST:9000", "--bind"},
					Args:    []string{"redis:6379"},
					Env: []EnvInput{
						{Name: "SQS_QUEUE_URL", Value: "https://sqs.us-east-1.amazonaws.com/123/orders"},
						{Name: "S3_BUCKET", Value: "prod-invoices"},
						{Name: "STRIPE_API_KEY", SecretRef: "app-secrets", SecretKey: "sk_live_secret"},
						{Name: "PAYMENTS_API_URL", Value: "https://api.stripe.com/v1"},
					},
				}},
			},
			{
				Kind:            "Deployment",
				Namespace:       "app",
				Name:            "minio-uploader",
				PodLabels:       map[string]string{"app": "minio-uploader"},
				ReadyReplicas:   1,
				DesiredReplicas: 1,
				Status:          "healthy",
				Containers: []ContainerInput{{
					Name:  "up",
					Image: "acme/up:v1",
					EnvFromConfigMaps: []EnvFromRef{
						// Order AWS_ BEFORE BACKUP_ so a last-prefix-wins bug would lose AWS_ and fail S3 suppression.
						{Name: "s3-override-cm", Prefix: "AWS_"},
						{Name: "s3-override-cm", Prefix: "BACKUP_"},
					},
					Env: []EnvInput{
						{Name: "S3_BUCKET", Value: "local-bucket"},
						{Name: "SQS_QUEUE_URL", Value: "http://localstack.app.svc.cluster.local:4566/000/orders"},
						{Name: "PUBSUB_EMULATOR_HOST", Value: "pubsub-emu:8085"},
						{Name: "PUBSUB_TOPIC", Value: "events"},
					},
				}},
			},
			{
				Kind:            "Deployment",
				Namespace:       "app",
				Name:            "worker",
				PodLabels:       map[string]string{"app": "worker"},
				ReadyReplicas:   1,
				DesiredReplicas: 1,
				Status:          "healthy",
				Containers:      []ContainerInput{{Name: "w", Image: "acme/worker:v1"}},
			},
			{
				Kind:            "StatefulSet",
				Namespace:       "app",
				Name:            "redis",
				PodLabels:       map[string]string{"app": "redis"},
				ReadyReplicas:   1,
				DesiredReplicas: 1,
				Status:          "healthy",
				Containers:      []ContainerInput{{Name: "redis", Image: "redis:7", Ports: []int{6379}}},
			},
			{
				Kind:            "Rollout",
				Namespace:       "app",
				Name:            "worker",
				PodLabels:       map[string]string{"app": "worker-rollout"},
				ReadyReplicas:   1,
				DesiredReplicas: 1,
				Status:          "healthy",
				Containers:      []ContainerInput{{Name: "w", Image: "acme/worker:v2"}},
			},
		},
		ConfigMaps: map[string]map[string]string{
			"app/s3-override-cm": {"ENDPOINT_URL_S3": "http://minio.app.svc.cluster.local:9000"},
		},
		Services: []ServiceInput{
			{Namespace: "app", Name: "db-alias", Type: "ExternalName", ExternalName: "orders.abc.us-east-1.rds.amazonaws.com", Ports: []ServicePortInput{{Port: 5432}}},
			{Namespace: "app", Name: "corp-alias", Type: "ExternalName", ExternalName: "db.corp.internal", Ports: []ServicePortInput{{Port: 5432}}},
			{Namespace: "app", Name: "auth-alias", Type: "ExternalName", ExternalName: "auth.corp.internal", Ports: []ServicePortInput{{Port: 443}}},
			{Namespace: "app", Name: "route-alias", Type: "ExternalName", ExternalName: "db-alias.app.svc.cluster.local"},
			{Namespace: "app", Name: "cycle-a", Type: "ExternalName", ExternalName: "cycle-b.app.svc.cluster.local"},
			{Namespace: "app", Name: "cycle-b", Type: "ExternalName", ExternalName: "cycle-a.app.svc.cluster.local"},
			{Namespace: "app", Name: "redis", Selector: map[string]string{"app": "redis"}, Ports: []ServicePortInput{{Port: 6379}}},
		},
		Entries: []EntryInput{
			{Kind: "Ingress", Namespace: "app", Name: "ext-ing", Hosts: []string{"db.example.com"}, Targets: []EntryTarget{{ServiceNamespace: "app", ServiceName: "route-alias", Port: 5432}}},
			{Kind: "Ingress", Namespace: "app", Name: "corp-ing", Hosts: []string{"corp.example.com"}, Targets: []EntryTarget{{ServiceNamespace: "app", ServiceName: "corp-alias", Port: 5432}}},
			{Kind: "HTTPRoute", Namespace: "app", Name: "rejected-route", Hosts: []string{"rejected.example.com"}, Status: "unhealthy", Rejected: true, Targets: []EntryTarget{{ServiceNamespace: "app", ServiceName: "auth-alias", Port: 443}}},
		},
		KEDATriggers: []KEDATriggerInput{
			// Targets apps/Deployment/app/worker — must NOT match argoproj.io/Rollout/app/worker.
			{ScaledObjectName: "worker-redis", Namespace: "app", TargetGroup: "apps", TargetKind: "Deployment", TargetName: "worker", TriggerType: "redis", Address: "redis.app.svc.cluster.local:6379"},
			{ScaledObjectName: "worker-sqs", Namespace: "app", TargetGroup: "apps", TargetKind: "Deployment", TargetName: "worker", TriggerType: "aws-sqs-queue"},
			// Explicit unresolvable local emulator address MUST NOT fall back to managed GCP Pub/Sub.
			{ScaledObjectName: "worker-emu-pubsub", Namespace: "app", TargetGroup: "apps", TargetKind: "Deployment", TargetName: "worker", TriggerType: "gcp-pubsub", Address: "pubsub-emu.other:8085"},
			// Metrics scalers like prometheus MUST NOT create workload dependency edges.
			{ScaledObjectName: "worker-prom", Namespace: "app", TargetGroup: "apps", TargetKind: "Deployment", TargetName: "worker", TriggerType: "prometheus", Address: "prom.monitoring.example.net:9090"},
		},
		ServiceEntries: []ServiceEntryInput{
			{Namespace: "app", Name: "stripe-wrong-port", Hosts: []string{"*.stripe.com"}, Ports: []int{8443}, ExportTo: []string{"."}},
			{Namespace: "app", Name: "stripe-egress", Hosts: []string{"*.stripe.com"}, Ports: []int{443}, ExportTo: []string{"."}},
			{Namespace: "other", Name: "hidden-se", Hosts: []string{"*.stripe.com"}, Ports: []int{443}, ExportTo: []string{"."}},
		},
	})

	// ExternalName chain resolved BEFORE Entry routing: db.example.com -> AWS RDS (External).
	ingEdge := findEdge(extGraph, "db.example.com", "AWS RDS")
	if ingEdge == nil || ingEdge.Kind != EdgeConfig {
		t.Fatalf("expected Ingress -> ExternalName chain -> AWS RDS EdgeConfig, got %+v", ingEdge)
	}
	// Explicit private DNS ExternalName targets (db.corp.internal, auth.corp.internal) stay distinct.
	corpEdge := findEdge(extGraph, "corp.example.com", "db.corp.internal")
	if corpEdge == nil || corpEdge.Kind != EdgeConfig || corpEdge.RouteRejected {
		t.Fatalf("expected Ingress -> distinct ExternalName private DNS db.corp.internal EdgeConfig, got %+v", corpEdge)
	}
	rejectedEdge := findEdge(extGraph, "rejected.example.com", "auth.corp.internal")
	if rejectedEdge == nil || !rejectedEdge.RouteRejected {
		t.Fatalf("expected rejected HTTPRoute edge preserved in Structure with RouteRejected=true, got %+v", rejectedEdge)
	}
	// ExternalName route readiness stays unknown (neutral), never falsely healthy.
	for _, n := range extGraph.Nodes {
		if (n.Name == "db.example.com" || n.Name == "corp.example.com") && n.Status == "healthy" {
			t.Fatalf("expected ExternalName-only Ingress status to stay neutral (unknown readiness), got healthy")
		}
	}
	// Container Command resolved --upstream=http://db-alias:5432 -> AWS RDS,
	// skipping 0.0.0.0, $DYNAMIC_HOST, AND redis:6379 across command--bind -> args continuity.
	cmdEdge := findEdge(extGraph, "api", "AWS RDS")
	if cmdEdge == nil || !strings.Contains(strings.Join(cmdEdge.Evidence, ";"), "Container command") {
		t.Fatalf("expected Container command edge api -> AWS RDS, got %+v", cmdEdge)
	}
	if bogusBindEdge := findEdge(extGraph, "api", "redis"); bogusBindEdge != nil {
		t.Fatalf("expected --bind at end of command to suppress redis:6379 in args, got %+v", bogusBindEdge)
	}
	// Cloud resource links + envFrom/emulator/LocalStack suppression:
	if e := findEdge(extGraph, "api", "AWS S3"); e == nil {
		t.Fatalf("expected api -> AWS S3 from S3_BUCKET")
	}
	if e := findEdge(extGraph, "minio-uploader", "AWS S3"); e != nil {
		t.Fatalf("expected minio-uploader with envFrom AWS_ENDPOINT_URL_S3 NOT to link to AWS S3, got %+v", e)
	}
	if e := findEdge(extGraph, "minio-uploader", "AWS SQS"); e != nil {
		t.Fatalf("expected minio-uploader with LocalStack SQS_QUEUE_URL NOT to link to AWS SQS, got %+v", e)
	}
	if e := findEdge(extGraph, "minio-uploader", "GCP Pub/Sub"); e != nil {
		t.Fatalf("expected minio-uploader with PUBSUB_EMULATOR_HOST NOT to link to GCP Pub/Sub, got %+v", e)
	}
	// Stripe URL edge matches port-443 ServiceEntry (not 8443 stripe-wrong-port) while remaining EdgeInferred.
	stripeEdge := findEdge(extGraph, "api", "Stripe")
	if stripeEdge == nil || stripeEdge.Kind != EdgeInferred ||
		!strings.Contains(strings.Join(stripeEdge.Evidence, ";"), "ServiceEntry app/stripe-egress") ||
		strings.Contains(strings.Join(stripeEdge.Evidence, ";"), "stripe-wrong-port") {
		t.Fatalf("expected Stripe EdgeInferred with port-443 ServiceEntry app/stripe-egress only, got %+v", stripeEdge)
	}
	// Inspector hints present on api without leaking SecretKey.
	var apiNode *Node
	for i := range extGraph.Nodes {
		if extGraph.Nodes[i].Name == "api" {
			apiNode = &extGraph.Nodes[i]
			break
		}
	}
	if apiNode == nil || len(apiNode.ExternalHints) == 0 || apiNode.ExternalHints[0].Provider != "Stripe" {
		t.Fatalf("expected Stripe ExternalHint on api node, got %+v", apiNode)
	}
	// KEDA ScaledObject wired apps/Deployment/worker -> redis & AWS SQS, NOT Rollout and NOT prometheus.
	kedaRedis := findEdge(extGraph, "worker", "redis")
	if kedaRedis == nil || kedaRedis.Kind != EdgeInferred || !strings.Contains(kedaRedis.Source, "/Deployment/worker") {
		t.Fatalf("expected KEDA ScaledObject Deployment/worker -> redis, got %+v", kedaRedis)
	}
	if kedaSQS := findEdge(extGraph, "worker", "AWS SQS"); kedaSQS == nil || !strings.Contains(kedaSQS.Source, "/Deployment/worker") {
		t.Fatalf("expected KEDA ScaledObject Deployment/worker -> AWS SQS, got %+v", kedaSQS)
	}
	if kedaProm := findEdge(extGraph, "worker", "example.net"); kedaProm != nil {
		t.Fatalf("KEDA prometheus metrics scaler must not create workload dependency edge: %+v", kedaProm)
	}
	if kedaEmu := findEdge(extGraph, "worker", "GCP Pub/Sub"); kedaEmu != nil {
		t.Fatalf("KEDA trigger with explicit unresolvable address must not fall back to managed GCP Pub/Sub: %+v", kedaEmu)
	}
	for _, e := range extGraph.Edges {
		if strings.Contains(e.Source, "/Rollout/worker") {
			t.Fatalf("KEDA ScaledObject targeting apps/Deployment must not wire argoproj.io/Rollout: %+v", e)
		}
	}

	// MergeNodeSignals parses RFC3339 timestamps where lexical order disagrees with instant order:
	// "09:30:00-02:00" == 11:30Z > "10:00:00Z" (lexical comparison would wrongly pick 10:00Z).
	merged := MergeNodeSignals(
		&NodeSignals{RecentChange: &RecentChangeInfo{Timestamp: "2026-12-13T10:00:00Z", Summary: "older"}},
		&NodeSignals{RecentChange: &RecentChangeInfo{Timestamp: "2026-12-13T09:30:00-02:00", Summary: "newer"}},
	)
	if merged.RecentChange.Summary != "newer" {
		t.Fatalf("expected RFC3339 timestamp comparison to pick newer change, got %+v", merged.RecentChange)
	}
}

func TestBuild_KnativeEventingExternalSecretsAndDataOperators(t *testing.T) {
	g := Build(Snapshot{
		Workloads: []WorkloadInput{
			{
				Kind:            "Deployment",
				Namespace:       "events",
				Name:            "producer",
				PodLabels:       map[string]string{"app": "producer"},
				ReadyReplicas:   1,
				DesiredReplicas: 1,
				Status:          "healthy",
				Containers: []ContainerInput{{
					Name:  "app",
					Image: "acme/producer:v1",
					EnvFromSecrets: []EnvFromRef{
						{Name: "eso-synced-creds", Prefix: ""},
						// Explicit env var SQS_QUEUE_URL below MUST shadow this prefix+key!
						{Name: "eso-sqs-shadow", Prefix: "SQS_"},
					},
					Env: []EnvInput{
						{Name: "AMQP_URL", Value: "amqp://orders-mq-nodes:5672"},
						{Name: "SEARCH_URL", Value: "http://search-client:9200"},
						{Name: "DEFAULT_SVC_URL", Value: "http://default:8080"},
						{Name: "SQS_QUEUE_URL", Value: "http://localstack.events.svc.cluster.local:4566/000/q"},
					},
				}},
			},
			{
				Kind:            "Deployment",
				Namespace:       "events",
				Name:            "consumer",
				PodLabels:       map[string]string{"app": "consumer"},
				ReadyReplicas:   1,
				DesiredReplicas: 1,
				Status:          "healthy",
				Containers:      []ContainerInput{{Name: "app", Image: "acme/consumer:v1"}},
			},
			// Unrelated Deployment sharing an operator-like suffix ("orders-mq-server") must NOT be absorbed.
			{
				Kind:            "Deployment",
				Namespace:       "events",
				Name:            "orders-mq-server",
				PodLabels:       map[string]string{"app": "orders-mq-server"},
				ReadyReplicas:   1,
				DesiredReplicas: 1,
				Status:          "healthy",
				Containers:      []ContainerInput{{Name: "app", Image: "acme/orders-ui:v1"}},
			},
			// Unrelated Deployment selected by Service/default must NOT be claimed by Broker/default.
			{
				Kind:            "Deployment",
				Namespace:       "events",
				Name:            "default-app",
				PodLabels:       map[string]string{"app": "default-app"},
				ReadyReplicas:   1,
				DesiredReplicas: 1,
				Status:          "healthy",
				Containers:      []ContainerInput{{Name: "app", Image: "acme/default-app:v1"}},
			},
			// Unrelated Deployment named "ghost" with NO Service/ghost: Trigger referencing missing Service/ghost must NOT guess it.
			{
				Kind:            "Deployment",
				Namespace:       "events",
				Name:            "ghost",
				PodLabels:       map[string]string{"app": "ghost"},
				ReadyReplicas:   1,
				DesiredReplicas: 1,
				Status:          "healthy",
				Containers:      []ContainerInput{{Name: "app", Image: "acme/ghost:v1"}},
			},
			// Knative Serving revision Deployment selected by greeter-00001-private (while Service/greeter is an ExternalName to kourier-internal).
			{
				Kind:            "Deployment",
				Namespace:       "events",
				Name:            "greeter-00001-deployment",
				PodLabels:       map[string]string{"serving.knative.dev/revision": "greeter-00001"},
				ReadyReplicas:   1,
				DesiredReplicas: 1,
				Status:          "healthy",
				Containers:      []ContainerInput{{Name: "user-container", Image: "acme/greeter:v1"}},
			},
			// Elasticsearch-owned StatefulSet selected by custom Service "search-client":
			// must fold into Elasticsearch CR, transfer "search-client" Service, and roll up 2/3 replicas.
			{
				Kind:            "StatefulSet",
				Namespace:       "events",
				Name:            "logs-es-default",
				PodLabels:       map[string]string{"elasticsearch.k8s.elastic.co/cluster-name": "logs"},
				OwnerGroup:      "elasticsearch.k8s.elastic.co",
				OwnerKind:       "Elasticsearch",
				OwnerName:       "logs",
				ReadyReplicas:   2,
				DesiredReplicas: 3,
				Status:          "degraded",
				Containers:      []ContainerInput{{Name: "es", Image: "docker.elastic.co/elasticsearch/elasticsearch:8.12"}},
			},
			// Owned helper Deployment under the Elasticsearch CR must NOT inflate StatefulSet replica counts.
			{
				Kind:            "Deployment",
				Namespace:       "events",
				Name:            "logs-helper",
				OwnerGroup:      "elasticsearch.k8s.elastic.co",
				OwnerKind:       "Elasticsearch",
				OwnerName:       "logs",
				ReadyReplicas:   1,
				DesiredReplicas: 1,
				Status:          "healthy",
				Containers:      []ContainerInput{{Name: "helper", Image: "acme/helper:v1"}},
			},
			// Unrelated Deployment owned by a DIFFERENT operator (CNPG Pooler) sharing a Strimzi-style name must NOT be absorbed by Strimzi Kafka.
			{
				Kind:            "Deployment",
				Namespace:       "events",
				Name:            "stream-kafka",
				OwnerGroup:      "postgresql.cnpg.io",
				OwnerKind:       "Pooler",
				OwnerName:       "my-pooler",
				ReadyReplicas:   1,
				DesiredReplicas: 1,
				Status:          "healthy",
				Containers:      []ContainerInput{{Name: "app", Image: "acme/kafka-bridge:v1"}},
			},
		},
		OperatorCRs: []OperatorCRInput{
			{
				Group: "eventing.knative.dev", Kind: "Broker", Namespace: "events", Name: "default",
				Tech: "queue", Status: "healthy",
			},
			{
				Group: "kafka.strimzi.io", Kind: "Kafka", Namespace: "events", Name: "stream",
				Tech: "kafka", Status: "healthy",
				AssociatedNames: []string{"stream-kafka"},
			},
			{
				Group: "rabbitmq.com", Kind: "RabbitmqCluster", Namespace: "events", Name: "orders-mq",
				Tech: "rabbitmq", Status: "healthy",
				AssociatedServices: []string{"orders-mq-nodes"},
			},
			{
				Group: "elasticsearch.k8s.elastic.co", Kind: "Elasticsearch", Namespace: "events", Name: "logs",
				Tech: "elasticsearch", Status: "degraded",
				AssociatedServices: []string{"logs-es-http"},
			},
		},
		Services: []ServiceInput{
			{Namespace: "events", Name: "consumer", Selector: map[string]string{"app": "consumer"}, Ports: []ServicePortInput{{Port: 8080}}},
			{Namespace: "events", Name: "greeter", Type: "ExternalName", ExternalName: "kourier-internal.kourier-system.svc.cluster.local"},
			{Namespace: "events", Name: "greeter-00001-private", Selector: map[string]string{"serving.knative.dev/revision": "greeter-00001"}, Ports: []ServicePortInput{{Port: 80}}},
			{Namespace: "events", Name: "default", Selector: map[string]string{"app": "default-app"}, Ports: []ServicePortInput{{Port: 8080}}},
			{Namespace: "events", Name: "orders-mq-nodes", Ports: []ServicePortInput{{Port: 5672}}},
			{Namespace: "events", Name: "search-client", Selector: map[string]string{"elasticsearch.k8s.elastic.co/cluster-name": "logs"}, Ports: []ServicePortInput{{Port: 9200}}},
		},
		KnativeEventLinks: []KnativeEventLinkInput{
			{
				Kind: "SinkBinding", Namespace: "events", Name: "bind-producer",
				SourceGroup: "apps", SourceKind: "Deployment", SourceNamespace: "events", SourceName: "producer",
				TargetGroup: "eventing.knative.dev", TargetKind: "Broker", TargetNamespace: "events", TargetName: "default",
			},
			{
				Kind: "Trigger", Namespace: "events", Name: "sub-consumer",
				SourceGroup: "eventing.knative.dev", SourceKind: "Broker", SourceNamespace: "events", SourceName: "default",
				TargetGroup: "", TargetKind: "Service", TargetNamespace: "events", TargetName: "consumer",
			},
			{
				Kind: "Trigger", Namespace: "events", Name: "sub-greeter",
				SourceGroup: "eventing.knative.dev", SourceKind: "Broker", SourceNamespace: "events", SourceName: "default",
				TargetGroup: "", TargetKind: "Service", TargetNamespace: "events", TargetName: "greeter-00001-private",
			},
			// Unrewritten serving.knative.dev/Service ref (e.g. no active revision) must NOT resolve to ExternalName kourier-internal.
			{
				Kind: "Trigger", Namespace: "events", Name: "sub-greeter-unrewritten",
				SourceGroup: "eventing.knative.dev", SourceKind: "Broker", SourceNamespace: "events", SourceName: "default",
				TargetGroup: "serving.knative.dev", TargetKind: "Service", TargetNamespace: "events", TargetName: "greeter",
			},
			// Dangling Trigger targeting non-existent core Service/ghost must be dropped.
			{
				Kind: "Trigger", Namespace: "events", Name: "sub-ghost",
				SourceGroup: "eventing.knative.dev", SourceKind: "Broker", SourceNamespace: "events", SourceName: "default",
				TargetGroup: "", TargetKind: "Service", TargetNamespace: "events", TargetName: "ghost",
			},
		},
		ExternalSecretKeys: map[string][]string{
			"events/eso-synced-creds": {"S3_BUCKET", "OPENAI_API_KEY"},
			"events/eso-sqs-shadow":   {"QUEUE_URL"},
		},
	})

	if e := findEdge(g, "producer", "default"); e == nil || e.Kind != EdgeConfig || e.Protocol != "CloudEvents" {
		t.Fatalf("expected SinkBinding producer -> Knative Broker default EdgeConfig (not HTTP via Service/default), got %+v", e)
	}
	if e := findEdge(g, "producer", "default-app"); e == nil {
		t.Fatalf("expected producer -> default-app via Service/default (Broker/default must not steal Service/default)")
	}
	if e := findEdge(g, "default", "consumer"); e == nil || e.Kind != EdgeConfig || e.Protocol != "CloudEvents" {
		t.Fatalf("expected Trigger Broker default -> consumer EdgeConfig, got %+v", e)
	}
	if e := findEdge(g, "default", "greeter-00001-deployment"); e == nil || e.Kind != EdgeConfig || e.Protocol != "CloudEvents" {
		t.Fatalf("expected Trigger Broker default -> Knative Serving revision greeter-00001-deployment via greeter-00001-private, got %+v", e)
	}
	for _, e := range g.Edges {
		if strings.Contains(e.Target, "kourier") {
			t.Fatalf("Knative Service Trigger must never wire to ExternalName kourier-internal: %+v", e)
		}
	}
	if e := findEdge(g, "default", "ghost"); e != nil {
		t.Fatalf("dangling Trigger targeting missing Service/ghost must not guess Deployment/ghost: %+v", e)
	}
	if e := findEdge(g, "producer", "orders-mq"); e == nil {
		t.Fatalf("expected producer -> RabbitmqCluster orders-mq via associated Service orders-mq-nodes")
	}
	if e := findEdge(g, "producer", "logs"); e == nil {
		t.Fatalf("expected producer -> Elasticsearch logs via custom Service search-client transferred on StatefulSet fold")
	}
	if e := findEdge(g, "producer", "AWS S3"); e == nil {
		t.Fatalf("expected producer -> AWS S3 via ExternalSecret declared key S3_BUCKET")
	}
	if e := findEdge(g, "producer", "AWS SQS"); e != nil {
		t.Fatalf("explicit localstack SQS_QUEUE_URL must shadow ExternalSecret prefix+QUEUE_URL, got %+v", e)
	}
	var prod, unrelatedServer, unrelatedKafkaBridge, esNode *Node
	for i := range g.Nodes {
		switch g.Nodes[i].Name {
		case "producer":
			prod = &g.Nodes[i]
		case "orders-mq-server":
			unrelatedServer = &g.Nodes[i]
		case "stream-kafka":
			unrelatedKafkaBridge = &g.Nodes[i]
		case "logs":
			esNode = &g.Nodes[i]
		}
	}
	if prod == nil || len(prod.ExternalHints) == 0 || prod.ExternalHints[0].Provider != "OpenAI" {
		t.Fatalf("expected OpenAI ExternalHint via ExternalSecret declared key OPENAI_API_KEY, got %+v", prod)
	}
	if unrelatedServer == nil {
		t.Fatalf("unrelated Deployment/orders-mq-server must remain an independent node and not be absorbed by RabbitmqCluster/orders-mq")
	}
	if unrelatedKafkaBridge == nil {
		t.Fatalf("unrelated Deployment/stream-kafka owned by CustomApp must not be absorbed by Strimzi Kafka/stream")
	}
	if esNode == nil || esNode.ReadyReplicas != 2 || esNode.DesiredReplicas != 3 {
		t.Fatalf("expected Elasticsearch CR node to roll up ONLY StatefulSet 2/3 replicas (not helper Deployment), got %+v", esNode)
	}
}

func TestBuild_RealClusterConnectionWins(t *testing.T) {
	snap := Snapshot{
		Services: []ServiceInput{
			// 1. Mounted ConfigMap bare *.svc DNS + StatefulSet headless pod DNS + kube-dns negative check
			{Namespace: "signoz", Name: "signoz-zookeeper-headless", Type: "ClusterIP", Selector: map[string]string{"app": "zk"}, Ports: []ServicePortInput{{Port: 2181}}},
			{Namespace: "kube-system", Name: "kube-dns", Type: "ClusterIP", Selector: map[string]string{"k8s-app": "kube-dns"}, Ports: []ServicePortInput{{Port: 53}}},
			{Namespace: "ate-system", Name: "api", Type: "ClusterIP", Selector: map[string]string{"app": "ate-api"}, Ports: []ServicePortInput{{Port: 8080}}},
			{Namespace: "ate-system", Name: "rustfs", Type: "ClusterIP", Selector: map[string]string{"app": "rustfs"}, Ports: []ServicePortInput{{Port: 9000}}},
			// 2. Shell script CronJob + initContainer DB flags
			{Namespace: "clickhouse", Name: "clickhouse-timeline", Type: "ClusterIP", Selector: map[string]string{"app": "chi-timeline"}, Ports: []ServicePortInput{{Port: 9000}}},
			{Namespace: "app", Name: "app-postgres", Type: "ClusterIP", Selector: map[string]string{"app": "app-postgres"}, Ports: []ServicePortInput{{Port: 5432}}},
		},
		ConfigMaps: map[string]map[string]string{
			"signoz/chi-zk-conf": {
				"chop-generated-zookeeper.xml": "<yandex><zookeeper><node><host>signoz-zookeeper-0.signoz-zookeeper-headless</host><port>2181</port></node></zookeeper></yandex>",
			},
			"ate-system/router-conf": {
				"config.yaml": "resolver kube-dns.kube-system.svc.cluster.local;\nbackend:\n  host: api.ate-system.svc\n",
			},
			"prod/radar-hub-vars": {
				"POSTHOG_KEY":           "phc_test",
				"WORKOS_CLIENT_ID":      "client_123",
				"SLACK_CLIENT_ID":       "4883972.1133",
				"STRIPE_PRICE_BUSINESS": "price_123",
			},
		},
		Workloads: []WorkloadInput{
			// 1. SigNoz ClickHouse -> ZooKeeper via XML pod-ordinal headless DNS (and github.com download ignored)
			{
				Kind: "StatefulSet", Namespace: "signoz", Name: "chi-signoz-clickhouse",
				Status: "healthy", MountedConfigMaps: []string{"chi-zk-conf"},
				Containers: []ContainerInput{
					{Name: "udf-init", Image: "alpine:3.18", IsInit: true, Command: []string{"sh", "-c", `wget "https://github.com/SigNoz/signoz/releases/download/v1/bin.tar.gz"`}},
					{Name: "clickhouse", Image: "clickhouse/clickhouse-server:24.1"},
				},
			},
			{
				Kind: "StatefulSet", Namespace: "signoz", Name: "signoz-zookeeper",
				PodLabels: map[string]string{"app": "zk"}, Status: "healthy",
				Containers: []ContainerInput{{Name: "zookeeper", Image: "bitnami/zookeeper:3.9"}},
			},
			{
				Kind: "Deployment", Namespace: "kube-system", Name: "coredns",
				PodLabels: map[string]string{"k8s-app": "kube-dns"}, Status: "healthy",
				Containers: []ContainerInput{{Name: "coredns", Image: "registry.k8s.io/coredns/coredns:v1.11.1"}},
			},
			// 2. ArgoCD platform namespace Secret matching -> argocd-redis
			{
				Kind: "Deployment", Namespace: "argocd", Name: "argocd-server", Status: "healthy",
				Containers: []ContainerInput{{
					Name: "argocd-server", Image: "quay.io/argoproj/argocd:v2.13",
					Env: []EnvInput{{Name: "REDIS_PASSWORD", SecretRef: "argocd-redis"}},
				}},
			},
			{
				Kind: "Deployment", Namespace: "argocd", Name: "argocd-redis", Status: "healthy",
				Containers: []ContainerInput{{Name: "redis", Image: "redis:7.2-alpine"}},
			},
			// 3. ClickHouse backup CronJob with shell variables + `--host` + S3 URL
			{
				Kind: "StatefulSet", Namespace: "clickhouse", Name: "chi-timeline",
				PodLabels: map[string]string{"app": "chi-timeline"}, Status: "healthy",
				Containers: []ContainerInput{{Name: "clickhouse", Image: "clickhouse/clickhouse-server:25.3"}},
			},
			{
				Kind: "CronJob", Namespace: "clickhouse", Name: "clickhouse-backup-daily", Status: "healthy",
				Containers: []ContainerInput{{
					Name: "backup", Image: "clickhouse/clickhouse-server:25.3",
					Command: []string{"/bin/bash", "-ec"},
					Args: []string{
						`STAMP=$(date -u +%Y-%m-%d)
ch() { clickhouse-client --host clickhouse-timeline --user "$CH_USER" "$@"; }
ch -q "BACKUP ALL TO S3('https://skh-prod-backups.s3.us-east-1.amazonaws.com/daily/${STAMP}/')"`,
					},
				}},
			},
			// 4. Native sidecar + mounted ConfigMap bare .svc + Cloud SQL proxy sidecar + initContainer pg_isready -h
			{
				Kind: "Deployment", Namespace: "ate-system", Name: "atenet-router",
				Status: "healthy", MountedConfigMaps: []string{"router-conf"},
				Containers: []ContainerInput{{Name: "router", Image: "cr.agentgateway.dev/agentgateway:v1.7"}},
			},
			{
				Kind: "Deployment", Namespace: "ate-system", Name: "ate-api-server",
				PodLabels: map[string]string{"app": "ate-api"}, Status: "healthy",
				Containers: []ContainerInput{
					{
						Name: "objectstore-plugin", Image: "ghcr.io/kagent-dev/substrate/objectstore-plugin:v1",
						IsSidecar: true,
						Env:       []EnvInput{{Name: "AWS_ENDPOINT_URL", Value: "http://rustfs.ate-system.svc:9000"}},
					},
					{
						Name: "istio-proxy", Image: "istio/proxyv2:1.22",
						IsSidecar: true,
						Env:       []EnvInput{{Name: "SOME_URL", Value: "http://app-postgres.app.svc:5432"}},
					},
					{Name: "api", Image: "ghcr.io/kagent-dev/substrate/api:v1"},
				},
			},
			{
				Kind: "StatefulSet", Namespace: "ate-system", Name: "rustfs",
				PodLabels: map[string]string{"app": "rustfs"}, Status: "healthy",
				Containers: []ContainerInput{{Name: "rustfs", Image: "rustfs/rustfs:latest"}},
			},
			{
				Kind: "Deployment", Namespace: "app", Name: "billing-api", Status: "healthy",
				Containers: []ContainerInput{
					{
						Name: "wait-for-db", Image: "postgres:17-alpine", IsInit: true,
						Command: []string{"sh", "-c", "until pg_isready -h app-postgres -p 5432; do sleep 2; done"},
					},
					{
						Name: "cloud-sql-proxy", Image: "gcr.io/cloud-sql-connectors/cloud-sql-proxy:2.14",
						IsSidecar: true,
						Args:      []string{"my-proj:us-east1:billing-db"},
					},
					{Name: "billing", Image: "acme/billing:v1", Ports: []int{8080}},
				},
			},
			{
				Kind: "Deployment", Namespace: "app", Name: "disk-checker", Status: "healthy",
				Containers: []ContainerInput{{
					Name: "check", Image: "busybox:1.36",
					Command: []string{"sh", "-c", "du -h app-postgres"},
				}},
			},
			{
				Kind: "StatefulSet", Namespace: "app", Name: "app-postgres",
				PodLabels: map[string]string{"app": "app-postgres"}, Status: "healthy",
				Containers: []ContainerInput{{Name: "postgres", Image: "postgres:17"}},
			},
			// 5. envFrom ConfigMap SaaS hints
			{
				Kind: "Deployment", Namespace: "prod", Name: "radar-hub", Status: "healthy",
				Containers: []ContainerInput{{
					Name:              "hub",
					Image:             "acme/radar-hub:v1",
					EnvFromConfigMaps: []EnvFromRef{{Name: "radar-hub-vars"}},
				}},
			},
		},
	}

	g := Build(snap)

	// 1. Mounted CM XML pod-ordinal headless DNS + bare .svc + kube-dns ignored
	if e := findEdge(g, "chi-signoz-clickhouse", "signoz-zookeeper"); e == nil {
		t.Fatalf("expected chi-signoz-clickhouse -> signoz-zookeeper via XML pod-ordinal headless DNS")
	}
	if e := findEdge(g, "chi-signoz-clickhouse", "github.com"); e != nil {
		t.Fatalf("expected wget github.com download in initContainer NOT to emit External edge, got %+v", e)
	}
	if e := findEdge(g, "atenet-router", "ate-api-server"); e == nil {
		t.Fatalf("expected atenet-router -> ate-api-server via mounted ConfigMap bare .svc DNS")
	}
	if e := findEdge(g, "atenet-router", "coredns"); e != nil {
		t.Fatalf("expected nginx resolver kube-dns.kube-system.svc.cluster.local to be ignored, got %+v", e)
	}

	// 2. ArgoCD platform-namespace datastore Secret matching
	if e := findEdge(g, "argocd-server", "argocd-redis"); e == nil {
		t.Fatalf("expected argocd-server -> argocd-redis via Secret argocd-redis in platform namespace")
	}

	// 3. Shell script CronJob --host + S3 URL + initContainer pg_isready -h (and du -h ignored)
	if e := findEdge(g, "clickhouse-backup-daily", "chi-timeline"); e == nil {
		t.Fatalf("expected clickhouse-backup-daily -> chi-timeline via shell script --host clickhouse-timeline")
	}
	if e := findEdge(g, "clickhouse-backup-daily", "AWS S3"); e == nil {
		t.Fatalf("expected clickhouse-backup-daily -> AWS S3 via shell script S3 URL")
	}
	if e := findEdge(g, "billing-api", "app-postgres"); e == nil {
		t.Fatalf("expected billing-api -> app-postgres via initContainer pg_isready -h")
	}
	if e := findEdge(g, "disk-checker", "app-postgres"); e != nil {
		t.Fatalf("expected `du -h app-postgres` NOT to emit false host edge, got %+v", e)
	}

	// 4. Native sidecar & Cloud SQL proxy extracted; istio-proxy still skipped
	if e := findEdge(g, "ate-api-server", "rustfs"); e == nil {
		t.Fatalf("expected ate-api-server -> rustfs via native sidecar objectstore-plugin")
	}
	if e := findEdge(g, "ate-api-server", "app-postgres"); e != nil {
		t.Fatalf("expected istio-proxy sidecar env to remain ignored, got %+v", e)
	}
	if e := findEdge(g, "billing-api", "Google Cloud SQL"); e == nil {
		t.Fatalf("expected billing-api -> Google Cloud SQL via cloud-sql-proxy sidecar")
	}

	// 5. envFrom ConfigMap SaaS hints on radar-hub
	var hubNode, billingNode *Node
	for i := range g.Nodes {
		switch g.Nodes[i].Name {
		case "radar-hub":
			hubNode = &g.Nodes[i]
		case "billing-api":
			billingNode = &g.Nodes[i]
		}
	}
	if billingNode == nil || billingNode.Layer == LayerPlatform || billingNode.Provenance.Image != "acme/billing:v1" {
		t.Fatalf("expected billing-api with cloud-sql-proxy sidecar to keep primary app container classification, got %+v", billingNode)
	}
	if hubNode == nil {
		t.Fatalf("expected radar-hub node")
	}
	gotProviders := map[string]bool{}
	for _, h := range hubNode.ExternalHints {
		gotProviders[h.Provider] = true
	}
	for _, want := range []string{"PostHog", "WorkOS", "Slack", "Stripe"} {
		if !gotProviders[want] {
			t.Fatalf("expected radar-hub ExternalHints to include %s via envFrom ConfigMap, got %+v", want, hubNode.ExternalHints)
		}
	}
}

func TestBuild_SecurityHygieneDeterminismAndBounds(t *testing.T) {
	// 1. Secret hygiene, @-in-password URL, display/CORS env var, business *-system namespace,
	//    presence-aware selector, neutral status preservation, LB 0 ready, and deterministic builds.
	zeroReady := 0
	snap := Snapshot{
		Workloads: []WorkloadInput{
			{
				Kind:              "Deployment",
				Namespace:         "payments-system",
				Name:              "checkout",
				PodLabels:         map[string]string{"app": "checkout"},
				ReadyReplicas:     1,
				DesiredReplicas:   1,
				Status:            "healthy",
				MountedConfigMaps: []string{"app-cfg"},
				Containers: []ContainerInput{{
					Name:  "app",
					Image: "acme/checkout:v1",
					Env: []EnvInput{
						{Name: "POSTGRES_PASSWORD", Value: "correct.horse.battery.staple"},
						{Name: "OPENAI_API_KEY", Value: "sk.secret.leak.example.com"},
						{Name: "AMQP_URL", Value: "amqp://user:p@ss.secret.net@rabbit:5672/vhost"},
						{Name: "APOSTROPHE_AMQP_URL", Value: "amqp://user:p@ss.secret.net'word@rabbit:5672/vhost"},
						{Name: "TEMPLATE_AMQP_URL", Value: "amqp://user:p@ss.secret.net@$(RABBIT_HOST):5672/vhost"},
						{Name: "IPV6_AUTH_URL", Value: "http://user:p@ss.secret.net@[::1]:8080/api"},
						{Name: "PUBLIC_URL", Value: "http://redis:6379"},
					},
				}},
			},
			{
				Kind:            "StatefulSet",
				Namespace:       "payments-system",
				Name:            "rabbit",
				PodLabels:       map[string]string{"app": "rabbit", "role": ""},
				ReadyReplicas:   1,
				DesiredReplicas: 1,
				Status:          "healthy",
				Containers:      []ContainerInput{{Name: "rabbit", Image: "rabbitmq:3.13"}},
			},
			{
				Kind:            "StatefulSet",
				Namespace:       "payments-system",
				Name:            "redis",
				PodLabels:       map[string]string{"app": "redis"},
				ReadyReplicas:   1,
				DesiredReplicas: 1,
				Status:          "healthy",
				Containers:      []ContainerInput{{Name: "redis", Image: "redis:7"}},
			},
			{
				Kind:            "Deployment",
				Namespace:       "neutral-ns",
				Name:            "idle-svc",
				PodLabels:       map[string]string{"app": "idle"},
				ReadyReplicas:   0,
				DesiredReplicas: 0,
				Status:          "neutral",
				Containers:      []ContainerInput{{Name: "app", Image: "acme/idle:v1"}},
			},
		},
		Services: []ServiceInput{
			{
				Namespace: "payments-system",
				Name:      "rabbit",
				Type:      "ClusterIP",
				Selector:  map[string]string{"app": "rabbit", "role": ""},
				Ports:     []ServicePortInput{{Port: 5672}},
			},
			{
				Namespace:      "payments-system",
				Name:           "redis",
				Type:           "LoadBalancer",
				ExternalName:   "lb.payments.example.com",
				ReadyEndpoints: &zeroReady,
				Selector:       map[string]string{"app": "redis"},
				Ports:          []ServicePortInput{{Port: 6379}},
			},
			{
				Namespace: "payments-system",
				Name:      "strict-match",
				Type:      "ClusterIP",
				Selector:  map[string]string{"app": "checkout", "role": ""},
				Ports:     []ServicePortInput{{Port: 8080}},
			},
		},
		ConfigMaps: map[string]map[string]string{
			"payments-system/app-cfg": {
				"app.yaml": "urls: ['https://rabbit:5672','amqp://user:p,part.s3.net:5672,tail@rabbit:5672/vhost']\nurl: amqp://user:p,host=part.s3.net,tail@rabbit:5672/vhost\nurl2: amqp://user:p',part.s3.net:5672,tail@rabbit:5672/vhost\nurl3: 'amqp://user:p''part.s3.net:5672,tail@rabbit:5672/vhost'\nurl4: \"amqp://user:p\\\"part.s3.net:5672@rabbit:5672/vhost\"\n",
			},
		},
		KEDATriggers: []KEDATriggerInput{
			{
				Namespace:        "payments-system",
				TargetGroup:      "apps",
				TargetKind:       "Deployment",
				TargetName:       "checkout",
				ScaledObjectName: "checkout-q",
				TriggerType:      "rabbitmq",
				Address:          "amqp://user:p,part.secret.net,tail@rabbit:5672/vhost",
			},
		},
	}

	g1 := Build(snap)
	g2 := Build(snap)

	// No secret value or @-in-password host fragment may leak into External nodes.
	for _, n := range g1.Nodes {
		if n.Layer == LayerExternal {
			t.Fatalf("unexpected External node leaked from secret/userinfo/display env: %+v", n)
		}
		if n.Name == "checkout" && n.Layer == LayerPlatform {
			t.Fatalf("business namespace payments-system must not be classified as platform: %+v", n)
		}
		if n.Name == "lb.payments.example.com" && n.Status != "degraded" {
			t.Fatalf("LoadBalancer with 0 ready endpoints must report degraded status, got %q", n.Status)
		}
		if n.Name == "idle-svc" && n.Status != "neutral" {
			t.Fatalf("all-neutral workload must stay neutral, got %q", n.Status)
		}
	}
	if e := findEdge(g1, "checkout", "rabbit"); e == nil {
		t.Fatalf("expected checkout -> rabbit edge extracted cleanly past @-in-password userinfo")
	}
	if e := findEdge(g1, "checkout", "redis"); e != nil {
		t.Fatalf("PUBLIC_URL display env must not create dependency edge to redis, got %+v", e)
	}
	for _, d := range g1.Domains {
		if d.Name == "neutral-ns" && d.Status != "neutral" {
			t.Fatalf("all-neutral domain must stay neutral, got %q", d.Status)
		}
	}
	// Presence-aware selector: Service/strict-match requires key "role" == "", so checkout (lacking "role") must not match.
	if selectorMatches(map[string]string{"app": "checkout", "role": ""}, map[string]string{"app": "checkout"}) {
		t.Fatalf("selectorMatches must reject missing key even when required value is empty string")
	}
	if !selectorMatches(map[string]string{"app": "rabbit", "role": ""}, map[string]string{"app": "rabbit", "role": ""}) {
		t.Fatalf("selectorMatches must match present empty-string label")
	}

	// Repeated builds on the same snapshot produce identical JSON bytes (modulo GeneratedAt).
	g1.GeneratedAt = time.Time{}
	g2.GeneratedAt = time.Time{}
	b1, err1 := json.Marshal(g1)
	b2, err2 := json.Marshal(g2)
	if err1 != nil || err2 != nil {
		t.Fatalf("marshal failed: %v / %v", err1, err2)
	}
	if string(b1) != string(b2) {
		t.Fatalf("expected deterministic identical JSON across repeated Build calls")
	}

	// 2. Two-bridge fan-out guard: 32 srcs -> mid1 -> mid2 -> 32 dsts (32*32=1024 > maxContractionProduct) must NOT explode.
	fanSnap := Snapshot{}
	fanSnap.Workloads = append(fanSnap.Workloads,
		WorkloadInput{Kind: "Deployment", Namespace: "kube-system", Name: "z-proxy", PodLabels: map[string]string{"app": "z-proxy"}, Status: "healthy", ReadyReplicas: 1, DesiredReplicas: 1, Containers: []ContainerInput{{Name: "p", Image: "envoy:v1"}}},
		WorkloadInput{Kind: "Deployment", Namespace: "kube-system", Name: "a-proxy", PodLabels: map[string]string{"app": "a-proxy"}, Status: "healthy", ReadyReplicas: 1, DesiredReplicas: 1, Containers: []ContainerInput{{Name: "p", Image: "envoy:v1"}}},
	)
	for i := 0; i < 32; i++ {
		sName := fmt.Sprintf("src-%02d", i)
		dName := fmt.Sprintf("dst-%02d", i)
		fanSnap.Workloads = append(fanSnap.Workloads,
			WorkloadInput{Kind: "Deployment", Namespace: "app", Name: sName, PodLabels: map[string]string{"app": sName}, Status: "healthy", ReadyReplicas: 1, DesiredReplicas: 1, Containers: []ContainerInput{{Name: "a", Image: "acme/s:v1"}}},
			WorkloadInput{Kind: "Deployment", Namespace: "app", Name: dName, PodLabels: map[string]string{"app": dName}, Status: "healthy", ReadyReplicas: 1, DesiredReplicas: 1, Containers: []ContainerInput{{Name: "a", Image: "acme/d:v1"}}},
		)
		fanSnap.Services = append(fanSnap.Services,
			ServiceInput{Namespace: "app", Name: sName, Selector: map[string]string{"app": sName}, Ports: []ServicePortInput{{Port: 8080}}},
			ServiceInput{Namespace: "app", Name: dName, Selector: map[string]string{"app": dName}, Ports: []ServicePortInput{{Port: 8080}}},
		)
		fanSnap.Flows = append(fanSnap.Flows,
			FlowInput{SourceNamespace: "app", SourceWorkload: sName, SourceKind: "Workload", DestNamespace: "kube-system", DestWorkload: "z-proxy", DestKind: "Workload", Connections: 1, Protocol: "http"},
			FlowInput{SourceNamespace: "kube-system", SourceWorkload: "a-proxy", SourceKind: "Workload", DestNamespace: "app", DestWorkload: dName, DestKind: "Workload", Connections: 1, Protocol: "http"},
		)
	}
	fanSnap.Flows = append(fanSnap.Flows, FlowInput{
		SourceNamespace: "kube-system", SourceWorkload: "z-proxy", SourceKind: "Workload",
		DestNamespace: "kube-system", DestWorkload: "a-proxy", DestKind: "Workload",
		Connections: 1, Protocol: "http",
	})
	fanGraph := Build(fanSnap)
	contractedCount := 0
	for _, e := range fanGraph.Edges {
		if e.Contracted {
			contractedCount++
		}
	}
	if contractedCount > 0 {
		t.Fatalf("expected 32x32 two-bridge contraction to be guarded (0 contracted edges), got %d", contractedCount)
	}

	// 3. Single two-hop bridge preserves non-alphabetical Via hop order (z-proxy -> a-proxy).
	hopSnap := Snapshot{
		Workloads: []WorkloadInput{
			{Kind: "Deployment", Namespace: "app", Name: "web", PodLabels: map[string]string{"app": "web"}, Status: "healthy", ReadyReplicas: 1, DesiredReplicas: 1, Containers: []ContainerInput{{Name: "a", Image: "acme/web:v1"}}},
			{Kind: "Deployment", Namespace: "kube-system", Name: "z-proxy", Status: "healthy", ReadyReplicas: 1, DesiredReplicas: 1, Containers: []ContainerInput{{Name: "p", Image: "envoy:v1"}}},
			{Kind: "Deployment", Namespace: "kube-system", Name: "a-proxy", Status: "healthy", ReadyReplicas: 1, DesiredReplicas: 1, Containers: []ContainerInput{{Name: "p", Image: "envoy:v1"}}},
			{Kind: "Deployment", Namespace: "app", Name: "api", PodLabels: map[string]string{"app": "api"}, Status: "healthy", ReadyReplicas: 1, DesiredReplicas: 1, Containers: []ContainerInput{{Name: "a", Image: "acme/api:v1"}}},
		},
		Services: []ServiceInput{
			{Namespace: "app", Name: "web", Selector: map[string]string{"app": "web"}, Ports: []ServicePortInput{{Port: 8080}}},
			{Namespace: "app", Name: "api", Selector: map[string]string{"app": "api"}, Ports: []ServicePortInput{{Port: 8080}}},
		},
		Flows: []FlowInput{
			{SourceNamespace: "app", SourceWorkload: "web", SourceKind: "Workload", DestNamespace: "kube-system", DestWorkload: "z-proxy", DestKind: "Workload", Connections: 2, Protocol: "http"},
			{SourceNamespace: "kube-system", SourceWorkload: "z-proxy", SourceKind: "Workload", DestNamespace: "kube-system", DestWorkload: "a-proxy", DestKind: "Workload", Connections: 2, Protocol: "http"},
			{SourceNamespace: "kube-system", SourceWorkload: "a-proxy", SourceKind: "Workload", DestNamespace: "app", DestWorkload: "api", DestKind: "Workload", Connections: 2, Protocol: "http"},
		},
	}
	hopGraph := Build(hopSnap)
	hopEdge := findEdge(hopGraph, "web", "api")
	if hopEdge == nil || !hopEdge.Contracted || len(hopEdge.Via) != 2 || hopEdge.Via[0] != "z-proxy" || hopEdge.Via[1] != "a-proxy" {
		t.Fatalf("expected contracted Via order [z-proxy a-proxy], got %+v", hopEdge)
	}

	// 4. Same-named Deployment and CronJob in the same namespace: kind-qualified traffic attaches
	//    only to the Deployment, while ambiguous kindless traffic is dropped rather than misattributed.
	kindSnap := Snapshot{
		Workloads: []WorkloadInput{
			{Kind: "Deployment", Namespace: "shop", Name: "api", PodLabels: map[string]string{"app": "api"}, Status: "healthy", ReadyReplicas: 1, DesiredReplicas: 1, Containers: []ContainerInput{{Name: "a", Image: "acme/api:v1"}}},
			{Kind: "CronJob", Namespace: "shop", Name: "api", Status: "healthy", Containers: []ContainerInput{{Name: "a", Image: "acme/api-cron:v1"}}},
			{Kind: "StatefulSet", Namespace: "shop", Name: "db", PodLabels: map[string]string{"app": "db"}, Status: "healthy", ReadyReplicas: 1, DesiredReplicas: 1, Containers: []ContainerInput{{Name: "db", Image: "postgres:16"}}},
			{Kind: "StatefulSet", Namespace: "shop", Name: "cache", PodLabels: map[string]string{"app": "cache"}, Status: "healthy", ReadyReplicas: 1, DesiredReplicas: 1, Containers: []ContainerInput{{Name: "r", Image: "redis:7"}}},
		},
		Services: []ServiceInput{
			{Namespace: "shop", Name: "api", Selector: map[string]string{"app": "api"}, Ports: []ServicePortInput{{Port: 8080}}},
			{Namespace: "shop", Name: "db", Selector: map[string]string{"app": "db"}, Ports: []ServicePortInput{{Port: 5432}}},
			{Namespace: "shop", Name: "cache", Selector: map[string]string{"app": "cache"}, Ports: []ServicePortInput{{Port: 6379}}},
		},
		Flows: []FlowInput{
			{SourceKind: "Workload", SourceNamespace: "shop", SourceWorkload: "api", SourceWorkloadKind: "Deployment", DestKind: "Workload", DestNamespace: "shop", DestWorkload: "db", DestWorkloadKind: "StatefulSet", Connections: 5, Protocol: "tcp", Port: 5432},
			{SourceKind: "Pod", SourceNamespace: "shop", SourceName: "api", SourceWorkload: "api", DestKind: "Pod", DestNamespace: "shop", DestName: "cache", DestWorkload: "cache", DestWorkloadKind: "StatefulSet", Connections: 5, Protocol: "tcp", Port: 6379},
			{SourceKind: "Workload", SourceNamespace: "shop", SourceWorkload: "cache", SourceWorkloadKind: "StatefulSet", DestKind: "Service", DestNamespace: "shop", DestName: "api", DestWorkload: "api", Connections: 5, Protocol: "http", Port: 8080},
		},
	}
	kindGraph := Build(kindSnap)
	var gotDeployDB, gotCronDB, gotAnyCache, gotServiceAPI bool
	for _, e := range kindGraph.Edges {
		if e.Source == "wl/shop/Deployment/api" && e.Target == "wl/shop/StatefulSet/db" {
			gotDeployDB = true
		}
		if e.Source == "wl/shop/CronJob/api" && e.Target == "wl/shop/StatefulSet/db" {
			gotCronDB = true
		}
		if e.Source == "wl/shop/Deployment/api" && e.Target == "wl/shop/StatefulSet/cache" || e.Source == "wl/shop/CronJob/api" && e.Target == "wl/shop/StatefulSet/cache" {
			gotAnyCache = true
		}
		if e.Source == "wl/shop/StatefulSet/cache" && e.Target == "wl/shop/Deployment/api" {
			gotServiceAPI = true
		}
	}
	if !gotDeployDB || gotCronDB || gotAnyCache || !gotServiceAPI {
		t.Fatalf("unexpected kind resolution: deploy->db=%v cron->db=%v ambiguous->cache=%v svc->api=%v (edges=%+v)", gotDeployDB, gotCronDB, gotAnyCache, gotServiceAPI, kindGraph.Edges)
	}

	// 5. Equally sized Helm domains sharing the same display name in different namespaces sort deterministically by ID.
	tieSnap := Snapshot{
		Workloads: []WorkloadInput{
			{Kind: "Deployment", Namespace: "ns-a", Name: "svc-a", Labels: map[string]string{"app.kubernetes.io/instance": "backend"}, Status: "healthy", Containers: []ContainerInput{{Name: "a", Image: "acme/a:v1"}}},
			{Kind: "Deployment", Namespace: "ns-b", Name: "svc-b", Labels: map[string]string{"app.kubernetes.io/instance": "backend"}, Status: "healthy", Containers: []ContainerInput{{Name: "b", Image: "acme/b:v1"}}},
		},
	}
	var firstOrder []string
	for iter := 0; iter < 25; iter++ {
		tg := Build(tieSnap)
		order := make([]string, len(tg.Domains))
		for i, d := range tg.Domains {
			order[i] = d.ID
		}
		if iter == 0 {
			firstOrder = order
		} else if strings.Join(order, ",") != strings.Join(firstOrder, ",") {
			t.Fatalf("non-deterministic domain sort order: got %v want %v", order, firstOrder)
		}
	}
}

func TestBuild_SystemNamespaceOperatorClassification(t *testing.T) {
	snap := Snapshot{
		Workloads: []WorkloadInput{
			// *-controller-system and *-operator-system namespaces classify as platform directly.
			{Kind: "Deployment", Namespace: "podcertificate-controller-system", Name: "podcertificate-controller", Status: "healthy", Containers: []ContainerInput{{Name: "c", Image: "registry.example/podcert:v1"}}},
			{Kind: "Deployment", Namespace: "custom-operator-system", Name: "custom-webhook", Status: "healthy", PodLabels: map[string]string{"app": "custom-webhook"}, Containers: []ContainerInput{{Name: "w", Image: "registry.example/webhook:v1"}}},
			// *-system namespace hosting a cluster-wide controller propagates platform to siblings,
			// while respecting an explicit radar.skyhook.io/layer annotation.
			{Kind: "Deployment", Namespace: "ate-system", Name: "ate-controller", HasClusterOperatorRBAC: true, ClusterOperatorRole: "ate-controller", Status: "healthy", Containers: []ContainerInput{{Name: "c", Image: "registry.example/ate:v1"}}},
			{Kind: "Deployment", Namespace: "ate-system", Name: "ate-idp-server", PodLabels: map[string]string{"app": "ate-idp"}, Status: "healthy", Containers: []ContainerInput{{Name: "idp", Image: "registry.example/ate-idp:v1"}}},
			{Kind: "Deployment", Namespace: "ate-system", Name: "ate-pinned-app", PodLabels: map[string]string{"app": "ate-pinned"}, Annotations: map[string]string{"radar.skyhook.io/layer": "service"}, Status: "healthy", Containers: []ContainerInput{{Name: "a", Image: "registry.example/ate-app:v1"}}},
			// Business *-system namespace without controllers or DaemonSets stays business.
			{Kind: "Deployment", Namespace: "payments-system", Name: "checkout", PodLabels: map[string]string{"app": "checkout"}, Status: "healthy", Containers: []ContainerInput{{Name: "c", Image: "registry.example/checkout:v1"}}},
		},
		Services: []ServiceInput{
			{Namespace: "custom-operator-system", Name: "custom-webhook", Selector: map[string]string{"app": "custom-webhook"}, Ports: []ServicePortInput{{Port: 443}}},
			{Namespace: "ate-system", Name: "ate-idp", Selector: map[string]string{"app": "ate-idp"}, Ports: []ServicePortInput{{Port: 8080}}},
			{Namespace: "ate-system", Name: "ate-pinned", Selector: map[string]string{"app": "ate-pinned"}, Ports: []ServicePortInput{{Port: 8080}}},
			{Namespace: "payments-system", Name: "checkout", Selector: map[string]string{"app": "checkout"}, Ports: []ServicePortInput{{Port: 8080}}},
		},
	}

	g := Build(snap)
	layerByName := make(map[string]Layer)
	for _, n := range g.Nodes {
		layerByName[n.Name] = n.Layer
	}
	if layerByName["podcertificate-controller"] != LayerPlatform {
		t.Fatalf("podcertificate-controller: got %q, want platform", layerByName["podcertificate-controller"])
	}
	if layerByName["custom-webhook"] != LayerPlatform {
		t.Fatalf("custom-webhook: got %q, want platform", layerByName["custom-webhook"])
	}
	if layerByName["ate-idp-server"] != LayerPlatform {
		t.Fatalf("ate-idp-server sibling in ate-system: got %q, want platform", layerByName["ate-idp-server"])
	}
	if layerByName["ate-pinned-app"] != LayerService {
		t.Fatalf("ate-pinned-app with explicit layer annotation: got %q, want service", layerByName["ate-pinned-app"])
	}
	if layerByName["checkout"] != LayerService {
		t.Fatalf("payments-system/checkout business workload: got %q, want service", layerByName["checkout"])
	}
}

func TestBuild_SharedConfigMapSelfHeadlessServiceNoFalseCycle(t *testing.T) {
	// Reproduces Bitnami Redis chart pattern: redis-master and redis-replicas both
	// mount shared ConfigMap redis-scripts (which contains start-replica.sh referencing
	// redis-headless), and redis-headless selects BOTH workloads. Only redis-replicas has
	// the explicit REDIS_MASTER_HOST env var pointing to redis-headless.
	snap := Snapshot{
		Workloads: []WorkloadInput{
			{
				Kind:              "StatefulSet",
				Namespace:         "redis",
				Name:              "redis-master",
				Status:            "healthy",
				PodLabels:         map[string]string{"app.kubernetes.io/name": "redis", "app.kubernetes.io/component": "master"},
				MountedConfigMaps: []string{"redis-scripts"},
				Containers:        []ContainerInput{{Name: "redis", Image: "bitnami/redis:7.2"}},
			},
			{
				Kind:              "StatefulSet",
				Namespace:         "redis",
				Name:              "redis-replicas",
				Status:            "healthy",
				PodLabels:         map[string]string{"app.kubernetes.io/name": "redis", "app.kubernetes.io/component": "replica"},
				MountedConfigMaps: []string{"redis-scripts"},
				Containers: []ContainerInput{{
					Name:  "redis",
					Image: "bitnami/redis:7.2",
					Env:   []EnvInput{{Name: "REDIS_MASTER_HOST", Value: "redis-headless"}},
				}},
			},
		},
		Services: []ServiceInput{
			{
				Namespace: "redis",
				Name:      "redis-headless",
				Selector:  map[string]string{"app.kubernetes.io/name": "redis"},
				Ports:     []ServicePortInput{{Port: 6379}},
			},
		},
		ConfigMaps: map[string]map[string]string{
			"redis/redis-scripts": {
				"start-master.sh":  "#!/bin/bash\nexec redis-server",
				"start-replica.sh": "#!/bin/bash\nexec redis-server --replicaof redis-headless.redis.svc.cluster.local 6379",
			},
		},
	}

	g := Build(snap)
	hasReplicaToMaster := false
	hasMasterToReplica := false
	for _, e := range g.Edges {
		if e.Source == "wl/redis/StatefulSet/redis-replicas" && e.Target == "wl/redis/StatefulSet/redis-master" {
			hasReplicaToMaster = true
		}
		if e.Source == "wl/redis/StatefulSet/redis-master" && e.Target == "wl/redis/StatefulSet/redis-replicas" {
			hasMasterToReplica = true
		}
	}
	if !hasReplicaToMaster {
		t.Fatalf("expected redis-replicas -> redis-master edge via REDIS_MASTER_HOST, got edges: %+v", g.Edges)
	}
	if hasMasterToReplica {
		t.Fatalf("must not emit bogus redis-master -> redis-replicas edge from shared mounted ConfigMap referencing self-selecting headless Service")
	}
}

func TestBuild_ContractFixes_CRFoldedGroupAnnotationsAndLayerOverride(t *testing.T) {
	// Verifies:
	// 1. Folded CR workloads carry MemberRef.Group ("apps") rather than empty core group.
	// 2. Explicit radar.skyhook.io/layer survives propagateLeafPlatform (even when only called by platform).
	// 3. Operator CRs honor radar.skyhook.io/layer and app.skyhook.io/app grouping.
	snap := Snapshot{
		OperatorCRs: []OperatorCRInput{
			{
				Group:       "postgresql.cnpg.io",
				Kind:        "Cluster",
				Namespace:   "shop",
				Name:        "orders-db",
				Tech:        "postgres",
				Instances:   2,
				Status:      "healthy",
				Annotations: map[string]string{"app.skyhook.io/app": "checkout-suite"},
				AssociatedNames: []string{
					"orders-db-pooler",
				},
			},
			{
				Group:       "postgresql.cnpg.io",
				Kind:        "Cluster",
				Namespace:   "kube-system",
				Name:        "pinned-db",
				Tech:        "postgres",
				Instances:   1,
				Status:      "healthy",
				Annotations: map[string]string{"radar.skyhook.io/layer": "data"},
			},
		},
		Workloads: []WorkloadInput{
			{
				Kind:       "Deployment",
				Namespace:  "shop",
				Name:       "orders-db-pooler",
				Status:     "healthy",
				Containers: []ContainerInput{{Name: "pgbouncer", Image: "ghcr.io/cloudnative-pg/pgbouncer:1.21"}},
			},
			{
				Kind:        "Deployment",
				Namespace:   "shop",
				Name:        "orders-api",
				Status:      "healthy",
				Annotations: map[string]string{"app.skyhook.io/app": "checkout-suite"},
				PodLabels:   map[string]string{"app": "orders-api"},
				Containers:  []ContainerInput{{Name: "api", Image: "registry.example/orders:v1"}},
			},
			// Annotated data store called ONLY by a platform workload must keep LayerData.
			{
				Kind:        "StatefulSet",
				Namespace:   "shop",
				Name:        "pinned-cache",
				Status:      "healthy",
				Annotations: map[string]string{"radar.skyhook.io/layer": "data"},
				PodLabels:   map[string]string{"app": "pinned-cache"},
				Containers:  []ContainerInput{{Name: "redis", Image: "redis:7"}},
			},
			{
				Kind:      "Deployment",
				Namespace: "monitoring",
				Name:      "prometheus",
				Status:    "healthy",
				Containers: []ContainerInput{{
					Name:  "prom",
					Image: "prom/prometheus:v2",
					Env:   []EnvInput{{Name: "CACHE_HOST", Value: "pinned-cache.shop.svc.cluster.local"}},
				}},
			},
		},
		Services: []ServiceInput{
			{Namespace: "shop", Name: "orders-api", Selector: map[string]string{"app": "orders-api"}, Ports: []ServicePortInput{{Port: 8080}}},
			{Namespace: "shop", Name: "pinned-cache", Selector: map[string]string{"app": "pinned-cache"}, Ports: []ServicePortInput{{Port: 6379}}},
		},
	}

	g := Build(snap)
	var ordersDB, pinnedDB, pinnedCache *Node
	for i := range g.Nodes {
		switch g.Nodes[i].Name {
		case "orders-db":
			ordersDB = &g.Nodes[i]
		case "pinned-db":
			pinnedDB = &g.Nodes[i]
		case "pinned-cache":
			pinnedCache = &g.Nodes[i]
		}
	}
	if ordersDB == nil {
		t.Fatalf("missing orders-db node")
	}
	foundPooler := false
	for _, m := range ordersDB.Members {
		if m.Name == "orders-db-pooler" {
			foundPooler = true
			if m.Group != "apps" {
				t.Fatalf("folded CR member group = %q, want %q", m.Group, "apps")
			}
		}
	}
	if !foundPooler {
		t.Fatalf("expected orders-db-pooler folded into orders-db members: %+v", ordersDB.Members)
	}
	if ordersDB.DomainID != "domain/ann/checkout-suite" {
		t.Fatalf("expected orders-db grouped via app.skyhook.io/app=checkout-suite, got %q", ordersDB.DomainID)
	}
	if pinnedDB == nil || pinnedDB.Layer != LayerData {
		t.Fatalf("expected pinned-db CR with radar.skyhook.io/layer=data to stay data, got %+v", pinnedDB)
	}
	if pinnedCache == nil || pinnedCache.Layer != LayerData {
		t.Fatalf("expected pinned-cache with radar.skyhook.io/layer=data to survive propagateLeafPlatform, got %+v", pinnedCache)
	}
}

func slicesContains(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}
