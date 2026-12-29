package prometheus

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	ktesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/portforward"
	"github.com/skyhook-io/radar/pkg/prom"
)

type capturedProxyRequest struct {
	method        string
	path          string
	rawQuery      string
	contentType   string
	authorization string
	tenant        string
	impersonate   string
	form          url.Values
}

func proxyPromResponse(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"status":"success","data":{"resultType":"vector","result":[{"metric":{},"value":[1,"1"]}]}}`)
}

func TestServiceProxyTransportUsesPostForPromQLAndKeepsOtherGETVerbs(t *testing.T) {
	var mu sync.Mutex
	var requests []capturedProxyRequest
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Errorf("ParseForm: %v", err)
		}
		mu.Lock()
		requests = append(requests, capturedProxyRequest{
			method:        r.Method,
			path:          r.URL.Path,
			rawQuery:      r.URL.RawQuery,
			contentType:   r.Header.Get("Content-Type"),
			authorization: r.Header.Get("Authorization"),
			tenant:        r.Header.Get("X-Scope-OrgID"),
			impersonate:   r.Header.Get("Impersonate-User"),
			form:          r.PostForm.Clone(),
		})
		mu.Unlock()
		proxyPromResponse(w)
	}))
	defer api.Close()

	proxy, err := newServiceProxyClient(&rest.Config{Host: api.URL, BearerToken: "kube-token"}, serviceProxyTarget{
		namespace: "monitoring", name: "prometheus", port: 9090,
	})
	if err != nil {
		t.Fatal(err)
	}
	transport := proxy.transport(map[string]string{
		"X-Scope-OrgID":    "team-a",
		"Authorization":    "Bearer prometheus-token",
		"Impersonate-User": "someone-else",
	}, 2*time.Second, 0)

	if ok, reason := prom.NewClient(transport).Probe(context.Background()); !ok {
		t.Fatalf("Probe through service proxy failed: %s", reason)
	}
	if _, err := transport.Do(context.Background(), http.MethodGet, "/api/v1/query_range", url.Values{
		"query": {"up"}, "start": {"1"}, "end": {"2"}, "step": {"60"},
	}); err != nil {
		t.Fatalf("query_range through service proxy: %v", err)
	}
	if _, err := transport.Do(context.Background(), http.MethodGet, "/api/v1/rules", url.Values{"type": {"alert"}}); err != nil {
		t.Fatalf("rules through service proxy: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(requests) != 3 {
		t.Fatalf("captured %d requests, want 3", len(requests))
	}
	for i, request := range requests[:2] {
		if request.method != http.MethodPost {
			t.Errorf("request %d method = %s, want POST", i, request.method)
		}
		if request.rawQuery != "" {
			t.Errorf("request %d raw query = %q, want form body", i, request.rawQuery)
		}
		if request.contentType != "application/x-www-form-urlencoded" {
			t.Errorf("request %d content type = %q", i, request.contentType)
		}
	}
	if got := requests[0]; got.path != "/api/v1/namespaces/monitoring/services/http:prometheus:9090/proxy/api/v1/query" || got.form.Get("query") != "up" {
		t.Errorf("probe request = %+v, want service proxy query form", got)
	}
	if got := requests[1]; got.path != "/api/v1/namespaces/monitoring/services/http:prometheus:9090/proxy/api/v1/query_range" ||
		got.form.Get("query") != "up" || got.form.Get("start") != "1" || got.form.Get("end") != "2" || got.form.Get("step") != "60" {
		t.Errorf("range request = %+v, want service proxy query_range form", got)
	}
	if got := requests[2]; got.method != http.MethodGet || got.rawQuery != "type=alert" ||
		got.path != "/api/v1/namespaces/monitoring/services/http:prometheus:9090/proxy/api/v1/rules" {
		t.Errorf("rules request = %+v, want original GET with query parameters", got)
	}
	for i, request := range requests {
		if request.authorization != "Bearer kube-token" {
			t.Errorf("request %d authorization = %q, want Kubernetes transport credentials", i, request.authorization)
		}
		if request.impersonate != "" {
			t.Errorf("request %d forwarded Impersonate-User=%q", i, request.impersonate)
		}
		if request.tenant != "team-a" {
			t.Errorf("request %d tenant header = %q, want team-a", i, request.tenant)
		}
	}
}

func TestServiceProxyForbiddenGETNamesMissingPermission(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"kind":"Status","status":"Failure","code":403}`)
	}))
	defer api.Close()

	proxy, err := newServiceProxyClient(&rest.Config{Host: api.URL, BearerToken: "kube-token"}, serviceProxyTarget{
		namespace: "monitoring", name: "prometheus", port: 9090,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = proxy.transport(nil, 2*time.Second, 0).Do(context.Background(), http.MethodGet, "/api/v1/rules", nil)
	if !errors.Is(err, ErrServiceProxyForbidden) {
		t.Fatalf("GET rules error = %v, want ErrServiceProxyForbidden", err)
	}
	if !strings.Contains(err.Error(), "get on services/proxy") {
		t.Fatalf("GET rules error = %q, want missing get permission named", err)
	}
	if isNoResponseError(err) {
		t.Fatal("a refused GET is an answer and must not trigger rediscovery")
	}
}

func TestServiceProxyBackendForbiddenGETIsNotAPermissionError(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "rules are blocked by policy", http.StatusForbidden)
	}))
	defer api.Close()

	proxy, err := newServiceProxyClient(&rest.Config{Host: api.URL, BearerToken: "kube-token"}, serviceProxyTarget{
		namespace: "monitoring", name: "prometheus", port: 9090,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = proxy.transport(nil, 2*time.Second, 0).Do(context.Background(), http.MethodGet, "/api/v1/rules", nil)
	if errors.Is(err, ErrServiceProxyForbidden) {
		t.Fatalf("GET rules error = %v, want no services/proxy advice for a backend refusal", err)
	}
	var httpErr *prom.HTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusForbidden || !strings.Contains(err.Error(), "rules are blocked by policy") {
		t.Fatalf("GET rules error = %v, want the backend's own 403", err)
	}
	if isNoResponseError(err) {
		t.Fatal("a refused GET is an answer and must not trigger rediscovery")
	}
}

func TestServiceProxyRefusesRedirectOutsideProxyPath(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		http.Redirect(w, r, "/api/v1/namespaces/default/services", http.StatusTemporaryRedirect)
	}))
	defer api.Close()

	proxy, err := newServiceProxyClient(&rest.Config{Host: api.URL, BearerToken: "kube-token"}, serviceProxyTarget{
		namespace: "monitoring", name: "prometheus", port: 9090,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = proxy.transport(nil, 2*time.Second, 0).Do(context.Background(), http.MethodGet, "/api/v1/query", url.Values{"query": {"up"}})
	if err == nil || !strings.Contains(err.Error(), "redirect outside Kubernetes service proxy path refused") {
		t.Fatalf("redirect error = %v, want service-proxy path refusal", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(paths) != 1 {
		t.Fatalf("API server received requests at %v, want only the original proxy path", paths)
	}
}

func TestServiceProxyProbeBudgetFallsBack(t *testing.T) {
	previous := serviceProxyProbeBudget
	serviceProxyProbeBudget = 20 * time.Millisecond
	t.Cleanup(func() { serviceProxyProbeBudget = previous })

	unblock := make(chan struct{})
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-unblock:
		}
	}))
	defer api.Close()
	defer close(unblock)

	client := &Client{
		k8sConfig:    &rest.Config{Host: api.URL, BearerToken: "kube-token"},
		httpClient:   &http.Client{Timeout: 2 * time.Second},
		discoveryGen: 5,
	}
	endpoint, _, err := client.tryServiceProxy(context.Background(), []prom.Candidate{{
		Namespace: "monitoring", Name: "prometheus", Port: 9090,
	}}, 5)
	if err != nil {
		t.Fatalf("tryServiceProxy after only its own budget expired: %v", err)
	}
	if endpoint != nil {
		t.Fatalf("tryServiceProxy returned endpoint %+v after its own budget expired", endpoint)
	}
}

