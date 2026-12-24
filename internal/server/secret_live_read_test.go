package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
)

// secretAPI is a Kubernetes API server holding Secrets by namespace. It pages
// lists by the requested limit, refuses the denied namespaces, and records
// every request with the user it impersonated.
type secretAPI struct {
	secrets map[string][]corev1.Secret
	denied  map[string]bool

	mu       sync.Mutex
	requests []secretAPIRequest
}

type secretAPIRequest struct{ path, user string }

func serveSecretAPI(t *testing.T, secrets map[string][]corev1.Secret, denied ...string) *secretAPI {
	t.Helper()
	api := &secretAPI{secrets: secrets, denied: map[string]bool{}}
	for _, ns := range denied {
		api.denied[ns] = true
	}
	srv := httptest.NewServer(http.HandlerFunc(api.serve))
	t.Cleanup(srv.Close)
	prev := k8s.SetTestConfig(&rest.Config{QPS: -1, Host: srv.URL})
	t.Cleanup(func() { k8s.SetTestConfig(prev) })
	return api
}

func (a *secretAPI) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	a.mu.Lock()
	a.requests = append(a.requests, secretAPIRequest{path: r.URL.Path, user: r.Header.Get("Impersonate-User")})
	a.mu.Unlock()
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/"), "/")
	namespace := ""
	if parts[0] == "namespaces" {
		namespace = parts[1]
	}
	status := func(code int, reason metav1.StatusReason) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusFailure, Reason: reason, Code: int32(code)})
	}
	if a.denied[namespace] {
		status(http.StatusForbidden, metav1.StatusReasonForbidden)
		return
	}
	// The API server's own field selector, the namespace-excluding terms only.
	excluded := map[string]bool{}
	for _, term := range strings.Split(r.URL.Query().Get("fieldSelector"), ",") {
		if ns, ok := strings.CutPrefix(term, "metadata.namespace!="); ok {
			excluded[ns] = true
		}
	}
	var all []corev1.Secret
	for _, ns := range slices.Sorted(maps.Keys(a.secrets)) {
		if excluded[ns] {
			continue
		}
		if namespace == "" || ns == namespace {
			all = append(all, a.secrets[ns]...)
		}
	}
	if len(parts) == 4 {
		for _, s := range all {
			if s.Name == parts[3] {
				_ = json.NewEncoder(w).Encode(s)
				return
			}
		}
		status(http.StatusNotFound, metav1.StatusReasonNotFound)
		return
	}
	start, _ := strconv.Atoi(r.URL.Query().Get("continue"))
	end := len(all)
	if limit, _ := strconv.Atoi(r.URL.Query().Get("limit")); limit > 0 && start+limit < end {
		end = start + limit
	}
	list := corev1.SecretList{TypeMeta: metav1.TypeMeta{Kind: "SecretList", APIVersion: "v1"}, Items: all[start:end]}
	if end < len(all) {
		list.Continue = strconv.Itoa(end)
	}
	_ = json.NewEncoder(w).Encode(list)
}

func (a *secretAPI) recorded() []secretAPIRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.requests)
}

func opaqueSecrets(namespace string, names ...string) []corev1.Secret {
	out := make([]corev1.Secret, 0, len(names))
	for _, name := range names {
		out = append(out, corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, ManagedFields: []metav1.ManagedFieldsEntry{{Manager: "kubectl"}}}, Type: corev1.SecretTypeOpaque, Data: map[string][]byte{"password": []byte("hunter2")}})
	}
	return out
}

// useUncollectedSecrets turns Secret collection off and builds a cache
// without Secrets, as Radar does under --secret-access=none.
func useUncollectedSecrets(t *testing.T, namespaces ...string) {
	t.Helper()
	useUncollectedSecretsCollecting(t, true, namespaces...)
}

// useUncollectedSecretsCollecting is useUncollectedSecrets with Namespaces
// collected or not.
func useUncollectedSecretsCollecting(t *testing.T, namespacesCollected bool, namespaces ...string) {
	t.Helper()
	disableSecretCollection(t)
	scopes := map[string]k8score.ResourceScope{k8score.Pods: {Enabled: true}, k8score.Namespaces: {Enabled: namespacesCollected}}
	t.Cleanup(k8s.SwapResourceCacheForTest(nil))
	t.Cleanup(k8s.ResetResourceCache)
	if err := k8s.InitScopedTestResourceCache(fake.NewClientset(testNamespaces(namespaces...)...), scopes); err != nil {
		t.Fatal(err)
	}
}

