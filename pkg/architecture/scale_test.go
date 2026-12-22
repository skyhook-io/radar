package architecture

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestScale_InterconnectedEnterpriseWithSuperHubs(t *testing.T) {
	ecr := "123456789012.dkr.ecr.us-east-1.amazonaws.com/acme/"
	mkWl := func(ns, name, img string) WorkloadInput {
		return WorkloadInput{
			Kind: "Deployment", Namespace: ns, Name: name,
			PodLabels:  map[string]string{"app": name},
			Status:     "healthy",
			Containers: []ContainerInput{{Name: "app", Image: img}},
		}
	}
	mkSvc := func(ns, name string, port int) ServiceInput {
		return ServiceInput{Namespace: ns, Name: name, Selector: map[string]string{"app": name}, Ports: []ServicePortInput{{Port: port}}}
	}
	mkFlow := func(ns, src, dst string, port int, conns int64) FlowInput {
		return FlowInput{
			SourceKind: "Workload", SourceNamespace: ns, SourceWorkload: src,
			DestKind: "Workload", DestNamespace: ns, DestWorkload: dst,
			Protocol: "tcp", Port: port, Connections: conns,
		}
	}

	var wls []WorkloadInput
	var svcs []ServiceInput
	var flows []FlowInput

	// 3 Shared Backbones in the same flat "prod" namespace!
	wls = append(wls,
		mkWl("prod", "auth-service", ecr+"auth:v3"),
		mkWl("prod", "kafka", "bitnami/kafka:3.7"),
		mkWl("prod", "feature-flags", ecr+"flags:v2"),
	)
	svcs = append(svcs,
		mkSvc("prod", "auth-service", 8080),
		mkSvc("prod", "kafka", 9092),
		mkSvc("prod", "feature-flags", 8080),
	)

	// 5 distinct business subsystems all dumped into flat "prod" namespace,
	// each tightly wired internally AND calling ALL 3 shared backbones!
	subsystems := []struct {
		stem   string
		dbImg  string
		dbPort int
	}{
		{"checkout", "postgres:16", 5432},
		{"payments", "postgres:16", 5432},
		{"inventory", "postgres:16", 5432},
		{"search", "elasticsearch:8", 9200},
		{"notifications", "redis:7", 6379},
	}

	for _, s := range subsystems {
		api := s.stem + "-api"
		svc := s.stem + "-core"
		worker := s.stem + "-worker"
		db := s.stem + "-db"

		apiWl := mkWl("prod", api, ecr+api+":v1")
		if s.stem == "payments" {
			// Payments configures ledger + Stripe inside a mounted application.yaml ConfigMap!
			apiWl.MountedConfigMaps = []string{"payments-config"}
		}
		wls = append(wls,
			apiWl,
			mkWl("prod", svc, ecr+svc+":v1"),
			mkWl("prod", worker, ecr+worker+":v1"),
			mkWl("prod", db, s.dbImg),
		)
		svcs = append(svcs,
			mkSvc("prod", api, 8080),
			mkSvc("prod", svc, 8080),
			mkSvc("prod", worker, 8080),
			mkSvc("prod", db, s.dbPort),
		)

		// Dense intra-subsystem traffic
		flows = append(flows,
			mkFlow("prod", api, svc, 8080, 220),
			mkFlow("prod", api, db, s.dbPort, 180),
			mkFlow("prod", svc, worker, 8080, 150),
			mkFlow("prod", svc, db, s.dbPort, 300),
			mkFlow("prod", worker, db, s.dbPort, 240),
		)

		// Every api/svc/worker also hits the 3 shared backbones!
		flows = append(flows,
			mkFlow("prod", api, "auth-service", 8080, 400),
			mkFlow("prod", svc, "auth-service", 8080, 150),
			mkFlow("prod", api, "feature-flags", 8080, 300),
			mkFlow("prod", svc, "feature-flags", 8080, 200),
			mkFlow("prod", svc, "kafka", 9092, 500),
			mkFlow("prod", worker, "kafka", 9092, 500),
		)
	}

	// Extra payments-ledger workload wired ONLY via mounted ConfigMap application.yaml (zero live flow!)
	wls = append(wls, mkWl("prod", "payments-ledger", ecr+"payments-ledger:v1"))
	svcs = append(svcs, mkSvc("prod", "payments-ledger", 8080))

	// Cross-domain business calls
	flows = append(flows,
		mkFlow("prod", "checkout-api", "payments-api", 8080, 60),
		mkFlow("prod", "checkout-api", "inventory-api", 8080, 90),
		mkFlow("prod", "payments-worker", "notifications-api", 8080, 40),
	)

	// Custom internal operator in a weird namespace "sre-magic" with private ECR image + ClusterRole RBAC!
	opWl := mkWl("sre-magic", "tenant-reconciler", ecr+"tenant-reconciler:v4")
	opWl.HasClusterOperatorRBAC = true
	opWl.ClusterOperatorRole = "tenant-reconciler-manager"
	wls = append(wls, opWl)

	snap := Snapshot{
		Workloads:     wls,
		Services:      svcs,
		Flows:         flows,
		TrafficSource: "hubble",
		ConfigMaps: map[string]map[string]string{
			"prod/payments-config": {
				"application.yaml": `
# Licensed under https://www.apache.org/licenses/LICENSE-2.0
services:
  ledger: http://payments-ledger:8080
  stripe: https://api.stripe.com/v1
`,
			},
		},
	}

	g := Build(snap)

	// 1. Custom operator in "sre-magic" must auto-fold to Platform via RBAC!
	op := findNode(g, "tenant-reconciler")
	if op == nil || op.Layer != LayerPlatform {
		t.Fatalf("expected RBAC cluster-operator to fold into Platform, got %+v", op)
	}

	// 2. auth-service, kafka, feature-flags must be detected as SharedBackbones!
	for _, bb := range []string{"auth-service", "kafka", "feature-flags"} {
		n := findNode(g, bb)
		if n == nil || !n.SharedBackbone {
			t.Fatalf("expected %s to be flagged as SharedBackbone, got %+v", bb, n)
		}
	}

	// 3. Mounted ConfigMap edges: payments-api -> payments-ledger AND Stripe, NO apache.org!
	if e := findEdge(g, "payments-api", "payments-ledger"); e == nil || e.Kind != EdgeInferred {
		t.Fatalf("expected inferred edge from mounted application.yaml payments-api -> payments-ledger, got %+v", e)
	}
	if e := findEdge(g, "payments-api", "Stripe"); e == nil {
		t.Fatalf("expected inferred external Stripe edge from mounted application.yaml")
	}
	if n := findNode(g, "apache.org"); n != nil {
		t.Fatalf("license comment URL apache.org in ConfigMap must not become an External node")
	}

	// 4. All 5 business domains cleanly separated despite 30+ shared-backbone edges!
	domNames := map[string]bool{}
	for _, d := range g.Domains {
		domNames[d.Name] = true
	}
	for _, want := range []string{"checkout", "payments", "inventory", "search", "notifications"} {
		if !domNames[want] {
			t.Fatalf("expected domain %q despite shared backbones, got domains=%v", want, domNames)
		}
	}

	// 5. DomainEdges must capture real inter-domain links (checkout -> payments, checkout -> inventory, payments -> notifications, payments -> Stripe)!
	if len(g.DomainEdges) < 4 {
		t.Fatalf("expected rich aggregated DomainEdges for Level-1 Inter-Domain Map, got %d: %+v", len(g.DomainEdges), g.DomainEdges)
	}
}