func TestServiceProxyConnectionBecomesTheActiveTransport(t *testing.T) {
	var mu sync.Mutex
	var path string
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		path = r.URL.Path
		mu.Unlock()
		proxyPromResponse(w)
	}))
	defer api.Close()

	client := &Client{
		k8sConfig:    &rest.Config{Host: api.URL, BearerToken: "kube-token"},
		httpClient:   &http.Client{Timeout: 2 * time.Second},
		discoveryGen: 7,
	}
	candidates := []prom.Candidate{{
		Namespace: "monitoring", Name: "prometheus", Port: 9090, BasePath: "/select/0/prometheus",
	}}
	endpoint, _, err := client.connectViaServiceProxy(context.Background(), candidates, 7)
	if err != nil {
		t.Fatal(err)
	}
	if endpoint == nil {
		t.Fatal("service proxy connection was not established")
	}
	client.mu.RLock()
	connected := client.serviceProxy != nil && client.baseURL == endpoint.addr && client.basePath == endpoint.basePath
	transport := client.newTransportLocked(client.baseURL, client.basePath, client.httpClient, 0)
	client.mu.RUnlock()
	if !connected {
		t.Fatal("connected client does not use the service proxy target")
	}
	if ok, reason := prom.NewClient(transport).Probe(context.Background()); !ok {
		t.Fatalf("connected service proxy transport failed: %s", reason)
	}
	mu.Lock()
	gotPath := path
	mu.Unlock()
	wantPath := "/api/v1/namespaces/monitoring/services/http:prometheus:9090/proxy/select/0/prometheus/api/v1/query"
	if gotPath != wantPath {
		t.Fatalf("query path = %q, want %q", gotPath, wantPath)
	}
}

