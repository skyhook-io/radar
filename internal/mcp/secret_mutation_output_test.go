package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
)

// Plaintext and base64 forms of every Secret value used below. None may
// appear anywhere in a tool response or error.
var secretTestValues = []string{
	"hunter2", "aHVudGVyMg",
	"newpass", "bmV3cGFzcw",
}

var secretsGVR = schema.GroupVersionResource{Version: "v1", Resource: "secrets"}

func TestMutationPreviewKeepsNewCredentialRedactions(t *testing.T) {
	cases := []struct {
		name       string
		apiVersion string
		kind       string
		spec       map[string]any
	}{
		{"external secrets", "generators.external-secrets.io/v1alpha1", "Fake", map[string]any{"data": map[string]any{"ordinary": "short-private-value"}}},
		{"logging output", "logging.banzaicloud.io/v1beta1", "Output", map[string]any{"http": map[string]any{"ordinary": map[string]any{"value": "short-private-value"}}}},
		{"kagent headers", "api.kagent.dev/v1alpha2", "RemoteMCPServer", map[string]any{"headersFrom": []any{map[string]any{"name": "X-Custom", "value": "short-private-value"}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			after := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": tc.apiVersion,
				"kind":       tc.kind,
				"metadata":   map[string]any{"name": "example"},
				"spec":       tc.spec,
			}}
			beforeJSON, err := json.Marshal(after.Object)
			if err != nil {
				t.Fatal(err)
			}
			before := &unstructured.Unstructured{}
			if err := json.Unmarshal(bytes.ReplaceAll(beforeJSON, []byte("short-private-value"), []byte("old-private-value")), &before.Object); err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(beforeAfterPreviewDiff(before, after))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(body), "short-private-value") || strings.Contains(string(body), "old-private-value") {
				t.Fatalf("preview exposed a credential: %s", body)
			}
			if !strings.Contains(string(body), "REDACTED") {
				t.Fatalf("preview lost the redacted change: %s", body)
			}
		})
	}
}

func secretWithLastApplied(password string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "Secret",
		"metadata": map[string]any{
			"name":      "db",
			"namespace": "prod",
			"annotations": map[string]any{
				"owner":                            "team-a",
				corev1.LastAppliedConfigAnnotation: `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"db","namespace":"prod"},"stringData":{"password":"hunter2"},"type":"Opaque"}`,
			},
		},
		"type": "Opaque",
		"data": map[string]any{"password": password, "username": "YWRtaW4="},
	}}
}

func setupSecretResource(t *testing.T, objs ...runtime.Object) *dynamicfake.FakeDynamicClient {
	t.Helper()
	dyn := setupMCPDynamicResource(t, secretsGVR, "SecretList", k8s.APIResource{
		Version:    "v1",
		Kind:       "Secret",
		Name:       "secrets",
		Namespaced: true,
		Verbs:      []string{"create", "get", "list", "patch"},
	}, objs...)
	return dyn.(*dynamicfake.FakeDynamicClient)
}

func assertNoSecretValues(t *testing.T, text string) {
	t.Helper()
	for _, value := range secretTestValues {
		if strings.Contains(text, value) {
			t.Fatalf("Secret value %q leaked: %s", value, text)
		}
	}
}

func verificationOf(t *testing.T, text string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("unmarshal %q: %v", text, err)
	}
	verification, ok := out["verification"].(map[string]any)
	if !ok {
		t.Fatalf("verification = %#v, want object", out["verification"])
	}
	return verification
}

func assertSecretResourceKeysOnly(t *testing.T, verification map[string]any) {
	t.Helper()
	resource, ok := verification["resource"].(map[string]any)
	if !ok {
		t.Fatalf("resource = %#v, want object", verification["resource"])
	}
	keys, _ := resource["keys"].([]any)
	if len(keys) != 2 || keys[0] != "password" || keys[1] != "username" {
		t.Fatalf("resource keys = %#v, want [password username]", resource["keys"])
	}
}

func previewEntries(t *testing.T, verification map[string]any) []map[string]any {
	t.Helper()
	preview, _ := verification["previewDiff"].(map[string]any)
	raw, _ := preview["differences"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		out = append(out, item.(map[string]any))
	}
	return out
}

