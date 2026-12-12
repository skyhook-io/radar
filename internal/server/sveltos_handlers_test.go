package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	ktesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/readscope"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

func newInMemoryK8sClient(t *testing.T, fn func(*http.Request) (*http.Response, error)) *kubernetes.Clientset {
	t.Helper()
	client, err := kubernetes.NewForConfig(&rest.Config{
		Host: "https://k8s.test",
		ContentConfig: rest.ContentConfig{
			ContentType: "application/json",
		},
		Transport: roundTripFunc(fn),
	})
	if err != nil {
		t.Fatalf("build in-memory k8s client: %v", err)
	}
	return client
}

func jsonHTTPResponse(status int, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     http.Header{"Content-Type": []string{"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func newProxyAuthServer(t *testing.T) *Server {
	t.Helper()
	srv := New(Config{
		DevMode: true,
		AuthConfig: auth.Config{
			Mode:         "proxy",
			Secret:       "test-secret",
			UserHeader:   "X-Forwarded-User",
			GroupsHeader: "X-Forwarded-Groups",
		},
	})
	t.Cleanup(srv.Stop)
	return srv
}

func serveSveltosGet(handler http.Handler, path, user, groups, secFetchSite string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+path, nil)
	if user != "" {
		req.Header.Set("X-Forwarded-User", user)
	}
	if groups != "" {
		req.Header.Set("X-Forwarded-Groups", groups)
	}
	if secFetchSite != "" {
		req.Header.Set("Sec-Fetch-Site", secFetchSite)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w
}

func serveSveltosPost(handler http.Handler, path, body, user, groups, secFetchSite string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if user != "" {
		req.Header.Set("X-Forwarded-User", user)
	}
	if groups != "" {
		req.Header.Set("X-Forwarded-Groups", groups)
	}
	if secFetchSite != "" {
		req.Header.Set("Sec-Fetch-Site", secFetchSite)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	return w
}

func assertValidCoverageMap(t *testing.T, covs map[string]*resourceapi.Coverage) {
	t.Helper()
	for kind, cov := range covs {
		if cov == nil {
			t.Fatalf("coverage[%q] is nil", kind)
		}
		if err := cov.Validate(); err != nil {
			t.Fatalf("coverage[%q] invalid: %v (%+v)", kind, err, *cov)
		}
	}
}

func SveltosTestAPIResources() []k8s.APIResource {
	verbs := []string{"get", "list", "watch"}
	return []k8s.APIResource{
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "ClusterProfile", Name: "clusterprofiles", Namespaced: false, Verbs: verbs},
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "Profile", Name: "profiles", Namespaced: true, Verbs: verbs},
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "ClusterSummary", Name: "clustersummaries", Namespaced: true, Verbs: verbs},
		{Group: sveltos.ClusterGroup, Version: "v1beta1", Kind: "SveltosCluster", Name: "sveltosclusters", Namespaced: true, Verbs: verbs},
	}
}

func SveltosTestAPIResourcesWithCAPI() []k8s.APIResource {
	return append(SveltosTestAPIResources(), k8s.APIResource{
		Group: sveltos.CAPIGroup, Version: "v1beta1", Kind: "Cluster", Name: "clusters", Namespaced: true,
		Verbs: []string{"get", "list", "watch"},
	})
}

func LoadSveltosTestEKSFixture(t *testing.T) []runtime.Object {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "pkg", "sveltos", "testdata", "sveltos-v1.18-eks.json"))
	if err != nil {
		t.Fatalf("read EKS fixture: %v", err)
	}
	var bundle struct {
		Profiles           []map[string]any `json:"profiles"`
		NamespacedProfiles []map[string]any `json:"namespacedProfiles"`
		Summaries          []map[string]any `json:"summaries"`
		Clusters           []map[string]any `json:"clusters"`
	}
	if err := json.Unmarshal(raw, &bundle); err != nil {
		t.Fatalf("unmarshal EKS fixture: %v", err)
	}
	var objs []runtime.Object
	for _, list := range [][]map[string]any{bundle.Profiles, bundle.NamespacedProfiles, bundle.Summaries, bundle.Clusters} {
		for _, m := range list {
			objs = append(objs, &unstructured.Unstructured{Object: m})
		}
	}
	return objs
}

func TestResolveSveltosDestination(t *testing.T) {
	cert := sealingKeyPEM(t, time.Unix(0, 0))
	block, _ := pem.Decode(cert)
	if block == nil {
		t.Fatal("missing certificate PEM")
	}
	fingerprints := []string{fmt.Sprintf("sha256:%x", sha256.Sum256(block.Bytes))}
	encodedCA := base64.StdEncoding.EncodeToString(cert)
	inlineCA := fmt.Sprintf(", certificate-authority-data: %q", encodedCA)
	caFile := filepath.Join(t.TempDir(), "local-ca.crt")
	if err := os.WriteFile(caFile, cert, 0600); err != nil {
		t.Fatal(err)
	}
	kubeconfig := func(server, trust string) []byte {
		return []byte(fmt.Sprintf(`apiVersion: v1
kind: Config
current-context: spoke-context
contexts:
- name: spoke-context
  context: {cluster: spoke, user: spoke}
clusters:
- name: other
  cluster: {server: "https://ignore.example"%s}
- name: spoke
  cluster: {server: %q%s}
users:
- name: spoke
  user: {token: private-token}
`, inlineCA, server, trust))
	}
	const endpoint = "https://gateway.example:6443/spoke-a"
	for _, tc := range []struct {
		name      string
		endpoint  string
		secret    map[string][]byte
		key       string
		pull      bool
		forbidden bool
		source    string
		reason    string
		gets      int
		wantCA    []string
	}{
		{name: "workload identity", endpoint: endpoint, source: "workloadIdentity"},
		{name: "inline CA", secret: map[string][]byte{"only": kubeconfig(endpoint, inlineCA)}, source: "kubeconfigSecret", gets: 1, wantCA: fingerprints},
		{name: "named key without current cluster CA", key: "actual", secret: map[string][]byte{"other": kubeconfig("https://ignore.example", inlineCA), "actual": kubeconfig(endpoint, "")}, source: "kubeconfigSecret", gets: 1},
		{name: "CA file reference", secret: map[string][]byte{"only": kubeconfig(endpoint, fmt.Sprintf(", certificate-authority: %q", caFile))}, source: "kubeconfigSecret", gets: 1},
		{name: "insecure TLS", secret: map[string][]byte{"only": kubeconfig(endpoint, inlineCA+", insecure-skip-tls-verify: true")}, source: "kubeconfigSecret", gets: 1},
		{name: "CA without a usable server URL", secret: map[string][]byte{"only": kubeconfig("not-a-url", inlineCA)}, gets: 1, reason: "invalid_url", wantCA: fingerprints},
		{name: "ambiguous key", secret: map[string][]byte{"one": nil, "two": nil}, reason: "ambiguous_key", gets: 1},
		{name: "pull mode", pull: true, endpoint: "https://ignore.example", reason: "pull_mode"},
		{name: "forbidden secret", forbidden: true, reason: "secret_unreadable", gets: 1},
		{name: "missing secret", reason: "no_endpoint", gets: 1},
		{name: "missing key", key: "missing", secret: map[string][]byte{"other": nil}, reason: "no_endpoint", gets: 1},
		{name: "missing current context", secret: map[string][]byte{"kubeconfig": []byte("kind: Config\napiVersion: v1\nclusters: [{name: x, cluster: {server: 'https://ignore.example'}}]")}, reason: "no_endpoint", gets: 1},
		{name: "invalid endpoint", endpoint: "https://user:password@gateway.example/spoke-a", reason: "invalid_url"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := fake.NewSimpleClientset()
			if tc.secret != nil {
				_, err := client.CoreV1().Secrets("fleet").Create(context.Background(), &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{Namespace: "fleet", Name: "spoke-a-sveltos-kubeconfig"}, Data: tc.secret,
				}, metav1.CreateOptions{})
				if err != nil {
					t.Fatal(err)
				}
				client.ClearActions()
			}
			registration := cnpgObj("lib.projectsveltos.io/v1beta1", "SveltosCluster", "fleet", "spoke-a", map[string]any{
				"kubeconfigKeyName": tc.key, "pullMode": tc.pull, "workloadIdentity": map[string]any{"endpoint": tc.endpoint},
			}, nil)
			resolve := func(targets map[sveltos.TargetKey]sveltos.DestinationTarget) map[sveltos.TargetKey]sveltos.DestinationIdentity {
				key := sveltos.TargetKey{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke-a"}
				target, ok := targets[key]
				if len(targets) != 1 || !ok {
					t.Fatalf("destination candidates = %+v, want %v", targets, key)
				}
				if tc.forbidden {
					client.PrependReactor("get", "secrets", func(action ktesting.Action) (bool, runtime.Object, error) {
						return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, target.SecretName, fmt.Errorf("permission denied"))
					})
				}
				identity := resolveSveltosDestination(t.Context(), func(ctx context.Context, ns, name string) (*corev1.Secret, error) {
					return client.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
				}, key, target)
				return map[sveltos.TargetKey]sveltos.DestinationIdentity{key: identity}
			}
			overview, err := sveltos.BuildOverview(sveltos.OverviewInput{
				SveltosClusters:     []*unstructured.Unstructured{registration},
				IncludeDestinations: true,
				ResolveDestinations: resolve,
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(overview.Registrations.Items) != 1 || overview.Registrations.Items[0].Destination == nil {
				t.Fatalf("registrations = %+v, want a destination", overview.Registrations.Items)
			}
			got := *overview.Registrations.Items[0].Destination
			if got.IdentitySource != tc.source || got.UnresolvedReason != tc.reason || len(client.Actions()) != tc.gets {
				t.Fatalf("destination = %+v; Kubernetes operations = %v", got, client.Actions())
			}
			if tc.source != "" && (got.Server != "https://gateway.example:6443" || !strings.HasPrefix(got.PathHash, "sha256:") || len(got.PathHash) != 71) {
				t.Fatalf("wrong sanitized destination: %+v", got)
			}
			if tc.reason != "" && (got.Server != "" || got.PathHash != "") {
				t.Fatalf("unresolved destination disclosed server or path hash: %+v", got)
			}
			if !slices.Equal(got.CAFingerprints, tc.wantCA) {
				t.Fatalf("caFingerprints = %#v, want %v", got.CAFingerprints, tc.wantCA)
			}
			raw, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), encodedCA) || strings.Contains(string(raw), "private-token") {
				t.Fatalf("destination wire response leaked secret material: %s", raw)
			}
		})
	}
}

func TestSveltosDestinationsNoSecretCollection(t *testing.T) {
	previous := k8s.ForceDisableSecretCollection
	t.Cleanup(func() { k8s.ForceDisableSecretCollection = previous })
	k8s.ForceDisableSecretCollection = true

	client := fake.NewSimpleClientset()
	key := sveltos.TargetKey{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke"}
	target := sveltos.DestinationTarget{SecretName: "spoke-sveltos-kubeconfig"}
	got := resolveSveltosDestination(t.Context(), func(ctx context.Context, ns, name string) (*corev1.Secret, error) {
		return client.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
	}, key, target)
	if got.UnresolvedReason != "secret_unreadable" || len(client.Actions()) != 0 {
		t.Fatalf("Secret policy ignored: %+v (%v)", got, client.Actions())
	}

	// Overview with include=destinations still succeeds (200) and reports secret_unreadable.
	seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(),
		cnpgObj("lib.projectsveltos.io/v1beta1", "SveltosCluster", "fleet", "spoke", nil, nil),
	)
	srv := New(Config{ListenAddress: "127.0.0.1"})
	t.Cleanup(srv.Stop)
	w := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=destinations", "", "", "same-origin")
	if w.Code != http.StatusOK {
		t.Fatalf("overview status = %d %s", w.Code, w.Body.String())
	}
	var ov sveltos.Overview
	if err := json.Unmarshal(w.Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	if len(ov.Registrations.Items) != 1 || ov.Registrations.Items[0].Destination == nil || ov.Registrations.Items[0].Destination.UnresolvedReason != "secret_unreadable" {
		t.Fatalf("expected secret_unreadable destination, got %+v", ov.Registrations.Items)
	}
}

func TestSveltosInstalledFromDiscovery(t *testing.T) {
	discoveryWith := func(groupKinds ...string) *k8s.ResourceDiscovery {
		client := fake.NewClientset()
		fakeDisc := client.Discovery().(*fakediscovery.FakeDiscovery)
		for _, groupKind := range groupKinds {
			group, kind, _ := strings.Cut(groupKind, "/")
			fakeDisc.Resources = append(fakeDisc.Resources, &metav1.APIResourceList{
				GroupVersion: group + "/v1beta1",
				APIResources: []metav1.APIResource{{Name: strings.ToLower(kind) + "s", Kind: kind, Namespaced: true, Verbs: metav1.Verbs{"list"}}},
			})
		}
		core, err := k8score.NewResourceDiscovery(fakeDisc)
		if err != nil {
			t.Fatal(err)
		}
		return &k8s.ResourceDiscovery{ResourceDiscovery: core}
	}

	if got := sveltosInstalled(nil); got != nil {
		t.Fatalf("no discovery must be unknown, got %v", *got)
	}
	if got := sveltosInstalled(discoveryWith("lib.projectsveltos.io/SveltosCluster")); got == nil || !*got {
		t.Fatalf("registrations served: want installed, got %v", got)
	}
	if got := sveltosInstalled(discoveryWith("config.projectsveltos.io/ClusterProfile")); got == nil || !*got {
		t.Fatalf("profiles alone can target Cluster API clusters: want installed, got %v", got)
	}
	if got := sveltosInstalled(discoveryWith("lib.projectsveltos.io/Classifier", "lib.projectsveltos.io/HealthCheck")); got == nil || *got {
		t.Fatalf("a managed cluster with only the agent's APIs is not a management cluster, got %v", got)
	}
	if got := sveltosInstalled(discoveryWith("apps.example.io/Widget")); got == nil || *got {
		t.Fatalf("complete discovery without Sveltos: want absent, got %v", got)
	}
}

func TestSveltosFixtureRESTShapes(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "podinfo"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "platform-baseline"}},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "web-0", Namespace: "default"}},
	))
	prevCtx := k8s.SetTestContextName("eks-mgmt")
	t.Cleanup(func() { k8s.SetTestContextName(prevCtx) })

	seedSyncedCNPGWorkspace(t, append(SveltosTestAPIResources(), SveltosTestEvidenceAPIResources()...), LoadSveltosTestEKSFixture(t)...)

	srv := New(Config{ListenAddress: "127.0.0.1"})
	t.Cleanup(srv.Stop)
	handler := srv.Handler()

	t.Run("capabilities advertises single sveltos flag and legacy route is removed", func(t *testing.T) {
		w := serveSveltosGet(handler, "/api/capabilities", "", "", "same-origin")
		if w.Code != http.StatusOK {
			t.Fatalf("capabilities = %d %s", w.Code, w.Body.String())
		}
		var caps struct {
			SveltosInstalled *bool           `json:"sveltosInstalled"`
			Features         map[string]bool `json:"features"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &caps); err != nil {
			t.Fatal(err)
		}
		if caps.SveltosInstalled == nil || !*caps.SveltosInstalled {
			t.Fatalf("sveltosInstalled = %v, want true", caps.SveltosInstalled)
		}
		if !caps.Features["sveltos"] {
			t.Fatalf("features.sveltos missing/false: %+v", caps.Features)
		}
		for _, legacyFlag := range []string{"sveltosDelivery", "sveltosClusters", "sveltosClusterDetail", "sveltosTargeting", "sveltosProfilePause", "sveltosDestinations"} {
			if _, exists := caps.Features[legacyFlag]; exists {
				t.Fatalf("legacy features.%s must be removed: %+v", legacyFlag, caps.Features)
			}
		}

		legacy := serveSveltosGet(handler, "/api/sveltos/destinations", "", "", "same-origin")
		if legacy.Code != http.StatusNotFound {
			t.Fatalf("legacy /api/sveltos/destinations = %d, want 404", legacy.Code)
		}
	})

	t.Run("overview default include=profiles", func(t *testing.T) {
		w := serveSveltosGet(handler, "/api/sveltos/overview", "", "", "same-origin")
		if w.Code != http.StatusOK {
			t.Fatalf("overview = %d %s", w.Code, w.Body.String())
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
			t.Fatal(err)
		}
		if _, hasRegs := raw["registrations"]; hasRegs {
			t.Fatalf("unrequested registrations must be omitted: %s", raw["registrations"])
		}
		var ov sveltos.Overview
		if err := json.Unmarshal(w.Body.Bytes(), &ov); err != nil {
			t.Fatal(err)
		}
		assertValidCoverageMap(t, ov.Coverage)
		if ov.Context != "eks-mgmt" || (ov.Installed == nil || !*ov.Installed) || (ov.Profiles.Truncated() || ov.Registrations.Truncated()) || ov.Partial {
			t.Fatalf("overview envelope = context=%q installed=%v truncated=%v partial=%v", ov.Context, ov.Installed, (ov.Profiles.Truncated() || ov.Registrations.Truncated()), ov.Partial)
		}
		if ov.Profiles.Items == nil || ov.Profiles.Total != 14 || ov.Counts.ClusterProfiles != 13 || ov.Counts.Profiles != 1 || countSveltosAttentionProfiles(ov.Profiles.Items) != 4 {
			t.Fatalf("overview counts = %+v (profilesPage=%+v)", ov.Counts, ov.Profiles.Items)
		}
		if len(ov.Profiles.Items) != 14 || ov.Profiles.Items[0].Name != "canary-config" || ov.Profiles.Items[0].Delivery.State != sveltos.StateFailed {
			t.Fatalf("first profile = %+v, want canary-config failed", ov.Profiles.Items[0])
		}
		if ov.Profiles.Items[0].Delivery.Breakdown != "0/2 delivered · 1 failed · 1 waiting for rollout" {
			t.Fatalf("canary-config breakdown = %q", ov.Profiles.Items[0].Delivery.Breakdown)
		}
		if len(ov.Profiles.Items[0].Delivery.RolloutHaltedBy) != 1 || ov.Profiles.Items[0].Delivery.RolloutHaltedBy[0].Name != "spoke-a" {
			t.Fatalf("canary-config halted rollout = by:%+v", ov.Profiles.Items[0].Delivery.RolloutHaltedBy)
		}
		if _, hasSC := ov.Coverage["sveltosclusters"]; hasSC {
			t.Fatalf("include=profiles must not read sveltosclusters: %+v", ov.Coverage)
		}
		for _, k := range []string{"clusterprofiles", "profiles", "clustersummaries"} {
			if ov.Coverage[k] == nil || ov.Coverage[k].Status != resourceapi.CoverageComplete {
				t.Fatalf("coverage[%q] = %+v, want complete", k, ov.Coverage[k])
			}
		}
	})

	t.Run("overview include=destinations skips clustersummaries", func(t *testing.T) {
		w := serveSveltosGet(handler, "/api/sveltos/overview?include=destinations", "", "", "same-origin")
		if w.Code != http.StatusOK {
			t.Fatalf("overview?include=destinations = %d %s", w.Code, w.Body.String())
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
			t.Fatal(err)
		}
		if _, hasProfiles := raw["profiles"]; hasProfiles {
			t.Fatalf("include=destinations must omit profiles: %s", raw["profiles"])
		}
		var ov sveltos.Overview
		if err := json.Unmarshal(w.Body.Bytes(), &ov); err != nil {
			t.Fatal(err)
		}
		assertValidCoverageMap(t, ov.Coverage)
		if _, hasSum := ov.Coverage["clustersummaries"]; hasSum {
			t.Fatalf("include=destinations must skip clustersummaries: %+v", ov.Coverage)
		}
		if ov.Registrations.Items == nil || ov.Registrations.Total != 2 || len(ov.Registrations.Items) != 2 {
			t.Fatalf("registrations = %d (page %+v), want 2", len(ov.Registrations.Items), ov.Registrations.Items)
		}
		if ov.Registrations.Items[0].Ref.Name != "spoke-a" || ov.Registrations.Items[0].Destination == nil {
			t.Fatalf("first registration = %+v", ov.Registrations.Items[0])
		}
	})

	t.Run("overview targets projection via POST", func(t *testing.T) {
		w := serveSveltosPost(handler, "/api/sveltos/overview", `{"include":["profiles"],"targets":["sveltos/fleet/spoke-a"]}`, "", "", "same-origin")
		if w.Code != http.StatusOK {
			t.Fatalf("POST overview targets = %d %s", w.Code, w.Body.String())
		}
		var ov sveltos.Overview
		if err := json.Unmarshal(w.Body.Bytes(), &ov); err != nil {
			t.Fatal(err)
		}
		if ov.Scope != sveltos.DeliveryScopeSelectedTargets || len(ov.Profiles.Items) == 0 {
			t.Fatalf("expected scoped overview profiles for spoke-a: scope=%q profiles=%d", ov.Scope, len(ov.Profiles.Items))
		}
		for _, p := range ov.Profiles.Items {
			if p.Delivery.Scope != sveltos.DeliveryScopeSelectedTargets || p.Delivery.Counts.Total == 0 {
				t.Fatalf("profile %s missing scoped delivery rollup: %+v", p.Name, p)
			}
			if p.Name == "prod-only" {
				t.Fatalf("unmatched profile prod-only should be excluded by targets filter")
			}
		}
	})

	t.Run("profile detail cursor pagination, selectedTarget, filters, and case-insensitive kind", func(t *testing.T) {
		w := serveSveltosGet(handler, "/api/sveltos/profiles/ClusterProfile/_/canary-config?limit=1&target=sveltos/fleet/spoke-b", "", "", "same-origin")
		if w.Code != http.StatusOK {
			t.Fatalf("profile detail = %d %s", w.Code, w.Body.String())
		}
		var detail sveltos.ProfileDetail
		if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil {
			t.Fatal(err)
		}
		assertValidCoverageMap(t, detail.Coverage)
		if detail.Context != "eks-mgmt" || detail.Name != "canary-config" || detail.Targets.Total != 2 || len(detail.Targets.Items) != 1 {
			t.Fatalf("detail = name=%q total=%d len=%d", detail.Name, detail.Targets.Total, len(detail.Targets.Items))
		}
		if (detail.Targets.NextCursor == "") || detail.Targets.Reset {
			t.Fatalf("paging = %+v", detail.Targets)
		}
		if detail.Targets.Items[0].Ref.Name != "spoke-a" || detail.Targets.Items[0].State != sveltos.StateFailed {
			t.Fatalf("page 0 target = %+v, want spoke-a failed", detail.Targets.Items[0])
		}
		if detail.SelectedTarget == nil || detail.SelectedTarget.Membership != sveltos.MembershipActive || detail.SelectedTarget.Target == nil || detail.SelectedTarget.Target.Ref.Name != "spoke-b" || detail.SelectedTarget.Target.State != sveltos.StateWaiting {
			t.Fatalf("selectedTarget = %+v, want active spoke-b waiting", detail.SelectedTarget)
		}
		if detail.Cleanup.Items == nil {
			t.Fatalf("cleanup must be non-nil")
		}

		// Second page via cursor: spoke-b is on the page and selectedTarget stays populated; hasMore is false.
		w2 := serveSveltosGet(handler, "/api/sveltos/profiles/clusterprofiles/_/canary-config?limit=1&cursor="+detail.Targets.NextCursor+"&target=sveltos/fleet/spoke-b", "", "", "same-origin")
		if w2.Code != http.StatusOK {
			t.Fatalf("page 1 = %d %s", w2.Code, w2.Body.String())
		}
		var page2 sveltos.ProfileDetail
		if err := json.Unmarshal(w2.Body.Bytes(), &page2); err != nil {
			t.Fatal(err)
		}
		if len(page2.Targets.Items) != 1 || page2.Targets.Items[0].Ref.Name != "spoke-b" || page2.SelectedTarget == nil || page2.SelectedTarget.Membership != sveltos.MembershipActive || (page2.Targets.NextCursor != "") {
			t.Fatalf("page 1 unexpected: page=%+v selected=%+v", page2.Targets, page2.SelectedTarget)
		}

		// Missing target returns 200 with selectedTarget.membership=notTargeted.
		wMiss := serveSveltosGet(handler, "/api/sveltos/profiles/clusterprofiles/_/canary-config?target=sveltos/fleet/no-such-cluster", "", "", "same-origin")
		if wMiss.Code != http.StatusOK {
			t.Fatalf("missing target = %d %s", wMiss.Code, wMiss.Body.String())
		}
		var miss sveltos.ProfileDetail
		if err := json.Unmarshal(wMiss.Body.Bytes(), &miss); err != nil {
			t.Fatal(err)
		}
		if miss.SelectedTarget == nil || miss.SelectedTarget.Membership != sveltos.MembershipNotTargeted {
			t.Fatalf("expected selectedTarget.membership=notTargeted, got %+v", miss.SelectedTarget)
		}

		// View filter keeps ordinary targets strictly in requested namespaces while
		// resolving the authorized selectedTarget independently.
		wMerged := serveSveltosGet(handler, "/api/sveltos/profiles/clusterprofiles/_/canary-config?namespaces=default&target=sveltos/fleet/spoke-a", "", "", "same-origin")
		if wMerged.Code != http.StatusOK {
			t.Fatalf("merged pin ns = %d %s", wMerged.Code, wMerged.Body.String())
		}
		var merged sveltos.ProfileDetail
		if err := json.Unmarshal(wMerged.Body.Bytes(), &merged); err != nil {
			t.Fatal(err)
		}
		if len(merged.Targets.Items) != 0 || merged.Targets.Total != 0 {
			t.Fatalf("selectedTarget must not widen ordinary list under namespaces=default, got %+v", merged.Targets)
		}
		if merged.SelectedTarget == nil || merged.SelectedTarget.Target == nil ||
			merged.SelectedTarget.Target.Ref.Name != "spoke-a" || merged.SelectedTarget.Target.State != sveltos.StateFailed {
			t.Fatalf("expected fleet summary read via independent selectedTarget, got %+v", merged.SelectedTarget)
		}

		// Namespaced Profile detail works with singular and plural kind.
		wProf := serveSveltosGet(handler, "/api/sveltos/profiles/Profile/fleet/team-a", "", "", "same-origin")
		if wProf.Code != http.StatusOK {
			t.Fatalf("namespaced profile = %d %s", wProf.Code, wProf.Body.String())
		}
		var profDetail sveltos.ProfileDetail
		if err := json.Unmarshal(wProf.Body.Bytes(), &profDetail); err != nil {
			t.Fatal(err)
		}
		if profDetail.Kind != "Profile" || profDetail.Namespace != "fleet" || profDetail.Name != "team-a" {
			t.Fatalf("namespaced profile detail = %+v", profDetail)
		}
	})

	t.Run("managers reverse lookup Helm and object modes", func(t *testing.T) {
		wHelm := serveSveltosGet(handler, "/api/sveltos/managers?kind=HelmRelease&group=helm.sh&namespace=podinfo&name=podinfo&target=sveltos/fleet/spoke-a", "", "", "same-origin")
		if wHelm.Code != http.StatusOK {
			t.Fatalf("managers helm = %d %s", wHelm.Code, wHelm.Body.String())
		}
		var resp sveltos.ManagersResponse
		if err := json.Unmarshal(wHelm.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		assertValidCoverageMap(t, resp.Coverage)
		if resp.Context != "eks-mgmt" || len(resp.Managers) < 2 {
			t.Fatalf("managers helm response = %+v", resp)
		}
		if resp.Managers[0].Evidence != sveltos.EvidenceProvisioned || resp.Managers[len(resp.Managers)-1].Evidence != sveltos.EvidenceConflict {
			t.Fatalf("expected provisioned winner before conflict claimant, got %+v", resp.Managers)
		}

		// Object mode for ClusterProfile skips reading namespaced profiles.
		wObj := serveSveltosGet(handler, "/api/sveltos/managers?kind=ConfigMap&namespace=platform-baseline&name=baseline-config&ownerKind=ClusterProfile&ownerName=baseline&annotatedTarget=sveltos/fleet/spoke-a&target=sveltos/fleet/spoke-a", "", "", "same-origin")
		if wObj.Code != http.StatusOK {
			t.Fatalf("managers object = %d %s", wObj.Code, wObj.Body.String())
		}
		var objResp sveltos.ManagersResponse
		if err := json.Unmarshal(wObj.Body.Bytes(), &objResp); err != nil {
			t.Fatal(err)
		}
		assertValidCoverageMap(t, objResp.Coverage)
		if _, hasProfiles := objResp.Coverage["profiles"]; hasProfiles {
			t.Fatalf("ClusterProfile object lookup should not read namespaced profiles: %+v", objResp.Coverage)
		}
		if len(objResp.Managers) != 1 || objResp.Managers[0].Profile.Name != "baseline" {
			t.Fatalf("object managers = %+v, want baseline", objResp.Managers)
		}
	})

	t.Run("GET /api/resources attaches Sveltos drawer facts and omits for non-Sveltos", func(t *testing.T) {
		for _, tc := range []struct {
			path  string
			field string
		}{
			{"/api/resources/clusterprofiles/_/canary-config?group=config.projectsveltos.io", "profile"},
			{"/api/resources/profiles/fleet/team-a?group=config.projectsveltos.io", "profile"},
			{"/api/resources/clustersummaries/fleet/canary-config-sveltos-spoke-a?group=config.projectsveltos.io", "summary"},
			{"/api/resources/sveltosclusters/fleet/spoke-a?group=lib.projectsveltos.io", "cluster"},
		} {
			w := serveSveltosGet(handler, tc.path, "", "", "same-origin")
			if w.Code != http.StatusOK {
				t.Fatalf("%s = %d %s", tc.path, w.Code, w.Body.String())
			}
			var got struct {
				Sveltos *sveltos.ResourceFacts `json:"sveltos"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if got.Sveltos == nil {
				t.Fatalf("%s missing sveltos drawer facts: %s", tc.path, w.Body.String())
			}
			switch tc.field {
			case "profile":
				if got.Sveltos.Profile == nil || got.Sveltos.Summary != nil || got.Sveltos.Cluster != nil {
					t.Fatalf("%s unexpected facts: %+v", tc.path, got.Sveltos)
				}
			case "summary":
				if got.Sveltos.Summary == nil || got.Sveltos.Profile != nil || got.Sveltos.Cluster != nil {
					t.Fatalf("%s unexpected facts: %+v", tc.path, got.Sveltos)
				}
			case "cluster":
				if got.Sveltos.Cluster == nil || got.Sveltos.Profile != nil || got.Sveltos.Summary != nil {
					t.Fatalf("%s unexpected facts: %+v", tc.path, got.Sveltos)
				}
			}
		}

		// Non-Sveltos resource omits sveltos field.
		wPod := serveSveltosGet(handler, "/api/resources/pods/default/web-0", "", "", "same-origin")
		if wPod.Code == http.StatusOK {
			var raw map[string]json.RawMessage
			if err := json.Unmarshal(wPod.Body.Bytes(), &raw); err != nil {
				t.Fatal(err)
			}
			if _, hasSveltos := raw["sveltos"]; hasSveltos {
				t.Fatalf("non-Sveltos resource should omit sveltos field: %s", raw["sveltos"])
			}
		}
	})
}

