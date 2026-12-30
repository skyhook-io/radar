package opencost

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/portforward"
	"github.com/skyhook-io/radar/internal/portforward/forwardtest"
	prometheuspkg "github.com/skyhook-io/radar/internal/prometheus"
	"github.com/skyhook-io/radar/pkg/k8score"
	pkgopencost "github.com/skyhook-io/radar/pkg/opencost"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
	fakeclientset "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	ktesting "k8s.io/client-go/testing"
)

func TestResolveEnvironmentConfig(t *testing.T) {
	values := map[string]string{
		"RADAR_COST_SOURCE":         "kubecost",
		"RADAR_KUBECOST_URL":        "https://cost.example.com/model/",
		"RADAR_KUBECOST_API_KEY":    "secret",
		"RADAR_KUBECOST_CLUSTER_ID": "prod-a",
	}
	config, managed, err := resolveEnvironmentConfig(ManagerConfig{Source: SourceAuto}, func(key string) string { return values[key] })
	if err != nil {
		t.Fatal(err)
	}
	if !managed || config.Source != SourceKubecost || config.URL != "https://cost.example.com/model/" || config.APIKey != "secret" || config.ClusterID != "prod-a" {
		t.Fatalf("unexpected environment config: managed=%v config=%#v", managed, config)
	}
	if config.APIKeyContext != "" {
		t.Fatalf("explicit URL API key context = %q, want reusable credential", config.APIKeyContext)
	}
}

func TestResolveEnvironmentConfigRejectsAPIKeyWithoutURL(t *testing.T) {
	previousContext := k8s.SetTestContextName("cluster-a")
	t.Cleanup(func() { k8s.SetTestContextName(previousContext) })
	config, managed, err := resolveEnvironmentConfig(ManagerConfig{Source: SourceAuto}, func(key string) string {
		if key == "RADAR_KUBECOST_API_KEY" {
			return "secret-api-key"
		}
		return ""
	})
	if !errors.Is(err, ErrKubecostAPIKeyRequiresURL) {
		t.Fatalf("error = %v, want ErrKubecostAPIKeyRequiresURL", err)
	}
	if strings.Contains(err.Error(), "secret-api-key") {
		t.Fatalf("error %q echoed API key", err)
	}
	if !managed || config.APIKey != "" || config.APIKeyContext != "" {
		t.Fatalf("managed=%v API key=%q context=%q, want managed failure with cleared credentials", managed, config.APIKey, config.APIKeyContext)
	}

	// An explicit Prometheus source clears stored URL-less Kubecost keys cleanly.
	promCfg, promManaged, promErr := resolveEnvironmentConfig(ManagerConfig{
		Source: SourceKubecost,
		APIKey: "stored-secret",
	}, func(key string) string {
		if key == "RADAR_COST_SOURCE" {
			return "prometheus"
		}
		return ""
	})
	if promErr != nil || !promManaged || promCfg.Source != SourcePrometheus || promCfg.APIKey != "" || promCfg.URL != "" {
		t.Fatalf("prometheus env override = managed=%v cfg=%#v err=%v", promManaged, promCfg, promErr)
	}
}

func TestResolveEnvironmentConfigUnusedKeyRequiresExplicitMetricsPin(t *testing.T) {
	t.Setenv("RADAR_KUBECOST_API_KEY", "fixture")
	t.Setenv("RADAR_KUBECOST_URL", "")
	t.Setenv("RADAR_KUBECOST_CLUSTER_ID", "unused")
	base := ManagerConfig{Source: SourcePrometheus, URL: "https://old.example", APIKey: "old", ClusterIDContext: "old"}
	for _, source := range []string{"", "auto", "kubecost", "prometheus"} {
		t.Setenv("RADAR_COST_SOURCE", source)
		cfg, managed, err := ResolveEnvironmentConfig(base)
		if !managed || cfg.APIKey != "" {
			t.Fatal("expected a managed configuration with the unused key discarded")
		}
		if source != "prometheus" {
			if !errors.Is(err, ErrKubecostAPIKeyRequiresURL) {
				t.Fatalf("source %q should require an environment URL, got %v", source, err)
			}
			continue
		}
		if err != nil || cfg != (ManagerConfig{Source: SourcePrometheus}) {
			t.Fatalf("expected only the pinned metrics source, err=%v", err)
		}
		m := NewManager(nil, false, nil, nil)
		t.Cleanup(func() { _ = m.Close() })
		if err := m.ConfigureResolved(cfg, managed, nil); err != nil {
			t.Fatal(err)
		}
		if selected, err := m.Selected(t.Context()); err != nil || selected.Source != SourcePrometheus {
			t.Fatalf("selected %q, err=%v", selected.Source, err)
		}
	}
}

