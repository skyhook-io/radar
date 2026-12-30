package connectionruntime

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/argocd"
	"github.com/skyhook-io/radar/internal/config"
	"github.com/skyhook-io/radar/internal/connections"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/loki"
	"github.com/skyhook-io/radar/internal/opencost"
	"github.com/skyhook-io/radar/internal/openobserve/oofake"
	"github.com/skyhook-io/radar/internal/prometheus"
	"github.com/skyhook-io/radar/internal/timeline"
	"github.com/skyhook-io/radar/internal/traffic"
	"github.com/skyhook-io/radar/internal/upgrade"
	pkgopencost "github.com/skyhook-io/radar/pkg/opencost"
	"github.com/skyhook-io/radar/pkg/prom"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

func installTestBuild(t *testing.T, cfg *rest.Config) {
	t.Helper()
	k8s.RetireServingConnection()
	k8s.SetTestConfig(cfg)
	k8s.SetTestClient(kubernetes.NewForConfigOrDie(cfg))
}

func admitRuntime(t *testing.T, runtime *Runtime) Set {
	t.Helper()
	if !k8s.AdmitTestIntegrations(runtime.Build) {
		t.Fatal("could not admit the fixture")
	}
	set := SetFor(k8s.Current())
	if set.ArgoCD == nil || set.Cost == nil || set.Currency == nil || set.Traffic == nil || set.Helm == nil || set.Upgrade == nil || set.Substrate == nil || set.Loki == nil {
		t.Fatal("the first capture did not see all integration members")
	}
	return set
}

func await[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(10 * time.Second):
		t.Fatal("barrier was not reached")
		var zero T
		return zero
	}
}

const metricsAnswer = `{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1,"1"]}]}}`

