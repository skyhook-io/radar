package issues

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/issuesapi"
)

var (
	vmGVR  = schema.GroupVersionResource{Group: "kubevirt.io", Version: "v1", Resource: "virtualmachines"}
	vmiGVR = schema.GroupVersionResource{Group: "kubevirt.io", Version: "v1", Resource: "virtualmachineinstances"}
)

func kubevirtFixture(t *testing.T, list, name string) *unstructured.Unstructured {
	t.Helper()
	raw, err := os.ReadFile("../../pkg/kubevirt/testdata/status.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures map[string][]struct {
		Name   string         `json:"name"`
		Object map[string]any `json:"object"`
	}
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatal(err)
	}
	for _, f := range fixtures[list] {
		if f.Name == name {
			u := &unstructured.Unstructured{Object: f.Object}
			u.SetAPIVersion("kubevirt.io/v1")
			u.SetKind(map[string]string{"vms": kubevirtVM, "vmis": kubevirtVMI}[list])
			u.SetNamespace("vms")
			u.SetName("db")
			return u
		}
	}
	t.Fatalf("no %s fixture %q", list, name)
	return nil
}

func TestKubeVirtIssues(t *testing.T) {
	for _, name := range []string{"running", "halted", "manual, never started", "paused by a user", "restart required", "starting"} {
		if got := KubeVirtIssues(vmGVR, kubevirtFixture(t, "vms", name)); len(got) != 0 {
			t.Errorf("%s: raised %+v", name, got)
		}
	}

	pvc := KubeVirtIssues(vmGVR, kubevirtFixture(t, "vms", "missing PVC"))
	if len(pvc) != 1 || pvc[0].Severity != SeverityCritical || pvc[0].Reason != "ErrorPvcNotFound" || pvc[0].Message == "" ||
		pvc[0].Category != issuesapi.CategoryOperatorConditionFail || pvc[0].OnsetUnknown {
		t.Fatalf("missing PVC: %+v", pvc)
	}
	sync := KubeVirtIssues(vmGVR, kubevirtFixture(t, "vms", "guest rejected by the hypervisor"))
	if len(sync) != 1 || sync[0].Severity != SeverityWarning || sync[0].Reason != "GuestSyncFailed" {
		t.Fatalf("rejected guest: %+v", sync)
	}
}

func TestKubeVirtVMIGroupsWithItsVM(t *testing.T) {
	vm := kubevirtFixture(t, "vms", "missing PVC")
	vmi := kubevirtFixture(t, "vmis", "missing PVC")
	owner := map[string]any{"apiVersion": "kubevirt.io/v1", "kind": "VirtualMachine", "name": vm.GetName(), "uid": "u", "controller": true}
	if err := unstructured.SetNestedSlice(vmi.Object, []any{owner}, "metadata", "ownerReferences"); err != nil {
		t.Fatal(err)
	}
	a, b := KubeVirtIssues(vmGVR, vm), KubeVirtIssues(vmiGVR, vmi)
	if len(a) != 1 || len(b) != 1 || a[0].ID != b[0].ID {
		t.Fatalf("the VM and its VMI must share an issue: %+v / %+v", a, b)
	}

	// A foreign "VirtualMachine" owner is not this VM.
	owner["apiVersion"] = "vmoperator.example.com/v1"
	if err := unstructured.SetNestedSlice(vmi.Object, []any{owner}, "metadata", "ownerReferences"); err != nil {
		t.Fatal(err)
	}
	if b := KubeVirtIssues(vmiGVR, vmi); len(b) != 1 || b[0].ID == a[0].ID || b[0].Owner.Kind != "" {
		t.Fatalf("got %+v", b)
	}
}

