package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"

	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/k8score"
	"github.com/skyhook-io/radar/pkg/readreason"
)

// liveSecretAPI serves Secrets by namespace, in pages of the requested limit,
// and records every Secret request with the identity it was made as.
type liveSecretAPI struct {
	*httptest.Server
	secrets map[string][]corev1.Secret
	denied  map[string]bool

	mu       sync.Mutex
	requests []liveSecretRequest
}

type liveSecretRequest struct {
	path, impersonated, bearer, continueToken, limit string
}

func newLiveSecretAPI(t *testing.T, secrets map[string][]corev1.Secret, denied ...string) *liveSecretAPI {
	t.Helper()
	api := &liveSecretAPI{secrets: secrets, denied: map[string]bool{}}
	for _, ns := range denied {
		api.denied[ns] = true
	}
	api.Server = httptest.NewServer(http.HandlerFunc(api.serve))
	t.Cleanup(api.Close)
	return api
}

func (a *liveSecretAPI) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if !strings.Contains(r.URL.Path, "/secrets") {
		http.NotFound(w, r)
		return
	}
	a.mu.Lock()
	a.requests = append(a.requests, liveSecretRequest{path: r.URL.Path, impersonated: r.Header.Get("Impersonate-User"), bearer: strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), continueToken: r.URL.Query().Get("continue"), limit: r.URL.Query().Get("limit")})
	a.mu.Unlock()
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/"), "/")
	namespace := ""
	if parts[0] == "namespaces" {
		namespace = parts[1]
	}
	if a.denied[namespace] {
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusFailure, Reason: metav1.StatusReasonForbidden, Code: http.StatusForbidden, Message: "secrets is forbidden"})
		return
	}
	var all []corev1.Secret
	if namespace == "" {
		for _, ns := range slices.Sorted(maps.Keys(a.secrets)) {
			all = append(all, a.secrets[ns]...)
		}
	} else {
		all = a.secrets[namespace]
	}
	if len(parts) == 4 || (namespace == "" && len(parts) == 2) {
		name := parts[len(parts)-1]
		for _, s := range all {
			if s.Name == name {
				_ = json.NewEncoder(w).Encode(s)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusFailure, Reason: metav1.StatusReasonNotFound, Code: http.StatusNotFound})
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

func (a *liveSecretAPI) recorded() []liveSecretRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.requests)
}

func secretsNamed(namespace string, names ...string) []corev1.Secret {
	out := make([]corev1.Secret, 0, len(names))
	for _, name := range names {
		out = append(out, corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}, Type: corev1.SecretTypeOpaque, Data: map[string][]byte{"password": []byte("hunter2")}})
	}
	return out
}

// useLiveSecretAPI points Radar's own config at api, guarded the way
// Initialize guards it, with Secret collection off.
func useLiveSecretAPI(t *testing.T, api *liveSecretAPI) {
	t.Helper()
	setSecretCollectionDisabled(t, true)
	cfg := &rest.Config{Host: api.URL, QPS: 50, Burst: 100}
	guardOwnSecretRequests(cfg)
	prev := SetTestConfig(cfg)
	t.Cleanup(func() { SetTestConfig(prev) })
}

func personContext(user *pkgauth.User) context.Context {
	return pkgauth.ContextWithUser(context.Background(), user)
}