// seedSecretReader gives user access to namespaces, with list and get Secrets
// in the allowed ones only.
func seedSecretReader(env *authTestEnv, user string, namespaces []string, allowed ...string) {
	seedSecretReaderInGroups(env, user, nil, namespaces, allowed...)
}

func seedSecretReaderInGroups(env *authTestEnv, user string, groups, namespaces []string, allowed ...string) {
	perms := &auth.UserPermissions{AllowedNamespaces: namespaces}
	for _, ns := range namespaces {
		perms.SetCanI("list", "", "secrets", ns, slices.Contains(allowed, ns))
		perms.SetCanI("get", "", "secrets", ns, slices.Contains(allowed, ns))
	}
	env.srv.seedUserPerms(user, groups, perms)
}

type secretListBody struct {
	Items []struct {
		Metadata metav1.ObjectMeta  `json:"metadata"`
		Data     map[string]*string `json:"data"`
	} `json:"items"`
	Coverage  resourceapi.Coverage `json:"coverage"`
	Error     string               `json:"error"`
	ErrorCode string               `json:"error_code"`
	Limit     int                  `json:"limit"`
}

func decodeSecretList(t *testing.T, resp *http.Response) secretListBody {
	t.Helper()
	defer resp.Body.Close()
	var body secretListBody
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	return body
}

func itemNames(body secretListBody) []string {
	var names []string
	for _, item := range body.Items {
		names = append(names, item.Metadata.Namespace+"/"+item.Metadata.Name)
	}
	return names
}