func TestResolveEnvironmentConfigDoesNotSendStoredKeyToEnvironmentURL(t *testing.T) {
	config, managed, err := resolveEnvironmentConfig(ManagerConfig{
		Source:        SourceAuto,
		APIKey:        "stored-secret",
		APIKeyContext: "cluster-a",
	}, func(key string) string {
		if key == "RADAR_KUBECOST_URL" {
			return "https://cost.example.com/model"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	if !managed || config.APIKey != "" || config.APIKeyContext != "" {
		t.Fatalf("managed=%v API key=%q context=%q, want environment URL without inherited credentials", managed, config.APIKey, config.APIKeyContext)
	}
}

func TestConfigureStartupFailsClosedOnInvalidEnvironment(t *testing.T) {
	m := &Manager{}
	err := m.configureStartup(ManagerConfig{Source: SourceAuto}, func(key string) string {
		if key == "RADAR_KUBECOST_URL" {
			return "not-a-url"
		}
		return ""
	})
	if err == nil || err.Error() == "" {
		t.Fatalf("configureStartup error = %v, want the environment failure reason", err)
	}
	if _, selectedErr := m.Selected(context.Background()); !errors.Is(selectedErr, ErrCostSourceEnvConfig) || !errors.Is(selectedErr, err) {
		t.Fatalf("Selected error = %v, want ErrCostSourceEnvConfig wrapping %v", selectedErr, err)
	}
}

func TestConfigureStartupRequiresDurableContextBindings(t *testing.T) {
	previousContext := k8s.SetTestContextName("cluster-a")
	t.Cleanup(func() { k8s.SetTestContextName(previousContext) })
	t.Run("cluster ID", func(t *testing.T) {
		m := &Manager{}
		if err := m.configureStartup(ManagerConfig{Source: SourceKubecost, URL: "https://cost.example.com/model", ClusterID: "prod-a"}, func(string) string { return "" }); err != nil {
			t.Fatal(err)
		}
		if _, err := m.Selected(context.Background()); !errors.Is(err, ErrKubecostContextMismatch) {
			t.Fatalf("selection error = %v, want ErrKubecostContextMismatch", err)
		}
	})
	t.Run("local API key requires explicit URL", func(t *testing.T) {
		m := &Manager{}
		err := m.configureStartup(ManagerConfig{Source: SourceKubecost, APIKey: "secret"}, func(string) string { return "" })
		if !errors.Is(err, ErrKubecostAPIKeyRequiresURL) {
			t.Fatalf("configureStartup error = %v, want ErrKubecostAPIKeyRequiresURL", err)
		}
		if _, selectedErr := m.Selected(context.Background()); !errors.Is(selectedErr, ErrKubecostAPIKeyRequiresURL) {
			t.Fatalf("selection error = %v, want ErrKubecostAPIKeyRequiresURL", selectedErr)
		}
	})
}

func TestProbeKubecostUsesModelPathAndAPIKey(t *testing.T) {
	var gotPath, gotAPIKey string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAPIKey = r.Header.Get("X-API-KEY")
		_, _ = w.Write([]byte(`{"code":200,"data":[{"prod-a":{"properties":{"cluster":"prod-a"}}}]}`))
	}))
	defer server.Close()

	connection, err := probeConfiguredKubecost(context.Background(), ManagerConfig{
		Source: SourceKubecost, URL: server.URL + "/model", APIKey: "secret", ClusterID: "prod-a",
	})
	if err != nil {
		t.Fatal(err)
	}
	if connection.Source != SourceKubecost || connection.Address != server.URL+"/model" || connection.DisplayAddress != server.URL+"/model" || connection.ClusterID != "prod-a" {
		t.Fatalf("unexpected connection: %#v", connection)
	}
	if gotPath != "/model/allocation" || gotAPIKey != "secret" {
		t.Fatalf("request path=%q apiKey=%q", gotPath, gotAPIKey)
	}
}

func TestProbeKubecostTriesModelPathAfterRootAuthenticationFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/allocation" {
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"code":200,"data":[{"prod-a":{"properties":{"cluster":"prod-a"}}}]}`))
	}))
	defer server.Close()

	connection, err := probeConfiguredKubecost(context.Background(), ManagerConfig{
		Source: SourceKubecost, URL: server.URL, ClusterID: "prod-a",
	})
	if err != nil {
		t.Fatal(err)
	}
	if connection.Address != server.URL+"/model" {
		t.Fatalf("address = %q, want /model fallback", connection.Address)
	}
}

func TestDiscoveredKubecostProbeDoesNotTryFrontendModelPath(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path == "/model/allocation" {
			_, _ = w.Write([]byte(`{"code":200,"data":[{"prod-a":{"properties":{"cluster":"prod-a"}}}]}`))
			return
		}
		http.Error(w, "authentication required", http.StatusUnauthorized)
	}))
	defer server.Close()

	_, _, err := probeDiscoveredKubecostURL(context.Background(), server.URL, "", "prod-a")
	if !errors.Is(err, ErrKubecostAuthentication) {
		t.Fatalf("error = %v, want ErrKubecostAuthentication", err)
	}
	if requests != 1 {
		t.Fatalf("requests = %d, want only the direct Aggregator API probe", requests)
	}
}

func TestKubecostHTTPTransportSeparatesProbeAndQueryTimeouts(t *testing.T) {
	probe := newKubecostHTTPTransport("https://cost.example.com", "/model", "secret", kubecostProbeHTTPTimeout)
	query := newKubecostHTTPTransport("https://cost.example.com", "/model", "secret", kubecostQueryHTTPTimeout)

	if probe.HTTPClient.Timeout != kubecostProbeHTTPTimeout {
		t.Fatalf("probe timeout = %s, want %s", probe.HTTPClient.Timeout, kubecostProbeHTTPTimeout)
	}
	if query.HTTPClient.Timeout != kubecostQueryHTTPTimeout {
		t.Fatalf("query timeout = %s, want %s", query.HTTPClient.Timeout, kubecostQueryHTTPTimeout)
	}
	if probe.MaxResponseBytes != kubecostMaxResponseBytes || query.MaxResponseBytes != kubecostMaxResponseBytes {
		t.Fatalf("response limits = %d, %d, want %d", probe.MaxResponseBytes, query.MaxResponseBytes, kubecostMaxResponseBytes)
	}
	if probe.Headers["X-API-KEY"] != "secret" || query.Headers["X-API-KEY"] != "secret" {
		t.Fatal("API key header missing from probe or query transport")
	}
}

func TestKubecostConnectBudgetFitsEveryProbePath(t *testing.T) {
	if minimum := portforward.EstablishTimeout + kubecostProbeHTTPTimeout; kubecostEndpointTimeout < minimum {
		t.Fatalf("endpoint budget %s cannot fit port-forward and probe budget %s", kubecostEndpointTimeout, minimum)
	}
	if minimum := 2 * kubecostEndpointTimeout; kubecostConnectTimeout < minimum {
		t.Fatalf("connect budget %s cannot fit two endpoint attempts of %s", kubecostConnectTimeout, kubecostEndpointTimeout)
	}
	if maximum := prometheusCostDetectionTimeout + kubecostConnectTimeout; maximum >= time.Minute {
		t.Fatalf("automatic selection budget %s leaves no room below the server timeout", maximum)
	}
}

func TestPrometheusDetectionDeadlineAttemptsKubecost(t *testing.T) {
	tests := []struct {
		name         string
		state        prometheusCostState
		detectionErr error
		want         bool
	}{
		{name: "Prometheus absent", state: prometheusCostAbsent, want: true},
		{name: "detection deadline", state: prometheusCostUnknown, detectionErr: context.DeadlineExceeded, want: true},
		{name: "upstream failure", state: prometheusCostUnknown, want: false},
		{name: "unreachable candidates", state: prometheusCostUnreachable, want: true},
		{name: "Prometheus available at deadline", state: prometheusCostAvailable, detectionErr: context.DeadlineExceeded, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldAttemptKubecost(tt.state, tt.detectionErr); got != tt.want {
				t.Fatalf("shouldAttemptKubecost() = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestProbeKubecostReturnsTypedAuthenticationFailureAfterAllPaths(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "denied", http.StatusUnauthorized)
	}))
	defer server.Close()

	_, err := probeConfiguredKubecost(context.Background(), ManagerConfig{
		Source: SourceKubecost, URL: server.URL, ClusterID: "prod-a",
	})
	if !errors.Is(err, ErrKubecostAuthentication) {
		t.Fatalf("error = %v, want ErrKubecostAuthentication", err)
	}
}

func TestProbeKubecostAuthenticationOutranksAlternatePathFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/allocation" {
			http.Error(w, "denied", http.StatusUnauthorized)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	_, err := probeConfiguredKubecost(context.Background(), ManagerConfig{
		Source: SourceKubecost, URL: server.URL, ClusterID: "prod-a",
	})
	if !errors.Is(err, ErrKubecostAuthentication) {
		t.Fatalf("error = %v, want ErrKubecostAuthentication", err)
	}
}

func TestProbeKubecostAuthenticationOutranksEmptyAlternatePath(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/allocation" {
			_, _ = w.Write([]byte(`{"code":200,"data":[{}]}`))
			return
		}
		http.Error(w, "denied", http.StatusUnauthorized)
	}))
	defer server.Close()

	_, err := probeConfiguredKubecost(context.Background(), ManagerConfig{
		Source: SourceKubecost, URL: server.URL, ClusterID: "prod-a",
	})
	if !errors.Is(err, ErrKubecostAuthentication) {
		t.Fatalf("error = %v, want ErrKubecostAuthentication", err)
	}
}

func TestProbeKubecostRejectsClusterWithoutAllocationData(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"code":200,"data":[{"__idle__":{"properties":{"cluster":"__idle__"}}}]}`))
	}))
	defer server.Close()

	_, err := probeConfiguredKubecost(context.Background(), ManagerConfig{
		Source: SourceKubecost, URL: server.URL + "/model", ClusterID: "missing-cluster",
	})
	if err == nil || !strings.Contains(err.Error(), "no allocation data") {
		t.Fatalf("error = %v, want no allocation data", err)
	}
}

func TestProbeKubecostPreservesUpstreamFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "aggregator warming up", http.StatusServiceUnavailable)
	}))
	defer server.Close()

	_, err := probeConfiguredKubecost(context.Background(), ManagerConfig{
		Source: SourceKubecost, URL: server.URL + "/model", ClusterID: "prod-a",
	})
	if err == nil || !strings.Contains(err.Error(), "503") || !strings.Contains(err.Error(), "aggregator warming up") {
		t.Fatalf("error = %v, want preserved upstream diagnostic", err)
	}
}

func TestProbeKubecostRequiresExplicitURL(t *testing.T) {
	_, err := probeConfiguredKubecost(context.Background(), ManagerConfig{Source: SourceKubecost})
	if err == nil || !strings.Contains(err.Error(), "requires an Aggregator URL") {
		t.Fatalf("error = %v, want explicit URL requirement", err)
	}
}

func TestKubecostClusterIDContextMismatchFailsClosed(t *testing.T) {
	previousContext := k8s.SetTestContextName("cluster-a")
	t.Cleanup(func() { k8s.SetTestContextName(previousContext) })
	m := &Manager{}
	if err := m.Configure(ManagerConfig{Source: SourceKubecost, URL: "https://cost.example.com/model", ClusterID: "prod-a", ClusterIDContext: "cluster-a"}); err != nil {
		t.Fatal(err)
	}
	if got := m.ConfigSnapshot().ClusterIDContext; got != "cluster-a" {
		t.Fatalf("cluster ID context = %q, want cluster-a", got)
	}
	k8s.SetTestContextName("cluster-b")
	if _, err := m.Selected(context.Background()); !errors.Is(err, ErrKubecostContextMismatch) {
		t.Fatalf("selection error = %v, want ErrKubecostContextMismatch", err)
	}
}

func TestKubecostLocalAPIKeyWithoutURLFailsClosed(t *testing.T) {
	previousContext := k8s.SetTestContextName("cluster-a")
	t.Cleanup(func() { k8s.SetTestContextName(previousContext) })
	for _, source := range []Source{SourceKubecost, SourceAuto} {
		m := &Manager{}
		err := m.Configure(ManagerConfig{Source: source, APIKey: "secret-key", APIKeyContext: "cluster-a"})
		if !errors.Is(err, ErrKubecostAPIKeyRequiresURL) {
			t.Fatalf("source %s Configure error = %v, want ErrKubecostAPIKeyRequiresURL", source, err)
		}
		if strings.Contains(err.Error(), "secret-key") {
			t.Fatalf("error %q echoed API key", err)
		}
		if got := m.ConfigSnapshot().APIKey; got != "" {
			t.Fatalf("rejected API key was stored: %q", got)
		}
	}
	if err := validateKubecostConfigContext(ManagerConfig{Source: SourceKubecost, APIKey: "secret-key", APIKeyContext: "cluster-a"}, "cluster-a"); !errors.Is(err, ErrKubecostAPIKeyRequiresURL) {
		t.Fatalf("validateKubecostConfigContext = %v, want ErrKubecostAPIKeyRequiresURL", err)
	}
}

func TestAutoSourceSurfacesKubecostContextMismatch(t *testing.T) {
	previousContext := k8s.SetTestContextName("cluster-a")
	t.Cleanup(func() { k8s.SetTestContextName(previousContext) })
	promServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("query") == "up" {
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"job":"prometheus"},"value":[1700000000,"1"]}]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
	}))
	client := testMetrics(t, promServer.URL)
	t.Cleanup(func() {
		promServer.Close()

	})

	m := &Manager{metrics: testMetricsSource(client)}
	if err := m.Configure(ManagerConfig{Source: SourceAuto, URL: "https://cost.example.com/model", ClusterID: "prod-a", ClusterIDContext: "cluster-a"}); err != nil {
		t.Fatal(err)
	}
	k8s.SetTestContextName("cluster-b")
	if _, err := m.Selected(context.Background()); !errors.Is(err, ErrKubecostContextMismatch) {
		t.Fatalf("selection error = %v, want ErrKubecostContextMismatch instead of Prometheus fallback", err)
	}
}