func TestLiveSecretReadsRunAsThePerson(t *testing.T) {
	for _, mode := range []pkgauth.CredentialMode{pkgauth.CredentialsImpersonate, pkgauth.CredentialsUserToken} {
		t.Run(string(mode), func(t *testing.T) {
			setCredentialMode(t, mode)
			api := newLiveSecretAPI(t, map[string][]corev1.Secret{"alpha": secretsNamed("alpha", "a1", "a2"), "beta": secretsNamed("beta", "b1")})
			useLiveSecretAPI(t, api)
			ctx := personContext(&pkgauth.User{Username: "alice", Groups: []string{"dev"}, Token: "alice-token"})

			list, err := ListSecretsLive(ctx, nil, 100)
			if err != nil || len(list.Items) != 3 {
				t.Fatalf("cluster-wide list: %d items, %v", len(list.Items), err)
			}
			list, err = ListSecretsLive(ctx, []string{"alpha", "beta"}, 100)
			if err != nil || len(list.Items) != 3 || !slices.Equal(list.Read, []string{"alpha", "beta"}) || len(list.Failed) != 0 {
				t.Fatalf("per-namespace list: %+v, %v", list, err)
			}
			secret, err := GetSecretLive(ctx, "alpha", "a1")
			if err != nil || secret.Name != "a1" || string(secret.Data["password"]) != "hunter2" || secret.Kind != "Secret" {
				t.Fatalf("get: %+v, %v", secret, err)
			}

			requests := api.recorded()
			if len(requests) != 4 {
				t.Fatalf("requests = %+v, want 4", requests)
			}
			for _, req := range requests {
				switch mode {
				case pkgauth.CredentialsImpersonate:
					if req.impersonated != "alice" {
						t.Fatalf("%s ran as %q, want alice", req.path, req.impersonated)
					}
				case pkgauth.CredentialsUserToken:
					if req.bearer != "alice-token" || req.impersonated != "" {
						t.Fatalf("%s ran with token %q impersonating %q, want alice's own token", req.path, req.bearer, req.impersonated)
					}
				}
			}
		})
	}
}

// Radar's own identities never read live: no user is its ServiceAccount, and
// background identities run on its credentials. A person in user-token mode
// with no token gets an explicit refusal, never another identity.
func TestLiveSecretReadsRefuseRadarsOwnIdentities(t *testing.T) {
	api := newLiveSecretAPI(t, map[string][]corev1.Secret{"alpha": secretsNamed("alpha", "a1")})
	useLiveSecretAPI(t, api)
	for name, ctx := range map[string]context.Context{
		"no user":    context.Background(),
		"system":     personContext(&pkgauth.User{Username: "radar:system:issues", Groups: []string{"radar:system"}}),
		"ai reader":  personContext(&pkgauth.User{Username: "radar:ai:org-1", Groups: []string{"radar:ai:reader"}}),
		"flagged":    personContext(&pkgauth.User{Username: "svc", System: true}),
		"empty name": personContext(&pkgauth.User{}),
	} {
		if _, err := ListSecretsLive(ctx, []string{"alpha"}, 100); !errors.Is(err, ErrSecretCollectionDisabled) {
			t.Errorf("%s list: %v, want ErrSecretCollectionDisabled", name, err)
		}
		if _, err := GetSecretLive(ctx, "alpha", "a1"); !errors.Is(err, ErrSecretCollectionDisabled) {
			t.Errorf("%s get: %v, want ErrSecretCollectionDisabled", name, err)
		}
	}
	if got := api.recorded(); len(got) != 0 {
		t.Fatalf("Radar's own identities reached the API server: %+v", got)
	}

	setCredentialMode(t, pkgauth.CredentialsUserToken)
	tokenless := personContext(&pkgauth.User{Username: "alice"})
	if _, err := ListSecretsLive(tokenless, nil, 100); !errors.Is(err, ErrLiveSecretUserTokenRequired) || !IsUserTokenRequired(err.Error()) {
		t.Fatalf("tokenless person list: %v, want the user-token refusal", err)
	}
	if _, err := GetSecretLive(tokenless, "alpha", "a1"); !errors.Is(err, ErrLiveSecretUserTokenRequired) {
		t.Fatalf("tokenless person get: %v, want the user-token refusal", err)
	}
	if got := api.recorded(); len(got) != 0 {
		t.Fatalf("a tokenless person reached the API server: %+v", got)
	}
}

