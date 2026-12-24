package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	clientsetscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/helm"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/readreason"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
	"github.com/skyhook-io/radar/pkg/topology"
)

// A blocked person's read check agrees with the rule: reading or listing
// Secrets in a blocked namespace is "no" without asking Kubernetes. Every
// other read is Kubernetes' call. Owners have the same limits.
func TestCanReadUserSAR_RadarsNamespace(t *testing.T) {
	asked := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"kind":"SubjectAccessReview","apiVersion":"authorization.k8s.io/v1","status":{"allowed":true}}`))
	}))
	t.Cleanup(api.Close)
	client, err := kubernetes.NewForConfig(&rest.Config{Host: api.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.SetTestProtectedNamespace(api.URL, "radar"))
	user := &auth.User{Username: "alice", Groups: []string{"radar:member"}}
	owner := &auth.User{Username: "olivia", Groups: []string{"radar:owner"}}
	asked = 0
	if allowed, _ := canReadUserSARWith(context.Background(), client, owner, "", "secrets", "radar", "get"); allowed || asked != 0 {
		t.Errorf("owner get secrets in radar: allowed = %v, asked Kubernetes %d times; want a local refusal", allowed, asked)
	}

	for _, tt := range []struct {
		group, resource, namespace, verb string
		want                             bool
	}{
		{"", "secrets", "radar", "get", false},
		{"", "secrets", "radar", "watch", false},
		{"", "secrets", "radar", "list", false},
		{"", "pods", "radar", "list", true},
		{"", "configmaps", "radar", "get", true},
		{"", "secrets", "shop", "list", true},
		{"", "secrets", "", "list", true},
	} {
		asked = 0
		allowed, authoritative := canReadUserSARWith(context.Background(), client, user, tt.group, tt.resource, tt.namespace, tt.verb)
		if allowed != tt.want || !authoritative || (asked == 1) != tt.want {
			t.Errorf("%s %s in %q: allowed = %v, authoritative = %v, asked Kubernetes %d times; want allowed = %v", tt.verb, tt.resource, tt.namespace, allowed, authoritative, asked, tt.want)
		}
	}
}

// The sealing certificate stays readable when the controller shares Radar's
// namespace: it is a public certificate, and Radar alone picks the Service,
// port and path from the controller it discovered. Nothing in the request
// can point the fetch at anything else in that namespace.
func TestSealedSecretsCertInRadarsNamespaceCannotBeSteered(t *testing.T) {
	seedSealedSecretsCertFixture(t)
	certPEM, _ := sealingCertRSA()
	f := newFakeCertAPIServer(t, certPEM)
	f.grantProxyName = certProxyName
	useFakeAPIServer(t, f)
	t.Cleanup(k8s.SetTestProtectedNamespace(f.URL, "kube-system"))
	prevForce := k8s.ForceInCluster
	k8s.ForceInCluster = true
	prevDial := sealedSecretsCertDialContext
	var dialed []string
	sealedSecretsCertDialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialed = append(dialed, addr)
		return (&net.Dialer{}).DialContext(ctx, network, f.Listener.Addr().String())
	}
	t.Cleanup(func() {
		k8s.ForceInCluster = prevForce
		sealedSecretsCertDialContext = prevDial
	})
	env := newAuthTestServer(t)

	resp := env.authGet(t, "/api/sealedsecrets/cert?sealedSecretNamespace=team&service=radar&name=radar&port=9280&path=/api/health&namespace=kube-system", "dana", "team-a")
	got, _ := decodeCert(t, resp, http.StatusOK)
	if got.CertPEM != string(certPEM) {
		t.Fatalf("cert = %q, want the controller's certificate", got.CertPEM)
	}
	if len(dialed) != 1 || dialed[0] != "sealed-secrets-controller.kube-system.svc:8080" {
		t.Fatalf("dialed %v, want only the controller's Service", dialed)
	}
	reqs := f.certRequests()
	if len(reqs) != 1 || reqs[0].URL.Path != sealedSecretsCertPath || reqs[0].URL.RawQuery != "" {
		t.Fatalf("requests %v, want one GET of %s", requestPaths(reqs), sealedSecretsCertPath)
	}
}

// The endpoints the UI asks before offering an action agree with the guard:
// Kubernetes would allow all of it here, and the answer in Radar's own
// namespace is still no, including for Pod eviction.
func TestActionAnswersInRadarsNamespace(t *testing.T) {
	s := setupTypedAndDynamicK8sRoundTripStub(t, func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "accessreviews"):
			// The typed client sends protobuf, the dynamic one JSON.
			body, _ := io.ReadAll(r.Body)
			obj, _, err := clientsetscheme.Codecs.UniversalDeserializer().Decode(body, nil, nil)
			if err != nil {
				t.Errorf("decode review: %v", err)
			}
			switch review := obj.(type) {
			case *authv1.SubjectAccessReview:
				review.TypeMeta = metav1.TypeMeta{Kind: "SubjectAccessReview", APIVersion: "authorization.k8s.io/v1"}
				review.Status.Allowed = true
			case *authv1.SelfSubjectAccessReview:
				review.TypeMeta = metav1.TypeMeta{Kind: "SelfSubjectAccessReview", APIVersion: "authorization.k8s.io/v1"}
				review.Status.Allowed = true
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(obj)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/deployments/web"):
			ns := strings.Split(r.URL.Path, "/")[5]
			_ = json.NewEncoder(w).Encode(map[string]any{
				"apiVersion": "apps/v1", "kind": "Deployment",
				"metadata": map[string]any{"namespace": ns, "name": "web", "uid": "uid-" + ns, "resourceVersion": "10", "generation": int64(1)},
				"spec": map[string]any{"replicas": int64(2), "template": map[string]any{
					"metadata": map[string]any{"labels": map[string]any{"app": "web"}},
					"spec":     map[string]any{"containers": []any{map[string]any{"name": "web", "image": "web:1"}}},
				}},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
		}
		return w.Result(), nil
	})
	t.Cleanup(k8s.SetTestProtectedNamespace("http://apiserver.test", "radar"))
	user := &auth.User{Username: "alice", Groups: []string{"radar:member"}}

	access := func(action, body string) pkgactions.AccessVerdict {
		t.Helper()
		rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/"+action+"/access", body, user)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s access = %d: %s", action, rec.Code, rec.Body.String())
		}
		var resp pkgactions.AccessResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		return resp.Access
	}
	if got := access("apps/Deployment/restart", `{"target":{"namespace":"radar","name":"web"}}`); got != pkgactions.AccessDenied {
		t.Errorf("restart access in Radar's namespace = %q, want denied", got)
	}
	if got := access("apps/Deployment/restart", `{"target":{"namespace":"shop","name":"web"}}`); got != pkgactions.AccessAllowed {
		t.Errorf("restart access in another namespace = %q, want allowed", got)
	}
	if got := access("core/Pod/evict", `{"target":{"namespace":"radar","name":"radar-0"}}`); got != pkgactions.AccessDenied {
		t.Errorf("evict access in Radar's namespace = %q, want denied", got)
	}

	rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/restart/preview", `{"target":{"namespace":"radar","name":"web"}}`, user)
	if failure := decodeD4Error(t, rec); rec.Code != http.StatusForbidden || !k8s.IsBlockedRefusal(failure.Message) {
		t.Errorf("restart preview in Radar's namespace = %d %s, want Radar's own refusal", rec.Code, rec.Body.String())
	}
	if rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/restart/preview", `{"target":{"namespace":"shop","name":"web"}}`, user); rec.Code != http.StatusOK {
		t.Errorf("restart preview in another namespace = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := doD4Request(t, s.router, http.MethodPost, "/api/resource-actions/apps/Deployment/restart/preview", `{"target":{"namespace":"radar","name":"web"}}`, nil); rec.Code != http.StatusOK {
		t.Errorf("restart preview without sign-in = %d: %s", rec.Code, rec.Body.String())
	}

	capabilities := func(ns string) k8s.Capabilities {
		t.Helper()
		rec := doD4Request(t, s.router, http.MethodGet, "/api/capabilities?namespace="+ns, nil, user)
		if rec.Code != http.StatusOK {
			t.Fatalf("capabilities = %d: %s", rec.Code, rec.Body.String())
		}
		var caps k8s.Capabilities
		_ = json.Unmarshal(rec.Body.Bytes(), &caps)
		return caps
	}
	own := capabilities("radar")
	if own.Secrets || own.SecretsUpdate {
		t.Errorf("capabilities in Radar's namespace: secrets=%v secretsUpdate=%v, want neither", own.Secrets, own.SecretsUpdate)
	}
	if own.Exec || own.PortForward || own.HelmWrite || own.PodDebug || own.WorkloadWrites != (k8s.WorkloadWritePermissions{}) {
		t.Errorf("capabilities in Radar's namespace offer exec=%v portForward=%v helmWrite=%v podDebug=%v writes=%+v, want none", own.Exec, own.PortForward, own.HelmWrite, own.PodDebug, own.WorkloadWrites)
	}
	if !own.Logs {
		t.Error("capabilities in Radar's namespace: logs = false, want reading logs still allowed")
	}
	if !own.NamespaceProtected || own.PortForward {
		t.Errorf("capabilities in Radar's namespace: namespaceProtected=%v portForward=%v, want blocked and no port-forward", own.NamespaceProtected, own.PortForward)
	}
	if other := capabilities("shop"); other.NamespaceProtected {
		t.Error("capabilities in another namespace: namespaceProtected = true")
	}
	if other := capabilities("shop"); !other.Exec || !other.WorkloadWrites.Deployments || !other.Secrets || !other.SecretsUpdate {
		t.Errorf("capabilities in another namespace: exec=%v deployments=%v secrets=%v secretsUpdate=%v, want all", other.Exec, other.WorkloadWrites.Deployments, other.Secrets, other.SecretsUpdate)
	}

	// Features that run a command in a Pod ask through this grant.
	radarExec := requestWithUser(http.MethodGet, "/", user)
	if allowed, checked := s.grantDecision(radarExec, Grant{Verb: "create", Resource: "pods", Subresource: "exec", Namespace: "radar"}); allowed || !checked {
		t.Errorf("exec grant in Radar's namespace = %v (checked %v), want a definite no", allowed, checked)
	}
	if allowed, _ := s.grantDecision(radarExec, Grant{Verb: "create", Resource: "pods", Subresource: "exec", Namespace: "shop"}); !allowed {
		t.Error("exec grant in another namespace = false, want Kubernetes' yes")
	}
	if allowed, _ := s.grantDecision(radarExec, Grant{Verb: "get", Resource: "pods", Subresource: "log", Namespace: "radar"}); !allowed {
		t.Error("log grant in Radar's namespace = false, want reading logs still allowed")
	}
}

// A terminal into Radar's own namespace is refused as a plain 403 with the
// reason, before the connection is upgraded. Anywhere else, and without
// sign-in, the connection is upgraded as before.
func TestPodExecInRadarsNamespaceIsRefusedBeforeTheUpgrade(t *testing.T) {
	s := setupTypedAndDynamicK8sRoundTripStub(t, func(r *http.Request) (*http.Response, error) {
		return nil, errors.New("no API server in this test")
	})
	t.Cleanup(k8s.SetTestProtectedNamespace("http://apiserver.test", "radar"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if name := r.Header.Get("X-Test-User"); name != "" {
			r = r.WithContext(auth.ContextWithUser(r.Context(), &auth.User{Username: name, Groups: []string{r.Header.Get("X-Test-Group")}}))
		}
		s.router.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	open := func(namespace, user string) (*websocket.Conn, *http.Response, error) {
		headers := http.Header{}
		if user != "" {
			headers.Set("X-Test-User", user)
			group := "radar:member"
			if user == "olivia" {
				group = "radar:owner"
			}
			headers.Set("X-Test-Group", group)
		}
		return websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/api/pods/"+namespace+"/web-0/exec?shell=sh&container=web", headers)
	}

	conn, resp, err := open("radar", "alice")
	if err == nil {
		conn.Close()
		t.Fatal("terminal into Radar's namespace was opened")
	}
	var body map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&body)
	if resp.StatusCode != http.StatusForbidden || !k8s.IsBlockedRefusal(body["error"]) {
		t.Fatalf("exec in Radar's namespace = %d %v, want 403 with Radar's own refusal", resp.StatusCode, body)
	}
	for _, tc := range []struct{ name, namespace, user string }{
		{"another namespace", "shop", "alice"},
		{"without sign-in", "radar", ""},
		{"owner elsewhere", "shop", "olivia"},
	} {
		conn, resp, err := open(tc.namespace, tc.user)
		if err != nil {
			status := 0
			if resp != nil {
				status = resp.StatusCode
			}
			t.Fatalf("%s: terminal was not opened: %v (status %d)", tc.name, err, status)
		}
		conn.Close()
	}
}

// Secrets in Radar's own namespace: a blocked member gets none of them from a
// list, whether one namespace or all are asked for, and opening one, or using
// one as a kubeconfig, gives Radar's reason instead of a permissions message.

func TestSecretsInRadarsNamespace(t *testing.T) {
	// Kubernetes lets the user read Secrets everywhere, or namespace by
	// namespace: the two take different paths through the read checks.
	for name, c := range map[string]struct{ clusterWide, namespacesCollected bool }{
		"Secrets readable cluster-wide":                {true, true},
		"Secrets readable per namespace":               {false, true},
		"Secrets readable cluster-wide, no Namespaces": {true, false},
	} {
		t.Run(name, func(t *testing.T) { testSecretsInRadarsNamespace(t, c.clusterWide, c.namespacesCollected) })
	}
}

func testSecretsInRadarsNamespace(t *testing.T, clusterWideSecrets, namespacesCollected bool) {
	// This test builds its own cache; the shared fixture comes back after.
	t.Cleanup(k8s.SwapResourceCacheForTest(nil))
	setupTypedAndDynamicK8sRoundTripStub(t, func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		w.Header().Set("Content-Type", "application/json")
		if !namespacesCollected && r.URL.Path == "/api/v1/namespaces" {
			// Radar may try to list them itself; its identity can't.
			w.WriteHeader(http.StatusForbidden)
			return w.Result(), nil
		}
		// Revealing a Secret's value re-reads it as the person.
		if parts := strings.Split(r.URL.Path, "/"); r.Method == http.MethodGet && len(parts) == 7 && parts[3] == "namespaces" && parts[5] == "secrets" {
			_ = json.NewEncoder(w).Encode(&corev1.Secret{TypeMeta: metav1.TypeMeta{Kind: "Secret", APIVersion: "v1"},
				ObjectMeta: metav1.ObjectMeta{Namespace: parts[4], Name: parts[6], UID: "uid", ResourceVersion: "1"},
				Data:       map[string][]byte{"value": []byte("raw")}})
			return w.Result(), nil
		}
		if !strings.HasSuffix(r.URL.Path, "accessreviews") {
			t.Errorf("Radar asked the API server for %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return w.Result(), nil
		}
		body, _ := io.ReadAll(r.Body)
		obj, _, err := clientsetscheme.Codecs.UniversalDeserializer().Decode(body, nil, nil)
		if err != nil {
			t.Errorf("decode review: %v", err)
		}
		if review, ok := obj.(*authv1.SubjectAccessReview); ok {
			review.TypeMeta = metav1.TypeMeta{Kind: "SubjectAccessReview", APIVersion: "authorization.k8s.io/v1"}
			attrs := review.Spec.ResourceAttributes
			review.Status.Allowed = clusterWideSecrets || attrs.Resource != "secrets" || attrs.Namespace != ""
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(obj)
		return w.Result(), nil
	})
	t.Cleanup(k8s.SetTestProtectedNamespace("http://apiserver.test", "radar"))
	secret := func(ns, name string) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}, Data: map[string][]byte{"value": []byte("raw")}}
	}
	namespace := func(name string) *corev1.Namespace {
		return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}
	}
	leaf := sealingKeyPEM(t, time.Now())
	tlsSecret := func(ns, name string) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}, Type: corev1.SecretTypeTLS,
			Data: map[string][]byte{"tls.crt": leaf, "tls.key": []byte("key")}}
	}
	argoCluster := func(ns, name, dest string) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name, Labels: map[string]string{argoClusterSecretLabel: "cluster"}},
			Data: map[string][]byte{"name": []byte(dest), "server": []byte("https://" + dest + ".example")}}
	}
	// A Radar that doesn't collect Namespaces can't enumerate them; the blocked
	// namespaces must still be left out by themselves, not take every other
	// namespace with them.
	initCache := k8s.InitTestResourceCache
	if !namespacesCollected {
		initCache = func(client kubernetes.Interface) error { return k8s.InitTestResourceCacheWithout(client, "namespaces") }
	}
	if err := initCache(fake.NewClientset(namespace("radar"), namespace("shop"),
		secret("radar", "token"), secret("radar", "workload-kubeconfig"), secret("shop", "token"),
		tlsSecret("radar", "tls-radar"), tlsSecret("shop", "tls-shop"),
		argoCluster("radar", "argo-blocked", "blocked-dest"), argoCluster("shop", "argo-shop", "shop-dest"))); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetResourceCache)
	// Sign-in is on, so the per-user read checks run.
	env := newAuthTestServer(t)
	get := func(path, group string) (int, []byte) {
		t.Helper()
		resp := env.authGet(t, path, "alice", group)
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, body
	}
	type listed struct {
		Items []struct {
			Metadata struct{ Namespace, Name string }
			Data     map[string]*string
		}
	}
	// valuesBy lists path as group and returns each Secret's value by
	// namespace/name, or the status when the list fails. Lists mask values,
	// so a listed Secret maps to nil.
	valuesBy := func(path, group string) (map[string]*string, int) {
		t.Helper()
		code, raw := get(path, group)
		if code != http.StatusOK {
			return nil, code
		}
		var list listed
		if err := json.Unmarshal(raw, &list); err != nil {
			t.Fatal(err)
		}
		out := map[string]*string{}
		for _, item := range list.Items {
			out[item.Metadata.Namespace+"/"+item.Metadata.Name] = item.Data["value"]
		}
		return out, code
	}

	// A blocked member gets no Secret from Radar's namespace in any list:
	// not its value, not its name.
	if values, code := valuesBy("/api/resources/secrets?namespaces=radar", "radar:member"); code == http.StatusOK && len(values) != 0 {
		t.Errorf("member list of radar = %v, want no Secret of Radar's namespace", values)
	}
	// Refused, it says the namespace is blocked in Radar, not that the
	// member's Kubernetes RBAC denies it.
	if code, raw := get("/api/resources/secrets?namespaces=radar", "radar:member"); code != http.StatusForbidden {
		t.Errorf("member list of radar = %d %s, want 403", code, raw)
	} else {
		var body struct {
			Error     string `json:"error"`
			ErrorCode string `json:"error_code"`
		}
		_ = json.Unmarshal(raw, &body)
		if !k8s.IsBlockedRefusal(body.Error) || body.ErrorCode != "user_forbidden" {
			t.Errorf("member list of radar refused with %s, want user_forbidden and Radar's own refusal", raw)
		}
	}
	if clusterWideSecrets {
		values, code := valuesBy("/api/resources/secrets", "radar:member")
		if code != http.StatusOK {
			t.Fatalf("member list of all namespaces = %d", code)
		}
		for key := range values {
			if strings.HasPrefix(key, "radar/") {
				t.Errorf("member list of all namespaces includes %s", key)
			}
		}
		if _, ok := values["shop/token"]; !ok {
			t.Errorf("member list of all namespaces = %v, want shop/token", values)
		}
	}
	if _, code := valuesBy("/api/resources/secrets?namespaces=radar", "radar:owner"); code != http.StatusForbidden {
		t.Errorf("owner list = %d, want 403", code)
	}

	// Search and the AI reads take their own paths through the read checks.
	for _, path := range []string{"/api/search?q=token&kinds=secrets", "/api/search?q=token", "/api/ai/resources/secrets", "/api/ai/resources/secrets?namespaces=radar"} {
		if !clusterWideSecrets && !strings.Contains(path, "namespaces=") && strings.HasPrefix(path, "/api/ai/") {
			continue
		}
		code, raw := get(path, "radar:member")
		if strings.Contains(string(raw), "workload-kubeconfig") || strings.Contains(string(raw), `"namespace":"radar","name":"token"`) {
			t.Errorf("member %s = %d, names a Secret of Radar's namespace: %s", path, code, raw)
		}
		// The AI's bare list answers the whole request or nothing, and says
		// which namespace was withheld.
		if path == "/api/ai/resources/secrets" && (code != http.StatusForbidden || !strings.Contains(string(raw), `"names":["radar"]`)) {
			t.Errorf("member %s = %d %s, want 403 naming radar as withheld", path, code, raw)
		}
		// Search reaches Secrets only with a cluster-wide grant.
		if code, raw := get(path, "radar:owner"); clusterWideSecrets && strings.Contains(path, "kinds=secrets") && (code != http.StatusOK || strings.Contains(string(raw), `"namespace":"radar","name":"token"`)) {
			t.Errorf("owner %s = %d, unexpected protected Secret or error: %s", path, code, raw)
		}
	}
	// Views built from Secret contents: certificates found in TLS Secrets,
	// their expiry, and Argo CD's cluster Secrets.
	for _, tt := range []struct{ path, blocked, other string }{
		{"/api/certificates", "tls-radar", "tls-shop"},
		{"/api/secrets/certificate-expiry", "tls-radar", "tls-shop"},
		{"/api/argo/destinations", "blocked-dest", "shop-dest"},
	} {
		if !clusterWideSecrets && tt.path != "/api/argo/destinations" {
			continue
		}
		code, raw := get(tt.path, "radar:member")
		if strings.Contains(string(raw), tt.blocked) {
			t.Errorf("member %s = %d, shows %s from Radar's namespace: %s", tt.path, code, tt.blocked, raw)
		}
		if code != http.StatusOK || !strings.Contains(string(raw), tt.other) {
			t.Errorf("member %s = %d %s, want %s from another namespace", tt.path, code, raw, tt.other)
		}
		if code, raw := get(tt.path, "radar:owner"); code != http.StatusOK || strings.Contains(string(raw), tt.blocked) {
			t.Errorf("owner %s = %d %s, should omit %s", tt.path, code, raw, tt.blocked)
		}
	}

	if code, raw := get("/api/ai/resources/secrets/radar/token", "radar:member"); code != http.StatusForbidden {
		t.Errorf("member AI get of radar/token = %d %s, want 403", code, raw)
	}

	want := `Blocked in Radar: you can't read Secrets in namespace "radar" here. Use kubectl, or ask a cluster admin.`
	for _, path := range []string{
		"/api/resources/secrets/radar/token",
		"/api/capi/clusters/radar/workload/kubeconfig",
	} {
		code, raw := get(path, "radar:member")
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		if code != http.StatusForbidden || body["error"] != want {
			t.Errorf("%s = %d %s, want 403 %q", path, code, raw, want)
		}
	}
	if code, raw := get("/api/resources/secrets/radar/token", "radar:owner"); code != http.StatusForbidden {
		t.Errorf("owner opening a Secret in Radar's namespace = %d %s, want 403", code, raw)
	}
	if code, raw := get("/api/resources/secrets/shop/token", "radar:member"); code != http.StatusOK || !strings.Contains(string(raw), `"name":"token","namespace":"shop"`) {
		t.Errorf("a Secret in another namespace = %d %s, want 200 and shop/token", code, raw)
	}

	// Revealing a value: refused in Radar's namespace for a blocked member,
	// also refused for owners.
	reveal := func(ns, group string) (int, string) {
		t.Helper()
		resp := env.authPost(t, "/api/secrets/"+ns+"/token/reveal", "alice", group, `{"uid":"uid","resourceVersion":"1","key":"value"}`)
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw)
	}
	if code, raw := reveal("radar", "radar:member"); code != http.StatusForbidden || !strings.Contains(raw, "Blocked in Radar") {
		t.Errorf("member reveal in Radar's namespace = %d %s, want 403 blocked in Radar", code, raw)
	}
	if code, raw := reveal("radar", "radar:owner"); code != http.StatusForbidden || strings.Contains(raw, "cmF3") {
		t.Errorf("owner reveal in Radar's namespace = %d %s, want refusal", code, raw)
	}
	if code, raw := reveal("shop", "radar:member"); code != http.StatusOK || !strings.Contains(raw, "cmF3") {
		t.Errorf("member reveal in another namespace = %d %s, want the value", code, raw)
	}
}

