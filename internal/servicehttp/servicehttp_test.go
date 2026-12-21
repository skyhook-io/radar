package servicehttp

import (
	"encoding/json"
	"fmt"
	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	"slices"

	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A curld Service must not be able to bounce the curl to a redirect target —
// don't chase a Service-controlled 3xx. curlDialClient must not follow redirects.
func TestCurlDialClientDoesNotFollowRedirects(t *testing.T) {
	var downstreamHits int32
	downstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&downstreamHits, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer downstream.Close()

	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, downstream.URL+"/elsewhere", http.StatusFound)
	}))
	defer proxy.Close()

	resp, err := curlDialClient().Get(proxy.URL + "/x")
	if err != nil {
		t.Fatalf("unexpected request error: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusFound {
		t.Errorf("expected the 302 to be returned (not followed), got %d", resp.StatusCode)
	}
	if hits := atomic.LoadInt32(&downstreamHits); hits != 0 {
		t.Errorf("redirect was followed — downstream host hit %d time(s)", hits)
	}
}

func TestCurlNameValidation(t *testing.T) {
	valid := []string{"kube-system", "kube-dns", "my-svc", "a", "svc.with.dots", "argocd-server"}
	for _, s := range valid {
		if !curlNameRe.MatchString(s) {
			t.Errorf("expected %q to be a valid name", s)
		}
	}
	invalid := []string{"", "x/../../etc", "a:b", "UPPER", "-leading", "trailing-", "has space", "name/sub", "a%2f"}
	for _, s := range invalid {
		if curlNameRe.MatchString(s) {
			t.Errorf("expected %q to be rejected as a name", s)
		}
	}
}

func TestCurlPortValidation(t *testing.T) {
	valid := []string{"80", "9153", "443", "1", "65535"}
	for _, s := range valid {
		if !curlPortRe.MatchString(s) {
			t.Errorf("expected %q to be a valid port", s)
		}
	}
	// Direct dial needs a numeric host:port — named ports and anything that could
	// alter the dial target must be rejected.
	invalid := []string{"", "http", "web-ui", "80:proxy", "a/b", "8080a", "12.34", "123456"}
	for _, s := range invalid {
		if curlPortRe.MatchString(s) {
			t.Errorf("expected %q to be rejected as a port", s)
		}
	}
}

func TestServiceResponsePreservesFailureAndTruncation(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		body      string
		truncated bool
	}{
		{"application error", http.StatusServiceUnavailable, "queue unavailable", false},
		{"large body", http.StatusOK, strings.Repeat("x", curlMaxBodyBytes+1), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" || r.Header.Get("Impersonate-User") != "" {
					t.Error("Kubernetes identity reached application")
				}
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			result, err := requestService(t.Context(), srv.URL, "")
			if err != nil {
				t.Fatal(err)
			}
			if result.Status != tc.status || result.Truncated != tc.truncated || result.BodyBytes > curlMaxBodyBytes {
				t.Fatalf("result=%+v", result)
			}
			if !tc.truncated && result.Body != tc.body {
				t.Fatalf("lost failure body: %q", result.Body)
			}
		})
	}
}

func TestServiceResponseCancellationAfterHeaders(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, "partial")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	result, err := requestService(ctx, srv.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != 200 || result.Body != "partial" || result.Error == "" {
		t.Fatalf("partial response passed as complete: %+v", result)
	}
}

