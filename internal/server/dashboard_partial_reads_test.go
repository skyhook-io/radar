package server

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/k8score"
)

// installDashboardCache swaps the shared test cache for one built by install,
// restoring the default afterwards.
func installDashboardCache(t *testing.T, install func() error) {
	t.Helper()
	t.Cleanup(func() {
		k8s.ResetResourceCache()
		if err := k8s.InitTestResourceCache(testFakeClient); err != nil {
			t.Fatal(err)
		}
	})
	k8s.ResetResourceCache()
	if err := install(); err != nil {
		t.Fatal(err)
	}
}

func getDashboardNoAuth(t *testing.T, query string) DashboardResponse {
	t.Helper()
	resp, err := http.Get(testServer.URL + "/api/dashboard" + query)
	if err != nil {
		t.Fatal(err)
	}
	return decodeDashboard(t, resp)
}

func requestingPod(t *testing.T, ns, name string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning},
		Spec: corev1.PodSpec{
			NodeName: "node-1",
			Containers: []corev1.Container{{Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
				corev1.ResourceCPU: mustQty(t, "500m"), corev1.ResourceMemory: mustQty(t, "1Gi"),
			}}}},
		},
	}
}

func allocatableNode(t *testing.T) *corev1.Node {
	return &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: "node-1"},
		Status: corev1.NodeStatus{
			Conditions:  []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}},
			Allocatable: corev1.ResourceList{corev1.ResourceCPU: mustQty(t, "4"), corev1.ResourceMemory: mustQty(t, "8Gi")},
		},
	}
}

// Namespace visibility admits a namespace on list deployments; the request
// totals sum Pods, so they need list pods.
func TestDashboardRequestsNeedTheCallersPodAccess(t *testing.T) {
	client := fake.NewClientset(allocatableNode(t), requestingPod(t, "team-a", "api"))
	installDashboardCache(t, func() error { return k8s.InitTestResourceCache(client) })
	env := newAuthTestServer(t)

	for _, tc := range []struct {
		name    string
		allowed []string
		podNS   string
		canPods bool
	}{
		{"all namespaces, deployments only", nil, "", false},
		{"one namespace, deployments only", []string{"team-a"}, "team-a", false},
		{"one namespace, pods too", []string{"team-a"}, "team-a", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user := "requests-" + tc.name
			perms := &auth.UserPermissions{AllowedNamespaces: tc.allowed}
			perms.SetCanI("list", "", "nodes", "", true)
			perms.SetCanI("list", "apps", "deployments", tc.podNS, true)
			perms.SetCanI("list", "", "pods", tc.podNS, tc.canPods)
			env.srv.seedUserPerms(user, nil, perms)

			m := decodeDashboard(t, env.authGet(t, "/api/dashboard", user, "")).Metrics
			if m == nil || m.CPU == nil || m.Memory == nil {
				t.Fatalf("metrics = %+v, want capacity from the readable nodes", m)
			}
			if m.CPU.CapacityMillis != 4000 {
				t.Errorf("cpu capacity = %d, want 4000", m.CPU.CapacityMillis)
			}
			if !tc.canPods {
				if !m.RequestsUnavailable || m.CPU.RequestsMillis != 0 || m.Memory.RequestsMillis != 0 {
					t.Errorf("metrics = %+v cpu=%+v, want requests unavailable and no totals", m, m.CPU)
				}
				if m.RequestsNamespaces == nil || m.RequestsNamespaces.Count != 0 || len(m.RequestsNamespaces.Names) != 0 {
					t.Errorf("requestsNamespaces = %+v, want an empty set", m.RequestsNamespaces)
				}
				return
			}
			if m.RequestsUnavailable || m.RequestsLoading || m.CPU.RequestsMillis != 500 {
				t.Errorf("metrics = %+v cpu=%+v, want 500m requested", m, m.CPU)
			}
		})
	}
}

