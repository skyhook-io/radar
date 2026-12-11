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

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	pkgactions "github.com/skyhook-io/radar/pkg/resourceactions"
)

// pipeListener serves real HTTP/1.1 over net.Pipe so rest.Config.Dial survives
// CopyConfig, ImpersonatedConfig, and AnonymousClientConfig without binding sockets.
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}
func (l *pipeListener) Close() error   { l.once.Do(func() { close(l.closed) }); return nil }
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
	ln := &pipeListener{conns: make(chan net.Conn, 16), closed: make(chan struct{})}
	srv := &http.Server{Handler: handler}
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			t.Errorf("in-memory HTTP server error: %v", err)
		}
	}()
	t.Cleanup(func() { _ = srv.Close(); _ = ln.Close() })
	return &rest.Config{QPS: -1, Host: "http://apiserver.in-memory", Dial: ln.DialContext}
}

func mountedActionsDiscovery() *fakediscovery.FakeDiscovery {
	d := appsDiscovery()
	d.Resources = append(d.Resources, &metav1.APIResourceList{
		GroupVersion: "v1",
		APIResources: []metav1.APIResource{
			{Name: "nodes", Kind: "Node", Namespaced: false, Verbs: metav1.Verbs{"get", "list", "patch"}},
			{Name: "pods", Kind: "Pod", Namespaced: true, Verbs: metav1.Verbs{"get", "list"}},
			{Name: "pods/eviction", Kind: "Eviction", Namespaced: true, Verbs: metav1.Verbs{"create"}},
		},
	})
	return d
}

type mountedDispatchStub struct {
	mu            sync.Mutex
	writeMode     string
	deployRV      string
	onDeployGet   func()
	lastReadUA    string
	lastWriteUA   string
	lastAuth      string
	lastImpUser   string
	lastImpGroup  string
	writeCount    atomic.Int32
	redirectCount atomic.Int32
}

func (s *mountedDispatchStub) setMode(mode string) {
	s.mu.Lock()
	s.writeMode = mode
	s.deployRV = "10"
	s.mu.Unlock()
	s.writeCount.Store(0)
	s.redirectCount.Store(0)
}

func (s *mountedDispatchStub) headers() (authHdr, impUser, impGroup, readUA, writeUA string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastAuth, s.lastImpUser, s.lastImpGroup, s.lastReadUA, s.lastWriteUA
}