func TestPatchSecretOutputNeverCarriesValues(t *testing.T) {
	for _, dryRun := range []bool{true, false} {
		t.Run(map[bool]string{true: "dry run", false: "live"}[dryRun], func(t *testing.T) {
			setupSecretResource(t, secretWithLastApplied("aHVudGVyMg=="))

			res, _, err := handlePatchResource(context.Background(), nil, patchResourceInput{
				Kind:      "Secret",
				Namespace: "prod",
				Name:      "db",
				Patch:     `[{"op":"replace","path":"/data/password","value":"bmV3cGFzcw=="}]`,
				DryRun:    dryRun,
			})
			if err != nil {
				t.Fatalf("handlePatchResource: %v", err)
			}
			text := toolResultText(t, res)
			assertNoSecretValues(t, text)
			verification := verificationOf(t, text)
			assertSecretResourceKeysOnly(t, verification)
			if !dryRun {
				return
			}
			entries := previewEntries(t, verification)
			if len(entries) != 1 || entries[0]["type"] != "changed" || entries[0]["path"] != "/data/password" {
				t.Fatalf("previewDiff = %#v, want only /data/password changed", entries)
			}
		})
	}
}

func TestApplySecretOutputNeverCarriesValues(t *testing.T) {
	for _, dryRun := range []bool{true, false} {
		t.Run(map[bool]string{true: "dry run", false: "live"}[dryRun], func(t *testing.T) {
			fakeDyn := setupSecretResource(t, secretWithLastApplied("aHVudGVyMg=="))
			fakeDyn.PrependReactor("patch", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) {
				return true, secretWithLastApplied("bmV3cGFzcw=="), nil
			})

			res, _, err := handleApplyResource(context.Background(), nil, applyResourceInput{
				DryRun: dryRun,
				YAML:   "apiVersion: v1\nkind: Secret\nmetadata:\n  name: db\n  namespace: prod\nstringData:\n  password: newpass\n",
			})
			if err != nil {
				t.Fatalf("handleApplyResource: %v", err)
			}
			text := toolResultText(t, res)
			assertNoSecretValues(t, text)
			assertSecretResourceKeysOnly(t, verificationOf(t, text))
		})
	}
}

// A dry-run env change on a Deployment: the change must show, its sensitive
// value must not (get_resource hides it by the variable's name), and a field
// Detail prunes as noise keeps its real before/after.
func TestPatchPreviewHidesWhatGetResourceHides(t *testing.T) {
	gvr := schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	deployment := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"name": "web", "namespace": "prod",
			"annotations": map[string]any{
				corev1.LastAppliedConfigAnnotation: `{"spec":{"template":{"spec":{"containers":[{"env":[{"name":"API_PASSWORD","value":"hunter2"}]}]}}}}`,
			},
		},
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
			"priorityClassName": "low",
			"containers": []any{map[string]any{
				"name": "app", "image": "app:1",
				"env": []any{map[string]any{"name": "API_PASSWORD", "value": "hunter2"}},
			}},
		}}},
	}}
	setupMCPDynamicResource(t, gvr, "DeploymentList", k8s.APIResource{
		Group: "apps", Version: "v1", Kind: "Deployment", Name: "deployments", Namespaced: true,
		Verbs: []string{"get", "list", "patch"},
	}, deployment)

	res, _, err := handlePatchResource(context.Background(), nil, patchResourceInput{
		Kind: "Deployment", Group: "apps", Namespace: "prod", Name: "web",
		Patch: `[{"op":"replace","path":"/spec/template/spec/containers/0/env/0/value","value":"newpass"},
			{"op":"replace","path":"/spec/template/spec/priorityClassName","value":"high"}]`,
		DryRun: true,
	})
	if err != nil {
		t.Fatalf("handlePatchResource: %v", err)
	}
	text := toolResultText(t, res)
	assertNoSecretValues(t, text)
	var sawEnv, sawPriority bool
	for _, entry := range previewEntries(t, verificationOf(t, text)) {
		switch entry["path"] {
		case "/spec/template/spec/containers/0/env/0/value":
			sawEnv = true
		case "/spec/template/spec/priorityClassName":
			sawPriority = entry["before"] == "low" && entry["after"] == "high"
		}
	}
	if !sawEnv || !sawPriority {
		t.Fatalf("preview should report the env change and the priority values: %s", text)
	}
}

// The API server's Invalid message quotes the whole object it tried to store,
// including values the caller never submitted.
func invalidSecretError(kind string) error {
	return apierrors.NewInvalid(schema.GroupKind{Kind: kind}, "db", field.ErrorList{
		field.Invalid(field.NewPath("patch"), `{"data":{"password":"aHVudGVyMg=="},"metadata":{"annotations":{"last-applied":"hunter2"}}}`, "illegal base64 data at input byte 7"),
	})
}