func TestDashboardCertificateHealthPartialReads(t *testing.T) {
	t.Run("complete read without TLS secrets has no card", func(t *testing.T) {
		installDashboardCache(t, func() error { return k8s.InitTestResourceCache(fake.NewClientset()) })
		if got := getDashboardNoAuth(t, "").CertificateHealth; got != nil {
			t.Fatalf("certificateHealth = %+v, want nil", got)
		}
	})

	t.Run("caller cannot list secrets cluster-wide", func(t *testing.T) {
		installDashboardCache(t, func() error { return k8s.InitTestResourceCache(fake.NewClientset()) })
		env := newAuthTestServer(t)
		perms := &auth.UserPermissions{AllowedNamespaces: nil}
		perms.SetCanI("list", "", "secrets", "", false)
		env.srv.seedUserPerms("no-secrets", nil, perms)
		got := decodeDashboard(t, env.authGet(t, "/api/dashboard", "no-secrets", "")).CertificateHealth
		if got == nil || !got.Partial || !got.Unread || got.Total != 0 {
			t.Fatalf("certificateHealth = %+v, want partial and unread with no counts", got)
		}
	})

	t.Run("cert-manager Certificates stand in where secrets cannot be read", func(t *testing.T) {
		installDashboardCache(t, func() error { return k8s.InitTestResourceCache(fake.NewClientset()) })
		soon := certManagerCertificate("soon")
		soon.Object["status"] = map[string]any{"notAfter": time.Now().Add(3 * 24 * time.Hour).UTC().Format(time.RFC3339)}
		pending := certManagerCertificate("pending")
		pending.Object["status"] = map[string]any{}
		useCertManagerFixture(t, certManagerCertificate("api"), soon, pending)
		env := newAuthTestServer(t)
		perms := &auth.UserPermissions{AllowedNamespaces: nil}
		perms.SetCanI("list", "", "secrets", "", false)
		perms.SetCanI("list", "cert-manager.io", "certificates", "default", true)
		env.srv.seedUserPerms("viewer", nil, perms)
		got := decodeDashboard(t, env.authGet(t, "/api/dashboard", "viewer", "")).CertificateHealth
		if got == nil || !got.Partial || got.Unread || got.Total != 2 || got.CertManager != 2 || got.Healthy != 1 || got.Critical != 1 {
			t.Fatalf("certificateHealth = %+v, want the two issued Certificates counted from cert-manager, still partial", got)
		}
		if len(got.Soonest) != 2 || got.Soonest[0].Name != "soon" || got.Soonest[0].DaysLeft > 3 || got.Soonest[1].Name != "api" {
			t.Fatalf("soonest = %+v, want soon then api", got.Soonest)
		}
	})

	t.Run("cert-manager Certificates the caller can't list stay out", func(t *testing.T) {
		installDashboardCache(t, func() error { return k8s.InitTestResourceCache(fake.NewClientset()) })
		useCertManagerFixture(t, certManagerCertificate("api"))
		env := newAuthTestServer(t)
		perms := &auth.UserPermissions{AllowedNamespaces: nil}
		perms.SetCanI("list", "", "secrets", "", false)
		perms.SetCanI("list", "cert-manager.io", "certificates", "default", false)
		env.srv.seedUserPerms("no-certs", nil, perms)
		got := decodeDashboard(t, env.authGet(t, "/api/dashboard", "no-certs", "")).CertificateHealth
		if got == nil || !got.Unread || got.Total != 0 || len(got.Soonest) != 0 {
			t.Fatalf("certificateHealth = %+v, want unread with no names", got)
		}
	})

	t.Run("readable namespaces hold no TLS secrets", func(t *testing.T) {
		installDashboardCache(t, func() error { return k8s.InitTestResourceCache(fake.NewClientset()) })
		env := newAuthTestServer(t)
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"alpha", "beta"}}
		perms.SetCanI("list", "", "secrets", "alpha", true)
		perms.SetCanI("list", "", "secrets", "beta", false)
		env.srv.seedUserPerms("some-secrets", nil, perms)
		got := decodeDashboard(t, env.authGet(t, "/api/dashboard", "some-secrets", "")).CertificateHealth
		if got == nil || !got.Partial || got.Unread {
			t.Fatalf("certificateHealth = %+v, want partial, read in alpha", got)
		}
	})

	t.Run("caller can read secrets in none of its namespaces", func(t *testing.T) {
		installDashboardCache(t, func() error { return k8s.InitTestResourceCache(fake.NewClientset()) })
		env := newAuthTestServer(t)
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"alpha"}}
		perms.SetCanI("list", "", "secrets", "alpha", false)
		env.srv.seedUserPerms("no-ns-secrets", nil, perms)
		got := decodeDashboard(t, env.authGet(t, "/api/dashboard", "no-ns-secrets", "")).CertificateHealth
		if got == nil || !got.Partial || !got.Unread {
			t.Fatalf("certificateHealth = %+v, want partial and unread", got)
		}
	})

	t.Run("tells Radar's own protected namespace from a real gap", func(t *testing.T) {
		installDashboardCache(t, func() error {
			return k8s.InitTestResourceCache(fake.NewClientset(testNamespaces("alpha", "beta", "radar")...))
		})
		t.Cleanup(k8s.SetTestProtectedNamespace("", "radar"))
		env := newAuthTestServer(t)
		admin := &auth.UserPermissions{}
		admin.SetCanI("list", "", "secrets", "", true)
		admin.SetCanI("list", "", "secrets", "alpha", true)
		env.srv.seedUserPerms("admin", nil, admin)
		noSecrets := &auth.UserPermissions{}
		noSecrets.SetCanI("list", "", "secrets", "", false)
		env.srv.seedUserPerms("no-secrets", nil, noSecrets)
		limited := &auth.UserPermissions{AllowedNamespaces: []string{"alpha", "beta", "radar"}}
		limited.SetCanI("list", "", "secrets", "alpha", true)
		limited.SetCanI("list", "", "secrets", "beta", false)
		env.srv.seedUserPerms("limited", nil, limited)
		for _, tc := range []struct {
			user, query  string
			onlyOwn, gap bool
		}{
			{"admin", "", true, true},
			{"admin", "?namespaces=alpha,radar", true, true},
			{"admin", "?namespaces=radar", true, true},
			{"admin", "?namespaces=alpha", false, false},
			{"no-secrets", "", false, true},
			{"limited", "", false, true},
			{"limited", "?namespaces=alpha,radar", true, true},
		} {
			resp := decodeDashboard(t, env.authGet(t, "/api/dashboard"+tc.query, tc.user, ""))
			got := resp.CertificateHealth
			if (got != nil) != tc.gap || got != nil && !got.Partial || resp.OnlyProtectedSecretsUnread != tc.onlyOwn {
				t.Errorf("%s %q: certificateHealth = %+v, only the protected namespace unread %v; want partial %v, %v", tc.user, tc.query, got, resp.OnlyProtectedSecretsUnread, tc.gap, tc.onlyOwn)
			}
		}
	})

	t.Run("a Secret collection limited to some namespaces is a real gap", func(t *testing.T) {
		installDashboardCache(t, func() error {
			return k8s.InitScopedTestResourceCacheNamespaces(fake.NewClientset(), map[string]k8score.ResourceScope{
				k8score.Secrets: {Enabled: true, Namespace: "alpha"},
			}, map[string][]string{k8score.Secrets: {"alpha", "radar"}})
		})
		t.Cleanup(k8s.SetTestProtectedNamespace("", "radar"))
		env := newAuthTestServer(t)
		admin := &auth.UserPermissions{}
		admin.SetCanI("list", "", "secrets", "", true)
		admin.SetCanI("list", "", "secrets", "alpha", true)
		env.srv.seedUserPerms("admin", nil, admin)
		for query, want := range map[string]bool{"": false, "?namespaces=alpha,radar": true} {
			resp := decodeDashboard(t, env.authGet(t, "/api/dashboard"+query, "admin", ""))
			if resp.CertificateHealth == nil || !resp.CertificateHealth.Partial || resp.OnlyProtectedSecretsUnread != want {
				t.Errorf("%q: certificateHealth = %+v, only the protected namespace unread %v, want %v", query, resp.CertificateHealth, resp.OnlyProtectedSecretsUnread, want)
			}
		}
	})

	t.Run("Radar collects secrets in one namespace", func(t *testing.T) {
		installDashboardCache(t, func() error {
			return k8s.InitScopedTestResourceCache(fake.NewClientset(), map[string]k8score.ResourceScope{
				k8score.Pods:    {Enabled: true},
				k8score.Secrets: {Enabled: true, Namespace: "alpha"},
			})
		})
		for _, query := range []string{"", "?namespaces=beta"} {
			if got := getDashboardNoAuth(t, query).CertificateHealth; got == nil || !got.Partial {
				t.Errorf("%q: certificateHealth = %+v, want partial", query, got)
			}
		}
		if got := getDashboardNoAuth(t, "?namespaces=alpha").CertificateHealth; got != nil {
			t.Errorf("collected namespace: certificateHealth = %+v, want nil (complete, no TLS secrets)", got)
		}
	})

	t.Run("Radar collects no secrets", func(t *testing.T) {
		installDashboardCache(t, func() error {
			return k8s.InitScopedTestResourceCache(fake.NewClientset(), map[string]k8score.ResourceScope{k8score.Pods: {Enabled: true}})
		})
		if got := getDashboardNoAuth(t, "").CertificateHealth; got != nil {
			t.Fatalf("certificateHealth = %+v, want no card when Radar never collects Secrets", got)
		}
	})

	t.Run("secrets still loading", func(t *testing.T) {
		installDashboardCache(t, func() error {
			return k8s.InitTestPromotedSyncingCache(fake.NewClientset(), 5*time.Second, time.Hour, map[string]time.Duration{"secrets": time.Hour})
		})
		if got := getDashboardNoAuth(t, "").CertificateHealth; got != nil {
			t.Fatalf("certificateHealth = %+v, want no card while Secrets load", got)
		}
	})

	t.Run("secrets failed to load", func(t *testing.T) {
		installDashboardCache(t, func() error {
			return k8s.InitTestPromotedSyncingCache(fake.NewClientset(), 5*time.Second, 50*time.Millisecond, map[string]time.Duration{"secrets": time.Hour})
		})
		waitForReadiness(t, k8score.Secrets, k8s.KindFailed)
		if got := getDashboardNoAuth(t, "").CertificateHealth; got == nil || !got.Partial {
			t.Fatalf("certificateHealth = %+v, want partial once the load failed", got)
		}
	})
}

