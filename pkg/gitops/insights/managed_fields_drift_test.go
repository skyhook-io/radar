package insights

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func managedFieldsEntry(manager, subresource string, fieldsV1 map[string]any) map[string]any {
	return map[string]any{
		"manager":     manager,
		"operation":   "Apply",
		"apiVersion":  "apps/v1",
		"fieldsType":  "FieldsV1",
		"fieldsV1":    fieldsV1,
		"subresource": subresource,
	}
}

func ssaResource() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "example.com/v1",
		"kind":       "Widget",
		"metadata": map[string]any{
			"name": "billing", "namespace": "prod",
			"managedFields": []any{
				managedFieldsEntry("argocd-controller", "", map[string]any{
					"f:spec": map[string]any{
						"f:template": map[string]any{
							"f:spec": map[string]any{
								"f:containers": map[string]any{
									`k:{"name":"app"}`: map[string]any{
										".":       map[string]any{},
										"f:name":  map[string]any{},
										"f:image": map[string]any{},
										"f:resources": map[string]any{
											"f:limits": map[string]any{"f:cpu": map[string]any{}},
										},
									},
								},
							},
						},
					},
				}),
				managedFieldsEntry("kube-controller-manager", "", map[string]any{
					"f:spec": map[string]any{"f:replicas": map[string]any{}},
				}),
				managedFieldsEntry("sidecar-injector", "", map[string]any{
					"f:spec": map[string]any{
						"f:template": map[string]any{
							"f:spec": map[string]any{
								"f:containers": map[string]any{
									`k:{"name":"sidecar"}`: map[string]any{
										"f:name":  map[string]any{},
										"f:image": map[string]any{},
									},
								},
							},
						},
					},
				}),
			},
		},
		"spec": map[string]any{
			"replicas": int64(5),
			"template": map[string]any{
				"spec": map[string]any{
					"containers": []any{
						map[string]any{
							"name": "app", "image": "ghcr.io/acme/app:v2",
							"resources": map[string]any{"limits": map[string]any{"cpu": "500m"}},
						},
						map[string]any{"name": "sidecar", "image": "envoy:1.30"},
					},
				},
			},
		},
	}}
}

func TestComputeDriftFromManagedFieldsReportsUnownedLiveFields(t *testing.T) {
	live := ssaResource()
	before := live.DeepCopy()

	drift := computeDriftFromManagedFields(live, argoManagedFieldManagers, nil)
	if drift == nil {
		t.Fatal("expected ownership drift, got nil")
	}
	if drift.Source != DriftSourceManagedFields || drift.Truncated {
		t.Fatalf("drift metadata = %+v", drift)
	}
	if len(drift.Entries) != 2 {
		t.Fatalf("entries = %+v, want replicas and the unowned sidecar", drift.Entries)
	}
	if drift.Entries[0].Path != "spec.replicas" || drift.Entries[0].Op != DriftOpAdded || drift.Entries[0].Live != "5" {
		t.Errorf("replicas entry = %+v", drift.Entries[0])
	}
	sidecar := drift.Entries[1]
	if sidecar.Path != "spec.template.spec.containers.[1]" || sidecar.Op != DriftOpAdded || !strings.Contains(sidecar.Live, "envoy:1.30") {
		t.Errorf("sidecar entry = %+v", sidecar)
	}
	for _, entry := range drift.Entries {
		if entry.Op != DriftOpAdded || entry.Desired != "" {
			t.Errorf("ownership fallback emitted non-added entry: %+v", entry)
		}
	}
	if !reflect.DeepEqual(live, before) {
		t.Error("live object was mutated")
	}
}