func TestSecretInvalidErrorKeepsTheReasonNotTheValue(t *testing.T) {
	assertExplains := func(t *testing.T, text string) {
		t.Helper()
		assertNoSecretValues(t, text)
		if !strings.Contains(text, "patch") || !strings.Contains(text, "illegal base64 data at input byte 7") {
			t.Fatalf("error should keep the field and the reason: %s", text)
		}
	}
	t.Run("patch", func(t *testing.T) {
		fakeDyn := setupSecretResource(t, secretWithLastApplied("aHVudGVyMg=="))
		fakeDyn.PrependReactor("patch", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, invalidSecretError("Secret")
		})
		_, _, err := handlePatchResource(context.Background(), nil, patchResourceInput{
			Kind: "Secret", Namespace: "prod", Name: "db",
			PatchType: "merge", Patch: `{"data":{"password":"newpass!"}}`,
		})
		if err == nil || !apierrors.IsInvalid(err) {
			t.Fatalf("error = %v, want Invalid", err)
		}
		assertExplains(t, err.Error())
	})

	applyYAML := "apiVersion: v1\nkind: Secret\nmetadata:\n  name: db\n  namespace: prod\ndata:\n  password: newpass!\n"
	t.Run("apply", func(t *testing.T) {
		fakeDyn := setupSecretResource(t)
		fakeDyn.PrependReactor("patch", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, invalidSecretError("Secret")
		})
		_, _, err := handleApplyResource(context.Background(), nil, applyResourceInput{YAML: applyYAML})
		if err == nil {
			t.Fatal("want error")
		}
		assertExplains(t, err.Error())
	})

	t.Run("apply multi-document", func(t *testing.T) {
		fakeDyn := setupSecretResource(t)
		fakeDyn.PrependReactor("patch", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, invalidSecretError("Secret")
		})
		res, _, err := handleApplyResource(context.Background(), nil, applyResourceInput{YAML: applyYAML + "---\n" + applyYAML})
		if err != nil {
			t.Fatalf("handleApplyResource: %v", err)
		}
		assertExplains(t, toolResultText(t, res))
	})

	t.Run("other kinds keep the full message", func(t *testing.T) {
		gvr := schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
		dyn := setupMCPDynamicResource(t, gvr, "ConfigMapList", k8s.APIResource{
			Version: "v1", Kind: "ConfigMap", Name: "configmaps", Namespaced: true,
			Verbs: []string{"get", "list", "patch"},
		}, &unstructured.Unstructured{Object: map[string]any{
			"apiVersion": "v1", "kind": "ConfigMap",
			"metadata": map[string]any{"name": "db", "namespace": "prod"},
		}})
		dyn.(*dynamicfake.FakeDynamicClient).PrependReactor("patch", "configmaps", func(clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, invalidSecretError("ConfigMap")
		})
		_, _, err := handlePatchResource(context.Background(), nil, patchResourceInput{
			Kind: "ConfigMap", Namespace: "prod", Name: "db",
			PatchType: "merge", Patch: `{"data":{"k":"v"}}`,
		})
		if err == nil || !strings.Contains(err.Error(), `\"password\"`) {
			t.Fatalf("error = %v, want the API server's message unchanged", err)
		}
	})
}

func TestWriteToolLogsLeaveOutManifestsAndPatches(t *testing.T) {
	var buf bytes.Buffer
	defer log.SetOutput(log.Writer())
	log.SetOutput(&buf)
	setupSecretResource(t, secretWithLastApplied("aHVudGVyMg=="))

	patch := logToolCall("patch_resource", handlePatchResource)
	if _, _, err := patch(context.Background(), &mcpsdk.CallToolRequest{}, patchResourceInput{
		Kind: "Secret", Namespace: "prod", Name: "db",
		PatchType: "merge", Patch: `{"stringData":{"password":"newpass"}}`,
	}); err != nil {
		t.Fatalf("patch: %v", err)
	}
	apply := logToolCall("apply_resource", handleApplyResource)
	_, _, _ = apply(context.Background(), &mcpsdk.CallToolRequest{}, applyResourceInput{
		YAML: "apiVersion: v1\nkind: Secret\nmetadata:\n  name: db\n  namespace: prod\nstringData:\n  password: hunter2\n",
	})
	logged := buf.String()
	assertNoSecretValues(t, logged)
	if !strings.Contains(logged, `"name":"db"`) {
		t.Fatalf("the log should still name the target: %s", logged)
	}
	if !strings.Contains(logged, "Secret prod/db]") {
		t.Fatalf("the apply log should name each document's target: %s", logged)
	}
}

