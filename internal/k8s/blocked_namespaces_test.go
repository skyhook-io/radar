package k8s

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/fields"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	clientsetscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"

	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/k8score"
	radarremotecommand "github.com/skyhook-io/radar/pkg/remotecommand"
)

const (
	writeRefusal  = `Blocked in Radar: you can't change anything, open a shell or forward a port in namespace "radar" here. Use Helm or kubectl, or ask a cluster admin.`
	secretRefusal = `Blocked in Radar: you can't read Secrets in namespace "radar" here. Use kubectl, or ask a cluster admin.`
)

// blockedUser is a signed-in person blocked namespaces apply to.
var blockedUser = &pkgauth.User{Username: "bob", Groups: []string{"radar:member"}}

// withInstallNamespace turns blocking on with no allowed groups and makes ns
// Radar's own namespace on the cluster at host, as an in-cluster start does.
// An empty ns is a desktop start, where nothing is blocked.
func withInstallNamespace(t *testing.T, host, ns string) {
	t.Helper()
	withBlocking(t, host, ns, BlockedNamespacesConfig{Enabled: true})
}

func withBlocking(t *testing.T, host, ns string, cfg BlockedNamespacesConfig) {
	t.Helper()
	t.Cleanup(SetTestBlockedNamespaces(host, ns, cfg))
}