func TestSettingsSwapKeepsUnchangedMembersAndCancelsOldQuery(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	t.Cleanup(k8s.SetTestLocalMode())
	started := make(chan string, 2)
	firstRelease, cleanup := make(chan struct{}), make(chan struct{})
	defer close(cleanup)
	oldStore := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch q := r.URL.Query().Get("query"); q {
		case "kept", "retired":
			started <- q
			select {
			case <-r.Context().Done():
				return
			case <-cleanup:
				return
			case <-firstRelease:
				if q == "retired" {
					<-r.Context().Done()
					return
				}
			}
		}
		_, _ = io.WriteString(w, metricsAnswer)
	}))
	t.Cleanup(oldStore.Close)
	var nextCalls atomic.Int32
	nextStore := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("query") == "retired" {
			t.Error("old request followed the replacement")
		}
		nextCalls.Add(1)
		_, _ = io.WriteString(w, metricsAnswer)
	}))
	t.Cleanup(nextStore.Close)
	k8s.SetTestConfig(&rest.Config{Host: "http://127.0.0.1:1"})
	runtime := New(nil, Settings{Metrics: prom.Connection{URL: oldStore.URL}})
	old := admitRuntime(t, runtime)
	t.Cleanup(k8s.RetireServingConnection)
	conn, id := k8s.Current(), k8s.ServingConnectionID()

	query := func(q string) <-chan error {
		result := make(chan error, 1)
		go func() {
			_, err := old.Metrics.Query(t.Context(), q)
			result <- err
		}()
		if got := await(t, started); got != q {
			t.Fatalf("started query = %q, want %q", got, q)
		}
		return result
	}
	kept := query("kept")
	edit := runtime.PrepareShared(conn, runtime.Snapshot(), func(settings *Settings) {
		settings.Cost.Source = opencost.SourcePrometheus
	})
	if err := edit.Commit(func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	current := SetFor(conn)
	if current.Metrics != old.Metrics || current.ArgoCD != old.ArgoCD || current.Traffic != old.Traffic ||
		current.Helm != old.Helm || current.Upgrade != old.Upgrade || current.Cost == old.Cost || current.Currency == old.Currency {
		t.Fatal("cost edit did not preserve the other members")
	}
	if _, err := old.Cost.Selected(t.Context()); !errors.Is(err, context.Canceled) {
		t.Fatalf("old cost member was not retired: %v", err)
	}
	close(firstRelease)
	if err := await(t, kept); err != nil {
		t.Fatalf("unchanged metrics request failed: %v", err)
	}

	retired := query("retired")
	edit = runtime.PrepareShared(conn, runtime.Snapshot(), func(settings *Settings) {
		settings.Metrics.URL = nextStore.URL
	})
	if err := edit.Commit(func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	next := SetFor(conn)
	if next.Metrics == current.Metrics || next.Cost == current.Cost || next.Traffic == current.Traffic ||
		next.Currency == current.Currency || next.Helm != current.Helm || next.Upgrade != current.Upgrade || next.ArgoCD != current.ArgoCD {
		t.Fatal("metrics edit did not replace exactly metrics and its dependents")
	}
	if !old.Metrics.Closed() || await(t, retired) == nil {
		t.Fatal("retired metrics still served its request")
	}
	if _, err := next.Metrics.Query(t.Context(), "new"); err != nil || nextCalls.Load() == 0 {
		t.Fatalf("replacement could not query its backend: %v", err)
	}
	if k8s.Current() != conn || k8s.ServingConnectionID() != id {
		t.Fatal("settings edit changed the admission")
	}
}

func TestTrafficReturnsMetricsSettingsErrorWithoutDiscovery(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	t.Cleanup(k8s.SetTestLocalMode())
	cluster := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected discovery request: %s", r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(cluster.Close)
	installTestBuild(t, &rest.Config{Host: cluster.URL})
	t.Cleanup(k8s.RetireServingConnection)
	settingsErr := errors.New("invalid Metrics settings")
	set := admitRuntime(t, New(nil, Settings{MetricsError: settingsErr}))
	for _, name := range []string{"caretta", "istio"} {
		t.Run(name, func(t *testing.T) {
			if err := set.Traffic.SetActiveSource(name); err != nil {
				t.Fatal(err)
			}
			if _, err := set.Traffic.GetFlows(t.Context(), traffic.FlowOptions{}); !errors.Is(err, settingsErr) {
				t.Fatalf("GetFlows = %v, want %v", err, settingsErr)
			}
		})
	}
	if err := set.Traffic.SetActiveSource("caretta"); err != nil {
		t.Fatal(err)
	}
	if _, err := set.Traffic.Connect(t.Context()); !errors.Is(err, settingsErr) {
		t.Fatalf("Connect = %v, want %v", err, settingsErr)
	}
}

func TestMetricsEditPreservesAvailableTrafficSource(t *testing.T) {
	cluster := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/api/v1/pods" && r.URL.Query().Get("labelSelector") == "k8s-app=hubble-relay":
			_, _ = io.WriteString(w, `{"kind":"PodList","apiVersion":"v1","items":[{"metadata":{"namespace":"kube-system","name":"hubble-relay"},"status":{"phase":"Running"}}]}`)
		case r.URL.Path == "/api/v1/namespaces/kube-system/services/hubble-relay":
			_, _ = io.WriteString(w, `{"kind":"Service","apiVersion":"v1","metadata":{"namespace":"kube-system","name":"hubble-relay"},"spec":{"clusterIP":"127.0.0.1","ports":[{"port":1}]}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(cluster.Close)
	metrics := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query().Get("query")
		if query == "up" || (!strings.HasPrefix(r.URL.Path, "/without-beyla/") && strings.HasPrefix(query, "count(beyla_network_flow_bytes_total{")) {
			_, _ = io.WriteString(w, metricsAnswer)
			return
		}
		_, _ = io.WriteString(w, `{"status":"success","data":{"resultType":"vector","result":[]}}`)
	}))
	t.Cleanup(metrics.Close)

	for _, tc := range []struct{ path, want string }{
		{"/with-beyla", "beyla"},
		{"/without-beyla", "hubble"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			t.Cleanup(k8s.SnapshotTestConnection())
			t.Cleanup(k8s.SetTestLocalMode())
			restConfig := &rest.Config{Host: cluster.URL}
			installTestBuild(t, restConfig)
			runtime := New(nil, Settings{Metrics: prom.Connection{URL: metrics.URL}})
			old := admitRuntime(t, runtime)
			t.Cleanup(k8s.RetireServingConnection)
			if err := old.Traffic.SetActiveSource("beyla"); err != nil {
				t.Fatal(err)
			}
			conn := k8s.Current()
			next := old.Traffic
			for _, path := range []string{"/first-edit", tc.path} {
				edit := runtime.PrepareShared(conn, runtime.Snapshot(), func(settings *Settings) {
					settings.Metrics.URL = metrics.URL + path
				})
				if err := edit.Commit(func() error { return nil }); err != nil {
					t.Fatal(err)
				}
				replacement := SetFor(conn).Traffic
				if replacement == next || replacement.SourceSnapshot() != "" {
					t.Fatal("replacement must detect before reporting an active source")
				}
				next = replacement
			}
			if sources, err := next.DetectSources(t.Context()); err != nil || sources.Active != tc.want {
				t.Fatalf("detection after two edits = %+v, %v, want active %q", sources, err, tc.want)
			}
			installTestBuild(t, restConfig)
			fresh := admitRuntime(t, runtime).Traffic
			if sources, err := fresh.DetectSources(t.Context()); err != nil || sources.Active != "hubble" {
				t.Fatalf("detection after readmission = %+v, %v, want active hubble", sources, err)
			}
		})
	}
}

func TestSharedStartupInvalidKubecostURL(t *testing.T) {
	metrics := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, metricsAnswer)
	}))
	t.Cleanup(metrics.Close)
	for _, fromEnv := range []bool{false, true} {
		name := "persisted"
		if fromEnv {
			name = "environment"
		}
		t.Run(name, func(t *testing.T) {
			t.Cleanup(k8s.SnapshotTestConnection())
			t.Cleanup(k8s.SetTestLocalMode())
			k8s.ForceInCluster = true
			for _, name := range []string{"RADAR_COST_SOURCE", "RADAR_KUBECOST_URL", "RADAR_KUBECOST_API_KEY", "RADAR_KUBECOST_CLUSTER_ID"} {
				t.Setenv(name, "")
			}
			cost := opencost.ManagerConfig{Source: opencost.SourceKubecost, URL: "invalid-url"}
			if fromEnv {
				t.Setenv("RADAR_KUBECOST_URL", cost.URL)
				cost.URL = ""
			}
			installTestBuild(t, &rest.Config{Host: "http://127.0.0.1:1"})
			startup := Settings{Metrics: prom.Connection{URL: metrics.URL}}
			startup.Cost, startup.CostEnv, startup.CostError = opencost.ResolveEnvironmentConfig(cost)
			set := admitRuntime(t, New(nil, startup))
			t.Cleanup(k8s.RetireServingConnection)
			selected, err := set.Cost.Selected(t.Context())
			if fromEnv {
				if !errors.Is(err, opencost.ErrCostSourceEnvConfig) {
					t.Fatalf("selection error = %v, want invalid environment configuration", err)
				}
			} else if err != nil || selected.Source != opencost.SourcePrometheus || set.Cost.ConfigSnapshot().Source != opencost.SourceAuto {
				t.Fatalf("selection = %q, %v, want Auto to select Prometheus", selected.Source, err)
			}
		})
	}
	for _, fromEnv := range []bool{false, true} {
		name := "persisted api key without URL"
		if fromEnv {
			name = "environment api key without URL"
		}
		t.Run(name, func(t *testing.T) {
			t.Cleanup(k8s.SnapshotTestConnection())
			t.Cleanup(k8s.SetTestLocalMode())
			k8s.ForceInCluster = true
			for _, envName := range []string{"RADAR_COST_SOURCE", "RADAR_KUBECOST_URL", "RADAR_KUBECOST_API_KEY", "RADAR_KUBECOST_CLUSTER_ID"} {
				t.Setenv(envName, "")
			}
			cost := opencost.ManagerConfig{Source: opencost.SourceKubecost, APIKey: "secret-key"}
			if fromEnv {
				t.Setenv("RADAR_KUBECOST_API_KEY", "secret-key")
				cost = opencost.ManagerConfig{Source: opencost.SourceAuto}
			}
			installTestBuild(t, &rest.Config{Host: "http://127.0.0.1:1"})
			startup := Settings{Metrics: prom.Connection{URL: metrics.URL}}
			startup.Cost, startup.CostEnv, startup.CostError = opencost.ResolveEnvironmentConfig(cost)
			set := admitRuntime(t, New(nil, startup))
			t.Cleanup(k8s.RetireServingConnection)
			if _, err := set.Cost.Selected(t.Context()); !errors.Is(err, opencost.ErrKubecostAPIKeyRequiresURL) {
				t.Fatalf("selection error = %v, want ErrKubecostAPIKeyRequiresURL (must fail closed without Prometheus fallback)", err)
			} else if fromEnv && !errors.Is(err, opencost.ErrCostSourceEnvConfig) {
				t.Fatalf("env selection error = %v, want ErrCostSourceEnvConfig wrapper", err)
			}
		})
	}
}

func TestSwitchFencesLateDiscoveryAndReadmissionCreatesFreshMembers(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	t.Cleanup(k8s.SetTestLocalMode())
	started, release := make(chan struct{}), make(chan struct{})
	var once, releaseOnce sync.Once
	done := make(chan struct{})
	defer releaseOnce.Do(func() { close(release) })
	a := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/services" {
			once.Do(func() {
				close(started)
				<-release
				close(done)
			})
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"kind":"ServiceList","apiVersion":"v1","items":[]}`)
	}))
	t.Cleanup(a.Close)
	var bCalls atomic.Int32
	b := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"kind":"ServiceList","apiVersion":"v1","items":[]}`)
	}))
	t.Cleanup(b.Close)
	installTestBuild(t, &rest.Config{Host: a.URL})
	runtime := New(nil, Settings{})
	old := admitRuntime(t, runtime)
	originalID := k8s.ServingConnectionID()
	t.Cleanup(k8s.RetireServingConnection)
	await(t, started)

	installTestBuild(t, &rest.Config{Host: b.URL})
	next := admitRuntime(t, runtime)
	if !old.Metrics.Closed() || next.Metrics == old.Metrics || next.ArgoCD == old.ArgoCD ||
		next.Cost == old.Cost || next.Traffic == old.Traffic || next.Currency == old.Currency || next.Helm == old.Helm ||
		next.Substrate == old.Substrate || !old.Substrate.Closed() {
		t.Fatal("switch left an old integration member in use")
	}
	_, _, _ = next.Metrics.EnsureConnected(t.Context())
	if got := bCalls.Load(); got == 0 {
		t.Fatal("replacement discovered against the previous build")
	}
	releaseOnce.Do(func() { close(release) })
	await(t, done)
	if _, _, err := old.Metrics.EnsureConnected(t.Context()); err == nil || old.Metrics.GetStatus().Connected || next.Metrics.GetStatus().Connected {
		t.Fatalf("retired discovery published a connection: %v", err)
	}
	installTestBuild(t, &rest.Config{Host: a.URL})
	again := admitRuntime(t, runtime)
	if again.Metrics == old.Metrics || again.Helm == old.Helm || again.Substrate == old.Substrate || originalID == k8s.ServingConnectionID() {
		t.Fatal("returning to A resurrected its retired admission")
	}
}

func TestRetirementClosesBlockedTrafficConnectAndFlowStream(t *testing.T) {
	for _, action := range []string{"edit", "switch", "shutdown"} {
		t.Run(action, func(t *testing.T) { testTrafficRetirement(t, action) })
	}
}

func testTrafficRetirement(t *testing.T, action string) {
	t.Cleanup(k8s.SnapshotTestConnection())
	t.Cleanup(k8s.SetTestLocalMode())
	started := make(chan struct{})
	var once sync.Once
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/query" && r.URL.Query().Get("query") == "up" {
			_, _ = io.WriteString(w, metricsAnswer)
			return
		}
		once.Do(func() { close(started) })
		<-r.Context().Done()
	}))
	t.Cleanup(store.Close)
	k8s.SetTestConfig(&rest.Config{Host: "http://127.0.0.1:1"})
	runtime := New(nil, Settings{Metrics: prom.Connection{URL: store.URL}})
	set := admitRuntime(t, runtime)
	t.Cleanup(k8s.RetireServingConnection)
	if err := set.Traffic.SetActiveSource("caretta"); err != nil {
		t.Fatal(err)
	}
	stream, err := set.Traffic.StreamFlows(t.Context(), traffic.DefaultFlowOptions())
	if err != nil {
		t.Fatal(err)
	}
	connect := make(chan bool, 1)
	go func() {
		info, err := set.Traffic.Connect(t.Context())
		connect <- err == nil && info.Connected
	}()
	await(t, started)
	retired := make(chan error, 1)
	go func() {
		switch action {
		case "edit":
			edit := runtime.PrepareShared(k8s.Current(), runtime.Snapshot(), func(settings *Settings) { settings.Metrics.URL = "" })
			retired <- edit.Commit(func() error { return nil })
			return
		case "switch":
			k8s.RetireServingConnection()
		case "shutdown":
			k8s.CloseConnectionAdmissions()
		}
		retired <- nil
	}()
	if err := await(t, retired); err != nil {
		t.Fatalf("retirement failed: %v", err)
	}
	select {
	case _, ok := <-stream:
		if ok {
			t.Fatal("retired stream still serves flows")
		}
	case <-time.After(4 * time.Second):
		t.Fatal("retirement left the flow stream open")
	}
	if await(t, connect) || !set.Metrics.Closed() {
		t.Fatal("old work survived retirement")
	}
	if action == "edit" && SetFor(k8s.Current()).Traffic == set.Traffic {
		t.Fatal("metrics edit reused the blocked traffic member")
	}
}

func TestOfflineBuildReadsSavedOpenObserveInput(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Cleanup(k8s.SnapshotTestConnection())
	t.Cleanup(k8s.SetTestProfileSource("/test/kubeconfig", "local", "user"))
	k8s.SetTestConfig(&rest.Config{Host: "http://127.0.0.1:1"})
	target, err := k8s.CurrentProfileTarget()
	if err != nil {
		t.Fatal(err)
	}
	runtime := New(connections.NewResolver(config.NewProfileStore(), target, nil), Settings{})
	runtime.RefreshProfiles()
	if err := config.Save(config.Config{OpenObserve: &config.OpenObserveConfig{BaseURL: "https://metrics.example"}}); err != nil {
		t.Fatal(err)
	}
	raw, _ := runtime.Build(t.Context(), k8s.Current())
	set := raw.(*Set)
	defer set.Close()
	if set.settings.observeConfig == nil || set.settings.observeConfig.BaseURL != "https://metrics.example" {
		t.Fatal("the next build did not see the OpenObserve settings saved while offline")
	}
	if set.ArgoCD == nil || set.Metrics == nil {
		t.Fatal("offline OpenObserve setup interfered with other integrations")
	}
}

func TestRefreshProfilesKeepsMembersAfterOpenObserveRecordsIDMatch(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Cleanup(k8s.SnapshotTestConnection())
	t.Cleanup(k8s.SetTestLocalMode())
	t.Cleanup(k8s.SetTestProfileSource("/test/kubeconfig", "local", "user"))
	const uid = "7b930c6c-dcbb-4d1f-9afd-67ea890873d7"
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/namespaces/kube-system", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"kind":"Namespace","apiVersion":"v1","metadata":{"name":"kube-system","uid":"`+uid+`"}}`)
	})
	kube := httptest.NewServer(mux)
	t.Cleanup(kube.Close)
	installTestBuild(t, &rest.Config{Host: kube.URL})
	backend := oofake.Start(t, &oofake.Server{IDs: map[string]string{uid: "local"}})
	if err := config.Save(config.Config{OpenObserve: &config.OpenObserveConfig{
		BaseURL: backend.URL, Org: "default", User: "test", Token: "test-token",
		Matches: map[string]config.OpenObserveMatch{uid: {By: config.OpenObserveMatchByID, Context: "local"}},
	}}); err != nil {
		t.Fatal(err)
	}
	target, err := k8s.CurrentProfileTarget()
	if err != nil {
		t.Fatal(err)
	}
	runtime := New(connections.NewResolver(config.NewProfileStore(), target, nil), Settings{})
	initial := admitRuntime(t, runtime)
	t.Cleanup(k8s.RetireServingConnection)
	deadline := time.Now().Add(10 * time.Second)
	for !initial.Metrics.RelayActive() {
		if time.Now().After(deadline) {
			t.Fatalf("OpenObserve did not activate: %+v", initial.Metrics.GetStatus())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if match := config.Load().OpenObserve.Matches[uid]; match.Label != "radar_cluster_uid" || match.Value != uid {
		t.Fatalf("activation did not record its ID match: %+v", match)
	}

	conn := k8s.Current()
	before := ownedSetFor(conn)
	runtime.RefreshProfiles()
	if ownedSetFor(conn) != before {
		t.Fatal("the recorded ID match changed the integration set")
	}
	if _, err := config.Update(func(c *config.Config) {
		c.OpenObserve.Matches["other"] = config.OpenObserveMatch{By: config.OpenObserveMatchByName, Label: "cluster", Value: "other"}
		c.OpenObserve.ClusterLabel = "cluster_name"
	}); err != nil {
		t.Fatal(err)
	}
	runtime.RefreshProfiles()
	if ownedSetFor(conn) != before {
		t.Fatal("another cluster's match changed the integration set")
	}
	runtime.RefreshProfiles(config.IntegrationArgoCD)
	if got := SetFor(conn); got.ArgoCD == initial.ArgoCD || got.Metrics != initial.Metrics || got.Traffic != initial.Traffic ||
		got.Cost != initial.Cost || got.Currency != initial.Currency || got.Substrate != initial.Substrate || got.Substrate.Closed() {
		t.Fatal("an Argo CD rebuild displaced another member")
	}

	if _, err := config.Update(func(c *config.Config) {
		delete(c.OpenObserve.Matches, uid)
	}); err != nil {
		t.Fatal(err)
	}
	runtime.RefreshProfiles()
	if got := SetFor(conn); got.Metrics == initial.Metrics || !initial.Metrics.Closed() {
		t.Fatal("removing this cluster's match did not replace its Metrics member")
	}
}

func TestSwitchDoesNotCarryManualMetricsConfigurationToAnotherCluster(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Cleanup(k8s.SnapshotTestConnection())
	t.Cleanup(k8s.SetTestLocalMode())
	t.Cleanup(k8s.SetTestProfileSource("/test/kubeconfig", "first", "user"))
	k8s.SetTestConfig(&rest.Config{Host: "http://127.0.0.1:1"})
	t.Cleanup(k8s.RetireServingConnection)
	target, err := k8s.CurrentProfileTarget()
	if err != nil {
		t.Fatal(err)
	}
	resolver := connections.NewResolver(config.NewProfileStore(), target, nil)
	runtime := New(resolver, Settings{})
	url := "http://127.0.0.1:1/metrics"
	selected := resolver.Resolve(target, config.IntegrationMetrics, false)
	pending, err := resolver.Prepare(target, connections.Update{
		Target: target, Revision: selected.View.Revision, Kind: config.IntegrationMetrics, Action: "save", URL: &url,
		Headers: []prom.HeaderOperation{{Key: "Authorization", Action: "set", Value: "Bearer test-token"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := resolver.Commit(t.Context(), pending); err != nil {
		t.Fatal(err)
	}
	first := admitRuntime(t, runtime)
	if got, headers := first.Metrics.CurrentConfig(); got != url || headers["Authorization"] != "Bearer test-token" {
		t.Fatal("first admission did not read its saved metrics profile")
	}
	k8s.RetireServingConnection()
	t.Cleanup(k8s.SetTestProfileSource("/test/kubeconfig", "second", "user"))
	k8s.SetTestConfig(&rest.Config{Host: "http://127.0.0.1:2"})
	second := admitRuntime(t, runtime)
	t.Cleanup(k8s.RetireServingConnection)
	if got, headers := second.Metrics.CurrentConfig(); !first.Metrics.Closed() || got != "" || len(headers) != 0 {
		t.Fatal("switch failed to retire the first Metrics member or isolate its manual settings")
	}
}

func TestArgoEnvDiscoveryTokenFailsClosedWithoutDiscovery(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	t.Cleanup(k8s.SetTestLocalMode())
	t.Setenv("RADAR_ARGOCD_TOKEN", "env-token")
	t.Setenv("RADAR_ARGOCD_TOKEN_FILE", "")
	t.Setenv("RADAR_ARGOCD_URL", "")
	t.Setenv("RADAR_ARGOCD_INSECURE_TLS", "")
	var discoveryHits atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		discoveryHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"kind":"ServiceList","apiVersion":"v1","items":[]}`)
	}))
	t.Cleanup(api.Close)
	t.Cleanup(k8s.SetTestProfileSource("/test/kubeconfig", "cluster-a", "user"))
	installTestBuild(t, &rest.Config{Host: api.URL})
	t.Cleanup(k8s.RetireServingConnection)
	argo, managed, err := argocd.EnvironmentConfiguration()
	if !managed || !errors.Is(err, argocd.ErrTokenRequiresURL) {
		t.Fatalf("EnvironmentConfiguration() = managed=%v err=%v, want managed with ErrTokenRequiresURL", managed, err)
	}
	runtime := New(nil, Settings{ArgoCD: argo, ArgoEnv: managed, ArgoError: err})
	for _, cluster := range []string{"cluster-a", "cluster-b", "cluster-a"} {
		t.Run(cluster, func(t *testing.T) {
			t.Cleanup(k8s.SetTestProfileSource("/test/kubeconfig", cluster, "user"))
			member, _ := runtime.Build(t.Context(), k8s.Current())
			defer member.Close()
			set := member.(*Set)
			manager := set.ArgoCD
			if !set.settings.ArgoEnv || manager.IsConfigured() {
				t.Fatalf("failed env config state = env=%v configured=%v, want env=true configured=false", set.settings.ArgoEnv, manager.IsConfigured())
			}
			probeErr := manager.Probe(t.Context())
			if !errors.Is(probeErr, argocd.ErrEnvConfigInvalid) || !strings.Contains(probeErr.Error(), "explicit server URL") {
				t.Fatalf("Probe = %v, want ErrEnvConfigInvalid explaining explicit server URL", probeErr)
			}
			if discoveryHits.Load() != 0 {
				t.Fatalf("cluster API saw %d discovery request(s), want 0", discoveryHits.Load())
			}
		})
	}
}

func TestRejectedEditClosesOnlyNewMembers(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	k8s.SetTestConfig(&rest.Config{Host: "http://127.0.0.1:1"})
	runtime := New(nil, Settings{})
	before := admitRuntime(t, runtime)
	t.Cleanup(k8s.RetireServingConnection)
	edit := runtime.PrepareShared(k8s.Current(), runtime.Snapshot(), func(settings *Settings) {
		settings.Metrics.URL = "http://127.0.0.1:1"
	})
	refused := errors.New("persistence rejected")
	if err := edit.Commit(func() error { return refused }); !errors.Is(err, refused) {
		t.Fatalf("commit error = %v, want rejection", err)
	}
	after := SetFor(k8s.Current())
	if after.Metrics != before.Metrics || before.Metrics.Closed() || !edit.Set().Metrics.Closed() ||
		after.ArgoCD != before.ArgoCD || after.Helm != before.Helm {
		t.Fatal("failed edit changed the live set or kept its candidate open")
	}
	if _, err := edit.Set().Cost.Selected(t.Context()); !errors.Is(err, context.Canceled) {
		t.Fatalf("rejected dependent was not closed: %v", err)
	}
}

func TestLokiEditReplacesOnlyLoki(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	k8s.SetTestConfig(&rest.Config{Host: "http://127.0.0.1:1"})
	runtime := New(nil, Settings{})
	before := admitRuntime(t, runtime)
	t.Cleanup(k8s.RetireServingConnection)
	edit := runtime.PrepareShared(k8s.Current(), runtime.Snapshot(), func(settings *Settings) {
		settings.Loki.URL = "http://loki.example:3100"
	})
	if err := edit.Commit(func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	after := SetFor(k8s.Current())
	if after.Loki == before.Loki || after.Metrics != before.Metrics || after.ArgoCD != before.ArgoCD || after.Cost != before.Cost {
		t.Fatal("a Loki edit should replace Loki and nothing else")
	}
	if st := after.Loki.Status(); !st.Configured || st.Address != "http://loki.example:3100" {
		t.Fatalf("status = %+v", st)
	}
	if _, err := before.Loki.Get(t.Context(), "/loki/api/v1/labels", nil); !errors.Is(err, loki.ErrUnavailable) {
		t.Fatalf("the replaced Loki is still open: %v", err)
	}
	edit = runtime.PrepareShared(k8s.Current(), runtime.Snapshot(), func(settings *Settings) {
		settings.LokiError = errors.New("bad settings")
	})
	if err := edit.Commit(func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if st := SetFor(k8s.Current()).Loki.Status(); st.Configured || st.Error != "bad settings" {
		t.Fatalf("status = %+v", st)
	}
}

func TestCommitSucceedsWhenConnectionRetiresDuringPersist(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Cleanup(k8s.SnapshotTestConnection())
	k8s.SetTestConfig(&rest.Config{Host: "http://127.0.0.1:1"})
	runtime := New(nil, Settings{})
	before := admitRuntime(t, runtime)
	t.Cleanup(k8s.RetireServingConnection)

	const metricsURL = "http://127.0.0.1:1/metrics"
	const argoURL = "http://127.0.0.1:1/argo"
	edit := runtime.PrepareShared(k8s.Current(), runtime.Snapshot(), func(settings *Settings) {
		settings.Metrics.URL = metricsURL
		settings.ArgoCD.URL = argoURL
	})
	prepared := edit.Set()
	if prepared.Metrics == before.Metrics || prepared.ArgoCD == before.ArgoCD || prepared.Cost == before.Cost || prepared.Traffic == before.Traffic {
		t.Fatal("expected a replacement for each changed member")
	}
	if err := edit.Commit(func() error {
		_, err := config.Update(func(c *config.Config) { c.PrometheusURL, c.ArgoCDURL = metricsURL, argoURL })
		k8s.RetireServingConnection()
		return err
	}); err != nil {
		t.Fatalf("save reported failure after persistence: %v", err)
	}
	if live := edit.Set(); live.Metrics != nil || live.ArgoCD != nil || live.Cost != nil || live.Traffic != nil || live.Currency != nil || live.Helm != nil {
		t.Fatal("successful offline save exposed an unpublished member")
	}
	if !prepared.Metrics.Closed() {
		t.Fatal("unpublished metrics member is still open")
	}
	if err := prepared.ArgoCD.Probe(t.Context()); !errors.Is(err, context.Canceled) {
		t.Fatalf("unpublished Argo CD member is still open: %v", err)
	}
	if _, err := prepared.Cost.Selected(t.Context()); !errors.Is(err, context.Canceled) {
		t.Fatalf("unpublished cost member is still open: %v", err)
	}
	if _, err := prepared.Traffic.Connect(t.Context()); !errors.Is(err, context.Canceled) {
		t.Fatalf("unpublished traffic member is still open: %v", err)
	}
	next := admitRuntime(t, runtime)
	gotURL, _ := next.Metrics.CurrentConfig()
	saved := config.Load()
	if saved.PrometheusURL != metricsURL || saved.ArgoCDURL != argoURL || gotURL != saved.PrometheusURL || next.settings.ArgoCD.URL != saved.ArgoCDURL {
		t.Fatalf("next admission used Metrics %q and Argo CD %q, saved URLs are %q and %q", gotURL, next.settings.ArgoCD.URL, saved.PrometheusURL, saved.ArgoCDURL)
	}
	if next.Metrics == prepared.Metrics || next.Metrics.Closed() || next.ArgoCD == prepared.ArgoCD || next.Cost == prepared.Cost || next.Traffic == prepared.Traffic {
		t.Fatal("next admission reused a discarded member")
	}
}

func TestOfflineMetricsSaveKeepsScopeClearedNotice(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	k8s.RetireServingConnection()
	k8s.SetTestConfig(&rest.Config{Host: "http://127.0.0.1:1"})
	runtime := New(nil, Settings{Scope: prom.WorkloadMetricsScope{SingleCluster: true}})
	edit := runtime.PrepareShared(k8s.Current(), runtime.Snapshot(), func(settings *Settings) {
		settings.Metrics.URL = "http://127.0.0.1:1/metrics"
	})
	if err := edit.Commit(func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	next := admitRuntime(t, runtime)
	t.Cleanup(k8s.RetireServingConnection)
	if !next.settings.scopeCleared || next.settings.Scope.SingleCluster {
		t.Fatal("next admission lost the scope-cleared notice")
	}
}

func TestRescopeFailureKeepsPinAndOfflineProfileThroughRetry(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Cleanup(k8s.SnapshotTestConnection())
	t.Cleanup(k8s.SetTestLocalMode())
	prevNS := k8s.GetNamespaceScopeTarget()
	t.Cleanup(func() { k8s.SetNamespaceScopeOverride(prevNS) })
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/version":
			_, _ = io.WriteString(w, `{"major":"1","minor":"35","gitVersion":"v1.35.0"}`)
		case "/api":
			_, _ = io.WriteString(w, `{"kind":"APIVersions","versions":["v1"]}`)
		case "/apis":
			_, _ = io.WriteString(w, `{"kind":"APIGroupList","groups":[]}`)
		case "/api/v1":
			_, _ = io.WriteString(w, `{"kind":"APIResourceList","groupVersion":"v1","resources":[]}`)
		default:
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","code":403}`)
		}
	}))
	t.Cleanup(api.Close)
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(path, []byte(`apiVersion: v1
kind: Config
clusters:
- name: cluster
  cluster:
    server: `+api.URL+`
contexts:
- name: local
  context:
    cluster: cluster
    namespace: initial
    user: user
current-context: local
users:
- name: user
  user:
    token: test-token
`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.SetTestRegistryEntry("local", path, "local"))
	t.Cleanup(k8s.SetTestProfileSource(path, "local", "user"))
	k8s.SetTestConfig(&rest.Config{Host: api.URL})
	target, err := k8s.CurrentProfileTarget()
	if err != nil {
		t.Fatal(err)
	}
	resolver := connections.NewResolver(config.NewProfileStore(), target, nil)
	runtime := New(resolver, Settings{})
	k8s.RegisterIntegrationBuilder(runtime.Build)
	t.Cleanup(func() { k8s.RegisterIntegrationBuilder(nil) })

	var saved []string
	var saves []string
	saveErr := errors.New("settings disk unavailable")
	k8s.SetNamespaceScopePreferencePersister(func(contextName string, pick []string) ([]string, error) {
		if contextName != "local" {
			t.Fatalf("saved pick to context %q", contextName)
		}
		if slices.Equal(pick, []string{"save-error"}) {
			return nil, saveErr
		}
		previous := saved
		saved = pick
		saves = append(saves, pick...)
		return previous, nil
	})
	t.Cleanup(func() { k8s.SetNamespaceScopePreferencePersister(nil) })
	k8s.SetNamespaceScopePreferenceResolver(func(name string) (string, bool) {
		if name == "local" && len(saved) == 1 {
			return saved[0], true
		}
		return "", false
	})
	t.Cleanup(func() { k8s.SetNamespaceScopePreferenceResolver(nil) })
	scopeMode := k8s.ForceNamespaceScope
	k8s.ForceNamespaceScope = true
	t.Cleanup(func() { k8s.ForceNamespaceScope = scopeMode })
	var attemptedScopes []string
	initErr := errors.New("test namespace cannot initialize")
	k8s.RegisterTimelineInit(func(*timeline.StoreBinding) error {
		scope := k8s.GetNamespaceScopeTarget()
		attemptedScopes = append(attemptedScopes, scope)
		if scope == "refused" {
			return initErr
		}
		return nil
	})
	t.Cleanup(func() { k8s.RegisterTimelineInit(nil) })
	if err := k8s.PerformContextSwitch("local"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetAllSubsystems)
	before := SetFor(k8s.Current())
	beforeAdmission := k8s.ServingConnectionID()
	if err := k8s.PerformNamespaceRescope("other-context", "selected"); !errors.Is(err, k8s.ErrNamespaceScopeContextChanged) || len(saves) != 0 || k8s.ServingConnectionID() != beforeAdmission {
		t.Fatalf("a rescope validated on another context returned %v, saves %v, ID %q", err, saves, k8s.ServingConnectionID())
	}
	if err := k8s.PerformNamespaceRescope("local", "selected"); err != nil || k8s.ServingConnectionID() == "" || k8s.ServingConnectionID() == beforeAdmission {
		t.Fatalf("rescope returned %v, ID %q", err, k8s.ServingConnectionID())
	}
	selected := SetFor(k8s.Current())
	if !before.Metrics.Closed() || selected.Metrics == nil || selected.Metrics == before.Metrics || selected.Helm == before.Helm {
		t.Fatal("rescope did not replace the set")
	}
	selectedConn := k8s.Current()
	if err := k8s.PerformNamespaceRescope("local", "save-error"); !errors.Is(err, saveErr) ||
		!errors.Is(err, k8s.ErrNamespaceScopePreferenceSave) || k8s.Current() != selectedConn || selected.Metrics.Closed() {
		t.Fatalf("save failure disturbed the serving scope: %v", err)
	}
	if err := k8s.PerformNamespaceRescope("local", "refused"); !errors.Is(err, initErr) {
		t.Fatalf("the refused scope unexpectedly initialized: %v", err)
	}
	failed := k8s.Current()
	disconnected := SetFor(failed)
	if !selected.Metrics.Closed() || disconnected.Metrics != nil || disconnected.Helm != nil ||
		k8s.ServingConnectionID() != "" || k8s.GetConnectionStatus().State != k8s.StateDisconnected ||
		k8s.GetNamespaceScopeTarget() != "selected" || !failed.PortForwards().Closed() ||
		failed == selectedConn || failed.NamespaceScopeTarget() != "refused" {
		t.Fatal("failed rescope left serving integrations or did not retain the closed candidate")
	}
	if !slices.Equal(attemptedScopes, []string{"initial", "selected", "refused"}) ||
		!slices.Equal(saves, []string{"selected", "refused", "selected"}) {
		t.Fatalf("scopes opened %v, picks saved %v", attemptedScopes, saves)
	}

	offlineTarget, err := k8s.CurrentProfileTarget()
	if err != nil || offlineTarget.Binding != target.Binding || offlineTarget.Fingerprint != target.Fingerprint ||
		offlineTarget.Source != path || offlineTarget.Context != "local" {
		t.Fatalf("offline profile target = %+v, error %v", offlineTarget, err)
	}
	metricsURL := "http://127.0.0.1:1/metrics"
	selectedProfile := resolver.Resolve(offlineTarget, config.IntegrationMetrics, false)
	pending, err := resolver.Prepare(offlineTarget, connections.Update{
		Target: offlineTarget, Revision: selectedProfile.View.Revision,
		Kind: config.IntegrationMetrics, Action: "save", URL: &metricsURL,
	})
	if err != nil {
		t.Fatal(err)
	}
	edit := runtime.PrepareProfiles(failed, offlineTarget, pending.Selected)
	if err := edit.Commit(func() error { return resolver.Commit(t.Context(), pending) }); err != nil {
		t.Fatalf("save while disconnected: %v", err)
	}
	if err := k8s.RetryCurrentConnection(); err != nil {
		t.Fatalf("retry: %v", err)
	}
	retry := k8s.Current()
	metrics := SetFor(retry).Metrics
	if retry == failed || retry.ContextName() != "local" || retry.Config().Host != api.URL ||
		retry.NamespaceScopeTarget() != "selected" || retry.ID() == "" || metrics == nil {
		t.Fatal("retry did not admit the previous scope with the saved integration")
	}
	if url, _ := metrics.CurrentConfig(); url != metricsURL {
		t.Fatalf("retry loaded metrics URL %q, want %q", url, metricsURL)
	}
	if err := k8s.PerformNamespaceRescope("local", "refused"); !errors.Is(err, initErr) || k8s.ServingConnectionID() != "" {
		t.Fatalf("repeat of the failed scope returned %v, serving ID %q", err, k8s.ServingConnectionID())
	}
	if !slices.Equal(attemptedScopes, []string{"initial", "selected", "refused", "selected", "refused"}) {
		t.Fatalf("scopes opened %v", attemptedScopes)
	}
}