func TestScale_500WorkloadFlatNamespacePerformance(t *testing.T) {
	// 10 subsystems x 50 workloads = 500 workloads in one flat namespace (triggers linear Label Propagation!)
	var wls []WorkloadInput
	var svcs []ServiceInput
	var flows []FlowInput
	for sub := 0; sub < 10; sub++ {
		stem := fmt.Sprintf("domain%02d", sub)
		for i := 0; i < 50; i++ {
			name := fmt.Sprintf("%s-svc-%02d", stem, i)
			wls = append(wls, WorkloadInput{
				Kind: "Deployment", Namespace: "mega-prod", Name: name,
				PodLabels:  map[string]string{"app": name},
				Status:     "healthy",
				Containers: []ContainerInput{{Name: "app", Image: "123456789012.dkr.ecr.us-east-1.amazonaws.com/acme/" + name + ":1"}},
			})
			svcs = append(svcs, ServiceInput{
				Namespace: "mega-prod", Name: name,
				Selector: map[string]string{"app": name},
				Ports:    []ServicePortInput{{Port: 8080}},
			})
			if i > 0 {
				// Ring + hub within each subsystem
				prev := fmt.Sprintf("%s-svc-%02d", stem, i-1)
				root := fmt.Sprintf("%s-svc-00", stem)
				flows = append(flows,
					FlowInput{SourceKind: "Workload", SourceNamespace: "mega-prod", SourceWorkload: prev, DestKind: "Workload", DestNamespace: "mega-prod", DestWorkload: name, Protocol: "http", Port: 8080, Connections: 25},
					FlowInput{SourceKind: "Workload", SourceNamespace: "mega-prod", SourceWorkload: root, DestKind: "Workload", DestNamespace: "mega-prod", DestWorkload: name, Protocol: "http", Port: 8080, Connections: 10},
				)
			}
		}
	}

	start := time.Now()
	g := Build(Snapshot{Workloads: wls, Services: svcs, Flows: flows, TrafficSource: "hubble"})
	elapsed := time.Since(start)

	if elapsed > 250*time.Millisecond {
		t.Fatalf("500-workload flat namespace took %v (want < 250ms)", elapsed)
	}
	if len(g.Domains) < 5 {
		t.Fatalf("expected 500-workload flat namespace to split via label propagation, got %d domains", len(g.Domains))
	}
	t.Logf("500 workloads / 980 flows built + split into %d domains in %v", len(g.Domains), elapsed)
}

