package cnpg

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	auth "github.com/skyhook-io/radar/internal/auth"
	integration "github.com/skyhook-io/radar/internal/integration"
	"github.com/skyhook-io/radar/internal/podlogs"

	batchv1 "k8s.io/api/batch/v1"

	corev1 "k8s.io/api/core/v1"

	discoveryv1 "k8s.io/api/discovery/v1"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	k8sfake "k8s.io/client-go/kubernetes/fake"

	k8stesting "k8s.io/client-go/testing"
)

func cnpgRestoredCluster() *unstructured.Unstructured {
	return cnpgActionCluster(func(obj map[string]any) {
		spec := obj["spec"].(map[string]any)
		delete(spec, "plugins")
		delete(spec, "backup")
		spec["instances"] = int64(1)
		spec["bootstrap"] = map[string]any{"recovery": map[string]any{
			"source":         "origin",
			"recoveryTarget": map[string]any{"targetTime": "2026-09-29T08:00:00Z"},
		}}
		spec["externalClusters"] = []any{map[string]any{"name": "origin", "plugin": map[string]any{
			"name": "barman-cloud.cloudnative-pg.io", "parameters": map[string]any{"barmanObjectName": "store", "serverName": "pg-src"},
		}}}
		status := obj["status"].(map[string]any)
		status["phase"] = "Setting up primary"
		status["instances"] = int64(1)
		status["readyInstances"] = int64(0)
	})
}

func testControllerRefs(kind, name, uid string) []metav1.OwnerReference {
	yes := true
	apiVersion := "postgresql.cnpg.io/v1"
	if kind == "Job" {
		apiVersion = "batch/v1"
	}
	return []metav1.OwnerReference{{APIVersion: apiVersion, Kind: kind, Name: name, UID: types.UID(uid), Controller: &yes}}
}

func TestCNPGRecoverySpecOf(t *testing.T) {
	r := cnpgRecoverySpecOf(cnpgRestoredCluster())
	if r == nil || r.SourceKind != "objectStore" || r.ObjectStore != "store" || r.ServerName != "pg-src" || r.Target["targetTime"] != "2026-09-29T08:00:00Z" {
		t.Fatalf("unexpected recovery spec: %+v", r)
	}
	backup := cnpgActionCluster(func(obj map[string]any) {
		obj["spec"].(map[string]any)["bootstrap"] = map[string]any{"recovery": map[string]any{"backup": map[string]any{"name": "b1"}}}
	})
	if r := cnpgRecoverySpecOf(backup); r == nil || r.SourceKind != "backup" || r.Backup != "b1" {
		t.Fatalf("backup recovery: %+v", r)
	}
	if cnpgRecoverySpecOf(cnpgActionCluster(nil)) != nil {
		t.Fatal("a Cluster without bootstrap.recovery is not a restore")
	}
}

func TestCNPGRecoverySnapshotClassifiesPodsByOwner(t *testing.T) {
	cluster := cnpgRestoredCluster()
	job := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "pg-1-full-recovery", Namespace: "db", UID: "job-uid", Labels: map[string]string{"cnpg.io/cluster": "pg", jobRoleLabel: "full-recovery"}, OwnerReferences: testControllerRefs("Cluster", "pg", cnpgActionTestUID)},
		Status:     batchv1.JobStatus{Active: 1},
	}
	foreignJob := &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "pg-other", Namespace: "db", Labels: map[string]string{"cnpg.io/cluster": "pg"}, OwnerReferences: testControllerRefs("Cluster", "pg", "old-uid")},
	}
	recoveryPod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "pg-1-full-recovery-abcde", Namespace: "db", UID: "p1", Labels: map[string]string{"cnpg.io/cluster": "pg"}, OwnerReferences: testControllerRefs("Job", "pg-1-full-recovery", "job-uid")},
		Spec:       corev1.PodSpec{InitContainers: []corev1.Container{{Name: "bootstrap-controller"}}, Containers: []corev1.Container{{Name: "full-recovery"}}},
		Status: corev1.PodStatus{
			Phase:                 corev1.PodRunning,
			InitContainerStatuses: []corev1.ContainerStatus{{Name: "bootstrap-controller", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0, Reason: "Completed"}}}},
			ContainerStatuses:     []corev1.ContainerStatus{{Name: "full-recovery", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}},
		},
	}
	strayPod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "pg-other-xyz", Namespace: "db", Labels: map[string]string{"cnpg.io/cluster": "pg"}, OwnerReferences: testControllerRefs("Job", "pg-other", "j2")}}
	events := []runtime.Object{
		&corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: "e1", Namespace: "db"}, InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "pg-1-full-recovery-abcde", UID: "p1"}, Type: "Warning", Reason: "BackOff", Message: "restarting", LastTimestamp: metav1.NewTime(time.Now())},
		&corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: "e2", Namespace: "db"}, InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "unrelated"}, Type: "Warning", Reason: "Other"},
	}
	oldPod := recoveryPod.DeepCopy()
	oldPod.Name, oldPod.UID = "pg-old-recovery", "old-pod"
	oldPod.OwnerReferences = testControllerRefs("Job", job.Name, "old-job")
	for _, subject := range []corev1.ObjectReference{{Kind: "Pod", Name: recoveryPod.Name, UID: "old-p1"}, {Kind: "Job", Name: job.Name, UID: "old-job"}, {Kind: "Cluster", Name: cluster.GetName(), UID: "old-cluster"}} {
		events = append(events, &corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: "old-" + subject.Kind, Namespace: "db"}, InvolvedObject: subject, Reason: "OldFailure"})
	}
	typed := k8sfake.NewSimpleClientset(append([]runtime.Object{job, foreignJob, recoveryPod, strayPod, oldPod}, events...)...)
	s := newTestReader(nil)
	ctx := context.Background()

	snap := s.RecoverySnapshot(ctx, typed, cluster)
	if len(snap.Jobs) != 1 || snap.Jobs[0].Name != "pg-1-full-recovery" {
		t.Fatalf("only the Cluster-owned Job counts: %+v", snap.Jobs)
	}
	if snap.Jobs[0].Role != "full-recovery" {
		t.Errorf("job role = %q, want the operator's cnpg.io/jobRole", snap.Jobs[0].Role)
	}
	if len(snap.Pods) != 1 || snap.Pods[0].Kind != "job" || !snap.Pods[0].OwnerVerified {
		t.Fatalf("only the owned Job's Pod counts: %+v", snap.Pods)
	}
	if snap.Pods[0].InitContainers[0].State != "terminated" || snap.Pods[0].Containers[0].State != "running" {
		t.Fatalf("container states: %+v", snap.Pods[0])
	}
	if len(snap.Events) != 1 || snap.Events[0].Reason != "BackOff" {
		t.Fatalf("events should be limited to the recovery objects: %+v", snap.Events)
	}
	if snap.Coverage["pods"].State != cnpgReadOK || snap.Recovery == nil || snap.Cluster.ReadyInstances == nil || *snap.Cluster.ReadyInstances != 0 {
		t.Fatalf("snapshot: %+v", snap)
	}
}

