package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceapi"
)

// mcpSecretAPI answers Secret lists and gets for the alpha and beta
// namespaces, refuses the denied ones, and records who each request ran as.
type mcpSecretAPI struct {
	denied   map[string]bool
	mu       sync.Mutex
	requests []string // "<impersonated user> <path>"
}

func serveMCPSecretAPI(t *testing.T, denied ...string) *mcpSecretAPI {
	t.Helper()
	api := &mcpSecretAPI{denied: map[string]bool{}}
	for _, ns := range denied {
		api.denied[ns] = true
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		api.mu.Lock()
		api.requests = append(api.requests, r.Header.Get("Impersonate-User")+" "+r.URL.Path)
		api.mu.Unlock()
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/namespaces/"), "/")
		if api.denied[parts[0]] {
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusFailure, Reason: metav1.StatusReasonForbidden, Code: http.StatusForbidden})
			return
		}
		secret := corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: parts[0], Name: "db"}, Type: corev1.SecretTypeOpaque, Data: map[string][]byte{"password": []byte("hunter2")}}
		if len(parts) == 3 {
			_ = json.NewEncoder(w).Encode(secret)
			return
		}
		_ = json.NewEncoder(w).Encode(corev1.SecretList{TypeMeta: metav1.TypeMeta{Kind: "SecretList", APIVersion: "v1"}, Items: []corev1.Secret{secret}})
	}))
	t.Cleanup(srv.Close)
	prev := k8s.SetTestConfig(&rest.Config{Host: srv.URL})
	t.Cleanup(func() { k8s.SetTestConfig(prev) })
	return api
}

func (a *mcpSecretAPI) recorded() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.requests)
}