func TestAutoSourceSurfacesExplicitKubecostFailureAfterPrometheusIsAbsent(t *testing.T) {
	previousContext := k8s.SetTestContextName("cluster-a")
	t.Cleanup(func() { k8s.SetTestContextName(previousContext) })
	promServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("query") == "up" {
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"job":"prometheus"},"value":[1700000000,"1"]}]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
	}))
	kubecostServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "denied", http.StatusUnauthorized)
	}))
	client := testMetrics(t, promServer.URL)
	t.Cleanup(func() {
		promServer.Close()
		kubecostServer.Close()

	})

	m := &Manager{metrics: testMetricsSource(client)}
	if err := m.Configure(ManagerConfig{
		Source: SourceAuto, URL: kubecostServer.URL, ClusterID: "prod-a", ClusterIDContext: "cluster-a",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Selected(context.Background()); !errors.Is(err, ErrKubecostAuthentication) {
		t.Fatalf("selection error = %v, want ErrKubecostAuthentication", err)
	}
}

func TestAutoPrometheusFallbackExpires(t *testing.T) {
	m := &Manager{config: ManagerConfig{Source: SourceAuto}}
	connection, err := m.commitAutoFallback(0)
	if err != nil {
		t.Fatal(err)
	}
	if connection.Source != SourcePrometheus || m.retryAt.IsZero() {
		t.Fatalf("connection=%#v retryAt=%v, want temporary Prometheus fallback", connection, m.retryAt)
	}
	if m.autoRetryDueLocked(m.retryAt.Add(-time.Nanosecond)) {
		t.Fatal("fallback expired before retry deadline")
	}
	if !m.autoRetryDueLocked(m.retryAt) {
		t.Fatal("fallback did not expire at retry deadline")
	}
}

func TestProvisionalKubecostSelectionExpiresAndReleasesOnSourceChange(t *testing.T) {
	releases := 0
	m := &Manager{config: ManagerConfig{Source: SourceAuto}}
	connection, err := m.commitProvisionalSelection(0, Connection{
		Source: SourceKubecost,
		lease:  &connectionLease{release: func() { releases++ }},
	})
	if err != nil {
		t.Fatal(err)
	}
	if connection.Source != SourceKubecost || m.retryAt.IsZero() {
		t.Fatalf("connection=%#v retryAt=%v, want provisional Kubecost", connection, m.retryAt)
	}
	if m.autoRetryDueLocked(m.retryAt.Add(-time.Nanosecond)) {
		t.Fatal("provisional Kubecost expired before retry deadline")
	}
	if !m.autoRetryDueLocked(m.retryAt) {
		t.Fatal("provisional Kubecost did not expire at retry deadline")
	}
	if _, err := m.commitSelection(0, Connection{Source: SourcePrometheus}); err != nil {
		t.Fatal(err)
	}
	if releases != 1 {
		t.Fatalf("Kubecost lease releases = %d, want 1 after Prometheus wins", releases)
	}
}

func TestInconclusivePrometheusRecheckKeepsProvisionalKubecost(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
	}))
	client := testMetrics(t, server.URL)
	t.Cleanup(func() {
		server.Close()

	})

	releases := 0
	m := &Manager{metrics: testMetricsSource(client),
		config:         ManagerConfig{Source: SourceAuto},
		selected:       SourceKubecost,
		address:        "http://localhost:12345",
		displayAddress: "kubecost-aggregator.kubecost:9008",
		service:        ServiceReference{Name: "kubecost-aggregator", Namespace: "kubecost", Port: 9008},
		retryAt:        time.Now().Add(-time.Second),
		lease: &connectionLease{
			alive:   func() bool { return true },
			release: func() { releases++ },
		},
	}
	connection, err := m.Selected(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if connection.Source != SourceKubecost || connection.Service.Port != 9008 {
		t.Fatalf("connection = %#v, want existing provisional Kubecost port 9008", connection)
	}
	if releases != 0 {
		t.Fatalf("Kubecost lease releases = %d, want 0 after inconclusive Prometheus recheck", releases)
	}
	if !m.retryAt.After(time.Now()) {
		t.Fatalf("retryAt = %v, want renewed future deadline", m.retryAt)
	}
}

func TestAutoPrometheusErrorUsesTemporaryFallback(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
	}))
	client := testMetrics(t, server.URL)
	t.Cleanup(func() {
		server.Close()

	})

	m := &Manager{metrics: testMetricsSource(client), config: ManagerConfig{Source: SourceAuto}}
	connection, err := m.Selected(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if connection.Source != SourcePrometheus || m.retryAt.IsZero() {
		t.Fatalf("connection=%#v retryAt=%v, want temporary Prometheus fallback", connection, m.retryAt)
	}
}

func TestAutoSourceFailsWhenPrometheusAndKubecostAreAbsent(t *testing.T) {
	if err := k8s.InitTestResourceCache(fakeclientset.NewSimpleClientset()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k8s.ResetTestState)
	promServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("query") == "up" {
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"job":"prometheus"},"value":[1700000000,"1"]}]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
	}))
	client := testMetrics(t, promServer.URL)
	t.Cleanup(func() {
		promServer.Close()

	})

	m := &Manager{metrics: testMetricsSource(client), config: ManagerConfig{Source: SourceAuto}}
	if _, err := m.Selected(context.Background()); !errors.Is(err, ErrNoCostSource) {
		t.Fatalf("selection error = %v, want ErrNoCostSource", err)
	}
	if m.selected != "" || m.selectionErr == nil || m.retryAt.IsZero() {
		t.Fatalf("selection state = selected %q, error %v, retry %v; want cached failure", m.selected, m.selectionErr, m.retryAt)
	}
	if delay := time.Until(m.retryAt); delay <= 0 || delay > noCostSourceRetryDelay {
		t.Fatalf("no-source retry delay = %v, want at most %v", delay, noCostSourceRetryDelay)
	}
}

