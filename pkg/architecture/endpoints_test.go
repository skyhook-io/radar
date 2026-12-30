package architecture

import (
	"fmt"
	"strings"
	"testing"
)

func TestIsBlockedDisplayEnvName_RepoTokenAware(t *testing.T) {
	notBlocked := []string{
		"REPORTING_DB_HOST",
		"APP_REPORTING_DB_HOST",
		"REPORTS_API_URL",
		"FINANCE_REPORTS_URL",
		"reporting.db.host",
		"REPORT_SERVICE_ENDPOINT",
	}
	for _, name := range notBlocked {
		if isBlockedDisplayEnvName(name) {
			t.Errorf("isBlockedDisplayEnvName(%q) = true, want false", name)
		}
		if !envNameSignalsDependency(name) {
			t.Errorf("envNameSignalsDependency(%q) = false, want true", name)
		}
	}

	blocked := []string{
		"REPO",
		"GIT_REPO",
		"REPO_URL",
		"APP_REPO_URL",
		"CODE_REPO",
		"GITHUB_REPOSITORY",
		"REPOSITORY_URL",
		"git.repo.url",
	}
	for _, name := range blocked {
		if !isBlockedDisplayEnvName(name) {
			t.Errorf("isBlockedDisplayEnvName(%q) = false, want true", name)
		}
	}

	// End-to-end verification: REPORTING_DB_HOST and REPORTS_API_URL extract cleanly while GIT_REPO / REPO_URL / GITHUB_REPOSITORY stay dropped.
	snap := Snapshot{
		Workloads: []WorkloadInput{{
			Kind: "Deployment", Namespace: "finance", Name: "reporter", Status: "healthy",
			Containers: []ContainerInput{{
				Name:  "app",
				Image: "acme/reporter:v1",
				Env: []EnvInput{
					{Name: "REPORTING_DB_HOST", Value: "reporting-db.prod.acme.io:5432"},
					{Name: "REPORTS_API_URL", Value: "https://reports.prod.acme.io/v1"},
					{Name: "GIT_REPO", Value: "https://git.internal.acme.io/repo"},
					{Name: "REPO_URL", Value: "https://repos.acme.io/app"},
					{Name: "GITHUB_REPOSITORY", Value: "https://src.acme.io/org/repo"},
				},
			}},
		}},
	}
	ep := BuildEndpoints(snap)
	hosts := map[string]OutboundEndpoint{}
	for _, ob := range ep.Outbound {
		hosts[ob.Host] = ob
	}
	if _, ok := hosts["reporting-db.prod.acme.io"]; !ok {
		t.Fatalf("expected reporting-db.prod.acme.io from REPORTING_DB_HOST, got %+v", ep.Outbound)
	}
	if _, ok := hosts["reports.prod.acme.io"]; !ok {
		t.Fatalf("expected reports.prod.acme.io from REPORTS_API_URL, got %+v", ep.Outbound)
	}
	for _, forbidden := range []string{"git.internal.acme.io", "repos.acme.io", "src.acme.io"} {
		if _, ok := hosts[forbidden]; ok {
			t.Fatalf("expected blocked repo host %q to be excluded, got %+v", forbidden, ep.Outbound)
		}
	}
}

func TestMountedConfigMap_KeyAwareExtractionAndCommentSchemaFiltering(t *testing.T) {
	snap := Snapshot{
		Workloads: []WorkloadInput{{
			Kind: "Deployment", Namespace: "shop", Name: "payments-api", Status: "healthy",
			MountedConfigMaps: []string{"app-config"},
			Containers: []ContainerInput{{
				Name:  "app",
				Image: "acme/payments-api:v1",
			}},
		}},
		ConfigMaps: map[string]map[string]string{
			"shop/app-config": {
				"application.yaml": `
# Commented endpoint should never extract:
# payments:
#   baseUrl: https://commented-yaml.acme.io
// C-style comment URL https://commented-slash.acme.io
payments:
  baseUrl: https://api.prod.acme.io/v2 # inline comment https://inline-comment.acme.io
  callbackUrl: https://callback-blocked.acme.io/hook
  apiKey: https://secret-key-blocked.acme.io/v1
spring:
  datasource:
    url: jdbc:postgresql://pg-orders.prod.acme.io:5432/orders
docs:
  url: https://docs.prod.acme.io/guide
schema:
  url: https://json-schema.org/draft/2020-12/schema
  xmlUrl: http://www.w3.org/2001/XMLSchema-instance
  githubUrl: https://github.com/acme/payments
  k8sUrl: https://kubernetes.io/docs/concepts/
  apacheUrl: https://www.apache.org/licenses/LICENSE-2.0
  exampleUrl: https://example.com/v1
`,
				"billing.properties": `
# billing.endpoint=https://commented-prop.acme.io
billing.endpoint=https://billing.prod.acme.io:8443/v1
`,
				"warehouse.ini": `
[warehouse]
;api_url = https://commented-ini.acme.io/v1
api_url = https://warehouse.prod.acme.io/v1
`,
				"settings.json": `{
  "$schema": "https://json-schema.org/draft-07/schema",
  "shipping": {
    "apiUrl": "https://shipping.prod.acme.io/v1"
  }
}`,
				"logback.xml": `
<!-- https://xml-comment.acme.io/ignore -->
<configuration xmlns="http://www.w3.org/2001/XMLSchema" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">
  <appender name="STDOUT"/>
</configuration>
`,
			},
		},
	}

	ep := BuildEndpoints(snap)
	got := map[string]OutboundEndpoint{}
	for _, ob := range ep.Outbound {
		got[fmt.Sprintf("%s:%d", ob.Host, ob.Port)] = ob
	}

	wantPresent := []string{
		"api.prod.acme.io:443",
		"pg-orders.prod.acme.io:5432",
		"billing.prod.acme.io:8443",
		"warehouse.prod.acme.io:443",
		"shipping.prod.acme.io:443",
	}
	for _, w := range wantPresent {
		if _, ok := got[w]; !ok {
			t.Errorf("expected custom domain %s from mounted ConfigMap, got %+v", w, ep.Outbound)
		}
	}

	wantAbsent := []string{
		"commented-yaml.acme.io",
		"commented-slash.acme.io",
		"inline-comment.acme.io",
		"commented-prop.acme.io",
		"commented-ini.acme.io",
		"xml-comment.acme.io",
		"callback-blocked.acme.io",
		"secret-key-blocked.acme.io",
		"docs.prod.acme.io",
		"json-schema.org",
		"www.w3.org",
		"github.com",
		"kubernetes.io",
		"www.apache.org",
		"example.com",
	}
	for _, ob := range ep.Outbound {
		for _, bad := range wantAbsent {
			if ob.Host == bad {
				t.Errorf("forbidden comment/schema/blocked host %q leaked into outbound: %+v", bad, ob)
			}
		}
	}

	// Verify Build() also wires the custom domains without leaking schema/comment URLs.
	g := Build(snap)
	if findEdge(g, "payments-api", "acme.io") == nil {
		t.Fatalf("expected Build() to include custom domain external edge from mounted application.yaml")
	}
	for _, bad := range []string{"w3.org", "json-schema.org", "github.com", "kubernetes.io", "apache.org", "example.com"} {
		if n := findNode(g, bad); n != nil {
			t.Errorf("Build() must not emit schema/docs External node %q, got %+v", bad, n)
		}
	}
}

