package cloudinstall

import (
	"context"
	"errors"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/helm"
)

func TestCloudInstallValues(t *testing.T) {
	v := cloudInstallValues("wss://api.radarhq.io/agent", "k3Fg-9pA", false)
	cloud, _ := v["cloud"].(map[string]any)
	if cloud["enabled"] != true {
		t.Error("cloud.enabled must be true")
	}
	if cloud["url"] != "wss://api.radarhq.io/agent" {
		t.Errorf("cloud.url = %v", cloud["url"])
	}
	if cloud["clusterName"] != "k3Fg-9pA" {
		t.Errorf("cloud.clusterName must carry the cluster id, got %v", cloud["clusterName"])
	}
	if cloud["existingSecret"] != CloudTokenSecretName {
		t.Errorf("cloud.existingSecret = %v", cloud["existingSecret"])
	}
	// Token must never appear in helm values (it lives in the Secret).
	if _, ok := cloud["token"]; ok {
		t.Error("cloud.token must NOT be set in values — token goes in the Secret")
	}
	if auth, _ := v["auth"].(map[string]any); auth["mode"] != "proxy" {
		t.Errorf("auth.mode must be proxy, got %v", v["auth"])
	}
	rbac, _ := v["rbac"].(map[string]any)
	if rbac["selfUpgrade"] != true {
		t.Errorf("rbac.selfUpgrade must default on, got %v", v["rbac"])
	}
	if _, ok := rbac["secrets"]; ok {
		t.Errorf("a fresh install must not set rbac.secrets, got %#v", rbac)
	}
}

func TestCloudInstallValuesCanDisableSelfUpgrade(t *testing.T) {
	v := cloudInstallValues("wss://api.radarhq.io/agent", "cluster", true)
	rbac, _ := v["rbac"].(map[string]any)
	if rbac["selfUpgrade"] != false {
		t.Fatalf("rbac.selfUpgrade = %v, want false", rbac["selfUpgrade"])
	}
}

// Under Radar Cloud people's shells run as themselves, so no install path
// asks for the ServiceAccount's own pods/exec grant.
func TestRetainsServiceAccountExecMirrorsTheChartGate(t *testing.T) {
	kept := helm.CloudUpgradeValuesSummary{RBAC: map[string]bool{"podExec": true, "create": true}, KubernetesCredentials: "impersonate"}
	if !RetainsServiceAccountExec(kept) {
		t.Fatal("rbac.podExec: true with RBAC on should keep the exec rule")
	}
	for name, change := range map[string]func(*helm.CloudUpgradeValuesSummary){
		"podExec off":     func(v *helm.CloudUpgradeValuesSummary) { v.RBAC = map[string]bool{"podExec": false, "create": true} },
		"rbac.create off": func(v *helm.CloudUpgradeValuesSummary) { v.RBAC = map[string]bool{"podExec": true, "create": false} },
		"disableExec":     func(v *helm.CloudUpgradeValuesSummary) { v.DisableExec = true },
		"user-token":      func(v *helm.CloudUpgradeValuesSummary) { v.KubernetesCredentials = "user-token" },
	} {
		v := kept
		change(&v)
		if RetainsServiceAccountExec(v) {
			t.Errorf("%s: reported a retained exec rule the chart doesn't render", name)
		}
	}
}

func TestCloudInstallValuesLeaveRBACPodExecUnset(t *testing.T) {
	for name, values := range map[string]map[string]any{
		"fresh":                    cloudInstallValues("wss://api.radarhq.io/agent", "cluster", false),
		"adoption":                 cloudAdoptionValues("wss://api.radarhq.io/agent", "cluster", false, false),
		"adoption, cloud features": cloudAdoptionValues("wss://api.radarhq.io/agent", "cluster", true, false),
	} {
		rbac, _ := values["rbac"].(map[string]any)
		if v, ok := rbac["podExec"]; ok {
			t.Errorf("%s: rbac.podExec = %v, want unset", name, v)
		}
	}
}

func TestCloudAdoptionValuesPreserveFeatureRBACUnlessEnabled(t *testing.T) {
	preserved := cloudAdoptionValues("wss://api.radarhq.io/agent", "cluster", false, false)
	if _, ok := preserved["auth"]; ok {
		t.Fatal("adoption must preserve the existing auth value")
	}
	rbac, _ := preserved["rbac"].(map[string]any)
	if len(rbac) != 1 || rbac["selfUpgrade"] != true {
		t.Fatalf("default adoption RBAC = %#v, want only selfUpgrade=true", rbac)
	}

	enabled := cloudAdoptionValues("wss://api.radarhq.io/agent", "cluster", true, true)
	rbac, _ = enabled["rbac"].(map[string]any)
	for _, key := range []string{"helm", "portForward", "metrics"} {
		if rbac[key] != true {
			t.Errorf("rbac.%s = %v, want true", key, rbac[key])
		}
	}
	if _, ok := rbac["secrets"]; ok {
		t.Errorf("adoption must not set rbac.secrets, got %#v", rbac)
	}
	if rbac["selfUpgrade"] != false {
		t.Errorf("rbac.selfUpgrade = %v, want explicit opt-out", rbac["selfUpgrade"])
	}
}

