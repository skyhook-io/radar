package k8s

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	authv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"

	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	radarremotecommand "github.com/skyhook-io/radar/pkg/remotecommand"
)

func setConstrained(t *testing.T) {
	t.Helper()
	pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationConstrained})
	t.Cleanup(func() { pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationLegacy}) })
}

// ceilingAPIServer plays an API server under constrained impersonation.
// ceiling holds the "verb resource namespace" tuples Radar's ceiling allows,
// user those the impersonated user may do. A request passes only when both
// allow it, as Kubernetes enforces; SelfSubjectAccessReviews answer for the
// user when impersonated and for Radar's ceiling otherwise, and
// SubjectAccessReviews answer for the user they name.
type ceilingAPIServer struct {
	*httptest.Server
	ceiling, user map[string]bool
	probeStatus   atomic.Int32
	// userReviewFails makes reviews of the user's own permissions fail, and
	// userReviewStalls makes them wait that long before answering.
	userReviewFails  atomic.Bool
	userReviewStalls atomic.Int64
	// userSelector, when set, is a label selector a review of the user must
	// carry to be allowed, like an authorizer that grants only labelled reads.
	userSelector string
	mu           sync.Mutex
	requests     []string
}

func newCeilingAPIServer(t *testing.T, ceiling, user map[string]bool) *ceilingAPIServer {
	t.Helper()
	s := &ceilingAPIServer{ceiling: ceiling, user: user}
	s.probeStatus.Store(http.StatusCreated)
	s.Server = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

func tuple(verb string, a *authv1.ResourceAttributes) string {
	return verb + " " + a.Resource + " " + a.Namespace
}

func (s *ceilingAPIServer) serve(w http.ResponseWriter, r *http.Request) {
	impersonated := r.Header.Get("Impersonate-User") != ""
	s.mu.Lock()
	s.requests = append(s.requests, r.Method+" "+r.URL.Path)
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	writeStatus := func(code int, msg string) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusFailure, Code: int32(code), Message: msg, Reason: metav1.StatusReasonForbidden})
	}
	switch {
	case strings.HasSuffix(r.URL.Path, "/selfsubjectreviews"):
		if code := int(s.probeStatus.Load()); code != http.StatusCreated {
			writeStatus(code, "users \"radar:impersonation-probe\" is forbidden")
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"apiVersion":"authentication.k8s.io/v1","kind":"SelfSubjectReview","status":{"userInfo":{"username":"radar:impersonation-probe"}}}`))
		return
	case strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews"):
		var review authv1.SelfSubjectAccessReview
		body, _ := io.ReadAll(r.Body)
		if _, _, err := scheme.Codecs.UniversalDeserializer().Decode(body, nil, &review); err != nil || review.Spec.ResourceAttributes == nil {
			writeStatus(http.StatusBadRequest, "bad review")
			return
		}
		a := review.Spec.ResourceAttributes
		if impersonated {
			allowed, ok := s.reviewUser(r, a)
			if !ok {
				writeStatus(http.StatusInternalServerError, "authorizer unavailable")
				return
			}
			review.Status.Allowed = allowed
		} else {
			verb, ok := strings.CutPrefix(a.Verb, "impersonate-on:user-info:")
			review.Status.Allowed = ok && s.ceiling[tuple(verb, a)]
		}
		review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SelfSubjectAccessReview"
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(review)
		return
	case strings.HasSuffix(r.URL.Path, "/subjectaccessreviews"):
		var review authv1.SubjectAccessReview
		body, _ := io.ReadAll(r.Body)
		if _, _, err := scheme.Codecs.UniversalDeserializer().Decode(body, nil, &review); err != nil || review.Spec.ResourceAttributes == nil {
			writeStatus(http.StatusBadRequest, "bad review")
			return
		}
		allowed, ok := s.reviewUser(r, review.Spec.ResourceAttributes)
		if !ok {
			writeStatus(http.StatusInternalServerError, "authorizer unavailable")
			return
		}
		review.Status.Allowed = allowed
		review.APIVersion, review.Kind = "authorization.k8s.io/v1", "SubjectAccessReview"
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(review)
		return
	}
	info, err := requestInfoFactory.NewRequestInfo(r)
	if err != nil {
		writeStatus(http.StatusBadRequest, err.Error())
		return
	}
	a := &authv1.ResourceAttributes{Resource: info.Resource, Namespace: info.Namespace}
	if info.Resource == "namespaces" {
		a.Namespace = info.Name
	}
	if !s.ceiling[tuple(info.Verb, a)] {
		writeStatus(http.StatusForbidden, `User "system:serviceaccount:radar:radar" cannot impersonate-on:user-info:`+info.Verb)
		return
	}
	if !s.user[tuple(info.Verb, a)] {
		writeStatus(http.StatusForbidden, `User "alice" cannot `+info.Verb)
		return
	}
	_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Success"}`))
}