func TestMetricsAvailabilityWithoutASet(t *testing.T) {
	got := (Set{}).MetricsAvailability(t.Context())
	if got.State != prometheus.AvailabilityAbsent || got.Err != nil || got.Address != "" {
		t.Fatalf("availability = %+v, want absent with no error", got)
	}
}

type noopUpgradeAuthorizer struct{}

func (noopUpgradeAuthorizer) Namespaces() []string { return []string{} }
func (noopUpgradeAuthorizer) CanList(string, string, string) upgrade.EvidenceAuthorizationDecision {
	return upgrade.EvidenceAuthorizationDecision{}
}
func (noopUpgradeAuthorizer) CanGetSubresource(string, string, string) upgrade.EvidenceAuthorizationDecision {
	return upgrade.EvidenceAuthorizationDecision{}
}
func (noopUpgradeAuthorizer) FilterNamespacesByCanList(string, string, []string) ([]string, bool) {
	return nil, true
}

func TestUpgradeMemoIsolatedAcrossIntegrationSets(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	t.Cleanup(k8s.RetireServingConnection)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/version" {
			_, _ = io.WriteString(w, `{"major":"1","minor":"34","gitVersion":"v1.34.0"}`)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(api.Close)

	runtime := New(nil, Settings{})
	admitCluster := func() (context.Context, Set) {
		t.Helper()
		installTestBuild(t, &rest.Config{Host: api.URL})
		if err := k8s.InitTestResourceCache(fake.NewClientset()); err != nil {
			t.Fatalf("init resource cache: %v", err)
		}
		t.Cleanup(k8s.ResetResourceCache)
		set := admitRuntime(t, runtime)
		return k8s.CaptureConnection(t.Context()), set
	}

	authz := func(context.Context) upgrade.EvidenceAuthorizer { return noopUpgradeAuthorizer{} }

	ctxA, setA := admitCluster()
	firstA, err := upgrade.ScanMemoized(ctxA, setA.Upgrade, authz, "1.35", false)
	if err != nil || firstA.FromCache {
		t.Fatalf("first scan on A = fromCache=%v err=%v, want fresh scan", firstA.FromCache, err)
	}
	secondA, err := upgrade.ScanMemoized(ctxA, setA.Upgrade, authz, "1.35", false)
	if err != nil || !secondA.FromCache || secondA.ScanID != firstA.ScanID {
		t.Fatalf("second scan on A = fromCache=%v scanID=%s err=%v, want cached hit %s", secondA.FromCache, secondA.ScanID, err, firstA.ScanID)
	}

	ctxB, setB := admitCluster()
	if setB.Upgrade == setA.Upgrade {
		t.Fatal("cluster B reused cluster A's upgrade memo")
	}
	firstB, err := upgrade.ScanMemoized(ctxB, setB.Upgrade, authz, "1.35", false)
	if err != nil || firstB.FromCache || firstB.ScanID == firstA.ScanID {
		t.Fatalf("first scan on B = fromCache=%v scanID=%s err=%v, want fresh scan distinct from A (%s)", firstB.FromCache, firstB.ScanID, err, firstA.ScanID)
	}

	// No integration set yet (no memo): not ready, rather than an unbounded scan.
	if _, err := upgrade.ScanMemoized(ctxB, nil, authz, "1.35", false); !errors.Is(err, upgrade.ErrScanNotReady) {
		t.Fatalf("nil-memo scan err = %v, want %v", err, upgrade.ErrScanNotReady)
	}
}

func TestSharedStartupRejectsInvalidKubecostCredential(t *testing.T) {
	t.Cleanup(k8s.SnapshotTestConnection())
	t.Cleanup(k8s.SetTestLocalMode())
	installTestBuild(t, &rest.Config{Host: "http://127.0.0.1:1"})
	startup := Settings{Cost: opencost.ManagerConfig{Source: opencost.SourceKubecost, URL: "https://example.invalid", APIKey: "fixture\n"}}
	set := admitRuntime(t, New(nil, startup))
	t.Cleanup(k8s.RetireServingConnection)
	if _, err := set.Cost.Selected(t.Context()); err == nil || !strings.Contains(err.Error(), "line breaks") {
		t.Fatalf("expected invalid key error, got %v", err)
	} else if reason := opencost.ConnectionFailureReason(err); reason != pkgopencost.ReasonCostSettings {
		t.Fatalf("invalid saved key reported as %q", reason)
	}
}