func TestScale_1000WorkloadMultiNamespaceWithPathologicalConfigMap(t *testing.T) {
	// 60 namespaces x 17 workloads = 1,020 workloads, 1,920 flows, plus one pathological
	// ConfigMap containing 200 distinct external URLs and a 200KB base64 blob.
	var wls []WorkloadInput
	var svcs []ServiceInput
	var flows []FlowInput

	noisyCM := map[string]string{
		"GIANT_API_URL": "https://api.should-be-skipped.io/" + string(make([]byte, 200*1024)),
	}
	for i := 0; i < 200; i++ {
		noisyCM[fmt.Sprintf("PARTNER_%03d_API_URL", i)] = fmt.Sprintf("https://api.partner-%03d.io/v1", i)
	}
	cms := map[string]map[string]string{
		"team-00/noisy-config": noisyCM,
	}

	for nsIdx := 0; nsIdx < 60; nsIdx++ {
		ns := fmt.Sprintf("team-%02d", nsIdx)
		for i := 0; i < 17; i++ {
			name := fmt.Sprintf("svc-%02d", i)
			img := "123456789012.dkr.ecr.us-east-1.amazonaws.com/acme/" + name + ":v1"
			if i == 16 {
				img = "postgres:16"
				name = "primary-db"
			}
			wl := WorkloadInput{
				Kind: "Deployment", Namespace: ns, Name: name,
				PodLabels:  map[string]string{"app": name},
				Status:     "healthy",
				Containers: []ContainerInput{{Name: "app", Image: img}},
			}
			if nsIdx == 0 && i == 0 {
				wl.MountedConfigMaps = []string{"noisy-config"}
				wl.Containers[0].EnvFromConfigMaps = []EnvFromRef{{Name: "noisy-config"}}
			}
			wls = append(wls, wl)
			svcs = append(svcs, ServiceInput{
				Namespace: ns, Name: name,
				Selector: map[string]string{"app": name},
				Ports:    []ServicePortInput{{Port: 8080}},
			})
			if i > 0 && i < 16 {
				flows = append(flows,
					FlowInput{SourceKind: "Workload", SourceNamespace: ns, SourceWorkload: "svc-00", DestKind: "Workload", DestNamespace: ns, DestWorkload: name, Protocol: "http", Port: 8080, Connections: 20},
					FlowInput{SourceKind: "Workload", SourceNamespace: ns, SourceWorkload: name, DestKind: "Workload", DestNamespace: ns, DestWorkload: "primary-db", Protocol: "tcp", Port: 5432, Connections: 40},
				)
			}
		}
		// Cross-namespace call chain
		if nsIdx > 0 {
			prevNS := fmt.Sprintf("team-%02d", nsIdx-1)
			flows = append(flows, FlowInput{
				SourceKind: "Workload", SourceNamespace: prevNS, SourceWorkload: "svc-01",
				DestKind: "Workload", DestNamespace: ns, DestWorkload: "svc-00",
				Protocol: "http", Port: 8080, Connections: 15,
			})
		}
	}

	start := time.Now()
	g := Build(Snapshot{
		Workloads:     wls,
		Services:      svcs,
		Flows:         flows,
		ConfigMaps:    cms,
		TrafficSource: "hubble",
	})
	elapsed := time.Since(start)

	if elapsed > 600*time.Millisecond {
		t.Fatalf("1020-workload cluster took %v (want < 600ms)", elapsed)
	}
	if len(g.Domains) != 60 {
		t.Fatalf("expected 60 domains, got %d", len(g.Domains))
	}
	extCount := 0
	for _, n := range g.Nodes {
		if n.Layer == LayerExternal {
			extCount++
			if n.Name == "should-be-skipped.io" || n.Name == "api.should-be-skipped.io" {
				t.Fatalf("expected >64KB ConfigMap value to be skipped, but found %s", n.Name)
			}
		}
	}
	if extCount == 0 || extCount > maxHostCandidatesPerWorkload {
		t.Fatalf("pathological ConfigMap spawned %d external nodes (want 1..%d)", extCount, maxHostCandidatesPerWorkload)
	}
	t.Logf("1,020 workloads / 60 domains / %d edges (%d externals) built in %v", len(g.Edges), extCount, elapsed)
}