func TestAutoSourceRetriesQuicklyBeforeKubecostDiscoveryIsReady(t *testing.T) {
	k8s.ResetResourceCache()
	t.Cleanup(k8s.ResetTestState)
	promServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("query") == "up" {
			_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"job":"prometheus"},"value":[1700000000,"1"]}]}}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[]}}`))
	}))
	client := testMetrics(t, promServer.URL)
	t.Cleanup(func() {
		promServer.Close()

	})

	m := &Manager{metrics: testMetricsSource(client), config: ManagerConfig{Source: SourceAuto}}
	if _, err := m.Selected(context.Background()); !errors.Is(err, ErrNoCostSource) {
		t.Fatalf("selection error = %v, want ErrNoCostSource", err)
	}
	if delay := time.Until(m.retryAt); delay <= 0 || delay > noCostSourceRetryDelay {
		t.Fatalf("discovery retry delay = %v, want at most %v", delay, noCostSourceRetryDelay)
	}
}

func TestExplicitPrometheusRemainsASelectablePreference(t *testing.T) {
	m := &Manager{config: ManagerConfig{Source: SourcePrometheus}}
	connection, err := m.Selected(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if connection.Source != SourcePrometheus {
		t.Fatalf("source = %q, want prometheus", connection.Source)
	}
}

func TestExplicitKubecostFailureIsTemporarilyCached(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()

	m := &Manager{config: ManagerConfig{Source: SourceKubecost, URL: server.URL, ClusterID: "cluster-a"}}
	if _, err := m.Selected(context.Background()); err == nil {
		t.Fatal("first selection unexpectedly succeeded")
	}
	firstRequests := requests
	if _, err := m.Selected(context.Background()); err == nil {
		t.Fatal("cached selection unexpectedly succeeded")
	}
	if requests != firstRequests {
		t.Fatalf("requests = %d after cached failure, want %d", requests, firstRequests)
	}
}

func TestCanceledKubecostSelectionIsNotCached(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"code":200,"data":[{"cluster-a":{"properties":{"cluster":"cluster-a"}}}]}`))
	}))
	defer server.Close()

	m := &Manager{config: ManagerConfig{Source: SourceKubecost, URL: server.URL, ClusterID: "cluster-a"}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := m.Selected(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("selection error = %v, want context canceled", err)
	}
	if !m.retryAt.IsZero() || m.selectionErr != nil || m.selected != "" {
		t.Fatalf("canceled selection was cached: selected=%q retryAt=%v err=%v", m.selected, m.retryAt, m.selectionErr)
	}
	connection, err := m.Selected(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if connection.Source != SourceKubecost {
		t.Fatalf("source = %q, want kubecost", connection.Source)
	}
}

func TestSupersededSelectionReleasesOnlyItsOwnedConnection(t *testing.T) {
	stops := 0
	m := &Manager{generation: 2}
	owned := Connection{
		Source: SourceKubecost,
		lease:  &connectionLease{release: func() { stops++ }},
	}
	if _, err := m.commitSelection(1, owned); err == nil {
		t.Fatal("superseded selection unexpectedly committed")
	}
	if stops != 1 {
		t.Fatalf("connection releases = %d, want 1", stops)
	}

	if _, err := m.commitSelection(1, Connection{Source: SourceKubecost}); err == nil {
		t.Fatal("superseded direct Kubecost selection unexpectedly committed")
	}
	if stops != 1 {
		t.Fatalf("direct Kubecost supersession released another connection: releases=%d", stops)
	}
}

func TestDeadConnectionLeaseInvalidatesCachedSelection(t *testing.T) {
	alive := true
	m := &Manager{
		config:         ManagerConfig{Source: SourceKubecost},
		selected:       SourceKubecost,
		address:        "http://localhost:12345/model",
		displayAddress: "kubecost-aggregator.kubecost:9004",
		service:        ServiceReference{Name: "kubecost-aggregator", Namespace: "kubecost", Port: 9004},
		lease:          &connectionLease{alive: func() bool { return alive }},
	}
	connection, _, ok := m.cachedSelectionLocked(time.Now())
	if !ok {
		t.Fatal("live port-forward-backed selection was not cached")
	}
	if connection.DisplayAddress != "kubecost-aggregator.kubecost:9004" {
		t.Fatalf("display address = %q, want stable Service address", connection.DisplayAddress)
	}
	if connection.Service != (ServiceReference{Name: "kubecost-aggregator", Namespace: "kubecost", Port: 9004}) {
		t.Fatalf("cached Service reference = %#v", connection.Service)
	}
	alive = false
	if _, _, ok := m.cachedSelectionLocked(time.Now()); ok {
		t.Fatal("dead port-forward-backed selection remained cached")
	}
}

func TestResetClearsDisplayAddress(t *testing.T) {
	m := &Manager{
		selected:       SourceKubecost,
		address:        "http://localhost:12345/model",
		displayAddress: "kubecost-aggregator.kubecost:9004",
		service:        ServiceReference{Name: "kubecost-aggregator", Namespace: "kubecost", Port: 9004},
	}

	m.Reset()

	if m.address != "" || m.displayAddress != "" {
		t.Fatalf("addresses after reset = transport %q, display %q", m.address, m.displayAddress)
	}
	if m.service != (ServiceReference{}) {
		t.Fatalf("Service reference after reset = %#v", m.service)
	}
}

func TestKubecostAggregatorDiscoverySignals(t *testing.T) {
	service := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app.kubernetes.io/name": "aggregator"}},
		Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{
			{Name: "tcp-api", Port: 9004, TargetPort: intstr.FromString("api")},
			{Name: "tcp-api-rbac", Port: 9008, TargetPort: intstr.FromInt32(9008)},
		}},
	}
	statefulSet := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app.kubernetes.io/name": "aggregator"}},
		Spec: appsv1.StatefulSetSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
			Ports: []corev1.ContainerPort{{Name: "api", ContainerPort: 19004}},
		}}}}},
		Status: appsv1.StatefulSetStatus{ReadyReplicas: 1},
	}
	endpoints := aggregatorServiceEndpoints(service, statefulSet.Spec.Template.Spec.Containers)
	if len(endpoints) != 2 || !activeKubecostAggregator(statefulSet) {
		t.Fatal("official Kubecost 3 Aggregator signals were not recognized")
	}
	if endpoints[0] != (kubecostAggregatorEndpoint{servicePort: 9004, targetPort: 19004}) {
		t.Fatalf("primary endpoint = %#v", endpoints[0])
	}
	if endpoints[1] != (kubecostAggregatorEndpoint{servicePort: 9008, targetPort: 9008, bypassesAuthentication: true}) {
		t.Fatalf("auth-bypass endpoint = %#v", endpoints[1])
	}

	service.Spec.Ports = service.Spec.Ports[1:]
	if endpoints := aggregatorServiceEndpoints(service, statefulSet.Spec.Template.Spec.Containers); len(endpoints) != 0 {
		t.Fatalf("9008 without the primary Aggregator API was auto-selected: %#v", endpoints)
	}
}

