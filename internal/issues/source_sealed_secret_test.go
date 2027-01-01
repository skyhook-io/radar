package issues

import (
	"strings"
	"testing"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var sealedSecretTestGVR = schema.GroupVersionResource{Group: sealedSecretGroup, Version: "v1alpha1", Resource: "sealedsecrets"}

func testSealedSecret(message, scope string, keys ...string) *unstructured.Unstructured {
	encrypted := map[string]any{}
	for _, key := range keys {
		encrypted[key] = "AgCiphertext"
	}
	metadata := map[string]any{"name": "web-env", "namespace": "shop"}
	if scope != "" {
		metadata["annotations"] = map[string]any{"sealedsecrets.bitnami.com/" + scope: "true"}
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "bitnami.com/v1alpha1", "kind": "SealedSecret", "metadata": metadata,
		"spec": map[string]any{
			"encryptedData": encrypted,
			// The controller ignores the template's scope when it decrypts.
			"template": map[string]any{"metadata": map[string]any{"annotations": map[string]any{"sealedsecrets.bitnami.com/cluster-wide": "true"}}},
		},
		"status": map[string]any{"conditions": []any{map[string]any{"type": "Synced", "status": "False", "message": message}}},
	}}
}

func sealedSecretTestProvider(u *unstructured.Unstructured) *fakeProvider {
	return &fakeProvider{
		dynamic:    map[schema.GroupVersionResource][]*unstructured.Unstructured{sealedSecretTestGVR: {u}},
		kinds:      map[schema.GroupVersionResource]string{sealedSecretTestGVR: "SealedSecret"},
		namespaced: map[schema.GroupVersionResource]bool{sealedSecretTestGVR: true},
	}
}

func sealedSecretTestIssue(t *testing.T, u *unstructured.Unstructured) Issue {
	t.Helper()
	out := Compose(sealedSecretTestProvider(u), Filters{Grouped: true, Limit: NoLimit})
	if len(out) != 1 {
		t.Fatalf("want one issue, got %+v", out)
	}
	return out[0]
}