func TestDashboardNodesStillLoadingAreNotAnEmptyFleet(t *testing.T) {
	client := fake.NewClientset(allocatableNode(t), requestingPod(t, "team-a", "api"))
	installDashboardCache(t, func() error {
		return k8s.InitTestPromotedSyncingCache(client, 5*time.Second, time.Hour, map[string]time.Duration{"nodes": time.Hour})
	})
	body := getDashboardNoAuth(t, "")
	if body.ResourceCounts.Nodes.Total != 0 || body.NodePools != nil || body.NodeVersionSkew != nil || body.Metrics != nil {
		t.Errorf("nodes=%+v pools=%+v skew=%+v metrics=%+v, want no node figures while Nodes load",
			body.ResourceCounts.Nodes, body.NodePools, body.NodeVersionSkew, body.Metrics)
	}
	if !slices.Contains(body.PartialData, "Node") {
		t.Errorf("partialData = %v, want Node", body.PartialData)
	}
	if slices.Contains(body.ResourceCounts.Restricted, "nodes") {
		t.Errorf("restricted = %v, loading is not restricted", body.ResourceCounts.Restricted)
	}
	if n := countOf(body.PartialData, "Node"); n != 1 {
		t.Errorf("partialData = %v, want Node once", body.PartialData)
	}
}

func countOf(list []string, s string) int {
	n := 0
	for _, v := range list {
		if v == s {
			n++
		}
	}
	return n
}

func TestVitalsNodesStillLoadingAreNotAnEmptyFleet(t *testing.T) {
	client := fake.NewClientset(allocatableNode(t), requestingPod(t, "team-a", "api"))
	installDashboardCache(t, func() error {
		return k8s.InitTestPromotedSyncingCache(client, 5*time.Second, time.Hour, map[string]time.Duration{"nodes": time.Hour})
	})
	resp, err := http.Get(testServer.URL + "/api/vitals")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var body VitalsResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body.Nodes.Total != 0 || body.CPU != nil || body.Memory != nil || body.RequestsNamespaces != nil || body.MetricsServerAvailable {
		t.Errorf("nodes=%+v cpu=%+v mem=%+v, want no node-derived figures while Nodes load", body.Nodes, body.CPU, body.Memory)
	}
	if countOf(body.Completeness.Pending, "Node") != 1 {
		t.Errorf("pending = %v, want Node once", body.Completeness.Pending)
	}
	if slices.Contains(body.Completeness.Restricted, "Node") || body.Completeness.Complete {
		t.Errorf("completeness = %+v, want Node pending, not restricted, and incomplete", body.Completeness)
	}
}

func TestDashboardPodFiguresNeedTheCallersPodAccess(t *testing.T) {
	client := fake.NewClientset(requestingPod(t, "team-a", "api"), requestingPod(t, "team-b", "worker"))
	installDashboardCache(t, func() error { return k8s.InitTestResourceCache(client) })
	env := newAuthTestServer(t)

	for _, tc := range []struct {
		name         string
		allowed      []string
		podNS        []string
		clusterPods  bool
		wantPods     int
		wantRestrict bool
	}{
		{"all namespaces, deployments only", nil, nil, false, 0, true},
		{"namespaces, deployments only", []string{"team-a", "team-b"}, nil, false, 0, true},
		{"pods in one of two namespaces", []string{"team-a", "team-b"}, []string{"team-a"}, false, 1, false},
		{"all namespaces with pods", nil, nil, true, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user := "pods-" + tc.name
			perms := &auth.UserPermissions{AllowedNamespaces: tc.allowed}
			perms.SetCanI("list", "", "pods", "", tc.clusterPods)
			for _, ns := range []string{"team-a", "team-b"} {
				perms.SetCanI("list", "apps", "deployments", ns, true)
				perms.SetCanI("list", "", "pods", ns, slices.Contains(tc.podNS, ns))
			}
			env.srv.seedUserPerms(user, nil, perms)

			body := decodeDashboard(t, env.authGet(t, "/api/dashboard", user, ""))
			if got := body.ResourceCounts.Pods.Total; got != tc.wantPods {
				t.Errorf("pods = %d, want %d", got, tc.wantPods)
			}
			if got := body.Health.Healthy + body.Health.Warning + body.Health.Error; got != tc.wantPods {
				t.Errorf("pod health total = %d (%+v), want %d", got, body.Health, tc.wantPods)
			}
			if got := slices.Contains(body.ResourceCounts.Restricted, "pods"); got != tc.wantRestrict {
				t.Errorf("restricted = %v, want pods restricted: %v", body.ResourceCounts.Restricted, tc.wantRestrict)
			}
		})
	}
}