func TestFoldKubeVirtLauncherPods(t *testing.T) {
	row := func(kind, name, reason string) Issue {
		return newConditionIssue(vmGVR, kind, "vms", name, SeverityWarning, reason, "", time.Time{}, false, "", time.Time{})
	}
	pod := func(vmi string) Issue {
		i := Issue{Source: SourceScheduling, Kind: "Pod", Namespace: "vms", Name: "virt-launcher-" + vmi, Category: issuesapi.CategoryUnschedulable,
			Owner: Ref{Group: "kubevirt.io", Kind: "VirtualMachineInstance", Namespace: "vms", Name: vmi}}
		enrichIdentity(&i)
		return i
	}
	copies := func(extra ...Issue) []Issue {
		return append(extra, row("VirtualMachine", "db", "ErrorUnschedulable"), row("VirtualMachineInstance", "db", "Unschedulable"))
	}
	if got := foldKubeVirtLauncherPods(copies()); len(got) != 2 {
		t.Fatalf("without the Pod's row both stay, got %+v", got)
	}

	before := pod("db")
	got := foldKubeVirtLauncherPods(copies(before, row("VirtualMachine", "other", "ErrorUnschedulable"), row("VirtualMachine", "db", "GuestSyncFailed")))
	if len(got) != 3 || got[1].Name != "other" || got[2].Reason != "GuestSyncFailed" {
		t.Fatalf("got %+v", got)
	}
	if got[0].Kind != "Pod" || got[0].Owner.Kind != "VirtualMachine" || got[0].Owner.Name != "db" || got[0].ID == before.ID {
		t.Fatalf("the Pod's row must be told of the VM, got %+v", got[0])
	}

	got = foldKubeVirtLauncherPods([]Issue{pod("solo"), row("VirtualMachineInstance", "solo", "Unschedulable")})
	if len(got) != 1 || got[0].Kind != "Pod" || got[0].Owner.Kind != "VirtualMachineInstance" {
		t.Fatalf("a standalone VMI keeps its Pod's row, got %+v", got)
	}
}

// KubeVirt closes a launcher Pod's readiness gate while its guest is paused.
func TestPausedGuestIsExpectedOnItsLauncherPod(t *testing.T) {
	defer k8s.ResetTestState()
	defer k8s.ResetTestDynamicState()
	controller := true
	launcher := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "virt-launcher-db", Namespace: "vms", CreationTimestamp: metav1.NewTime(time.Now().Add(-time.Hour)),
			OwnerReferences: []metav1.OwnerReference{{APIVersion: "kubevirt.io/v1", Kind: "VirtualMachineInstance", Name: "db", UID: "vmi", Controller: &controller}}},
		Spec: corev1.PodSpec{NodeName: "n", ReadinessGates: []corev1.PodReadinessGate{{ConditionType: "kubevirt.io/virtual-machine-unpaused"}}},
		Status: corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{
			{Type: corev1.PodReady, Status: corev1.ConditionFalse, Reason: "ReadinessGatesNotReady", LastTransitionTime: metav1.NewTime(time.Now().Add(-30 * time.Minute))},
			{Type: corev1.ContainersReady, Status: corev1.ConditionTrue},
			{Type: "kubevirt.io/virtual-machine-unpaused", Status: corev1.ConditionFalse, LastTransitionTime: metav1.NewTime(time.Now().Add(-30 * time.Minute))},
		}},
	}
	allow := func(EvidenceRead) bool { return true }
	deny := func(EvidenceRead) bool { return false }
	for _, tc := range []struct {
		fixture string
		canRead func(EvidenceRead) bool
		want    bool
	}{
		{"paused by a user", allow, false},
		{"paused by a user", deny, true},
		{"running", allow, true},
	} {
		vmi := kubevirtFixture(t, "vmis", tc.fixture)
		if err := k8s.InitTestResourceCache(fake.NewClientset(launcher)); err != nil {
			t.Fatal(err)
		}
		dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{vmiGVR: "VirtualMachineInstanceList"}, vmi)
		if err := k8s.InitTestDynamicResourceCache(dyn, []k8s.APIResource{{Group: "kubevirt.io", Version: "v1", Kind: "VirtualMachineInstance", Name: "virtualmachineinstances", Namespaced: true, IsCRD: true, Verbs: []string{"get", "list", "watch"}}}); err != nil {
			t.Fatal(err)
		}
		if _, err := k8s.GetDynamicResourceCache().ListBlocking(vmiGVR, "vms", 2*time.Second); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, i := range Compose(NewCacheProviderFor(k8s.Current()), Filters{Namespaces: []string{"vms"}, Limit: NoLimit, CanReadEvidence: tc.canRead}) {
			found = found || i.Reason == "ReadinessGatesNotReady"
		}
		if found != tc.want {
			t.Errorf("%s: gate reported = %v, want %v", tc.fixture, found, tc.want)
		}
		k8s.ResetTestDynamicState()
		k8s.ResetTestState()
	}
}