func TestCNPGRecoverySnapshotReportsDeniedReads(t *testing.T) {
	typed := k8sfake.NewSimpleClientset()
	typed.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apiForbidden("pods")
	})
	snap := newTestReader(nil).RecoverySnapshot(context.Background(), typed, cnpgRestoredCluster())
	if g := snap.Coverage["pods"].Grant; snap.Coverage["pods"].State != cnpgReadDenied || g == nil || g.Verb != "list" || g.Resource != "pods" {
		t.Fatalf("a denied Pod list must be reported with its grant: %+v", snap.Coverage["pods"])
	}
	if len(snap.Pods) != 0 {
		t.Fatal("no Pods when they cannot be read")
	}
}

func TestRecordCNPGRestoreValidation(t *testing.T) {
	restored := cnpgRestoredCluster()
	source := cnpgActionCluster(func(obj map[string]any) {
		m := obj["metadata"].(map[string]any)
		m["name"], m["uid"] = "pg-src", "src-uid"
	})
	env := newCNPGActionEnv(t, []runtime.Object{restored, source})
	now := time.Date(2026, 9, 30, 9, 0, 0, 0, time.UTC)
	req := cnpgActionReq(t, nil, map[string]any{"checked": "  row counts match  ", "targetTime": "2026-09-29T08:00:00Z", "source": map[string]any{"name": "pg-src"}})

	note, err := RecordCNPGRestoreValidation(context.Background(), env.dyn, "db", "pg", req, "alice", now)
	if err != nil {
		t.Fatal(err)
	}
	if note.Checked != "row counts match" || note.RecordedBy != "alice" || note.RecordedAt != "2026-09-30T09:00:00Z" {
		t.Fatalf("note: %+v", note)
	}
	if note.Source == nil || note.Source.UID != "src-uid" || !note.Source.Verified || note.Target.UID != cnpgActionTestUID {
		t.Fatalf("UIDs must come from the server's reads: %+v", note)
	}
	if len(env.patches) != 1 {
		t.Fatalf("want one patch, got %d", len(env.patches))
	}
	body := cnpgActionPatchBody(t, env.patches[0])
	if body["metadata"].(map[string]any)["resourceVersion"] != "42" {
		t.Fatal("the patch must be bound to the resourceVersion read")
	}
	raw := cnpgActionAnnotations(t, body)[cnpgRestoreValidationAnno].(string)
	var stored CNPGRestoreValidation
	if err := json.Unmarshal([]byte(raw), &stored); err != nil || stored.Checked != "row counts match" {
		t.Fatalf("stored annotation: %s (%v)", raw, err)
	}
}

func TestRecordCNPGRestoreValidationRefusals(t *testing.T) {
	notRestored := cnpgActionCluster(nil)
	env := newCNPGActionEnv(t, []runtime.Object{notRestored})
	now := time.Now()
	if _, err := RecordCNPGRestoreValidation(context.Background(), env.dyn, "db", "pg", cnpgActionReq(t, nil, map[string]any{"checked": "x"}), "", now); err == nil {
		t.Fatal("a Cluster that was not restored cannot carry a validation note")
	} else if ae, ok := cnpgActionStatus(t, err); !ok || ae.Code != integration.ActionCodeBlocked {
		t.Fatalf("want blocked, got %v", err)
	}
	env = newCNPGActionEnv(t, []runtime.Object{cnpgRestoredCluster()})
	for name, params := range map[string]any{
		"empty":         map[string]any{"checked": "   "},
		"bad target":    map[string]any{"checked": "ok", "targetTime": "yesterday"},
		"unknown field": map[string]any{"checked": "ok", "recordedBy": "mallory"},
	} {
		if _, err := RecordCNPGRestoreValidation(context.Background(), env.dyn, "db", "pg", cnpgActionReq(t, nil, params), "", now); err == nil {
			t.Fatalf("%s: want an error", name)
		}
	}
	stale := cnpgActionReq(t, nil, map[string]any{"checked": "ok"})
	stale.UID = "other"
	if _, err := RecordCNPGRestoreValidation(context.Background(), env.dyn, "db", "pg", stale, "", now); err == nil {
		t.Fatal("a recreated Cluster must be refused")
	}
	if len(env.patches) != 0 {
		t.Fatal("refusals must not write")
	}
}

