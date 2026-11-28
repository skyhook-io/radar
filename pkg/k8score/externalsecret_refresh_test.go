package k8score

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"
)

var (
	externalSecretV1GVR      = schema.GroupVersionResource{Group: "external-secrets.io", Version: "v1", Resource: "externalsecrets"}
	externalSecretV1Beta1GVR = schema.GroupVersionResource{Group: "external-secrets.io", Version: "v1beta1", Resource: "externalsecrets"}
	coreSecretsGVR           = schema.GroupVersionResource{Group: "", Version: "v1", Resource: "secrets"}
)

func makeTestExternalSecret(version string, mutate func(*unstructured.Unstructured)) *unstructured.Unstructured {
	es := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "external-secrets.io/" + version,
		"kind":       "ExternalSecret",
		"metadata": map[string]any{
			"name":            "db-creds",
			"namespace":       "payments",
			"uid":             "es-uid-1",
			"resourceVersion": "99",
			"labels":          map[string]any{"app": "billing"},
			"annotations": map[string]any{
				"argocd.argoproj.io/tracking-id": "payments:external-secrets.io/ExternalSecret:payments/db-creds",
			},
		},
		"spec": map[string]any{
			"refreshInterval": "1h",
			"secretStoreRef":  map[string]any{"name": "vault", "kind": "ClusterSecretStore"},
			"target":          map[string]any{"name": "db-password-secret"},
			"data": []any{
				map[string]any{
					"secretKey": "password",
					"remoteRef": map[string]any{"key": "prod/db", "property": "password"},
				},
			},
		},
		"status": map[string]any{
			"refreshTime":           "2026-11-28T10:00:00Z",
			"syncedResourceVersion": "1-prev-hash",
			"conditions": []any{
				map[string]any{
					"type":    "Ready",
					"status":  "True",
					"reason":  "SecretSynced",
					"message": "Secret was synced",
				},
			},
		},
	}}
	if mutate != nil {
		mutate(es)
	}
	return es
}

func newExternalSecretClient(objects ...runtime.Object) *dynamicfake.FakeDynamicClient {
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		externalSecretV1GVR:      "ExternalSecretList",
		externalSecretV1Beta1GVR: "ExternalSecretList",
		coreSecretsGVR:           "SecretList",
	}, objects...)
}

func assertNoSecretAccess(t *testing.T, client *dynamicfake.FakeDynamicClient) {
	t.Helper()
	for _, a := range client.Actions() {
		if a.GetResource().Resource == "secrets" {
			t.Fatalf("unexpected Secret access: %s %v", a.GetVerb(), a.GetResource())
		}
	}
}

