package server

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/cloud"
	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

func nodeDebugTestRouter(t *testing.T, s *Server, handler http.HandlerFunc) http.Handler {
	t.Helper()
	api := httptest.NewServer(handler)
	t.Cleanup(api.Close)
	config := &rest.Config{Host: api.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
	t.Cleanup(k8s.SnapshotTestConnection())
	k8s.SetTestConfig(config)
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	k8s.SetTestClient(client)
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
	router := chi.NewRouter()
	router.Post("/nodes/{name}/debug", s.handleNodeDebug)
	router.Get("/pods/{namespace}/{name}/exec", s.execWrite(s.handlePodExec))
	router.Delete("/nodes/{name}/debug", s.handleNodeDebugCleanup)
	return router
}

func TestNodeDebugResponseUID(t *testing.T) {
	router := nodeDebugTestRouter(t, localServer(), func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method {
		case http.MethodPost:
			var pod corev1.Pod
			if err := json.NewDecoder(r.Body).Decode(&pod); err != nil {
				t.Error(err)
			}
			pod.UID = "actual-created-uid"
			json.NewEncoder(w).Encode(pod)
		case http.MethodGet:
			json.NewEncoder(w).Encode(corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodRunning}})
		default:
			t.Errorf("unexpected method %s", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	})
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/nodes/node-a/debug", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("response: %d %s", response.Code, response.Body)
	}
	var result NodeDebugResponse
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if result.UID != "actual-created-uid" || result.Status != "running" {
		t.Fatalf("result: %+v", result)
	}
}

func TestNodeDebugNeedsSignInWhenShared(t *testing.T) {
	for _, tc := range signInCases() {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			previousLog := log.Writer()
			log.SetOutput(&logs)
			defer log.SetOutput(previousLog)
			creates, deletes := 0, 0
			router := nodeDebugTestRouter(t, tc.server, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method {
				case http.MethodPost:
					creates++
				case http.MethodDelete:
					deletes++
				}
				json.NewEncoder(w).Encode(corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodRunning}})
			})
			create := httptest.NewRecorder()
			router.ServeHTTP(create, httptest.NewRequest(http.MethodPost, "/nodes/node-a/debug", nil))
			if tc.refused {
				if create.Code != http.StatusForbidden || !strings.Contains(create.Body.String(), `"error_code":"sign_in_required"`) || creates != 0 {
					t.Fatalf("create = %d %s, creates = %d", create.Code, create.Body, creates)
				}
				if !strings.Contains(logs.String(), `action="debug_node"`) || !strings.Contains(logs.String(), `name="node-a"`) || !strings.Contains(logs.String(), `outcome="denied"`) {
					t.Fatalf("audit = %s", logs.String())
				}
			} else if create.Code != http.StatusOK || creates != 1 {
				t.Fatalf("create = %d %s, creates = %d", create.Code, create.Body, creates)
			}
			cleanup := httptest.NewRecorder()
			router.ServeHTTP(cleanup, httptest.NewRequest(http.MethodDelete, "/nodes/node-a/debug?namespace=default&podName=pod-a&uid=fdde0bca-d4df-4263-bf04-88ce73cc90c1", nil))
			if cleanup.Code != http.StatusOK || deletes != 1 {
				t.Fatalf("cleanup = %d %s, deletes = %d", cleanup.Code, cleanup.Body, deletes)
			}
		})
	}
}

func TestCapabilitiesOfferNodeDebugOnlyWhereItCanRun(t *testing.T) {
	for _, tc := range signInCases() {
		t.Run(tc.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			tc.server.handleCapabilities(response, httptest.NewRequest(http.MethodGet, "/api/capabilities", nil))
			var caps k8s.Capabilities
			if err := json.Unmarshal(response.Body.Bytes(), &caps); err != nil {
				t.Fatal(err)
			}
			if refused := caps.NodeDebug != nil && !*caps.NodeDebug; refused != tc.refused {
				t.Fatalf("nodeDebug = %v, want refused %v", caps.NodeDebug, tc.refused)
			}
		})
	}
}