// Adopting a release whose settings the chart refuses self-upgrade with keeps
// it off by default and says which setting; an explicit choice wins without
// reading the release, so the chart answers a conflicting one itself.
func TestAdoptionSelfUpgradeFollowsTheRelease(t *testing.T) {
	on, off := false, true
	for _, tc := range []struct {
		name        string
		explicit    *bool
		current     helm.CloudUpgradeValuesSummary
		wantDisable bool
		wantReason  string
	}{
		{name: "default, plain release", current: helm.CloudUpgradeValuesSummary{SecretAccess: "auto"}},
		{name: "default, disableSelfUpgrade", current: helm.CloudUpgradeValuesSummary{DisableSelfUpgrade: true}, wantDisable: true, wantReason: "disableSelfUpgrade: true"},
		{name: "default, secretAccess none", current: helm.CloudUpgradeValuesSummary{SecretAccess: "none"}, wantDisable: true, wantReason: "rbac.secretAccess: none"},
		{name: "explicit on wins", explicit: &on, current: helm.CloudUpgradeValuesSummary{DisableSelfUpgrade: true}},
		{name: "explicit off", explicit: &off, wantDisable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := false
			disable, reason, err := adoptionSelfUpgrade(tc.explicit, func() (helm.CloudUpgradeValuesSummary, error) {
				read = true
				return tc.current, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if disable != tc.wantDisable || reason != tc.wantReason {
				t.Fatalf("got disable=%v reason=%q, want %v %q", disable, reason, tc.wantDisable, tc.wantReason)
			}
			if read != (tc.explicit == nil) {
				t.Fatalf("read the release = %v with explicit %v", read, tc.explicit)
			}
			rbac, _ := cloudAdoptionValues("wss://api.radarhq.io/agent", "cluster", false, disable)["rbac"].(map[string]any)
			if rbac["selfUpgrade"] != !tc.wantDisable {
				t.Fatalf("adoption rbac.selfUpgrade = %v, want %v", rbac["selfUpgrade"], !tc.wantDisable)
			}
		})
	}

	readErr := errors.New("get deployed Radar release: forbidden")
	if _, _, err := adoptionSelfUpgrade(nil, func() (helm.CloudUpgradeValuesSummary, error) {
		return helm.CloudUpgradeValuesSummary{}, readErr
	}); !errors.Is(err, readErr) {
		t.Fatalf("read error = %v, want it returned", err)
	}
}

func fakeWithSecretCreateMetadata() *fake.Clientset {
	kc := fake.NewSimpleClientset()
	kc.PrependReactor("create", "secrets", func(action k8stesting.Action) (bool, runtime.Object, error) {
		create := action.(k8stesting.CreateAction)
		secret := create.GetObject().(*corev1.Secret).DeepCopy()
		secret.UID = types.UID("uid-created")
		secret.ResourceVersion = "1"
		gvr := schema.GroupVersionResource{Version: "v1", Resource: "secrets"}
		if err := kc.Tracker().Create(gvr, secret, create.GetNamespace()); err != nil {
			return true, nil, err
		}
		return true, secret, nil
	})
	return kc
}

func TestTokenSecret_CreateOnlyRejectsExisting(t *testing.T) {
	kc := fakeWithSecretCreateMetadata()
	ctx := context.Background()

	created, err := createTokenSecret(ctx, kc, "radar", "rhc_first")
	if err != nil {
		t.Fatal(err)
	}
	if created.UID != "uid-created" || created.ResourceVersion != "1" {
		t.Fatalf("unexpected identity: %+v", created)
	}
	got, err := kc.CoreV1().Secrets("radar").Get(ctx, CloudTokenSecretName, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got.StringData[cloudTokenSecretKey] != "rhc_first" {
		t.Errorf("first token = %q", got.StringData[cloudTokenSecretKey])
	}

	_, err = createTokenSecret(ctx, kc, "radar", "rhc_second")
	var exists *TokenSecretExistsError
	if !errors.As(err, &exists) {
		t.Fatalf("expected TokenSecretExistsError, got %T: %v", err, err)
	}
	got, _ = kc.CoreV1().Secrets("radar").Get(ctx, CloudTokenSecretName, metav1.GetOptions{})
	if got.StringData[cloudTokenSecretKey] != "rhc_first" {
		t.Errorf("existing token was overwritten, got %q", got.StringData[cloudTokenSecretKey])
	}
}

func TestCheckTokenSecretAvailable_TypedAndReadErrors(t *testing.T) {
	ctx := context.Background()
	if err := CheckTokenSecretAvailable(ctx, fake.NewSimpleClientset(), "radar"); err != nil {
		t.Fatalf("missing Secret should pass: %v", err)
	}
	kc := fake.NewSimpleClientset(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Name: CloudTokenSecretName, Namespace: "radar", UID: "existing", ResourceVersion: "9",
	}})
	err := CheckTokenSecretAvailable(ctx, kc, "radar")
	var exists *TokenSecretExistsError
	if !errors.As(err, &exists) || exists.UID != "existing" || exists.ResourceVersion != "9" {
		t.Fatalf("expected typed Secret metadata, got %T: %+v", err, exists)
	}

	want := errors.New("apiserver unavailable")
	broken := fake.NewSimpleClientset()
	broken.PrependReactor("get", "secrets", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, want
	})
	if err := CheckTokenSecretAvailable(ctx, broken, "radar"); !errors.Is(err, want) {
		t.Fatalf("expected read error to propagate, got %v", err)
	}
}