func TestRefreshExternalSecret_SupportedServedVersionsAndNoOtherMutations(t *testing.T) {
	fixedNow := time.Unix(1795881600, 0).UTC()

	for _, tc := range []struct {
		name    string
		gvr     schema.GroupVersionResource
		version string
	}{
		{name: "external-secrets.io/v1", gvr: externalSecretV1GVR, version: "v1"},
		{name: "external-secrets.io/v1beta1", gvr: externalSecretV1Beta1GVR, version: "v1beta1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			es := makeTestExternalSecret(tc.version, nil)
			origSpec := es.DeepCopy().Object["spec"]
			origLabels := es.DeepCopy().GetLabels()
			secret := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "v1",
				"kind":       "Secret",
				"metadata":   map[string]any{"name": "db-password-secret", "namespace": "payments"},
				"data":       map[string]any{"password": "c2VjcmV0"},
			}}
			client := newExternalSecretClient(es, secret)

			client.PrependReactor("patch", "externalsecrets", func(a clienttesting.Action) (bool, runtime.Object, error) {
				pa := a.(clienttesting.PatchAction)
				if pa.GetResource() != tc.gvr {
					t.Fatalf("patched GVR = %v, want %v", pa.GetResource(), tc.gvr)
				}
				if pa.GetPatchType() != types.MergePatchType {
					t.Fatalf("patch type = %s, want merge", pa.GetPatchType())
				}
				var body map[string]any
				if err := json.Unmarshal(pa.GetPatch(), &body); err != nil {
					t.Fatalf("unmarshal patch: %v", err)
				}
				wantBody := map[string]any{
					"metadata": map[string]any{
						"uid":             "es-uid-1",
						"resourceVersion": "99",
						"annotations": map[string]any{
							ExternalSecretForceSyncAnnotation: "1795881600",
						},
					},
				}
				if !reflect.DeepEqual(body, wantBody) {
					t.Fatalf("patch body = %#v, want %#v", body, wantBody)
				}
				return false, nil, nil
			})

			res, err := RefreshExternalSecret(context.Background(), client, ExternalSecretRefreshRequest{
				GVR:       tc.gvr,
				Namespace: "payments",
				Name:      "db-creds",
				UID:       "es-uid-1",
				Now:       fixedNow,
			})
			if err != nil {
				t.Fatalf("RefreshExternalSecret: %v", err)
			}
			assertNoSecretAccess(t, client)

			if !res.PatchAdmitted || res.ForceSyncMarker != "1795881600" || res.UID != "es-uid-1" {
				t.Fatalf("unexpected result: %+v", res)
			}
			if res.APIVersion != "external-secrets.io/"+tc.version {
				t.Fatalf("APIVersion = %q, want external-secrets.io/%s", res.APIVersion, tc.version)
			}
			if res.ObservedSyncStatus.Ready != "True" || res.ObservedSyncStatus.Reason != "SecretSynced" ||
				res.ObservedSyncStatus.RefreshTime != "2026-11-28T10:00:00Z" ||
				res.ObservedSyncStatus.SyncedResourceVersion != "1-prev-hash" {
				t.Fatalf("ObservedSyncStatus = %+v, want prior controller status kept separate", res.ObservedSyncStatus)
			}

			stored, err := client.Resource(tc.gvr).Namespace("payments").Get(context.Background(), "db-creds", metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(stored.Object["spec"], origSpec) {
				t.Fatalf("spec mutated: got %#v, want %#v", stored.Object["spec"], origSpec)
			}
			if !reflect.DeepEqual(stored.GetLabels(), origLabels) {
				t.Fatalf("labels mutated: got %#v, want %#v", stored.GetLabels(), origLabels)
			}
			anns := stored.GetAnnotations()
			if anns["argocd.argoproj.io/tracking-id"] != "payments:external-secrets.io/ExternalSecret:payments/db-creds" {
				t.Fatalf("existing annotation lost: %#v", anns)
			}
			if anns[ExternalSecretForceSyncAnnotation] != "1795881600" {
				t.Fatalf("force-sync annotation = %q, want 1795881600", anns[ExternalSecretForceSyncAnnotation])
			}
		})
	}

	t.Run("rejects unsupported served version and wrong group", func(t *testing.T) {
		for _, badGVR := range []schema.GroupVersionResource{
			{Group: "external-secrets.io", Version: "v1alpha1", Resource: "externalsecrets"},
			{Group: "external-secrets.io", Version: "", Resource: "externalsecrets"},
			{Group: "other.io", Version: "v1", Resource: "externalsecrets"},
			{Group: "external-secrets.io", Version: "v1", Resource: "clusterexternalsecrets"},
		} {
			client := newExternalSecretClient()
			_, err := RefreshExternalSecret(context.Background(), client, ExternalSecretRefreshRequest{
				GVR:       badGVR,
				Namespace: "payments",
				Name:      "db-creds",
			})
			if !errors.Is(err, ErrExternalSecretUnsupportedGVR) || len(client.Actions()) != 0 {
				t.Fatalf("gvr=%v actions=%d err=%v, want ErrExternalSecretUnsupportedGVR", badGVR, len(client.Actions()), err)
			}
		}
	})

	t.Run("marker collision advances value and missing returned marker fails validation", func(t *testing.T) {
		es := makeTestExternalSecret("v1", func(u *unstructured.Unstructured) {
			anns := u.GetAnnotations()
			anns[ExternalSecretForceSyncAnnotation] = "1795881600"
			u.SetAnnotations(anns)
		})
		client := newExternalSecretClient(es)
		res, err := RefreshExternalSecret(context.Background(), client, ExternalSecretRefreshRequest{
			GVR:       externalSecretV1GVR,
			Namespace: "payments",
			Name:      "db-creds",
			Now:       fixedNow,
		})
		if err != nil {
			t.Fatalf("RefreshExternalSecret: %v", err)
		}
		if !res.PatchAdmitted || res.ForceSyncMarker == "1795881600" || res.ForceSyncMarker == "" {
			t.Fatalf("expected distinct force-sync marker, got %+v", res)
		}

		// Admission strips or alters the returned marker -> ErrExternalSecretMarkerNotStored.
		client2 := newExternalSecretClient(makeTestExternalSecret("v1", nil))
		client2.PrependReactor("patch", "externalsecrets", func(clienttesting.Action) (bool, runtime.Object, error) {
			stripped := makeTestExternalSecret("v1", nil)
			stripped.SetResourceVersion("100")
			return true, stripped, nil
		})
		res2, err := RefreshExternalSecret(context.Background(), client2, ExternalSecretRefreshRequest{
			GVR:       externalSecretV1GVR,
			Namespace: "payments",
			Name:      "db-creds",
			Now:       fixedNow,
		})
		if !errors.Is(err, ErrExternalSecretMarkerNotStored) || res2.PatchAdmitted {
			t.Fatalf("res=%+v err=%v, want ErrExternalSecretMarkerNotStored with PatchAdmitted=false", res2, err)
		}
	})
}