func TestComputeDriftFromManagedFieldsDetectsUnownedFieldInsideOwnedContainer(t *testing.T) {
	live := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "example.com/v1", "kind": "Widget",
		"metadata": map[string]any{
			"name": "billing",
			"managedFields": []any{
				managedFieldsEntry("argocd-controller", "", map[string]any{
					"f:spec": map[string]any{"f:template": map[string]any{"f:spec": map[string]any{
						"f:containers": map[string]any{
							`k:{"name":"app"}`: map[string]any{".": map[string]any{}, "f:name": map[string]any{}},
						},
					}}},
				}),
				managedFieldsEntry("kubectl-patch", "", map[string]any{
					"f:spec": map[string]any{"f:template": map[string]any{"f:spec": map[string]any{
						"f:containers": map[string]any{
							`k:{"name":"app"}`: map[string]any{"f:image": map[string]any{}},
						},
					}}},
				}),
			},
		},
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
			"containers": []any{map[string]any{"name": "app", "image": "ghcr.io/acme/app:v2"}},
		}}},
	}}

	drift := computeDrift(live, nil, argoManagedFieldManagers)
	if drift == nil || len(drift.Entries) != 1 {
		t.Fatalf("drift = %+v, want one unowned image field", drift)
	}
	entry := drift.Entries[0]
	if entry.Path != "spec.template.spec.containers.[0].image" || entry.Op != DriftOpAdded || entry.Live != `"ghcr.io/acme/app:v2"` {
		t.Fatalf("entry = %+v", entry)
	}
}

func TestComputeDriftFromManagedFieldsRequiresAnOwnedManagerEntry(t *testing.T) {
	live := ssaResource()
	metadata := live.Object["metadata"].(map[string]any)
	metadata["managedFields"] = []any{
		managedFieldsEntry("kubectl-edit", "", map[string]any{
			"f:spec": map[string]any{"f:replicas": map[string]any{}},
		}),
	}
	if drift := computeDriftFromManagedFields(live, argoManagedFieldManagers, nil); drift != nil {
		t.Fatalf("foreign-only ownership produced drift: %+v", drift)
	}
}

func TestComputeDriftFromManagedFieldsUnionsOwnedEntries(t *testing.T) {
	live := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "example.com/v1", "kind": "Widget",
		"metadata": map[string]any{
			"name": "billing",
			"managedFields": []any{
				managedFieldsEntry("argocd-controller", "status", map[string]any{
					"f:spec": map[string]any{"f:replicas": map[string]any{}},
				}),
				managedFieldsEntry("argocd-controller", "", map[string]any{
					"f:spec": map[string]any{"f:template": map[string]any{"f:spec": map[string]any{
						"f:containers": map[string]any{`k:{"name":"app"}`: map[string]any{
							"f:name": map[string]any{}, "f:image": map[string]any{},
						}},
					}}},
				}),
				managedFieldsEntry("argocd-application-controller", "", map[string]any{
					"f:spec": map[string]any{"f:replicas": map[string]any{}},
				}),
			},
		},
		"spec": map[string]any{
			"replicas": int64(3),
			"template": map[string]any{"spec": map[string]any{
				"containers": []any{map[string]any{"name": "app", "image": "nginx:1.27"}},
			}},
		},
	}}

	if drift := computeDriftFromManagedFields(live, argoManagedFieldManagers, nil); drift != nil {
		t.Fatalf("fields owned across entries produced drift: %+v", drift)
	}
}

func TestComputeDriftFromManagedFieldsPreservesListPositions(t *testing.T) {
	live := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "example.com/v1", "kind": "Widget",
		"metadata": map[string]any{
			"name": "billing",
			"managedFields": []any{managedFieldsEntry("argocd-controller", "", map[string]any{
				"f:spec": map[string]any{"f:template": map[string]any{"f:spec": map[string]any{
					"f:containers": map[string]any{`k:{"name":"app"}`: map[string]any{
						"f:name": map[string]any{}, "f:image": map[string]any{},
					}},
				}}},
			})},
		},
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
			"containers": []any{
				map[string]any{"name": "sidecar", "image": "envoy:1.30"},
				map[string]any{"name": "app", "image": "nginx:1.27"},
			},
		}}},
	}}

	drift := computeDriftFromManagedFields(live, argoManagedFieldManagers, nil)
	if drift == nil || len(drift.Entries) != 1 {
		t.Fatalf("drift = %+v, want only the injected first container", drift)
	}
	if drift.Entries[0].Path != "spec.template.spec.containers.[0]" || !strings.Contains(drift.Entries[0].Live, "envoy:1.30") {
		t.Fatalf("entry = %+v", drift.Entries[0])
	}
}