func TestSecretFieldErrorsKeepTheirExplanationNotTheValue(t *testing.T) {
	invalid := func(cause *field.Error) error {
		return apierrors.NewInvalid(schema.GroupKind{Kind: "Secret"}, "db", field.ErrorList{cause})
	}
	webhook := &apierrors.StatusError{ErrStatus: metav1.Status{
		Status: metav1.StatusFailure, Code: 422, Reason: metav1.StatusReasonInvalid,
		Details: &metav1.StatusDetails{Causes: []metav1.StatusCause{
			{Type: "WeakPassword", Field: "data.password", Message: "weak password: QZweak5150"},
		}},
	}}
	cases := []struct {
		name     string
		err      error
		want     string
		withheld []string
	}{
		{"immutable", invalid(field.Forbidden(field.NewPath("data"), "field is immutable when `immutable` is set")),
			"data FieldValueForbidden: field is immutable when `immutable` is set", nil},
		{"too long", invalid(field.TooLong(field.NewPath("data"), "", 1048576)),
			"data FieldValueTooLong: may not be more than 1048576 bytes", nil},
		{"explanation repeats the value", invalid(field.Invalid(field.NewPath("data", "password"), "QZrepeated77", "password QZrepeated77 was used before")),
			"data.password FieldValueInvalid", []string{"QZrepeated77"}},
		{"a webhook's own words", invalid(&field.Error{Type: "WeakPassword", Field: "data.password", BadValue: field.OmitValueType{}, Detail: "weak password: QZweak5150"}),
			"data.password. Radar left out", []string{"QZweak5150"}},
		{"any kind printing a quoted value", invalid(&field.Error{Type: field.ErrorTypeTooMany, Field: "data", BadValue: "QZtooMany88", Detail: "must have at most 1 item"}),
			"data FieldValueTooMany: must have at most 1 item", []string{"QZtooMany88"}},
		{"raw webhook cause", webhook, "(Invalid, HTTP 422): data.password.", []string{"QZweak5150", "WeakPassword"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakeDyn := setupSecretResource(t, secretWithLastApplied("aHVudGVyMg=="))
			fakeDyn.PrependReactor("patch", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) {
				return true, nil, tc.err
			})
			_, _, err := handlePatchResource(context.Background(), nil, patchResourceInput{
				Kind: "Secret", Namespace: "prod", Name: "db",
				PatchType: "merge", Patch: `{"stringData":{"other":"x"}}`,
			})
			if err == nil || !apierrors.IsInvalid(err) {
				t.Fatalf("error = %v, want Invalid", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error should contain %q: %v", tc.want, err)
			}
			for _, value := range tc.withheld {
				if strings.Contains(err.Error(), value) {
					t.Fatalf("error carries %q: %v", value, err)
				}
			}
		})
	}
}

func TestMalformedSecretYAMLErrorDoesNotQuoteValues(t *testing.T) {
	setupSecretResource(t)
	for _, manifest := range []string{
		"apiVersion: v1\nkind: Secret\nmetadata:\n  name: db\n  namespace: prod\nstringData:\n  password: !!int hunter2\n",
		"apiVersion: v1\nkind: !!str Secret\nmetadata:\n  name: db\n  namespace: prod\nstringData:\n  password: !!int hunter2\n",
		"apiVersion: v1\nkind: Secret\nmetadata:\n  name: db\n  namespace: prod\nstringData: {null: hunter2}\n",
	} {
		_, _, err := handleApplyResource(context.Background(), nil, applyResourceInput{YAML: manifest})
		if err == nil {
			t.Fatalf("want a parse error for %q", manifest)
		}
		assertNoSecretValues(t, err.Error())
	}
}

// A webhook or RBAC denial is free text that can quote the Secret, whatever
// was read before the write, so only the reason and code stay.
func TestSecretWebhookDenialKeepsOnlyTheReason(t *testing.T) {
	stored := base64.StdEncoding.EncodeToString([]byte("QZstoredPass41"))
	fakeDyn := setupSecretResource(t, secretWithLastApplied(stored))
	fakeDyn.PrependReactor("patch", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, &apierrors.StatusError{ErrStatus: metav1.Status{
			Status: metav1.StatusFailure, Code: 403, Reason: metav1.StatusReasonForbidden,
			Message: `admission webhook "policy" denied the request: password QZstoredPass41 and QZrotated55 are reused`,
		}}
	})
	_, _, err := handlePatchResource(context.Background(), nil, patchResourceInput{
		Kind: "Secret", Namespace: "prod", Name: "db",
		PatchType: "merge", Patch: `{"stringData":{"password":"QZnewPass9000"}}`,
	})
	if err == nil || !apierrors.IsForbidden(err) {
		t.Fatalf("error = %v, want Forbidden", err)
	}
	for _, value := range []string{"QZstoredPass41", "QZrotated55", "QZnewPass9000"} {
		if strings.Contains(err.Error(), value) {
			t.Fatalf("error carries %q: %v", value, err)
		}
	}
	if !strings.Contains(err.Error(), "Kubernetes rejected the Secret patch (Forbidden, HTTP 403)") {
		t.Fatalf("error should keep the reason and code: %v", err)
	}
}

