package server

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/helm"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/version"
	"github.com/skyhook-io/radar/pkg/readreason"
)

// TestSelfUpgradePatchOptions is a tripwire: handleSelfUpgrade must use
// Server-Side Apply as Helm's field manager and force-conflicts to reclaim
// .image from old strategic-merge self-upgrades.
func TestSelfUpgradePatchOptions(t *testing.T) {
	opts := selfUpgradePatchOptions()
	if opts.FieldManager != "helm" {
		t.Errorf("FieldManager = %q, want %q", opts.FieldManager, "helm")
	}
	if opts.Force == nil || !*opts.Force {
		t.Errorf("Force = %v, want non-nil true", opts.Force)
	}
}

func TestSelfUpgradeSveltos(t *testing.T) {
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{"projectsveltos.io/owner-kind": "ClusterProfile", "projectsveltos.io/owner-name": "base"}}}
	if _, err := SelfUpgradeRelease(d); err == nil || !strings.Contains(err.Error(), "Sveltos") {
		t.Fatalf("got %v", err)
	}
}

func TestSelfUpgradeRequiresCloudOwner(t *testing.T) {
	t.Setenv("MY_POD_NAMESPACE", "")
	t.Setenv("MY_DEPLOYMENT_NAME", "")

	for _, tier := range []string{"radar:viewer", "radar:member", "radar:unknown", ""} {
		t.Run(tier, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/agent/self-upgrade", strings.NewReader(`{"image":"ghcr.io/skyhook-io/radar:1.9.0"}`))
			req = req.WithContext(auth.ContextWithUser(req.Context(), userWithGroups(tier)))
			rec := httptest.NewRecorder()

			(&Server{}).handleSelfUpgrade(rec, req)

			if rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403; body=%s", rec.Code, rec.Body.String())
			}
			var body map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if body["error_code"] != auth.ErrCodeCloudRoleInsufficient {
				t.Fatalf("error_code = %q, want %q", body["error_code"], auth.ErrCodeCloudRoleInsufficient)
			}
		})
	}
}

func TestSelfUpgradeImagePreservesConfiguredRepository(t *testing.T) {
	tests := []struct {
		name       string
		containers []corev1.Container
		want       string
		wantErr    bool
	}{
		{
			name:       "official repository",
			containers: []corev1.Container{{Name: "radar", Image: "ghcr.io/skyhook-io/radar:1.8.0"}},
			want:       "ghcr.io/skyhook-io/radar:1.9.0",
		},
		{
			name:       "private registry with port",
			containers: []corev1.Container{{Name: "radar", Image: "registry.example:5000/platform/radar:1.8.0"}},
			want:       "registry.example:5000/platform/radar:1.9.0",
		},
		{
			name:       "digest pin",
			containers: []corev1.Container{{Name: "radar", Image: "mirror.example/radar@sha256:abc"}},
			want:       "mirror.example/radar:1.9.0",
		},
		{
			name:       "missing Radar container",
			containers: []corev1.Container{{Name: "sidecar", Image: "example.com/sidecar:v1"}},
			wantErr:    true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _, err := selfUpgradeImage(tt.containers, "1.9.0")
			if (err != nil) != tt.wantErr || got != tt.want {
				t.Fatalf("selfUpgradeImage() = (%q, %v), want (%q, err=%v)", got, err, tt.want, tt.wantErr)
			}
		})
	}
}

func TestSelfUpgradeCloudOwnerPassesRoleGate(t *testing.T) {
	t.Setenv("MY_POD_NAMESPACE", "")
	t.Setenv("MY_DEPLOYMENT_NAME", "")
	req := httptest.NewRequest(http.MethodPost, "/api/agent/self-upgrade", strings.NewReader(`{"image":"ghcr.io/skyhook-io/radar:1.9.0"}`))
	req = req.WithContext(auth.ContextWithUser(req.Context(), userWithGroups("radar:owner")))
	rec := httptest.NewRecorder()

	(&Server{}).handleSelfUpgrade(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 after owner passes role gate; body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), auth.ErrCodeCloudRoleInsufficient) {
		t.Fatalf("owner was rejected by Cloud role gate: %s", rec.Body.String())
	}
}

