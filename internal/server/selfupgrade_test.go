package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode/utf8"

	"helm.sh/helm/v3/pkg/action"
	kubefake "helm.sh/helm/v3/pkg/kube/fake"
	"helm.sh/helm/v3/pkg/storage"
	"helm.sh/helm/v3/pkg/storage/driver"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/auth"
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
			got, err := selfUpgradeImage(tt.containers, "1.9.0")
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

	patch, err := buildSelfUpgradeApplyPatch(manifest, "radar", "radar", "radar", "ghcr.io/skyhook-io/radar:1.6.2")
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
	_, err := buildSelfUpgradeApplyPatch("apiVersion: v1\nkind: Service\nmetadata:\n  name: radar\n", "radar", "radar", "radar", "ghcr.io/skyhook-io/radar:1.6.2")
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

// With namespaceProtection on, upgrading from Radar Cloud is refused unless the
// chart said rbac.selfUpgrade=true, whatever the RBAC grants.
func TestSelfUpgradeRefusedWhileBlockingUnlessAllowed(t *testing.T) {
	t.Setenv("MY_POD_NAMESPACE", "radar")
	t.Setenv("MY_DEPLOYMENT_NAME", "radar")
	post := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/agent/self-upgrade", strings.NewReader(`{"image":"ghcr.io/skyhook-io/radar:1.9.0"}`))
		req = req.WithContext(auth.ContextWithUser(req.Context(), userWithGroups("radar:owner")))
		rec := httptest.NewRecorder()
		(&Server{}).handleSelfUpgrade(rec, req)
		return rec
	}

	restore := k8s.SetTestBlockedNamespaces("https://api.example", "radar", k8s.BlockedNamespacesConfig{Enabled: true, ExemptGroups: []string{"radar:owner"}})
	rec := post()
	restore()
	var body map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if rec.Code != http.StatusServiceUnavailable || body["error_code"] != selfUpgradeDisabledCode || !strings.Contains(body["error"], "namespaceProtection") {
		t.Fatalf("blocking on: %d %v, want 503 %s naming namespaceProtection", rec.Code, body, selfUpgradeDisabledCode)
	}

	defer k8s.SetTestBlockedNamespaces("https://api.example", "radar", k8s.BlockedNamespacesConfig{Enabled: true, AllowSelfUpgrade: true})()
	if rec := post(); strings.Contains(rec.Body.String(), selfUpgradeDisabledCode) {
		t.Fatalf("blocking on, upgrade allowed: %d %s, want past the refusal", rec.Code, rec.Body.String())
	}
}

func TestSelfUpgradeVersionDecision(t *testing.T) {
	cases := []struct {
		name            string
		running, target string
		allowPrerelease bool
		want            upgradeDecision
		wantMsg         string
	}{
		{"newer patch", "1.24.0", "1.24.1", false, upgradeAllowed, ""},
		{"newer minor", "1.24.0", "1.25.0", false, upgradeAllowed, ""},
		{"running version carries a v", "v1.24.0", "1.25.0", false, upgradeAllowed, ""},
		{"same version", "1.24.0", "1.24.0", false, upgradeSameVersion, "Radar already runs 1.24.0."},
		{"older", "1.24.0", "1.18.0", false, upgradeRefused, "Radar runs 1.24.0, and 1.18.0 is older."},
		{"older even with pre-releases allowed", "1.24.0", "1.18.0", true, upgradeRefused, "is older"},
		{"release candidate of the running version is older", "1.24.0", "1.24.0-rc.1", true, upgradeRefused, "is older"},
		{"newer release candidate", "1.24.0", "1.25.0-rc.1", false, upgradeRefused, "1.25.0-rc.1 is a pre-release"},
		{"newer release candidate, allowed", "1.24.0", "1.25.0-rc.1", true, upgradeAllowed, ""},
		{"stable after its release candidate", "1.25.0-rc.1", "1.25.0", false, upgradeAllowed, ""},
		{"development build", "1.24.0", "dev", false, upgradeRefused, `"dev" isn't a Radar release`},
		{"development build, allowed", "1.24.0", "dev", true, upgradeAllowed, ""},
		{"partial version is not a release", "1.24.0", "1.25", false, upgradeRefused, "isn't a Radar release"},
		{"running a development build", "dev", "1.25.0", false, upgradeRefused, `Radar can't tell which version it runs ("dev")`},
		{"running a development build, pre-releases allowed", "dev-abc1234", "1.25.0", true, upgradeRefused, "Upgrade Radar with Helm."},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, msg := selfUpgradeVersionDecision(tc.running, tc.target, tc.allowPrerelease)
			if got != tc.want {
				t.Fatalf("decision = %d (%q), want %d", got, msg, tc.want)
			}
			if !strings.Contains(msg, tc.wantMsg) {
				t.Fatalf("message = %q, want it to contain %q", msg, tc.wantMsg)
			}
		})
	}
}

