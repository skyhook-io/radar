package k8score

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func finishedJob(name string, edit func(*unstructured.Unstructured)) *unstructured.Unstructured {
	job := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "batch/v1",
		"kind":       "Job",
		"metadata": map[string]any{
			"name": name, "namespace": "prod", "uid": "job-uid", "resourceVersion": "7",
			"labels": map[string]any{
				"app": "migrate", "app.kubernetes.io/managed-by": "Helm", "app.kubernetes.io/instance": "shop",
				"batch.kubernetes.io/job-name": name, "job-name": name,
			},
			"annotations": map[string]any{
				"team": "data", "helm.sh/hook": "pre-upgrade", "meta.helm.sh/release-name": "shop",
				"argocd.argoproj.io/tracking-id":                   "shop:batch/Job:prod/migrate",
				"kubectl.kubernetes.io/last-applied-configuration": "{}",
			},
		},
		"spec": map[string]any{
			"backoffLimit": int64(2),
			"suspend":      false,
			"selector":     map[string]any{"matchLabels": map[string]any{"batch.kubernetes.io/controller-uid": "job-uid"}},
			"template": map[string]any{
				"metadata": map[string]any{"creationTimestamp": nil, "labels": map[string]any{
					"app": "migrate", "app.kubernetes.io/instance": "shop",
					"controller-uid": "job-uid", "job-name": name,
					"batch.kubernetes.io/controller-uid": "job-uid", "batch.kubernetes.io/job-name": name,
				}},
				"spec": map[string]any{"restartPolicy": "Never"},
			},
		},
		"status": map[string]any{"conditions": []any{map[string]any{"type": "Failed", "status": "True"}}},
	}}
	if edit != nil {
		edit(job)
	}
	return job
}

func TestBuildJobRerunDropsWhatBelongsToTheOriginal(t *testing.T) {
	original := finishedJob("migrate", nil)
	before := original.DeepCopy()

	rerun, err := BuildJobRerun(original)
	if err != nil {
		t.Fatalf("BuildJobRerun: %v", err)
	}

	if rerun.GetName() != "" || rerun.GetGenerateName() != "migrate-rerun-" || rerun.GetNamespace() != "prod" {
		t.Errorf("name = %q generateName = %q namespace = %q", rerun.GetName(), rerun.GetGenerateName(), rerun.GetNamespace())
	}
	if rerun.GetUID() != "" || rerun.GetResourceVersion() != "" || rerun.Object["status"] != nil || len(rerun.GetOwnerReferences()) != 0 {
		t.Errorf("server-owned fields copied: %v", rerun.Object)
	}
	if want := map[string]string{"app": "migrate"}; !maps.Equal(rerun.GetLabels(), want) {
		t.Errorf("labels = %v, want %v", rerun.GetLabels(), want)
	}
	if want := map[string]string{"team": "data"}; !maps.Equal(rerun.GetAnnotations(), want) {
		t.Errorf("annotations = %v, want %v", rerun.GetAnnotations(), want)
	}
	spec := rerun.Object["spec"].(map[string]any)
	if got := slices.Sorted(maps.Keys(spec)); !slices.Equal(got, []string{"backoffLimit", "template"}) {
		t.Errorf("spec keys = %v", got)
	}
	// Services and policies select Pods by these, so the template keeps them.
	podLabels, _, _ := unstructured.NestedStringMap(spec, "template", "metadata", "labels")
	if want := map[string]string{"app": "migrate", "app.kubernetes.io/instance": "shop"}; !maps.Equal(podLabels, want) {
		t.Errorf("Pod labels = %v, want %v", podLabels, want)
	}
	if original.GetLabels()["job-name"] != "migrate" || !maps.Equal(original.GetLabels(), before.GetLabels()) {
		t.Error("the original Job was modified")
	}
}