func TestDashboardRequestsWhilePodsLoad(t *testing.T) {
	client := fake.NewClientset(allocatableNode(t), requestingPod(t, "team-a", "api"))
	installDashboardCache(t, func() error {
		return k8s.InitTestPromotedSyncingCache(client, 5*time.Second, time.Hour, map[string]time.Duration{"pods": time.Hour})
	})
	for _, query := range []string{"", "?namespaces=team-a"} {
		body := getDashboardNoAuth(t, query)
		if !slices.Contains(body.PartialData, "Pod") {
			t.Errorf("%q: partialData = %v, want Pod while Pods load", query, body.PartialData)
		}
		m := body.Metrics
		if m == nil || m.CPU == nil || m.Memory == nil {
			t.Fatalf("%q: metrics = %+v, want capacity while Pods load", query, m)
		}
		if !m.RequestsLoading || m.CPU.RequestsMillis != 0 || m.CPU.RequestPercent != 0 || m.Memory.RequestsMillis != 0 {
			t.Errorf("%q: metrics = %+v cpu=%+v, want requests loading and zeroed", query, m, m.CPU)
		}
		if m.CPU.CapacityMillis != 4000 {
			t.Errorf("%q: capacity = %d, want 4000", query, m.CPU.CapacityMillis)
		}
	}
}

// A Node informer past its load deadline is failed, not loading: the UI must
// be able to tell the two apart.
func TestDashboardAndVitalsNodesFailed(t *testing.T) {
	client := fake.NewClientset(allocatableNode(t))
	installDashboardCache(t, func() error {
		return k8s.InitTestPromotedSyncingCache(client, 5*time.Second, 50*time.Millisecond, map[string]time.Duration{"nodes": time.Hour})
	})
	waitForReadiness(t, k8score.Nodes, k8s.KindFailed)

	body := getDashboardNoAuth(t, "")
	if !body.NodesFailed {
		t.Error("nodesFailed = false, want true")
	}
	if slices.Contains(body.PartialData, "Node") || slices.Contains(body.ResourceCounts.Restricted, "nodes") {
		t.Errorf("partialData = %v restricted = %v, want Node in neither", body.PartialData, body.ResourceCounts.Restricted)
	}
	if body.ResourceCounts.Nodes.Total != 0 || body.NodePools != nil || body.Metrics != nil || body.NodeVersionSkew != nil {
		t.Errorf("want no node figures from a failed informer: nodes=%+v pools=%+v metrics=%+v", body.ResourceCounts.Nodes, body.NodePools, body.Metrics)
	}

	resp, err := http.Get(testServer.URL + "/api/vitals")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var vitals VitalsResponse
	if err := json.NewDecoder(resp.Body).Decode(&vitals); err != nil {
		t.Fatal(err)
	}
	c := vitals.Completeness
	if !slices.Equal(c.Failed, []string{"Node"}) || slices.Contains(c.Pending, "Node") || slices.Contains(c.Restricted, "Node") || c.Complete {
		t.Errorf("completeness = %+v, want Node failed only, and incomplete", c)
	}
	if vitals.Nodes.Total != 0 || vitals.CPU != nil || vitals.Memory != nil {
		t.Errorf("vitals nodes=%+v cpu=%+v, want no node figures", vitals.Nodes, vitals.CPU)
	}
}

// GitOps controllers are found by their Pods; a caller who can see the
// controller namespace but not list its Pods gets "unknown", not healthy and
// not "no GitOps".
func TestDashboardGitOpsControllersNeedTheCallersPodAccess(t *testing.T) {
	server := pod("argocd-server-0", corev1.PodRunning, readyContainer())
	server.Namespace = "argocd"
	server.Labels = map[string]string{"app.kubernetes.io/name": "argocd-server"}
	reconciler := pod("argocd-application-controller-0", corev1.PodRunning, readyContainer())
	reconciler.Namespace = "argocd"
	reconciler.Labels = map[string]string{"app.kubernetes.io/name": "argocd-application-controller"}
	client := fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "argocd"}}, server, reconciler)
	installDashboardCache(t, func() error { return k8s.InitTestResourceCache(client) })
	env := newAuthTestServer(t)

	for _, tc := range []struct {
		name        string
		allowed     []string
		clusterPods bool
		argoPods    bool
		wantStatus  string
		wantCtrls   int
		wantUnread  []string
	}{
		{"pods readable", []string{"argocd"}, false, true, ctrlStatusHealthy, 2, nil},
		{"argocd visible, pods denied", []string{"argocd"}, false, false, ctrlStatusUnknown, 0, []string{"argocd"}},
		{"all namespaces, pods denied", nil, false, false, ctrlStatusUnknown, 0, []string{"argocd"}},
		{"all namespaces with pods", nil, true, true, ctrlStatusHealthy, 2, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user := "gitops-" + tc.name
			perms := &auth.UserPermissions{AllowedNamespaces: tc.allowed}
			perms.SetCanI("list", "", "pods", "", tc.clusterPods)
			perms.SetCanI("list", "", "pods", "argocd", tc.argoPods)
			perms.SetCanI("list", "apps", "deployments", "argocd", true)
			env.srv.seedUserPerms(user, nil, perms)

			got := decodeDashboard(t, env.authGet(t, "/api/dashboard", user, "")).GitOpsControllers
			if got == nil {
				t.Fatal("gitopsControllers = nil, want a card")
			}
			if got.Status != tc.wantStatus || len(got.Controllers) != tc.wantCtrls || !slices.Equal(got.UnreadNamespaces, tc.wantUnread) {
				t.Errorf("gitops = %+v, want status %s, %d controllers, unread %v", got, tc.wantStatus, tc.wantCtrls, tc.wantUnread)
			}
		})
	}
}