// reviewUser answers a review of the user's own permissions on a. ok is false
// when the review fails.
func (s *ceilingAPIServer) reviewUser(r *http.Request, a *authv1.ResourceAttributes) (allowed, ok bool) {
	if stall := time.Duration(s.userReviewStalls.Load()); stall > 0 {
		select {
		case <-time.After(stall):
		case <-r.Context().Done():
		}
	}
	if s.userReviewFails.Load() {
		return false, false
	}
	if s.userSelector != "" && (a.LabelSelector == nil || !strings.Contains(a.LabelSelector.RawSelector, s.userSelector)) {
		return false, true
	}
	return s.user[tuple(a.Verb, a)], true
}

func (s *ceilingAPIServer) seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.requests...)
}

func userClient(t *testing.T, srv *ceilingAPIServer, user *pkgauth.User) kubernetes.Interface {
	t.Helper()
	client, err := kubernetes.NewForConfig(UserRESTConfig(&rest.Config{Host: srv.URL, BearerToken: "radar-sa"}, user))
	if err != nil {
		t.Fatal(err)
	}
	return client
}

var alice = &pkgauth.User{Username: "alice", Groups: []string{"devs"}}

func TestConstrainedTransportRefusesUnsupportedIdentities(t *testing.T) {
	setConstrained(t)
	srv := newCeilingAPIServer(t, map[string]bool{"delete deployments shop": true}, map[string]bool{"delete deployments shop": true})
	for _, tc := range []struct {
		name string
		user *pkgauth.User
		want string
	}{
		{"system:masters", &pkgauth.User{Username: "alice", Groups: []string{"devs", "system:masters"}}, MastersRefusalMessage},
		{"service account", &pkgauth.User{Username: "system:serviceaccount:shop:default"}, ServiceAccountRefusalMessage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := userClient(t, srv, tc.user).AppsV1().Deployments("shop").Delete(context.Background(), "web", metav1.DeleteOptions{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
			if code, status, _ := RadarRefusal(err); code != ErrorCodeIdentityUnsupported || status != http.StatusForbidden {
				t.Fatalf("code = %q/%d", code, status)
			}
			if AccessReasonForError(err) != ReasonIdentityUnsupported {
				t.Fatalf("reason = %q", AccessReasonForError(err))
			}
		})
	}
	if got := srv.seen(); len(got) != 0 {
		t.Fatalf("refused identities reached the API server: %v", got)
	}
}

func TestLegacyModeLeavesImpersonationUnchanged(t *testing.T) {
	srv := newCeilingAPIServer(t, map[string]bool{}, map[string]bool{})
	base := &rest.Config{Host: srv.URL, BearerToken: "radar-sa"}
	masters := &pkgauth.User{Username: "alice", Groups: []string{"system:masters"}}
	cfg := UserRESTConfig(base, masters)
	if cfg.WrapTransport != nil {
		t.Fatal("legacy mode must not wrap the user's transport")
	}
	if cfg.Impersonate.UserName != "alice" || len(cfg.Impersonate.Groups) != 1 {
		t.Fatalf("impersonation = %+v", cfg.Impersonate)
	}
	if IdentityRefusal(masters) != "" || ImpersonationBlockReason(context.Background(), masters) != "" {
		t.Fatal("legacy mode refuses no identity")
	}
	if got := ImpersonationSystemGroups("alice", []string{"devs"}); len(got) != 1 {
		t.Fatalf("legacy SAR groups changed: %v", got)
	}
	if ok, err := CeilingAllows(context.Background(), authv1.ResourceAttributes{Verb: "delete", Resource: "namespaces"}); !ok || err != nil {
		t.Fatalf("legacy has no ceiling: %v %v", ok, err)
	}
	// A refusal keeps the API server's own text.
	err := userClient(t, srv, alice).CoreV1().Namespaces().Delete(context.Background(), "shop", metav1.DeleteOptions{})
	if err == nil || strings.Contains(err.Error(), RadarCeilingMessage) {
		t.Fatalf("legacy err = %v", err)
	}
	// And sends no review of its own.
	if got := srv.seen(); len(got) != 1 {
		t.Fatalf("legacy refusal sent %v, want the delete alone", got)
	}
}

func TestConstrainedTransportExplainsRefusals(t *testing.T) {
	setConstrained(t)
	srv := newCeilingAPIServer(t,
		map[string]bool{"delete deployments shop": true, "get deployments payments": true},
		map[string]bool{"delete namespaces shop": true, "delete deployments shop": true, "delete deployments other": true},
	)
	client := userClient(t, srv, alice)
	ctx := context.Background()

	err := client.CoreV1().Namespaces().Delete(ctx, "shop", metav1.DeleteOptions{})
	if !apierrors.IsForbidden(err) || apierrors.ReasonForError(err) != metav1.StatusReason(ErrorCodeRadarCeiling) {
		t.Fatalf("namespace delete err = %v", err)
	}
	if code, _, _ := RadarRefusal(err); code != ErrorCodeRadarCeiling {
		t.Fatalf("namespace delete: code %q from %q", code, err.Error())
	}
	if !strings.Contains(err.Error(), `delete namespaces "shop"`) {
		t.Fatalf("message should name the request: %q", err.Error())
	}

	if err := client.AppsV1().Deployments("shop").Delete(ctx, "web", metav1.DeleteOptions{}); err != nil {
		t.Fatalf("delete in shop: %v", err)
	}
	if err := client.AppsV1().Deployments("other").Delete(ctx, "web", metav1.DeleteOptions{}); AccessReasonForError(err) != ReasonRadarCeiling {
		t.Fatalf("delete in other: %v", err)
	}

	// The ceiling allows it but the user can't: the API server's answer stands.
	_, err = client.AppsV1().Deployments("payments").Get(ctx, "web", metav1.GetOptions{})
	if !apierrors.IsForbidden(err) || !strings.Contains(err.Error(), `User "alice" cannot get`) {
		t.Fatalf("user refusal rewritten: %v", err)
	}
	if _, _, ok := RadarRefusal(err); ok {
		t.Fatalf("user refusal classified: %v", err)
	}
}

// When the ceiling and the user's own permissions both refuse, the user's
// denial leads. A user review that gives no answer leaves the ceiling's.
func TestConstrainedTransportUserDenialLeads(t *testing.T) {
	setConstrained(t)
	srv := newCeilingAPIServer(t,
		map[string]bool{"delete deployments shop": true},
		map[string]bool{"delete deployments shop": true, "delete deployments payments": true},
	)
	client := userClient(t, srv, alice)
	ctx := context.Background()
	userReviews := func() int {
		n := 0
		for _, r := range srv.seen() {
			if strings.HasSuffix(r, "subjectaccessreviews") {
				n++
			}
		}
		return n
	}

	// Both allow: nothing is reviewed.
	if err := client.AppsV1().Deployments("shop").Delete(ctx, "web", metav1.DeleteOptions{}); err != nil || userReviews() != 0 {
		t.Fatalf("allowed delete: err %v, %d reviews", err, userReviews())
	}

	// Both refuse.
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	err := client.AppsV1().Deployments("other").Delete(ctx, "web", metav1.DeleteOptions{})
	log.SetOutput(previous)
	if !apierrors.IsForbidden(err) || apierrors.ReasonForError(err) != metav1.StatusReasonForbidden {
		t.Fatalf("both refuse: %v", err)
	}
	if _, _, ok := RadarRefusal(err); ok {
		t.Fatalf("both refuse classified as Radar's: %v", err)
	}
	if want := `deployments.apps "web" is forbidden: User "alice" cannot delete resource "deployments" in API group "apps" in the namespace "other"`; err.Error() != want {
		t.Fatalf("both refuse message = %q, want %q", err.Error(), want)
	}
	// One review by Radar for the ceiling, one of the user.
	if got := userReviews(); got != 2 {
		t.Fatalf("both refuse sent %d reviews, want 2", got)
	}
	// Radar's log still says the ceiling refused, and what would allow it.
	if got := logs.String(); !strings.Contains(got, `Ceiling refused delete deployments.apps "web" in namespace "other"; needs edit in other; answered with the user's own denial`) {
		t.Fatalf("both refuse logged %q, want the ceiling refusal, its grant and the answer", got)
	}

	// Both refuse a request Radar can name no grant for: it is logged too.
	logs.Reset()
	log.SetOutput(&logs)
	_, err = client.CoreV1().Pods("other").Get(ctx, "web", metav1.GetOptions{})
	log.SetOutput(previous)
	if _, _, radars := RadarRefusal(err); !apierrors.IsForbidden(err) || radars {
		t.Fatalf("both refuse without a grant: %v", err)
	}
	if got := logs.String(); !strings.Contains(got, `Ceiling refused get pods "web" in namespace "other"; answered with the user's own denial`) {
		t.Fatalf("both refuse without a grant logged %q", got)
	}

	// Only the ceiling refuses.
	err = client.AppsV1().Deployments("payments").Delete(ctx, "web", metav1.DeleteOptions{})
	if need, ok := RadarCeilingNeed(err); AccessReasonForError(err) != ReasonRadarCeiling || !ok || need.String() != "edit in payments" {
		t.Fatalf("ceiling only: %v (need %q)", err, need.String())
	}

	// The user's review fails: the ceiling's refusal stands.
	srv.userReviewFails.Store(true)
	err = client.AppsV1().Deployments("other").Delete(ctx, "db", metav1.DeleteOptions{})
	if need, ok := RadarCeilingNeed(err); AccessReasonForError(err) != ReasonRadarCeiling || !ok || need.String() != "edit in other" {
		t.Fatalf("user review failed: %v (need %q)", err, need.String())
	}
}

// A user allowed to list only labelled Secrets is not blamed for a labelled
// list the ceiling refuses: a review without the selector says nothing about
// that request, so the ceiling's refusal stands.
func TestConstrainedTransportKeepsTheCeilingForSelectorRequests(t *testing.T) {
	setConstrained(t)
	srv := newCeilingAPIServer(t, map[string]bool{}, map[string]bool{"list secrets shop": true})
	srv.userSelector = "owner=helm"
	client := userClient(t, srv, alice)
	for name, opts := range map[string]metav1.ListOptions{
		"label selector": {LabelSelector: "owner=helm"},
		"field selector": {FieldSelector: "metadata.name=db"},
	} {
		_, err := client.CoreV1().Secrets("shop").List(context.Background(), opts)
		if need, ok := RadarCeilingNeed(err); AccessReasonForError(err) != ReasonRadarCeiling || !ok || need.String() != "secrets in shop" {
			t.Fatalf("%s: %v (need %q)", name, err, need.String())
		}
	}
}

// Exec that falls back to SPDY sends its requests through the upgrade
// transport. The review of the user must not ride it: a stalled review gives
// up at its timeout and the ceiling's refusal comes back.
func TestConstrainedTransportBoundsTheUserReviewOnExec(t *testing.T) {
	setConstrained(t)
	previous := userReviewTimeout
	userReviewTimeout = 300 * time.Millisecond
	t.Cleanup(func() { userReviewTimeout = previous })
	srv := newCeilingAPIServer(t, map[string]bool{"get pods shop": true}, map[string]bool{})
	srv.userReviewStalls.Store(int64(3 * time.Second))
	base := &rest.Config{Host: srv.URL, BearerToken: "radar-sa", ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
	exec, err := radarremotecommand.NewExecutor(UserRESTConfig(base, alice), mustURL(t, srv.URL+"/api/v1/namespaces/shop/pods/web/exec?command=sh"))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err = exec.StreamWithContext(context.Background(), remotecommand.StreamOptions{Stdout: io.Discard})
	took := time.Since(start)
	if !strings.Contains(fmt.Sprint(err), "needs shell in shop") {
		t.Fatalf("exec err = %v, want the ceiling's refusal", err)
	}
	if took > 2*time.Second {
		t.Fatalf("refused exec took %s, want it bounded by the review timeout", took)
	}
	posts := 0
	for _, r := range srv.seen() {
		if r == "POST /api/v1/namespaces/shop/pods/web/exec" {
			posts++
		}
	}
	if posts == 0 {
		t.Fatalf("exec never fell back to SPDY, so this test would not catch a regression: %v", srv.seen())
	}
}

func TestConstrainedTransportExplainsStreamRefusalsWithCreate(t *testing.T) {
	setConstrained(t)
	srv := newCeilingAPIServer(t, map[string]bool{"get pods shop": true}, map[string]bool{"create pods shop": true})
	err := userClient(t, srv, alice).CoreV1().RESTClient().Get().
		Namespace("shop").Resource("pods").Name("web").SubResource("exec").
		Do(context.Background()).Error()
	if AccessReasonForError(err) != ReasonRadarCeiling {
		t.Fatalf("exec over WebSocket needs create, which the ceiling refuses: %v", err)
	}
}

func TestConstrainedTransportAppliesCeilingToReviews(t *testing.T) {
	setConstrained(t)
	srv := newCeilingAPIServer(t,
		map[string]bool{"delete deployments shop": true},
		map[string]bool{"delete deployments shop": true, "delete namespaces ": true},
	)
	client := userClient(t, srv, alice)
	review := func(a authv1.ResourceAttributes) authv1.SubjectAccessReviewStatus {
		t.Helper()
		out, err := client.AuthorizationV1().SelfSubjectAccessReviews().Create(context.Background(), &authv1.SelfSubjectAccessReview{Spec: authv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &a}}, metav1.CreateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return out.Status
	}
	if s := review(authv1.ResourceAttributes{Verb: "delete", Group: "apps", Resource: "deployments", Namespace: "shop", Name: "web"}); !s.Allowed || ReviewStatusReason(s) != "" {
		t.Fatalf("both allow: %+v", s)
	}
	if s := review(authv1.ResourceAttributes{Verb: "delete", Resource: "namespaces", Name: "shop"}); s.Allowed || ReviewStatusReason(s) != ReasonRadarCeiling {
		t.Fatalf("ceiling refuses: %+v", s)
	}
	if s := review(authv1.ResourceAttributes{Verb: "patch", Group: "apps", Resource: "deployments", Namespace: "shop"}); s.Allowed || ReviewStatusReason(s) != ReasonUserDenied {
		t.Fatalf("user refuses: %+v", s)
	}
}

func TestImpersonationProbe(t *testing.T) {
	setConstrained(t)
	srv := newCeilingAPIServer(t, map[string]bool{"get deployments shop": true}, map[string]bool{"get deployments shop": true})
	base := &rest.Config{Host: srv.URL, BearerToken: "radar-sa"}

	if impersonationUnavailable(base) {
		t.Fatal("unchecked must not block")
	}
	probeImpersonation(context.Background(), base)
	state := impersonationProbeEntryFor(base).state
	if state.Available == nil || !*state.Available || state.CheckedAt.IsZero() {
		t.Fatalf("available state = %+v", state)
	}
	if !strings.Contains(strings.Join(srv.seen(), ","), "POST /apis/authentication.k8s.io/v1/selfsubjectreviews") {
		t.Fatalf("probe request not sent: %v", srv.seen())
	}

	// A server error or throttling says nothing about the ceiling.
	for _, code := range []int{http.StatusInternalServerError, http.StatusTooManyRequests} {
		srv.probeStatus.Store(int32(code))
		probeImpersonation(context.Background(), base)
		if s := impersonationProbeEntryFor(base).state; s.Available == nil || !*s.Available {
			t.Fatalf("HTTP %d settled availability: %+v", code, s)
		}
	}

	srv.probeStatus.Store(http.StatusForbidden)
	probeImpersonation(context.Background(), base)
	state = impersonationProbeEntryFor(base).state
	if state.Available == nil || *state.Available || state.Message != ImpersonationUnavailableMessage {
		t.Fatalf("unavailable state = %+v", state)
	}
	refusals := WithImpersonationRefusals(context.Background())
	_, err := userClient(t, srv, alice).AppsV1().Deployments("shop").Get(refusals, "web", metav1.GetOptions{})
	if code, status, _ := RadarRefusal(err); code != ErrorCodeImpersonationUnavailable || status != http.StatusServiceUnavailable {
		t.Fatalf("unavailable must fail fast, got %v", err)
	}
	if refusal, _ := ImpersonationRefusalInContext(refusals, err.Error()); refusal.Code != ErrorCodeImpersonationUnavailable || refusal.Status != http.StatusServiceUnavailable {
		t.Fatalf("unavailable not recorded: %v", err)
	}

	// No answer at all keeps the last state.
	dead := &rest.Config{Host: "http://127.0.0.1:1", BearerToken: "radar-sa"}
	probeImpersonation(context.Background(), dead)
	if s := impersonationProbeEntryFor(dead).state; s.Available != nil {
		t.Fatalf("unanswered probe settled availability: %+v", s)
	}
}

// Every impersonated client must come from UserRESTConfig, where constrained
// mode refuses unsupported identities; a second builder would bypass it.
func TestOnlyUserRESTConfigBuildsImpersonatedClients(t *testing.T) {
	// secret_access.go only reads the header, to let a person's request past
	// the guard on Radar's own Secret reads; it builds no client.
	allowed := map[string]bool{"internal/k8s/user_config.go": true, "internal/k8s/impersonation.go": true, "internal/k8s/secret_access.go": true}
	root := filepath.Join("..", "..")
	var offenders []string
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, needle := range []string{"ImpersonatedConfig(", "ImpersonatedClient(", "ImpersonatedDynamicClient(", "rest.ImpersonationConfig", "Impersonate-User"} {
				if strings.Contains(string(src), needle) && !allowed[rel] {
					offenders = append(offenders, rel+": "+needle)
				}
			}
			return nil
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
	if len(offenders) > 0 {
		t.Fatalf("impersonated clients built outside UserRESTConfig:\n%s", strings.Join(offenders, "\n"))
	}
}

func TestImpersonationCapabilityJSON(t *testing.T) {
	no := false
	for _, tc := range []struct {
		name string
		cap  ImpersonationCapability
		want string
	}{
		{"legacy", ImpersonationCapability{Mode: pkgauth.ImpersonationLegacy}, `{"mode":"legacy"}`},
		{"not checked yet", ImpersonationCapability{Mode: pkgauth.ImpersonationConstrained}, `{"available":null,"mode":"constrained"}`},
		{"unavailable", ImpersonationCapability{Mode: pkgauth.ImpersonationConstrained, Availability: ImpersonationAvailability{Available: &no, CheckedAt: time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), Message: ImpersonationUnavailableMessage}},
			`{"available":false,"checkedAt":"2026-12-01T10:00:00Z","message":"` + ImpersonationUnavailableMessage + `","mode":"constrained"}`},
	} {
		got, err := json.Marshal(tc.cap)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != tc.want {
			t.Errorf("%s:\n got %s\nwant %s", tc.name, got, tc.want)
		}
	}
}

func TestImpersonationBlockError(t *testing.T) {
	if err := ImpersonationBlockError(context.Background(), &pkgauth.User{Username: "root", Groups: []string{"system:masters"}}); err != nil {
		t.Fatalf("legacy mode blocks nobody: %v", err)
	}
	setConstrained(t)
	installReviewServer(t, nil, nil)
	ctx := WithImpersonationRefusals(context.Background())

	err := ImpersonationBlockError(ctx, &pkgauth.User{Username: "root", Groups: []string{"system:masters"}})
	if code, status, ok := RadarRefusal(err); !ok || code != ErrorCodeIdentityUnsupported || status != http.StatusForbidden {
		t.Fatalf("system:masters: %v (%s %d)", err, code, status)
	}
	if r, ok := ImpersonationRefusalInContext(ctx, err.Error()); !ok || r.Code != ErrorCodeIdentityUnsupported {
		t.Fatal("the refusal is recorded for the request, so error writers can name it")
	}
	if err := ImpersonationBlockError(ctx, alice); err != nil {
		t.Fatalf("alice isn't blocked: %v", err)
	}

	e := impersonationProbeEntryFor(Current().Config())
	no := false
	e.mu.Lock()
	e.state = ImpersonationAvailability{Available: &no, CheckedAt: time.Now()}
	e.mu.Unlock()
	t.Cleanup(func() { impersonationProbes.Delete(reviewerKey(Current().Config())) })
	err = ImpersonationBlockError(ctx, alice)
	if code, status, ok := RadarRefusal(err); !ok || code != ErrorCodeImpersonationUnavailable || status != http.StatusServiceUnavailable {
		t.Fatalf("unavailable: %v (%s %d)", err, code, status)
	}
}