func TestIsValidRadarImageTag(t *testing.T) {
	tests := []struct {
		name string
		tag  string
		want bool
	}{
		{name: "semver", tag: "1.6.2", want: true},
		{name: "underscore and dash", tag: "v1_6-rc.1", want: true},
		{name: "empty", tag: "", want: false},
		{name: "too long", tag: "12345678901234567890123456789012345678901234567890123456789012345", want: false},
		{name: "starts with dot", tag: ".1.6.2", want: false},
		{name: "newline injection", tag: "1.6.2\nlevel=error", want: false},
		{name: "space injection", tag: "1.6.2 level=error", want: false},
		{name: "slash", tag: "release/1.6.2", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isValidRadarImageTag(tt.tag); got != tt.want {
				t.Fatalf("isValidRadarImageTag(%q) = %v, want %v", tt.tag, got, tt.want)
			}
		})
	}
}

func TestBuildSelfUpgradeApplyPatchUsesFullHelmDeploymentManifest(t *testing.T) {
	manifest := `---
# Source: radar/templates/service.yaml
apiVersion: v1
kind: Service
metadata:
  name: radar
---
# Source: radar/templates/deployment.yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: radar
  labels:
    app.kubernetes.io/name: radar
spec:
  replicas: 1
  selector:
    matchLabels:
      app.kubernetes.io/name: radar
      app.kubernetes.io/instance: radar
  template:
    metadata:
      labels:
        app.kubernetes.io/name: radar
        app.kubernetes.io/instance: radar
    spec:
      serviceAccountName: radar
      containers:
        - name: radar
          image: "ghcr.io/skyhook-io/radar:1.6.1"
          imagePullPolicy: IfNotPresent
        - name: sidecar
          image: "example.com/sidecar:v1"
`

	patch, err := buildSelfUpgradeApplyPatch(manifest, "radar", "radar", "radar", "ghcr.io/skyhook-io/radar:1.6.2", "42")
	if err != nil {
		t.Fatalf("buildSelfUpgradeApplyPatch() error = %v", err)
	}

	var obj map[string]any
	if err := json.Unmarshal(patch, &obj); err != nil {
		t.Fatalf("patch is not valid JSON: %v", err)
	}

	if got := nestedString(t, obj, "metadata", "namespace"); got != "radar" {
		t.Errorf("metadata.namespace = %q, want radar", got)
	}
	if got := nestedString(t, obj, "metadata", "annotations", "meta.helm.sh/release-name"); got != "radar" {
		t.Errorf("release-name annotation = %q, want radar", got)
	}
	if got := nestedString(t, obj, "metadata", "annotations", "meta.helm.sh/release-namespace"); got != "radar" {
		t.Errorf("release-namespace annotation = %q, want radar", got)
	}
	if got := nestedFloat(t, obj, "spec", "replicas"); got != 1 {
		t.Errorf("spec.replicas = %v, want 1", got)
	}
	if got := nestedString(t, obj, "spec", "selector", "matchLabels", "app.kubernetes.io/name"); got != "radar" {
		t.Errorf("selector label = %q, want radar", got)
	}
	if got := nestedString(t, obj, "spec", "template", "spec", "serviceAccountName"); got != "radar" {
		t.Errorf("serviceAccountName = %q, want radar", got)
	}

	containers, ok, err := nestedSlice(obj, "spec", "template", "spec", "containers")
	if err != nil || !ok {
		t.Fatalf("containers lookup ok=%v err=%v", ok, err)
	}
	if got := containers[0].(map[string]any)["image"]; got != "ghcr.io/skyhook-io/radar:1.6.2" {
		t.Errorf("radar image = %q, want upgraded image", got)
	}
	if got := containers[0].(map[string]any)["imagePullPolicy"]; got != "IfNotPresent" {
		t.Errorf("radar imagePullPolicy = %q, want preserved", got)
	}
	if got := containers[1].(map[string]any)["image"]; got != "example.com/sidecar:v1" {
		t.Errorf("sidecar image = %q, want unchanged", got)
	}
}

func TestBuildSelfUpgradeApplyPatchRejectsMissingDeployment(t *testing.T) {
	_, err := buildSelfUpgradeApplyPatch("apiVersion: v1\nkind: Service\nmetadata:\n  name: radar\n", "radar", "radar", "radar", "ghcr.io/skyhook-io/radar:1.6.2", "42")
	if err == nil {
		t.Fatal("buildSelfUpgradeApplyPatch() error = nil, want missing deployment error")
	}
}