func TestDashboardSecretCountNeedsTheCallersSecretAccess(t *testing.T) {
	client := fake.NewClientset(
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: "team-a"}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "b", Namespace: "team-b"}},
	)
	installDashboardCache(t, func() error { return k8s.InitTestResourceCache(client) })
	env := newAuthTestServer(t)

	for _, tc := range []struct {
		name           string
		allowed        []string
		clusterSecrets bool
		secretNS       []string
		want           int
		wantRestricted bool
	}{
		{"all namespaces, no secrets", nil, false, nil, 0, true},
		{"two namespaces, secrets in one", []string{"team-a", "team-b"}, false, []string{"team-a"}, 1, false},
		{"two namespaces, secrets in none", []string{"team-a", "team-b"}, false, nil, 0, true},
		{"all namespaces with secrets", nil, true, nil, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user := "secrets-" + tc.name
			perms := &auth.UserPermissions{AllowedNamespaces: tc.allowed}
			perms.SetCanI("list", "", "secrets", "", tc.clusterSecrets)
			for _, ns := range []string{"team-a", "team-b"} {
				perms.SetCanI("list", "", "secrets", ns, slices.Contains(tc.secretNS, ns))
			}
			env.srv.seedUserPerms(user, nil, perms)

			counts := decodeDashboard(t, env.authGet(t, "/api/dashboard", user, "")).ResourceCounts
			if counts.Secrets != tc.want {
				t.Errorf("secrets = %d, want %d", counts.Secrets, tc.want)
			}
			if got := slices.Contains(counts.Restricted, "secrets"); got != tc.wantRestricted {
				t.Errorf("restricted = %v, want secrets restricted: %v", counts.Restricted, tc.wantRestricted)
			}
		})
	}
}

// A cluster-wide Secret grant with a namespace blocked in Radar still counts
// the Secrets everywhere else.
func TestDashboardSecretCountSkipsOnlyBlockedNamespaces(t *testing.T) {
	client := fake.NewClientset(
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "a", Namespace: "team-a"}},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "b", Namespace: "team-b"}},
	)
	installDashboardCache(t, func() error { return k8s.InitTestResourceCache(client) })
	t.Cleanup(k8s.SetTestProtectedNamespace("", "team-b"))
	env := newAuthTestServer(t)

	perms := &auth.UserPermissions{}
	perms.SetCanI("list", "", "secrets", "", true)
	env.srv.seedUserPerms("cluster-reader", nil, perms)

	counts := decodeDashboard(t, env.authGet(t, "/api/dashboard", "cluster-reader", "")).ResourceCounts
	if counts.Secrets != 1 {
		t.Errorf("secrets = %d, want 1 (team-a only)", counts.Secrets)
	}
	if slices.Contains(counts.Restricted, "secrets") {
		t.Errorf("restricted = %v, want secrets readable", counts.Restricted)
	}
}

// The request named a namespace the caller can't see; the certificates cover
// less than was asked for.
func TestDashboardCertificatesPartialAgainstTheRequestedScope(t *testing.T) {
	installDashboardCache(t, func() error { return k8s.InitTestResourceCache(fake.NewClientset()) })
	env := newAuthTestServer(t)
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"alpha"}}
	perms.SetCanI("list", "", "secrets", "alpha", true)
	env.srv.seedUserPerms("alpha-only", nil, perms)

	got := decodeDashboard(t, env.authGet(t, "/api/dashboard?namespaces=alpha,beta", "alpha-only", "")).CertificateHealth
	if got == nil || !got.Partial || got.Unread {
		t.Errorf("asked alpha,beta: certificateHealth = %+v, want partial, read in alpha", got)
	}
	if got := decodeDashboard(t, env.authGet(t, "/api/dashboard?namespaces=alpha", "alpha-only", "")).CertificateHealth; got != nil {
		t.Errorf("asked alpha: certificateHealth = %+v, want nil (complete, no TLS secrets)", got)
	}
}