func TestParseCNPGRestoreValidation(t *testing.T) {
	if v, e := parseCNPGRestoreValidation("", "u"); v != nil || e != "" {
		t.Fatal("absent is not an error")
	}
	if _, e := parseCNPGRestoreValidation("{", "u"); e == "" {
		t.Fatal("malformed must be reported")
	}
	if _, e := parseCNPGRestoreValidation(`{"version":1,"recordedAt":"2026-09-30T00:00:00Z"}`, "u"); e == "" {
		t.Fatal("a note without what was checked is not a note")
	}
	note := func(version int, targetUID string) string {
		return fmt.Sprintf(`{"version":%d,"recordedAt":"2026-09-30T00:00:00Z","checked":"row counts","target":{"namespace":"db","name":"pg","uid":%q,"verified":true}}`, version, targetUID)
	}
	if v, e := parseCNPGRestoreValidation(note(1, "u"), "u"); v == nil || e != "" {
		t.Fatalf("a v1 note on its Cluster = %v, %q", v, e)
	}
	for _, version := range []int{0, 2} {
		if v, e := parseCNPGRestoreValidation(note(version, "u"), "u"); v != nil || !strings.Contains(e, "format version") {
			t.Errorf("version %d = %v, %q; want it skipped as unknown", version, v, e)
		}
	}
	if v, e := parseCNPGRestoreValidation(note(1, "earlier"), "u"); v != nil || e == "" {
		t.Errorf("a note recorded on an earlier Cluster of this name = %v, %q; want it skipped", v, e)
	}
}

func TestCNPGReportLogLineRedactsQueryText(t *testing.T) {
	line := `2026-09-30T00:00:00.000000000Z {"level":"info","logger":"postgres","msg":"record","record":{"message":"duration: 1.2 ms  statement: SELECT * FROM users WHERE email='a@b.c'","query":"SELECT 1","detail":"parameters: $1 = 'x'","error_severity":"LOG"}}`
	out := cnpgReportLogLine(&podlogs.Redactor{Always: true}, line, false)
	if strings.Contains(out, "users") || strings.Contains(out, "SELECT 1") || strings.Contains(out, "$1") {
		t.Fatalf("query text leaked: %s", out)
	}
	if !strings.HasPrefix(out, "2026-09-30T00:00:00.000000000Z ") || !strings.Contains(out, "duration: 1.2 ms  statement: ") {
		t.Fatalf("timestamp and the non-query part must survive: %s", out)
	}
	if kept := cnpgReportLogLine(&podlogs.Redactor{Always: true}, line, true); !strings.Contains(kept, "SELECT * FROM users") {
		t.Fatalf("opt-in keeps query text: %s", kept)
	}
	if plain := cnpgReportLogLine(&podlogs.Redactor{Always: true}, "connecting to postgresql://app:s3cretpw@db:5432/app", false); strings.Contains(plain, "s3cretpw") {
		t.Fatalf("secret patterns are redacted on every line: %s", plain)
	}
}