func TestBuildEndpoints_DistinctEntriesOutboundCloudIdentitiesAndCoverage(t *testing.T) {
	readyTwo := 2
	readyOne := 1
	readyZero := 0

	workloads := []WorkloadInput{
		{
			Kind: "Deployment", Namespace: "shop", Name: "api", Status: "healthy",
			ReadyReplicas: 2, DesiredReplicas: 2,
			PodLabels:          map[string]string{"app": "api"},
			ServiceAccountName: "shop-api-sa",
			MountedSecrets:     []string{"stripe-synced"},
			Containers: []ContainerInput{
				{
					Name:  "api",
					Image: "acme/shop-api:v1",
					Env: []EnvInput{
						// Distinct RDS hosts (must NOT collapse into one "AWS RDS" entry!)
						{Name: "ORDERS_DB_URL", Value: "postgresql://orders-db.abc.us-east-1.rds.amazonaws.com:5432/orders"},
						{Name: "ANALYTICS_DB_URL", Value: "postgresql://analytics-db.xyz.us-east-1.rds.amazonaws.com:5432/analytics"},
						// Distinct subdomains (must NOT collapse to partner.io!)
						{Name: "PARTNER_API_URL", Value: "https://api.partner.io/v1"},
						{Name: "PARTNER_BILLING_URL", Value: "https://billing.partner.io/v2"},
						// Tagged private DNS from dependency-named env var
						{Name: "LEDGER_DB_HOST", Value: "ledger.us-east-1.ec2.internal:5432"},
						// ExternalName Service reference -> private .corp DNS
						{Name: "ERP_API_URL", Value: "http://legacy-erp:8080"},
						// Filtered hosts (must be skipped!)
						{Name: "LOCAL_API_URL", Value: "http://localhost:8080"},
						{Name: "CLUSTER_API_URL", Value: "http://admin-svc.shop.svc.cluster.local:9090"},
						{Name: "RAW_PRIV_IP_URL", Value: "http://10.12.0.5:8080"},
						// Opaque Secret DB env var -> MUST NOT appear in outbound[], MUST count in uninspectedSecretWorkloads
						{Name: "DATABASE_URL", SecretRef: "shop-db-secret", SecretKey: "url"},
						// Exact non-secret cloud resource literal values
						{Name: "S3_BUCKET", Value: "acme-prod-uploads"},
						{Name: "SQS_QUEUE_URL", Value: "https://sqs.us-east-1.amazonaws.com/123456789012/orders"},
						{Name: "SNS_TOPIC_ARN", Value: "arn:aws:sns:us-east-1:123456789012:order-events"},
						{Name: "DYNAMODB_TABLE", Value: "orders-ledger-v2"},
						{Name: "GCS_BUCKET", Value: "acme-gcp-assets"},
						{Name: "PUBSUB_TOPIC", Value: "projects/acme-prod/topics/events"},
						// Secret-backed / credential-looking cloud env vars -> MUST be skipped from cloudIdentities!
						{Name: "AWS_S3_BUCKET", Value: "should-not-read-secret", SecretRef: "secret-bucket", SecretKey: "name"},
						{Name: "AWS_SQS_QUEUE_URL", Value: "https://user:pass@sqs.us-east-1.amazonaws.com/123/secret"},
						{Name: "GCS_BUCKET_NAME", Value: "AKIAIOSFODNN7EXAMPLE"},
					},
				},
				{
					Name:      "cloud-sql-proxy",
					Image:     "gcr.io/cloud-sql-connectors/cloud-sql-proxy:2.11.0",
					IsSidecar: true,
					Args: []string{
						"--instances=acme-prod:us-central1:orders-sql=tcp:5432",
						"acme-prod:us-central1:analytics-sql",
					},
				},
			},
		},
		{
			Kind: "Deployment", Namespace: "shop", Name: "admin", Status: "healthy",
			ReadyReplicas: 1, DesiredReplicas: 1,
			PodLabels: map[string]string{"app": "admin"},
			Containers: []ContainerInput{{
				Name:  "admin",
				Image: "acme/shop-admin:v1",
				Env: []EnvInput{
					// Pure credential secret (password only) -> MUST NOT count as uninspected endpoint secret!
					{Name: "POSTGRES_PASSWORD", SecretRef: "pg-pass", SecretKey: "password"},
				},
			}},
		},
		// Sole in-namespace Postgres StatefulSet (verifies sole-local-DB Secret heuristic NEVER leaks into outbound[])
		{
			Kind: "StatefulSet", Namespace: "shop", Name: "postgres", Status: "healthy",
			ReadyReplicas: 1, DesiredReplicas: 1,
			PodLabels:  map[string]string{"app": "postgres"},
			Containers: []ContainerInput{{Name: "postgres", Image: "postgres:16", Ports: []int{5432}}},
		},
	}

	// Add 24 extra fan-out callers to api.stripe.com to verify caller bounding (maxOutboundCallers=20).
	for i := 0; i < 24; i++ {
		workloads = append(workloads, WorkloadInput{
			Kind: "Deployment", Namespace: "shop", Name: fmt.Sprintf("worker-%02d", i), Status: "healthy",
			Containers: []ContainerInput{{
				Name:  "worker",
				Image: "acme/worker:v1",
				Env:   []EnvInput{{Name: "STRIPE_API_URL", Value: "https://api.stripe.com/v1"}},
			}},
		})
	}

	snap := Snapshot{
		Workloads: workloads,
		Services: []ServiceInput{
			{Namespace: "shop", Name: "api-svc", Type: "ClusterIP", Selector: map[string]string{"app": "api"}, Ports: []ServicePortInput{{Port: 8080}}, ReadyEndpoints: &readyTwo},
			{Namespace: "shop", Name: "admin-svc", Type: "ClusterIP", Selector: map[string]string{"app": "admin"}, Ports: []ServicePortInput{{Port: 9090}}, ReadyEndpoints: &readyOne},
			{Namespace: "shop", Name: "postgres", Type: "ClusterIP", Selector: map[string]string{"app": "postgres"}, Ports: []ServicePortInput{{Port: 5432}}, ReadyEndpoints: &readyOne},
			{Namespace: "shop", Name: "legacy-erp", Type: "ExternalName", ExternalName: "erp.corp.internal", Ports: []ServicePortInput{{Port: 8080}}},
			{
				Namespace: "shop", Name: "public-lb", Type: "LoadBalancer",
				Selector:            map[string]string{"app": "api"},
				Ports:               []ServicePortInput{{Port: 80}, {Port: 443}},
				LoadBalancerIngress: []string{"a1b2c3.elb.us-east-1.amazonaws.com", "34.120.0.10"},
				ReadyEndpoints:      &readyTwo,
			},
			{Namespace: "shop", Name: "zero-svc", Type: "ClusterIP", Selector: map[string]string{"app": "missing"}, Ports: []ServicePortInput{{Port: 80}}, ReadyEndpoints: &readyZero},
		},
		Entries: []EntryInput{
			// Multi-host Ingress with distinct per-host backends (must NOT collapse into +1 hosts!)
			{
				Group: "networking.k8s.io", Kind: "Ingress", Namespace: "shop", Name: "shop-ingress",
				Hosts:  []string{"api.acme.io", "*.admin.acme.io"},
				HasTLS: true,
				Targets: []EntryTarget{
					{Host: "api.acme.io", ServiceNamespace: "shop", ServiceName: "api-svc", Port: 8080, Protocol: "HTTPS", Path: "/api"},
					{Host: "*.admin.acme.io", ServiceNamespace: "shop", ServiceName: "admin-svc", Port: 9090, Protocol: "HTTPS", Path: "/"},
				},
			},
			// Gateway API HTTPRoute (accepted)
			{
				Group: "gateway.networking.k8s.io", Kind: "HTTPRoute", Namespace: "shop", Name: "gw-api",
				Hosts:    []string{"gw.acme.io"},
				Accepted: true,
				Targets:  []EntryTarget{{ServiceNamespace: "shop", ServiceName: "api-svc", Port: 8080, Protocol: "HTTP"}},
			},
			// Gateway API GRPCRoute (rejected)
			{
				Group: "gateway.networking.k8s.io", Kind: "GRPCRoute", Namespace: "shop", Name: "gw-grpc",
				Hosts:    []string{"grpc.acme.io"},
				Rejected: true,
				Targets:  []EntryTarget{{ServiceNamespace: "shop", ServiceName: "api-svc", Port: 50051, Protocol: "gRPC"}},
			},
			// Gateway API TCPRoute (unknown status, hostless)
			{
				Group: "gateway.networking.k8s.io", Kind: "TCPRoute", Namespace: "shop", Name: "gw-tcp",
				Targets: []EntryTarget{{ServiceNamespace: "shop", ServiceName: "api-svc", Port: 9000, Protocol: "TCP"}},
			},
			// OpenShift Route (accepted)
			{
				Group: "route.openshift.io", Kind: "Route", Namespace: "shop", Name: "ocp-api",
				Hosts:    []string{"ocp.apps.acme.io"},
				Accepted: true,
				HasTLS:   true,
				Targets:  []EntryTarget{{ServiceNamespace: "shop", ServiceName: "api-svc", Port: 8080, Protocol: "HTTPS"}},
			},
			// Traefik IngressRoute with per-host targets
			{
				Group: "traefik.io", Kind: "IngressRoute", Namespace: "shop", Name: "traefik-shop",
				Hosts: []string{"t-api.acme.io", "t-admin.acme.io"},
				Targets: []EntryTarget{
					{Host: "t-api.acme.io", ServiceNamespace: "shop", ServiceName: "api-svc", Port: 8080, Protocol: "HTTP"},
					{Host: "t-admin.acme.io", ServiceNamespace: "shop", ServiceName: "admin-svc", Port: 9090, Protocol: "HTTP"},
				},
			},
		},
		ExternalSecretRefs: []ExternalSecretRefInput{
			{
				Namespace:        "shop",
				Name:             "stripe-es",
				TargetSecretName: "stripe-synced",
				SecretStoreName:  "aws-secretsmanager",
				SecretStoreKind:  "ClusterSecretStore",
				RemoteKeys:       []string{"prod/shop/stripe"},
			},
		},
		ServiceAccountAnnotations: map[string]map[string]string{
			"shop/shop-api-sa": {
				"eks.amazonaws.com/role-arn":     "arn:aws:iam::123456789012:role/shop-api",
				"iam.gke.io/gcp-service-account": "shop-api@acme-prod.iam.gserviceaccount.com",
			},
		},
		TrafficStatus: "not_requested",
	}

	ep := BuildEndpoints(snap)

	// 1. Entries checks: every host distinct, exact per-host backends, wildcard, routeStatus, LB ingress (all ports).
	entryByKey := map[string]EndpointEntry{}
	entryByKeyPort := map[string]EndpointEntry{}
	for _, e := range ep.Entries {
		entryByKey[e.Kind+":"+e.Name+":"+e.Host] = e
		entryByKeyPort[fmt.Sprintf("%s:%s:%s:%d", e.Kind, e.Name, e.Host, e.Port)] = e
	}

	apiIng, ok := entryByKey["Ingress:shop-ingress:api.acme.io"]
	if !ok {
		t.Fatalf("missing Ingress api.acme.io entry; got %+v", ep.Entries)
	}
	if apiIng.Wildcard || len(apiIng.Backends) != 1 || apiIng.Backends[0].ServiceName != "api-svc" {
		t.Fatalf("api.acme.io must have ONLY api-svc backend (not admin-svc), got %+v", apiIng)
	}
	if apiIng.Backends[0].ReadyEndpoints == nil || *apiIng.Backends[0].ReadyEndpoints != 2 {
		t.Fatalf("expected api-svc readyEndpoints=2, got %+v", apiIng.Backends[0].ReadyEndpoints)
	}
	if len(apiIng.Backends[0].Workloads) != 1 || apiIng.Backends[0].Workloads[0].Name != "api" {
		t.Fatalf("expected api-svc workload=api, got %+v", apiIng.Backends[0].Workloads)
	}

	adminIng, ok := entryByKey["Ingress:shop-ingress:*.admin.acme.io"]
	if !ok {
		t.Fatalf("missing Ingress *.admin.acme.io entry (must not collapse into +1 hosts!)")
	}
	if !adminIng.Wildcard || len(adminIng.Backends) != 1 || adminIng.Backends[0].ServiceName != "admin-svc" {
		t.Fatalf("*.admin.acme.io must be wildcard with ONLY admin-svc backend, got %+v", adminIng)
	}

	if e, ok := entryByKey["HTTPRoute:gw-api:gw.acme.io"]; !ok || e.RouteStatus != "accepted" || e.Port != 0 || len(e.Backends) != 1 || e.Backends[0].Port != 8080 {
		t.Fatalf("expected accepted HTTPRoute gw.acme.io with external Port=0 and backend Port=8080, got %+v (ok=%v)", e, ok)
	}
	if e, ok := entryByKey["GRPCRoute:gw-grpc:grpc.acme.io"]; !ok || e.RouteStatus != "rejected" || e.Port != 0 || len(e.Backends) != 1 || e.Backends[0].Port != 50051 {
		t.Fatalf("expected rejected GRPCRoute grpc.acme.io with external Port=0 and backend Port=50051, got %+v (ok=%v)", e, ok)
	}
	if e, ok := entryByKey["TCPRoute:gw-tcp:"]; !ok || e.RouteStatus != "unknown" || e.Port != 0 || len(e.Backends) != 1 || e.Backends[0].Port != 9000 {
		t.Fatalf("expected unknown-status TCPRoute with external Port=0 and backend Port=9000, got %+v (ok=%v)", e, ok)
	}
	if e, ok := entryByKey["Route:ocp-api:ocp.apps.acme.io"]; !ok || e.RouteStatus != "accepted" || e.Protocol != "HTTPS" || e.Port != 443 {
		t.Fatalf("expected accepted HTTPS OpenShift Route on Port=443, got %+v (ok=%v)", e, ok)
	}
	if e, ok := entryByKey["IngressRoute:traefik-shop:t-admin.acme.io"]; !ok || e.Port != 0 || len(e.Backends) != 1 || e.Backends[0].ServiceName != "admin-svc" || e.Backends[0].Port != 9090 {
		t.Fatalf("expected Traefik t-admin.acme.io with external Port=0 and backend admin-svc:9090, got %+v (ok=%v)", e, ok)
	}
	for _, wantLB := range []string{
		"Service:public-lb:a1b2c3.elb.us-east-1.amazonaws.com:80",
		"Service:public-lb:a1b2c3.elb.us-east-1.amazonaws.com:443",
		"Service:public-lb:34.120.0.10:80",
		"Service:public-lb:34.120.0.10:443",
	} {
		if _, ok := entryByKeyPort[wantLB]; !ok {
			t.Fatalf("expected multi-port LoadBalancer entry %s in entries[], got %+v", wantLB, ep.Entries)
		}
	}

	// 2. Outbound checks: exact (host, port), no brand/apex collapse, private DNS tagged, caller bounding.
	obByKey := map[string]OutboundEndpoint{}
	for _, ob := range ep.Outbound {
		obByKey[fmt.Sprintf("%s:%d", ob.Host, ob.Port)] = ob
	}

	for _, rdsHost := range []string{
		"orders-db.abc.us-east-1.rds.amazonaws.com:5432",
		"analytics-db.xyz.us-east-1.rds.amazonaws.com:5432",
	} {
		ob, ok := obByKey[rdsHost]
		if !ok {
			t.Fatalf("expected distinct RDS host %s in outbound[], got %+v", rdsHost, ep.Outbound)
		}
		if ob.Provider != "AWS RDS" || ob.HostScope != "public" {
			t.Fatalf("expected provider=AWS RDS hostScope=public on %s, got %+v", rdsHost, ob)
		}
	}
	for _, partnerHost := range []string{"api.partner.io:443", "billing.partner.io:443"} {
		if _, ok := obByKey[partnerHost]; !ok {
			t.Fatalf("expected distinct partner subdomain %s (not collapsed to partner.io), got %+v", partnerHost, ep.Outbound)
		}
	}

	erp, ok := obByKey["erp.corp.internal:8080"]
	if !ok || erp.HostScope != "private" {
		t.Fatalf("expected private ExternalName host erp.corp.internal:8080, got %+v (ok=%v)", erp, ok)
	}
	ledger, ok := obByKey["ledger.us-east-1.ec2.internal:5432"]
	if !ok || ledger.HostScope != "private" {
		t.Fatalf("expected private env host ledger.us-east-1.ec2.internal:5432, got %+v (ok=%v)", ledger, ok)
	}

	for _, ob := range ep.Outbound {
		if ob.Host == "localhost" || strings.HasSuffix(ob.Host, ".cluster.local") || ob.Host == "10.12.0.5" || ob.Host == "postgres" {
			t.Fatalf("forbidden host %q leaked into outbound[]", ob.Host)
		}
	}

	stripe, ok := obByKey["api.stripe.com:443"]
	if !ok {
		t.Fatalf("expected api.stripe.com:443 in outbound[]")
	}
	if stripe.Provider != "Stripe" || len(stripe.Callers) != maxOutboundCallers || stripe.TotalCallers != 24 || !stripe.Truncated {
		t.Fatalf("expected bounded Stripe callers (20 of 24, truncated=true), got len=%d total=%d truncated=%v provider=%q",
			len(stripe.Callers), stripe.TotalCallers, stripe.Truncated, stripe.Provider)
	}

	// 3. CloudIdentities checks.
	cidByKey := map[string]CloudIdentityRef{}
	for _, cid := range ep.CloudIdentities {
		cidByKey[cid.Kind+":"+cid.Identifier] = cid
	}
	wantCIDs := []struct {
		key   string
		store string
	}{
		{"external_secret_ref:prod/shop/stripe", "aws-secretsmanager"},
		{"aws_iam_role:arn:aws:iam::123456789012:role/shop-api", ""},
		{"gcp_service_account:shop-api@acme-prod.iam.gserviceaccount.com", ""},
		{"gcp_cloud_sql:acme-prod:us-central1:orders-sql", ""},
		{"gcp_cloud_sql:acme-prod:us-central1:analytics-sql", ""},
		{"aws_s3_bucket:acme-prod-uploads", ""},
		{"aws_sqs:https://sqs.us-east-1.amazonaws.com/123456789012/orders", ""},
		{"aws_sns:arn:aws:sns:us-east-1:123456789012:order-events", ""},
		{"aws_dynamodb:orders-ledger-v2", ""},
		{"gcp_gcs_bucket:acme-gcp-assets", ""},
		{"gcp_pubsub:projects/acme-prod/topics/events", ""},
	}
	for _, w := range wantCIDs {
		cid, ok := cidByKey[w.key]
		if !ok {
			t.Errorf("missing expected CloudIdentityRef %q; got %+v", w.key, ep.CloudIdentities)
			continue
		}
		if w.store != "" && cid.Store != w.store {
			t.Errorf("CloudIdentityRef %q store = %q, want %q", w.key, cid.Store, w.store)
		}
		if len(cid.Workloads) != 1 || cid.Workloads[0].Name != "api" {
			t.Errorf("CloudIdentityRef %q workloads = %+v, want [shop/Deployment/api]", w.key, cid.Workloads)
		}
	}
	for _, bad := range []string{
		"aws_s3_bucket:should-not-read-secret",
		"aws_sqs:https://user:pass@sqs.us-east-1.amazonaws.com/123/secret",
		"gcp_gcs_bucket:AKIAIOSFODNN7EXAMPLE",
	} {
		if _, ok := cidByKey[bad]; ok {
			t.Errorf("secret-backed or credential-looking CloudIdentityRef %q must never be emitted", bad)
		}
	}

	// 4. Domains & Coverage checks.
	if len(ep.Domains) == 0 {
		t.Fatalf("expected non-empty Domains summary")
	}
	if !ep.Coverage.ServicesComplete || !ep.Coverage.WorkloadsComplete || !ep.Coverage.ServiceAccountsComplete {
		t.Fatalf("expected complete coverage flags, got %+v", ep.Coverage)
	}
	if ep.Coverage.TrafficStatus != "not_requested" {
		t.Fatalf("expected trafficStatus=not_requested, got %q", ep.Coverage.TrafficStatus)
	}
	if ep.Coverage.UninspectedSecretWorkloads != 1 {
		t.Fatalf("expected uninspectedSecretWorkloads=1 (api only, not admin's POSTGRES_PASSWORD), got %d", ep.Coverage.UninspectedSecretWorkloads)
	}
}