func TestSecretStatusOmitsUntrustedWebhookText(t *testing.T) {
	const marker = "syntheticPrivateValue"
	for _, message := range []string{"Forbidden: " + marker, "Invalid value: \"other\": " + marker, "Required value: " + marker} {
		err := &apierrors.StatusError{ErrStatus: metav1.Status{
			Code: 409, Reason: metav1.StatusReasonConflict, Message: marker,
			Details: &metav1.StatusDetails{Name: marker, Group: marker, Kind: marker, Causes: []metav1.StatusCause{
				{Field: "data.password", Type: "FieldValueForbidden", Message: message},
				{Field: marker, Type: "FieldValue" + marker, Message: marker},
				{Field: "data." + marker},
				{Field: ".data.password", Type: metav1.CauseTypeFieldManagerConflict, Message: marker},
			}},
		}}
		clean := secretWriteError(context.Background(), err, "apply", "prod", secretWithLastApplied("aHVudGVyMg=="), nil, false)
		out, _ := json.Marshal(applyFailureEntry(2, clean))
		if !apierrors.IsConflict(clean) || strings.Contains(string(out), marker) || !strings.Contains(string(out), "ssa_field_ownership_conflict") || !strings.Contains(string(out), `"field":".data.password"`) {
			t.Errorf("bad conflict result: %s", out)
		}
	}
}

func TestApplyLogNamesTheNamespaceTheApplyUses(t *testing.T) {
	got := appliedTargets(applyResourceInput{
		Namespace: "staging",
		YAML:      "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app\n  namespace: prod\n",
	})
	if !strings.Contains(got, "ConfigMap staging/app") {
		t.Fatalf("appliedTargets = %q, want the namespace argument to win", got)
	}
}

func TestSecretWriteDiagnostics(t *testing.T) {
	known := secretWithLastApplied("aHVudGVyMg==")
	known.Object["data"].(map[string]any)["tls.crt"] = "hidden"
	err := apierrors.NewInvalid(schema.GroupKind{Kind: "Secret"}, "db", field.ErrorList{
		field.Invalid(field.NewPath("data").Key("tls.crt"), "hunter2", "field is immutable"),
	})
	msg := secretWriteError(context.Background(), err, "apply", "prod", known, nil, false).Error()
	assertNoSecretValues(t, msg)
	if !strings.Contains(msg, "data[tls.crt] FieldValueInvalid: field is immutable") {
		t.Fatal(msg)
	}
	if !errors.Is(secretWriteError(context.Background(), fmt.Errorf("hunter2: %w", context.DeadlineExceeded), "patch", "prod", nil, nil, false), context.DeadlineExceeded) {
		t.Fatal("lost deadline")
	}
	setupSecretResource(t)
	for doc, want := range map[string]string{
		"kind: Secret\nmetadata: {name: db}": "apiVersion",
		"kind: Secret\napiVersion: v1":       "metadata.name",
		"kind: Secret\napiVersion: v1\nmetadata: {name: db, namespace: prod}\ndata: {x: null}": "hidden or null",
		"kind: Secret\napiVersion: v1\nmetadata: {name: db}\n  password: hunter2":              "line ",
	} {
		_, _, err := handleApplyResource(context.Background(), nil, applyResourceInput{YAML: doc})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		} else {
			assertNoSecretValues(t, err.Error())
		}
	}
}

func TestSecretReadFailureIsNotACreate(t *testing.T) {
	fake := setupSecretResource(t, secretWithLastApplied("aHVudGVyMg=="))
	fake.PrependReactor("get", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("hunter2")
	})
	res, _, err := handlePatchResource(context.Background(), nil, patchResourceInput{
		Kind: "Secret", Namespace: "prod", Name: "db", DryRun: true,
		Patch: `[{"op":"remove","path":"/data/password"}]`,
	})
	if err != nil {
		t.Fatal(err)
	}
	text := toolResultText(t, res)
	assertNoSecretValues(t, text)
	if strings.Contains(text, "previewDiff") || !strings.Contains(text, "unknown_before") || !strings.Contains(text, "preMutationRead") {
		t.Fatal(text)
	}
	var buf bytes.Buffer
	defer log.SetOutput(log.Writer())
	log.SetOutput(&buf)
	fake.PrependReactor("patch", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, secretWithLastApplied("bmV3cGFzcw=="), nil
	})
	res, _, err = handleApplyResource(context.Background(), nil, applyResourceInput{YAML: "apiVersion: v1\nkind: Secret\nmetadata: {name: db, namespace: prod}\nstringData: {password: newpass}"})
	if err != nil {
		t.Fatal(err)
	}
	text = toolResultText(t, res)
	assertNoSecretValues(t, text+buf.String())
	if !strings.Contains(text, "Pre-apply GET failed") || !strings.Contains(buf.String(), "Secret read error omitted") {
		t.Fatalf("%s %s", text, buf.String())
	}
}