func TestSveltosFourRunModesAndAuthorization(t *testing.T) {
	const configGroup = sveltos.ConfigGroup
	const regGroup = sveltos.ClusterGroup

	profile := func(kind, namespace, name, targetNS, targetName string) *unstructured.Unstructured {
		u := cnpgObj(configGroup+"/v1beta1", kind, namespace, name, map[string]any{"syncMode": "Continuous"}, map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": "cluster.x-k8s.io/v1beta1", "kind": "Cluster", "namespace": targetNS, "name": targetName},
			},
		})
		u.SetUID(types.UID("uid-" + name))
		return u
	}

	seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(),
		profile("ClusterProfile", "", "cp-global", "default", "capi-from-cp"),
		profile("Profile", "default", "prof-default", "default", "capi-default"),
		profile("Profile", "broken", "prof-broken", "broken", "capi-broken"),
		cnpgObj(regGroup+"/v1beta1", "SveltosCluster", "default", "spoke-default", map[string]any{
			"workloadIdentity": map[string]any{"endpoint": "https://gateway.example/private%2Dpath-a?token=secret#frag"},
		}, nil),
		cnpgObj(regGroup+"/v1beta1", "SveltosCluster", "broken", "spoke-broken", nil, nil),
	)

	t.Run("shared unauthenticated listener enforces same-origin and sanitizes endpoints", func(t *testing.T) {
		srv := New(Config{ListenAddress: "0.0.0.0"})
		t.Cleanup(srv.Stop)
		handler := srv.Handler()

		w := serveSveltosGet(handler, "/api/sveltos/overview?include=profiles,destinations", "", "", "same-origin")
		if w.Code != http.StatusOK {
			t.Fatalf("same-origin = %d %s", w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "private-") || strings.Contains(w.Body.String(), "token=secret") {
			t.Fatalf("response leaked raw path/query: %s", w.Body.String())
		}
		var ov sveltos.Overview
		if err := json.Unmarshal(w.Body.Bytes(), &ov); err != nil {
			t.Fatal(err)
		}
		assertValidCoverageMap(t, ov.Coverage)
		if ov.Profiles.Items == nil || ov.Profiles.Total != 3 || ov.Registrations.Items == nil || ov.Registrations.Total != 5 {
			t.Fatalf("shared no-auth totals = profilesPage:%+v regsPage:%+v, want 3/5", ov.Profiles.Items, ov.Registrations.Items)
		}

		cross := serveSveltosGet(handler, "/api/sveltos/overview?include=destinations", "", "", "cross-site")
		if cross.Code != http.StatusForbidden {
			t.Fatalf("cross-site = %d %s, want 403", cross.Code, cross.Body.String())
		}
	})

	t.Run("in-cluster auth and Radar Hub enforce per-kind LIST SAR and never disclose hidden namespaces", func(t *testing.T) {
		for _, isCloud := range []bool{false, true} {
			mode := "in-cluster-auth"
			if isCloud {
				mode = "radar-hub"
			}
			t.Run(mode, func(t *testing.T) {
				if isCloud {
					t.Setenv("RADAR_CLOUD_MODE", "true")
				}
				var mu sync.Mutex
				var secretGets []string
				client := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
					if req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/secrets/") {
						mu.Lock()
						secretGets = append(secretGets, req.URL.Path)
						mu.Unlock()
					}
					return jsonHTTPResponse(http.StatusNotFound, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`), nil
				})
				prevClient := k8s.SetTestClient(client)
				t.Cleanup(func() { k8s.SetTestClient(prevClient) })

				// 1. Caller has namespace visibility (list pods in default), but DENIED list on all Sveltos registration/profile kinds.
				srv := newProxyAuthServer(t)
				var handler http.Handler = srv.Handler()
				if isCloud {
					handler = cloud.AuthenticatedTunnelHandler(handler)
				}
				deniedPerms := &auth.UserPermissions{AllowedNamespaces: []string{"default"}}
				for group, res := range map[string]string{configGroup: "profiles", regGroup: "sveltosclusters"} {
					allow(deniedPerms, group, res, "", false)
					allow(deniedPerms, group, res, "default", false)
					allow(deniedPerms, group, res, "broken", false)
				}
				allow(deniedPerms, configGroup, "clusterprofiles", "", false)
				srv.seedUserPerms("pod-only", nil, deniedPerms)

				w := serveSveltosGet(handler, "/api/sveltos/overview?include=profiles,destinations", "pod-only", "", "same-origin")
				if w.Code != http.StatusOK {
					t.Fatalf("denied caller overview = %d %s", w.Code, w.Body.String())
				}
				var deniedOv sveltos.Overview
				if err := json.Unmarshal(w.Body.Bytes(), &deniedOv); err != nil {
					t.Fatal(err)
				}
				assertValidCoverageMap(t, deniedOv.Coverage)
				// Registrations follow namespace visibility (default is visible); profiles
				// and destination identity require exact per-kind LIST and report user_forbidden.
				if len(deniedOv.Profiles.Items) != 0 || len(deniedOv.Registrations.Items) != 1 || deniedOv.Registrations.Items[0].Ref.Name != "spoke-default" || deniedOv.Registrations.Items[0].Destination != nil || !deniedOv.Partial {
					t.Fatalf("denied caller must see zero profiles and only visible registration without destination: %+v", deniedOv)
				}
				for _, k := range []string{"clusterprofiles", "profiles", "destinations"} {
					cov := deniedOv.Coverage[k]
					if cov == nil || cov.Status != resourceapi.CoveragePartial || cov.Read != nil || len(cov.Gaps) != 1 || cov.Gaps[0].Code != readreason.UserForbidden {
						t.Fatalf("coverage[%q] = %+v, want user_forbidden gap", k, cov)
					}
				}
				if strings.Contains(w.Body.String(), "broken") {
					t.Fatalf("unscoped denied response leaked hidden namespace 'broken': %s", w.Body.String())
				}
				mu.Lock()
				if len(secretGets) != 0 {
					t.Fatalf("denied caller triggered Secret GETs: %v", secretGets)
				}
				mu.Unlock()

				// 2. Caller allowed list profiles & sveltosclusters ONLY in default (denied in broken), allowed clusterprofiles.
				limitedPerms := &auth.UserPermissions{AllowedNamespaces: []string{"default"}}
				for group, res := range map[string]string{configGroup: "profiles", regGroup: "sveltosclusters"} {
					allow(limitedPerms, group, res, "", false)
					allow(limitedPerms, group, res, "default", true)
					allow(limitedPerms, group, res, "broken", false)
				}
				allow(limitedPerms, configGroup, "clusterprofiles", "", true)
				srv.seedUserPerms("ns-reader", nil, limitedPerms)

				w2 := serveSveltosGet(handler, "/api/sveltos/overview?include=profiles,destinations", "ns-reader", "", "same-origin")
				if w2.Code != http.StatusOK {
					t.Fatalf("limited caller overview = %d %s", w2.Code, w2.Body.String())
				}
				if strings.Contains(w2.Body.String(), "broken") {
					t.Fatalf("unscoped limited response leaked hidden namespace 'broken': %s", w2.Body.String())
				}
				var limitedOv sveltos.Overview
				if err := json.Unmarshal(w2.Body.Bytes(), &limitedOv); err != nil {
					t.Fatal(err)
				}
				assertValidCoverageMap(t, limitedOv.Coverage)
				if !limitedOv.Partial {
					t.Fatalf("expected narrowed overview to set partial=true")
				}
				if !slices.Contains(limitedOv.Coverage["sveltosclusters"].NarrowedBy, resourceapi.NarrowedByUserAccess) {
					t.Fatalf("expected sveltosclusters narrowedBy user_access: %+v", limitedOv.Coverage["sveltosclusters"])
				}
				var regNames []string
				for _, r := range limitedOv.Registrations.Items {
					regNames = append(regNames, r.Ref.Name)
				}
				slices.Sort(regNames)
				wantRegs := []string{"capi-default", "capi-from-cp", "spoke-default"}
				if !slices.Equal(regNames, wantRegs) {
					t.Fatalf("registrations = %v, want %v", regNames, wantRegs)
				}
				mu.Lock()
				for _, path := range secretGets {
					if strings.Contains(path, "/namespaces/broken/") {
						t.Fatalf("Secret GET attempted in denied namespace: %s", path)
					}
				}
				mu.Unlock()
			})
		}
	})

	t.Run("permission check failure is distinct from denial on secondary LIST and primary GET", func(t *testing.T) {
		// Fail all unseeded SubjectAccessReview POSTs with HTTP 500.
		sarErrClient := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
			return jsonHTTPResponse(http.StatusInternalServerError, `{"kind":"Status","apiVersion":"v1","status":"Failure","message":"apiserver down","code":500}`), nil
		})
		prevClient := k8s.SetTestClient(sarErrClient)
		t.Cleanup(func() { k8s.SetTestClient(prevClient) })

		srv := newProxyAuthServer(t)
		// Seed AllowedNamespaces only (no SetCanI entries) so per-kind SARs hit the failing client.
		srv.seedUserPerms("sar-fail-user", nil, &auth.UserPermissions{AllowedNamespaces: []string{"default"}})

		// Overview: secondary per-kind LIST SAR failure produces user_permission_check_failed (never user_forbidden).
		wOv := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=profiles,destinations", "sar-fail-user", "", "same-origin")
		if wOv.Code != http.StatusOK {
			t.Fatalf("overview on SAR failure = %d %s", wOv.Code, wOv.Body.String())
		}
		var ov sveltos.Overview
		if err := json.Unmarshal(wOv.Body.Bytes(), &ov); err != nil {
			t.Fatal(err)
		}
		assertValidCoverageMap(t, ov.Coverage)
		for _, k := range []string{"clusterprofiles", "profiles", "destinations"} {
			cov := ov.Coverage[k]
			if cov == nil || len(cov.Gaps) != 1 || cov.Gaps[0].Code != readreason.UserPermissionCheckFailed {
				t.Fatalf("coverage[%q] = %+v, want user_permission_check_failed", k, cov)
			}
		}

		// Primary GET on ClusterProfile: SAR error -> 503 user_permission_check_failed.
		wGet503 := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/cp-global", "sar-fail-user", "", "same-origin")
		var errBody resourceapi.ReadError
		if wGet503.Code != http.StatusServiceUnavailable || json.Unmarshal(wGet503.Body.Bytes(), &errBody) != nil || errBody.ErrorCode != readreason.UserPermissionCheckFailed {
			t.Fatalf("primary GET on SAR error = %d %s, want 503 user_permission_check_failed", wGet503.Code, wGet503.Body.String())
		}

		// Primary GET on ClusterProfile: explicit denial -> 403 user_forbidden.
		denyPerms := &auth.UserPermissions{AllowedNamespaces: []string{"default"}}
		denyPerms.SetCanI("get", configGroup, "clusterprofiles", "", false)
		denyPerms.SetCanI("get", configGroup, "profiles", "broken", false)
		denyPerms.SetCanI("get", configGroup, "profiles", "default", true)
		srv.seedUserPerms("deny-cp-user", nil, denyPerms)
		wGet403 := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/cp-global", "deny-cp-user", "", "same-origin")
		if wGet403.Code != http.StatusForbidden || json.Unmarshal(wGet403.Body.Bytes(), &errBody) != nil || errBody.ErrorCode != readreason.UserForbidden {
			t.Fatalf("primary GET on denial = %d %s, want 403 user_forbidden", wGet403.Code, wGet403.Body.String())
		}

		// Primary GET on Profile in denied/hidden namespace -> 403 user_forbidden.
		wHidden := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/profiles/broken/prof-broken", "deny-cp-user", "", "same-origin")
		if wHidden.Code != http.StatusForbidden || json.Unmarshal(wHidden.Body.Bytes(), &errBody) != nil || errBody.ErrorCode != readreason.UserForbidden {
			t.Fatalf("primary GET in denied ns = %d %s, want 403 user_forbidden", wHidden.Code, wHidden.Body.String())
		}

		// Primary GET on missing Profile with exact get permission -> 404 object_not_found.
		w404 := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/profiles/default/does-not-exist", "deny-cp-user", "", "same-origin")
		if w404.Code != http.StatusNotFound || json.Unmarshal(w404.Body.Bytes(), &errBody) != nil || errBody.ErrorCode != readreason.ObjectNotFound {
			t.Fatalf("primary GET missing = %d %s, want 404 object_not_found", w404.Code, w404.Body.String())
		}

		// Primary GET on namespaced Profile requires exact `get profiles` decision:
		// pod visibility in default must not bypass denial (403) or SAR failure (503).
		podOnlyPerms := &auth.UserPermissions{AllowedNamespaces: []string{"default"}}
		podOnlyPerms.SetCanI("get", configGroup, "profiles", "default", false)
		srv.seedUserPerms("pod-only-detail", nil, podOnlyPerms)
		wProf403 := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/profile/default/prof-default", "pod-only-detail", "", "same-origin")
		if wProf403.Code != http.StatusForbidden || json.Unmarshal(wProf403.Body.Bytes(), &errBody) != nil || errBody.ErrorCode != readreason.UserForbidden {
			t.Fatalf("namespaced profile detail with pods-only access = %d %s, want 403 user_forbidden", wProf403.Code, wProf403.Body.String())
		}

		wProf503 := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/profile/default/prof-default", "sar-fail-user", "", "same-origin")
		if wProf503.Code != http.StatusServiceUnavailable || json.Unmarshal(wProf503.Body.Bytes(), &errBody) != nil || errBody.ErrorCode != readreason.UserPermissionCheckFailed {
			t.Fatalf("namespaced profile detail on SAR failure = %d %s, want 503 user_permission_check_failed", wProf503.Code, wProf503.Body.String())
		}

		// Caller with exact `get profiles` in default (even without pod visibility) succeeds.
		profileOnlyPerms := &auth.UserPermissions{AllowedNamespaces: []string{}}
		profileOnlyPerms.SetCanI("get", configGroup, "profiles", "default", true)
		srv.seedUserPerms("profile-only-detail", nil, profileOnlyPerms)
		wProf200 := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/profile/default/prof-default", "profile-only-detail", "", "same-origin")
		if wProf200.Code != http.StatusOK {
			t.Fatalf("namespaced profile detail with exact get grant = %d %s, want 200", wProf200.Code, wProf200.Body.String())
		}

		// Signed-in generic drawer GETs enforce ClusterProfile RBAC and namespace visibility.
		wDrawerCP := serveSveltosGet(srv.Handler(), "/api/resources/clusterprofiles/_/cp-global?group="+configGroup, "deny-cp-user", "", "same-origin")
		if wDrawerCP.Code != http.StatusForbidden || json.Unmarshal(wDrawerCP.Body.Bytes(), &errBody) != nil || errBody.ErrorCode != readreason.UserForbidden {
			t.Fatalf("signed-in drawer ClusterProfile denial = %d %s, want 403 user_forbidden", wDrawerCP.Code, wDrawerCP.Body.String())
		}
		for _, drawerPath := range []string{
			"/api/resources/profiles/broken/prof-broken?group=" + configGroup,
			"/api/resources/sveltosclusters/broken/spoke-broken?group=" + regGroup,
		} {
			wDrawerNS := serveSveltosGet(srv.Handler(), drawerPath, "deny-cp-user", "", "same-origin")
			if wDrawerNS.Code != http.StatusForbidden || json.Unmarshal(wDrawerNS.Body.Bytes(), &errBody) != nil || errBody.ErrorCode != readreason.UserNamespaceNotVisible {
				t.Fatalf("signed-in drawer %s = %d %s, want 403 user_namespace_not_visible", drawerPath, wDrawerNS.Code, wDrawerNS.Body.String())
			}
		}

		// Managers: SAR failure degrades to user_permission_check_failed gap.
		wMgr := serveSveltosGet(srv.Handler(), "/api/sveltos/managers?kind=HelmRelease&group=helm.sh&namespace=default&name=app&target=sveltos/default/spoke-default", "sar-fail-user", "", "same-origin")
		if wMgr.Code != http.StatusOK {
			t.Fatalf("managers on SAR failure = %d %s", wMgr.Code, wMgr.Body.String())
		}
		var mgrResp sveltos.ManagersResponse
		if err := json.Unmarshal(wMgr.Body.Bytes(), &mgrResp); err != nil {
			t.Fatal(err)
		}
		assertValidCoverageMap(t, mgrResp.Coverage)
		if mgrResp.Coverage["clusterprofiles"].Gaps[0].Code != readreason.UserPermissionCheckFailed {
			t.Fatalf("managers clusterprofiles gap = %+v, want user_permission_check_failed", mgrResp.Coverage["clusterprofiles"])
		}
	})
}

func TestSveltosCacheSyncAndRadarCollectorGaps(t *testing.T) {
	prevWait := sveltosDynamicSyncWait
	sveltosDynamicSyncWait = 25 * time.Millisecond
	t.Cleanup(func() { sveltosDynamicSyncWait = prevWait })

	kinds := SveltosTestAPIResources()
	listKinds := map[schema.GroupVersionResource]string{}
	for _, k := range kinds {
		listKinds[schema.GroupVersionResource{Group: k.Group, Version: k.Version, Resource: k.Name}] = k.Kind + "List"
	}

	t.Run("radar_forbidden on denied dynamic kind still serves readable profiles", func(t *testing.T) {
		profile := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "Profile", "default", "prof-1", map[string]any{"syncMode": "Continuous"}, nil)
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, profile)
		dyn.PrependReactor("list", "clusterprofiles", func(action ktesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: sveltos.ConfigGroup, Resource: "clusterprofiles"}, "", errors.New("sa forbidden"))
		})
		if err := k8s.InitTestDynamicResourceCache(dyn, kinds); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(k8s.ResetTestDynamicState)

		dc := k8s.GetDynamicResourceCache()
		profiles := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "profiles"}
		if err := dc.EnsureWatching(profiles); err != nil || !dc.WaitForSync(profiles, 5*time.Second) {
			t.Fatalf("sync profiles: %v", err)
		}

		srv := New(Config{ListenAddress: "127.0.0.1"})
		t.Cleanup(srv.Stop)
		w := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=profiles", "", "", "same-origin")
		if w.Code != http.StatusOK {
			t.Fatalf("overview = %d %s", w.Code, w.Body.String())
		}
		var ov sveltos.Overview
		if err := json.Unmarshal(w.Body.Bytes(), &ov); err != nil {
			t.Fatal(err)
		}
		assertValidCoverageMap(t, ov.Coverage)
		if cov := ov.Coverage["clusterprofiles"]; cov == nil || cov.Status != resourceapi.CoveragePartial || cov.Read != nil || len(cov.Gaps) != 1 || cov.Gaps[0].Code != readreason.RadarForbidden {
			t.Fatalf("clusterprofiles coverage = %+v, want radar_forbidden", cov)
		}
		if !ov.Partial || len(ov.Profiles.Items) != 1 || ov.Profiles.Items[0].Name != "prof-1" {
			t.Fatalf("partial=%v profiles=%+v, want partial overview with prof-1", ov.Partial, ov.Profiles.Items)
		}
	})

	t.Run("kind_sync_timed_out when dynamic watch stalls", func(t *testing.T) {
		restoreStall := k8s.SetTestDynamicSyncStallAfter(time.Millisecond)
		t.Cleanup(restoreStall)

		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds)
		dyn.PrependReactor("list", "clustersummaries", func(action ktesting.Action) (bool, runtime.Object, error) {
			if la, ok := action.(interface{ GetListOptions() metav1.ListOptions }); ok && la.GetListOptions().Limit != 1 {
				return true, nil, errors.New("initial list held")
			}
			return false, nil, nil
		})
		if err := k8s.InitTestDynamicResourceCache(dyn, kinds); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(k8s.ResetTestDynamicState)

		dc := k8s.GetDynamicResourceCache()
		sumGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
		if err := dc.EnsureWatching(sumGVR); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for dc.NamespaceObservation(sumGVR, "").ReasonCode != "sync_stalled" {
			if time.Now().After(deadline) {
				t.Fatalf("clustersummaries watch never stalled: %+v", dc.NamespaceObservation(sumGVR, ""))
			}
			time.Sleep(time.Millisecond)
		}

		srv := New(Config{ListenAddress: "127.0.0.1"})
		t.Cleanup(srv.Stop)
		w := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=profiles", "", "", "same-origin")
		if w.Code != http.StatusOK {
			t.Fatalf("overview = %d %s", w.Code, w.Body.String())
		}
		var ov sveltos.Overview
		if err := json.Unmarshal(w.Body.Bytes(), &ov); err != nil {
			t.Fatal(err)
		}
		assertValidCoverageMap(t, ov.Coverage)
		cov := ov.Coverage["clustersummaries"]
		if cov == nil || cov.Status != resourceapi.CoveragePartial || len(cov.Gaps) != 1 || cov.Gaps[0].Code != readreason.KindSyncTimedOut {
			t.Fatalf("clustersummaries coverage = %+v, want kind_sync_timed_out", cov)
		}
	})

	t.Run("radar_namespace_not_collected on explicit namespace outside SA watch scope", func(t *testing.T) {
		profIn := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "Profile", "default", "p-default", map[string]any{"syncMode": "Continuous"}, nil)
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, profIn)
		dyn.PrependReactor("list", "profiles", func(action ktesting.Action) (bool, runtime.Object, error) {
			ns := action.GetNamespace()
			if ns == "" || ns == "broken" {
				return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: sveltos.ConfigGroup, Resource: "profiles"}, "", errors.New("sa namespace-scoped"))
			}
			return false, nil, nil
		})
		if err := k8s.InitTestDynamicResourceCache(dyn, kinds); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(k8s.ResetTestDynamicState)

		dc := k8s.GetDynamicResourceCache()
		profGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "profiles"}
		if err := dc.EnsureWatchingContext(context.Background(), profGVR, "default"); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(3 * time.Second)
		for !dc.IsNamespaceSynced(profGVR, "default") {
			if time.Now().After(deadline) {
				t.Fatal("default profiles watch never synced")
			}
			time.Sleep(time.Millisecond)
		}

		srv := New(Config{ListenAddress: "0.0.0.0"})
		t.Cleanup(srv.Stop)

		// Explicit request for default,broken reads default and records radar_forbidden/radar_namespace_not_collected for broken.
		w := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=profiles&namespaces=default,broken", "", "", "same-origin")
		if w.Code != http.StatusOK {
			t.Fatalf("overview = %d %s", w.Code, w.Body.String())
		}
		var ov sveltos.Overview
		if err := json.Unmarshal(w.Body.Bytes(), &ov); err != nil {
			t.Fatal(err)
		}
		assertValidCoverageMap(t, ov.Coverage)
		cov := ov.Coverage["profiles"]
		if cov == nil || cov.Status != resourceapi.CoveragePartial || len(cov.Gaps) != 1 ||
			(cov.Gaps[0].Code != readreason.RadarForbidden && cov.Gaps[0].Code != readreason.RadarNamespaceNotCollected) {
			t.Fatalf("profiles explicit coverage = %+v, want radar_forbidden or radar_namespace_not_collected", cov)
		}

		// Unscoped overview narrows to namespace_collection.
		wUnscoped := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=profiles", "", "", "same-origin")
		if wUnscoped.Code != http.StatusOK {
			t.Fatalf("unscoped overview = %d %s", wUnscoped.Code, wUnscoped.Body.String())
		}
		var ovUnscoped sveltos.Overview
		if err := json.Unmarshal(wUnscoped.Body.Bytes(), &ovUnscoped); err != nil {
			t.Fatal(err)
		}
		assertValidCoverageMap(t, ovUnscoped.Coverage)
		if !slices.Contains(ovUnscoped.Coverage["profiles"].NarrowedBy, resourceapi.NarrowedByNamespaceCollection) {
			t.Fatalf("unscoped profiles coverage = %+v, want narrowedBy namespace_collection", ovUnscoped.Coverage["profiles"])
		}
	})
}

func TestSveltosDestinationsOptOut(t *testing.T) {
	seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(),
		cnpgObj("lib.projectsveltos.io/v1beta1", "SveltosCluster", "default", "spoke-wi", map[string]any{
			"workloadIdentity": map[string]any{"endpoint": "https://wi.example"},
		}, nil),
		cnpgObj("lib.projectsveltos.io/v1beta1", "SveltosCluster", "default", "spoke-pull", map[string]any{
			"pullMode": true,
		}, nil),
		cnpgObj("lib.projectsveltos.io/v1beta1", "SveltosCluster", "default", "spoke-secret", nil, nil),
	)

	var secretGets int
	client := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Path, "/secrets/") {
			secretGets++
		}
		return jsonHTTPResponse(http.StatusNotFound, `{}`), nil
	})
	prevClient := k8s.SetTestClient(client)
	t.Cleanup(func() { k8s.SetTestClient(prevClient) })

	t.Setenv("RADAR_SVELTOS_DESTINATIONS_ENABLED", "false")
	srv := New(Config{ListenAddress: "0.0.0.0"})
	t.Cleanup(srv.Stop)

	w := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=destinations", "", "", "same-origin")
	if w.Code != http.StatusOK {
		t.Fatalf("disabled overview = %d %s", w.Code, w.Body.String())
	}
	var ov sveltos.Overview
	if err := json.Unmarshal(w.Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	if !ov.DestinationsDisabled || len(ov.Registrations.Items) != 3 {
		t.Fatalf("disabled overview = %+v", ov)
	}
	for _, reg := range ov.Registrations.Items {
		if reg.Destination != nil {
			t.Fatalf("registration %s must omit destination when disabled: %+v", reg.Ref.Name, reg.Destination)
		}
	}
	if secretGets != 0 {
		t.Fatalf("disabled destinations made %d Secret GETs, want 0", secretGets)
	}

	// features.sveltos remains true even when destinations are disabled.
	wCaps := serveSveltosGet(srv.Handler(), "/api/capabilities", "", "", "same-origin")
	var caps struct {
		Features map[string]bool `json:"features"`
	}
	if wCaps.Code != http.StatusOK || json.Unmarshal(wCaps.Body.Bytes(), &caps) != nil || !caps.Features["sveltos"] {
		t.Fatalf("features.sveltos must remain true with destinations disabled: %d %s", wCaps.Code, wCaps.Body.String())
	}
}

func TestSveltosNamespacePin(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "apps"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "default"}},
	))
	seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(),
		cnpgObj("config.projectsveltos.io/v1beta1", "ClusterProfile", "", "cp-1", map[string]any{"syncMode": "Continuous"}, map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": "cluster.x-k8s.io/v1beta1", "kind": "Cluster", "namespace": "apps", "name": "capi-in"},
				map[string]any{"apiVersion": "cluster.x-k8s.io/v1beta1", "kind": "Cluster", "namespace": "default", "name": "capi-out"},
			},
		}),
		cnpgObj("config.projectsveltos.io/v1beta1", "Profile", "apps", "prof-in", map[string]any{"syncMode": "Continuous"}, nil),
		cnpgObj("config.projectsveltos.io/v1beta1", "Profile", "default", "prof-out", map[string]any{"syncMode": "Continuous"}, nil),
		cnpgObj("lib.projectsveltos.io/v1beta1", "SveltosCluster", "apps", "spoke-in", nil, nil),
		cnpgObj("lib.projectsveltos.io/v1beta1", "SveltosCluster", "default", "spoke-out", nil, nil),
	)

	var mu sync.Mutex
	var secretGets []string
	client := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Path, "/secrets/") {
			mu.Lock()
			secretGets = append(secretGets, req.URL.Path)
			mu.Unlock()
		}
		return jsonHTTPResponse(http.StatusNotFound, `{}`), nil
	})
	prevClient := k8s.SetTestClient(client)
	t.Cleanup(func() { k8s.SetTestClient(prevClient) })

	srv := New(Config{ListenAddress: "127.0.0.1"})
	t.Cleanup(srv.Stop)
	handler := srv.Handler()

	// Unpinned with explicit ?namespaces=apps: CAPI and SveltosCluster registration
	// rows, totals, and Secret lookups stay strictly within apps.
	wNS := serveSveltosGet(handler, "/api/sveltos/overview?include=destinations&namespaces=apps", "", "", "same-origin")
	if wNS.Code != http.StatusOK {
		t.Fatalf("unpinned ?namespaces=apps overview = %d %s", wNS.Code, wNS.Body.String())
	}
	var ovNS sveltos.Overview
	if err := json.Unmarshal(wNS.Body.Bytes(), &ovNS); err != nil {
		t.Fatal(err)
	}
	if ovNS.Registrations.Items == nil || ovNS.Registrations.Total != 2 || ovNS.Counts.Registrations != 2 || len(ovNS.Registrations.Items) != 2 {
		t.Fatalf("?namespaces=apps registrations = %d (page=%+v counts=%+v): %+v", len(ovNS.Registrations.Items), ovNS.Registrations.Items, ovNS.Counts, ovNS.Registrations.Items)
	}
	for _, r := range ovNS.Registrations.Items {
		if r.Ref.Namespace != "apps" {
			t.Fatalf("?namespaces=apps leaked out-of-scope registration: %+v", r)
		}
	}
	mu.Lock()
	for _, path := range secretGets {
		if !strings.Contains(path, "/namespaces/apps/") {
			t.Fatalf("?namespaces=apps Secret GET outside requested namespace: %s", path)
		}
	}
	secretGets = nil
	mu.Unlock()

	pinNamespaceScope(t) // pins to "apps"

	// Unscoped overview clamps to "apps", excludes out-of-pin CAPI refs from
	// registrations[] and totals, and never fetches Secrets outside "apps".
	w := serveSveltosGet(handler, "/api/sveltos/overview?include=profiles,destinations", "", "", "same-origin")
	if w.Code != http.StatusOK {
		t.Fatalf("pinned unscoped overview = %d %s", w.Code, w.Body.String())
	}
	var ov sveltos.Overview
	if err := json.Unmarshal(w.Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	assertValidCoverageMap(t, ov.Coverage)
	if !slices.Contains(ov.Coverage["profiles"].NarrowedBy, resourceapi.NarrowedByNamespacePin) {
		t.Fatalf("profiles coverage missing namespace_pin narrowing: %+v", ov.Coverage["profiles"])
	}
	for _, p := range ov.Profiles.Items {
		if p.Kind == "Profile" && p.Namespace != "apps" {
			t.Fatalf("out-of-pin Profile leaked: %+v", p)
		}
	}
	if ov.Registrations.Items == nil || ov.Registrations.Total != 2 || ov.Counts.Registrations != 2 || len(ov.Registrations.Items) != 2 {
		t.Fatalf("pinned registrations = %d (page=%+v counts=%+v): %+v", len(ov.Registrations.Items), ov.Registrations.Items, ov.Counts, ov.Registrations.Items)
	}
	for _, r := range ov.Registrations.Items {
		if r.Ref.Namespace != "apps" {
			t.Fatalf("out-of-pin registration leaked into registrations[]: %+v", r)
		}
	}
	mu.Lock()
	for _, path := range secretGets {
		if !strings.Contains(path, "/namespaces/apps/") {
			t.Fatalf("Secret GET outside pin: %s", path)
		}
	}
	mu.Unlock()

	// Profile detail projects out targets outside the namespace pin.
	wDetail := serveSveltosGet(handler, "/api/sveltos/profiles/clusterprofiles/_/cp-1", "", "", "same-origin")
	if wDetail.Code != http.StatusOK {
		t.Fatalf("pinned ClusterProfile detail = %d %s", wDetail.Code, wDetail.Body.String())
	}
	var detail sveltos.ProfileDetail
	if err := json.Unmarshal(wDetail.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	var targetNames []string
	for _, tgt := range detail.Targets.Items {
		targetNames = append(targetNames, tgt.Ref.Namespace+"/"+tgt.Ref.Name)
	}
	slices.Sort(targetNames)
	if !slices.Equal(targetNames, []string{"apps/capi-in"}) {
		t.Fatalf("profile detail visible targets = %v, want [apps/capi-in]", targetNames)
	}

	// Explicit ?namespaces=default outside pin -> 409 outside_namespace_pin.
	var errBody resourceapi.ReadError
	wOut := serveSveltosGet(handler, "/api/sveltos/overview?namespaces=default", "", "", "same-origin")
	if wOut.Code != http.StatusConflict || json.Unmarshal(wOut.Body.Bytes(), &errBody) != nil || errBody.ErrorCode != readreason.OutsideNamespacePin {
		t.Fatalf("overview outside pin = %d %s, want 409 outside_namespace_pin", wOut.Code, wOut.Body.String())
	}

	// Explicit Profile GET outside pin -> 409 outside_namespace_pin.
	wProfOut := serveSveltosGet(handler, "/api/sveltos/profiles/profiles/default/prof-out", "", "", "same-origin")
	if wProfOut.Code != http.StatusConflict || json.Unmarshal(wProfOut.Body.Bytes(), &errBody) != nil || errBody.ErrorCode != readreason.OutsideNamespacePin {
		t.Fatalf("profile GET outside pin = %d %s, want 409 outside_namespace_pin", wProfOut.Code, wProfOut.Body.String())
	}

	// Managers with all target namespaces outside pin -> 409 outside_namespace_pin.
	wMgrOut := serveSveltosGet(handler, "/api/sveltos/managers?kind=HelmRelease&group=helm.sh&namespace=default&name=app&target=sveltos/default/spoke-out", "", "", "same-origin")
	if wMgrOut.Code != http.StatusConflict || json.Unmarshal(wMgrOut.Body.Bytes(), &errBody) != nil || errBody.ErrorCode != readreason.OutsideNamespacePin {
		t.Fatalf("managers outside pin = %d %s, want 409 outside_namespace_pin", wMgrOut.Code, wMgrOut.Body.String())
	}
}

func TestSveltosContextSwitchReturns409(t *testing.T) {
	seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(),
		cnpgObj("config.projectsveltos.io/v1beta1", "ClusterProfile", "", "cp-1", map[string]any{"syncMode": "Continuous"}, nil),
	)

	// Stop the dynamic cache inside the SAR callback to simulate a context switch
	// between authorization and cache read / response write.
	for _, tc := range []struct {
		name string
		path string
	}{
		{"overview", "/api/sveltos/overview?include=profiles"},
		{"profile detail", "/api/sveltos/profiles/clusterprofiles/_/cp-1"},
		{"managers", "/api/sveltos/managers?kind=HelmRelease&group=helm.sh&namespace=default&name=app&target=sveltos/default/spoke-a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(),
				cnpgObj("config.projectsveltos.io/v1beta1", "ClusterProfile", "", "cp-1", map[string]any{"syncMode": "Continuous"}, nil),
			)
			dc := k8s.GetDynamicResourceCache()
			client := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
				dc.Stop()
				return jsonHTTPResponse(http.StatusCreated, `{"apiVersion":"authorization.k8s.io/v1","kind":"SubjectAccessReview","status":{"allowed":true}}`), nil
			})
			prevClient := k8s.SetTestClient(client)
			t.Cleanup(func() { k8s.SetTestClient(prevClient) })

			srv := newProxyAuthServer(t)
			srv.seedUserPerms("switcher", nil, &auth.UserPermissions{AllowedNamespaces: []string{"default"}})

			w := serveSveltosGet(srv.Handler(), tc.path, "switcher", "", "same-origin")
			var errBody resourceapi.ReadError
			if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &errBody) != nil || errBody.ErrorCode != readreason.ConnectionChanged {
				t.Fatalf("%s on context switch = %d %s, want 409 connection_changed", tc.name, w.Code, w.Body.String())
			}
		})
	}
}

func TestSveltosOversizedReadsAndBudgets(t *testing.T) {
	t.Run("cached informer above 25k objects does not abort with list_too_large and packs within 2 MiB budget", func(t *testing.T) {
		const total = 25005
		objs := make([]runtime.Object, 0, total)
		for i := range total {
			u := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": sveltos.ConfigGroup + "/v1beta1",
				"kind":       "ClusterProfile",
				"metadata": map[string]any{
					"name": fmt.Sprintf("cp-%05d", i),
					"uid":  fmt.Sprintf("uid-%05d", i),
				},
				"spec": map[string]any{"syncMode": "Continuous"},
			}}
			if i == total-1 {
				// Make the last item fail so worst-first ordering puts it first.
				u.Object["status"] = map[string]any{
					"matchingClusters": []any{
						map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "default", "name": "spoke-a"},
					},
					"failedClusters": []any{
						map[string]any{
							"clusterRef":     map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "default", "name": "spoke-a"},
							"failureMessage": "boom",
						},
					},
				}
			}
			objs = append(objs, u)
		}
		objs = append(objs, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"metadata":   map[string]any{"namespace": "default", "name": "spoke-a", "uid": "uid-spoke-a"},
			"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
		}})
		seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(), objs...)

		srv := New(Config{ListenAddress: "127.0.0.1"})
		t.Cleanup(srv.Stop)

		w := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=profiles", "", "", "same-origin")
		if w.Code != http.StatusOK {
			t.Fatalf("25k+ overview = %d %s", w.Code, w.Body.String())
		}
		if w.Body.Len() > sveltos.DefaultByteBudget+16 {
			t.Fatalf("response size %d exceeded 2 MiB budget", w.Body.Len())
		}
		var ov sveltos.Overview
		if err := json.Unmarshal(w.Body.Bytes(), &ov); err != nil {
			t.Fatal(err)
		}
		assertValidCoverageMap(t, ov.Coverage)
		if !(ov.Profiles.Truncated() || ov.Registrations.Truncated()) || ov.Partial {
			t.Fatalf("expected truncated=true partial=false on complete inventory, got truncated=%v partial=%v", (ov.Profiles.Truncated() || ov.Registrations.Truncated()), ov.Partial)
		}
		if ov.Profiles.Items == nil || ov.Profiles.Total != total || ov.Counts.ClusterProfiles != total || countSveltosAttentionProfiles(ov.Profiles.Items) != 1 {
			t.Fatalf("pre-truncation counts wrong: page=%+v counts=%+v", ov.Profiles.Items, ov.Counts)
		}
		if len(ov.Profiles.Items) == 0 || len(ov.Profiles.Items) >= total {
			t.Fatalf("expected partial packed profiles, got %d", len(ov.Profiles.Items))
		}
		if ov.Profiles.Items[0].Name != fmt.Sprintf("cp-%05d", total-1) || ov.Profiles.Items[0].Delivery.State != sveltos.StateFailed {
			t.Fatalf("expected failing profile packed first, got %+v", ov.Profiles.Items[0])
		}
		if ov.Coverage["clusterprofiles"].Status != resourceapi.CoverageComplete {
			t.Fatalf("read coverage must remain complete on packing truncation: %+v", ov.Coverage["clusterprofiles"])
		}
	})

	t.Run("clusterprofiles and profiles are served from the synced cache", func(t *testing.T) {
		kinds := SveltosTestAPIResources()
		listKinds := make(map[schema.GroupVersionResource]string, len(kinds))
		for _, kind := range kinds {
			listKinds[schema.GroupVersionResource{Group: kind.Group, Version: kind.Version, Resource: kind.Name}] = kind.Kind + "List"
		}
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds,
			cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "cp-1", nil, nil),
			cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "cp-2", nil, nil),
			cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "cp-3", nil, nil),
			cnpgObj(sveltos.ConfigGroup+"/v1beta1", "Profile", "default", "prof-1", nil, nil),
		)
		if err := k8s.InitTestDynamicResourceCache(dyn, kinds); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(k8s.ResetTestDynamicState)
		dc := k8s.GetDynamicResourceCache()
		for gvr := range listKinds {
			if err := dc.EnsureWatching(gvr); err != nil {
				t.Fatal(err)
			}
			if !dc.WaitForSync(gvr, 5*time.Second) {
				t.Fatalf("%s did not sync", gvr)
			}
		}
		dyn.ClearActions()

		srv := New(Config{ListenAddress: "127.0.0.1"})
		t.Cleanup(srv.Stop)
		w := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=profiles", "", "", "same-origin")
		if w.Code != http.StatusOK {
			t.Fatalf("overview = %d %s", w.Code, w.Body.String())
		}
		var ov sveltos.Overview
		if err := json.Unmarshal(w.Body.Bytes(), &ov); err != nil {
			t.Fatal(err)
		}
		assertValidCoverageMap(t, ov.Coverage)
		if ov.Partial || ov.Counts.ClusterProfiles != 3 || ov.Counts.Profiles != 1 || len(ov.Profiles.Items) != 4 {
			t.Fatalf("want a complete overview of all four cached profiles, got %+v", ov)
		}
		for _, action := range dyn.Actions() {
			if action.Matches("list", "clusterprofiles") || action.Matches("list", "profiles") {
				t.Fatalf("overview issued a live list for %s", action.GetResource().Resource)
			}
		}
	})

	t.Run("ErrDetailTooLarge maps to list_too_large read error (400), never 500", func(t *testing.T) {
		// Create a ClusterProfile with large required ownerReferences so the
		// minimum envelope exceeds MinByteBudget (4 KiB).
		owners := make([]any, 80)
		for i := range owners {
			owners[i] = map[string]any{
				"apiVersion": "argoproj.io/v1alpha1",
				"kind":       "Application",
				"name":       fmt.Sprintf("very-long-owner-application-name-number-%03d-padding-padding", i),
				"uid":        fmt.Sprintf("00000000-0000-0000-0000-%012d", i),
			}
		}
		cp := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata": map[string]any{
				"name":            "huge-owners",
				"uid":             "huge-owners-uid",
				"ownerReferences": owners,
			},
			"spec": map[string]any{"syncMode": "Continuous"},
		}}
		seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(), cp)

		prevBudget := sveltosProfileDetailByteBudget
		sveltosProfileDetailByteBudget = sveltos.MinByteBudget
		t.Cleanup(func() { sveltosProfileDetailByteBudget = prevBudget })

		srv := New(Config{ListenAddress: "127.0.0.1"})
		t.Cleanup(srv.Stop)

		w := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/huge-owners", "", "", "same-origin")
		var errBody resourceapi.ReadError
		if w.Code != readStatusFor(readreason.ListTooLarge) || json.Unmarshal(w.Body.Bytes(), &errBody) != nil || errBody.ErrorCode != readreason.ListTooLarge {
			t.Fatalf("ErrDetailTooLarge = %d %s, want %d %q", w.Code, w.Body.String(), readStatusFor(readreason.ListTooLarge), readreason.ListTooLarge)
		}
	})
}

func TestSveltosRouteValidation(t *testing.T) {
	seedSyncedCNPGWorkspace(t, SveltosTestAPIResources())
	srv := New(Config{ListenAddress: "127.0.0.1"})
	t.Cleanup(srv.Stop)
	handler := srv.Handler()

	over64 := make([]string, 65)
	for i := range over64 {
		over64[i] = fmt.Sprintf("sveltos/fleet/spoke-%d", i)
	}
	over10 := make([]string, 11)
	for i := range over10 {
		over10[i] = fmt.Sprintf("sveltos/fleet/c%d", i)
	}
	over32 := make([]string, 33)
	for i := range over32 {
		over32[i] = fmt.Sprintf("sveltos/fleet/spoke-%d", i)
	}

	badPaths := []string{
		// Overview
		"/api/sveltos/overview?include=bogus",
		"/api/sveltos/overview?namespaces=INVALID_NS",
		"/api/sveltos/overview?profilesLimit=0",
		"/api/sveltos/overview?registrationsLimit=0",
		// Profile detail
		"/api/sveltos/profiles/unknownkind/_/foo",
		"/api/sveltos/profiles/clusterprofiles/default/foo",
		"/api/sveltos/profiles/profiles/_/foo",
		"/api/sveltos/profiles/profiles/INVALID_NS/foo",
		"/api/sveltos/profiles/clusterprofiles/_/foo?limit=0",
		"/api/sveltos/profiles/clusterprofiles/_/foo?limit=201",
		"/api/sveltos/profiles/clusterprofiles/_/foo?state=not-a-state",
		"/api/sveltos/profiles/clusterprofiles/_/foo?target=bad",
		"/api/sveltos/profiles/clusterprofiles/_/foo?include=bogus",
		"/api/sveltos/profiles/clusterprofiles/_/foo?explain=",
		"/api/sveltos/profiles/clusterprofiles/_/foo?explain=%20",
		"/api/sveltos/profiles/clusterprofiles/_/foo?explain=bad",
		"/api/sveltos/profiles/clusterprofiles/_/foo?explain=sveltos/fleet/spoke-a,",
		"/api/sveltos/profiles/clusterprofiles/_/foo?explain=" + strings.Join(over10, ","),
		// Cluster detail
		"/api/sveltos/clusters/unknown/fleet/spoke-a",
		"/api/sveltos/clusters/sveltos/_/spoke-a",
		"/api/sveltos/clusters/sveltos/INVALID_NS/spoke-a",
		"/api/sveltos/clusters/sveltos/fleet/spoke-a?include=bogus",
		"/api/sveltos/clusters/sveltos/fleet/spoke-a?include=non-targeting&offset=-1",
		"/api/sveltos/clusters/sveltos/fleet/spoke-a?include=non-targeting&limit=0",
		"/api/sveltos/clusters/sveltos/fleet/spoke-a?include=non-targeting&limit=201",
		// Managers
		"/api/sveltos/managers",
		"/api/sveltos/managers?kind=HelmRelease&group=helm.sh&name=podinfo&target=sveltos/fleet/spoke-a",
		"/api/sveltos/managers?kind=HelmRelease&group=helm.sh&namespace=podinfo&name=podinfo",
		"/api/sveltos/managers?kind=HelmRelease&group=helm.sh&namespace=podinfo&name=podinfo&target=" + strings.Join(over32, ","),
		"/api/sveltos/managers?kind=ConfigMap&namespace=default&name=cm&ownerKind=Deployment&ownerName=x&annotatedTarget=sveltos/fleet/spoke-a&target=sveltos/fleet/spoke-a",
		"/api/sveltos/managers?kind=ConfigMap&namespace=default&name=cm&ownerKind=ClusterProfile&ownerName=x&target=sveltos/fleet/spoke-a",
	}

	for _, path := range badPaths {
		t.Run(path, func(t *testing.T) {
			w := serveSveltosGet(handler, path, "", "", "same-origin")
			if w.Code != http.StatusBadRequest {
				t.Fatalf("GET %s = %d %s, want 400", path, w.Code, w.Body.String())
			}
			var body struct {
				Error     string `json:"error"`
				ErrorCode string `json:"error_code"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.ErrorCode != sveltosInvalidRequestCode || body.Error == "" {
				t.Fatalf("GET %s validation error = %s, want error_code=%q", path, w.Body.String(), sveltosInvalidRequestCode)
			}
		})
	}
}

func TestSveltosUnscopedClusterProfileHiddenCAPISecretAndRow(t *testing.T) {
	cp := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "cp-capi", map[string]any{"syncMode": "Continuous"}, map[string]any{
		"matchingClusters": []any{
			map[string]any{"apiVersion": sveltos.CAPIGroup + "/v1beta1", "kind": "Cluster", "namespace": "default", "name": "capi-visible"},
			map[string]any{"apiVersion": sveltos.CAPIGroup + "/v1beta1", "kind": "Cluster", "namespace": "broken", "name": "capi-hidden"},
		},
	})
	cp.SetUID(types.UID("uid-cp-capi"))
	seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(), cp)

	var mu sync.Mutex
	var secretGets []string
	client := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Path, "/secrets/") {
			mu.Lock()
			secretGets = append(secretGets, req.URL.Path)
			mu.Unlock()
		}
		return jsonHTTPResponse(http.StatusNotFound, `{}`), nil
	})
	prevClient := k8s.SetTestClient(client)
	t.Cleanup(func() { k8s.SetTestClient(prevClient) })

	srv := newProxyAuthServer(t)
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"default"}}
	allow(perms, sveltos.ConfigGroup, "clusterprofiles", "", true)
	for group, res := range map[string]string{sveltos.ConfigGroup: "profiles", sveltos.ClusterGroup: "sveltosclusters"} {
		allow(perms, group, res, "", false)
		allow(perms, group, res, "default", true)
		allow(perms, group, res, "broken", false)
	}
	srv.seedUserPerms("scoped-capi-reader", nil, perms)

	w := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=destinations", "scoped-capi-reader", "", "same-origin")
	if w.Code != http.StatusOK {
		t.Fatalf("overview?include=destinations = %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "broken") || strings.Contains(w.Body.String(), "capi-hidden") {
		t.Fatalf("unscoped destinations leaked hidden-namespace CAPI ref: %s", w.Body.String())
	}
	var ov sveltos.Overview
	if err := json.Unmarshal(w.Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	if ov.Registrations.Items == nil || ov.Registrations.Total != 1 || ov.Counts.Registrations != 1 || len(ov.Registrations.Items) != 1 || ov.Registrations.Items[0].Ref.Name != "capi-visible" {
		t.Fatalf("registrations = %+v (page=%+v counts=%+v), want only capi-visible", ov.Registrations.Items, ov.Registrations.Items, ov.Counts)
	}
	mu.Lock()
	for _, path := range secretGets {
		if strings.Contains(path, "/namespaces/broken/") {
			t.Fatalf("Secret GET triggered for hidden-namespace CAPI ref: %s", path)
		}
	}
	mu.Unlock()
}

func TestSveltosPinValidation(t *testing.T) {
	seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(),
		cnpgObj(sveltos.ConfigGroup+"/v1beta1", "Profile", "apps", "prof-apps", map[string]any{"syncMode": "Continuous"}, nil),
		cnpgObj(sveltos.ConfigGroup+"/v1beta1", "Profile", "other", "prof-other", map[string]any{"syncMode": "Continuous"}, nil),
		cnpgObj(sveltos.ClusterGroup+"/v1beta1", "SveltosCluster", "other", "spoke-other", nil, nil),
	)
	pinNamespaceScope(t) // pins to "apps"

	srv := newProxyAuthServer(t)

	// Caller has `list`/`get profiles` in `other`, but NO pod/deployment visibility there.
	profOnlyPerms := &auth.UserPermissions{AllowedNamespaces: []string{}}
	allow(profOnlyPerms, sveltos.ConfigGroup, "clusterprofiles", "", false)
	allow(profOnlyPerms, sveltos.ConfigGroup, "profiles", "", false)
	allow(profOnlyPerms, sveltos.ConfigGroup, "profiles", "other", true)
	profOnlyPerms.SetCanI("get", sveltos.ConfigGroup, "profiles", "other", true)
	allow(profOnlyPerms, sveltos.ClusterGroup, "sveltosclusters", "", false)
	allow(profOnlyPerms, sveltos.ClusterGroup, "sveltosclusters", "other", false)
	srv.seedUserPerms("prof-outside-pin", nil, profOnlyPerms)

	var errBody resourceapi.ReadError
	for _, path := range []string{
		"/api/sveltos/overview?include=profiles&namespaces=other",
		"/api/sveltos/overview?include=destinations&namespaces=other",
		"/api/sveltos/managers?kind=HelmRelease&group=helm.sh&namespace=other&name=app&target=sveltos/other/spoke-other",
		"/api/sveltos/profiles/profiles/other/prof-other",
	} {
		w := serveSveltosGet(srv.Handler(), path, "prof-outside-pin", "", "same-origin")
		if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &errBody) != nil || errBody.ErrorCode != readreason.OutsideNamespacePin {
			t.Fatalf("GET %s = %d %s, want 409 outside_namespace_pin", path, w.Code, w.Body.String())
		}
	}

	// Genuinely hidden namespace: caller has neither workload visibility nor per-kind grants in `other`.
	hiddenPerms := &auth.UserPermissions{AllowedNamespaces: []string{"apps"}}
	allow(hiddenPerms, sveltos.ConfigGroup, "clusterprofiles", "", false)
	allow(hiddenPerms, sveltos.ConfigGroup, "profiles", "", false)
	allow(hiddenPerms, sveltos.ConfigGroup, "profiles", "other", false)
	hiddenPerms.SetCanI("get", sveltos.ConfigGroup, "profiles", "other", false)
	allow(hiddenPerms, sveltos.ClusterGroup, "sveltosclusters", "", false)
	allow(hiddenPerms, sveltos.ClusterGroup, "sveltosclusters", "other", false)
	srv.seedUserPerms("hidden-other", nil, hiddenPerms)

	for _, path := range []string{
		"/api/sveltos/overview?include=profiles&namespaces=apps,other",
		"/api/sveltos/overview?include=profiles&namespaces=other",
		"/api/sveltos/managers?kind=HelmRelease&group=helm.sh&namespace=other&name=app&target=sveltos/other/spoke-other",
	} {
		w := serveSveltosGet(srv.Handler(), path, "hidden-other", "", "same-origin")
		if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &errBody) != nil || errBody.ErrorCode != readreason.OutsideNamespacePin {
			t.Fatalf("GET %s = %d %s, want 409 outside_namespace_pin", path, w.Code, w.Body.String())
		}
	}

	path := "/api/sveltos/managers?kind=HelmRelease&group=helm.sh&namespace=apps&name=app&target=sveltos/other/spoke-other,sveltos/apps/spoke-apps"
	wMixed := serveSveltosGet(srv.Handler(), path, "hidden-other", "", "same-origin")
	if wMixed.Code != http.StatusOK {
		t.Fatalf("managers with one target inside the pin = %d %s, want 200", wMixed.Code, wMixed.Body.String())
	}

	wHiddenDetail := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/profiles/other/prof-other", "hidden-other", "", "same-origin")
	if wHiddenDetail.Code != http.StatusConflict || json.Unmarshal(wHiddenDetail.Body.Bytes(), &errBody) != nil || errBody.ErrorCode != readreason.OutsideNamespacePin {
		t.Fatalf("hidden detail = %d %s, want 409 outside_namespace_pin", wHiddenDetail.Code, wHiddenDetail.Body.String())
	}
}