func TestLiveSecretReadIsOffWithCollectionOn(t *testing.T) {
	setSecretCollectionDisabled(t, false)
	if LiveSecretReadAvailable(&pkgauth.User{Username: "alice"}) {
		t.Fatal("Secrets read live with collection on")
	}
	if _, err := ListSecretsLive(personContext(&pkgauth.User{Username: "alice"}), nil, 10); !errors.Is(err, ErrSecretCollectionDisabled) {
		t.Fatalf("list with collection on: %v", err)
	}
}

func TestLiveSecretListFollowsContinueTokens(t *testing.T) {
	names := make([]string, 0, 2*liveSecretPageSize+7)
	for i := range cap(names) {
		names = append(names, fmt.Sprintf("s-%04d", i))
	}
	api := newLiveSecretAPI(t, map[string][]corev1.Secret{"alpha": secretsNamed("alpha", names...)})
	useLiveSecretAPI(t, api)
	ctx := personContext(&pkgauth.User{Username: "alice"})

	list, err := ListSecretsLive(ctx, []string{"alpha"}, 10000)
	if err != nil || len(list.Items) != len(names) {
		t.Fatalf("got %d items, %v; want all %d", len(list.Items), err, len(names))
	}
	if pages := len(api.recorded()); pages != 3 {
		t.Fatalf("pages read = %d, want 3", pages)
	}
}

func TestLiveSecretListBudgetIsOneAcrossNamespaces(t *testing.T) {
	api := newLiveSecretAPI(t, map[string][]corev1.Secret{"alpha": secretsNamed("alpha", "a1", "a2", "a3"), "beta": secretsNamed("beta", "b1", "b2", "b3")})
	useLiveSecretAPI(t, api)
	ctx := personContext(&pkgauth.User{Username: "alice"})

	if list, err := ListSecretsLive(ctx, []string{"alpha", "beta"}, 6); err != nil || len(list.Items) != 6 {
		t.Fatalf("at the budget: %d items, %v", len(list.Items), err)
	}
	for _, namespaces := range [][]string{{"alpha", "beta"}, nil} {
		_, err := ListSecretsLive(ctx, namespaces, 5)
		if !errors.Is(err, ErrLiveSecretListTooLarge) || LiveSecretErrorCode(err) != readreason.ListTooLarge {
			t.Fatalf("%v over the budget: %v, want list too large", namespaces, err)
		}
	}
}

func TestLiveSecretListReportsFailedNamespaces(t *testing.T) {
	api := newLiveSecretAPI(t, map[string][]corev1.Secret{"alpha": secretsNamed("alpha", "a1"), "beta": secretsNamed("beta", "b1")}, "beta")
	useLiveSecretAPI(t, api)
	list, err := ListSecretsLive(personContext(&pkgauth.User{Username: "alice"}), []string{"alpha", "beta"}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 || list.Items[0].Name != "a1" || !slices.Equal(list.Read, []string{"alpha"}) || !slices.Equal(list.Failed[readreason.UserForbidden], []string{"beta"}) {
		t.Fatalf("list = %+v, want alpha read and beta a user_forbidden gap", list)
	}
}

func TestLiveSecretListCancelsWithTheCaller(t *testing.T) {
	api := newLiveSecretAPI(t, map[string][]corev1.Secret{"alpha": secretsNamed("alpha", "a1")})
	useLiveSecretAPI(t, api)
	ctx, cancel := context.WithCancel(personContext(&pkgauth.User{Username: "alice"}))
	cancel()
	if _, err := ListSecretsLive(ctx, []string{"alpha", "beta"}, 100); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled caller: %v, want context.Canceled", err)
	}
}