func TestCloudIdentity_StrictAllowlistValidation(t *testing.T) {
	valid := []struct {
		kind, env, val string
	}{
		{"aws_s3_bucket", "S3_BUCKET", "acme-prod-uploads.v2"},
		{"aws_sqs", "SQS_QUEUE_URL", "https://sqs.us-east-1.amazonaws.com/123456789012/orders.fifo"},
		{"aws_sqs", "SQS_QUEUE_NAME", "orders-queue.fifo"},
		{"aws_sqs", "SQS_QUEUE_NAME", "arn:aws:sqs:us-east-1:123456789012:orders"},
		{"aws_sns", "SNS_TOPIC_ARN", "arn:aws:sns:us-east-1:123456789012:order-events.fifo"},
		{"aws_sns", "SNS_TOPIC_ARN", "order-events"},
		{"aws_dynamodb", "DYNAMODB_TABLE", "orders_ledger-v2.prod"},
		{"aws_dynamodb", "DYNAMODB_TABLE", "arn:aws:dynamodb:us-east-1:123456789012:table/orders-v2"},
		{"gcp_gcs_bucket", "GCS_BUCKET", "acme_gcp-assets.prod"},
		{"gcp_pubsub", "PUBSUB_TOPIC", "projects/acme-prod/topics/order-events"},
		{"gcp_pubsub", "PUBSUB_SUBSCRIPTION", "projects/acme-prod/subscriptions/orders-sub"},
		{"gcp_pubsub", "PUBSUB_TOPIC", "order-events-v1"},
		{"gcp_cloud_sql", "", "acme-prod:us-central1:orders-db"},
	}
	for _, tc := range valid {
		if !isValidCloudIdentityValue(tc.kind, tc.env, tc.val) {
			t.Errorf("isValidCloudIdentityValue(%q, %q, %q) = false, want true", tc.kind, tc.env, tc.val)
		}
	}

	maliciousOrInvalid := []struct {
		kind, env, val string
	}{
		// Query strings, fragments, userinfo, whitespace
		{"aws_sqs", "SQS_QUEUE_URL", "https://sqs.us-east-1.amazonaws.com/123456789012/orders?AWSAccessKeyId=AKIA123"},
		{"aws_sqs", "SQS_QUEUE_URL", "https://sqs.us-east-1.amazonaws.com/123456789012/orders#secret"},
		{"aws_sqs", "SQS_QUEUE_URL", "https://user:pass@sqs.us-east-1.amazonaws.com/123456789012/orders"},
		{"aws_sqs", "SQS_QUEUE_URL", "https://evil.example.com/steal"},
		{"aws_sqs", "SQS_QUEUE_URL", "not-a-url-queue"},
		{"aws_sqs", "SQS_QUEUE_NAME", "queue with spaces"},
		// S3 bucket rules (no uppercase, no IP, no "..", no secrets/keys)
		{"aws_s3_bucket", "S3_BUCKET", "UPPERCASE-BUCKET"},
		{"aws_s3_bucket", "S3_BUCKET", "192.168.1.1"},
		{"aws_s3_bucket", "S3_BUCKET", "bad..bucket"},
		{"aws_s3_bucket", "S3_BUCKET", "ab"},
		{"aws_s3_bucket", "S3_BUCKET", "bucket?sig=abc"},
		{"aws_s3_bucket", "S3_BUCKET", "AKIAIOSFODNN7EXAMPLE"},
		// SNS / DynamoDB / GCS / PubSub / Cloud SQL
		{"aws_sns", "SNS_TOPIC_ARN", "arn:aws:iam::123456789012:role/not-sns"},
		{"aws_sns", "SNS_TOPIC_ARN", "topic#frag"},
		{"aws_dynamodb", "DYNAMODB_TABLE", "postgresql://user:pass@db:5432/app"},
		{"aws_dynamodb", "DYNAMODB_TABLE", "eyJhbGciOiJIUzI1NiJ9.payload.sig"},
		{"aws_dynamodb", "DYNAMODB_TABLE", "ab"},
		{"aws_dynamodb", "DYNAMODB_TABLE", "$(DYNAMO_TABLE)"},
		{"gcp_gcs_bucket", "GCS_BUCKET", "BadUpperBucket"},
		{"gcp_gcs_bucket", "GCS_BUCKET", "10.0.0.1"},
		{"gcp_gcs_bucket", "GCS_BUCKET", "gs://bucket-with-scheme"},
		{"gcp_pubsub", "PUBSUB_TOPIC", "projects/acme/secrets/db-pass"},
		{"gcp_pubsub", "PUBSUB_TOPIC", "projects/acme-prod/topics/events?key=secret"},
		{"gcp_pubsub", "PUBSUB_TOPIC", "user@example.com"},
		{"gcp_cloud_sql", "", "bad-instance-no-colons"},
		{"gcp_cloud_sql", "", "acme:us-central1:db?password=123"},
	}
	for _, tc := range maliciousOrInvalid {
		if isValidCloudIdentityValue(tc.kind, tc.env, tc.val) {
			t.Errorf("isValidCloudIdentityValue(%q, %q, %q) = true, want false", tc.kind, tc.env, tc.val)
		}
	}
}