func TestSveltosListAuthFallback(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "apps"}},
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "other"}},
	))
	seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(),
		cnpgObj(sveltos.ConfigGroup+"/v1beta1", "Profile", "apps", "prof-apps", map[string]any{"syncMode": "Continuous"}, nil),
		cnpgObj(sveltos.ConfigGroup+"/v1beta1", "Profile", "other", "prof-other", map[string]any{"syncMode": "Continuous"}, nil),
	)

	t.Run("cluster-wide SAR error falls back to per-namespace checks and preserves unanswered scope", func(t *testing.T) {
		client := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Path, "subjectaccessreviews") {
				bodyBytes, _ := io.ReadAll(req.Body)
				var sar struct {
					Spec struct {
						ResourceAttributes struct {
							Namespace string `json:"namespace"`
							Resource  string `json:"resource"`
							Verb      string `json:"verb"`
						} `json:"resourceAttributes"`
					} `json:"spec"`
				}
				_ = json.Unmarshal(bodyBytes, &sar)
				ra := sar.Spec.ResourceAttributes
				if ra.Resource == "profiles" && ra.Namespace == "" {
					return jsonHTTPResponse(http.StatusInternalServerError, `{"kind":"Status","apiVersion":"v1","status":"Failure","message":"cluster SAR error","code":500}`), nil
				}
				if ra.Resource == "profiles" && ra.Namespace == "apps" {
					return jsonHTTPResponse(http.StatusCreated, `{"apiVersion":"authorization.k8s.io/v1","kind":"SubjectAccessReview","status":{"allowed":true}}`), nil
				}
				return jsonHTTPResponse(http.StatusCreated, `{"apiVersion":"authorization.k8s.io/v1","kind":"SubjectAccessReview","status":{"allowed":false}}`), nil
			}
			return jsonHTTPResponse(http.StatusOK, `{"apiVersion":"v1","kind":"List","items":[]}`), nil
		})
		prevClient := k8s.SetTestClient(client)
		t.Cleanup(func() { k8s.SetTestClient(prevClient) })

		srv := newProxyAuthServer(t)
		srv.seedUserPerms("fallback-user", nil, &auth.UserPermissions{AllowedNamespaces: []string{"apps"}})

		w := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=profiles", "fallback-user", "", "same-origin")
		if w.Code != http.StatusOK {
			t.Fatalf("overview = %d %s", w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "other") {
			t.Fatalf("unscoped fallback response leaked hidden namespace 'other': %s", w.Body.String())
		}
		var ov sveltos.Overview
		if err := json.Unmarshal(w.Body.Bytes(), &ov); err != nil {
			t.Fatal(err)
		}
		assertValidCoverageMap(t, ov.Coverage)
		if len(ov.Profiles.Items) != 1 || ov.Profiles.Items[0].Namespace != "apps" || ov.Profiles.Items[0].Name != "prof-apps" {
			t.Fatalf("expected prof-apps recovered, got %+v", ov.Profiles.Items)
		}
		pCov := ov.Coverage["profiles"]
		if pCov == nil || pCov.Status != resourceapi.CoveragePartial || len(pCov.Gaps) != 1 || pCov.Gaps[0].Code != readreason.UserPermissionCheckFailed {
			t.Fatalf("profiles coverage = %+v, want partial with user_permission_check_failed", pCov)
		}

		// Explicit ?namespaces=apps recovers cleanly with complete coverage.
		wApps := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=profiles&namespaces=apps", "fallback-user", "", "same-origin")
		if wApps.Code != http.StatusOK {
			t.Fatalf("explicit apps overview = %d %s", wApps.Code, wApps.Body.String())
		}
		var ovApps sveltos.Overview
		if err := json.Unmarshal(wApps.Body.Bytes(), &ovApps); err != nil {
			t.Fatal(err)
		}
		assertValidCoverageMap(t, ovApps.Coverage)
		if len(ovApps.Profiles.Items) != 1 || ovApps.Coverage["profiles"].Status != resourceapi.CoverageComplete {
			t.Fatalf("explicit apps recovery = profiles:%+v cov:%+v", ovApps.Profiles.Items, ovApps.Coverage["profiles"])
		}
	})
}