func (s *mountedDispatchStub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	writeJSON := func(status int, retryAfter string, body any) {
		w.Header().Set("Content-Type", "application/json")
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(status)
		if body != nil {
			_ = json.NewEncoder(w).Encode(body)
		}
	}
	failStatus := func(code int32, reason metav1.StatusReason, details *metav1.StatusDetails) metav1.Status {
		return metav1.Status{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
			Status:   metav1.StatusFailure, Code: code, Reason: reason, Message: "fault", Details: details,
		}
	}
	depObj := func(rv string, replicas int64) map[string]any {
		return map[string]any{
			"apiVersion": "apps/v1", "kind": "Deployment",
			"metadata": map[string]any{"name": "web", "namespace": "shop", "uid": "dep-uid-1", "resourceVersion": rv, "generation": int64(2)},
			"spec":     map[string]any{"replicas": replicas},
		}
	}
	nodeObj := func(rv string, unschedulable bool) map[string]any {
		spec := map[string]any{}
		if unschedulable {
			spec["unschedulable"] = true
		}
		return map[string]any{
			"apiVersion": "v1", "kind": "Node",
			"metadata": map[string]any{"name": "worker-1", "uid": "node-uid-1", "resourceVersion": rv, "generation": int64(1)},
			"spec":     spec,
		}
	}

	if r.URL.Path == "/redirected" {
		s.redirectCount.Add(1)
		writeJSON(http.StatusOK, "", depObj("99", 5))
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/apis/apps/v1/namespaces/shop/deployments/web":
		s.mu.Lock()
		s.lastReadUA = r.Header.Get("User-Agent")
		rv := s.deployRV
		if rv == "" {
			rv = "10"
		}
		s.mu.Unlock()
		writeJSON(http.StatusOK, "", depObj(rv, 2))
		if s.onDeployGet != nil {
			s.onDeployGet()
		}
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/nodes/worker-1":
		s.mu.Lock()
		s.lastReadUA = r.Header.Get("User-Agent")
		s.mu.Unlock()
		writeJSON(http.StatusOK, "", nodeObj("31", false))
	case r.Method == http.MethodGet && r.URL.Path == "/api/v1/namespaces/shop/pods/web-1":
		s.mu.Lock()
		s.lastReadUA = r.Header.Get("User-Agent")
		s.mu.Unlock()
		isCtrl := true
		writeJSON(http.StatusOK, "", corev1.Pod{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
			ObjectMeta: metav1.ObjectMeta{
				Name: "web-1", Namespace: "shop", UID: "pod-uid-1", ResourceVersion: "21",
				OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: "web-rs", UID: "rs-uid-1", Controller: &isCtrl}},
			},
			Spec: corev1.PodSpec{NodeName: "node-1"}, Status: corev1.PodStatus{Phase: corev1.PodRunning},
		})
	case r.Method == http.MethodGet && r.URL.Path == "/apis/policy/v1/namespaces/shop/poddisruptionbudgets":
		writeJSON(http.StatusOK, "", policyv1.PodDisruptionBudgetList{TypeMeta: metav1.TypeMeta{APIVersion: "policy/v1", Kind: "PodDisruptionBudgetList"}})
	case (r.Method == http.MethodPatch && r.URL.Path == "/apis/apps/v1/namespaces/shop/deployments/web") ||
		(r.Method == http.MethodPatch && r.URL.Path == "/api/v1/nodes/worker-1") ||
		(r.Method == http.MethodPost && r.URL.Path == "/api/v1/namespaces/shop/pods/web-1/eviction"):
		_, _ = io.ReadAll(r.Body)
		n := s.writeCount.Add(1)
		s.mu.Lock()
		s.lastAuth = r.Header.Get("Authorization")
		s.lastImpUser = r.Header.Get("Impersonate-User")
		s.lastImpGroup = r.Header.Get("Impersonate-Group")
		s.lastWriteUA = r.Header.Get("User-Agent")
		mode := s.writeMode
		s.mu.Unlock()
		pdbCause := &metav1.StatusDetails{Causes: []metav1.StatusCause{{Type: policyv1.DisruptionBudgetCause, Message: "budget blocked"}}}
		switch mode {
		case "503_retry_after":
			writeJSON(http.StatusServiceUnavailable, "1", failStatus(503, metav1.StatusReasonServiceUnavailable, nil))
		case "429_retry_after":
			writeJSON(http.StatusTooManyRequests, "1", failStatus(429, metav1.StatusReasonTooManyRequests, nil))
		case "pdb_429_retry_after":
			writeJSON(http.StatusTooManyRequests, "1", failStatus(429, metav1.StatusReasonTooManyRequests, pdbCause))
		case "307_redirect":
			w.Header().Set("Location", "http://apiserver.in-memory/redirected")
			w.WriteHeader(http.StatusTemporaryRedirect)
		case "308_redirect":
			w.Header().Set("Location", "http://apiserver.in-memory/redirected")
			w.WriteHeader(http.StatusPermanentRedirect)
		case "unexpected_409_moved_rv":
			s.mu.Lock()
			s.deployRV = "11"
			s.mu.Unlock()
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, "gateway conflict")
		case "unexpected_403_plain_text":
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "proxy forbidden")
		case "legacy_retry_then_ok":
			if n == 1 {
				writeJSON(http.StatusServiceUnavailable, "0", failStatus(503, metav1.StatusReasonServiceUnavailable, nil))
				return
			}
			if r.URL.Path == "/api/v1/nodes/worker-1" {
				writeJSON(http.StatusOK, "", nodeObj("32", true))
				return
			}
			writeJSON(http.StatusOK, "", depObj("12", 5))
		default:
			if r.URL.Path == "/api/v1/nodes/worker-1" {
				writeJSON(http.StatusOK, "", nodeObj("32", true))
				return
			}
			writeJSON(http.StatusOK, "", depObj("12", 5))
		}
	default:
		w.WriteHeader(http.StatusInternalServerError)
	}
}