func TestMountedConfigMap_SelectedItemsOnly(t *testing.T) {
	snap := Snapshot{
		Workloads: []WorkloadInput{
			{
				Kind: "Deployment", Namespace: "shop", Name: "svc-a", Status: "healthy",
				MountedConfigMaps:    []string{"shared-cfg"},
				MountedConfigMapKeys: map[string][]string{"shared-cfg": {"service-a.yaml"}},
				Containers:           []ContainerInput{{Name: "app", Image: "acme/svc-a:v1"}},
			},
			{
				Kind: "Deployment", Namespace: "shop", Name: "svc-all", Status: "healthy",
				MountedConfigMaps: []string{"shared-cfg"},
				Containers:        []ContainerInput{{Name: "app", Image: "acme/svc-all:v1"}},
			},
		},
		ConfigMaps: map[string]map[string]string{
			"shop/shared-cfg": {
				"service-a.yaml": "payments:\n  baseUrl: https://a.prod.acme.io\n",
				"service-b.yaml": "payments:\n  baseUrl: https://b.prod.acme.io\n",
			},
		},
	}

	ep := BuildEndpoints(snap)
	callersByHost := map[string][]string{}
	for _, ob := range ep.Outbound {
		for _, c := range ob.Callers {
			callersByHost[ob.Host] = append(callersByHost[ob.Host], c.Component)
		}
	}
	if len(callersByHost["a.prod.acme.io"]) != 2 {
		t.Fatalf("expected both svc-a and svc-all to call a.prod.acme.io, got %v", callersByHost["a.prod.acme.io"])
	}
	if len(callersByHost["b.prod.acme.io"]) != 1 || callersByHost["b.prod.acme.io"][0] != "svc-all" {
		t.Fatalf("expected ONLY svc-all (not svc-a!) to call b.prod.acme.io, got %v", callersByHost["b.prod.acme.io"])
	}
}