func TestSveltosFormerTargetCoverageAndOver64Namespaces(t *testing.T) {
	makeFormerCP := func() *unstructured.Unstructured {
		cp := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "cp-former", map[string]any{"syncMode": "Continuous"}, map[string]any{
			"matchingClusters": []any{},
		})
		cp.SetUID(types.UID("uid-cp-former"))
		return cp
	}
	makeCleanupSummary := func(ns, name string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1",
			"kind":       "ClusterSummary",
			"metadata": map[string]any{
				"name":      "cp-former-sveltos-" + name,
				"namespace": ns,
				"ownerReferences": []any{map[string]any{
					"apiVersion": sveltos.ConfigGroup + "/v1beta1",
					"kind":       "ClusterProfile",
					"name":       "cp-former",
					"uid":        "uid-cp-former",
				}},
			},
			"spec": map[string]any{
				"clusterNamespace": ns,
				"clusterName":      name,
				"clusterType":      "Sveltos",
			},
			"status": map[string]any{
				"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Removing"}},
			},
		}}
	}

	t.Run("cached, denied, pinned-out, and explicit-namespace-scoped summary namespaces", func(t *testing.T) {
		useTestResourceCache(t, fake.NewClientset(
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "apps"}},
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "other"}},
		))
		seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(),
			makeFormerCP(),
			makeCleanupSummary("other", "spoke"),
			makeCleanupSummary("other", "spoke-2"),
			makeCleanupSummary("other", "spoke-3"),
		)

		// 1. Denied summary namespace (`other` hidden from caller).
		srvAuth := newProxyAuthServer(t)
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"apps"}}
		allow(perms, sveltos.ConfigGroup, "clusterprofiles", "", true)
		perms.SetCanI("get", sveltos.ConfigGroup, "clusterprofiles", "", true)
		allow(perms, sveltos.ConfigGroup, "profiles", "", false)
		allow(perms, sveltos.ConfigGroup, "profiles", "apps", true)
		allow(perms, sveltos.ConfigGroup, "profiles", "other", false)
		srvAuth.seedUserPerms("apps-only", nil, perms)

		wDetDenied := serveSveltosGet(srvAuth.Handler(), "/api/sveltos/profiles/clusterprofiles/_/cp-former?target=sveltos/other/spoke", "apps-only", "", "same-origin")
		if wDetDenied.Code != http.StatusOK {
			t.Fatalf("denied former detail = %d %s", wDetDenied.Code, wDetDenied.Body.String())
		}
		var detDenied sveltos.ProfileDetail
		if err := json.Unmarshal(wDetDenied.Body.Bytes(), &detDenied); err != nil {
			t.Fatal(err)
		}
		if detDenied.SelectedTarget == nil || detDenied.SelectedTarget.Membership != sveltos.MembershipUnverified {
			t.Fatalf("hidden-namespace target detail: selected=%+v, want unverified", detDenied.SelectedTarget)
		}

		wOvDenied := serveSveltosPost(srvAuth.Handler(), "/api/sveltos/overview", `{"include":["profiles"],"targets":["sveltos/other/spoke"]}`, "apps-only", "", "same-origin")
		var ovDenied sveltos.Overview
		if wOvDenied.Code != http.StatusOK || json.Unmarshal(wOvDenied.Body.Bytes(), &ovDenied) != nil {
			t.Fatalf("hidden-namespace target overview = %d %s", wOvDenied.Code, wOvDenied.Body.String())
		}
		if len(ovDenied.Profiles.Items) != 0 {
			t.Fatalf("hidden-namespace target overview: profiles=%+v, want empty", ovDenied.Profiles.Items)
		}

		// 2. Explicit namespaces=["apps"] + targets=["sveltos/other/spoke"] (other is outside requested scope).
		srvLocal := New(Config{ListenAddress: "127.0.0.1"})
		t.Cleanup(srvLocal.Stop)
		wOvScoped := serveSveltosPost(srvLocal.Handler(), "/api/sveltos/overview", `{"include":["profiles"],"namespaces":["apps"],"targets":["sveltos/other/spoke"]}`, "", "", "same-origin")
		var ovScoped sveltos.Overview
		if wOvScoped.Code != http.StatusOK || json.Unmarshal(wOvScoped.Body.Bytes(), &ovScoped) != nil {
			t.Fatalf("scoped former overview = %d %s", wOvScoped.Code, wOvScoped.Body.String())
		}
		if len(ovScoped.Profiles.Items) != 0 {
			t.Fatalf("scoped overview namespaces=apps targets=sveltos/other/spoke: profiles=%+v, want empty", ovScoped.Profiles.Items)
		}

		// All cached summaries contribute to cleanup, even when the selected target is a former match.
		wDetCached := serveSveltosGet(srvLocal.Handler(), "/api/sveltos/profiles/clusterprofiles/_/cp-former?target=sveltos/other/spoke", "", "", "same-origin")
		var detCached sveltos.ProfileDetail
		if wDetCached.Code != http.StatusOK || json.Unmarshal(wDetCached.Body.Bytes(), &detCached) != nil {
			t.Fatalf("cached former detail = %d %s", wDetCached.Code, wDetCached.Body.String())
		}
		if detCached.Partial || detCached.SelectedTarget == nil || detCached.SelectedTarget.Membership != sveltos.MembershipCleanup || detCached.Cleanup.Total != 3 ||
			!slices.ContainsFunc(detCached.Cleanup.Items, func(record sveltos.TargetSummary) bool { return record.Ref.Name == "spoke" }) {
			t.Fatalf("cached former detail = %+v, want complete coverage and all three cleanup rows", detCached)
		}

		wOvCached := serveSveltosPost(srvLocal.Handler(), "/api/sveltos/overview", `{"include":["profiles"],"targets":["sveltos/other/spoke"]}`, "", "", "same-origin")
		var ovCached sveltos.Overview
		if wOvCached.Code != http.StatusOK || json.Unmarshal(wOvCached.Body.Bytes(), &ovCached) != nil {
			t.Fatalf("cached former overview = %d %s", wOvCached.Code, wOvCached.Body.String())
		}
		if ovCached.Partial || len(ovCached.Profiles.Items) != 1 || ovCached.Profiles.Items[0].Name != "cp-former" ||
			ovCached.Profiles.Items[0].Partial || ovCached.Profiles.Items[0].Delivery.Counts.Cleanup != 1 {
			t.Fatalf("cached former overview: partial=%v profiles=%+v, want complete coverage and the selected cleanup row", ovCached.Partial, ovCached.Profiles.Items)
		}

		// 4. Outside-pin summary namespace (pinned to apps, former target in other).
		pinNamespaceScope(t)

		wDetPin := serveSveltosGet(srvLocal.Handler(), "/api/sveltos/profiles/clusterprofiles/_/cp-former?target=sveltos/other/spoke", "", "", "same-origin")
		var detPin sveltos.ProfileDetail
		if wDetPin.Code != http.StatusOK || json.Unmarshal(wDetPin.Body.Bytes(), &detPin) != nil {
			t.Fatalf("pinned-out former detail = %d %s", wDetPin.Code, wDetPin.Body.String())
		}
		if detPin.SelectedTarget == nil || detPin.SelectedTarget.Membership != sveltos.MembershipUnverified {
			t.Fatalf("pinned-out former detail: selected=%+v, want unverified", detPin.SelectedTarget)
		}

		wOvPin := serveSveltosPost(srvLocal.Handler(), "/api/sveltos/overview", `{"include":["profiles"],"targets":["sveltos/other/spoke"]}`, "", "", "same-origin")
		var ovPin sveltos.Overview
		if wOvPin.Code != http.StatusOK || json.Unmarshal(wOvPin.Body.Bytes(), &ovPin) != nil {
			t.Fatalf("pinned-out former overview = %d %s", wOvPin.Code, wOvPin.Body.String())
		}
		if len(ovPin.Profiles.Items) != 0 {
			t.Fatalf("pinned-out former overview: profiles=%+v, want empty", ovPin.Profiles.Items)
		}
	})

	t.Run("more than 64 readable summary namespaces preserves uncapped in-process membership", func(t *testing.T) {
		const readableCount = 70
		allNS := make([]runtime.Object, 0, readableCount+1)
		allowedNS := make([]string, 0, readableCount)
		for i := range readableCount {
			name := fmt.Sprintf("ns-%02d", i)
			allowedNS = append(allowedNS, name)
			allNS = append(allNS, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}})
		}
		allNS = append(allNS, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "ns-70"}})
		useTestResourceCache(t, fake.NewClientset(allNS...))
		seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(),
			makeFormerCP(),
			makeCleanupSummary("ns-70", "former"),
		)

		srv := newProxyAuthServer(t)
		perms := &auth.UserPermissions{AllowedNamespaces: allowedNS}
		allow(perms, sveltos.ConfigGroup, "clusterprofiles", "", true)
		perms.SetCanI("get", sveltos.ConfigGroup, "clusterprofiles", "", true)
		allow(perms, sveltos.ConfigGroup, "profiles", "", true)
		srv.seedUserPerms("many-ns-user", nil, perms)

		// Target in ns-68 (readable, past wire cap 64): wire coverage caps Names to nil,
		// but uncapped ScopeRead still confirms absence (membership=notTargeted, overview omits).
		wDetRead := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/cp-former?target=sveltos/ns-68/ghost", "many-ns-user", "", "same-origin")
		var detRead sveltos.ProfileDetail
		if wDetRead.Code != http.StatusOK || json.Unmarshal(wDetRead.Body.Bytes(), &detRead) != nil {
			t.Fatalf("ns-68 detail = %d %s", wDetRead.Code, wDetRead.Body.String())
		}
		sumCov := detRead.Coverage["clustersummaries"]
		if sumCov == nil || sumCov.Read == nil || sumCov.Read.Namespaces == nil || sumCov.Read.Namespaces.Count != readableCount || sumCov.Read.Namespaces.Names != nil {
			t.Fatalf("expected wire-capped clustersummaries read (count=%d, names=nil), got %+v", readableCount, sumCov)
		}
		if detRead.SelectedTarget == nil || detRead.SelectedTarget.Membership != sveltos.MembershipNotTargeted {
			t.Fatalf("ns-68 is readable in-process despite >64 wire cap; want notTargeted, got %+v", detRead.SelectedTarget)
		}

		wOvRead := serveSveltosPost(srv.Handler(), "/api/sveltos/overview", `{"include":["profiles"],"targets":["sveltos/ns-68/ghost"]}`, "many-ns-user", "", "same-origin")
		var ovRead sveltos.Overview
		if wOvRead.Code != http.StatusOK || json.Unmarshal(wOvRead.Body.Bytes(), &ovRead) != nil {
			t.Fatalf("ns-68 overview = %d %s", wOvRead.Code, wOvRead.Body.String())
		}
		if len(ovRead.Profiles.Items) != 0 {
			t.Fatalf("ns-68 is covered in-process; unmatched cp-former should be omitted, got %+v", ovRead.Profiles.Items)
		}

		// Target in ns-70 (hidden from caller): indistinguishable from an unknown target.
		wDetDenied := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/cp-former?target=sveltos/ns-70/former", "many-ns-user", "", "same-origin")
		var detDenied sveltos.ProfileDetail
		if wDetDenied.Code != http.StatusOK || json.Unmarshal(wDetDenied.Body.Bytes(), &detDenied) != nil {
			t.Fatalf("ns-70 detail = %d %s", wDetDenied.Code, wDetDenied.Body.String())
		}
		if detDenied.SelectedTarget == nil || detDenied.SelectedTarget.Membership != sveltos.MembershipUnverified {
			t.Fatalf("ns-70 hidden detail: selected=%+v, want unverified", detDenied.SelectedTarget)
		}

		wOvDenied := serveSveltosPost(srv.Handler(), "/api/sveltos/overview", `{"include":["profiles"],"targets":["sveltos/ns-70/former"]}`, "many-ns-user", "", "same-origin")
		var ovDenied sveltos.Overview
		if wOvDenied.Code != http.StatusOK || json.Unmarshal(wOvDenied.Body.Bytes(), &ovDenied) != nil {
			t.Fatalf("ns-70 overview = %d %s", wOvDenied.Code, wOvDenied.Body.String())
		}
		if len(ovDenied.Profiles.Items) != 0 {
			t.Fatalf("ns-70 hidden overview: profiles=%+v, want empty", ovDenied.Profiles.Items)
		}
	})
}

func TestSveltosContextSwitchDuringDetailBuildBeatsDetailTooLarge(t *testing.T) {
	seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(),
		cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "cp-1", map[string]any{"syncMode": "Continuous"}, nil),
	)
	dc := k8s.GetDynamicResourceCache()

	prevBuild := buildSveltosProfileDetail
	buildSveltosProfileDetail = func(in sveltos.ProfileDetailInput) (sveltos.ProfileDetail, error) {
		dc.Stop()
		return sveltos.ProfileDetail{}, sveltos.ErrDetailTooLarge
	}
	t.Cleanup(func() { buildSveltosProfileDetail = prevBuild })

	srv := New(Config{ListenAddress: "127.0.0.1"})
	t.Cleanup(srv.Stop)

	w := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/cp-1", "", "", "same-origin")
	var errBody resourceapi.ReadError
	if w.Code != http.StatusConflict || json.Unmarshal(w.Body.Bytes(), &errBody) != nil || errBody.ErrorCode != readreason.ConnectionChanged {
		t.Fatalf("context switch during BuildProfileDetail = %d %s, want 409 connection_changed", w.Code, w.Body.String())
	}
}

func TestSveltosRelayedKubernetesTokenUsesReviewedGroups(t *testing.T) {
	t.Setenv("RADAR_CLOUD_MODE", "true")
	pkgauth.SetCredentialMode(pkgauth.CredentialsUserToken)
	t.Cleanup(func() { pkgauth.SetCredentialMode(pkgauth.CredentialsImpersonate) })

	useTestResourceCache(t, fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "apps"}},
	))
	seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(),
		cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "cp-token", map[string]any{"syncMode": "Continuous"}, nil),
		cnpgObj(sveltos.ConfigGroup+"/v1beta1", "Profile", "apps", "prof-token", map[string]any{"syncMode": "Continuous"}, nil),
	)

	var mu sync.Mutex
	var seenSARUsers []string
	var seenSARGroups [][]string
	client := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Path, "subjectaccessreviews") {
			bodyBytes, _ := io.ReadAll(req.Body)
			var sar struct {
				Spec struct {
					User               string   `json:"user"`
					Groups             []string `json:"groups"`
					ResourceAttributes struct {
						Namespace string `json:"namespace"`
						Group     string `json:"group"`
						Resource  string `json:"resource"`
						Verb      string `json:"verb"`
					} `json:"resourceAttributes"`
				} `json:"spec"`
			}
			_ = json.Unmarshal(bodyBytes, &sar)
			mu.Lock()
			seenSARUsers = append(seenSARUsers, sar.Spec.User)
			seenSARGroups = append(seenSARGroups, slices.Clone(sar.Spec.Groups))
			mu.Unlock()

			// Grant access ONLY to token-reviewed group "team-apps", never to "forged-admins".
			allowed := slices.Contains(sar.Spec.Groups, "team-apps") && !slices.Contains(sar.Spec.Groups, "forged-admins")
			return jsonHTTPResponse(http.StatusCreated, fmt.Sprintf(`{"apiVersion":"authorization.k8s.io/v1","kind":"SubjectAccessReview","status":{"allowed":%t}}`, allowed)), nil
		}
		if req.URL.Path == "/api/v1/namespaces" {
			return jsonHTTPResponse(http.StatusOK, `{"apiVersion":"v1","kind":"NamespaceList","items":[{"metadata":{"name":"apps"}}]}`), nil
		}
		return jsonHTTPResponse(http.StatusOK, `{"apiVersion":"v1","kind":"List","items":[]}`), nil
	})
	prevClient := k8s.SetTestClient(client)
	t.Cleanup(func() { k8s.SetTestClient(prevClient) })

	srv := New(Config{
		DevMode: true,
		AuthConfig: auth.Config{
			Mode:         "proxy",
			Secret:       "test-secret",
			UserHeader:   "X-Forwarded-User",
			GroupsHeader: "X-Forwarded-Groups",
			TokenReviewer: func(_ context.Context, token string) (*auth.User, error) {
				switch token {
				case "token-team-apps":
					return &auth.User{Username: "oidc:alice@example.com", Groups: []string{"team-apps", "system:authenticated"}}, nil
				case "token-unprivileged":
					return &auth.User{Username: "oidc:bob@example.com", Groups: []string{"unprivileged", "system:authenticated"}}, nil
				default:
					return nil, apierrors.NewUnauthorized("invalid token")
				}
			},
		},
	})
	t.Cleanup(srv.Stop)
	handler := cloud.AuthenticatedTunnelHandler(srv.Handler())

	// 1. Token-reviewed group "team-apps" differs from forwarded "forged-admins" and governs SARs.
	reqAllow := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/sveltos/overview?include=profiles", nil)
	reqAllow.Header.Set("X-Forwarded-User", "oidc:alice@example.com")
	reqAllow.Header.Set("X-Forwarded-Groups", "forged-admins,radar:member")
	reqAllow.Header.Set(pkgauth.UserTokenHeader, "token-team-apps")
	wAllow := httptest.NewRecorder()
	handler.ServeHTTP(wAllow, reqAllow)
	if wAllow.Code != http.StatusOK {
		t.Fatalf("relayed token allow overview = %d %s", wAllow.Code, wAllow.Body.String())
	}
	var ovAllow sveltos.Overview
	if err := json.Unmarshal(wAllow.Body.Bytes(), &ovAllow); err != nil {
		t.Fatal(err)
	}
	if len(ovAllow.Profiles.Items) != 2 {
		t.Fatalf("relayed token allow profiles = %+v, want 2", ovAllow.Profiles.Items)
	}
	mu.Lock()
	if len(seenSARGroups) == 0 {
		mu.Unlock()
		t.Fatal("expected SubjectAccessReview calls for relayed token")
	}
	for i, groups := range seenSARGroups {
		if seenSARUsers[i] != "oidc:alice@example.com" || !slices.Equal(groups, []string{"team-apps", "system:authenticated"}) {
			mu.Unlock()
			t.Fatalf("SAR[%d] used user=%q groups=%v, want reviewed groups only", i, seenSARUsers[i], groups)
		}
	}
	seenSARUsers = nil
	seenSARGroups = nil
	mu.Unlock()

	// 2. Forwarded group "team-apps" cannot elevate a token whose reviewed groups are "unprivileged".
	reqDeny := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/sveltos/overview?include=profiles", nil)
	reqDeny.Header.Set("X-Forwarded-User", "oidc:bob@example.com")
	reqDeny.Header.Set("X-Forwarded-Groups", "team-apps,radar:member")
	reqDeny.Header.Set(pkgauth.UserTokenHeader, "token-unprivileged")
	wDeny := httptest.NewRecorder()
	handler.ServeHTTP(wDeny, reqDeny)
	if wDeny.Code != http.StatusOK {
		t.Fatalf("relayed token deny overview = %d %s", wDeny.Code, wDeny.Body.String())
	}
	var ovDeny sveltos.Overview
	if err := json.Unmarshal(wDeny.Body.Bytes(), &ovDeny); err != nil {
		t.Fatal(err)
	}
	if len(ovDeny.Profiles.Items) != 0 || ovDeny.Coverage["clusterprofiles"].Gaps[0].Code != readreason.UserForbidden {
		t.Fatalf("forwarded group elevated relayed token: profiles=%+v cov=%+v", ovDeny.Profiles.Items, ovDeny.Coverage)
	}
	mu.Lock()
	for i, groups := range seenSARGroups {
		if slices.Contains(groups, "team-apps") {
			mu.Unlock()
			t.Fatalf("SAR[%d] leaked forwarded group into SAR: %v", i, groups)
		}
	}
	mu.Unlock()
}