// A live list serves what a cached list serves: no managed fields, no
// last-applied, and Helm release Secrets with keys but no values.
func TestLiveSecretListProjection(t *testing.T) {
	plain := secretsNamed("alpha", "app")[0]
	plain.ManagedFields = []metav1.ManagedFieldsEntry{{Manager: "kubectl"}}
	plain.Annotations = map[string]string{"kubectl.kubernetes.io/last-applied-configuration": "{}", "keep": "yes"}
	helm := corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "alpha", Name: "sh.helm.release.v1.web.v1"}, Type: k8score.HelmReleaseSecretType, Data: map[string][]byte{"release": []byte("H4sIpayload")}}
	api := newLiveSecretAPI(t, map[string][]corev1.Secret{"alpha": {plain, helm}})
	useLiveSecretAPI(t, api)
	ctx := personContext(&pkgauth.User{Username: "alice"})

	list, err := ListSecretsLive(ctx, []string{"alpha"}, 100)
	if err != nil || len(list.Items) != 2 {
		t.Fatalf("list: %d, %v", len(list.Items), err)
	}
	for _, item := range list.Items {
		if item.ManagedFields != nil || item.Annotations["kubectl.kubernetes.io/last-applied-configuration"] != "" {
			t.Fatalf("%s kept managed fields or last-applied: %+v", item.Name, item.ObjectMeta)
		}
		switch item.Name {
		case "app":
			if item.Annotations["keep"] != "yes" || string(item.Data["password"]) != "hunter2" {
				t.Fatalf("ordinary Secret lost data: %+v", item)
			}
		default:
			if value, ok := item.Data["release"]; !ok || value != nil {
				t.Fatalf("Helm release Secret served %q (key kept: %v)", value, ok)
			}
		}
	}
	got, err := GetSecretLive(ctx, "alpha", "app")
	if err != nil || got.ManagedFields != nil || got.Annotations["kubectl.kubernetes.io/last-applied-configuration"] != "" {
		t.Fatalf("get kept managed fields or last-applied: %+v, %v", got, err)
	}
}

// setLiveSecretLimits sets the page body allowance, and a budget that holds
// one page in flight plus rowRoom bytes of rows.
func setLiveSecretLimits(t *testing.T, rowRoom, pageBody int) {
	t.Helper()
	budget := pageBody*(1+liveSecretDecodeFactor()) + rowRoom
	prevBudget, prevBody := liveSecretByteBudget, liveSecretPageBodyBytes
	liveSecretByteBudget, liveSecretPageBodyBytes = budget, pageBody
	t.Cleanup(func() { liveSecretByteBudget, liveSecretPageBodyBytes = prevBudget, prevBody })
}

// shortKey is the i-th of the shortest distinct Secret data keys.
func shortKey(i, length int) string {
	const chars = "abcdefghijklmnopqrstuvwxyz0123456789"
	key := make([]byte, length)
	for j := range key {
		key[j] = chars[i%len(chars)]
		i /= len(chars)
	}
	return string(key)
}

// manyKeySecret holds n data keys of the given length, every value empty:
// valid however many there are, since Kubernetes caps only value bytes.
func manyKeySecret(namespace, name string, n, keyLength int) corev1.Secret {
	secret := corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}, Type: corev1.SecretTypeOpaque, Data: map[string][]byte{}}
	for i := range n {
		secret.Data[shortKey(i, keyLength)] = []byte{}
	}
	return secret
}

// Metadata counts toward the byte budget, not only Secret data.
func TestLiveSecretListBudgetCountsMetadata(t *testing.T) {
	annotated := make([]corev1.Secret, 0, 40)
	for i := range 40 {
		annotated = append(annotated, corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "alpha", Name: fmt.Sprintf("s-%02d", i), Annotations: map[string]string{"note": strings.Repeat("x", 200<<10)}}})
	}
	api := newLiveSecretAPI(t, map[string][]corev1.Secret{"alpha": annotated})
	useLiveSecretAPI(t, api)
	setLiveSecretLimits(t, 5<<19, 512<<10)
	ctx := personContext(&pkgauth.User{Username: "alice"})
	for _, namespaces := range [][]string{{"alpha"}, nil} {
		if _, err := ListSecretsLive(ctx, namespaces, 1000); !errors.Is(err, ErrLiveSecretListTooLarge) {
			t.Fatalf("%v: 8MiB of annotations against 2.5MiB of room for rows: %v, want list too large", namespaces, err)
		}
	}
}

