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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	fakediscovery "k8s.io/client-go/discovery/fake"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	ktesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

func newInMemoryK8sClient(t *testing.T, fn func(*http.Request) (*http.Response, error)) *kubernetes.Clientset {
	t.Helper()
	client, err := kubernetes.NewForConfig(&rest.Config{
		Host:      "https://k8s.test",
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

func sveltosAPIResources() []k8s.APIResource {
	verbs := []string{"get", "list", "watch"}
	return []k8s.APIResource{
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "ClusterProfile", Name: "clusterprofiles", Namespaced: false, Verbs: verbs},
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "Profile", Name: "profiles", Namespaced: true, Verbs: verbs},
		{Group: sveltos.ConfigGroup, Version: "v1beta1", Kind: "ClusterSummary", Name: "clustersummaries", Namespaced: true, Verbs: verbs},
		{Group: sveltos.ClusterGroup, Version: "v1beta1", Kind: "SveltosCluster", Name: "sveltosclusters", Namespaced: true, Verbs: verbs},
	}
}

func loadSveltosEKSFixture(t *testing.T) []runtime.Object {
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
		{name: "CA without a usable server URL", secret: map[string][]byte{"only": kubeconfig("not-a-url", inlineCA)}, gets: 1, reason: "invalid-url", wantCA: fingerprints},
		{name: "ambiguous key", secret: map[string][]byte{"one": nil, "two": nil}, reason: "ambiguous-key", gets: 1},
		{name: "pull mode", pull: true, endpoint: "https://ignore.example", reason: "pull-mode"},
		{name: "forbidden secret", forbidden: true, reason: "secret-unreadable", gets: 1},
		{name: "missing secret", reason: "no-endpoint", gets: 1},
		{name: "missing key", key: "missing", secret: map[string][]byte{"other": nil}, reason: "no-endpoint", gets: 1},
		{name: "missing current context", secret: map[string][]byte{"kubeconfig": []byte("kind: Config\napiVersion: v1\nclusters: [{name: x, cluster: {server: 'https://ignore.example'}}]")}, reason: "no-endpoint", gets: 1},
		{name: "invalid endpoint", endpoint: "https://user:password@gateway.example/spoke-a", reason: "invalid-url"},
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
			target := sveltosRegisteredTarget(cnpgObj("lib.projectsveltos.io/v1beta1", "SveltosCluster", "fleet", "spoke-a", map[string]any{
				"kubeconfigKeyName": tc.key, "pullMode": tc.pull, "workloadIdentity": map[string]any{"endpoint": tc.endpoint},
			}, nil))
			if tc.forbidden {
				client.PrependReactor("get", "secrets", func(action ktesting.Action) (bool, runtime.Object, error) {
					return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, target.secretName, fmt.Errorf("permission denied"))
				})
			}
			got := resolveSveltosDestination(t.Context(), func(ctx context.Context, ns, name string) (*corev1.Secret, error) {
				return client.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
			}, target)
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
	target := sveltosDestinationTarget{
		key:        sveltos.TargetKey{Group: sveltos.ClusterGroup, Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke"},
		secretName: "spoke-sveltos-kubeconfig",
	}
	got := resolveSveltosDestination(t.Context(), func(ctx context.Context, ns, name string) (*corev1.Secret, error) {
		return client.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
	}, target)
	if got.UnresolvedReason != "secret-unreadable" || len(client.Actions()) != 0 {
		t.Fatalf("Secret policy ignored: %+v (%v)", got, client.Actions())
	}

	// Overview with include=destinations still succeeds (200) and reports secret-unreadable.
	seedSyncedCNPGWorkspace(t, sveltosAPIResources(),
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
	if len(ov.Registrations) != 1 || ov.Registrations[0].Destination == nil || ov.Registrations[0].Destination.UnresolvedReason != "secret-unreadable" {
		t.Fatalf("expected secret-unreadable destination, got %+v", ov.Registrations)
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

	seedSyncedCNPGWorkspace(t, sveltosAPIResources(), loadSveltosEKSFixture(t)...)

	srv := New(Config{ListenAddress: "127.0.0.1"})
	t.Cleanup(srv.Stop)
	handler := srv.Handler()

	t.Run("capabilities advertises sveltosDelivery and legacy route is removed", func(t *testing.T) {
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
		if !caps.Features["sveltosDelivery"] {
			t.Fatalf("features.sveltosDelivery missing or false: %+v", caps.Features)
		}
		if _, exists := caps.Features["sveltosDestinations"]; exists {
			t.Fatalf("legacy features.sveltosDestinations must be removed: %+v", caps.Features)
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
		if ov.Context != "eks-mgmt" || !ov.Installed || ov.Truncated || ov.Partial {
			t.Fatalf("overview envelope = context=%q installed=%v truncated=%v partial=%v", ov.Context, ov.Installed, ov.Truncated, ov.Partial)
		}
		if ov.TotalProfiles != 14 || ov.Counts.ClusterProfiles != 13 || ov.Counts.Profiles != 1 || ov.Counts.AttentionProfiles != 4 {
			t.Fatalf("overview counts = %+v (totalProfiles=%d)", ov.Counts, ov.TotalProfiles)
		}
		if len(ov.Profiles) != 14 || ov.Profiles[0].Name != "canary-config" || ov.Profiles[0].BoardState != sveltos.StateFailed {
			t.Fatalf("first profile = %+v, want canary-config failed", ov.Profiles[0])
		}
		if ov.Profiles[0].DeliveryLabel != "0/2 delivered · 1 failed · 1 not started" {
			t.Fatalf("canary-config deliveryLabel = %q", ov.Profiles[0].DeliveryLabel)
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
		if ov.TotalRegistrations != 2 || len(ov.Registrations) != 2 {
			t.Fatalf("registrations = %d (total %d), want 2", len(ov.Registrations), ov.TotalRegistrations)
		}
		if ov.Registrations[0].Ref.Name != "spoke-a" || ov.Registrations[0].Destination == nil {
			t.Fatalf("first registration = %+v", ov.Registrations[0])
		}
	})

	t.Run("overview targets projection", func(t *testing.T) {
		w := serveSveltosGet(handler, "/api/sveltos/overview?include=profiles&targets=sveltos/fleet/spoke-a", "", "", "same-origin")
		if w.Code != http.StatusOK {
			t.Fatalf("overview targets = %d %s", w.Code, w.Body.String())
		}
		var ov sveltos.Overview
		if err := json.Unmarshal(w.Body.Bytes(), &ov); err != nil {
			t.Fatal(err)
		}
		if len(ov.Profiles) == 0 {
			t.Fatal("expected projected profiles for spoke-a")
		}
		for _, p := range ov.Profiles {
			if p.Scoped == nil || len(p.ProjectedTargets) == 0 {
				t.Fatalf("profile %s missing scoped projection: %+v", p.Name, p)
			}
			if p.Name == "prod-only" {
				t.Fatalf("unmatched profile prod-only should be excluded by targets filter")
			}
		}
	})

	t.Run("profile detail pagination, pinning, filters, and case-insensitive kind", func(t *testing.T) {
		w := serveSveltosGet(handler, "/api/sveltos/profiles/ClusterProfile/_/canary-config?limit=1&offset=0&target=sveltos/fleet/spoke-b", "", "", "same-origin")
		if w.Code != http.StatusOK {
			t.Fatalf("profile detail = %d %s", w.Code, w.Body.String())
		}
		var detail sveltos.ProfileDetail
		if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil {
			t.Fatal(err)
		}
		assertValidCoverageMap(t, detail.Coverage)
		if detail.Context != "eks-mgmt" || detail.Name != "canary-config" || detail.TargetsTotal != 2 || len(detail.Targets) != 1 {
			t.Fatalf("detail = name=%q total=%d len=%d", detail.Name, detail.TargetsTotal, len(detail.Targets))
		}
		if !detail.HasMore || detail.NextOffset == nil || *detail.NextOffset != 1 {
			t.Fatalf("paging = hasMore=%v nextOffset=%v", detail.HasMore, detail.NextOffset)
		}
		if detail.Targets[0].Ref.Name != "spoke-a" || detail.Targets[0].State != sveltos.StateFailed {
			t.Fatalf("page 0 target = %+v, want spoke-a failed", detail.Targets[0])
		}
		if detail.PinnedTarget == nil || detail.PinnedTarget.Ref.Name != "spoke-b" || detail.PinnedTarget.State != sveltos.StateNotStarted {
			t.Fatalf("pinnedTarget = %+v, want spoke-b not-started", detail.PinnedTarget)
		}
		if detail.PinnedTargetMissing || detail.Cleanup == nil {
			t.Fatalf("pinnedTargetMissing=%v cleanup=%v", detail.PinnedTargetMissing, detail.Cleanup)
		}

		// Second page: spoke-b is on the page, so pinnedTarget is nil and nextOffset is nil.
		w2 := serveSveltosGet(handler, "/api/sveltos/profiles/clusterprofiles/_/canary-config?limit=1&offset=1&target=sveltos/fleet/spoke-b", "", "", "same-origin")
		if w2.Code != http.StatusOK {
			t.Fatalf("page 1 = %d %s", w2.Code, w2.Body.String())
		}
		var page2 sveltos.ProfileDetail
		if err := json.Unmarshal(w2.Body.Bytes(), &page2); err != nil {
			t.Fatal(err)
		}
		if len(page2.Targets) != 1 || page2.Targets[0].Ref.Name != "spoke-b" || page2.PinnedTarget != nil || page2.HasMore || page2.NextOffset != nil {
			t.Fatalf("page 1 unexpected: targets=%d pinned=%+v hasMore=%v next=%v", len(page2.Targets), page2.PinnedTarget, page2.HasMore, page2.NextOffset)
		}

		// Missing pinned target returns 200 with pinnedTargetMissing=true.
		wMiss := serveSveltosGet(handler, "/api/sveltos/profiles/clusterprofiles/_/canary-config?target=sveltos/fleet/no-such-cluster", "", "", "same-origin")
		if wMiss.Code != http.StatusOK {
			t.Fatalf("missing pin = %d %s", wMiss.Code, wMiss.Body.String())
		}
		var miss sveltos.ProfileDetail
		if err := json.Unmarshal(wMiss.Body.Bytes(), &miss); err != nil {
			t.Fatal(err)
		}
		if !miss.PinnedTargetMissing {
			t.Fatalf("expected pinnedTargetMissing=true, got %+v", miss)
		}

		// View filter merges pinned target's namespace into clustersummaries read.
		wMerged := serveSveltosGet(handler, "/api/sveltos/profiles/clusterprofiles/_/canary-config?namespaces=default&target=sveltos/fleet/spoke-a", "", "", "same-origin")
		if wMerged.Code != http.StatusOK {
			t.Fatalf("merged pin ns = %d %s", wMerged.Code, wMerged.Body.String())
		}
		var merged sveltos.ProfileDetail
		if err := json.Unmarshal(wMerged.Body.Bytes(), &merged); err != nil {
			t.Fatal(err)
		}
		if merged.Targets[0].Ref.Name != "spoke-a" || merged.Targets[0].State != sveltos.StateFailed {
			t.Fatalf("expected fleet summary read via merged pin ns, got %+v", merged.Targets[0])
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

	seedSyncedCNPGWorkspace(t, sveltosAPIResources(),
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
		if ov.TotalProfiles != 3 || ov.TotalRegistrations != 5 {
			t.Fatalf("shared no-auth totals = profiles:%d regs:%d, want 3/5", ov.TotalProfiles, ov.TotalRegistrations)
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
				if len(deniedOv.Profiles) != 0 || len(deniedOv.Registrations) != 0 || !deniedOv.Partial {
					t.Fatalf("denied caller must see zero profiles/registrations: %+v", deniedOv)
				}
				for _, k := range []string{"clusterprofiles", "profiles", "sveltosclusters"} {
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
				for _, r := range limitedOv.Registrations {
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
		for _, k := range []string{"clusterprofiles", "profiles", "sveltosclusters"} {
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
		srv.seedUserPerms("deny-cp-user", nil, denyPerms)
		wGet403 := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/clusterprofiles/_/cp-global", "deny-cp-user", "", "same-origin")
		if wGet403.Code != http.StatusForbidden || json.Unmarshal(wGet403.Body.Bytes(), &errBody) != nil || errBody.ErrorCode != readreason.UserForbidden {
			t.Fatalf("primary GET on denial = %d %s, want 403 user_forbidden", wGet403.Code, wGet403.Body.String())
		}

		// Primary GET on Profile in hidden namespace -> 403 user_namespace_not_visible.
		wHidden := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/profiles/broken/prof-broken", "deny-cp-user", "", "same-origin")
		if wHidden.Code != http.StatusForbidden || json.Unmarshal(wHidden.Body.Bytes(), &errBody) != nil || errBody.ErrorCode != readreason.UserNamespaceNotVisible {
			t.Fatalf("primary GET in hidden ns = %d %s, want 403 user_namespace_not_visible", wHidden.Code, wHidden.Body.String())
		}

		// Primary GET on missing Profile in visible namespace -> 404 object_not_found.
		w404 := serveSveltosGet(srv.Handler(), "/api/sveltos/profiles/profiles/default/does-not-exist", "deny-cp-user", "", "same-origin")
		if w404.Code != http.StatusNotFound || json.Unmarshal(w404.Body.Bytes(), &errBody) != nil || errBody.ErrorCode != readreason.ObjectNotFound {
			t.Fatalf("primary GET missing = %d %s, want 404 object_not_found", w404.Code, w404.Body.String())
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

	kinds := sveltosAPIResources()
	listKinds := map[schema.GroupVersionResource]string{}
	for _, k := range kinds {
		listKinds[schema.GroupVersionResource{Group: k.Group, Version: k.Version, Resource: k.Name}] = k.Kind + "List"
	}

	t.Run("radar_forbidden on denied dynamic kind", func(t *testing.T) {
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), listKinds)
		dyn.PrependReactor("list", "clusterprofiles", func(action ktesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: sveltos.ConfigGroup, Resource: "clusterprofiles"}, "", errors.New("sa forbidden"))
		})
		if err := k8s.InitTestDynamicResourceCache(dyn, kinds); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(k8s.ResetTestDynamicState)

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
		if cov := ov.Coverage["clusterprofiles"]; cov == nil || cov.Status != resourceapi.CoveragePartial || len(cov.Gaps) != 1 || cov.Gaps[0].Code != readreason.RadarForbidden {
			t.Fatalf("clusterprofiles coverage = %+v, want radar_forbidden", cov)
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
	seedSyncedCNPGWorkspace(t, sveltosAPIResources(),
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
	if !ov.DestinationsDisabled || len(ov.Registrations) != 3 {
		t.Fatalf("disabled overview = %+v", ov)
	}
	for _, reg := range ov.Registrations {
		if reg.Destination != nil {
			t.Fatalf("registration %s must omit destination when disabled: %+v", reg.Ref.Name, reg.Destination)
		}
	}
	if secretGets != 0 {
		t.Fatalf("disabled destinations made %d Secret GETs, want 0", secretGets)
	}

	// sveltosDelivery remains true even when destinations are disabled.
	wCaps := serveSveltosGet(srv.Handler(), "/api/capabilities", "", "", "same-origin")
	var caps struct {
		Features map[string]bool `json:"features"`
	}
	if wCaps.Code != http.StatusOK || json.Unmarshal(wCaps.Body.Bytes(), &caps) != nil || !caps.Features["sveltosDelivery"] {
		t.Fatalf("sveltosDelivery must remain true with destinations disabled: %d %s", wCaps.Code, wCaps.Body.String())
	}
}

func TestSveltosNamespacePin(t *testing.T) {
	seedSyncedCNPGWorkspace(t, sveltosAPIResources(),
		cnpgObj("config.projectsveltos.io/v1beta1", "ClusterProfile", "", "cp-1", map[string]any{"syncMode": "Continuous"}, map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": "cluster.x-k8s.io/v1beta1", "kind": "Cluster", "namespace": "default", "name": "capi-out"},
			},
		}),
		cnpgObj("config.projectsveltos.io/v1beta1", "Profile", "apps", "prof-in", map[string]any{"syncMode": "Continuous"}, nil),
		cnpgObj("config.projectsveltos.io/v1beta1", "Profile", "default", "prof-out", map[string]any{"syncMode": "Continuous"}, nil),
		cnpgObj("lib.projectsveltos.io/v1beta1", "SveltosCluster", "apps", "spoke-in", nil, nil),
		cnpgObj("lib.projectsveltos.io/v1beta1", "SveltosCluster", "default", "spoke-out", nil, nil),
	)

	var secretGets []string
	client := newInMemoryK8sClient(t, func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Path, "/secrets/") {
			secretGets = append(secretGets, req.URL.Path)
		}
		return jsonHTTPResponse(http.StatusNotFound, `{}`), nil
	})
	prevClient := k8s.SetTestClient(client)
	t.Cleanup(func() { k8s.SetTestClient(prevClient) })

	pinNamespaceScope(t) // pins to "apps"
	srv := New(Config{ListenAddress: "127.0.0.1"})
	t.Cleanup(srv.Stop)
	handler := srv.Handler()

	// Unscoped overview clamps to "apps" and never fetches Secrets outside "apps".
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
	for _, p := range ov.Profiles {
		if p.Kind == "Profile" && p.Namespace != "apps" {
			t.Fatalf("out-of-pin Profile leaked: %+v", p)
		}
	}
	for _, path := range secretGets {
		if !strings.Contains(path, "/namespaces/apps/") {
			t.Fatalf("Secret GET outside pin: %s", path)
		}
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
	seedSyncedCNPGWorkspace(t, sveltosAPIResources(),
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
			seedSyncedCNPGWorkspace(t, sveltosAPIResources(),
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
		seedSyncedCNPGWorkspace(t, sveltosAPIResources(), objs...)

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
		if !ov.Truncated || !ov.Partial {
			t.Fatalf("expected truncated=true partial=true, got truncated=%v partial=%v", ov.Truncated, ov.Partial)
		}
		if ov.TotalProfiles != total || ov.Counts.ClusterProfiles != total || ov.Counts.AttentionProfiles != 1 {
			t.Fatalf("pre-truncation counts wrong: total=%d counts=%+v", ov.TotalProfiles, ov.Counts)
		}
		if len(ov.Profiles) == 0 || len(ov.Profiles) >= total {
			t.Fatalf("expected partial packed profiles, got %d", len(ov.Profiles))
		}
		if ov.Profiles[0].Name != fmt.Sprintf("cp-%05d", total-1) || ov.Profiles[0].BoardState != sveltos.StateFailed {
			t.Fatalf("expected failing profile packed first, got %+v", ov.Profiles[0])
		}
		if ov.Coverage["clusterprofiles"].Status != resourceapi.CoverageComplete {
			t.Fatalf("read coverage must remain complete on packing truncation: %+v", ov.Coverage["clusterprofiles"])
		}
	})

	t.Run("direct read ErrResourceListTooLarge degrades to coverage gap and 200", func(t *testing.T) {
		seedSyncedCNPGWorkspace(t, sveltosAPIResources(),
			cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "cp-1", map[string]any{"syncMode": "Continuous"}, nil),
			cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "cp-2", map[string]any{"syncMode": "Continuous"}, nil),
			cnpgObj(sveltos.ConfigGroup+"/v1beta1", "ClusterProfile", "", "cp-3", map[string]any{"syncMode": "Continuous"}, nil),
			cnpgObj(sveltos.ConfigGroup+"/v1beta1", "Profile", "default", "prof-1", map[string]any{"syncMode": "Continuous"}, nil),
		)

		prevBypass := sveltosShouldBypassDynamic
		prevLimit := sveltosDirectListLimit
		sveltosShouldBypassDynamic = func(gvr schema.GroupVersionResource) bool {
			return gvr.Resource == "clusterprofiles"
		}
		sveltosDirectListLimit = 2
		t.Cleanup(func() {
			sveltosShouldBypassDynamic = prevBypass
			sveltosDirectListLimit = prevLimit
		})

		srv := New(Config{ListenAddress: "127.0.0.1"})
		t.Cleanup(srv.Stop)

		w := serveSveltosGet(srv.Handler(), "/api/sveltos/overview?include=profiles", "", "", "same-origin")
		if w.Code != http.StatusOK {
			t.Fatalf("direct list_too_large must degrade to 200, got %d %s", w.Code, w.Body.String())
		}
		var ov sveltos.Overview
		if err := json.Unmarshal(w.Body.Bytes(), &ov); err != nil {
			t.Fatal(err)
		}
		assertValidCoverageMap(t, ov.Coverage)
		if !ov.Partial {
			t.Fatalf("expected partial=true on direct list_too_large")
		}
		cpCov := ov.Coverage["clusterprofiles"]
		if cpCov == nil || cpCov.Status != resourceapi.CoveragePartial || cpCov.Read != nil || len(cpCov.Gaps) != 1 || cpCov.Gaps[0].Code != readreason.ListTooLarge {
			t.Fatalf("clusterprofiles coverage = %+v, want list_too_large gap", cpCov)
		}
		// Remaining kind (profiles) still served cleanly.
		if len(ov.Profiles) != 1 || ov.Profiles[0].Name != "prof-1" {
			t.Fatalf("remaining kind profiles = %+v, want prof-1", ov.Profiles)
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
		seedSyncedCNPGWorkspace(t, sveltosAPIResources(), cp)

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
	seedSyncedCNPGWorkspace(t, sveltosAPIResources())
	srv := New(Config{ListenAddress: "127.0.0.1"})
	t.Cleanup(srv.Stop)
	handler := srv.Handler()

	over64 := make([]string, 65)
	for i := range over64 {
		over64[i] = fmt.Sprintf("sveltos/fleet/spoke-%d", i)
	}
	over32 := make([]string, 33)
	for i := range over32 {
		over32[i] = fmt.Sprintf("sveltos/fleet/spoke-%d", i)
	}

	badPaths := []string{
		// Overview
		"/api/sveltos/overview?include=bogus",
		"/api/sveltos/overview?include=registrations",
		"/api/sveltos/overview?namespaces=INVALID_NS",
		"/api/sveltos/overview?targets=badformat",
		"/api/sveltos/overview?targets=other/fleet/spoke-a",
		"/api/sveltos/overview?targets=" + strings.Join(over64, ","),
		// Profile detail
		"/api/sveltos/profiles/unknownkind/_/foo",
		"/api/sveltos/profiles/clusterprofiles/default/foo",
		"/api/sveltos/profiles/profiles/_/foo",
		"/api/sveltos/profiles/profiles/INVALID_NS/foo",
		"/api/sveltos/profiles/clusterprofiles/_/foo?offset=-1",
		"/api/sveltos/profiles/clusterprofiles/_/foo?limit=0",
		"/api/sveltos/profiles/clusterprofiles/_/foo?limit=201",
		"/api/sveltos/profiles/clusterprofiles/_/foo?state=not-a-state",
		"/api/sveltos/profiles/clusterprofiles/_/foo?target=bad",
		"/api/sveltos/profiles/clusterprofiles/_/foo?include=evidence",
		"/api/sveltos/profiles/clusterprofiles/_/foo?explain=sveltos/fleet/spoke-a",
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
		})
	}
}