func TestSelfHostTargets_RespectsPerHostEntryTargets(t *testing.T) {
	snap := Snapshot{
		Workloads: []WorkloadInput{
			{
				Kind: "Deployment", Namespace: "shop", Name: "frontend", Status: "healthy",
				PodLabels: map[string]string{"app": "frontend"},
				Containers: []ContainerInput{{
					Name:  "web",
					Image: "acme/frontend:v1",
					Env:   []EnvInput{{Name: "API_BASE_URL", Value: "https://api.acme.io/v1"}},
				}},
			},
			{
				Kind: "Deployment", Namespace: "shop", Name: "api", Status: "healthy",
				PodLabels:  map[string]string{"app": "api"},
				Containers: []ContainerInput{{Name: "api", Image: "acme/api:v1"}},
			},
			{
				Kind: "Deployment", Namespace: "shop", Name: "admin", Status: "healthy",
				PodLabels:  map[string]string{"app": "admin"},
				Containers: []ContainerInput{{Name: "admin", Image: "acme/admin:v1"}},
			},
		},
		Services: []ServiceInput{
			{Namespace: "shop", Name: "api-svc", Type: "ClusterIP", Selector: map[string]string{"app": "api"}, Ports: []ServicePortInput{{Port: 8080}}},
			{Namespace: "shop", Name: "admin-svc", Type: "ClusterIP", Selector: map[string]string{"app": "admin"}, Ports: []ServicePortInput{{Port: 9090}}},
		},
		Entries: []EntryInput{{
			Group: "networking.k8s.io", Kind: "Ingress", Namespace: "shop", Name: "multi-host",
			Hosts:  []string{"api.acme.io", "admin.acme.io"},
			HasTLS: true,
			Targets: []EntryTarget{
				{Host: "api.acme.io", ServiceNamespace: "shop", ServiceName: "api-svc", Port: 8080, Protocol: "HTTPS"},
				{Host: "admin.acme.io", ServiceNamespace: "shop", ServiceName: "admin-svc", Port: 9090, Protocol: "HTTPS"},
			},
		}},
	}

	g := Build(snap)
	if findEdge(g, "frontend", "api") == nil {
		t.Fatalf("expected frontend -> api edge via api.acme.io Ingress host")
	}
	if e := findEdge(g, "frontend", "admin"); e != nil {
		t.Fatalf("frontend referencing api.acme.io must NOT wire to admin (admin.acme.io): %+v", e)
	}
}

