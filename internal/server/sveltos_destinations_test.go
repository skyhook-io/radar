package server

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/skyhook-io/radar/pkg/k8score"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakediscovery "k8s.io/client-go/discovery/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	ktesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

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
			if got.CAFingerprints == nil || !slices.Equal(got.CAFingerprints, tc.wantCA) {
				t.Fatalf("caFingerprints = %#v, want array with %v", got.CAFingerprints, tc.wantCA)
			}
			raw, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(raw), `"caFingerprints":[`) || strings.Contains(string(raw), encodedCA) || strings.Contains(string(raw), "private-token") {
				t.Fatalf("unexpected wire response: %s", raw)
			}
		})
	}
}

func TestSveltosDestinationsOnSharedUnauthenticatedListener(t *testing.T) {
	profile := cnpgObj("config.projectsveltos.io/v1", "ClusterProfile", "", "baseline", nil, map[string]any{
		"matchingClusters": []any{
			map[string]any{"apiVersion": "cluster.x-k8s.io/v1beta1", "kind": "Cluster", "namespace": "fleet", "name": "capi"},
			map[string]any{"apiVersion": "postgresql.cnpg.io/v1", "kind": "Cluster", "namespace": "fleet", "name": "postgres"},
		},
	})
	spoke := func(name, path string) *unstructured.Unstructured {
		return cnpgObj("lib.projectsveltos.io/v1", "SveltosCluster", "fleet", name, map[string]any{
			"workloadIdentity": map[string]any{"endpoint": "https://gateway.example/" + path + "?token=private-query#private-fragment"},
		}, nil)
	}
	seedSyncedCNPGWorkspace(t, []k8s.APIResource{
		cnpgTestResource("config.projectsveltos.io", "ClusterProfile", "clusterprofiles", false),
		cnpgTestResource("config.projectsveltos.io", "Profile", "profiles", true),
		cnpgTestResource("lib.projectsveltos.io", "SveltosCluster", "sveltosclusters", true),
	}, profile, spoke("spoke-a", "private%2Dpath-a"), spoke("spoke-b", "private-path-b"))
	targets := sveltosCAPITargets(profile, "")
	if len(targets) != 1 || targets[0].secretName != "capi-kubeconfig" || targets[0].secretKey != "value" {
		t.Fatalf("CAPI targets = %+v", targets)
	}

	router := New(Config{ListenAddress: "0.0.0.0"}).Handler()
	get := func(handler http.Handler, origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/sveltos/destinations", nil)
		r.Header.Set("Sec-Fetch-Site", origin)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	w := get(router, "same-origin")
	var got sveltosDestinationsResponse
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Completeness.Status != "complete" || len(got.Destinations) != 3 {
		t.Fatalf("response = %d %s", w.Code, w.Body.String())
	}
	capi, a, b := got.Destinations[0], got.Destinations[1], got.Destinations[2]
	if capi.Kind != "Cluster" || capi.UnresolvedReason != "secret-unreadable" ||
		a.Server != "https://gateway.example" || a.Server != b.Server || a.PathHash != fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("/private-path-a"))) || a.PathHash == b.PathHash ||
		capi.CAFingerprints == nil || len(capi.CAFingerprints) != 0 || a.CAFingerprints == nil || len(a.CAFingerprints) != 0 ||
		strings.Contains(w.Body.String(), "private-") {
		t.Fatalf("unexpected wire response: %s", w.Body.String())
	}
	if w := get(router, "cross-site"); w.Code != http.StatusForbidden {
		t.Fatalf("cross-site request = %d %s", w.Code, w.Body.String())
	}

	t.Run("namespace pin", func(t *testing.T) {
		pinNamespaceScope(t)
		w := get(router, "same-origin")
		var got sveltosDestinationsResponse
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Completeness.Status != "namespace-scoped" || len(got.Destinations) != 0 {
			t.Fatalf("pinned response = %d %s", w.Code, w.Body.String())
		}
	})

	t.Setenv("RADAR_SVELTOS_DESTINATIONS_ENABLED", "false")
	w = get(New(Config{ListenAddress: "0.0.0.0"}).Handler(), "same-origin")
	if w.Code != http.StatusOK || w.Body.String() != "{\"destinations\":[],\"completeness\":{\"status\":\"restricted\"}}\n" {
		t.Fatalf("disabled response = %d %s", w.Code, w.Body.String())
	}
}