func TestServiceAuthorizationUsesCallerAndTarget(t *testing.T) {
	for _, allowed := range []bool{false, true} {
		t.Run(fmt.Sprint(allowed), func(t *testing.T) {
			seen := false
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				seen = true
				var review authv1.SubjectAccessReview
				if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
					t.Error(err)
				}
				a := review.Spec.ResourceAttributes
				if review.Spec.User != "alice" || !slices.Contains(review.Spec.Groups, "team-a") || a == nil || a.Namespace != "team-a" || a.Name != "app" || a.Verb != "get" || a.Resource != "services" || a.Subresource != "proxy" {
					t.Errorf("wrong authorization: %+v", review.Spec)
				}
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(authv1.SubjectAccessReview{TypeMeta: metav1.TypeMeta{Kind: "SubjectAccessReview", APIVersion: "authorization.k8s.io/v1"}, Status: authv1.SubjectAccessReviewStatus{Allowed: allowed}})
			}))
			defer api.Close()
			client, err := kubernetes.NewForConfig(&rest.Config{Host: api.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
			if err != nil {
				t.Fatal(err)
			}
			prev := k8s.SetTestClient(client)
			defer k8s.SetTestClient(prev)
			ctx := auth.ContextWithUser(t.Context(), &auth.User{Username: "alice", Groups: []string{"team-a"}})
			got, refusal, err := authorizeCurl(ctx, k8s.Current(), "team-a", "app", true)
			if err != nil || got != allowed || refusal != "" || !seen {
				t.Fatalf("allowed=%v err=%v seen=%v", got, err, seen)
			}
		})
	}
}

func TestServiceAuthorizationNoAuthListener(t *testing.T) {
	for _, allowed := range []bool{false, true} {
		t.Run(fmt.Sprint(allowed), func(t *testing.T) {
			seen := false
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				seen = true
				var review authv1.SelfSubjectAccessReview
				if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
					t.Error(err)
				}
				a := review.Spec.ResourceAttributes
				if a == nil || a.Namespace != "team-a" || a.Name != "app" || a.Resource != "services" || a.Subresource != "proxy" || a.Verb != "get" {
					t.Errorf("wrong self review: %+v", a)
				}
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(authv1.SelfSubjectAccessReview{TypeMeta: metav1.TypeMeta{Kind: "SelfSubjectAccessReview", APIVersion: "authorization.k8s.io/v1"}, Status: authv1.SubjectAccessReviewStatus{Allowed: allowed}})
			}))
			defer api.Close()
			client, err := kubernetes.NewForConfig(&rest.Config{Host: api.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
			if err != nil {
				t.Fatal(err)
			}
			prev := k8s.SetTestClient(client)
			defer k8s.SetTestClient(prev)
			got, _, err := authorizeCurl(t.Context(), k8s.Current(), "team-a", "app", true)
			if err != nil || got != allowed || !seen {
				t.Fatalf("serviceaccount check: %v %v %v", got, err, seen)
			}
		})
	}
}

