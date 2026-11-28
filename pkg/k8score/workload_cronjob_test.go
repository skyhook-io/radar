package k8score

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"
)

var (
	cronJobsGVR = schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "cronjobs"}
	jobsGVR     = schema.GroupVersionResource{Group: "batch", Version: "v1", Resource: "jobs"}
)

func batchDiscovery() *ResourceDiscovery {
	rd := &ResourceDiscovery{resourceMap: map[string]APIResource{}, gvrMap: map[string]schema.GroupVersionResource{}}
	for kind, gvr := range map[string]schema.GroupVersionResource{"CronJob": cronJobsGVR, "Job": jobsGVR} {
		res := APIResource{Kind: kind, Name: gvr.Resource, Group: gvr.Group, Version: gvr.Version, Namespaced: true}
		rd.resourceMap[strings.ToLower(kind)] = res
		rd.resourceMap[gvr.Resource] = res
		rd.gvrMap[strings.ToLower(kind)] = gvr
		rd.gvrMap[gvr.Resource] = gvr
	}
	return rd
}

func newBatchClient(cronJobName string) *dynamicfake.FakeDynamicClient {
	return newBatchClientWithJobSpec(cronJobName, nil)
}

func newBatchClientWithJobSpec(cronJobName string, jobSpec map[string]any) *dynamicfake.FakeDynamicClient {
	cronJob := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "batch/v1",
		"kind":       "CronJob",
		"metadata":   map[string]any{"name": cronJobName, "namespace": "prod", "uid": "cj-uid"},
		"spec": map[string]any{
			"schedule": "@daily",
			"jobTemplate": map[string]any{
				"metadata": map[string]any{"labels": map[string]any{"app": "report"}},
				"spec": map[string]any{"template": map[string]any{"spec": map[string]any{
					"containers": []any{map[string]any{"name": "app", "image": "report:v1"}},
				}}},
			},
		},
	}}
	for k, v := range jobSpec {
		cronJob.Object["spec"].(map[string]any)["jobTemplate"].(map[string]any)["spec"].(map[string]any)[k] = v
	}
	return dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		cronJobsGVR: "CronJobList", jobsGVR: "JobList",
	}, []runtime.Object{cronJob}...)
}

func createdJob(t *testing.T, client *dynamicfake.FakeDynamicClient) *unstructured.Unstructured {
	t.Helper()
	for _, a := range client.Actions() {
		if ca, ok := a.(clienttesting.CreateAction); ok && ca.GetResource() == jobsGVR {
			return ca.GetObject().(*unstructured.Unstructured)
		}
	}
	t.Fatal("no Job was created")
	return nil
}

// The apiserver appends 5 characters to generateName and truncates the base to
// 58, so a base that keeps "-manual-" whole always yields a name of at most 63:
// the limit of the job-name label the Job's Pods carry.
func TestTriggerCronJobDefaultNameFitsTheJobNameLabel(t *testing.T) {
	for _, cronJobName := range []string{
		"report",
		strings.Repeat("a", 52),
		strings.Repeat("a", 49) + "-bc",
		strings.Repeat("a", 49) + ".bc",
	} {
		t.Run(cronJobName, func(t *testing.T) {
			client := newBatchClient(cronJobName)
			if _, err := NewWorkloadManager(client, batchDiscovery()).TriggerCronJobNamed(context.Background(), "prod", cronJobName, ""); err != nil {
				t.Fatalf("TriggerCronJobNamed: %v", err)
			}
			job := createdJob(t, client)
			if job.GetName() != "" {
				t.Errorf("name = %q, want empty so the apiserver generates it", job.GetName())
			}
			base := job.GetGenerateName()
			if len(base) > 58 || !strings.HasSuffix(base, "-manual-") {
				t.Errorf("generateName = %q (%d chars), want ≤58 ending in -manual-", base, len(base))
			}
			if errs := validation.IsDNS1123Subdomain(base + "abcde"); len(errs) > 0 {
				t.Errorf("generated name %q is invalid: %v", base+"abcde", errs)
			}
			if !strings.HasPrefix(cronJobName, strings.TrimSuffix(base, "-manual-")) {
				t.Errorf("generateName %q does not start with the CronJob name", base)
			}
			if got := job.GetAnnotations()["cronjob.kubernetes.io/instantiate"]; got != "manual" {
				t.Errorf("instantiate annotation = %q", got)
			}
			if refs := job.GetOwnerReferences(); len(refs) != 1 || refs[0].UID != "cj-uid" || refs[0].Name != cronJobName {
				t.Errorf("ownerReferences = %v", refs)
			}
			if job.GetLabels()["app"] != "report" {
				t.Errorf("labels = %v, want the jobTemplate's", job.GetLabels())
			}
		})
	}
}