func TestSveltosOverviewRegistrationsAndClusterDetail(t *testing.T) {
	t.Run("overview include=registrations and cluster detail on live EKS fixture", func(t *testing.T) {
		useTestResourceCache(t, fake.NewClientset(
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}},
		))
		objs := LoadSveltosTestEKSFixture(t)
		capiCluster := cnpgObj(sveltos.CAPIGroup+"/v1beta1", "Cluster", "fleet", "capi-spoke", nil, nil)
		capiCluster.SetLabels(map[string]string{"env": "staging"})
		capiProfile := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "capi-baseline", map[string]any{"syncMode": "Continuous"}, map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": sveltos.CAPIGroup + "/v1beta1", "kind": "Cluster", "namespace": "fleet", "name": "capi-spoke"},
				map[string]any{"apiVersion": sveltos.CAPIGroup + "/v1beta1", "kind": "Cluster", "namespace": "fleet", "name": "capi-no-obj"},
			},
		})
		capiProfile.SetUID(types.UID("uid-capi-baseline"))
		objs = append(objs, capiCluster, capiProfile)
		seedSyncedCNPGWorkspace(t, SveltosTestAPIResourcesWithCAPI(), objs...)

		srv := New(Config{ListenAddress: "127.0.0.1"})
		t.Cleanup(srv.Stop)
		handler := srv.Handler()

		// Overview with include=profiles,registrations populates rollups and reports all 4 kinds in coverage.
		w := serveSveltosGet(handler, "/api/sveltos/overview?include=profiles,registrations", "", "", "same-origin")
		if w.Code != http.StatusOK {
			t.Fatalf("overview?include=profiles,registrations = %d %s", w.Code, w.Body.String())
		}
		var ov sveltos.Overview
		if err := json.Unmarshal(w.Body.Bytes(), &ov); err != nil {
			t.Fatal(err)
		}
		assertValidCoverageMap(t, ov.Coverage)
		for _, k := range []string{"clusterprofiles", "profiles", "clustersummaries", "sveltosclusters"} {
			if ov.Coverage[k] == nil || ov.Coverage[k].Status != resourceapi.CoverageComplete {
				t.Fatalf("coverage[%q] = %+v, want complete", k, ov.Coverage[k])
			}
		}
		if len(ov.Registrations.Items) != 4 || ov.Registrations.Items == nil || ov.Registrations.Total != 4 {
			t.Fatalf("registrations = %d (page %+v), want 4", len(ov.Registrations.Items), ov.Registrations.Items)
		}
		if ov.Registrations.Items[0].Ref.Name != "spoke-a" || ov.Registrations.Items[0].Delivery == nil || ov.Registrations.Items[0].Delivery.Bucket != sveltos.DeliveryBucketFailed || ov.Registrations.Items[0].Delivery.Counts.Failed != 3 {
			t.Fatalf("spoke-a registration = %+v", ov.Registrations.Items[0])
		}
		if ov.Registrations.Items[1].Ref.Name != "spoke-b" || ov.Registrations.Items[1].Delivery == nil || ov.Registrations.Items[1].Delivery.Bucket != sveltos.DeliveryBucketFailed || ov.Registrations.Items[1].Delivery.Counts.Failed != 1 {
			t.Fatalf("spoke-b registration = %+v", ov.Registrations.Items[1])
		}

		wCombined := serveSveltosGet(handler, "/api/sveltos/overview?include=registrations,destinations", "", "", "same-origin")
		var combined sveltos.Overview
		if wCombined.Code != http.StatusOK || json.Unmarshal(wCombined.Body.Bytes(), &combined) != nil {
			t.Fatalf("overview?include=registrations,destinations = %d %s", wCombined.Code, wCombined.Body.String())
		}
		if len(combined.Registrations.Items) != len(ov.Registrations.Items) {
			t.Fatalf("combined registration rows = %d, want %d", len(combined.Registrations.Items), len(ov.Registrations.Items))
		}
		for i, row := range combined.Registrations.Items {
			want := ov.Registrations.Items[i]
			if row.Ref != want.Ref || !reflect.DeepEqual(row.Delivery, want.Delivery) || row.Destination == nil {
				t.Fatalf("combined registration = %+v, want destination and rollup for %+v", row, want)
			}
		}

		// Cluster detail: case-insensitive type=Sveltos returns registration + worst-first profiles.
		wA := serveSveltosGet(handler, "/api/sveltos/clusters/Sveltos/fleet/spoke-a", "", "", "same-origin")
		if wA.Code != http.StatusOK {
			t.Fatalf("cluster detail spoke-a = %d %s", wA.Code, wA.Body.String())
		}
		var detailA sveltos.ClusterDetail
		if err := json.Unmarshal(wA.Body.Bytes(), &detailA); err != nil {
			t.Fatal(err)
		}
		assertValidCoverageMap(t, detailA.Coverage)
		if !detailA.Registration.Registered || detailA.Registration.Ref.Name != "spoke-a" || detailA.Registration.ConnectionStatus != "Healthy" {
			t.Fatalf("spoke-a registration = %+v", detailA.Registration)
		}
		if len(detailA.Profiles.Items) < 3 || detailA.Profiles.Items[0].Profile.Name != "canary-config" || detailA.Profiles.Items[0].Delivery.State != sveltos.StateFailed {
			t.Fatalf("spoke-a profiles = %+v", detailA.Profiles.Items[:min(3, len(detailA.Profiles.Items))])
		}

		// Cluster detail: CAPI with readable Cluster object preserves labels while keeping connection unknown.
		wCapi := serveSveltosGet(handler, "/api/sveltos/clusters/CAPI/fleet/capi-spoke", "", "", "same-origin")
		if wCapi.Code != http.StatusOK {
			t.Fatalf("cluster detail capi-spoke = %d %s", wCapi.Code, wCapi.Body.String())
		}
		var detailCapi sveltos.ClusterDetail
		if err := json.Unmarshal(wCapi.Body.Bytes(), &detailCapi); err != nil {
			t.Fatal(err)
		}
		if detailCapi.Registration.Registered || detailCapi.Registration.Ready != nil || detailCapi.Registration.Labels["env"] != "staging" {
			t.Fatalf("capi-spoke registration = %+v", detailCapi.Registration)
		}
		if len(detailCapi.Profiles.Items) != 1 || detailCapi.Profiles.Items[0].Profile.Name != "capi-baseline" {
			t.Fatalf("capi-spoke profiles = %+v", detailCapi.Profiles.Items)
		}

		// Cluster detail: CAPI without an underlying Cluster object still succeeds via profile targets
		// and reports registrationState="notRegistered".
		wCapiNoObj := serveSveltosGet(handler, "/api/sveltos/clusters/capi/fleet/capi-no-obj", "", "", "same-origin")
		if wCapiNoObj.Code != http.StatusOK {
			t.Fatalf("cluster detail capi-no-obj = %d %s", wCapiNoObj.Code, wCapiNoObj.Body.String())
		}
		var detailCapiNoObj sveltos.ClusterDetail
		if err := json.Unmarshal(wCapiNoObj.Body.Bytes(), &detailCapiNoObj); err != nil {
			t.Fatal(err)
		}
		if detailCapiNoObj.Registration.RegistrationState != sveltos.RegistrationNotRegistered {
			t.Fatalf("capi-no-obj registrationState = %q, want %q", detailCapiNoObj.Registration.RegistrationState, sveltos.RegistrationNotRegistered)
		}
		if len(detailCapiNoObj.Profiles.Items) != 1 || detailCapiNoObj.Profiles.Items[0].Profile.Name != "capi-baseline" {
			t.Fatalf("capi-no-obj profiles = %+v", detailCapiNoObj.Profiles.Items)
		}

		// Cluster detail: missing CAPI Cluster with no targeting profile returns 404.
		wCapi404 := serveSveltosGet(handler, "/api/sveltos/clusters/capi/fleet/capi-missing", "", "", "same-origin")
		if wCapi404.Code != http.StatusNotFound || !strings.Contains(wCapi404.Body.String(), string(readreason.ObjectNotFound)) {
			t.Fatalf("missing CAPI Cluster = %d %s, want 404 object_not_found", wCapi404.Code, wCapi404.Body.String())
		}

		// Missing SveltosCluster with no targeting profile returns 404 object_not_found.
		w404 := serveSveltosGet(handler, "/api/sveltos/clusters/sveltos/fleet/missing", "", "", "same-origin")
		if w404.Code != http.StatusNotFound || !strings.Contains(w404.Body.String(), string(readreason.ObjectNotFound)) {
			t.Fatalf("missing SveltosCluster = %d %s, want 404 object_not_found", w404.Code, w404.Body.String())
		}

		// Missing namespace for unrestricted caller returns 404 namespace_not_found.
		wNS404 := serveSveltosGet(handler, "/api/sveltos/clusters/sveltos/no-such-ns/spoke-a", "", "", "same-origin")
		if wNS404.Code != http.StatusNotFound || !strings.Contains(wNS404.Body.String(), string(readreason.NamespaceNotFound)) {
			t.Fatalf("missing namespace = %d %s, want 404 namespace_not_found", wNS404.Code, wNS404.Body.String())
		}
	})

	t.Run("cluster detail enforces target-namespace visibility, pin, secondary coverage, and partial discovery", func(t *testing.T) {
		useTestResourceCache(t, fake.NewClientset(
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "apps"}},
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "other"}},
		))
		scApps := cnpgObj(sveltos.ClusterGroup+"/v1beta1", "SveltosCluster", "apps", "spoke-apps", nil, map[string]any{"ready": true, "connectionStatus": "Healthy"})
		scOther := cnpgObj(sveltos.ClusterGroup+"/v1beta1", "SveltosCluster", "other", "spoke-other", nil, map[string]any{"ready": true, "connectionStatus": "Healthy"})
		cp := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "cp-apps", map[string]any{"syncMode": "Continuous"}, map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "apps", "name": "spoke-apps"},
				map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "other", "name": "spoke-other"},
			},
		})
		cp.SetUID(types.UID("uid-cp-apps"))
		prof := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "Profile", "apps", "p-apps", map[string]any{"syncMode": "Continuous"}, map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "apps", "name": "spoke-apps"},
			},
		})
		prof.SetUID(types.UID("uid-p-apps"))
		seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(), scApps, scOther, cp, prof)

		// Fail any unseeded SAR or namespace list with 500 so check-failure paths return 503.
		client := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Path, "subjectaccessreviews") || req.URL.Path == "/api/v1/namespaces" {
				return jsonHTTPResponse(http.StatusInternalServerError, `{"kind":"Status","status":"Failure","code":500}`), nil
			}
			return jsonHTTPResponse(http.StatusOK, `{"items":[]}`), nil
		})
		prevClient := k8s.SetTestClient(client)
		t.Cleanup(func() { k8s.SetTestClient(prevClient) })

		srv := newProxyAuthServer(t)

		// 1. Caller with namespace visibility in apps ONLY (no exact list/get on sveltosclusters),
		// clusterprofiles allowed, profiles denied in apps:
		//   - overview?include=registrations reads apps SveltosCluster under namespace visibility (and hides other)
		//   - overview?include=destinations still requires exact list sveltosclusters (user_forbidden)
		//   - cluster detail for apps/spoke-apps returns 200 with registration facts + secondary profiles gap
		limitedPerms := &auth.UserPermissions{AllowedNamespaces: []string{"apps"}}
		allow(limitedPerms, sveltos.ClusterGroup, "sveltosclusters", "", false)
		allow(limitedPerms, sveltos.ClusterGroup, "sveltosclusters", "apps", false)
		allow(limitedPerms, sveltos.ClusterGroup, "sveltosclusters", "other", false)
		limitedPerms.SetCanI("get", sveltos.ClusterGroup, "sveltosclusters", "apps", false)
		limitedPerms.SetCanI("get", sveltos.ClusterGroup, "sveltosclusters", "other", false)
		allow(limitedPerms, sveltos.ConfigGroup, "clusterprofiles", "", true)
		allow(limitedPerms, sveltos.ConfigGroup, "profiles", "", false)
		allow(limitedPerms, sveltos.ConfigGroup, "profiles", "apps", false)
		allow(limitedPerms, sveltos.ConfigGroup, "profiles", "other", false)
		srv.seedUserPerms("limited-cluster", nil, limitedPerms)

		wOvReg := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=registrations", "limited-cluster", "", "same-origin")
		if wOvReg.Code != http.StatusOK {
			t.Fatalf("overview?include=registrations = %d %s", wOvReg.Code, wOvReg.Body.String())
		}
		var ovReg sveltos.Overview
		if err := json.Unmarshal(wOvReg.Body.Bytes(), &ovReg); err != nil {
			t.Fatal(err)
		}
		if len(ovReg.Registrations.Items) != 1 || ovReg.Registrations.Items[0].Ref.Name != "spoke-apps" || !ovReg.Registrations.Items[0].Registered || ovReg.Registrations.Items[0].ConnectionStatus != "Healthy" {
			t.Fatalf("overview?include=registrations under namespace visibility = %+v, want only spoke-apps with facts", ovReg.Registrations.Items)
		}
		if strings.Contains(wOvReg.Body.String(), "spoke-other") {
			t.Fatalf("overview?include=registrations leaked hidden target namespace: %s", wOvReg.Body.String())
		}

		// Destination identity keeps its exact per-kind LIST gate isolated under
		// coverage["destinations"] without changing registration rows or sveltosclusters coverage.
		wOvDest := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=destinations", "limited-cluster", "", "same-origin")
		if wOvDest.Code != http.StatusOK {
			t.Fatalf("overview?include=destinations = %d %s", wOvDest.Code, wOvDest.Body.String())
		}
		var ovDest sveltos.Overview
		if err := json.Unmarshal(wOvDest.Body.Bytes(), &ovDest); err != nil {
			t.Fatal(err)
		}
		if len(ovDest.Registrations.Items) != 1 || ovDest.Registrations.Items[0].Ref.Name != "spoke-apps" || ovDest.Registrations.Items[0].Destination != nil {
			t.Fatalf("include=destinations must keep visible registration without destination: %+v", ovDest.Registrations.Items)
		}
		if ovDest.Coverage["sveltosclusters"] == nil || ovDest.Coverage["sveltosclusters"].Status != resourceapi.CoverageComplete {
			t.Fatalf("include=destinations must not degrade sveltosclusters coverage: %+v", ovDest.Coverage["sveltosclusters"])
		}
		if ovDest.Coverage["destinations"] == nil || len(ovDest.Coverage["destinations"].Gaps) == 0 || ovDest.Coverage["destinations"].Gaps[0].Code != readreason.UserForbidden {
			t.Fatalf("include=destinations destinations coverage = %+v, want user_forbidden", ovDest.Coverage["destinations"])
		}

		// Visible namespace succeeds under namespace visibility with secondary profiles denial in coverage and partial=true.
		wOK := serveSveltosGet(srv.Handler(), "/api/sveltos/clusters/sveltos/apps/spoke-apps", "limited-cluster", "", "same-origin")
		if wOK.Code != http.StatusOK {
			t.Fatalf("limited cluster detail = %d %s", wOK.Code, wOK.Body.String())
		}
		var d sveltos.ClusterDetail
		if err := json.Unmarshal(wOK.Body.Bytes(), &d); err != nil {
			t.Fatal(err)
		}
		if !d.Registration.Registered || d.Registration.ConnectionStatus != "Healthy" {
			t.Fatalf("limited cluster detail missing registration facts under namespace visibility: %+v", d.Registration)
		}
		if !d.Partial || !d.Registration.ProfilesPartial || len(d.Profiles.Items) != 1 || d.Profiles.Items[0].Profile.Name != "cp-apps" {
			t.Fatalf("limited cluster detail = %+v", d)
		}
		if d.Coverage["profiles"] == nil || len(d.Coverage["profiles"].Gaps) == 0 || d.Coverage["profiles"].Gaps[0].Code != readreason.UserForbidden {
			t.Fatalf("profiles coverage = %+v, want user_forbidden", d.Coverage["profiles"])
		}

		// 2. Readable ClusterProfile targeting hidden namespace "other" -> 404 identical (same code, same body shape)
		// to an unknown cluster in a visible namespace.
		wHiddenTarget := serveSveltosGet(srv.Handler(), "/api/sveltos/clusters/sveltos/other/spoke-other", "limited-cluster", "", "same-origin")
		wUnknownInVisible := serveSveltosGet(srv.Handler(), "/api/sveltos/clusters/sveltos/apps/no-such-cluster", "limited-cluster", "", "same-origin")
		if wHiddenTarget.Code != http.StatusNotFound || wUnknownInVisible.Code != http.StatusNotFound {
			t.Fatalf("hidden=%d (%s) unknown=%d (%s), want both 404", wHiddenTarget.Code, wHiddenTarget.Body.String(), wUnknownInVisible.Code, wUnknownInVisible.Body.String())
		}
		var hiddenErr, unknownErr resourceapi.ReadError
		if err := json.Unmarshal(wHiddenTarget.Body.Bytes(), &hiddenErr); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(wUnknownInVisible.Body.Bytes(), &unknownErr); err != nil {
			t.Fatal(err)
		}
		if hiddenErr.ErrorCode != readreason.ObjectNotFound || hiddenErr.ErrorCode != unknownErr.ErrorCode ||
			hiddenErr.Error != "SveltosCluster other/spoke-other not found" || unknownErr.Error != "SveltosCluster apps/no-such-cluster not found" {
			t.Fatalf("hidden target error (%+v) must match unknown cluster error format (%+v)", hiddenErr, unknownErr)
		}
		// Hidden nonexistent namespace must also return the exact same 404 object_not_found (no namespace existence leak).
		wHiddenMissing := serveSveltosGet(srv.Handler(), "/api/sveltos/clusters/sveltos/no-such-hidden/spoke-other", "limited-cluster", "", "same-origin")
		if wHiddenMissing.Code != http.StatusNotFound || !strings.Contains(wHiddenMissing.Body.String(), string(readreason.ObjectNotFound)) ||
			strings.Contains(wHiddenMissing.Body.String(), string(readreason.NamespaceNotFound)) {
			t.Fatalf("hidden nonexistent ns = %d %s, want 404 object_not_found", wHiddenMissing.Code, wHiddenMissing.Body.String())
		}

		// 3. Secondary coverage must not consult KnownMissingNamespaces for a hidden namespace even with cluster-wide list profiles.
		wideProfPerms := &auth.UserPermissions{AllowedNamespaces: []string{"apps"}}
		allow(wideProfPerms, sveltos.ConfigGroup, "clusterprofiles", "", true)
		allow(wideProfPerms, sveltos.ConfigGroup, "profiles", "", true)
		srv.seedUserPerms("wide-prof-restricted-ns", nil, wideProfPerms)

		wHiddenNSExist := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=profiles&namespaces=other", "wide-prof-restricted-ns", "", "same-origin")
		wHiddenNSMissing := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=profiles&namespaces=no-such-hidden", "wide-prof-restricted-ns", "", "same-origin")
		if strings.Contains(wHiddenNSMissing.Body.String(), string(readreason.NamespaceNotFound)) {
			t.Fatalf("secondary coverage leaked namespace_not_found for hidden namespace: %s", wHiddenNSMissing.Body.String())
		}
		if wHiddenNSExist.Code != http.StatusOK || wHiddenNSMissing.Code != http.StatusOK {
			t.Fatalf("overview for hidden ns: exist=%d missing=%d, want 200", wHiddenNSExist.Code, wHiddenNSMissing.Code)
		}

		// 4. Namespace visibility check failure (unseeded user hits failing /api/v1/namespaces & SAR) -> 503 user_permission_check_failed.
		w503 := serveSveltosGet(srv.Handler(), "/api/sveltos/clusters/sveltos/apps/spoke-apps", "ns-check-fail-user", "", "same-origin")
		if w503.Code != http.StatusServiceUnavailable || !strings.Contains(w503.Body.String(), string(readreason.UserPermissionCheckFailed)) {
			t.Fatalf("check-failed namespace visibility = %d %s, want 503 user_permission_check_failed", w503.Code, w503.Body.String())
		}

		// 5. Namespace pin (--namespace-scope=apps): outside pin returns the same 404 object_not_found
		// whether or not the caller sees the namespace and whether or not a readable ClusterProfile targets it.
		pinNamespaceScope(t) // pins to "apps"
		widePerms := &auth.UserPermissions{AllowedNamespaces: []string{"apps", "other"}}
		allow(widePerms, sveltos.ConfigGroup, "clusterprofiles", "", true)
		srv.seedUserPerms("wide-pin", nil, widePerms)

		for _, user := range []string{"wide-pin", "limited-cluster"} {
			wPin := serveSveltosGet(srv.Handler(), "/api/sveltos/clusters/sveltos/other/spoke-other", user, "", "same-origin")
			if wPin.Code != http.StatusNotFound || wPin.Body.String() != wHiddenTarget.Body.String() {
				t.Fatalf("outside pin (%s) = %d %s, want identical 404 %s", user, wPin.Code, wPin.Body.String(), wHiddenTarget.Body.String())
			}
		}
	})

	t.Run("cluster detail reports registrationState=unknown on partial group discovery and never 404s", func(t *testing.T) {
		useTestResourceCache(t, fake.NewClientset(
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}},
		))
		cp := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "cp-fleet", map[string]any{"syncMode": "Continuous"}, map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-partial"},
			},
		})
		cp.SetUID(types.UID("uid-cp-fleet"))
		// Seed config group only (no SveltosCluster GVR), then install partial discovery failing lib.projectsveltos.io.
		configOnlyAPIs := slices.DeleteFunc(SveltosTestAPIResources(), func(r k8s.APIResource) bool {
			return r.Group != sveltos.ConfigGroup
		})
		seedSyncedCNPGWorkspace(t, configOnlyAPIs, cp)

		dc := k8s.GetDynamicResourceCache()
		discovered := make(chan struct{})
		dc.OnCRDDiscoveryComplete(func() { close(discovered) })
		dc.DiscoverAllCRDs()
		select {
		case <-discovered:
		case <-time.After(5 * time.Second):
			t.Fatal("CRD discovery timed out")
		}

		fakeDisc := fake.NewSimpleClientset().Discovery().(*fakediscovery.FakeDiscovery)
		configDiscovery := &metav1.APIResourceList{GroupVersion: sveltos.ConfigGroup + "/v1beta1"}
		for _, r := range configOnlyAPIs {
			configDiscovery.APIResources = append(configDiscovery.APIResources, metav1.APIResource{
				Name: r.Name, Kind: r.Kind, Namespaced: r.Namespaced, Verbs: r.Verbs,
			})
		}
		fakeDisc.Resources = []*metav1.APIResourceList{configDiscovery}
		fakeDisc.PrependReactor("get", "resource", func(ktesting.Action) (bool, runtime.Object, error) {
			return true, nil, &discovery.ErrGroupDiscoveryFailed{
				Groups: map[schema.GroupVersion]error{
					{Group: sveltos.ClusterGroup, Version: "v1beta1"}: errors.New("apiserver group discovery timeout"),
				},
			}
		})
		restoreDisc, err := k8s.SetTestResourceDiscovery(fakeDisc)
		if err != nil {
			t.Fatalf("SetTestResourceDiscovery: %v", err)
		}
		t.Cleanup(restoreDisc)

		srv := New(Config{ListenAddress: "127.0.0.1"})
		t.Cleanup(srv.Stop)

		// Targeted cluster with partial discovery on lib.projectsveltos.io -> 200 with registrationState="unknown", never "notRegistered".
		wTargeted := serveSveltosGet(srv.Handler(), "/api/sveltos/clusters/sveltos/fleet/spoke-partial", "", "", "same-origin")
		if wTargeted.Code != http.StatusOK {
			t.Fatalf("partial discovery targeted cluster = %d %s, want 200", wTargeted.Code, wTargeted.Body.String())
		}
		var det sveltos.ClusterDetail
		if err := json.Unmarshal(wTargeted.Body.Bytes(), &det); err != nil {
			t.Fatal(err)
		}
		if det.Registration.RegistrationState != sveltos.RegistrationUnknown {
			t.Fatalf("partial discovery registrationState = %q, want %q", det.Registration.RegistrationState, sveltos.RegistrationUnknown)
		}
		if det.Coverage["sveltosclusters"] == nil || len(det.Coverage["sveltosclusters"].Gaps) == 0 || det.Coverage["sveltosclusters"].Gaps[0].Code != readreason.ReadError {
			t.Fatalf("partial discovery sveltosclusters coverage = %+v, want read_error", det.Coverage["sveltosclusters"])
		}

		// Untargeted cluster with partial discovery on lib.projectsveltos.io -> never 404.
		wUntargeted := serveSveltosGet(srv.Handler(), "/api/sveltos/clusters/sveltos/fleet/untargeted-partial", "", "", "same-origin")
		if wUntargeted.Code == http.StatusNotFound {
			t.Fatalf("partial discovery must never 404: %d %s", wUntargeted.Code, wUntargeted.Body.String())
		}
		if !strings.Contains(wUntargeted.Body.String(), string(readreason.ReadError)) {
			t.Fatalf("partial discovery untargeted = %d %s, want read_error", wUntargeted.Code, wUntargeted.Body.String())
		}
	})

	t.Run("overview envelope exceeding byte budget maps to 400 list_too_large and respects writer newline", func(t *testing.T) {
		sc := cnpgObj(sveltos.ClusterGroup+"/v1beta1", "SveltosCluster", "default", "spoke-a", nil, map[string]any{"ready": true})
		seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(), sc)

		srv := New(Config{ListenAddress: "127.0.0.1"})
		t.Cleanup(srv.Stop)

		budget := 64
		prevBuild := buildSveltosOverview
		buildSveltosOverview = func(in sveltos.OverviewInput) (sveltos.Overview, error) {
			in.ByteBudget = budget
			return prevBuild(in)
		}
		t.Cleanup(func() { buildSveltosOverview = prevBuild })

		wTooLarge := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=profiles,registrations", "", "", "same-origin")
		if wTooLarge.Code != readStatusFor(readreason.ListTooLarge) || !strings.Contains(wTooLarge.Body.String(), string(readreason.ListTooLarge)) {
			t.Fatalf("oversized overview envelope = %d %s, want %d %q", wTooLarge.Code, wTooLarge.Body.String(), readStatusFor(readreason.ListTooLarge), readreason.ListTooLarge)
		}

		budget = 2048
		wFit := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=profiles,registrations", "", "", "same-origin")
		if wFit.Code != http.StatusOK {
			t.Fatalf("overview within budget = %d %s", wFit.Code, wFit.Body.String())
		}
		if wFit.Body.Len() > budget {
			t.Fatalf("written overview HTTP body (with newline) = %d bytes, exceeds budget %d", wFit.Body.Len(), budget)
		}
	})

	t.Run("cluster detail context switch returns 409 and ErrDetailTooLarge maps to 400 list_too_large", func(t *testing.T) {
		sc := cnpgObj(sveltos.ClusterGroup+"/v1beta1", "SveltosCluster", "default", "spoke-a", nil, map[string]any{"ready": true})
		seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(), sc)

		srv := New(Config{ListenAddress: "127.0.0.1"})
		t.Cleanup(srv.Stop)

		// ErrDetailTooLarge -> 400 list_too_large.
		prevBuild := buildSveltosClusterDetail
		buildSveltosClusterDetail = func(sveltos.ClusterDetailInput) (sveltos.ClusterDetail, error) {
			return sveltos.ClusterDetail{}, sveltos.ErrDetailTooLarge
		}
		t.Cleanup(func() { buildSveltosClusterDetail = prevBuild })
		wLarge := serveSveltosGet(srv.Handler(), "/api/sveltos/clusters/sveltos/default/spoke-a", "", "", "same-origin")
		if wLarge.Code != readStatusFor(readreason.ListTooLarge) || !strings.Contains(wLarge.Body.String(), string(readreason.ListTooLarge)) {
			t.Fatalf("ErrDetailTooLarge = %d %s, want %d %q", wLarge.Code, wLarge.Body.String(), readStatusFor(readreason.ListTooLarge), readreason.ListTooLarge)
		}

		// Context switch mid-read -> 409 connection_changed.
		dc := k8s.GetDynamicResourceCache()
		buildSveltosClusterDetail = func(in sveltos.ClusterDetailInput) (sveltos.ClusterDetail, error) {
			dc.Stop()
			return prevBuild(in)
		}
		wSwitched := serveSveltosGet(srv.Handler(), "/api/sveltos/clusters/sveltos/default/spoke-a", "", "", "same-origin")
		if wSwitched.Code != http.StatusConflict || !strings.Contains(wSwitched.Body.String(), string(readreason.ConnectionChanged)) {
			t.Fatalf("context switch = %d %s, want 409 connection_changed", wSwitched.Code, wSwitched.Body.String())
		}
	})
}

func SveltosTestEvidenceAPIResources() []k8s.APIResource {
	return []k8s.APIResource{
		{
			Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "ClusterConfiguration", Name: "clusterconfigurations",
			Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"},
		},
		{
			Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "ClusterReport", Name: "clusterreports",
			Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"},
		},
	}
}