func TestServiceFlowAuthorizationTargetAndResponse(t *testing.T) {
	priorMode := k8s.ForceInCluster
	k8s.ForceInCluster = true
	defer func() { k8s.ForceInCluster = priorMode }()
	for _, tc := range []struct {
		name        string
		allowed     bool
		serviceType corev1.ServiceType
		selector    map[string]string
		wantStatus  int
		protocols   []corev1.Protocol
	}{
		{"selector", true, corev1.ServiceTypeClusterIP, map[string]string{"app": "fixture"}, 0, nil},
		{"denied", false, corev1.ServiceTypeClusterIP, map[string]string{"app": "fixture"}, 403, nil},
		{"alias", true, corev1.ServiceTypeExternalName, nil, 400, nil},
		{"manual endpoints", true, corev1.ServiceTypeClusterIP, nil, 400, nil},
		{"headless", true, corev1.ServiceTypeClusterIP, map[string]string{"app": "fixture"}, 400, nil},
		{"udp only", true, corev1.ServiceTypeClusterIP, map[string]string{"app": "fixture"}, 400, []corev1.Protocol{corev1.ProtocolUDP}},
		{"sctp only", true, corev1.ServiceTypeClusterIP, map[string]string{"app": "fixture"}, 400, []corev1.Protocol{corev1.ProtocolSCTP}},
		{"udp then tcp", true, corev1.ServiceTypeClusterIP, map[string]string{"app": "fixture"}, 0, []corev1.Protocol{corev1.ProtocolUDP, corev1.ProtocolTCP}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(authv1.SubjectAccessReview{TypeMeta: metav1.TypeMeta{Kind: "SubjectAccessReview", APIVersion: "authorization.k8s.io/v1"}, Status: authv1.SubjectAccessReviewStatus{Allowed: tc.allowed}})
			}))
			defer api.Close()
			client, err := kubernetes.NewForConfig(&rest.Config{Host: api.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
			if err != nil {
				t.Fatal(err)
			}
			prev := k8s.SetTestClient(client)
			defer k8s.SetTestClient(prev)
			clusterIP := "10.0.0.8"
			if tc.name == "headless" {
				clusterIP = "None"
			}
			ports := []corev1.ServicePort{{Port: 8080}}
			if tc.protocols != nil {
				ports = nil
				for _, protocol := range tc.protocols {
					ports = append(ports, corev1.ServicePort{Port: 8080, Protocol: protocol})
				}
			}
			cacheClient := fake.NewClientset(&corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: "team-a"}, Spec: corev1.ServiceSpec{Type: tc.serviceType, Selector: tc.selector, ClusterIP: clusterIP, ExternalName: "api.team-b.svc.cluster.local", Ports: ports}})
			if err := k8s.InitTestResourceCache(cacheClient); err != nil {
				t.Fatal(err)
			}
			defer k8s.ResetResourceCache()
			app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" || r.Header.Get("Impersonate-User") != "" {
					t.Error("credentials reached app")
				}
				w.WriteHeader(503)
				fmt.Fprint(w, "application says unavailable")
			}))
			defer app.Close()
			calls := 0
			got, err := do(auth.ContextWithUser(t.Context(), &auth.User{Username: "alice"}), Request{Namespace: "team-a", Name: "app", Port: "8080", Path: "/health?full=true"}, func(ctx context.Context, target, host string) (Response, error) {
				calls++
				if target != "http://10.0.0.8:8080/health?full=true" || host != "app.team-a.svc.cluster.local" {
					t.Errorf("wrong target %s", target)
				}
				return requestService(ctx, app.URL+"/health?full=true", "")
			}, true)
			if tc.wantStatus != 0 {
				failure, ok := err.(*Error)
				if !ok || failure.Status != tc.wantStatus || calls != 0 {
					t.Fatalf("refusal: %v calls=%d", err, calls)
				}
			} else if err != nil || got.Status != 503 || got.Body != "application says unavailable" || calls != 1 {
				t.Fatalf("response=%+v err=%v calls=%d", got, err, calls)
			}

			if tc.allowed && tc.protocols == nil {
				uiCalls := 0
				_, uiErr := do(auth.ContextWithUser(t.Context(), &auth.User{Username: "alice"}), Request{Namespace: "team-a", Name: "app", Port: "8080", Path: "/health"}, func(_ context.Context, target, host string) (Response, error) {
					uiCalls++
					if target != "http://app.team-a.svc.cluster.local:8080/health" || host != "app.team-a.svc.cluster.local" {
						t.Errorf("UI target: %s host=%s", target, host)
					}
					return Response{Status: 200}, nil
				}, false)
				if uiErr != nil || uiCalls != 1 {
					t.Fatalf("UI Service reachability changed: %v calls=%d", uiErr, uiCalls)
				}
			}
		})
	}
}

func TestNoAuthUIRetainsOperatorAccess(t *testing.T) {
	prev := k8s.SetTestClient(nil)
	defer k8s.SetTestClient(prev)
	allowed, _, err := authorizeCurl(t.Context(), k8s.Current(), "team-a", "app", false)
	if err != nil || !allowed {
		t.Fatalf("no-auth UI unexpectedly needs SA proxy grant: %v %v", allowed, err)
	}
	allowed, _, err = authorizeCurl(t.Context(), k8s.Current(), "team-a", "app", true)
	if err == nil || allowed {
		t.Fatal("MCP must require explicit SA permission")
	}
}