func TestKubecostAggregatorRejectsAuthPortNearMisses(t *testing.T) {
	containers := []corev1.Container{{Ports: []corev1.ContainerPort{{Name: "api", ContainerPort: 9004}}}}
	primary := corev1.ServicePort{Name: "tcp-api", Port: 9004, TargetPort: intstr.FromString("api")}
	tests := []struct {
		name  string
		ports []corev1.ServicePort
	}{
		{name: "wrong auth port name", ports: []corev1.ServicePort{primary, {Name: "tcp-api", Port: 9008, TargetPort: intstr.FromInt32(9008)}}},
		{name: "wrong auth port number", ports: []corev1.ServicePort{primary, {Name: "tcp-api-rbac", Port: 9009, TargetPort: intstr.FromInt32(9008)}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service := &corev1.Service{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app.kubernetes.io/name": "aggregator"}},
				Spec:       corev1.ServiceSpec{Ports: tt.ports},
			}
			endpoints := aggregatorServiceEndpoints(service, containers)
			if len(endpoints) != 1 || endpoints[0].servicePort != 9004 {
				t.Fatalf("near-miss auth port was accepted: %#v", endpoints)
			}
		})
	}

	service := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app.kubernetes.io/name": "aggregator"}},
		Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{
			{Name: "tcp-api-rbac", Port: 9008, TargetPort: intstr.FromInt32(9008)},
			primary,
		}},
	}
	endpoints := aggregatorServiceEndpoints(service, containers)
	if len(endpoints) != 2 || endpoints[0].servicePort != 9004 || endpoints[1].servicePort != 9008 {
		t.Fatalf("Service port ordering changed endpoint priority: %#v", endpoints)
	}
}

func TestKubecostAggregatorAuthenticationBypassPolicy(t *testing.T) {
	endpoints := []kubecostAggregatorEndpoint{
		{servicePort: 9004, targetPort: 9004},
		{servicePort: 9008, targetPort: 9008, bypassesAuthentication: true},
	}
	tests := []struct {
		name       string
		apiKey     string
		primaryErr error
		wantPorts  []int
		wantPort   int
		wantErr    error
		wantAuth   bool
		bypassErr  error
	}{
		{name: "primary succeeds", wantPorts: []int{9004}, wantPort: 9004},
		{name: "authentication falls back without a key", primaryErr: ErrKubecostAuthentication, wantPorts: []int{9004, 9008}, wantPort: 9008},
		{name: "bypass failure keeps fallback authoritative", primaryErr: ErrKubecostAuthentication, bypassErr: ErrKubecostUnavailable, wantPorts: []int{9004, 9008}, wantErr: ErrKubecostUnavailable},
		{name: "bypass no-data remains authoritative", primaryErr: ErrKubecostAuthentication, bypassErr: ErrKubecostNoData, wantPorts: []int{9004, 9008}, wantErr: ErrKubecostNoData},
		{name: "explicit key is never bypassed", apiKey: "secret", primaryErr: ErrKubecostAuthentication, wantPorts: []int{9004}, wantErr: ErrKubecostAuthentication, wantAuth: true},
		{name: "non-authentication failure is not bypassed", primaryErr: ErrKubecostUnavailable, wantPorts: []int{9004}, wantErr: ErrKubecostUnavailable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotPorts []int
			connection, err := connectKubecostAggregatorEndpoints(tt.apiKey, endpoints, func(endpoint kubecostAggregatorEndpoint) (Connection, error) {
				gotPorts = append(gotPorts, endpoint.servicePort)
				if endpoint.servicePort == 9004 && tt.primaryErr != nil {
					return Connection{}, tt.primaryErr
				}
				if endpoint.servicePort == 9008 && tt.bypassErr != nil {
					return Connection{}, tt.bypassErr
				}
				return Connection{Service: ServiceReference{Port: endpoint.servicePort}}, nil
			})
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("error = %v, want %v", err, tt.wantErr)
			}
			if errors.Is(err, ErrKubecostAuthentication) != tt.wantAuth {
				t.Fatalf("authentication error presence = %t, want %t: %v", errors.Is(err, ErrKubecostAuthentication), tt.wantAuth, err)
			}
			if tt.bypassErr != nil && !strings.Contains(err.Error(), ErrKubecostAuthentication.Error()) {
				t.Fatalf("fallback error lost the primary authentication diagnostic: %v", err)
			}
			if !slices.Equal(gotPorts, tt.wantPorts) {
				t.Fatalf("attempted ports = %v, want %v", gotPorts, tt.wantPorts)
			}
			if err == nil && connection.Service.Port != tt.wantPort {
				t.Fatalf("selected port = %d, want %d", connection.Service.Port, tt.wantPort)
			}
		})
	}
}

func TestDiscoveredKubecostConnectionSeparatesTransportFromService(t *testing.T) {
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "kubecost-aggregator", Namespace: "kubecost"}}
	connection := discoveredKubecostConnection(nil, "http://localhost:12345", "prod-a", service, 9008)

	if connection.Address != "http://localhost:12345" {
		t.Fatalf("transport address = %q, want loopback port-forward", connection.Address)
	}
	if connection.DisplayAddress != "kubecost-aggregator.kubecost:9008" {
		t.Fatalf("display address = %q, want stable Service address", connection.DisplayAddress)
	}
	if connection.Service != (ServiceReference{Name: "kubecost-aggregator", Namespace: "kubecost", Port: 9008}) {
		t.Fatalf("Service reference = %#v", connection.Service)
	}
}

func TestCostDetectionCandidateFailuresRemainUnreachable(t *testing.T) {
	restoreMode := k8s.SetTestLocalMode()
	defer restoreMode()
	for _, tc := range []struct {
		name   string
		count  int
		denied bool
	}{
		{"multi-candidate failure", 2, false}, {"single denied candidate", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "unreachable", 503) }))
			defer upstream.Close()
			proxy, _ := url.Parse(upstream.URL)
			transport := &http.Transport{Proxy: http.ProxyURL(proxy)}
			previousTransport := http.DefaultTransport
			http.DefaultTransport = transport
			defer func() { http.DefaultTransport = previousTransport; transport.CloseIdleConnections() }()
			objects := []runtime.Object{&corev1.Service{
				ObjectMeta: metav1.ObjectMeta{Namespace: "monitoring", Name: "prometheus-server"},
				Spec:       corev1.ServiceSpec{Selector: map[string]string{"app": "prometheus"}, Ports: []corev1.ServicePort{{Name: "http", Port: 9090}}},
			}}
			if tc.count == 2 {
				objects = append(objects, &corev1.Service{
					ObjectMeta: metav1.ObjectMeta{Namespace: "monitoring", Name: "prometheus-operated"},
					Spec:       corev1.ServiceSpec{Selector: map[string]string{"app": "prometheus"}, Ports: []corev1.ServicePort{{Name: "http", Port: 9090}}},
				})
			}
			cs := fakeclientset.NewSimpleClientset(objects...)
			if tc.denied {
				cs.PrependReactor("list", "pods", func(ktesting.Action) (bool, runtime.Object, error) {
					return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "", errors.New(`cannot list resource "pods"`))
				})
			}
			client := prometheuspkg.NewClient(cs, &rest.Config{}, "test", portforward.NewManager(cs, &rest.Config{}, "test"), false, k8s.GetResourceCache())
			defer client.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if state := detectPrometheusCostStateWith(ctx, testMetricsSource(client)); state != prometheusCostUnreachable {
				t.Fatalf("state=%v, want unreachable", state)
			}
			_, _, err := client.EnsureConnected(ctx)
			if err == nil || errors.Is(err, prometheuspkg.ErrPrometheusNotFound) {
				t.Fatalf("discovery failure=%v, want failure without not-found", err)
			}
			if tc.denied && !strings.Contains(err.Error(), "needs list pods") {
				t.Fatal(err)
			}
		})
	}
}

