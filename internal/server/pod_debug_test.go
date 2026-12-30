package server

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
)

func localServer() *Server { return &Server{listenAddress: "127.0.0.1"} }

const ephemeralUpdatePath = "/api/v1/namespaces/shop/pods/api-0/ephemeralcontainers"

// postPodDebug sends one debug request through s's routes. The API server behind
// it answers the first ephemeral-container updates with refusals, in order, and
// accepts any further one.
func postPodDebug(t *testing.T, s *Server, body string, refusals ...*metav1.Status) (response *httptest.ResponseRecorder, updates []corev1.Pod, audit string) {
	t.Helper()
	response, audit = servePodDebug(t, s, "/debug", body, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && r.URL.Path == ephemeralUpdatePath {
			var pod corev1.Pod
			if err := json.NewDecoder(r.Body).Decode(&pod); err != nil {
				t.Error(err)
			}
			updates = append(updates, pod)
			if len(updates) <= len(refusals) {
				refusal := refusals[len(updates)-1]
				w.WriteHeader(int(refusal.Code))
				_ = json.NewEncoder(w).Encode(refusal)
				return
			}
			_ = json.NewEncoder(w).Encode(pod)
			return
		}
		_ = json.NewEncoder(w).Encode(corev1.Pod{
			TypeMeta:   metav1.TypeMeta{APIVersion: "v1", Kind: "Pod"},
			ObjectMeta: metav1.ObjectMeta{Namespace: "shop", Name: "api-0"},
		})
	})
	return response, updates, audit
}

// servePodDebug sends one request about Pod shop/api-0 through s's routes, with
// kube as the API server behind them.
func servePodDebug(t *testing.T, s *Server, path, body string, kube http.HandlerFunc) (response *httptest.ResponseRecorder, audit string) {
	t.Helper()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		kube(w, r)
	}))
	defer api.Close()
	config := &rest.Config{Host: api.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		t.Fatal(err)
	}
	previousConfig := k8s.SetTestConfig(config)
	defer k8s.SetTestConfig(previousConfig)
	previousClient := k8s.SetTestClient(client)
	defer k8s.SetTestClient(previousClient)
	var logs bytes.Buffer
	previousLog := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previousLog)
	previousStatus := k8s.GetConnectionStatus()
	k8s.PublishTestConnectionStatus(k8s.ConnectionStatus{State: k8s.StateConnected})
	defer k8s.PublishTestConnectionStatus(previousStatus)

	s.authConfig.Defaults()
	router := chi.NewRouter()
	s.setupAppRoutes(router)
	request := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:9280/api/pods/shop/api-0"+path, strings.NewReader(body))
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	request.Header.Set("X-Forwarded-User", "alice") // read only with proxy sign-in
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	log.SetOutput(previousLog)
	for _, line := range strings.Split(logs.String(), "\n") {
		if _, entry, found := strings.Cut(line, "[audit] "); found {
			audit += entry
		}
	}
	return response, audit
}

func apiRefusal(code int32, reason metav1.StatusReason, message string) *metav1.Status {
	return &metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: metav1.StatusFailure, Code: code, Reason: reason, Message: message}
}