func TestNodeDebugCloudOwner(t *testing.T) {
	s := &Server{authConfig: auth.Config{Mode: "proxy"}}
	for _, tc := range []struct {
		name, mode        string
		groups, hubGroups []string
		allowed           bool
	}{
		{"owner", "true", []string{"radar:owner"}, nil, true},
		{"member", "true", []string{"radar:member"}, nil, false},
		{"viewer", "true", []string{"radar:viewer"}, nil, false},
		{"missing role", "true", nil, nil, false},
		{"user token owner", "true", []string{"developers"}, []string{"radar:owner"}, true},
		{"user token member", "true", []string{"radar:owner"}, []string{"radar:member"}, false},
		{"standalone matching group", "false", []string{"radar:member"}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("RADAR_CLOUD_MODE", tc.mode)
			user := &auth.User{Username: "tester", Groups: tc.groups, HubGroups: tc.hubGroups}
			wantUser, wantBearer := user.Username, ""
			if tc.hubGroups != nil {
				previous := pkgauth.CurrentCredentialMode()
				pkgauth.SetCredentialMode(pkgauth.CredentialsUserToken)
				t.Cleanup(func() { pkgauth.SetCredentialMode(previous) })
				user.Token = "test-token"
				wantUser, wantBearer = "", "Bearer test-token"
			}
			ctx := auth.ContextWithUser(t.Context(), user)
			creates, deletes := 0, 0
			router := nodeDebugTestRouter(t, s, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if strings.HasPrefix(r.URL.Path, "/apis/authorization.k8s.io/") {
					w.Write([]byte(`{"status":{"allowed":true}}`))
					return
				}
				switch r.Method {
				case http.MethodDelete:
					deletes++
				case http.MethodPost:
					creates++
					if r.Header.Get("Impersonate-User") != wantUser || r.Header.Get("Authorization") != wantBearer {
						t.Error("debug Pod creation did not use the caller's credentials")
					}
				}
				json.NewEncoder(w).Encode(corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodRunning}})
			})
			response := httptest.NewRecorder()
			s.handleCapabilities(response, httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/capabilities", nil))
			var caps k8s.Capabilities
			if err := json.Unmarshal(response.Body.Bytes(), &caps); err != nil {
				t.Fatal(err)
			}
			if shell := caps.NodeDebug == nil || *caps.NodeDebug; !caps.Exec || shell != tc.allowed {
				t.Fatalf("exec = %v, node shell = %v, want true and %v", caps.Exec, shell, tc.allowed)
			}

			var logs bytes.Buffer
			previousLog := log.Writer()
			log.SetOutput(&logs)
			defer log.SetOutput(previousLog)
			create := httptest.NewRecorder()
			router.ServeHTTP(create, httptest.NewRequestWithContext(ctx, http.MethodPost, "/nodes/node-a/debug", nil))
			if tc.allowed {
				if create.Code != http.StatusOK || creates != 1 {
					t.Fatalf("create = %d %s, creates = %d", create.Code, create.Body, creates)
				}
			} else if create.Code != http.StatusForbidden || !strings.Contains(create.Body.String(), auth.ErrCodeCloudRoleInsufficient) || creates != 0 {
				t.Fatalf("create = %d %s, creates = %d", create.Code, create.Body, creates)
			} else if !strings.Contains(logs.String(), `action="debug_node"`) || !strings.Contains(logs.String(), `outcome="denied"`) {
				t.Fatalf("missing denial audit: %s", logs.String())
			}
			// Allowed requests reach the WebSocket handshake, which rejects a plain GET.
			for _, pod := range []string{"default/radar-node-debug-node-a-1800000000", "default/web", "default/radar-node-debug-app-0", "shop/radar-node-debug-node-a-1800000000"} {
				terminal := httptest.NewRecorder()
				router.ServeHTTP(terminal, httptest.NewRequestWithContext(ctx, http.MethodGet, "/pods/"+pod+"/exec", nil))
				if pod == "default/radar-node-debug-node-a-1800000000" && !tc.allowed {
					if terminal.Code != http.StatusForbidden || !strings.Contains(terminal.Body.String(), auth.ErrCodeCloudRoleInsufficient) {
						t.Fatalf("terminal %s = %d %s", pod, terminal.Code, terminal.Body)
					}
				} else if terminal.Code != http.StatusBadRequest {
					t.Fatalf("expected WebSocket handshake for %s, got %d %s", pod, terminal.Code, terminal.Body)
				}
			}
			cleanup := httptest.NewRecorder()
			router.ServeHTTP(cleanup, httptest.NewRequestWithContext(ctx, http.MethodDelete, "/nodes/node-a/debug?namespace=default&podName=pod-a&uid=fdde0bca-d4df-4263-bf04-88ce73cc90c1", nil))
			if cleanup.Code != http.StatusOK || deletes != 1 {
				t.Fatalf("cleanup = %d %s, deletes = %d", cleanup.Code, cleanup.Body, deletes)
			}
		})
	}
}

func TestNodeDebugPodCloudMemberAccess(t *testing.T) {
	t.Setenv("RADAR_CLOUD_MODE", "true")
	s := New(Config{DevMode: true, ListenAddress: "127.0.0.1", AuthConfig: auth.Config{Mode: "proxy"}})
	t.Cleanup(s.Stop)
	nodeDebugTestRouter(t, s, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected Kubernetes call: %s", r.URL.Path)
		w.WriteHeader(http.StatusForbidden)
	})
	handler := cloud.AuthenticatedTunnelHandler(s.Handler())
	for _, route := range []string{"GET exec", "GET files", "GET files/download", "GET file", "POST files/save", "POST debug", "POST debug/stop", "GET debug-access"} {
		t.Run(route, func(t *testing.T) {
			method, path, _ := strings.Cut(route, " ")
			req := httptest.NewRequest(method, "/api/pods/default/radar-node-debug-worker-1800000000/"+path, nil)
			req.Header.Set("X-Forwarded-User", "tester")
			req.Header.Set("X-Forwarded-Groups", "radar:member")
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if path == "debug-access" {
				if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state":"unavailable"`) {
					t.Fatalf("access = %d %s", rec.Code, rec.Body)
				}
			} else if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), auth.ErrCodeCloudRoleInsufficient) {
				t.Fatalf("got %d %s", rec.Code, rec.Body)
			}
		})
	}
}