func TestSecretCreateVerificationAndPreview(t *testing.T) {
	for _, verify := range []bool{true, false} {
		t.Run(fmt.Sprint(verify), func(t *testing.T) {
			setupSecretResource(t)
			res, _, err := handleApplyResource(context.Background(), nil, applyResourceInput{
				Mode: "create", Verify: &verify, DryRun: true,
				YAML: "apiVersion: v1\nkind: Secret\nmetadata: {name: db, namespace: prod}\ndata: {password: aHVudGVyMg==}",
			})
			if err != nil {
				t.Fatal(err)
			}
			text := toolResultText(t, res)
			assertNoSecretValues(t, text)
			if strings.Contains(text, "verification") != verify || strings.Contains(text, "/data/password") != verify {
				t.Fatal(text)
			}
		})
	}
}

func TestSecretPreviewRemovalAndLimit(t *testing.T) {
	before := secretWithLastApplied("aHVudGVyMg==")
	after := before.DeepCopy()
	delete(after.Object, "data")
	for i := range 14 {
		before.Object["data"].(map[string]any)[fmt.Sprintf("k%02d", i)] = "hunter2"
	}
	diff := beforeAfterPreviewDiff(before, after)
	body, _ := json.Marshal(diff)
	assertNoSecretValues(t, string(body))
	entries := diff["differences"].([]map[string]any)
	if diff["truncated"] != true || len(entries) != 12 || entries[0]["path"] != "/data/k00" || entries[11]["path"] != "/data/k11" || entries[0]["type"] != "removed" {
		t.Fatal(string(body))
	}
	// An exact fit is complete unless another field follows the data keys.
	before.Object["data"] = map[string]any{}
	for i := range 12 {
		before.Object["data"].(map[string]any)[fmt.Sprintf("k%02d", i)] = "hunter2"
	}
	if exact := beforeAfterPreviewDiff(before, after); exact["truncated"] != nil {
		t.Fatal(exact)
	}
	after.SetLabels(map[string]string{"owner": "app"})
	if more := beforeAfterPreviewDiff(before, after); more["truncated"] != true {
		t.Fatal(more)
	}
}

func TestSecretCauseKnownKeys(t *testing.T) {
	before := secretWithLastApplied("aHVudGVyMg==")
	before.Object["data"].(map[string]any)["prior"] = "hunter2"
	desired := &unstructured.Unstructured{Object: map[string]any{"stringData": map[string]any{"new.key": "newpass"}}}
	for _, field := range []string{"data[tls.key]", ".data.prior", "data[new.key]"} {
		if got := secretCauseField(field, []*unstructured.Unstructured{desired, before}); got != field {
			t.Errorf("%s became %s", field, got)
		}
	}
	err := apierrors.NewBadRequest("hunter2: illegal base64 data at input byte 7")
	msg := secretWriteError(context.Background(), err, "create", "prod", nil, desired, false).Error()
	assertNoSecretValues(t, msg)
	if !strings.Contains(msg, "illegal base64 data at input byte 7") {
		t.Fatal(msg)
	}
}

func TestSecretImmutablePreview(t *testing.T) {
	before := secretWithLastApplied("aHVudGVyMg==")
	after := before.DeepCopy()
	after.Object["immutable"] = true
	for i := range 14 {
		after.Object["data"].(map[string]any)[fmt.Sprintf("k%02d", i)] = "hunter2"
	}
	got := buildMutationVerification(context.Background(), nil, mutationVerificationOptions{Before: before, Post: after, PreviewDiff: true, GVR: secretsGVR})
	body, _ := json.Marshal(got)
	assertNoSecretValues(t, string(body))
	entries := got["previewDiff"].(map[string]any)["differences"].([]map[string]any)
	if len(entries) != 12 || entries[0]["path"] != "/immutable" || entries[0]["after"] != true || got["resource"].(map[string]any)["immutable"] != true {
		t.Fatal(string(body))
	}
}