func TestServiceRequestPinsIPAndPreservesHostAndTLSName(t *testing.T) {
	const host = "app.team-a.svc.cluster.local"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Host, host+":") || r.TLS.ServerName != host {
			t.Errorf("lost host/SNI: %s %s", r.Host, r.TLS.ServerName)
		}
		fmt.Fprint(w, "pinned")
	}))
	defer srv.Close()
	result, err := requestService(t.Context(), srv.URL, host)
	if err != nil || result.Body != "pinned" {
		t.Fatalf("IP dial failed: %+v %v", result, err)
	}
}

func TestServiceAuthorizationNamesConstrainedRefusals(t *testing.T) {
	pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationConstrained})
	t.Cleanup(func() { pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationLegacy}) })
	priorMode := k8s.ForceInCluster
	k8s.ForceInCluster = true
	defer func() { k8s.ForceInCluster = priorMode }()

	// use plays an API server where the user may reach the Service, Radar's
	// ceiling allows it when ceiling is true, and the startup check answers
	// probeStatus.
	use := func(t *testing.T, ceiling bool, probeStatus int) {
		t.Helper()
		api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case strings.HasSuffix(r.URL.Path, "/selfsubjectreviews"):
				w.WriteHeader(probeStatus)
				_, _ = w.Write([]byte(`{"apiVersion":"authentication.k8s.io/v1","kind":"SelfSubjectReview"}`))
			case strings.HasSuffix(r.URL.Path, "/selfsubjectaccessreviews"):
				json.NewEncoder(w).Encode(authv1.SelfSubjectAccessReview{TypeMeta: metav1.TypeMeta{Kind: "SelfSubjectAccessReview", APIVersion: "authorization.k8s.io/v1"}, Status: authv1.SubjectAccessReviewStatus{Allowed: ceiling}})
			default:
				json.NewEncoder(w).Encode(authv1.SubjectAccessReview{TypeMeta: metav1.TypeMeta{Kind: "SubjectAccessReview", APIVersion: "authorization.k8s.io/v1"}, Status: authv1.SubjectAccessReviewStatus{Allowed: true}})
			}
		}))
		t.Cleanup(api.Close)
		cfg := &rest.Config{Host: api.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
		client, err := kubernetes.NewForConfig(cfg)
		if err != nil {
			t.Fatal(err)
		}
		prevClient := k8s.SetTestClient(client)
		prevConfig := k8s.SetTestConfig(cfg)
		t.Cleanup(func() { k8s.SetTestClient(prevClient); k8s.SetTestConfig(prevConfig) })
	}
	alice := auth.ContextWithUser(t.Context(), &auth.User{Username: "alice", Groups: []string{"team-a"}})
	refusal := func(ctx context.Context) *Error {
		t.Helper()
		_, err := do(ctx, Request{Namespace: "team-a", Name: "app", Port: "8080"}, func(context.Context, string, string) (Response, error) {
			t.Fatal("a refused request was sent")
			return Response{}, nil
		}, true)
		failure, _ := err.(*Error)
		if failure == nil {
			t.Fatalf("err = %v", err)
		}
		return failure
	}

	t.Run("the ceiling", func(t *testing.T) {
		use(t, false, http.StatusCreated)
		if got := refusal(alice); got.Status != http.StatusForbidden || got.Code != k8s.ErrorCodeRadarCeiling || !strings.HasPrefix(got.Message, k8s.RadarCeilingMessage) {
			t.Fatalf("got %+v", got)
		}
		allowed, code, err := authorizeCurl(alice, k8s.Current(), "team-a", "app", true)
		if allowed || code != k8s.ErrorCodeRadarCeiling || err != nil {
			t.Fatalf("authorize = %v %q %v", allowed, code, err)
		}
	})
	t.Run("both allow", func(t *testing.T) {
		use(t, true, http.StatusCreated)
		if allowed, code, err := authorizeCurl(alice, k8s.Current(), "team-a", "app", true); !allowed || code != "" || err != nil {
			t.Fatalf("authorize = %v %q %v", allowed, code, err)
		}
	})
	t.Run("an unsupported identity", func(t *testing.T) {
		use(t, true, http.StatusCreated)
		masters := auth.ContextWithUser(t.Context(), &auth.User{Username: "root", Groups: []string{"system:masters"}})
		if got := refusal(masters); got.Status != http.StatusForbidden || got.Code != k8s.ErrorCodeIdentityUnsupported || got.Message != k8s.MastersRefusalMessage {
			t.Fatalf("got %+v", got)
		}
	})
	t.Run("a failed startup check", func(t *testing.T) {
		use(t, true, http.StatusForbidden)
		deadline := time.Now().Add(5 * time.Second)
		for {
			if a := k8s.ImpersonationAvailabilityFor(k8s.Current()).Available; a != nil && !*a {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("startup check never answered")
			}
			time.Sleep(10 * time.Millisecond)
		}
		if got := refusal(alice); got.Status != http.StatusServiceUnavailable || got.Code != k8s.ErrorCodeImpersonationUnavailable || got.Message != k8s.ImpersonationUnavailableMessage {
			t.Fatalf("got %+v", got)
		}
	})
}