func TestBuildJobRerunNames(t *testing.T) {
	for name, want := range map[string]string{
		"migrate":               "migrate-rerun-",
		"migrate-rerun-x7k2p":   "migrate-rerun-",
		strings.Repeat("a", 63): strings.Repeat("a", 51) + "-rerun-",
	} {
		rerun, err := BuildJobRerun(finishedJob(name, nil))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := rerun.GetGenerateName(); got != want {
			t.Errorf("%s: generateName = %q, want %q", name, got, want)
		}
	}
}

func TestBuildJobRerunKeepsTheCronJobAsOwner(t *testing.T) {
	yes := true
	rerun, err := BuildJobRerun(finishedJob("nightly-123", func(job *unstructured.Unstructured) {
		job.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "batch/v1", Kind: "CronJob", Name: "nightly", UID: "cj-uid", Controller: &yes, BlockOwnerDeletion: &yes}})
	}))
	if err != nil {
		t.Fatalf("BuildJobRerun: %v", err)
	}
	refs := rerun.GetOwnerReferences()
	if len(refs) != 1 || refs[0].UID != "cj-uid" || refs[0].Controller == nil || !*refs[0].Controller || refs[0].BlockOwnerDeletion != nil {
		t.Errorf("ownerReferences = %v, want the CronJob as controller without blockOwnerDeletion", refs)
	}
	if got := rerun.GetAnnotations()["cronjob.kubernetes.io/instantiate"]; got != "manual" {
		t.Errorf("instantiate annotation = %q, want manual", got)
	}
}

func TestBuildJobRerunRefusals(t *testing.T) {
	yes := true
	unfinished := func(job *unstructured.Unstructured) { delete(job.Object, "status") }
	for name, tc := range map[string]struct {
		edit func(*unstructured.Unstructured)
		want error
		text string
	}{
		"running": {unfinished, ErrJobRerunConflict, "not finished"},
		"suspended": {func(job *unstructured.Unstructured) {
			unfinished(job)
			_ = unstructured.SetNestedField(job.Object, true, "spec", "suspend")
		}, ErrJobRerunConflict, "resume it"},
		"deleting": {func(job *unstructured.Unstructured) {
			now := metav1.Now()
			job.SetDeletionTimestamp(&now)
		}, ErrJobRerunConflict, "being deleted"},
		"other job controller": {func(job *unstructured.Unstructured) {
			_ = unstructured.SetNestedField(job.Object, "kueue.x-k8s.io/multikueue", "spec", "managedBy")
		}, ErrJobRerunUnsupported, "kueue.x-k8s.io/multikueue"},
		"own selector": {func(job *unstructured.Unstructured) {
			_ = unstructured.SetNestedField(job.Object, true, "spec", "manualSelector")
		}, ErrJobRerunUnsupported, "Pod selector"},
		"other controller": {func(job *unstructured.Unstructured) {
			job.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "jobset.x-k8s.io/v1alpha2", Kind: "JobSet", Name: "train", UID: "js", Controller: &yes}})
		}, ErrJobRerunUnsupported, "JobSet train"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := BuildJobRerun(finishedJob("migrate", tc.edit))
			if !errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.text) {
				t.Errorf("err = %v, want %v mentioning %q", err, tc.want, tc.text)
			}
		})
	}
}

func TestRerunJobRefusesAReplacedJob(t *testing.T) {
	client := newBatchClient("nightly")
	if err := client.Tracker().Create(jobsGVR, finishedJob("migrate", nil), "prod"); err != nil {
		t.Fatal(err)
	}
	m := NewWorkloadManager(client, batchDiscovery())
	if _, err := m.RerunJob(context.Background(), "prod", "migrate", "another-uid"); !errors.Is(err, ErrJobRerunConflict) {
		t.Fatalf("err = %v, want ErrJobRerunConflict", err)
	}
	if _, err := m.RerunJob(context.Background(), "prod", "migrate", "job-uid"); err != nil {
		t.Fatalf("RerunJob: %v", err)
	}
	if got := createdJob(t, client).GetGenerateName(); got != "migrate-rerun-" {
		t.Errorf("generateName = %q", got)
	}
}