// Where Secrets are read live as the caller, a refused list of Radar's own
// namespace gives Radar's reason, not "Kubernetes doesn't allow you".
func TestLiveSecretListFailureInRadarsNamespaceGivesRadarsReason(t *testing.T) {
	t.Cleanup(k8s.SetTestProtectedNamespace("http://apiserver.test", "radar"))
	reason, _ := k8s.BlockedRefusal(&auth.User{Username: "alice", Groups: []string{"radar:member"}}, "radar", "list", "", "secrets", "", "")
	refused := apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "", errors.New(reason))
	refused.ErrStatus.Message = reason
	if failure := liveSecretFailure(fmt.Errorf("list Secrets: %w", refused), []string{"radar"}, 0); failure.code != readreason.UserForbidden || failure.message != reason {
		t.Fatalf("failure = %s %q, want %s %q", failure.code, failure.message, readreason.UserForbidden, reason)
	}
}

// Live topology frames keep Secret nodes of blocked namespaces from a person
// whose cluster-wide grant would otherwise cover them.
func TestAuthorizedSecretTuplesSkipBlockedNamespaces(t *testing.T) {
	t.Cleanup(k8s.SetTestProtectedNamespace("http://apiserver.test", "radar"))
	topo := &topology.Topology{Nodes: []topology.Node{
		{ID: "secret/radar/token", Kind: topology.KindSecret, Data: map[string]any{"namespace": "radar"}},
		{ID: "secret/shop/token", Kind: topology.KindSecret, Data: map[string]any{"namespace": "shop"}},
	}}
	member := &auth.User{Username: "alice", Groups: []string{"radar:member"}}
	owner := &auth.User{Username: "olivia", Groups: []string{"radar:owner"}}
	// Kubernetes allows Secrets everywhere; the blocked rule is the only "no".
	authorizeAs := func(user *auth.User) func(group, resource, namespace, verb string) bool {
		return func(group, resource, namespace, verb string) bool {
			_, refused := k8s.BlockedRefusal(user, namespace, verb, group, resource, "", "")
			return !refused
		}
	}
	got := authorizedSecretTuples(topo, authorizeAs(member))
	if got[topology.SARTuple{Resource: "secrets", Namespace: "radar"}] || !got[topology.SARTuple{Resource: "secrets", Namespace: "shop"}] {
		t.Errorf("member = %v, want shop only", got)
	}
	got = authorizedSecretTuples(topo, authorizeAs(owner))
	if got[topology.SARTuple{Resource: "secrets", Namespace: "radar"}] || !got[topology.SARTuple{Resource: "secrets", Namespace: "shop"}] {
		t.Errorf("owner = %v, want shop only", got)
	}
}