// Every PostgreSQL message format that carries SQL, as postgres.c and
// auto_explain write them; none may keep the literal without the opt-in.
func TestCNPGReportLogLineRedactsEverySQLFormat(t *testing.T) {
	const secret = "private-customer-data"
	record := func(message, detail string) string {
		b, _ := json.Marshal(map[string]any{"level": "info", "logger": "postgres", "msg": "record",
			"record": map[string]any{"message": message, "detail": detail, "error_severity": "LOG"}})
		return "2026-09-30T00:00:00.000000000Z " + string(b)
	}
	for name, line := range map[string]string{
		"statement":          record("statement: SELECT '"+secret+"'", ""),
		"duration statement": record("duration: 0.4 ms  statement: SELECT '"+secret+"'", ""),
		"execute":            record("execute S_1: SELECT '"+secret+"'", ""),
		"execute unnamed":    record("execute <unnamed>: SELECT '"+secret+"'", ""),
		"execute portal":     record("execute S_1/C_2: SELECT '"+secret+"'", ""),
		"execute fetch":      record("execute fetch from S_1/C_2: SELECT '"+secret+"'", ""),
		"duration execute":   record("duration: 0.4 ms  execute S_1: SELECT '"+secret+"'", ""),
		"parse":              record("parse S_1: SELECT '"+secret+"'", ""),
		"duration parse":     record("duration: 0.1 ms  parse <unnamed>: SELECT '"+secret+"'", ""),
		"bind":               record("bind S_1: SELECT '"+secret+"'", ""),
		"duration bind":      record("duration: 0.1 ms  bind <unnamed>/C_1: SELECT '"+secret+"'", ""),
		"auto_explain":       record("duration: 12.0 ms  plan:\nQuery Text: SELECT '"+secret+"'", ""),
		"bind parameters":    record("execute S_1: SELECT $1", "parameters: $1 = '"+secret+"'"),
		"Parameters":         record("duration: 1 ms", "Parameters: $1 = '"+secret+"'"),
		"plain statement":    "2026-09-30 00:00:00 UTC [42] LOG:  statement: SELECT '" + secret + "'",
		"plain execute":      "2026-09-30 00:00:00 UTC [42] LOG:  duration: 0.4 ms  execute S_1: SELECT '" + secret + "'",
		"plain parameters":   "2026-09-30 00:00:00 UTC [42] DETAIL:  parameters: $1 = '" + secret + "'",
		"parse name spaces":  record("duration: 1 ms  parse customer lookup: SELECT '"+secret+"'", ""),
		"bind name spaces":   record("duration: 1 ms  bind customer lookup: SELECT '"+secret+"'", ""),
		"execute name space": record("execute customer lookup: SELECT '"+secret+"'", ""),
		"name with colon":    record("execute a: b/c: d: SELECT '"+secret+"'", ""),
		"upper case":         record("EXECUTE Customer Lookup: SELECT '"+secret+"'", ""),
		"plain name spaces":  "2026-09-30 00:00:00 UTC [42] LOG:  duration: 0.4 ms  execute customer lookup: SELECT '" + secret + "'",
		"deadlock detail":    record("deadlock detected", "Process 101 waits for ShareLock on transaction 7; blocked by process 102.\nProcess 102 waits for ShareLock on transaction 8; blocked by process 101.\nProcess 101: UPDATE t SET v = '"+secret+"'\nProcess 102: UPDATE t SET v = 'other'"),
		"plain deadlock":     "\tProcess 101: UPDATE t SET v = '" + secret + "'",
		"plain pgaudit":      "2026-09-30 00:00:00 UTC [42] LOG:  AUDIT: SESSION,1,1,WRITE,INSERT,,,\"INSERT INTO t VALUES ('" + secret + "')\",<not logged>",
		"pgaudit record": func() string {
			b, _ := json.Marshal(map[string]any{"level": "info", "logger": "pgaudit", "msg": "record",
				"record": map[string]any{"error_severity": "LOG", "audit": map[string]any{
					"audit_type": "SESSION", "class": "WRITE", "command": "INSERT",
					"statement": "INSERT INTO t VALUES ($1)", "parameter": secret,
				}}})
			return "2026-09-30T00:00:00.000000000Z " + string(b)
		}(),
		"pgaudit statement": func() string {
			b, _ := json.Marshal(map[string]any{"level": "info", "logger": "pgaudit", "msg": "record",
				"record": map[string]any{"audit": map[string]any{"statement": "SELECT '" + secret + "'", "parameter": "<not logged>"}}})
			return "2026-09-30T00:00:00.000000000Z " + string(b)
		}(),
	} {
		if out := cnpgReportLogLine(&podlogs.Redactor{Always: true}, line, false); strings.Contains(out, secret) {
			t.Errorf("%s: SQL kept with queryText off: %s", name, out)
		}
		if out := cnpgReportLogLine(&podlogs.Redactor{Always: true}, line, true); !strings.Contains(out, secret) {
			t.Errorf("%s: opt-in lost the query text: %s", name, out)
		}
	}
	keep := record("checkpoint complete: wrote 3 buffers", "")
	if out := cnpgReportLogLine(&podlogs.Redactor{Always: true}, keep, false); !strings.Contains(out, "checkpoint complete: wrote 3 buffers") {
		t.Errorf("a message without SQL was redacted: %s", out)
	}
	deadlock := record("deadlock detected", "Process 101 waits for ShareLock on transaction 7; blocked by process 102.\nProcess 101: UPDATE t")
	if out := cnpgReportLogLine(&podlogs.Redactor{Always: true}, deadlock, false); !strings.Contains(out, "blocked by process 102") || strings.Contains(out, "UPDATE t") {
		t.Errorf("a deadlock keeps its wait graph and loses the statements: %s", out)
	}
	audit, _ := json.Marshal(map[string]any{"record": map[string]any{"audit": map[string]any{"class": "WRITE", "command": "INSERT", "statement": "INSERT INTO t VALUES (1)"}}})
	if out := cnpgReportLogLine(&podlogs.Redactor{Always: true}, string(audit), false); !strings.Contains(out, `"command":"INSERT"`) || strings.Contains(out, "VALUES") {
		t.Errorf("a pgaudit record keeps its class and command and loses the statement: %s", out)
	}
}

func TestCNPGReportSecretNames(t *testing.T) {
	obj := map[string]any{"spec": map[string]any{
		"superuserSecret": map[string]any{"name": "su"},
		"certificates":    map[string]any{"serverTLSSecret": "tls", "serverCASecret": "ca"},
		"bootstrap":       map[string]any{"initdb": map[string]any{"secret": map[string]any{"name": "app"}}},
		"configuration":   map[string]any{"s3Credentials": map[string]any{"accessKeyId": map[string]any{"name": "creds", "key": "ID"}}},
		"monitoring":      map[string]any{"customQueriesConfigMap": []any{map[string]any{"name": "queries", "key": "q.yaml"}}},
		"imageCatalogRef": map[string]any{"name": "catalog", "kind": "ImageCatalog"},
	}}
	got := map[string]bool{}
	cnpgReportSecretNamesIn(obj, "Cluster/pg", func(name, _ string) { got[name] = true })
	for _, want := range []string{"su", "tls", "ca", "app", "creds"} {
		if !got[want] {
			t.Errorf("missing Secret %q in %v", want, got)
		}
	}
	for _, not := range []string{"queries", "catalog", "[REDACTED]"} {
		if got[not] {
			t.Errorf("%q is not a Secret", not)
		}
	}
}