func TestExternalSecret_StoreKindAndNamespaceDedupe(t *testing.T) {
	snap := Snapshot{
		Workloads: []WorkloadInput{
			{
				Kind: "Deployment", Namespace: "shop", Name: "svc-ns-store", Status: "healthy",
				MountedSecrets: []string{"ns-db-secret"},
				Containers:     []ContainerInput{{Name: "app", Image: "acme/a:v1"}},
			},
			{
				Kind: "Deployment", Namespace: "shop", Name: "svc-cluster-store", Status: "healthy",
				MountedSecrets: []string{"cluster-db-secret"},
				Containers:     []ContainerInput{{Name: "app", Image: "acme/b:v1"}},
			},
		},
		ExternalSecretRefs: []ExternalSecretRefInput{
			{
				Namespace:        "shop",
				Name:             "es-ns",
				TargetSecretName: "ns-db-secret",
				SecretStoreName:  "vault",
				SecretStoreKind:  "", // Defaults to SecretStore
				RemoteKeys:       []string{"prod/db"},
			},
			{
				Namespace:        "shop",
				Name:             "es-cluster",
				TargetSecretName: "cluster-db-secret",
				SecretStoreName:  "vault",
				SecretStoreKind:  "ClusterSecretStore",
				RemoteKeys:       []string{"prod/db"},
			},
		},
	}

	ep := BuildEndpoints(snap)
	var esRefs []CloudIdentityRef
	for _, cid := range ep.CloudIdentities {
		if cid.Kind == "external_secret_ref" {
			esRefs = append(esRefs, cid)
		}
	}
	if len(esRefs) != 2 {
		t.Fatalf("expected 2 distinct external_secret_ref items (SecretStore vs ClusterSecretStore), got %d: %+v", len(esRefs), esRefs)
	}
	byStoreKind := map[string]CloudIdentityRef{}
	for _, r := range esRefs {
		byStoreKind[r.StoreKind] = r
	}
	nsRef, okNS := byStoreKind["SecretStore"]
	clRef, okCL := byStoreKind["ClusterSecretStore"]
	if !okNS || !okCL {
		t.Fatalf("expected both SecretStore and ClusterSecretStore entries, got %+v", esRefs)
	}
	if len(nsRef.Workloads) != 1 || nsRef.Workloads[0].Name != "svc-ns-store" {
		t.Fatalf("SecretStore entry must map only to svc-ns-store, got %+v", nsRef.Workloads)
	}
	if len(clRef.Workloads) != 1 || clRef.Workloads[0].Name != "svc-cluster-store" {
		t.Fatalf("ClusterSecretStore entry must map only to svc-cluster-store, got %+v", clRef.Workloads)
	}
}