func TestSveltosEvidenceAndAppliedIncludes(t *testing.T) {
	cpUID := types.UID("cp-dry-uid")
	cpDry := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "team-quotas",
		map[string]any{"syncMode": "DryRun", "policyRefs": []any{map[string]any{"kind": "ConfigMap", "name": "q"}}},
		map[string]any{"matchingClusters": []any{
			map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
			map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "other", "name": "spoke-b"},
		}})
	cpDry.SetUID(cpUID)

	cpAppUID := types.UID("cp-app-uid")
	cpApp := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "podinfo",
		map[string]any{"syncMode": "Continuous", "helmCharts": []any{map[string]any{"chartName": "podinfo"}}},
		map[string]any{"matchingClusters": []any{
			map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
		}})
	cpApp.SetUID(cpAppUID)

	scA := cnpgObj(sveltos.ClusterGroup+"/v1beta1", "SveltosCluster", "fleet", "spoke-a", nil, map[string]any{"ready": true})
	scB := cnpgObj(sveltos.ClusterGroup+"/v1beta1", "SveltosCluster", "other", "spoke-b", nil, map[string]any{"ready": true})

	mkReport := func(ns, cluster string) *unstructured.Unstructured {
		r := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterReport", ns, "team-quotas--sveltos--"+cluster,
			map[string]any{"clusterName": cluster, "clusterNamespace": ns},
			map[string]any{"resourceReports": []any{
				map[string]any{"action": "Update", "resource": map[string]any{"kind": "Secret", "namespace": "apps", "name": "creds"},
					"message": "--- deployed\n+++ proposed\n-  token: raw-secret-token\n"},
				map[string]any{"action": "Update", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "limits"},
					"message": "--- deployed\n+++ proposed\n-  cpu: 40\n+  cpu: 60\n"},
			}})
		r.SetLabels(map[string]string{"projectsveltos.io/cluster-type": "Sveltos"})
		r.SetOwnerReferences([]metav1.OwnerReference{{
			APIVersion: sveltos.ConfigGroup + "/v1beta1", Kind: "ClusterProfile", Name: "team-quotas", UID: cpUID,
		}})
		return r
	}
	repA := mkReport("fleet", "spoke-a")
	repB := mkReport("other", "spoke-b")

	cfgA := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterConfiguration", "fleet", "sveltos--spoke-a", nil,
		map[string]any{
			"clusterProfileResources": []any{
				map[string]any{
					"clusterProfileName": "podinfo",
					"Features": []any{
						map[string]any{
							"charts": []any{
								map[string]any{"releaseName": "podinfo", "namespace": "podinfo", "chartVersion": "6.17.0"},
							},
						},
					},
				},
			},
		})
	cfgA.SetLabels(map[string]string{
		"projectsveltos.io/cluster-name": "spoke-a",
		"projectsveltos.io/cluster-type": "Sveltos",
	})

	t.Run("local mode serves plan-overview, redacted evidence, and cluster applied", func(t *testing.T) {
		addPackageNamespaces(t, "fleet", "other")
		seedSyncedCNPGWorkspace(t, append(SveltosTestAPIResources(), SveltosTestEvidenceAPIResources()...), cpDry, cpApp, scA, scB, repA, repB, cfgA)

		srv := New(Config{ListenAddress: "127.0.0.1"})
		t.Cleanup(srv.Stop)

		wPlan := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/team-quotas?include=evidence,plan-overview", "", "", "same-origin")
		if wPlan.Code != http.StatusOK {
			t.Fatalf("plan-overview = %d %s", wPlan.Code, wPlan.Body.String())
		}
		if strings.Contains(wPlan.Body.String(), "raw-secret-token") {
			t.Fatalf("Secret diff leaked in profile detail: %s", wPlan.Body.String())
		}
		var detail sveltos.ProfileDetail
		if err := json.Unmarshal(wPlan.Body.Bytes(), &detail); err != nil {
			t.Fatal(err)
		}
		if len(detail.PlanOverview.Items) != 1 || len(detail.PlanOverview.Items[0].Targets.Items) != 2 || detail.PlanOverview.Items[0].Summary != "2 updates" || len(detail.PlanOverview.Items[0].WithheldReasons) == 0 {
			t.Fatalf("planOverview = %+v", detail.PlanOverview.Items)
		}

		// Verify real handler contract for target= + include=evidence:
		// selectedTarget is always populated with evidence both on-page and off-page.
		wInPage := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/team-quotas?target=sveltos/fleet/spoke-a&include=evidence&limit=1", "", "", "same-origin")
		if wInPage.Code != http.StatusOK {
			t.Fatalf("in-page target evidence = %d %s", wInPage.Code, wInPage.Body.String())
		}
		var inPage sveltos.ProfileDetail
		if err := json.Unmarshal(wInPage.Body.Bytes(), &inPage); err != nil {
			t.Fatal(err)
		}
		if inPage.SelectedTarget == nil || inPage.SelectedTarget.Membership != sveltos.MembershipActive || inPage.SelectedTarget.Target == nil || inPage.SelectedTarget.Target.Plan == nil || inPage.SelectedTarget.Target.Plan.Summary != "2 updates" {
			t.Fatalf("in-page selectedTarget evidence missing: %+v", inPage.SelectedTarget)
		}
		if len(inPage.Targets.Items) == 0 || inPage.Targets.Items[0].Ref.Name != "spoke-a" || inPage.Targets.Items[0].Plan == nil || inPage.Targets.Items[0].Plan.Summary != "2 updates" {
			t.Fatalf("in-page target evidence missing on targets.items[0]: %+v", inPage.Targets.Items)
		}
		wOutOfPage := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/team-quotas?target=sveltos/fleet/spoke-a&cursor="+inPage.Targets.NextCursor+"&limit=1&include=evidence", "", "", "same-origin")
		if wOutOfPage.Code != http.StatusOK {
			t.Fatalf("out-of-page target evidence = %d %s", wOutOfPage.Code, wOutOfPage.Body.String())
		}
		var outOfPage sveltos.ProfileDetail
		if err := json.Unmarshal(wOutOfPage.Body.Bytes(), &outOfPage); err != nil {
			t.Fatal(err)
		}
		if outOfPage.SelectedTarget == nil || outOfPage.SelectedTarget.Membership != sveltos.MembershipActive || outOfPage.SelectedTarget.Target == nil || outOfPage.SelectedTarget.Target.Ref.Name != "spoke-a" || outOfPage.SelectedTarget.Target.Plan == nil || outOfPage.SelectedTarget.Target.Plan.Summary != "2 updates" {
			t.Fatalf("out-of-page target evidence missing on selectedTarget: %+v", outOfPage.SelectedTarget)
		}
		if detail.Targets.Items[0].Plan == nil || detail.Targets.Items[0].Plan.Summary != "2 updates" {
			t.Fatalf("target0 plan = %+v", detail.Targets.Items[0].Plan)
		}

		wApp := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/podinfo?include=evidence&target=sveltos/fleet/spoke-a", "", "", "same-origin")
		if wApp.Code != http.StatusOK {
			t.Fatalf("profile applied = %d %s", wApp.Code, wApp.Body.String())
		}
		var appDetail sveltos.ProfileDetail
		if err := json.Unmarshal(wApp.Body.Bytes(), &appDetail); err != nil {
			t.Fatal(err)
		}
		if len(appDetail.Targets.Items) != 1 || appDetail.Targets.Items[0].Applied == nil || len(appDetail.Targets.Items[0].Applied.Charts.Items) != 1 {
			t.Fatalf("podinfo applied = %+v", appDetail.Targets.Items)
		}

		wCluster := serveSveltosGet(srv.Handler(), "/api/sveltos/clusters/sveltos/fleet/spoke-a?include=applied", "", "", "same-origin")
		if wCluster.Code != http.StatusOK {
			t.Fatalf("cluster applied = %d %s", wCluster.Code, wCluster.Body.String())
		}
		var clusterDetail sveltos.ClusterDetail
		if err := json.Unmarshal(wCluster.Body.Bytes(), &clusterDetail); err != nil {
			t.Fatal(err)
		}
		if len(clusterDetail.Applied.Items) != 1 || clusterDetail.Applied.Items[0].Profile.Name != "podinfo" || len(clusterDetail.Applied.Items[0].Charts.Items) != 1 {
			t.Fatalf("cluster applied = %+v", clusterDetail.Applied)
		}
	})

	t.Run("auth partial, denied, check-failed, and namespace pin", func(t *testing.T) {
		addPackageNamespaces(t, "fleet", "other")
		seedSyncedCNPGWorkspace(t, append(SveltosTestAPIResources(), SveltosTestEvidenceAPIResources()...), cpDry, cpApp, scA, scB, repA, repB, cfgA)

		// Partial: viewer sees fleet summaries/reports, denied other.
		srv := newProxyAuthServer(t)
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet", "other"}}
		perms.SetCanI("get", sveltos.ConfigGroup, "clusterprofiles", "", true)
		perms.SetCanI("list", sveltos.ConfigGroup, "clusterprofiles", "", true)
		perms.SetCanI("list", sveltos.ConfigGroup, "profiles", "fleet", true)
		perms.SetCanI("list", sveltos.ConfigGroup, "clustersummaries", "fleet", true)
		perms.SetCanI("list", sveltos.ConfigGroup, "clustersummaries", "other", false)
		perms.SetCanI("get", sveltos.ConfigGroup, "clusterconfigurations", "fleet", false)
		srv.seedUserPerms("viewer", nil, perms)

		wPartial := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/team-quotas?include=evidence,plan-overview", "viewer", "", "same-origin")
		if wPartial.Code != http.StatusOK {
			t.Fatalf("partial plan = %d %s", wPartial.Code, wPartial.Body.String())
		}
		var partial sveltos.ProfileDetail
		if err := json.Unmarshal(wPartial.Body.Bytes(), &partial); err != nil {
			t.Fatal(err)
		}
		if len(partial.PlanOverview.Items) != 1 || len(partial.PlanOverview.Items[0].Targets.Items) != 1 || partial.PlanOverview.Items[0].Targets.Items[0].Name != "spoke-a" || partial.PlanUnavailableCount != 1 {
			t.Fatalf("partial planOverview = %+v unavail=%d", partial.PlanOverview.Items, partial.PlanUnavailableCount)
		}
		if partial.Coverage["clusterreports"] == nil || partial.Coverage["clusterreports"].Status != resourceapi.CoveragePartial {
			t.Fatalf("clusterreports coverage = %+v", partial.Coverage["clusterreports"])
		}

		// Denied ClusterConfiguration on cluster detail degrades to 200 with user_forbidden gap.
		wDenied := serveSveltosGet(srv.Handler(), "/api/sveltos/clusters/sveltos/fleet/spoke-a?include=applied", "viewer", "", "same-origin")
		if wDenied.Code != http.StatusOK {
			t.Fatalf("denied applied = %d %s", wDenied.Code, wDenied.Body.String())
		}
		var deniedCluster sveltos.ClusterDetail
		if err := json.Unmarshal(wDenied.Body.Bytes(), &deniedCluster); err != nil {
			t.Fatal(err)
		}
		if len(deniedCluster.Applied.Items) != 0 || deniedCluster.Coverage["clusterconfigurations"] == nil ||
			len(deniedCluster.Coverage["clusterconfigurations"].Gaps) == 0 ||
			deniedCluster.Coverage["clusterconfigurations"].Gaps[0].Code != readreason.UserForbidden {
			t.Fatalf("denied cluster applied = %+v cov=%+v", deniedCluster.Applied, deniedCluster.Coverage["clusterconfigurations"])
		}

		// Check-failed: no cached SAR and nil K8s client -> user_permission_check_failed gap.
		checkFailPerms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
		checkFailPerms.SetCanI("list", sveltos.ConfigGroup, "clusterprofiles", "", true)
		checkFailPerms.SetCanI("list", sveltos.ConfigGroup, "profiles", "fleet", true)
		srv.seedUserPerms("checkfail", nil, checkFailPerms)
		wCheckFail := serveSveltosGet(srv.Handler(), "/api/sveltos/clusters/sveltos/fleet/spoke-a?include=applied", "checkfail", "", "same-origin")
		if wCheckFail.Code != http.StatusOK {
			t.Fatalf("check-failed applied = %d %s", wCheckFail.Code, wCheckFail.Body.String())
		}
		var cfCluster sveltos.ClusterDetail
		if err := json.Unmarshal(wCheckFail.Body.Bytes(), &cfCluster); err != nil {
			t.Fatal(err)
		}
		if cfCluster.Coverage["clusterconfigurations"] == nil || len(cfCluster.Coverage["clusterconfigurations"].Gaps) == 0 ||
			cfCluster.Coverage["clusterconfigurations"].Gaps[0].Code != readreason.UserPermissionCheckFailed {
			t.Fatalf("check-failed clusterconfigurations cov = %+v", cfCluster.Coverage["clusterconfigurations"])
		}

		// Namespace pin: pin to fleet -> other is outside pin on plan-overview.
		prevForce := k8s.ForceNamespaceScope
		k8s.ForceNamespaceScope = true
		k8s.SetFallbackNamespace("fleet")
		t.Cleanup(func() {
			k8s.ForceNamespaceScope = prevForce
			k8s.SetFallbackNamespace("")
		})
		localSrv := New(Config{ListenAddress: "127.0.0.1"})
		t.Cleanup(localSrv.Stop)
		wPinned := serveSveltosGet(localSrv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/team-quotas?include=plan-overview", "", "", "same-origin")
		if wPinned.Code != http.StatusOK {
			t.Fatalf("pinned plan-overview = %d %s", wPinned.Code, wPinned.Body.String())
		}
		var pinnedDetail sveltos.ProfileDetail
		if err := json.Unmarshal(wPinned.Body.Bytes(), &pinnedDetail); err != nil {
			t.Fatal(err)
		}
		if len(pinnedDetail.PlanOverview.Items) != 1 || len(pinnedDetail.PlanOverview.Items[0].Targets.Items) != 1 || pinnedDetail.PlanUnavailableCount != 0 {
			t.Fatalf("pinned planOverview = %+v unavail=%d", pinnedDetail.PlanOverview.Items, pinnedDetail.PlanUnavailableCount)
		}
	})

	t.Run("tight byte budget trims evidence gracefully and reports list_too_large when envelope exceeds budget", func(t *testing.T) {
		addPackageNamespaces(t, "fleet")
		bigRep := repA.DeepCopy()
		_ = unstructured.SetNestedSlice(bigRep.Object, []any{
			map[string]any{"action": "Update", "resource": map[string]any{"kind": "ConfigMap", "namespace": "apps", "name": "huge"},
				"message": "--- deployed\n+++ proposed\n" + strings.Repeat("+ line\n", 800)},
		}, "status", "resourceReports")
		seedSyncedCNPGWorkspace(t, append(SveltosTestAPIResources(), SveltosTestEvidenceAPIResources()...), cpDry, scA, bigRep)
		srv := New(Config{ListenAddress: "127.0.0.1"})
		t.Cleanup(srv.Stop)

		prevBudget := sveltosProfileDetailByteBudget
		sveltosProfileDetailByteBudget = sveltos.MinByteBudget
		t.Cleanup(func() { sveltosProfileDetailByteBudget = prevBudget })

		wTrim := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/team-quotas?include=evidence,plan-overview", "", "", "same-origin")
		if wTrim.Code != http.StatusOK {
			t.Fatalf("trimmed profile detail = %d %s", wTrim.Code, wTrim.Body.String())
		}
		var trimmed sveltos.ProfileDetail
		if err := json.Unmarshal(wTrim.Body.Bytes(), &trimmed); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(wTrim.Body.String(), `"items":null`) {
			t.Fatalf("trimmed page must encode an empty items array: %s", wTrim.Body.String())
		}
		if !trimmed.EvidenceTruncated || len(wTrim.Body.Bytes()) > sveltos.MinByteBudget+1 {
			t.Fatalf("expected graceful evidence trim within %dB: truncated=%v len=%d", sveltos.MinByteBudget, trimmed.EvidenceTruncated, len(wTrim.Body.Bytes()))
		}

		prevBuild := buildSveltosProfileDetail
		buildSveltosProfileDetail = func(sveltos.ProfileDetailInput) (sveltos.ProfileDetail, error) {
			return sveltos.ProfileDetail{}, sveltos.ErrDetailTooLarge
		}
		t.Cleanup(func() { buildSveltosProfileDetail = prevBuild })
		wTooLarge := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/team-quotas?include=evidence,plan-overview", "", "", "same-origin")
		if wTooLarge.Code != readStatusFor(readreason.ListTooLarge) || !strings.Contains(wTooLarge.Body.String(), string(readreason.ListTooLarge)) {
			t.Fatalf("oversized profile detail = %d %s", wTooLarge.Code, wTooLarge.Body.String())
		}
	})
}

func TestSveltosRolloutRegistrationAccessAndCoverageGaps(t *testing.T) {
	addPackageNamespaces(t, "fleet")
	cpGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"}
	sumGVR := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "clustersummaries"}
	scGVR := schema.GroupVersionResource{Group: sveltos.ClusterGroup, Version: "v1beta1", Resource: "sveltosclusters"}
	capiGVR := schema.GroupVersionResource{Group: sveltos.CAPIGroup, Version: "v1beta2", Resource: "clusters"}

	apis := append(SveltosTestAPIResources(), k8s.APIResource{
		Group: sveltos.CAPIGroup, Version: "v1beta2", Kind: "Cluster", Name: "clusters",
		Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"},
	})
	listKinds := map[schema.GroupVersionResource]string{
		cpGVR:   "ClusterProfileList",
		sumGVR:  "ClusterSummaryList",
		scGVR:   "SveltosClusterList",
		capiGVR: "ClusterList",
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: "profiles"}: "ProfileList",
	}

	cpSveltos := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "canary-sc", "uid": "uid-canary-sc"},
		"spec":     map[string]any{"syncMode": "Continuous", "maxUpdate": int64(1)},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
				map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-b"},
			},
			"updatingClusters": map[string]any{"clusters": []any{
				map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
			}},
			"failedClusters": []any{map[string]any{
				"clusterRef":     map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
				"failureMessage": "update failed",
			}},
		},
	}}
	cpCAPI := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile",
		"metadata": map[string]any{"name": "canary-capi", "uid": "uid-canary-capi"},
		"spec":     map[string]any{"syncMode": "Continuous", "maxUpdate": int64(1)},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": sveltos.CAPIGroup + "/v1beta2", "kind": "Cluster", "namespace": "fleet", "name": "capi-a"},
				map[string]any{"apiVersion": sveltos.CAPIGroup + "/v1beta2", "kind": "Cluster", "namespace": "fleet", "name": "capi-b"},
			},
			"updatingClusters": map[string]any{"clusters": []any{
				map[string]any{"apiVersion": sveltos.CAPIGroup + "/v1beta2", "kind": "Cluster", "namespace": "fleet", "name": "capi-a"},
			}},
			"failedClusters": []any{map[string]any{
				"clusterRef":     map[string]any{"apiVersion": sveltos.CAPIGroup + "/v1beta2", "kind": "Cluster", "namespace": "fleet", "name": "capi-a"},
				"failureMessage": "update failed",
			}},
		},
	}}
	mkSC := func(name string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster",
			"metadata": map[string]any{"namespace": "fleet", "name": name},
			"status":   map[string]any{"ready": true, "connectionStatus": "Healthy"},
		}}
	}
	mkCAPI := func(name string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.CAPIGroup + "/v1beta2", "kind": "Cluster",
			"metadata": map[string]any{"namespace": "fleet", "name": name},
			"status":   map[string]any{"initialization": map[string]any{"controlPlaneInitialized": true}},
		}}
	}

	t.Run("auth caller denied registration list keeps non-waiting state and reports coverage gap", func(t *testing.T) {
		seedSyncedCNPGWorkspace(t, apis, cpSveltos, cpCAPI, mkSC("spoke-a"), mkSC("spoke-b"), mkCAPI("capi-a"), mkCAPI("capi-b"))
		srv := newProxyAuthServer(t)

		// Viewer can read profiles and summaries in fleet, but NOT SveltosClusters or CAPI Clusters.
		deniedPerms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
		deniedPerms.SetCanI("list", sveltos.ConfigGroup, "clusterprofiles", "", true)
		deniedPerms.SetCanI("get", sveltos.ConfigGroup, "clusterprofiles", "", true)
		deniedPerms.SetCanI("list", sveltos.ConfigGroup, "profiles", "", false)
		deniedPerms.SetCanI("list", sveltos.ConfigGroup, "profiles", "fleet", true)
		deniedPerms.SetCanI("list", sveltos.ClusterGroup, "sveltosclusters", "", false)
		deniedPerms.SetCanI("list", sveltos.ClusterGroup, "sveltosclusters", "fleet", false)
		deniedPerms.SetCanI("list", sveltos.CAPIGroup, "clusters", "", false)
		deniedPerms.SetCanI("list", sveltos.CAPIGroup, "clusters", "fleet", false)
		srv.seedUserPerms("no-reg-viewer", nil, deniedPerms)

		for _, path := range []string{
			"/api/sveltos/overview?include=profiles",
			"/api/sveltos/overview?include=profiles,registrations",
		} {
			w := serveSveltosGet(srv.Handler(), path, "no-reg-viewer", "", "same-origin")
			if w.Code != http.StatusOK {
				t.Fatalf("%s = %d %s", path, w.Code, w.Body.String())
			}
			var ov sveltos.Overview
			if err := json.Unmarshal(w.Body.Bytes(), &ov); err != nil {
				t.Fatal(err)
			}
			for _, p := range ov.Profiles.Items {
				if p.Delivery.Counts.Waiting != 0 || len(p.Delivery.RolloutHaltedBy) != 0 {
					t.Fatalf("%s: profile %s leaked waiting/halted without registration access: %+v", path, p.Name, p)
				}
			}
			for _, k := range []string{"sveltosclusters", "clusters"} {
				cov := ov.Coverage[k]
				if cov == nil || cov.Status != resourceapi.CoveragePartial || len(cov.Gaps) == 0 || cov.Gaps[0].Code != readreason.UserForbidden {
					t.Fatalf("%s: coverage[%q] = %+v, want user_forbidden gap", path, k, cov)
				}
			}
		}

		// Profile detail for both SveltosCluster and CAPI profiles reports registration gap and keeps non-waiting state.
		for _, tc := range []struct {
			profName string
			covKey   string
		}{
			{"canary-sc", "sveltosclusters"},
			{"canary-capi", "clusters"},
		} {
			w := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/"+tc.profName, "no-reg-viewer", "", "same-origin")
			if w.Code != http.StatusOK {
				t.Fatalf("detail %s = %d %s", tc.profName, w.Code, w.Body.String())
			}
			var detail sveltos.ProfileDetail
			if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil {
				t.Fatal(err)
			}
			if detail.Delivery.Counts.Waiting != 0 || len(detail.Delivery.RolloutHaltedBy) != 0 {
				t.Fatalf("detail %s leaked waiting/halted: %+v", tc.profName, detail)
			}
			cov := detail.Coverage[tc.covKey]
			if cov == nil || cov.Status != resourceapi.CoveragePartial || len(cov.Gaps) == 0 || cov.Gaps[0].Code != readreason.UserForbidden {
				t.Fatalf("detail %s coverage[%q] = %+v, want user_forbidden", tc.profName, tc.covKey, cov)
			}
		}

		// Viewer WITH registration list access sees waiting & halted on both profiles.
		allowedPerms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
		allowedPerms.SetCanI("list", sveltos.ConfigGroup, "clusterprofiles", "", true)
		allowedPerms.SetCanI("get", sveltos.ConfigGroup, "clusterprofiles", "", true)
		allowedPerms.SetCanI("list", sveltos.ConfigGroup, "profiles", "", true)
		allowedPerms.SetCanI("list", sveltos.ClusterGroup, "sveltosclusters", "", true)
		allowedPerms.SetCanI("list", sveltos.CAPIGroup, "clusters", "", true)
		srv.seedUserPerms("reg-viewer", nil, allowedPerms)

		wOK := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=profiles", "reg-viewer", "", "same-origin")
		var ovOK sveltos.Overview
		if err := json.Unmarshal(wOK.Body.Bytes(), &ovOK); err != nil {
			t.Fatal(err)
		}
		haltedOK := 0
		for _, p := range ovOK.Profiles.Items {
			if len(p.Delivery.RolloutHaltedBy) > 0 {
				haltedOK++
			}
		}
		if haltedOK != 2 {
			t.Fatalf("authorized registration reader halted profiles = %d, want 2: %+v", haltedOK, ovOK.Profiles.Items)
		}
	})

	t.Run("Radar own registration read failure reports coverage gap and suppresses waiting", func(t *testing.T) {
		prevWait := sveltosDynamicSyncWait
		sveltosDynamicSyncWait = 25 * time.Millisecond
		t.Cleanup(func() { sveltosDynamicSyncWait = prevWait })

		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, cpSveltos)
		dyn.PrependReactor("list", "sveltosclusters", func(action ktesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: sveltos.ClusterGroup, Resource: "sveltosclusters"}, "", errors.New("sa forbidden"))
		})
		if err := k8s.InitTestDynamicResourceCache(dyn, apis); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(k8s.ResetTestDynamicState)
		dc := k8s.GetDynamicResourceCache()
		for _, gvr := range []schema.GroupVersionResource{cpGVR, sumGVR} {
			if err := dc.EnsureWatching(gvr); err != nil {
				t.Fatal(err)
			}
			dc.WaitForSync(gvr, 5*time.Second)
		}

		srv := New(Config{ListenAddress: "127.0.0.1"})
		t.Cleanup(srv.Stop)

		wOv := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=profiles", "", "", "same-origin")
		if wOv.Code != http.StatusOK {
			t.Fatalf("overview = %d %s", wOv.Code, wOv.Body.String())
		}
		var ov sveltos.Overview
		if err := json.Unmarshal(wOv.Body.Bytes(), &ov); err != nil {
			t.Fatal(err)
		}
		haltedFail := 0
		for _, p := range ov.Profiles.Items {
			if len(p.Delivery.RolloutHaltedBy) > 0 {
				haltedFail++
			}
		}
		if haltedFail != 0 || !ov.Partial {
			t.Fatalf("Radar registration failure overview: halted=%d partial=%v", haltedFail, ov.Partial)
		}
		if cov := ov.Coverage["sveltosclusters"]; cov == nil || cov.Status != resourceapi.CoveragePartial || len(cov.Gaps) == 0 || cov.Gaps[0].Code != readreason.RadarForbidden {
			t.Fatalf("overview coverage[sveltosclusters] = %+v, want radar_forbidden", cov)
		}

		wDet := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/canary-sc", "", "", "same-origin")
		var det sveltos.ProfileDetail
		if err := json.Unmarshal(wDet.Body.Bytes(), &det); err != nil {
			t.Fatal(err)
		}
		if det.Delivery.Counts.Waiting != 0 || len(det.Delivery.RolloutHaltedBy) != 0 || !det.Partial {
			t.Fatalf("detail with Radar registration failure = %+v", det)
		}
		if cov := det.Coverage["sveltosclusters"]; cov == nil || cov.Status != resourceapi.CoveragePartial || len(cov.Gaps) == 0 || cov.Gaps[0].Code != readreason.RadarForbidden {
			t.Fatalf("detail coverage[sveltosclusters] = %+v, want radar_forbidden", cov)
		}
	})

	t.Run("non-full rollout wave does not list registration kinds", func(t *testing.T) {
		nonFull := cpSveltos.DeepCopy()
		_ = unstructured.SetNestedField(nonFull.Object, int64(5), "spec", "maxUpdate")
		var listedSC atomic.Int32
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds, nonFull)
		dyn.PrependReactor("list", "sveltosclusters", func(action ktesting.Action) (bool, runtime.Object, error) {
			listedSC.Add(1)
			return false, nil, nil
		})
		if err := k8s.InitTestDynamicResourceCache(dyn, apis); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(k8s.ResetTestDynamicState)
		dc := k8s.GetDynamicResourceCache()
		for _, gvr := range []schema.GroupVersionResource{cpGVR, sumGVR} {
			if err := dc.EnsureWatching(gvr); err != nil {
				t.Fatal(err)
			}
			dc.WaitForSync(gvr, 5*time.Second)
		}
		srv := New(Config{ListenAddress: "127.0.0.1"})
		t.Cleanup(srv.Stop)

		w := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=profiles", "", "", "same-origin")
		if w.Code != http.StatusOK {
			t.Fatalf("non-full wave overview = %d %s", w.Code, w.Body.String())
		}
		if got := listedSC.Load(); got == 0 {
			t.Fatalf("non-full rollout wave listed sveltosclusters %d times, want >= 1 for registration recreation check", got)
		}
	})
}

func sveltosTargetingAPIResources() []k8s.APIResource {
	return append(SveltosTestAPIResources(),
		k8s.APIResource{
			Group: sveltos.ClusterGroup, Version: "v1beta1", Kind: "ClusterSet", Name: "clustersets",
			Namespaced: false, IsCRD: true, Verbs: []string{"get", "list", "watch"},
		},
		k8s.APIResource{
			Group: sveltos.ClusterGroup, Version: "v1beta1", Kind: "Set", Name: "sets",
			Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"},
		},
	)
}