func TestCNPGReportBundle(t *testing.T) {
	cluster := cnpgActionCluster(nil)
	pod := cnpgActionPod("pg-1", "pod-1", true)
	pod.Spec = corev1.PodSpec{
		Containers: []corev1.Container{{Name: "postgres", Command: []string{"postgres"}, Args: []string{"postgresql://app:pod-password@db/pg"}, Env: []corev1.EnvVar{{Name: "DB_PASSWORD", Value: "hunter2"}, {Name: "PGDATA", Value: "/var/lib"}}}},
		Volumes:    []corev1.Volume{{Name: "su", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "pg-superuser"}}}},
	}
	podSpecCopy, err := json.Marshal(pod.Spec)
	if err != nil {
		t.Fatal(err)
	}
	pod.Annotations = map[string]string{"cnpg.io/podSpec": string(podSpecCopy), "kubectl.kubernetes.io/last-applied-configuration": string(podSpecCopy), "cnpg.io/instanceRole": "primary"}
	currentBackup := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": Group + "/v1", "kind": "Backup",
		"metadata": map[string]any{"name": "current-backup", "namespace": cluster.GetNamespace(), "uid": "current-backup-uid"},
		"spec":     map[string]any{"cluster": map[string]any{"name": cluster.GetName()}},
		"status":   map[string]any{"pluginMetadata": map[string]any{"clusterUID": string(cluster.GetUID())}},
	}}
	oldBackup := currentBackup.DeepCopy()
	oldBackup.SetName("predecessor-backup")
	oldBackup.SetUID("predecessor-backup-uid")
	if err := unstructured.SetNestedField(oldBackup.Object, "old-cluster-uid", "status", "pluginMetadata", "clusterUID"); err != nil {
		t.Fatal(err)
	}
	if err := unstructured.SetNestedMap(oldBackup.Object, map[string]any{"name": "predecessor-only-secret", "key": "password"}, "spec", "credentials"); err != nil {
		t.Fatal(err)
	}
	ownedPVC := &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "current-pvc", Namespace: cluster.GetNamespace(), UID: "current-pvc-uid", Labels: pod.Labels, OwnerReferences: pod.OwnerReferences}}
	foreignPVC := ownedPVC.DeepCopy()
	foreignPVC.Name, foreignPVC.UID = "unowned-pvc", "unowned-pvc-uid"
	foreignPVC.OwnerReferences = nil
	env := newCNPGActionEnv(t, []runtime.Object{cluster, currentBackup, oldBackup}, pod, ownedPVC, foreignPVC)
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "pg-init", Namespace: cluster.GetNamespace(), Labels: map[string]string{clusterLabel: cluster.GetName()}, OwnerReferences: []metav1.OwnerReference{{APIVersion: "postgresql.cnpg.io/v1", Kind: "Cluster", Name: cluster.GetName(), UID: cluster.GetUID(), Controller: boolPtr(true)}}}, Spec: batchv1.JobSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "init", Command: []string{"psql", "postgresql://app:job-password@db/pg"}}}}}}}
	job.UID = "current-job-uid"
	job.Spec.Template.Annotations = pod.Annotations
	job.Spec.Template.Spec.Containers[0].Env = []corev1.EnvVar{{Name: "FROM_SECRET", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "pg-job-credentials"}, Key: "password"}}}}
	if _, err := env.typed.BatchV1().Jobs(job.Namespace).Create(context.Background(), job, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, fixture := range []struct{ name, ownerUID string }{{"current-job-pod", string(job.UID)}, {"predecessor-job-pod", "old-job-uid"}} {
		p := cnpgActionPod(fixture.name, fixture.name+"-uid", false)
		p.OwnerReferences = []metav1.OwnerReference{{APIVersion: "batch/v1", Kind: "Job", Name: job.Name, UID: types.UID(fixture.ownerUID), Controller: boolPtr(true)}}
		if _, err := env.typed.CoreV1().Pods(p.Namespace).Create(context.Background(), p, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	event := &corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: "pg-failed", Namespace: cluster.GetNamespace()}, InvolvedObject: corev1.ObjectReference{Kind: "Cluster", Name: cluster.GetName(), UID: cluster.GetUID()}, Message: "failed connecting to postgresql://app:event-password@db/pg"}
	if _, err := env.typed.CoreV1().Events(event.Namespace).Create(context.Background(), event, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, fixture := range []struct{ event, kind, name, uid string }{
		{"current-volume-event", "PersistentVolumeClaim", ownedPVC.Name, string(ownedPVC.UID)},
		{"unowned-volume-event", "PersistentVolumeClaim", foreignPVC.Name, string(foreignPVC.UID)},
		{"predecessor-cluster-event", "Cluster", cluster.GetName(), "old-cluster-uid"},
		{"predecessor-pod-event", "Pod", pod.Name, "old-pod-uid"},
		{"unverified-pod-event", "Pod", pod.Name, ""},
		{"current-backup-event", "Backup", currentBackup.GetName(), string(currentBackup.GetUID())},
		{"predecessor-backup-event", "Backup", oldBackup.GetName(), string(oldBackup.GetUID())},
	} {
		e := &corev1.Event{ObjectMeta: metav1.ObjectMeta{Name: fixture.event, Namespace: cluster.GetNamespace()}, InvolvedObject: corev1.ObjectReference{Kind: fixture.kind, Name: fixture.name, UID: types.UID(fixture.uid)}}
		if _, err := env.typed.CoreV1().Events(e.Namespace).Create(context.Background(), e, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	var buf bytes.Buffer
	z := &reportZip{zw: zip.NewWriter(&buf), root: "r", limit: reportTotalCap}
	index := CNPGReportIndex{}
	ctx := context.Background()
	b := &cnpgReportBuilder{reader: newTestReader(nil), ctx: ctx, dyn: env.dyn, typed: env.typed, cluster: cluster, z: z, index: &index, secrets: map[string]map[string]bool{}}
	b.build(ReportOptions{})
	if err := z.zw.Close(); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range zr.File {
		rc, _ := f.Open()
		data, _ := io.ReadAll(rc)
		rc.Close()
		files[f.Name] = string(data)
	}
	for _, want := range []string{"r/manifests/cluster.yaml", "r/manifests/cluster-pods.yaml", "r/manifests/backups.yaml"} {
		if _, ok := files[want]; !ok {
			t.Errorf("missing %s (have %v)", want, keysOf(files))
		}
	}
	if strings.Contains(files["r/manifests/cluster-pods.yaml"], "hunter2") || !strings.Contains(files["r/manifests/cluster-pods.yaml"], "/var/lib") {
		t.Fatal("sensitive env values must be redacted, others kept")
	}
	for file, password := range map[string]string{"r/manifests/cluster-pods.yaml": "pod-password", "r/manifests/cluster-jobs.yaml": "job-password", "r/manifests/events.yaml": "event-password"} {
		if files[file] == "" || strings.Contains(files[file], password) || !strings.Contains(files[file], "REDACTED") {
			t.Errorf("inline password survived %s: %s", file, files[file])
		}
	}
	if strings.Contains(files["r/manifests/cluster-pods.yaml"], "cnpg.io/podSpec") || !strings.Contains(files["r/manifests/cluster-pods.yaml"], "cnpg.io/instanceRole") {
		t.Fatal("report must remove duplicate spec annotations while retaining diagnostic annotations")
	}
	sourcePod, err := env.typed.CoreV1().Pods(pod.Namespace).Get(ctx, pod.Name, metav1.GetOptions{})
	if err != nil || sourcePod.Annotations["cnpg.io/podSpec"] != string(podSpecCopy) {
		t.Fatalf("report changed source annotations: %v", err)
	}
	secrets := b.secretRefs()
	if len(secrets) != 2 || secrets[0].Name != "pg-job-credentials" || len(secrets[0].ReferencedBy) != 1 || secrets[0].ReferencedBy[0] != "Job/pg-init" || secrets[1].Name != "pg-superuser" {
		t.Fatalf("secret names: %+v", secrets)
	}
	if !strings.Contains(files["r/manifests/cluster-jobs.yaml"], "pg-job-credentials") {
		t.Fatal("Job-only Secret references must remain in the manifest")
	}
	for file, expected := range map[string]string{
		"r/manifests/cluster-pods.yaml": "current-job-pod",
		"r/manifests/cluster-pvcs.yaml": "current-pvc",
		"r/manifests/backups.yaml":      "current-backup",
	} {
		if !strings.Contains(files[file], expected) {
			t.Errorf("report lost the current object %s: %s", expected, files[file])
		}
	}
	for _, expected := range []string{"current-volume-event", "current-backup-event", "pg-failed"} {
		if !strings.Contains(files["r/manifests/events.yaml"], expected) {
			t.Errorf("report lost the current Event %s", expected)
		}
	}
	for file, data := range files {
		for _, excluded := range []string{"predecessor-", "unowned-pvc", "unowned-volume-event", "unverified-pod-event"} {
			if strings.Contains(data, excluded) {
				t.Errorf("report included %s in %s", excluded, file)
			}
		}
	}
	for _, item := range index.Contents {
		if item.Item == "Events" && !strings.Contains(item.Note, "3 same-name Event(s)") {
			t.Errorf("unverified Event coverage was not recorded: %+v", item)
		}
	}
	var logs *CNPGReportItem
	for i := range index.Contents {
		if index.Contents[i].Item == "Logs" {
			logs = &index.Contents[i]
		}
	}
	if logs == nil || logs.State != cnpgReadSkipped {
		t.Fatalf("logs are opt-in: %+v", index.Contents)
	}
}

func TestCNPGOperatorWatchAndMetricsPort(t *testing.T) {
	c := &corev1.Container{Env: []corev1.EnvVar{{Name: "WATCH_NAMESPACE", Value: "a, b"}}, Ports: []corev1.ContainerPort{{Name: "metrics", ContainerPort: 9999}}}
	w := cnpgOperatorWatchOf(c, "cnpg-system")
	if w.All || len(w.Namespaces) != 2 || w.Namespaces[1] != "b" {
		t.Fatalf("watch: %+v", w)
	}
	if cnpgOperatorMetricsPort(c) != 9999 {
		t.Fatal("the named metrics port wins")
	}
	field := &corev1.Container{Env: []corev1.EnvVar{{Name: "WATCH_NAMESPACE", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.namespace"}}}}}
	if w := cnpgOperatorWatchOf(field, "cnpg-system"); w.All || w.Namespaces[0] != "cnpg-system" {
		t.Fatalf("fieldRef watch: %+v", w)
	}
	if w := cnpgOperatorWatchOf(&corev1.Container{}, "x"); !w.All {
		t.Fatal("unset watches all namespaces")
	}
	if cnpgOperatorMetricsPort(&corev1.Container{Args: []string{"--metrics-bind-address=:8443"}}) != 8443 {
		t.Fatal("the bind address flag is the fallback")
	}
	if cnpgLeaseHolderPod("cnpg-controller-manager-5fbdd6bb78-jx82z_8f70a311-0f38") != "cnpg-controller-manager-5fbdd6bb78-jx82z" {
		t.Fatal("holder identity is <pod>_<uuid>")
	}
}

func TestCNPGReconcileStatsAndEndpoints(t *testing.T) {
	samples, err := parseCNPGPromSamples([]byte(`# TYPE controller_runtime_reconcile_errors_total counter
controller_runtime_reconcile_errors_total{controller="cluster"} 3
# TYPE controller_runtime_reconcile_total counter
controller_runtime_reconcile_total{controller="cluster",result="success"} 10
controller_runtime_reconcile_total{controller="cluster",result="error"} 3
`))
	if err != nil {
		t.Fatal(err)
	}
	stats := cnpgReconcileStats(samples)
	if len(stats) != 1 || *stats[0].Errors != 3 || *stats[0].Total != 13 || stats[0].Results["error"] != 3 {
		t.Fatalf("stats: %+v", stats)
	}
	no := false
	ready, notReady := cnpgEndpointCounts([]discoveryv1.EndpointSlice{{Endpoints: []discoveryv1.Endpoint{{}, {Conditions: discoveryv1.EndpointConditions{Ready: &no}}}}})
	if ready != 1 || notReady != 1 {
		t.Fatalf("an unset ready condition counts as ready: %d/%d", ready, notReady)
	}
}

func keysOf(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func apiForbidden(resource string) error {
	return apierrors.NewForbidden(schema.GroupResource{Resource: resource}, "", errors.New("denied"))
}

func TestCNPGReportCleanObjectRedactsDeclaredEnv(t *testing.T) {
	cluster := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{
			"env": []any{
				map[string]any{"name": "AWS_SECRET_ACCESS_KEY", "value": "plaintext"},
				map[string]any{"name": "TZ", "value": "UTC"},
				map[string]any{"name": "PGURI", "value": "postgresql://user:secret-value@db.example/pg"},
				map[string]any{"name": "OPTIONS", "value": "password=secret-value"},
			},
			"backup": map[string]any{"barmanObjectStore": map[string]any{"s3Credentials": map[string]any{"secretAccessKey": map[string]any{"name": "creds", "key": "k"}}}},
		},
	}}
	pooler := &unstructured.Unstructured{Object: map[string]any{
		"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{
			map[string]any{"name": "pgbouncer", "env": []any{map[string]any{"name": "DB_PASSWORD", "value": "hunter2"}}},
		}}}},
	}}
	c := cnpgReportCleanObject(cluster).Object["spec"].(map[string]any)
	env := c["env"].([]any)
	if env[0].(map[string]any)["value"] != cnpgReportRedacted || env[1].(map[string]any)["value"] != "UTC" {
		t.Errorf("cluster env = %v", env)
	}
	for _, i := range []int{2, 3} {
		if strings.Contains(env[i].(map[string]any)["value"].(string), "secret-value") {
			t.Errorf("inline credential leaked: %v", env[i])
		}
	}
	if name := c["backup"].(map[string]any)["barmanObjectStore"].(map[string]any)["s3Credentials"].(map[string]any)["secretAccessKey"].(map[string]any)["name"]; name != "creds" {
		t.Errorf("Secret reference name was blanked: %v", name)
	}
	pc := cnpgReportCleanObject(pooler).Object["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
	if pc["env"].([]any)[0].(map[string]any)["value"] != cnpgReportRedacted {
		t.Errorf("pooler env = %v", pc["env"])
	}
	if cluster.Object["spec"].(map[string]any)["env"].([]any)[0].(map[string]any)["value"] != "plaintext" {
		t.Error("the source object was modified")
	}
}

func TestCNPGRestoreCapabilityRefusedWhileWebhookRejects(t *testing.T) {
	rejects := true
	got := cnpgOperatorWebhookGuard(CNPGOperatorVerdict{WebhookRejects: &rejects, WebhookReason: "the validating webhook has no ready endpoint"},
		integration.CapabilityVerdict("", []string{integration.PermissionAllowed}, []auth.Grant{cnpgGrantCreateClusters.In("db")}))
	if got.Allowed || !strings.Contains(got.Reason, "no ready endpoint") {
		t.Errorf("restore while the webhook rejects = %+v", got)
	}
}

func TestCNPGReportPodEnvRedactsInlineCredentials(t *testing.T) {
	original := corev1.PodSpec{Containers: []corev1.Container{{Name: "postgres", Env: []corev1.EnvVar{{Name: "PGURI", Value: "postgresql://user:secret-value@db.example/pg"}, {Name: "TZ", Value: "UTC"}, {Name: "FROM_SECRET", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "credentials"}, Key: "password"}}}}}}, InitContainers: []corev1.Container{{Name: "init", Env: []corev1.EnvVar{{Name: "OPTIONS", Value: "password=secret-value"}}}}}
	clean := original.DeepCopy()
	cnpgReportCleanPodSpec(clean)
	if strings.Contains(clean.Containers[0].Env[0].Value, "secret-value") || strings.Contains(clean.InitContainers[0].Env[0].Value, "secret-value") {
		t.Fatalf("inline credentials survived: %+v", clean)
	}
	if clean.Containers[0].Env[1].Value != "UTC" || clean.Containers[0].Env[2].ValueFrom.SecretKeyRef.Name != "credentials" {
		t.Fatalf("ordinary values or references changed: %+v", clean)
	}
	if !strings.Contains(original.Containers[0].Env[0].Value, "secret-value") {
		t.Fatal("source was modified")
	}
}