func TestBuildEndpoints_WildcardSelfHostDefaultBackendTrafficAndOpaqueSecrets(t *testing.T) {
	snap := Snapshot{
		Workloads: []WorkloadInput{
			{
				Kind: "Deployment", Namespace: "shop", Name: "api", Status: "healthy",
				PodLabels: map[string]string{"app": "api"},
				Containers: []ContainerInput{{
					Name:  "api",
					Image: "acme/api:v1",
					Env: []EnvInput{
						// Matches wildcard Ingress host *.acme.io -> must be suppressed from outbound[]
						{Name: "SELF_SUBDOMAIN_URL", Value: "https://internal.acme.io/v1"},
						// Distinct external domain -> must still extract even though VirtualService has "*"
						{Name: "PARTNER_API_URL", Value: "https://api.partner.io/v1"},
					},
					// Ordinary opaque K8s Secret imported via envFrom without ExternalSecret key metadata
					EnvFromSecrets: []EnvFromRef{{Name: "opaque-app-env"}},
				}},
			},
			{
				Kind: "Deployment", Namespace: "shop", Name: "fallback", Status: "healthy",
				PodLabels:  map[string]string{"app": "fallback"},
				Containers: []ContainerInput{{Name: "app", Image: "acme/fallback:v1"}},
			},
			{
				// Argo Rollout using spec.workloadRef (no inline pod template) must NOT inherit default SA IRSA role.
				Kind: "Rollout", Namespace: "shop", Name: "ref-rollout", Status: "healthy",
				UsesWorkloadRef: true,
			},
		},
		Services: []ServiceInput{
			{Namespace: "shop", Name: "api-svc", Type: "ClusterIP", Selector: map[string]string{"app": "api"}, Ports: []ServicePortInput{{Port: 8080}}},
			{Namespace: "shop", Name: "fallback-svc", Type: "ClusterIP", Selector: map[string]string{"app": "fallback"}, Ports: []ServicePortInput{{Port: 8080}}},
		},
		Entries: []EntryInput{
			// Ingress with BOTH a wildcard host rule AND a hostless defaultBackend (plus non-Service target).
			{
				Group: "networking.k8s.io", Kind: "Ingress", Namespace: "shop", Name: "wild-ing",
				Hosts:  []string{"*.acme.io"},
				HasTLS: true,
				Targets: []EntryTarget{
					{Host: "*.acme.io", ServiceNamespace: "shop", ServiceName: "api-svc", Port: 8080, Protocol: "HTTPS"},
					{Host: "", ServiceNamespace: "shop", ServiceName: "fallback-svc", Port: 8080, Protocol: "HTTP"},
				},
			},
			// Istio VirtualService with bare "*" host and Traefik non-Service target.
			{
				Group: "networking.istio.io", Kind: "VirtualService", Namespace: "shop", Name: "wild-vs",
				Hosts: []string{"*"},
				Targets: []EntryTarget{
					{ServiceNamespace: "shop", ServiceName: "api-svc", Port: 8080},
					{ServiceNamespace: "shop", ServiceName: "custom-ts", NonServiceRef: true, TargetGroup: "traefik.io", TargetKind: "TraefikService"},
				},
			},
		},
		ServiceAccountAnnotations: map[string]map[string]string{
			"shop/default": {
				"eks.amazonaws.com/role-arn": "arn:aws:iam::123456789012:role/shop-default",
			},
		},
		Flows: []FlowInput{
			// DirectionUnknown must be skipped from outbound[].
			{
				SourceKind: "Workload", SourceNamespace: "shop", SourceWorkload: "api", SourceWorkloadKind: "Deployment",
				DestKind: "External", DestName: "unconfirmed.partner.io", Port: 443, Protocol: "TCP", Connections: 10,
				DirectionUnknown: true,
			},
			// Unresolved source workload must be skipped (never invent Kind="Workload").
			{
				SourceKind: "Pod", SourceNamespace: "shop", SourceWorkload: "ghost-workload",
				DestKind: "External", DestName: "ghost.partner.io", Port: 443, Protocol: "TCP", Connections: 5,
			},
			// Resolved source workload with confirmed direction -> included with Group="apps".
			{
				SourceKind: "Workload", SourceNamespace: "shop", SourceWorkload: "api", SourceWorkloadKind: "Deployment",
				DestKind: "External", DestName: "confirmed.partner.io", Port: 443, Protocol: "TCP", Connections: 8, RequestRate: 10, ErrorRate: 0.2,
			},
		},
		TrafficSource: "hubble",
		TrafficStatus: "active",
	}

	ep := BuildEndpoints(snap)

	// 1. Entries: wildcard *.acme.io, hostless Ingress defaultBackend (Host=""), and VirtualService Host="*" with non-Service Kind/Group.
	var sawWildIng, sawDefaultBackend, sawWildVS bool
	for _, e := range ep.Entries {
		switch {
		case e.Kind == "Ingress" && e.Host == "*.acme.io":
			sawWildIng = true
			if !e.Wildcard || len(e.Backends) != 1 || e.Backends[0].ServiceName != "api-svc" {
				t.Fatalf("unexpected *.acme.io Ingress entry: %+v", e)
			}
			if e.Backends[0].Kind != "" || e.Backends[0].Group != "" {
				t.Fatalf("core Service backend must omit Kind/Group, got %+v", e.Backends[0])
			}
			if len(e.Backends[0].Workloads) != 1 || e.Backends[0].Workloads[0].Group != "apps" {
				t.Fatalf("expected Deployment workload Group=apps, got %+v", e.Backends[0].Workloads)
			}
		case e.Kind == "Ingress" && e.Host == "":
			sawDefaultBackend = true
			if len(e.Backends) != 1 || e.Backends[0].ServiceName != "fallback-svc" {
				t.Fatalf("expected hostless Ingress defaultBackend -> fallback-svc, got %+v", e)
			}
		case e.Kind == "VirtualService" && e.Host == "*":
			sawWildVS = true
			if !e.Wildcard {
				t.Fatalf("expected VirtualService '*' to set Wildcard=true")
			}
			var sawNonSvc bool
			for _, b := range e.Backends {
				if b.ServiceName == "custom-ts" && b.Kind == "TraefikService" && b.Group == "traefik.io" {
					sawNonSvc = true
				}
			}
			if !sawNonSvc {
				t.Fatalf("expected non-Service backend Kind/Group on VirtualService, got %+v", e.Backends)
			}
		}
	}
	if !sawWildIng || !sawDefaultBackend || !sawWildVS {
		t.Fatalf("missing expected entries: sawWildIng=%v sawDefaultBackend=%v sawWildVS=%v (%+v)", sawWildIng, sawDefaultBackend, sawWildVS, ep.Entries)
	}

	// 2. Outbound: internal.acme.io suppressed by *.acme.io; DirectionUnknown & unresolved flows dropped; partner & confirmed flow kept with Group="apps".
	obByHost := map[string]OutboundEndpoint{}
	for _, ob := range ep.Outbound {
		obByHost[ob.Host] = ob
	}
	for _, forbidden := range []string{"internal.acme.io", "unconfirmed.partner.io", "ghost.partner.io"} {
		if _, ok := obByHost[forbidden]; ok {
			t.Fatalf("expected %q to be excluded from outbound[], got %+v", forbidden, obByHost[forbidden])
		}
	}
	if ob, ok := obByHost["api.partner.io"]; !ok || len(ob.Callers) != 1 || ob.Callers[0].Group != "apps" {
		t.Fatalf("expected api.partner.io called by apps/Deployment/api, got %+v (ok=%v)", ob, ok)
	}
	if ob, ok := obByHost["confirmed.partner.io"]; !ok || len(ob.Callers) != 1 || ob.Callers[0].Group != "apps" || ob.Callers[0].Observed == nil || ob.Callers[0].Observed.Health != "warning" {
		t.Fatalf("expected confirmed.partner.io with Group=apps and warning health, got %+v (ok=%v)", ob, ok)
	}

	// 3. Opaque envFrom Secret without ExternalSecretKeys increments UninspectedSecretWorkloads.
	if ep.Coverage.UninspectedSecretWorkloads != 1 {
		t.Fatalf("expected uninspectedSecretWorkloads=1 for opaque envFrom Secret, got %d", ep.Coverage.UninspectedSecretWorkloads)
	}

	// 4. Rollout with UsesWorkloadRef must NOT inherit shop/default ServiceAccount IRSA role.
	for _, cid := range ep.CloudIdentities {
		if cid.Kind == "aws_iam_role" {
			for _, wl := range cid.Workloads {
				if wl.Name == "ref-rollout" {
					t.Fatalf("workloadRef Rollout must not inherit default SA IRSA role: %+v", cid)
				}
			}
		}
	}
}