func TestSveltosTargetingExplainAndNonTargeting(t *testing.T) {
	scA := cnpgObj(sveltos.ClusterGroup+"/v1beta1", "SveltosCluster", "fleet", "spoke-a", nil, map[string]any{"ready": true, "connectionStatus": "Healthy"})
	scA.SetLabels(map[string]string{"env": "demo"})
	scB := cnpgObj(sveltos.ClusterGroup+"/v1beta1", "SveltosCluster", "fleet", "spoke-b", nil, map[string]any{"ready": true, "connectionStatus": "Healthy"})
	scB.SetLabels(map[string]string{"env": "prod"})

	csTier1 := cnpgObj(sveltos.ClusterGroup+"/v1beta1", "ClusterSet", "", "tier-1", nil, map[string]any{
		"selectedClusterRefs": []any{
			map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
		},
	})
	setFleet := cnpgObj(sveltos.ClusterGroup+"/v1beta1", "Set", "fleet", "team-set", nil, map[string]any{
		"selectedClusterRefs": []any{
			map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-b"},
		},
	})

	// 1. Disagreement on spoke-a (selector matches env=demo, status has no matchingClusters)
	cpDisagree := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "z-disagree",
		map[string]any{"syncMode": "Continuous", "clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "demo"}}}, nil)
	cpDisagree.SetUID("uid-disagree")

	// 2. ClusterSet profile (selects spoke-a via tier-1, does not select spoke-b)
	cpSet := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "m-set-profile",
		map[string]any{"syncMode": "Continuous", "setRefs": []any{"tier-1"}},
		map[string]any{"matchingClusters": []any{
			map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
		}})
	cpSet.SetUID("uid-set")

	// 3. No-match profile on spoke-a (selector env=prod)
	cpNoMatch := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "a-prod-only",
		map[string]any{"syncMode": "Continuous", "clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "prod"}}}, nil)
	cpNoMatch.SetUID("uid-prod")

	// 4. Invalid selector profile -> unknown
	cpInvalid := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "b-invalid-sel",
		map[string]any{"syncMode": "Continuous", "clusterSelector": map[string]any{
			"matchExpressions": []any{map[string]any{"key": "env", "operator": "Gt", "values": []any{"1"}}},
		}}, nil)
	cpInvalid.SetUID("uid-invalid")

	// 5. Namespaced Profile referencing Set fleet/team-set
	profSet := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "Profile", "fleet", "ns-set-profile",
		map[string]any{"syncMode": "Continuous", "setRefs": []any{"team-set"}}, nil)
	profSet.SetUID("uid-ns-set")

	t.Run("local mode serves ?explain=, include=non-targeting ordering/paging/search, and advertises sveltosTargeting", func(t *testing.T) {
		addPackageNamespaces(t, "fleet")
		seedSyncedCNPGWorkspace(t, sveltosTargetingAPIResources(), scA, scB, csTier1, setFleet, cpDisagree, cpSet, cpNoMatch, cpInvalid, profSet)

		srv := New(Config{ListenAddress: "127.0.0.1"})
		t.Cleanup(srv.Stop)

		// Capability flag
		wCaps := serveSveltosGet(srv.Handler(), "/api/capabilities", "", "", "same-origin")
		if wCaps.Code != http.StatusOK {
			t.Fatalf("capabilities = %d %s", wCaps.Code, wCaps.Body.String())
		}
		var caps struct {
			Features struct {
				Sveltos bool `json:"sveltos"`
			} `json:"features"`
		}
		if err := json.Unmarshal(wCaps.Body.Bytes(), &caps); err != nil {
			t.Fatal(err)
		}
		if !caps.Features.Sveltos {
			t.Fatalf("expected features.sveltos=true, got %s", wCaps.Body.String())
		}

		// ?explain= on ClusterProfile with ClusterSet
		wExp := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/m-set-profile?explain=sveltos/fleet/spoke-a,sveltos/fleet/spoke-b", "", "", "same-origin")
		if wExp.Code != http.StatusOK {
			t.Fatalf("profile ?explain= = %d %s", wExp.Code, wExp.Body.String())
		}
		var pDet sveltos.ProfileDetail
		if err := json.Unmarshal(wExp.Body.Bytes(), &pDet); err != nil {
			t.Fatal(err)
		}
		if len(pDet.Targeting.Items) != 2 {
			t.Fatalf("targeting len = %d, want 2 (%+v)", len(pDet.Targeting.Items), pDet.Targeting.Items)
		}
		if pDet.Targeting.Items[0].Ref.Name != "spoke-a" || pDet.Targeting.Items[0].Verdict != sveltos.VerdictMatch || pDet.Targeting.Items[0].Recorded != sveltos.RecordedMatch {
			t.Fatalf("targeting[0] = %+v, want match/match on spoke-a", pDet.Targeting.Items[0])
		}
		if pDet.Targeting.Items[1].Ref.Name != "spoke-b" || pDet.Targeting.Items[1].Verdict != sveltos.VerdictNoMatch || !strings.Contains(pDet.Targeting.Items[1].Reason, "ClusterSet tier-1 did not select") {
			t.Fatalf("targeting[1] = %+v, want noMatch on spoke-b", pDet.Targeting.Items[1])
		}
		if pDet.Coverage["sveltosclusters"] == nil || pDet.Coverage["clustersets"] == nil {
			t.Fatalf("expected sveltosclusters & clustersets coverage, got %+v", pDet.Coverage)
		}

		// include=non-targeting ordering: disagreement (z-disagree), then unknown (b-invalid-sel), then noMatch (a-prod-only, ns-set-profile)
		wNT := serveSveltosGet(srv.Handler(), "/api/sveltos/clusters/sveltos/fleet/spoke-a?include=non-targeting&limit=2", "", "", "same-origin")
		if wNT.Code != http.StatusOK {
			t.Fatalf("cluster non-targeting = %d %s", wNT.Code, wNT.Body.String())
		}
		var cDet sveltos.ClusterDetail
		if err := json.Unmarshal(wNT.Body.Bytes(), &cDet); err != nil {
			t.Fatal(err)
		}
		if cDet.NonTargeting.Total != 4 || len(cDet.NonTargeting.Items) != 2 || (cDet.NonTargeting.NextCursor == "") || cDet.NonTargeting.NextCursor != "2" {
			t.Fatalf("non-targeting page1 = total:%d len:%d hasMore:%v next:%v", cDet.NonTargeting.Total, len(cDet.NonTargeting.Items), (cDet.NonTargeting.NextCursor != ""), cDet.NonTargeting.NextCursor)
		}
		if cDet.NonTargeting.Items[0].Profile.Name != "z-disagree" || !cDet.NonTargeting.Items[0].Explanation.Disagreement {
			t.Fatalf("expected disagreement first, got %+v", cDet.NonTargeting.Items[0])
		}
		if cDet.NonTargeting.Items[1].Profile.Name != "b-invalid-sel" || cDet.NonTargeting.Items[1].Explanation.Verdict != sveltos.VerdictUnknown {
			t.Fatalf("expected unknown second, got %+v", cDet.NonTargeting.Items[1])
		}

		// Page 2
		wNT2 := serveSveltosGet(srv.Handler(), "/api/sveltos/clusters/sveltos/fleet/spoke-a?include=non-targeting&offset=2&limit=2", "", "", "same-origin")
		var cDet2 sveltos.ClusterDetail
		if err := json.Unmarshal(wNT2.Body.Bytes(), &cDet2); err != nil {
			t.Fatal(err)
		}
		if len(cDet2.NonTargeting.Items) != 2 || (cDet2.NonTargeting.NextCursor != "") {
			t.Fatalf("non-targeting page2 = len:%d hasMore:%v", len(cDet2.NonTargeting.Items), (cDet2.NonTargeting.NextCursor != ""))
		}
		if cDet2.NonTargeting.Items[0].Profile.Name != "a-prod-only" || cDet2.NonTargeting.Items[1].Profile.Name != "ns-set-profile" {
			t.Fatalf("page2 names = [%s, %s], want [a-prod-only, ns-set-profile]", cDet2.NonTargeting.Items[0].Profile.Name, cDet2.NonTargeting.Items[1].Profile.Name)
		}

		// Search filter ?q=
		wQ := serveSveltosGet(srv.Handler(), "/api/sveltos/clusters/sveltos/fleet/spoke-a?include=non-targeting&q=ns-set", "", "", "same-origin")
		var cDetQ sveltos.ClusterDetail
		if err := json.Unmarshal(wQ.Body.Bytes(), &cDetQ); err != nil {
			t.Fatal(err)
		}
		if cDetQ.NonTargeting.Total != 1 || len(cDetQ.NonTargeting.Items) != 1 || cDetQ.NonTargeting.Items[0].Profile.Name != "ns-set-profile" {
			t.Fatalf("filtered non-targeting = %+v", cDetQ.NonTargeting.Items)
		}
	})

	t.Run("auth matrix: registration denied and sets denied yield unknown with coverage gaps, never noMatch", func(t *testing.T) {
		addPackageNamespaces(t, "fleet")
		seedSyncedCNPGWorkspace(t, sveltosTargetingAPIResources(), scA, scB, csTier1, setFleet, cpDisagree, cpSet, cpNoMatch, profSet)

		srv := newProxyAuthServer(t)

		// Caller can read ClusterProfile & Profile, has namespace visibility in fleet,
		// but is DENIED sveltosclusters, clustersets, and sets.
		deniedPerms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
		deniedPerms.SetCanI("get", sveltos.ConfigGroup, "clusterprofiles", "", true)
		deniedPerms.SetCanI("list", sveltos.ConfigGroup, "clusterprofiles", "", true)
		deniedPerms.SetCanI("get", sveltos.ConfigGroup, "profiles", "fleet", true)
		deniedPerms.SetCanI("list", sveltos.ConfigGroup, "profiles", "", false)
		deniedPerms.SetCanI("list", sveltos.ConfigGroup, "profiles", "fleet", true)
		deniedPerms.SetCanI("list", sveltos.ClusterGroup, "sveltosclusters", "", false)
		deniedPerms.SetCanI("list", sveltos.ClusterGroup, "sveltosclusters", "fleet", false)
		deniedPerms.SetCanI("list", sveltos.ClusterGroup, "clustersets", "", false)
		deniedPerms.SetCanI("list", sveltos.ClusterGroup, "sets", "", false)
		deniedPerms.SetCanI("list", sveltos.ClusterGroup, "sets", "fleet", false)
		srv.seedUserPerms("limited-targeting", nil, deniedPerms)

		// 1. Registration denied on selector-based ClusterProfile -> unknown + sveltosclusters user_forbidden gap.
		wRegDenied := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/a-prod-only?explain=sveltos/fleet/spoke-a", "limited-targeting", "", "same-origin")
		if wRegDenied.Code != http.StatusOK {
			t.Fatalf("reg denied = %d %s", wRegDenied.Code, wRegDenied.Body.String())
		}
		var dReg sveltos.ProfileDetail
		if err := json.Unmarshal(wRegDenied.Body.Bytes(), &dReg); err != nil {
			t.Fatal(err)
		}
		if len(dReg.Targeting.Items) != 1 || dReg.Targeting.Items[0].Verdict != sveltos.VerdictUnknown || !strings.Contains(dReg.Targeting.Items[0].Reason, "unreadable") {
			t.Fatalf("reg denied targeting = %+v, want unknown", dReg.Targeting)
		}
		if cov := dReg.Coverage["sveltosclusters"]; cov == nil || len(cov.Gaps) == 0 || cov.Gaps[0].Code != readreason.UserForbidden {
			t.Fatalf("reg denied coverage[sveltosclusters] = %+v, want user_forbidden", cov)
		}

		// 2. ClusterSets denied on ClusterProfile -> unknown + clustersets user_forbidden gap (never noMatch).
		wCSDenied := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/m-set-profile?explain=sveltos/fleet/spoke-b", "limited-targeting", "", "same-origin")
		if wCSDenied.Code != http.StatusOK {
			t.Fatalf("clustersets denied = %d %s", wCSDenied.Code, wCSDenied.Body.String())
		}
		var dCS sveltos.ProfileDetail
		if err := json.Unmarshal(wCSDenied.Body.Bytes(), &dCS); err != nil {
			t.Fatal(err)
		}
		if len(dCS.Targeting.Items) != 1 || dCS.Targeting.Items[0].Verdict != sveltos.VerdictUnknown || !strings.Contains(dCS.Targeting.Items[0].Reason, "Radar couldn't read ClusterSet tier-1") {
			t.Fatalf("clustersets denied targeting = %+v, want unknown", dCS.Targeting)
		}
		if cov := dCS.Coverage["clustersets"]; cov == nil || len(cov.Gaps) == 0 || cov.Gaps[0].Code != readreason.UserForbidden {
			t.Fatalf("clustersets denied coverage = %+v, want user_forbidden", cov)
		}

		// 3. Sets denied on namespaced Profile & on cluster include=non-targeting -> unknown + sets user_forbidden gap.
		wSetDenied := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/profiles/fleet/ns-set-profile?explain=sveltos/fleet/spoke-a", "limited-targeting", "", "same-origin")
		if wSetDenied.Code != http.StatusOK {
			t.Fatalf("sets denied = %d %s", wSetDenied.Code, wSetDenied.Body.String())
		}
		var dSet sveltos.ProfileDetail
		if err := json.Unmarshal(wSetDenied.Body.Bytes(), &dSet); err != nil {
			t.Fatal(err)
		}
		if len(dSet.Targeting.Items) != 1 || dSet.Targeting.Items[0].Verdict != sveltos.VerdictUnknown || !strings.Contains(dSet.Targeting.Items[0].Reason, "Radar couldn't read Set fleet/team-set") {
			t.Fatalf("sets denied targeting = %+v, want unknown", dSet.Targeting)
		}
		if cov := dSet.Coverage["sets"]; cov == nil || len(cov.Gaps) == 0 || cov.Gaps[0].Code != readreason.UserForbidden {
			t.Fatalf("sets denied coverage = %+v, want user_forbidden", cov)
		}

		wClusterNT := serveSveltosGet(srv.Handler(), "/api/sveltos/clusters/sveltos/fleet/spoke-a?include=non-targeting", "limited-targeting", "", "same-origin")
		if wClusterNT.Code != http.StatusOK {
			t.Fatalf("cluster non-targeting denied sets = %d %s", wClusterNT.Code, wClusterNT.Body.String())
		}
		var dCluster sveltos.ClusterDetail
		if err := json.Unmarshal(wClusterNT.Body.Bytes(), &dCluster); err != nil {
			t.Fatal(err)
		}
		if cov := dCluster.Coverage["sets"]; cov == nil || len(cov.Gaps) == 0 || cov.Gaps[0].Code != readreason.UserForbidden {
			t.Fatalf("cluster non-targeting coverage[sets] = %+v, want user_forbidden", cov)
		}
		if cov := dCluster.Coverage["sveltosclusters"]; cov == nil || len(cov.Gaps) == 0 || cov.Gaps[0].Code != readreason.UserForbidden {
			t.Fatalf("cluster non-targeting coverage[sveltosclusters] = %+v, want user_forbidden", cov)
		}
		// Page's own registration facts stay under namespace visibility, while
		// targeting explanations must withhold registration labels/readiness when
		// per-kind sveltosclusters access is denied.
		if !dCluster.Registration.Registered || dCluster.Registration.ConnectionStatus != "Healthy" {
			t.Fatalf("cluster detail registration facts = %+v, want registered/Healthy", dCluster.Registration)
		}
		ntWire, _ := json.Marshal(dCluster.NonTargeting.Items)
		if strings.Contains(string(ntWire), "env=demo") || strings.Contains(string(ntWire), "Cluster is ready") {
			t.Fatalf("non-targeting explanations leaked registration labels/readiness under denied sveltosclusters: %s", string(ntWire))
		}
		var foundNSProfile, foundDisagree *sveltos.ClusterProfileRow
		for i := range dCluster.NonTargeting.Items {
			switch dCluster.NonTargeting.Items[i].Profile.Name {
			case "ns-set-profile":
				foundNSProfile = &dCluster.NonTargeting.Items[i]
			case "z-disagree":
				foundDisagree = &dCluster.NonTargeting.Items[i]
			}
		}
		if foundNSProfile == nil || foundNSProfile.Explanation.Verdict != sveltos.VerdictUnknown {
			t.Fatalf("expected ns-set-profile verdict=unknown when sets denied, got %+v", foundNSProfile)
		}
		if foundDisagree == nil || foundDisagree.Explanation.Verdict != sveltos.VerdictUnknown || foundDisagree.Explanation.Disagreement {
			t.Fatalf("expected z-disagree verdict=unknown without disagreement when sveltosclusters denied, got %+v", foundDisagree)
		}

		// 4. Caller with get on ClusterProfile "base" and list clusterprofiles DENIED:
		// incomplete sibling read keeps dependsOn and verdict unknown (never a silent noMatch or disagreement).
		cpBase := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": "base", "uid": "uid-base"},
			"spec":       map[string]any{"clusterSelector": map[string]any{"matchLabels": map[string]any{"env": "prod"}}},
			"status": map[string]any{
				"matchingClusters": []any{
					map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "spoke-a"},
				},
			},
		}}
		seedSyncedCNPGWorkspace(t, sveltosTargetingAPIResources(), scA, cpBase)
		getOnlyPerms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
		getOnlyPerms.SetCanI("get", sveltos.ConfigGroup, "clusterprofiles", "", true)
		getOnlyPerms.SetCanI("list", sveltos.ConfigGroup, "clusterprofiles", "", false)
		getOnlyPerms.SetCanI("list", sveltos.ClusterGroup, "sveltosclusters", "", true)
		srv.seedUserPerms("get-only-base", nil, getOnlyPerms)

		wBase := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/base?explain=sveltos/fleet/spoke-a", "get-only-base", "", "same-origin")
		if wBase.Code != http.StatusOK {
			t.Fatalf("base ?explain= with list clusterprofiles denied = %d %s", wBase.Code, wBase.Body.String())
		}
		var dBase sveltos.ProfileDetail
		if err := json.Unmarshal(wBase.Body.Bytes(), &dBase); err != nil {
			t.Fatal(err)
		}
		if len(dBase.Targeting.Items) != 1 || dBase.Targeting.Items[0].Verdict != sveltos.VerdictUnknown || dBase.Targeting.Items[0].Disagreement {
			t.Fatalf("base targeting with denied sibling list = %+v, want unknown without disagreement", dBase.Targeting)
		}
		hasUnknownDep := false
		for _, c := range dBase.Targeting.Items[0].Checks.Items {
			if c.Kind == "dependsOn" && c.Result == sveltos.VerdictUnknown {
				hasUnknownDep = true
				break
			}
		}
		if !hasUnknownDep {
			t.Fatalf("expected unknown dependsOn check when sibling list denied, got %+v", dBase.Targeting.Items[0].Checks.Items)
		}
		if cov := dBase.Coverage["clusterprofiles"]; cov == nil || len(cov.Gaps) == 0 || cov.Gaps[0].Code != readreason.UserForbidden {
			t.Fatalf("base coverage[clusterprofiles] = %+v, want user_forbidden", cov)
		}
	})

	t.Run("explain budget with 10 targets x thousands of selector clauses returns 200", func(t *testing.T) {
		addPackageNamespaces(t, "fleet")
		exprs := make([]any, 0, 3000)
		for i := range 3000 {
			exprs = append(exprs, map[string]any{
				"key":      fmt.Sprintf("label.example.io/clause-%04d", i),
				"operator": "In",
				"values":   []any{fmt.Sprintf("val-%04d", i)},
			})
		}
		hugeCP := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": "huge-selector", "uid": "uid-huge-sel"},
			"spec":       map[string]any{"clusterSelector": map[string]any{"matchExpressions": exprs}},
		}}
		objs := []runtime.Object{hugeCP}
		explainParts := make([]string, 0, sveltos.MaxExplainTargets)
		for i := range sveltos.MaxExplainTargets {
			name := fmt.Sprintf("spoke-%02d", i)
			objs = append(objs, &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": sveltos.ClusterGroup + "/v1beta1",
				"kind":       "SveltosCluster",
				"metadata":   map[string]any{"name": name, "namespace": "fleet", "labels": map[string]any{"env": "demo"}},
				"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
			}})
			explainParts = append(explainParts, "sveltos/fleet/"+name)
		}
		seedSyncedCNPGWorkspace(t, sveltosTargetingAPIResources(), objs...)
		srv := New(Config{DevMode: true})
		t.Cleanup(srv.Stop)

		w := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/huge-selector?explain="+strings.Join(explainParts, ","), "", "", "same-origin")
		if w.Code != http.StatusOK {
			t.Fatalf("huge selector ?explain= = %d %s", w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), `"checks":null`) {
			t.Fatalf("response serialized checks:null")
		}
		var det sveltos.ProfileDetail
		if err := json.Unmarshal(w.Body.Bytes(), &det); err != nil {
			t.Fatal(err)
		}
		if det.Targeting.Total != sveltos.MaxExplainTargets || !det.Targeting.Truncated() {
			t.Fatalf("got targetingTotal=%d truncated=%v, want %d/true", det.Targeting.Total, det.Targeting.Truncated(), sveltos.MaxExplainTargets)
		}
	})

	t.Run("include=explain-candidates excludes page-two recorded targets without ClusterSummary, Secret, or absent-CAPI reads", func(t *testing.T) {
		addPackageNamespaces(t, "fleet")
		matching := make([]any, 0, 100)
		objs := make([]runtime.Object, 0, 103)
		for i := range 100 {
			name := fmt.Sprintf("spoke-%03d", i)
			matching = append(matching, map[string]any{
				"apiVersion": sveltos.ClusterGroup + "/v1beta1",
				"kind":       "SveltosCluster",
				"namespace":  "fleet",
				"name":       name,
			})
			objs = append(objs, &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": sveltos.ClusterGroup + "/v1beta1",
				"kind":       "SveltosCluster",
				"metadata":   map[string]any{"name": name, "namespace": "fleet"},
				"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
			}})
		}
		for _, extra := range []string{"cand-alpha", "cand-beta"} {
			objs = append(objs, &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": sveltos.ClusterGroup + "/v1beta1",
				"kind":       "SveltosCluster",
				"metadata":   map[string]any{"name": extra, "namespace": "fleet"},
				"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
			}})
		}
		wideCP := &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ConfigGroup + "/v1beta1",
			"kind":       "ClusterProfile",
			"metadata":   map[string]any{"name": "wide-cp", "uid": "uid-wide-cp"},
			"spec":       map[string]any{"syncMode": "Continuous"},
			"status":     map[string]any{"matchingClusters": matching},
		}}
		objs = append(objs, wideCP)
		seedSyncedCNPGWorkspace(t, sveltosTargetingAPIResources(), objs...)

		secretReads := 0
		clusterSummarySARs := 0
		capiSARs := 0
		client := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.Path, "/secrets") {
				secretReads++
			}
			if strings.Contains(req.URL.Path, "/selfsubjectaccessreviews") {
				bodyBytes, _ := io.ReadAll(req.Body)
				body := string(bodyBytes)
				if strings.Contains(body, `"clustersummaries"`) {
					clusterSummarySARs++
				}
				if strings.Contains(body, sveltos.CAPIGroup) {
					capiSARs++
				}
				return jsonHTTPResponse(http.StatusCreated, `{"apiVersion":"authorization.k8s.io/v1","kind":"SelfSubjectAccessReview","status":{"allowed":false}}`), nil
			}
			return jsonHTTPResponse(http.StatusOK, `{"items":[]}`), nil
		})
		prevClient := k8s.SetTestClient(client)
		t.Cleanup(func() { k8s.SetTestClient(prevClient) })

		srv := newProxyAuthServer(t)
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
		perms.SetCanI("get", sveltos.ConfigGroup, "clusterprofiles", "", true)
		perms.SetCanI("list", sveltos.ClusterGroup, "sveltosclusters", "", false)
		perms.SetCanI("list", sveltos.ClusterGroup, "sveltosclusters", "fleet", true)
		srv.seedUserPerms("cand-reader", nil, perms)

		w := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/wide-cp?include=explain-candidates&limit=1", "cand-reader", "", "same-origin")
		if w.Code != http.StatusOK {
			t.Fatalf("explain-candidates = %d %s", w.Code, w.Body.String())
		}
		if secretReads != 0 {
			t.Fatalf("explain-candidates performed %d Secret reads, want 0", secretReads)
		}
		if clusterSummarySARs != 0 {
			t.Fatalf("explain-candidates performed %d ClusterSummary SARs, want 0", clusterSummarySARs)
		}
		if capiSARs != 0 {
			t.Fatalf("explain-candidates performed %d CAPI SARs when CAPI is not installed, want 0", capiSARs)
		}
		var det sveltos.ProfileDetail
		if err := json.Unmarshal(w.Body.Bytes(), &det); err != nil {
			t.Fatal(err)
		}
		if len(det.Targets.Items) != 0 || det.Targets.Total != 0 || det.Coverage["clustersummaries"] != nil {
			t.Fatalf("explain-candidates should skip ClusterSummary/delivery detail, got targets=%d/%d cov=%+v",
				len(det.Targets.Items), det.Targets.Total, det.Coverage)
		}
		if det.ExplainCandidates.Total != 2 || !det.ExplainCandidates.Truncated() || len(det.ExplainCandidates.Items) != 1 || det.ExplainCandidates.Items[0].Name != "cand-alpha" {
			t.Fatalf("explainCandidates(limit=1) = %+v (total=%d trunc=%v), want [cand-alpha] total=2 trunc=true",
				det.ExplainCandidates.Items, det.ExplainCandidates.Total, det.ExplainCandidates.Truncated())
		}
		// Search filter ?q= filters candidates server-side.
		wQ := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/wide-cp?include=explain-candidates&q=beta&limit=50", "cand-reader", "", "same-origin")
		var detQ sveltos.ProfileDetail
		if err := json.Unmarshal(wQ.Body.Bytes(), &detQ); err != nil {
			t.Fatal(err)
		}
		if detQ.ExplainCandidates.Total != 1 || len(detQ.ExplainCandidates.Items) != 1 || detQ.ExplainCandidates.Items[0].Name != "cand-beta" {
			t.Fatalf("filtered explainCandidates = %+v", detQ.ExplainCandidates.Items)
		}
	})
}

