package issues

import (
	"fmt"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
)

// Replicas of one workload stuck on their volumes, where only one diagnosis
// rests on the Node's machine type, stay visible to a caller who can't list
// Nodes whichever replica represents the group.
func TestGroupedVolumeAttachWithNodeMachineTypeStaysVisibleWithoutNodeAccess(t *testing.T) {
	const machineType = "n4d-standard-4"
	echo := func(volume string) string {
		return fmt.Sprintf(`AttachVolume.Attach failed for volume "%s" : rpc error: code = InvalidArgument desc = ControllerPublish not permitted on node "projects/p/zones/us-east1-b/instances/node-1" due to backoff condition`, volume)
	}
	timeout := func(volume string) string {
		return fmt.Sprintf(`AttachVolume.Attach failed for volume "%s" : timed out waiting for external-attacher`, volume)
	}
	incompatible := func(volume string) string {
		return fmt.Sprintf(`AttachVolume.Attach failed for volume "%s" : rpc error: code = Internal desc = Failed to Attach: failed cloud service attach disk call: googleapi: Error 400: pd-ssd disk type cannot be used by c4-standard-8 machine type., badRequest`, volume)
	}

	for _, tt := range []struct {
		name           string
		derived, other string
		message        func(volume string) string
		podCause       string
	}{
		{"Node-derived replica represents", "redis-0", "redis-1", timeout, ""},
		{"other replica represents, without a cause", "redis-1", "redis-0", timeout, ""},
		{"other replica represents, its event names the cause", "redis-1", "redis-0", incompatible, "c4-standard-8"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			defer k8s.ResetTestState()
			now := time.Now()
			objs := []runtime.Object{
				&appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: "redis", Namespace: "data", UID: "sts-uid"}},
				&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node-1", Labels: map[string]string{"node.kubernetes.io/instance-type": machineType}}},
				&storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "premium-rwo"}, Provisioner: "pd.csi.storage.gke.io", Parameters: map[string]string{"type": "pd-ssd"}},
			}
			replica := func(name, message string) {
				claim, volume := "data-"+name, "pvc-"+name
				objs = append(objs,
					&corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "data", UID: types.UID("uid-" + name), CreationTimestamp: metav1.NewTime(now.Add(-40 * time.Minute)),
							OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "StatefulSet", Name: "redis", UID: "sts-uid", Controller: new(true)}}},
						Spec: corev1.PodSpec{NodeName: "node-1", Containers: []corev1.Container{{Name: "main", Image: "example/app"}},
							Volumes: []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim}}}}},
						Status: corev1.PodStatus{Phase: corev1.PodPending,
							Conditions:        []corev1.PodCondition{{Type: "PodReadyToStartContainers", Status: corev1.ConditionFalse}},
							ContainerStatuses: []corev1.ContainerStatus{{Name: "main", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}}}}},
					},
					&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: claim, Namespace: "data"}, Spec: corev1.PersistentVolumeClaimSpec{VolumeName: volume}},
					&corev1.PersistentVolume{
						ObjectMeta: metav1.ObjectMeta{Name: volume, Annotations: map[string]string{"pv.kubernetes.io/provisioned-by": "pd.csi.storage.gke.io"}},
						Spec: corev1.PersistentVolumeSpec{StorageClassName: "premium-rwo",
							PersistentVolumeSource: corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{Driver: "pd.csi.storage.gke.io", VolumeHandle: volume}}},
					},
					&corev1.Event{
						ObjectMeta:     metav1.ObjectMeta{Name: name, Namespace: "data"},
						InvolvedObject: corev1.ObjectReference{Kind: "Pod", Namespace: "data", Name: name},
						Reason:         "FailedAttachVolume", Type: corev1.EventTypeWarning, Message: message,
						FirstTimestamp: metav1.NewTime(now.Add(-40 * time.Minute)), LastTimestamp: metav1.NewTime(now.Add(-10 * time.Second)),
					})
			}
			replica(tt.derived, echo("pvc-"+tt.derived))
			replica(tt.other, tt.message("pvc-"+tt.other))
			if err := k8s.InitTestResourceCache(fake.NewClientset(objs...)); err != nil {
				t.Fatalf("InitTestResourceCache: %v", err)
			}
			var flat []Issue
			needNodes := 0
			for _, d := range k8s.DetectPostBindProblems(k8s.GetResourceCache(), "data") {
				if len(d.RequiredReads) > 0 {
					needNodes++
				}
				flat = append(flat, fromProblem(d, now, SourceScheduling))
			}
			if len(flat) != 2 || needNodes != 1 {
				t.Fatalf("detections = %+v, want two, one resting on Nodes", flat)
			}
			grouped := GroupIssues(flat)
			if len(grouped) != 1 || !strings.Contains(grouped[0].Message, "pvc-redis-0") {
				t.Fatalf("grouped = %+v, want one represented by redis-0", grouped)
			}

			if full, ok := ForEvidence(grouped[0], func(EvidenceRead) bool { return true }, false); !ok || full.Message != grouped[0].Message {
				t.Errorf("with Nodes = %+v (shown %v), want the full issue", full, ok)
			}
			shown, ok := ForEvidence(grouped[0], func(r EvidenceRead) bool { return r.Resource != "nodes" }, false)
			if !ok {
				t.Fatal("grouped issue withheld from a caller who can read the pods")
			}
			if shown.Message != grouped[0].Message {
				t.Errorf("message = %q, want the event's own %q", shown.Message, grouped[0].Message)
			}
			if (shown.Cause == "") != (tt.podCause == "") || !strings.Contains(shown.Cause, tt.podCause) {
				t.Errorf("cause = %q, want it to name %q", shown.Cause, tt.podCause)
			}
			if strings.Contains(fmt.Sprintf("%+v", shown), machineType) {
				t.Errorf("machine type read from the Node leaked: %+v", shown)
			}
		})
	}
}