func TestServiceProxyConnectionSkipsForbiddenCandidate(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"kind":"Status","status":"Failure","code":403}`)
	}))
	defer api.Close()

	client := &Client{
		k8sConfig:    &rest.Config{Host: api.URL, BearerToken: "kube-token"},
		httpClient:   &http.Client{Timeout: 2 * time.Second},
		discoveryGen: 3,
	}
	endpoint, _, err := client.connectViaServiceProxy(context.Background(), []prom.Candidate{{
		Namespace: "monitoring", Name: "prometheus", Port: 9090,
	}}, 3)
	if err != nil {
		t.Fatal(err)
	}
	if endpoint != nil {
		t.Fatalf("forbidden service proxy returned endpoint %+v", endpoint)
	}
	client.mu.RLock()
	defer client.mu.RUnlock()
	if client.serviceProxy != nil || client.baseURL != "" {
		t.Fatalf("forbidden service proxy changed connection state: proxy=%v baseURL=%q", client.serviceProxy, client.baseURL)
	}
}

func TestDiscoverTriesServiceProxyAfterPortForward(t *testing.T) {
	for _, tc := range []struct {
		name         string
		forwardsOff  bool
		refusal      string
		wantForward  bool
		wantInErr    string
		wantNotInErr string
	}{
		{name: "denied forward, proxy answers", wantForward: true},
		{name: "forwards turned off, proxy answers", forwardsOff: true},
		{name: "both denied names both grants", refusal: `{"kind":"Status","code":403}`, wantForward: true, wantInErr: "needs list pods or create services/proxy"},
		{name: "backend's own 403 is not a missing grant", refusal: `denied by auth proxy`, wantForward: true, wantInErr: "needs list pods", wantNotInErr: "services/proxy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			portforward.SetAutoDisabled(tc.forwardsOff)
			t.Cleanup(func() { portforward.SetAutoDisabled(false) })

			var forwardTried atomic.Bool
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if forwardTried.Load() != tc.wantForward {
					t.Errorf("proxy request with forward tried = %t, want %t", forwardTried.Load(), tc.wantForward)
				}
				if tc.refusal != "" {
					w.WriteHeader(http.StatusForbidden)
					_, _ = io.WriteString(w, tc.refusal)
					return
				}
				proxyPromResponse(w)
			}))
			defer api.Close()

			cs := fake.NewSimpleClientset(&corev1.Service{
				ObjectMeta: metav1.ObjectMeta{Namespace: "monitoring", Name: "prometheus-server"},
				Spec:       corev1.ServiceSpec{Selector: map[string]string{"app": "prometheus"}, Ports: []corev1.ServicePort{{Name: "http", Port: 9090}}},
			})
			cs.PrependReactor("list", "pods", func(ktesting.Action) (bool, runtime.Object, error) {
				forwardTried.Store(true)
				return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "", errors.New(`cannot list resource "pods"`))
			})
			c := &Client{
				forwards:    portforward.NewManager(cs, &rest.Config{}, "test"),
				k8sClient:   cs,
				k8sConfig:   &rest.Config{Host: api.URL},
				contextName: "test",
				httpClient:  &http.Client{Timeout: 2 * time.Second, Transport: &countingTransport{}},
			}
			_, err := c.discover(context.Background(), 0)
			if tc.wantInErr == "" {
				if err != nil {
					t.Fatal(err)
				}
				if got := c.GetStatus().Address; got != "monitoring/prometheus-server:9090 through the Kubernetes API" {
					t.Errorf("status address = %q", got)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantInErr) {
				t.Fatalf("error = %v, want %q", err, tc.wantInErr)
			}
			if tc.wantNotInErr != "" && strings.Contains(err.Error(), tc.wantNotInErr) {
				t.Fatalf("error = %v, must not mention %q", err, tc.wantNotInErr)
			}
		})
	}
}

func TestSwitchingToServiceProxyKeepsWorkloadScope(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { proxyPromResponse(w) }))
	defer api.Close()

	candidate := prom.Candidate{Namespace: "monitoring", Name: "prometheus", Port: 9090}
	client := &Client{k8sConfig: &rest.Config{Host: api.URL}, httpClient: &http.Client{Timeout: 2 * time.Second}}
	client.markConnected("http://prometheus.monitoring.svc.cluster.local:9090", "", candidate.Key(), 0)
	if err := client.SetWorkloadMetricsScope(prom.WorkloadMetricsScope{SingleCluster: true}, ""); err != nil {
		t.Fatal(err)
	}
	epoch := client.BackendEpoch()
	if endpoint, _, err := client.connectViaServiceProxy(context.Background(), []prom.Candidate{candidate}, 0); err != nil || endpoint == nil {
		t.Fatalf("endpoint = %v, err = %v", endpoint, err)
	}
	if client.workloadScope == nil || client.BackendEpoch() != epoch {
		t.Fatalf("scope = %v, epoch %d -> %d; the same Prometheus over another route must keep both", client.workloadScope, epoch, client.BackendEpoch())
	}
}