func TestTriggerCronJobUsesTheGivenName(t *testing.T) {
	client := newBatchClient("report")
	got, err := NewWorkloadManager(client, batchDiscovery()).TriggerCronJobNamed(context.Background(), "prod", "report", "report-rerun-1")
	if err != nil {
		t.Fatalf("TriggerCronJobNamed: %v", err)
	}
	if got.GetName() != "report-rerun-1" {
		t.Errorf("returned name = %q", got.GetName())
	}
	if job := createdJob(t, client); job.GetName() != "report-rerun-1" || job.GetGenerateName() != "" {
		t.Errorf("created name=%q generateName=%q", job.GetName(), job.GetGenerateName())
	}
}

func TestTriggerCronJobRejectsAnInvalidName(t *testing.T) {
	for _, jobName := range []string{"Report", "report_1", "-report", strings.Repeat("a", 64)} {
		t.Run(jobName, func(t *testing.T) {
			client := newBatchClient("report")
			_, err := NewWorkloadManager(client, batchDiscovery()).TriggerCronJobNamed(context.Background(), "prod", "report", jobName)
			if !errors.Is(err, ErrInvalidJobName) {
				t.Fatalf("err = %v, want ErrInvalidJobName", err)
			}
			if len(client.Actions()) != 0 {
				t.Errorf("issued %d API calls before validating the name", len(client.Actions()))
			}
		})
	}
}

// An Indexed Job's Pods get the hostname <job>-<index>, a DNS label of at most
// 63 characters, so the generated name leaves room for the widest index and
// drops dots.
func TestTriggerIndexedCronJobDefaultNameLeavesRoomForTheIndex(t *testing.T) {
	for _, tc := range []struct {
		cronJobName string
		completions int64
	}{
		{strings.Repeat("a", 52), 1},
		{strings.Repeat("a", 52), 10},
		{strings.Repeat("a", 52), 1000},
		{"report.v2", 3},
	} {
		t.Run(tc.cronJobName, func(t *testing.T) {
			client := newBatchClientWithJobSpec(tc.cronJobName, map[string]any{"completionMode": "Indexed", "completions": tc.completions})
			if _, err := NewWorkloadManager(client, batchDiscovery()).TriggerCronJobNamed(context.Background(), "prod", tc.cronJobName, ""); err != nil {
				t.Fatalf("TriggerCronJobNamed: %v", err)
			}
			base := createdJob(t, client).GetGenerateName()
			hostname := fmt.Sprintf("%sabcde-%d", base, tc.completions-1)
			if errs := validation.IsDNS1123Label(hostname); len(errs) > 0 {
				t.Errorf("widest Pod hostname %q is invalid: %v", hostname, errs)
			}
			if !strings.HasSuffix(base, "-manual-") {
				t.Errorf("generateName = %q, want it to end in -manual-", base)
			}
		})
	}
}

func TestTriggerIndexedCronJobRejectsADottedName(t *testing.T) {
	client := newBatchClientWithJobSpec("report", map[string]any{"completionMode": "Indexed", "completions": int64(2)})
	_, err := NewWorkloadManager(client, batchDiscovery()).TriggerCronJobNamed(context.Background(), "prod", "report", "report.rerun")
	if !errors.Is(err, ErrInvalidJobName) {
		t.Fatalf("err = %v, want ErrInvalidJobName", err)
	}
	for _, a := range client.Actions() {
		if a.GetVerb() == "create" {
			t.Fatal("created a Job with a dotted name for an Indexed template")
		}
	}
}

func TestTriggerCronJobTrimsTheGivenName(t *testing.T) {
	client := newBatchClient("report")
	got, err := NewWorkloadManager(client, batchDiscovery()).TriggerCronJobNamed(context.Background(), "prod", "report", "  report-rerun \n")
	if err != nil {
		t.Fatalf("TriggerCronJobNamed: %v", err)
	}
	if got.GetName() != "report-rerun" {
		t.Errorf("name = %q, want report-rerun", got.GetName())
	}
}

