package server

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/clusterid"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
	"github.com/skyhook-io/radar/pkg/sveltos"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
)

func TestSveltosDestinations(t *testing.T) {
	resources, gets, fingerprints := setupSveltosDestinations(t)
	local := &Server{}
	run := func(t *testing.T, server *Server, r *http.Request) (map[string]sveltos.Destination, map[string]resourceapi.Coverage) {
		t.Helper()
		gets.Store(0)
		w := httptest.NewRecorder()
		server.handleSveltosDestinations(w, r)
		if w.Code != 200 || strings.Contains(w.Body.String(), "canary") || strings.Contains(w.Body.String(), "Y2FuYXJ5") {
			t.Fatalf("status %d or credential disclosure", w.Code)
		}
		var got sveltos.Destinations
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Coverage) != 2 {
			t.Fatalf("missing coverage: %v", got.Coverage)
		}
		for kind, c := range got.Coverage {
			if err := c.Validate(); err != nil {
				t.Fatalf("%s: %v %+v", kind, err, c)
			}
		}
		rows := map[string]sveltos.Destination{}
		for _, d := range got.Destinations {
			rows[d.Registration.Name] = d
		}
		return rows, got.Coverage
	}
	t.Run("namespace visibility matches resource lists", func(t *testing.T) {
		s := newAuthServer(auth.Config{Mode: "proxy"})
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"alpha"}}
		for _, gvr := range resources {
			perms.SetCanI("list", gvr.Group, gvr.Name, "", false)
			perms.SetCanI("list", gvr.Group, gvr.Name, "alpha", false)
		}
		s.seedUserPerms("reader", nil, perms)
		reader := &auth.User{Username: "reader"}
		rows, coverage := run(t, s, requestWithUser("GET", "/", reader))
		if len(rows) != 13 || rows["self"].Server != "https://10.0.0.1" || gets.Load() != 0 {
			t.Fatalf("visible rows: %v, gets %d", rows, gets.Load())
		}
		router := chi.NewRouter()
		router.Get("/api/resources/{kind}", s.handleListResources)
		for _, res := range resources {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, requestWithUser("GET", "/api/resources/"+res.Name+"?group="+res.Group, reader))
			var list testResourceListEnvelope
			if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || w.Code != 200 || !reflect.DeepEqual(list.Coverage, coverage[res.Kind]) {
				t.Fatalf("%s list status %d err %v coverage %+v vs %+v", res.Kind, w.Code, err, list.Coverage, coverage[res.Kind])
			}
			for _, item := range list.Items {
				name := item["metadata"].(map[string]any)["name"].(string)
				if rows[name].Registration.Kind != res.Kind {
					t.Errorf("missing %s %s", res.Kind, name)
				}
				delete(rows, name)
			}
		}
		if len(rows) > 0 {
			t.Fatalf("unexpected registrations: %v", rows)
		}
	})
	t.Run("no visible namespaces", func(t *testing.T) {
		s := newAuthServer(auth.Config{Mode: "proxy"})
		s.seedUserPerms("stranger", nil, &auth.UserPermissions{AllowedNamespaces: []string{}})
		rows, coverage := run(t, s, requestWithUser("GET", "/", &auth.User{Username: "stranger"}))
		if len(rows) != 0 || gets.Load() != 0 {
			t.Fatal("read outside namespace access")
		}
		for kind, c := range coverage {
			if c.Read != nil || len(c.Gaps) != 1 || c.Gaps[0].Code != readreason.UserNoNamespaceAccess {
				t.Errorf("%s: %+v", kind, c)
			}
		}
	})
	t.Run("credentials", func(t *testing.T) {
		var logs bytes.Buffer
		prev := log.Writer()
		log.SetOutput(&logs)
		defer log.SetOutput(prev)
		run(t, local, httptest.NewRequest("GET", "/", nil))
		if strings.Contains(logs.String(), "canary") || strings.Contains(logs.String(), "Y2FuYXJ5") {
			t.Fatal("credential disclosure in log")
		}
	})
	t.Run("named reads outside cache", func(t *testing.T) {
		rows, _ := run(t, local, httptest.NewRequest("GET", "/?namespaces=beta", nil))
		if len(rows) != 3 || gets.Load() != 2 || rows["other"].Server != "https://beta.example" || rows["shared"].Server != rows["other"].Server || rows["unreadable"].UnresolvedReason != sveltos.SecretUnreadable {
			t.Fatalf("rows %v gets %d", rows, gets.Load())
		}
	})
	t.Run("rows and reasons", func(t *testing.T) {

		rows, _ := run(t, local, httptest.NewRequest("GET", "/", nil))
		if len(rows) != 17 || gets.Load() != 2 {
			t.Fatalf("rows %v gets %d", rows, gets.Load())
		}
		for name, want := range map[string]sveltos.DestinationReason{"protected": sveltos.SecretUnreadable,
			"pull":        sveltos.PullMode,
			"missing":     sveltos.NoKubeconfig,
			"broken":      sveltos.NoKubeconfig,
			"missing-key": sveltos.NoKubeconfig,
			"bad":         sveltos.InvalidServer,
			"empty":       sveltos.NoServer,
			"object":      sveltos.NoKubeconfig,
			"ambiguous":   sveltos.AmbiguousKey,
		} {
			if d := rows[name]; d.UnresolvedReason != want || d.Server != "" {
				t.Errorf("%s: %+v", name, d)
			}
		}
		if d := rows["renewed"]; d.Server != "https://gate.example:9443" || d.PathHash == "" || !slices.Equal(d.CAFingerprints, fingerprints) {
			t.Errorf("renewed: %+v", d)
		}
		if d := rows["identity"]; d.Server != "https://identity.example" || !slices.Equal(d.CAFingerprints, fingerprints) {
			t.Errorf("identity: %+v", d)
		}
		if d := rows["api"]; d.Registration.Group != "cluster.x-k8s.io" || d.Server != "http://api.example" || d.CAFingerprints != nil {
			t.Errorf("CAPI: %+v", d)
		}
		if d := rows["system"]; d.Server != "https://system.example" || d.CAFingerprints != nil {
			t.Errorf("system: %+v", d)
		}
	})
	t.Run("Secrets policy", func(t *testing.T) {
		oldMode := k8s.ForceDisableSecretCollection
		t.Cleanup(func() { k8s.ForceDisableSecretCollection = oldMode })
		k8s.ForceDisableSecretCollection = true
		rows, _ := run(t, local, httptest.NewRequest("GET", "/", nil))
		if rows["self"].UnresolvedReason != sveltos.SecretUnreadable || rows["identity"].Server == "" || len(rows["identity"].CAFingerprints) != 0 || gets.Load() != 0 {
			t.Fatal("Secret policy bypassed")
		}
	})
	t.Run("namespace pin", func(t *testing.T) {
		k8s.ForceNamespaceScope = true
		k8s.SetFallbackNamespace("alpha")
		t.Cleanup(func() { k8s.ForceNamespaceScope = false; k8s.SetFallbackNamespace("") })
		if pinned, _ := run(t, local, httptest.NewRequest("GET", "/?namespaces=alpha,beta", nil)); len(pinned) != 13 || pinned["other"].Server != "" {
			t.Fatalf("pin: %v", pinned)
		}
		rows, coverage := run(t, local, httptest.NewRequest("GET", "/?namespaces=beta", nil))
		if len(rows) != 0 || gets.Load() != 0 {
			t.Fatal("read outside pin")
		}
		for kind, c := range coverage {
			if c.Read != nil || len(c.Gaps) != 1 || c.Gaps[0].Code != readreason.OutsideNamespacePin {
				t.Errorf("%s: %+v", kind, c)
			}
		}

	})
	t.Run("switch", func(t *testing.T) {
		t.Setenv("RADAR_SVELTOS_DESTINATIONS_ENABLED", "false")
		rows, _ := run(t, local, httptest.NewRequest("GET", "/?namespaces=beta", nil))
		if len(rows) != 3 || rows["other"].UnresolvedReason != sveltos.DestinationsDisabled || gets.Load() != 0 {
			t.Fatal("switch or filter bypassed")
		}
	})
	for _, tc := range []struct {
		name            string
		pending, served bool
		status          int
		code            readreason.Code
	}{
		{"without Cluster API", false, true, 200, ""},
		{"Cluster API discovery pending", true, true, 200, readreason.KindSyncPending},
		{"without Sveltos", false, false, 400, readreason.KindUnknown},
		{"Sveltos discovery pending", true, false, 503, readreason.KindSyncPending},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := fake.NewSimpleClientset()
			client.Resources = []*metav1.APIResourceList{{GroupVersion: "v1", APIResources: []metav1.APIResource{{Name: "pods", Kind: "Pod", Namespaced: true}}}}
			var disc discovery.DiscoveryInterface = client.Discovery()
			if tc.pending {
				disc = &failingThenAnsweringDiscovery{DiscoveryInterface: disc}
			}
			restore, err := k8s.SetTestResourceDiscovery(disc)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(restore)
			if tc.served {
				for _, res := range resources {
					if res.Kind == "SveltosCluster" {
						k8s.GetResourceDiscovery().AddAPIResource(res)
					}
				}
			}
			w := httptest.NewRecorder()
			local.handleSveltosDestinations(w, httptest.NewRequest("GET", "/?namespaces=alpha", nil))
			if w.Code != tc.status {
				t.Fatalf("status %d, want %d", w.Code, tc.status)
			}
			if !tc.served {
				assertResourceReadError(t, w.Result(), tc.status, string(tc.code))
				return
			}
			if !tc.pending {
				s := newAuthServer(auth.Config{Mode: "proxy"})
				s.seedUserPerms("stranger", nil, &auth.UserPermissions{AllowedNamespaces: []string{}})
				_, coverage := run(t, s, requestWithUser("GET", "/", &auth.User{Username: "stranger"}))
				for kind, c := range coverage {
					if c.Read != nil || len(c.Gaps) != 1 || c.Gaps[0].Code != readreason.UserNoNamespaceAccess {
						t.Errorf("%s: %+v", kind, c)
					}
				}
			}
			var got sveltos.Destinations
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			c, ok := got.Coverage["Cluster"]
			if !ok || c.Validate() != nil || len(got.Destinations) != 12 {
				t.Fatalf("registration count %d coverage %+v", len(got.Destinations), c)
			}
			if tc.pending {
				if c.Status != resourceapi.CoveragePartial || len(c.Gaps) != 1 || c.Gaps[0].Code != tc.code {
					t.Errorf("pending: %+v", c)
				}
			} else if c.Status != resourceapi.CoverageComplete {
				t.Errorf("absent: %+v", c)
			}
		})
	}
}