func TestCNPGReportRedactsAllContainerKindsWithoutChangingSources(t *testing.T) {
	original := corev1.PodSpec{
		InitContainers:      []corev1.Container{{Name: "init", Command: []string{"sh", "-c", "PGPASSWORD=init-secret psql"}}},
		Containers:          []corev1.Container{{Name: "postgres", Args: []string{"postgresql://app:container-secret@db/pg", "--port=5432"}, ReadinessProbe: &corev1.Probe{ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"psql", "postgresql://app:probe-secret@db/pg"}}}}, Lifecycle: &corev1.Lifecycle{PreStop: &corev1.LifecycleHandler{Exec: &corev1.ExecAction{Command: []string{"sh", "-c", "PGPASSWORD=stop-secret psql"}}}}}},
		EphemeralContainers: []corev1.EphemeralContainer{{EphemeralContainerCommon: corev1.EphemeralContainerCommon{Name: "debug", Command: []string{"psql"}, Args: []string{"postgresql://app:debug-secret@db/pg"}, Env: []corev1.EnvVar{{Name: "DB_PASSWORD", Value: "env-secret"}, {Name: "FROM_SECRET", ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "debug-credentials"}, Key: "password"}}}}}}},
	}
	clean := original.DeepCopy()
	cnpgReportCleanPodSpec(clean)
	data, err := json.Marshal(clean)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"init-secret", "container-secret", "probe-secret", "stop-secret", "debug-secret", "env-secret"} {
		if strings.Contains(string(data), secret) {
			t.Errorf("report exposed %s: %s", secret, data)
		}
	}
	for _, kept := range []string{"sh", "psql", "--port=5432", "debug-credentials"} {
		if !strings.Contains(string(data), kept) {
			t.Errorf("report lost %s", kept)
		}
	}
	source, _ := json.Marshal(original)
	if !strings.Contains(string(source), "debug-secret") || !strings.Contains(string(source), "env-secret") {
		t.Fatal("report changed source container values")
	}
	obj := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "pooler", "command": []any{"psql", "postgresql://app:template-secret@db/pg"}, "args": []any{"--port=5432"}}}}}}}}
	template := obj.Object["spec"].(map[string]any)["template"].(map[string]any)
	template["metadata"] = map[string]any{"annotations": map[string]any{"cnpg.io/podSpec": "template-secret", "cnpg.io/podPatch": `[{"op":"add","path":"/spec/containers/0/env/-","value":{"name":"TOKEN","value":"template-secret"}}]`, "kubectl.kubernetes.io/last-applied-configuration": "template-secret", "cnpg.io/instanceRole": "primary"}}
	manifest, _ := json.Marshal(cnpgReportCleanObject(obj))
	if strings.Contains(string(manifest), "template-secret") || !strings.Contains(string(manifest), "--port=5432") || !strings.Contains(string(manifest), "cnpg.io/instanceRole") {
		t.Fatalf("template command redaction: %s", manifest)
	}
	if template["metadata"].(map[string]any)["annotations"].(map[string]any)["cnpg.io/podSpec"] != "template-secret" {
		t.Fatal("report changed source template annotations")
	}
}

