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

var testKueueWorkloadsGVR = schema.GroupVersionResource{
	Group:    "kueue.x-k8s.io",
	Version:  "v1beta2",
	Resource: "workloads",
}

func makeTestJob(mutate func(*unstructured.Unstructured)) *unstructured.Unstructured {
	job := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "batch/v1",
		"kind":       "Job",
		"metadata": map[string]any{
			"name":            "train-1",
			"namespace":       "ml",
			"uid":             "job-uid-1",
			"resourceVersion": "42",
			"generation":      int64(3),
		},
		"spec": map[string]any{
			"completions": int64(2),
			"parallelism": int64(2),
			"template": map[string]any{
				"spec": map[string]any{
					"restartPolicy": "Never",
					"containers":    []any{map[string]any{"name": "trainer", "image": "train:v1"}},
				},
			},
		},
		"status": map[string]any{
			"active": int64(2),
		},
	}}
	if mutate != nil {
		mutate(job)
	}
	return job
}

func makeTestKueueWorkload(namespace, name string, ownerUID types.UID, controller bool) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "kueue.x-k8s.io/v1beta2",
		"kind":       "Workload",
		"metadata": map[string]any{
			"name":            name,
			"namespace":       namespace,
			"uid":             "wl-uid-" + name,
			"resourceVersion": "7",
		},
	}}
	if ownerUID != "" {
		c := controller
		obj.SetOwnerReferences([]metav1.OwnerReference{{
			APIVersion: "batch/v1",
			Kind:       "Job",
			Name:       "train-1",
			UID:        ownerUID,
			Controller: &c,
		}})
	}
	return obj
}

func newJobSuspendClient(objects ...runtime.Object) *dynamicfake.FakeDynamicClient {
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		batchV1JobsGVR:        "JobList",
		testKueueWorkloadsGVR: "WorkloadList",
	}, objects...)
}