func TestTriggerCronJobBlankNameGeneratesOne(t *testing.T) {
	client := newBatchClient("report")
	if _, err := NewWorkloadManager(client, batchDiscovery()).TriggerCronJobNamed(context.Background(), "prod", "report", "   "); err != nil {
		t.Fatalf("TriggerCronJobNamed: %v", err)
	}
	if got := createdJob(t, client).GetGenerateName(); got != "report-manual-" {
		t.Errorf("generateName = %q, want report-manual-", got)
	}
}

// The Pods' hostname is <job>-<index>, so a given name also leaves room for
// the widest index: with 10 completions that is "-9".
func TestTriggerIndexedCronJobGivenNameLeavesRoomForTheIndex(t *testing.T) {
	for _, tc := range []struct {
		length  int
		wantErr bool
	}{{61, false}, {62, true}, {63, true}} {
		t.Run(fmt.Sprint(tc.length), func(t *testing.T) {
			client := newBatchClientWithJobSpec("report", map[string]any{"completionMode": "Indexed", "completions": int64(10)})
			_, err := NewWorkloadManager(client, batchDiscovery()).TriggerCronJobNamed(context.Background(), "prod", "report", strings.Repeat("a", tc.length))
			if got := errors.Is(err, ErrInvalidJobName); got != tc.wantErr {
				t.Fatalf("err = %v, want invalid=%v", err, tc.wantErr)
			}
			if tc.wantErr && !strings.Contains(err.Error(), "61") {
				t.Errorf("err = %v, want it to name the 61-character limit", err)
			}
		})
	}
}

func TestPrepareCronJobTriggerDeterministicNameDigestAndNoTemplateLeak(t *testing.T) {
	client := newBatchClientWithJobSpec(strings.Repeat("a", 49)+".bc", map[string]any{
		"completionMode": "Indexed",
		"completions":    int64(1000),
	})
	m := NewWorkloadManager(client, batchDiscovery())

	opts := PrepareCronJobTriggerOptions{Submission: "sub-12345678"}
	first, err := m.PrepareCronJobTrigger(context.Background(), "prod", strings.Repeat("a", 49)+".bc", opts)
	if err != nil {
		t.Fatalf("PrepareCronJobTrigger first: %v", err)
	}
	second, err := m.PrepareCronJobTrigger(context.Background(), "prod", strings.Repeat("a", 49)+".bc", opts)
	if err != nil {
		t.Fatalf("PrepareCronJobTrigger second: %v", err)
	}

	if first.JobName != second.JobName || first.Digest != second.Digest {
		t.Fatalf("prepare must be deterministic: first=(%q,%q) second=(%q,%q)", first.JobName, first.Digest, second.JobName, second.Digest)
	}
	if first.Job.GetName() != first.JobName || first.Job.GetGenerateName() != "" {
		t.Fatalf("prepared job must carry fixed name=%q, got name=%q generateName=%q", first.JobName, first.Job.GetName(), first.Job.GetGenerateName())
	}
	if strings.Contains(first.JobName, ".") {
		t.Fatalf("indexed preselected name %q must not contain '.'", first.JobName)
	}
	if errs := validation.IsDNS1123Label(fmt.Sprintf("%s-%d", first.JobName, 999)); len(errs) > 0 {
		t.Fatalf("widest pod hostname for %q is invalid: %v", first.JobName, errs)
	}
	if first.Job.GetAnnotations()[CronJobSubmissionAnnotation] != "sub-12345678" {
		t.Fatalf("missing submission annotation: %v", first.Job.GetAnnotations())
	}
	if first.Job.GetLabels()["app"] != "report" {
		t.Fatalf("missing template label: %v", first.Job.GetLabels())
	}
	if !first.Atomicity.NamedCreateAtomic || first.Atomicity.SourceCheckAtomicWithCreate || first.Atomicity.Summary == "" {
		t.Fatalf("unexpected atomicity descriptor: %+v", first.Atomicity)
	}

	wire, err := json.Marshal(first)
	if err != nil {
		t.Fatalf("marshal prepared trigger: %v", err)
	}
	if strings.Contains(string(wire), "report:v1") || strings.Contains(string(wire), "containers") {
		t.Fatalf("serialized prepared trigger must not expose raw template data: %s", wire)
	}
}

