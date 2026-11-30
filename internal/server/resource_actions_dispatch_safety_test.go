package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	fakediscovery "k8s.io/client-go/discovery/fake"
	"k8s.io/client-go/rest"
	clienttesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

// pipeListener serves real HTTP/1.1 requests over net.Pipe so rest.Config.Dial
// works identically through CopyConfig, ImpersonatedConfig, and AnonymousClientConfig
// (caller bearer token mode) without binding OS network sockets.
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func newPipeListener() *pipeListener {
	return &pipeListener{
		conns:  make(chan net.Conn, 16),
		closed: make(chan struct{}),
	}
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return pipeAddr("in-memory") }

func (l *pipeListener) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	clientConn, serverConn := net.Pipe()
	select {
	case l.conns <- serverConn:
		return clientConn, nil
	case <-l.closed:
		_ = clientConn.Close()
		_ = serverConn.Close()
		return nil, net.ErrClosed
	case <-ctx.Done():
		_ = clientConn.Close()
		_ = serverConn.Close()
		return nil, ctx.Err()
	}
}

type pipeAddr string

func (a pipeAddr) Network() string { return "pipe" }
func (a pipeAddr) String() string  { return string(a) }

func newInMemoryK8sServer(t *testing.T, handler http.Handler) *rest.Config {
	t.Helper()
	ln := newPipeListener()
	srv := &http.Server{Handler: handler}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			t.Errorf("in-memory HTTP server error: %v", err)
		}
	}()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	return &rest.Config{
		Host: "http://apiserver.in-memory",
		Dial: ln.DialContext,
	}
}

func mountedDiscovery() *fakediscovery.FakeDiscovery {
	return &fakediscovery.FakeDiscovery{
		Fake: &clienttesting.Fake{
			Resources: []*metav1.APIResourceList{
				{
					GroupVersion: "apps/v1",
					APIResources: []metav1.APIResource{
						{Name: "deployments", Kind: "Deployment", Namespaced: true, Verbs: metav1.Verbs{"get", "list", "patch"}},
					},
				},
				{
					GroupVersion: "v1",
					APIResources: []metav1.APIResource{
						{Name: "pods", Kind: "Pod", Namespaced: true, Verbs: metav1.Verbs{"get", "list"}},
						{Name: "pods/eviction", Kind: "Eviction", Namespaced: true, Verbs: metav1.Verbs{"create"}},
					},
				},
			},
		},
	}
}

func writeK8sJSON(w http.ResponseWriter, status int, headers map[string]string, body any) {
	w.Header().Set("Content-Type", "application/json")
	for k, v := range headers {
		w.Header().Set(k, v)
	}
	w.WriteHeader(status)
	if body != nil {
		_ = json.NewEncoder(w).Encode(body)
	}
}

func k8sFailureStatus(code int32, reason metav1.StatusReason, msg string, details *metav1.StatusDetails) metav1.Status {
	return metav1.Status{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
		Status:   metav1.StatusFailure,
		Code:     code,
		Reason:   reason,
		Message:  msg,
		Details:  details,
	}
}

func mountedDeployment(rv string, replicas int64) map[string]any {
	return map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"name":            "web",
			"namespace":       "shop",
			"uid":             "dep-uid-1",
			"resourceVersion": rv,
			"generation":      int64(2),
		},
		"spec": map[string]any{"replicas": replicas},
	}
}

func mountedEvictablePod() corev1.Pod {
	isCtrl := true
	return corev1.Pod{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
		ObjectMeta: metav1.ObjectMeta{
			Name:            "web-1",
			Namespace:       "shop",
			UID:             "pod-uid-1",
			ResourceVersion: "21",
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: "apps/v1",
				Kind:       "ReplicaSet",
				Name:       "web-rs",
				UID:        "rs-uid-1",
				Controller: &isCtrl,
			}},
		},
		Spec:   corev1.PodSpec{NodeName: "node-1"},
		Status: corev1.PodStatus{Phase: corev1.PodRunning},
	}
}