func TestSecretPatchProtectsDataBeforeDispatch(t *testing.T) {
	client := setupSecretResource(t, secretWithLastApplied("aHVudGVyMg=="))
	client.ClearActions()
	for _, dry := range []bool{false, true} {
		for _, verify := range []bool{false, true} {
			check := func(op jsonPatchOperation, want string) {
				t.Helper()
				body, _ := json.Marshal([]jsonPatchOperation{op})
				_, _, err := handlePatchResource(context.Background(), nil, patchResourceInput{
					Kind: "Secret", Namespace: "prod", Name: "db", Patch: string(body), DryRun: dry, Verify: &verify,
				})
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Fatalf("dry %v verify %v %s: got %v, want %q", dry, verify, body, err, want)
				}
			}
			for _, op := range []string{"move", "copy"} {
				for _, from := range []string{"/data/password", "/stringData/password", "/metadata/annotations/kubectl.kubernetes.io~1last-applied-configuration"} {
					check(jsonPatchOperation{Op: op, From: from, Path: "/metadata/annotations/fixture"}, "cannot copy or move")
				}
			}
			check(jsonPatchOperation{Op: "move", From: "old", Path: "/data/new"}, "must start with /")
			check(jsonPatchOperation{Op: "copy", From: "/data/old", Path: "new"}, "must start with /")
			check(jsonPatchOperation{Op: "remove", Path: "key"}, "must start with /")
		}
	}
	if len(client.Actions()) != 0 {
		t.Fatal("rejected patch contacted Kubernetes")
	}
	for _, op := range []jsonPatchOperation{
		{Op: "move", From: "/data/old", Path: "/data/new"},
		{Op: "copy", From: "/metadata/labels/app", Path: "/metadata/labels/component"},
	} {
		if err := validateSecretPatchOperation(op); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSecretConflictVerifiesLiveOwner(t *testing.T) {
	before := secretWithLastApplied("aHVudGVyMg==")
	before.Object["metadata"].(map[string]any)["managedFields"] = []any{
		map[string]any{"manager": "helm", "fieldsV1": map[string]any{"f:data": map[string]any{"f:password": map[string]any{}}}},
	}
	for _, tc := range []struct {
		key, manager string
		live         *unstructured.Unstructured
		want         bool
	}{
		{"password", "helm", before, true},
		{"username", "helm", before, false},
		{"password", "hunter2", before, false},
		{"password", "helm", nil, false},
	} {
		cause := metav1.StatusCause{Type: metav1.CauseTypeFieldManagerConflict, Field: ".data." + tc.key, Message: fmt.Sprintf(`conflict with "%s" using v1`, tc.manager)}
		status := metav1.Status{Code: 409, Reason: metav1.StatusReasonConflict, Details: &metav1.StatusDetails{Causes: []metav1.StatusCause{cause}}}
		clean := secretWriteError(context.Background(), &apierrors.StatusError{ErrStatus: status}, "apply", "prod", tc.live, before, false)
		if strings.Contains(clean.Error(), `conflict with "helm"`) != tc.want || !apierrors.IsConflict(clean) {
			t.Fatal(clean)
		}
		assertNoSecretValues(t, clean.Error())
	}
	err := secretWriteError(context.Background(), fmt.Errorf("hunter2: %w", io.EOF), "patch", "prod", nil, nil, false)
	assertNoSecretValues(t, err.Error())
	if !strings.Contains(err.Error(), "outcome is unknown") {
		t.Fatal(err)
	}
}

func TestSecretWriteNamespaceDiagnostics(t *testing.T) {
	t.Cleanup(k8s.SetTestProtectedNamespace("https://api.example", "radar"))
	user := pkgauth.ContextWithUser(context.Background(), &pkgauth.User{Username: "alice"})
	refused := apierrors.NewForbidden(corev1.Resource("secrets"), "db", errors.New("hunter2"))
	for _, action := range []string{"patch", "apply", "create"} {
		for _, ns := range []string{"radar", "other"} {
			got := secretWriteError(user, refused, action, ns, nil, nil, false)
			if !apierrors.IsForbidden(got) || k8s.IsBlockedRefusal(got.Error()) {
				t.Errorf("%s %s: %v", action, ns, got)
			}
			assertNoSecretValues(t, got.Error())
		}
	}
	missing := apierrors.NewNotFound(corev1.Resource("namespaces"), "prod")
	for _, ns := range []string{"prod", "other"} {
		got := secretWriteError(user, missing, "create", ns, nil, nil, false)
		if !apierrors.IsNotFound(got) || strings.Contains(got.Error(), `"prod"`) != (ns == "prod") {
			t.Errorf("%s: %v", ns, got)
		}
	}
}

func TestSecretApplyConflictWithVerificationOff(t *testing.T) {
	before := secretWithLastApplied("aHVudGVyMg==")
	before.Object["metadata"].(map[string]any)["managedFields"] = []any{
		map[string]any{"manager": "helm", "fieldsV1": map[string]any{"f:data": map[string]any{"f:password": map[string]any{}}}},
	}
	client := setupSecretResource(t, before)
	client.ClearActions()
	client.PrependReactor("patch", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, &apierrors.StatusError{ErrStatus: metav1.Status{Code: 409, Reason: metav1.StatusReasonConflict, Details: &metav1.StatusDetails{
			Causes: []metav1.StatusCause{{Type: metav1.CauseTypeFieldManagerConflict, Field: ".data.password", Message: `conflict with "helm"`}},
		}}}
	})
	verify := false
	_, _, err := handleApplyResource(context.Background(), nil, applyResourceInput{Verify: &verify, YAML: "apiVersion: v1\nkind: Secret\nmetadata: {name: db, namespace: prod}\nstringData: {password: newpass}"})
	if err == nil || !strings.Contains(err.Error(), `conflict with "helm"`) {
		t.Fatalf("missing owner: %v", err)
	}
	assertNoSecretValues(t, err.Error())
	if actions := client.Actions(); len(actions) != 2 || actions[0].GetVerb() != "get" || actions[1].GetVerb() != "patch" {
		t.Fatal("expected one GET and one PATCH")
	}
}