// The version rules run in Radar, before it reads its Deployment: Radar Cloud
// can't send a downgrade or a pre-release past them.
func TestSelfUpgradeEndpointAppliesVersionRules(t *testing.T) {
	previous := version.Current
	version.SetCurrent("1.24.0")
	t.Cleanup(func() { version.SetCurrent(previous) })
	t.Setenv("MY_POD_NAMESPACE", "radar")
	t.Setenv("MY_DEPLOYMENT_NAME", "radar")
	post := func(image string) (int, map[string]string) {
		req := httptest.NewRequest(http.MethodPost, "/api/agent/self-upgrade", strings.NewReader(`{"image":"`+image+`"}`))
		req = req.WithContext(auth.ContextWithUser(req.Context(), userWithGroups("radar:owner")))
		rec := httptest.NewRecorder()
		(&Server{}).handleSelfUpgrade(rec, req)
		var body map[string]string
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		return rec.Code, body
	}

	if code, body := post("ghcr.io/skyhook-io/radar:1.18.0"); code != http.StatusConflict || body["error_code"] != selfUpgradeVersionCode {
		t.Fatalf("downgrade: %d %v, want 409 %s", code, body, selfUpgradeVersionCode)
	}
	if code, body := post("ghcr.io/skyhook-io/radar:1.25.0-rc.1"); code != http.StatusConflict || !strings.Contains(body["error"], "selfUpgradeAllowPrerelease=true") {
		t.Fatalf("pre-release: %d %v, want 409 naming selfUpgradeAllowPrerelease", code, body)
	}
	if code, body := post("ghcr.io/skyhook-io/radar:1.24.0"); code != http.StatusOK || body["status"] != "already running" {
		t.Fatalf("same version: %d %v, want 200 already running", code, body)
	}
	// A newer stable release gets past the version rules; with no cluster in
	// this test, the next step reports the missing client.
	if code, body := post("ghcr.io/skyhook-io/radar:1.24.1"); code == http.StatusConflict || body["error_code"] == selfUpgradeVersionCode {
		t.Fatalf("newer stable: %d %v, want past the version rules", code, body)
	}
}

// readRadarReleaseVia reads a Helm release through Helm's own Secrets
// storage, wrapped the way helm.GetManifest and selfUpgradeApplyPatch wrap it,
// so the tests exercise the real error chain rather than a hand-built error.
func readRadarReleaseVia(t *testing.T, clientset *k8sfake.Clientset) error {
	t.Helper()
	cfg := &action.Configuration{
		Releases:   storage.Init(driver.NewSecrets(clientset.CoreV1().Secrets("radar"))),
		KubeClient: &kubefake.PrintingKubeClient{Out: io.Discard},
		Log:        func(string, ...interface{}) {},
	}
	_, err := action.NewGet(cfg).Run("radar")
	if err == nil {
		t.Fatal("reading the release succeeded, want an error")
	}
	return fmt.Errorf("get release manifest: %w", fmt.Errorf("failed to get helm release manifest: %w", err))
}

// An Argo CD or helm template install has no Helm release Secret.
func TestSelfUpgradeReleaseReadMessageNoRelease(t *testing.T) {
	err := readRadarReleaseVia(t, k8sfake.NewSimpleClientset())

	msg := selfUpgradeReleaseReadMessage(err)
	if n := utf8.RuneCountInString(msg); n > 200 {
		t.Errorf("message is %d characters; Radar Cloud cuts it at 200", n)
	}
	for _, want := range []string{"can't find its Helm release", "Argo CD or helm template", "Change the chart version"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message = %q, want it to contain %q", msg, want)
		}
	}
}

// Radar's ServiceAccount may not read its own release Secret, for example
// under rbac.secretAccess=manual without a grant.
func TestSelfUpgradeReleaseReadMessageForbidden(t *testing.T) {
	clientset := k8sfake.NewSimpleClientset()
	clientset.PrependReactor("list", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "secrets"}, "", errors.New("RBAC: access denied"))
	})
	err := readRadarReleaseVia(t, clientset)

	msg := selfUpgradeReleaseReadMessage(err)
	if n := utf8.RuneCountInString(msg); n > 200 {
		t.Errorf("message is %d characters; Radar Cloud cuts it at 200", n)
	}
	for _, want := range []string{"isn't allowed to read its Helm release", "helm upgrade", "get and list Secrets"} {
		if !strings.Contains(msg, want) {
			t.Errorf("message = %q, want it to contain %q", msg, want)
		}
	}
}

// The Status below is what Kubernetes 1.30 returned to the self-upgrade apply
// after someone raised Radar's memory limit by hand under namespaceProtection.
func TestSelfUpgradeImagePolicyRefusal(t *testing.T) {
	const denied = "ValidatingAdmissionPolicy 'radar-radar-self-upgrade-image-only' with binding 'radar-radar-self-upgrade-image-only' denied request: " +
		"Radar's ServiceAccount may only change the image tag or digest of its own containers here, because namespaceProtection is on. Make other changes with Helm."
	refusal := &apierrors.StatusError{ErrStatus: metav1.Status{
		Status:  metav1.StatusFailure,
		Message: `deployments.apps "radar" is forbidden: ` + denied,
		Reason:  metav1.StatusReasonInvalid,
		Code:    http.StatusUnprocessableEntity,
		Details: &metav1.StatusDetails{Name: "radar", Group: "apps", Kind: "deployments", Causes: []metav1.StatusCause{{Message: denied}}},
	}}
	if !isSelfUpgradeImagePolicyRefusal(refusal) {
		t.Fatal("the image-only policy's refusal was not recognized")
	}

	otherPolicy := &apierrors.StatusError{ErrStatus: metav1.Status{
		Status:  metav1.StatusFailure,
		Message: `deployments.apps "radar" is forbidden: ValidatingAdmissionPolicy 'require-labels' with binding 'require-labels' denied request: missing team label`,
		Reason:  metav1.StatusReasonInvalid,
		Code:    http.StatusUnprocessableEntity,
	}}
	if isSelfUpgradeImagePolicyRefusal(otherPolicy) {
		t.Error("another policy's refusal was taken for the image-only policy")
	}
	invalid := apierrors.NewInvalid(schema.GroupKind{Group: "apps", Kind: "Deployment"}, "radar", nil)
	if isSelfUpgradeImagePolicyRefusal(invalid) {
		t.Error("a plain invalid patch was taken for the image-only policy")
	}

	if n := utf8.RuneCountInString(selfUpgradeDriftMessage); n > 200 {
		t.Errorf("message is %d characters; Radar Cloud cuts it at 200", n)
	}
}