func TestComputeDriftFromManagedFieldsAppliesIgnoreAndServerAssignedFilters(t *testing.T) {
	live := ssaResource()
	// Both unowned fields are excluded: replicas by the Application's pointer,
	// sidecar by the pointer covering its list index.
	if drift := computeDriftFromManagedFields(live, argoManagedFieldManagers,
		[]string{"/spec/replicas", "/spec/template/spec/containers/1"}); drift != nil {
		t.Fatalf("ignored fields surfaced as drift: %+v", drift)
	}

	service := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Service",
		"metadata": map[string]any{
			"name": "api",
			"managedFields": []any{managedFieldsEntry("argocd-controller", "", map[string]any{
				"f:spec": map[string]any{
					"f:ports":    map[string]any{},
					"f:selector": map[string]any{"f:app": map[string]any{}},
				},
			})},
		},
		"spec": map[string]any{
			"clusterIP":       "10.0.0.5",
			"type":            "ClusterIP",
			"sessionAffinity": "None",
			"ipFamilyPolicy":  "SingleStack",
			"ports":           []any{map[string]any{"port": int64(80), "protocol": "TCP"}},
			"selector":        map[string]any{"app": "api"},
		},
	}}
	if drift := computeDriftFromManagedFields(service, argoManagedFieldManagers, nil); drift != nil {
		t.Fatalf("server-assigned Service.clusterIP surfaced as drift: %+v", drift)
	}
}

func TestComputeDriftPrefersLastAppliedResultOverOwnershipFallback(t *testing.T) {
	live := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "example.com/v1", "kind": "Widget",
		"metadata": map[string]any{
			"name": "billing",
			"annotations": map[string]any{
				kubectlLastAppliedAnnotation: `{"apiVersion":"example.com/v1","kind":"Widget","spec":{"other":"same","replicas":3}}`,
			},
			"managedFields": []any{
				managedFieldsEntry("argocd-controller", "", map[string]any{
					"f:spec": map[string]any{"f:other": map[string]any{}},
				}),
				managedFieldsEntry("kube-controller-manager", "", map[string]any{
					"f:spec": map[string]any{"f:replicas": map[string]any{}},
				}),
			},
		},
		"spec": map[string]any{"other": "same", "replicas": int64(3)},
	}}
	if drift := computeDrift(live, nil, argoManagedFieldManagers); drift != nil {
		t.Fatalf("last-applied matched live, but ownership fallback ran: %+v", drift)
	}
}

func TestComputeDriftFromManagedFieldsHandlesMalformedAndUnsupportedFieldsV1(t *testing.T) {
	cases := []struct {
		name  string
		field map[string]any
	}{
		{"non-map child", map[string]any{"f:spec": map[string]any{"f:x": "not-a-fields-tree"}}},
		{"bad keyed identity", map[string]any{"f:spec": map[string]any{"f:items": map[string]any{"k:not-json": map[string]any{}}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			live := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "example.com/v1", "kind": "Widget",
				"metadata": map[string]any{
					"name":          "billing",
					"managedFields": []any{managedFieldsEntry("argocd-controller", "", tc.field)},
				},
				"spec": map[string]any{"x": "live", "items": []any{"a"}},
			}}
			if drift := computeDriftFromManagedFields(live, argoManagedFieldManagers, nil); drift != nil {
				t.Fatalf("malformed ownership tree produced drift: %+v", drift)
			}
		})
	}

	live := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "example.com/v1", "kind": "Widget",
		"metadata": map[string]any{
			"name": "billing",
			"managedFields": []any{managedFieldsEntry("argocd-controller", "", map[string]any{
				"f:spec": map[string]any{"f:items": map[string]any{`v:"a"`: map[string]any{}}},
			})},
		},
		"spec": map[string]any{"items": []any{"a"}},
	}}
	if drift := computeDriftFromManagedFields(live, argoManagedFieldManagers, nil); drift != nil {
		t.Fatalf("unsupported set ownership was reported as drift: %+v", drift)
	}
}