func TestSveltosRolloutEvidenceParityAcrossProfileAndClusterPages(t *testing.T) {
	makeCluster := func(ns, name string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": sveltos.ClusterGroup + "/v1beta1",
			"kind":       "SveltosCluster",
			"metadata":   map[string]any{"name": name, "namespace": ns, "uid": ns + "-" + name},
			"status":     map[string]any{"ready": true, "connectionStatus": "Healthy"},
		}}
	}

	rolloutCP := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "rollout-app", "uid": "cp-rollout"},
		"spec": map[string]any{
			"syncMode":  "Continuous",
			"maxUpdate": int64(1),
			"policyRefs": []any{
				map[string]any{"kind": "ConfigMap", "namespace": "default", "name": "cfg"},
			},
		},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "canary", "name": "a", "uid": "canary-a"},
				map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "production", "name": "b", "uid": "production-b"},
			},
			"updatingClusters": map[string]any{
				"clusters": []any{
					map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "canary", "name": "a", "uid": "canary-a"},
				},
			},
		},
	}}

	sumA := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterSummary",
		"metadata": map[string]any{
			"name":      "rollout-app-sveltos-a",
			"namespace": "canary",
			"ownerReferences": []any{
				map[string]any{"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "rollout-app", "uid": "cp-rollout"},
			},
		},
		"spec": map[string]any{
			"clusterNamespace":   "canary",
			"clusterName":        "a",
			"clusterType":        "Sveltos",
			"clusterProfileSpec": rolloutCP.Object["spec"],
		},
		"status": map[string]any{
			"featureSummaries": []any{
				map[string]any{"featureID": "Resources", "status": "Failed", "failureMessage": "apply error"},
			},
		},
	}}

	seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(),
		rolloutCP, sumA, makeCluster("canary", "a"), makeCluster("production", "b"),
	)

	srv := newProxyAuthServer(t)

	// Full-access caller: profile page and cluster page agree on Waiting + halted reason.
	fullPerms := &auth.UserPermissions{AllowedNamespaces: []string{"canary", "production"}}
	fullPerms.SetCanI("list", sveltos.ConfigGroup, "clusterprofiles", "", true)
	fullPerms.SetCanI("get", sveltos.ConfigGroup, "clusterprofiles", "", true)
	fullPerms.SetCanI("list", sveltos.ConfigGroup, "profiles", "", true)
	fullPerms.SetCanI("list", sveltos.ClusterGroup, "sveltosclusters", "", true)
	fullPerms.SetCanI("get", sveltos.ClusterGroup, "sveltosclusters", "production", true)
	srv.seedUserPerms("full-viewer", nil, fullPerms)

	wProf := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/rollout-app", "full-viewer", "", "same-origin")
	if wProf.Code != http.StatusOK {
		t.Fatalf("profile detail = %d %s", wProf.Code, wProf.Body.String())
	}
	var profDet sveltos.ProfileDetail
	if err := json.Unmarshal(wProf.Body.Bytes(), &profDet); err != nil {
		t.Fatal(err)
	}
	var profB *sveltos.TargetDetail
	for i := range profDet.Targets.Items {
		if profDet.Targets.Items[i].Ref.Namespace == "production" && profDet.Targets.Items[i].Ref.Name == "b" {
			profB = &profDet.Targets.Items[i]
		}
	}
	if profB == nil || profB.State != sveltos.StateWaiting || profB.RolloutPosition != sveltos.RolloutWaiting {
		t.Fatalf("profile page target b = %+v, want waiting", profB)
	}

	wCluster := serveSveltosGet(srv.Handler(), "/api/sveltos/clusters/sveltos/production/b", "full-viewer", "", "same-origin")
	if wCluster.Code != http.StatusOK {
		t.Fatalf("cluster detail = %d %s", wCluster.Code, wCluster.Body.String())
	}
	var clusterDet sveltos.ClusterDetail
	if err := json.Unmarshal(wCluster.Body.Bytes(), &clusterDet); err != nil {
		t.Fatal(err)
	}
	if len(clusterDet.Profiles.Items) != 1 {
		t.Fatalf("cluster detail profiles = %+v, want 1", clusterDet.Profiles.Items)
	}
	gotB := clusterDet.Profiles.Items[0]
	if gotB.Delivery.State != profB.State || gotB.Delivery.RolloutPosition != profB.RolloutPosition || gotB.Delivery.Reason != profB.Reason {
		t.Fatalf("profile page (%s/%s/%q) != cluster page (%s/%s/%q)",
			profB.State, profB.RolloutPosition, profB.Reason,
			gotB.Delivery.State, gotB.Delivery.RolloutPosition, gotB.Delivery.Reason)
	}

	// Production-only caller (denied canary wave namespace): must not infer
	// waiting or leak the hidden canary wave holder.
	prodOnlyPerms := &auth.UserPermissions{AllowedNamespaces: []string{"production"}}
	prodOnlyPerms.SetCanI("list", sveltos.ConfigGroup, "clusterprofiles", "", true)
	prodOnlyPerms.SetCanI("get", sveltos.ConfigGroup, "clusterprofiles", "", true)
	prodOnlyPerms.SetCanI("list", sveltos.ConfigGroup, "profiles", "", false)
	prodOnlyPerms.SetCanI("list", sveltos.ConfigGroup, "profiles", "production", true)
	prodOnlyPerms.SetCanI("list", sveltos.ClusterGroup, "sveltosclusters", "", false)
	prodOnlyPerms.SetCanI("list", sveltos.ClusterGroup, "sveltosclusters", "production", true)
	prodOnlyPerms.SetCanI("get", sveltos.ClusterGroup, "sveltosclusters", "production", true)
	srv.seedUserPerms("prod-viewer", nil, prodOnlyPerms)

	wClusterDenied := serveSveltosGet(srv.Handler(), "/api/sveltos/clusters/sveltos/production/b", "prod-viewer", "", "same-origin")
	if wClusterDenied.Code != http.StatusOK {
		t.Fatalf("prod-viewer cluster detail = %d %s", wClusterDenied.Code, wClusterDenied.Body.String())
	}
	var clusterDenied sveltos.ClusterDetail
	if err := json.Unmarshal(wClusterDenied.Body.Bytes(), &clusterDenied); err != nil {
		t.Fatal(err)
	}
	if len(clusterDenied.Profiles.Items) != 1 {
		t.Fatalf("prod-viewer cluster profiles = %+v, want 1", clusterDenied.Profiles.Items)
	}
	deniedB := clusterDenied.Profiles.Items[0]
	if deniedB.Delivery.State != sveltos.StateNotStarted || deniedB.Delivery.RolloutPosition != "" || strings.Contains(deniedB.Delivery.Reason, "canary") {
		t.Fatalf("denied wave caller got %+v, want notStarted without rollout position or canary leakage", deniedB)
	}
}

func TestResolveSveltosDestinationWorkloadIdentityCASecretRef(t *testing.T) {
	caPEM := sealingKeyPEM(t, time.Unix(0, 0))
	block, _ := pem.Decode(caPEM)
	if block == nil {
		t.Fatal("missing certificate PEM")
	}
	wantFP := fmt.Sprintf("sha256:%x", sha256.Sum256(block.Bytes))
	const endpoint = "https://eks.example.com:6443"

	key := sveltos.TargetKey{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "eks-a"}
	makeWI := func(caSecretName string, insecure bool) sveltos.DestinationTarget {
		wi := map[string]any{"endpoint": endpoint}
		if caSecretName != "" {
			wi["caSecretRef"] = map[string]any{"name": caSecretName}
		}
		if insecure {
			wi["insecureSkipTLSVerify"] = true
		}
		return sveltos.RegistrationDestinationTarget(cnpgObj("lib.projectsveltos.io/v1beta1", "SveltosCluster", "fleet", "eks-a", map[string]any{
			"workloadIdentity": wi,
		}, nil))
	}

	t.Run("reads ca.crt from spec.workloadIdentity.caSecretRef", func(t *testing.T) {
		client := fake.NewSimpleClientset(&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: "fleet", Name: "eks-a-sveltos-ca"},
			Data:       map[string][]byte{"ca.crt": caPEM},
		})
		got := resolveSveltosDestination(t.Context(), func(ctx context.Context, ns, name string) (*corev1.Secret, error) {
			return client.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
		}, key, makeWI("eks-a-sveltos-ca", false))
		if got.Server != endpoint || got.UnresolvedReason != "" || !slices.Equal(got.CAFingerprints, []string{wantFP}) {
			t.Fatalf("workloadIdentity caSecretRef = %+v, want server=%q ca=%q", got, endpoint, wantFP)
		}
	})

	t.Run("missing or forbidden caSecretRef keeps sanitized server without CA fingerprints", func(t *testing.T) {
		client := fake.NewSimpleClientset()
		got := resolveSveltosDestination(t.Context(), func(ctx context.Context, ns, name string) (*corev1.Secret, error) {
			return client.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
		}, key, makeWI("eks-a-sveltos-ca", false))
		if got.Server != endpoint || got.UnresolvedReason != "" || len(got.CAFingerprints) != 0 {
			t.Fatalf("missing caSecretRef = %+v, want server=%q with no CA fingerprints", got, endpoint)
		}
	})

	t.Run("rbac.secretAccess=none blocks caSecretRef read", func(t *testing.T) {
		previous := k8s.ForceDisableSecretCollection
		t.Cleanup(func() { k8s.ForceDisableSecretCollection = previous })
		k8s.ForceDisableSecretCollection = true

		secretReads := 0
		got := resolveSveltosDestination(t.Context(), func(ctx context.Context, ns, name string) (*corev1.Secret, error) {
			secretReads++
			return nil, nil
		}, key, makeWI("eks-a-sveltos-ca", false))
		if secretReads != 0 || got.Server != endpoint || len(got.CAFingerprints) != 0 {
			t.Fatalf("blocked secret collection: reads=%d dest=%+v", secretReads, got)
		}
	})

	t.Run("insecureSkipTLSVerify skips caSecretRef read", func(t *testing.T) {
		secretReads := 0
		got := resolveSveltosDestination(t.Context(), func(ctx context.Context, ns, name string) (*corev1.Secret, error) {
			secretReads++
			return nil, nil
		}, key, makeWI("eks-a-sveltos-ca", true))
		if secretReads != 0 || got.Server != endpoint || len(got.CAFingerprints) != 0 {
			t.Fatalf("insecure workloadIdentity: reads=%d dest=%+v", secretReads, got)
		}
	})

	t.Run("overview include=destinations reads caSecretRef through Radar secret access", func(t *testing.T) {
		caSecret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Namespace: "fleet", Name: "eks-a-sveltos-ca"},
			Data:       map[string][]byte{"ca.crt": caPEM},
		}
		k8s.ResetResourceCache()
		if err := k8s.InitTestResourceCache(fake.NewClientset(caSecret)); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			k8s.ResetResourceCache()
			_ = k8s.InitTestResourceCache(testFakeClient)
		})

		seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(),
			cnpgObj("lib.projectsveltos.io/v1beta1", "SveltosCluster", "fleet", "eks-a", map[string]any{
				"workloadIdentity": map[string]any{
					"endpoint":    endpoint,
					"caSecretRef": map[string]any{"name": "eks-a-sveltos-ca"},
				},
			}, nil),
			cnpgObj("lib.projectsveltos.io/v1beta1", "SveltosCluster", "fleet", "eks-insecure", map[string]any{
				"workloadIdentity": map[string]any{
					"endpoint":              endpoint,
					"caSecretRef":           map[string]any{"name": "eks-a-sveltos-ca"},
					"insecureSkipTLSVerify": true,
				},
			}, nil),
		)
		srv := New(Config{ListenAddress: "127.0.0.1"})
		t.Cleanup(srv.Stop)
		w := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=destinations", "", "", "same-origin")
		if w.Code != http.StatusOK {
			t.Fatalf("overview status = %d %s", w.Code, w.Body.String())
		}
		var ov sveltos.Overview
		if err := json.Unmarshal(w.Body.Bytes(), &ov); err != nil {
			t.Fatal(err)
		}
		byName := map[string]*sveltos.DestinationIdentity{}
		for _, reg := range ov.Registrations.Items {
			byName[reg.Ref.Name] = reg.Destination
		}
		if dest := byName["eks-a"]; dest == nil || dest.Server != endpoint || dest.IdentitySource != "workloadIdentity" || !slices.Equal(dest.CAFingerprints, []string{wantFP}) {
			t.Fatalf("eks-a destination = %+v, want server=%q ca=%q", dest, endpoint, wantFP)
		}
		if dest := byName["eks-insecure"]; dest == nil || dest.Server != endpoint || dest.IdentitySource != "workloadIdentity" || len(dest.CAFingerprints) != 0 {
			t.Fatalf("eks-insecure destination = %+v, want server=%q with no CA fingerprints", dest, endpoint)
		}
	})
}

func TestSveltosProfileDetailIncludeEvidenceDoesNotStarveRolloutBudget(t *testing.T) {
	// Wide continuous ClusterProfile across 40 namespaces: cold per-namespace SARs for
	// summaries (40) + rollout registrations (40) + configurations (40) exceed the 64-SAR
	// budget. Configurations must run strictly after rollout registrations so adding
	// include=evidence cannot flip confirmed rollout positions to unknown.
	const nsCount = 30
	namespaces := make([]string, nsCount)
	nsObjs := make([]runtime.Object, nsCount)
	matching := make([]any, nsCount)
	dynObjs := make([]runtime.Object, 0, nsCount*3+1)
	for i := range nsCount {
		ns := fmt.Sprintf("ns-%02d", i)
		namespaces[i] = ns
		nsObjs[i] = &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}
		name := fmt.Sprintf("spoke-%02d", i)
		ref := map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": ns, "name": name, "uid": "uid-" + name}
		matching[i] = ref
		dynObjs = append(dynObjs,
			cnpgObj(sveltos.ClusterGroup+"/v1beta1", "SveltosCluster", ns, name, nil, map[string]any{"ready": true}),
			cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterConfiguration", ns, "sveltos--"+name, nil, nil),
		)
	}
	cp := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "wide-rollout",
		map[string]any{"syncMode": "Continuous", "maxUpdate": int64(1)},
		map[string]any{
			"matchingClusters": matching,
			"updatingClusters": map[string]any{"clusters": []any{matching[0]}},
		},
	)
	cp.SetUID("cp-wide-1")
	sum0 := cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterSummary", "ns-00", "wide-rollout-sveltos-spoke-00",
		map[string]any{"clusterNamespace": "ns-00", "clusterName": "spoke-00", "clusterType": "Sveltos"},
		map[string]any{"featureSummaries": []any{map[string]any{"featureID": "Resources", "status": "Provisioning"}}},
	)
	sum0.SetOwnerReferences([]metav1.OwnerReference{{
		APIVersion: sveltos.ConfigGroup + "/v1beta1", Kind: "ClusterProfile", Name: "wide-rollout", UID: "cp-wide-1",
	}})
	dynObjs = append(dynObjs, cp, sum0)

	newSARClient := func() *kubernetes.Clientset {
		rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
			if req.Method == http.MethodPost && strings.Contains(req.URL.Path, "subjectaccessreviews") {
				var sar authorizationv1.SubjectAccessReview
				_ = json.NewDecoder(req.Body).Decode(&sar)
				ra := sar.Spec.ResourceAttributes
				allowed := true
				if ra != nil && ra.Namespace == "" && ra.Resource != "clusterprofiles" && ra.Resource != "pods" {
					allowed = false
				}
				// Make summaries/registrations slower than configurations to prove staging (not timing) enforces priority.
				if ra != nil && ra.Resource != "clusterconfigurations" && ra.Namespace != "" {
					time.Sleep(time.Millisecond)
				}
				sar.Status.Allowed = allowed
				body, _ := json.Marshal(sar)
				return &http.Response{
					StatusCode: http.StatusCreated,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(string(body))),
				}, nil
			}
			return &http.Response{StatusCode: http.StatusNotFound, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		})
		cs, err := kubernetes.NewForConfig(&rest.Config{Host: "http://in-memory.test", Transport: rt})
		if err != nil {
			t.Fatal(err)
		}
		return cs
	}

	run := func(path string) sveltos.ProfileDetail {
		prevClient := k8s.SetTestClient(newSARClient())
		t.Cleanup(func() { k8s.SetTestClient(prevClient) })
		if err := k8s.InitTestResourceCache(fake.NewClientset(nsObjs...)); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			k8s.ResetResourceCache()
			_ = k8s.InitTestResourceCache(testFakeClient)
		})
		seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(), dynObjs...)
		srv := New(Config{
			ListenAddress: "127.0.0.1",
			AuthConfig:    auth.Config{Mode: "proxy", UserHeader: "X-Forwarded-User"},
		})
		t.Cleanup(srv.Stop)
		srv.permCache = auth.NewPermissionCache().WithConnectionKey(currentPermissionConnection)
		w := serveSveltosGet(srv.Handler(), path, "wide-viewer", "", "same-origin")
		if w.Code != http.StatusOK {
			t.Fatalf("%s status = %d %s", path, w.Code, w.Body.String())
		}
		var detail sveltos.ProfileDetail
		if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil {
			t.Fatal(err)
		}
		return detail
	}

	withoutEv := run("/api/sveltos/profiles/clusterprofiles/_/wide-rollout")
	withEv := run("/api/sveltos/profiles/clusterprofiles/_/wide-rollout?include=evidence")

	if withoutEv.StateCounts[sveltos.StateWaiting] == 0 || withEv.StateCounts[sveltos.StateWaiting] != withoutEv.StateCounts[sveltos.StateWaiting] {
		t.Fatalf("include=evidence starved rollout waiting count: without=%+v with=%+v", withoutEv.StateCounts, withEv.StateCounts)
	}
	if withEv.StateCounts[sveltos.StateUnknown] != withoutEv.StateCounts[sveltos.StateUnknown] {
		t.Fatalf("include=evidence increased unknown count: without=%+v with=%+v", withoutEv.StateCounts, withEv.StateCounts)
	}
}

func TestSveltosClusterDetailNoPhantomRegistrationBudgetAndJoinPinAccounting(t *testing.T) {
	t.Run("cluster detail does not charge exact registration get SAR under namespace visibility", func(t *testing.T) {
		sc := cnpgObj(sveltos.ClusterGroup+"/v1beta1", "SveltosCluster", "fleet", "spoke-a", nil, map[string]any{"ready": true})
		seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(), sc)
		srv := New(Config{
			ListenAddress: "127.0.0.1",
			AuthConfig:    auth.Config{Mode: "proxy", UserHeader: "X-Forwarded-User"},
		})
		t.Cleanup(srv.Stop)

		perms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
		perms.SetCanI("list", sveltos.ConfigGroup, "clusterprofiles", "", false)
		perms.SetCanI("list", sveltos.ConfigGroup, "profiles", "fleet", true)
		perms.SetCanI("list", sveltos.ConfigGroup, "clustersummaries", "fleet", true)
		srv.seedUserPerms("ns-reg-user", nil, perms)

		budget := readscope.NewAccessBudget(readscope.MaxAccessChecks)
		req := httptest.NewRequest(http.MethodGet, "/api/sveltos/clusters/sveltos/fleet/spoke-a", nil)
		req.Header.Set("X-Forwarded-User", "ns-reg-user")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req = withRequestAccessBudget(req, budget)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("cluster detail status = %d %s", rec.Code, rec.Body.String())
		}
		if p := srv.permCache.Get("ns-reg-user", nil); p != nil {
			if _, cached := p.CanI("get", sveltos.ClusterGroup, "sveltosclusters", "fleet"); cached {
				t.Fatalf("cluster detail unexpectedly populated exact sveltosclusters get cache entry")
			}
		}
	})
}

func TestSveltosOrdinaryProfileReadsGuardRecreatedRegistrationAndManagersRedactsError(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}}))
	regB := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata": map[string]any{
			"namespace": "fleet", "name": "prod", "uid": "uid-B",
			"creationTimestamp": "2026-12-08T12:00:00Z",
		},
		"status": map[string]any{"ready": true, "connectionStatus": "Healthy"},
	}}
	cp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "app", "uid": "cp-1", "creationTimestamp": "2026-12-08T09:00:00Z"},
		"spec": map[string]any{
			"syncMode": "Continuous",
			"helmCharts": []any{map[string]any{
				"releaseNamespace": "apps", "releaseName": "api", "chartName": "api",
			}},
		},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "prod", "uid": "uid-B"},
			},
		},
	}}
	sumA := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterSummary",
		"metadata": map[string]any{
			"namespace": "fleet", "name": "app-sveltos-prod", "uid": "sum-1",
			"creationTimestamp": "2026-12-08T10:00:00Z",
			"ownerReferences": []any{map[string]any{
				"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "app", "uid": "cp-1",
			}},
		},
		"spec": map[string]any{
			"clusterNamespace": "fleet", "clusterName": "prod", "clusterType": "Sveltos",
			"clusterProfileSpec": map[string]any{
				"syncMode": "Continuous",
				"helmCharts": []any{map[string]any{
					"releaseNamespace": "apps", "releaseName": "api", "chartName": "api",
				}},
			},
		},
		"status": map[string]any{
			"featureSummaries": []any{
				map[string]any{"featureID": "Helm", "status": "Provisioned", "lastAppliedTime": "2026-12-08T10:05:00Z"},
			},
			"helmReleaseSummaries": []any{
				map[string]any{"releaseNamespace": "apps", "releaseName": "api", "status": "Managing", "failureMessage": "upgrade failed: password=top-secret-password"},
			},
		},
	}}
	seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(), cp, sumA, regB)

	srv := New(Config{ListenAddress: "127.0.0.1"})
	t.Cleanup(srv.Stop)

	wOv := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=profiles", "", "", "same-origin")
	if wOv.Code != http.StatusOK {
		t.Fatalf("overview?include=profiles = %d %s", wOv.Code, wOv.Body.String())
	}
	var ov sveltos.Overview
	if err := json.Unmarshal(wOv.Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	if len(ov.Profiles.Items) != 1 || ov.Profiles.Items[0].Delivery.Counts.Delivered != 0 || !ov.Profiles.Items[0].Partial {
		t.Fatalf("overview?include=profiles must gate recreated registration: %+v", ov.Profiles.Items)
	}

	wDet := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/app", "", "", "same-origin")
	if wDet.Code != http.StatusOK {
		t.Fatalf("profile detail = %d %s", wDet.Code, wDet.Body.String())
	}
	var det sveltos.ProfileDetail
	if err := json.Unmarshal(wDet.Body.Bytes(), &det); err != nil {
		t.Fatal(err)
	}
	if len(det.Targets.Items) != 1 || det.Targets.Items[0].State == sveltos.StateDelivered || !det.Targets.Items[0].Historical {
		t.Fatalf("ordinary profile detail must gate recreated registration: %+v", det.Targets.Items)
	}

	wMgr := serveSveltosGet(srv.Handler(), "/api/sveltos/managers?kind=HelmRelease&group=helm.sh&namespace=apps&name=api&target=sveltos/fleet/prod", "", "", "same-origin")
	if wMgr.Code != http.StatusOK {
		t.Fatalf("managers = %d %s", wMgr.Code, wMgr.Body.String())
	}
	if strings.Contains(wMgr.Body.String(), "top-secret-password") {
		t.Fatalf("GET /api/sveltos/managers leaked raw credential: %s", wMgr.Body.String())
	}
	var mgrResp sveltos.ManagersResponse
	if err := json.Unmarshal(wMgr.Body.Bytes(), &mgrResp); err != nil {
		t.Fatal(err)
	}
	if len(mgrResp.Managers) != 0 || !mgrResp.Partial {
		t.Fatalf("managers on recreated registration = %+v, want empty managers + partial=true", mgrResp)
	}
}

func TestSveltosDerivedRESTRedactsCredentialsAndManagersGuardsUnreadableRegistration(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "fleet"}}))
	reg := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ClusterGroup + "/v1beta1",
		"kind":       "SveltosCluster",
		"metadata": map[string]any{
			"namespace": "fleet", "name": "prod", "uid": "uid-cur",
			"creationTimestamp": "2026-12-08T09:00:00Z",
		},
		"status": map[string]any{"ready": true, "connectionStatus": "Healthy"},
	}}
	cp := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterProfile",
		"metadata":   map[string]any{"name": "app", "uid": "cp-1", "creationTimestamp": "2026-12-08T09:00:00Z"},
		"spec": map[string]any{
			"syncMode": "Continuous",
			"helmCharts": []any{map[string]any{
				"releaseNamespace": "apps", "releaseName": "api", "chartName": "api",
			}},
		},
		"status": map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": sveltos.ClusterGroup + "/v1beta1", "kind": "SveltosCluster", "namespace": "fleet", "name": "prod", "uid": "uid-cur"},
			},
		},
	}}
	sum := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": sveltos.ConfigGroup + "/v1beta1",
		"kind":       "ClusterSummary",
		"metadata": map[string]any{
			"namespace": "fleet", "name": "app-sveltos-prod", "uid": "sum-1",
			"creationTimestamp": "2026-12-08T10:00:00Z",
			"ownerReferences": []any{map[string]any{
				"apiVersion": sveltos.ConfigGroup + "/v1beta1", "kind": "ClusterProfile", "name": "app", "uid": "cp-1",
			}},
		},
		"spec": map[string]any{
			"clusterNamespace": "fleet", "clusterName": "prod", "clusterType": "Sveltos",
			"clusterProfileSpec": map[string]any{
				"syncMode": "Continuous",
				"helmCharts": []any{map[string]any{
					"releaseNamespace": "apps", "releaseName": "api", "chartName": "api",
				}},
			},
		},
		"status": map[string]any{
			"featureSummaries": []any{
				map[string]any{"featureID": "Helm", "status": "Provisioned", "lastAppliedTime": "2026-12-08T10:05:00Z"},
			},
			"helmReleaseSummaries": []any{
				map[string]any{"releaseNamespace": "apps", "releaseName": "api", "status": "Managing", "failureMessage": "upgrade failed: password=top-secret-password"},
			},
		},
	}}
	seedSyncedCNPGWorkspace(t, SveltosTestAPIResources(), cp, sum, reg)

	srv := New(Config{ListenAddress: "127.0.0.1"})
	t.Cleanup(srv.Stop)

	postReq := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/sveltos/overview",
		strings.NewReader(`{"include":["profiles"],"targets":["sveltos/fleet/prod"]}`))
	postReq.Header.Set("Content-Type", "application/json")
	postReq.Header.Set("Sec-Fetch-Site", "same-origin")
	wPost := httptest.NewRecorder()
	srv.Handler().ServeHTTP(wPost, postReq)

	checks := []struct {
		name string
		w    *httptest.ResponseRecorder
	}{
		{"GET overview", serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=profiles", "", "", "same-origin")},
		{"POST overview", wPost},
		{"profile detail", serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/app", "", "", "same-origin")},
		{"cluster detail", serveSveltosGet(srv.Handler(), "/api/sveltos/clusters/sveltos/fleet/prod", "", "", "same-origin")},
		{"managers", serveSveltosGet(srv.Handler(), "/api/sveltos/managers?kind=HelmRelease&group=helm.sh&namespace=apps&name=api&target=sveltos/fleet/prod", "", "", "same-origin")},
	}
	for _, tc := range checks {
		if tc.w.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", tc.name, tc.w.Code, tc.w.Body.String())
		}
		body := tc.w.Body.String()
		if strings.Contains(body, "top-secret-password") {
			t.Fatalf("%s leaked raw credential: %s", tc.name, body)
		}
		if !strings.Contains(body, "[REDACTED]") {
			t.Fatalf("%s missing redacted diagnostic marker: %s", tc.name, body)
		}
	}

	// Managers with denied SveltosCluster read withholds match and preserves partial coverage.
	authSrv := newProxyAuthServer(t)
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"fleet"}}
	perms.SetCanI("list", sveltos.ConfigGroup, "clusterprofiles", "", true)
	perms.SetCanI("list", sveltos.ConfigGroup, "profiles", "", true)
	perms.SetCanI("list", sveltos.ConfigGroup, "profiles", "fleet", true)
	perms.SetCanI("list", sveltos.ClusterGroup, "sveltosclusters", "", false)
	perms.SetCanI("list", sveltos.ClusterGroup, "sveltosclusters", "fleet", false)
	authSrv.seedUserPerms("no-regs", nil, perms)

	wDenied := serveSveltosGet(authSrv.Handler(), "/api/sveltos/managers?kind=HelmRelease&group=helm.sh&namespace=apps&name=api&target=sveltos/fleet/prod", "no-regs", "", "same-origin")
	if wDenied.Code != http.StatusOK {
		t.Fatalf("managers without reg read = %d %s", wDenied.Code, wDenied.Body.String())
	}
	var deniedResp sveltos.ManagersResponse
	if err := json.Unmarshal(wDenied.Body.Bytes(), &deniedResp); err != nil {
		t.Fatal(err)
	}
	assertValidCoverageMap(t, deniedResp.Coverage)
	if len(deniedResp.Managers) != 0 || !deniedResp.Partial || deniedResp.Coverage["sveltosclusters"] == nil ||
		deniedResp.Coverage["sveltosclusters"].Status == resourceapi.CoverageComplete {
		t.Fatalf("managers without reg read = %+v, want empty + partial + sveltosclusters gap", deniedResp)
	}
}

func countSveltosAttentionProfiles(profiles []sveltos.ProfileSummary) int {
	count := 0
	for _, profile := range profiles {
		if counts := profile.Delivery.Counts; counts.Failed > 0 || counts.WouldConflict > 0 {
			count++
		}
	}
	return count
}