func useMCPUncollectedSecrets(t *testing.T) {
	t.Helper()
	prev := k8s.ForceDisableSecretCollection
	k8s.ForceDisableSecretCollection = true
	t.Cleanup(func() { k8s.ForceDisableSecretCollection = prev })
	if err := k8s.InitScopedTestResourceCache(fake.NewClientset(fixtureNamespaces()...), map[string]k8score.ResourceScope{k8score.Pods: {Enabled: true}, k8score.Namespaces: {Enabled: true}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
}

func secretReaderContext(t *testing.T, username string, groups []string, namespaces []string, allowed ...string) context.Context {
	t.Helper()
	perms := &pkgauth.UserPermissions{AllowedNamespaces: namespaces}
	for _, ns := range namespaces {
		for _, verb := range []string{"list", "get"} {
			perms.SetCanI(verb, "", "secrets", ns, slices.Contains(allowed, ns))
		}
	}
	seedTestPermCache(username, groups, perms)
	return pkgauth.ContextWithUser(context.Background(), &pkgauth.User{Username: username, Groups: groups})
}

func TestMCPSecretsReadLiveAsThePerson(t *testing.T) {
	useMCPUncollectedSecrets(t)
	api := serveMCPSecretAPI(t, "gamma")
	ctx := secretReaderContext(t, "alice", nil, []string{"alpha", "beta", "gamma"}, "alpha", "gamma")

	result, _, err := handleListResources(ctx, nil, listResourcesInput{Kind: "secrets", Context: "none"})
	if err != nil {
		t.Fatal(err)
	}
	text := extractText(t, result)
	var body struct {
		Items    []map[string]any     `json:"items"`
		Coverage resourceapi.Coverage `json:"coverage"`
	}
	if err := json.Unmarshal([]byte(text), &body); err != nil {
		t.Fatal(err)
	}
	gaps := map[readreason.Code][]string{}
	for _, gap := range body.Coverage.Gaps {
		gaps[gap.Code] = gap.Namespaces.Names
	}
	if len(body.Items) != 1 || body.Coverage.Status != resourceapi.CoveragePartial ||
		!slices.Equal(gaps[readreason.UserForbidden], []string{"beta", "gamma"}) || len(gaps[readreason.RadarKindNotCollected]) != 0 {
		t.Fatalf("list = %s", text)
	}
	if strings.Contains(text, "hunter2") {
		t.Fatal("list_resources served a Secret value")
	}

	result, _, err = handleGetResource(ctx, nil, getResourceInput{Kind: "secret", Namespace: "alpha", Name: "db", Context: "none"})
	if err != nil {
		t.Fatal(err)
	}
	if text := extractText(t, result); !strings.Contains(text, `"db"`) || strings.Contains(text, "hunter2") {
		t.Fatalf("get = %s", text)
	}
	if _, _, err := handleGetResource(ctx, nil, getResourceInput{Kind: "secrets", Namespace: "beta", Name: "db"}); err == nil || !strings.HasPrefix(err.Error(), "user_forbidden:") {
		t.Fatalf("get in a namespace the person can't read Secrets in: %v", err)
	}

	for _, req := range api.recorded() {
		if !strings.HasPrefix(req, "alice ") || strings.Contains(req, "/beta/") {
			t.Fatalf("request %q: want only alice, never beta", req)
		}
	}
}

func TestMCPSecretsRefuseRadarsOwnIdentities(t *testing.T) {
	useMCPUncollectedSecrets(t)
	api := serveMCPSecretAPI(t)
	for name, ctx := range map[string]context.Context{
		"no user": context.Background(),
		"system":  secretReaderContext(t, "radar:system:issues", []string{"radar:system"}, []string{"alpha"}, "alpha"),
	} {
		_, _, listErr := handleListResources(ctx, nil, listResourcesInput{Kind: "secrets", Namespace: "alpha"})
		_, _, getErr := handleGetResource(ctx, nil, getResourceInput{Kind: "secrets", Namespace: "alpha", Name: "db"})
		for verb, err := range map[string]error{"list": listErr, "get": getErr} {
			var re *readError
			if !errors.As(err, &re) || re.code != readreason.RadarKindNotCollected {
				t.Errorf("%s %s: %v, want radar_kind_not_collected", name, verb, err)
			}
		}
	}
	if got := api.recorded(); len(got) != 0 {
		t.Fatalf("Radar's own identities reached the API server: %v", got)
	}
}

func TestMCPSecretsTellATokenlessPersonTheyNeedAToken(t *testing.T) {
	useMCPUncollectedSecrets(t)
	api := serveMCPSecretAPI(t)
	prev := pkgauth.CurrentCredentialMode()
	pkgauth.SetCredentialMode(pkgauth.CredentialsUserToken)
	t.Cleanup(func() { pkgauth.SetCredentialMode(prev) })
	ctx := secretReaderContext(t, "alice", nil, []string{"alpha"}, "alpha")

	_, _, listErr := handleListResources(ctx, nil, listResourcesInput{Kind: "secrets"})
	_, _, getErr := handleGetResource(ctx, nil, getResourceInput{Kind: "secrets", Namespace: "alpha", Name: "db"})
	for verb, err := range map[string]error{"list": listErr, "get": getErr} {
		if err == nil || !strings.HasPrefix(err.Error(), pkgauth.UserTokenRequiredReason+": ") || !k8s.IsUserTokenRequired(err.Error()) {
			t.Errorf("%s: %v, want the user-token refusal", verb, err)
		}
	}
	if got := api.recorded(); len(got) != 0 {
		t.Fatalf("a tokenless person reached the API server: %v", got)
	}
}

// Rows read while the connection is replaced belong to the old cluster: the
// answer is connection_changed, with none of them.
func TestMCPSecretsReadAcrossAConnectionChangeAreDiscarded(t *testing.T) {
	for _, verb := range []string{"list", "get"} {
		t.Run(verb, func(t *testing.T) {
			useMCPUncollectedSecrets(t)
			arrived, release := make(chan struct{}, 4), make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				arrived <- struct{}{}
				<-release
				w.Header().Set("Content-Type", "application/json")
				secret := corev1.Secret{TypeMeta: metav1.TypeMeta{Kind: "Secret", APIVersion: "v1"}, ObjectMeta: metav1.ObjectMeta{Namespace: "alpha", Name: "db"}}
				if strings.HasSuffix(r.URL.Path, "/db") {
					_ = json.NewEncoder(w).Encode(secret)
					return
				}
				_ = json.NewEncoder(w).Encode(corev1.SecretList{TypeMeta: metav1.TypeMeta{Kind: "SecretList", APIVersion: "v1"}, Items: []corev1.Secret{secret}})
			}))
			t.Cleanup(srv.Close)
			prev := k8s.SetTestConfig(&rest.Config{Host: srv.URL})
			t.Cleanup(func() { k8s.SetTestConfig(prev) })
			ctx := secretReaderContext(t, "alice", nil, []string{"alpha"}, "alpha")

			type answer struct {
				result *mcpsdk.CallToolResult
				err    error
			}
			done := make(chan answer, 1)
			go func() {
				var a answer
				if verb == "list" {
					a.result, _, a.err = handleListResources(ctx, nil, listResourcesInput{Kind: "secrets", Namespace: "alpha"})
				} else {
					a.result, _, a.err = handleGetResource(ctx, nil, getResourceInput{Kind: "secrets", Namespace: "alpha", Name: "db"})
				}
				done <- a
			}()
			<-arrived
			k8s.ResetResourceCache()
			close(release)
			a := <-done
			var re *readError
			if a.result != nil || !errors.As(a.err, &re) || re.code != readreason.ConnectionChanged {
				t.Fatalf("got %v, %v; want connection_changed and no rows", a.result, a.err)
			}
		})
	}
}