func TestRefreshExternalSecret_InsufficientGrants(t *testing.T) {
	t.Run("forbidden on get", func(t *testing.T) {
		client := newExternalSecretClient(makeTestExternalSecret("v1", nil))
		client.PrependReactor("get", "externalsecrets", func(clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(externalSecretV1GVR.GroupResource(), "db-creds", errors.New("cannot get externalsecrets"))
		})
		_, err := RefreshExternalSecret(context.Background(), client, ExternalSecretRefreshRequest{
			GVR:       externalSecretV1GVR,
			Namespace: "payments",
			Name:      "db-creds",
		})
		if !apierrors.IsForbidden(err) || len(patchActions(client)) != 0 {
			t.Fatalf("patches=%d err=%v, want Forbidden", len(patchActions(client)), err)
		}
		assertNoSecretAccess(t, client)
	})

	t.Run("forbidden on patch", func(t *testing.T) {
		client := newExternalSecretClient(makeTestExternalSecret("v1", nil))
		client.PrependReactor("patch", "externalsecrets", func(clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(externalSecretV1GVR.GroupResource(), "db-creds", errors.New("cannot patch externalsecrets"))
		})
		_, err := RefreshExternalSecret(context.Background(), client, ExternalSecretRefreshRequest{
			GVR:       externalSecretV1GVR,
			Namespace: "payments",
			Name:      "db-creds",
		})
		if !apierrors.IsForbidden(err) {
			t.Fatalf("err = %v, want Forbidden", err)
		}
		assertNoSecretAccess(t, client)
	})
}