func TestLiveSecretsListAndGetAsThePerson(t *testing.T) {
	env := newAuthTestServer(t)
	useUncollectedSecrets(t, "alpha", "beta")
	api := serveSecretAPI(t, map[string][]corev1.Secret{"alpha": opaqueSecrets("alpha", "a1", "a2"), "beta": opaqueSecrets("beta", "b1")})
	seedSecretReader(env, "alice", []string{"alpha", "beta"}, "alpha", "beta")

	for _, path := range []string{"/api/resources/secrets", "/api/ai/resources/secrets"} {
		resp := env.authGet(t, path, "alice", "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s: status %d: %+v", path, resp.StatusCode, decodeSecretList(t, resp))
		}
		if path == "/api/ai/resources/secrets" {
			var rows []map[string]any
			_ = json.NewDecoder(resp.Body).Decode(&rows)
			resp.Body.Close()
			if len(rows) != 3 || strings.Contains(mustJSON(t, rows), "hunter2") {
				t.Fatalf("%s: %d rows, want 3 with no values: %s", path, len(rows), mustJSON(t, rows))
			}
			continue
		}
		body := decodeSecretList(t, resp)
		if got := itemNames(body); !slices.Equal(got, []string{"alpha/a1", "alpha/a2", "beta/b1"}) {
			t.Fatalf("%s rows = %v", path, got)
		}
		if body.Coverage.Status != resourceapi.CoverageComplete || len(body.Coverage.Gaps) != 0 {
			t.Fatalf("%s coverage = %+v, want complete with no gaps", path, body.Coverage)
		}
		for _, item := range body.Items {
			if value, ok := item.Data["password"]; !ok || value != nil {
				t.Fatalf("%s should retain only the password key", item.Metadata.Name)
			}
			if item.Metadata.ManagedFields != nil {
				t.Fatalf("%s kept managed fields", item.Metadata.Name)
			}
		}
	}

	resp := env.authGet(t, "/api/resources/secrets/alpha/a1", "alice", "")
	var detail struct {
		Resource corev1.Secret `json:"resource"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&detail)
	resp.Body.Close()
	if v, ok := detail.Resource.Data["password"]; resp.StatusCode != http.StatusOK || detail.Resource.Name != "a1" || !ok || v != nil {
		t.Fatalf("get: %d %+v", resp.StatusCode, detail.Resource)
	}
	resp = env.authGet(t, "/api/ai/resources/secrets/alpha/a1", "alice", "")
	aiBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(aiBody), `"a1"`) || strings.Contains(string(aiBody), "hunter2") {
		t.Fatalf("AI get: %d %s", resp.StatusCode, aiBody)
	}
	resp = env.authGet(t, "/api/resources/secrets/alpha/missing", "alice", "")
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing Secret: %d, want 404", resp.StatusCode)
	}

	requests := api.recorded()
	if len(requests) == 0 {
		t.Fatal("no request reached the API server")
	}
	for _, req := range requests {
		if req.user != "alice" {
			t.Fatalf("%s ran as %q, want alice", req.path, req.user)
		}
	}
}

// Radar's own identities keep today's answer and never reach the API server.
func TestLiveSecretsRefuseRadarsOwnIdentities(t *testing.T) {
	useUncollectedSecrets(t, "alpha")
	api := serveSecretAPI(t, map[string][]corev1.Secret{"alpha": opaqueSecrets("alpha", "a1")})
	env := newAuthTestServer(t)

	for name, user := range map[string]*auth.User{
		"no user": nil,
		"system":  {Username: "radar:system:issues", Groups: []string{"radar:system"}},
		"ai":      {Username: "radar:ai:org", Groups: []string{"radar:ai:reader"}},
	} {
		if user != nil {
			seedSecretReaderInGroups(env, user.Username, user.Groups, []string{"alpha"}, "alpha")
		}
		for _, path := range []string{"/api/resources/secrets?namespaces=alpha", "/api/resources/secrets/alpha/a1"} {
			var resp *http.Response
			if user == nil {
				resp = get(t, path)
			} else {
				resp = env.authGet(t, path, user.Username, strings.Join(user.Groups, ","))
			}
			body := decodeSecretList(t, resp)
			if resp.StatusCode != http.StatusServiceUnavailable || body.ErrorCode != string(readreason.RadarKindNotCollected) {
				t.Errorf("%s %s: %d %s, want 503 radar_kind_not_collected", name, path, resp.StatusCode, body.ErrorCode)
			}
		}
	}
	if got := api.recorded(); len(got) != 0 {
		t.Fatalf("Radar's own identities reached the API server: %+v", got)
	}
}

// The namespace contract holds: a namespace the person can't list Secrets in
// is a gap and never read, a named namespace they can't see is a gap, and a
// namespace the API server refuses is a gap.
func TestLiveSecretsListNamespaceGaps(t *testing.T) {
	env := newAuthTestServer(t)
	useUncollectedSecrets(t, "alpha", "beta", "gamma")
	api := serveSecretAPI(t, map[string][]corev1.Secret{"alpha": opaqueSecrets("alpha", "a1"), "beta": opaqueSecrets("beta", "b1"), "gamma": opaqueSecrets("gamma", "g1")}, "gamma")
	seedSecretReader(env, "alice", []string{"alpha", "beta", "gamma"}, "alpha", "gamma")

	body := decodeSecretList(t, env.authGet(t, "/api/resources/secrets?namespaces=alpha,beta,gamma,hidden", "alice", ""))
	if got := itemNames(body); !slices.Equal(got, []string{"alpha/a1"}) {
		t.Fatalf("rows = %v, want only alpha", got)
	}
	gaps := map[readreason.Code][]string{}
	for _, gap := range body.Coverage.Gaps {
		gaps[gap.Code] = append(gaps[gap.Code], gap.Namespaces.Names...)
	}
	if body.Coverage.Status != resourceapi.CoveragePartial ||
		!slices.Equal(gaps[readreason.UserForbidden], []string{"beta", "gamma"}) ||
		!slices.Equal(gaps[readreason.UserNamespaceNotVisible], []string{"hidden"}) ||
		len(gaps[readreason.RadarKindNotCollected]) != 0 {
		t.Fatalf("coverage = %+v", body.Coverage)
	}
	for _, req := range api.recorded() {
		if strings.Contains(req.path, "/beta/") || strings.Contains(req.path, "/hidden/") {
			t.Fatalf("read a namespace the person can't list Secrets in: %s", req.path)
		}
	}

	resp := env.authGet(t, "/api/resources/secrets/beta/b1", "alice", "")
	body = decodeSecretList(t, resp)
	if resp.StatusCode != http.StatusForbidden || body.ErrorCode != string(readreason.UserForbidden) {
		t.Fatalf("get in a denied namespace: %d %s", resp.StatusCode, body.ErrorCode)
	}

	resp = env.authGet(t, "/api/ai/resources/secrets?namespaces=alpha,gamma", "alice", "")
	body = decodeSecretList(t, resp)
	if resp.StatusCode != http.StatusForbidden || body.ErrorCode != string(readreason.UserForbidden) {
		t.Fatalf("AI list with a refused namespace: %d %+v, want the whole request refused", resp.StatusCode, body)
	}
}

func TestLiveSecretsListHonorsTheNamespacePin(t *testing.T) {
	env := newAuthTestServer(t)
	useUncollectedSecrets(t, "alpha", "beta")
	api := serveSecretAPI(t, map[string][]corev1.Secret{"alpha": opaqueSecrets("alpha", "a1"), "beta": opaqueSecrets("beta", "b1")})
	seedSecretReader(env, "alice", []string{"alpha", "beta"}, "alpha", "beta")
	k8s.ForceNamespaceScope = true
	k8s.SetFallbackNamespace("alpha")
	t.Cleanup(func() {
		k8s.ForceNamespaceScope = false
		k8s.SetFallbackNamespace("")
	})

	body := decodeSecretList(t, env.authGet(t, "/api/resources/secrets", "alice", ""))
	if got := itemNames(body); !slices.Equal(got, []string{"alpha/a1"}) {
		t.Fatalf("rows = %v, want only the pinned namespace", got)
	}
	resp := env.authGet(t, "/api/resources/secrets/beta/b1", "alice", "")
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("served a Secret outside the pin")
	}
	reveal := env.authPost(t, "/api/secrets/beta/b1/reveal", "alice", "", `{"uid":"id","resourceVersion":"7","all":true}`)
	reveal.Body.Close()
	if reveal.StatusCode == http.StatusOK {
		t.Fatal("revealed a Secret outside the namespace pin")
	}
	for _, req := range api.recorded() {
		if strings.Contains(req.path, "/beta/") {
			t.Fatalf("read outside the pin: %s", req.path)
		}
	}
}

func TestLiveSecretsListOverBudget(t *testing.T) {
	env := newAuthTestServer(t)
	useUncollectedSecrets(t, "alpha")
	serveSecretAPI(t, map[string][]corev1.Secret{"alpha": opaqueSecrets("alpha", "a1", "a2", "a3")})
	seedSecretReader(env, "alice", []string{"alpha"}, "alpha")

	resp := env.authGet(t, "/api/resources/secrets?maxItems=2", "alice", "")
	body := decodeSecretList(t, resp)
	if resp.StatusCode != http.StatusBadRequest || body.ErrorCode != string(readreason.ListTooLarge) || body.Limit != 2 || len(body.Items) != 0 {
		t.Fatalf("over budget: %d %+v", resp.StatusCode, body)
	}
}

func TestLiveSecretsListKeepsHelmPayloadsOut(t *testing.T) {
	env := newAuthTestServer(t)
	useUncollectedSecrets(t, "default")
	helm := *helmReleaseSecretFixture("H4sIpayload")
	helm.Annotations = map[string]string{"kubectl.kubernetes.io/last-applied-configuration": "{}"}
	serveSecretAPI(t, map[string][]corev1.Secret{"default": {helm}})
	seedSecretReader(env, "alice", []string{"default"}, "default")

	body := decodeSecretList(t, env.authGet(t, "/api/resources/secrets", "alice", ""))
	if len(body.Items) != 1 {
		t.Fatalf("rows = %v", itemNames(body))
	}
	row := body.Items[0]
	if value, ok := row.Data["release"]; !ok || value != nil {
		t.Fatalf("Helm release value served in a list: %v (key kept: %v)", value, ok)
	}
	if row.Metadata.Annotations["kubectl.kubernetes.io/last-applied-configuration"] != "" {
		t.Fatal("last-applied served")
	}
}

// With collection on, a person's Secrets still come from the cache.
func TestSecretsWithCollectionOnStayCached(t *testing.T) {
	for _, manual := range []bool{false, true} {
		t.Run(map[bool]string{false: "auto", true: "manual"}[manual], func(t *testing.T) {
			prev := k8s.ManualSecretAccess
			k8s.ManualSecretAccess = manual
			t.Cleanup(func() { k8s.ManualSecretAccess = prev })
			env := newAuthTestServer(t)
			useTestResourceCache(t, fake.NewClientset(append(testNamespaces("alpha"), &opaqueSecrets("alpha", "cached")[0])...))
			api := serveSecretAPI(t, map[string][]corev1.Secret{"alpha": opaqueSecrets("alpha", "live")})
			seedSecretReader(env, "alice", []string{"alpha"}, "alpha")

			body := decodeSecretList(t, env.authGet(t, "/api/resources/secrets", "alice", ""))
			if got := itemNames(body); !slices.Equal(got, []string{"alpha/cached"}) {
				t.Fatalf("rows = %v, want the cached Secret", got)
			}
			for _, path := range []string{"/api/resources/secrets/alpha/cached", "/api/secrets/certificate-expiry"} {
				resp := env.authGet(t, path, "alice", "")
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					t.Fatalf("%s: %d", path, resp.StatusCode)
				}
			}
			if got := api.recorded(); len(got) != 0 {
				t.Fatalf("collection on read live: %+v", got)
			}
		})
	}
}

// In user-token mode a person whose session carries no token is told that,
// on every Secrets read, rather than that Kubernetes refused them.
func TestLiveSecretsTellATokenlessPersonTheyNeedAToken(t *testing.T) {
	env := newAuthTestServer(t)
	useUncollectedSecrets(t, "alpha")
	api := serveSecretAPI(t, map[string][]corev1.Secret{"alpha": opaqueSecrets("alpha", "a1")})
	seedSecretReader(env, "alice", []string{"alpha"}, "alpha")
	prev := pkgauth.CurrentCredentialMode()
	pkgauth.SetCredentialMode(pkgauth.CredentialsUserToken)
	t.Cleanup(func() { pkgauth.SetCredentialMode(prev) })

	for _, path := range []string{
		"/api/resources/secrets",
		"/api/resources/secrets?namespaces=alpha",
		"/api/resources/secrets/alpha/a1",
		"/api/ai/resources/secrets",
		"/api/ai/resources/secrets/alpha/a1",
		"/api/secrets/certificate-expiry",
	} {
		resp := env.authGet(t, path, "alice", "")
		var body struct {
			Error     string `json:"error"`
			ErrorCode string `json:"error_code"`
			Reason    string `json:"reason"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden || body.Reason != pkgauth.UserTokenRequiredReason || body.Error != k8s.UserTokenRequiredMessage || body.ErrorCode == string(readreason.UserForbidden) {
			t.Errorf("%s: %d %+v, want 403 user_token_required", path, resp.StatusCode, body)
		}
	}
	resp := env.authPost(t, "/api/secrets/alpha/a1/reveal", "alice", "", `{"uid":"id","resourceVersion":"7","key":"password"}`)
	defer resp.Body.Close()
	var rejection struct {
		Reason string `json:"reason"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rejection); err != nil || resp.StatusCode != http.StatusForbidden || rejection.Reason != pkgauth.UserTokenRequiredReason {
		t.Fatalf("tokenless reveal: %d %+v, %v", resp.StatusCode, rejection, err)
	}
	if got := api.recorded(); len(got) != 0 {
		t.Fatalf("a tokenless person reached the API server: %+v", got)
	}
}

// The Secrets list's Expires column reads the same Secrets as the list: live,
// as the person, in the namespaces they may list Secrets in.
func TestLiveSecretCertExpiryAsThePerson(t *testing.T) {
	env := newAuthTestServer(t)
	useUncollectedSecrets(t, "alpha", "beta")
	certPEM, _ := sealingCertWithValidity(time.Now().Add(-time.Hour), time.Now().Add(30*24*time.Hour+time.Hour))
	tlsSecret := func(namespace string) corev1.Secret {
		return corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "web-tls"}, Type: corev1.SecretTypeTLS, Data: map[string][]byte{"tls.crt": certPEM, "tls.key": []byte("key")}}
	}
	api := serveSecretAPI(t, map[string][]corev1.Secret{
		"alpha": append(opaqueSecrets("alpha", "a1"), tlsSecret("alpha")),
		"beta":  {tlsSecret("beta")},
	})
	seedSecretReader(env, "alice", []string{"alpha", "beta"}, "alpha")

	resp := env.authGet(t, "/api/secrets/certificate-expiry", "alice", "")
	var expiry map[string]CertExpiry
	_ = json.NewDecoder(resp.Body).Decode(&expiry)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(expiry) != 1 || expiry["alpha/web-tls"].DaysLeft != 30 || expiry["alpha/web-tls"].Expired {
		t.Fatalf("expiry: %d %+v, want alpha/web-tls at 30 days only", resp.StatusCode, expiry)
	}
	requests := api.recorded()
	if len(requests) == 0 {
		t.Fatal("no request reached the API server")
	}
	for _, req := range requests {
		if req.user != "alice" || !strings.HasPrefix(req.path, "/api/v1/namespaces/alpha/") {
			t.Fatalf("%s ran as %q, want alice in alpha only", req.path, req.user)
		}
	}
}

// When the expiry read fails in one namespace, the Expires column gets a
// failure, not a partial answer whose missing TLS Secrets read as having no
// certificate.
func TestLiveSecretCertExpiryFailsOnAPartialRead(t *testing.T) {
	env := newAuthTestServer(t)
	useUncollectedSecrets(t, "alpha", "gamma")
	certPEM, _ := sealingCertWithValidity(time.Now().Add(-time.Hour), time.Now().Add(-time.Minute))
	tlsSecret := func(namespace string) corev1.Secret {
		return corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "web-tls"}, Type: corev1.SecretTypeTLS, Data: map[string][]byte{"tls.crt": certPEM, "tls.key": []byte("key")}}
	}
	serveSecretAPI(t, map[string][]corev1.Secret{"alpha": {tlsSecret("alpha")}, "gamma": {tlsSecret("gamma")}}, "gamma")
	seedSecretReader(env, "alice", []string{"alpha", "gamma"}, "alpha", "gamma")

	resp := env.authGet(t, "/api/secrets/certificate-expiry", "alice", "")
	var body resourceapi.ReadError
	_ = json.NewDecoder(resp.Body).Decode(&body)
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK || body.ErrorCode != readreason.UserForbidden {
		t.Fatalf("expiry with gamma refused: %d %+v, want a user_forbidden failure", resp.StatusCode, body)
	}
}

func TestLiveSecretsListLargeValues(t *testing.T) {
	env := newAuthTestServer(t)
	useUncollectedSecrets(t, "alpha")
	secrets := opaqueSecrets("alpha", "s-00", "s-01")
	for i := range secrets {
		secrets[i].Data["blob"] = make([]byte, 900<<10)
	}
	serveSecretAPI(t, map[string][]corev1.Secret{"alpha": secrets})
	seedSecretReader(env, "alice", []string{"alpha"}, "alpha")

	body := decodeSecretList(t, env.authGet(t, "/api/resources/secrets?include=raw", "alice", ""))
	if len(body.Items) != len(secrets) {
		t.Fatalf("got %d Secrets, want %d", len(body.Items), len(secrets))
	}
	for _, item := range body.Items {
		if !maps.Equal(item.Data, map[string]*string{"password": nil, "blob": nil}) {
			t.Fatal("expected both keys without their values")
		}
	}
}

// chunkRecorder discards a response body, keeping its length and the largest
// single write.
type chunkRecorder struct {
	header         http.Header
	status         int
	total, largest int
}

func (c *chunkRecorder) Header() http.Header { return c.header }
func (c *chunkRecorder) WriteHeader(status int) {
	if c.status == 0 {
		c.status = status
	}
}
func (c *chunkRecorder) Write(p []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	c.total += len(p)
	c.largest = max(c.largest, len(p))
	return len(p), nil
}

// Even without values, metadata can make the live list large enough to
// require streaming. Keep each annotation below the Kubernetes limit.
func TestLiveSecretsListStreamsLargeSecrets(t *testing.T) {
	env := newAuthTestServer(t)
	useUncollectedSecrets(t, "alpha")
	secrets := opaqueSecrets("alpha", "s-00", "s-01", "s-02", "s-03", "s-04", "s-05", "s-06", "s-07", "s-08", "s-09", "s-10", "s-11", "s-12", "s-13", "s-14", "s-15", "s-16", "s-17", "s-18", "s-19")
	for i := range secrets {
		secrets[i].Annotations = map[string]string{"note": strings.Repeat("x", 224<<10)}
	}
	serveSecretAPI(t, map[string][]corev1.Secret{"alpha": secrets})
	seedSecretReader(env, "alice", []string{"alpha"}, "alpha")

	req := httptest.NewRequest(http.MethodGet, "/api/resources/secrets", nil)
	req.Header.Set("X-Forwarded-User", "alice")
	rec := &chunkRecorder{header: http.Header{}}
	env.ts.Config.Handler.ServeHTTP(rec, req)
	if rec.status != http.StatusOK || rec.total < len(secrets)*(224<<10) {
		t.Fatalf("status %d, %d bytes: want 200 with every Secret", rec.status, rec.total)
	}
	if rec.largest > 4<<20 {
		t.Fatalf("largest write %d bytes of %d: the list was buffered whole", rec.largest, rec.total)
	}
}

// A scope with no namespace left reads nothing and says so, rather than
// sending an empty read to Kubernetes and failing with no error to word.
func TestLiveSecretListReadEmptyScope(t *testing.T) {
	_, err := liveSecretListRead(context.Background(), []string{}, 10)
	var failure *resourceReadFailure
	if !errors.As(err, &failure) || failure.code != readreason.UserForbidden {
		t.Fatalf("empty scope = %v, want a user_forbidden failure", err)
	}
	if got := liveSecretFailure(nil, nil, 10); got == nil || got.message == "" {
		t.Fatalf("failure with no error = %+v, want a worded failure", got)
	}
}

// A member who may list Secrets cluster-wide, read live with Radar's
// namespace blocked, gets every other namespace's Secrets and none of
// Radar's, whether or not Radar collects Namespaces and even when Radar's is
// the only namespace there is.
func TestLiveSecretsListClusterWideLeavesBlockedNamespacesOut(t *testing.T) {
	for _, c := range []struct {
		name                string
		namespacesCollected bool
		secrets             map[string][]corev1.Secret
		want                []string
	}{
		{"Namespaces collected", true, map[string][]corev1.Secret{"radar": opaqueSecrets("radar", "token"), "shop": opaqueSecrets("shop", "db")}, []string{"shop/db"}},
		{"no Namespaces collected", false, map[string][]corev1.Secret{"radar": opaqueSecrets("radar", "token"), "shop": opaqueSecrets("shop", "db")}, []string{"shop/db"}},
		{"only Radar's namespace", true, map[string][]corev1.Secret{"radar": opaqueSecrets("radar", "token")}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			env := newAuthTestServer(t)
			useUncollectedSecretsCollecting(t, c.namespacesCollected, slices.Sorted(maps.Keys(c.secrets))...)
			serveSecretAPI(t, c.secrets)
			t.Cleanup(k8s.SetTestBlockedNamespaces("", "", k8s.BlockedNamespacesConfig{Enabled: true, Namespaces: []string{"radar"}, ExemptGroups: []string{"radar:owner"}}))
			perms := &auth.UserPermissions{}
			perms.SetCanI("list", "", "secrets", "", true)
			env.srv.seedUserPerms("alice", []string{"radar:member"}, perms)

			resp := env.authGet(t, "/api/resources/secrets", "alice", "radar:member")
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("list = %d %+v", resp.StatusCode, decodeSecretList(t, resp))
			}
			if got := itemNames(decodeSecretList(t, resp)); !slices.Equal(got, c.want) {
				t.Errorf("list = %v, want %v", got, c.want)
			}
			// The AI list answers the whole request or nothing, and the
			// blocked namespace leaves it incomplete.
			resp = env.authGet(t, "/api/ai/resources/secrets", "alice", "radar:member")
			raw, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden || strings.Contains(string(raw), "token") {
				t.Errorf("AI list = %d %s, want 403 with no Secret", resp.StatusCode, raw)
			}
		})
	}
}