// Opening a GitOps object's destination cluster reads Argo CD's cluster
// Secrets from the cache and a Flux kubeconfig Secret live (the person's own
// client refuses that one). With Argo CD and the Flux Secret in Radar's own
// namespace, both members and owners are refused.
func TestGitOpsDestinationInRadarsNamespace(t *testing.T) {
	t.Cleanup(k8s.SwapResourceCacheForTest(nil))
	kubeconfig := "apiVersion: v1\nkind: Config\nclusters:\n- name: c\n  cluster:\n    server: https://flux-dest.example\n"
	s := setupTypedAndDynamicK8sRoundTripStub(t, func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/namespaces/radar/applications/web"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"apiVersion": "argoproj.io/v1alpha1", "kind": "Application",
				"metadata": map[string]any{"namespace": "radar", "name": "web"},
				"spec":     map[string]any{"destination": map[string]any{"name": "blocked-dest", "namespace": "web"}},
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/namespaces/radar/kustomizations/web"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"apiVersion": "kustomize.toolkit.fluxcd.io/v1", "kind": "Kustomization",
				"metadata": map[string]any{"namespace": "radar", "name": "web"},
				"spec":     map[string]any{"kubeConfig": map[string]any{"secretRef": map[string]any{"name": "spoke"}}},
			})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/namespaces/radar/secrets/spoke"):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"apiVersion": "v1", "kind": "Secret",
				"metadata": map[string]any{"namespace": "radar", "name": "spoke"},
				"data":     map[string]any{"value": []byte(kubeconfig)},
			})
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
		return w.Result(), nil
	})
	t.Cleanup(k8s.SetTestProtectedNamespace("http://apiserver.test", "radar"))
	argoCluster := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Namespace: "radar", Name: "argo-blocked", Labels: map[string]string{argoClusterSecretLabel: "cluster"}},
		Data:       map[string][]byte{"name": []byte("blocked-dest"), "server": []byte("https://blocked-dest.example")},
	}
	if err := k8s.InitTestResourceCache(fake.NewClientset(argoCluster)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetResourceCache)

	member := &auth.User{Username: "alice", Groups: []string{"radar:member"}}
	owner := &auth.User{Username: "bob", Groups: []string{"radar:owner"}}
	destination := func(kind string, user *auth.User) (int, gitOpsDestinationResponse, string) {
		t.Helper()
		rec := doD4Request(t, s.router, http.MethodGet, "/api/gitops/destination/"+kind+"/radar/web", nil, user)
		var resp gitOpsDestinationResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		return rec.Code, resp, rec.Body.String()
	}

	if code, resp, body := destination("applications", member); code != http.StatusOK || resp.Server != "" {
		t.Errorf("member, Argo destination = %d %s, want no server", code, body)
	}
	if code, resp, body := destination("applications", owner); code != http.StatusOK || resp.Server != "" {
		t.Errorf("owner, Argo destination = %d %s, want no server", code, body)
	}
	if code, _, body := destination("kustomizations", member); code != http.StatusForbidden || !k8s.IsBlockedRefusal(body) {
		t.Errorf("member, Flux destination = %d %s, want Radar's refusal", code, body)
	}
	if code, _, body := destination("kustomizations", owner); code != http.StatusForbidden || !k8s.IsBlockedRefusal(body) {
		t.Errorf("owner, Flux destination = %d %s, want refusal", code, body)
	}
}