func TestSveltosDestinationsRetirement(t *testing.T) {
	setupSveltosDestinations(t)
	client, err := kubernetes.NewForConfig(&rest.Config{Host: "https://invalid.example", Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		status := k8s.GetConnectionStatus()
		k8s.RetireServingConnection()
		k8s.PublishTestConnectionStatus(status)
		return nil, fmt.Errorf("connection retired")
	})})
	if err != nil {
		t.Fatal(err)
	}
	old := k8s.SetTestClient(client)
	t.Cleanup(func() { k8s.SetTestClient(old) })
	admission, err := k8s.CaptureServingConnection()
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(admission.Bind(t.Context()), "GET", "/?namespaces=beta", nil)
	w := httptest.NewRecorder()
	(&Server{}).handleSveltosDestinations(w, req)
	assertResourceReadError(t, w.Result(), http.StatusConflict, string(readreason.ConnectionChanged))
}

func TestSveltosDestinationsSlowSecret(t *testing.T) {
	_, gets, _ := setupSveltosDestinations(t)
	if err := k8s.InitTestPromotedSyncingCache(fake.NewSimpleClientset(), 5*time.Second, time.Hour, map[string]time.Duration{"secrets": time.Hour}); err != nil {
		t.Fatal(err)
	}
	client, err := kubernetes.NewForConfig(&rest.Config{Host: "https://invalid.example", Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		gets.Add(1)
		<-r.Context().Done()
		return nil, r.Context().Err()
	})})
	if err != nil {
		t.Fatal(err)
	}
	old := k8s.SetTestClient(client)
	t.Cleanup(func() { k8s.SetTestClient(old) })
	var registrations []*unstructured.Unstructured
	for _, spec := range []string{`{"kubeconfigName":"shared"}`, `{"workloadIdentity":{"endpoint":"https://identity.example","caSecretRef":{"name":"shared"}}}`, `{"pullMode":true}`} {
		u := &unstructured.Unstructured{}
		if err := u.UnmarshalJSON([]byte(fmt.Sprintf(`{"apiVersion":"%s/v1beta1","kind":"SveltosCluster","metadata":{"namespace":"alpha","name":"row-%d"},"spec":%s}`, sveltos.ClusterGroup, len(registrations), spec))); err != nil {
			t.Fatal(err)
		}
		registrations = append(registrations, u)
	}
	ctx := t.Context()
	conn := k8s.BoundOrCurrent(ctx)
	live, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	rows := resolveRegistrations(ctx, live, conn, conn.ResourceCache(), registrations)
	if gets.Load() != 1 || len(rows) != 3 || rows[0].UnresolvedReason != sveltos.SecretUnreadable || rows[1].Server != "https://identity.example" || rows[1].UnresolvedReason != "" || len(rows[1].CAFingerprints) != 0 || rows[2].UnresolvedReason != sveltos.PullMode {
		t.Fatalf("rows %v gets %d", rows, gets.Load())
	}
}