func TestComputeDriftFromManagedFieldsAppliesServerDefaults(t *testing.T) {
	live := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]any{
			"name": "guestbook-ui", "namespace": "demo", "uid": "uid-1",
			"managedFields": []any{managedFieldsEntry("argocd-controller", "", map[string]any{
				"f:spec": map[string]any{
					"f:replicas": map[string]any{},
					"f:selector": map[string]any{"f:matchLabels": map[string]any{"f:app": map[string]any{}}},
					"f:template": map[string]any{
						"f:metadata": map[string]any{"f:labels": map[string]any{"f:app": map[string]any{}}},
						"f:spec": map[string]any{"f:containers": map[string]any{
							`k:{"name":"guestbook-ui"}`: map[string]any{
								".":       map[string]any{},
								"f:name":  map[string]any{},
								"f:image": map[string]any{},
								"f:ports": map[string]any{
									`k:{"containerPort":80,"protocol":"TCP"}`: map[string]any{
										".":               map[string]any{},
										"f:containerPort": map[string]any{},
									},
								},
							},
						}},
					},
				},
			})},
		},
		"spec": map[string]any{
			"replicas":                int64(1),
			"progressDeadlineSeconds": int64(600),
			"revisionHistoryLimit":    int64(10),
			"strategy": map[string]any{
				"type": "RollingUpdate",
				"rollingUpdate": map[string]any{
					"maxSurge":       "25%",
					"maxUnavailable": "25%",
				},
			},
			"selector": map[string]any{"matchLabels": map[string]any{"app": "guestbook-ui"}},
			"template": map[string]any{
				"metadata": map[string]any{"labels": map[string]any{"app": "guestbook-ui"}},
				"spec": map[string]any{
					"containers": []any{map[string]any{
						"name":                     "guestbook-ui",
						"image":                    "gcr.io/google-samples/gb-frontend:v5",
						"imagePullPolicy":          "IfNotPresent",
						"terminationMessagePath":   "/dev/termination-log",
						"terminationMessagePolicy": "File",
						"resources":                map[string]any{},
						"ports": []any{map[string]any{
							"containerPort": int64(80),
							"protocol":      "TCP",
						}},
					}},
					"dnsPolicy":                     "ClusterFirst",
					"restartPolicy":                 "Always",
					"schedulerName":                 "default-scheduler",
					"securityContext":               map[string]any{},
					"terminationGracePeriodSeconds": int64(30),
				},
			},
		},
	}}

	if drift := computeDriftFromManagedFields(live, argoManagedFieldManagers, nil); drift != nil {
		t.Fatalf("server-defaulted Deployment fields surfaced as drift: %+v", drift)
	}
}

func TestComputeDriftFromManagedFieldsReconcilesJobServerFields(t *testing.T) {
	live := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "batch/v1", "kind": "Job",
		"metadata": map[string]any{
			"name": "x", "namespace": "prod", "uid": "uid-1",
			"managedFields": []any{managedFieldsEntry("argocd-controller", "", map[string]any{
				"f:spec": map[string]any{"f:template": map[string]any{"f:spec": map[string]any{
					"f:containers": map[string]any{
						`k:{"name":"c"}`: map[string]any{
							".":       map[string]any{},
							"f:name":  map[string]any{},
							"f:image": map[string]any{},
						},
					},
					"f:restartPolicy": map[string]any{},
				}}},
			})},
		},
		"spec": map[string]any{
			"backoffLimit":         int64(6),
			"completionMode":       "NonIndexed",
			"completions":          int64(1),
			"parallelism":          int64(1),
			"suspend":              false,
			"manualSelector":       false,
			"podReplacementPolicy": "TerminatingOrFailed",
			"selector": map[string]any{
				"matchLabels": map[string]any{"batch.kubernetes.io/controller-uid": "uid-1"},
			},
			"template": map[string]any{
				"metadata": map[string]any{"labels": map[string]any{
					"batch.kubernetes.io/controller-uid": "uid-1",
					"batch.kubernetes.io/job-name":       "x",
					"controller-uid":                     "uid-1",
					"job-name":                           "x",
				}},
				"spec": map[string]any{
					"containers": []any{map[string]any{
						"name":                     "c",
						"image":                    "nginx",
						"imagePullPolicy":          "Always",
						"terminationMessagePath":   "/dev/termination-log",
						"terminationMessagePolicy": "File",
						"resources":                map[string]any{},
					}},
					"dnsPolicy":                     "ClusterFirst",
					"restartPolicy":                 "Never",
					"schedulerName":                 "default-scheduler",
					"securityContext":               map[string]any{},
					"terminationGracePeriodSeconds": int64(30),
				},
			},
		},
	}}

	if drift := computeDriftFromManagedFields(live, argoManagedFieldManagers, nil); drift != nil {
		t.Fatalf("server-defaulted Job fields surfaced as drift: %+v", drift)
	}
}