// Secrets of many short keys hold several times their encoded size; the
// budget charges what they hold. 20 Secrets of 20,000 keys encode in about
// 4MiB and hold over 30MiB.
func TestLiveSecretListBudgetCountsWhatManyKeysHold(t *testing.T) {
	var secrets []corev1.Secret
	for i := range 20 {
		secrets = append(secrets, manyKeySecret("alpha", fmt.Sprintf("s-%02d", i), 20000, 4))
	}
	api := newLiveSecretAPI(t, map[string][]corev1.Secret{"alpha": secrets})
	useLiveSecretAPI(t, api)
	setLiveSecretLimits(t, 9<<20, 1<<20)
	if _, err := ListSecretsLive(personContext(&pkgauth.User{Username: "alice"}), []string{"alpha"}, 1000); !errors.Is(err, ErrLiveSecretListTooLarge) {
		t.Fatalf("over 30MiB of rows against 9MiB of room: %v, want list too large", err)
	}
}

// heapOf measures the heap decode keeps after it returns.
func heapOf(t *testing.T, decode func() any) int {
	t.Helper()
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	kept := decode()
	runtime.GC()
	runtime.ReadMemStats(&after)
	runtime.KeepAlive(kept)
	return int(after.HeapAlloc) - int(before.HeapAlloc)
}

// retainedSecretBytes is at or above the heap decoded Secrets really hold,
// through JSON and protobuf, at Go's map growth thresholds; and a page's
// estimate is within liveSecretDecodeFactor of its JSON body.
func TestRetainedSecretBytesCoversTheHeap(t *testing.T) {
	shapes := map[string]corev1.Secret{"ordinary": secretsNamed("alpha", "app")[0]}
	for _, n := range []int{7, 8, 9, 56, 57, 448, 449, 896, 897, 3584, 3585, 4096, 4097} {
		data := manyKeySecret("alpha", "data", n, 3)
		shapes[fmt.Sprintf("%d data keys", n)] = data
		annotated := corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "alpha", Name: "annotated", Annotations: map[string]string{}}}
		for key := range data.Data {
			annotated.Annotations[key] = ""
		}
		shapes[fmt.Sprintf("%d annotations", n)] = annotated
	}
	for name, shape := range shapes {
		copies := max(1, 20000/(len(shape.Data)+len(shape.Annotations)+1))
		list := corev1.SecretList{Items: slices.Repeat([]corev1.Secret{shape}, copies)}
		body, err := json.Marshal(list)
		if err != nil {
			t.Fatal(err)
		}
		wire, err := list.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		estimate := 0
		for i := range list.Items {
			estimate += retainedSecretBytes(&list.Items[i])
		}
		decoders := map[string]func() any{
			"json": func() any {
				var decoded corev1.SecretList
				if err := json.Unmarshal(body, &decoded); err != nil {
					t.Fatal(err)
				}
				return &decoded
			},
			"protobuf": func() any {
				var decoded corev1.SecretList
				if err := decoded.Unmarshal(wire); err != nil {
					t.Fatal(err)
				}
				return &decoded
			},
		}
		for decoder, decode := range decoders {
			if heap := heapOf(t, decode); estimate < heap {
				t.Errorf("%s through %s: estimated %d bytes, the heap holds %d", name, decoder, estimate, heap)
			}
		}
		if limit := liveSecretDecodeFactor() * len(body); estimate > limit {
			t.Errorf("%s: estimated %d bytes from a %d-byte body, over %dx", name, estimate, len(body), liveSecretDecodeFactor())
		}
	}
}