func TestDeleteTokenSecretIfUnchanged_GuardsIdentity(t *testing.T) {
	ctx := context.Background()
	kc := fakeWithSecretCreateMetadata()
	created, err := createTokenSecret(ctx, kc, "radar", "rhc_token")
	if err != nil {
		t.Fatal(err)
	}
	if err := deleteTokenSecretIfUnchanged(ctx, kc, *created); err != nil {
		t.Fatalf("delete unchanged Secret: %v", err)
	}
	if _, err := kc.CoreV1().Secrets("radar").Get(ctx, CloudTokenSecretName, metav1.GetOptions{}); err == nil {
		t.Fatal("unchanged Secret was not deleted")
	}

	kc = fakeWithSecretCreateMetadata()
	created, err = createTokenSecret(ctx, kc, "radar", "rhc_token")
	if err != nil {
		t.Fatal(err)
	}
	current, _ := kc.CoreV1().Secrets("radar").Get(ctx, CloudTokenSecretName, metav1.GetOptions{})
	current.ResourceVersion = "2"
	if _, err := kc.CoreV1().Secrets("radar").Update(ctx, current, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := deleteTokenSecretIfUnchanged(ctx, kc, *created); err == nil {
		t.Fatal("changed Secret must not be deleted")
	}
	if _, err := kc.CoreV1().Secrets("radar").Get(ctx, CloudTokenSecretName, metav1.GetOptions{}); err != nil {
		t.Fatalf("changed Secret should remain: %v", err)
	}
}

func TestEnsureNamespace(t *testing.T) {
	ctx := context.Background()
	// Missing → created.
	kc := fake.NewSimpleClientset()
	if err := ensureNamespace(ctx, kc, "radar"); err != nil {
		t.Fatal(err)
	}
	if _, err := kc.CoreV1().Namespaces().Get(ctx, "radar", metav1.GetOptions{}); err != nil {
		t.Fatalf("namespace not created: %v", err)
	}
	// Already exists → no error.
	kc2 := fake.NewSimpleClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "radar"}})
	if err := ensureNamespace(ctx, kc2, "radar"); err != nil {
		t.Fatalf("existing namespace must be a no-op: %v", err)
	}
}

func TestProvisionPrepared_RequiresPlanAndFields(t *testing.T) {
	kc := fake.NewSimpleClientset()
	if err := ProvisionPrepared(context.Background(), kc, nil, ProvisionConfig{}); err == nil {
		t.Error("expected error on nil plan")
	}
	if err := validateProvisionConfig(ProvisionConfig{Token: "t", CloudURL: "https://not-websocket.example", ClusterID: "c"}); err == nil {
		t.Error("expected non-WebSocket cloud URL to fail")
	}
}

func TestValidateProvisionConfigCloudURLTransportPolicy(t *testing.T) {
	for _, raw := range []string{"wss://api.radarhq.io/agent", "ws://localhost:9091/agent", "ws://127.0.0.1:9091/agent", "ws://[::1]:9091/agent"} {
		t.Run("valid_"+raw, func(t *testing.T) {
			if err := validateProvisionConfig(ProvisionConfig{Token: "t", CloudURL: raw, ClusterID: "c"}); err != nil {
				t.Fatalf("validateProvisionConfig(%q): %v", raw, err)
			}
		})
	}
	for _, raw := range []string{"ws://api.radarhq.io/agent", "ws://10.0.0.1/agent", "ws://localhost.example/agent"} {
		t.Run("invalid_"+raw, func(t *testing.T) {
			if err := validateProvisionConfig(ProvisionConfig{Token: "t", CloudURL: raw, ClusterID: "c"}); err == nil {
				t.Fatalf("validateProvisionConfig(%q) unexpectedly succeeded", raw)
			}
		})
	}
}