func waitForReadiness(t *testing.T, kind string, want k8s.KindReadiness) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for k8s.GetResourceCache().KindReadinessFor(kind) != want {
		if time.Now().After(deadline) {
			t.Fatalf("%s readiness = %v, want %v", kind, k8s.GetResourceCache().KindReadinessFor(kind), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestDashboardPodsPartial(t *testing.T) {
	client := fake.NewClientset(requestingPod(t, "team-a", "api"), requestingPod(t, "team-b", "worker"))
	installDashboardCache(t, func() error { return k8s.InitTestResourceCache(client) })
	env := newAuthTestServer(t)

	for _, tc := range []struct {
		name        string
		podNS       []string
		wantPartial bool
	}{
		{"pods in both namespaces", []string{"team-a", "team-b"}, false},
		{"pods in one of two", []string{"team-a"}, true},
		{"pods in neither", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user := "podspartial-" + tc.name
			perms := &auth.UserPermissions{AllowedNamespaces: []string{"team-a", "team-b"}}
			for _, ns := range []string{"team-a", "team-b"} {
				perms.SetCanI("list", "", "pods", ns, slices.Contains(tc.podNS, ns))
			}
			env.srv.seedUserPerms(user, nil, perms)
			counts := decodeDashboard(t, env.authGet(t, "/api/dashboard", user, "")).ResourceCounts
			if counts.PodsPartial != tc.wantPartial {
				t.Errorf("podsPartial = %v, want %v (counts %+v)", counts.PodsPartial, tc.wantPartial, counts.Pods)
			}
		})
	}

	t.Run("Radar collects pods in one namespace", func(t *testing.T) {
		installDashboardCache(t, func() error {
			return k8s.InitScopedTestResourceCache(client, map[string]k8score.ResourceScope{k8score.Pods: {Enabled: true, Namespace: "team-a"}})
		})
		if got := getDashboardNoAuth(t, "").ResourceCounts.PodsPartial; !got {
			t.Error("podsPartial = false, want true for a namespace-scoped collection")
		}
	})
}

func TestDashboardRequestsWhenPodsFailedToLoad(t *testing.T) {
	client := fake.NewClientset(allocatableNode(t), requestingPod(t, "team-a", "api"))
	installDashboardCache(t, func() error {
		return k8s.InitTestPromotedSyncingCache(client, 5*time.Second, 50*time.Millisecond, map[string]time.Duration{"pods": time.Hour})
	})
	waitForReadiness(t, k8score.Pods, k8s.KindFailed)
	body := getDashboardNoAuth(t, "")
	// A failed Pod load stays among the kinds still loading: unlike Nodes,
	// pod counts are still sent, from whatever the store holds.
	if !slices.Contains(body.PartialData, "Pod") {
		t.Errorf("partialData = %v, want Pod while the Pod load has failed", body.PartialData)
	}
	m := body.Metrics
	if m == nil || m.CPU == nil {
		t.Fatalf("metrics = %+v, want capacity", m)
	}
	if !m.RequestsFailed || m.RequestsLoading || m.CPU.RequestsMillis != 0 {
		t.Errorf("metrics = %+v cpu=%+v, want requestsFailed only and zeroed requests", m, m.CPU)
	}
	// The counts say so too, for a caller whose response carries no metrics.
	if !body.ResourceCounts.PodsFailed {
		t.Error("resourceCounts.podsFailed = false, want true while the Pod load has failed")
	}
}

// A permission check that errored is neither a grant nor a denial: the kind is
// reported unchecked and not restricted, and nothing is read on its strength.
func TestDashboardAccessCheckErrorsAreUncheckedNotRestricted(t *testing.T) {
	client := fake.NewClientset(
		requestingPod(t, "team-a", "api"), requestingPod(t, "team-b", "worker"),
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "s", Namespace: "team-b"}},
	)
	installDashboardCache(t, func() error { return k8s.InitTestResourceCache(client) })
	env := newAuthTestServer(t)

	t.Run("checks error in every namespace", func(t *testing.T) {
		// No answers seeded: the access reviews fail without an API server.
		env.srv.seedUserPerms("unchecked-all", nil, &auth.UserPermissions{AllowedNamespaces: []string{"team-a", "team-b"}})
		counts := decodeDashboard(t, env.authGet(t, "/api/dashboard", "unchecked-all", "")).ResourceCounts
		if !slices.Contains(counts.AccessUnchecked, "pods") || !slices.Contains(counts.AccessUnchecked, "secrets") {
			t.Errorf("accessUnchecked = %v, want pods and secrets", counts.AccessUnchecked)
		}
		if slices.Contains(counts.Restricted, "pods") || slices.Contains(counts.Restricted, "secrets") {
			t.Errorf("restricted = %v, an errored check is not a denial", counts.Restricted)
		}
		if counts.Pods.Total != 0 || counts.Secrets != 0 {
			t.Errorf("pods=%d secrets=%d, want nothing read without an answer", counts.Pods.Total, counts.Secrets)
		}
	})

	t.Run("check errors in one namespace", func(t *testing.T) {
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"team-a", "team-b"}}
		perms.SetCanI("list", "", "pods", "team-a", true)
		perms.SetCanI("list", "", "secrets", "team-a", false)
		env.srv.seedUserPerms("unchecked-one", nil, perms)
		counts := decodeDashboard(t, env.authGet(t, "/api/dashboard", "unchecked-one", "")).ResourceCounts
		if !slices.Equal(counts.AccessUnchecked, []string{"pods", "secrets"}) {
			t.Errorf("accessUnchecked = %v, want [pods secrets]", counts.AccessUnchecked)
		}
		if counts.Pods.Total != 1 || !counts.PodsPartial {
			t.Errorf("pods=%d partial=%v, want team-a's 1 pod, partial", counts.Pods.Total, counts.PodsPartial)
		}
		if slices.Contains(counts.Restricted, "secrets") {
			t.Errorf("restricted = %v, secrets were denied in one namespace and unchecked in the other", counts.Restricted)
		}
	})

	t.Run("every check answers", func(t *testing.T) {
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"team-a", "team-b"}}
		for _, ns := range []string{"team-a", "team-b"} {
			perms.SetCanI("list", "", "pods", ns, false)
			perms.SetCanI("list", "", "secrets", ns, false)
		}
		env.srv.seedUserPerms("answered", nil, perms)
		counts := decodeDashboard(t, env.authGet(t, "/api/dashboard", "answered", "")).ResourceCounts
		if len(counts.AccessUnchecked) != 0 || !slices.Contains(counts.Restricted, "pods") || !slices.Contains(counts.Restricted, "secrets") {
			t.Errorf("accessUnchecked = %v restricted = %v, want pods and secrets restricted", counts.AccessUnchecked, counts.Restricted)
		}
	})
}

func TestSumNodeUsageMissingSampleKeepsUsageOverAllCapacity(t *testing.T) {
	now := time.Now()
	nodes := []*corev1.Node{poolNode("a", nil), poolNode("b", nil)}
	samples := map[string]nodeUsage{"a": {cpuMillis: 500, memBytes: 1 << 30}}
	usage := sumNodeUsage(nodes, samples, now)
	cpu, _ := buildMetricSummaries(computeCapacityRequests(nodes, nil), usage.cpuMillis, usage.memBytes)
	if !usage.ok || usage.missing != 1 || cpu.UsageMillis != 500 || cpu.CapacityMillis != 4000 {
		t.Errorf("usage = %+v cpu = %+v, want 500m of 4000m with one node missing", usage, cpu)
	}
}

// Argo CD's health bears on Argo apps in every namespace, so the picker
// narrowing Home to team-a must not hide a crashing controller.
func TestDashboardGitOpsControllersOutsideThePicker(t *testing.T) {
	crashing := pod("argocd-application-controller-0", corev1.PodRunning, waitingContainer("CrashLoopBackOff"))
	crashing.Namespace = "argocd"
	crashing.Labels = map[string]string{"app.kubernetes.io/name": "argocd-application-controller"}
	client := fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "argocd"}},
		crashing,
	)
	installDashboardCache(t, func() error { return k8s.InitTestResourceCache(client) })
	env := newAuthTestServer(t)

	for _, tc := range []struct {
		name       string
		allowed    []string
		argoPods   bool
		wantStatus string
		wantUnread []string
	}{
		{"caller can list pods in argocd", []string{"team-a", "argocd"}, true, ctrlStatusCrashing, nil},
		{"caller sees argocd but can't list its pods", []string{"team-a", "argocd"}, false, ctrlStatusUnknown, []string{"argocd"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user := "gitops-picker-" + tc.name
			perms := &auth.UserPermissions{AllowedNamespaces: tc.allowed}
			perms.SetCanI("list", "", "pods", "team-a", true)
			perms.SetCanI("list", "", "pods", "argocd", tc.argoPods)
			env.srv.seedUserPerms(user, nil, perms)

			got := decodeDashboard(t, env.authGet(t, "/api/dashboard?namespaces=team-a", user, "")).GitOpsControllers
			if got == nil || got.Status != tc.wantStatus || !slices.Equal(got.UnreadNamespaces, tc.wantUnread) {
				t.Fatalf("gitops = %+v, want status %s, unread %v", got, tc.wantStatus, tc.wantUnread)
			}
		})
	}

	// Naming argocd would tell the caller a namespace they can't see exists, and
	// so would answering differently on a cluster that has none: the card says
	// only which tools' controllers went unchecked, the same either way.
	hidden := func(t *testing.T, user string) *DashboardGitOpsControllers {
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"team-a"}}
		perms.SetCanI("list", "", "pods", "team-a", true)
		env.srv.seedUserPerms(user, nil, perms)
		got := decodeDashboard(t, env.authGet(t, "/api/dashboard?namespaces=team-a", user, "")).GitOpsControllers
		want := []string{ctrlToolArgoCD, ctrlToolFluxCD}
		if got == nil || len(got.Controllers) != 0 || len(got.UnreadNamespaces) != 0 || !slices.Equal(got.UncheckedTools, want) {
			t.Fatalf("gitops = %+v, want unchecked %v and no namespaces", got, want)
		}
		// No controller was checked, so there's no healthy verdict either.
		if got.Status != ctrlStatusUnknown {
			t.Errorf("status = %q, want %q with no controller checked", got.Status, ctrlStatusUnknown)
		}
		return got
	}
	t.Run("caller can't see argocd", func(t *testing.T) { hidden(t, "gitops-hidden") })
	t.Run("cluster without GitOps namespaces", func(t *testing.T) {
		installDashboardCache(t, func() error {
			return k8s.InitTestResourceCache(fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}}))
		})
		hidden(t, "gitops-none")
	})
}

