package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/version"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/pkg/k8score"
)

// fakeManualSecretCluster grants Secrets in a mutable set of namespaces, and
// "rebuilds" Radar the way a reconnect does: by re-running the startup probe.
type fakeManualSecretCluster struct {
	mu         sync.Mutex
	granted    []string
	namespaces []string
	collected  []string
	rebuilds   int
}

func (f *fakeManualSecretCluster) check(t *testing.T) manualSecretCheck {
	dyn := fakeDyn(t, func(gvr schema.GroupVersionResource, namespace string) bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return gvr.Resource != "secrets" || slices.Contains(f.granted, namespace)
	})
	return manualSecretCheck{
		collected: func() ([]string, bool) { return f.collected, true },
		probe: func(ctx context.Context, _ []string) (manualSecretScan, bool) {
			return probeSecretNamespaces(ctx, dyn, f.namespaces, false), true
		},
		reconnect: func(scan manualSecretScan) error {
			f.rebuilds++
			result := &PermissionCheckResult{Perms: &ResourcePermissions{}, Scopes: map[string]k8score.ResourceScope{}}
			applyManualSecretScan(result, scan)
			f.collected = result.ScopeNamespaces[k8score.Secrets]
			if f.collected == nil {
				f.collected = scan.collected()
			}
			return nil
		},
	}
}

func TestManualSecretRecheckFollowsGrants(t *testing.T) {
	setManualSecretAccess(t, true)
	f := &fakeManualSecretCluster{namespaces: []string{"ns-03", "ns-10", "ns-27"}, granted: []string{"ns-03", "ns-27"}}
	check := f.check(t)
	f.collected = []string{"ns-03", "ns-27"}

	if recheckManualSecretAccess(context.Background(), check) || f.rebuilds != 0 {
		t.Fatalf("rebuilt with no change (rebuilds=%d)", f.rebuilds)
	}

	f.granted = []string{"ns-03", "ns-10", "ns-27"}
	if !recheckManualSecretAccess(context.Background(), check) || !slices.Equal(f.collected, []string{"ns-03", "ns-10", "ns-27"}) {
		t.Fatalf("after a grant: collected %v, want ns-10 added", f.collected)
	}

	f.granted = []string{"ns-03", "ns-10"}
	if !recheckManualSecretAccess(context.Background(), check) || !slices.Equal(f.collected, []string{"ns-03", "ns-10"}) {
		t.Fatalf("after a revoke: collected %v, want ns-27 gone", f.collected)
	}
	if f.rebuilds != 2 {
		t.Fatalf("rebuilds = %d, want one per change", f.rebuilds)
	}
}

func TestManualSecretRecheckSkipsUntrustedAnswers(t *testing.T) {
	rebuilt := false
	check := manualSecretCheck{
		collected: func() ([]string, bool) { return []string{"a"}, true },
		probe:     func(context.Context, []string) (manualSecretScan, bool) { return manualSecretScan{}, false },
		reconnect: func(manualSecretScan) error { rebuilt = true; return nil },
	}
	if recheckManualSecretAccess(context.Background(), check) || rebuilt {
		t.Fatal("rebuilt on a probe that could not run")
	}
	// A scan cut short reads as revokes: it must not count as a change.
	check.probe = func(context.Context, []string) (manualSecretScan, bool) {
		return manualSecretScan{hadErrors: true}, true
	}
	if recheckManualSecretAccess(context.Background(), check) || rebuilt {
		t.Fatal("rebuilt on an incomplete scan")
	}
	check.collected = func() ([]string, bool) { return nil, false }
	check.probe = func(context.Context, []string) (manualSecretScan, bool) {
		return manualSecretScan{scope: k8score.ResourceScope{Enabled: true, Namespace: "b"}, granted: []string{"b"}}, true
	}
	if recheckManualSecretAccess(context.Background(), check) || rebuilt {
		t.Fatal("rebuilt while nothing was serving")
	}
}