func withServiceAccountNamespaceFile(t *testing.T, content *string) {
	t.Helper()
	prev := serviceAccountNamespaceFile
	t.Cleanup(func() { serviceAccountNamespaceFile = prev })
	serviceAccountNamespaceFile = filepath.Join(t.TempDir(), "namespace")
	if content != nil {
		if err := os.WriteFile(serviceAccountNamespaceFile, []byte(*content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSetInstallIdentity(t *testing.T) {
	str := func(s string) *string { return &s }
	inClusterCfg := &rest.Config{Host: "https://10.96.0.1:443"}
	tests := []struct {
		name      string
		inCluster bool
		file      *string // nil = no file
		env       string
		extra     []string
		want      string
		wantErr   bool
	}{
		{"desktop with nothing to block is an error", false, nil, "", nil, "", true},
		{"desktop ignores a stray MY_POD_NAMESPACE", false, nil, "radar", []string{"apps"}, "", false},
		{"remote cluster mode: a pod, but the config is a kubeconfig", false, str("radar"), "radar", []string{"radar"}, "", false},
		{"remote cluster mode with nothing listed is an error", false, str("radar"), "radar", nil, "", true},
		{"in-cluster: ServiceAccount namespace file", true, str("radar\n"), "", nil, "radar", false},
		{"in-cluster: the file wins over the env", true, str("radar"), "other", nil, "radar", false},
		{"in-cluster: env when the file is missing", true, nil, "radar", nil, "radar", false},
		{"in-cluster: env when the file is empty", true, str(" \n"), "radar", nil, "radar", false},
		{"in-cluster: neither is an error", true, nil, "", []string{"apps"}, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			withInstallNamespace(t, inClusterCfg.Host, "stale")
			ConfigureBlockedNamespaces(BlockedNamespacesConfig{Enabled: true, Namespaces: tt.extra})
			withServiceAccountNamespaceFile(t, tt.file)
			t.Setenv("MY_POD_NAMESPACE", tt.env)
			err := setInstallIdentity(inClusterCfg, tt.inCluster)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil && !strings.Contains(err.Error(), "MY_POD_NAMESPACE") && !strings.Contains(err.Error(), "--namespace-protection-additional-namespaces") {
				t.Errorf("err = %v, want it to name the setting to fix", err)
			}
			if err != nil {
				return
			}
			if got := InstallNamespace(); got != tt.want {
				t.Errorf("InstallNamespace() = %q, want %q", got, tt.want)
			}
			want := strings.Join(withOwnNamespace(tt.want, tt.extra), ",")
			if got := strings.Join(blockedNamespacesFor(inClusterCfg), ","); got != want {
				t.Errorf("blockedNamespacesFor(in-cluster config) = %q, want %q", got, want)
			}
			if got := strings.Join(blockedNamespacesFor(&rest.Config{Host: "https://other.example:6443"}), ","); got != strings.Join(tt.extra, ",") {
				t.Errorf("blockedNamespacesFor(another cluster) = %q, want only %q", got, tt.extra)
			}
		})
	}
}

func TestBlockedRefusal(t *testing.T) {
	withInstallNamespace(t, "https://api.example", "radar")
	type call struct{ namespace, verb, group, resource, subresource, name string }
	tests := []struct {
		name string
		call call
		want string // "" = allowed
	}{
		{"get pod", call{"radar", "get", "", "pods", "", "radar-0"}, ""},
		{"list pods", call{"radar", "list", "", "pods", "", ""}, ""},
		{"watch deployments", call{"radar", "watch", "apps", "deployments", "", ""}, ""},
		{"read pod log", call{"radar", "get", "", "pods", "log", "radar-0"}, ""},
		{"read pod status", call{"radar", "get", "", "pods", "status", "radar-0"}, ""},
		{"read configmap", call{"radar", "get", "", "configmaps", "", "radar"}, ""},
		{"read the Namespace", call{"", "get", "", "namespaces", "", "radar"}, ""},
		{"read the Namespace, namespace set", call{"radar", "get", "", "namespaces", "", "radar"}, ""},
		{"read a custom kind named secrets", call{"radar", "get", "example.com", "secrets", "", "x"}, ""},

		{"create pod", call{"radar", "create", "", "pods", "", ""}, writeRefusal},
		{"update deployment", call{"radar", "update", "apps", "deployments", "", "radar"}, writeRefusal},
		{"patch deployment", call{"radar", "patch", "apps", "deployments", "", "radar"}, writeRefusal},
		{"scale deployment", call{"radar", "update", "apps", "deployments", "scale", "radar"}, writeRefusal},
		{"delete pod", call{"radar", "delete", "", "pods", "", "radar-0"}, writeRefusal},
		{"deletecollection pods", call{"radar", "deletecollection", "", "pods", "", ""}, writeRefusal},
		{"create ServiceAccount token", call{"radar", "create", "", "serviceaccounts", "token", "radar"}, writeRefusal},
		{"evict pod", call{"radar", "create", "", "pods", "eviction", "radar-0"}, writeRefusal},
		{"read eviction subresource", call{"radar", "get", "", "pods", "eviction", "radar-0"}, ""},
		{"delete through eviction subresource", call{"radar", "delete", "", "pods", "eviction", "radar-0"}, writeRefusal},
		{"eviction on a custom kind named pods", call{"radar", "create", "example.com", "pods", "eviction", "x"}, writeRefusal},
		{"add ephemeral container", call{"radar", "patch", "", "pods", "ephemeralcontainers", "radar-0"}, writeRefusal},
		{"create custom resource", call{"radar", "create", "argoproj.io", "workflows", "", ""}, writeRefusal},
		{"unknown verb", call{"radar", "", "", "pods", "", "radar-0"}, writeRefusal},
		{"create secret", call{"radar", "create", "", "secrets", "", ""}, writeRefusal},

		{"exec over POST", call{"radar", "create", "", "pods", "exec", "radar-0"}, writeRefusal},
		{"exec over WebSocket GET", call{"radar", "get", "", "pods", "exec", "radar-0"}, writeRefusal},
		{"attach over GET", call{"radar", "get", "", "pods", "attach", "radar-0"}, writeRefusal},
		{"portforward over GET", call{"radar", "get", "", "pods", "portforward", "radar-0"}, writeRefusal},
		{"pod proxy GET", call{"radar", "get", "", "pods", "proxy", "radar-0"}, writeRefusal},
		{"service proxy GET", call{"radar", "get", "", "services", "proxy", "radar"}, writeRefusal},

		{"get secret", call{"radar", "get", "", "secrets", "", "radar-cloud-token"}, secretRefusal},
		{"list secrets", call{"radar", "list", "", "secrets", "", ""}, secretRefusal},
		{"watch secrets", call{"radar", "watch", "", "secrets", "", ""}, secretRefusal},

		{"delete the Namespace", call{"", "delete", "", "namespaces", "", "radar"}, writeRefusal},
		{"patch the Namespace", call{"", "patch", "", "namespaces", "", "radar"}, writeRefusal},
		{"finalize the Namespace", call{"", "update", "", "namespaces", "finalize", "radar"}, writeRefusal},
		{"update the Namespace status", call{"radar", "update", "", "namespaces", "status", "radar"}, writeRefusal},

		{"other namespace: create pod", call{"shop", "create", "", "pods", "", ""}, ""},
		{"other namespace: exec", call{"shop", "get", "", "pods", "exec", "web"}, ""},
		{"other namespace: get secret", call{"shop", "get", "", "secrets", "", "db"}, ""},
		{"other namespace: delete the Namespace", call{"", "delete", "", "namespaces", "", "shop"}, ""},
		{"other namespace: a pod named like Radar's namespace", call{"shop", "delete", "", "pods", "", "radar"}, ""},
		{"a custom cluster kind named namespaces", call{"", "delete", "example.com", "namespaces", "", "radar"}, ""},
		{"cluster-scoped: delete node", call{"", "delete", "", "nodes", "", "radar"}, ""},
		{"all namespaces: list secrets", call{"", "list", "", "secrets", "", ""}, ""},
		{"all namespaces: watch pods", call{"", "watch", "", "pods", "", ""}, ""},
		{"cluster-scoped: create namespace", call{"", "create", "", "namespaces", "", ""}, ""},
		{"cluster-scoped: patch node", call{"", "patch", "", "nodes", "", "n1"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := tt.call
			msg, refused := BlockedRefusal(blockedUser, c.namespace, c.verb, c.group, c.resource, c.subresource, c.name)
			if msg != tt.want || refused != (tt.want != "") {
				t.Fatalf("got (%q, %v), want %q", msg, refused, tt.want)
			}
			if IsBlockedRefusal("could not apply: "+msg) != refused {
				t.Errorf("IsBlockedRefusal(%q) = %v", msg, !refused)
			}
		})
	}
}

func TestBlockedRefusal_OffWithoutAnInstallNamespace(t *testing.T) {
	withInstallNamespace(t, "", "")
	for _, c := range [][6]string{
		{"radar", "create", "", "pods", "", ""},
		{"radar", "get", "", "pods", "exec", "radar-0"},
		{"radar", "get", "", "secrets", "", "radar-cloud-token"},
		{"", "delete", "", "namespaces", "", ""},
		{"", "create", "", "pods", "", ""},
	} {
		if msg, refused := BlockedRefusal(blockedUser, c[0], c[1], c[2], c[3], c[4], c[5]); refused || msg != "" {
			t.Errorf("%v: got (%q, %v), want allowed", c, msg, refused)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestBlockedNamespacesTransport(t *testing.T) {
	const prefix = "/k8s/clusters/c-1"
	const notRadar = "metadata.namespace!=radar"
	tests := []struct {
		name, method, path, prefix string
		want                       string // "" = sent on
		wantSelector               string // the fieldSelector sent on
	}{
		{"list pods", "GET", "/api/v1/namespaces/radar/pods", "", "", ""},
		{"watch pods", "GET", "/api/v1/namespaces/radar/pods?watch=true", "", "", ""},
		{"pod log", "GET", "/api/v1/namespaces/radar/pods/radar-0/log", "", "", ""},
		{"read the Namespace", "GET", "/api/v1/namespaces/radar", "", "", ""},
		{"list namespaces", "GET", "/api/v1/namespaces", "", "", ""},
		{"discovery", "GET", "/apis", "", "", ""},
		{"version", "GET", "/version", "", "", ""},
		{"non-resource path naming the namespace", "POST", "/healthz/namespaces/radar/pods", "", "", ""},
		{"path the parser rejects", "GET", "/api/v1/watch", "", "", ""},

		{"create pod", "POST", "/api/v1/namespaces/radar/pods", "", writeRefusal, ""},
		{"patch deployment", "PATCH", "/apis/apps/v1/namespaces/radar/deployments/radar", "", writeRefusal, ""},
		{"scale deployment", "PUT", "/apis/apps/v1/namespaces/radar/deployments/radar/scale", "", writeRefusal, ""},
		{"delete pod", "DELETE", "/api/v1/namespaces/radar/pods/radar-0", "", writeRefusal, ""},
		{"deletecollection pods", "DELETE", "/api/v1/namespaces/radar/pods", "", writeRefusal, ""},
		{"create custom resource", "POST", "/apis/argoproj.io/v1alpha1/namespaces/radar/workflows", "", writeRefusal, ""},
		{"unknown method", "OPTIONS", "/api/v1/namespaces/radar/pods", "", writeRefusal, ""},
		{"exec POST", "POST", "/api/v1/namespaces/radar/pods/radar-0/exec?command=sh", "", writeRefusal, ""},
		{"exec WebSocket GET", "GET", "/api/v1/namespaces/radar/pods/radar-0/exec?command=sh", "", writeRefusal, ""},
		{"attach GET", "GET", "/api/v1/namespaces/radar/pods/radar-0/attach", "", writeRefusal, ""},
		{"portforward GET", "GET", "/api/v1/namespaces/radar/pods/radar-0/portforward", "", writeRefusal, ""},
		{"service proxy GET", "GET", "/api/v1/namespaces/radar/services/radar:9280/proxy/api/health", "", writeRefusal, ""},
		{"legacy proxy prefix", "GET", "/api/v1/proxy/namespaces/radar/pods/radar-0", "", writeRefusal, ""},
		{"get secret", "GET", "/api/v1/namespaces/radar/secrets/radar-cloud-token", "", secretRefusal, ""},
		{"list secrets", "GET", "/api/v1/namespaces/radar/secrets", "", secretRefusal, ""},
		{"watch secrets", "GET", "/api/v1/namespaces/radar/secrets?watch=true", "", secretRefusal, ""},
		{"legacy watch prefix on secrets", "GET", "/api/v1/watch/namespaces/radar/secrets", "", secretRefusal, ""},
		{"delete the Namespace", "DELETE", "/api/v1/namespaces/radar", "", writeRefusal, ""},
		{"finalize the Namespace", "PUT", "/api/v1/namespaces/radar/finalize", "", writeRefusal, ""},

		{"other namespace: create pod", "POST", "/api/v1/namespaces/shop/pods", "", "", ""},
		{"other namespace: exec GET", "GET", "/api/v1/namespaces/shop/pods/web/exec", "", "", ""},
		{"other namespace: get secret", "GET", "/api/v1/namespaces/shop/secrets/db", "", "", ""},
		{"other namespace: delete the Namespace", "DELETE", "/api/v1/namespaces/shop", "", "", ""},
		{"all namespaces: list pods", "GET", "/api/v1/pods?fieldSelector=spec.nodeName%3Dn1", "", "", "spec.nodeName=n1"},
		{"cluster-scoped: create namespace", "POST", "/api/v1/namespaces", "", "", ""},
		{"cluster-scoped: cordon node", "PATCH", "/api/v1/nodes/n1", "", "", ""},
		// Whoever holds nodes/proxy already has node-level access; it is outside this guard.
		{"node proxy", "GET", "/api/v1/nodes/n1/proxy/pods", "", "", ""},

		{"all namespaces: list secrets", "GET", "/api/v1/secrets", "", "", notRadar},
		{"all namespaces: list secrets, paged", "GET", "/api/v1/secrets?limit=500&continue=abc", "", "", notRadar},
		{"all namespaces: watch secrets", "GET", "/api/v1/secrets?watch=true&resourceVersion=5", "", "", notRadar},
		{"all namespaces: legacy watch path", "GET", "/api/v1/watch/secrets", "", "", notRadar},
		{"all namespaces: secrets with a selector", "GET", "/api/v1/secrets?fieldSelector=type%3Dhelm.sh%2Frelease.v1", "", "", notRadar + ",type=helm.sh/release.v1"},
		{"all namespaces: selector asking for Radar's namespace", "GET", "/api/v1/secrets?fieldSelector=metadata.namespace%3Dradar", "", "", notRadar + ",metadata.namespace=radar"},
		{"all namespaces: selector ending in a backslash", "GET", "/api/v1/secrets?fieldSelector=type%3Dx%5C", "", "", notRadar + `,type=x\`},
		{"all namespaces: two selectors", "GET", "/api/v1/secrets?fieldSelector=type%3Da&fieldSelector=type%3Db", "", "", notRadar + ",type=a,type=b"},
		{"all namespaces: secrets behind a proxy path", "GET", prefix + "/api/v1/secrets", prefix, "", notRadar},
		{"other namespace: list secrets keeps its selector", "GET", "/api/v1/namespaces/shop/secrets?fieldSelector=type%3Da", "", "", "type=a"},
		{"a custom kind named secrets, all namespaces", "GET", "/apis/example.com/v1/secrets", "", "", ""},

		{"behind a proxy path: create pod", "POST", prefix + "/api/v1/namespaces/radar/pods", prefix, writeRefusal, ""},
		{"behind a proxy path: exec GET", "GET", prefix + "/api/v1/namespaces/radar/pods/radar-0/exec", prefix, writeRefusal, ""},
		{"behind a proxy path: get secret", "GET", prefix + "/api/v1/namespaces/radar/secrets/s", prefix, secretRefusal, ""},
		{"behind a proxy path: list pods", "GET", prefix + "/api/v1/namespaces/radar/pods", prefix, "", ""},
		{"behind a proxy path: other namespace", "POST", prefix + "/api/v1/namespaces/shop/pods", prefix, "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sent := false
			original := httptest.NewRequest(tt.method, "http://api.example"+tt.path, nil)
			originalQuery := original.URL.RawQuery
			guard := &blockedNamespacesTransport{namespaces: []string{"radar"}, pathPrefix: tt.prefix, next: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				sent = true
				if req.URL.Path != original.URL.Path {
					t.Errorf("path sent on = %q, want it unchanged", req.URL.Path)
				}
				sentQuery, wantQuery := req.URL.Query(), original.URL.Query()
				if got := sentQuery["fieldSelector"]; strings.Join(got, "|") != tt.wantSelector {
					t.Errorf("fieldSelector sent on = %q, want %q", got, tt.wantSelector)
				}
				if strings.HasPrefix(tt.wantSelector, notRadar) {
					// Where the API server accepts the selector, it never matches Radar's namespace.
					if sel, err := fields.ParseSelector(tt.wantSelector); err == nil && sel.Matches(fields.Set{"metadata.namespace": "radar", "type": "a"}) {
						t.Errorf("selector %q still matches Radar's namespace", tt.wantSelector)
					}
				}
				sentQuery.Del("fieldSelector")
				wantQuery.Del("fieldSelector")
				if sentQuery.Encode() != wantQuery.Encode() {
					t.Errorf("query sent on = %q, want the rest of %q unchanged", req.URL.RawQuery, originalQuery)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: req}, nil
			})}
			resp, err := guard.RoundTrip(original)
			if err != nil {
				t.Fatal(err)
			}
			if original.URL.RawQuery != originalQuery {
				t.Errorf("the caller's request was changed: query = %q", original.URL.RawQuery)
			}
			defer resp.Body.Close()
			if tt.want == "" {
				if !sent || resp.StatusCode != http.StatusOK {
					t.Fatalf("sent = %v, status = %d, want the request sent on", sent, resp.StatusCode)
				}
				return
			}
			var status metav1.Status
			if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
				t.Fatal(err)
			}
			if sent || resp.StatusCode != http.StatusForbidden || status.Reason != metav1.StatusReasonForbidden || status.Message != tt.want {
				t.Fatalf("sent = %v, status = %d %+v, want 403 %q", sent, resp.StatusCode, status, tt.want)
			}
		})
	}
}

func createPod(t *testing.T, cfg *rest.Config, namespace string) error {
	t.Helper()
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "p"}}
	return client.CoreV1().RESTClient().Post().Namespace(namespace).Resource("pods").Body(pod).Do(context.Background()).Error()
}

func getSecret(t *testing.T, cfg *rest.Config, namespace string) error {
	t.Helper()
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return client.CoreV1().RESTClient().Get().Namespace(namespace).Resource("secrets").Name("s").Do(context.Background()).Error()
}

func wantRefusal(t *testing.T, what string, err error, message string) {
	t.Helper()
	if !apierrors.IsForbidden(err) || !strings.Contains(err.Error(), message) {
		t.Errorf("%s: err = %v, want 403 %q", what, err, message)
	}
}

// Every kind of config UserRESTConfig returns refuses a pod create and a
// Secret read in Radar's namespace before anything is sent, and sends the same
// calls in another namespace as it did before.
func TestUserRESTConfig_RefusesRadarsNamespaceForEveryUser(t *testing.T) {
	tests := []struct {
		name string
		mode pkgauth.CredentialMode
		user *pkgauth.User
		// otherNamespace: whether a create and a Secret read elsewhere reach
		// the API server for this kind of user.
		otherCreate, otherSecret bool
	}{
		{"impersonated member", pkgauth.CredentialsImpersonate, &pkgauth.User{Username: "alice", Groups: []string{"radar:member"}}, true, true},
		{"user with a token", pkgauth.CredentialsUserToken, &pkgauth.User{Username: "oidc:alice", Groups: []string{"admins"}, Token: "alice-token"}, true, true},
		{"system identity", pkgauth.CredentialsUserToken, &pkgauth.User{Username: "radar:system:alerts:o1", Groups: []string{"radar:system"}, System: true}, false, true},
		{"user without a token", pkgauth.CredentialsUserToken, &pkgauth.User{Username: "oidc:bob", Groups: []string{"admins"}}, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			withCredentialMode(t, tt.mode)
			srv, seen := recordingAPIServer(t, map[string]bool{"get secrets": true, "create pods": true})
			withInstallNamespace(t, srv.URL, "radar")
			base := &rest.Config{Host: srv.URL, BearerToken: "sa-token", ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
			cfg := UserRESTConfig(base, tt.user)

			wantRefusal(t, "create pod in radar", createPod(t, cfg, "radar"), writeRefusal)
			wantRefusal(t, "get secret in radar", getSecret(t, cfg, "radar"), secretRefusal)
			// Not even a SubjectAccessReview: the guard answers first.
			if got := seen(); len(got) != 0 {
				t.Fatalf("requests reached the API server: %+v", got)
			}

			createErr, secretErr := createPod(t, cfg, "shop"), getSecret(t, cfg, "shop")
			reached := map[string]bool{}
			for _, r := range seen() {
				reached[r.method+" "+r.path] = true
			}
			if got := reached["POST /api/v1/namespaces/shop/pods"]; got != tt.otherCreate || (createErr == nil) != tt.otherCreate {
				t.Errorf("create pod in shop: reached = %v, err = %v, want reached = %v", got, createErr, tt.otherCreate)
			}
			if got := reached["GET /api/v1/namespaces/shop/secrets/s"]; got != tt.otherSecret || (secretErr == nil) != tt.otherSecret {
				t.Errorf("get secret in shop: reached = %v, err = %v, want reached = %v", got, secretErr, tt.otherSecret)
			}
			for _, r := range seen() {
				if strings.Contains(r.path, "/namespaces/radar/") {
					t.Errorf("request for Radar's namespace reached the API server: %+v", r)
				}
			}
		})
	}
}

// rest.Config.Wrap puts the newest wrapper outermost. The guard is added
// last, so it must answer before a wrapper the base config already carried.
func TestUserRESTConfig_GuardRunsBeforeOtherWrappers(t *testing.T) {
	srv, seen := recordingAPIServer(t, nil)
	withInstallNamespace(t, srv.URL, "radar")
	var inner []string
	base := &rest.Config{Host: srv.URL, BearerToken: "sa-token", ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
	base.Wrap(func(rt http.RoundTripper) http.RoundTripper {
		return roundTripFunc(func(req *http.Request) (*http.Response, error) {
			inner = append(inner, req.Method+" "+req.URL.Path)
			return rt.RoundTrip(req)
		})
	})
	cfg := UserRESTConfig(base, &pkgauth.User{Username: "alice", Groups: []string{"radar:member"}})

	wantRefusal(t, "create pod in radar", createPod(t, cfg, "radar"), writeRefusal)
	if len(inner) != 0 || len(seen()) != 0 {
		t.Fatalf("refused request went past the guard: wrapper saw %v, server saw %+v", inner, seen())
	}
	if err := createPod(t, cfg, "shop"); err != nil {
		t.Fatal(err)
	}
	if len(inner) != 1 || inner[0] != "POST /api/v1/namespaces/shop/pods" || len(seen()) != 1 {
		t.Fatalf("allowed request: wrapper saw %v, server saw %+v", inner, seen())
	}
}

func TestUserRESTConfig_BehindProxyPathStillRefusesRadarsNamespace(t *testing.T) {
	srv, seen := recordingAPIServer(t, nil)
	withInstallNamespace(t, srv.URL+"/k8s/clusters/c-1", "radar")
	base := &rest.Config{Host: srv.URL + "/k8s/clusters/c-1", BearerToken: "sa-token", ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
	cfg := UserRESTConfig(base, &pkgauth.User{Username: "alice"})

	wantRefusal(t, "create pod in radar", createPod(t, cfg, "radar"), writeRefusal)
	if got := seen(); len(got) != 0 {
		t.Fatalf("requests reached the API server: %+v", got)
	}
	if err := createPod(t, cfg, "shop"); err != nil {
		t.Fatal(err)
	}
	if got := seen(); len(got) != 1 || got[0].path != "/k8s/clusters/c-1/api/v1/namespaces/shop/pods" {
		t.Fatalf("requests = %+v", got)
	}
}

func TestUserRESTConfig_ExecIntoRadarsNamespaceIsRefused(t *testing.T) {
	srv, seen := recordingAPIServer(t, nil)
	withInstallNamespace(t, srv.URL, "radar")
	base := &rest.Config{Host: srv.URL, BearerToken: "sa-token", ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
	execURL, _ := url.Parse(srv.URL + "/api/v1/namespaces/radar/pods/radar-0/exec?command=sh&stdin=true&stdout=true&tty=true")
	exec, err := radarremotecommand.NewExecutor(UserRESTConfig(base, &pkgauth.User{Username: "alice", Groups: []string{"radar:member"}}), execURL)
	if err != nil {
		t.Fatal(err)
	}
	err = exec.StreamWithContext(context.Background(), remotecommand.StreamOptions{Stdin: strings.NewReader(""), Stdout: io.Discard, Tty: true})
	wantRefusal(t, "exec", err, writeRefusal)
	if got := seen(); len(got) != 0 {
		t.Fatalf("refused exec reached the API server: %+v", got)
	}
}

// A user's list of Secrets across all namespaces still runs, without Radar's.
func TestUserRESTConfig_SecretsAcrossAllNamespacesLeaveOutRadars(t *testing.T) {
	var queries []url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.Query())
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"kind":"SecretList","apiVersion":"v1","items":[]}`))
	}))
	t.Cleanup(srv.Close)
	withInstallNamespace(t, srv.URL, "radar")
	base := &rest.Config{Host: srv.URL, BearerToken: "sa-token"}
	client, err := kubernetes.NewForConfig(UserRESTConfig(base, &pkgauth.User{Username: "alice"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.CoreV1().Secrets("").List(context.Background(), metav1.ListOptions{FieldSelector: "type=Opaque", Limit: 10}); err != nil {
		t.Fatal(err)
	}
	if len(queries) != 1 || queries[0].Get("fieldSelector") != "metadata.namespace!=radar,type=Opaque" || queries[0].Get("limit") != "10" {
		t.Fatalf("queries = %v", queries)
	}
}

// The guard belongs to the cluster Radar runs in. A user's config for any
// other cluster is left alone, whatever its namespaces are called.
func TestUserRESTConfig_NoGuardOnAnotherCluster(t *testing.T) {
	srv, seen := recordingAPIServer(t, nil)
	withInstallNamespace(t, "https://10.96.0.1:443", "radar")
	base := &rest.Config{Host: srv.URL, BearerToken: "sa-token", ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
	cfg := UserRESTConfig(base, &pkgauth.User{Username: "alice"})
	if cfg.WrapTransport != nil {
		t.Fatal("config for another cluster is wrapped")
	}
	if err := createPod(t, cfg, "radar"); err != nil {
		t.Fatal(err)
	}
	if got := seen(); len(got) != 1 {
		t.Fatalf("requests = %+v", got)
	}
}

func TestUserRESTConfig_NoGuardWithoutAnInstallNamespace(t *testing.T) {
	withInstallNamespace(t, "", "")
	srv, seen := recordingAPIServer(t, nil)
	base := &rest.Config{Host: srv.URL, BearerToken: "sa-token", ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
	cfg := UserRESTConfig(base, &pkgauth.User{Username: "alice"})
	if cfg.WrapTransport != nil {
		t.Fatal("config is wrapped although Radar has no install namespace")
	}
	if err := createPod(t, cfg, "radar"); err != nil {
		t.Fatal(err)
	}
	if got := seen(); len(got) != 1 {
		t.Fatalf("requests = %+v", got)
	}
}

// A user's "may I" question about something the guard refuses is answered
// "no" with the reason, without asking the API server. Other questions reach
// it with their body intact.
func TestUserRESTConfig_AnswersSelfAccessReviewsForRadarsNamespace(t *testing.T) {
	var received []authv1.ResourceAttributes
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The typed client sends protobuf, the dynamic one JSON.
		body, _ := io.ReadAll(r.Body)
		obj, _, err := clientsetscheme.Codecs.UniversalDeserializer().Decode(body, nil, nil)
		review, ok := obj.(*authv1.SelfSubjectAccessReview)
		if err != nil || !ok || review.Spec.ResourceAttributes == nil {
			t.Errorf("review reached the API server without its body: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		review.TypeMeta = metav1.TypeMeta{Kind: "SelfSubjectAccessReview", APIVersion: "authorization.k8s.io/v1"}
		received = append(received, *review.Spec.ResourceAttributes)
		review.Status.Allowed = true
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(review)
	}))
	t.Cleanup(srv.Close)
	withInstallNamespace(t, srv.URL, "radar")
	cfg := UserRESTConfig(&rest.Config{Host: srv.URL, BearerToken: "sa-token"}, &pkgauth.User{Username: "alice", Groups: []string{"radar:member"}})
	typed, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ask := func(t *testing.T, client string, attrs authv1.ResourceAttributes) (allowed bool, reason string) {
		t.Helper()
		if client == "typed" {
			got, err := typed.AuthorizationV1().SelfSubjectAccessReviews().Create(context.Background(),
				&authv1.SelfSubjectAccessReview{Spec: authv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &attrs}}, metav1.CreateOptions{})
			if err != nil {
				t.Fatal(err)
			}
			return got.Status.Allowed, got.Status.Reason
		}
		spec, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(&attrs)
		got, err := dyn.Resource(authv1.SchemeGroupVersion.WithResource("selfsubjectaccessreviews")).Create(context.Background(), &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "authorization.k8s.io/v1", "kind": "SelfSubjectAccessReview", "spec": map[string]any{"resourceAttributes": spec},
		}}, metav1.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if got.GetKind() != "SelfSubjectAccessReview" || got.GetAPIVersion() != "authorization.k8s.io/v1" {
			t.Errorf("answer is %s %s", got.GetAPIVersion(), got.GetKind())
		}
		allowed, _, _ = unstructured.NestedBool(got.Object, "status", "allowed")
		reason, _, _ = unstructured.NestedString(got.Object, "status", "reason")
		return allowed, reason
	}
	tests := []struct {
		name  string
		attrs authv1.ResourceAttributes
		want  string // "" = the API server answers
	}{
		{"patch deployment", authv1.ResourceAttributes{Namespace: "radar", Verb: "patch", Group: "apps", Resource: "deployments", Name: "radar"}, writeRefusal},
		{"exec", authv1.ResourceAttributes{Namespace: "radar", Verb: "create", Resource: "pods", Subresource: "exec", Name: "radar-0"}, writeRefusal},
		{"service proxy", authv1.ResourceAttributes{Namespace: "radar", Verb: "get", Resource: "services", Subresource: "proxy", Name: "radar"}, writeRefusal},
		{"get secret", authv1.ResourceAttributes{Namespace: "radar", Verb: "get", Resource: "secrets", Name: "token"}, secretRefusal},
		{"list secrets", authv1.ResourceAttributes{Namespace: "radar", Verb: "list", Resource: "secrets"}, secretRefusal},
		{"delete the Namespace", authv1.ResourceAttributes{Verb: "delete", Resource: "namespaces", Name: "radar"}, writeRefusal},
		{"list pods", authv1.ResourceAttributes{Namespace: "radar", Verb: "list", Resource: "pods"}, ""},
		{"evict pod", authv1.ResourceAttributes{Namespace: "radar", Verb: "create", Resource: "pods", Subresource: "eviction"}, writeRefusal},
		{"other namespace: patch deployment", authv1.ResourceAttributes{Namespace: "shop", Verb: "patch", Group: "apps", Resource: "deployments"}, ""},
		{"all namespaces: list secrets", authv1.ResourceAttributes{Verb: "list", Resource: "secrets"}, ""},
	}
	for _, tt := range tests {
		for _, client := range []string{"typed", "dynamic"} {
			t.Run(tt.name+"/"+client, func(t *testing.T) {
				received = nil
				allowed, reason := ask(t, client, tt.attrs)
				if tt.want != "" {
					if allowed || reason != tt.want || len(received) != 0 {
						t.Fatalf("allowed = %v, reason = %q, reached the API server = %v; want Radar's own no", allowed, reason, received)
					}
					return
				}
				if !allowed || len(received) != 1 || received[0] != tt.attrs {
					t.Fatalf("allowed = %v, API server received %+v; want it to answer %+v", allowed, received, tt.attrs)
				}
			})
		}
	}
}

// A check made for a user with Radar's own client agrees with the guard.
func TestCanIAs_RadarsNamespace(t *testing.T) {
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var review authv1.SubjectAccessReview
		_ = json.NewDecoder(r.Body).Decode(&review)
		a := review.Spec.ResourceAttributes
		asked = append(asked, a.Verb+" "+a.Resource+"/"+a.Subresource+" in "+a.Namespace)
		review.Status.Allowed = true
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(review)
	}))
	t.Cleanup(srv.Close)
	withInstallNamespace(t, srv.URL, "radar")
	client, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		namespace, group, resource, verb string
		want                             bool
	}{
		{"radar", "", "pods/exec", "create", false},
		{"radar", "apps", "deployments", "patch", false},
		{"radar", "", "secrets", "list", false},
		{"radar", "", "secrets", "create", false},
		{"radar", "", "pods/portforward", "create", false},
		{"radar", "", "pods/log", "get", true},
		{"radar", "", "pods", "list", true},
		{"shop", "", "pods/exec", "create", true},
		{"", "", "secrets", "list", true},
	} {
		asked = nil
		allowed, apiErr, _ := decideForUser(context.Background(), nil, client, &pkgauth.User{Username: "alice", Groups: []string{"radar:member"}}, []string{"radar:member"}, tt.namespace, tt.group, tt.resource, tt.verb)
		if allowed != tt.want || apiErr || (len(asked) == 1) != tt.want {
			t.Errorf("%s %s in %q: allowed = %v, apiErr = %v, asked Kubernetes %v; want allowed = %v", tt.verb, tt.resource, tt.namespace, allowed, apiErr, asked, tt.want)
		}
	}
}

func TestBlockedRefusalIn(t *testing.T) {
	for _, tt := range []struct{ text, want string }{
		{writeRefusal, writeRefusal},
		{`query: failed to query with labels: secrets is forbidden: ` + secretRefusal, secretRefusal},
		{`upgrade failed: ` + writeRefusal + ` (attempt 2)`, writeRefusal},
		{`secrets is forbidden: User "alice" cannot list resource "secrets" in the namespace "radar"`, ""},
		{"Blocked in Radar: you can't read Secrets in namespace", ""},
	} {
		got, ok := BlockedRefusalIn(tt.text)
		if got != tt.want || ok != (tt.want != "") {
			t.Errorf("BlockedRefusalIn(%q) = %q, %v; want %q", tt.text, got, ok, tt.want)
		}
	}
}

func TestUserBlocked(t *testing.T) {
	withBlocking(t, "https://api.example", "radar", BlockedNamespacesConfig{Enabled: true, ExemptGroups: []string{"radar:owner", "platform-admins"}})
	for _, tt := range []struct {
		name string
		user *pkgauth.User
		want bool
	}{
		{"Radar itself", nil, false},
		{"owner", &pkgauth.User{Username: "o", Groups: []string{"radar:owner"}}, false},
		{"owner under the legacy group name", &pkgauth.User{Username: "o", Groups: []string{"cloud:owner"}}, false},
		{"member", &pkgauth.User{Username: "m", Groups: []string{"radar:member"}}, true},
		{"viewer", &pkgauth.User{Username: "v", Groups: []string{"cloud:viewer"}}, true},
		{"group from the sign-in provider", &pkgauth.User{Username: "a", Groups: []string{"platform-admins"}}, false},
		{"group named like an allowed one", &pkgauth.User{Username: "a", Groups: []string{"radar:owner-access:x", "platform-admins-ro"}}, true},
		{"no groups", &pkgauth.User{Username: "a"}, true},
		{"system identity", &pkgauth.User{Username: "radar:system:alerts:o1", Groups: []string{"radar:system"}, System: true}, true},
		// With a user token the Radar Cloud role lives in HubGroups, apart
		// from the token's own Kubernetes groups.
		{"user token, owner in Radar Cloud", &pkgauth.User{Username: "oidc:o", Groups: []string{"devs"}, HubGroups: []string{"radar:owner"}, Token: "t"}, false},
		{"user token, member in Radar Cloud", &pkgauth.User{Username: "oidc:m", Groups: []string{"platform-admins"}, HubGroups: []string{"radar:member"}, Token: "t"}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := UserBlocked(tt.user); got != tt.want {
				t.Fatalf("UserBlocked = %v, want %v", got, tt.want)
			}
			_, refused := BlockedRefusal(tt.user, "radar", "create", "", "pods", "", "")
			if refused != tt.want {
				t.Fatalf("create pod in radar refused = %v, want %v", refused, tt.want)
			}
		})
	}
}