func TestSveltosDestinationsCallerVisibility(t *testing.T) {
	const configGroup = "config.projectsveltos.io"
	const registrationGroup = "lib.projectsveltos.io"
	profile := func(kind, namespace, targetNamespace, target string) *unstructured.Unstructured {
		return cnpgObj(configGroup+"/v1", kind, namespace, target, nil, map[string]any{
			"matchingClusters": []any{
				map[string]any{"apiVersion": "cluster.x-k8s.io/v1beta1", "kind": "Cluster", "namespace": targetNamespace, "name": target},
			},
		})
	}
	seedSyncedCNPGWorkspace(t, []k8s.APIResource{
		cnpgTestResource(configGroup, "ClusterProfile", "clusterprofiles", false),
		cnpgTestResource(configGroup, "Profile", "profiles", true),
		cnpgTestResource(registrationGroup, "SveltosCluster", "sveltosclusters", true),
	}, profile("ClusterProfile", "", "default", "cluster-profile-target"),
		profile("Profile", "default", "default", "visible-profile-target"),
		profile("Profile", "broken", "broken", "other-profile-target"),
		cnpgObj(registrationGroup+"/v1", "SveltosCluster", "default", "visible-spoke", nil, nil),
		cnpgObj(registrationGroup+"/v1", "SveltosCluster", "broken", "other-spoke", nil, nil))

	for _, tc := range []struct {
		name            string
		local           bool
		clusterWide     bool
		clusterProfiles bool
		status          string
		destinations    []string
	}{
		{
			name: "namespace-limited caller", clusterProfiles: true, status: "namespace-scoped",
			destinations: []string{"cluster-profile-target", "visible-profile-target", "visible-spoke"},
		},
		{
			name: "denied ClusterProfiles", clusterWide: true, status: "restricted",
			destinations: []string{"other-profile-target", "other-spoke", "visible-profile-target", "visible-spoke"},
		},
		{
			name: "local", local: true, status: "complete",
			destinations: []string{"cluster-profile-target", "other-profile-target", "other-spoke", "visible-profile-target", "visible-spoke"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var secretGets []string
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/secrets/") {
					mu.Lock()
					secretGets = append(secretGets, r.URL.Path)
					mu.Unlock()
				}
				http.NotFound(w, r)
			}))
			t.Cleanup(api.Close)
			client, err := kubernetes.NewForConfig(&rest.Config{Host: api.URL})
			if err != nil {
				t.Fatal(err)
			}
			previousClient := k8s.SetTestClient(client)
			t.Cleanup(func() { k8s.SetTestClient(previousClient) })

			const path = "/api/sveltos/destinations"
			var code int
			var body string
			if tc.local {
				srv := New(Config{ListenAddress: "127.0.0.1"})
				t.Cleanup(srv.Stop)
				w := httptest.NewRecorder()
				srv.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "http://127.0.0.1"+path, nil))
				code, body = w.Code, w.Body.String()
			} else {
				env := newAuthTestServer(t)
				perms := &auth.UserPermissions{AllowedNamespaces: []string{"default"}}
				for group, resource := range map[string]string{configGroup: "profiles", registrationGroup: "sveltosclusters"} {
					allow(perms, group, resource, "", tc.clusterWide)
					allow(perms, group, resource, "default", true)
					allow(perms, group, resource, "broken", false)
				}
				allow(perms, configGroup, "clusterprofiles", "", tc.clusterProfiles)
				allow(perms, configGroup, "clusterprofiles", "default", true)
				env.srv.seedUserPerms("reader", nil, perms)
				resp := env.authGet(t, path, "reader", "")
				code, body = resp.StatusCode, readBody(t, resp)
			}

			var got sveltosDestinationsResponse
			if code != http.StatusOK || json.Unmarshal([]byte(body), &got) != nil || got.Completeness.Status != tc.status {
				t.Fatalf("response = %d %s, want %s", code, body, tc.status)
			}
			var names, wantSecretGets []string
			for _, dest := range got.Destinations {
				names = append(names, dest.Name)
				suffix := "-kubeconfig"
				if dest.Kind == "SveltosCluster" {
					suffix = "-sveltos-kubeconfig"
				}
				wantSecretGets = append(wantSecretGets, "/api/v1/namespaces/"+dest.Namespace+"/secrets/"+dest.Name+suffix)
			}
			slices.Sort(names)
			if !slices.Equal(names, tc.destinations) {
				t.Fatalf("destinations = %v, want %v", names, tc.destinations)
			}
			mu.Lock()
			defer mu.Unlock()
			slices.Sort(secretGets)
			slices.Sort(wantSecretGets)
			if !slices.Equal(secretGets, wantSecretGets) {
				t.Errorf("Secret GETs = %v, want %v", secretGets, wantSecretGets)
			}
		})
	}
}

func TestSveltosDestinationsNoSecretCollection(t *testing.T) {
	previous := k8s.ForceDisableSecretCollection
	t.Cleanup(func() { k8s.ForceDisableSecretCollection = previous })
	k8s.ForceDisableSecretCollection = true
	client := fake.NewSimpleClientset()
	target := sveltosDestinationTarget{ref: resourceid.Ref{Kind: "SveltosCluster", Namespace: "fleet", Name: "spoke"}}
	got := resolveSveltosDestination(t.Context(), func(ctx context.Context, ns, name string) (*corev1.Secret, error) {
		return client.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
	}, target)
	if got.UnresolvedReason != "secret-unreadable" || len(client.Actions()) != 0 {
		t.Fatalf("Secret policy ignored: %+v (%v)", got, client.Actions())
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