func TestRefreshExternalSecret_StaleUIDIdentityAndTerminating(t *testing.T) {
	t.Run("stale expected UID rejected before patch", func(t *testing.T) {
		client := newExternalSecretClient(makeTestExternalSecret("v1", nil))
		_, err := RefreshExternalSecret(context.Background(), client, ExternalSecretRefreshRequest{
			GVR:       externalSecretV1GVR,
			Namespace: "payments",
			Name:      "db-creds",
			UID:       "stale-uid",
		})
		if !errors.Is(err, ErrExternalSecretUIDMismatch) || len(patchActions(client)) != 0 {
			t.Fatalf("patches=%d err=%v, want ErrExternalSecretUIDMismatch", len(patchActions(client)), err)
		}
	})

	t.Run("stale expected ResourceVersion rejected before patch", func(t *testing.T) {
		client := newExternalSecretClient(makeTestExternalSecret("v1", nil))
		_, err := RefreshExternalSecret(context.Background(), client, ExternalSecretRefreshRequest{
			GVR:             externalSecretV1GVR,
			Namespace:       "payments",
			Name:            "db-creds",
			UID:             "es-uid-1",
			ResourceVersion: "98",
		})
		if !apierrors.IsConflict(err) || len(patchActions(client)) != 0 {
			t.Fatalf("patches=%d err=%v, want Conflict", len(patchActions(client)), err)
		}
	})

	t.Run("patch 409 conflict on concurrent write", func(t *testing.T) {
		client := newExternalSecretClient(makeTestExternalSecret("v1", nil))
		client.PrependReactor("patch", "externalsecrets", func(a clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), "db-creds", errors.New("modified"))
		})
		_, err := RefreshExternalSecret(context.Background(), client, ExternalSecretRefreshRequest{
			GVR:       externalSecretV1GVR,
			Namespace: "payments",
			Name:      "db-creds",
			UID:       "es-uid-1",
		})
		if !apierrors.IsConflict(err) {
			t.Fatalf("err = %v, want Conflict", err)
		}
	})

	t.Run("patch immutable UID rejection on object replacement", func(t *testing.T) {
		client := newExternalSecretClient(makeTestExternalSecret("v1", nil))
		client.PrependReactor("patch", "externalsecrets", func(clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, &apierrors.StatusError{ErrStatus: metav1.Status{
				Status: metav1.StatusFailure,
				Reason: metav1.StatusReasonInvalid,
				Code:   422,
				Details: &metav1.StatusDetails{
					Causes: []metav1.StatusCause{{
						Type:    metav1.CauseTypeFieldValueInvalid,
						Field:   "metadata.uid",
						Message: "Invalid value: \"es-uid-1\": field is immutable",
					}},
				},
			}}
		})
		_, err := RefreshExternalSecret(context.Background(), client, ExternalSecretRefreshRequest{
			GVR:       externalSecretV1GVR,
			Namespace: "payments",
			Name:      "db-creds",
			UID:       "es-uid-1",
		})
		if !errors.Is(err, ErrExternalSecretUIDMismatch) || !apierrors.IsInvalid(err) {
			t.Fatalf("err = %v, want ErrExternalSecretUIDMismatch wrapping Invalid", err)
		}
	})

	t.Run("terminating ExternalSecret rejected before patch", func(t *testing.T) {
		now := metav1.NewTime(time.Unix(1795881600, 0).UTC())
		es := makeTestExternalSecret("v1", func(u *unstructured.Unstructured) {
			u.SetDeletionTimestamp(&now)
		})
		client := newExternalSecretClient(es)
		_, err := RefreshExternalSecret(context.Background(), client, ExternalSecretRefreshRequest{
			GVR:       externalSecretV1GVR,
			Namespace: "payments",
			Name:      "db-creds",
		})
		if !errors.Is(err, ErrExternalSecretTerminating) || len(patchActions(client)) != 0 {
			t.Fatalf("patches=%d err=%v, want ErrExternalSecretTerminating", len(patchActions(client)), err)
		}
	})

	t.Run("mismatched kind or namespace from server rejected before patch", func(t *testing.T) {
		for _, mutate := range []func(*unstructured.Unstructured){
			func(u *unstructured.Unstructured) { u.SetKind("ClusterExternalSecret") },
			func(u *unstructured.Unstructured) { u.SetNamespace("other-ns") },
		} {
			client := newExternalSecretClient()
			client.PrependReactor("get", "externalsecrets", func(clienttesting.Action) (bool, runtime.Object, error) {
				return true, makeTestExternalSecret("v1", mutate), nil
			})
			_, err := RefreshExternalSecret(context.Background(), client, ExternalSecretRefreshRequest{
				GVR:       externalSecretV1GVR,
				Namespace: "payments",
				Name:      "db-creds",
			})
			if err == nil || len(patchActions(client)) != 0 {
				t.Fatalf("patches=%d err=%v, want identity error", len(patchActions(client)), err)
			}
		}
	})
}