// A stuck Pod's row names the Pod and says why it won't start, so it follows
// the same Pod access as the counts.
func TestDashboardPodProblemsNeedTheCallersPodAccess(t *testing.T) {
	stuck := pod("web-0", corev1.PodPending)
	stuck.Namespace = "team-a"
	stuck.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Hour))
	stuck.Spec.Volumes = []corev1.Volume{{Name: "cfg", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "absent"}}}}}
	stuck.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: corev1.PodReasonUnschedulable, Message: "0/3 nodes are available: 3 Insufficient cpu.", LastTransitionTime: metav1.NewTime(time.Now().Add(-time.Hour))}}
	client := fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team-a"}}, stuck)
	installDashboardCache(t, func() error { return k8s.InitTestResourceCache(client) })
	env := newAuthTestServer(t)

	for _, tc := range []struct {
		name     string
		podsRead bool
	}{{"pods readable", true}, {"deployments only", false}} {
		t.Run(tc.name, func(t *testing.T) {
			user := "pod-problems-" + tc.name
			perms := &auth.UserPermissions{AllowedNamespaces: []string{"team-a"}}
			perms.SetCanI("list", "", "pods", "team-a", tc.podsRead)
			perms.SetCanI("list", "apps", "deployments", "team-a", true)
			env.srv.seedUserPerms(user, nil, perms)

			var podRows []string
			for _, p := range decodeDashboard(t, env.authGet(t, "/api/dashboard", user, "")).Problems {
				if p.Kind == "Pod" {
					podRows = append(podRows, p.Name+": "+p.Reason)
				}
			}
			if tc.podsRead && len(podRows) == 0 {
				t.Fatal("no Pod rows for a caller who can list Pods; the fixture no longer produces one")
			}
			if !tc.podsRead && len(podRows) != 0 {
				t.Errorf("Pod rows = %v, want none without list pods", podRows)
			}
		})
	}
}

// Without Radar's own Pod collection the controllers can't be checked for
// anyone, so the card is told so rather than left to give an all-clear.
func TestDashboardGitOpsControllersWithoutPodCollection(t *testing.T) {
	client := fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "argocd"}})
	installDashboardCache(t, func() error {
		return k8s.InitTestResourceCacheFromConfig(k8score.CacheConfig{
			Client:         client,
			ResourceScopes: map[string]k8score.ResourceScope{"pods": {Enabled: false}, "namespaces": {Enabled: true}},
		})
	})
	env := newAuthTestServer(t)
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"argocd"}}
	perms.SetCanI("list", "", "pods", "argocd", true)
	env.srv.seedUserPerms("gitops-no-pods", nil, perms)

	got := decodeDashboard(t, env.authGet(t, "/api/dashboard", "gitops-no-pods", "")).GitOpsControllers
	if got == nil || len(got.Controllers) != 0 || !slices.Equal(got.UncheckedTools, []string{ctrlToolArgoCD, ctrlToolFluxCD}) {
		t.Fatalf("gitops = %+v, want both tools unchecked", got)
	}
}

// Argo CD's server still running beside an application controller scaled to
// zero leaves every Application's last status in place with nothing updating it.
func TestDashboardGitOpsReconcilerScaledToZero(t *testing.T) {
	server := pod("argocd-server-0", corev1.PodRunning, readyContainer())
	server.Namespace = "argocd"
	server.Labels = map[string]string{"app.kubernetes.io/name": "argocd-server"}
	client := fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "argocd"}}, server)
	installDashboardCache(t, func() error { return k8s.InitTestResourceCache(client) })
	env := newAuthTestServer(t)
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"argocd"}}
	perms.SetCanI("list", "", "pods", "argocd", true)
	env.srv.seedUserPerms("gitops-no-reconciler", nil, perms)

	got := decodeDashboard(t, env.authGet(t, "/api/dashboard", "gitops-no-reconciler", "")).GitOpsControllers
	if got == nil || got.Status == ctrlStatusHealthy {
		t.Fatalf("gitops = %+v, want not healthy", got)
	}
	i := slices.IndexFunc(got.Controllers, func(c DashboardGitOpsController) bool { return c.Name == "argocd-application-controller" })
	if i < 0 || got.Controllers[i].Total != 0 || got.Controllers[i].Status != ctrlStatusDegraded {
		t.Fatalf("controllers = %+v, want the application controller reported absent", got.Controllers)
	}
	if slices.ContainsFunc(got.Controllers, func(c DashboardGitOpsController) bool { return c.Tool == ctrlToolFluxCD }) {
		t.Fatalf("controllers = %+v, want no Flux row on a cluster without Flux", got.Controllers)
	}
}