func TestDebugContainerRefusals(t *testing.T) {
	for _, tc := range []struct {
		name        string
		refusal     *metav1.Status
		wantStatus  int
		wantPolicy  bool
		wantOutcome string
	}{
		{"missing permission", apiRefusal(403, metav1.StatusReasonForbidden, `pods "api-0" is forbidden: User "u" cannot update resource "pods/ephemeralcontainers" in API group "" in the namespace "shop"`), 403, false, "denied"},
		{"missing permission, with an authorizer's words", apiRefusal(403, metav1.StatusReasonForbidden, `pods "api-0" is forbidden: User "u" cannot update resource "pods/ephemeralcontainers" in API group "" in the namespace "shop": admission webhook "x" denied the request`), 403, false, "denied"},
		{"Radar's own refusal", apiRefusal(403, metav1.StatusReasonForbidden, `u is not allowed to update this resource`), 403, false, "denied"},
		{"Pod Security", apiRefusal(403, metav1.StatusReasonForbidden, `pods "api-0" is forbidden: violates PodSecurity "baseline:latest": non-default capabilities (container "debug-1" must not include "SYS_PTRACE" in securityContext.capabilities.add)`), 403, true, "denied"},
		{"webhook answering 400", apiRefusal(400, metav1.StatusReasonBadRequest, `admission webhook "validate.kyverno.svc-fail" denied the request: resource Pod/shop/api-0 was blocked`), 403, true, "denied"},
		{"webhook answering 403", apiRefusal(403, metav1.StatusReasonForbidden, `admission webhook "validation.gatekeeper.sh" denied the request: [no-ptrace] not allowed`), 403, true, "denied"},
		{"ValidatingAdmissionPolicy", apiRefusal(422, metav1.StatusReasonInvalid, `pods "api-0" is forbidden: ValidatingAdmissionPolicy 'no-root' with binding 'no-root' denied request: must set runAsNonRoot`), 403, true, "denied"},
		{"OpenShift", apiRefusal(403, metav1.StatusReasonForbidden, `pods "api-0" is forbidden: unable to validate against any security context constraint: [provider "anyuid": Forbidden: not usable by user or serviceaccount]`), 403, true, "denied"},
		{"invalid request", apiRefusal(422, metav1.StatusReasonInvalid, `Pod "api-0" is invalid: spec.ephemeralContainers[0].targetContainerName: Not found: "gone"`), 400, false, "failed"},
		{"webhook that didn't answer", apiRefusal(500, metav1.StatusReasonInternalError, `Internal error occurred: failed calling webhook "validate.kyverno.svc-fail": context deadline exceeded`), 500, false, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response, updates, audit := postPodDebug(t, localServer(), `{"targetContainer":"api","profile":"general","returnImmediately":true}`, tc.refusal)
			var body map[string]string
			if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if response.Code != tc.wantStatus || (body["error_code"] == "admission_denied") != tc.wantPolicy {
				t.Fatalf("response = %d %v", response.Code, body)
			}
			if !strings.Contains(body["error"], tc.refusal.Message) {
				t.Fatalf("error %q lost the API server's text", body["error"])
			}
			if len(updates) != 1 {
				t.Fatalf("sent %d updates, want 1", len(updates))
			}
			if !strings.Contains(audit, `outcome="`+tc.wantOutcome+`"`) {
				t.Fatalf("audit = %s, want outcome %s", audit, tc.wantOutcome)
			}
		})
	}
}

func TestDebugContainerProfileAndAudit(t *testing.T) {
	for _, tc := range []struct {
		name, body, wantAudit string
		server                *Server
		wantRoot              bool
		refusals              []*metav1.Status
	}{
		{"automatic", `{"targetContainer":"api","returnImmediately":true}`, `profile="automatic"`, localServer(), false, nil},
		{"automatic stepping down", `{"targetContainer":"api","returnImmediately":true}`, `profile="automatic (restricted)"`, localServer(), false,
			[]*metav1.Status{apiRefusal(403, metav1.StatusReasonForbidden, `pods "api-0" is forbidden: violates PodSecurity "restricted:latest": runAsNonRoot != true`)}},
		{"general", `{"targetContainer":"api","profile":"general","returnImmediately":true}`, `profile="general"`, localServer(), true, nil},
		{"restricted on a shared Radar without sign-in", `{"targetContainer":"api","profile":"restricted","returnImmediately":true}`, `profile="restricted"`, &Server{listenAddress: "0.0.0.0"}, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response, updates, audit := postPodDebug(t, tc.server, tc.body, tc.refusals...)
			if response.Code != http.StatusOK || len(updates) != 1+len(tc.refusals) {
				t.Fatalf("response = %d %s, updates = %d", response.Code, response.Body, len(updates))
			}
			sc := updates[len(updates)-1].Spec.EphemeralContainers[0].SecurityContext
			if root := sc != nil && sc.RunAsUser != nil && *sc.RunAsUser == 0; root != tc.wantRoot {
				t.Fatalf("security context = %+v", sc)
			}
			want := `user="local-kubeconfig" groups=[] action="debug_container" path="/api/pods/shop/api-0/debug" kind="Pod" api_group="" ns="shop" name="api-0" container="api" variable="" source="ui" outcome="success" debugContainer="` + updates[len(updates)-1].Spec.EphemeralContainers[0].Name + `" ` + tc.wantAudit
			if audit != want {
				t.Fatalf("audit = %s\nwant    %s", audit, want)
			}
		})
	}
}