func setupSveltosDestinations(t *testing.T) ([]k8s.APIResource, *atomic.Int32, []string) {
	t.Helper()
	t.Setenv("RADAR_SVELTOS_DESTINATIONS_ENABLED", "true")
	oldStatus := k8s.GetConnectionStatus()
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
	t.Cleanup(func() { k8s.PublishTestConnectionStatus(oldStatus) })
	ca := traefikTestCertPEM(t, time.Now().Add(time.Hour))
	fingerprints := clusterid.CAFingerprints(ca)
	if len(fingerprints) != 1 {
		t.Fatal("invalid test certificate")
	}
	config := func(server string) []byte {
		return []byte(fmt.Sprintf(`apiVersion: v1
kind: Config
current-context: chosen
contexts:
- name: chosen
  context: {cluster: real, user: canary-user}
clusters:
- name: wrong
  cluster: {server: https://canary-other}
- name: real
  cluster:
    server: %q
    certificate-authority-data: %s
    proxy-url: https://canary-proxy
users:
- name: canary-user
  user:
    username: canary-name
    password: canary-password
    token: canary-token
    client-certificate-data: Y2FuYXJ5
    client-key-data: Y2FuYXJ5
    exec:
      apiVersion: client.authentication.k8s.io/v1
      command: canary-command
      args: [canary-argument]
`, server, base64.StdEncoding.EncodeToString(ca)))
	}
	secret := func(name string, data map[string][]byte) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "alpha"}, Data: data}
	}
	upstream := config("https://canary-login:canary-password@gate.example:9443/k8s/canary-path/?token=canary-query#canary-fragment")
	cached := fake.NewSimpleClientset(secret("renew", map[string][]byte{"kubeconfig": config("https://canary-old"), "re-kubeconfig": upstream}),
		secret("self-sveltos-kubeconfig", map[string][]byte{"any": config("https://10.0.0.1:443")}),
		secret("unrelated", map[string][]byte{"config": []byte(`{"auths":{"canary":{}}}`), "password": []byte("canary")}),
		secret("ca", map[string][]byte{"ca.crt": ca}),
		secret("broken-sveltos-kubeconfig", map[string][]byte{"data": []byte("canary-parse: [")}),
		secret("empty-sveltos-kubeconfig", map[string][]byte{"data": config("")}),
		secret("bad-sveltos-kubeconfig", map[string][]byte{"data": config("ftp://canary-host")}),
		secret("api-kubeconfig", map[string][]byte{"value": bytes.Replace(config("http://api.example"), []byte("proxy-url:"), []byte("insecure-skip-tls-verify: true\n    proxy-url:"), 1), "other": upstream}))
	t.Cleanup(k8s.SwapResourceCacheForTest(nil))
	t.Cleanup(k8s.ResetResourceCache)
	if err := k8s.InitScopedTestResourceCache(cached, map[string]k8score.ResourceScope{k8score.Secrets: {Enabled: true, Namespace: "alpha"}}); err != nil {
		t.Fatal(err)
	}
	gets := new(atomic.Int32)
	client, err := kubernetes.NewForConfig(&rest.Config{Host: "https://invalid.example", Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		gets.Add(1)
		if r.URL.Path != "/api/v1/namespaces/beta/secrets/named" || r.Method != "GET" {
			return nil, fmt.Errorf("unexpected GET")
		}
		data, _ := json.Marshal(secret("named", map[string][]byte{"only": config("https://beta.example")}))
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(data))}, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	old := k8s.SetTestClient(client)
	t.Cleanup(func() { k8s.SetTestClient(old) })
	sc := schema.GroupVersionResource{Group: sveltos.ClusterGroup, Version: "v1beta1", Resource: "sveltosclusters"}
	capi := schema.GroupVersionResource{Group: "cluster.x-k8s.io", Version: "v1beta1", Resource: "clusters"}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{sc: "SveltosClusterList", capi: "ClusterList"})
	var resources []k8s.APIResource
	for gvr, kind := range map[schema.GroupVersionResource]string{sc: "SveltosCluster", capi: "Cluster"} {
		resources = append(resources, k8s.APIResource{Group: gvr.Group, Version: gvr.Version, Name: gvr.Resource, Kind: kind, Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}})
	}
	add := func(gvr schema.GroupVersionResource, ns, name, spec string) {
		kind := "SveltosCluster"
		if gvr == capi {
			kind = "Cluster"
		}
		u := &unstructured.Unstructured{}
		if err := u.UnmarshalJSON([]byte(fmt.Sprintf(`{"apiVersion":"%s","kind":"%s","metadata":{"namespace":"%s","name":"%s"},"spec":%s}`, gvr.GroupVersion(), kind, ns, name, spec))); err != nil {
			t.Fatal(err)
		}
		if _, err := dyn.Resource(gvr).Namespace(ns).Create(t.Context(), u, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	add(capi, "alpha", "api", "{}")
	for name, spec := range map[string]string{
		"renewed":     `{"kubeconfigName":"renew","kubeconfigKeyName":"re-kubeconfig"}`,
		"ambiguous":   `{"kubeconfigName":"unrelated"}`,
		"object":      `{"kubeconfigName":"unrelated","kubeconfigKeyName":"config"}`,
		"missing-key": `{"kubeconfigName":"renew","kubeconfigKeyName":"missing"}`,
		"pull":        `{"pullMode":true}`,
		"identity":    `{"pullMode":true,"workloadIdentity":{"endpoint":"https://identity.example","caSecretRef":{"name":"ca"}}}`,
		"system":      `{"workloadIdentity":{"endpoint":"https://system.example"}}`,
		"self":        "{}", "missing": "{}", "empty": "{}", "bad": "{}", "broken": "{}",
	} {
		add(sc, "alpha", name, spec)
	}
	add(sc, "beta", "shared", `{"kubeconfigName":"named","kubeconfigKeyName":"only"}`)
	add(sc, "beta", "other", `{"kubeconfigName":"named"}`)
	add(sc, "beta", "unreadable", "{}")
	add(sc, "install", "protected", "{}")
	if err := k8s.InitTestDynamicResourceCache(dyn, resources); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestDynamicState)
	for _, gvr := range []schema.GroupVersionResource{sc, capi} {
		if _, err := k8s.GetDynamicResourceCache().ListBlockingReadOnlyContext(t.Context(), gvr, "", 3*time.Second); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(k8s.SetTestProtectedNamespace("https://invalid.example", "install"))
	return resources, gets, fingerprints
}