func TestSealedSecretDecryptGuidance(t *testing.T) {
	const blocked = " Nothing in the Secret updates until this is fixed; if the Secret already exists, it keeps its old values."
	const validate = " Before applying it, check the manifest with kubeseal --validate against the controller serving this namespace."
	const restoreKey = " If the controller lost its sealing key and you have a backup, restore it and restart the controller instead."
	const otherError = " Fix the other error in the controller's message as well."
	cases := []struct {
		name, message, scope string
		keys                 []string
		cause, action        string
	}{
		{
			name: "one of several keys, cluster-wide", message: "no key could decrypt secret (API_TOKEN)", scope: "cluster-wide",
			keys:   []string{"API_TOKEN", "DB_USER", "DB_PASSWORD"},
			cause:  "The controller can't decrypt 1 of 3 keys: API_TOKEN. Likely causes: sealed with a different scope; sealed for another cluster or controller; or sealed with a key the controller no longer has." + blocked,
			action: "Re-seal API_TOKEN from plaintext into this SealedSecret with its scope (cluster-wide), if that is the scope you want, using the controller's current certificate." + validate,
		},
		{
			name: "several of more keys, namespace-wide", message: "no key could decrypt secret (tls.key, API_TOKEN)", scope: "namespace-wide",
			keys:   []string{"API_TOKEN", "tls.key", "DB_USER"},
			cause:  "The controller can't decrypt 2 of 3 keys: API_TOKEN, tls.key. Likely causes: sealed with a different scope or namespace; sealed for another cluster or controller; or sealed with a key the controller no longer has." + blocked,
			action: "Re-seal API_TOKEN, tls.key from plaintext into this SealedSecret with its scope (namespace-wide) and namespace, if that is the scope you want, using the controller's current certificate." + validate,
		},
		{
			name: "all keys, strict", message: "no key could decrypt secret (DB_USER, API_TOKEN)",
			keys:   []string{"API_TOKEN", "DB_USER"},
			cause:  "The controller can't decrypt any of the 2 keys: API_TOKEN, DB_USER. Likely causes: sealed with a different scope, name or namespace; sealed for another cluster or controller; or sealed with a key the controller no longer has." + blocked,
			action: "Re-seal API_TOKEN, DB_USER from plaintext into this SealedSecret with its scope (strict), name and namespace, using the controller's current certificate." + restoreKey + validate,
		},
		{
			name: "a SealedSecret with one key", message: "no key could decrypt secret (API_TOKEN)",
			keys:   []string{"API_TOKEN"},
			cause:  "The controller can't decrypt the only key, API_TOKEN. Likely causes: sealed with a different scope, name or namespace; sealed for another cluster or controller; or sealed with a key the controller no longer has." + blocked,
			action: "Re-seal API_TOKEN from plaintext into this SealedSecret with its scope (strict), name and namespace, using the controller's current certificate." + restoreKey + validate,
		},
		{
			name: "all keys under a wider scope", message: "no key could decrypt secret (API_TOKEN, DB_USER)", scope: "cluster-wide",
			keys:   []string{"API_TOKEN", "DB_USER"},
			cause:  "The controller can't decrypt any of the 2 keys: API_TOKEN, DB_USER. Likely causes: sealed with a different scope; sealed for another cluster or controller; or sealed with a key the controller no longer has." + blocked,
			action: "Re-seal API_TOKEN, DB_USER from plaintext into this SealedSecret with its scope (cluster-wide), if that is the scope you want, using the controller's current certificate." + restoreKey + validate,
		},
		{
			name: "another error beside it, before v0.25.0", message: "template: config.yaml:1: unclosed action (config.yaml); no key could decrypt secret (API_TOKEN)", scope: "cluster-wide",
			keys:   []string{"API_TOKEN", "DB_USER"},
			cause:  "The controller can't decrypt API_TOKEN. It reported another error too. Likely causes: sealed with a different scope; sealed for another cluster or controller; or sealed with a key the controller no longer has." + blocked,
			action: "Re-seal API_TOKEN from plaintext into this SealedSecret with its scope (cluster-wide), if that is the scope you want, using the controller's current certificate." + otherError + validate,
		},
		{
			name: "another error after it, since v0.25.0", message: "no key could decrypt secret (API_TOKEN)\nillegal base64 data at input byte 2 (DB_USER)", scope: "cluster-wide",
			keys:   []string{"API_TOKEN", "DB_USER"},
			cause:  "The controller can't decrypt API_TOKEN. It reported another error too. Likely causes: sealed with a different scope; sealed for another cluster or controller; or sealed with a key the controller no longer has." + blocked,
			action: "Re-seal API_TOKEN from plaintext into this SealedSecret with its scope (cluster-wide), if that is the scope you want, using the controller's current certificate." + otherError + validate,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sealedSecretTestIssue(t, testSealedSecret(tc.message, tc.scope, tc.keys...))
			if got.Cause != tc.cause {
				t.Errorf("cause\n got %s\nwant %s", got.Cause, tc.cause)
			}
			if got.Action != tc.action {
				t.Errorf("action\n got %s\nwant %s", got.Action, tc.action)
			}
			if got.RawMessage != tc.message || got.Reason != "Synced=False" || got.MessageSource != issuesapi.MessageSourceRadar {
				t.Errorf("the controller's own report is not kept: %+v", got)
			}
			// The one-line summary states the same failure as the cause.
			failing, _, _ := strings.Cut(tc.cause, " Likely causes")
			if want := failing + " Nothing in the Secret updates."; got.Message != want {
				t.Errorf("message\n got %s\nwant %s", got.Message, want)
			}
		})
	}
}