func TestExtractHostCandidates_DedupeAndUpgradeWithin32Cap(t *testing.T) {
	// 40 keys referencing the same host (first 39 non-dependency, 40th dependency-signaling),
	// followed by a second distinct host — must NOT exhaust the 32-candidate cap AND must
	// upgrade configKey in place so both hosts extract cleanly.
	var yamlLines strings.Builder
	for i := 0; i < 39; i++ {
		fmt.Fprintf(&yamlLines, "meta_%02d: https://repeat.prod.acme.io/v1\n", i)
	}
	yamlLines.WriteString("payments:\n  baseUrl: https://repeat.prod.acme.io/v1\n  finalUrl: https://final.prod.acme.io/v2\n")

	snap := Snapshot{
		Workloads: []WorkloadInput{{
			Kind: "Deployment", Namespace: "shop", Name: "api", Status: "healthy",
			MountedConfigMaps: []string{"big-cfg"},
			Containers:        []ContainerInput{{Name: "app", Image: "acme/api:v1"}},
		}},
		ConfigMaps: map[string]map[string]string{
			"shop/big-cfg": {
				"application.yaml": yamlLines.String(),
			},
		},
	}

	ep := BuildEndpoints(snap)
	hosts := map[string]bool{}
	for _, ob := range ep.Outbound {
		hosts[ob.Host] = true
	}
	if !hosts["repeat.prod.acme.io"] || !hosts["final.prod.acme.io"] {
		t.Fatalf("expected both repeat.prod.acme.io (upgraded key) and final.prod.acme.io (within 32-cap), got %+v", ep.Outbound)
	}
}

func TestBuildEndpoints_DeclaredHostWithoutPathsRetainsDefaultBackend(t *testing.T) {
	snap := Snapshot{
		Workloads: []WorkloadInput{
			{Kind: "Deployment", Namespace: "shop", Name: "web-a", Status: "healthy", PodLabels: map[string]string{"app": "web-a"}, Containers: []ContainerInput{{Name: "app", Image: "acme/a:v1"}}},
			{Kind: "Deployment", Namespace: "shop", Name: "fallback", Status: "healthy", PodLabels: map[string]string{"app": "fallback"}, Containers: []ContainerInput{{Name: "app", Image: "acme/f:v1"}}},
		},
		Services: []ServiceInput{
			{Namespace: "shop", Name: "web-a", Type: "ClusterIP", Selector: map[string]string{"app": "web-a"}},
			{Namespace: "shop", Name: "fallback", Type: "ClusterIP", Selector: map[string]string{"app": "fallback"}},
		},
		Entries: []EntryInput{{
			Group: "networking.k8s.io", Kind: "Ingress", Namespace: "shop", Name: "mixed",
			Hosts: []string{"a.acme.io", "b.acme.io"},
			Targets: []EntryTarget{
				{Host: "a.acme.io", ServiceNamespace: "shop", ServiceName: "web-a", Port: 80, Protocol: "HTTPS", Path: "/"},
				{Host: "", ServiceNamespace: "shop", ServiceName: "fallback", Port: 80, Protocol: "HTTPS"},
			},
			HasTLS: true,
		}},
	}

	ep := BuildEndpoints(snap)
	byHost := map[string]EndpointEntry{}
	for _, e := range ep.Entries {
		byHost[e.Host] = e
	}
	if _, ok := byHost["a.acme.io"]; !ok {
		t.Fatalf("expected a.acme.io entry, got %+v", ep.Entries)
	}
	bEntry, ok := byHost["b.acme.io"]
	if !ok || len(bEntry.Backends) != 1 || bEntry.Backends[0].ServiceName != "fallback" {
		t.Fatalf("expected declared host b.acme.io to retain defaultBackend fallback, got %+v (ok=%v)", bEntry, ok)
	}
	if defEntry, ok := byHost[""]; !ok || len(defEntry.Backends) != 1 || defEntry.Backends[0].ServiceName != "fallback" {
		t.Fatalf("expected hostless defaultBackend entry alongside named hosts, got %+v (ok=%v)", defEntry, ok)
	}
}

func TestBuild_WildcardSelfHostWiresInClusterEdge(t *testing.T) {
	snap := Snapshot{
		Workloads: []WorkloadInput{
			{
				Kind: "Deployment", Namespace: "shop", Name: "checkout", Status: "healthy",
				PodLabels: map[string]string{"app": "checkout"},
				Containers: []ContainerInput{{
					Name:  "app",
					Image: "acme/checkout:v1",
					Env:   []EnvInput{{Name: "PAYMENTS_API_URL", Value: "https://pay.acme.io"}},
				}},
			},
			{
				Kind: "Deployment", Namespace: "shop", Name: "payments", Status: "healthy",
				PodLabels:  map[string]string{"app": "payments"},
				Containers: []ContainerInput{{Name: "app", Image: "acme/payments:v1"}},
			},
		},
		Services: []ServiceInput{
			{Namespace: "shop", Name: "payments", Type: "ClusterIP", Selector: map[string]string{"app": "payments"}},
		},
		Entries: []EntryInput{{
			Group: "networking.k8s.io", Kind: "Ingress", Namespace: "shop", Name: "wildcard-gw",
			Hosts: []string{"*.acme.io"},
			Targets: []EntryTarget{
				{Host: "*.acme.io", ServiceNamespace: "shop", ServiceName: "payments", Port: 443, Protocol: "HTTPS"},
			},
			HasTLS: true,
		}},
	}

	g := Build(snap)
	foundInCluster := false
	for _, e := range g.Edges {
		if strings.Contains(e.Source, "checkout") && strings.Contains(e.Target, "payments") {
			foundInCluster = true
		}
		if strings.HasPrefix(e.Target, "external/") {
			t.Fatalf("wildcard self-host pay.acme.io must not become external edge: %+v", e)
		}
	}
	if !foundInCluster {
		t.Fatalf("expected inferred in-cluster edge checkout -> payments via wildcard Ingress *.acme.io, got edges: %+v", g.Edges)
	}
}