// A blocked person reaches no Service in Radar's own namespace: refused
// before any permission check or dial. An allowed owner, and Radar without
// sign-in, reach it as before.
func TestServiceInRadarsNamespaceIsRefusedForUsers(t *testing.T) {
	priorMode := k8s.ForceInCluster
	k8s.ForceInCluster = true
	defer func() { k8s.ForceInCluster = priorMode }()
	reviews := 0
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reviews++
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(authv1.SubjectAccessReview{TypeMeta: metav1.TypeMeta{Kind: "SubjectAccessReview", APIVersion: "authorization.k8s.io/v1"}, Status: authv1.SubjectAccessReviewStatus{Allowed: true}})
	}))
	defer api.Close()
	client, err := kubernetes.NewForConfig(&rest.Config{Host: api.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
	if err != nil {
		t.Fatal(err)
	}
	prev := k8s.SetTestClient(client)
	defer k8s.SetTestClient(prev)
	defer k8s.SetTestBlockedNamespaces(api.URL, "radar", k8s.BlockedNamespacesConfig{Enabled: true, ExemptGroups: []string{"radar:owner"}})()
	service := func(ns string) *corev1.Service {
		return &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: ns}, Spec: corev1.ServiceSpec{Selector: map[string]string{"app": "fixture"}, ClusterIP: "10.0.0.8", Ports: []corev1.ServicePort{{Port: 8080}}}}
	}
	if err := k8s.InitTestResourceCache(fake.NewClientset(service("radar"), service("team-a"))); err != nil {
		t.Fatal(err)
	}
	defer k8s.ResetResourceCache()

	alice := auth.ContextWithUser(t.Context(), &auth.User{Username: "alice", Groups: []string{"radar:member"}})
	olivia := auth.ContextWithUser(t.Context(), &auth.User{Username: "olivia", Groups: []string{"radar:owner"}})
	for _, tc := range []struct {
		name        string
		ctx         context.Context
		namespace   string
		service     string
		mcp         bool
		wantRefused bool
	}{
		{"user, UI", alice, "radar", "app", false, true},
		{"user, MCP", alice, "radar", "app", true, true},
		{"user, another namespace", alice, "team-a", "app", false, false},
		{"no sign-in", t.Context(), "radar", "app", false, false},
		{"allowed owner", olivia, "radar", "app", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reviews = 0
			dials := 0
			_, err := do(tc.ctx, Request{Namespace: tc.namespace, Name: tc.service, Port: "8080"}, func(context.Context, string, string) (Response, error) {
				dials++
				return Response{Status: 200}, nil
			}, tc.mcp)
			if !tc.wantRefused {
				if err != nil || dials != 1 {
					t.Fatalf("err = %v, dials = %d; want the Service reached", err, dials)
				}
				return
			}
			failure, ok := err.(*Error)
			if !ok || failure.Status != http.StatusForbidden || !k8s.IsBlockedRefusal(failure.Message) || dials != 0 || (tc.service == "app" && reviews != 0) {
				t.Fatalf("err = %v, dials = %d, reviews = %d; want Radar's own refusal before any check or dial", err, dials, reviews)
			}
		})
	}
}