func nestedString(t *testing.T, obj map[string]any, fields ...string) string {
	t.Helper()
	var current any = obj
	for _, field := range fields {
		currentMap, ok := current.(map[string]any)
		if !ok {
			t.Fatalf("path %v: %q is not an object", fields, field)
		}
		current = currentMap[field]
	}
	value, ok := current.(string)
	if !ok {
		t.Fatalf("path %v: value is %T, want string", fields, current)
	}
	return value
}

func nestedFloat(t *testing.T, obj map[string]any, fields ...string) float64 {
	t.Helper()
	var current any = obj
	for _, field := range fields {
		currentMap, ok := current.(map[string]any)
		if !ok {
			t.Fatalf("path %v: %q is not an object", fields, field)
		}
		current = currentMap[field]
	}
	value, ok := current.(float64)
	if !ok {
		t.Fatalf("path %v: value is %T, want number", fields, current)
	}
	return value
}

// With --secret-access=none the owner's request is refused with the policy
// reason before the handler reads its configuration, body or the cluster.
func TestSelfUpgradeRefusedWhenSecretCollectionDisabled(t *testing.T) {
	previous := k8s.ForceDisableSecretCollection
	k8s.ForceDisableSecretCollection = true
	t.Cleanup(func() { k8s.ForceDisableSecretCollection = previous })
	t.Setenv("MY_POD_NAMESPACE", "radar")
	t.Setenv("MY_DEPLOYMENT_NAME", "radar")

	req := httptest.NewRequest(http.MethodPost, "/api/agent/self-upgrade", strings.NewReader(`{"image":"ghcr.io/skyhook-io/radar:1.9.0"}`))
	req = req.WithContext(auth.ContextWithUser(req.Context(), userWithGroups("radar:owner")))
	rec := httptest.NewRecorder()

	(&Server{}).handleSelfUpgrade(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body=%s", rec.Code, rec.Body.String())
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if body["error_code"] != string(readreason.RadarKindNotCollected) || !strings.Contains(body["error"], k8s.SecretCollectionDisabledMessage) {
		t.Fatalf("body = %v, want %s with the Secret collection message", body, readreason.RadarKindNotCollected)
	}
}

// With --disable-self-upgrade an owner's request is refused before the handler
// reads its configuration, body or the cluster, so Radar's RBAC can't matter.
func TestSelfUpgradeRefusedWhenDisabled(t *testing.T) {
	previous := k8s.ForceDisableSelfUpgrade
	k8s.ForceDisableSelfUpgrade = true
	t.Cleanup(func() { k8s.ForceDisableSelfUpgrade = previous })
	t.Setenv("MY_POD_NAMESPACE", "radar")
	t.Setenv("MY_DEPLOYMENT_NAME", "radar")

	req := httptest.NewRequest(http.MethodPost, "/api/agent/self-upgrade", strings.NewReader(`{"image":"ghcr.io/skyhook-io/radar:1.9.0"}`))
	req = req.WithContext(auth.ContextWithUser(req.Context(), userWithGroups("radar:owner")))
	rec := httptest.NewRecorder()

	(&Server{}).handleSelfUpgrade(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body=%s", rec.Code, rec.Body.String())
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	want := "Self-upgrade is turned off on this cluster (disableSelfUpgrade). Upgrade Radar with Helm."
	if body["error_code"] != selfUpgradeDisabledCode || body["error"] != want {
		t.Fatalf("body = %v, want %s with %q", body, selfUpgradeDisabledCode, want)
	}
}

func TestSelfUpgradeEndpointAppliesVersionRules(t *testing.T) {
	previous := version.Current
	t.Cleanup(func() { version.SetCurrent(previous) })
	t.Setenv("MY_POD_NAMESPACE", "default")
	t.Setenv("MY_DEPLOYMENT_NAME", "web")

	const path = "/apis/apps/v1/namespaces/default/deployments/web"
	const manifest = `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"web","namespace":"default"},"spec":{"template":{"spec":{"containers":[{"name":"radar","image":"ghcr.io/skyhook-io/radar:1.20.0"}]}}}}`
	payload, err := json.Marshal(map[string]any{"name": "web", "namespace": "default", "version": 3, "manifest": manifest, "info": map[string]string{"status": "deployed"}})
	if err != nil {
		t.Fatal(err)
	}
	secret := helmReleaseSecretFixture(base64.StdEncoding.EncodeToString(payload))
	var desired, patched atomic.Value
	var gets, releaseStatus atomic.Int32
	var flux atomic.Bool
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /version":
			_, _ = io.WriteString(w, `{"major":"1","minor":"30","gitVersion":"v1.30.0"}`)
		case "GET " + path:
			gets.Add(1)
			var live appsv1.Deployment
			if err := json.Unmarshal([]byte(manifest), &live); err != nil {
				t.Error(err)
				return
			}
			live.Annotations = map[string]string{"meta.helm.sh/release-name": "web", "meta.helm.sh/release-namespace": "default"}
			if flux.Load() {
				live.Labels = map[string]string{"helm.toolkit.fluxcd.io/name": "web", "helm.toolkit.fluxcd.io/namespace": "flux-system"}
			}
			live.ResourceVersion = "52"
			live.Generation = 2
			live.Status = appsv1.DeploymentStatus{ObservedGeneration: 2, Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1}
			ref := desired.Load().(string)
			if ref == "custom" || ref == "@sha256:abc" {
				live.Status.ObservedGeneration = 1
			}
			if !strings.HasPrefix(ref, "@") {
				ref = ":" + ref
			}
			live.Spec.Template.Spec.Containers[0].Image = "mirror:5000/radar" + ref
			_ = json.NewEncoder(w).Encode(live)
		case "GET /api/v1/namespaces/default/secrets":
			if flux.Load() {
				t.Error("read release storage for a Flux-managed Deployment")
			}
			switch status := releaseStatus.Load(); status {
			case http.StatusOK:
				_ = json.NewEncoder(w).Encode(corev1.SecretList{Items: []corev1.Secret{}})
				return
			case http.StatusForbidden, http.StatusInternalServerError:
				reason := metav1.StatusReasonInternalError
				if status == http.StatusForbidden {
					reason = metav1.StatusReasonForbidden
				}
				w.WriteHeader(int(status))
				_ = json.NewEncoder(w).Encode(metav1.Status{
					TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"},
					Status:   metav1.StatusFailure, Reason: reason, Code: status, Message: "internal storage detail",
				})
				return
			}
			_ = json.NewEncoder(w).Encode(corev1.SecretList{Items: []corev1.Secret{*secret}})
		case "PATCH " + path:
			body, _ := io.ReadAll(r.Body)
			patched.Store(string(body))
			if !strings.Contains(string(body), `"resourceVersion":"52"`) {
				t.Errorf("patch missing the live Deployment version: %s", body)
			}
			if desired.Load() == "1.24.1" {
				w.WriteHeader(http.StatusConflict)
				_, _ = io.WriteString(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"Conflict","code":409}`)
				return
			}
			_, _ = io.WriteString(w, manifest)
		default:
			t.Errorf("unexpected call %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(api.Close)
	cfg := &rest.Config{Host: api.URL, QPS: -1}
	prev := k8s.SetTestClient(kubernetes.NewForConfigOrDie(cfg))
	t.Cleanup(func() { k8s.SetTestClient(prev) })
	old := k8s.SetTestConfig(cfg)
	t.Cleanup(func() { k8s.SetTestConfig(old) })
	helm.ResetTestClient()
	helm.Initialize(nil)
	t.Cleanup(helm.ResetTestClient)
	post := func(target string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/agent/self-upgrade", strings.NewReader(`{"image":"ghcr.io/skyhook-io/radar:`+target+`"}`))
		req = req.WithContext(auth.ContextWithUser(req.Context(), userWithGroups("radar:owner")))
		rec := httptest.NewRecorder()
		(&Server{}).handleSelfUpgrade(rec, req)
		return rec
	}
	for _, tc := range []struct {
		name, running, live, target, optIn string
		code                               int
		want                               string
	}{
		{"older", "1.24.0", "1.24.0", "1.18.0", "", 409, selfUpgradeVersionCode},
		{"prerelease", "1.24.0", "1.24.0", "1.25.0-rc.1", "", 409, selfUpgradeVersionCode},
		{"same", "v1.24.0", "1.24.0", "1.24.0", "", 200, "already running"},
		{"stable", "1.24.0", "1.24.0", "1.25.0", "", 200, "upgrade initiated"},
		{"already rolling out", "1.24.0", "1.25.0", "1.25.0", "", 200, "already targeted"},
		{"mirror already rolling out", "1.24.0", "v1.25.0", "1.25.0", "", 200, "already targeted"},
		{"custom rollout", "1.24.0", "custom", "1.25.0", "", 409, selfUpgradeVersionCode},
		{"digest rollout", "1.24.0", "@sha256:abc", "1.24.0", "", 409, selfUpgradeVersionCode},
		{"settled digest", "1.24.0", "@sha256:def", "1.25.0", "", 200, "upgrade initiated"},
		{"settled alias", "1.24.0", "latest", "1.24.0", "", 200, "already running"},
		{"stale pod", "1.24.0", "1.26.0", "1.25.0", "", 409, selfUpgradeVersionCode},
		{"same pod but newer rollout", "1.24.0", "1.26.0", "1.24.0", "", 409, selfUpgradeVersionCode},
		{"concurrent change", "1.24.1", "1.24.1", "1.25.0", "", 409, "concurrent modification"},
		{"dev off", "1.24.0", "1.24.0", "dev-123abcd", "false", 409, selfUpgradeVersionCode},
		{"to dev", "1.24.0", "1.24.0", "dev-123abcd", "true", 200, "upgrade initiated"},
		{"switch dev", "dev-123abcd", "dev-123abcd", "dev-abc1234", "true", 200, "upgrade initiated"},
		{"return to stable", "dev-abc1234", "dev-abc1234", "1.24.0", "true", 200, "upgrade initiated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("RADAR_SELF_UPGRADE_ALLOW_TEST_BUILDS", tc.optIn)
			version.SetCurrent(tc.running)
			desired.Store(tc.live)
			patched.Store("")
			gets.Store(0)
			rec := post(tc.target)
			if rec.Code != tc.code || !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("got %d %s, want %d %s", rec.Code, rec.Body, tc.code, tc.want)
			}
			if tc.want == selfUpgradeVersionCode && tc.running == tc.live && gets.Load() != 0 {
				t.Fatal("read the Deployment before refusing the target")
			}
			if patch := patched.Load().(string); tc.want == "upgrade initiated" || tc.want == "concurrent modification" {
				if !strings.Contains(patch, `"image":"mirror:5000/radar:`+tc.target+`"`) {
					t.Fatalf("wrong patch: %s", patch)
				}
			} else if patch != "" {
				t.Fatalf("unexpected patch: %s", patch)
			}
		})
	}

	t.Run("Flux took over since the last capability check", func(t *testing.T) {
		flux.Store(true)
		t.Cleanup(func() { flux.Store(false) })
		version.SetCurrent("1.24.0")
		desired.Store("1.24.0")
		patched.Store("")
		rec := post("1.25.0")
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "Update the version in Git") || patched.Load() != "" {
			t.Fatalf("got %d %s, patch %v", rec.Code, rec.Body, patched.Load())
		}
	})

	for _, tc := range []struct {
		name   string
		status int32
		want   []string
	}{
		{"missing release", http.StatusOK, []string{"couldn't find its Helm release", "Argo CD or helm template", "release name and namespace"}},
		{"access denied", http.StatusForbidden, []string{"Kubernetes denied access", "ServiceAccount", "list Secrets", "helm upgrade"}},
		{"storage failure", http.StatusInternalServerError, []string{"Helm release manifest", "logs", "Helm or GitOps"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			version.SetCurrent("1.24.0")
			desired.Store("1.24.0")
			patched.Store("")
			releaseStatus.Store(tc.status)
			rec := post("1.25.0")
			var body struct{ Error string }
			if rec.Code != http.StatusServiceUnavailable || json.Unmarshal(rec.Body.Bytes(), &body) != nil || patched.Load() != "" {
				t.Fatalf("got %d %s, patch %v", rec.Code, rec.Body, patched.Load())
			}
			if utf8.RuneCountInString(body.Error) > 200 || strings.Contains(body.Error, "internal storage detail") {
				t.Errorf("unexpected Hub message: %q", body.Error)
			}
			for _, want := range tc.want {
				if !strings.Contains(body.Error, want) {
					t.Errorf("message %q missing %q", body.Error, want)
				}
			}
		})
	}
}