func TestSelfUpgradeInProtectedNamespace(t *testing.T) {
	t.Setenv("MY_POD_NAMESPACE", "radar")
	t.Setenv("MY_DEPLOYMENT_NAME", "radar")
	const deployment = `{"kind":"Deployment","apiVersion":"apps/v1","metadata":{"name":"radar","namespace":"radar"},"spec":{"template":{"spec":{"containers":[{"name":"radar","image":"ghcr.io/skyhook-io/radar:1.8.0"}]}}}}`
	payload, err := json.Marshal(map[string]any{"name": "radar", "namespace": "radar", "version": 1, "manifest": deployment, "info": map[string]string{"status": "deployed"}})
	if err != nil {
		t.Fatal(err)
	}
	secret := helmReleaseSecretFixture(base64.StdEncoding.EncodeToString(payload))
	secret.Namespace = "radar"
	secret.Name = "sh.helm.release.v1.radar.v1"
	secret.Labels["name"] = "radar"
	secret.Labels["version"] = "1"
	const path = "/apis/apps/v1/namespaces/radar/deployments/radar"
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Impersonate-User") != "" {
			t.Error("expected self-upgrade to use Radar's identity")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /version":
			_, _ = io.WriteString(w, `{"major":"1","minor":"30","gitVersion":"v1.30.0"}`)
		case "GET " + path:
			_, _ = io.WriteString(w, deployment)
		case "GET /api/v1/namespaces/radar/secrets":
			_ = json.NewEncoder(w).Encode(corev1.SecretList{Items: []corev1.Secret{*secret}})
		case "PATCH " + path:
			body, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(body), "ghcr.io/skyhook-io/radar:1.9.0") {
				t.Errorf("unexpected patch: %s", body)
			}
			_, _ = io.WriteString(w, deployment)
		default:
			t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)
	cfg := &rest.Config{Host: api.URL}
	prev := k8s.SetTestClient(kubernetes.NewForConfigOrDie(cfg))
	t.Cleanup(func() { k8s.SetTestClient(prev) })
	old := k8s.SetTestConfig(cfg)
	t.Cleanup(func() { k8s.SetTestConfig(old) })
	helm.ResetTestClient()
	helm.Initialize(nil)
	t.Cleanup(helm.ResetTestClient)
	t.Cleanup(k8s.SetTestProtectedNamespace(api.URL, "radar"))
	for role, want := range map[string]int{"radar:member": http.StatusForbidden, "radar:owner": http.StatusOK} {
		req := httptest.NewRequest(http.MethodPost, "/api/agent/self-upgrade", strings.NewReader(`{"image":"ghcr.io/skyhook-io/radar:1.9.0"}`))
		req = req.WithContext(auth.ContextWithUser(req.Context(), userWithGroups(role)))
		rec := httptest.NewRecorder()
		(&Server{}).handleSelfUpgrade(rec, req)
		if rec.Code != want {
			t.Fatalf("%s: got %d %s, want %d", role, rec.Code, rec.Body.String(), want)
		}
	}
}