func TestDashboardFluxKindControllerScaledToZero(t *testing.T) {
	source := pod("source-controller-0", corev1.PodRunning, readyContainer())
	source.Namespace = "flux-system"
	source.Labels = map[string]string{"app": "source-controller"}
	client := fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "flux-system"}}, source)
	installDashboardCache(t, func() error { return k8s.InitTestResourceCache(client) })
	restore, err := k8s.SetTestResourceDiscovery(fake.NewClientset().Discovery())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	k8s.GetResourceDiscovery().AddAPIResource(k8s.APIResource{Group: "helm.toolkit.fluxcd.io", Version: "v2", Kind: "HelmRelease", Name: "helmreleases", Namespaced: true, Verbs: []string{"get", "list", "watch"}})
	env := newAuthTestServer(t)
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"flux-system"}}
	perms.SetCanI("list", "", "pods", "flux-system", true)
	env.srv.seedUserPerms("flux-no-helm-controller", nil, perms)

	got := decodeDashboard(t, env.authGet(t, "/api/dashboard", "flux-no-helm-controller", "")).GitOpsControllers
	if got == nil || got.Status == ctrlStatusHealthy {
		t.Fatalf("gitops = %+v, want not healthy", got)
	}
	if !slices.ContainsFunc(got.Controllers, func(c DashboardGitOpsController) bool {
		return c.Name == "helm-controller" && c.Status == ctrlStatusDegraded
	}) {
		t.Fatalf("controllers = %+v, want helm-controller reported absent where HelmReleases are served", got.Controllers)
	}
	if slices.ContainsFunc(got.Controllers, func(c DashboardGitOpsController) bool { return c.Name == "kustomize-controller" }) {
		t.Fatalf("controllers = %+v, want no kustomize-controller row where Kustomizations aren't served", got.Controllers)
	}
}

func TestNoteSoonestKeepsTheFiveThatExpireFirst(t *testing.T) {
	h := &DashboardCertificateHealth{}
	for i, d := range []int{40, -2, 12, 90, 3, 12, 60, 7} {
		h.noteSoonest(DashboardCertificate{Namespace: "ns", Name: string(rune('a' + i)), DaysLeft: d})
	}
	var got []int
	for _, c := range h.Soonest {
		got = append(got, c.DaysLeft)
	}
	if !slices.Equal(got, []int{-2, 3, 7, 12, 12}) {
		t.Fatalf("soonest days = %v", got)
	}
}

func TestDashboardGitOpsSveltos(t *testing.T) {
	manager := pod("connections", corev1.PodRunning, readyContainer())
	manager.Namespace = "projectsveltos"
	manager.Labels = map[string]string{"control-plane": "sc-manager"}
	agent := pod("spoke", corev1.PodRunning, readyContainer())
	agent.Namespace = manager.Namespace
	agent.Labels = map[string]string{"control-plane": "sveltos-agent"}
	client := fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: manager.Namespace}}, manager, agent)
	installDashboardCache(t, func() error { return k8s.InitTestResourceCache(client) })
	restore, err := k8s.SetTestResourceDiscovery(fake.NewClientset().Discovery())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restore)
	env := newAuthTestServer(t)
	read := func(user, namespace string, allowed bool) *DashboardGitOpsControllers {
		perms := &auth.UserPermissions{AllowedNamespaces: []string{namespace}}
		perms.SetCanI("list", "", "pods", manager.Namespace, allowed)
		env.srv.seedUserPerms(user, nil, perms)
		return decodeDashboard(t, env.authGet(t, "/api/dashboard", user, "")).GitOpsControllers
	}
	if got := read("spoke-reader", manager.Namespace, true); got != nil && len(got.Controllers) > 0 {
		t.Fatalf("without profile APIs: %+v", got)
	}
	k8s.GetResourceDiscovery().AddAPIResource(k8s.APIResource{Group: "config.projectsveltos.io", Version: "v1beta1", Kind: "Profile", Name: "profiles", Namespaced: true, Verbs: []string{"list"}})
	got := read("fleet-reader", manager.Namespace, true)
	if got == nil || got.Status != ctrlStatusDegraded || len(got.Controllers) != 2 || !slices.ContainsFunc(got.Controllers, func(c DashboardGitOpsController) bool {
		return c.Tool == ctrlToolSveltos && c.Name == "addon-controller" && c.Total == 0 && c.Status == ctrlStatusDegraded
	}) {
		t.Fatalf("want stopped addon-controller beside sc-manager: %+v", got)
	}
	denied := read("fleet-limited", manager.Namespace, false)
	if denied == nil || len(denied.Controllers) != 0 || !slices.Contains(denied.UncheckedTools, ctrlToolSveltos) || !slices.Equal(denied.UnreadNamespaces, []string{manager.Namespace}) {
		t.Fatalf("want unchecked Sveltos: %+v", denied)
	}
	hidden := read("fleet-hidden", "orchard", false)
	if hidden == nil || !slices.Contains(hidden.UncheckedTools, ctrlToolSveltos) || len(hidden.UnreadNamespaces) != 0 {
		t.Fatalf("want unnamed unchecked controller namespace: %+v", hidden)
	}
}

func TestDashboardGitOpsSveltosWithoutPods(t *testing.T) {
	for _, present := range []bool{false, true} {
		t.Run(map[bool]string{true: "stopped", false: "leftover CRDs"}[present], func(t *testing.T) {
			client := fake.NewClientset()
			if present {
				client = fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "projectsveltos"}})
			}
			installDashboardCache(t, func() error { return k8s.InitTestResourceCache(client) })
			restore, err := k8s.SetTestResourceDiscovery(fake.NewClientset().Discovery())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(restore)
			k8s.GetResourceDiscovery().AddAPIResource(k8s.APIResource{Group: "config.projectsveltos.io", Version: "v1beta1", Kind: "ClusterProfile", Name: "clusterprofiles", Verbs: []string{"list"}})
			env := newAuthTestServer(t)
			perms := &auth.UserPermissions{}
			perms.SetCanI("list", "", "pods", "projectsveltos", true)
			env.srv.seedUserPerms("viewer", nil, perms)
			got := decodeDashboard(t, env.authGet(t, "/api/dashboard", "viewer", "")).GitOpsControllers
			if present {
				if got == nil || len(got.Controllers) != 1 || got.Controllers[0].Name != "addon-controller" || got.Controllers[0].Status != ctrlStatusDegraded {
					t.Fatalf("want stopped addon-controller: %+v", got)
				}
			} else if got != nil && len(got.Controllers) != 0 {
				t.Fatalf("unexpected controller without namespace: %+v", got)
			}
		})
	}
}