func TestDebugContainerAuditOnFailure(t *testing.T) {
	stepDown := apiRefusal(403, metav1.StatusReasonForbidden, `pods "api-0" is forbidden: violates PodSecurity "restricted:latest": runAsNonRoot != true`)
	noAnswer := apiRefusal(500, metav1.StatusReasonInternalError, `Internal error occurred: failed calling webhook "validate.kyverno.svc-fail": context deadline exceeded`)
	policy := apiRefusal(400, metav1.StatusReasonBadRequest, `admission webhook "validate.kyverno.svc-fail" denied the request: image not allowed`)
	for _, tc := range []struct {
		name, body, wantAudit string
		refusals              []*metav1.Status
		wantStatus            int
	}{
		{"stepped down, no answer", `{"targetContainer":"api"}`, `outcome="unknown" NAMED profile="automatic (restricted)"`, []*metav1.Status{stepDown, noAnswer}, 500},
		{"stepped down, refused", `{"targetContainer":"api"}`, `outcome="denied" NAMED profile="automatic (restricted)"`, []*metav1.Status{stepDown, policy}, 403},
		{"unknown profile worded like a refusal", `{"targetContainer":"api","profile":"unable to validate against any security context constraint"}`, `outcome="failed" profile="unable to validate against any security context constraint"`, nil, 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response, updates, audit := postPodDebug(t, localServer(), tc.body, tc.refusals...)
			if response.Code != tc.wantStatus || len(updates) != len(tc.refusals) {
				t.Fatalf("response = %d %s, updates = %d", response.Code, response.Body, len(updates))
			}
			if len(updates) > 0 {
				name := updates[len(updates)-1].Spec.EphemeralContainers[0].Name
				audit = strings.Replace(audit, ` debugContainer="`+name+`"`, " NAMED", 1)
			}
			if !strings.HasSuffix(audit, tc.wantAudit) {
				t.Fatalf("audit = %s, want it to end %s", audit, tc.wantAudit)
			}
		})
	}
}

type signInCase struct {
	name    string
	server  *Server
	refused bool
}

// signInCases are the ways Radar runs, and whether each refuses debugging that
// can reach the node.
func signInCases() []signInCase {
	return []signInCase{
		{"local", localServer(), false},
		{"shared with sign-in", &Server{listenAddress: "0.0.0.0", authConfig: auth.Config{Mode: "proxy"}}, false},
		{"shared without sign-in", &Server{listenAddress: "0.0.0.0"}, true},
		{"Cloud tunnel without sign-in", &Server{listenAddress: "127.0.0.1", cloudConnectCfg: CloudConnectConfig{CloudTunnelConfigured: true}}, true},
	}
}

func TestDebugContainerGeneralNeedsSignInWhenShared(t *testing.T) {
	for _, tc := range signInCases() {
		t.Run(tc.name, func(t *testing.T) {
			response, updates, audit := postPodDebug(t, tc.server, `{"targetContainer":"api","profile":"general","returnImmediately":true}`)
			if !tc.refused {
				if response.Code != http.StatusOK || len(updates) != 1 {
					t.Fatalf("response = %d %s, updates = %d", response.Code, response.Body, len(updates))
				}
				return
			}
			if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), `"error_code":"sign_in_required"`) || len(updates) != 0 {
				t.Fatalf("response = %d %s, updates = %d", response.Code, response.Body, len(updates))
			}
			if !strings.HasSuffix(audit, `outcome="denied" profile="general"`) {
				t.Fatalf("audit = %s", audit)
			}
		})
	}
}

func TestDebugContainerRefusesUnusableBody(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		wantStatus int
	}{
		{"unknown field", `{"targetContainer":"api","privileged":true}`, http.StatusBadRequest},
		{"oversized", `{"targetContainer":"api","profile":"` + strings.Repeat("x", 8192) + `"}`, http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response, updates, audit := postPodDebug(t, localServer(), tc.body)
			if response.Code != tc.wantStatus || len(updates) != 0 || audit != "" {
				t.Fatalf("response = %d %s, updates = %d, audit = %s", response.Code, response.Body, len(updates), audit)
			}
		})
	}
}