func doMountedHTTP(t *testing.T, handler http.Handler, path string, body any, connID string, user *auth.User) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(body); err != nil {
		t.Fatalf("encode body: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+path, &buf)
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

func previewMountedAction(t *testing.T, handler http.Handler, actionPath string, target pkgactions.TargetRef, params json.RawMessage, connID string, user *auth.User) pkgactions.FromPreview {
	t.Helper()
	rec := doMountedHTTP(t, handler, "/api/resource-actions/"+actionPath+"/preview", pkgactions.PreviewRequest{Target: target, Parameters: params}, connID, user)
	if rec.Code != http.StatusOK {
		t.Fatalf("%s preview status=%d body=%s", actionPath, rec.Code, rec.Body.String())
	}
	var prev pkgactions.PreviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &prev); err != nil {
		t.Fatalf("decode %s preview: %v", actionPath, err)
	}
	return prev.FromPreview
}

func TestMountedResourceActionsDispatchSafetyProductionClientPaths(t *testing.T) {
	scaleTarget := pkgactions.TargetRef{Namespace: "shop", Name: "web"}
	scaleParams := json.RawMessage(`{"replicas":5}`)
	nodeTarget := pkgactions.TargetRef{Name: "worker-1"}
	podTarget := pkgactions.TargetRef{Namespace: "shop", Name: "web-1"}

	t.Run("auth-disabled shared client enforces single write and leaves legacy writes unchanged", func(t *testing.T) {
		t.Cleanup(k8s.SnapshotTestConnection())
		stub := &mountedDispatchStub{}
		connID, err := k8s.InstallTestServingConnectionFromConfig("local-shared", newInMemoryK8sServer(t, stub), mountedActionsDiscovery())
		if err != nil {
			t.Fatalf("InstallTestServingConnectionFromConfig: %v", err)
		}
		srv := New(Config{DevMode: true})
		scaleFP := previewMountedAction(t, srv.router, "apps/Deployment/scale", scaleTarget, scaleParams, connID, nil)
		nodeFP := previewMountedAction(t, srv.router, "core/Node/cordon", nodeTarget, nil, connID, nil)
		evictFP := previewMountedAction(t, srv.router, "core/Pod/evict", podTarget, nil, connID, nil)

		for _, tc := range []struct {
			actionPath string
			target     pkgactions.TargetRef
			params     json.RawMessage
			fp         pkgactions.FromPreview
			mode       string
			wantStatus int
			wantCode   pkgactions.ErrorCode
			wantRetry  pkgactions.RetryPolicy
		}{
			{"apps/Deployment/scale", scaleTarget, scaleParams, scaleFP, "503_retry_after", http.StatusServiceUnavailable, pkgactions.ErrCodeDispatchUnknown, pkgactions.RetryNone},
			{"apps/Deployment/scale", scaleTarget, scaleParams, scaleFP, "308_redirect", http.StatusServiceUnavailable, pkgactions.ErrCodeDispatchUnknown, pkgactions.RetryNone},
			{"apps/Deployment/scale", scaleTarget, scaleParams, scaleFP, "unexpected_409_moved_rv", http.StatusServiceUnavailable, pkgactions.ErrCodeDispatchUnknown, pkgactions.RetryNone},
			{"apps/Deployment/scale", scaleTarget, scaleParams, scaleFP, "unexpected_403_plain_text", http.StatusServiceUnavailable, pkgactions.ErrCodeDispatchUnknown, pkgactions.RetryNone},
			{"core/Node/cordon", nodeTarget, nil, nodeFP, "503_retry_after", http.StatusServiceUnavailable, pkgactions.ErrCodeDispatchUnknown, pkgactions.RetryNone},
			{"core/Node/cordon", nodeTarget, nil, nodeFP, "308_redirect", http.StatusServiceUnavailable, pkgactions.ErrCodeDispatchUnknown, pkgactions.RetryNone},
			{"core/Pod/evict", podTarget, nil, evictFP, "429_retry_after", http.StatusServiceUnavailable, pkgactions.ErrCodeDispatchUnknown, pkgactions.RetryNone},
			{"core/Pod/evict", podTarget, nil, evictFP, "pdb_429_retry_after", http.StatusTooManyRequests, pkgactions.ErrCodeTemporarilyUnavailable, pkgactions.RetryLater},
			{"core/Pod/evict", podTarget, nil, evictFP, "307_redirect", http.StatusServiceUnavailable, pkgactions.ErrCodeDispatchUnknown, pkgactions.RetryNone},
		} {
			stub.setMode(tc.mode)
			rec := doMountedHTTP(t, srv.router, "/api/resource-actions/"+tc.actionPath+"/execute", pkgactions.ExecuteRequest{
				ExecutionID: "exec-shared-" + tc.mode, Target: tc.target, Parameters: tc.params, FromPreview: &tc.fp,
			}, connID, nil)
			if rec.Code != tc.wantStatus {
				t.Fatalf("%s %s status=%d body=%s", tc.actionPath, tc.mode, rec.Code, rec.Body.String())
			}
			if got := decodeD4Error(t, rec); got.Code != tc.wantCode || got.Retry != tc.wantRetry {
				t.Fatalf("%s %s err=%+v, want %q/%q", tc.actionPath, tc.mode, got, tc.wantCode, tc.wantRetry)
			} else if tc.wantCode == pkgactions.ErrCodeDispatchUnknown && got.Dispatch != pkgactions.DispatchUnknown {
				t.Fatalf("%s %s dispatch=%q, want unknown", tc.actionPath, tc.mode, got.Dispatch)
			}
			if stub.writeCount.Load() != 1 || stub.redirectCount.Load() != 0 {
				t.Fatalf("%s %s writes=%d redirects=%d, want 1/0", tc.actionPath, tc.mode, stub.writeCount.Load(), stub.redirectCount.Load())
			}
		}

		// Frozen legacy writes on the same shared client still retry on 503 + Retry-After.
		stub.setMode("legacy_retry_then_ok")
		legacyRec := doMountedHTTP(t, srv.router, "/api/workloads/deployments/shop/web/scale", map[string]any{"replicas": 5}, connID, nil)
		if legacyRec.Code != http.StatusOK || stub.writeCount.Load() != 2 {
			t.Fatalf("legacy scale status=%d writes=%d body=%s, want 200/2", legacyRec.Code, stub.writeCount.Load(), legacyRec.Body.String())
		}
		stub.setMode("legacy_retry_then_ok")
		legacyNodeRec := doMountedHTTP(t, srv.router, "/api/nodes/worker-1/cordon", map[string]any{}, connID, nil)
		if legacyNodeRec.Code != http.StatusOK || stub.writeCount.Load() != 2 {
			t.Fatalf("legacy cordon status=%d writes=%d body=%s, want 200/2", legacyNodeRec.Code, stub.writeCount.Load(), legacyNodeRec.Body.String())
		}
	})

	t.Run("auth-enabled impersonation and caller bearer token preserve identity and enforce single write", func(t *testing.T) {
		for _, tc := range []struct {
			name         string
			credMode     pkgauth.CredentialMode
			saToken      string
			userAgent    string
			caller       *auth.User
			actionPath   string
			target       pkgactions.TargetRef
			params       json.RawMessage
			modes        []string
			wantAuth     string
			wantImpUser  string
			wantImpGroup string
		}{
			{
				name: "impersonation_dynamic", credMode: pkgauth.CredentialsImpersonate,
				caller: &auth.User{Username: "alice", Groups: []string{"ops"}}, actionPath: "apps/Deployment/scale",
				target: scaleTarget, params: scaleParams, modes: []string{"503_retry_after", "307_redirect"},
				wantImpUser: "alice", wantImpGroup: "ops",
			},
			{
				name: "impersonation_dynamic_node_cordon", credMode: pkgauth.CredentialsImpersonate,
				caller: &auth.User{Username: "alice", Groups: []string{"ops"}}, actionPath: "core/Node/cordon",
				target: nodeTarget, modes: []string{"503_retry_after", "307_redirect"},
				wantImpUser: "alice", wantImpGroup: "ops",
			},
			{
				name: "caller_bearer_token_typed", credMode: pkgauth.CredentialsUserToken, saToken: "radar-sa-token-must-not-be-used",
				caller: &auth.User{Username: "bob", Groups: []string{"dev"}, Token: "caller-jwt-999"}, actionPath: "core/Pod/evict",
				target: podTarget, modes: []string{"429_retry_after", "308_redirect"},
				wantAuth: "Bearer caller-jwt-999",
			},
			{
				name: "impersonation_custom_user_agent", credMode: pkgauth.CredentialsImpersonate, userAgent: "radar-custom-ua/1.0",
				caller: &auth.User{Username: "alice", Groups: []string{"ops"}}, actionPath: "apps/Deployment/scale",
				target: scaleTarget, params: scaleParams, modes: []string{"503_retry_after"},
				wantImpUser: "alice", wantImpGroup: "ops",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Cleanup(k8s.SnapshotTestConnection())
				prevMode := pkgauth.CurrentCredentialMode()
				pkgauth.SetCredentialMode(tc.credMode)
				t.Cleanup(func() { pkgauth.SetCredentialMode(prevMode) })

				stub := &mountedDispatchStub{}
				cfg := newInMemoryK8sServer(t, stub)
				cfg.BearerToken = tc.saToken
				cfg.UserAgent = tc.userAgent
				connID, err := k8s.InstallTestServingConnectionFromConfig(tc.name, cfg, mountedActionsDiscovery())
				if err != nil {
					t.Fatalf("InstallTestServingConnectionFromConfig: %v", err)
				}
				srv := New(Config{DevMode: true, CloudConnect: CloudConnectConfig{CloudTunnelConfigured: true}})
				wantUA := tc.userAgent
				if wantUA == "" {
					wantUA = rest.DefaultKubernetesUserAgent()
				}
				fp := previewMountedAction(t, srv.router, tc.actionPath, tc.target, tc.params, connID, tc.caller)
				if _, _, _, gotReadUA, _ := stub.headers(); gotReadUA != wantUA {
					t.Fatalf("preview read User-Agent=%q, want %q", gotReadUA, wantUA)
				}

				for _, mode := range tc.modes {
					stub.setMode(mode)
					rec := doMountedHTTP(t, srv.router, "/api/resource-actions/"+tc.actionPath+"/execute", pkgactions.ExecuteRequest{
						ExecutionID: "exec-auth-" + mode, Target: tc.target, Parameters: tc.params, FromPreview: &fp,
					}, connID, tc.caller)
					if rec.Code != http.StatusServiceUnavailable {
						t.Fatalf("%s status=%d body=%s", mode, rec.Code, rec.Body.String())
					}
					if got := decodeD4Error(t, rec); got.Code != pkgactions.ErrCodeDispatchUnknown || got.Retry != pkgactions.RetryNone || got.Dispatch != pkgactions.DispatchUnknown {
						t.Fatalf("%s err=%+v, want dispatch_unknown/none/unknown", mode, got)
					}
					if stub.writeCount.Load() != 1 || stub.redirectCount.Load() != 0 {
						t.Fatalf("%s writes=%d redirects=%d, want 1/0", mode, stub.writeCount.Load(), stub.redirectCount.Load())
					}
					gotAuth, gotUser, gotGroup, gotReadUA, gotWriteUA := stub.headers()
					if gotAuth != tc.wantAuth || gotUser != tc.wantImpUser || gotGroup != tc.wantImpGroup {
						t.Fatalf("%s headers auth=%q user=%q group=%q, want %q/%q/%q", mode, gotAuth, gotUser, gotGroup, tc.wantAuth, tc.wantImpUser, tc.wantImpGroup)
					}
					if gotReadUA != wantUA || gotWriteUA != wantUA {
						t.Fatalf("%s User-Agent read=%q write=%q, want %q", mode, gotReadUA, gotWriteUA, wantUA)
					}
				}
			})
		}
	})

	t.Run("pinned connection stays bound to admitted cluster across mid-flight switch", func(t *testing.T) {
		t.Cleanup(k8s.SnapshotTestConnection())
		var switchArmed atomic.Bool
		stubB := &mountedDispatchStub{}
		cfgB := newInMemoryK8sServer(t, stubB)
		stubA := &mountedDispatchStub{
			writeMode: "503_retry_after",
			onDeployGet: func() {
				if switchArmed.CompareAndSwap(true, false) {
					_, _ = k8s.InstallTestServingConnectionFromConfig("cluster-b", cfgB, appsDiscovery())
				}
			},
		}
		connIDA, err := k8s.InstallTestServingConnectionFromConfig("cluster-a", newInMemoryK8sServer(t, stubA), appsDiscovery())
		if err != nil {
			t.Fatalf("InstallTestServingConnectionFromConfig A: %v", err)
		}
		srv := New(Config{DevMode: true})
		fp := previewMountedAction(t, srv.router, "apps/Deployment/scale", scaleTarget, scaleParams, connIDA, nil)

		switchArmed.Store(true)
		rec := doMountedHTTP(t, srv.router, "/api/resource-actions/apps/Deployment/scale/execute", pkgactions.ExecuteRequest{
			ExecutionID: "exec-pin-cluster-a", Target: scaleTarget, Parameters: scaleParams, FromPreview: &fp,
		}, connIDA, nil)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		if stubA.writeCount.Load() != 1 || stubB.writeCount.Load() != 0 {
			t.Fatalf("clusterA=%d clusterB=%d, want 1/0", stubA.writeCount.Load(), stubB.writeCount.Load())
		}
	})
}