func doMountedActionHTTP(t *testing.T, handler http.Handler, method, path string, body any, connID string, user *auth.User) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatalf("encode request body: %v", err)
		}
	}
	req := httptest.NewRequest(method, "http://127.0.0.1"+path, &buf)
	req.Header.Set("Content-Type", "application/json")
	if connID != "" {
		req.Header.Set(connectionHeader, connID)
	}
	if user != nil {
		req = req.WithContext(auth.ContextWithUser(req.Context(), user))
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestMountedResourceActionsDispatchSafetyProductionClientPaths(t *testing.T) {
	t.Run("auth-disabled shared client enforces single write and leaves legacy writes unchanged", func(t *testing.T) {
		t.Cleanup(k8s.SnapshotTestConnection())

		var (
			modeMu        sync.Mutex
			patchMode     = "503_retry_after"
			evictMode     = "generic_429_retry_after"
			patchAttempts atomic.Int32
			evictAttempts atomic.Int32
			redirectHits  atomic.Int32
		)

		pdbCause := &metav1.StatusDetails{Causes: []metav1.StatusCause{{Type: policyv1.DisruptionBudgetCause, Message: "budget blocked"}}}
		cfg := newInMemoryK8sServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/redirected" {
				redirectHits.Add(1)
				writeK8sJSON(w, http.StatusOK, nil, mountedDeployment("99", 5))
				return
			}
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/shop/deployments/web":
				writeK8sJSON(w, http.StatusOK, nil, mountedDeployment("10", 2))
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/shop/pods/web-1":
				writeK8sJSON(w, http.StatusOK, nil, mountedEvictablePod())
			case r.Method == http.MethodGet && r.URL.Path == "/apis/policy/v1/namespaces/shop/poddisruptionbudgets":
				writeK8sJSON(w, http.StatusOK, nil, policyv1.PodDisruptionBudgetList{
					TypeMeta: metav1.TypeMeta{APIVersion: "policy/v1", Kind: "PodDisruptionBudgetList"},
				})
			case r.Method == http.MethodPatch && r.URL.Path == "/apis/apps/v1/namespaces/shop/deployments/web":
				_, _ = io.ReadAll(r.Body)
				n := patchAttempts.Add(1)
				modeMu.Lock()
				mode := patchMode
				modeMu.Unlock()
				switch mode {
				case "503_retry_after":
					writeK8sJSON(w, http.StatusServiceUnavailable, map[string]string{"Retry-After": "1"},
						k8sFailureStatus(503, metav1.StatusReasonServiceUnavailable, "unavailable", nil))
				case "308_redirect":
					w.Header().Set("Location", "http://apiserver.in-memory/redirected")
					w.WriteHeader(http.StatusPermanentRedirect)
				case "legacy_retry_then_ok":
					if n == 1 {
						writeK8sJSON(w, http.StatusServiceUnavailable, map[string]string{"Retry-After": "0"},
							k8sFailureStatus(503, metav1.StatusReasonServiceUnavailable, "transient", nil))
						return
					}
					writeK8sJSON(w, http.StatusOK, nil, mountedDeployment("12", 5))
				}
			case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces/shop/pods/web-1/eviction":
				_, _ = io.ReadAll(r.Body)
				evictAttempts.Add(1)
				modeMu.Lock()
				mode := evictMode
				modeMu.Unlock()
				switch mode {
				case "generic_429_retry_after":
					writeK8sJSON(w, http.StatusTooManyRequests, map[string]string{"Retry-After": "1"},
						k8sFailureStatus(429, metav1.StatusReasonTooManyRequests, "throttled", nil))
				case "pdb_429_retry_after":
					writeK8sJSON(w, http.StatusTooManyRequests, map[string]string{"Retry-After": "1"},
						k8sFailureStatus(429, metav1.StatusReasonTooManyRequests, "pdb blocked", pdbCause))
				case "307_redirect":
					w.Header().Set("Location", "http://apiserver.in-memory/redirected")
					w.WriteHeader(http.StatusTemporaryRedirect)
				}
			default:
				t.Errorf("unexpected K8s request: %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusInternalServerError)
			}
		}))

		connID, err := k8s.InstallTestServingConnectionFromConfig("local-shared", cfg, mountedDiscovery())
		if err != nil {
			t.Fatalf("InstallTestServingConnectionFromConfig: %v", err)
		}

		srv := New(Config{DevMode: true})

		// 1. Scale Execute with 503 + Retry-After: 1 -> 1 PATCH, 503 dispatch_unknown.
		scalePrevRec := doMountedActionHTTP(t, srv.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview",
			pkgactions.PreviewRequest{Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(`{"replicas":5}`)},
			connID, nil)
		if scalePrevRec.Code != http.StatusOK {
			t.Fatalf("scale preview status=%d body=%s", scalePrevRec.Code, scalePrevRec.Body.String())
		}
		var scalePrev pkgactions.PreviewResponse
		if err := json.Unmarshal(scalePrevRec.Body.Bytes(), &scalePrev); err != nil {
			t.Fatalf("decode scale preview: %v", err)
		}

		patchAttempts.Store(0)
		execRec := doMountedActionHTTP(t, srv.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute",
			pkgactions.ExecuteRequest{
				ExecutionID: "exec-shared-503",
				Target:      pkgactions.TargetRef{Namespace: "shop", Name: "web"},
				Parameters:  json.RawMessage(`{"replicas":5}`),
				FromPreview: &scalePrev.FromPreview,
			}, connID, nil)
		if execRec.Code != http.StatusServiceUnavailable {
			t.Fatalf("scale execute 503 status=%d body=%s", execRec.Code, execRec.Body.String())
		}
		errResp := decodeD4Error(t, execRec)
		if errResp.Code != pkgactions.ErrCodeDispatchUnknown || errResp.Retry != pkgactions.RetryNone || errResp.Dispatch != pkgactions.DispatchUnknown {
			t.Fatalf("scale execute 503 err=%+v", errResp)
		}
		if patchAttempts.Load() != 1 {
			t.Fatalf("scale execute 503 patchAttempts=%d, want 1", patchAttempts.Load())
		}

		// 2. Scale Execute with 308 redirect -> 1 PATCH, never follows redirect.
		modeMu.Lock()
		patchMode = "308_redirect"
		modeMu.Unlock()
		patchAttempts.Store(0)
		redirectHits.Store(0)
		execRec = doMountedActionHTTP(t, srv.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute",
			pkgactions.ExecuteRequest{
				ExecutionID: "exec-shared-308",
				Target:      pkgactions.TargetRef{Namespace: "shop", Name: "web"},
				Parameters:  json.RawMessage(`{"replicas":5}`),
				FromPreview: &scalePrev.FromPreview,
			}, connID, nil)
		if execRec.Code != http.StatusServiceUnavailable {
			t.Fatalf("scale execute 308 status=%d body=%s", execRec.Code, execRec.Body.String())
		}
		if patchAttempts.Load() != 1 || redirectHits.Load() != 0 {
			t.Fatalf("scale execute 308 patchAttempts=%d redirectHits=%d, want 1/0", patchAttempts.Load(), redirectHits.Load())
		}

		// 3. Eviction Execute through shared typed client: generic 429, PDB 429, and 307 redirect.
		evictPrevRec := doMountedActionHTTP(t, srv.router, http.MethodPost, "/api/resource-actions/core/Pod/evict/preview",
			pkgactions.PreviewRequest{Target: pkgactions.TargetRef{Namespace: "shop", Name: "web-1"}}, connID, nil)
		if evictPrevRec.Code != http.StatusOK {
			t.Fatalf("evict preview status=%d body=%s", evictPrevRec.Code, evictPrevRec.Body.String())
		}
		var evictPrev pkgactions.PreviewResponse
		if err := json.Unmarshal(evictPrevRec.Body.Bytes(), &evictPrev); err != nil {
			t.Fatalf("decode evict preview: %v", err)
		}

		for _, tc := range []struct {
			mode       string
			wantStatus int
			wantCode   pkgactions.ErrorCode
			wantRetry  pkgactions.RetryPolicy
		}{
			{"generic_429_retry_after", http.StatusServiceUnavailable, pkgactions.ErrCodeDispatchUnknown, pkgactions.RetryNone},
			{"pdb_429_retry_after", http.StatusTooManyRequests, pkgactions.ErrCodeTemporarilyUnavailable, pkgactions.RetryLater},
			{"307_redirect", http.StatusServiceUnavailable, pkgactions.ErrCodeDispatchUnknown, pkgactions.RetryNone},
		} {
			modeMu.Lock()
			evictMode = tc.mode
			modeMu.Unlock()
			evictAttempts.Store(0)
			redirectHits.Store(0)
			rec := doMountedActionHTTP(t, srv.router, http.MethodPost, "/api/resource-actions/core/Pod/evict/execute",
				pkgactions.ExecuteRequest{
					ExecutionID: "exec-evict-" + tc.mode,
					Target:      pkgactions.TargetRef{Namespace: "shop", Name: "web-1"},
					FromPreview: &evictPrev.FromPreview,
				}, connID, nil)
			if rec.Code != tc.wantStatus {
				t.Fatalf("evict %s status=%d body=%s, want %d", tc.mode, rec.Code, rec.Body.String(), tc.wantStatus)
			}
			gotErr := decodeD4Error(t, rec)
			if gotErr.Code != tc.wantCode || gotErr.Retry != tc.wantRetry {
				t.Fatalf("evict %s err=%+v, want %q/%q", tc.mode, gotErr, tc.wantCode, tc.wantRetry)
			}
			if evictAttempts.Load() != 1 || redirectHits.Load() != 0 {
				t.Fatalf("evict %s attempts=%d redirectHits=%d, want 1/0", tc.mode, evictAttempts.Load(), redirectHits.Load())
			}
		}

		// 4. Frozen legacy write on the EXACT SAME shared client still retries on 503 + Retry-After.
		modeMu.Lock()
		patchMode = "legacy_retry_then_ok"
		modeMu.Unlock()
		patchAttempts.Store(0)
		legacyRec := doMountedActionHTTP(t, srv.router, http.MethodPost, "/api/workloads/deployments/shop/web/scale",
			map[string]any{"replicas": 5}, connID, nil)
		if legacyRec.Code != http.StatusOK {
			t.Fatalf("legacy scale status=%d body=%s", legacyRec.Code, legacyRec.Body.String())
		}
		if patchAttempts.Load() != 2 {
			t.Fatalf("legacy scale patchAttempts=%d, want 2 (unmarked client-go retry unchanged)", patchAttempts.Load())
		}
	})

	t.Run("auth-enabled impersonation preserves identity and suppresses retries and redirects", func(t *testing.T) {
		t.Cleanup(k8s.SnapshotTestConnection())

		var (
			mu            sync.Mutex
			writeCount    atomic.Int32
			redirectCount atomic.Int32
			gotUser       string
			gotGroup      string
			mode          = "503_retry_after"
		)
		cfg := newInMemoryK8sServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/redirected" {
				redirectCount.Add(1)
				w.WriteHeader(http.StatusOK)
				return
			}
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/shop/deployments/web":
				writeK8sJSON(w, http.StatusOK, nil, mountedDeployment("10", 2))
			case r.Method == http.MethodPatch && r.URL.Path == "/apis/apps/v1/namespaces/shop/deployments/web":
				_, _ = io.ReadAll(r.Body)
				writeCount.Add(1)
				mu.Lock()
				gotUser = r.Header.Get("Impersonate-User")
				gotGroup = r.Header.Get("Impersonate-Group")
				curMode := mode
				mu.Unlock()
				if curMode == "307_redirect" {
					w.Header().Set("Location", "http://apiserver.in-memory/redirected")
					w.WriteHeader(http.StatusTemporaryRedirect)
					return
				}
				writeK8sJSON(w, http.StatusServiceUnavailable, map[string]string{"Retry-After": "1"},
					k8sFailureStatus(503, metav1.StatusReasonServiceUnavailable, "unavailable", nil))
			default:
				t.Errorf("unexpected K8s request: %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusInternalServerError)
			}
		}))

		connID, err := k8s.InstallTestServingConnectionFromConfig("impersonate-cluster", cfg, mountedDiscovery())
		if err != nil {
			t.Fatalf("InstallTestServingConnectionFromConfig: %v", err)
		}

		srv := New(Config{
			DevMode:      true,
			CloudConnect: CloudConnectConfig{CloudTunnelConfigured: true},
		})
		caller := &auth.User{Username: "alice", Groups: []string{"ops"}}

		prevRec := doMountedActionHTTP(t, srv.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview",
			pkgactions.PreviewRequest{Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(`{"replicas":5}`)},
			connID, caller)
		if prevRec.Code != http.StatusOK {
			t.Fatalf("preview status=%d body=%s", prevRec.Code, prevRec.Body.String())
		}
		var prev pkgactions.PreviewResponse
		_ = json.Unmarshal(prevRec.Body.Bytes(), &prev)

		for _, m := range []string{"503_retry_after", "307_redirect"} {
			mu.Lock()
			mode = m
			mu.Unlock()
			writeCount.Store(0)
			redirectCount.Store(0)
			rec := doMountedActionHTTP(t, srv.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute",
				pkgactions.ExecuteRequest{
					ExecutionID: "exec-imp-" + m,
					Target:      pkgactions.TargetRef{Namespace: "shop", Name: "web"},
					Parameters:  json.RawMessage(`{"replicas":5}`),
					FromPreview: &prev.FromPreview,
				}, connID, caller)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("%s status=%d body=%s", m, rec.Code, rec.Body.String())
			}
			if writeCount.Load() != 1 || redirectCount.Load() != 0 {
				t.Fatalf("%s writeCount=%d redirectCount=%d, want 1/0", m, writeCount.Load(), redirectCount.Load())
			}
			mu.Lock()
			u, g := gotUser, gotGroup
			mu.Unlock()
			if u != "alice" || g != "ops" {
				t.Fatalf("%s impersonation headers user=%q group=%q, want alice/ops", m, u, g)
			}
		}
	})

	t.Run("auth-enabled caller bearer token mode preserves token and suppresses retries and redirects", func(t *testing.T) {
		t.Cleanup(k8s.SnapshotTestConnection())
		prevMode := pkgauth.CurrentCredentialMode()
		pkgauth.SetCredentialMode(pkgauth.CredentialsUserToken)
		t.Cleanup(func() { pkgauth.SetCredentialMode(prevMode) })

		var (
			mu             sync.Mutex
			writeCount     atomic.Int32
			redirectCount  atomic.Int32
			gotAuth        string
			gotImpersonate string
			mode           = "429_retry_after"
		)
		cfg := newInMemoryK8sServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/redirected" {
				redirectCount.Add(1)
				w.WriteHeader(http.StatusOK)
				return
			}
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/shop/pods/web-1":
				writeK8sJSON(w, http.StatusOK, nil, mountedEvictablePod())
			case r.Method == http.MethodGet && r.URL.Path == "/apis/policy/v1/namespaces/shop/poddisruptionbudgets":
				writeK8sJSON(w, http.StatusOK, nil, policyv1.PodDisruptionBudgetList{
					TypeMeta: metav1.TypeMeta{APIVersion: "policy/v1", Kind: "PodDisruptionBudgetList"},
				})
			case r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces/shop/pods/web-1/eviction":
				_, _ = io.ReadAll(r.Body)
				writeCount.Add(1)
				mu.Lock()
				gotAuth = r.Header.Get("Authorization")
				gotImpersonate = r.Header.Get("Impersonate-User")
				curMode := mode
				mu.Unlock()
				if curMode == "308_redirect" {
					w.Header().Set("Location", "http://apiserver.in-memory/redirected")
					w.WriteHeader(http.StatusPermanentRedirect)
					return
				}
				writeK8sJSON(w, http.StatusTooManyRequests, map[string]string{"Retry-After": "1"},
					k8sFailureStatus(429, metav1.StatusReasonTooManyRequests, "rate limited", nil))
			default:
				t.Errorf("unexpected K8s request: %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusInternalServerError)
			}
		}))
		cfg.BearerToken = "radar-sa-token-must-not-be-used"

		connID, err := k8s.InstallTestServingConnectionFromConfig("user-token-cluster", cfg, mountedDiscovery())
		if err != nil {
			t.Fatalf("InstallTestServingConnectionFromConfig: %v", err)
		}

		srv := New(Config{
			DevMode:      true,
			CloudConnect: CloudConnectConfig{CloudTunnelConfigured: true},
		})
		caller := &auth.User{Username: "bob", Groups: []string{"dev"}, Token: "caller-jwt-999"}

		prevRec := doMountedActionHTTP(t, srv.router, http.MethodPost, "/api/resource-actions/core/Pod/evict/preview",
			pkgactions.PreviewRequest{Target: pkgactions.TargetRef{Namespace: "shop", Name: "web-1"}}, connID, caller)
		if prevRec.Code != http.StatusOK {
			t.Fatalf("preview status=%d body=%s", prevRec.Code, prevRec.Body.String())
		}
		var prev pkgactions.PreviewResponse
		_ = json.Unmarshal(prevRec.Body.Bytes(), &prev)

		for _, m := range []string{"429_retry_after", "308_redirect"} {
			mu.Lock()
			mode = m
			mu.Unlock()
			writeCount.Store(0)
			redirectCount.Store(0)
			rec := doMountedActionHTTP(t, srv.router, http.MethodPost, "/api/resource-actions/core/Pod/evict/execute",
				pkgactions.ExecuteRequest{
					ExecutionID: "exec-tok-" + m,
					Target:      pkgactions.TargetRef{Namespace: "shop", Name: "web-1"},
					FromPreview: &prev.FromPreview,
				}, connID, caller)
			if rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("%s status=%d body=%s", m, rec.Code, rec.Body.String())
			}
			if writeCount.Load() != 1 || redirectCount.Load() != 0 {
				t.Fatalf("%s writeCount=%d redirectCount=%d, want 1/0", m, writeCount.Load(), redirectCount.Load())
			}
			mu.Lock()
			a, imp := gotAuth, gotImpersonate
			mu.Unlock()
			if a != "Bearer caller-jwt-999" || imp != "" {
				t.Fatalf("%s headers auth=%q impersonate=%q, want Bearer caller-jwt-999 / empty", m, a, imp)
			}
		}
	})

	t.Run("pinned connection seam stays bound to admitted cluster even if active connection switches mid-flight", func(t *testing.T) {
		t.Cleanup(k8s.SnapshotTestConnection())

		var clusterAWrites, clusterBWrites atomic.Int32
		var switchArmed atomic.Bool
		var cfgB atomic.Pointer[rest.Config]

		cfgA := newInMemoryK8sServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/shop/deployments/web":
				writeK8sJSON(w, http.StatusOK, nil, mountedDeployment("10", 2))
				// Simulate a cluster switch happening after admission during Execute's Prepare read.
				if switchArmed.CompareAndSwap(true, false) {
					if nextCfg := cfgB.Load(); nextCfg != nil {
						_, _ = k8s.InstallTestServingConnectionFromConfig("cluster-b", nextCfg, mountedDiscovery())
					}
				}
			case r.Method == http.MethodPatch && r.URL.Path == "/apis/apps/v1/namespaces/shop/deployments/web":
				_, _ = io.ReadAll(r.Body)
				clusterAWrites.Add(1)
				writeK8sJSON(w, http.StatusServiceUnavailable, map[string]string{"Retry-After": "1"},
					k8sFailureStatus(503, metav1.StatusReasonServiceUnavailable, "cluster A unavailable", nil))
			default:
				t.Errorf("unexpected cluster A request: %s %s", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusInternalServerError)
			}
		}))

		cfgB.Store(newInMemoryK8sServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPatch {
				clusterBWrites.Add(1)
			}
			writeK8sJSON(w, http.StatusOK, nil, mountedDeployment("99", 5))
		})))

		connIDA, err := k8s.InstallTestServingConnectionFromConfig("cluster-a", cfgA, mountedDiscovery())
		if err != nil {
			t.Fatalf("InstallTestServingConnectionFromConfig A: %v", err)
		}

		srv := New(Config{DevMode: true})

		prevRec := doMountedActionHTTP(t, srv.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/preview",
			pkgactions.PreviewRequest{Target: pkgactions.TargetRef{Namespace: "shop", Name: "web"}, Parameters: json.RawMessage(`{"replicas":5}`)},
			connIDA, nil)
		if prevRec.Code != http.StatusOK {
			t.Fatalf("preview status=%d body=%s", prevRec.Code, prevRec.Body.String())
		}
		var prev pkgactions.PreviewResponse
		_ = json.Unmarshal(prevRec.Body.Bytes(), &prev)

		// Arm the mid-flight switch to cluster B on Execute's Prepare GET.
		switchArmed.Store(true)
		rec := doMountedActionHTTP(t, srv.router, http.MethodPost, "/api/resource-actions/apps/Deployment/scale/execute",
			pkgactions.ExecuteRequest{
				ExecutionID: "exec-pin-cluster-a",
				Target:      pkgactions.TargetRef{Namespace: "shop", Name: "web"},
				Parameters:  json.RawMessage(`{"replicas":5}`),
				FromPreview: &prev.FromPreview,
			}, connIDA, nil)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("execute status=%d body=%s", rec.Code, rec.Body.String())
		}
		if clusterAWrites.Load() != 1 || clusterBWrites.Load() != 0 {
			t.Fatalf("clusterAWrites=%d clusterBWrites=%d, want 1/0", clusterAWrites.Load(), clusterBWrites.Load())
		}
	})
}