func TestComputeDriftIsManagerAgnosticForHelmManagers(t *testing.T) {
	for _, manager := range []string{"helm", "helm-controller", "kustomize-controller"} {
		t.Run(manager, func(t *testing.T) {
			live := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": "example.com/v1", "kind": "Widget",
				"metadata": map[string]any{
					"name": "billing",
					"managedFields": []any{
						managedFieldsEntry(manager, "", map[string]any{
							"f:spec": map[string]any{"f:value": map[string]any{}},
						}),
						managedFieldsEntry("kubectl-edit", "", map[string]any{
							"f:spec": map[string]any{"f:replicas": map[string]any{}},
						}),
					},
				},
				"spec": map[string]any{"value": "managed", "replicas": int64(4)},
			}}

			drift := computeDrift(live, nil, []string{manager})
			if drift == nil || drift.Source != DriftSourceManagedFields || len(drift.Entries) != 1 {
				t.Fatalf("drift = %+v, want one ownership entry", drift)
			}
			entry := drift.Entries[0]
			if entry.Path != "spec.replicas" || entry.Op != DriftOpAdded || entry.Live != "4" {
				t.Fatalf("entry = %+v", entry)
			}
			if drift := computeDrift(live, nil, argoManagedFieldManagers); drift != nil {
				t.Fatalf("Helm ownership leaked into Argo managers: %+v", drift)
			}
		})
	}
}

func TestComputeDriftFromManagedFieldsCapsEntries(t *testing.T) {
	liveSpec := map[string]any{}
	owned := map[string]any{}
	for i := range 55 {
		key := fmt.Sprintf("k%02d", i)
		liveSpec[key] = int64(i)
		if i == 0 {
			owned["f:"+key] = map[string]any{}
		}
	}
	live := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "example.com/v1", "kind": "Widget",
		"metadata": map[string]any{
			"name": "billing",
			"managedFields": []any{managedFieldsEntry("argocd-controller", "", map[string]any{
				"f:spec": owned,
			})},
		},
		"spec": liveSpec,
	}}
	drift := computeDriftFromManagedFields(live, argoManagedFieldManagers, nil)
	if drift == nil || !drift.Truncated || len(drift.Entries) != driftEntryCap {
		t.Fatalf("drift = %+v, want %d entries and truncated=true", drift, driftEntryCap)
	}
	gotPaths := make([]string, len(drift.Entries))
	for i, entry := range drift.Entries {
		gotPaths[i] = entry.Path
	}
	if !slices.IsSorted(gotPaths) {
		t.Fatalf("paths not sorted: %v", gotPaths)
	}
}

func TestBuildChangesUsesManagedFieldsFallbackWithoutLastApplied(t *testing.T) {
	root := argoApp(map[string]any{"resources": []any{map[string]any{
		"group": "example.com", "kind": "Widget", "namespace": "prod", "name": "billing",
		"status": "OutOfSync", "health": map[string]any{"status": "Healthy"},
	}}})
	resolver := &fakeResolver{live: map[string]*unstructured.Unstructured{"billing": ssaResource()}}

	changes := buildChanges(root, nil, "argocd", resolver)
	if len(changes) != 1 || changes[0].Drift == nil {
		t.Fatalf("changes = %+v, want one row with managedFields drift", changes)
	}
	drift := changes[0].Drift
	if drift.Source != DriftSourceManagedFields || len(drift.Entries) != 2 {
		t.Fatalf("drift = %+v, want the ownership fallback", drift)
	}
}