// Helm release payloads are dropped from every page, and their size isn't
// held against the budget. A page over its body allowance is asked for again
// with half the limit.
func TestLiveSecretListDropsHelmPayloadsAcrossPages(t *testing.T) {
	var mixed []corev1.Secret
	for i := range 3 {
		mixed = append(mixed,
			corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "alpha", Name: fmt.Sprintf("sh.helm.release.v1.web.v%d", i)}, Type: k8score.HelmReleaseSecretType, Data: map[string][]byte{"release": make([]byte, 512<<10)}},
			secretsNamed("alpha", fmt.Sprintf("app-%d", i))[0],
		)
	}
	api := newLiveSecretAPI(t, map[string][]corev1.Secret{"alpha": mixed})
	useLiveSecretAPI(t, api)
	setLiveSecretLimits(t, 1<<20, 1<<20)
	list, err := ListSecretsLive(personContext(&pkgauth.User{Username: "alice"}), []string{"alpha"}, 100)
	if err != nil || len(list.Items) != 6 {
		t.Fatalf("list: %d items, %v", len(list.Items), err)
	}
	for _, item := range list.Items {
		if item.Type == k8score.HelmReleaseSecretType && item.Data["release"] != nil {
			t.Fatalf("%s kept its Helm payload", item.Name)
		}
	}
	requests := api.recorded()
	if len(requests) < 3 || requests[0].limit != "101" || requests[1].continueToken != "" || requests[1].limit != "50" {
		t.Fatalf("requests = %+v, want the first page retried at half its limit", requests)
	}
}

// Tiny Secrets come in full pages.
func TestLiveSecretListReadsTinySecretsInFullPages(t *testing.T) {
	names := make([]string, 25000)
	for i := range names {
		names[i] = fmt.Sprintf("s-%05d", i)
	}
	api := newLiveSecretAPI(t, map[string][]corev1.Secret{"alpha": secretsNamed("alpha", names...)})
	useLiveSecretAPI(t, api)
	list, err := ListSecretsLive(personContext(&pkgauth.User{Username: "alice"}), nil, LiveSecretListDefaultMax)
	if err != nil || len(list.Items) != len(names) {
		t.Fatalf("list: %d items, %v", len(list.Items), err)
	}
	if got := len(api.recorded()); got > len(names)/liveSecretPageSize+1 {
		t.Fatalf("%d requests for %d Secrets, want full pages of %d", got, len(names), liveSecretPageSize)
	}
}

// One Secret over a whole page's body allowance can't be listed.
func TestLiveSecretListRefusesASecretOverAPage(t *testing.T) {
	big := secretsNamed("alpha", "big")[0]
	big.Data["blob"] = make([]byte, 256<<10)
	api := newLiveSecretAPI(t, map[string][]corev1.Secret{"alpha": {big}})
	useLiveSecretAPI(t, api)
	setLiveSecretLimits(t, 1<<20, 64<<10)
	if _, err := ListSecretsLive(personContext(&pkgauth.User{Username: "alice"}), []string{"alpha"}, 100); !errors.Is(err, ErrLiveSecretListTooLarge) {
		t.Fatalf("a Secret over a page's allowance: %v, want list too large", err)
	}
}

// A kept row shares nothing with its page: the page's entries, Helm payloads
// included, are released with it.
func TestKeepSecretRowsDetachesFromThePage(t *testing.T) {
	helm := corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "alpha", Name: "sh.helm.release.v1.web.v1"}, Type: k8score.HelmReleaseSecretType, Data: map[string][]byte{"release": []byte("H4sIpayload")}}
	page := &corev1.SecretList{Items: []corev1.Secret{secretsNamed("alpha", "app")[0], helm}}
	backing := page.Items
	rows, size := keepSecretRows(page)
	if len(rows) != 2 || size <= 0 || page.Items != nil {
		t.Fatalf("rows = %d, size = %d, page items = %v", len(rows), size, page.Items)
	}
	for i := range backing {
		if rows[i] == &backing[i] || backing[i].Name != "" || backing[i].Data != nil {
			t.Fatalf("row %d still tied to its page: %+v", i, backing[i])
		}
	}
	if string(rows[0].Data["password"]) != "hunter2" || rows[1].Data["release"] != nil {
		t.Fatalf("rows = %+v", rows)
	}
}