func TestScale_5000WorkloadEnterpriseCluster(t *testing.T) {
	// 250 namespaces x 20 workloads = 5,000 workloads, 5,000 Services, ~9,250 flows
	// (including cross-namespace calls + static env references).
	const (
		numNamespaces       = 250
		workloadsPerNS      = 20
		maxAllowedBuildTime = 1500 * time.Millisecond
	)
	wls := make([]WorkloadInput, 0, numNamespaces*workloadsPerNS)
	svcs := make([]ServiceInput, 0, numNamespaces*workloadsPerNS)
	flows := make([]FlowInput, 0, numNamespaces*workloadsPerNS*2)

	for nsIdx := 0; nsIdx < numNamespaces; nsIdx++ {
		ns := fmt.Sprintf("biz-%03d", nsIdx)
		for i := 0; i < workloadsPerNS; i++ {
			name := fmt.Sprintf("svc-%02d", i)
			img := "123456789012.dkr.ecr.us-east-1.amazonaws.com/acme/" + name + ":v1"
			var envs []EnvInput
			if i == workloadsPerNS-1 {
				name = "primary-db"
				img = "postgres:16"
			} else if i == 0 {
				envs = []EnvInput{
					{Name: "DATABASE_URL", Value: fmt.Sprintf("postgres://primary-db.%s.svc.cluster.local:5432/app", ns)},
				}
			}
			wls = append(wls, WorkloadInput{
				Kind: "Deployment", Namespace: ns, Name: name,
				PodLabels: map[string]string{"app": name},
				Status:    "healthy",
				Containers: []ContainerInput{{
					Name:  "app",
					Image: img,
					Env:   envs,
				}},
			})
			svcs = append(svcs, ServiceInput{
				Namespace: ns, Name: name,
				Selector: map[string]string{"app": name},
				Ports:    []ServicePortInput{{Port: 8080}},
			})
			if i > 0 && i < workloadsPerNS-1 {
				flows = append(flows,
					FlowInput{SourceKind: "Workload", SourceNamespace: ns, SourceWorkload: "svc-00", DestKind: "Workload", DestNamespace: ns, DestWorkload: name, Protocol: "http", Port: 8080, Connections: 25},
					FlowInput{SourceKind: "Workload", SourceNamespace: ns, SourceWorkload: name, DestKind: "Workload", DestNamespace: ns, DestWorkload: "primary-db", Protocol: "tcp", Port: 5432, Connections: 40},
				)
			}
		}
		if nsIdx > 0 {
			prevNS := fmt.Sprintf("biz-%03d", nsIdx-1)
			flows = append(flows, FlowInput{
				SourceKind: "Workload", SourceNamespace: prevNS, SourceWorkload: "svc-01",
				DestKind: "Workload", DestNamespace: ns, DestWorkload: "svc-00",
				Protocol: "http", Port: 8080, Connections: 12,
			})
		}
	}

	start := time.Now()
	g := Build(Snapshot{
		Workloads:     wls,
		Services:      svcs,
		Flows:         flows,
		TrafficSource: "hubble",
	})
	elapsed := time.Since(start)

	if len(g.Nodes) != numNamespaces*workloadsPerNS {
		t.Fatalf("expected %d nodes, got %d", numNamespaces*workloadsPerNS, len(g.Nodes))
	}
	if len(g.Domains) != numNamespaces {
		t.Fatalf("expected %d domains, got %d", numNamespaces, len(g.Domains))
	}

	raw, err := json.Marshal(g)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}
	var gzBuf bytes.Buffer
	gw, _ := gzip.NewWriterLevel(&gzBuf, gzip.BestSpeed)
	_, _ = gw.Write(raw)
	_ = gw.Close()

	t.Logf("5,000 workloads / %d domains / %d edges / %d domainEdges built in %v (raw JSON %.2f MB, gzip-1 %.1f KB)",
		len(g.Domains), len(g.Edges), len(g.DomainEdges), elapsed,
		float64(len(raw))/(1024*1024), float64(gzBuf.Len())/1024)

	if elapsed > maxAllowedBuildTime {
		t.Fatalf("5,000-workload cluster took %v (want < %v)", elapsed, maxAllowedBuildTime)
	}
}