// The connection can also change after Kubernetes answers, while the rows are
// being enriched: the answer is still connection_changed.
func TestMCPSecretsEnrichedAcrossAConnectionChangeAreDiscarded(t *testing.T) {
	useMCPUncollectedSecrets(t)
	serveMCPSecretAPI(t)
	ctx := secretReaderContext(t, "alice", nil, []string{"alpha"}, "alpha")
	attach := attachLiveSecretContext
	enriched := false
	attachLiveSecretContext = func(ctx context.Context, results []any, objs []runtime.Object, namespaces []string) {
		attach(ctx, results, objs, namespaces)
		enriched = true
		k8s.ResetResourceCache()
	}
	t.Cleanup(func() { attachLiveSecretContext = attach })

	result, _, err := handleListResources(ctx, nil, listResourcesInput{Kind: "secrets", Namespace: "alpha"})
	var re *readError
	if !enriched || result != nil || !errors.As(err, &re) || re.code != readreason.ConnectionChanged {
		t.Fatalf("enriched=%v: got %v, %v; want connection_changed and no rows", enriched, result, err)
	}
}

// A live Secret read Radar's ceiling refused names the grant, not the
// person's access; the person's own refusal keeps its code.
func TestMCPLiveSecretErrorsNameTheCeiling(t *testing.T) {
	pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationConstrained})
	t.Cleanup(func() { pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationLegacy}) })
	refusal := k8s.CeilingRefusalError(authv1.ResourceAttributes{Namespace: "beta", Resource: "secrets", Verb: "list"})
	var re *readError
	if err := liveSecretListError(context.Background(), refusal, []string{"beta"}); !errors.As(err, &re) || re.code != readreason.RadarCeiling || !strings.Contains(err.Error(), "needs secrets in beta") {
		t.Fatalf("list error = %v", err)
	}
	forbidden := liveSecretListError(context.Background(), &apierrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Code: http.StatusForbidden, Reason: metav1.StatusReasonForbidden}}, []string{"beta"})
	if !errors.As(forbidden, &re) || re.code != readreason.UserForbidden {
		t.Fatalf("person's refusal = %v", forbidden)
	}
}