func TestCollectedSecretNamespaces(t *testing.T) {
	build := func(scope k8score.ResourceScope) *ResourceCache {
		core, err := k8score.NewResourceCache(k8score.CacheConfig{
			Client:         fake.NewClientset(),
			ResourceScopes: map[string]k8score.ResourceScope{k8score.Secrets: scope},
			DeferredTypes:  map[string]bool{},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(core.Stop)
		return &ResourceCache{ResourceCache: core}
	}
	if got := collectedSecretNamespaces(build(k8score.ResourceScope{Enabled: true, Namespace: "a"})); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("namespaced: %v", got)
	}
	if got := collectedSecretNamespaces(build(k8score.ResourceScope{Enabled: true})); !slices.Equal(got, []string{allSecretNamespaces}) {
		t.Fatalf("cluster-wide: %v", got)
	}
	if got := collectedSecretNamespaces(build(k8score.ResourceScope{})); len(got) != 0 || got == nil {
		t.Fatalf("none: %v", got)
	}
}

// namespaceListServer answers the namespace LIST with names, the one call
// accessibleNamespaces makes.
func namespaceListServer(t *testing.T, names []string, status int) *kubernetes.Clientset {
	t.Helper()
	list := corev1.NamespaceList{TypeMeta: metav1.TypeMeta{Kind: "NamespaceList", APIVersion: "v1"}}
	for _, ns := range names {
		list.Items = append(list.Items, corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}})
	}
	body, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/namespaces" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if status != http.StatusOK {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Status","status":"Failure","reason":"Forbidden","code":403}`))
			return
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return kubernetes.NewForConfigOrDie(&rest.Config{Host: srv.URL})
}

// On a cluster with 1,000 namespaces and a throttled API server, the manual
// Secret scan outlives the startup probe budget and finds every grant. The
// re-check then sees no change, and a rebuild after a real change reuses the
// re-check's scan instead of scanning again.
func TestManualSecretScanOnALargeThrottledCluster(t *testing.T) {
	setManualSecretAccess(t, true)
	names := make([]string, 1000)
	for i := range names {
		names[i] = fmt.Sprintf("ns-%04d", i+1)
	}
	prevClient := SetTestClient(namespaceListServer(t, names, http.StatusOK))
	t.Cleanup(func() { SetTestClient(prevClient) })
	prevBudget := permissionProbeBudget
	permissionProbeBudget = 20 * time.Millisecond
	t.Cleanup(func() { permissionProbeBudget = prevBudget })

	var mu sync.Mutex
	granted := []string{"ns-0003", "ns-0500", "ns-0997"}
	secretLists := 0
	dyn := fakeDyn(t, func(gvr schema.GroupVersionResource, namespace string) bool {
		if gvr.Resource != "secrets" {
			return true
		}
		// One Secret LIST at a time, 100µs each: the whole scan takes far
		// longer than the startup budget.
		mu.Lock()
		defer mu.Unlock()
		time.Sleep(100 * time.Microsecond)
		secretLists++
		return slices.Contains(granted, namespace)
	})
	conn := Current()
	startup := func() permissionProbe {
		probe, err := probeCachePermissions(context.Background(), func(ctx context.Context, retry bool) permissionProbe {
			var handedOff *manualSecretScan
			if !retry {
				handedOff = takeManualSecretScan(conn)
			}
			return conn.probeResourcePermissionsWith(ctx, retry, dyn, handedOff)
		})
		if err != nil {
			t.Fatal(err)
		}
		return probe
	}

	probe := startup()
	if got := probe.result.ScopeNamespaces[k8score.Secrets]; !slices.Equal(got, granted) {
		t.Fatalf("startup collected Secrets in %v, want %v", got, granted)
	}
	if probe.hadErrors {
		t.Fatal("the startup scan ran out of time")
	}

	collected := slices.Clone(granted)
	rebuilds := 0
	check := manualSecretCheck{
		collected: func() ([]string, bool) { return collected, true },
		probe: func(ctx context.Context, current []string) (manualSecretScan, bool) {
			return conn.manualSecretRecheckScan(ctx, dyn, current)
		},
		reconnect: func(scan manualSecretScan) error {
			rebuilds++
			pendingManualSecretScan.Store(&handedOffSecretScan{key: conn.secretScanKey(), scan: scan})
			mu.Lock()
			before := secretLists
			mu.Unlock()
			collected = startup().result.ScopeNamespaces[k8score.Secrets]
			mu.Lock()
			defer mu.Unlock()
			if secretLists != before {
				t.Errorf("the rebuild listed Secrets %d times, want the re-check's scan reused", secretLists-before)
			}
			return nil
		},
	}
	for range 3 {
		if recheckManualSecretAccess(context.Background(), check) {
			t.Fatalf("re-check rebuilt with no change (rebuilds=%d)", rebuilds)
		}
	}

	mu.Lock()
	granted = []string{"ns-0003", "ns-0500", "ns-0600", "ns-0997"}
	mu.Unlock()
	if !recheckManualSecretAccess(context.Background(), check) || !slices.Equal(collected, granted) {
		t.Fatalf("after a grant collected %v, want %v", collected, granted)
	}
	if recheckManualSecretAccess(context.Background(), check) || rebuilds != 1 {
		t.Fatalf("rebuilds = %d after a settled grant, want 1", rebuilds)
	}
}

// secretProbeDyn answers Secret LISTs per namespace: granted, refused (403)
// or timing out. Every other kind is allowed.
func secretProbeDyn(t *testing.T, granted, refused, slow []string) dynamic.Interface {
	return fakeDynListReactor(t, func(gvr schema.GroupVersionResource, namespace string) (runtime.Object, error) {
		if gvr.Resource != "secrets" {
			return nil, nil
		}
		switch {
		case slices.Contains(granted, namespace):
			return nil, nil
		case slices.Contains(slow, namespace):
			return nil, apierrors.NewTimeoutError("the server was too slow", 1)
		case slices.Contains(refused, namespace) || namespace == "":
			return nil, apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "", errors.New("denied"))
		}
		return nil, apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "", errors.New("denied"))
	})
}

// A re-check whose scan had one namespace refused and another time out still
// applies the refusal: a revoked grant always takes effect. The namespace
// that timed out keeps its state, and one that timed out is never added.
func TestManualSecretRecheckAppliesDefiniteAnswers(t *testing.T) {
	setManualSecretAccess(t, true)
	dyn := secretProbeDyn(t, []string{"ns-c"}, []string{"ns-a"}, []string{"ns-b", "ns-d"})
	collected := []string{"ns-a", "ns-b"}
	check := manualSecretCheck{
		collected: func() ([]string, bool) { return collected, true },
		probe: func(ctx context.Context, _ []string) (manualSecretScan, bool) {
			return probeSecretNamespaces(ctx, dyn, []string{"ns-a", "ns-b", "ns-c", "ns-d"}, false), true
		},
		reconnect: func(scan manualSecretScan) error {
			collected = scan.collected()
			return nil
		},
	}
	if !recheckManualSecretAccess(context.Background(), check) || !slices.Equal(collected, []string{"ns-b", "ns-c"}) {
		t.Fatalf("collected %v, want ns-a revoked, ns-b kept, ns-c added, ns-d (timed out) not added", collected)
	}
}

// Without permission to list namespaces, the re-check still probes the
// namespaces Radar collects Secrets in, so a revoked grant takes effect.
func TestManualSecretRecheckWithoutNamespaceList(t *testing.T) {
	setManualSecretAccess(t, true)
	prevClient := SetTestClient(namespaceListServer(t, nil, http.StatusForbidden))
	t.Cleanup(func() { SetTestClient(prevClient) })
	dyn := secretProbeDyn(t, nil, []string{"ns-a"}, nil)
	conn := Current()
	collected := []string{"ns-a"}
	rebuilt := false
	check := manualSecretCheck{
		collected: func() ([]string, bool) { return collected, true },
		probe: func(ctx context.Context, current []string) (manualSecretScan, bool) {
			return conn.manualSecretRecheckScan(ctx, dyn, current)
		},
		reconnect: func(scan manualSecretScan) error {
			rebuilt = true
			collected = scan.collected()
			return nil
		},
	}
	if !recheckManualSecretAccess(context.Background(), check) || !rebuilt || len(collected) != 0 {
		t.Fatalf("collected %v (rebuilt=%v), want ns-a's revoked grant applied", collected, rebuilt)
	}
}

// A new namespace is checked on its own: only it is probed, a grant there is
// added to the ones Radar holds, and no grant means no rebuild.
func TestManualSecretNewNamespaceProbesOnlyIt(t *testing.T) {
	setManualSecretAccess(t, true)
	var mu sync.Mutex
	var probed []string
	dyn := fakeDynListReactor(t, func(gvr schema.GroupVersionResource, namespace string) (runtime.Object, error) {
		if gvr.Resource != "secrets" {
			return nil, nil
		}
		mu.Lock()
		probed = append(probed, namespace)
		mu.Unlock()
		if namespace == "ns-new-granted" {
			return nil, nil
		}
		return nil, apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "", errors.New("denied"))
	})
	conn := Current()
	collected := []string{"ns-a"}
	rebuilds := 0
	check := func(added []string) manualSecretCheck {
		return manualSecretCheck{
			collected: func() ([]string, bool) { return collected, true },
			probe: func(ctx context.Context, current []string) (manualSecretScan, bool) {
				return conn.manualSecretNewNamespacesScan(ctx, dyn, current, added)
			},
			reconnect: func(scan manualSecretScan) error {
				rebuilds++
				collected = scan.collected()
				return nil
			},
		}
	}

	if recheckManualSecretAccess(context.Background(), check([]string{"ns-new-denied"})) || rebuilds != 0 {
		t.Fatalf("rebuilt %d times for a new namespace with no grant", rebuilds)
	}
	if !recheckManualSecretAccess(context.Background(), check([]string{"ns-new-granted"})) || !slices.Equal(collected, []string{"ns-a", "ns-new-granted"}) {
		t.Fatalf("collected %v, want ns-a kept and ns-new-granted added", collected)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(probed, []string{"ns-new-denied", "ns-new-granted"}) {
		t.Fatalf("probed %v, want only the new namespaces", probed)
	}
}

// When the re-check runs out of time before reaching every namespace, the
// namespaces Radar collects Secrets in were probed first: a grant revoked in
// the last namespace alphabetically still takes effect.
func TestManualSecretRecheckProbesCollectedNamespacesFirst(t *testing.T) {
	setManualSecretAccess(t, true)
	names := make([]string, 200)
	for i := range names {
		names[i] = fmt.Sprintf("ns-%04d", i+1)
	}
	prevClient := SetTestClient(namespaceListServer(t, names, http.StatusOK))
	t.Cleanup(func() { SetTestClient(prevClient) })
	prevBase, prevPer := manualSecretScanBase, manualSecretScanPerNamespace
	manualSecretScanBase, manualSecretScanPerNamespace = 50*time.Millisecond, 0
	t.Cleanup(func() { manualSecretScanBase, manualSecretScanPerNamespace = prevBase, prevPer })

	// Every Secret LIST is slow and refused: ns-0200's grant was revoked.
	dyn := fakeDynListReactor(t, func(gvr schema.GroupVersionResource, namespace string) (runtime.Object, error) {
		if gvr.Resource != "secrets" {
			return nil, nil
		}
		time.Sleep(20 * time.Millisecond)
		return nil, apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "", errors.New("denied"))
	})
	conn := Current()
	collected := []string{"ns-0200"}
	check := manualSecretCheck{
		collected: func() ([]string, bool) { return collected, true },
		probe: func(ctx context.Context, current []string) (manualSecretScan, bool) {
			return conn.manualSecretRecheckScan(ctx, dyn, current)
		},
		reconnect: func(scan manualSecretScan) error {
			collected = scan.collected()
			return nil
		},
	}
	if !recheckManualSecretAccess(context.Background(), check) || len(collected) != 0 {
		t.Fatalf("collected %v after the scan ran out of time, want ns-0200's revoked grant applied", collected)
	}
}

// A reload that fails after a Secret access change leaves the connection
// disconnected with the error, so the usual retry takes it; a reload a newer
// operation superseded leaves the status to that operation.
func TestManualSecretReloadFailureDisconnects(t *testing.T) {
	ResetTestState()
	t.Cleanup(ResetTestState)
	clientMu.Lock()
	previousMode := kubeconfigMode
	kubeconfigMode = "in-cluster"
	clientMu.Unlock()
	t.Cleanup(func() {
		clientMu.Lock()
		kubeconfigMode = previousMode
		clientMu.Unlock()
	})
	t.Cleanup(func() { setRuntimeAuthReconnect(nil) })

	reload := func(err error) ConnectionStatus {
		t.Helper()
		// Where a reload leaves the status: it retired the serving connection.
		SetConnectionStatus(ConnectionStatus{State: StateConnecting, Context: "prod"})
		setRuntimeAuthReconnect(func(string, uint64) error { return err })
		check := productionManualSecretCheck()
		check.collected()
		if got := check.reconnect(manualSecretScan{}); !errors.Is(got, err) {
			t.Fatalf("reconnect = %v, want %v", got, err)
		}
		return GetConnectionStatus()
	}

	failed := errors.New("subsystem init failed: context deadline exceeded")
	if s := reload(failed); s.State != StateDisconnected || s.Context != "prod" || s.Error != failed.Error() {
		t.Fatalf("status after a failed reload = %+v, want disconnected with its error", s)
	}
	if s := reload(ErrReconnectSuperseded); s.State != StateConnecting {
		t.Fatalf("status after a superseded reload = %+v, want it left to the newer operation", s)
	}
}

// Locally the reload is a context switch, which starts an operation of its
// own; a failure after it retired the serving connection still ends
// disconnected with the error.
func TestManualSecretLocalReloadFailureDisconnects(t *testing.T) {
	_, tornDown := setupCheckedSwitch(t, "https://target.invalid", true)
	previousDeadline := ContextSwitchTimeout
	ContextSwitchTimeout = 2 * time.Second
	t.Cleanup(func() { ContextSwitchTimeout = previousDeadline })

	err := reloadAfterSecretAccessChange("current", currentOperationGen())
	if err == nil || errors.Is(err, ErrContextSwitchPreflight) {
		t.Fatalf("reload of an unreachable cluster = %v, want a failure after teardown", err)
	}
	if !tornDown() {
		t.Fatal("expected the reload to retire the serving connection")
	}
	if s := GetConnectionStatus(); s.State != StateDisconnected || s.Error == "" {
		t.Fatalf("status after a failed local reload = %+v, want disconnected with its error", s)
	}
}

// Under --namespace-scope, a rebuild for another namespace, such as a
// namespace change that won the lock, doesn't take a scan handed off for the
// previous one: it scans for itself. The rebuild it was meant for still does.
func TestHandedOffSecretScanMatchesNamespaceScope(t *testing.T) {
	clientMu.Lock()
	previousForce := ForceNamespaceScope
	ForceNamespaceScope = true
	clientMu.Unlock()
	t.Cleanup(func() {
		clientMu.Lock()
		ForceNamespaceScope = previousForce
		clientMu.Unlock()
	})
	t.Cleanup(func() { pendingManualSecretScan.Store(nil) })

	previous := &Connection{contextName: "prod", scopeOverride: "team-a"}
	pendingManualSecretScan.Store(&handedOffSecretScan{key: previous.secretScanKey(), scan: manualSecretScan{granted: []string{"team-a"}}})

	if got := takeManualSecretScan(&Connection{contextName: "prod", scopeOverride: "team-b"}); got != nil {
		t.Fatalf("rebuild for team-b took the scan made for team-a: %+v", got)
	}
	if got := takeManualSecretScan(&Connection{contextName: "prod", scopeOverride: "team-a"}); got == nil || !slices.Equal(got.granted, []string{"team-a"}) {
		t.Fatalf("rebuild for team-a got %+v, want the scan handed off for it", got)
	}
}

func TestManualSecretReloadReadsTheServerVersionAgain(t *testing.T) {
	ResetTestState()
	t.Cleanup(ResetTestState)
	previousInCluster := ForceInCluster
	ForceInCluster = true
	t.Cleanup(func() { ForceInCluster = previousInCluster })

	srv := httptest.NewServer(&loadRecorder{version: version.Info{GitVersion: "v1.36.1"}, loads: make(chan string, 1)})
	t.Cleanup(srv.Close)
	clients, err := newSharedKubernetesClients(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	clients.keepCheckedVersion(&version.Info{GitVersion: "v1.35.1"})
	install := func() {
		clientMu.Lock()
		installedConn.Store(installedConnectionLocked(nil, clients))
		clientMu.Unlock()
	}
	install()

	setRuntimeAuthReconnect(func(string, uint64) error { install(); return nil })
	t.Cleanup(func() { setRuntimeAuthReconnect(nil) })
	if err := reloadAfterSecretAccessChange("in-cluster", currentOperationGen()); err != nil {
		t.Fatal(err)
	}
	if got := Current().serverVersion(); got != "v1.36.1" {
		t.Errorf("server version after the reload = %q, want the upgraded server's v1.36.1", got)
	}
}