func TestSetJobSuspended_ConfirmedSuccessAndSeparatePodStatus(t *testing.T) {
	t.Run("suspend running job keeps active pods separate from admitted patch", func(t *testing.T) {
		job := makeTestJob(func(j *unstructured.Unstructured) {
			j.Object["status"] = map[string]any{
				"active":      int64(2),
				"terminating": int64(1),
				"succeeded":   int64(0),
				"failed":      int64(0),
			}
		})
		client := newJobSuspendClient(job)
		client.PrependReactor("patch", "jobs", func(a clienttesting.Action) (bool, runtime.Object, error) {
			pa := a.(clienttesting.PatchAction)
			if pa.GetPatchType() != types.MergePatchType {
				t.Fatalf("patch type = %s, want merge", pa.GetPatchType())
			}
			var body map[string]any
			if err := json.Unmarshal(pa.GetPatch(), &body); err != nil {
				t.Fatalf("unmarshal patch: %v", err)
			}
			wantBody := map[string]any{
				"metadata": map[string]any{"uid": "job-uid-1", "resourceVersion": "42"},
				"spec":     map[string]any{"suspend": true},
			}
			if !reflect.DeepEqual(body, wantBody) {
				t.Fatalf("patch body = %#v, want %#v", body, wantBody)
			}
			updated := job.DeepCopy()
			updated.SetResourceVersion("43")
			updated.SetGeneration(4)
			updated.Object["spec"].(map[string]any)["suspend"] = true
			// Controller has not yet terminated the running Pods or set Suspended=True.
			if err := client.Tracker().Update(batchV1JobsGVR, updated, "ml"); err != nil {
				t.Fatal(err)
			}
			return true, updated, nil
		})

		res, err := SetJobSuspended(context.Background(), client, JobSuspendRequest{
			Namespace: "ml",
			Name:      "train-1",
			Suspend:   true,
			UID:       "job-uid-1",
			Kueue:     KueueWorkloadAPI{State: KueueWorkloadAPIAbsent},
		})
		if err != nil {
			t.Fatalf("SetJobSuspended: %v", err)
		}
		if !res.PatchAdmitted || !res.Changed || !res.Suspended {
			t.Fatalf("unexpected admission flags: %+v", res)
		}
		if res.UID != "job-uid-1" || res.ResourceVersion != "43" || res.Generation != 4 {
			t.Fatalf("unexpected metadata: %+v", res)
		}
		if res.ObservedStatus.ActivePods != 2 || res.ObservedStatus.TerminatingPods == nil || *res.ObservedStatus.TerminatingPods != 1 {
			t.Fatalf("ObservedStatus = %+v, want active=2 terminating=1", res.ObservedStatus)
		}
		if res.ObservedStatus.Suspended != nil {
			t.Fatalf("ObservedStatus.Suspended = %v, want nil before controller reconciles", *res.ObservedStatus.Suspended)
		}

		stored, err := client.Resource(batchV1JobsGVR).Namespace("ml").Get(context.Background(), "train-1", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if stored.Object["spec"].(map[string]any)["completions"] != int64(2) {
			t.Fatalf("spec.completions mutated: %v", stored.Object["spec"])
		}
	})

	t.Run("resume suspended job when kueue served and no owned workload", func(t *testing.T) {
		job := makeTestJob(func(j *unstructured.Unstructured) {
			j.Object["spec"].(map[string]any)["suspend"] = true
			j.Object["status"] = map[string]any{
				"active": int64(0),
				"conditions": []any{
					map[string]any{"type": "Suspended", "status": "True"},
				},
			}
		})
		otherUIDWorkload := makeTestKueueWorkload("ml", "other-wl", "other-job-uid", true)
		nonControllerWorkload := makeTestKueueWorkload("ml", "non-ctrl-wl", "job-uid-1", false)
		otherNSWorkload := makeTestKueueWorkload("other-ns", "cross-ns-wl", "job-uid-1", true)
		client := newJobSuspendClient(job, otherUIDWorkload, nonControllerWorkload, otherNSWorkload)

		res, err := SetJobSuspended(context.Background(), client, JobSuspendRequest{
			Namespace: "ml",
			Name:      "train-1",
			Suspend:   false,
			UID:       "job-uid-1",
			Kueue:     KueueWorkloadAPI{State: KueueWorkloadAPIServed, GVR: testKueueWorkloadsGVR},
		})
		if err != nil {
			t.Fatalf("SetJobSuspended: %v", err)
		}
		if !res.PatchAdmitted || !res.Changed || res.Suspended {
			t.Fatalf("unexpected resume result: %+v", res)
		}
		// Observed Suspended condition still reflects pre-reconcile True until controller updates status.
		if res.ObservedStatus.Suspended == nil || !*res.ObservedStatus.Suspended {
			t.Fatalf("ObservedStatus.Suspended = %v, want True from pre-reconcile status", res.ObservedStatus.Suspended)
		}
		if got := len(patchActions(client)); got != 1 {
			t.Fatalf("patch count = %d, want 1", got)
		}
	})

	t.Run("returns ErrJobSuspendNotStored when admission alters spec.suspend", func(t *testing.T) {
		job := makeTestJob(nil)
		client := newJobSuspendClient(job)
		client.PrependReactor("patch", "jobs", func(clienttesting.Action) (bool, runtime.Object, error) {
			unchanged := job.DeepCopy()
			unchanged.SetResourceVersion("43")
			return true, unchanged, nil
		})
		res, err := SetJobSuspended(context.Background(), client, JobSuspendRequest{
			Namespace: "ml",
			Name:      "train-1",
			Suspend:   true,
			Kueue:     KueueWorkloadAPI{State: KueueWorkloadAPIAbsent},
		})
		if !errors.Is(err, ErrJobSuspendNotStored) || res.PatchAdmitted || res.Changed {
			t.Fatalf("res=%+v err=%v, want ErrJobSuspendNotStored with PatchAdmitted=false", res, err)
		}
	})
}

func TestSetJobSuspended_KueueManagedJobs(t *testing.T) {
	t.Run("labelled job refused even when kueue API absent and spec.suspend already matches", func(t *testing.T) {
		job := makeTestJob(func(j *unstructured.Unstructured) {
			j.SetLabels(map[string]string{KueueQueueNameLabel: "gpu-queue"})
			j.Object["spec"].(map[string]any)["suspend"] = true
		})
		client := newJobSuspendClient(job)

		_, err := SetJobSuspended(context.Background(), client, JobSuspendRequest{
			Namespace: "ml",
			Name:      "train-1",
			Suspend:   true,
			Kueue:     KueueWorkloadAPI{State: KueueWorkloadAPIAbsent},
		})
		if !errors.Is(err, ErrJobKueueManaged) {
			t.Fatalf("err = %v, want ErrJobKueueManaged", err)
		}
		if len(patchActions(client)) != 0 {
			t.Fatalf("expected 0 patches, got %d", len(patchActions(client)))
		}
	})

	t.Run("unlabelled job with owned same-namespace workload refused across paginated list", func(t *testing.T) {
		job := makeTestJob(nil)
		client := newJobSuspendClient(job)

		listCalls := 0
		client.PrependReactor("list", "workloads", func(a clienttesting.Action) (bool, runtime.Object, error) {
			la := a.(clienttesting.ListAction)
			if la.GetNamespace() != "ml" {
				t.Fatalf("listed namespace %q, want ml", la.GetNamespace())
			}
			listCalls++
			list := &unstructured.UnstructuredList{}
			if listCalls == 1 {
				list.SetContinue("page-2")
				list.Items = []unstructured.Unstructured{*makeTestKueueWorkload("ml", "unrelated-wl", "other-uid", true)}
				return true, list, nil
			}
			list.Items = []unstructured.Unstructured{*makeTestKueueWorkload("ml", "job-train-1-abc", "job-uid-1", true)}
			return true, list, nil
		})

		_, err := SetJobSuspended(context.Background(), client, JobSuspendRequest{
			Namespace: "ml",
			Name:      "train-1",
			Suspend:   true,
			Kueue:     KueueWorkloadAPI{State: KueueWorkloadAPIServed, GVR: testKueueWorkloadsGVR},
		})
		if !errors.Is(err, ErrJobKueueManaged) {
			t.Fatalf("err = %v, want ErrJobKueueManaged", err)
		}
		if listCalls != 2 {
			t.Fatalf("list calls = %d, want 2", listCalls)
		}
		if len(patchActions(client)) != 0 {
			t.Fatalf("expected 0 patches, got %d", len(patchActions(client)))
		}
	})
}

func TestSetJobSuspended_IncompleteKueueReadsRefuse(t *testing.T) {
	t.Run("unknown kueue workload API fails closed", func(t *testing.T) {
		client := newJobSuspendClient(makeTestJob(nil))
		_, err := SetJobSuspended(context.Background(), client, JobSuspendRequest{
			Namespace: "ml",
			Name:      "train-1",
			Suspend:   true,
		})
		if !errors.Is(err, ErrJobKueueCheckIncomplete) || len(patchActions(client)) != 0 {
			t.Fatalf("patches=%d err=%v, want ErrJobKueueCheckIncomplete", len(patchActions(client)), err)
		}
	})

	t.Run("invalid served kueue GVR fails closed", func(t *testing.T) {
		client := newJobSuspendClient(makeTestJob(nil))
		_, err := SetJobSuspended(context.Background(), client, JobSuspendRequest{
			Namespace: "ml",
			Name:      "train-1",
			Suspend:   true,
			Kueue:     KueueWorkloadAPI{State: KueueWorkloadAPIServed, GVR: schema.GroupVersionResource{Group: "wrong.io", Version: "v1", Resource: "workloads"}},
		})
		if !errors.Is(err, ErrJobKueueCheckIncomplete) || len(patchActions(client)) != 0 {
			t.Fatalf("patches=%d err=%v, want ErrJobKueueCheckIncomplete", len(patchActions(client)), err)
		}
	})

	t.Run("forbidden workload list refuses without switching identity", func(t *testing.T) {
		client := newJobSuspendClient(makeTestJob(nil))
		client.PrependReactor("list", "workloads", func(clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(testKueueWorkloadsGVR.GroupResource(), "", errors.New("cannot list workloads"))
		})

		_, err := SetJobSuspended(context.Background(), client, JobSuspendRequest{
			Namespace: "ml",
			Name:      "train-1",
			Suspend:   true,
			Kueue:     KueueWorkloadAPI{State: KueueWorkloadAPIServed, GVR: testKueueWorkloadsGVR},
		})
		if !errors.Is(err, ErrJobKueueCheckIncomplete) || !apierrors.IsForbidden(err) {
			t.Fatalf("err = %v, want ErrJobKueueCheckIncomplete wrapping Forbidden", err)
		}
		if len(patchActions(client)) != 0 {
			t.Fatalf("expected 0 patches, got %d", len(patchActions(client)))
		}
	})

	t.Run("over-budget workload list refuses as incomplete", func(t *testing.T) {
		prevLimit, prevPage := kueueWorkloadScanLimit, kueueWorkloadPageSize
		kueueWorkloadScanLimit, kueueWorkloadPageSize = 2, 2
		t.Cleanup(func() {
			kueueWorkloadScanLimit, kueueWorkloadPageSize = prevLimit, prevPage
		})

		client := newJobSuspendClient(makeTestJob(nil))
		client.PrependReactor("list", "workloads", func(clienttesting.Action) (bool, runtime.Object, error) {
			list := &unstructured.UnstructuredList{Items: []unstructured.Unstructured{
				*makeTestKueueWorkload("ml", "wl-1", "other-1", true),
				*makeTestKueueWorkload("ml", "wl-2", "other-2", true),
				*makeTestKueueWorkload("ml", "wl-3", "other-3", true),
			}}
			return true, list, nil
		})

		_, err := SetJobSuspended(context.Background(), client, JobSuspendRequest{
			Namespace: "ml",
			Name:      "train-1",
			Suspend:   true,
			Kueue:     KueueWorkloadAPI{State: KueueWorkloadAPIServed, GVR: testKueueWorkloadsGVR},
		})
		if !errors.Is(err, ErrJobKueueCheckIncomplete) || !errors.Is(err, ErrResourceListTooLarge) {
			t.Fatalf("err = %v, want ErrJobKueueCheckIncomplete wrapping ErrResourceListTooLarge", err)
		}
		if len(patchActions(client)) != 0 {
			t.Fatalf("expected 0 patches, got %d", len(patchActions(client)))
		}
	})
}

func TestSetJobSuspended_TerminalAndDeletingJobs(t *testing.T) {
	now := metav1.NewTime(time.Unix(1700000000, 0).UTC())
	cases := []struct {
		name    string
		mutate  func(*unstructured.Unstructured)
		wantErr error
	}{
		{
			name: "deleting job",
			mutate: func(j *unstructured.Unstructured) {
				j.SetDeletionTimestamp(&now)
			},
			wantErr: ErrWorkloadTerminating,
		},
		{
			name: "completed condition",
			mutate: func(j *unstructured.Unstructured) {
				j.Object["status"] = map[string]any{
					"conditions": []any{map[string]any{"type": "Complete", "status": "True"}},
				}
			},
			wantErr: ErrJobTerminal,
		},
		{
			name: "failed condition",
			mutate: func(j *unstructured.Unstructured) {
				j.Object["status"] = map[string]any{
					"conditions": []any{map[string]any{"type": "Failed", "status": "True"}},
				}
			},
			wantErr: ErrJobTerminal,
		},
		{
			name: "success criteria met condition",
			mutate: func(j *unstructured.Unstructured) {
				j.Object["status"] = map[string]any{
					"conditions": []any{map[string]any{"type": "SuccessCriteriaMet", "status": "True"}},
				}
			},
			wantErr: ErrJobTerminal,
		},
		{
			name: "failure target condition",
			mutate: func(j *unstructured.Unstructured) {
				j.Object["status"] = map[string]any{
					"conditions": []any{map[string]any{"type": "FailureTarget", "status": "True"}},
				}
			},
			wantErr: ErrJobTerminal,
		},
		{
			name: "completionTime set",
			mutate: func(j *unstructured.Unstructured) {
				j.Object["status"] = map[string]any{"completionTime": "2026-01-01T00:00:00Z"}
			},
			wantErr: ErrJobTerminal,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := newJobSuspendClient(makeTestJob(tc.mutate))
			_, err := SetJobSuspended(context.Background(), client, JobSuspendRequest{
				Namespace: "ml",
				Name:      "train-1",
				Suspend:   true,
				Kueue:     KueueWorkloadAPI{State: KueueWorkloadAPIAbsent},
			})
			if !errors.Is(err, tc.wantErr) || len(patchActions(client)) != 0 {
				t.Fatalf("patches=%d err=%v, want %v", len(patchActions(client)), err, tc.wantErr)
			}
		})
	}
}