func TestBlockedRefusal_OffUnlessEnabled(t *testing.T) {
	withBlocking(t, "https://api.example", "radar", BlockedNamespacesConfig{Enabled: false, Namespaces: []string{"kube-system"}})
	if BlockingEnabled() || len(BlockedNamespaces()) != 0 || UserBlocked(blockedUser) {
		t.Fatalf("blocking is on with enabled=false: namespaces %v", BlockedNamespaces())
	}
	for _, ns := range []string{"radar", "kube-system"} {
		if msg, refused := BlockedRefusal(blockedUser, ns, "create", "", "pods", "", ""); refused {
			t.Errorf("%s: refused with %q although blocking is off", ns, msg)
		}
	}
	if _, blocked := SelfUpgradeBlocked(); blocked {
		t.Error("self-upgrade blocked although blocking is off")
	}
}

func TestBlockedRefusal_AdditionalNamespaces(t *testing.T) {
	withBlocking(t, "https://api.example", "radar", BlockedNamespacesConfig{Enabled: true, Namespaces: []string{"kube-system", " argocd ", "radar", ""}})
	if got := strings.Join(BlockedNamespaces(), ","); got != "radar,kube-system,argocd" {
		t.Fatalf("BlockedNamespaces = %q", got)
	}
	for _, tt := range []struct {
		ns, verb, resource, sub string
		want                    bool
	}{
		{"kube-system", "create", "pods", "", true},
		{"kube-system", "get", "pods", "exec", true},
		{"kube-system", "get", "secrets", "", true},
		{"kube-system", "list", "pods", "", false},
		{"argocd", "patch", "deployments", "", true},
		{"shop", "create", "pods", "", false},
	} {
		if _, refused := BlockedRefusal(blockedUser, tt.ns, tt.verb, "", tt.resource, tt.sub, ""); refused != tt.want {
			t.Errorf("%s %s/%s in %s: refused = %v, want %v", tt.verb, tt.resource, tt.sub, tt.ns, refused, tt.want)
		}
	}
	if _, refused := BlockedRefusal(blockedUser, "", "delete", "", "namespaces", "", "kube-system"); !refused {
		t.Error("deleting the kube-system Namespace is not refused")
	}
}