// stalledSecretAPI accepts Secret requests and never answers them until the
// client gives up. arrived receives one value per request.
func stalledSecretAPI(t *testing.T) (arrived chan struct{}) {
	t.Helper()
	arrived = make(chan struct{}, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	setSecretCollectionDisabled(t, true)
	prev := SetTestConfig(&rest.Config{Host: srv.URL, QPS: 50, Burst: 100})
	t.Cleanup(func() { SetTestConfig(prev) })
	return arrived
}

func TestLiveSecretReadsTimeOut(t *testing.T) {
	stalledSecretAPI(t)
	prev := liveSecretReadTimeout
	liveSecretReadTimeout = 100 * time.Millisecond
	t.Cleanup(func() { liveSecretReadTimeout = prev })
	ctx := personContext(&pkgauth.User{Username: "alice"})
	if _, err := GetSecretLive(ctx, "alpha", "a1"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("stalled get: %v, want a deadline", err)
	}
	if _, err := ListSecretsLive(ctx, nil, 100); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("stalled list: %v, want a deadline", err)
	}
}

// A caller who goes away while Kubernetes is answering ends the read then,
// not at its timeout.
func TestLiveSecretReadsCancelInFlight(t *testing.T) {
	arrived := stalledSecretAPI(t)
	reads := map[string]func(context.Context) error{
		"get":  func(ctx context.Context) error { _, err := GetSecretLive(ctx, "alpha", "a1"); return err },
		"list": func(ctx context.Context) error { _, err := ListSecretsLive(ctx, nil, 100); return err },
		"namespaced": func(ctx context.Context) error {
			_, err := ListSecretsLive(ctx, []string{"alpha", "beta"}, 100)
			return err
		},
	}
	for name, read := range reads {
		ctx, cancel := context.WithCancel(personContext(&pkgauth.User{Username: "alice"}))
		done := make(chan error, 1)
		go func() { done <- read(ctx) }()
		<-arrived
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("%s: %v, want context.Canceled", name, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s kept reading after the caller left", name)
		}
		for len(arrived) > 0 {
			<-arrived
		}
	}
}

func TestListSecretsLiveWithSelectorFiltersServerSideBeforeBudget(t *testing.T) {
	setSecretCollectionDisabled(t, true)
	var seenSelectors []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sel := r.URL.Query().Get("labelSelector")
		mu.Lock()
		seenSelectors = append(seenSelectors, sel)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		// Simulate 5 non-matching Secrets when unfiltered (over maxItems=2)
		// vs 1 matching Secret when the API server filters by app=api.
		var items []corev1.Secret
		if sel == "app=api" {
			items = []corev1.Secret{{ObjectMeta: metav1.ObjectMeta{Namespace: "alpha", Name: "api-secret", Labels: map[string]string{"app": "api"}}}}
		} else {
			for i := 0; i < 5; i++ {
				items = append(items, corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "alpha", Name: fmt.Sprintf("helm-%d", i)}})
			}
		}
		_ = json.NewEncoder(w).Encode(corev1.SecretList{TypeMeta: metav1.TypeMeta{Kind: "SecretList", APIVersion: "v1"}, Items: items})
	}))
	t.Cleanup(srv.Close)
	prev := SetTestConfig(&rest.Config{Host: srv.URL})
	t.Cleanup(func() { SetTestConfig(prev) })

	ctx := personContext(&pkgauth.User{Username: "alice"})
	if _, err := ListSecretsLive(ctx, []string{"alpha"}, 2); !errors.Is(err, ErrLiveSecretListTooLarge) {
		t.Fatalf("unfiltered over-budget list: got %v, want ErrLiveSecretListTooLarge", err)
	}
	list, err := ListSecretsLiveWithSelector(ctx, []string{"alpha"}, 2, "app=api")
	if err != nil {
		t.Fatalf("filtered list: %v", err)
	}
	if len(list.Items) != 1 || list.Items[0].Name != "api-secret" {
		t.Fatalf("items = %v, want [api-secret]", list.Items)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(seenSelectors, "app=api") {
		t.Fatalf("API server never received labelSelector=app=api; saw %v", seenSelectors)
	}
}