func TestSealedSecretDecryptGuidanceCapsKeyNames(t *testing.T) {
	keys := []string{"A", "B", "C", "D", "E", "F", "G"}
	message := "no key could decrypt secret (" + strings.Join(keys, ", ") + ")"
	got := sealedSecretTestIssue(t, testSealedSecret(message, "", append(keys, "H")...))
	if !strings.Contains(got.Cause, "7 of 8 keys: A, B, C, D, E and 2 more.") || got.RawMessage != message || !strings.HasPrefix(got.Action, "Re-seal the failing keys from plaintext into ") {
		t.Fatalf("cause %q, raw message %q", got.Cause, got.RawMessage)
	}
}

func TestSealedSecretKeepsControllerMessageAlone(t *testing.T) {
	for name, u := range map[string]*unstructured.Unstructured{
		"no key names":                testSealedSecret("no key could decrypt secret", "", "API_TOKEN", "DB_USER"),
		"unfamiliar key list":         testSealedSecret(`no key could decrypt secret (["API_TOKEN"])`, "", "API_TOKEN", "DB_USER"),
		"text after the key list":     testSealedSecret("no key could decrypt secret (API_TOKEN) while updating", "", "API_TOKEN", "DB_USER"),
		"a key the spec doesn't have": testSealedSecret("no key could decrypt secret (OLD_TOKEN)", "", "API_TOKEN", "DB_USER"),
		"a Secret it doesn't manage":  testSealedSecret(`failed update: Resource "web-env" already exists and is not managed by SealedSecret`, "", "API_TOKEN"),
	} {
		t.Run(name, func(t *testing.T) {
			got := sealedSecretTestIssue(t, u)
			conditions, _, _ := unstructured.NestedSlice(u.Object, "status", "conditions")
			if got.Cause != "" || got.Action != "" || got.RawMessage != "" || got.Message != conditions[0].(map[string]any)["message"] {
				t.Fatalf("want the controller's message alone, got %+v", got)
			}
		})
	}
}

// The message describes the spec the controller last read, so a newer one waits
// for its own verdict.
func TestSealedSecretWaitsForTheCurrentSpec(t *testing.T) {
	u := testSealedSecret("no key could decrypt secret (API_TOKEN)", "", "API_TOKEN", "DB_USER")
	u.SetGeneration(4)
	_ = unstructured.SetNestedField(u.Object, int64(3), "status", "observedGeneration")
	if out := Compose(sealedSecretTestProvider(u), Filters{Grouped: true, Limit: NoLimit}); len(out) != 0 {
		t.Fatalf("want no issue until the controller reads the new spec, got %+v", out)
	}
}

// The workload's repair follows from the controller's own message, which the
// SealedSecret's issue no longer shows first.
func TestSealedSecretMissingSecretAfterRewrite(t *testing.T) {
	p := sealedSecretTestProvider(testSealedSecret("no key could decrypt secret (API_TOKEN)", "cluster-wide", "API_TOKEN", "DB_USER"))
	p.missingRefs = []k8s.Detection{{
		Kind: "Pod", Namespace: "shop", Name: "web-1", Severity: "critical",
		Reason: "Missing Secret", Message: `container "web" envFrom references Secret "web-env" which does not exist`,
		Action: "generic", OwnerGroup: "apps", OwnerKind: "Deployment", OwnerName: "web", OnsetUnknown: true,
	}}
	p.secretProducer = map[string]secretProducerResult{"shop/web-env": {name: "web-env", pods: []Ref{{Kind: "Pod", Namespace: "shop", Name: "web-1"}}}}
	byKind := map[string]Issue{}
	for _, i := range Compose(p, Filters{Grouped: true, Limit: NoLimit}) {
		byKind[i.Kind] = i
	}
	if byKind["SealedSecret"].RawMessage == "" {
		t.Fatalf("the SealedSecret's message was not rewritten: %+v", byKind["SealedSecret"])
	}
	if action := byKind["Deployment"].Action; !strings.Contains(action, `SealedSecret "web-env" can't be decrypted`) {
		t.Fatalf("workload action %q", action)
	}
}