func TestNodeDebugCloudOwnerStillNeedsKubernetesAccess(t *testing.T) {
	t.Setenv("RADAR_CLOUD_MODE", "true")
	router := nodeDebugTestRouter(t, &Server{authConfig: auth.Config{Mode: "proxy"}}, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Forbidden","message":"Pod denied by admission","code":403}`))
	})
	ctx := auth.ContextWithUser(t.Context(), &auth.User{Username: "tester", Groups: []string{"radar:owner"}})
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodPost, "/nodes/node-a/debug", nil))
	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "Pod denied by admission") {
		t.Fatalf("create = %d %s", response.Code, response.Body)
	}
}

func TestNodeDebugCleanupIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, query    string
		upstream, want int
	}{
		{"exact pod", "namespace=default&podName=pod-a&uid=fdde0bca-d4df-4263-bf04-88ce73cc90c1", 200, 200},
		{"already gone", "namespace=default&podName=pod-a&uid=fdde0bca-d4df-4263-bf04-88ce73cc90c1", 404, 200},
		{"UID conflict", "namespace=default&podName=pod-a&uid=fdde0bca-d4df-4263-bf04-88ce73cc90c1", 409, 409},
		{"forbidden", "namespace=default&podName=pod-a&uid=fdde0bca-d4df-4263-bf04-88ce73cc90c1", 403, 403},
		{"missing all", "", 0, 400},
		{"missing namespace", "podName=pod-a&uid=fdde0bca-d4df-4263-bf04-88ce73cc90c1", 0, 400},
		{"missing name", "namespace=default&uid=fdde0bca-d4df-4263-bf04-88ce73cc90c1", 0, 400},
		{"missing UID", "namespace=default&podName=pod-a", 0, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			router := nodeDebugTestRouter(t, localServer(), func(w http.ResponseWriter, r *http.Request) {
				requests++
				if r.Method != http.MethodDelete || r.URL.Path != "/api/v1/namespaces/default/pods/pod-a" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
				}
				var options metav1.DeleteOptions
				if err := json.NewDecoder(r.Body).Decode(&options); err != nil {
					t.Error(err)
				}
				if options.Preconditions == nil || options.Preconditions.UID == nil || *options.Preconditions.UID != "fdde0bca-d4df-4263-bf04-88ce73cc90c1" {
					t.Errorf("missing precondition: %+v", options)
				}
				reason := map[int]metav1.StatusReason{404: metav1.StatusReasonNotFound, 409: metav1.StatusReasonConflict, 403: metav1.StatusReasonForbidden}[tc.upstream]
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.upstream)
				json.NewEncoder(w).Encode(metav1.Status{Reason: reason, Code: int32(tc.upstream)})
			})
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(http.MethodDelete, "/nodes/node-a/debug?"+tc.query, nil))
			if response.Code != tc.want {
				t.Fatalf("response: %d %s", response.Code, response.Body)
			}
			wantRequests := 1
			if tc.upstream == 0 {
				wantRequests = 0
			}
			if requests != wantRequests {
				t.Fatalf("requests: got %d, want %d", requests, wantRequests)
			}
		})
	}
}

func TestNodeDebugCleanupRejectsMalformedIdentityBeforeClientAccess(t *testing.T) {
	const uid = "fdde0bca-d4df-4263-bf04-88ce73cc90c1"
	for _, tc := range []struct{ name, namespace, podName, uid string }{
		{"namespace whitespace", " default", "pod", uid},
		{"namespace uppercase", "Default", "pod", uid},
		{"namespace slash", "team/a", "pod", uid},
		{"namespace too long", strings.Repeat("a", 64), "pod", uid},
		{"pod whitespace", "default", "pod ", uid},
		{"pod slash", "default", "a/b", uid},
		{"pod uppercase", "default", "Pod", uid},
		{"pod too long", "default", strings.Repeat("a", 254), uid},
		{"UID whitespace", "default", "pod", " " + uid},
		{"UID malformed", "default", "pod", "not-a-uuid"},
		{"UID URN", "default", "pod", "urn:uuid:" + uid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			router := nodeDebugTestRouter(t, localServer(), func(w http.ResponseWriter, r *http.Request) { requests++; w.WriteHeader(http.StatusOK) })
			query := url.Values{"namespace": {tc.namespace}, "podName": {tc.podName}, "uid": {tc.uid}}.Encode()
			for _, noClient := range []bool{false, true} {
				if noClient {
					k8s.SetTestClient(nil)
				}
				response := httptest.NewRecorder()
				router.ServeHTTP(response, httptest.NewRequest(http.MethodDelete, "/nodes/node-a/debug?"+query, nil))
				if response.Code != http.StatusBadRequest {
					t.Fatalf("noClient=%v: got %d %s", noClient, response.Code, response.Body)
				}
			}
			if requests != 0 {
				t.Fatalf("invalid identity issued %d Kubernetes requests", requests)
			}
		})
	}
}