func TestUserRESTConfig_AllowedPeopleAndRadarPassThrough(t *testing.T) {
	srv, seen := recordingAPIServer(t, nil)
	withBlocking(t, srv.URL, "radar", BlockedNamespacesConfig{Enabled: true, ExemptGroups: []string{"radar:owner"}})
	base := &rest.Config{Host: srv.URL, BearerToken: "sa-token", ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
	owner := UserRESTConfig(base, &pkgauth.User{Username: "olivia", Groups: []string{"radar:owner"}})
	if err := createPod(t, owner, "radar"); err != nil {
		t.Fatalf("owner create pod in radar: %v", err)
	}
	if got := seen(); len(got) != 1 {
		t.Fatalf("requests = %+v", got)
	}
	wantRefusal(t, "member create pod in radar", createPod(t, UserRESTConfig(base, blockedUser), "radar"), writeRefusal)
}

// While blocking is on, every impersonated request carries the marker group,
// allowed people included, so an admission policy can tell a request made
// through Radar. Off, or with a user token, nothing is added.
func TestUserRESTConfig_ThroughRadarGroup(t *testing.T) {
	for _, tt := range []struct {
		name    string
		mode    pkgauth.CredentialMode
		enabled bool
		user    *pkgauth.User
		want    []string
	}{
		{"on, member", pkgauth.CredentialsImpersonate, true, &pkgauth.User{Username: "m", Groups: []string{"radar:member"}}, []string{"radar:member", ThroughRadarGroup}},
		{"on, owner", pkgauth.CredentialsImpersonate, true, &pkgauth.User{Username: "o", Groups: []string{"radar:owner"}}, []string{"radar:owner", ThroughRadarGroup}},
		{"off", pkgauth.CredentialsImpersonate, false, &pkgauth.User{Username: "m", Groups: []string{"radar:member"}}, []string{"radar:member"}},
		{"on, user token", pkgauth.CredentialsUserToken, true, &pkgauth.User{Username: "oidc:m", Groups: []string{"devs"}, Token: "t"}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			withCredentialMode(t, tt.mode)
			var got []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r.Header.Values("Impersonate-Group")
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"kind":"PodList","apiVersion":"v1","items":[]}`))
			}))
			t.Cleanup(srv.Close)
			withBlocking(t, srv.URL, "radar", BlockedNamespacesConfig{Enabled: tt.enabled, ExemptGroups: []string{"radar:owner"}})
			groupsBefore := strings.Join(tt.user.Groups, ",")
			cfg := UserRESTConfig(&rest.Config{Host: srv.URL, BearerToken: "sa-token"}, tt.user)
			if err := listPods(t, cfg); err != nil {
				t.Fatal(err)
			}
			if strings.Join(got, ",") != strings.Join(tt.want, ",") {
				t.Fatalf("Impersonate-Group = %v, want %v", got, tt.want)
			}
			if strings.Join(tt.user.Groups, ",") != groupsBefore {
				t.Fatalf("the user's own groups changed to %v", tt.user.Groups)
			}
		})
	}
}

func TestUserRESTConfig_SecretsAcrossAllNamespacesLeaveOutEveryBlockedNamespace(t *testing.T) {
	var queries []url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.Query())
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"kind":"SecretList","apiVersion":"v1","items":[]}`))
	}))
	t.Cleanup(srv.Close)
	withBlocking(t, srv.URL, "radar", BlockedNamespacesConfig{Enabled: true, Namespaces: []string{"kube-system"}})
	client, err := kubernetes.NewForConfig(UserRESTConfig(&rest.Config{Host: srv.URL, BearerToken: "sa-token"}, blockedUser))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.CoreV1().Secrets("").List(context.Background(), metav1.ListOptions{}); err != nil {
		t.Fatal(err)
	}
	want := "metadata.namespace!=radar,metadata.namespace!=kube-system"
	if len(queries) != 1 || queries[0].Get("fieldSelector") != want {
		t.Fatalf("queries = %v, want fieldSelector %q", queries, want)
	}
	sel, err := fields.ParseSelector(want)
	if err != nil {
		t.Fatal(err)
	}
	for ns, match := range map[string]bool{"radar": false, "kube-system": false, "shop": true} {
		if sel.Matches(fields.Set{"metadata.namespace": ns}) != match {
			t.Errorf("selector matches %s = %v, want %v", ns, !match, match)
		}
	}
}