func TestPrepareCronJobTriggerRejectsInvalidInputAndTerminatingSource(t *testing.T) {
	client := newBatchClient("report")
	m := NewWorkloadManager(client, batchDiscovery())

	if _, err := m.PrepareCronJobTrigger(context.Background(), "prod", "report", PrepareCronJobTriggerOptions{JobName: "Bad_Name"}); !errors.Is(err, ErrInvalidJobName) {
		t.Fatalf("invalid job name err = %v, want ErrInvalidJobName", err)
	}
	if _, err := m.PrepareCronJobTrigger(context.Background(), "prod", "report", PrepareCronJobTriggerOptions{Submission: "short"}); !errors.Is(err, ErrInvalidCronJobSubmission) {
		t.Fatalf("invalid submission err = %v, want ErrInvalidCronJobSubmission", err)
	}
	if len(client.Actions()) != 0 {
		t.Fatalf("expected zero API calls on invalid input, got %d", len(client.Actions()))
	}

	cj, err := client.Resource(cronJobsGVR).Namespace("prod").Get(context.Background(), "report", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	now := metav1.Now()
	cj.SetDeletionTimestamp(&now)
	if _, err := client.Resource(cronJobsGVR).Namespace("prod").Update(context.Background(), cj, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.PrepareCronJobTrigger(context.Background(), "prod", "report", PrepareCronJobTriggerOptions{Submission: "sub-12345678"}); !errors.Is(err, ErrWorkloadTerminating) {
		t.Fatalf("terminating cronjob err = %v, want ErrWorkloadTerminating", err)
	}
}

func TestCreatePreparedCronJobJobBindsSourceAndDispatchesExactPayload(t *testing.T) {
	client := newBatchClient("report")
	cj, err := client.Resource(cronJobsGVR).Namespace("prod").Get(context.Background(), "report", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cj.SetResourceVersion("10")
	if _, err := client.Resource(cronJobsGVR).Namespace("prod").Update(context.Background(), cj, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}

	m := NewWorkloadManager(client, batchDiscovery())
	prepared, err := m.PrepareCronJobTrigger(context.Background(), "prod", "report", PrepareCronJobTriggerOptions{
		JobName:    "report-reviewed-1",
		Submission: "sub-abcdef01",
	})
	if err != nil {
		t.Fatalf("PrepareCronJobTrigger: %v", err)
	}

	// Status-only resourceVersion bump does not reject dispatch when exact RV is not pinned.
	cj.SetResourceVersion("11")
	if _, err := client.Resource(cronJobsGVR).Namespace("prod").Update(context.Background(), cj, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.CreatePreparedCronJobJob(context.Background(), prepared, CronJobTriggerDispatchOptions{ExpectedSourceResourceVersion: "10"}); !errors.Is(err, ErrCronJobChanged) {
		t.Fatalf("expected ErrCronJobChanged when exact RV pinned, got %v", err)
	}

	res, err := m.CreatePreparedCronJobJob(context.Background(), prepared, CronJobTriggerDispatchOptions{})
	if err != nil {
		t.Fatalf("CreatePreparedCronJobJob: %v", err)
	}
	if !res.Created || res.Recovered || res.JobName != "report-reviewed-1" || res.Submission != "sub-abcdef01" {
		t.Fatalf("unexpected result: %+v", res)
	}
	job := createdJob(t, client)
	if job.GetName() != "report-reviewed-1" || job.GetAnnotations()[CronJobSubmissionAnnotation] != "sub-abcdef01" {
		t.Fatalf("unexpected created job metadata: name=%q ann=%v", job.GetName(), job.GetAnnotations())
	}
}

func TestCreatePreparedCronJobJobRejectsStaleTemplateAndUIDChange(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*unstructured.Unstructured)
	}{
		{
			name: "template image changed",
			mutate: func(cj *unstructured.Unstructured) {
				_ = unstructured.SetNestedSlice(cj.Object, []any{map[string]any{"name": "app", "image": "report:v2"}}, "spec", "jobTemplate", "spec", "template", "spec", "containers")
			},
		},
		{
			name: "cronjob recreated with new UID",
			mutate: func(cj *unstructured.Unstructured) {
				cj.SetUID("cj-uid-2")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newBatchClient("report")
			m := NewWorkloadManager(client, batchDiscovery())
			prepared, err := m.PrepareCronJobTrigger(context.Background(), "prod", "report", PrepareCronJobTriggerOptions{Submission: "sub-stale0001"})
			if err != nil {
				t.Fatal(err)
			}
			cj, _ := client.Resource(cronJobsGVR).Namespace("prod").Get(context.Background(), "report", metav1.GetOptions{})
			tc.mutate(cj)
			if _, err := client.Resource(cronJobsGVR).Namespace("prod").Update(context.Background(), cj, metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}

			_, err = m.CreatePreparedCronJobJob(context.Background(), prepared, CronJobTriggerDispatchOptions{})
			if !errors.Is(err, ErrCronJobChanged) {
				t.Fatalf("err = %v, want ErrCronJobChanged", err)
			}
			for _, a := range client.Actions() {
				if a.GetVerb() == "create" {
					t.Fatal("must not create a Job after source CronJob changed")
				}
			}
		})
	}
}

func TestCreatePreparedCronJobJobDistinguishesRecoveryFromOccupiedName(t *testing.T) {
	t.Run("recovers confirmed prior job on AlreadyExists", func(t *testing.T) {
		client := newBatchClient("report")
		m := NewWorkloadManager(client, batchDiscovery())
		prepared, err := m.PrepareCronJobTrigger(context.Background(), "prod", "report", PrepareCronJobTriggerOptions{Submission: "sub-recover01"})
		if err != nil {
			t.Fatal(err)
		}
		existing := prepared.Job.DeepCopy()
		existing.SetUID("job-uid-1")
		if _, err := client.Resource(jobsGVR).Namespace("prod").Create(context.Background(), existing, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}

		res, err := m.CreatePreparedCronJobJob(context.Background(), prepared, CronJobTriggerDispatchOptions{})
		if err != nil {
			t.Fatalf("recovery failed: %v", err)
		}
		if res.Created || !res.Recovered || res.UID != "job-uid-1" {
			t.Fatalf("want Recovered=true Created=false UID=job-uid-1, got %+v", res)
		}
	})

	t.Run("recovers confirmed prior job even if CronJob later changed", func(t *testing.T) {
		client := newBatchClient("report")
		m := NewWorkloadManager(client, batchDiscovery())
		prepared, err := m.PrepareCronJobTrigger(context.Background(), "prod", "report", PrepareCronJobTriggerOptions{Submission: "sub-recover02"})
		if err != nil {
			t.Fatal(err)
		}
		existing := prepared.Job.DeepCopy()
		existing.SetUID("job-uid-2")
		if _, err := client.Resource(jobsGVR).Namespace("prod").Create(context.Background(), existing, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		cj, _ := client.Resource(cronJobsGVR).Namespace("prod").Get(context.Background(), "report", metav1.GetOptions{})
		_ = unstructured.SetNestedSlice(cj.Object, []any{map[string]any{"name": "app", "image": "report:v2"}}, "spec", "jobTemplate", "spec", "template", "spec", "containers")
		_, _ = client.Resource(cronJobsGVR).Namespace("prod").Update(context.Background(), cj, metav1.UpdateOptions{})

		res, err := m.CreatePreparedCronJobJob(context.Background(), prepared, CronJobTriggerDispatchOptions{})
		if err != nil {
			t.Fatalf("stale-source recovery failed: %v", err)
		}
		if res.Created || !res.Recovered || res.UID != "job-uid-2" {
			t.Fatalf("want Recovered=true Created=false UID=job-uid-2, got %+v", res)
		}
	})

	t.Run("occupied by different submission or owner is ErrJobNameOccupied", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			mutate func(*unstructured.Unstructured)
		}{
			{
				name: "different submission",
				mutate: func(j *unstructured.Unstructured) {
					ann := j.GetAnnotations()
					ann[CronJobSubmissionAnnotation] = "sub-other9999"
					j.SetAnnotations(ann)
				},
			},
			{
				name: "different owner UID",
				mutate: func(j *unstructured.Unstructured) {
					refs := j.GetOwnerReferences()
					refs[0].UID = "other-cj-uid"
					j.SetOwnerReferences(refs)
				},
			},
			{
				name: "no owner reference",
				mutate: func(j *unstructured.Unstructured) {
					j.SetOwnerReferences(nil)
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				client := newBatchClient("report")
				m := NewWorkloadManager(client, batchDiscovery())
				prepared, err := m.PrepareCronJobTrigger(context.Background(), "prod", "report", PrepareCronJobTriggerOptions{
					JobName:    "report-fixed",
					Submission: "sub-mine00001",
				})
				if err != nil {
					t.Fatal(err)
				}
				occupant := prepared.Job.DeepCopy()
				tc.mutate(occupant)
				if _, err := client.Resource(jobsGVR).Namespace("prod").Create(context.Background(), occupant, metav1.CreateOptions{}); err != nil {
					t.Fatal(err)
				}

				_, err = m.CreatePreparedCronJobJob(context.Background(), prepared, CronJobTriggerDispatchOptions{})
				if !errors.Is(err, ErrJobNameOccupied) {
					t.Fatalf("err = %v, want ErrJobNameOccupied", err)
				}
				_, found, lookupErr := m.LookupPreparedCronJobJob(context.Background(), prepared)
				if !found || !errors.Is(lookupErr, ErrJobNameOccupied) {
					t.Fatalf("lookup = (found=%v, err=%v), want found=true ErrJobNameOccupied", found, lookupErr)
				}
			})
		}
	})

	t.Run("unreadable existing job on AlreadyExists is ErrCronJobProvenanceUnchecked", func(t *testing.T) {
		client := newBatchClient("report")
		m := NewWorkloadManager(client, batchDiscovery())
		prepared, err := m.PrepareCronJobTrigger(context.Background(), "prod", "report", PrepareCronJobTriggerOptions{Submission: "sub-unreadable1"})
		if err != nil {
			t.Fatal(err)
		}
		client.PrependReactor("create", "jobs", func(clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewAlreadyExists(schema.GroupResource{Group: "batch", Resource: "jobs"}, prepared.JobName)
		})
		client.PrependReactor("get", "jobs", func(clienttesting.Action) (bool, runtime.Object, error) {
			return true, nil, apierrors.NewForbidden(schema.GroupResource{Group: "batch", Resource: "jobs"}, prepared.JobName, errors.New("denied"))
		})

		_, err = m.CreatePreparedCronJobJob(context.Background(), prepared, CronJobTriggerDispatchOptions{})
		if !errors.Is(err, ErrCronJobProvenanceUnchecked) || !apierrors.IsForbidden(err) {
			t.Fatalf("err = %v, want wrapped ErrCronJobProvenanceUnchecked + Forbidden", err)
		}
	})
}

func TestCreatePreparedCronJobJobDryRunAndTamperRejection(t *testing.T) {
	client := newBatchClient("report")
	var sawDryRun []string
	client.PrependReactor("create", "jobs", func(a clienttesting.Action) (bool, runtime.Object, error) {
		ca := a.(clienttesting.CreateActionImpl)
		sawDryRun = ca.CreateOptions.DryRun
		return false, nil, nil
	})
	m := NewWorkloadManager(client, batchDiscovery())
	prepared, err := m.PrepareCronJobTrigger(context.Background(), "prod", "report", PrepareCronJobTriggerOptions{Submission: "sub-dryrun001"})
	if err != nil {
		t.Fatal(err)
	}

	res, err := m.CreatePreparedCronJobJob(context.Background(), prepared, CronJobTriggerDispatchOptions{DryRun: true})
	if err != nil {
		t.Fatalf("DryRun dispatch failed: %v", err)
	}
	if len(sawDryRun) != 1 || sawDryRun[0] != metav1.DryRunAll || !res.Created || res.UID != "" {
		t.Fatalf("unexpected dry-run result: dryRun=%v res=%+v", sawDryRun, res)
	}

	// Mutating prepared.Job after prepare must fail validation against Digest.
	tampered := *prepared
	tampered.Job = prepared.Job.DeepCopy()
	_ = unstructured.SetNestedField(tampered.Job.Object, int64(99), "spec", "backoffLimit")
	if _, err := m.CreatePreparedCronJobJob(context.Background(), &tampered, CronJobTriggerDispatchOptions{SkipSourceReverify: true}); err == nil {
		t.Fatal("expected tampered prepared job payload to fail validation")
	}
}