func TestAutoUnreachablePrometheusUsesProvisionalKubecost(t *testing.T) {
	for _, tc := range []struct {
		name, prometheusName string
		blocked, kubecost    bool
	}{
		{name: "unreachable", kubecost: true},
		{name: "NetworkPolicy blocked", blocked: true, kubecost: true},
		{name: "Kubecost-named Prometheus", prometheusName: "kubecost-prometheus-server", blocked: true, kubecost: true},
		{name: "no Kubecost"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			restoreMode := k8s.SetTestLocalMode()
			defer restoreMode()
			k8s.ForceInCluster = true
			previousContext := k8s.SetTestContextName("cost-scope")
			defer k8s.SetTestContextName(previousContext)
			var recovered atomic.Bool
			promServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !recovered.Load() {
					conn, _, err := w.(http.Hijacker).Hijack()
					if err != nil {
						t.Errorf("hijack: %v", err)
						return
					}
					_ = conn.Close()
					return
				}
				_, _ = w.Write([]byte(`{"status":"success","data":{"resultType":"vector","result":[{"metric":{"namespace":"shop"},"value":[100,"1"]}]}}`))
			}))
			defer promServer.Close()
			proxy, _ := url.Parse(promServer.URL)
			transport := &http.Transport{Proxy: func(r *http.Request) (*url.URL, error) {
				if strings.HasSuffix(r.URL.Hostname(), ".svc.cluster.local") {
					return proxy, nil
				}
				return nil, nil
			}}
			previousTransport := http.DefaultTransport
			http.DefaultTransport = transport
			defer func() { http.DefaultTransport = previousTransport; transport.CloseIdleConnections() }()
			serviceName := tc.prometheusName
			if serviceName == "" {
				serviceName = "prometheus-server"
			}
			objects := []runtime.Object{
				&corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: "monitoring", Name: serviceName, Labels: map[string]string{"app.kubernetes.io/name": "prometheus"}}, Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Name: "http", Port: 9090}}}},
			}
			if tc.blocked {
				t.Setenv("MY_POD_NAME", "radar-0")
				t.Setenv("MY_POD_NAMESPACE", "radar")
				ready, port, protocol, portName := true, int32(9090), corev1.ProtocolTCP, "http"
				objects = append(objects,
					&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "radar"}},
					&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "monitoring"}},
					&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "radar", Name: "radar-0"}, Status: corev1.PodStatus{PodIP: "10.0.1.5"}},
					&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: "monitoring", Name: "prometheus-0"}, Status: corev1.PodStatus{PodIP: "10.0.2.9"}},
					&networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{Namespace: "monitoring", Name: "deny-prom"}, Spec: networkingv1.NetworkPolicySpec{PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress}}},
					&discoveryv1.EndpointSlice{ObjectMeta: metav1.ObjectMeta{Namespace: "monitoring", Name: "prometheus-endpoints", Labels: map[string]string{discoveryv1.LabelServiceName: serviceName}}, AddressType: discoveryv1.AddressTypeIPv4, Ports: []discoveryv1.EndpointPort{{Name: &portName, Port: &port, Protocol: &protocol}}, Endpoints: []discoveryv1.Endpoint{{Addresses: []string{"10.0.2.9"}, Conditions: discoveryv1.EndpointConditions{Ready: &ready}, TargetRef: &corev1.ObjectReference{Kind: "Pod", Namespace: "monitoring", Name: "prometheus-0"}}}},
				)
			}
			cs := fakeclientset.NewClientset(objects...)
			if err := k8s.InitScopedTestResourceCache(cs, map[string]k8score.ResourceScope{
				string(k8score.Pods): {Enabled: true}, string(k8score.Services): {Enabled: true},
				string(k8score.Namespaces): {Enabled: true}, string(k8score.NetworkPolicies): {Enabled: true},
				string(k8score.StatefulSets): {Enabled: true},
			}); err != nil {
				t.Fatal(err)
			}
			defer k8s.ResetResourceCache()
			client := prometheuspkg.NewClient(cs, &rest.Config{}, "cost-scope", nil, true, k8s.GetResourceCache())
			defer client.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, _, probeErr := client.EnsureConnected(ctx)
			if !prometheuspkg.IsUnreachable(probeErr) || errors.Is(probeErr, prometheuspkg.ErrPrometheusNotFound) {
				t.Fatalf("probe: %v", probeErr)
			}
			if reason := ConnectionFailureReason(probeErr); reason != "query_error" {
				t.Fatalf("Prometheus discovery misclassified as another source: %s: %v", reason, probeErr)
			}
			if tc.blocked && !strings.Contains(probeErr.Error(), "NetworkPolicy monitoring/deny-prom") {
				t.Fatalf("missing policy attribution: %v", probeErr)
			}
			var kubecostCalls atomic.Int32
			costServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				kubecostCalls.Add(1)
				_, _ = w.Write([]byte(`{"code":200,"data":[{"prod-a":{"properties":{"cluster":"prod-a"}}}]}`))
			}))
			defer costServer.Close()
			config := ManagerConfig{Source: SourceAuto}
			if tc.kubecost {
				config.URL, config.ClusterID, config.ClusterIDContext = costServer.URL, "prod-a", "cost-scope"
			}
			m := &Manager{config: config, metrics: testMetricsSource(client)}
			connection, err := m.Selected(ctx)
			if err != nil {
				t.Fatal(err)
			}
			want := SourcePrometheus
			if tc.kubecost {
				want = SourceKubecost
			}
			if connection.Source != want || m.retryAt.IsZero() {
				t.Fatalf("selection=%s retry=%v", connection.Source, m.retryAt)
			}
			calls := kubecostCalls.Load()
			m.retryAt = time.Now().Add(-time.Second)
			connection, err = m.Selected(ctx)
			if err != nil || connection.Source != want || !m.retryAt.After(time.Now()) || kubecostCalls.Load() != calls {
				t.Fatalf("unreachable recheck: %s %v", connection.Source, err)
			}
			pinned := &Manager{config: ManagerConfig{Source: SourcePrometheus}}
			connection, err = pinned.Selected(ctx)
			if err != nil || connection.Source != SourcePrometheus || kubecostCalls.Load() != calls {
				t.Fatalf("explicit metrics source switched: %s %v", connection.Source, err)
			}
			recovered.Store(true)
			client.Configure("http://127.0.0.1:1", nil)
			client.Configure("", nil)
			m.retryAt = time.Now().Add(-time.Second)
			connection, err = m.Selected(ctx)
			if err != nil || connection.Source != SourcePrometheus || !m.retryAt.IsZero() {
				t.Fatalf("recovered metrics did not win: %s %v retry=%v", connection.Source, err, m.retryAt)
			}
		})
	}
}