func TestSelfUpgradeBlocked(t *testing.T) {
	for _, tt := range []struct {
		name string
		cfg  BlockedNamespacesConfig
		want bool
	}{
		{"blocking off", BlockedNamespacesConfig{}, false},
		{"blocking on", BlockedNamespacesConfig{Enabled: true}, true},
		{"blocking on, upgrade allowed", BlockedNamespacesConfig{Enabled: true, AllowSelfUpgrade: true}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			withBlocking(t, "https://api.example", "radar", tt.cfg)
			msg, blocked := SelfUpgradeBlocked()
			if blocked != tt.want || (blocked && !strings.Contains(msg, "rbac.selfUpgrade=true")) {
				t.Fatalf("got (%q, %v), want blocked = %v", msg, blocked, tt.want)
			}
		})
	}
}

// With Secrets collected per namespace and no Namespaces collected, a
// cluster-wide Secret scope for a blocked member still names every other
// namespace the collection covers, including one with no Secret cached yet,
// rather than an empty scope that refuses the read.
func TestWithoutBlockedSecretNamespacesUsesTheSecretCollectionScope(t *testing.T) {
	t.Cleanup(SwapResourceCacheForTest(nil))
	t.Cleanup(ResetResourceCache)
	scopes := map[string]k8score.ResourceScope{k8score.Secrets: {Enabled: true, Namespace: "radar"}}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "radar", Name: "token"}}
	if err := InitScopedTestResourceCacheNamespaces(fake.NewClientset(secret), scopes, map[string][]string{k8score.Secrets: {"radar", "shop"}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(SetTestBlockedNamespaces("", "", BlockedNamespacesConfig{Enabled: true, Namespaces: []string{"radar"}, ExemptGroups: []string{"radar:owner"}}))
	member := &pkgauth.User{Username: "alice", Groups: []string{"radar:member"}}

	rest, blocked, ok := WithoutBlockedSecretNamespaces(Current(), member, "", "secrets", nil)
	if !ok || !slices.Equal(rest, []string{"shop"}) || !slices.Equal(blocked, []string{"radar"}) {
		t.Fatalf("scope = %v blocked %v ok %v, want [shop] blocked [radar]", rest, blocked, ok)
	}
}