func TestSecretLabelPreviewThroughMCP(t *testing.T) {
	dyn := setupSecretResource(t, secretWithLastApplied("aHVudGVyMg=="))
	client := connectTestServer(t)
	result, err := client.CallTool(context.Background(), &mcpsdk.CallToolParams{
		Name: "patch_resource",
		Arguments: map[string]any{
			"kind": "Secret", "name": "db", "namespace": "prod", "dry_run": true,
			"patch_type": "merge", "patch": `{"metadata":{"labels":{"owner":"app"}}}`,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	text := toolResultText(t, result)
	assertNoSecretValues(t, text)
	if result.IsError || !strings.Contains(text, "No changes were saved") || strings.Contains(text, `"data":`) {
		t.Fatal(text)
	}
	verification := verificationOf(t, text)
	assertSecretResourceKeysOnly(t, verification)
	if changes := previewEntries(t, verification); len(changes) != 1 || changes[0]["path"] != "/metadata/labels/owner" || changes[0]["after"] != "app" {
		t.Fatal(text)
	}
	for _, action := range dyn.Actions() {
		if patch, ok := action.(clienttesting.PatchActionImpl); ok {
			if dry := patch.GetPatchOptions().DryRun; len(dry) != 1 || dry[0] != metav1.DryRunAll {
				t.Fatalf("patch DryRun = %v", dry)
			}
			return
		}
	}
	t.Fatal("missing patch request")
}

func TestSecretStringDataVerification(t *testing.T) {
	after := secretWithLastApplied("bmV3cGFzcw==")
	ops := []jsonPatchOperation{{Op: "add", Path: "/stringData"}, {Op: "add", Path: "/stringData/password"}}
	for _, entry := range verifyJSONPatchOperations(nil, after, ops, "") {
		if entry["status"] != "not_checked" || entry["value_matched"] != nil || entry["note"] == nil {
			t.Fatal(entry)
		}
	}
	after.SetAPIVersion("example.com/v1")
	if got := verifyJSONPatchOperations(nil, after, ops, "")[0]["status"]; got != "missing_after" {
		t.Fatal(got)
	}
}

func TestSecretWriteOutcome(t *testing.T) {
	for _, failure := range []error{io.EOF, context.DeadlineExceeded, context.Canceled, apierrors.NewTimeoutError("hunter2", 0), apierrors.NewInternalError(errors.New("hunter2"))} {
		for _, dry := range []bool{false, true} {
			msg := secretWriteError(context.Background(), failure, "patch", "prod", nil, nil, dry).Error()
			assertNoSecretValues(t, msg)
			if strings.Contains(msg, "rejected") || strings.Contains(msg, "outcome is unknown") == dry || strings.Contains(msg, "No changes were saved") != dry {
				t.Errorf("dry=%v: %s", dry, msg)
			}
		}
	}
}

func TestSecretBatchDryRunFailure(t *testing.T) {
	dyn := setupSecretResource(t, secretWithLastApplied("aHVudGVyMg=="))
	dyn.PrependReactor("patch", "secrets", func(action clienttesting.Action) (bool, runtime.Object, error) {
		if action.(clienttesting.PatchAction).GetName() == "other" {
			return true, nil, io.EOF
		}
		return true, secretWithLastApplied("bmV3cGFzcw=="), nil
	})
	const doc = "apiVersion: v1\nkind: Secret\nmetadata: {name: %s, namespace: prod}\n"
	res, _, err := handleApplyResource(context.Background(), nil, applyResourceInput{DryRun: true, YAML: fmt.Sprintf(doc+"---\n"+doc, "db", "other")})
	if err != nil {
		t.Fatal(err)
	}
	got := decodeToolResult(t, res)
	rows := got["resources"].([]any)
	if got["status"] != "partial_failure" || got["dry_run"] != true || !strings.Contains(got["message"].(string), "No changes were saved") ||
		rows[0].(map[string]any)["status"] != "previewed" || !strings.Contains(rows[1].(map[string]any)["error"].(string), "No changes were saved") {
		t.Fatal(got)
	}
}