func TestKubecostManagerDiscoveryWithAndWithoutCredentials(t *testing.T) {
	const allocation = `{"code":200,"data":[{"test":{"properties":{"cluster":"test"},"totalCost":1}}]}`
	var tunnels atomic.Int32
	tunnel := kubecostTestTunnel(func() string { return allocation })
	cfg := forwardtest.Server(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			tunnels.Add(1)
			tunnel(w, r)
			return
		}
		http.NotFound(w, r)
	})
	installLocalKubecostTestConnection(t, cfg)

	t.Run("credential-free discovery connects via fake Aggregator Service", func(t *testing.T) {
		tunnels.Store(0)
		m := &Manager{}
		t.Cleanup(m.Reset)
		if err := m.Configure(ManagerConfig{Source: SourceKubecost, ClusterID: "test", ClusterIDContext: "ctx"}); err != nil {
			t.Fatalf("Configure: %v", err)
		}
		conn, err := m.Selected(t.Context())
		if err != nil {
			t.Fatalf("Selected: %v", err)
		}
		if conn.Source != SourceKubecost || conn.Service != (ServiceReference{Name: "svc", Namespace: "ns", Port: 9004}) {
			t.Fatalf("unexpected discovered connection: %#v", conn)
		}
		if tunnels.Load() != 1 {
			t.Fatalf("tunnels opened = %d, want 1", tunnels.Load())
		}
	})

	t.Run("credentialed discovery fails closed without opening a tunnel", func(t *testing.T) {
		tunnels.Store(0)
		keyed := ManagerConfig{
			Source:           SourceKubecost,
			APIKey:           "kubecost-secret-key",
			ClusterID:        "test",
			ClusterIDContext: "ctx",
		}
		m := &Manager{}
		t.Cleanup(m.Reset)

		if err := m.Configure(keyed); !errors.Is(err, ErrKubecostAPIKeyRequiresURL) {
			t.Fatalf("Configure = %v, want ErrKubecostAPIKeyRequiresURL", err)
		}
		if _, err := m.connectKubecost(t.Context(), keyed); !errors.Is(err, ErrKubecostAPIKeyRequiresURL) {
			t.Fatalf("connectKubecost = %v, want ErrKubecostAPIKeyRequiresURL", err)
		}
		target := captureKubecostTarget()
		aggregator, err := discoverKubecostAggregatorFrom(target.cache)
		if err != nil {
			t.Fatalf("discoverKubecostAggregatorFrom: %v", err)
		}
		if _, err := connectDiscoveredKubecost(t.Context(), keyed, "test", aggregator, portforward.OwnerCost, target); !errors.Is(err, ErrKubecostAPIKeyRequiresURL) {
			t.Fatalf("connectDiscoveredKubecost = %v, want ErrKubecostAPIKeyRequiresURL", err)
		}
		if _, err := connectDiscoveredKubecostEndpoint(t.Context(), keyed.APIKey, "test", aggregator.service, aggregator.endpoints[0], portforward.OwnerCost, target); !errors.Is(err, ErrKubecostAPIKeyRequiresURL) {
			t.Fatalf("connectDiscoveredKubecostEndpoint = %v, want ErrKubecostAPIKeyRequiresURL", err)
		}
		if _, err := PrepareCandidateFor(k8s.Current(), false, keyed); !errors.Is(err, ErrKubecostAPIKeyRequiresURL) {
			t.Fatalf("PrepareCandidateFor = %v, want ErrKubecostAPIKeyRequiresURL", err)
		}
		if got := ConnectionFailureReason(ErrKubecostAPIKeyRequiresURL); got != pkgopencost.ReasonCostSettings {
			t.Fatalf("ConnectionFailureReason = %q, want %q", got, pkgopencost.ReasonCostSettings)
		}
		if err := m.configureStartup(ManagerConfig{Source: SourceAuto}, func(key string) string {
			if key == "RADAR_KUBECOST_API_KEY" {
				return "kubecost-secret-key"
			}
			return ""
		}); !errors.Is(err, ErrKubecostAPIKeyRequiresURL) {
			t.Fatalf("configureStartup = %v, want ErrKubecostAPIKeyRequiresURL", err)
		}
		if _, err := m.Selected(t.Context()); !errors.Is(err, ErrCostSourceEnvConfig) || !errors.Is(err, ErrKubecostAPIKeyRequiresURL) {
			t.Fatalf("Selected after env error = %v, want ErrCostSourceEnvConfig wrapping ErrKubecostAPIKeyRequiresURL", err)
		}
		if tunnels.Load() != 0 {
			t.Fatalf("credentialed discovery opened %d tunnel(s), want 0", tunnels.Load())
		}
	})
}

func TestKubecostTransportRedirects(t *testing.T) {
	var unexpected atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { unexpected.Add(1) }))
	defer other.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/same":
			http.Redirect(w, r, "/data", http.StatusFound)
		case "/different":
			http.Redirect(w, r, other.URL, http.StatusFound)
		case "/data":
			if r.Header.Get("X-API-KEY") != "test-key" {
				t.Error("lost key on same-origin redirect")
			}
			_, _ = w.Write([]byte("ok"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer origin.Close()
	transport := newKubecostHTTPTransport(origin.URL, "", "test-key", kubecostProbeHTTPTimeout)
	if body, err := transport.Do(t.Context(), http.MethodGet, "/same", nil); err != nil || string(body) != "ok" {
		t.Fatalf("same origin: %q, %v", body, err)
	}
	if _, err := transport.Do(t.Context(), http.MethodGet, "/different", nil); err == nil || !strings.Contains(err.Error(), "cross-origin redirect refused") || unexpected.Load() != 0 {
		t.Fatalf("cross-origin: %v, destination requests %d", err, unexpected.Load())
	}
}
