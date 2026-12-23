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

	"github.com/skyhook-io/radar/internal/k8s"
)

const ephemeralUpdatePath = "/api/v1/namespaces/shop/pods/api-0/ephemeralcontainers"

// postPodDebug sends one debug request to s. The API server it talks to answers
// the ephemeral-container update with refusal, or accepts it when refusal is nil.
func postPodDebug(t *testing.T, s *Server, body string, refusal *metav1.Status) (response *httptest.ResponseRecorder, updates []corev1.Pod, audit string) {
	t.Helper()
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPut && r.URL.Path == ephemeralUpdatePath {
			var pod corev1.Pod
			if err := json.NewDecoder(r.Body).Decode(&pod); err != nil {
				t.Error(err)
			}
			updates = append(updates, pod)
			if refusal != nil {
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
	}))
	defer api.Close()
	client, err := kubernetes.NewForConfig(&rest.Config{Host: api.URL, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
	if err != nil {
		t.Fatal(err)
	}
	previousClient := k8s.SetTestClient(client)
	defer k8s.SetTestClient(previousClient)
	var logs bytes.Buffer
	previousLog := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previousLog)

	router := chi.NewRouter()
	router.Post("/pods/{namespace}/{name}/debug", s.handleCreateDebugContainer)
	response = httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/pods/shop/api-0/debug", strings.NewReader(body)))
	for _, line := range strings.Split(logs.String(), "\n") {
		if _, entry, found := strings.Cut(line, "[audit] "); found {
			audit += entry
		}
	}
	return response, updates, audit
}

func TestDebugContainerRefusals(t *testing.T) {
	status := func(code int32, reason metav1.StatusReason, message string) *metav1.Status {
		return &metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: metav1.StatusFailure, Code: code, Reason: reason, Message: message}
	}
	for _, tc := range []struct {
		name        string
		refusal     *metav1.Status
		wantStatus  int
		wantPolicy  bool
		wantOutcome string
	}{
		{"missing permission", status(403, metav1.StatusReasonForbidden, `pods "api-0" is forbidden: User "u" cannot update resource "pods/ephemeralcontainers" in API group "" in the namespace "shop"`), 403, false, "denied"},
		{"Radar's own refusal", status(403, metav1.StatusReasonForbidden, `u is not allowed to update this resource`), 403, false, "denied"},
		{"Pod Security", status(403, metav1.StatusReasonForbidden, `pods "api-0" is forbidden: violates PodSecurity "baseline:latest": non-default capabilities (container "debug-1" must not include "SYS_PTRACE" in securityContext.capabilities.add)`), 403, true, "denied"},
		{"webhook answering 400", status(400, metav1.StatusReasonBadRequest, `admission webhook "validate.kyverno.svc-fail" denied the request: resource Pod/shop/api-0 was blocked`), 403, true, "denied"},
		{"webhook answering 403", status(403, metav1.StatusReasonForbidden, `admission webhook "validation.gatekeeper.sh" denied the request: [no-ptrace] not allowed`), 403, true, "denied"},
		{"ValidatingAdmissionPolicy", status(422, metav1.StatusReasonInvalid, `pods "api-0" is forbidden: ValidatingAdmissionPolicy 'no-root' with binding 'no-root' denied request: must set runAsNonRoot`), 403, true, "denied"},
		{"OpenShift", status(403, metav1.StatusReasonForbidden, `pods "api-0" is forbidden: unable to validate against any security context constraint: [provider "anyuid": Forbidden: not usable by user or serviceaccount]`), 403, true, "denied"},
		{"invalid request", status(422, metav1.StatusReasonInvalid, `Pod "api-0" is invalid: spec.ephemeralContainers[0].targetContainerName: Not found: "gone"`), 400, false, "failed"},
		{"webhook that didn't answer", status(500, metav1.StatusReasonInternalError, `Internal error occurred: failed calling webhook "validate.kyverno.svc-fail": context deadline exceeded`), 500, false, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response, updates, audit := postPodDebug(t, &Server{}, `{"targetContainer":"api","profile":"general","returnImmediately":true}`, tc.refusal)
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
	}{
		{"automatic", `{"targetContainer":"api","returnImmediately":true}`, `profile="automatic"`, &Server{}, false},
		{"general", `{"targetContainer":"api","profile":"general","returnImmediately":true}`, `profile="general"`, &Server{}, true},
		{"general on a shared Radar without sign-in", `{"targetContainer":"api","profile":"general","returnImmediately":true}`, `profile="general"`, &Server{listenAddress: "0.0.0.0"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response, updates, audit := postPodDebug(t, tc.server, tc.body, nil)
			if response.Code != http.StatusOK || len(updates) != 1 {
				t.Fatalf("response = %d %s, updates = %d", response.Code, response.Body, len(updates))
			}
			sc := updates[0].Spec.EphemeralContainers[0].SecurityContext
			if root := sc != nil && sc.RunAsUser != nil && *sc.RunAsUser == 0; root != tc.wantRoot {
				t.Fatalf("security context = %+v", sc)
			}
			want := `user="local-kubeconfig" groups=[] action="debug_container" path="/pods/shop/api-0/debug" kind="Pod" api_group="" ns="shop" name="api-0" container="api" variable="" source="ui" outcome="success" ` + tc.wantAudit
			if audit != want {
				t.Fatalf("audit = %s\nwant    %s", audit, want)
			}
		})
	}
}