func TestCNPGReportEnvRedactsKeywordAndQueryPasswords(t *testing.T) {
	for _, value := range []string{"password=abc123", "host=db password = longsecret", "password = 'a b'", "postgresql://db/pg?password=x&sslmode=require", "postgresql://db/pg?pass%77ord=x", `{"password":"short"}`, "sslpassword: short", "PGPASSWORD=abc psql -h db", "DB_PASSWORD: x"} {
		t.Run(value, func(t *testing.T) {
			obj := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"env": []any{map[string]any{"name": "OPTIONS", "value": value}}}}}
			out := cnpgReportCleanObject(obj).Object["spec"].(map[string]any)["env"].([]any)[0].(map[string]any)["value"]
			if out != cnpgReportRedacted {
				t.Fatalf("manifest env leaked: %v", out)
			}
			containers := []corev1.Container{{Env: []corev1.EnvVar{{Name: "OPTIONS", Value: value}}}}
			cnpgReportCleanPodSpec(&corev1.PodSpec{Containers: containers})
			if containers[0].Env[0].Value != cnpgReportRedacted {
				t.Fatalf("Pod env leaked: %v", containers[0].Env[0])
			}
		})
	}
}

func TestCNPGReportLogHidesAWholeKey(t *testing.T) {
	redactor := podlogs.Redactor{Always: true}
	for _, line := range []string{"-----BEGIN RSA PRIVATE " + "KEY-----", strings.Repeat("MIIEpAIBAAKCAQEA", 4), "k3J9x8M2vQ==", "-----END RSA PRIVATE " + "KEY-----"} {
		if got := cnpgReportLogLine(&redactor, "2026-01-01T00:00:00Z "+line, false); got != "2026-01-01T00:00:00Z [REDACTED]" {
			t.Errorf("%q", got)
		}
	}
}