func TestSetJobSuspended_UnchangedDoesNotPatch(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mutate  func(*unstructured.Unstructured)
		suspend bool
	}{
		{
			name:    "already running with unset spec.suspend",
			suspend: false,
		},
		{
			name: "already suspended",
			mutate: func(j *unstructured.Unstructured) {
				j.Object["spec"].(map[string]any)["suspend"] = true
			},
			suspend: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newJobSuspendClient(makeTestJob(tc.mutate))
			res, err := SetJobSuspended(context.Background(), client, JobSuspendRequest{
				Namespace: "ml",
				Name:      "train-1",
				Suspend:   tc.suspend,
				UID:       "job-uid-1",
				Kueue:     KueueWorkloadAPI{State: KueueWorkloadAPIAbsent},
			})
			if err != nil {
				t.Fatalf("SetJobSuspended: %v", err)
			}
			if res.Changed || res.PatchAdmitted || res.Suspended != tc.suspend {
				t.Fatalf("res = %+v, want Changed=false PatchAdmitted=false Suspended=%t", res, tc.suspend)
			}
			if len(patchActions(client)) != 0 {
				t.Fatalf("expected 0 patches, got %d", len(patchActions(client)))
			}
		})
	}
}

func TestSetJobSuspended_UIDAndResourceVersionRaces(t *testing.T) {
	t.Run("pre-write UID mismatch", func(t *testing.T) {
		client := newJobSuspendClient(makeTestJob(nil))
		_, err := SetJobSuspended(context.Background(), client, JobSuspendRequest{
			Namespace: "ml",
			Name:      "train-1",
			Suspend:   true,
			UID:       "stale-uid",
			Kueue:     KueueWorkloadAPI{State: KueueWorkloadAPIAbsent},
		})
		if !errors.Is(err, ErrJobUIDMismatch) || len(patchActions(client)) != 0 {
			t.Fatalf("patches=%d err=%v, want ErrJobUIDMismatch", len(patchActions(client)), err)
		}
	})

	t.Run("pre-write ResourceVersion mismatch", func(t *testing.T) {
		client := newJobSuspendClient(makeTestJob(nil))
		_, err := SetJobSuspended(context.Background(), client, JobSuspendRequest{
			Namespace:       "ml",
			Name:            "train-1",
			Suspend:         true,
			UID:             "job-uid-1",
			ResourceVersion: "41",
			Kueue:           KueueWorkloadAPI{State: KueueWorkloadAPIAbsent},
		})
		if !apierrors.IsConflict(err) || len(patchActions(client)) != 0 {
			t.Fatalf("patches=%d err=%v, want Conflict", len(patchActions(client)), err)
		}
	})

	t.Run("patch resourceVersion conflict race", func(t *testing.T) {
		client := newJobSuspendClient(makeTestJob(nil))
		client.PrependReactor("patch", "jobs", func(a clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewConflict(a.GetResource().GroupResource(), "train-1", errors.New("object modified"))
		})
		_, err := SetJobSuspended(context.Background(), client, JobSuspendRequest{
			Namespace: "ml",
			Name:      "train-1",
			Suspend:   true,
			UID:       "job-uid-1",
			Kueue:     KueueWorkloadAPI{State: KueueWorkloadAPIAbsent},
		})
		if !apierrors.IsConflict(err) {
			t.Fatalf("err = %v, want Conflict", err)
		}
	})

	t.Run("patch immutable UID rejection race", func(t *testing.T) {
		client := newJobSuspendClient(makeTestJob(nil))
		client.PrependReactor("patch", "jobs", func(a clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, &apierrors.StatusError{ErrStatus: metav1.Status{
				Status: metav1.StatusFailure,
				Reason: metav1.StatusReasonInvalid,
				Code:   422,
				Details: &metav1.StatusDetails{
					Causes: []metav1.StatusCause{{
						Type:    metav1.CauseTypeFieldValueInvalid,
						Field:   "metadata.uid",
						Message: "Invalid value: \"job-uid-1\": field is immutable",
					}},
				},
			}}
		})
		_, err := SetJobSuspended(context.Background(), client, JobSuspendRequest{
			Namespace: "ml",
			Name:      "train-1",
			Suspend:   true,
			UID:       "job-uid-1",
			Kueue:     KueueWorkloadAPI{State: KueueWorkloadAPIAbsent},
		})
		if !errors.Is(err, ErrJobUIDMismatch) || !apierrors.IsInvalid(err) {
			t.Fatalf("err = %v, want ErrJobUIDMismatch wrapping Invalid", err)
		}
	})

	t.Run("patch returns mismatched UID", func(t *testing.T) {
		job := makeTestJob(nil)
		client := newJobSuspendClient(job)
		client.PrependReactor("patch", "jobs", func(clienttesting.Action) (bool, runtime.Object, error) {
			replaced := job.DeepCopy()
			replaced.SetUID("job-uid-2")
			replaced.Object["spec"].(map[string]any)["suspend"] = true
			return true, replaced, nil
		})
		_, err := SetJobSuspended(context.Background(), client, JobSuspendRequest{
			Namespace: "ml",
			Name:      "train-1",
			Suspend:   true,
			Kueue:     KueueWorkloadAPI{State: KueueWorkloadAPIAbsent},
		})
		if !errors.Is(err, ErrJobUIDMismatch) {
			t.Fatalf("err = %v, want ErrJobUIDMismatch", err)
		}
	})
}