func TestRefreshExternalSecret_RefreshPolicySemantics(t *testing.T) {
	supported := []struct {
		name   string
		mutate func(*unstructured.Unstructured)
	}{
		{
			name: "default periodic with omitted refreshInterval",
			mutate: func(u *unstructured.Unstructured) {
				delete(u.Object["spec"].(map[string]any), "refreshInterval")
				delete(u.Object["spec"].(map[string]any), "refreshPolicy")
			},
		},
		{
			name: "explicit Periodic with positive refreshInterval",
			mutate: func(u *unstructured.Unstructured) {
				spec := u.Object["spec"].(map[string]any)
				spec["refreshPolicy"] = "Periodic"
				spec["refreshInterval"] = "15m"
			},
		},
		{
			name: "OnChange with omitted refreshInterval",
			mutate: func(u *unstructured.Unstructured) {
				spec := u.Object["spec"].(map[string]any)
				spec["refreshPolicy"] = "OnChange"
				delete(spec, "refreshInterval")
			},
		},
		{
			name: "OnChange with zero refreshInterval",
			mutate: func(u *unstructured.Unstructured) {
				spec := u.Object["spec"].(map[string]any)
				spec["refreshPolicy"] = "OnChange"
				spec["refreshInterval"] = "0"
			},
		},
	}

	for _, tc := range supported {
		t.Run("supported/"+tc.name, func(t *testing.T) {
			es := makeTestExternalSecret("v1", tc.mutate)
			if err := CheckExternalSecretRefreshable(es); err != nil {
				t.Fatalf("CheckExternalSecretRefreshable: %v", err)
			}
			client := newExternalSecretClient(es)
			res, err := RefreshExternalSecret(context.Background(), client, ExternalSecretRefreshRequest{
				GVR:       externalSecretV1GVR,
				Namespace: "payments",
				Name:      "db-creds",
				Now:       time.Unix(1795881600, 0).UTC(),
			})
			if err != nil || !res.PatchAdmitted {
				t.Fatalf("res=%+v err=%v, want admitted refresh", res, err)
			}
			assertNoSecretAccess(t, client)
		})
	}

	unsupported := []struct {
		name   string
		mutate func(*unstructured.Unstructured)
	}{
		{
			name: "CreatedOnce policy",
			mutate: func(u *unstructured.Unstructured) {
				u.Object["spec"].(map[string]any)["refreshPolicy"] = "CreatedOnce"
			},
		},
		{
			name: "default Periodic with refreshInterval 0",
			mutate: func(u *unstructured.Unstructured) {
				u.Object["spec"].(map[string]any)["refreshInterval"] = "0"
			},
		},
		{
			name: "explicit Periodic with refreshInterval 0s",
			mutate: func(u *unstructured.Unstructured) {
				spec := u.Object["spec"].(map[string]any)
				spec["refreshPolicy"] = "Periodic"
				spec["refreshInterval"] = "0s"
			},
		},
		{
			name: "unknown future refreshPolicy",
			mutate: func(u *unstructured.Unstructured) {
				u.Object["spec"].(map[string]any)["refreshPolicy"] = "ManualOnlyFuture"
			},
		},
		{
			name: "invalid refreshInterval duration",
			mutate: func(u *unstructured.Unstructured) {
				u.Object["spec"].(map[string]any)["refreshInterval"] = "never"
			},
		},
	}

	for _, tc := range unsupported {
		t.Run("unsupported/"+tc.name, func(t *testing.T) {
			es := makeTestExternalSecret("v1", tc.mutate)
			if err := CheckExternalSecretRefreshable(es); !errors.Is(err, ErrExternalSecretRefreshUnsupported) {
				t.Fatalf("CheckExternalSecretRefreshable = %v, want ErrExternalSecretRefreshUnsupported", err)
			}
			client := newExternalSecretClient(es)
			_, err := RefreshExternalSecret(context.Background(), client, ExternalSecretRefreshRequest{
				GVR:       externalSecretV1GVR,
				Namespace: "payments",
				Name:      "db-creds",
			})
			if !errors.Is(err, ErrExternalSecretRefreshUnsupported) || len(patchActions(client)) != 0 {
				t.Fatalf("patches=%d err=%v, want ErrExternalSecretRefreshUnsupported with 0 patches", len(patchActions(client)), err)
			}
			assertNoSecretAccess(t, client)
		})
	}
}
